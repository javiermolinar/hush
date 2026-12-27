package v2

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

type selCell struct{ x, y int }

// selRect is a renderer-published selectable region in main-pane local coordinates.
type selRect struct {
	minX, maxX int
	minY, maxY int
}

func (r selRect) contains(x, y int) bool {
	return x >= r.minX && x <= r.maxX && y >= r.minY && y <= r.maxY
}

type paneSelection struct {
	from, to           selCell
	dragging, selected bool
	rect               selRect
	frameRev           uint64
	pendingToggle      transcriptToggle
}

func (s paneSelection) active() bool {
	return s.selected || (s.dragging && s.from != s.to)
}

func (s paneSelection) bounds() (selCell, selCell) {
	a, b := s.from, s.to
	if a.y > b.y || (a.y == b.y && a.x > b.x) {
		a, b = b, a
	}
	return a, b
}

func (s paneSelection) clamp(x, y int) selCell {
	if s.rect.maxX < s.rect.minX || s.rect.maxY < s.rect.minY {
		return selCell{x: max(0, x), y: max(0, y)}
	}
	return selCell{
		x: max(s.rect.minX, min(s.rect.maxX, x)),
		y: max(s.rect.minY, min(s.rect.maxY, y)),
	}
}

func (s paneSelection) span(y int) (int, int, bool) {
	a, b := s.bounds()
	if y < a.y || y > b.y {
		return 0, 0, false
	}
	lo, hi := s.rect.minX, s.rect.maxX+1
	if a.y == y {
		lo = max(s.rect.minX, min(a.x, s.rect.maxX+1))
	}
	if b.y == y {
		hi = max(s.rect.minX, min(b.x+1, s.rect.maxX+1))
	}
	return lo, hi, lo < hi
}

func (m *Model) mainPaneOriginX() int {
	if m.layout == LayoutWide {
		return m.railWidth() + 1
	}
	return 0
}

func (m *Model) mainPaneWidth() int {
	if m.layout == LayoutWide {
		return m.mainWidth()
	}
	return m.width
}

// selectableRectAt returns the renderer-published selectable region containing
// main-pane local cell (x, y), avoiding duplicated layout math in input handlers.
func (m *Model) selectableRectAt(x, y int) (selRect, bool) {
	var rects []selRect
	switch {
	case m.overlay.Active():
		rects = m.overlay.selectableRects
	case m.mainMode == MainThread:
		rects = m.threadView.selectableRects
	case m.mainMode == MainPlan:
		rects = m.planView.selectableRects
	case m.mainMode == MainAgentLog:
		if m.lastBodyH > 2 && m.mainPaneWidth() > 0 {
			rects = []selRect{{minX: 0, maxX: m.mainPaneWidth() - 1, minY: 0, maxY: m.lastBodyH - 1}}
		}
	}
	for _, r := range rects {
		if r.contains(x, y) {
			return r, true
		}
	}
	return selRect{}, false
}

const closeLinkAndStyle = ansi.ResetStyle + "\x1b]8;;\x1b\\"

func (m *Model) paintSelection(lines []string, width int) []string {
	if !m.selection.active() || len(lines) == 0 || width <= 0 {
		return lines
	}
	out := make([]string, len(lines))
	copy(out, lines)
	a, b := m.selection.bounds()
	startY := max(0, a.y)
	endY := min(len(out)-1, b.y)
	for y := startY; y <= endY; y++ {
		lo, hi, ok := m.selection.span(y)
		if !ok {
			continue
		}
		line := text.Fit(out[y], width)
		mid := ansi.Strip(ansi.Cut(line, lo, hi))
		out[y] = ansi.Cut(line, 0, lo) + closeLinkAndStyle + theme.ReverseSelection.Paint(mid) + ansi.Cut(line, hi, width)
	}
	return out
}

func (m *Model) pickedSelection() string {
	if !m.selection.active() || len(m.lastMainLines) == 0 {
		return ""
	}
	a, b := m.selection.bounds()
	startY := max(0, a.y)
	endY := min(len(m.lastMainLines)-1, b.y)
	var rows []string
	for y := startY; y <= endY; y++ {
		lo, hi, ok := m.selection.span(y)
		if !ok {
			continue
		}
		seg := ansi.Strip(ansi.Cut(m.lastMainLines[y], lo, hi))
		rows = append(rows, strings.TrimRight(seg, " "))
	}
	return strings.Join(rows, "\n")
}
