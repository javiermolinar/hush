package theme

import (
	"image/color"

	"charm.land/lipgloss/v2"
)

// V2Styles holds prebuilt Lip Gloss v2 styles derived from a Palette revision.
// Never allocate lipgloss.NewStyle() per segment or cell in hot render paths:
// fetch the cached bundle via Palette.V2().
type V2Styles struct {
	// Status bar pills & segments
	PillAccent  lipgloss.Style
	PillIdle    lipgloss.Style
	PillSuccess lipgloss.Style
	PillWarning lipgloss.Style
	PillError   lipgloss.Style
	PillMuted   lipgloss.Style
	PillMeta    lipgloss.Style

	// Brand & header chrome
	BrandBadge  lipgloss.Style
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
	FocusHorizInk    RoleInk
	MutedHorizInk    RoleInk

	// Precomputed surface inks (empty when Fills is off)
	StatusStripInk string
	HeaderBarInk   string
	ModalBarInk    string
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

// roleColor maps a resolved Palette role to a Lip Gloss color.Color while
// honoring Hush's terminal-palette-first and truecolor rules:
// - Normal and Control stay unset (terminal default fg) unless custom RGB is active.
// - ANSI-slotted roles use lipgloss.ANSIColor(slot) when not custom/truecolor.
// - Custom RGB is emitted only when TrueColor is enabled and !NoColor.
func (p *Palette) roleColor(role Role) color.Color {
	if p == nil || p.NoColor {
		return nil
	}
	allowRGB := p.TrueColor && !p.NoColor
	res := p.Roles[role]
	def := RoleDefs[role]
	if allowRGB && res.RGB != nil {
		if res.Custom || p.SemanticTheme || role == RoleQuiet || role == RoleStrong {
			if role == RoleStrong && res.Ink.Start == def.Terminal.Start {
				return nil
			}
			return res.RGB
		}
	}
	if def.AnsiSlot != 0 {
		return lipgloss.ANSIColor(def.AnsiSlot)
	}
	if role == RoleQuiet && !allowRGB && res.Ink.Start == "\x1b[90m" {
		return lipgloss.BrightBlack
	}
	return nil
}

func buildV2Styles(p *Palette) *V2Styles {
	s := &V2Styles{}
	rounded := lipgloss.RoundedBorder()

	if p == nil || p.NoColor {
		basePill := lipgloss.NewStyle().Padding(0, 1).Bold(true)
		mutedPill := lipgloss.NewStyle().Padding(0, 1)
		s.PillAccent = basePill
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
		return s
	}

	accent := p.roleColor(RoleAccent)
	success := p.roleColor(RoleSuccess)
	warning := p.roleColor(RoleWarning)
	errCol := p.roleColor(RoleError)
	normal := p.roleColor(RoleNormal)
	strong := p.roleColor(RoleStrong)
	quiet := p.roleColor(RoleQuiet)
	control := p.roleColor(RoleControl)

	// Truecolor RGB swatches for solid pill backgrounds when Fills are enabled.
	fills := p.Fills && p.TrueColor
	accentRGB := p.Swatch(RoleAccent)
	successRGB := p.Swatch(RoleSuccess)
	warningRGB := p.Swatch(RoleWarning)
	errRGB := p.Swatch(RoleError)

	softBg := p.Soft
	keyBg := p.Key
	if keyBg == nil {
		keyBg = softBg
	}
	selectedBg := p.Selected
	if selectedBg == nil {
		selectedBg = keyBg
	}

	// Solid pill uses pure black/white contrastEndpoint (always >= 4.58:1 on sRGB)
	// and falls back to foreground-only styling when fills are off or contrast fails.
	makeSolidPill := func(bgRGB color.Color, fgFallback color.Color, padX int) lipgloss.Style {
		st := lipgloss.NewStyle().Padding(0, padX).Bold(true)
		if fills && bgRGB != nil {
			fg := contrastEndpoint(bgRGB)
			if ContrastRatio(fg, bgRGB) >= MinTextContrast {
				return st.Background(bgRGB).Foreground(fg)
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

	// Status bar pills
	s.PillAccent = makeSolidPill(accentRGB, accent, 1)
	s.PillSuccess = makeSolidPill(successRGB, success, 1)
	s.PillWarning = makeSolidPill(warningRGB, warning, 1)
	s.PillError = makeSolidPill(errRGB, errCol, 1)
	s.PillIdle = makeSoftPill(keyBg, control, true, 1)
	s.PillMuted = makeSoftPill(keyBg, normal, false, 1)
	s.PillMeta = makeSoftPill(selectedBg, strong, false, 1)
	if fills {
		s.StatusStripInk = p.SoftInk
		s.HeaderBarInk = p.RailSurfaceInk
		if s.HeaderBarInk == "" {
			s.HeaderBarInk = p.SoftInk
		}
		s.ModalBarInk = p.PanelInk
		if s.ModalBarInk == "" {
			s.ModalBarInk = p.SoftInk
		}
	}

	// Brand & header chrome
	s.BrandBadge = makeSolidPill(accentRGB, accent, 1)
	s.HeaderTitle = lipgloss.NewStyle().Bold(true)
	if strong != nil {
		s.HeaderTitle = s.HeaderTitle.Foreground(strong)
	}

	// Centered modal dialogs & pill buttons.
	// Note: ModalBox intentionally omits .Background(...) because nested Render()
	// calls emit \x1b[m]; paintModalSurface applies theme.Surface(line, ModalBarInk)
	// per line so fills stay unbroken across resets.
	s.ModalBox = lipgloss.NewStyle().Border(rounded).Padding(1, 2)
	if accent != nil {
		s.ModalBox = s.ModalBox.BorderForeground(accent)
	}
	s.ModalTitle = lipgloss.NewStyle().Bold(true)
	if strong != nil {
		s.ModalTitle = s.ModalTitle.Foreground(strong)
	}
	s.ModalBody = lipgloss.NewStyle()
	if normal != nil {
		s.ModalBody = s.ModalBody.Foreground(normal)
	}
	s.ModalMuted = lipgloss.NewStyle()
	if quiet != nil {
		s.ModalMuted = s.ModalMuted.Foreground(quiet)
	}

	s.ButtonPrimary = makeSolidPill(accentRGB, accent, 2)
	s.ButtonWarning = makeSolidPill(warningRGB, warning, 2)
	s.ButtonSuccess = makeSolidPill(successRGB, success, 2)
	s.ButtonSecondary = makeSoftPill(keyBg, control, false, 2)

	// Structured panels, overlays & precomputed table styles (no per-cell .Align allocs)
	s.PanelTitle = lipgloss.NewStyle().Bold(true)
	if strong != nil {
		s.PanelTitle = s.PanelTitle.Foreground(strong)
	}
	s.BadgeCount = makeSoftPill(keyBg, quiet, false, 1)

	s.TableHeader = lipgloss.NewStyle().Bold(true).Padding(0, 1)
	if quiet != nil {
		s.TableHeader = s.TableHeader.Foreground(quiet)
	}
	s.TableHeaderRight = s.TableHeader.Align(lipgloss.Right)

	s.TableCell = lipgloss.NewStyle().Padding(0, 1)
	if normal != nil {
		s.TableCell = s.TableCell.Foreground(normal)
	}
	s.TableCellMuted = lipgloss.NewStyle().Padding(0, 1)
	if quiet != nil {
		s.TableCellMuted = s.TableCellMuted.Foreground(quiet)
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

	// Selected row uses focus fill (or reverse video when fills are off) without bolding whole rows.
	s.TableSelected = lipgloss.NewStyle().Padding(0, 1)
	if fills && selectedBg != nil {
		s.TableSelected = s.TableSelected.Background(selectedBg)
		if normal != nil {
			s.TableSelected = s.TableSelected.Foreground(normal)
		}
	} else {
		s.TableSelected = s.TableSelected.Reverse(true)
	}
	s.TableSelectedRight = s.TableSelected.Align(lipgloss.Right)

	s.TableBorder = lipgloss.NewStyle()
	if quiet != nil {
		s.TableBorder = s.TableBorder.Foreground(quiet)
	}

	// Pre-rendered border glyphs via RoleInk so sides/corners match horizontal rules exactly.
	s.FocusHorizInk = p.Roles[RoleAccent].Ink
	s.MutedHorizInk = p.Roles[RoleQuiet].Ink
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

	return s
}
