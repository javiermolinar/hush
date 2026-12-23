package theme

import (
	"image/color"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
)

// V2Styles holds prebuilt Lip Gloss v2 styles derived from a Palette revision.
// Never allocate lipgloss.NewStyle() per segment or cell in hot render paths:
// fetch the cached bundle via Palette.V2().
type V2Styles struct {
	// Unified pills (HUSH badge, state pills, model pill share one geometry;
	// model pill is the quietest, using the Chrome fill).
	PillAccent  lipgloss.Style
	PillRunning lipgloss.Style
	PillIdle    lipgloss.Style
	PillSuccess lipgloss.Style
	PillWarning lipgloss.Style
	PillError   lipgloss.Style
	PillMuted   lipgloss.Style
	PillMeta    lipgloss.Style

	// Brand & header chrome
	BrandBadge  lipgloss.Style
	BrandWave   [5]string // precolored blocks, trough to crest
	HeaderTitle lipgloss.Style

	// Centered modal dialogs & pill buttons
	ModalBox        lipgloss.Style
	ModalTitle      lipgloss.Style
	ModalBody       lipgloss.Style
	ModalMuted      lipgloss.Style
	ButtonPrimary   lipgloss.Style
	ButtonWarning   lipgloss.Style
	ButtonSuccess   lipgloss.Style
	ButtonSecondary lipgloss.Style

	// Structured panels, overlays & precomputed table styles (plan view, diff viewer, pickers)
	PanelTitle            lipgloss.Style
	BadgeCount            lipgloss.Style
	TableHeader           lipgloss.Style
	TableHeaderRight      lipgloss.Style
	TableCell             lipgloss.Style
	TableCellMuted        lipgloss.Style
	TableCellSuccess      lipgloss.Style
	TableCellSuccessRight lipgloss.Style
	TableCellWarning      lipgloss.Style
	TableCellError        lipgloss.Style
	TableCellErrorRight   lipgloss.Style
	TableSelected         lipgloss.Style
	TableSelectedRight    lipgloss.Style
	TableBorder           lipgloss.Style

	// Fast pre-styled border glyphs rendered through RoleInk so corners/sides
	// match horizontal rules byte-for-byte across TrueColor, ANSI256, ANSI16, and NO_COLOR.
	FocusLeftGlyph   string
	FocusRightGlyph  string
	FocusTopLeft     string
	FocusTopRight    string
	FocusBottomLeft  string
	FocusBottomRight string
	MutedLeftGlyph   string
	MutedRightGlyph  string
	MutedTopLeft     string
	MutedTopRight    string
	MutedBottomLeft  string
	MutedBottomRight string
	RailDividerGlyph string
	FocusHorizInk    RoleInk
	MutedHorizInk    RoleInk
}

// V2 returns the cached Lip Gloss v2 style bundle for the palette's current
// revision, rebuilding it only when the palette changes.
func (p *Palette) V2() *V2Styles {
	if p == nil {
		return buildV2Styles(nil)
	}
	if p.v2Valid && p.v2 != nil && p.v2Rev == p.Revision {
		return p.v2
	}
	s := buildV2Styles(p)
	p.v2 = s
	p.v2Rev = p.Revision
	p.v2Valid = true
	return s
}

func (p *Palette) roleColor(role Role) color.Color {
	if p == nil || p.NoColor {
		return nil
	}
	profile := p.EffectiveProfile()
	if profile == colorprofile.Ascii || profile == colorprofile.NoTTY {
		return nil
	}
	return p.Roles[role].RGB
}

func buildV2Styles(p *Palette) *V2Styles {
	s := &V2Styles{}
	rounded := lipgloss.RoundedBorder()
	profile := colorprofile.Ascii
	if p != nil {
		profile = p.EffectiveProfile()
	}

	s.BrandWave = [5]string{"▂", "▃", "▄", "▅", "▆"}
	if p == nil || p.NoColor || profile == colorprofile.Ascii || profile == colorprofile.NoTTY {
		basePill := lipgloss.NewStyle().Padding(0, 1).Bold(true)
		mutedPill := lipgloss.NewStyle().Padding(0, 1)
		s.PillAccent = basePill
		s.PillRunning = basePill
		s.PillIdle = mutedPill
		s.PillSuccess = basePill
		s.PillWarning = basePill
		s.PillError = basePill
		s.PillMuted = mutedPill
		s.PillMeta = mutedPill

		s.BrandBadge = basePill
		s.HeaderTitle = lipgloss.NewStyle().Bold(true)

		s.ModalBox = lipgloss.NewStyle().Border(rounded).Padding(1, 2)
		s.ModalTitle = lipgloss.NewStyle().Bold(true)
		s.ModalBody = lipgloss.NewStyle()
		s.ModalMuted = lipgloss.NewStyle()
		s.ButtonPrimary = lipgloss.NewStyle().Padding(0, 2).Bold(true)
		s.ButtonWarning = lipgloss.NewStyle().Padding(0, 2).Bold(true)
		s.ButtonSuccess = lipgloss.NewStyle().Padding(0, 2).Bold(true)
		s.ButtonSecondary = lipgloss.NewStyle().Padding(0, 2)

		s.PanelTitle = lipgloss.NewStyle().Bold(true)
		s.BadgeCount = lipgloss.NewStyle().Padding(0, 1)
		s.TableHeader = lipgloss.NewStyle().Bold(true).Padding(0, 1)
		s.TableHeaderRight = s.TableHeader.Align(lipgloss.Right)
		s.TableCell = lipgloss.NewStyle().Padding(0, 1)
		s.TableCellMuted = lipgloss.NewStyle().Padding(0, 1)
		s.TableCellSuccess = lipgloss.NewStyle().Padding(0, 1)
		s.TableCellSuccessRight = s.TableCellSuccess.Align(lipgloss.Right)
		s.TableCellWarning = lipgloss.NewStyle().Padding(0, 1)
		s.TableCellError = lipgloss.NewStyle().Padding(0, 1)
		s.TableCellErrorRight = s.TableCellError.Align(lipgloss.Right)
		s.TableSelected = lipgloss.NewStyle().Padding(0, 1).Reverse(true)
		s.TableSelectedRight = s.TableSelected.Align(lipgloss.Right)
		s.TableBorder = lipgloss.NewStyle()

		s.FocusLeftGlyph = rounded.Left
		s.FocusRightGlyph = rounded.Right
		s.FocusTopLeft = rounded.TopLeft
		s.FocusTopRight = rounded.TopRight
		s.FocusBottomLeft = rounded.BottomLeft
		s.FocusBottomRight = rounded.BottomRight
		s.MutedLeftGlyph = rounded.Left
		s.MutedRightGlyph = rounded.Right
		s.MutedTopLeft = rounded.TopLeft
		s.MutedTopRight = rounded.TopRight
		s.MutedBottomLeft = rounded.BottomLeft
		s.MutedBottomRight = rounded.BottomRight
		s.RailDividerGlyph = rounded.Left
		return s
	}

	accent := p.roleColor(RoleAccent)
	running := p.roleColor(RoleRunning)
	success := p.roleColor(RoleSuccess)
	warning := p.roleColor(RoleWarning)
	errCol := p.roleColor(RoleError)
	primary := p.roleColor(RoleNormal)
	heading := p.roleColor(RoleStrong)
	secondary := p.roleColor(RoleSecondary)
	dim := p.roleColor(RoleQuiet)
	faint := p.roleColor(RoleFaint)

	fills := p.Fills
	chromeBg := p.Chrome
	highlightBg := p.Highlight

	// The crest matches the badge; lower blocks fade toward the header surface.
	waveBG := chromeBg
	if waveBG == nil {
		waveBG = p.Background
	}
	for level, block := range s.BrandWave {
		ink := p.Roles[RoleAccent].Ink
		if accent != nil && waveBG != nil && (profile == colorprofile.TrueColor || profile == colorprofile.ANSI256) {
			height := float64(level) / float64(len(s.BrandWave)-1)
			c := Blend(waveBG, accent, 0.5+0.5*height)
			ink.Start = ansi.NewStyle().ForegroundColor(profile.Convert(c)).String()
		}
		s.BrandWave[level] = ink.Paint(block)
	}

	// Shared pill helper: all pills share Padding(0, padX) geometry.
	// Solid pills use pure black/white contrastEndpoint (>= 4.58:1 on sRGB),
	// degraded cleanly via lipgloss.Complete(profile) for 256-color and ANSI.
	complete := lipgloss.Complete(profile)
	pillBlack := complete(lipgloss.Black, lipgloss.Color("16"), color.Black)
	pillWhite := complete(lipgloss.BrightWhite, lipgloss.Color("231"), color.White)
	makeSolidPill := func(bg color.Color, fgFallback color.Color, padX int) lipgloss.Style {
		st := lipgloss.NewStyle().Padding(0, padX).Bold(true)
		if fills && bg != nil {
			fg := pillBlack
			if contrastEndpoint(bg) == color.White {
				fg = pillWhite
			}
			if profile != colorprofile.TrueColor || ContrastRatio(contrastEndpoint(bg), bg) >= MinTextContrast {
				return st.Background(bg).Foreground(fg)
			}
		}
		if fgFallback != nil {
			st = st.Foreground(fgFallback)
		}
		return st
	}

	makeSoftPill := func(bg color.Color, fg color.Color, bold bool, padX int) lipgloss.Style {
		st := lipgloss.NewStyle().Padding(0, padX)
		if bold {
			st = st.Bold(true)
		}
		if fills && bg != nil {
			st = st.Background(bg)
		}
		if fg != nil {
			st = st.Foreground(fg)
		}
		return st
	}

	// Unified pills (HUSH, THINKING, RUNNING, model pill share one geometry;
	// quiet pills use the Chrome surface so no extra grey tones are introduced).
	s.BrandBadge = makeSolidPill(accent, accent, 1)
	s.PillAccent = makeSolidPill(accent, accent, 1)
	s.PillRunning = makeSolidPill(running, running, 1)
	s.PillSuccess = makeSolidPill(success, success, 1)
	s.PillWarning = makeSolidPill(warning, warning, 1)
	s.PillError = makeSolidPill(errCol, errCol, 1)
	s.PillIdle = makeSoftPill(chromeBg, secondary, true, 1)
	s.PillMuted = makeSoftPill(chromeBg, secondary, false, 1)
	s.PillMeta = makeSoftPill(chromeBg, dim, false, 1) // quietest pill

	// Header title: Primary + bold
	s.HeaderTitle = lipgloss.NewStyle().Bold(true)
	if heading != nil {
		s.HeaderTitle = s.HeaderTitle.Foreground(heading)
	}

	// Centered modal dialogs & pill buttons (background painted via Palette.PaintChrome)
	s.ModalBox = lipgloss.NewStyle().Border(rounded).Padding(1, 2)
	if accent != nil {
		s.ModalBox = s.ModalBox.BorderForeground(accent)
	}
	s.ModalTitle = lipgloss.NewStyle().Bold(true)
	if heading != nil {
		s.ModalTitle = s.ModalTitle.Foreground(heading)
	}
	s.ModalBody = lipgloss.NewStyle()
	if primary != nil {
		s.ModalBody = s.ModalBody.Foreground(primary)
	}
	s.ModalMuted = lipgloss.NewStyle()
	if dim != nil {
		s.ModalMuted = s.ModalMuted.Foreground(dim)
	}

	s.ButtonPrimary = makeSolidPill(accent, accent, 2)
	s.ButtonWarning = makeSolidPill(warning, warning, 2)
	s.ButtonSuccess = makeSolidPill(success, success, 2)
	s.ButtonSecondary = makeSoftPill(highlightBg, secondary, false, 2)

	// Structured panels, overlays & precomputed table styles
	s.PanelTitle = lipgloss.NewStyle().Bold(true)
	if heading != nil {
		s.PanelTitle = s.PanelTitle.Foreground(heading)
	}
	s.BadgeCount = makeSoftPill(chromeBg, dim, false, 1)

	s.TableHeader = lipgloss.NewStyle().Bold(true).Padding(0, 1)
	if secondary != nil {
		s.TableHeader = s.TableHeader.Foreground(secondary)
	}
	s.TableHeaderRight = s.TableHeader.Align(lipgloss.Right)

	s.TableCell = lipgloss.NewStyle().Padding(0, 1)
	if primary != nil {
		s.TableCell = s.TableCell.Foreground(primary)
	}
	s.TableCellMuted = lipgloss.NewStyle().Padding(0, 1)
	if dim != nil {
		s.TableCellMuted = s.TableCellMuted.Foreground(dim)
	}
	s.TableCellSuccess = lipgloss.NewStyle().Padding(0, 1)
	if success != nil {
		s.TableCellSuccess = s.TableCellSuccess.Foreground(success)
	}
	s.TableCellSuccessRight = s.TableCellSuccess.Align(lipgloss.Right)

	s.TableCellWarning = lipgloss.NewStyle().Padding(0, 1)
	if warning != nil {
		s.TableCellWarning = s.TableCellWarning.Foreground(warning)
	}
	s.TableCellError = lipgloss.NewStyle().Padding(0, 1)
	if errCol != nil {
		s.TableCellError = s.TableCellError.Foreground(errCol)
	}
	s.TableCellErrorRight = s.TableCellError.Align(lipgloss.Right)

	// Selected row uses Highlight surface (or reverse video when fills off), never bolding whole rows.
	s.TableSelected = lipgloss.NewStyle().Padding(0, 1)
	if fills && highlightBg != nil {
		s.TableSelected = s.TableSelected.Background(highlightBg)
		if primary != nil {
			s.TableSelected = s.TableSelected.Foreground(primary)
		}
	} else {
		s.TableSelected = s.TableSelected.Reverse(true)
	}
	s.TableSelectedRight = s.TableSelected.Align(lipgloss.Right)

	s.TableBorder = lipgloss.NewStyle()
	if faint != nil {
		s.TableBorder = s.TableBorder.Foreground(faint)
	}

	// Pre-rendered border glyphs via RoleInk (Faint for muted decoration, Blue for focus).
	s.FocusHorizInk = p.Roles[RoleAccent].Ink
	s.MutedHorizInk = p.Roles[RoleFaint].Ink
	s.FocusLeftGlyph = s.FocusHorizInk.Paint(rounded.Left)
	s.FocusRightGlyph = s.FocusHorizInk.Paint(rounded.Right)
	s.FocusTopLeft = s.FocusHorizInk.Paint(rounded.TopLeft)
	s.FocusTopRight = s.FocusHorizInk.Paint(rounded.TopRight)
	s.FocusBottomLeft = s.FocusHorizInk.Paint(rounded.BottomLeft)
	s.FocusBottomRight = s.FocusHorizInk.Paint(rounded.BottomRight)
	s.MutedLeftGlyph = s.MutedHorizInk.Paint(rounded.Left)
	s.MutedRightGlyph = s.MutedHorizInk.Paint(rounded.Right)
	s.MutedTopLeft = s.MutedHorizInk.Paint(rounded.TopLeft)
	s.MutedTopRight = s.MutedHorizInk.Paint(rounded.TopRight)
	s.MutedBottomLeft = s.MutedHorizInk.Paint(rounded.BottomLeft)
	s.MutedBottomRight = s.MutedHorizInk.Paint(rounded.BottomRight)
	s.RailDividerGlyph = p.RailDividerInk.Paint(rounded.Left)
	if s.RailDividerGlyph == "" {
		s.RailDividerGlyph = s.MutedLeftGlyph
	}

	return s
}
