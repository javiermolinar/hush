package v2

import (
	"context"
	"image/color"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

type archiveTestBackend struct {
	*fakeBackend
	calls []threadArchiveRequest
	err   error
}

func (b *archiveTestBackend) SetThreadArchived(_ context.Context, id sdk.ID, archived bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, threadArchiveRequest{id: id, archived: archived})
	if b.err != nil {
		return b.err
	}
	for i := range b.threads {
		if b.threads[i].ID == id {
			b.threads[i].Archived = archived
			return nil
		}
	}
	return &sdk.ServerError{Code: "not_found"}
}

func (b *archiveTestBackend) ListThreadDirectory(_ context.Context, opts sdk.ThreadDirectoryOptions) (sdk.ThreadDirectoryPage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var page sdk.ThreadDirectoryPage
	for i, row := range b.threads {
		if opts.IncludeArchived || !row.Archived {
			page.Threads = append(page.Threads, row)
			page.Workspaces = append(page.Workspaces, b.workspaces[i])
		}
	}
	return page, nil
}

func newArchiveTestModel(t *testing.T, archived bool) (*Model, *archiveTestBackend) {
	t.Helper()
	b := &archiveTestBackend{fakeBackend: newFakeBackend()}
	b.threads[0].Archived = archived
	m := New(t.Context(), b, Options{CWD: "/work/waypoint"})
	t.Cleanup(m.Close)
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.Update(helloMsg{hello: sdk.Hello{Version: 1, Capabilities: map[string]uint64{"threadDirectory": sdk.ThreadManagementVersion}}})
	m.store.SetActiveThread("1")
	m.Update(m.loadDirectoryCmd()())
	st := b.states["1"]
	// Use the opening prompt and reply without the local-time tool timestamp.
	st.Window.Entries = []sdk.Entry{b.entries["1"][0], b.entries["1"][2]}
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "test", Rev: 1, State: st}, m.now)
	if archived {
		// The initial visible listing does not contain this thread. Its
		// explicitly watched row carries the archived state.
		m.Update(dirWatchMsg{token: m.dirWatch.token, update: sdk.ThreadDirectoryUpdate{
			Report: sdk.ThreadDirectoryReport{Threads: []sdk.ThreadDirectoryRow{b.threads[0]}},
		}})
	}
	return m, b
}

func openArchiveSlash(t *testing.T, m *Model) {
	t.Helper()
	m.Update(tea.PasteMsg{Content: "/archive"})
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("/archive did not produce an action")
	}
	m.Update(cmd())
}

func archiveVisibleInWorkspace(m *Model, id sdk.ID) bool {
	for _, ws := range m.store.Workspaces {
		if slices.Contains(ws.Threads, id) {
			return true
		}
	}
	return false
}

func TestArchiveThreadCommand(t *testing.T) {
	m, b := newArchiveTestModel(t, false)
	transcript := m.store.Transcript
	openArchiveSlash(t, m)
	if m.Overlay() != OverlayThreadArchive || len(b.calls) != 0 {
		t.Fatal("/archive did not open a confirmation without mutating")
	}
	v := m.View()
	assertFrameGeometry(t, v.Content, 80, 24)
	plain := ansi.Strip(v.Content)
	for _, want := range []string{"Archive thread?", "5-second timeout", "Hide from lists; keep history and files", "↵ Archive thread", "esc back"} {
		if !strings.Contains(plain, want) {
			t.Errorf("missing %q in confirmation", want)
		}
	}
	lines := strings.Split(plain, "\n")
	if row := lines[len(lines)-2]; !strings.Contains(row, "you › Message…") {
		t.Fatalf("confirmation covered composer: %q", row)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if len(b.calls) != 0 || m.Overlay() != OverlayNone {
		t.Fatal("Escape did not cancel the confirmation")
	}

	// The classic leader binding opens the same sheet without clearing a draft.
	m.Update(tea.PasteMsg{Content: "Keep the draft"})
	m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	m.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
	if m.Overlay() != OverlayThreadArchive {
		t.Fatal("Ctrl+X V did not open archive confirmation")
	}
	_ = m.View()
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil || len(b.calls) != 0 {
		t.Fatal("archive was not scheduled off the update loop")
	}
	if _, repeat := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}); repeat != nil {
		t.Fatal("repeated Enter while pending scheduled another write")
	}
	result := cmd()
	if !slices.Equal(b.calls, []threadArchiveRequest{{id: "1", archived: true}}) || m.store.ActiveThreadArchived() {
		t.Fatal("archive should mutate the backend once and update the UI only on its reply")
	}
	_, refresh := m.Update(result)
	if !m.store.ActiveThreadArchived() || archiveVisibleInWorkspace(m, "1") || m.Overlay() != OverlayNone {
		t.Fatal("successful archive did not hide the thread")
	}
	if m.store.ActiveThreadID != "1" || m.store.Transcript != transcript || m.threadView.composer.Value() != "Keep the draft" || len(b.submitted) != 0 {
		t.Fatal("archiving changed the attached thread, transcript or draft, or sent a prompt")
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "Thread archived") {
		t.Fatal("archive success notice was not rendered")
	}
	// Let the full listing arrive as well; the active-thread fallback must
	// not put the archive back in either the rail or the switcher.
	deliverArchiveDirectory(t, m, refresh)
	if archiveVisibleInWorkspace(m, "1") {
		t.Fatal("directory refresh restored an archived thread to the list")
	}
}

func deliverArchiveDirectory(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		t.Fatal("missing directory refresh")
	}
	// Deliver the fresh page independently of the passive watch continuation.
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		msg = batch[len(batch)-1]()
	}
	if _, ok := msg.(dirLoadedMsg); !ok {
		t.Fatalf("expected directory reload, got %T", msg)
	}
	m.Update(msg)
}

func TestUnarchiveThreadOpenedByID(t *testing.T) {
	m, b := newArchiveTestModel(t, true)
	if !m.store.ActiveThreadArchived() || archiveVisibleInWorkspace(m, "1") {
		t.Fatal("explicitly opened archived thread should not be listed")
	}
	// The command palette uses the same action as the slash command.
	m.executeAction("palette")
	m.Update(tea.KeyPressMsg{Code: 'a', Text: "archive"})
	_, pick := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if pick == nil {
		t.Fatal("archive was not discoverable in the palette")
	}
	m.Update(pick())
	if frame := ansi.Strip(m.View().Content); !strings.Contains(frame, "↵ Unarchive thread") {
		t.Fatalf("expected an unarchive confirmation for the attached thread:\n%s", frame)
	}
	_, confirm := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if confirm == nil {
		t.Fatal("unarchive was not scheduled")
	}
	_, refresh := m.Update(confirm())
	if !slices.Equal(b.calls, []threadArchiveRequest{{id: "1", archived: false}}) {
		t.Fatalf("unexpected calls: %+v", b.calls)
	}
	deliverArchiveDirectory(t, m, refresh)
	if m.store.ActiveThreadArchived() || !archiveVisibleInWorkspace(m, "1") || m.store.Notice != "Thread unarchived" {
		t.Fatal("unarchived thread did not return to the directory")
	}
}

func TestArchiveAdmissionGuards(t *testing.T) {
	for _, tc := range []struct {
		name string
		want string
		prep func(*Model)
	}{
		{"running", "Wait for the run", func(m *Model) { m.store.ActiveState.Run = &sdk.Run{TaskID: "42"} }},
		{"compacting", "Wait for the run", func(m *Model) { m.store.ActiveState.Compactions = []sdk.Compaction{{}} }},
		{"target changed", "Thread changed", func(m *Model) { m.store.SetActiveThread("2") }},
		{"archive state changed", "Thread changed", func(m *Model) { m.store.Threads["1"].Archived = true }},
		{"too narrow", "Enlarge to confirm", func(m *Model) { m.Update(tea.WindowSizeMsg{Width: 30, Height: 24}) }},
		{"too short", "Enlarge to confirm", func(m *Model) { m.Update(tea.WindowSizeMsg{Width: 80, Height: 8}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, b := newArchiveTestModel(t, false)
			openArchiveSlash(t, m)
			_ = m.View()
			tc.prep(m)
			if _, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}); cmd != nil {
				t.Fatal("Enter should not issue a request after the target, activity or size changes")
			}
			frame := ansi.Strip(m.View().Content)
			assertFrameGeometry(t, frame, m.width, m.height)
			if !strings.Contains(frame, tc.want) || strings.Contains(frame, "↵ Archive thread") || len(b.calls) != 0 {
				t.Fatalf("confirmation was not blocked:\n%s", frame)
			}
		})
	}
}

func TestArchiveReplyAfterSwitch(t *testing.T) {
	m, b := newArchiveTestModel(t, false)
	openArchiveSlash(t, m)
	_ = m.View()
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("archive was not scheduled")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m.Update(SwitchThreadMsg{ThreadID: "2"})
	lease := m.dirWatch.token
	m.Update(cmd())
	if !slices.Equal(b.calls, []threadArchiveRequest{{id: "1", archived: true}}) || m.store.ActiveThreadID != "2" || m.store.Notice != "" {
		t.Fatal("archive was not scoped to the original thread")
	}
	// An older directory watch update must not revive the archived row.
	m.Update(dirWatchMsg{token: lease, update: sdk.ThreadDirectoryUpdate{
		Report: sdk.ThreadDirectoryReport{Threads: []sdk.ThreadDirectoryRow{{ID: "1"}}},
	}})
	if archiveVisibleInWorkspace(m, "1") || !m.store.Threads["1"].Archived || !archiveVisibleInWorkspace(m, "2") {
		t.Fatal("archive changed the wrong directory state")
	}
}

func TestArchiveBackendRejectionKeepsThreadVisible(t *testing.T) {
	m, b := newArchiveTestModel(t, false)
	b.err = &sdk.ServerError{Code: "busy"} // a run started after the client snapshot
	openArchiveSlash(t, m)
	_ = m.View()
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("archive was not scheduled")
	}
	m.Update(cmd())
	if !archiveVisibleInWorkspace(m, "1") || m.store.ActiveThreadArchived() {
		t.Fatal("backend rejection was applied as a successful archive")
	}
	if frame := ansi.Strip(m.View().Content); !strings.Contains(frame, "Wait for the run or compaction") {
		t.Fatalf("missing backend rejection notice:\n%s", frame)
	}
}

func TestArchiveConfirmationWidthSweepAndModalSurface(t *testing.T) {
	m, _ := newArchiveTestModel(t, false)
	m.palette.TrueColor = true
	m.palette.Background = color.NRGBA{R: 0x16, G: 0x18, B: 0x20, A: 0xff}
	m.palette.Foreground = color.NRGBA{R: 0xe6, G: 0xe9, B: 0xf2, A: 0xff}
	m.palette.Refresh(m.activeTheme, theme.FillOn)
	openArchiveSlash(t, m)

	const wantDetail = "Hide from lists; keep history and files"
	const wantBtn = "↵ Archive thread"

	for _, w := range []int{24, 36, 44, 45, 46, 47, 48, 49, 50, 60, 80, 140} {
		for _, h := range []int{10, 14, 18, 24} {
			m.Update(tea.WindowSizeMsg{Width: w, Height: h})
			v := m.View()
			assertFrameGeometry(t, v.Content, w, h)
			if v.Cursor != nil {
				t.Fatalf("%dx%d: hardware cursor must be hidden while archive modal is open", w, h)
			}
			plain := ansi.Strip(v.Content)
			if m.overlay.archiveVisible {
				if !strings.Contains(plain, wantDetail) || !strings.Contains(plain, wantBtn) {
					t.Fatalf("%dx%d: archiveVisible=true while consequence or confirm button is truncated:\n%s", w, h, plain)
				}
			}
		}
	}

	// Verify fill-on modal surface uses ChromeInk with no unpainted gaps after inner \x1b[m resets.
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	modal := m.overlay.renderArchiveModal(m.store, &m.palette, 80, 18)
	ink := m.palette.ChromeInk
	if ink == "" {
		t.Fatal("expected non-empty ChromeInk under FillOn truecolor")
	}
	for i, line := range strings.Split(modal, "\n") {
		if !strings.HasPrefix(line, ink) {
			t.Errorf("modal line %d missing ChromeInk prefix", i)
		}
		if strings.Contains(line, "\x1b[m") && !strings.Contains(line, "\x1b[m"+ink) {
			t.Errorf("modal line %d dropped background fill after reset: %q", i, line)
		}
	}
}
