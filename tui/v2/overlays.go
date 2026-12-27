package v2

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

// OverlayKind identifies the active docked main-pane overlay.
type OverlayKind uint8

const (
	OverlayNone OverlayKind = iota
	OverlayPalette
	OverlayThreadSwitcher
	OverlayModelPicker
	OverlayThinkingPicker
	OverlaySettings
	OverlayDiff
	OverlayThemePicker
	OverlayThreadArchive
	OverlayWorkspaceTrust
	OverlayProviderLogin
)

type themePreview struct {
	theme theme.NamedTheme
	fills theme.FillMode
}

type paletteAction struct {
	id      string
	slash   string
	aliases []string
	title   string
	keys    string
}

var defaultPaletteActions = []paletteAction{
	{id: "threads", slash: "/threads", title: "Switch threads", keys: "ctrl+t"},
	{id: "plans", slash: "/plan", aliases: []string{"/plans"}, title: "Browse all plans", keys: "ctrl+p"},
	{id: "diff", slash: "/diff", title: "Review git diff", keys: "ctrl+x i d"},
	{id: "model", slash: "/model", aliases: []string{"/models"}, title: "Select model", keys: "ctrl+l"},
	{id: "thinking", slash: "/thinking", title: "Select thinking level", keys: "shift+tab"},
	{id: "config", slash: "/config", aliases: []string{"/settings"}, title: "Settings (model, thinking, reasoning, tools)", keys: "ctrl+x i o"},
	{id: "theme", slash: "/theme", aliases: []string{"/themes"}, title: "Themes & surface fills", keys: "ctrl+x i h"},
	{id: "agents", slash: "/agents", aliases: []string{"/subagents"}, title: "Toggle agents rail section", keys: "ctrl+x i g"},
	{id: "usage", slash: "/usage", title: "Show token usage & spend", keys: "ctrl+x i u"},
	{id: "trust", slash: "/trust", title: "Workspace trust", keys: "ctrl+x i t"},
	{id: "new", slash: "/new", title: "New thread in focused workspace", keys: "ctrl+n"},
	{id: "archive", slash: "/archive", title: "Archive or unarchive current thread", keys: "ctrl+x v"},
	{id: "details", slash: "/details", aliases: []string{"/reasoning"}, title: "Toggle thinking & tool details", keys: "ctrl+o"},
	{id: "detailed", slash: "/detailed", aliases: []string{"/detail"}, title: "Toggle detailed mode (always expand tools)", keys: "ctrl+x i v"},
	{id: "copy", slash: "/copy", title: "Copy last assistant answer", keys: "ctrl+x y"},
	{id: "copy-code", slash: "/copy-code", title: "Copy last code block", keys: "ctrl+x c"},
	{id: "help", slash: "/help", title: "Show all keyboard shortcuts", keys: "?"},
	{id: "quit", slash: "/quit", aliases: []string{"/q", "/exit"}, title: "Quit Hush", keys: "ctrl+c"},
}

var loginPaletteAction = paletteAction{id: "login", slash: "/login", title: "Sign in to a provider", keys: "ctrl+x i l"}

func paletteActionsFor(includeLogin bool) []paletteAction {
	if !includeLogin {
		return defaultPaletteActions
	}
	out := make([]paletteAction, 0, len(defaultPaletteActions)+1)
	inserted := false
	for _, a := range defaultPaletteActions {
		out = append(out, a)
		if a.id == "trust" {
			out = append(out, loginPaletteAction)
			inserted = true
		}
	}
	if !inserted {
		out = append(out, loginPaletteAction)
	}
	return out
}

// matchSlashActions ranks exact matches first, then slash/alias prefix matches.
// It falls back to title/key substring matches only when no command name matches
// by prefix, so typing "/th" returns only /threads, /thinking, and /theme.
func matchSlashActions(query string) []paletteAction {
	return matchSlashActionsFor(query, false)
}

func matchSlashActionsFor(query string, includeLogin bool) []paletteAction {
	actions := paletteActionsFor(includeLogin)
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" || q == "/" {
		return actions
	}
	if !strings.HasPrefix(q, "/") {
		q = "/" + q
	}
	plain := strings.TrimPrefix(q, "/")
	var exact, prefix, sub []paletteAction
	for _, a := range actions {
		if a.slash == q || slices.Contains(a.aliases, q) {
			exact = append(exact, a)
			continue
		}
		isPrefix := strings.HasPrefix(a.slash, q)
		if !isPrefix {
			for _, al := range a.aliases {
				if strings.HasPrefix(al, q) {
					isPrefix = true
					break
				}
			}
		}
		if isPrefix {
			prefix = append(prefix, a)
			continue
		}
		hay := strings.ToLower(a.slash + " " + strings.Join(a.aliases, " ") + " " + a.title + " " + a.keys)
		if strings.Contains(hay, plain) {
			sub = append(sub, a)
		}
	}
	if len(exact) > 0 || len(prefix) > 0 {
		out := make([]paletteAction, 0, len(exact)+len(prefix))
		out = append(out, exact...)
		out = append(out, prefix...)
		return out
	}
	return sub
}

var allThinkingLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}
var allFillModes = []theme.FillMode{theme.FillAuto, theme.FillOn, theme.FillOff}

// OverlayModel manages docked overlays (palette, switcher, model, thinking,
// settings, git diff, theme picker) without floating modals or raw styles.
type OverlayModel struct {
	kind   OverlayKind
	query  string
	cursor int
	scroll int

	archive        threadArchiveRequest
	archiveVisible bool
	archiveNote    string

	trust workspaceTrustState

	// Model & settings state
	catalog        *sdk.ModelCatalog
	catalogLoading bool
	catalogErr     string
	catalogQuery   string
	catalogRemote  bool

	threadsThisWSOnly bool
	threadsExpandedWS map[string]bool

	settings        *sdk.SettingsSnapshot
	settingsLoading bool
	settingsErr     string
	settingsDefault bool // false = Thread scope, true = Default scope
	detailedTools   bool

	// Diff viewer state
	diffSummary       *sdk.GitDiffSummary
	diffBaseline      string
	diffLoading       bool
	diffErr           string
	diffPatch         *sdk.GitDiffPatch
	diffFileIdx       int
	diffPatchRaw      []string
	diffPatchFit      []string
	diffPatchFitW     int
	diffPatchFitFrame bool
	diffPatchFitTheme uint64
	diffPatchScrl     int
	diffPatchViewH    int

	// Track last rendered list & selectable geometry for exact mouse hit-testing.
	lastBodyStartY  int
	lastBodyH       int
	lastItemLen     int
	selectableRects []selRect

	// Memoized overlay chrome borders, diff file table & centered modal composites.
	borderCacheKey   overlayBorderCacheKey
	borderCacheTop   string
	borderCacheBot   string
	borderCacheBlank string
	borderCacheOK    bool

	diffTableKey  diffTableCacheKey
	diffTableRows []string
	diffTableOK   bool

	archiveModalKey archiveModalCacheKey
	archiveModalStr string
	archiveModalVis bool
	archiveModalOK  bool
	trustModalKey   trustModalCacheKey
	trustModalStr   string
	trustModalVis   bool
	trustModalOK    bool
	modalCompKey    modalCompositeCacheKey
	modalCompRows   []string
	modalCompOK     bool

	// Theme picker state
	themeChoices  []theme.NamedTheme
	themeFillsIdx int
	themeProblem  string
	origTheme     themePreview

	// Provider OAuth login picker state
	loginEnabled   bool
	loginProviders []ProviderLoginChoice
}

func NewOverlayModel() OverlayModel {
	return OverlayModel{
		diffBaseline: sdk.GitDiffHead,
	}
}

func (o *OverlayModel) Active() bool      { return o.kind != OverlayNone }
func (o *OverlayModel) Kind() OverlayKind { return o.kind }

func (o *OverlayModel) Close() {
	o.kind = OverlayNone
	o.query = ""
	o.cursor = 0
	o.scroll = 0
	o.diffPatch = nil
	o.diffPatchRaw = nil
	o.diffPatchFit = nil
	o.diffPatchFitW = 0
	o.diffPatchScrl = 0
	o.lastBodyH = 0
	o.lastItemLen = 0
	o.archive = threadArchiveRequest{}
	o.archiveVisible = false
	o.archiveNote = ""
	o.cancelTrust()
	o.trust = workspaceTrustState{}
	o.loginProviders = nil
}

func (o *OverlayModel) OpenPalette() {
	o.Close()
	o.kind = OverlayPalette
}

func (o *OverlayModel) OpenThreadSwitcher(store *Store) {
	o.Close()
	o.kind = OverlayThreadSwitcher
	o.threadsThisWSOnly = false
	o.threadsExpandedWS = make(map[string]bool)
	if store != nil && store.FocusedWorkspaceID != "" {
		ws := store.WorkspaceByID(store.FocusedWorkspaceID)
		// Expand focused workspace immediately when it won't push sibling workspaces off-screen.
		if ws != nil && (len(store.Workspaces) <= 1 || len(ws.Threads) <= 8) {
			o.threadsExpandedWS[ws.ID] = true
		}
	}
}

func (o *OverlayModel) OpenModelPicker(defaultScope bool) {
	o.Close()
	o.kind = OverlayModelPicker
	o.settingsDefault = defaultScope
	o.catalog = nil
	o.catalogLoading = true
	o.catalogErr = ""
	o.catalogQuery = ""
	o.catalogRemote = false
}

func (o *OverlayModel) OpenThinkingPicker(curLevel string, defaultScope bool) {
	o.Close()
	o.kind = OverlayThinkingPicker
	o.settingsDefault = defaultScope
	if idx := slices.Index(allThinkingLevels, curLevel); idx >= 0 {
		o.cursor = idx
	}
}

func (o *OverlayModel) OpenSettings() {
	o.Close()
	o.kind = OverlaySettings
	o.settingsDefault = false
	o.settingsLoading = true
	o.settingsErr = ""
}

func (o *OverlayModel) OpenDiff(initial *sdk.GitDiffSummary) {
	o.Close()
	o.kind = OverlayDiff
	o.diffBaseline = sdk.GitDiffHead
	o.diffSummary = initial
	o.diffLoading = initial == nil
	o.diffErr = ""
	o.diffPatch = nil
	o.diffFileIdx = 0
}

func (o *OverlayModel) OpenThemePicker(active theme.NamedTheme, fills theme.FillMode) {
	o.Close()
	o.kind = OverlayThemePicker
	o.origTheme = themePreview{theme: active, fills: fills}
	o.themeProblem = ""
	choices := make([]theme.NamedTheme, 0, 1+len(theme.Presets))
	choices = append(choices, theme.NamedTheme{Name: theme.TerminalName})
	for _, p := range theme.Presets {
		choices = append(choices, p)
	}
	o.themeChoices = choices
	o.themeFillsIdx = max(0, slices.Index(allFillModes, fills))
	for i, c := range choices {
		if c.Name == active.Name {
			o.cursor = i
			break
		}
	}
}

// SetThemeBook updates the open theme picker with local ~/.hush/themes choices
// while keeping the highlighted theme selected.
func (o *OverlayModel) SetThemeBook(book theme.Book) {
	if o.kind != OverlayThemePicker || len(book.Choices) == 0 {
		return
	}
	selectedName := o.origTheme.theme.Name
	if o.cursor >= 0 && o.cursor < len(o.themeChoices) {
		selectedName = o.themeChoices[o.cursor].Name
	}
	onFillsRow := o.cursor == len(o.themeChoices)
	choices := make([]theme.NamedTheme, len(book.Choices))
	copy(choices, book.Choices)
	if len(choices) > 1 {
		slices.SortFunc(choices[1:], func(a, b theme.NamedTheme) int { return strings.Compare(a.Name, b.Name) })
	}
	o.themeChoices = choices
	o.themeProblem = book.Problem
	if onFillsRow {
		o.cursor = len(choices)
		return
	}
	o.cursor = 0
	for i, c := range choices {
		if c.Name == selectedName {
			o.cursor = i
			break
		}
	}
}

func (o *OverlayModel) StartCatalogSearch(query string) {
	o.catalog = nil
	o.catalogLoading = true
	o.catalogErr = ""
	o.catalogQuery = strings.TrimSpace(query)
	o.cursor = 0
	o.scroll = 0
	o.lastItemLen = 0
}

func (o *OverlayModel) SetCatalog(cat sdk.ModelCatalog, query string, remote bool, err error) {
	o.catalogLoading = false
	if err != nil {
		o.catalogErr = text.OneLine(err.Error())
		return
	}
	cp := cat
	o.catalog = &cp
	o.catalogQuery = strings.TrimSpace(query)
	o.catalogRemote = remote
	o.catalogErr = ""
	o.cursor = 0
	o.scroll = 0
}

func (o *OverlayModel) SetSettings(snap sdk.SettingsSnapshot, err error) {
	o.settingsLoading = false
	if err != nil {
		o.settingsErr = text.OneLine(err.Error())
		return
	}
	cp := snap
	o.settings = &cp
	o.settingsErr = ""
}

func (o *OverlayModel) SetDiffSummary(sum sdk.GitDiffSummary, err error) {
	o.diffLoading = false
	if err != nil {
		o.diffErr = text.OneLine(err.Error())
		return
	}
	cp := sum
	o.diffSummary = &cp
	o.diffBaseline = sum.Range
	o.diffErr = ""
	if o.cursor >= len(sum.Files) {
		o.cursor = max(0, len(sum.Files)-1)
	}
}

func (o *OverlayModel) SetDiffPatch(fileIndex int, patch sdk.GitDiffPatch, err error, pal *theme.Palette) {
	o.diffLoading = false
	if err != nil {
		o.diffErr = text.OneLine(err.Error())
		return
	}
	cp := patch
	o.diffPatch = &cp
	o.diffFileIdx = fileIndex
	o.diffErr = ""
	o.syncDiffPatchViewport(pal)
}

func (o *OverlayModel) syncDiffPatchViewport(pal *theme.Palette) {
	if o.diffPatch == nil {
		return
	}
	rows := make([]string, 0, len(o.diffPatch.Lines)+2)
	for _, l := range o.diffPatch.Lines {
		gutter := "         "
		switch l.Kind {
		case "context":
			gutter = fmt.Sprintf("%4d %4d", l.OldLine, l.NewLine)
		case "add":
			gutter = fmt.Sprintf("     %4d", l.NewLine)
		case "remove":
			gutter = fmt.Sprintf("%4d     ", l.OldLine)
		}
		prefix := " "
		role := theme.RoleQuiet
		switch l.Kind {
		case "add":
			prefix = "+"
			role = theme.RoleSuccess
		case "remove":
			prefix = "-"
			role = theme.RoleNormal
		case "hunk":
			prefix = ""
			role = theme.RoleAccent
		case "note":
			prefix = ""
			role = theme.RoleWarning
		}
		rows = append(rows, pal.Ink(theme.RoleQuiet, gutter)+" "+pal.Ink(role, prefix+text.SafeText(l.Text)))
	}
	if o.diffPatch.Truncated {
		rows = append(rows, "", "  "+pal.Ink(theme.RoleWarning, "Preview truncated at backend line limit"))
	}
	o.diffPatchRaw = rows
	o.diffPatchFit = nil
	o.diffPatchFitW = 0
	o.diffPatchScrl = 0
}

func (o *OverlayModel) scrollDiffPatch(delta int) {
	h := max(1, o.diffPatchViewH)
	maxScroll := max(0, len(o.diffPatchRaw)-h)
	o.diffPatchScrl = max(0, min(o.diffPatchScrl+delta, maxScroll))
}

// HandleClick selects and activates a clicked row inside the active list overlay.
func (o OverlayModel) HandleClick(y int, store *Store, pal *theme.Palette) (OverlayModel, tea.Cmd) {
	startY := o.lastBodyStartY
	if startY <= 0 {
		startY = 1
	}
	if !o.Active() || o.kind == OverlayThreadArchive || o.kind == OverlayWorkspaceTrust || y < startY {
		return o, nil
	}
	if o.kind == OverlayDiff && o.diffPatch != nil {
		return o, nil
	}
	rowIdx := y - startY
	if o.lastBodyH > 0 && rowIdx >= o.lastBodyH {
		return o, nil
	}
	idx := o.scroll + rowIdx
	if idx < 0 || idx >= o.lastItemLen {
		return o, nil
	}
	o.cursor = idx
	return o.Update(tea.KeyPressMsg{Code: tea.KeyEnter}, store, pal)
}

func (o OverlayModel) Update(msg tea.Msg, store *Store, pal *theme.Palette) (OverlayModel, tea.Cmd) {
	if !o.Active() {
		return o, nil
	}
	if wm, ok := msg.(tea.MouseWheelMsg); ok && o.kind == OverlayDiff && o.diffPatch != nil {
		switch wm.Mouse().Button {
		case tea.MouseWheelUp:
			o.scrollDiffPatch(-3)
		case tea.MouseWheelDown:
			o.scrollDiffPatch(3)
		}
		return o, nil
	}
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return o, nil
	}

	switch o.kind {
	case OverlayPalette:
		return o.updatePalette(k)
	case OverlayThreadSwitcher:
		return o.updateThreadSwitcher(k, store)
	case OverlayModelPicker:
		return o.updateModelPicker(k, store)
	case OverlayThinkingPicker:
		return o.updateThinkingPicker(k, store)
	case OverlaySettings:
		return o.updateSettings(k, store)
	case OverlayDiff:
		return o.updateDiff(k, pal)
	case OverlayThemePicker:
		return o.updateThemePicker(k)
	case OverlayProviderLogin:
		return o.updateProviderLogin(k)
	case OverlayThreadArchive:
		if k.String() == "esc" {
			o.Close()
		}
	}
	return o, nil
}

func (o *OverlayModel) handleFilterKey(k tea.KeyPressMsg) bool {
	switch k.String() {
	case "backspace", "ctrl+h":
		if len(o.query) > 0 {
			r := []rune(o.query)
			o.query = string(r[:len(r)-1])
			o.cursor = 0
			o.scroll = 0
		}
		return true
	default:
		if k.Text != "" && !strings.ContainsAny(k.Text, "\r\n\t") {
			o.query += k.Text
			o.cursor = 0
			o.scroll = 0
			return true
		}
	}
	return false
}

func (o OverlayModel) filteredPalette() []paletteAction {
	actions := paletteActionsFor(o.loginEnabled)
	q := strings.ToLower(strings.TrimSpace(o.query))
	if q == "" {
		return actions
	}
	var out []paletteAction
	for _, a := range actions {
		if strings.Contains(strings.ToLower(a.title+" "+a.slash+" "+a.keys), q) {
			out = append(out, a)
		}
	}
	return out
}

func (o OverlayModel) updatePalette(k tea.KeyPressMsg) (OverlayModel, tea.Cmd) {
	items := o.filteredPalette()
	switch k.String() {
	case "esc":
		return o, func() tea.Msg { return CloseOverlayMsg{} }
	case "up":
		if o.cursor > 0 {
			o.cursor--
		}
		return o, nil
	case "down":
		if o.cursor+1 < len(items) {
			o.cursor++
		}
		return o, nil
	case "enter", "tab":
		if o.cursor >= 0 && o.cursor < len(items) {
			id := items[o.cursor].id
			return o, func() tea.Msg { return RunPaletteActionMsg{ActionID: id} }
		}
		return o, nil
	}
	o.handleFilterKey(k)
	return o, nil
}

type threadTreeRowKind uint8

const (
	threadTreeWS threadTreeRowKind = iota
	threadTreeNewHere
	threadTreeThread
)

type threadTreeRow struct {
	kind        threadTreeRowKind
	workspaceID string
	wsName      string
	wsCWD       string
	wsCount     int
	expanded    bool
	thread      *ThreadInfo
}

func (o OverlayModel) buildThreadTree(store *Store) []threadTreeRow {
	q := strings.ToLower(strings.TrimSpace(o.query))
	filtering := q != ""

	// Preserve the exact workspace order used by the rail so both surfaces stay consistent.
	workspaces := make([]*Workspace, 0, len(store.Workspaces))
	for _, ws := range store.Workspaces {
		if o.threadsThisWSOnly && ws.ID != store.FocusedWorkspaceID {
			continue
		}
		workspaces = append(workspaces, ws)
	}

	var rows []threadTreeRow
	for _, ws := range workspaces {
		wsMatch := filtering && strings.Contains(strings.ToLower(ws.Name), q)
		var matched []*ThreadInfo
		for _, id := range ws.Threads {
			info := store.Threads[id]
			if info == nil {
				continue
			}
			if !filtering || wsMatch || strings.Contains(strings.ToLower(store.DisplayTitle(id)+" "+string(id)), q) {
				matched = append(matched, info)
			}
		}
		if filtering && !wsMatch && len(matched) == 0 {
			continue
		}
		expanded := filtering || o.threadsThisWSOnly || o.threadsExpandedWS[ws.ID]
		rows = append(rows, threadTreeRow{
			kind:        threadTreeWS,
			workspaceID: ws.ID,
			wsName:      ws.Name,
			wsCWD:       ws.CWD,
			wsCount:     len(matched),
			expanded:    expanded,
		})
		if expanded {
			if !filtering {
				rows = append(rows, threadTreeRow{
					kind:        threadTreeNewHere,
					workspaceID: ws.ID,
					wsName:      ws.Name,
					wsCWD:       ws.CWD,
				})
			}
			for _, info := range matched {
				rows = append(rows, threadTreeRow{
					kind:        threadTreeThread,
					workspaceID: ws.ID,
					wsName:      ws.Name,
					wsCWD:       ws.CWD,
					thread:      info,
				})
			}
		}
	}
	return rows
}

func (o OverlayModel) updateThreadSwitcher(k tea.KeyPressMsg, store *Store) (OverlayModel, tea.Cmd) {
	rows := o.buildThreadTree(store)
	if o.cursor >= len(rows) {
		o.cursor = max(0, len(rows)-1)
	}
	switch k.String() {
	case "esc":
		if o.query != "" {
			o.query = ""
			o.cursor = 0
			o.scroll = 0
			return o, nil
		}
		return o, func() tea.Msg { return CloseOverlayMsg{} }
	case "tab":
		o.threadsThisWSOnly = !o.threadsThisWSOnly
		o.cursor = 0
		o.scroll = 0
		return o, nil
	case "up":
		if o.cursor > 0 {
			o.cursor--
		}
		return o, nil
	case "down":
		if o.cursor+1 < len(rows) {
			o.cursor++
		}
		return o, nil
	case "pgup":
		o.cursor = max(0, o.cursor-10)
		return o, nil
	case "pgdown":
		if len(rows) > 0 {
			o.cursor = min(len(rows)-1, o.cursor+10)
		}
		return o, nil
	case "right":
		if o.cursor >= 0 && o.cursor < len(rows) && rows[o.cursor].kind == threadTreeWS {
			o.threadsExpandedWS[rows[o.cursor].workspaceID] = true
		}
		return o, nil
	case "left":
		if o.cursor >= 0 && o.cursor < len(rows) {
			r := rows[o.cursor]
			if r.kind == threadTreeWS {
				delete(o.threadsExpandedWS, r.workspaceID)
			} else {
				// Jump cursor up to parent workspace row.
				for i := o.cursor - 1; i >= 0; i-- {
					if rows[i].kind == threadTreeWS && rows[i].workspaceID == r.workspaceID {
						o.cursor = i
						break
					}
				}
			}
		}
		return o, nil
	case "enter":
		if o.cursor >= 0 && o.cursor < len(rows) {
			r := rows[o.cursor]
			switch r.kind {
			case threadTreeWS:
				if o.threadsExpandedWS[r.workspaceID] {
					delete(o.threadsExpandedWS, r.workspaceID)
				} else {
					o.threadsExpandedWS[r.workspaceID] = true
				}
				return o, nil
			case threadTreeNewHere:
				req := store.newThreadRequest(r.workspaceID, r.wsCWD)
				return o, tea.Batch(
					func() tea.Msg { return CloseOverlayMsg{} },
					func() tea.Msg { return req },
				)
			case threadTreeThread:
				id := r.thread.ID
				return o, tea.Batch(
					func() tea.Msg { return CloseOverlayMsg{} },
					func() tea.Msg { return SwitchThreadMsg{ThreadID: id} },
				)
			}
		}
		return o, nil
	}
	if o.handleFilterKey(k) && o.query != "" {
		nextRows := o.buildThreadTree(store)
		for i, r := range nextRows {
			if r.kind == threadTreeThread {
				o.cursor = i
				break
			}
		}
	}
	return o, nil
}

const modelCatalogQueryMaxBytes = 128

func sanitizeCatalogQuery(v string) string {
	var b strings.Builder
	for i := 0; i < len(v); {
		r, size := utf8.DecodeRuneInString(v[i:])
		i += size
		if r == utf8.RuneError && size == 1 {
			continue
		}
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			continue
		}
		if b.Len()+size > modelCatalogQueryMaxBytes {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

func fuzzyMatchModel(value, query string) bool {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return true
	}
	value = strings.ToLower(value)
	for _, r := range query {
		idx := strings.IndexRune(value, r)
		if idx < 0 {
			return false
		}
		value = value[idx+utf8.RuneLen(r):]
	}
	return true
}

func (o OverlayModel) filteredModels() []sdk.ModelCatalogRow {
	if o.catalog == nil {
		return nil
	}
	q := strings.TrimSpace(o.query)
	if q == "" || (o.catalogRemote && o.catalogQuery == q) {
		return o.catalog.Models
	}
	var out []sdk.ModelCatalogRow
	for _, m := range o.catalog.Models {
		hay := m.Provider + "/" + m.ModelID + " " + m.Label
		if fuzzyMatchModel(hay, q) {
			out = append(out, m)
		}
	}
	return out
}

func (o OverlayModel) updateModelPicker(k tea.KeyPressMsg, store *Store) (OverlayModel, tea.Cmd) {
	items := o.filteredModels()
	switch k.String() {
	case "esc":
		return o, func() tea.Msg { return CloseOverlayMsg{} }
	case "up":
		if o.cursor > 0 {
			o.cursor--
		}
		return o, nil
	case "down":
		if o.cursor+1 < len(items) {
			o.cursor++
		}
		return o, nil
	case "enter", "tab":
		if o.cursor >= 0 && o.cursor < len(items) {
			row := items[o.cursor]
			if !row.Available {
				return o, nil
			}
			isDef := o.settingsDefault
			cur := currentThinking(store, o.settings, isDef)
			lvl := compatibleThinking(row.ThinkingLevels, cur)
			levels := slices.Clone(row.ThinkingLevels)
			return o, func() tea.Msg {
				return ApplyModelMsg{Model: row.Model, Level: lvl, ThinkingLevels: levels, Default: isDef}
			}
		}
		return o, nil
	}
	prevTrimmed := strings.TrimSpace(o.query)
	if o.handleFilterKey(k) {
		o.query = sanitizeCatalogQuery(o.query)
		if curTrimmed := strings.TrimSpace(o.query); curTrimmed != prevTrimmed {
			return o, func() tea.Msg { return SearchModelCatalogMsg{Query: curTrimmed} }
		}
	}
	return o, nil
}

func (o OverlayModel) updateThinkingPicker(k tea.KeyPressMsg, _ *Store) (OverlayModel, tea.Cmd) {
	switch k.String() {
	case "esc":
		return o, func() tea.Msg { return CloseOverlayMsg{} }
	case "up":
		if o.cursor > 0 {
			o.cursor--
		}
		return o, nil
	case "down":
		if o.cursor+1 < len(allThinkingLevels) {
			o.cursor++
		}
		return o, nil
	case "enter", "tab":
		if o.cursor >= 0 && o.cursor < len(allThinkingLevels) {
			lvl := allThinkingLevels[o.cursor]
			isDef := o.settingsDefault
			return o, func() tea.Msg {
				return ApplyThinkingMsg{Level: lvl, Default: isDef}
			}
		}
		return o, nil
	}
	return o, nil
}

func (o OverlayModel) updateSettings(k tea.KeyPressMsg, store *Store) (OverlayModel, tea.Cmd) {
	// Rows: 0 = Model, 1 = Thinking, 2 = Reasoning display, 3 = Tool details
	switch k.String() {
	case "esc":
		return o, func() tea.Msg { return CloseOverlayMsg{} }
	case "tab":
		o.settingsDefault = !o.settingsDefault
		return o, nil
	case "up":
		if o.cursor > 0 {
			o.cursor--
		}
		return o, nil
	case "down":
		if o.cursor < 3 {
			o.cursor++
		}
		return o, nil
	case "enter":
		if o.cursor == 0 {
			isDef := o.settingsDefault
			o.OpenModelPicker(isDef)
			return o, func() tea.Msg { return RunPaletteActionMsg{ActionID: "load-catalog"} }
		}
		if o.cursor == 1 {
			cur := currentThinking(store, o.settings, o.settingsDefault)
			next := cycleString(allThinkingLevels, cur, 1)
			isDef := o.settingsDefault
			return o, func() tea.Msg { return ApplyThinkingMsg{Level: next, Default: isDef} }
		}
		if o.cursor == 2 {
			next := sdk.ReasoningExpanded
			if o.settings != nil && o.settings.Reasoning == sdk.ReasoningExpanded {
				next = sdk.ReasoningFolded
			}
			return o, func() tea.Msg { return ApplyReasoningMsg{Mode: next} }
		}
		if o.cursor == 3 {
			next := !o.detailedTools
			return o, func() tea.Msg { return ApplyDetailedToolsMsg{Enabled: next} }
		}
	case "left", "right":
		delta := 1
		if k.String() == "left" {
			delta = -1
		}
		if o.cursor == 1 {
			cur := currentThinking(store, o.settings, o.settingsDefault)
			next := cycleString(allThinkingLevels, cur, delta)
			isDef := o.settingsDefault
			return o, func() tea.Msg { return ApplyThinkingMsg{Level: next, Default: isDef} }
		}
		if o.cursor == 2 {
			next := sdk.ReasoningExpanded
			if o.settings != nil && o.settings.Reasoning == sdk.ReasoningExpanded {
				next = sdk.ReasoningFolded
			}
			return o, func() tea.Msg { return ApplyReasoningMsg{Mode: next} }
		}
		if o.cursor == 3 {
			next := !o.detailedTools
			return o, func() tea.Msg { return ApplyDetailedToolsMsg{Enabled: next} }
		}
	}
	return o, nil
}

func (o OverlayModel) updateDiff(k tea.KeyPressMsg, _ *theme.Palette) (OverlayModel, tea.Cmd) {
	if o.diffPatch != nil {
		switch k.String() {
		case "esc":
			o.diffPatch = nil
			o.diffPatchRaw = nil
			o.diffPatchFit = nil
			o.diffPatchFitW = 0
			o.diffPatchScrl = 0
			return o, nil
		case "up":
			o.scrollDiffPatch(-1)
			return o, nil
		case "down":
			o.scrollDiffPatch(1)
			return o, nil
		case "pgup":
			o.scrollDiffPatch(-max(1, o.diffPatchViewH))
			return o, nil
		case "pgdown":
			o.scrollDiffPatch(max(1, o.diffPatchViewH))
			return o, nil
		case "n":
			if o.diffSummary != nil && o.diffFileIdx+1 < len(o.diffSummary.Files) {
				next := o.diffFileIdx + 1
				rev := o.diffSummary.Revision
				o.cursor = next
				o.diffLoading = true
				return o, func() tea.Msg { return OpenDiffFileMsg{Revision: rev, FileIndex: next} }
			}
			return o, nil
		case "p":
			if o.diffSummary != nil && o.diffFileIdx > 0 {
				prev := o.diffFileIdx - 1
				rev := o.diffSummary.Revision
				o.cursor = prev
				o.diffLoading = true
				return o, func() tea.Msg { return OpenDiffFileMsg{Revision: rev, FileIndex: prev} }
			}
			return o, nil
		}
		return o, nil
	}

	files := 0
	if o.diffSummary != nil {
		files = len(o.diffSummary.Files)
	}
	switch k.String() {
	case "esc":
		return o, func() tea.Msg { return CloseOverlayMsg{} }
	case "up":
		if o.cursor > 0 {
			o.cursor--
		}
		return o, nil
	case "down":
		if o.cursor+1 < files {
			o.cursor++
		}
		return o, nil
	case "r":
		o.diffLoading = true
		base := o.diffBaseline
		return o, func() tea.Msg { return RefreshDiffMsg{Baseline: base} }
	case "tab":
		if o.diffSummary != nil && o.diffSummary.Checkpoint {
			nextBase := sdk.GitDiffCheckpoint
			if o.diffBaseline == sdk.GitDiffCheckpoint {
				nextBase = sdk.GitDiffHead
			}
			o.diffBaseline = nextBase
			o.diffLoading = true
			return o, func() tea.Msg { return RefreshDiffMsg{Baseline: nextBase} }
		}
		return o, nil
	case "enter":
		if o.diffSummary != nil && o.cursor >= 0 && o.cursor < len(o.diffSummary.Files) {
			rev, idx := o.diffSummary.Revision, o.cursor
			o.diffLoading = true
			return o, func() tea.Msg { return OpenDiffFileMsg{Revision: rev, FileIndex: idx} }
		}
		return o, nil
	}
	return o, nil
}

func (o OverlayModel) updateThemePicker(k tea.KeyPressMsg) (OverlayModel, tea.Cmd) {
	// Rows 0..len(themeChoices)-1 are themes; last row is fills mode.
	total := len(o.themeChoices) + 1
	preview := func() themePreview {
		idx := min(o.cursor, len(o.themeChoices)-1)
		if idx < 0 {
			idx = 0
		}
		t := o.origTheme.theme
		if len(o.themeChoices) > 0 && o.cursor < len(o.themeChoices) {
			t = o.themeChoices[o.cursor]
		} else if len(o.themeChoices) > 0 {
			// Keep currently highlighted or original theme when toggling fills row.
			t = o.origTheme.theme
		}
		return themePreview{theme: t, fills: allFillModes[o.themeFillsIdx]}
	}

	switch k.String() {
	case "esc":
		orig := o.origTheme
		return o, tea.Batch(
			func() tea.Msg { return PreviewThemeMsg{Theme: orig} },
			func() tea.Msg { return CloseOverlayMsg{} },
		)
	case "up":
		if o.cursor > 0 {
			o.cursor--
			if o.cursor < len(o.themeChoices) {
				p := preview()
				return o, func() tea.Msg { return PreviewThemeMsg{Theme: p} }
			}
		}
		return o, nil
	case "down":
		if o.cursor+1 < total {
			o.cursor++
			if o.cursor < len(o.themeChoices) {
				p := preview()
				return o, func() tea.Msg { return PreviewThemeMsg{Theme: p} }
			}
		}
		return o, nil
	case "left", "right":
		delta := 1
		if k.String() == "left" {
			delta = -1
		}
		o.themeFillsIdx = (o.themeFillsIdx + delta + len(allFillModes)) % len(allFillModes)
		p := preview()
		return o, func() tea.Msg { return PreviewThemeMsg{Theme: p} }
	case "enter":
		p := preview()
		return o, tea.Batch(
			func() tea.Msg { return ApplyThemeMsg{Theme: p} },
			func() tea.Msg { return CloseOverlayMsg{} },
		)
	}
	return o, nil
}

// ViewLines renders the active overlay in a rounded Lip Gloss panel inside the
// main pane to exact width x height.
func (o *OverlayModel) ViewLines(store *Store, pal *theme.Palette, width, height int) []string {
	if !o.Active() || width <= 0 || height <= 0 {
		return nil
	}
	o.lastItemLen = 0
	o.lastBodyH = 0
	o.lastBodyStartY = 1
	o.selectableRects = o.selectableRects[:0]
	st := pal.V2()
	framed := width >= 12 && height >= 4
	innerW := width
	bodyH := max(0, height-2)
	if framed {
		innerW = width - 2
		bodyH = max(0, height-2)
	} else {
		o.lastBodyStartY = 2
		bodyH = max(0, height-4)
	}

	var title, rightMeta, footer string
	var body []string

	switch o.kind {
	case OverlayPalette:
		title = "Commands"
		items := o.filteredPalette()
		rightMeta = fmt.Sprintf("%d", len(items))
		if o.query != "" {
			title = "Commands · /" + text.OneLine(o.query)
		}
		footer = "type to filter  ↑↓ move  ↵ run  esc close"
		body = o.renderListBody(len(items), max(1, bodyH), innerW, pal, func(i int) (string, string) {
			a := items[i]
			return a.slash + "  " + pal.Ink(theme.RoleQuiet, a.title), pal.Ink(theme.RoleQuiet, a.keys)
		})

	case OverlayThreadSwitcher:
		scope := fmt.Sprintf("all %d workspaces", len(store.Workspaces))
		if o.threadsThisWSOnly {
			scope = store.ActiveWorkspaceName()
			if scope == "" {
				scope = "this workspace"
			}
		}
		title = "Threads · " + scope
		rows := o.buildThreadTree(store)
		var visibleThreads int
		for _, ws := range store.Workspaces {
			visibleThreads += len(ws.Threads)
		}
		rightMeta = fmt.Sprintf("%d threads", visibleThreads)
		if o.query != "" {
			title = "Threads (" + scope + ") · " + text.OneLine(o.query)
		}
		footer = "type to filter  ←→ fold  tab scope  ↑↓ move  ↵ open  esc close"
		body = o.renderListBody(len(rows), max(1, bodyH), innerW, pal, func(i int) (string, string) {
			r := rows[i]
			switch r.kind {
			case threadTreeWS:
				arrow := "▸"
				if r.expanded {
					arrow = "▾"
				}
				return pal.Ink(theme.RoleQuiet, arrow) + " " + pal.Ink(theme.RoleStrong, r.wsName), pal.Ink(theme.RoleQuiet, fmt.Sprintf("%d", r.wsCount))
			case threadTreeNewHere:
				return "  " + pal.Ink(theme.RoleAccent, "+ New thread here"), ""
			default:
				info := r.thread
				att := store.ThreadAttention(info.ID)
				glyph := threadAttentionGlyph(info, att, pal)
				label := store.DisplayTitle(info.ID)
				if info.ID == store.ActiveThreadID {
					label += " · current"
				}
				status := ""
				switch att {
				case AttentionInput:
					status = pal.Ink(theme.RoleWarning, "input")
				case AttentionRunning:
					status = pal.Ink(theme.RoleWarning, "running")
				case AttentionUnread:
					status = pal.Ink(theme.RoleSuccess, "new")
				}
				return "  " + glyph + " " + label, status
			}
		})

	case OverlayModelPicker:
		scope := "Thread model"
		if o.settingsDefault {
			scope = "Default model"
		} else if !store.ActiveThreadID.Valid() {
			scope = "New thread model"
		}
		title = scope
		if o.query != "" {
			title += " · " + text.OneLine(o.query)
		}
		footer = "type to filter  ↑↓ move  ↵ select  esc close"
		switch {
		case o.catalogLoading && o.catalog == nil:
			msg := "Loading model catalog…"
			if strings.TrimSpace(o.query) != "" {
				msg = "Searching models…"
			}
			body = []string{"  " + pal.Ink(theme.RoleQuiet, msg)}
		case o.catalogErr != "":
			body = []string{"  " + pal.Ink(theme.RoleError, o.catalogErr)}
		default:
			items := o.filteredModels()
			rightMeta = fmt.Sprintf("%d", len(items))
			var activeModel *sdk.Model
			if o.settingsDefault {
				if o.settings != nil && o.settings.Model.ModelID != "" {
					m := o.settings.Model
					activeModel = &m
				} else if o.catalog != nil && o.catalog.Default.ModelID != "" {
					m := o.catalog.Default
					activeModel = &m
				}
			} else if !store.ActiveThreadID.Valid() {
				if store.DraftModel != nil {
					m := *store.DraftModel
					activeModel = &m
				} else if o.catalog != nil && o.catalog.Default.ModelID != "" {
					m := o.catalog.Default
					activeModel = &m
				}
			} else if o.catalog != nil && o.catalog.Current != nil {
				activeModel = o.catalog.Current
			}
			body = o.renderListBody(len(items), max(1, bodyH), innerW, pal, func(i int) (string, string) {
				row := items[i]
				mark := " "
				if activeModel != nil && *activeModel == row.Model {
					mark = pal.Ink(theme.RoleSuccess, "✓")
				}
				label := row.Label
				if label == "" {
					label = row.Provider + "/" + row.ModelID
				}
				right := pal.Ink(theme.RoleQuiet, row.Provider)
				if !row.Available {
					right = pal.Ink(theme.RoleWarning, "unavailable")
				}
				return mark + " " + label, right
			})
		}

	case OverlayThinkingPicker:
		title = "Thinking level"
		cur := currentThinking(store, o.settings, o.settingsDefault)
		rightMeta = cur
		footer = "↑↓ move  ↵ apply  esc close"
		body = o.renderListBody(len(allThinkingLevels), max(1, bodyH), innerW, pal, func(i int) (string, string) {
			lvl := allThinkingLevels[i]
			mark := " "
			if lvl == cur {
				mark = pal.Ink(theme.RoleSuccess, "✓")
			}
			return mark + " " + lvl, ""
		})

	case OverlaySettings:
		scopeLabel := "Thread"
		if o.settingsDefault {
			scopeLabel = "Default"
		}
		title = "Settings"
		rightMeta = scopeLabel + " · tab switch scope"
		footer = "tab scope  ←→ cycle  ↵ edit  esc close"
		modelVal := store.ActiveModelLabel()
		if o.settingsDefault && o.settings != nil && o.settings.Model.ModelID != "" {
			modelVal = o.settings.Model.Provider + "/" + o.settings.Model.ModelID
		}
		if modelVal == "" {
			modelVal = "(host default)"
		}
		thinkVal := currentThinking(store, o.settings, o.settingsDefault)
		reasonVal := "folded"
		if o.settings != nil && o.settings.Reasoning == sdk.ReasoningExpanded {
			reasonVal = "expanded"
		}
		toolsVal := "folded"
		if o.detailedTools {
			toolsVal = "expanded"
		}
		rows := [][2]string{
			{"Model", modelVal},
			{"Thinking", thinkVal},
			{"Reasoning display", reasonVal},
			{"Tool details", toolsVal},
		}
		body = o.renderListBody(len(rows), max(1, bodyH), innerW, pal, func(i int) (string, string) {
			return rows[i][0], pal.Ink(theme.RoleAccent, rows[i][1])
		})

	case OverlayDiff:
		if o.diffPatch != nil && o.diffSummary != nil && o.diffFileIdx < len(o.diffSummary.Files) {
			f := o.diffSummary.Files[o.diffFileIdx]
			title = "Diff · " + f.Path
			rightMeta = fmt.Sprintf("%d/%d", o.diffFileIdx+1, len(o.diffSummary.Files))
			footer = "↑↓/pgup/pgdn scroll  n/p file  esc files"
			vpH := max(1, bodyH)
			o.diffPatchViewH = vpH
			var themeRev uint64
			if pal != nil {
				themeRev = pal.Revision
			}
			if o.diffPatchFitW != innerW || o.diffPatchFitFrame != framed || o.diffPatchFitTheme != themeRev || len(o.diffPatchFit) != len(o.diffPatchRaw) {
				o.diffPatchFit = make([]string, len(o.diffPatchRaw))
				if framed {
					lGlyph, rGlyph := st.FocusLeftGlyph, st.FocusRightGlyph
					for i, line := range o.diffPatchRaw {
						o.diffPatchFit[i] = lGlyph + text.Fit(line, innerW) + rGlyph
					}
				} else {
					for i, line := range o.diffPatchRaw {
						o.diffPatchFit[i] = text.Fit(line, innerW)
					}
				}
				o.diffPatchFitW = innerW
				o.diffPatchFitFrame = framed
				o.diffPatchFitTheme = themeRev
			}
			maxScroll := max(0, len(o.diffPatchFit)-vpH)
			o.diffPatchScrl = max(0, min(o.diffPatchScrl, maxScroll))
			end := min(len(o.diffPatchFit), o.diffPatchScrl+vpH)
			body = o.diffPatchFit[o.diffPatchScrl:end]
			if framed && vpH > 0 {
				o.selectableRects = append(o.selectableRects, selRect{minX: 1, maxX: width - 2, minY: 1, maxY: min(height-2, vpH)})
			} else if vpH > 0 {
				o.selectableRects = append(o.selectableRects, selRect{minX: 0, maxX: width - 1, minY: 2, maxY: min(height-1, 1+vpH)})
			}
		} else {
			title = "Git diff · " + strings.ToUpper(o.diffBaseline)
			footer = "↑↓ move  ↵ open patch  r refresh  esc close"
			if o.diffSummary != nil && o.diffSummary.Checkpoint {
				footer = "↑↓ move  ↵ patch  tab range  r refresh  esc close"
			}
			switch {
			case o.diffLoading && o.diffSummary == nil:
				body = []string{"  " + pal.Ink(theme.RoleQuiet, "Loading diff…")}
			case o.diffErr != "":
				body = []string{"  " + pal.Ink(theme.RoleError, o.diffErr)}
			case o.diffSummary == nil || len(o.diffSummary.Files) == 0:
				body = []string{"  " + pal.Ink(theme.RoleQuiet, "Working tree clean.")}
			default:
				rightMeta = fmt.Sprintf("%d files", len(o.diffSummary.Files))
				body = o.renderDiffFileTable(o.diffSummary.Files, max(1, bodyH), innerW, pal, framed)
			}
		}

	case OverlayThreadArchive:
		// Centered modal renders via renderArchiveModal; direct ViewLines never enables Enter.
		o.archiveVisible = false
		title, footer = "Enlarge to confirm", "esc back"

	case OverlayWorkspaceTrust:
		title, rightMeta, footer, body = o.workspaceTrustPanelContent(pal, innerW, height)

	case OverlayProviderLogin:
		title = "Sign in to a provider"
		items := o.filteredLoginProviders()
		if o.query != "" {
			rightMeta = fmt.Sprintf("/%s · %d", o.query, len(items))
		} else {
			rightMeta = fmt.Sprintf("%d providers", len(items))
		}
		footer = "↑↓ move  type filter  ↵ sign in  esc back"
		if len(items) == 0 {
			body = []string{"  " + pal.Ink(theme.RoleQuiet, "No matching providers.")}
		} else {
			body = o.renderListBody(len(items), max(1, bodyH), innerW, pal, func(i int) (string, string) {
				p := items[i]
				label := text.OneLine(p.Label)
				if label == "" {
					label = text.OneLine(p.ID)
				}
				return label, pal.Ink(theme.RoleQuiet, text.OneLine(p.Description))
			})
		}

	case OverlayThemePicker:
		title = "Themes"
		rightMeta = string(allFillModes[o.themeFillsIdx]) + " fills"
		footer = "↑↓ preview  ←→ fills  ↵ apply  esc cancel"
		total := len(o.themeChoices) + 1
		body = o.renderListBody(total, max(1, bodyH), innerW, pal, func(i int) (string, string) {
			if i == len(o.themeChoices) {
				return "Surface fills", pal.Ink(theme.RoleAccent, string(allFillModes[o.themeFillsIdx]))
			}
			c := o.themeChoices[i]
			mark := " "
			if c.Name == o.origTheme.theme.Name {
				mark = pal.Ink(theme.RoleSuccess, "✓")
			}
			sample := pal.Ink(theme.RoleAccent, "●") + " " + pal.Ink(theme.RoleSuccess, "✓") + " " + pal.Ink(theme.RoleRunning, "◐") + " " + pal.Ink(theme.RoleError, "✗")
			return mark + " " + c.Name, sample
		})
	}

	if framed {
		var themeRev uint64
		if pal != nil {
			themeRev = pal.Revision
		}
		bk := overlayBorderCacheKey{
			width:     width,
			themeRev:  themeRev,
			title:     title,
			rightMeta: rightMeta,
			footer:    footer,
		}
		if !o.borderCacheOK || o.borderCacheKey != bk {
			titleRendered := st.PanelTitle.Render(title)
			metaRendered := ""
			if rightMeta != "" {
				metaRendered = st.BadgeCount.Render(rightMeta)
			}
			o.borderCacheTop = renderRoundedTopBorder(titleRendered, metaRendered, width, pal, true)
			o.borderCacheBot = renderRoundedBottomBorder(pal.Ink(theme.RoleQuiet, footer), width, pal, true)
			o.borderCacheBlank = st.FocusLeftGlyph + text.Spaces(innerW) + st.FocusRightGlyph
			o.borderCacheKey = bk
			o.borderCacheOK = true
		}

		out := make([]string, 0, height)
		out = append(out, o.borderCacheTop)

		preFramed := o.kind == OverlayDiff && o.diffPatch != nil && o.diffPatchFitW == innerW && o.diffPatchFitFrame
		lGlyph, rGlyph := st.FocusLeftGlyph, st.FocusRightGlyph
		for i := range bodyH {
			if i < len(body) {
				if preFramed {
					out = append(out, body[i])
				} else {
					out = append(out, lGlyph+text.Fit(body[i], innerW)+rGlyph)
				}
			} else {
				out = append(out, o.borderCacheBlank)
			}
		}
		out = append(out, o.borderCacheBot)
		for len(out) < height {
			out = append(out, text.Spaces(width))
		}
		return out[:height]
	}

	out := make([]string, 0, height)
	out = append(out, joinLeftRight(
		" "+pal.Ink(theme.RoleStrong, text.Truncate(title, max(8, width-text.Width(rightMeta)-4))),
		pal.Ink(theme.RoleQuiet, rightMeta)+" ",
		width,
	))
	out = append(out, pal.Ink(theme.RoleQuiet, strings.Repeat("─", width)))

	footerH := min(2, max(0, height-2))
	unframedBodyH := max(0, height-2-footerH)
	blank := text.Spaces(width)
	preFitted := o.kind == OverlayDiff && o.diffPatch != nil && o.diffPatchFitW == width
	for i := range unframedBodyH {
		if i < len(body) {
			if preFitted {
				out = append(out, body[i])
			} else {
				out = append(out, text.Fit(body[i], width))
			}
		} else {
			out = append(out, blank)
		}
	}
	if footerH == 2 {
		out = append(out, pal.Ink(theme.RoleQuiet, strings.Repeat("─", width)))
		out = append(out, text.Fit(" "+pal.Ink(theme.RoleQuiet, footer), width))
	} else if footerH == 1 {
		out = append(out, text.Fit(" "+pal.Ink(theme.RoleQuiet, footer), width))
	}
	for len(out) < height {
		out = append(out, blank)
	}
	return out[:height]
}

type diffTableCacheKey struct {
	revision string
	count    int
	cursor   int
	scroll   int
	bodyH    int
	width    int
	framed   bool
	themeRev uint64
}

func truncateLeftPath(p string, maxW int) string {
	p = text.OneLine(p)
	if maxW <= 0 {
		return ""
	}
	if text.Width(p) <= maxW {
		return p
	}
	if maxW == 1 {
		return "…"
	}
	runes := []rune(p)
	// Walk backwards from the end so the filename stays visible.
	w := 1 // leading "…"
	start := len(runes)
	for start > 0 {
		rw := text.Width(string(runes[start-1]))
		if w+rw > maxW {
			break
		}
		w += rw
		start--
	}
	return "…" + string(runes[start:])
}

// renderDiffFileTable renders the git diff file list using Lip Gloss v2's
// structured table component with status colors, right-aligned +/- stats,
// cached output, and left-truncated paths that preserve filenames.
func (o *OverlayModel) renderDiffFileTable(files []sdk.GitDiffFile, bodyH, width int, pal *theme.Palette, framed bool) []string {
	count := len(files)
	o.lastItemLen = count
	// Table has 2 header rows (column headers + rule) when bodyH >= 4 and width >= 36.
	if bodyH < 4 || width < 36 {
		return o.renderListBody(count, bodyH, width, pal, func(i int) (string, string) {
			f := files[i]
			stRole := theme.RoleWarning
			if f.Status == "A" {
				stRole = theme.RoleSuccess
			} else if f.Status == "D" {
				stRole = theme.RoleError
			}
			stats := ""
			if f.Added != nil && f.Removed != nil {
				stats = pal.Ink(theme.RoleSuccess, fmt.Sprintf("+%d", *f.Added)) + " " + pal.Ink(theme.RoleError, fmt.Sprintf("-%d", *f.Removed))
			}
			return pal.Ink(stRole, f.Status) + "  " + truncateLeftPath(f.Path, max(8, width-16)), stats
		})
	}

	visH := bodyH - 2
	o.lastBodyH = visH
	if framed {
		o.lastBodyStartY = 3 // top border (1) + table header (1) + header rule (1)
	} else {
		o.lastBodyStartY = 4
	}
	if o.cursor >= count {
		o.cursor = count - 1
	}
	if o.cursor < 0 {
		o.cursor = 0
	}
	if o.cursor < o.scroll {
		o.scroll = o.cursor
	}
	if o.cursor >= o.scroll+visH {
		o.scroll = o.cursor - visH + 1
	}

	var themeRev uint64
	if pal != nil {
		themeRev = pal.Revision
	}
	rev := ""
	if o.diffSummary != nil {
		rev = o.diffSummary.Revision
	}
	tk := diffTableCacheKey{
		revision: rev,
		count:    count,
		cursor:   o.cursor,
		scroll:   o.scroll,
		bodyH:    bodyH,
		width:    width,
		framed:   framed,
		themeRev: themeRev,
	}
	if o.diffTableOK && o.diffTableKey == tk {
		return o.diffTableRows
	}

	end := min(count, o.scroll+visH)
	rows := make([][]string, 0, end-o.scroll)
	pathRoom := max(12, width-28)
	for i := o.scroll; i < end; i++ {
		f := files[i]
		mark := " "
		if i == o.cursor {
			mark = "›"
		}
		addStr, delStr := "", ""
		if f.Added != nil {
			addStr = fmt.Sprintf("+%d", *f.Added)
		}
		if f.Removed != nil {
			delStr = fmt.Sprintf("-%d", *f.Removed)
		}
		rows = append(rows, []string{mark, f.Status, truncateLeftPath(f.Path, pathRoom), addStr, delStr})
	}

	st := pal.V2()
	selectedRel := o.cursor - o.scroll
	tbl := table.New().
		Border(lipgloss.NormalBorder()).
		BorderTop(false).
		BorderBottom(false).
		BorderLeft(false).
		BorderRight(false).
		BorderColumn(false).
		BorderHeader(true).
		BorderStyle(st.TableBorder).
		Width(width).
		Wrap(false).
		Headers(" ", "ST", "FILE", "+ADD", "-DEL").
		Rows(rows...).
		StyleFunc(func(row, col int) lipgloss.Style {
			if row == table.HeaderRow {
				if col >= 3 {
					return st.TableHeaderRight
				}
				return st.TableHeader
			}
			if row == selectedRel {
				if col >= 3 {
					return st.TableSelectedRight
				}
				return st.TableSelected
			}
			switch col {
			case 0:
				return st.TableCellMuted
			case 1:
				if row >= 0 && row < len(rows) {
					switch rows[row][1] {
					case "A":
						return st.TableCellSuccess
					case "D":
						return st.TableCellError
					default:
						return st.TableCellWarning
					}
				}
				return st.TableCellWarning
			case 3:
				return st.TableCellSuccessRight
			case 4:
				return st.TableCellErrorRight
			default:
				return st.TableCell
			}
		})

	out := strings.Split(tbl.Render(), "\n")
	o.diffTableKey = tk
	o.diffTableRows = out
	o.diffTableOK = true
	return out
}

func (o *OverlayModel) renderListBody(count, bodyH, width int, pal *theme.Palette, rowFn func(i int) (string, string)) []string {
	o.lastBodyH = bodyH
	o.lastItemLen = count
	if count == 0 {
		return []string{"  " + pal.Ink(theme.RoleQuiet, "No matching items.")}
	}
	if o.cursor >= count {
		o.cursor = count - 1
	}
	if o.cursor < 0 {
		o.cursor = 0
	}
	if o.cursor < o.scroll {
		o.scroll = o.cursor
	}
	if o.cursor >= o.scroll+bodyH {
		o.scroll = o.cursor - bodyH + 1
	}
	end := min(count, o.scroll+bodyH)
	out := make([]string, 0, end-o.scroll)
	for i := o.scroll; i < end; i++ {
		left, right := rowFn(i)
		cursorMark := "  "
		if i == o.cursor {
			cursorMark = pal.Ink(theme.RoleCursor, "› ")
		}
		rightStr := ""
		if right != "" {
			rightStr = right + " "
		}
		row := joinLeftRight(cursorMark+left, rightStr, width)
		if i == o.cursor {
			row = pal.PaintSelectedRow(row, true)
		}
		out = append(out, row)
	}
	return out
}

func compatibleThinking(available []string, current string) string {
	if slices.Contains(available, current) {
		return current
	}
	for _, preferred := range []string{"medium", "high", "low", "off", "minimal", "xhigh", "max"} {
		if slices.Contains(available, preferred) {
			return preferred
		}
	}
	if len(available) != 0 {
		return available[0]
	}
	if current != "" {
		return current
	}
	return "off"
}

func currentThinking(store *Store, settings *sdk.SettingsSnapshot, defaultScope bool) string {
	if !defaultScope {
		if store.ActiveThreadID.Valid() {
			if store.ActiveState != nil && store.ActiveState.Agent.ThinkingLevel != "" {
				return store.ActiveState.Agent.ThinkingLevel
			}
		} else if store.DraftThinking != "" {
			return store.DraftThinking
		}
	}
	if settings != nil && settings.ThinkingLevel != "" {
		return settings.ThinkingLevel
	}
	if store.Intro != nil && store.Intro.Thinking != "" {
		return store.Intro.Thinking
	}
	return "off"
}

func cycleString(values []string, cur string, delta int) string {
	if len(values) == 0 {
		return cur
	}
	idx := slices.Index(values, cur)
	if idx < 0 {
		idx = 0
	}
	next := (idx + delta) % len(values)
	if next < 0 {
		next += len(values)
	}
	return values[next]
}
