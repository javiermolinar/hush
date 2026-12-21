package v2

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
)

func newComposerTestModel(t *testing.T) (*Model, *fakeBackend) {
	t.Helper()
	fb := newFakeBackend()
	m := New(context.Background(), fb, Options{CWD: "/work/waypoint"})
	t.Cleanup(m.Close)
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.store.SetActiveThread("1")
	return m, fb
}

func TestComposerPaste(t *testing.T) {
	for _, tc := range []struct {
		name   string
		paste  string
		sent   string
		marker string
	}{
		{
			name:   "multiline",
			paste:  "first line\r\n" + strings.Repeat("\tλ line\r", 12) + "\x1bfinal sentence\x7f ",
			sent:   "first line\n" + strings.Repeat("\tλ line\n", 12) + "final sentence ",
			marker: "[paste #1 +14 lines]",
		},
		{
			name:   "beyond textarea line limit",
			paste:  strings.Repeat("x\n", 10000) + "final sentence",
			sent:   strings.Repeat("x\n", 10000) + "final sentence",
			marker: "[paste #1 +10001 lines]",
		},
		{
			name:   "unicode character count",
			paste:  strings.Repeat("界", 1000) + "\uFFFD",
			sent:   strings.Repeat("界", 1000) + "\uFFFD",
			marker: "[paste #1 1001 chars]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, fb := newComposerTestModel(t)
			const prefix = "Review: "
			m.Update(tea.PasteMsg{Content: prefix})
			m.Update(tea.PasteMsg{Content: tc.paste})

			frame := m.View().Content
			assertFrameGeometry(t, frame, 80, 24)
			plain := ansi.Strip(frame)
			lines := strings.Split(plain, "\n")
			wantRow := " you › " + prefix + tc.marker
			if row := lines[len(lines)-2]; !strings.Contains(row, wantRow) {
				t.Errorf("expected folded composer row %q, got %q", wantRow, strings.TrimRight(row, " "))
			}

			_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			drainCmds(t, m, cmd, 3)
			want := prefix + tc.sent
			if len(fb.submitted) != 1 {
				t.Fatalf("expected one submission, got %d", len(fb.submitted))
			}
			if got := fb.submitted[0].Text; got != want {
				t.Errorf("submitted %d bytes with suffix %q, want %d bytes with suffix %q", len(got), got[max(0, len(got)-17):], len(want), want[max(0, len(want)-17):])
			}
			if !m.threadView.ComposerEmpty() {
				t.Error("send did not clear the folded draft")
			}
		})
	}
}

func TestComposerPasteThresholds(t *testing.T) {
	tenLines := strings.Repeat("x\n", 9) + "x"
	thousandRunes := strings.Repeat("界", 998) + "e\u0301"
	for _, tc := range []struct{ name, body, marker string }{
		{"ten lines", tenLines, ""},
		{"eleven lines", tenLines + "\nx", "[paste #1 +11 lines]"},
		{"thousand runes", thousandRunes, ""},
		{"thousand and one runes", thousandRunes + "!", "[paste #1 1001 chars]"},
		{"line count wins", thousandRunes + "\n" + tenLines, "[paste #1 +11 lines]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draft := foldedComposerPaste(tc.body, 1)
			want := tc.marker
			if want == "" {
				want = tc.body
			}
			if draft.text != want || draft.expanded() != tc.body {
				t.Fatal("paste did not use the expected fold or preserve the payload")
			}
		})
	}
}

func TestFoldedComposerPasteEditingAndRecall(t *testing.T) {
	m, fb := newComposerTestModel(t)
	press := func(code rune, mod tea.KeyMod) {
		_, cmd := m.Update(tea.KeyPressMsg{Code: code, Mod: mod})
		drainCmds(t, m, cmd, 3)
	}
	checkDraft := func(want string) {
		t.Helper()
		if got := m.threadView.composer.Value(); got != want {
			t.Fatalf("draft = %q, want %q", got, want)
		}
	}

	const literal = "[paste #1 1001 chars]"
	m.Update(tea.PasteMsg{Content: "αΩ"})
	press(tea.KeyLeft, 0)
	m.Update(tea.PasteMsg{Content: strings.Repeat("x", 1001)})
	m.Update(tea.PasteMsg{Content: literal})
	checkDraft("α" + literal + literal + "Ω")

	press(tea.KeyHome, 0)
	press(tea.KeyRight, 0) // before the real marker
	press(tea.KeyRight, 0) // over the real marker
	if got := m.threadView.composer.Column(); got != 1+len(literal) {
		t.Fatalf("right arrow stopped inside the marker at column %d", got)
	}
	press(tea.KeyLeft, tea.ModShift)
	if got := m.threadView.composer.SelectedText(); got != literal {
		t.Fatalf("selection did not cover the whole marker: %q", got)
	}
	press(tea.KeyBackspace, 0)
	checkDraft("α" + literal + "Ω") // the literal must not acquire the deleted payload

	body := strings.Repeat("\tcode\n", 11) + "last line"
	m.Update(tea.PasteMsg{Content: body})
	const shown = "α[paste #2 +12 lines]" + literal + "Ω"
	checkDraft(shown)
	press(tea.KeyEnter, 0)

	// Scratch and submitted history have independent, editable paste ranges.
	scratch := strings.Repeat("z", 1001)
	m.Update(tea.PasteMsg{Content: scratch})
	press(tea.KeyUp, 0)
	checkDraft(shown)
	press(tea.KeyDown, 0)
	checkDraft(literal)
	press(tea.KeyEnter, tea.ModAlt)
	if len(fb.submitted) != 2 || fb.submitted[0].Text != "α"+body+literal+"Ω" || fb.submitted[1].Text != scratch || fb.submitted[1].WhenBusy != sdk.FollowUp {
		t.Fatalf("unexpected submissions after editing and recall: %#v", fb.submitted)
	}
}

func TestFoldedComposerPasteAtWrapAndResize(t *testing.T) {
	m, fb := newComposerTestModel(t)
	send := func() {
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		drainCmds(t, m, cmd, 3)
	}
	m.Update(tea.PasteMsg{Content: "previous prompt"})
	send()

	const marker = "[paste #1 +12 lines]"
	body := strings.Repeat("pasted line\n", 11) + "last line"
	// Fill the edited line to exactly the textarea's width. Bubbles puts
	// the caret on a second visual row even though the draft is one line.
	prefix := strings.Repeat("x", m.threadView.composer.Width()-len(marker)-1) + " "
	m.Update(tea.PasteMsg{Content: prefix})
	m.Update(tea.PasteMsg{Content: body})

	check := func(width, height int) {
		t.Helper()
		view := m.View()
		assertFrameGeometry(t, view.Content, width, height)
		outerH := m.threadView.composerOuterHeight()
		top := height - outerH
		rows := strings.Split(ansi.Strip(view.Content), "\n")[top:]
		if !strings.Contains(strings.Join(strings.Fields(strings.Join(rows, " ")), " "), marker) {
			t.Errorf("%dx%d: paste marker not visible in composer: %q", width, height, rows)
		}
		minY, maxY := top, height-1
		if m.threadView.composerFramed() {
			minY, maxY = top+1, height-2
		}
		if c := view.Cursor; c == nil || c.X < 0 || c.X >= width || c.Y < minY || c.Y > maxY {
			t.Errorf("%dx%d: cursor %+v outside composer rows %d–%d", width, height, c, minY, maxY)
		}
	}
	check(80, 24)
	m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if got := m.threadView.composer.Value(); got != prefix+marker {
		t.Fatalf("Up recalled history from a wrapped row: %q", got)
	}
	m.Update(tea.WindowSizeMsg{Width: 52, Height: 20})
	check(52, 20)
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	check(80, 24)
	send()
	if len(fb.submitted) != 2 || fb.submitted[1].Text != prefix+body {
		t.Fatal("resizing or moving the caret changed the submitted text")
	}
}

func TestComposerPasteChecksExpandedByteLimit(t *testing.T) {
	m, fb := newComposerTestModel(t)
	const prefix, selected = "Keep: ", "replace\nthese"
	m.Update(tea.PasteMsg{Content: prefix + selected})
	for range len(selected) {
		m.Update(tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModShift})
	}
	editor := &m.threadView.composer
	if got := editor.SelectedText(); got != selected {
		t.Fatalf("expected a reversed multiline selection, got %q", got)
	}
	caret, scroll := editor.caret(editor.Value()), editor.ScrollYOffset()
	budget := maxComposerBytes - len(prefix)
	body := strings.Repeat("界", budget/3) + strings.Repeat("!", budget%3)
	m.Update(tea.PasteMsg{Content: body + "!"})
	if got := editor.Value(); got != prefix+selected || m.store.Notice != pasteTooLarge {
		t.Fatalf("over-budget paste changed the draft or did not show a warning: draft %q, notice %q", got, m.store.Notice)
	}
	if editor.SelectedText() != selected || editor.caret(editor.Value()) != caret || editor.ScrollYOffset() != scroll {
		t.Fatal("over-budget paste changed the selection, caret or scroll")
	}

	m.Update(tea.PasteMsg{Content: body})
	if m.store.Notice != "" || !strings.HasPrefix(editor.Value(), prefix+"[paste #1 ") {
		t.Fatal("exact-fit paste did not replace the selection")
	}
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	drainCmds(t, m, cmd, 3)
	if len(fb.submitted) != 1 || fb.submitted[0].Text != prefix+body {
		t.Fatal("exact-fit paste did not submit the replacement text")
	}
}

func TestComposerShortPasteAndFoldedSlashText(t *testing.T) {
	m, fb := newComposerTestModel(t)
	m.Update(tea.PasteMsg{Content: "one\r\n\ttwo"})
	if got := m.threadView.composer.Value(); got != "one\n two" {
		t.Fatalf("short paste did not stay inline: %q", got)
	}
	m.threadView.ClearComposer()

	m.Update(tea.PasteMsg{Content: "/help\r\n\tkeep this line\r\n"})
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	drainCmds(t, m, cmd, 3)
	if len(fb.submitted) != 1 || fb.submitted[0].Text != "/help\n keep this line\n" {
		t.Error("short multiline paste was not submitted as text")
	}

	// A clipboard paste is normal prompt text, even when it starts with a
	// local slash command and ends with the newline shortcut character.
	body := `/help ` + strings.Repeat("a", 1001) + `\`
	m.Update(composerClipboardMsg{threadID: "1", content: body})
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	drainCmds(t, m, cmd, 3)
	if len(fb.submitted) != 2 || fb.submitted[1].Text != body {
		t.Fatal("folded clipboard text was handled as a local command instead of submitted")
	}
}

func TestComposerPasteRequiresActiveComposer(t *testing.T) {
	m, _ := newComposerTestModel(t)
	const original = "Keep this draft"
	m.Update(tea.PasteMsg{Content: original})
	large := tea.PasteMsg{Content: strings.Repeat("x", 1001)}
	check := func(surface string, msg tea.Msg) {
		t.Helper()
		m.Update(msg)
		if got := m.threadView.composer.Value(); got != original {
			t.Errorf("paste changed hidden draft from %s: %q", surface, got)
		}
	}
	m.setFocus(FocusRail)
	check("rail", large)
	m.setFocus(FocusComposer)
	m.showHelp = true
	check("help", large)
	m.showHelp = false
	m.overlay.OpenPalette()
	check("overlay", large)
	m.overlay.Close()
	check("stale clipboard result", composerClipboardMsg{threadID: "2", content: large.Content})
}
