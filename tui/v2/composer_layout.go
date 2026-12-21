package v2

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/tui/internal/text"
)

type composerLine struct {
	start int // byte offset in c.text
	width int
	count int      // total wrapped rows, including caret-only row; 0 if unmeasured
	rows  []string // wrapped rows, bottom to top
	depth int
	x     int // caret cell at end of line
	ascii composerASCIIWrap
}

func (l *composerLine) atWidth(width int) *composerLine {
	if l.width != width {
		*l = composerLine{start: l.start, width: width}
	}
	return l
}

// composerASCIIWrap tracks committed row breaks separately from the unfinished
// word and trailing caret cell. Appending a key only scans the new bytes.
type composerASCIIWrap struct {
	starts        []int
	scanned, word int
	unicode       bool
}

func (a *composerASCIIWrap) advance(s string, width int) bool {
	if a.unicode {
		return false
	}
	if a.starts == nil {
		a.starts = append(a.starts, 0)
	}
	for i := a.scanned; i < len(s); i++ {
		ch := s[i]
		if ch < ' ' || ch > '~' {
			a.unicode = true
			return false
		}
		start := a.starts[len(a.starts)-1]
		if ch == ' ' {
			if i+1-start > width {
				a.starts = append(a.starts, a.word)
			}
			a.word = i + 1
		} else if i+1-a.word == width {
			if a.word > start {
				a.starts = append(a.starts, a.word)
			}
			a.word = i + 1
		}
	}
	a.scanned = len(s)
	return true
}

func (a *composerASCIIWrap) tail(s string, width, depth int, rows []string) ([]string, int, int) {
	end := len(s)
	x, count := end-a.starts[len(a.starts)-1], len(a.starts)
	if x >= width {
		cut := end
		if x > width {
			cut = a.word
		}
		if depth > 0 {
			rows = append(rows, s[cut:end])
		}
		x, end = end-cut, cut
		count++
	}
	for i := len(a.starts) - 1; i >= 0 && len(rows) < depth; i-- {
		start := a.starts[i]
		rows = append(rows, s[start:end])
		end = start
	}
	return rows, x, count
}

func (c *composerEditor) lineText(row int) string {
	start := c.lines[row].start
	end := len(c.text)
	if row+1 < len(c.lines) {
		end = c.lines[row+1].start - 1
	}
	return c.text[start:end]
}

func (c *composerEditor) indexText(s string) {
	c.text = s
	c.appended = nil
	c.tailDirty = false
	if c.lines == nil {
		c.lines = make([]composerLine, 0, 8)
	}
	c.lines = c.lines[:0]
	c.lines = append(c.lines, composerLine{start: 0})
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			c.lines = append(c.lines, composerLine{start: i + 1})
		}
	}
	c.tailColumn = utf8.RuneCountInString(c.lineText(len(c.lines) - 1))
}

func (c *composerEditor) atEnd() bool {
	if len(c.lines) == 0 {
		return true
	}
	return c.Line() == len(c.lines)-1 && c.Column() == c.tailColumn
}

func (c *composerEditor) restoreViewport() {
	if c.tailDirty {
		c.tailDirty = false
		c.Model, _ = c.Model.Update(nil)
		c.cachedValid = false
	}
}

func (c *composerEditor) expandedBytes() int {
	size := len(c.text)
	for _, p := range c.pastes {
		size += len(p.body) - (p.end - p.start)
	}
	return size
}

// appendKey handles plain typing at EOF in O(delta) bytes without asking
// Bubbles textarea to count all runes or re-wrap the full draft.
func (c *composerEditor) appendKey(k tea.KeyPressMsg) bool {
	if !c.Focused() || c.VirtualCursor() || c.HasSelection() || !c.atEnd() ||
		k.Mod&^tea.ModShift != 0 || k.Text == "" || len(k.Text) > maxComposerBytes-len(c.text) || !utf8.ValidString(k.Text) {
		return false
	}
	for _, r := range k.Text {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return false
		}
	}
	if len(c.pastes) != 0 && len(k.Text)+c.expandedBytes() > maxComposerBytes {
		return false
	}
	if len(c.lines) == 0 {
		c.indexText(c.Model.Value())
	}
	limit := c.CharLimit
	c.CharLimit = 0
	c.InsertString(k.Text)
	c.CharLimit = limit
	if c.appended == nil {
		c.appended = &strings.Builder{}
		c.appended.Grow(len(c.text) + len(k.Text) + 64)
		c.appended.WriteString(c.text)
	}
	c.appended.WriteString(k.Text)
	c.text = c.appended.String()
	c.tailColumn = c.Column()
	last := &c.lines[len(c.lines)-1]
	last.depth, last.count = 0, 0
	c.tailDirty = true
	c.markDirty(true)
	return true
}

func (c *composerEditor) wrapLine(row, width, depth int) *composerLine {
	line := c.lines[row].atWidth(width)
	if line.count != 0 && line.depth >= depth {
		return line
	}
	s := c.lineText(row)
	line.rows = line.rows[:0]
	if line.ascii.advance(s, width) {
		line.rows, line.x, line.count = line.ascii.tail(s, width, depth, line.rows)
	} else {
		if c.wrapModel == nil {
			wrap := textarea.New()
			wrap.Prompt = ""
			wrap.ShowLineNumbers = false
			wrap.CharLimit = maxComposerBytes
			wrap.MaxHeight = 0
			wrap.SetStyles(textarea.Styles{})
			wrap.SetVirtualCursor(false)
			wrap.Focus()
			c.wrapModel = &wrap
		}
		wrap := c.wrapModel
		if wrap.Width() != width {
			wrap.SetWidth(width)
		}
		wrap.SetValue(s)
		info := wrap.LineInfo()
		line.count, line.x = info.Height, info.CharOffset
		if n := min(depth, info.Height); n > 0 {
			if wrap.Height() != n {
				wrap.SetHeight(n)
			}
			*wrap, _ = wrap.Update(nil)
			rows := strings.SplitN(wrap.View(), "\n", n+1)
			for i := n - 1; i >= 0; i-- {
				line.rows = append(line.rows, rows[i])
			}
		}
	}
	line.depth = depth
	return line
}

func (c *composerEditor) layoutTail(width, maxRows int, focused bool) ([]string, *tea.Cursor) {
	width, maxRows = max(1, width), max(1, maxRows)
	rows := make([]string, maxRows)
	used, x := 0, 0
	for i := len(c.lines) - 1; i >= 0 && used < maxRows; i-- {
		left := maxRows - used
		line := c.wrapLine(i, width, left)
		if i == len(c.lines)-1 {
			x = line.x
		}
		for _, s := range line.rows[:min(left, len(line.rows))] {
			used++
			rows[maxRows-used] = text.Fit(s, width)
		}
	}
	var caret *tea.Cursor
	if focused {
		caret = tea.NewCursor(x, used-1)
		style := c.Styles().Cursor
		caret.Color, caret.Shape, caret.Blink = style.Color, style.Shape, style.Blink
	}
	return rows[maxRows-used:], caret
}
