package v2

import (
	"context"
	"fmt"
	"io"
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

type coldStartFileBackend struct {
	*fileFakeBackend
	hellos atomic.Int32
	misses int32
}

func (b *coldStartFileBackend) Hello(ctx context.Context) (sdk.Hello, error) {
	if b.hellos.Add(1) <= b.misses {
		return sdk.Hello{}, &sdk.TransportError{Err: io.EOF}
	}
	return b.fileFakeBackend.Hello(ctx)
}

func TestV2ColdStartRetriesMissedHelloProbeForAtAndModels(t *testing.T) {
	oldBase := helloProbeRetryBase
	oldSearchDelay := catalogSearchDelay
	helloProbeRetryBase = time.Millisecond
	catalogSearchDelay = 0
	t.Cleanup(func() {
		helloProbeRetryBase = oldBase
		catalogSearchDelay = oldSearchDelay
	})

	base := newFakeBackend()
	fb := &coldStartFileBackend{
		fileFakeBackend: &fileFakeBackend{
			fakeBackend: base,
			caps: map[string]uint64{
				"workspaceFiles": sdk.WorkspaceFileProjectPathsVersion,
				"modelCatalog":   sdk.ModelCatalogDraftVersion,
			},
			scope: sdk.WorkspaceFileScope{Workspace: true},
			list: func(_ context.Context, target sdk.WorkspaceFileTarget, root, dir string, _ int, _ string) (sdk.WorkspaceFilePage, error) {
				if target != (sdk.WorkspaceFileTarget{CWD: "/workspace"}) || root != "workspace" || dir != "" {
					t.Errorf("unexpected prospective list: target=%+v root=%q dir=%q", target, root, dir)
				}
				return sdk.WorkspaceFilePage{Entries: []sdk.WorkspaceFileEntry{{Name: "README.md"}}}, nil
			},
		},
		misses: 1,
	}

	m := New(context.Background(), fb, Options{
		CWD:            "/workspace",
		WorkspaceLocal: true,
		ReducedMotion:  true,
		NoSaveTheme:    true,
		Fills:          FillOff,
	})
	t.Cleanup(m.Close)
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

	// Startup Hello misses the cold backend: schedule one retry and enable nothing.
	_, retryCmd := m.Update(m.startHelloProbe()())
	scheduled := m.helloProbe.retry
	if retryCmd == nil || scheduled == 0 || m.helloProbe.pending || m.helloProbe.known ||
		m.threadView.fileAvailable("") || m.fileScope.generation != 0 {
		t.Fatalf("missed probe should schedule one retry and enable nothing: %+v", m.helloProbe)
	}

	// Retry fires and negotiates workspaceFiles:3 + modelCatalog:3.
	_, probeCmd := m.Update(retryCmd())
	if probeCmd == nil || !m.helloProbe.pending {
		t.Fatal("scheduled retry did not start a second Hello probe")
	}
	_, afterHello := m.Update(probeCmd())
	if fb.hellos.Load() != 2 || !m.helloProbe.known || m.helloProbe.pending || m.helloProbe.retry != 0 {
		t.Fatalf("second probe not applied: hellos=%d state=%+v", fb.hellos.Load(), m.helloProbe)
	}
	if m.fileScope.target != (sdk.WorkspaceFileTarget{CWD: "/workspace"}) {
		t.Fatalf("expected prospective file scope target after retried Hello, got %+v", m.fileScope)
	}

	// Deliver scope reply from afterHello batch.
	if afterHello != nil {
		var scopeMsg fileScopeMsg
		var findScope func(tea.Cmd)
		findScope = func(c tea.Cmd) {
			if c == nil {
				return
			}
			msg := c()
			if batch, ok := msg.(tea.BatchMsg); ok {
				for _, sub := range batch {
					findScope(sub)
				}
				return
			}
			if sm, ok := msg.(fileScopeMsg); ok {
				scopeMsg = sm
			}
		}
		findScope(afterHello)
		m.Update(scopeMsg)
	}

	// @ file picker now works before starting a thread.
	_, listCmd := m.Update(tea.KeyPressMsg{Code: '@', Text: "@"})
	runFilePageCmd(t, m, listCmd)
	checkFileChoices(t, m, "README.md")
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m.threadView.ClearComposer()

	// /models also works before starting a thread without creating one.
	_, modelCmd := m.Update(SlashCommandMsg{Command: "/models", Raw: "/models"})
	runCatalogCmd(t, m, modelCmd)
	if m.Overlay() != OverlayModelPicker || m.overlay.catalogErr != "" || m.overlay.catalog == nil || len(m.overlay.catalog.Models) == 0 {
		t.Fatalf("expected draft model picker loaded after retried Hello: overlay=%v err=%q", m.Overlay(), m.overlay.catalogErr)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.store.ActiveThreadID.Valid() || len(base.createdCWDs) != 0 {
		t.Fatal("enabling @ and /models created a thread")
	}

	// Once capabilities are known, intro/directory/stale retries must not probe again.
	latest := m.helloProbe.latest
	m.Update(helloProbeRetryMsg(scheduled))
	m.Update(introMsg{token: m.introFeed.token, update: sdk.IntroUpdate{Report: sdk.IntroReport{}}})
	m.Update(dirLoadedMsg{seq: m.dirSeq})
	if m.retryHelloProbe() != nil || m.helloProbe.latest != latest || fb.hellos.Load() != 2 {
		t.Fatalf("unexpected extra Hello probe after capabilities became known: hellos=%d state=%+v", fb.hellos.Load(), m.helloProbe)
	}
}

func TestV2ColdStartHelloProbeRetriesImmediatelyOnIntroAndBackoffIsCapped(t *testing.T) {
	want := []time.Duration{
		250 * time.Millisecond,
		500 * time.Millisecond,
		time.Second,
		2 * time.Second,
		4 * time.Second,
		4 * time.Second,
	}
	for i, exp := range want {
		if got := helloProbeRetryDelay(i); got != exp {
			t.Fatalf("helloProbeRetryDelay(%d) = %v, want %v", i, got, exp)
		}
	}
	if got := helloProbeRetryDelay(1 << 20); got != helloProbeRetryMax {
		t.Fatalf("helloProbeRetryDelay(large) = %v, want %v", got, helloProbeRetryMax)
	}

	base := newFakeBackend()
	fb := &coldStartFileBackend{
		fileFakeBackend: &fileFakeBackend{
			fakeBackend: base,
			caps: map[string]uint64{
				"workspaceFiles": sdk.WorkspaceFileProjectPathsVersion,
				"modelCatalog":   sdk.ModelCatalogDraftVersion,
			},
			scope: sdk.WorkspaceFileScope{Workspace: true},
		},
		misses: 1,
	}
	m := New(context.Background(), fb, Options{
		CWD:            "/workspace",
		WorkspaceLocal: true,
		ReducedMotion:  true,
		NoSaveTheme:    true,
		Fills:          FillOff,
	})
	t.Cleanup(m.Close)
	m.introFeed.token = 7

	// First startup probe misses.
	m.Update(m.startHelloProbe()())
	if m.helloProbe.retry == 0 || m.helloProbe.failures != 1 {
		t.Fatalf("expected scheduled retry after first miss: %+v", m.helloProbe)
	}

	// A successful intro update proves reachability and probes immediately,
	// superseding the scheduled backoff retry with at most one probe in flight.
	_, cmd := m.Update(introMsg{token: 7, update: sdk.IntroUpdate{Report: sdk.IntroReport{}}})
	if cmd == nil || !m.helloProbe.pending || m.helloProbe.retry != 0 {
		t.Fatalf("intro update did not trigger immediate Hello probe: %+v", m.helloProbe)
	}
	inFlight := m.helloProbe.latest
	m.Update(introMsg{token: 7, update: sdk.IntroUpdate{Report: sdk.IntroReport{}}})
	if m.helloProbe.latest != inFlight {
		t.Fatal("started a second Hello probe while one was already in flight")
	}
}

func TestV2HelloProbeUsesSnapshotEpochAndRejectsStaleReply(t *testing.T) {
	fb := newFakeBackend()
	m := New(t.Context(), fb, Options{CWD: "/workspace", NoSaveTheme: true, ReducedMotion: true, Fills: FillOff})
	defer m.Close()
	m.store.SetActiveThread("1")
	m.threadFeed.token = 7
	m.Update(helloMsg{hello: sdk.Hello{Version: 1, Epoch: "e1", Capabilities: map[string]uint64{
		"modelCatalog": sdk.ModelCatalogSearchVersion,
	}}})

	// A delayed probe from e1 is still in flight when a recovered snapshot
	// arrives from e2. The error that preceded this snapshot may have been
	// coalesced away by sdk.Watch, so the epoch must invalidate the old probe.
	m.startHelloProbe()
	staleToken := m.helloProbe.latest
	staleReply := helloMsg{token: staleToken, hello: sdk.Hello{Version: 1, Epoch: "e1", Capabilities: map[string]uint64{
		"modelCatalog": sdk.ModelCatalogSearchVersion,
	}}}
	m.Update(threadStateMsg{token: 7, threadID: "1", update: sdk.StateUpdate{Snapshot: sdk.Snapshot{
		Epoch: "e2",
		Rev:   1,
		State: sdk.State{Thread: sdk.Thread{ID: "1"}},
	}}})
	if !m.helloProbe.pending || m.helloProbe.latest == staleToken || m.helloProbe.epoch != "e2" {
		t.Fatalf("epoch change did not start a fresh probe: %+v", m.helloProbe)
	}
	m.Update(staleReply)
	if m.helloProbe.known || m.store.Capabilities["modelCatalog"] != sdk.ModelCatalogSearchVersion {
		t.Fatalf("stale e1 reply certified e2 capabilities: probe=%+v caps=%+v", m.helloProbe, m.store.Capabilities)
	}

	// Even the replacement probe's current token must not certify capabilities
	// from the old shared command session.
	_, retry := m.Update(helloMsg{token: m.helloProbe.latest, hello: sdk.Hello{Version: 1, Epoch: "e1", Capabilities: map[string]uint64{
		"modelCatalog": sdk.ModelCatalogDraftVersion,
	}}})
	if retry == nil || m.helloProbe.pending || m.helloProbe.known || m.helloProbe.retry == 0 ||
		m.store.Capabilities["modelCatalog"] != sdk.ModelCatalogSearchVersion {
		t.Fatalf("wrong-epoch current reply was accepted: probe=%+v caps=%+v", m.helloProbe, m.store.Capabilities)
	}
	m.Update(helloProbeRetryMsg(m.helloProbe.retry))
	if !m.helloProbe.pending {
		t.Fatalf("wrong-epoch reply did not schedule another probe: %+v", m.helloProbe)
	}

	m.Update(helloMsg{token: m.helloProbe.latest, hello: sdk.Hello{Version: 1, Epoch: "e2", Capabilities: map[string]uint64{
		"modelCatalog": sdk.ModelCatalogDraftVersion,
	}}})
	if !m.helloProbe.known || m.store.Capabilities["modelCatalog"] != sdk.ModelCatalogDraftVersion {
		t.Fatalf("fresh e2 capabilities were not applied: probe=%+v caps=%+v", m.helloProbe, m.store.Capabilities)
	}
}

func TestV2FreshSessionIntroRecoveryInvalidatesHelloProbe(t *testing.T) {
	fb := newFakeBackend()
	m := New(t.Context(), fb, Options{CWD: "/workspace", NoSaveTheme: true, ReducedMotion: true, Fills: FillOff})
	defer m.Close()
	m.introFeed.token = 7
	m.Update(helloMsg{hello: sdk.Hello{Version: 1, Epoch: "e1", Capabilities: map[string]uint64{
		"modelCatalog": sdk.ModelCatalogSearchVersion,
	}}})
	m.startHelloProbe()
	staleReply := helloMsg{token: m.helloProbe.latest, hello: sdk.Hello{Version: 1, Epoch: "e1"}}

	m.Update(introMsg{token: 7, update: sdk.IntroUpdate{Err: io.EOF}})
	if m.helloProbe.known || m.helloProbe.pending {
		t.Fatalf("intro transport loss did not invalidate capabilities: %+v", m.helloProbe)
	}
	m.Update(staleReply)
	if m.helloProbe.known {
		t.Fatal("stale reply restored capabilities after intro transport loss")
	}
	m.Update(introMsg{token: 7, update: sdk.IntroUpdate{Report: sdk.IntroReport{Revision: 2}}})
	if !m.helloProbe.pending {
		t.Fatalf("intro recovery did not start a fresh probe: %+v", m.helloProbe)
	}
	latest := m.helloProbe.latest
	m.Update(introMsg{token: 7, update: sdk.IntroUpdate{Report: sdk.IntroReport{Revision: 3}}})
	if m.helloProbe.latest != latest {
		t.Fatal("intro updates started multiple concurrent recovery probes")
	}
	m.Update(helloMsg{token: latest, hello: sdk.Hello{Version: 1, Epoch: "e2", Capabilities: map[string]uint64{
		"modelCatalog": sdk.ModelCatalogDraftVersion,
	}}})
	if !m.helloProbe.known || m.store.Capabilities["modelCatalog"] != sdk.ModelCatalogDraftVersion {
		t.Fatalf("fresh-session recovery did not apply new capabilities: probe=%+v caps=%+v", m.helloProbe, m.store.Capabilities)
	}
}

func TestV2ApplyDirectoryKeepsLaunchCWDForProspectiveFilePicker(t *testing.T) {
	store := NewStore("/workspace")
	rows := []sdk.ThreadDirectoryRow{
		{ID: "10", Status: "idle", LastMessageMS: 2000, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/workspace"}},
		{ID: "9", Status: "idle", LastMessageMS: 1000, Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: "/workspace/old-subdir"}},
	}
	ws := []*sdk.ThreadWorkspace{
		{ID: "repo:workspace", Name: "workspace"},
		{ID: "repo:workspace", Name: "workspace"},
	}
	store.ApplyDirectory(rows, ws, time.Now())
	if got := store.FocusedWorkspaceCWD(); got != "/workspace" {
		t.Fatalf("FocusedWorkspaceCWD = %q, want %q", got, "/workspace")
	}
}
