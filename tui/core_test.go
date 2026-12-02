package tui

import (
	"context"
	"flag"
	"fmt"
	"image/color"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	x "github.com/javiermolinar/hush/tui/extension"
)

// Only the unit tests use a backend stub. TestBackendE2E uses the real SDK and
// the reference backend's existing faux provider and tool implementation.
type inertBackend struct{ Backend }

func modelFor(t testing.TB, options Options) *Model {
	t.Helper()
	if options.NewThread.CWD == "" {
		options.NewThread.CWD = "/workspace"
	}
	m, err := New(t.Context(), inertBackend{}, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	m.editor.area.Focus()
	return m
}

func entry(id int, role, body string) sdk.Entry {
	return sdk.Entry{ID: sdk.ID(fmt.Sprint(id)), ThreadID: "1", Kind: "model", Messages: []sdk.Message{{Role: role, TimestampMS: 1795435568245, Blocks: []sdk.Block{{Type: "text", Text: body}}}}}
}

func demo(t testing.TB, opts Options) (*Model, *threadState) {
	opts.ThreadID = "1"
	m := modelFor(t, opts)
	s := m.threads[m.active]
	s.info.Workspace = "/workspace"
	m.connection = x.Connected
	s.info.Status = x.Idle
	s.merge([]sdk.Entry{entry(1, "user", "What changed in @app/main.go:12?"), entry(2, "assistant", "# Answer\n\nSee [the docs](https://example.org/docs) and `app/main.go:12`.\n\n```go\nfunc main() { println(42) }\n```")})
	return m, s
}

func press(m *Model, code rune, mod tea.KeyMod) tea.Cmd {
	_, out := m.Update(tea.KeyPressMsg{Code: code, Mod: mod})
	return out
}

func assertFrame(t testing.TB, m *Model) string {
	t.Helper()
	view := m.View()
	s := view.Content
	rows := strings.Split(s, "\n")
	if m.height == 0 && s == "" {
		rows = nil
	}
	if len(rows) != m.height {
		t.Fatalf("got %d rows; want %d\n%s", len(rows), m.height, s)
	}
	for i, row := range rows {
		w := ansi.StringWidth(row)
		if w > m.width {
			t.Fatalf("row %d spans %d > %d cells: %q", i, w, m.width, row)
		}
		for _, hit := range m.frame.hits[i] {
			if hit.first < 0 || hit.last <= hit.first || hit.last > w {
				t.Fatalf("row %d (%d cells) has an out-of-bounds target: %+v", i, w, hit)
			}
		}
		if strings.ContainsAny(ansi.Strip(row), "\x00\x07\x1b\r\t") {
			t.Fatalf("control in row %d: %q", i, row)
		}
	}
	if c := view.Cursor; c != nil && (c.Position.X < 0 || c.Position.X >= m.width || c.Position.Y < 0 || c.Position.Y >= m.height) {
		t.Fatalf("cursor %+v outside %dx%d pane", c.Position, m.width, m.height)
	}
	f := m.frame
	if f.dialogHeight > 0 && (f.dialogX < 0 || f.dialogY < 0 ||
		f.dialogX+f.dialogWidth > m.width || f.dialogY+f.dialogHeight > m.height ||
		len(f.dialogChoices) != f.dialogHeight) {
		t.Fatalf("dialog geometry outside the pane: x=%d y=%d w=%d h=%d targets=%d",
			f.dialogX, f.dialogY, f.dialogWidth, f.dialogHeight, len(f.dialogChoices))
	}
	return s
}

func TestFrameGeometry(t *testing.T) {
	t.Run("compact", testCompactFrameGeometry)
	t.Run("wrapped-prompt", testWrappedPromptFrameGeometry)
	t.Run("folded-paste", testFoldedPasteFrameGeometry)
	t.Run("workspace-trust", testWorkspaceTrustFrameGeometry)
	t.Run("file-picker", testFilePickerFrameGeometry)
	t.Run("thread-picker", testThreadPickerFrameGeometry)
	t.Run("loaded-context", testLoadedContextFrameGeometry)
	t.Run("plan-picker", testPlanFrameGeometry)
	t.Run("plan-strip", testPlanStripFrameGeometry)
	t.Run("configuration", testConfigFrameGeometry)
	t.Run("themes", testThemeFrameGeometry)
	for _, size := range [][2]int{{39, 11}, {40, 12}, {64, 16}, {80, 24}, {120, 30}, {200, 60}} {
		m, s := demo(t, Options{Fills: FillOff, ProviderLogin: loginFixture()})
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		v := assertFrame(t, m)
		if assertFrame(t, m) != v {
			t.Fatal("repeat view is not deterministic")
		}
		m.notify(m.active, strings.Repeat("notice ", 200), x.Warning)
		m.hover = strings.Repeat("https://example.org/", 20)
		m.Update(tea.PasteMsg{Content: "first line\nsecond line\nfinal typed line"})
		if !strings.Contains(ansi.Strip(assertFrame(t, m)), "final typed line") {
			t.Fatal("notice or paste clipped the end of the prompt")
		}
		m.editor.set(strings.Repeat("utterlylongtoken ", 55) + "prompt tail")
		long := ansi.Strip(assertFrame(t, m))
		if !strings.Contains(long, "tail") || !strings.HasSuffix(m.editor.value(), "prompt tail") {
			t.Fatalf("long prompt tail not visible at %v:\n%s", size, long)
		}
		m.editor.set("")
		s.info.Status = x.Running
		s.stream = detachStream(&sdk.Streaming{Blocks: []sdk.Block{{Type: "text", Text: "Live\n\n```sh\necho 'hello'"}}})
		s.streamRevision++
		s.queue = []sdk.QueueItem{{Mode: "steer", Text: strings.Repeat("wide 界界\n\x1b[2J", 40)}, {Mode: "followUp", Text: "then test"}}
		assertFrame(t, m)
		m.runAction(m.host.byID[usageID], "")
		assertFrame(t, m)
		press(m, tea.KeyEscape, 0)
		m.backend = modelSearchFixture{}
		m.Update(m.menuProbe()())
		search := m.runAction(m.host.byID[modelPickerID], "openrouter")
		assertFrame(t, m) // searching
		m.Update(search())
		assertFrame(t, m) // result list
		m.runAction(m.host.byID[menusID+".login"], "")
		assertFrame(t, m)
		b := maxEffects
		m.openDialog(m.route(m.active, coreID), x.SelectDialog{Title: "Select", Placement: x.Sheet, Choices: []x.Choice{{ID: "1", Label: "one"}}}, &b)
		assertFrame(t, m)
		m.openPalette(m.route(m.active, coreID), &b)
		assertFrame(t, m)
		m.openDialog(m.route(m.active, coreID), x.InputDialog{Title: "Edit", Initial: "value"}, &b)
		assertFrame(t, m)
	}
}

func TestPromptLayoutCacheTracksEdits(t *testing.T) {
	m, _ := demo(t, Options{Fills: FillOff, ReducedMotion: true})
	check := func() tea.View {
		t.Helper()
		editor := &m.editor
		rows, caret := editor.layout()
		if want := textareaReferenceRows(editor); !slices.Equal(rows, want) {
			t.Fatalf("memoized editor rows %q differ from the textarea view %q", rows, want)
		}
		wantCaret := editor.area.Cursor()
		if (caret == nil) != (wantCaret == nil) || caret != nil && caret.Position != wantCaret.Position {
			t.Fatal("memoized caret differs from the textarea cursor")
		}
		got, again := m.View(), m.View()
		if got.Content != again.Content || (got.Cursor == nil) != (again.Cursor == nil) ||
			got.Cursor != nil && got.Cursor.Position != again.Cursor.Position {
			t.Fatal("repeated frames changed the prompt or its cursor position")
		}
		return got
	}
	check()
	m.editor.set(strings.Repeat("line 界👩‍💻 é\n", 18) + "tail") // keep the long textarea visible
	before := check()
	press(m, tea.KeyLeft, 0)
	left := check()
	if left.Cursor == nil || before.Cursor == nil || left.Cursor.Position.X != before.Cursor.Position.X-1 {
		t.Fatalf("moving the caret without editing the draft did not move the rendered cursor")
	}
	press(m, tea.KeyLeft, tea.ModShift)
	check()
	m.Update(tea.WindowSizeMsg{Width: 50, Height: 16})
	check()
	m.editor.area.Blur()
	if check().Cursor != nil {
		t.Fatal("blurred editor still shows a memoized cursor")
	}
	m.editor.area.Focus()
	m.editor.set("replacement draft ")
	check()
	press(m, tea.KeyLeft, tea.ModShift)
	check()
	m.editor.set(strings.Repeat("a", m.editor.area.Width()))
	check()
	m.editor.newline()
	check()
}

// Mark the textarea's filler rows so the reference view does not depend on
// Hush's own wrap accounting, and keep real rows that happen to be blank.
func textareaReferenceRows(p *promptEditor) []string {
	filler := p.area.EndOfBufferCharacter
	p.area.EndOfBufferCharacter = '~'
	rows := strings.Split(p.area.View(), "\n")
	p.area.EndOfBufferCharacter = filler
	for i, row := range rows {
		if strings.HasPrefix(row, "~") {
			return rows[:i]
		}
	}
	return rows
}

func TestPlainTypingMatchesTextarea(t *testing.T) {
	fast, reference := newPrompt(), newPrompt()
	for _, p := range []*promptEditor{&fast, &reference} {
		p.area.SetVirtualCursor(false)
		p.area.SetWidth(9)
		p.area.SetHeight(3)
		p.area.Focus()
	}
	check := func(k tea.KeyPressMsg) {
		t.Helper()
		fast.update(k, true)
		reference.area, _ = reference.area.Update(k)
		reference.text = reference.area.Value()
		rows, caret := fast.layout()
		want := textareaReferenceRows(&reference)
		wantCaret := reference.area.Cursor()
		if fast.text != reference.text || !slices.Equal(rows, want) || caret == nil || wantCaret == nil || caret.Position != wantCaret.Position {
			t.Fatalf("key %q: text %q vs %q, rows %q vs %q, caret %v vs %v", k.String(), fast.text, reference.text, rows, want, caret, wantCaret)
		}
	}
	// Cross two wrap boundaries, then scroll while appending at the tail.
	for _, ch := range "ABCDEFGHIJKLMNOPQRSTUVWXYZab" {
		check(tea.KeyPressMsg{Code: ch, Text: string(ch)})
	}
	for _, p := range []*promptEditor{&fast, &reference} {
		p.set("a b")
	}
	for _, k := range []tea.KeyPressMsg{
		{Code: tea.KeyLeft}, {Code: 'c', Text: "C", Mod: tea.ModShift},
		{Code: tea.KeyLeft, Mod: tea.ModShift}, {Code: 'd', Text: "d"},
		{Code: '界', Text: "界"}, {Code: 'x', Text: "x"},
	} {
		check(k)
	}
}

func TestPromptTailTypingReusesEarlierWraps(t *testing.T) {
	const width, height = 16, 4
	fast, reference := newPrompt(), newPrompt()
	for _, p := range []*promptEditor{&fast, &reference} {
		p.area.SetVirtualCursor(false)
		p.area.SetWidth(width)
		p.area.SetHeight(height)
		p.area.Focus()
		p.update(tea.PasteMsg{Content: strings.Repeat("older wrapped prose\n", 40) + "visible line\nlast word"}, true)
	}
	check := func(text string) {
		t.Helper()
		k := tea.KeyPressMsg{Code: []rune(text)[0], Text: text}
		fast.update(k, true)
		reference.area, _ = reference.area.Update(k)
		reference.text = reference.area.Value()
		rows, caret := fast.layout()
		want, wantCaret := textareaReferenceRows(&reference), reference.area.Cursor()
		if fast.value() != reference.value() || !slices.Equal(rows, want) || caret == nil || wantCaret == nil || caret.Position != wantCaret.Position {
			t.Fatalf("typing %q: got %q at %v, want %q at %v", text, rows, caret, want, wantCaret)
		}
	}
	check(" ")
	line := &fast.lines[len(fast.lines)-2]
	if len(line.rows) == 0 {
		t.Fatal("visible earlier line was not cached")
	}
	cached := &line.rows[0]
	check("続きます") // one text event, several runes, crossing a word wrap
	if len(line.rows) == 0 || cached != &line.rows[0] {
		t.Fatal("appending invalidated the earlier line's wrap")
	}
}

func TestPromptTailFramesMatchTextarea(t *testing.T) {
	rng := rand.New(rand.NewPCG(38, 2025))
	for _, width := range []int{4, 9, 28} {
		for _, height := range []int{1, 4, 8} {
			for _, initial := range []string{"", "first line\n", "\n界 代 é 👩‍💻 short\nlast line"} {
				fast, reference := newPrompt(), newPrompt()
				for _, p := range []*promptEditor{&fast, &reference} {
					p.area.SetVirtualCursor(false)
					p.area.SetWidth(width)
					p.area.SetHeight(height)
					p.area.Focus()
					p.set(initial)
				}
				for i := range 40 {
					choices := [...]string{"a", "bbb", " ", "-", " "}
					text := choices[rng.IntN(len(choices))]
					if i == 33 {
						text = "語"
					}
					code, _ := utf8.DecodeRuneInString(text)
					k := tea.KeyPressMsg{Code: code, Text: text}
					fast.update(k, true)
					reference.area, _ = reference.area.Update(k)
					reference.text = reference.area.Value()
					got, caret := fast.layout()
					want, wantCaret := textareaReferenceRows(&reference), reference.area.Cursor()
					if fast.value() != reference.value() || !slices.Equal(got, want) || caret == nil || wantCaret == nil || caret.Position != wantCaret.Position {
						t.Fatalf("%dx%d, text %q: rows %q vs %q, caret %v vs %v", width, height, fast.text, got, want, caret, wantCaret)
					}
				}
			}
		}
	}
}

func TestPromptWideWrapAndSelectionMatchTextarea(t *testing.T) {
	const width, height = 8, 3
	fast, reference := newPrompt(), newPrompt()
	for _, p := range []*promptEditor{&fast, &reference} {
		p.area.SetVirtualCursor(false)
		p.area.SetWidth(width)
		p.area.SetHeight(height)
		p.area.Focus()
		p.set("an older draft line\nshort\n" + strings.Repeat("界", 13))
	}

	step := func(k tea.KeyPressMsg) {
		t.Helper()
		fast.update(k, true)
		reference.area, _ = reference.area.Update(k)
		reference.text = reference.area.Value()
		got, caret := fast.layout()
		want, wantCaret := textareaReferenceRows(&reference), reference.area.Cursor()
		if fast.value() != reference.value() || !slices.Equal(got, want) || caret == nil || wantCaret == nil || caret.Position != wantCaret.Position {
			t.Fatalf("key %q: value %q vs %q; rows %q vs %q; caret %v vs %v", k.String(), fast.value(), reference.value(), got, want, caret, wantCaret)
		}
		lines := strings.Split(reference.value(), "\n")
		row, col := reference.area.Line(), reference.area.Column()
		wantByte := len(strings.Join(lines[:row], "\n")) + len(string([]rune(lines[row])[:col]))
		if row > 0 {
			wantByte++ // separator immediately before the cursor's line
		}
		if offset := fast.cursorByte(); offset != wantByte {
			t.Fatalf("key %q: cursor byte %d, want %d", k.String(), offset, wantByte)
		}
	}

	// Cross a wide-character wrap while appending at the viewport's bottom.
	for range 4 {
		step(tea.KeyPressMsg{Code: '界', Text: "界"})
	}
	if !fast.tailDirty {
		t.Fatal("wide end-of-draft typing did not use the cached layout")
	}
	end := fast.cursorByte()
	step(tea.KeyPressMsg{Code: tea.KeyUp})
	if fast.area.Line() != 2 || fast.cursorByte() >= end {
		t.Fatal("up did not move to an earlier wrapped row of the same logical line")
	}
	for range 3 {
		step(tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModShift})
	}
	if !fast.area.HasSelection() || !reference.area.HasSelection() {
		t.Fatal("shift+left did not select across the wide wrap boundary")
	}
	step(tea.KeyPressMsg{Code: 'x', Text: "x"})
	if fast.area.HasSelection() {
		t.Fatal("typing did not replace the selection")
	}
}

func TestProseWrapKeepsEveryCellAndLinkAfterResize(t *testing.T) {
	m, s := demo(t, Options{Fills: FillOff, ReducedMotion: true})
	token := strings.Repeat("x", 76)
	user := " " + token + " last typed word"
	linkLabel := strings.Repeat("界", 80)
	assistant := "See [" + linkLabel + "](https://example.org/ref) then continue."
	s.merge([]sdk.Entry{entry(3, "user", user), entry(4, "assistant", assistant)})
	for _, width := range []int{200, 80, 40, 53, 80} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 34})
		frame := ansi.Strip(assertFrame(t, m))
		var typed, prose strings.Builder
		for _, row := range strings.Split(frame, "\n") {
			if text, ok := strings.CutPrefix(row, "│ "); ok {
				typed.WriteString(strings.ReplaceAll(strings.TrimSuffix(text, "┃"), " ", ""))
			}
		}
		for _, row := range m.blockRows(s, s.shownIndex("4"), width-4) {
			plain := ansi.Strip(row.text)
			prose.WriteString(strings.ReplaceAll(plain, " ", ""))
			if col := strings.Index(plain, "界"); col >= 0 {
				if uri := linkAt(row.text, stringWidth(plain[:col])); uri != ";https://example.org/ref" {
					t.Fatalf("width %d: wrapped link lost its target: %q", width, uri)
				}
			}
			if col := strings.Index(plain, "then"); col >= 0 && linkAt(row.text, stringWidth(plain[:col])) != "" {
				t.Fatalf("width %d: link overflowed into following prose", width)
			}
		}
		if !strings.Contains(typed.String(), token+"lasttypedword") || prose.String() != "See"+linkLabel+"thencontinue." {
			t.Fatalf("width %d: content was clipped:\ntyped %q\nprose %q", width, typed.String(), prose.String())
		}
	}
}

func TestInlineMaterialsKeepTheirOwnCells(t *testing.T) {
	m, _ := demo(t, Options{Fills: FillOn})
	m.Update(tea.BackgroundColorMsg{Color: color.White})
	m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
	const text = "Use `hush stop and resume` then app/main.go:12 or [the guide](https://example.org)"
	for _, mode := range []FillMode{FillOn, FillOff} {
		m.options.Fills = mode
		m.refreshTheme()
		rows := m.renderDocument(renderKey{}, x.Markdown, text, "", 16, "/workspace", false)
		var chip, path, web, plain int
		for _, row := range rows {
			for _, line := range uv.NewStyledString(row).Lines(ansi.GraphemeWidth) {
				for _, cell := range line {
					switch {
					case cell.Link.URL == "file:///workspace/app/main.go":
						path++
						if cell.Style.Underline != uv.UnderlineStyleDotted || cell.Link.Params != "line=12" || cell.Style.Bg != nil || cell.Style.Fg != nil {
							t.Fatalf("bad path cell: %+v", cell)
						}
					case cell.Link.URL == "https://example.org":
						web++
						if cell.Style.Underline != uv.UnderlineStyleSingle || cell.Style.Bg != nil || cell.Style.Fg != nil {
							t.Fatalf("bad web link cell: %+v", cell)
						}
					case cell.Style.Attrs&uv.AttrBold != 0:
						t.Fatalf("inline code without a link is not Strong: %+v", cell)
					case cell.Style.Bg != nil:
						if mode != FillOn || cell.Style.Fg != nil || cell.Style.Underline != uv.UnderlineStyleNone {
							t.Fatalf("bad chip cell: %+v", cell)
						}
						if cell.Content != " " {
							chip++
						}
					case cell.Content != " ":
						plain++
					}
				}
			}
		}
		wantChip, wantPlain := len("hushstopandresume"), len("Usethenor")
		if mode == FillOff {
			wantPlain, wantChip = wantPlain+wantChip, 0
		}
		if chip != wantChip || path != len("app/main.go:12") || web != len("the guide") || plain != wantPlain {
			t.Fatalf("styles escaped the intended cells in %s: chip=%d path=%d web=%d plain=%d\n%q", mode, chip, path, web, plain, rows)
		}
	}
}

func TestScrollAnchorSurvivesTailGrowth(t *testing.T) {
	m, s := demo(t, Options{ReducedMotion: true})
	for i := 3; i <= 80; i++ {
		s.merge([]sdk.Entry{entry(i, "assistant", fmt.Sprintf("immutable row %d", i))})
	}
	assertFrame(t, m)
	m.scroll(-12)
	before := assertFrame(t, m)
	floor := m.frame.transcriptHeight
	content := func(frame string) string {
		lines := strings.Split(frame, "\n")[:floor]
		for i, row := range lines {
			lines[i] = ansi.Cut(ansi.Strip(row), 0, m.width-2) // ignore scrollbar styling at the cut boundary
		}
		return strings.Join(lines, "\n")
	}
	before = content(before)
	at := m.frame.top
	s.merge([]sdk.Entry{entry(81, "assistant", strings.Repeat("tail\n", 60))})
	s.stream = detachStream(&sdk.Streaming{Blocks: []sdk.Block{{Type: "text", Text: "tail is streaming"}}})
	s.activity.responding = true
	s.streamRevision++
	after := assertFrame(t, m)
	if m.frame.top != at || before != content(after) {
		t.Fatal("visible anchor drifted")
	}
	press(m, tea.KeyEnd, tea.ModCtrl)
	if !s.following || !strings.Contains(assertFrame(t, m), "tail is streaming") {
		t.Fatal("ctrl+end failed to follow")
	}
}

func TestScrollPositionAndResumeAffordance(t *testing.T) {
	m, s := demo(t, Options{ReducedMotion: true})
	for i := 3; i <= 80; i++ {
		s.merge([]sdk.Entry{entry(i, "assistant", fmt.Sprintf("row %d", i))})
	}
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 12})
	body := ansi.Strip(assertFrame(t, m))
	bottom := m.frame.thumbStart
	if !m.frame.hasAbove || m.frame.hasBelow || bottom == 0 || !strings.Contains(body, "┃") || strings.Contains(body, "resume") {
		t.Fatalf("wrong scrollbar at the tail:\n%s", body)
	}
	press(m, tea.KeyHome, tea.ModCtrl)
	body = ansi.Strip(assertFrame(t, m))
	if m.frame.hasAbove || !m.frame.hasBelow || m.frame.thumbStart != 0 ||
		!strings.Contains(body, "output below · ctrl+end resume") {
		t.Fatalf("missing paused-following affordance:\n%s", body)
	}
	press(m, tea.KeyEnd, tea.ModCtrl)
	if body := ansi.Strip(assertFrame(t, m)); m.frame.thumbStart != bottom || strings.Contains(body, "resume") {
		t.Fatal("Ctrl+End did not resume following")
	}
}

func TestScrollbarIgnoresToolOnlyLiveBlocks(t *testing.T) {
	m, s := demo(t, Options{ReducedMotion: true})
	s.stream = detachStream(&sdk.Streaming{Blocks: []sdk.Block{{Type: "toolCall", ID: "call", Name: "fixture"}}})
	s.streamRevision++
	s.activity.responding = true // activity evidence is not a transcript row
	assertFrame(t, m)
	if m.frame.hasAbove || m.frame.hasBelow {
		t.Fatal("tool-only activity was counted as a hidden transcript block")
	}
}

func TestDedicatedNoticePreservesPromptAndHints(t *testing.T) {
	m, s := demo(t, Options{ReducedMotion: true})
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 12})
	m.notify(m.active, "Backend rejected the request: "+strings.Repeat("detail ", 40), x.Danger)
	m.editor.set("try")
	frame := ansi.Strip(assertFrame(t, m))
	rows := strings.Split(frame, "\n")
	rule := m.frame.ruleY
	if rule < 1 || !strings.Contains(rows[rule-1], "Backend rejected") || !strings.Contains(rows[rule-1], "…") ||
		!strings.Contains(rows[rule], "enter send") || !strings.Contains(rows[rule+1], "you › try") || strings.Contains(rows[rule+1], "enter send") {
		t.Fatalf("notice, rule, or prompt misplaced:\n%s", frame)
	}
	s.info.Status = x.Running
	frame = ansi.Strip(assertFrame(t, m))
	if !strings.Contains(frame, "enter steer") || !strings.Contains(frame, "esc stop") {
		t.Fatalf("notice hid busy controls:\n%s", frame)
	}
}

func TestControlInkChecksContrast(t *testing.T) {
	for _, colors := range []struct{ background, foreground color.Color }{
		{color.White, color.NRGBA{R: 27, G: 28, B: 35, A: 255}},
		{color.NRGBA{R: 30, G: 30, B: 46, A: 255}, color.NRGBA{R: 205, G: 214, B: 244, A: 255}},
	} {
		m, s := demo(t, Options{Fills: FillOn})
		m.Update(tea.BackgroundColorMsg{Color: colors.background})
		m.Update(tea.ForegroundColorMsg{Color: colors.foreground})
		m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
		ink := m.palette.swatch(roleControl)
		if ink == nil || m.palette.roles[roleControl].ink.start == "" || contrastRatio(ink, colors.background) < 4.5 {
			t.Fatalf("insufficient contrast with %v", colors.background)
		}
		s.info.Status = x.Running
		for _, hint := range m.ruleHints(s, false, false, 0) {
			if strings.Contains(hint, "\x1b[2m") {
				t.Fatalf("actionable key is faint: %q", hint)
			}
		}
		m.options.Fills = FillOff
		m.refreshTheme()
		if m.control("control") != "control" {
			t.Fatal("unknown/translucent background did not use normal foreground")
		}
	}
}

func TestOverlayEscAndScopedChildMessages(t *testing.T) {
	m, s := demo(t, Options{CustomModels: true})
	s.info.Status = x.Running
	var found string
	b := maxEffects
	r := m.route(m.active, coreID)
	m.openDialog(r, x.SelectDialog{Title: "Pick beneath", Placement: x.Sheet, Choices: []x.Choice{{ID: "keep", Label: "Keep"}}, Done: func(_ x.Context, v x.Reply[string]) x.Outcome { found = v.Value; return nil }}, &b)
	sheet := m.sheet
	m.openPalette(r, &b)
	m.openDialog(r, x.CustomDialog{New: func(x.RenderContext) tea.Model {
		return childModel{content: "\x1b[41mchild\x1b]52;c;payload\x07"}
	}, Result: func(tea.Model) (any, bool) { return nil, false }}, &b)
	v := assertFrame(t, m)
	if strings.Contains(v, "\x1b]52;") || strings.Contains(v, "\x1b[41m") {
		t.Fatal("unsafe custom content reached parent frame")
	}
	press(m, tea.KeyEscape, 0)
	if len(m.overlays) != 1 || m.sheet != sheet || !m.escapeAt.IsZero() {
		t.Fatal("Escape did not close only top overlay")
	}
	press(m, tea.KeyEscape, 0)
	if len(m.overlays) != 0 || m.sheet != sheet {
		t.Fatal("did not return to sheet")
	}
	press(m, tea.KeyEnter, 0)
	if m.sheet != nil || found != "keep" {
		t.Fatal("sheet did not retain selection and result routing")
	}
}

type childModel struct{ content string }

func (childModel) Init() tea.Cmd                         { return nil }
func (c childModel) Update(tea.Msg) (tea.Model, tea.Cmd) { return c, nil }
func (c childModel) View() tea.View                      { return tea.NewView(c.content) }

func TestCustomDialogStyleEndsBeforeNextRow(t *testing.T) {
	m, _ := demo(t, Options{CustomModels: true})
	b := maxEffects
	m.openDialog(m.route(m.active, coreID), x.CustomDialog{Title: "Style fixture", New: func(x.RenderContext) tea.Model {
		return childModel{content: "\x1b[31mred without reset\n\x1b[1;35mclipped " + strings.Repeat("styled ", 25) +
			"\n\x1b[32mgreen" + ansi.ResetStyle + " plain"}
	}, Result: func(tea.Model) (any, bool) { return nil, false }}, &b)
	frame := assertFrame(t, m)
	for _, prefix := range []string{"\x1b[31mred without reset", "\x1b[1;35mclipped"} {
		_, tail, found := strings.Cut(frame, prefix)
		row, _, _ := strings.Cut(tail, "\n")
		if !found || !strings.Contains(row, ansi.ResetStyle) {
			t.Fatalf("child style leaked after %q: %q", prefix, row)
		}
	}
	if !strings.Contains(frame, "\x1b[32mgreen"+ansi.ResetStyle+" plain") {
		t.Fatal("child's own style reset was stripped")
	}
}

func TestPasteLinkAndSelection(t *testing.T) {
	var path, site, clipboard string
	var line int
	m, _ := demo(t, Options{WorkspaceLocal: true,
		OpenFile: func(_ context.Context, p string, n int) error { path, line = p, n; return nil },
		OpenURL:  func(_ context.Context, s string) error { site = s; return nil },
		CopyText: func(_ context.Context, s string) error { clipboard = s; return nil },
	})
	assertFrame(t, m)
	clicked := map[string]bool{}
	for y, row := range m.frame.rows[:m.frame.transcriptHeight] {
		for col := 0; col < m.width; col++ {
			link := decodeLink(linkAt(row, col))
			if link.code || link.url == "" && link.path == "" {
				continue
			}
			key := link.path + link.url
			if clicked[key] {
				continue
			}
			clicked[key] = true
			p := tea.Mouse{X: col, Y: y, Button: tea.MouseLeft}
			m.mouse(tea.MouseClickMsg(p))
			assertFrame(t, m)
			cmd := m.mouse(tea.MouseReleaseMsg(p))
			if cmd == nil {
				t.Fatal("no open command", link)
			}
			m.finishWork(cmd().(workMsg))
		}
	}
	if path != "/workspace/app/main.go" || line != 12 || site != "https://example.org/docs" {
		t.Fatalf("file=%s:%d URL=%s", path, line, site)
	}
	assertFrame(t, m)
	for y, row := range m.frame.rows[:m.frame.transcriptHeight] {
		if !strings.Contains(row, "What changed") {
			continue
		}
		plain := ansi.Strip(row)
		x := ansi.StringWidth(plain[:strings.Index(plain, "What changed")])
		m.mouse(tea.MouseClickMsg(tea.Mouse{X: x, Y: y, Button: tea.MouseLeft}))
		cmd := m.mouse(tea.MouseReleaseMsg(tea.Mouse{X: x + 3, Y: y, Button: tea.MouseLeft}))
		if cmd == nil {
			t.Fatal("selection did not copy")
		}
		m.finishWork(cmd().(workMsg))
		break
	}
	if clipboard != "What" {
		t.Fatalf("clipboard %q", clipboard)
	}
	m.options.WorkspaceLocal = false
	b := maxEffects
	cmd := m.openLink(m.route(m.active, coreID), "line=12;file:///workspace/app/main.go", &b)
	m.finishWork(cmd().(workMsg))
	if clipboard != "/workspace/app/main.go" {
		t.Fatal("remote file path not copied")
	}
}

func TestColorAndClock(t *testing.T) {
	m, s := demo(t, Options{Fills: FillOff})
	m.Update(tea.BackgroundColorMsg{Color: color.White})
	m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
	if m.theme.Fills || m.palette.soft != nil || strings.Contains(assertFrame(t, m), "\x1b[48;") {
		t.Fatal("fills off generated background cells")
	}
	m.connection = x.Connecting
	if cmd := m.syncClock(); cmd == nil || m.clockPending == 0 {
		t.Fatal("visible effect did not arm the clock")
	}
	tick := m.clockPending
	m.connection = x.Connected
	if cmd := m.syncClock(); cmd != nil || m.clockPending != 0 {
		t.Fatal("idle clock is still armed")
	}
	m.Update(effectTick{token: tick})
	if m.phase != 0 || s.info.Status != x.Idle {
		t.Fatal("stale tick advanced phase")
	}
}

func TestStreamingMatchesFullRender(t *testing.T) {
	m, _ := demo(t, Options{Fills: FillOn, ReducedMotion: true})
	m.Update(tea.BackgroundColorMsg{Color: color.White})
	m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
	const lead = "Use [the guide][ref], [ref][] and [ref].\n\n```go\nitems[i] = v\n```\n\nNext.\n"
	const definition = "\n> [ref]:\n>   https://example.org/ref\n"
	const fence = "```go\ncache[key] = v\n"
	key := renderKey{owner: m.active}
	check := func(prefix string) {
		t.Helper()
		live := m.renderDocument(key, x.Markdown, prefix, "", 56, "/workspace", true)
		whole := m.renderDocument(key, x.Markdown, prefix, "", 56, "/workspace", false)
		if strings.Join(live, "\n") != strings.Join(whole, "\n") {
			t.Fatalf("at %d %q\nlive %q\nfull %q", len(prefix), prefix, live, whole)
		}
	}
	for _, s := range []string{
		"Use `hush stop` and `app/main.go:12` before checking the next rule.\n\nThen wait.",
		"# Heading\n\nAn ordinary paragraph with exact content.\n\nNext paragraph.\n\nAnd another\n\n```go\npackage main\nfunc demo() {\n\tprintln(42)\n}\n```\n\nAfter the code.",
		"First paragraph.\n\n> Some quoted lines\n> More\n\n- list\n- item\n\n| Header | Here |\n| --- | --- |\n| data | other |\n",
		"First [ref] paragraph.\n\nNext.\n\n[ref]: https://example.org\n",
		"Use [the guide](https://example.org) and `items[i]`.\n\n- [ ] Check `cache[key]`\n- [x] Run tests\n\n[More](https://example.org/more).\n\n" + fence + "```\n\nAfter the code.",
		"First [ref] paragraph.\n\nNext.\n\n[ref]: <https://example.org> trailing text\n\nAfter the invalid definition.",
		lead + definition + fence + "```\n\nAfter the code.",
	} {
		for i := 0; i <= len(s); i++ {
			check(s[:i])
		}
	}
	// Jump across the definition in one patch: it can first be seen in a
	// chunk being made stable or in the text before a newly opened fence.
	for _, tail := range []string{"\nAfter the definition.\n", fence} {
		check("")
		check(lead)
		check(lead + definition + tail)
	}
}

func TestLinkedStreamMatchesFullRenderAfterTrimming(t *testing.T) {
	m, _ := demo(t, Options{Fills: FillOff, ReducedMotion: true})
	key := renderKey{owner: m.active}
	source := linkedAnswer(64 << 10)
	for _, n := range []int{2048, 8192, 16384, 32000, 48000, len(source)} {
		live := m.renderDocument(key, x.Markdown, source[:n], "", 136, "/workspace", true)
		whole := m.renderDocument(key, x.Markdown, source[:n], "", 136, "/workspace", false)
		want := whole[max(0, len(whole)-recordRows):]
		if !slices.Equal(live, want) {
			t.Fatalf("at %d bytes: %d live rows differ from the last %d full rows", n, len(live), len(want))
		}
	}
}

var updateGoldens = flag.Bool("update", false, "rewrite golden terminal frames")

func golden(t *testing.T, name string, m *Model) {
	t.Helper()
	body := assertFrame(t, m)
	var rows []string
	for row := range strings.SplitSeq(body, "\n") {
		rows = append(rows, strings.TrimRight(ansi.Strip(row), " "))
	}
	data := strings.Join(rows, "\n") + "\n"
	path := filepath.Join("testdata", name+".txt")
	if *updateGoldens {
		if err := os.MkdirAll("testdata", 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil || data != string(want) {
		t.Fatalf("golden %s: %v\n--- got ---\n%s--- want ---\n%s", name, err, data, want)
	}
}

func TestCoreGoldens(t *testing.T) {
	m, s := demo(t, Options{Fills: FillOff, ReducedMotion: true})
	m.Update(tea.WindowSizeMsg{Width: 64, Height: 18})
	s.info.Status = x.Running
	s.streamRevision++
	s.stream = detachStream(&sdk.Streaming{Blocks: []sdk.Block{{Type: "text", Text: "## Streaming\n\n```go\nfmt.Print(\"Hello\")"}}})
	s.tools = []x.Tool{{CallID: "t", Name: "bash", Live: true, ArgumentsJSON: `{"command":"go test ./..."}`, Output: "ok  example/pkg"}}
	golden(t, "core-stream", m)
	b := maxEffects
	m.openDialog(m.route(m.active, coreID), x.ConfirmDialog{Title: "Confirm", Message: "This is a layered overlay."}, &b)
	golden(t, "core-overlay", m)
}
