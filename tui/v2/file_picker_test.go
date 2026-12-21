package v2

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
)

type fileFakeBackend struct {
	*fakeBackend
	caps   map[string]uint64
	scope  sdk.WorkspaceFileScope
	list   func(context.Context, sdk.WorkspaceFileTarget, string, string, int, string) (sdk.WorkspaceFilePage, error)
	search func(context.Context, sdk.WorkspaceFileTarget, string, int) (sdk.WorkspaceFileSearchResult, error)
	watch  func(context.Context, sdk.WorkspaceFileTarget) <-chan sdk.WorkspaceFileScopeUpdate
}

func (f *fileFakeBackend) Hello(ctx context.Context) (sdk.Hello, error) {
	h, err := f.fakeBackend.Hello(ctx)
	if f.caps != nil {
		h.Capabilities = f.caps
	}
	return h, err
}

func (f *fileFakeBackend) WorkspaceFileScope(_ context.Context, target sdk.WorkspaceFileTarget) (sdk.WorkspaceFileScope, error) {
	if target == (sdk.WorkspaceFileTarget{ThreadID: "1"}) || target == (sdk.WorkspaceFileTarget{CWD: "/workspace"}) {
		return f.scope, nil
	}
	return sdk.WorkspaceFileScope{}, nil
}

func (f *fileFakeBackend) ListWorkspaceFiles(ctx context.Context, target sdk.WorkspaceFileTarget, root, dir string, limit int, cursor string) (sdk.WorkspaceFilePage, error) {
	if f.list == nil {
		return sdk.WorkspaceFilePage{}, nil
	}
	return f.list(ctx, target, root, dir, limit, cursor)
}

func (f *fileFakeBackend) SearchWorkspaceFiles(ctx context.Context, target sdk.WorkspaceFileTarget, query string, limit int) (sdk.WorkspaceFileSearchResult, error) {
	if f.search == nil {
		return sdk.WorkspaceFileSearchResult{}, nil
	}
	return f.search(ctx, target, query, limit)
}

type fileWatchFakeBackend struct {
	*fileFakeBackend
}

func (f *fileWatchFakeBackend) WatchWorkspaceFileScope(ctx context.Context, target sdk.WorkspaceFileTarget) <-chan sdk.WorkspaceFileScopeUpdate {
	return f.watch(ctx, target)
}

func newFilePickerTestModel(t *testing.T, fb *fileFakeBackend, opts Options) *Model {
	t.Helper()
	if opts.CWD == "" {
		opts.CWD = "/workspace"
	}
	opts.ReducedMotion = true
	opts.NoSaveTheme = true
	opts.Fills = FillOff
	m := New(context.Background(), fb, opts)
	t.Cleanup(m.Close)
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
	if opts.ThreadID.Valid() {
		m.store.SetActiveThread(opts.ThreadID)
		m.store.Threads[opts.ThreadID] = &ThreadInfo{
			ID:       opts.ThreadID,
			Title:    "test thread",
			Checkout: &sdk.ThreadCheckout{CWD: "/workspace"},
		}
		m.store.ApplySnapshot(sdk.Snapshot{
			Epoch: "e1",
			Rev:   1,
			State: sdk.State{Agent: sdk.Agent{CWD: "/workspace"}},
		}, time.Now())
	}
	h, _ := fb.Hello(context.Background())
	_, cmd := m.Update(helloMsg{hello: h})
	if cmd != nil {
		msg := cmd()
		if scopeMsg, ok := msg.(fileScopeMsg); ok {
			m.Update(scopeMsg)
		}
	}
	return m
}

func runFilePageCmd(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		t.Fatal("expected file listing command, got nil")
	}
	msg := cmd()
	pageMsg, ok := msg.(nativeFilePageMsg)
	if !ok {
		t.Fatalf("expected nativeFilePageMsg, got %T", msg)
	}
	m.Update(pageMsg)
}

func checkFileChoices(t *testing.T, m *Model, want ...string) {
	t.Helper()
	_, choices, open := m.threadView.fileSuggestions()
	got := make([]string, 0, len(choices))
	for _, c := range choices {
		got = append(got, c.Path)
	}
	if !open || !slices.Equal(got, want) {
		t.Fatalf("fileSuggestions open=%t choices=%q, want %q", open, got, want)
	}
}

func TestV2AtListsFilesNavigatesAndCompletes(t *testing.T) {
	base := newFakeBackend()
	var listed []string
	fb := &fileFakeBackend{
		fakeBackend: base,
		caps: map[string]uint64{
			"workspaceFiles": sdk.WorkspaceFileProjectPathsVersion,
		},
		scope: sdk.WorkspaceFileScope{Workspace: true},
		list: func(_ context.Context, target sdk.WorkspaceFileTarget, root, dir string, limit int, _ string) (sdk.WorkspaceFilePage, error) {
			if target != (sdk.WorkspaceFileTarget{ThreadID: "1"}) || root != "workspace" || limit != 100 {
				t.Errorf("unexpected list call: target=%+v root=%q limit=%d", target, root, limit)
			}
			listed = append(listed, dir)
			switch dir {
			case "":
				return sdk.WorkspaceFilePage{Entries: []sdk.WorkspaceFileEntry{
					{Name: "source files", Directory: true},
					{Name: "README.md"},
					{Name: "go.mod"},
				}}, nil
			case "source files":
				return sdk.WorkspaceFilePage{Entries: []sdk.WorkspaceFileEntry{
					{Name: "main.go"},
					{Name: "nested file.go"},
				}}, nil
			default:
				return sdk.WorkspaceFilePage{}, nil
			}
		},
	}
	m := newFilePickerTestModel(t, fb, Options{ThreadID: "1"})

	// Typing "@" lists immediate workspace entries in a docked popup.
	_, cmd := m.Update(tea.KeyPressMsg{Code: '@', Text: "@"})
	if cmd == nil {
		t.Fatal("typing @ did not trigger ListWorkspaceFiles")
	}
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, "Fetching directory…") {
		t.Fatalf("expected loading state while listing:\n%s", plain)
	}
	runFilePageCmd(t, m, cmd)
	checkFileChoices(t, m, "source files", "README.md", "go.mod")

	frame := m.View().Content
	assertFrameGeometry(t, frame, 140, 34)
	plain := ansi.Strip(frame)
	for _, want := range []string{"Workspace files · 3 matches", "source files/", "README.md", "go.mod"} {
		if !strings.Contains(plain, want) {
			t.Errorf("expected %q in file popup:\n%s", want, plain)
		}
	}

	// Tab on a directory with spaces quotes it, keeps caret inside quotes, and lists its children.
	_, dirCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if got := m.threadView.composer.Value(); got != `@"source files/"` {
		t.Fatalf("expected quoted directory completion, got %q", got)
	}
	if caret := m.threadView.composer.caret(m.threadView.composer.Value()); caret != len(`@"source files/`) {
		t.Fatalf("expected caret inside closing quote (%d), got %d", len(`@"source files/`), caret)
	}
	runFilePageCmd(t, m, dirCmd)
	checkFileChoices(t, m, "source files/main.go", "source files/nested file.go")

	// Down selects second entry; Enter completes without submitting.
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	_, enterCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if enterCmd != nil {
		t.Fatalf("expected file completion not to return a command, got %v", enterCmd)
	}
	if got := m.threadView.composer.Value(); got != `@"source files/nested file.go" ` {
		t.Fatalf("expected completed file with trailing space, got %q", got)
	}
	if len(base.submitted) != 0 {
		t.Fatalf("file completion submitted prompt: %+v", base.submitted)
	}
	if _, _, open := m.threadView.fileSuggestions(); open {
		t.Fatal("expected popup closed after completing file")
	}
	if !slices.Equal(listed, []string{"", "source files"}) {
		t.Fatalf("unexpected listed dirs: %q", listed)
	}
}

func TestV2AtSearchDebouncesCancelsAndPreservesSuffix(t *testing.T) {
	base := newFakeBackend()
	started := make(chan struct{})
	const target = "tempo.fork/modules/source folder/generator.go"
	fb := &fileFakeBackend{
		fakeBackend: base,
		caps: map[string]uint64{
			"workspaceFiles": sdk.WorkspaceFileProjectPathsVersion,
		},
		scope: sdk.WorkspaceFileScope{Workspace: true},
		search: func(ctx context.Context, scope sdk.WorkspaceFileTarget, query string, limit int) (sdk.WorkspaceFileSearchResult, error) {
			if scope != (sdk.WorkspaceFileTarget{ThreadID: "1"}) || limit != sdk.WorkspaceFileSearchLimit {
				t.Errorf("unexpected search target=%+v limit=%d", scope, limit)
			}
			if query == "gen" {
				close(started)
				<-ctx.Done()
				return sdk.WorkspaceFileSearchResult{}, ctx.Err()
			}
			if query != "generator.go" {
				t.Errorf("unexpected query %q", query)
			}
			var matches []sdk.WorkspaceFileMatch
			for i := range 5 {
				matches = append(matches, sdk.WorkspaceFileMatch{Path: fmt.Sprintf("repo%d/generator.go", i)})
			}
			matches = append(matches, sdk.WorkspaceFileMatch{Path: target})
			return sdk.WorkspaceFileSearchResult{Matches: matches, Partial: true}, nil
		},
	}
	m := newFilePickerTestModel(t, fb, Options{ThreadID: "1"})

	m.threadView.composer.SetValue("look @g")
	first := m.syncFilePicker()
	m.threadView.composer.SetValue("look @gen")
	second := m.syncFilePicker()
	if first == nil || second == nil || first() != nil {
		t.Fatal("superseded debounced search was not cancelled")
	}

	settled := make(chan tea.Msg, 1)
	go func() { settled <- second() }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("search never reached backend")
	}

	oldGen := m.threadView.files.generation
	m.threadView.composer.SetValue("look @generator.go then keep this")
	m.threadView.composer.setDraftAt(composerDraft{text: "look @generator.go then keep this"}, len("look @generator.go"))
	third := m.syncFilePicker()
	select {
	case reply := <-settled:
		if reply != nil {
			t.Fatalf("cancelled search returned %T", reply)
		}
	case <-time.After(time.Second):
		t.Fatal("stale search did not cancel")
	}

	// Late reply for an abandoned generation must be dropped.
	m.Update(nativeFileSearchMsg{
		generation: oldGen,
		result:     sdk.WorkspaceFileSearchResult{Matches: []sdk.WorkspaceFileMatch{{Path: "stale/generator.go"}}},
	})
	if _, choices, open := m.threadView.fileSuggestions(); !open || len(choices) != 0 || !m.threadView.files.waiting {
		t.Fatalf("stale search leaked: open=%t choices=%v waiting=%t", open, choices, m.threadView.files.waiting)
	}

	msg := third()
	searchMsg, ok := msg.(nativeFileSearchMsg)
	if !ok {
		t.Fatalf("expected nativeFileSearchMsg, got %T", msg)
	}
	m.Update(searchMsg)
	for range 5 {
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	plain := ansi.Strip(m.View().Content)
	if !strings.Contains(plain, "partial results") || !strings.Contains(plain, target) {
		t.Fatalf("expected partial results and target in popup:\n%s", plain)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if got := m.threadView.composer.Value(); got != `look @"`+target+`" then keep this` {
		t.Fatalf("suffix was changed: %q", got)
	}
	if len(base.submitted) != 0 {
		t.Fatal("completion unexpectedly submitted")
	}
}

func TestV2FilePopupClickAndEsc(t *testing.T) {
	base := newFakeBackend()
	fb := &fileFakeBackend{
		fakeBackend: base,
		caps:        map[string]uint64{"workspaceFiles": sdk.WorkspaceFilesVersion},
		scope:       sdk.WorkspaceFileScope{Workspace: true},
		list: func(_ context.Context, _ sdk.WorkspaceFileTarget, _, dir string, _ int, _ string) (sdk.WorkspaceFilePage, error) {
			if dir == "" {
				return sdk.WorkspaceFilePage{Entries: []sdk.WorkspaceFileEntry{
					{Name: "docs", Directory: true},
					{Name: "README.md"},
				}}, nil
			}
			return sdk.WorkspaceFilePage{Entries: []sdk.WorkspaceFileEntry{{Name: "tui.md"}}}, nil
		},
	}
	m := newFilePickerTestModel(t, fb, Options{ThreadID: "1"})
	_, cmd := m.Update(tea.KeyPressMsg{Code: '@', Text: "@"})
	runFilePageCmd(t, m, cmd)

	// Render frame so popup hit coordinates are populated.
	frame := ansi.Strip(m.View().Content)
	docsRow := -1
	for y, line := range strings.Split(frame, "\n") {
		if strings.Contains(line, "docs/") {
			docsRow = y
			break
		}
	}
	if docsRow < 0 {
		t.Fatalf("could not locate docs/ row in frame:\n%s", frame)
	}
	_, clickCmd := m.Update(tea.MouseClickMsg{X: RailWidth + 10, Y: docsRow, Button: tea.MouseLeft})
	if got := m.threadView.composer.Value(); got != "@docs/" {
		t.Fatalf("clicking docs/ row did not complete directory: %q", got)
	}
	// Clicking a directory triggers listing its children.
	drainCmds(t, m, clickCmd, 2)
	checkFileChoices(t, m, "docs/tui.md")

	// Esc dismisses the popup without wiping the draft.
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if _, _, open := m.threadView.fileSuggestions(); open {
		t.Fatal("Esc did not dismiss file popup")
	}
	if got := m.threadView.composer.Value(); got != "@docs/" {
		t.Fatalf("Esc modified composer draft: %q", got)
	}
}

func TestV2PathCompletionHomeAndWorkspaceRoots(t *testing.T) {
	base := newFakeBackend()
	fb := &fileFakeBackend{
		fakeBackend: base,
		caps:        map[string]uint64{"workspaceFiles": sdk.WorkspaceFileProjectPathsVersion},
		scope:       sdk.WorkspaceFileScope{Workspace: true, Home: true},
		list: func(_ context.Context, _ sdk.WorkspaceFileTarget, root, dir string, _ int, _ string) (sdk.WorkspaceFilePage, error) {
			if root == "home" {
				return sdk.WorkspaceFilePage{Entries: []sdk.WorkspaceFileEntry{{Name: "notes.md"}}}, nil
			}
			if dir == "" {
				return sdk.WorkspaceFilePage{Entries: []sdk.WorkspaceFileEntry{{Name: "src", Directory: true}}}, nil
			}
			return sdk.WorkspaceFilePage{Entries: []sdk.WorkspaceFileEntry{{Name: "app.go"}}}, nil
		},
	}
	m := newFilePickerTestModel(t, fb, Options{ThreadID: "1"})

	// 1. Leading "/" opens commands with "Browse paths…" at index 1; Down + Enter opens Granted locations.
	m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	matches, slashOpen := m.threadView.slashSuggestions()
	if !slashOpen || len(matches) < 2 || matches[1].id != browsePathsActionID {
		t.Fatalf("expected Browse paths… at index 1 in leading slash menu, got %+v", matches)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	checkFileChoices(t, m, workspaceRootChoice, homeRootChoice)

	// Esc dismisses Granted locations without wiping "/" or re-opening commands.
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if _, _, open := m.threadView.fileSuggestions(); open {
		t.Fatal("expected Granted locations closed after Esc")
	}
	if _, open := m.threadView.slashSuggestions(); open {
		t.Fatal("expected slash commands not to re-open after Esc from Granted locations")
	}
	if got := m.threadView.composer.Value(); got != "/" {
		t.Fatalf("expected draft '/', got %q", got)
	}

	// Backspacing and retyping "/" returns to commands.
	m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	if _, open := m.threadView.slashSuggestions(); !open {
		t.Fatal("expected retyping '/' to open slash commands")
	}

	// 2. "Read /" opens Granted locations; Tab on Workspace lists workspace root.
	m.threadView.ClearComposer()
	m.threadView.composer.SetValue("Read /")
	m.syncFilePicker()
	checkFileChoices(t, m, workspaceRootChoice, homeRootChoice)
	_, wsCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if got := m.threadView.composer.Value(); got != "Read /workspace/" {
		t.Fatalf("expected 'Read /workspace/', got %q", got)
	}
	runFilePageCmd(t, m, wsCmd)
	checkFileChoices(t, m, "src")

	// 3. "~" browses granted backend home.
	m.threadView.ClearComposer()
	_, homeCmd := m.Update(tea.KeyPressMsg{Code: '~', Text: "~"})
	runFilePageCmd(t, m, homeCmd)
	checkFileChoices(t, m, "~/notes.md")

	// 4. Out-of-scope paths never open a picker.
	for _, draft := range []string{"Read /etc/", "Read /workspace-other/", "Read /workspace/../", "Read /workspace/~/", "Read ~/../", "https://example.org/"} {
		m.threadView.composer.SetValue(draft)
		if cmd := m.syncFilePicker(); cmd != nil {
			t.Fatalf("%q started a browse request", draft)
		}
		if _, _, open := m.threadView.fileSuggestions(); open {
			t.Fatalf("%q opened a file picker", draft)
		}
	}
}

func TestV2FreshSessionProspectiveWorkspaceAndRefusals(t *testing.T) {
	t.Run("local_prospective_browses_without_creating_thread", func(t *testing.T) {
		var created atomic.Int32
		base := newFakeBackend()
		fb := &fileFakeBackend{
			fakeBackend: base,
			caps:        map[string]uint64{"workspaceFiles": sdk.WorkspaceFileProjectPathsVersion},
			scope:       sdk.WorkspaceFileScope{Workspace: true},
			list: func(_ context.Context, target sdk.WorkspaceFileTarget, root, dir string, _ int, _ string) (sdk.WorkspaceFilePage, error) {
				if target != (sdk.WorkspaceFileTarget{CWD: "/workspace"}) || root != "workspace" || dir != "" {
					t.Errorf("unexpected prospective list: target=%+v root=%q dir=%q", target, root, dir)
				}
				return sdk.WorkspaceFilePage{Entries: []sdk.WorkspaceFileEntry{{Name: "AGENTS.md"}}}, nil
			},
		}
		m := newFilePickerTestModel(t, fb, Options{CWD: "/workspace", WorkspaceLocal: true})
		_, cmd := m.Update(tea.KeyPressMsg{Code: '@', Text: "@"})
		runFilePageCmd(t, m, cmd)
		checkFileChoices(t, m, "AGENTS.md")
		m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
		if got := m.threadView.composer.Value(); got != "@AGENTS.md " {
			t.Fatalf("expected '@AGENTS.md ', got %q", got)
		}
		if created.Load() != 0 || m.store.ActiveThreadID.Valid() {
			t.Fatal("prospective file picker created a thread")
		}
	})

	for _, tc := range []struct {
		name           string
		local, trusted bool
		capVer         uint64
	}{
		{"older_host", true, true, sdk.WorkspaceFilesVersion},
		{"remote", false, true, sdk.WorkspaceFileProjectPathsVersion},
		{"untrusted", true, false, sdk.WorkspaceFileProjectPathsVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := newFakeBackend()
			fb := &fileFakeBackend{
				fakeBackend: base,
				caps:        map[string]uint64{"workspaceFiles": tc.capVer},
				scope:       sdk.WorkspaceFileScope{Workspace: tc.trusted},
				list: func(context.Context, sdk.WorkspaceFileTarget, string, string, int, string) (sdk.WorkspaceFilePage, error) {
					t.Error("listed files without authorized prospective scope")
					return sdk.WorkspaceFilePage{}, nil
				},
			}
			m := newFilePickerTestModel(t, fb, Options{CWD: "/workspace", WorkspaceLocal: tc.local})
			_, cmd := m.Update(tea.KeyPressMsg{Code: '@', Text: "@"})
			if cmd != nil {
				t.Fatalf("expected no listing cmd for %s", tc.name)
			}
			if _, _, open := m.threadView.fileSuggestions(); open {
				t.Fatalf("expected no popup for %s", tc.name)
			}
		})
	}
}

func TestV2FileScopeWatchRevocationAndFallback(t *testing.T) {
	t.Run("watch_push_and_revocation", func(t *testing.T) {
		ch := make(chan sdk.WorkspaceFileScopeUpdate, 2)
		var listCtx context.Context
		base := newFakeBackend()
		fb := &fileWatchFakeBackend{
			fileFakeBackend: &fileFakeBackend{
				fakeBackend: base,
				caps: map[string]uint64{
					"workspaceFiles":      sdk.WorkspaceFileProjectPathsVersion,
					"workspaceScopeWatch": sdk.WorkspaceScopeWatchVersion,
				},
				watch: func(_ context.Context, _ sdk.WorkspaceFileTarget) <-chan sdk.WorkspaceFileScopeUpdate {
					return ch
				},
				list: func(ctx context.Context, _ sdk.WorkspaceFileTarget, _, _ string, _ int, _ string) (sdk.WorkspaceFilePage, error) {
					listCtx = ctx
					<-ctx.Done()
					return sdk.WorkspaceFilePage{}, ctx.Err()
				},
			},
		}
		m := New(context.Background(), fb, Options{ThreadID: "1", CWD: "/workspace", ReducedMotion: true, NoSaveTheme: true, Fills: FillOff})
		t.Cleanup(m.Close)
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
		m.store.SetActiveThread("1")
		ch <- sdk.WorkspaceFileScopeUpdate{Revision: "r1", Scope: sdk.WorkspaceFileScope{Workspace: true}}
		h, _ := fb.Hello(context.Background())
		_, watchCmd := m.Update(helloMsg{hello: h})
		if watchCmd == nil {
			t.Fatal("expected scope watch command")
		}
		watchMsg := watchCmd()
		m.Update(watchMsg)

		// Start an in-flight listing via "@".
		_, listCmd := m.Update(tea.KeyPressMsg{Code: '@', Text: "@"})
		if listCmd == nil {
			t.Fatal("expected listing cmd after scope watch granted workspace")
		}
		done := make(chan tea.Msg, 1)
		go func() { done <- listCmd() }()
		time.Sleep(20 * time.Millisecond)

		// Revoke workspace grant -> cancels in-flight listing and closes picker.
		m.applyFileScope(sdk.WorkspaceFileScope{}, "r2")
		if listCtx != nil && listCtx.Err() == nil {
			t.Fatal("revoking grant did not cancel in-flight listing")
		}
		select {
		case msg := <-done:
			if msg != nil {
				t.Fatalf("cancelled listing returned %T", msg)
			}
		case <-time.After(time.Second):
			t.Fatal("in-flight listing did not exit after cancellation")
		}
		if _, _, open := m.threadView.fileSuggestions(); open {
			t.Fatal("picker stayed open after grant revocation")
		}
	})

	t.Run("watch_unsupported_falls_back_to_poll", func(t *testing.T) {
		ch := make(chan sdk.WorkspaceFileScopeUpdate, 1)
		ch <- sdk.WorkspaceFileScopeUpdate{Err: &sdk.ServerError{Code: "unsupported_capability", Message: "nope"}}
		base := newFakeBackend()
		fb := &fileWatchFakeBackend{
			fileFakeBackend: &fileFakeBackend{
				fakeBackend: base,
				caps: map[string]uint64{
					"workspaceFiles":      sdk.WorkspaceFilesVersion,
					"workspaceScopeWatch": sdk.WorkspaceScopeWatchVersion,
				},
				scope: sdk.WorkspaceFileScope{Workspace: true},
				watch: func(_ context.Context, _ sdk.WorkspaceFileTarget) <-chan sdk.WorkspaceFileScopeUpdate {
					return ch
				},
			},
		}
		m := New(context.Background(), fb, Options{ThreadID: "1", CWD: "/workspace", ReducedMotion: true, NoSaveTheme: true, Fills: FillOff})
		t.Cleanup(m.Close)
		m.store.SetActiveThread("1")
		h, _ := fb.Hello(context.Background())
		_, watchCmd := m.Update(helloMsg{hello: h})
		_, fallbackCmd := m.Update(watchCmd())
		if !m.fileScopePushDisabled || fallbackCmd == nil {
			t.Fatal("expected fallback to polling after unsupported_capability")
		}
		m.Update(fallbackCmd().(fileScopeMsg))
		if !m.threadView.fileAvailable("") {
			t.Fatal("polled fallback scope did not activate")
		}
	})
}

func TestV2FilePopupGeometryWithWidePaths(t *testing.T) {
	base := newFakeBackend()
	fb := &fileFakeBackend{
		fakeBackend: base,
		caps:        map[string]uint64{"workspaceFiles": sdk.WorkspaceFilesVersion},
		scope:       sdk.WorkspaceFileScope{Workspace: true, Home: true},
		list: func(_ context.Context, _ sdk.WorkspaceFileTarget, _, _ string, _ int, _ string) (sdk.WorkspaceFilePage, error) {
			return sdk.WorkspaceFilePage{Entries: []sdk.WorkspaceFileEntry{
				{Name: "very-long-directory-name-with-wide-chars-界界界", Directory: true},
				{Name: "file with wide characters 界界界界界.go"},
			}}, nil
		},
	}
	m := newFilePickerTestModel(t, fb, Options{ThreadID: "1"})
	_, cmd := m.Update(tea.KeyPressMsg{Code: '@', Text: "@"})
	runFilePageCmd(t, m, cmd)

	for _, w := range []int{40, 64, 100, 140} {
		m.Update(tea.WindowSizeMsg{Width: w, Height: 16})
		assertFrameGeometry(t, m.View().Content, w, 16)
	}

	// Also verify error status rendering doesn't break geometry.
	m.threadView.files.records = nil
	m.threadView.files.failed = true
	m.threadView.files.rev++
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 16})
	assertFrameGeometry(t, m.View().Content, 40, 16)
	if !strings.Contains(ansi.Strip(m.View().Content), "Could not load paths") {
		t.Fatal("expected error status in popup")
	}
}

func TestV2FileScopeDoesNotLeakAcrossThreadSwitch(t *testing.T) {
	base := newFakeBackend()
	fb := &fileFakeBackend{
		fakeBackend: base,
		caps:        map[string]uint64{"workspaceFiles": sdk.WorkspaceFilesVersion},
		scope:       sdk.WorkspaceFileScope{Workspace: true},
		list: func(_ context.Context, _ sdk.WorkspaceFileTarget, _, _ string, _ int, _ string) (sdk.WorkspaceFilePage, error) {
			return sdk.WorkspaceFilePage{Entries: []sdk.WorkspaceFileEntry{{Name: "secret.go"}}}, nil
		},
	}
	m := newFilePickerTestModel(t, fb, Options{ThreadID: "1"})
	_, cmd := m.Update(tea.KeyPressMsg{Code: '@', Text: "@"})
	if cmd == nil {
		t.Fatal("expected listing cmd on thread 1")
	}
	staleReply := cmd().(nativeFilePageMsg)

	// Switch to thread 2 (which is not granted by fb.WorkspaceFileScope).
	m.store.Threads["2"] = &ThreadInfo{ID: "2", Title: "thread two"}
	m.switchThread("2")
	m.Update(staleReply)
	if m.threadView.fileAvailable("") {
		t.Fatal("file scope leaked into thread 2")
	}
	if _, _, open := m.threadView.fileSuggestions(); open {
		t.Fatal("stale file reply from thread 1 opened picker on thread 2")
	}
}
