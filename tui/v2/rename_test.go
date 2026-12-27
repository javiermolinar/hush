package v2

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/text"
)

type renameCall struct {
	id    sdk.ID
	title string
}

type renameTestBackend struct {
	*fakeBackend
	calls []renameCall
	err   error
}

func (b *renameTestBackend) RenameThread(_ context.Context, id sdk.ID, title string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, renameCall{id: id, title: title})
	if b.err != nil {
		return "", b.err
	}
	normalized := sanitizeThreadTitle(title)
	for i := range b.threads {
		if b.threads[i].ID == id {
			b.threads[i].Title = normalized
			return normalized, nil
		}
	}
	return "", &sdk.ServerError{Code: "not_found"}
}

func newRenameTestModel(t *testing.T, width, height int, introVersion uint64) (*Model, *renameTestBackend) {
	t.Helper()
	b := &renameTestBackend{fakeBackend: newFakeBackend()}
	m := New(t.Context(), b, Options{CWD: "/work/waypoint"})
	t.Cleanup(m.Close)
	m.Update(tea.WindowSizeMsg{Width: width, Height: height})
	caps := map[string]uint64{
		"threadDirectory": sdk.ThreadManagementVersion,
		"threadWorkspace": sdk.ThreadWorkspaceSearchVersion,
	}
	if introVersion > 0 {
		caps["intro"] = introVersion
	}
	m.Update(helloMsg{hello: sdk.Hello{Version: 1, Capabilities: caps}})
	m.store.SetActiveThread("1")
	m.Update(m.loadDirectoryCmd()())
	return m, b
}

func pressRune(m *Model, r rune) tea.Cmd {
	_, cmd := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	return cmd
}

func pressText(m *Model, s string) {
	for _, r := range s {
		pressRune(m, r)
	}
}

func runBatchCmd(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	if msg == nil {
		return
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			runBatchCmd(m, sub)
		}
		return
	}
	_, next := m.Update(msg)
	if next != nil {
		follow := next()
		if _, ok := follow.(threadRenameResultMsg); ok {
			m.Update(follow)
		}
	}
}

func TestRailInlineRenameFlow(t *testing.T) {
	m, b := newRenameTestModel(t, 140, 32, sdk.IntroActionsVersion)

	// Focus rail onto active thread "1" under its expanded workspace.
	m.setFocus(FocusRail)
	m.rail.FocusActiveThread("1")
	if got := m.rail.FocusedThreadKey("1"); got != "th:1" {
		t.Fatalf("focused row key = %q, want %q", got, "th:1")
	}

	// Press 'r' to start inline editing with the existing title prefilled.
	pressRune(m, 'r')
	if !m.rail.IsRenaming() {
		t.Fatal("expected rail to enter inline rename mode on 'r'")
	}
	if got := m.rail.RenameText(); got != "5-second timeout" {
		t.Fatalf("initial rename text = %q, want %q", got, "5-second timeout")
	}

	// Frame renders the inline row, footer hint, exact geometry, and hardware cursor.
	view := m.View()
	lines := strings.Split(ansi.Strip(view.Content), "\n")
	if len(lines) != 32 {
		t.Fatalf("rendered rows = %d, want 32", len(lines))
	}
	for y, line := range lines {
		if w := text.Width(line); w != 140 {
			t.Fatalf("row %d width = %d, want 140: %q", y, w, line)
		}
	}
	if !strings.Contains(ansi.Strip(view.Content), "↵ save · esc cancel") {
		t.Fatalf("expected rename footer hint in rail:\n%s", ansi.Strip(view.Content))
	}
	if view.Cursor == nil {
		t.Fatal("expected hardware cursor positioned inside inline rename row")
	}
	if view.Cursor.Position.X < 5 || view.Cursor.Position.X >= m.railWidth() {
		t.Fatalf("cursor X = %d out of rail bounds [5, %d)", view.Cursor.Position.X, m.railWidth())
	}
	wantY := m.lastTopH + m.rail.renameRowY
	if view.Cursor.Position.Y != wantY || !strings.Contains(lines[wantY], "▎  › ") {
		t.Fatalf("cursor Y = %d, want %d (row=%q)", view.Cursor.Position.Y, wantY, lines[wantY])
	}

	// Tab while renaming must not insert a space or exit rename mode.
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Text: "\t"})
	if !m.rail.IsRenaming() || m.rail.RenameText() != "5-second timeout" {
		t.Fatalf("Tab during rename altered state: active=%t text=%q", m.rail.IsRenaming(), m.rail.RenameText())
	}

	// Global shortcuts like ctrl+w / ctrl+n must edit text (not dismiss open / create thread).
	m.Update(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	if got := m.rail.RenameText(); got != "" {
		t.Fatalf("after ctrl+u text = %q, want empty", got)
	}
	pressText(m, "Fix login bug")
	m.Update(tea.KeyPressMsg{Code: 'w', Mod: tea.ModCtrl})
	if got := m.rail.RenameText(); got != "Fix login " {
		t.Fatalf("after ctrl+w text = %q, want %q", got, "Fix login ")
	}
	if !m.rail.IsRenaming() {
		t.Fatal("ctrl+w must not leave inline rename mode")
	}
	pressText(m, "flow")
	if got := m.rail.RenameText(); got != "Fix login flow" {
		t.Fatalf("rename text = %q, want %q", got, "Fix login flow")
	}

	// Enter commits the rename and stays focused in the rail.
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.rail.IsRenaming() {
		t.Fatal("expected Enter to leave inline rename mode")
	}
	if m.Focus() != FocusRail {
		t.Fatalf("expected focus to stay in FocusRail after rail-initiated rename, got %v", m.Focus())
	}
	if cmd == nil {
		t.Fatal("expected backend rename command")
	}
	m.Update(cmd())

	if len(b.calls) != 1 || b.calls[0] != (renameCall{id: "1", title: "Fix login flow"}) {
		t.Fatalf("backend rename calls = %+v, want [{1 Fix login flow}]", b.calls)
	}
	if got := m.store.Threads["1"].Title; got != "Fix login flow" {
		t.Fatalf("store thread title = %q, want %q", got, "Fix login flow")
	}
	if got := m.store.ActiveThreadTitle(); got != "Fix login flow" {
		t.Fatalf("active thread title = %q, want %q", got, "Fix login flow")
	}
	if m.store.Notice != "Thread renamed" {
		t.Fatalf("notice = %q, want %q", m.store.Notice, "Thread renamed")
	}
}

func TestRailInlineRenameOpenRowAndCancel(t *testing.T) {
	m, b := newRenameTestModel(t, 140, 32, sdk.IntroActionsVersion)

	m.setFocus(FocusRail)
	m.rail.FocusByKey("open:1")
	if got := m.rail.FocusedThreadKey("1"); got != "open:1" {
		t.Fatalf("focused row key = %q, want %q", got, "open:1")
	}

	// Start rename on the `open` row and verify only that row shows the inline prompt.
	pressRune(m, 'r')
	if !m.rail.IsRenaming() {
		t.Fatal("expected inline rename on open row")
	}
	railLines := m.rail.ViewLines(m.store, &m.palette, m.railWidth(), 30, true, false, m.now)
	promptRows := 0
	for _, line := range railLines {
		if strings.Contains(ansi.Strip(line), "▎  › ") {
			promptRows++
		}
	}
	if promptRows != 1 {
		t.Fatalf("expected exactly 1 inline edit row (open:1 only), got %d:\n%s", promptRows, strings.Join(railLines, "\n"))
	}

	// Edit then cancel with Esc -> no backend call and original title preserved.
	pressText(m, " draft")
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.rail.IsRenaming() {
		t.Fatal("Esc did not cancel inline rename")
	}
	if len(b.calls) != 0 {
		t.Fatalf("expected no backend calls on Esc, got %+v", b.calls)
	}
	if got := m.store.Threads["1"].Title; got != "5-second timeout" {
		t.Fatalf("title changed after cancel: %q", got)
	}

	// Start again on open:1, paste multiline text, save -> updates both open and workspace rows.
	pressRune(m, 'r')
	m.Update(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	m.Update(tea.PasteMsg{Content: "  Ship\ninline\trename  "})
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected rename command after paste + enter")
	}
	m.Update(cmd())
	if len(b.calls) != 1 || b.calls[0].title != "Ship inline rename" {
		t.Fatalf("backend calls = %+v, want sanitized title", b.calls)
	}
	if got := m.store.DisplayTitle("1"); got != "Ship inline rename" {
		t.Fatalf("DisplayTitle = %q, want %q", got, "Ship inline rename")
	}
}

func TestRailInlineRenameEmptyAndUnchanged(t *testing.T) {
	m, b := newRenameTestModel(t, 140, 32, sdk.IntroActionsVersion)
	m.setFocus(FocusRail)
	m.rail.FocusActiveThread("1")

	// Enter without changes closes cleanly without RPC.
	pressRune(m, 'r')
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.rail.IsRenaming() {
		t.Fatal("expected unchanged Enter to exit inline rename")
	}
	if cmd != nil || len(b.calls) != 0 {
		t.Fatalf("expected no RPC for unchanged title, cmd=%v calls=%+v", cmd, b.calls)
	}

	// Clearing everything and pressing Enter keeps editing open and warns.
	pressRune(m, 'r')
	m.Update(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	pressText(m, "   ")
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.rail.IsRenaming() {
		t.Fatal("expected empty Enter to keep inline rename open")
	}
	if cmd != nil || len(b.calls) != 0 {
		t.Fatalf("expected no RPC for empty title, cmd=%v calls=%+v", cmd, b.calls)
	}
	if !strings.Contains(m.store.Notice, "cannot be empty") {
		t.Fatalf("notice = %q, want empty title warning", m.store.Notice)
	}

	// Ctrl+C cancels inline rename without quitting.
	_, quitCmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if m.rail.IsRenaming() {
		t.Fatal("Ctrl+C did not cancel inline rename")
	}
	if quitCmd != nil {
		t.Fatal("Ctrl+C during inline rename must not quit the app")
	}
}

func TestRailInlineRenameLongScrollAndUntitled(t *testing.T) {
	m, b := newRenameTestModel(t, 140, 32, sdk.IntroActionsVersion)
	m.store.Threads["1"].Title = ""
	m.rail.Sync(m.store)
	m.setFocus(FocusRail)
	m.rail.FocusActiveThread("1")

	// Untitled thread starts empty with "Rename…" placeholder, not "waypoint #1".
	pressRune(m, 'r')
	if got := m.rail.RenameText(); got != "" {
		t.Fatalf("untitled thread rename initial = %q, want empty", got)
	}
	railView := ansi.Strip(strings.Join(m.rail.ViewLines(m.store, &m.palette, m.railWidth(), 30, true, false, m.now), "\n"))
	if !strings.Contains(railView, "Rename…") {
		t.Fatalf("expected Rename… placeholder for empty buffer:\n%s", railView)
	}

	// Type a long title with wide Unicode characters; rail line widths stay exact.
	longTitle := "Investigate 日本語 sidebar horizontal scrolling with a very long thread name that exceeds rail width"
	m.Update(tea.PasteMsg{Content: longTitle})
	lines := m.rail.ViewLines(m.store, &m.palette, m.railWidth(), 30, true, false, m.now)
	for i, line := range lines {
		if w := text.Width(line); w != m.railWidth() {
			t.Fatalf("rail line %d width = %d, want %d: %q", i, w, m.railWidth(), ansi.Strip(line))
		}
	}
	// Move left to beginning and verify cursor stays within bounds.
	m.Update(tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl})
	_ = m.rail.ViewLines(m.store, &m.palette, m.railWidth(), 30, true, false, m.now)
	cur := m.rail.RenameCursor(1)
	if cur == nil || cur.Position.X != 5 {
		t.Fatalf("cursor at home = %+v, want X=5", cur)
	}

	// Exceeding maxThreadTitleRunes is capped at exactly 96 runes.
	if n := len([]rune(m.rail.RenameText())); n != maxThreadTitleRunes {
		t.Fatalf("buffer rune length = %d, want %d", n, maxThreadTitleRunes)
	}

	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected rename cmd")
	}
	m.Update(cmd())
	if len(b.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(b.calls))
	}
}

func TestLeaderProgressiveDisclosureAndSidebarFlow(t *testing.T) {
	m, b := newRenameTestModel(t, 90, 28, sdk.IntroActionsVersion) // Narrow mode: opens drawer!

	// Type a draft in the composer; Tab does not leave the composer while non-empty.
	m.Update(tea.PasteMsg{Content: "Draft in progress"})
	if got := m.threadView.composer.Value(); got != "Draft in progress" {
		t.Fatalf("composer value = %q", got)
	}

	// Step 1: Ctrl+X opens the progressive-disclosure leader strip (hiding cursor).
	m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	view := m.View()
	plain := ansi.Strip(view.Content)
	lines := strings.Split(plain, "\n")
	if len(lines) != 28 {
		t.Fatalf("leader view rows = %d, want 28", len(lines))
	}
	for y, line := range lines {
		if w := text.Width(line); w != 90 {
			t.Fatalf("leader row %d width = %d, want 90: %q", y, w, line)
		}
	}
	if !strings.Contains(plain, "ctrl+x") || !strings.Contains(plain, "b sidebar") || !strings.Contains(plain, "i more…") {
		t.Fatalf("expected Ctrl+X leader strip with 'b sidebar':\n%s", plain)
	}
	if view.Cursor != nil {
		t.Fatalf("expected hidden cursor during leader strip, got %+v", view.Cursor)
	}

	// Step 1b: Ctrl+X i discloses sub-chords, and Esc cancels cleanly.
	pressRune(m, 'i')
	subPlain := ansi.Strip(m.View().Content)
	if !strings.Contains(subPlain, "ctrl+x i") || !strings.Contains(subPlain, "n plans") || !strings.Contains(subPlain, "d diff") {
		t.Fatalf("expected Ctrl+X i sub-chords:\n%s", subPlain)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.leaderPending != "" {
		t.Fatalf("expected Esc to clear leaderPending, got %q", m.leaderPending)
	}

	// Step 2: Ctrl+X b focuses the sidebar on the active thread even with a non-empty draft,
	// and Step 3: pressing r renames it inline!
	m.store.ExpandedWorkspaceID = ""
	m.store.ExpandedWorkspaceCollapsed = true
	m.rail.Sync(m.store)

	m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	pressRune(m, 'b')
	if m.Focus() != FocusRail {
		t.Fatalf("expected FocusRail after Ctrl+X b, got %v", m.Focus())
	}
	if got := m.rail.FocusedThreadKey("1"); got != "th:1" {
		t.Fatalf("expected active thread focused in rail after Ctrl+X b, got %q", got)
	}

	pressRune(m, 'r')
	if !m.rail.IsRenaming() {
		t.Fatal("expected Ctrl+X b r to start inline rename")
	}
	m.Update(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	pressText(m, "Drawer title")
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	runBatchCmd(m, cmd)
	if len(b.calls) != 1 || b.calls[0].title != "Drawer title" {
		t.Fatalf("backend rename calls = %+v", b.calls)
	}
	if got := m.store.Threads["1"].Title; got != "Drawer title" {
		t.Fatalf("title after rename = %q, want %q", got, "Drawer title")
	}

	// Pressing Tab inside the rail returns to the composer with the draft preserved.
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.Focus() != FocusComposer {
		t.Fatalf("expected Tab in rail to return to FocusComposer, got %v", m.Focus())
	}
	if got := m.threadView.composer.Value(); got != "Draft in progress" {
		t.Fatalf("composer draft lost after Ctrl+X b r + Tab: %q", got)
	}
}

func TestRailContextSensitiveFooterHints(t *testing.T) {
	m, _ := newRenameTestModel(t, 140, 32, sdk.IntroActionsVersion)
	m.setFocus(FocusRail)

	footerFor := func(key string) string {
		m.rail.FocusByKey(key)
		lines := m.rail.ViewLines(m.store, &m.palette, m.railWidth(), 30, true, false, m.now)
		return ansi.Strip(lines[len(lines)-1])
	}

	// Workspace thread row shows r rename (and never x close).
	thFooter := footerFor("th:1")
	if !strings.Contains(thFooter, "r rename") || strings.Contains(thFooter, "x close") {
		t.Fatalf("workspace thread footer = %q, want 'r rename' without 'x close'", thFooter)
	}

	// Open thread row shows both r rename and x close (and updates via fast cursor cache path).
	openFooter := footerFor("open:1")
	if !strings.Contains(openFooter, "r rename") || !strings.Contains(openFooter, "x close") {
		t.Fatalf("open row footer = %q, want 'r rename' and 'x close'", openFooter)
	}

	// Workspace row shows fold + new (no r rename, no x close).
	wsID := m.store.Threads["1"].WorkspaceID
	wsFooter := footerFor("ws:" + wsID)
	if !strings.Contains(wsFooter, "fold") || !strings.Contains(wsFooter, "+ new") || strings.Contains(wsFooter, "r rename") {
		t.Fatalf("workspace row footer = %q, want fold/+ new without r rename", wsFooter)
	}
}

func TestRailRenameUnavailableAndBackendErrors(t *testing.T) {
	// Without intro v2 capability, pressing r does not enter edit mode.
	mLegacy, _ := newRenameTestModel(t, 140, 32, sdk.IntroVersion)
	mLegacy.setFocus(FocusRail)
	mLegacy.rail.FocusActiveThread("1")
	pressRune(mLegacy, 'r')
	if mLegacy.rail.IsRenaming() {
		t.Fatal("should not enter rename mode without intro v2")
	}
	if !strings.Contains(mLegacy.store.Notice, "unavailable") {
		t.Fatalf("notice = %q, want unavailable warning", mLegacy.store.Notice)
	}

	// Backend errors surface clear notices and release renamePending.
	m, b := newRenameTestModel(t, 140, 32, sdk.IntroActionsVersion)
	b.err = &sdk.ServerError{Code: "not_found"}
	m.setFocus(FocusRail)
	m.rail.FocusActiveThread("1")
	pressRune(m, 'r')
	pressText(m, " v2")
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected rename command")
	}
	m.Update(cmd())
	if m.renamePending.Valid() {
		t.Fatal("renamePending should be cleared after failure")
	}
	if !strings.Contains(m.store.Notice, "no longer available") {
		t.Fatalf("error notice = %q, want not_found message", m.store.Notice)
	}
	if got := m.store.Threads["1"].Title; got != "5-second timeout" {
		t.Fatalf("failed rename should not overwrite local title, got %q", got)
	}

	// Pending rename blocks starting a second rename until settled.
	b.err = nil
	pressRune(m, 'r')
	pressText(m, " pending")
	_, pendingCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if pendingCmd == nil || !m.renamePending.Valid() {
		t.Fatal("expected pending rename in flight")
	}
	pressRune(m, 'r')
	if m.rail.IsRenaming() || !strings.Contains(m.store.Notice, "Wait for the pending rename") {
		t.Fatalf("expected second rename blocked while pending: active=%t notice=%q", m.rail.IsRenaming(), m.store.Notice)
	}
	m.Update(pendingCmd())

	// Indeterminate transport error reports unknown outcome and triggers directory reload.
	b.err = &sdk.TransportError{Indeterminate: true}
	pressRune(m, 'r')
	pressText(m, " retry")
	_, indetCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if indetCmd == nil {
		t.Fatal("expected rename cmd")
	}
	_, reloadCmd := m.Update(indetCmd())
	if !strings.Contains(m.store.Notice, "outcome unknown") {
		t.Fatalf("notice = %q, want outcome unknown", m.store.Notice)
	}
	if reloadCmd == nil {
		t.Fatal("expected directory reload cmd after indeterminate transport error")
	}
}

func TestRenameWindowBackspacePullsScrollBack(t *testing.T) {
	// 50-rune title at avail=20 starts scrolled to 31; backspacing from the end
	// must pull scroll left so the visible field never goes empty while text remains.
	buf := []rune(strings.Repeat("a", 50))
	const avail = 20
	scroll := 0
	start, end, _ := renameWindow(buf, len(buf), scroll, avail)
	scroll = start
	if scroll == 0 || end != len(buf) {
		t.Fatalf("initial window = [%d:%d], want scrolled to end", start, end)
	}
	for len(buf) > 1 {
		buf = buf[:len(buf)-1]
		start, end, cursorCell := renameWindow(buf, len(buf), scroll, avail)
		scroll = start
		vis := string(buf[start:end])
		if vis == "" {
			t.Fatalf("visible slice became empty with %d runes left (scroll=%d)", len(buf), scroll)
		}
		if len(buf) >= avail-1 && text.Width(vis) < avail-1 {
			t.Fatalf("visible slice %q (width %d) underfilled with %d runes left (scroll=%d)", vis, text.Width(vis), len(buf), scroll)
		}
		if cursorCell < 0 || cursorCell >= avail {
			t.Fatalf("cursorCell = %d out of [0, %d)", cursorCell, avail)
		}
	}
}

func TestRailRenameMouseClickWheelAndRefresh(t *testing.T) {
	m, b := newRenameTestModel(t, 80, 24, sdk.IntroActionsVersion)
	// Narrow 80x24 with fills off and fills on: frame geometry stays exact.
	for _, fills := range []FillMode{FillOff, FillOn} {
		m.fills = fills
		m.palette.Refresh(m.activeTheme, fills)
		m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
		assertFrameGeometry(t, m.View().Content, 80, 24)
		pressRune(m, 'b')
		pressRune(m, 'r')
		assertFrameGeometry(t, m.View().Content, 80, 24)

		// Mouse wheel over rail while renaming does not scroll away or cancel.
		m.Update(tea.MouseWheelMsg{X: 3, Y: m.lastTopH + 2, Button: tea.MouseWheelDown})
		if !m.rail.IsRenaming() {
			t.Fatalf("fills=%s: wheel should not cancel inline rename", fills)
		}

		// Clicking directly on the editing row keeps inline rename open.
		clickY := m.lastTopH + m.rail.renameRowY
		m.Update(tea.MouseClickMsg{X: 6, Y: clickY, Button: tea.MouseLeft})
		if !m.rail.IsRenaming() {
			t.Fatalf("fills=%s: click on editing row should keep inline rename active", fills)
		}

		// Clicking outside cancels inline rename cleanly.
		m.Update(tea.MouseClickMsg{X: 40, Y: m.lastTopH + 3, Button: tea.MouseLeft})
		if m.rail.IsRenaming() {
			t.Fatalf("fills=%s: click outside should cancel inline rename", fills)
		}
	}

	// Background directory refresh: if edited workspace row disappears (e.g. collapsed)
	// while the thread is still in `open`, rename re-attaches to `open:1`.
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 32})
	m.setFocus(FocusRail)
	m.rail.FocusByKey("th:1")
	pressRune(m, 'r')
	pressText(m, " edited")
	m.store.ExpandedWorkspaceID = ""
	m.store.ExpandedWorkspaceCollapsed = true
	m.rail.SyncPreserveScroll(m.store)
	if !m.rail.IsRenaming() || m.rail.renameKey != "open:1" || m.rail.RenameText() != "5-second timeout edited" {
		t.Fatalf("expected rename to re-attach to open:1, got active=%t key=%q text=%q", m.rail.IsRenaming(), m.rail.renameKey, m.rail.RenameText())
	}

	// If thread disappears completely (archived externally), rename cancels with a notice.
	m.store.setThreadArchived(m.store.Threads["1"], true)
	m.rail.SyncPreserveScroll(m.store)
	if m.rail.IsRenaming() {
		t.Fatal("expected rename to cancel when thread disappears from rail")
	}
	if !strings.Contains(m.store.Notice, "Rename cancelled") {
		t.Fatalf("notice = %q, want Rename cancelled warning", m.store.Notice)
	}
	_ = b
}

func TestLeaderStripTinyTerminalAndCtrlCOrder(t *testing.T) {
	m, _ := newRenameTestModel(t, 20, 5, sdk.IntroActionsVersion)
	m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	plain := ansi.Strip(m.View().Content)
	assertFrameGeometry(t, m.View().Content, 20, 5)
	if !strings.Contains(plain, "ctrl+x") {
		t.Fatalf("tiny terminal leader strip lost ctrl+x header:\n%s", plain)
	}

	// Ctrl+C cancels leader without quitting; Paste cancels leader instead of pasting.
	_, quitCmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if m.leaderPending != "" || quitCmd != nil {
		t.Fatalf("Ctrl+C in leader: pending=%q cmd=%v", m.leaderPending, quitCmd)
	}
	m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	m.Update(tea.PasteMsg{Content: "should not paste"})
	if m.leaderPending != "" || m.threadView.composer.Value() != "" {
		t.Fatalf("Paste in leader: pending=%q composer=%q", m.leaderPending, m.threadView.composer.Value())
	}

	// Ctrl+C closes an active overlay before cancelling an underlying rail rename.
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 32})
	m.setFocus(FocusRail)
	m.rail.FocusActiveThread("1")
	pressRune(m, 'r')
	m.overlay.OpenPalette()
	_, quitCmd = m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if quitCmd != nil || m.overlay.Active() {
		t.Fatalf("expected Ctrl+C to close overlay first: active=%t cmd=%v", m.overlay.Active(), quitCmd)
	}
	if !m.rail.IsRenaming() {
		t.Fatal("expected Ctrl+C to leave underlying rename intact while closing overlay")
	}
}
