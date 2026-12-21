package v2

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"github.com/atotto/clipboard"
	"github.com/javiermolinar/hush/sdk"
)

const (
	maxComposerBytes = 32 << 10
	pasteTooLarge    = "Paste does not fit in the prompt (32 KiB limit)"
)

// A draft records the actual marker ranges, not strings that happen to look
// like markers. Ranges are sorted byte offsets and immutable across recalls.
type composerDraft struct {
	text      string
	pastes    []composerPaste
	lastPaste int
}

type composerPaste struct {
	start, end int
	body       string
}

func sanitizeComposerText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

func inlineComposerText(s string) string {
	// Bubbles strips RuneError and expands tabs; match the classic prompt's
	// single-space tabs and keep the editor and draft offsets in sync.
	return strings.ReplaceAll(strings.ReplaceAll(s, "\uFFFD", ""), "\t", " ")
}

func foldedComposerPaste(raw string, id int) composerDraft {
	body := sanitizeComposerText(raw)
	// Match the classic prompt's thresholds, with line count taking priority.
	var label string
	if lines := strings.Count(body, "\n") + 1; lines > 10 {
		label = fmt.Sprintf("[paste #%d +%d lines]", id, lines)
	} else if chars := utf8.RuneCountInString(body); chars > 1000 {
		label = fmt.Sprintf("[paste #%d %d chars]", id, chars)
	} else {
		return composerDraft{text: inlineComposerText(body)}
	}
	return composerDraft{text: label, pastes: []composerPaste{{0, len(label), body}}, lastPaste: id}
}

// cover widens a selection or edit to include any marker it touches.
func (d composerDraft) cover(start, end int) (int, int) {
	for _, p := range d.pastes {
		if p.start >= end {
			break
		}
		if p.end > start {
			start, end = min(start, p.start), max(end, p.end)
		}
	}
	return start, end
}

func (d composerDraft) overlapsPaste(start, end int) bool {
	for _, p := range d.pastes {
		if p.start >= end {
			break
		}
		if p.end > start {
			return true
		}
	}
	return false
}

// expandedRange and splice take ranges on marker boundaries.
func (d composerDraft) expandedRange(start, end int) string {
	if len(d.pastes) == 0 {
		return d.text[start:end]
	}
	var out strings.Builder
	for _, p := range d.pastes {
		if p.start >= end {
			break
		}
		if p.start >= start {
			out.WriteString(d.text[start:p.start])
			out.WriteString(p.body)
			start = p.end
		}
	}
	out.WriteString(d.text[start:end])
	return out.String()
}

func (d composerDraft) expanded() string { return d.expandedRange(0, len(d.text)) }

func (d composerDraft) fits() bool {
	size := len(d.text)
	if size > maxComposerBytes {
		return false
	}
	for _, p := range d.pastes {
		size += len(p.body) - (p.end - p.start)
	}
	return size <= maxComposerBytes
}

func (d composerDraft) splice(start, end int, insert composerDraft) composerDraft {
	next := composerDraft{text: d.text[:start] + insert.text + d.text[end:], lastPaste: max(d.lastPaste, insert.lastPaste)}
	if next.text == "" {
		return composerDraft{}
	}
	if len(insert.pastes) == 0 && (len(d.pastes) == 0 || start >= d.pastes[len(d.pastes)-1].end) {
		next.pastes = d.pastes
		return next
	}
	next.pastes = make([]composerPaste, 0, len(d.pastes)+len(insert.pastes))
	for _, p := range d.pastes {
		if p.end > start {
			break
		}
		next.pastes = append(next.pastes, p)
	}
	for _, p := range insert.pastes {
		next.pastes = append(next.pastes, composerPaste{p.start + start, p.end + start, p.body})
	}
	delta := len(insert.text) - (end - start)
	for _, p := range d.pastes {
		if p.start >= end {
			next.pastes = append(next.pastes, composerPaste{p.start + delta, p.end + delta, p.body})
		}
	}
	return next
}

type composerEditor struct {
	textarea.Model
	pastes    []composerPaste
	lastPaste int

	text         string
	lines        []composerLine
	tailColumn   int
	appended     *strings.Builder
	tailDirty    bool
	wrapModel    *textarea.Model
	rev          uint64
	lastWidth    int
	lastMaxRows  int
	sizeDirty    bool
	cachedRev    uint64
	cachedLines  []string
	cachedCursor *tea.Cursor
	cachedValid  bool
}

func (c *composerEditor) Value() string {
	return c.text
}

func (c *composerEditor) markDirty(resized bool) {
	c.rev++
	c.cachedValid = false
	if resized {
		c.sizeDirty = true
	}
}

func (c *composerEditor) Focus() tea.Cmd {
	c.restoreViewport()
	c.markDirty(false)
	return c.Model.Focus()
}

func (c *composerEditor) Blur() {
	c.restoreViewport()
	c.markDirty(false)
	c.Model.Blur()
}

func (c *composerEditor) SetStyles(s textarea.Styles) {
	c.markDirty(false)
	c.Model.SetStyles(s)
}

func (c *composerEditor) updateMsg(msg tea.Msg) tea.Cmd {
	c.restoreViewport()
	var cmd tea.Cmd
	c.Model, cmd = c.Model.Update(msg)
	if v := c.Model.Value(); v != c.text {
		c.indexText(v)
	}
	c.markDirty(true)
	return cmd
}

func (c *composerEditor) cachedViewLines() []string {
	if !c.cachedValid || c.cachedRev != c.rev {
		if c.tailDirty && c.atEnd() && !c.HasSelection() && c.text != "" {
			c.cachedLines, c.cachedCursor = c.layoutTail(c.Width(), c.Height(), c.Focused())
		} else {
			c.cachedLines = strings.Split(c.Model.View(), "\n")
			c.cachedCursor = c.Model.Cursor()
		}
		c.cachedRev = c.rev
		c.cachedValid = true
	}
	return c.cachedLines
}

func (c *composerEditor) cachedCursorCopy() *tea.Cursor {
	if !c.cachedValid || c.cachedRev != c.rev {
		c.cachedViewLines()
	}
	if c.cachedCursor == nil {
		return nil
	}
	cp := *c.cachedCursor
	return &cp
}

func (c *composerEditor) draft() composerDraft {
	return composerDraft{c.text, c.pastes, c.lastPaste}
}

func (c *composerEditor) adopt(d composerDraft) {
	c.pastes, c.lastPaste = d.pastes, d.lastPaste
}

func (c *composerEditor) Reset() {
	c.Model.Reset()
	c.adopt(composerDraft{})
	c.indexText("")
	c.markDirty(true)
}

func (c *composerEditor) SetValue(s string) { c.setDraftAt(composerDraft{text: s}, len(s)) }

func (c *composerEditor) setDraftAt(d composerDraft, at int) {
	c.tailDirty = false
	if at == len(d.text) {
		c.Model.SetValue(d.text)
	} else {
		// Insert a prefix in front of the suffix to leave the caret at the edit.
		c.Model.SetValue(d.text[at:])
		c.MoveToBegin()
		c.InsertString(d.text[:at])
	}
	c.adopt(d)
	c.Model, _ = c.Model.Update(nil)
	c.indexText(c.Model.Value())
	c.markDirty(true)
}

func (c *composerEditor) resize(width, maxRows int) {
	if !c.sizeDirty && c.lastWidth == width && c.lastMaxRows == maxRows && c.Width() == width {
		return
	}
	w, h := c.Width(), c.Height()
	if c.tailDirty && w == width && !c.HasSelection() && c.text != "" {
		rows, cur := c.layoutTail(width, maxRows, c.Focused())
		used := max(1, len(rows))
		if h != used {
			c.SetHeight(used)
			c.rev++
		}
		c.cachedLines = rows
		c.cachedCursor = cur
		c.cachedRev = c.rev
		c.cachedValid = true
		c.lastWidth, c.lastMaxRows, c.sizeDirty = width, maxRows, false
		return
	}
	c.restoreViewport()
	if w == width && len(c.lines) >= maxRows {
		// Already has at least maxRows logical lines; avoid a full textarea rewrap.
		if h != maxRows {
			c.SetHeight(maxRows)
			c.Model, _ = c.Model.Update(nil)
			c.rev++
			c.cachedValid = false
		}
		c.lastWidth, c.lastMaxRows, c.sizeDirty = width, maxRows, false
		return
	}
	// Let the textarea measure its own soft wraps, including a caret-only
	// row when text fills the width exactly. MaxHeight also limits newline
	// keys in Bubbles, so apply it only while measuring the viewport.
	c.DynamicHeight, c.MaxHeight = true, maxRows
	c.SetWidth(width)
	c.DynamicHeight, c.MaxHeight = false, 0
	if w != c.Width() || h != c.Height() {
		c.Model, _ = c.Model.Update(nil)
		c.rev++
		c.cachedValid = false
	}
	c.lastWidth, c.lastMaxRows, c.sizeDirty = width, maxRows, false
}

func (c *composerEditor) atVisualEdge(up bool) bool {
	c.restoreViewport()
	info := c.LineInfo()
	if up {
		return c.Line() == 0 && info.RowOffset == 0
	}
	return c.Line() == c.LineCount()-1 && info.RowOffset+1 >= info.Height
}

func composerByteAt(s string, row, col int) int {
	at := 0
	for range row {
		i := strings.IndexByte(s[at:], '\n')
		if i < 0 {
			return len(s)
		}
		at += i + 1
	}
	for i, r := range s[at:] {
		if col == 0 || r == '\n' {
			return at + i
		}
		col--
	}
	return len(s)
}

func (c *composerEditor) caret(s string) int { return composerByteAt(s, c.Line(), c.Column()) }

func (c *composerEditor) selection(s string, at int) (start, end int, selected bool) {
	if a, b, ok := c.Selection(); ok {
		return composerByteAt(s, a.Row, a.Col), composerByteAt(s, b.Row, b.Col), true
	}
	return at, at, false
}

func (c *composerEditor) insert(d composerDraft) bool {
	if d.text == "" {
		return true
	}
	c.restoreViewport()
	old := c.draft()
	at := c.caret(old.text)
	start, end, _ := c.selection(old.text, at)
	a, b := old.cover(start, end)
	next := old.splice(a, b, d)
	if !next.fits() {
		return false
	}
	if a != start || b != end {
		c.setDraftAt(next, a+len(d.text))
	} else {
		c.Model, _ = c.Model.Update(tea.PasteMsg{Content: d.text})
	}
	if c.Model.Value() != next.text {
		// Bubbles also caps logical lines; never keep only part of a paste.
		c.setDraftAt(old, at)
		return false
	}
	c.adopt(next)
	c.indexText(next.text)
	c.markDirty(true)
	return true
}

func (c *composerEditor) replaceAt(start, end int, insert string, cursorOffset int) bool {
	c.restoreViewport()
	old := c.draft()
	if start < 0 || end < start || end > len(old.text) || old.overlapsPaste(start, end) {
		return false
	}
	next := old.splice(start, end, composerDraft{text: insert})
	if !next.fits() {
		return false
	}
	c.setDraftAt(next, start+cursorOffset)
	return true
}

func (c *composerEditor) updateKey(k tea.KeyPressMsg) tea.Cmd {
	if c.appendKey(k) {
		return nil
	}
	c.restoreViewport()
	var cmd tea.Cmd
	if len(c.pastes) == 0 {
		c.Model, cmd = c.Model.Update(k)
		c.indexText(c.Model.Value())
		c.markDirty(true)
		return cmd
	}

	keys := c.KeyMap
	switch {
	case key.Matches(k, keys.InsertNewline):
		c.insert(composerDraft{text: "\n"})
		return nil
	case k.Text != "" && k.Mod&^tea.ModShift == 0:
		c.insert(composerDraft{text: inlineComposerText(sanitizeComposerText(k.Text))})
		return nil
	}

	old := c.draft()
	at := c.caret(old.text)
	start, end, selected := c.selection(old.text, at)
	if key.Matches(k, keys.CopySelection) && selected {
		a, b := old.cover(start, end)
		return tea.SetClipboard(old.expandedRange(a, b))
	}
	c.Model, cmd = c.Model.Update(k)
	after := c.Model.Value()
	if after != old.text {
		removed := len(old.text) - len(after)
		back := key.Matches(k, keys.DeleteCharacterBackward, keys.DeleteWordBackward, keys.DeleteBeforeCursor)
		forward := key.Matches(k, keys.DeleteCharacterForward, keys.DeleteWordForward, keys.DeleteAfterCursor)
		var insert string
		if back || forward {
			// Anchor deletions to the caret/selection. Diffing alone cannot
			// distinguish identical literal text next to a real marker.
			if !selected {
				if back {
					start -= removed
				} else {
					end += removed
				}
			}
			if start < 0 || end > len(old.text) || start > end || !strings.HasPrefix(after, old.text[:start]) || after[start:] != old.text[end:] {
				c.setDraftAt(old, at)
				return cmd
			}
		} else {
			start, end, insert = changedComposerRange(old.text, after)
		}
		a, b := old.cover(start, end)
		if !back && !forward && (a != start || b != end) {
			// Case changes and transposition must not rewrite a marker.
			c.setDraftAt(old, at)
			return cmd
		}
		next := old.splice(a, b, composerDraft{text: insert})
		if !next.fits() {
			c.setDraftAt(old, at)
			return cmd
		}
		if next.text != after {
			c.setDraftAt(next, a)
		} else {
			c.adopt(next)
			c.indexText(next.text)
		}
		after = next.text
	}
	c.skipMarker(after, at)
	c.markDirty(true)
	return cmd
}

func changedComposerRange(before, after string) (start, end int, insert string) {
	for start < min(len(before), len(after)) && before[start] == after[start] {
		start++
	}
	for start > 0 && start < len(before) && !utf8.RuneStart(before[start]) {
		start--
	}
	end, tail := len(before), len(after)
	for end > start && tail > start && before[end-1] == after[tail-1] {
		end, tail = end-1, tail-1
	}
	for end < len(before) && !utf8.RuneStart(before[end]) {
		end, tail = end+1, tail+1
	}
	return start, end, after[start:tail]
}

// Snap caret and selection movement over a whole marker. Use Bubbles' own
// selection movements to keep the selection anchor in place.
func (c *composerEditor) skipMarker(s string, from int) {
	at := c.caret(s)
	for _, p := range c.pastes {
		if at <= p.start {
			break
		}
		if at >= p.end {
			continue
		}
		code, target := tea.KeyRight, p.end
		if at < from {
			code, target = tea.KeyLeft, p.start
		}
		var mod tea.KeyMod
		if c.HasSelection() {
			mod = tea.ModShift
		} else {
			c.SetCursorColumn(c.Column() + target - at) // marker labels are ASCII
			at = c.caret(s)
		}
		for at > p.start && at < p.end {
			c.Model, _ = c.Model.Update(tea.KeyPressMsg{Code: code, Mod: mod})
			next := c.caret(s)
			if at == next {
				break
			}
			at = next
		}
		return
	}
}

type composerClipboardMsg struct {
	threadID sdk.ID
	content  string
	err      error
}

func readComposerClipboard(id sdk.ID) tea.Cmd {
	return func() tea.Msg {
		s, err := clipboard.ReadAll()
		if err != nil {
			return composerClipboardMsg{threadID: id, err: err}
		}
		return composerClipboardMsg{threadID: id, content: s}
	}
}
