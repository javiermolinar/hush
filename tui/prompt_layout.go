package tui

import (
	"strings"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
)

type promptLine struct {
	start int // byte offset in the draft
	width int
	count int      // total wrapped rows, including a caret-only row; zero if not measured
	rows  []string // wrapped rows, bottom to top
	depth int      // maximum rows requested when wrapping this line
	x     int      // caret cell at the end of the line
	ascii promptASCIIWrap
}

func (l *promptLine) atWidth(width int) *promptLine {
	if l.width != width {
		*l = promptLine{start: l.start, width: width}
	}
	return l
}

// promptASCIIWrap tracks committed row breaks separately from the unfinished
// word and the trailing caret cell. Appending a key only scans the new bytes;
// neither the earlier words nor the earlier logical lines are rewrapped.
type promptASCIIWrap struct {
	starts        []int
	scanned, word int
	unicode       bool
}

func (a *promptASCIIWrap) advance(text string, width int) bool {
	if a.unicode {
		return false
	}
	if a.starts == nil {
		a.starts = append(a.starts, 0)
	}
	for i := a.scanned; i < len(text); i++ {
		c := text[i]
		if c < ' ' || c > '~' {
			a.unicode = true
			return false
		}
		start := a.starts[len(a.starts)-1]
		if c == ' ' {
			if i+1-start > width {
				a.starts = append(a.starts, a.word)
			}
			a.word = i + 1
		} else if i+1-a.word == width {
			// A full-width word (or a piece of a longer word) stands
			// alone. Subsequent bytes start a fresh pending word.
			if a.word > start {
				a.starts = append(a.starts, a.word)
			}
			a.word = i + 1
		}
	}
	a.scanned = len(text)
	return true
}

func (a *promptASCIIWrap) tail(text string, width, depth int, rows []string) ([]string, int, int) {
	end := len(text)
	x, count := end-a.starts[len(a.starts)-1], len(a.starts)
	if x >= width {
		// The unfinished word can move to a new row as it grows. At
		// exactly the width, the caret occupies a row of its own.
		cut := end
		if x > width {
			cut = a.word
		}
		if depth > 0 {
			rows = append(rows, text[cut:end])
		}
		x, end = end-cut, cut
		count++
	}
	for i := len(a.starts) - 1; i >= 0 && len(rows) < depth; i-- {
		start := a.starts[i]
		rows = append(rows, text[start:end])
		end = start
	}
	return rows, x, count
}

type promptLayoutKey struct {
	width, height     int
	line, column      int
	focused, selected bool
}

type promptLayout struct {
	key    promptLayoutKey
	rows   []string
	cursor *tea.Cursor
	wrap   *textarea.Model // Bubbles-compatible layout for one Unicode line
}

func (p *promptEditor) layout() ([]string, *tea.Cursor) {
	key := promptLayoutKey{
		width: p.area.Width(), height: p.area.Height(),
		line: p.area.Line(), column: p.area.Column(), focused: p.area.Focused(), selected: p.area.HasSelection(),
	}
	memo := p.memo
	if memo.rows == nil || memo.key != key {
		memo.key = key
		if p.tailDirty && p.atEnd() && !key.selected && !p.area.VirtualCursor() && p.area.Placeholder == "" {
			memo.rows, memo.cursor = p.layoutTail(key)
		} else {
			memo.rows, memo.cursor = p.textareaLayout(key.height)
		}
	}
	return memo.rows, memo.cursor
}

func (p *promptEditor) wrapLine(row, width, depth int) *promptLine {
	line := p.lines[row].atWidth(width)
	if line.count != 0 && line.depth >= depth {
		return line
	}
	text := p.lineText(row)
	line.rows = line.rows[:0]
	if line.ascii.advance(text, width) {
		line.rows, line.x, line.count = line.ascii.tail(text, width, depth, line.rows)
	} else {
		// Use the textarea's grapheme layout for this logical line.
		if p.memo.wrap == nil {
			wrap := newPromptArea()
			wrap.SetVirtualCursor(false)
			wrap.Focus()
			p.memo.wrap = &wrap
		}
		wrap := p.memo.wrap
		if wrap.Width() != width {
			wrap.SetWidth(width)
		}
		wrap.SetValue(text)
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

func (p *promptEditor) layoutTail(key promptLayoutKey) ([]string, *tea.Cursor) {
	width, height := max(1, key.width), max(1, key.height)
	// At EOF the viewport ends on the caret row. Walk backwards only
	// until that viewport is filled and only pad the rows we will show.
	rows := make([]string, height)
	used, x := 0, 0
	for i := len(p.lines) - 1; i >= 0 && used < height; i-- {
		left := height - used
		line := p.wrapLine(i, width, left)
		if i == len(p.lines)-1 {
			x = line.x
		}
		for _, text := range line.rows[:min(left, len(line.rows))] {
			used++
			rows[height-used] = fit(text, width)
		}
	}
	var caret *tea.Cursor
	if key.focused {
		caret = tea.NewCursor(x, used-1)
		style := p.area.Styles().Cursor
		caret.Color, caret.Shape, caret.Blink = style.Color, style.Shape, style.Blink
	}
	return rows[height-used:], caret
}

func (p *promptEditor) textareaLayout(maxRows int) ([]string, *tea.Cursor) {
	view := p.area.View()
	caret := p.area.Cursor()
	width := p.area.Width()
	maxRows = min(maxRows, p.area.Height())
	// The textarea pads the end of the viewport. Count visible input rows,
	// including a caret-only row, using the textarea's wrap geometry.
	start, n := 0, -p.area.ScrollYOffset()
	if caret != nil {
		// Use the last wrapped row of the caret's logical line as a starting
		// point, so normal edits don't have to remeasure preceding lines.
		info := p.area.LineInfo()
		start = p.area.Line() + 1
		n = caret.Position.Y + info.Height - info.RowOffset
	}
	for i := start; n < maxRows && i < len(p.lines); i++ {
		n += p.wrapLine(i, width, 0).count
	}
	n = max(1, min(maxRows, n))
	rows := strings.SplitN(view, "\n", n+1)
	return rows[:min(n, len(rows))], caret
}
