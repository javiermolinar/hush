package v2

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

// renderRoundedTopBorder renders a rounded top border line of exact width cells,
// optionally embedding a left title and right badge cleanly inside the rule.
func renderRoundedTopBorder(leftTitle, rightMeta string, width int, pal *theme.Palette, focused bool) string {
	if width <= 0 {
		return ""
	}
	st := pal.V2()
	tl, tr, ink := st.MutedTopLeft, st.MutedTopRight, st.MutedHorizInk
	if focused {
		tl, tr, ink = st.FocusTopLeft, st.FocusTopRight, st.FocusHorizInk
	}
	if width == 1 {
		return tl
	}
	if width == 2 {
		return tl + tr
	}
	innerW := width - 2
	if leftTitle == "" && rightMeta == "" {
		return tl + ink.Paint(strings.Repeat("─", innerW)) + tr
	}

	leftPart := ""
	if leftTitle != "" {
		leftPart = " " + leftTitle + " "
	}
	rightPart := ""
	if rightMeta != "" {
		rightPart = " " + rightMeta + " "
	}

	rw := text.Width(rightPart)
	if rw > innerW-2 {
		rightPart = ""
		rw = 0
	}
	leadDash := 1
	if innerW < 4 {
		leadDash = 0
	}
	trailDash := 1
	if innerW < 4 {
		trailDash = 0
	}
	availLeft := innerW - leadDash - trailDash - rw
	if availLeft < 0 {
		availLeft = 0
	}
	lw := text.Width(leftPart)
	if lw > availLeft {
		if availLeft <= 2 {
			leftPart = ""
			lw = 0
		} else {
			leftPart = " " + text.Truncate(strings.TrimSpace(leftTitle), availLeft-2) + " "
			lw = text.Width(leftPart)
		}
	}
	midDash := max(0, innerW-leadDash-lw-rw-trailDash)
	var b strings.Builder
	b.Grow(width * 2)
	b.WriteString(tl)
	if leadDash > 0 {
		b.WriteString(ink.Paint(strings.Repeat("─", leadDash)))
	}
	b.WriteString(leftPart)
	if midDash > 0 {
		b.WriteString(ink.Paint(strings.Repeat("─", midDash)))
	}
	b.WriteString(rightPart)
	if trailDash > 0 {
		b.WriteString(ink.Paint(strings.Repeat("─", trailDash)))
	}
	b.WriteString(tr)
	return b.String()
}

// renderRoundedBottomBorder renders a rounded bottom border line of exact width
// cells, optionally embedding a quiet footer hint inside the bottom border.
func renderRoundedBottomBorder(footer string, width int, pal *theme.Palette, focused bool) string {
	if width <= 0 {
		return ""
	}
	st := pal.V2()
	bl, br, ink := st.MutedBottomLeft, st.MutedBottomRight, st.MutedHorizInk
	if focused {
		bl, br, ink = st.FocusBottomLeft, st.FocusBottomRight, st.FocusHorizInk
	}
	if width == 1 {
		return bl
	}
	if width == 2 {
		return bl + br
	}
	innerW := width - 2
	if footer == "" || innerW < 6 {
		return bl + ink.Paint(strings.Repeat("─", innerW)) + br
	}
	label := " " + footer + " "
	lw := text.Width(label)
	if lw > innerW-2 {
		label = " " + text.Truncate(footer, innerW-4) + " "
		lw = text.Width(label)
	}
	rem := max(0, innerW-1-lw)
	var b strings.Builder
	b.Grow(width * 2)
	b.WriteString(bl)
	b.WriteString(ink.Paint("─"))
	b.WriteString(label)
	if rem > 0 {
		b.WriteString(ink.Paint(strings.Repeat("─", rem)))
	}
	b.WriteString(br)
	return b.String()
}

// renderRoundedFrameRow wraps a single inner line of width-2 cells with left
// and right vertical rounded-border glyphs.
func renderRoundedFrameRow(inner string, innerW int, pal *theme.Palette, focused bool) string {
	st := pal.V2()
	l, r := st.MutedLeftGlyph, st.MutedRightGlyph
	if focused {
		l, r = st.FocusLeftGlyph, st.FocusRightGlyph
	}
	return l + text.Fit(inner, innerW) + r
}

// renderPillBar composes a single-row segmented Lip Gloss status bar of exact
// width cells: a left state pill (highest priority), a single uniform tinted
// middle strip carrying optional left activity text and right-aligned inline
// metadata, and flush right-edge anchor pills with zero unpainted gaps.
func renderPillBar(left, midLeft, midRight, right string, width int, pal *theme.Palette) string {
	if width <= 0 {
		return ""
	}
	st := pal.V2()
	lw := text.Width(left)
	rw := text.Width(right)
	if lw+rw >= width {
		if lw >= width {
			return text.Fit(left, width)
		}
		availR := max(0, width-lw)
		return left + text.Fit(right, availR)
	}

	rem := width - lw - rw
	mrw := text.Width(midRight)
	if mrw > rem {
		midRight = ""
		mrw = 0
	}
	availML := rem - mrw
	if midLeft != "" && midRight != "" && availML > 1 {
		availML-- // keep at least 1 cell gap between midLeft and midRight
	}
	mlw := text.Width(midLeft)
	if mlw > availML {
		if availML <= 2 {
			midLeft = ""
			mlw = 0
		} else {
			midLeft = text.Truncate(midLeft, availML)
			mlw = text.Width(midLeft)
		}
	}
	gap := max(0, rem-mlw-mrw)
	midFit := midLeft + text.Spaces(gap) + midRight
	if st.StatusStripInk != "" {
		midFit = theme.Surface(midFit, st.StatusStripInk)
	}
	return left + midFit + right
}

// paintModalSurface applies the modal background surface across every line of
// a rendered Lip Gloss modal box using theme.Surface so nested \x1b[m resets
// from inner styled titles and buttons never leave unpainted background gaps.
func paintModalSurface(rendered string, pal *theme.Palette) string {
	st := pal.V2()
	if st.ModalBarInk == "" || rendered == "" {
		return rendered
	}
	lines := strings.Split(rendered, "\n")
	boxW := 0
	for _, l := range lines {
		if w := text.Width(l); w > boxW {
			boxW = w
		}
	}
	for i, l := range lines {
		lines[i] = theme.Surface(text.Fit(l, boxW), st.ModalBarInk)
	}
	return strings.Join(lines, "\n")
}

func blockWidth(s string) int {
	w := 0
	for _, line := range strings.Split(s, "\n") {
		if lw := text.Width(line); lw > w {
			w = lw
		}
	}
	return w
}

type overlayBorderCacheKey struct {
	width     int
	themeRev  uint64
	title     string
	rightMeta string
	footer    string
}

type modalCompositeCacheKey struct {
	frameRev uint64
	modalStr string
	vpStartY int
	vpHeight int
	width    int
	themeRev uint64
}

func (o *OverlayModel) compositeCachedModal(backdrop []string, modalBlock string, frameRev uint64, vpStartY, vpHeight, width int, pal *theme.Palette) []string {
	var themeRev uint64
	if pal != nil {
		themeRev = pal.Revision
	}
	ck := modalCompositeCacheKey{
		frameRev: frameRev,
		modalStr: modalBlock,
		vpStartY: vpStartY,
		vpHeight: vpHeight,
		width:    width,
		themeRev: themeRev,
	}
	if o.modalCompOK && o.modalCompKey == ck && len(o.modalCompRows) == len(backdrop) {
		return o.modalCompRows
	}
	rows := compositeCenteredModal(backdrop, modalBlock, vpStartY, vpHeight, width, pal)
	o.modalCompKey = ck
	o.modalCompRows = rows
	o.modalCompOK = true
	return rows
}

// compositeCenteredModal overlays a Lip Gloss rounded modal block centered inside
// the [vpStartY, vpStartY+vpHeight) slice of backdrop rows while dimming the
// visible transcript backdrop behind it.
func compositeCenteredModal(backdrop []string, modalBlock string, vpStartY, vpHeight, width int, pal *theme.Palette) []string {
	if len(backdrop) == 0 || vpHeight <= 0 || width <= 0 {
		return backdrop
	}
	out := make([]string, len(backdrop))
	copy(out, backdrop)

	modalLines := strings.Split(modalBlock, "\n")
	if len(modalLines) > vpHeight {
		modalLines = modalLines[:vpHeight]
	}
	modalW := 0
	for _, ml := range modalLines {
		if w := text.Width(ml); w > modalW {
			modalW = w
		}
	}
	if modalW > width {
		modalW = width
	}

	topY := vpStartY + max(0, (vpHeight-len(modalLines))/2)
	leftX := max(0, (width-modalW)/2)
	rightX := min(width, leftX+modalW)

	// Dim the transcript rows behind the modal so the rounded dialog stands out.
	vpEnd := min(len(out), vpStartY+vpHeight)
	for y := vpStartY; y < vpEnd; y++ {
		plain := ansi.Strip(out[y])
		dimRow := pal.Ink(theme.RoleQuiet, text.Fit(plain, width))
		if y >= topY && y < topY+len(modalLines) {
			ml := text.Fit(modalLines[y-topY], rightX-leftX)
			var leftBg, rightBg string
			if leftX > 0 {
				leftBg = pal.Ink(theme.RoleQuiet, text.Fit(text.SliceCells(plain, 0, leftX), leftX))
			}
			if rightX < width {
				rightBg = pal.Ink(theme.RoleQuiet, text.Fit(text.SliceCells(plain, rightX, width), width-rightX))
			}
			out[y] = leftBg + ml + rightBg
		} else {
			out[y] = dimRow
		}
	}
	return out
}
