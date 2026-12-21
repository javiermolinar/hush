package v2

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/imgrender"
	"github.com/javiermolinar/hush/tui/internal/markdown"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

const stopConfirmSpan = 2 * time.Second

type entryCacheKey struct {
	threadID      sdk.ID
	entryID       sdk.ID
	width         int
	themeRev      uint64
	burstCount    int
	showReasoning bool
	imagesRev     uint64
	cwd           string
}

// ThreadViewModel owns the main pane: top header, transcript viewport with
// per-entry render cache, live status rule, textarea composer, and help footer.
type hitRegion struct {
	y      int
	startX int
	endX   int
	action string
	arg    string
}

type cacheEnvKey struct {
	width         int
	themeRev      uint64
	showReasoning bool
	hideImages    bool
}

type cachedEntry struct {
	lines       []string
	toggleRelYs []int                    // offsets inside lines that are burst/thought toggle headers
	codeCopyYs  map[int]CopyCodeBlockMsg // offsets inside lines that are code-block copy rules
}

type footerCacheKey struct {
	focus    FocusZone
	width    int
	themeRev uint64
}

type headerCacheKey struct {
	width          int
	layout         LayoutMode
	themeRev       uint64
	ws             string
	title          string
	branch         string
	ctxKnown       bool
	ctxEst         bool
	ctxPct         int
	spendTokens    uint64
	spendCost      float64
	attInput       int
	attRunning     int
	attUnread      int
	stripPlanID    string
	stripPlanTitle string
	stripPlanDone  int
	stripPlanTotal int
	stripPlanRun   bool
	liveAgents     int
	railKey        string
}

type statusCacheKey struct {
	width          int
	layout         LayoutMode
	themeRev       uint64
	stopArmed      bool
	isRunning      bool
	phase          string
	elapsedLabel   string
	notice         string
	noticeRole     theme.Role
	connectErr     string
	attInput       int
	archived       bool
	stagedSig      string
	showReasoning  bool
	model          string
	ctxKnown       bool
	ctxEst         bool
	ctxPct         int
	liveSubagents  int
	diffFiles      int
	diffAdded      int64
	diffRemoved    int64
	diffNeedsTrust bool
}

type composerFrameCacheKey struct {
	width    int
	focused  bool
	themeRev uint64
}

type mainPaneCacheKey struct {
	width           int
	height          int
	layout          LayoutMode
	focus           FocusZone
	themeRev        uint64
	threadID        sdk.ID
	entryCount      int
	firstEntryID    sdk.ID
	lastEntryID     sdk.ID
	imagesRev       uint64
	cwd             string
	showReasoning   bool
	hideImages      bool
	composerRev     uint64
	slashCursor     int
	slashDismissed  bool
	archiveDock     bool
	stagedImgCount  int
	notice          string
	noticeRole      theme.Role
	connectErr      string
	isRunning       bool
	archived        bool
	stopArmed       bool
	elapsedSec      int
	liveSubagents   int
	diffFiles       int
	diffAdded       int64
	diffRemoved     int64
	diffNeedsTrust  bool
	branch          string
	ctxKnown        bool
	ctxEst          bool
	ctxPct          int
	spendTokens     uint64
	spendCost       float64
	modelLabel      string
	wsName          string
	threadTitle     string
	attInput        int
	attRunning      int
	attUnread       int
	stripPlanID     string
	stripPlanDone   int
	stripPlanTotal  int
	stripPlanRun    bool
	vpAtBottom      bool
	vpAnchor        blockAnchor
	vpPendingScroll int
	streamAttempt   uint64
	streamBlocks    int
	streamSig       uint64
	toolsSig        uint64
	compactions     int
	failureTask     sdk.ID
	failureReason   string
	failureDetail   string
	stoppedAtUnix   int64
	cacheSize       int
}

type ThreadViewModel struct {
	vp       transcriptViewport
	composer composerEditor
	help     help.Model

	composerKeys ComposerKeys
	railKeys     RailKeys
	helpKeys     HelpKeys

	width      int
	height     int
	vpHeight   int
	headerRows int

	cache           map[entryCacheKey]cachedEntry
	cacheThreadID   sdk.ID
	lastCacheEnv    cacheEnvKey
	blocks          []transcriptBlock
	blockState      blockIndexState
	lastBlockKey    blockIndexKey
	liveProseStream markdown.Stream
	liveThinkStream markdown.Stream
	atBottom        bool
	lastRenderedSig string
	lastThemeRev    uint64
	stopArmedAt     time.Time
	composerFocused bool
	archiveDock     bool // suppress slash completions under the archive sheet
	showReasoning   bool
	hideImages      bool
	slashCursor     int
	slashDismissed  bool
	stagedImages    []stagedImage
	history         []composerDraft
	historyIdx      int
	historyScratch  composerDraft

	// Memoized chrome & full main-pane frame (skips main-pane render on rail nav,
	// and avoids rebuilding Lip Gloss pills/borders on typing & streaming).
	footerCacheKey        footerCacheKey
	footerCacheVal        string
	footerCacheOK         bool
	headerCacheKey        headerCacheKey
	headerCacheLines      []string
	headerCacheHits       []hitRegion
	headerCacheOK         bool
	statusCacheKey        statusCacheKey
	statusCacheLine       string
	statusCacheHits       []hitRegion
	statusCacheDiffStartX int
	statusCacheDiffEndX   int
	statusCacheOK         bool
	composerFrameKey      composerFrameCacheKey
	composerFrameTop      string
	composerFrameBot      string
	composerFrameOK       bool
	mainCacheKey          mainPaneCacheKey
	mainCacheValid        bool
	mainFrameRev          uint64
	joinedRev             uint64
	joinedVal             string

	// Exact rendered hit-boxes & last rendered lines for mouse click hit-testing.
	diffBadgeY      int
	diffBadgeStartX int
	diffBadgeEndX   int
	hitRegions      []hitRegion
	selectableRects []selRect
	slashPopupY     int
	slashPopupEndY  int
	slashPopupIDs   []string
	vpStartY        int
	renderedLines   []string
}

type stagedImage struct {
	label string
	img   sdk.Image
}

func NewThreadViewModel(cKeys ComposerKeys, rKeys RailKeys, pal *theme.Palette) ThreadViewModel {
	vp := newTranscriptViewport(80, 16)

	ta := textarea.New()
	ta.Prompt = ""
	ta.ShowLineNumbers = false
	ta.CharLimit = maxComposerBytes
	ta.MaxHeight = 0
	ta.Placeholder = "Message…"
	// Keep enter for submit; shift+enter / ctrl+enter / alt+j insert newline.
	// Trailing "\" + enter also inserts a newline on terminals without enhanced key support.
	ta.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("shift+enter", "ctrl+enter", "alt+j"), key.WithHelp("shift+enter", "newline"))
	ta.SetStyles(pal.TextareaStyles())
	ta.SetVirtualCursor(false)
	ta.SetWidth(72)
	ta.SetHeight(1)
	ta.Focus()

	h := help.New()
	h.ShortSeparator = " · "
	h.Styles = pal.HelpStyles()

	return ThreadViewModel{
		vp:              vp,
		composer:        composerEditor{Model: ta, sizeDirty: true},
		help:            h,
		composerKeys:    cKeys,
		railKeys:        rKeys,
		helpKeys:        DefaultHelpKeys(),
		cache:           make(map[entryCacheKey]cachedEntry),
		atBottom:        true,
		composerFocused: true,
		historyIdx:      -1,
	}
}

func (tv *ThreadViewModel) SetSize(width, height int) {
	tv.width = max(1, width)
	tv.height = max(1, height)
	tv.help.SetWidth(max(1, tv.width-2))
	tv.resizeInternal()
}

func (tv *ThreadViewModel) SetFocused(focused bool) tea.Cmd {
	tv.composerFocused = focused
	tv.resizeInternal()
	if focused {
		return tv.composer.Focus()
	}
	tv.composer.Blur()
	return nil
}

func (tv *ThreadViewModel) SyncTheme(pal *theme.Palette) {
	if pal == nil {
		return
	}
	if tv.lastThemeRev != pal.Revision {
		tv.lastThemeRev = pal.Revision
		tv.help.Styles = pal.HelpStyles()
		tv.composer.SetStyles(pal.TextareaStyles())
		clear(tv.cache)
		tv.lastRenderedSig = ""
		tv.footerCacheOK = false
		tv.mainCacheValid = false
	}
}

func (tv *ThreadViewModel) SetShowReasoning(v bool) {
	if tv.showReasoning != v {
		tv.showReasoning = v
		tv.lastRenderedSig = ""
	}
}

func (tv *ThreadViewModel) ShowReasoning() bool { return tv.showReasoning }

func (tv *ThreadViewModel) SetHideImages(v bool) {
	if tv.hideImages != v {
		tv.hideImages = v
		tv.lastRenderedSig = ""
	}
}

func (tv *ThreadViewModel) ComposerEmpty() bool {
	return strings.TrimSpace(tv.composer.Value()) == "" && len(tv.stagedImages) == 0
}

func (tv *ThreadViewModel) ClearComposer() {
	tv.composer.Reset()
	tv.stagedImages = nil
	tv.slashCursor = 0
	tv.slashDismissed = false
	tv.historyIdx = -1
	tv.historyScratch = composerDraft{}
	tv.resizeInternal()
}

func (tv *ThreadViewModel) recordHistory(draft composerDraft, body string) {
	if strings.TrimSpace(body) == "" {
		return
	}
	if n := len(tv.history); n > 0 && tv.history[n-1].expanded() == body {
		return
	}
	const maxHistory = 100
	tv.history = append(tv.history, draft)
	if len(tv.history) > maxHistory {
		tv.history = tv.history[len(tv.history)-maxHistory:]
	}
}

func (tv *ThreadViewModel) recallHistory(delta int) bool {
	if len(tv.history) == 0 {
		return false
	}
	var draft composerDraft
	switch {
	case delta < 0 && tv.historyIdx == -1:
		tv.historyScratch = tv.composer.draft()
		tv.historyIdx = len(tv.history) - 1
	case delta < 0 && tv.historyIdx > 0:
		tv.historyIdx--
	case delta < 0 || tv.historyIdx == -1:
		return false
	case tv.historyIdx+1 < len(tv.history):
		tv.historyIdx++
	default:
		tv.historyIdx = -1
		draft, tv.historyScratch = tv.historyScratch, composerDraft{}
	}
	if tv.historyIdx >= 0 {
		draft = tv.history[tv.historyIdx]
	}
	tv.composer.setDraftAt(draft, len(draft.text))
	tv.resizeInternal()
	return true
}

// isSlashCommandToken reports whether firstWord is a slash command rather than
// a filesystem path (matching hush v1: a second "/" in the first token indicates a path).
func isSlashCommandToken(firstWord string) bool {
	if !strings.HasPrefix(firstWord, "/") {
		return false
	}
	if strings.HasPrefix(strings.ToLower(firstWord), "/skill:") {
		return false
	}
	return !strings.ContainsRune(firstWord[1:], '/')
}

func (tv *ThreadViewModel) AddStagedImage(label string, img sdk.Image) bool {
	if len(tv.stagedImages) >= sdk.MaxImageCount {
		return false
	}
	total := len(img.Data)
	for _, s := range tv.stagedImages {
		total += len(s.img.Data)
	}
	if total > sdk.MaxImageBytes {
		return false
	}
	tv.stagedImages = append(tv.stagedImages, stagedImage{label: label, img: img})
	return true
}

func detectPastedImagePath(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, `"'`)
	if s == "" || strings.ContainsAny(s, "\r\n") {
		return ""
	}
	if strings.HasPrefix(s, "file://") {
		u, err := url.Parse(s)
		if err != nil || (u.Host != "" && u.Host != "localhost") || u.RawQuery != "" || u.Fragment != "" {
			return ""
		}
		s = u.Path
	}
	if !filepath.IsAbs(s) {
		return ""
	}
	switch strings.ToLower(filepath.Ext(s)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return s
	}
	return ""
}

// slashSuggestions returns live command completions when the composer starts
// with a single slash command token (excluding paths like /Users/... and /skill:).
func (tv *ThreadViewModel) slashSuggestions() ([]paletteAction, bool) {
	if !tv.composerFocused || tv.slashDismissed || tv.archiveDock {
		return nil, false
	}
	val := tv.composer.Value()
	if !strings.HasPrefix(val, "/") || strings.ContainsAny(val, " \t\n\r") {
		return nil, false
	}
	if !isSlashCommandToken(val) {
		return nil, false
	}
	return matchSlashActions(val), true
}

func (tv *ThreadViewModel) renderSlashPopup(pal *theme.Palette, maxRows int) []string {
	matches, open := tv.slashSuggestions()
	if !open || maxRows < 2 {
		return nil
	}
	bodyMax := min(8, maxRows-1)
	if len(matches) == 0 {
		return []string{
			pal.Ink(theme.RoleQuiet, strings.Repeat("─", tv.width)),
			text.Fit("  "+pal.Ink(theme.RoleQuiet, "No matching commands · esc dismiss"), tv.width),
		}
	}
	if tv.slashCursor >= len(matches) {
		tv.slashCursor = len(matches) - 1
	}
	if tv.slashCursor < 0 {
		tv.slashCursor = 0
	}
	start := 0
	if tv.slashCursor >= bodyMax {
		start = tv.slashCursor - bodyMax + 1
	}
	end := min(len(matches), start+bodyMax)

	out := make([]string, 0, 1+(end-start))
	ids := make([]string, 0, end-start)
	out = append(out, pal.Ink(theme.RoleQuiet, strings.Repeat("─", tv.width)))
	for i := start; i < end; i++ {
		a := matches[i]
		ids = append(ids, a.id)
		mark := "  "
		if i == tv.slashCursor {
			mark = pal.Ink(theme.RoleCursor, "› ")
		}
		cmdCol := text.Fit(a.slash, 12)
		left := mark + pal.Ink(theme.RoleStrong, cmdCol) + " " + pal.Ink(theme.RoleQuiet, a.title)
		right := pal.Ink(theme.RoleQuiet, a.keys) + " "
		row := joinLeftRight(left, right, tv.width)
		if i == tv.slashCursor {
			row = pal.PaintSelectedRow(row, true)
		}
		out = append(out, row)
	}
	tv.slashPopupIDs = ids
	return out
}

func (tv *ThreadViewModel) composerPrompt(running bool) string {
	if running {
		return "steer › "
	}
	return "you › "
}

func (tv *ThreadViewModel) footerRows() int {
	if tv.composerFocused {
		return 0
	}
	return 2
}

func (tv *ThreadViewModel) composerFramed() bool {
	return tv.height >= 10 && tv.width >= 24
}

func (tv *ThreadViewModel) composerOuterHeight() int {
	if tv.composerFramed() {
		return tv.composer.Height() + 2
	}
	return tv.composer.Height()
}

func (tv *ThreadViewModel) resizeInternal() {
	borderW := 0
	if tv.composerFramed() {
		borderW = 2 // left + right rounded border glyphs
	}
	promptW := text.Width("steer › ") + 1
	tv.composer.resize(max(8, tv.width-promptW-borderW-1), max(1, min(6, tv.height/4)))

	hRows := max(1, tv.headerRows)
	// Chrome rows: header, top rule, status pill bar, composer (with optional frame) and optional footer.
	chrome := hRows + 2 + tv.composerOuterHeight() + tv.footerRows()
	vpH := max(0, tv.height-chrome)
	tv.vpHeight = vpH
	if tv.vp.Width() != tv.width {
		tv.vp.SetWidth(tv.width)
	}
	if targetH := max(1, vpH); tv.vp.Height() != targetH {
		tv.vp.SetHeight(targetH)
	}
	if tv.atBottom {
		tv.vp.GotoBottom()
	}
}

func (tv *ThreadViewModel) submitComposer(followUp bool) tea.Cmd {
	draft := tv.composer.draft()
	body := draft.expanded()
	plainLine := len(draft.pastes) == 0 && !strings.ContainsRune(body, '\n')
	if plainLine {
		// Keep single-line prompt behavior, but preserve indentation and
		// trailing newlines in multiline drafts and folded pastes.
		body = strings.TrimSpace(body)
		draft.text = body
	}
	if strings.TrimSpace(body) == "" && len(tv.stagedImages) == 0 {
		return nil
	}
	var images []sdk.Image
	if len(tv.stagedImages) > 0 {
		images = make([]sdk.Image, len(tv.stagedImages))
		for i, s := range tv.stagedImages {
			images[i] = s.img
		}
	}
	tv.ClearComposer()
	tv.stopArmedAt = time.Time{}
	if len(images) == 0 && plainLine && strings.HasPrefix(body, "/") {
		fields := strings.Fields(body)
		rawCmd := fields[0]
		if isSlashCommandToken(rawCmd) {
			cmd := strings.ToLower(rawCmd)
			return func() tea.Msg { return SlashCommandMsg{Command: cmd, Raw: rawCmd} }
		}
	}
	tv.recordHistory(draft, body)
	tv.atBottom = true
	return func() tea.Msg { return SubmitPromptMsg{Text: body, FollowUp: followUp, Images: images} }
}

func (tv ThreadViewModel) Update(msg tea.Msg, store *Store, focused bool) (ThreadViewModel, tea.Cmd) {
	switch m := msg.(type) {
	case tea.PasteMsg:
		if !focused {
			return tv, nil
		}
		if p := detectPastedImagePath(m.Content); p != "" {
			return tv, func() tea.Msg { return PasteImagePathMsg{Path: p} }
		}
		if len(m.Content) > maxComposerBytes || !tv.composer.insert(foldedComposerPaste(m.Content, tv.composer.lastPaste+1)) {
			store.Notice = pasteTooLarge
			store.NoticeRole = theme.RoleWarning
			return tv, nil
		}
		if store.Notice == pasteTooLarge {
			store.Notice = ""
		}
		tv.resizeInternal()
		return tv, nil

	case tea.MouseWheelMsg:
		btn := m.Mouse().Button
		switch btn {
		case tea.MouseWheelUp:
			tv.vp.ScrollBy(-3)
		case tea.MouseWheelDown:
			tv.vp.ScrollBy(3)
		default:
			return tv, nil
		}
		tv.atBottom = tv.vp.AtBottom()
		return tv, nil

	case tea.KeyPressMsg:
		if !focused {
			return tv, nil
		}
		// Live "/" slash-command completion takes priority while active.
		if matches, open := tv.slashSuggestions(); open {
			switch m.String() {
			case "esc":
				// Dismiss the popup without deleting the user's draft (matching v1).
				tv.slashDismissed = true
				tv.slashCursor = 0
				return tv, nil
			case "up":
				if tv.slashCursor > 0 {
					tv.slashCursor--
				}
				return tv, nil
			case "down":
				if tv.slashCursor+1 < len(matches) {
					tv.slashCursor++
				}
				return tv, nil
			case "tab":
				if len(matches) > 0 {
					idx := max(0, min(tv.slashCursor, len(matches)-1))
					tv.composer.SetValue(matches[idx].slash)
					tv.slashCursor = 0
					tv.resizeInternal()
				}
				return tv, nil
			case "enter":
				if len(matches) > 0 {
					idx := max(0, min(tv.slashCursor, len(matches)-1))
					id := matches[idx].id
					tv.ClearComposer()
					tv.stopArmedAt = time.Time{}
					return tv, func() tea.Msg { return RunPaletteActionMsg{ActionID: id} }
				}
				return tv, tv.submitComposer(false)
			}
		}

		// Empty-composer shortcuts first.
		if tv.ComposerEmpty() {
			if key.Matches(m, tv.composerKeys.FocusRail) {
				tv.stopArmedAt = time.Time{}
				return tv, func() tea.Msg { return FocusRailMsg{} }
			}
			if key.Matches(m, tv.composerKeys.Help) {
				tv.stopArmedAt = time.Time{}
				return tv, func() tea.Msg { return ToggleHelpMsg{} }
			}
		}

		switch {
		case key.Matches(m, tv.composerKeys.ScrollUp):
			tv.vp.PageUp()
			tv.atBottom = tv.vp.AtBottom()
			return tv, nil
		case key.Matches(m, tv.composerKeys.ScrollDown):
			tv.vp.PageDown()
			tv.atBottom = tv.vp.AtBottom()
			return tv, nil
		case key.Matches(m, tv.composerKeys.ScrollTop):
			tv.vp.GotoTop()
			tv.atBottom = tv.vp.AtBottom()
			return tv, nil
		case key.Matches(m, tv.composerKeys.ScrollBottom):
			tv.vp.GotoBottom()
			tv.atBottom = true
			return tv, nil
		case key.Matches(m, tv.composerKeys.Stop):
			// Never wipe the user's draft on Esc (matching v1); arm 2-step Stop only while running.
			if store.IsRunning() {
				now := time.Now()
				if !tv.stopArmedAt.IsZero() && now.Sub(tv.stopArmedAt) <= stopConfirmSpan {
					tv.stopArmedAt = time.Time{}
					return tv, func() tea.Msg { return AbortThreadMsg{} }
				}
				tv.stopArmedAt = now
				return tv, nil
			}
			return tv, nil
		case m.String() == "up":
			if tv.composer.atVisualEdge(true) && tv.recallHistory(-1) {
				return tv, nil
			}
		case m.String() == "down":
			if tv.composer.atVisualEdge(false) && tv.recallHistory(1) {
				return tv, nil
			}
		case key.Matches(m, tv.composer.KeyMap.Paste):
			return tv, readComposerClipboard(store.ActiveThreadID)
		case m.String() == "alt+enter":
			return tv, tv.submitComposer(true)
		case key.Matches(m, tv.composerKeys.Send):
			// Trailing "\" + Enter inserts a newline on terminals without enhanced key reporting.
			if draft := tv.composer.draft(); strings.HasSuffix(draft.text, `\`) && !strings.HasSuffix(draft.text, `\\`) {
				draft.text = strings.TrimSuffix(draft.text, `\`) + "\n"
				tv.composer.setDraftAt(draft, len(draft.text))
				tv.resizeInternal()
				return tv, nil
			}
			return tv, tv.submitComposer(false)
		}

		tv.stopArmedAt = time.Time{}
		tv.slashDismissed = false
		tv.slashCursor = 0
		cmd := tv.composer.updateKey(m)
		tv.resizeInternal()
		return tv, cmd
	}

	if focused {
		switch msg.(type) {
		case tea.MouseMsg:
			return tv, nil
		}
		return tv, tv.composer.updateMsg(msg)
	}
	return tv, nil
}

// SyncTranscript refreshes only the visible viewport rows lazily from the
// newest block back (or from the current scroll anchor), reusing cached entry
// layouts across streaming tokens and thread switches.
func (tv *ThreadViewModel) SyncTranscript(store *Store, pal *theme.Palette) {
	tv.SyncTheme(pal)
	if tv.cacheThreadID != store.ActiveThreadID {
		tv.cacheThreadID = store.ActiveThreadID
		tv.lastRenderedSig = ""
		tv.liveProseStream = markdown.Stream{}
		tv.liveThinkStream = markdown.Stream{}
		tv.atBottom = true
		tv.vp.GotoBottom()
	}

	entries := store.Entries()
	sig := transcriptSignature(store, len(entries), tv.width, tv.vpHeight, pal.Revision, tv.showReasoning, &tv.vp)
	if sig == tv.lastRenderedSig {
		return
	}
	tv.lastRenderedSig = sig

	tv.renderVisibleTranscript(store, entries, pal)
}

func transcriptSignature(store *Store, entryCount, width, vpHeight int, themeRev uint64, showReasoning bool, vp *transcriptViewport) string {
	var b strings.Builder
	b.WriteString(string(store.ActiveThreadID))
	b.WriteByte('|')
	b.WriteString(strconv.Itoa(entryCount))
	b.WriteByte('|')
	b.WriteString(strconv.Itoa(width))
	b.WriteByte('x')
	b.WriteString(strconv.Itoa(vpHeight))
	b.WriteByte('|')
	b.WriteString(strconv.FormatUint(themeRev, 10))
	if vp != nil {
		if vp.atBottom {
			b.WriteString("|bot")
		} else {
			b.WriteString("|anc:")
			b.WriteString(strconv.Itoa(vp.anchor.block))
			b.WriteByte(':')
			b.WriteString(strconv.Itoa(vp.anchor.row))
			if vp.pendingScroll != 0 {
				b.WriteByte(':')
				b.WriteString(strconv.Itoa(vp.pendingScroll))
			}
		}
	}
	if showReasoning {
		b.WriteString("|r1")
	}
	if store.ImagesRev > 0 {
		b.WriteString("|img:")
		b.WriteString(strconv.FormatUint(store.ImagesRev, 10))
	}
	if cwd := store.ActiveThreadCWD(); cwd != "" {
		b.WriteString("|cwd:")
		b.WriteString(cwd)
	}
	if store.ActiveState != nil {
		if st := store.ActiveState.Streaming; st != nil {
			b.WriteString("|s:")
			b.WriteString(strconv.FormatUint(st.Attempt, 10))
			for _, blk := range st.Blocks {
				b.WriteByte(':')
				b.WriteString(blk.Type)
				b.WriteByte('=')
				b.WriteString(strconv.Itoa(len(blk.Text)))
				b.WriteString(blk.Name)
			}
		}
		if len(store.ActiveState.Tools) > 0 {
			b.WriteString("|t:")
			for _, tl := range store.ActiveState.Tools {
				b.WriteString(tl.CallID)
				b.WriteByte('=')
				b.WriteString(tl.Status)
			}
		}
		if store.ActiveState.Failure != nil {
			b.WriteString("|f:")
			b.WriteString(string(store.ActiveState.Failure.TaskID))
			b.WriteByte(':')
			b.WriteString(store.ActiveState.Failure.Reason)
		}
	}
	return b.String()
}

type burstToolItem struct {
	name    string
	rawArgs string
	failed  bool
}

type collapsedBurst struct {
	ownerID  sdk.ID
	reads    int
	edits    map[string]struct{}
	commands int
	other    int
	failures int
	startMS  uint64
	endMS    uint64
	count    int
	items    []burstToolItem
}

func extractToolTarget(name, rawArgs string) string {
	if rawArgs == "" {
		return ""
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(rawArgs), &args); err != nil {
		return ""
	}
	for _, k := range []string{"path", "command", "query", "planId", "threadId", "prompt"} {
		if s, ok := args[k].(string); ok && strings.TrimSpace(s) != "" {
			return text.OneLine(strings.TrimSpace(s))
		}
	}
	return ""
}

func (b *collapsedBurst) add(msg sdk.Message, callArgs string, callAt uint64) {
	b.count++
	failed := msg.IsError != nil && *msg.IsError
	if failed {
		b.failures++
	}
	b.items = append(b.items, burstToolItem{
		name:    msg.Name,
		rawArgs: callArgs,
		failed:  failed,
	})
	switch msg.Name {
	case "bash":
		b.commands++
	case "read", "thread_read", "hush_plan_read_file":
		b.reads++
	case "edit", "write":
		if !failed {
			var args struct{ Path string }
			if json.Unmarshal([]byte(callArgs), &args) == nil && args.Path != "" {
				if b.edits == nil {
					b.edits = make(map[string]struct{})
				}
				b.edits[filepath.Clean(args.Path)] = struct{}{}
			} else {
				b.other++
			}
		}
	default:
		b.other++
	}
	at := callAt
	if at == 0 || at > msg.TimestampMS {
		at = msg.TimestampMS
	}
	if at > 0 && (b.startMS == 0 || at < b.startMS) {
		b.startMS = at
	}
	if msg.TimestampMS > b.endMS {
		b.endMS = msg.TimestampMS
	}
}

func (b *collapsedBurst) renderLines(pal *theme.Palette, bodyWidth int, expanded bool) []string {
	var parts []string
	if len(b.edits) == 1 {
		parts = append(parts, "edited 1 file")
	} else if len(b.edits) > 1 {
		parts = append(parts, fmt.Sprintf("edited %d files", len(b.edits)))
	}
	if b.reads > 0 {
		parts = append(parts, fmt.Sprintf("read %d", b.reads))
	}
	if b.commands == 1 {
		parts = append(parts, "ran 1 cmd")
	} else if b.commands > 1 {
		parts = append(parts, fmt.Sprintf("ran %d cmds", b.commands))
	}
	if b.other == 1 {
		parts = append(parts, "1 tool")
	} else if b.other > 1 {
		parts = append(parts, fmt.Sprintf("%d tools", b.other))
	}
	if len(parts) == 0 {
		if b.count == 1 {
			parts = append(parts, "1 tool")
		} else {
			parts = append(parts, fmt.Sprintf("%d tools", b.count))
		}
	}
	arrow := "▸ "
	if expanded {
		arrow = "▾ "
	}
	left := pal.Ink(theme.RoleQuiet, arrow+strings.Join(parts, " · "))
	if b.failures > 0 {
		left += pal.Ink(theme.RoleQuiet, " · ") + pal.Ink(theme.RoleError, fmt.Sprintf("%d failed", b.failures))
	}
	if b.startMS > 0 && b.endMS > b.startMS {
		left += pal.Ink(theme.RoleQuiet, " · "+FormatElapsed(time.Duration(b.endMS-b.startMS)*time.Millisecond))
	}
	stamp := ""
	if b.startMS > 0 {
		stamp = pal.Ink(theme.RoleQuiet, time.UnixMilli(int64(b.startMS)).Local().Format("15:04"))
	}
	out := []string{joinLeftRight(left, stamp, bodyWidth)}
	if expanded {
		for _, it := range b.items {
			line := "→ " + text.OneLine(it.name)
			if target := extractToolTarget(it.name, it.rawArgs); target != "" {
				line += " " + target
			}
			line = text.Truncate(line, max(8, bodyWidth-2))
			if it.failed {
				out = append(out, "  "+pal.Ink(theme.RoleError, line+" · failed"))
			} else {
				out = append(out, "  "+pal.Ink(theme.RoleQuiet, line))
			}
		}
	}
	return out
}

func entryHasImage(e sdk.Entry) bool {
	for _, msg := range e.Messages {
		for _, blk := range msg.Blocks {
			if blk.Type == "omitted" && blk.Kind == "image" {
				return true
			}
		}
	}
	return false
}

func (tv *ThreadViewModel) renderVisibleTranscript(store *Store, entries []sdk.Entry, pal *theme.Palette) {
	vpH := max(1, tv.vpHeight)
	bodyW := max(10, tv.width-3) // 2-cell left margin + 1 right margin
	cwd := store.ActiveThreadCWD()
	env := cacheEnvKey{
		width:         bodyW,
		themeRev:      pal.Revision,
		showReasoning: tv.showReasoning,
		hideImages:    tv.hideImages,
	}
	if tv.lastCacheEnv != env {
		// Evict stale entries whenever width, theme, details, or image mode changes.
		clear(tv.cache)
		tv.lastCacheEnv = env
	}
	md := markdown.Renderer{Palette: pal, Workspace: cwd}

	if len(entries) == 0 && (store.ActiveState == nil || store.ActiveState.Streaming == nil) {
		wsName := store.ActiveWorkspaceName()
		if wsName == "" {
			wsName = "this workspace"
		}
		emptyRows := []renderedRow{
			{line: text.Spaces(tv.width)},
			{line: text.Fit("  "+pal.Ink(theme.RoleQuiet, "Start a conversation in "+wsName+" or press Tab to open the rail."), tv.width)},
		}
		tv.blocks = nil
		tv.blockState = blockIndexState{}
		tv.lastBlockKey = blockIndexKey{}
		tv.vp.atBottom = true
		tv.atBottom = true
		tv.vp.pendingScroll = 0
		tv.vp.setVisibleRows(emptyRows, tv.width, vpH, false)
		return
	}

	// Rebuild burst/thought block index only when entries or reasoning visibility changed.
	var firstID, lastID sdk.ID
	if len(entries) > 0 {
		firstID = entries[0].ID
		lastID = entries[len(entries)-1].ID
	}
	bKey := blockIndexKey{
		threadID:      store.ActiveThreadID,
		entryCount:    len(entries),
		firstEntryID:  firstID,
		lastEntryID:   lastID,
		showReasoning: tv.showReasoning,
	}
	if tv.lastBlockKey != bKey {
		if tv.lastBlockKey.threadID == bKey.threadID &&
			tv.lastBlockKey.showReasoning == bKey.showReasoning &&
			tv.lastBlockKey.firstEntryID == bKey.firstEntryID &&
			tv.lastBlockKey.entryCount > 0 &&
			len(entries) > tv.lastBlockKey.entryCount &&
			entries[tv.lastBlockKey.entryCount-1].ID == tv.lastBlockKey.lastEntryID {
			// Append-only growth: scan only the newly committed entries.
			tv.blocks = tv.blockState.appendEntries(tv.blocks, entries[tv.lastBlockKey.entryCount:], tv.lastBlockKey.entryCount, tv.showReasoning)
		} else {
			tv.blockState = blockIndexState{}
			tv.blocks = tv.blockState.appendEntries(tv.blocks[:0], entries, 0, tv.showReasoning)
		}
		tv.lastBlockKey = bKey
	}

	// Compute live tail once (cheap via incremental markdown.Stream).
	// Defer text.Fit until a row is actually selected into the visible viewport
	// so long streaming answers don't run ansi.StringWidth over 512 offscreen rows.
	var liveEntry cachedEntry
	if store.ActiveState != nil {
		var stoppedAtMS uint64
		if !store.StoppedAt.IsZero() {
			stoppedAtMS = uint64(store.StoppedAt.UnixMilli())
		}
		if liveRows := tv.renderLiveTail(store.ActiveState, lastEntryAborted(entries), stoppedAtMS, md, pal, bodyW); len(liveRows) > 0 {
			liveEntry = cachedEntry{lines: liveRows}
		}
	} else {
		tv.liveProseStream = markdown.Stream{}
		tv.liveThinkStream = markdown.Stream{}
	}

	liveIdx := len(tv.blocks)
	getBlock := func(idx int) cachedEntry {
		if idx == liveIdx {
			return liveEntry
		}
		if idx < 0 || idx > liveIdx {
			return cachedEntry{}
		}
		tb := tv.blocks[idx]
		burstCount := 0
		if tb.burst != nil {
			burstCount = tb.burst.count
		}
		var imgRev uint64
		if tb.hasImage {
			imgRev = store.ImagesRev
		}
		ck := entryCacheKey{
			threadID:      store.ActiveThreadID,
			entryID:       tb.entryID,
			width:         bodyW,
			themeRev:      pal.Revision,
			burstCount:    burstCount,
			showReasoning: tv.showReasoning,
			imagesRev:     imgRev,
			cwd:           md.Workspace,
		}
		if ce, ok := tv.cache[ck]; ok {
			return ce
		}
		ce := renderEntry(store, entries[tb.entryIdx], tb.burst, md, pal, bodyW, tv.width, tv.showReasoning, tv.hideImages)
		tv.cache[ck] = ce
		return ce
	}

	blank := text.Spaces(tv.width)
	rowMeta := func(ce cachedEntry, idx, relY int) renderedRow {
		line := ce.lines[relY]
		if idx == liveIdx {
			line = text.Fit(line, tv.width)
		}
		r := renderedRow{
			line:   line,
			anchor: blockAnchor{block: idx, row: relY},
		}
		if len(ce.toggleRelYs) > 0 && slices.Contains(ce.toggleRelYs, relY) {
			r.toggle = true
		}
		if len(ce.codeCopyYs) > 0 {
			if ref, ok := ce.codeCopyYs[relY]; ok {
				r.hasCodeCopy = true
				r.codeCopy = ref
			}
		}
		return r
	}

	collectTail := func() ([]renderedRow, bool) {
		need := vpH + 1
		rev := make([]renderedRow, 0, need)
		haveLater := false
		for b := liveIdx; b >= 0 && len(rev) < need; b-- {
			ce := getBlock(b)
			if len(ce.lines) == 0 {
				continue
			}
			if haveLater {
				rev = append(rev, renderedRow{
					line:   blank,
					anchor: blockAnchor{block: b, row: len(ce.lines)},
				})
				if len(rev) >= need {
					break
				}
			}
			for j := len(ce.lines) - 1; j >= 0 && len(rev) < need; j-- {
				rev = append(rev, rowMeta(ce, b, j))
			}
			haveLater = true
		}
		hasAbove := len(rev) > vpH
		if hasAbove {
			rev = rev[:vpH]
		}
		slices.Reverse(rev)
		return rev, hasAbove
	}

	// Resolve any pending scroll delta lazily across blocks.
	if !tv.vp.atBottom && tv.vp.pendingScroll != 0 {
		delta := tv.vp.pendingScroll
		tv.vp.pendingScroll = 0
		a := tv.vp.anchor
		if a.block > liveIdx {
			a = blockAnchor{block: liveIdx, row: 0}
		}
		if a.block < 0 {
			a = blockAnchor{block: 0, row: 0}
		}
		if delta < 0 {
			rem := -delta
			for rem > 0 {
				ce := getBlock(a.block)
				if len(ce.lines) == 0 {
					if a.block == 0 {
						a.row = 0
						break
					}
					a.block--
					a.row = len(getBlock(a.block).lines)
					continue
				}
				if a.row > len(ce.lines) {
					a.row = len(ce.lines)
				}
				if a.row >= rem {
					a.row -= rem
					rem = 0
					break
				}
				rem -= a.row
				// Find previous non-empty block.
				prev := a.block - 1
				for prev >= 0 && len(getBlock(prev).lines) == 0 {
					prev--
				}
				if prev < 0 {
					a.row = 0
					break
				}
				// Stepping onto the separator after prev costs 1 row.
				a.block = prev
				a.row = len(getBlock(prev).lines)
				rem--
			}
			tv.vp.anchor = a
		} else {
			rem := delta
			for rem > 0 {
				ce := getBlock(a.block)
				if len(ce.lines) == 0 {
					if a.block >= liveIdx {
						tv.vp.atBottom = true
						break
					}
					a.block++
					a.row = 0
					continue
				}
				// Find next non-empty block to know whether a separator exists after a.block.
				next := a.block + 1
				for next <= liveIdx && len(getBlock(next).lines) == 0 {
					next++
				}
				span := len(ce.lines)
				if next <= liveIdx {
					span++ // include separator row
				}
				if a.row+rem < span {
					a.row += rem
					rem = 0
					break
				}
				if next > liveIdx {
					tv.vp.atBottom = true
					break
				}
				rem -= span - a.row
				a.block = next
				a.row = 0
			}
			tv.vp.anchor = a
		}
	}

	if tv.vp.atBottom {
		rows, hasAbove := collectTail()
		tv.atBottom = true
		tv.vp.setVisibleRows(rows, tv.width, vpH, hasAbove)
		tv.evictOffscreenCache(store.ActiveThreadID, rows)
		return
	}

	// Forward walk from anchor.
	a := tv.vp.anchor
	if a.block < 0 {
		a = blockAnchor{block: 0, row: 0}
	}
	rows := make([]renderedRow, 0, vpH)
	pendingSepBlock := -1
	pendingSepRow := 0
	for b := a.block; b <= liveIdx && len(rows) < vpH; b++ {
		ce := getBlock(b)
		if len(ce.lines) == 0 {
			continue
		}
		if pendingSepBlock >= 0 {
			rows = append(rows, renderedRow{
				line:   blank,
				anchor: blockAnchor{block: pendingSepBlock, row: pendingSepRow},
			})
			pendingSepBlock = -1
			if len(rows) >= vpH {
				break
			}
		}
		start := 0
		if b == a.block {
			start = a.row
		}
		if start == len(ce.lines) {
			// Anchor sits directly on the separator after block b.
			pendingSepBlock = b
			pendingSepRow = len(ce.lines)
			continue
		}
		if start > len(ce.lines) {
			continue
		}
		for j := start; j < len(ce.lines) && len(rows) < vpH; j++ {
			rows = append(rows, rowMeta(ce, b, j))
		}
		pendingSepBlock = b
		pendingSepRow = len(ce.lines)
	}

	// Check whether any rows remain below our window; if not, snap back to atBottom.
	hasBelow := false
	if len(rows) == vpH {
		last := rows[len(rows)-1].anchor
		ce := getBlock(last.block)
		if last.row+1 < len(ce.lines) {
			hasBelow = true
		} else {
			for b := last.block + 1; b <= liveIdx; b++ {
				if len(getBlock(b).lines) > 0 {
					hasBelow = true
					break
				}
			}
		}
	}
	if !hasBelow {
		tv.vp.atBottom = true
		tv.atBottom = true
		tailRows, hasAbove := collectTail()
		tv.vp.setVisibleRows(tailRows, tv.width, vpH, hasAbove)
		tv.evictOffscreenCache(store.ActiveThreadID, tailRows)
		return
	}

	hasAbove := a.row > 0
	if !hasAbove {
		for b := a.block - 1; b >= 0; b-- {
			if len(getBlock(b).lines) > 0 {
				hasAbove = true
				break
			}
		}
	}
	tv.atBottom = false
	tv.vp.setVisibleRows(rows, tv.width, vpH, hasAbove)
	tv.evictOffscreenCache(store.ActiveThreadID, rows)
}

func (tv *ThreadViewModel) evictOffscreenCache(activeThread sdk.ID, visible []renderedRow) {
	if len(tv.cache) <= maxCachedEntryBlocks {
		return
	}
	const margin = 32
	lo, hi := len(tv.blocks), -1
	for _, r := range visible {
		if r.anchor.block >= 0 && r.anchor.block < len(tv.blocks) {
			lo = min(lo, r.anchor.block)
			hi = max(hi, r.anchor.block)
		}
	}
	keepIDs := make(map[sdk.ID]bool, min(len(tv.blocks), 2*margin+32))
	if hi >= lo {
		for i := max(0, lo-margin); i <= min(len(tv.blocks)-1, hi+margin); i++ {
			keepIDs[tv.blocks[i].entryID] = true
		}
	}
	// First evict offscreen entries of the active thread, then other threads if still over cap.
	for k := range tv.cache {
		if k.threadID == activeThread && !keepIDs[k.entryID] {
			delete(tv.cache, k)
		}
	}
	if len(tv.cache) <= maxCachedEntryBlocks {
		return
	}
	for k := range tv.cache {
		if k.threadID != activeThread {
			delete(tv.cache, k)
			if len(tv.cache) <= maxCachedEntryBlocks*3/4 {
				return
			}
		}
	}
}

func lastEntryAborted(entries []sdk.Entry) bool {
	if len(entries) == 0 {
		return false
	}
	for _, msg := range entries[len(entries)-1].Messages {
		if msg.Role == "assistant" && msg.StopReason == "aborted" {
			return true
		}
	}
	return false
}

func renderStoppedLine(pal *theme.Palette, tsMS uint64, bodyWidth int) string {
	left := pal.Ink(theme.RoleQuiet, "■ stopped")
	stamp := ""
	if tsMS > 0 {
		stamp = pal.Ink(theme.RoleQuiet, time.UnixMilli(int64(tsMS)).Local().Format("15:04"))
	}
	return joinLeftRight(left, stamp, bodyWidth)
}

func renderImageBlock(store *Store, ref sdk.ImageRef, pal *theme.Palette, bodyW int, indent string, hide bool) []string {
	asset := store.Images[ref]
	if asset == nil || asset.Loading {
		return []string{indent + pal.Ink(theme.RoleQuiet, "▣ image (loading…)")}
	}
	if asset.Err != "" || asset.Decoded.Img == nil {
		return []string{indent + pal.Ink(theme.RoleQuiet, "▣ image")}
	}
	meta := fmt.Sprintf("▣ image · %d×%d", asset.Decoded.Width, asset.Decoded.Height)
	if asset.Decoded.Format != "" {
		meta += " " + asset.Decoded.Format
	}
	out := []string{indent + pal.Ink(theme.RoleQuiet, meta)}
	if hide {
		return out
	}
	if asset.KittyUploaded && asset.KittyID > 0 && asset.KittyCols > 0 && asset.KittyRows > 0 {
		for _, row := range imgrender.KittyPlaceholders(asset.KittyID, asset.KittyCols, asset.KittyRows) {
			out = append(out, indent+row)
		}
		return out
	}
	if pal != nil && pal.TrueColor && !pal.NoColor {
		maxCols := max(4, bodyW-text.Width(indent))
		// Fallback on non-Kitty terminals: 2x half-block top+bottom RGB rendering.
		for _, row := range imgrender.HalfBlock(asset.Decoded, maxCols, true) {
			out = append(out, indent+row)
		}
	}
	return out
}

func renderEntry(store *Store, e sdk.Entry, burst *collapsedBurst, md markdown.Renderer, pal *theme.Palette, bodyW, paneW int, showReasoning bool, hideImages bool) cachedEntry {
	var out []string
	var toggles []int
	var codeCopies map[int]CopyCodeBlockMsg
	if burst != nil {
		toggles = append(toggles, len(out))
		for _, line := range burst.renderLines(pal, bodyW, showReasoning) {
			out = append(out, "  "+line)
		}
	}
	for mi, msg := range e.Messages {
		switch msg.Role {
		case "user":
			var parts []string
			var imgBlocks []int
			for bi, blk := range msg.Blocks {
				switch {
				case blk.Type == "text" && strings.TrimSpace(blk.Text) != "":
					parts = append(parts, blk.Text)
				case blk.Type == "omitted" && blk.Kind == "image":
					imgBlocks = append(imgBlocks, bi)
				}
			}
			body := strings.TrimSpace(strings.Join(parts, "\n"))
			if body != "" {
				wrapped := text.Wrap(pal.Ink(theme.RoleStrong, text.SafeText(body)), max(4, bodyW-2))
				for _, line := range wrapped {
					out = append(out, "  "+pal.Ink(theme.RoleAccent, "│ ")+line)
				}
			}
			for _, bi := range imgBlocks {
				ref := sdk.ImageRef{ThreadID: store.ActiveThreadID, EntryID: e.ID, MessageIndex: mi, BlockIndex: bi}
				out = append(out, renderImageBlock(store, ref, pal, bodyW, "  "+pal.Ink(theme.RoleAccent, "│ "), hideImages)...)
			}

		case "assistant":
			var thoughtParts []string
			var redactedThoughts int
			var textParts []string
			var imgBlocks []int
			for bi, blk := range msg.Blocks {
				switch blk.Type {
				case "thinking":
					if strings.TrimSpace(blk.Text) != "" {
						thoughtParts = append(thoughtParts, blk.Text)
					}
				case "omitted":
					if blk.Kind == "image" {
						imgBlocks = append(imgBlocks, bi)
					} else if strings.Contains(strings.ToLower(blk.Kind), "think") {
						redactedThoughts++
					}
				case "text":
					if strings.TrimSpace(blk.Text) != "" {
						textParts = append(textParts, blk.Text)
					}
				}
			}
			if len(thoughtParts) > 0 {
				if showReasoning {
					toggles = append(toggles, len(out))
					out = append(out, "  "+pal.Ink(theme.RoleQuiet, "▾ Thought"))
					thoughtW := max(6, bodyW-4) // account for 4-space indent so lines never overflow horizontally
					rendered := md.Render(strings.Join(thoughtParts, "\n\n"), thoughtW, true)
					for _, line := range rendered {
						out = append(out, "    "+pal.Ink(theme.RoleQuiet, text.Cut(line, thoughtW)))
					}
				} else if len(textParts) == 0 {
					toggles = append(toggles, len(out))
					out = append(out, "  "+pal.Ink(theme.RoleQuiet, "▸ Thought"))
				}
			} else if redactedThoughts > 0 && showReasoning {
				toggles = append(toggles, len(out))
				out = append(out, "  "+pal.Ink(theme.RoleQuiet, "▸ Thought (redacted)"))
			}
			if len(textParts) > 0 {
				base := len(out)
				rendered, codeRows := md.RenderAnnotated(strings.Join(textParts, "\n\n"), bodyW, false)
				for relY, blkIdx := range codeRows {
					if codeCopies == nil {
						codeCopies = make(map[int]CopyCodeBlockMsg)
					}
					codeCopies[base+relY] = CopyCodeBlockMsg{EntryID: e.ID, MsgIdx: mi, Index: blkIdx}
				}
				for _, line := range rendered {
					out = append(out, "  "+line)
				}
			}
			for _, bi := range imgBlocks {
				ref := sdk.ImageRef{ThreadID: store.ActiveThreadID, EntryID: e.ID, MessageIndex: mi, BlockIndex: bi}
				out = append(out, renderImageBlock(store, ref, pal, bodyW, "  ", hideImages)...)
			}
			if msg.StopReason == "aborted" {
				out = append(out, "  "+renderStoppedLine(pal, msg.TimestampMS, bodyW))
			} else if msg.Error != "" {
				for _, line := range text.Wrap(pal.Ink(theme.RoleError, text.SafeText(msg.Error)), bodyW) {
					out = append(out, "  "+line)
				}
			}
		}
	}
	for i, line := range out {
		out[i] = text.Fit(line, paneW)
	}
	return cachedEntry{lines: out, toggleRelYs: toggles, codeCopyYs: codeCopies}
}

// LastAnswer returns the text of the most recent assistant response in the active thread.
func LastAnswer(store *Store) string {
	entries := store.Entries()
	for i := len(entries) - 1; i >= 0; i-- {
		for j := len(entries[i].Messages) - 1; j >= 0; j-- {
			msg := entries[i].Messages[j]
			if msg.Role != "assistant" {
				continue
			}
			var parts []string
			for _, blk := range msg.Blocks {
				if blk.Type == "text" && strings.TrimSpace(blk.Text) != "" {
					parts = append(parts, blk.Text)
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, "\n\n")
			}
		}
	}
	return ""
}

// LastCodeBlock extracts the last fenced code block from the most recent assistant answer.
func LastCodeBlock(store *Store) string {
	ans := LastAnswer(store)
	if ans == "" {
		return ""
	}
	var last string
	inFence := false
	var buf strings.Builder
	for line := range strings.SplitSeq(ans, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			if !inFence {
				inFence = true
				buf.Reset()
			} else {
				inFence = false
				last = strings.TrimSuffix(buf.String(), "\n")
			}
			continue
		}
		if inFence {
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
	}
	return last
}

func (tv *ThreadViewModel) renderLiveTail(st *sdk.State, alreadyAborted bool, stoppedAtMS uint64, md markdown.Renderer, pal *theme.Palette, bodyW int) []string {
	var out []string
	if st.Streaming != nil {
		var thinking, prose []string
		for _, blk := range st.Streaming.Blocks {
			switch blk.Type {
			case "thinking":
				if strings.TrimSpace(blk.Text) != "" {
					thinking = append(thinking, blk.Text)
				}
			case "text":
				if strings.TrimSpace(blk.Text) != "" {
					prose = append(prose, blk.Text)
				}
			}
		}
		if len(thinking) > 0 {
			if tv.showReasoning {
				out = append(out, "  "+pal.Ink(theme.RoleQuiet, "▾ Thinking"))
				thoughtW := max(6, bodyW-4)
				for _, line := range tv.liveThinkStream.Render(md, strings.Join(thinking, "\n\n"), thoughtW, true) {
					out = append(out, "    "+pal.Ink(theme.RoleQuiet, text.Cut(line, thoughtW)))
				}
			} else if len(prose) == 0 {
				preview := text.Truncate(text.OneLine(thinking[len(thinking)-1]), max(4, bodyW-12))
				out = append(out, "  "+pal.Ink(theme.RoleQuiet, "▸ Thinking: "+preview))
			}
		} else {
			tv.liveThinkStream = markdown.Stream{}
		}
		if len(prose) > 0 {
			rendered := tv.liveProseStream.Render(md, strings.Join(prose, "\n\n"), bodyW, false)
			for _, line := range rendered {
				out = append(out, "  "+line)
			}
		} else {
			tv.liveProseStream = markdown.Stream{}
		}
	} else {
		tv.liveProseStream = markdown.Stream{}
		tv.liveThinkStream = markdown.Stream{}
	}
	for _, tl := range st.Tools {
		if tl.Status == "running" || tl.Status == "pending" {
			out = append(out, "  "+pal.Ink(theme.RoleLive, "▸ "+text.OneLine(tl.Name)+" · "+tl.Status))
		}
	}
	if st.Failure != nil && st.Run == nil {
		switch st.Failure.Reason {
		case "aborted":
			if !alreadyAborted {
				out = append(out, "  "+renderStoppedLine(pal, stoppedAtMS, bodyW))
			}
		case "reset", "nothing_to_answer":
			// Non-error settlements; omit red error banner.
		default:
			msg := st.Failure.Reason
			if st.Failure.Detail != "" {
				msg += ": " + st.Failure.Detail
			}
			for _, line := range text.Wrap(pal.Ink(theme.RoleError, "✗ "+text.OneLine(msg)), bodyW) {
				out = append(out, "  "+line)
			}
		}
	}
	return out
}

func fnvMix(h uint64, s string) uint64 {
	const prime = 1099511628211
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= prime
	}
	h ^= 0xff
	h *= prime
	return h
}

func (tv *ThreadViewModel) buildMainCacheKey(store *Store, pal *theme.Palette, focus FocusZone, now time.Time, layout LayoutMode) mainPaneCacheKey {
	entries := store.Entries()
	var firstID, lastID sdk.ID
	if len(entries) > 0 {
		firstID = entries[0].ID
		lastID = entries[len(entries)-1].ID
	}
	isRunning := store.IsRunning()
	elapsedSec := 0
	if isRunning && !store.RunStartedAt.IsZero() {
		elapsedSec = int(now.Sub(store.RunStartedAt).Seconds())
	}
	stopArmed := !tv.stopArmedAt.IsZero() && now.Sub(tv.stopArmedAt) <= stopConfirmSpan
	ctx := store.ContextUsage()
	usage := store.SpendUsage()
	files, added, removed := store.DiffLineTotals()

	var attIn, attRun, attUnread int
	if !isRunning || layout != LayoutWide {
		attIn, attRun, attUnread = store.AttentionCounts()
	}

	var spID string
	var spDone, spTotal int
	var spRun bool
	if layout == LayoutNarrow {
		if p, run := store.StripPlan(); p != nil {
			spID, spDone, spTotal, spRun = p.ID, p.Done, p.Total, run
		}
	}

	var streamAttempt, streamSig, toolsSig uint64
	var streamBlocks, compactions int
	var failTask sdk.ID
	var failReason, failDetail string
	if st := store.ActiveState; st != nil {
		compactions = len(st.Compactions)
		if st.Streaming != nil {
			streamAttempt = st.Streaming.Attempt
			streamBlocks = len(st.Streaming.Blocks)
			h := uint64(14695981039346656037)
			for _, blk := range st.Streaming.Blocks {
				h = fnvMix(h, blk.Type)
				h = fnvMix(h, blk.Name)
				h ^= uint64(len(blk.Text))
				h *= 1099511628211
				if n := len(blk.Text); n > 0 {
					tail := blk.Text[max(0, n-16):]
					h = fnvMix(h, tail)
				}
			}
			streamSig = h
		}
		if len(st.Tools) > 0 {
			h := uint64(14695981039346656037)
			for _, tl := range st.Tools {
				h = fnvMix(h, tl.CallID)
				h = fnvMix(h, tl.Name)
				h = fnvMix(h, tl.Status)
			}
			toolsSig = h
		}
		if st.Failure != nil {
			failTask = st.Failure.TaskID
			failReason = st.Failure.Reason
			failDetail = st.Failure.Detail
		}
	}

	return mainPaneCacheKey{
		width:           tv.width,
		height:          tv.height,
		layout:          layout,
		focus:           focus,
		themeRev:        pal.Revision,
		threadID:        store.ActiveThreadID,
		entryCount:      len(entries),
		firstEntryID:    firstID,
		lastEntryID:     lastID,
		imagesRev:       store.ImagesRev,
		cwd:             store.ActiveThreadCWD(),
		showReasoning:   tv.showReasoning,
		hideImages:      tv.hideImages,
		composerRev:     tv.composer.rev,
		slashCursor:     tv.slashCursor,
		slashDismissed:  tv.slashDismissed,
		archiveDock:     tv.archiveDock,
		stagedImgCount:  len(tv.stagedImages),
		notice:          store.Notice,
		noticeRole:      store.NoticeRole,
		connectErr:      store.ConnectErr,
		isRunning:       isRunning,
		archived:        store.ActiveThreadArchived(),
		stopArmed:       stopArmed,
		elapsedSec:      elapsedSec,
		liveSubagents:   store.LiveSubagentCount(),
		diffFiles:       files,
		diffAdded:       added,
		diffRemoved:     removed,
		diffNeedsTrust:  sdk.GitDiffNeedsTrust(store.GitDiffErr),
		branch:          store.ActiveBranchName(),
		ctxKnown:        ctx.Known,
		ctxEst:          ctx.Estimated,
		ctxPct:          ctx.Percent,
		spendTokens:     usage.TotalTokens,
		spendCost:       usage.CostUSD,
		modelLabel:      store.ActiveModelLabel(),
		wsName:          store.ActiveWorkspaceName(),
		threadTitle:     store.ActiveThreadTitle(),
		attInput:        attIn,
		attRunning:      attRun,
		attUnread:       attUnread,
		stripPlanID:     spID,
		stripPlanDone:   spDone,
		stripPlanTotal:  spTotal,
		stripPlanRun:    spRun,
		vpAtBottom:      tv.vp.atBottom,
		vpAnchor:        tv.vp.anchor,
		vpPendingScroll: tv.vp.pendingScroll,
		streamAttempt:   streamAttempt,
		streamBlocks:    streamBlocks,
		streamSig:       streamSig,
		toolsSig:        toolsSig,
		compactions:     compactions,
		failureTask:     failTask,
		failureReason:   failReason,
		failureDetail:   failDetail,
		stoppedAtUnix:   store.StoppedAt.UnixMilli(),
		cacheSize:       len(tv.cache),
	}
}

// FrameRev returns a monotonic counter bumped whenever renderedLines actually changed.
func (tv *ThreadViewModel) FrameRev() uint64 { return tv.mainFrameRev }

func (tv *ThreadViewModel) joinedRenderedLines() string {
	if tv.joinedRev == tv.mainFrameRev && tv.mainFrameRev != 0 {
		return tv.joinedVal
	}
	tv.joinedVal = strings.Join(tv.renderedLines, "\n")
	tv.joinedRev = tv.mainFrameRev
	return tv.joinedVal
}

// ViewLines renders the main pane as exactly height lines of exact width cells.
func (tv *ThreadViewModel) ViewLines(store *Store, pal *theme.Palette, focus FocusZone, now time.Time, layout LayoutMode) []string {
	tv.composerFocused = focus == FocusComposer
	if tv.lastRenderedSig != "" {
		key := tv.buildMainCacheKey(store, pal, focus, now, layout)
		if tv.mainCacheValid && tv.mainCacheKey == key && len(tv.renderedLines) == tv.height {
			return tv.renderedLines
		}
	}

	tv.hitRegions = tv.hitRegions[:0]
	tv.slashPopupY = -1
	tv.slashPopupEndY = -1
	tv.slashPopupIDs = nil

	headerLines := tv.renderHeaderLines(store, pal, layout)
	tv.headerRows = len(headerLines)
	tv.resizeInternal()
	tv.SyncTranscript(store, pal)

	lines := make([]string, 0, tv.height)

	// 1. Top header (wide: 1 row, narrow: 1 or 2-line strip, tiny: 1-line breadcrumb) + rule.
	lines = append(lines, headerLines...)
	lines = append(lines, pal.Ink(theme.RoleQuiet, strings.Repeat("─", tv.width)))

	// 2. Transcript viewport (with optional docked "/" slash completion popup at bottom).
	tv.vpStartY = len(lines)
	tv.selectableRects = tv.selectableRects[:0]
	if tv.vpHeight > 0 {
		tv.selectableRects = append(tv.selectableRects, selRect{
			minX: 0, maxX: tv.width - 1,
			minY: tv.vpStartY, maxY: tv.vpStartY + tv.vpHeight - 1,
		})
		popup := tv.renderSlashPopup(pal, tv.vpHeight)
		if len(popup) > 0 {
			renderedVP := make([]string, tv.vpHeight)
			copy(renderedVP, tv.vp.visibleLines)
			renderedVP = overlayBottom(renderedVP, popup)
			start := len(renderedVP) - len(popup)
			tv.slashPopupY = tv.vpStartY + start + 1 // skip top divider row of popup
			tv.slashPopupEndY = tv.vpStartY + len(renderedVP)
			lines = append(lines, renderedVP...)
		} else {
			lines = append(lines, tv.vp.visibleLines[:min(tv.vpHeight, len(tv.vp.visibleLines))]...)
			blank := text.Spaces(tv.width)
			for len(lines) < tv.vpStartY+tv.vpHeight {
				lines = append(lines, blank)
			}
		}
	}

	// 3. Live status rule above composer.
	statusY := len(lines)
	lines = append(lines, tv.renderStatusRule(store, pal, now, layout, statusY))

	// 4. Composer rows.
	lines = append(lines, tv.renderComposer(store, pal)...)

	// 5. Bottom footer bar with matching horizontal rule above it (rail focus only).
	if tv.footerRows() > 0 {
		lines = append(lines, tv.RenderFooterRule(pal, tv.width))
		lines = append(lines, tv.RenderFooter(pal, focus, tv.width))
	}

	blank := text.Spaces(tv.width)
	for len(lines) < tv.height {
		lines = append(lines, blank)
	}
	tv.renderedLines = lines[:tv.height]
	tv.mainFrameRev++
	tv.mainCacheKey = tv.buildMainCacheKey(store, pal, focus, now, layout)
	tv.mainCacheValid = true
	return tv.renderedLines
}

// HandleClick hit-tests rendered interactive elements in the thread pane:
// slash popup items, status/strip badges, OSC 8 URL/file/code-copy links, and
// collapsible tool bursts & thought disclosures.
func (tv *ThreadViewModel) HandleClick(localX, y int, store *Store) tea.Cmd {
	if localX < 0 || y < 0 || y >= len(tv.renderedLines) {
		return nil
	}
	// 1. Live "/" slash completion popup rows.
	if tv.slashPopupY >= 0 && y >= tv.slashPopupY && y < tv.slashPopupEndY {
		idx := y - tv.slashPopupY
		if idx >= 0 && idx < len(tv.slashPopupIDs) {
			id := tv.slashPopupIDs[idx]
			tv.ClearComposer()
			return func() tea.Msg { return RunPaletteActionMsg{ActionID: id} }
		}
		return nil
	}
	// 2. Registered badge & strip hit-regions.
	for _, hr := range tv.hitRegions {
		if y == hr.y && localX >= hr.startX && localX < hr.endX {
			switch hr.action {
			case "focus-rail":
				return func() tea.Msg { return FocusRailMsg{} }
			case "open-plan":
				pid := hr.arg
				return func() tea.Msg { return OpenPlanMsg{PlanID: pid} }
			case "next-input":
				return func() tea.Msg { return RunPaletteActionMsg{ActionID: "next-input"} }
			default:
				act := hr.action
				return func() tea.Msg { return RunPaletteActionMsg{ActionID: act} }
			}
		}
	}
	// 3. OSC 8 links (URLs and workspace files) on the exact rendered row.
	if rawLink := linkAt(tv.renderedLines[y], localX); rawLink != "" {
		target := decodeLink(rawLink)
		switch {
		case target.path != "":
			return func() tea.Msg { return OpenFileLinkMsg{Path: target.path, Line: target.line} }
		case target.url != "":
			return func() tea.Msg { return OpenURLLinkMsg{URL: target.url} }
		}
	}
	// 4. Transcript-internal interactive rows: code-block copy rules & burst/thought toggles.
	if y >= tv.vpStartY && y < tv.vpStartY+tv.vpHeight {
		row := y - tv.vpStartY
		if row >= 0 && row < len(tv.vp.visibleHasCodeCopy) && tv.vp.visibleHasCodeCopy[row] {
			ref := tv.vp.visibleCodeCopy[row]
			return func() tea.Msg { return ref }
		}
		if row >= 0 && row < len(tv.vp.visibleToggles) && tv.vp.visibleToggles[row] {
			return func() tea.Msg { return RunPaletteActionMsg{ActionID: "details"} }
		}
	}
	return nil
}

func (tv *ThreadViewModel) renderHeaderLines(store *Store, pal *theme.Palette, layout LayoutMode) []string {
	var themeRev uint64
	if pal != nil {
		themeRev = pal.Revision
	}
	ctx := store.ContextUsage()
	usage := store.SpendUsage()
	attIn, attRun, attUnread := store.AttentionCounts()
	plan, planRun := store.StripPlan()
	var planID, planTitle string
	var planDone, planTotal int
	if plan != nil {
		planID, planTitle, planDone, planTotal = plan.ID, plan.Title, plan.Done, plan.Total
	}
	railKey := tv.composerKeys.FocusRail.Help().Key
	if railKey == "" {
		railKey = "tab"
	}
	hk := headerCacheKey{
		width:          tv.width,
		layout:         layout,
		themeRev:       themeRev,
		ws:             store.ActiveWorkspaceName(),
		title:          store.ActiveThreadTitle(),
		branch:         store.ActiveBranchName(),
		ctxKnown:       ctx.Known,
		ctxEst:         ctx.Estimated,
		ctxPct:         ctx.Percent,
		spendTokens:    usage.TotalTokens,
		spendCost:      usage.CostUSD,
		attInput:       attIn,
		attRunning:     attRun,
		attUnread:      attUnread,
		stripPlanID:    planID,
		stripPlanTitle: planTitle,
		stripPlanDone:  planDone,
		stripPlanTotal: planTotal,
		stripPlanRun:   planRun,
		liveAgents:     store.LiveSubagentCount(),
		railKey:        railKey,
	}
	if tv.headerCacheOK && tv.headerCacheKey == hk {
		tv.hitRegions = append(tv.hitRegions, tv.headerCacheHits...)
		return tv.headerCacheLines
	}

	hitsBefore := len(tv.hitRegions)
	var lines []string
	switch layout {
	case LayoutNarrow:
		lines = tv.renderNarrowStrip(store, pal)
	case LayoutTiny:
		lines = []string{tv.renderTinyHeader(store, pal)}
	default:
		lines = []string{tv.renderWideHeader(store, pal)}
	}
	tv.headerCacheKey = hk
	tv.headerCacheLines = lines
	tv.headerCacheHits = append(tv.headerCacheHits[:0], tv.hitRegions[hitsBefore:]...)
	tv.headerCacheOK = true
	return lines
}

func renderAttentionCountsInline(store *Store, pal *theme.Palette) string {
	input, running, unread := store.AttentionCounts()
	var parts []string
	if input > 0 {
		parts = append(parts, pal.Ink(theme.RoleWarning, fmt.Sprintf("⏎%d", input)))
	}
	if running > 0 {
		parts = append(parts, pal.Ink(theme.RoleWarning, fmt.Sprintf("◐%d", running)))
	}
	if unread > 0 {
		parts = append(parts, pal.Ink(theme.RoleSuccess, fmt.Sprintf("✓%d", unread)))
	}
	return strings.Join(parts, " ")
}

func (tv *ThreadViewModel) renderNarrowStrip(store *Store, pal *theme.Palette) []string {
	st := pal.V2()
	ws := store.ActiveWorkspaceName()
	title := store.ActiveThreadTitle()

	// Line 1: "workspace › thread", attention counts ("⏎1 ◐3 ✓1"), hint "tab ▸ rail".
	railKey := tv.composerKeys.FocusRail.Help().Key
	if railKey == "" {
		railKey = "tab"
	}
	railHint := pal.Ink(theme.RoleQuiet, railKey+" ▸ rail")
	var rightParts []string
	if counts := renderAttentionCountsInline(store, pal); counts != "" {
		rightParts = append(rightParts, counts)
	}
	rightParts = append(rightParts, railHint)
	right := strings.Join(rightParts, "   ") + " "
	hintW := text.Width(railHint)
	tv.hitRegions = append(tv.hitRegions, hitRegion{
		y:      0,
		startX: max(0, tv.width-1-hintW),
		endX:   tv.width - 1,
		action: "focus-rail",
	})

	crumb := title
	if ws != "" {
		crumb = ws + " › " + title
	}
	leftRoom := max(8, tv.width-text.Width(right)-2)
	line1 := joinLeftRight(" "+st.HeaderTitle.Render(text.Truncate(crumb, leftRoom)), right, tv.width)
	if st.HeaderBarInk != "" {
		line1 = theme.Surface(line1, st.HeaderBarInk)
	}

	// Line 2 (only when a live plan / always-plan or live subagents exist):
	// truncated plan name + "7/8" on left, "↳ N agents" on right.
	plan, running := store.StripPlan()
	liveAgents := store.LiveSubagentCount()
	if plan == nil && liveAgents == 0 {
		return []string{line1}
	}

	var agentRight string
	if liveAgents == 1 {
		agentRight = pal.Ink(theme.RoleQuiet, "↳ 1 agent") + " "
	} else if liveAgents > 1 {
		agentRight = pal.Ink(theme.RoleQuiet, fmt.Sprintf("↳ %d agents", liveAgents)) + " "
	}
	if agentRight != "" {
		aw := text.Width(agentRight) - 1
		tv.hitRegions = append(tv.hitRegions, hitRegion{
			y:      1,
			startX: max(0, tv.width-1-aw),
			endX:   tv.width - 1,
			action: "agents",
		})
	}

	var planLeft string
	if plan != nil {
		glyph := pal.Ink(theme.RoleQuiet, "○")
		fracRole := theme.RoleQuiet
		if running {
			glyph = pal.Ink(theme.RoleWarning, "◐")
			fracRole = theme.RoleWarning
		}
		frac := fmt.Sprintf(" %d/%d", plan.Done, plan.Total)
		nameRoom := max(8, tv.width-text.Width(agentRight)-text.Width(frac)-5)
		planLeft = " " + glyph + " " + pal.Ink(theme.RoleNormal, text.Truncate(text.OneLine(plan.Title), nameRoom)) + pal.Ink(fracRole, frac)
		tv.hitRegions = append(tv.hitRegions, hitRegion{
			y:      1,
			startX: 1,
			endX:   min(tv.width, text.Width(planLeft)),
			action: "open-plan",
			arg:    plan.ID,
		})
	}
	line2 := joinLeftRight(planLeft, agentRight, tv.width)
	return []string{line1, line2}
}

func (tv *ThreadViewModel) renderTinyHeader(store *Store, pal *theme.Palette) string {
	st := pal.V2()
	ws := store.ActiveWorkspaceName()
	title := store.ActiveThreadTitle()
	crumb := title
	if ws != "" {
		crumb = ws + " › " + title
	}
	right := ""
	if counts := renderAttentionCountsInline(store, pal); counts != "" {
		right = counts + " "
	}
	leftRoom := max(4, tv.width-text.Width(right)-2)
	line := joinLeftRight(" "+st.HeaderTitle.Render(text.Truncate(crumb, leftRoom)), right, tv.width)
	if st.HeaderBarInk != "" {
		line = theme.Surface(line, st.HeaderBarInk)
	}
	return line
}

func (tv *ThreadViewModel) renderWideHeader(store *Store, pal *theme.Palette) string {
	st := pal.V2()
	ws := store.ActiveWorkspaceName()
	title := store.ActiveThreadTitle()
	branch := store.ActiveBranchName()

	// Right side: ctx meter + tokens/spend directly on the uniform header bar.
	var rightParts []string
	ctx := store.ContextUsage()
	if ctx.Known {
		prefix := ""
		if ctx.Estimated {
			prefix = "~"
		}
		if tv.width >= 72 {
			rightParts = append(rightParts,
				pal.Ink(theme.RoleQuiet, "ctx ")+ctxBar(ctx.Percent, pal)+" "+pal.Ink(theme.RoleQuiet, fmt.Sprintf("%s%d%%", prefix, ctx.Percent)))
		} else {
			rightParts = append(rightParts, pal.Ink(theme.RoleQuiet, fmt.Sprintf("ctx %s%d%%", prefix, ctx.Percent)))
		}
	}
	usage := store.SpendUsage()
	if usage.TotalTokens > 0 || usage.CostUSD > 0 {
		if tv.width >= 88 && usage.TotalTokens > 0 {
			rightParts = append(rightParts, pal.Ink(theme.RoleQuiet, FormatTokens(usage.TotalTokens)+" / "+FormatCost(usage.CostUSD)))
		} else if usage.CostUSD > 0 {
			rightParts = append(rightParts, pal.Ink(theme.RoleQuiet, FormatCost(usage.CostUSD)))
		}
	}
	right := ""
	if len(rightParts) > 0 {
		right = strings.Join(rightParts, pal.Ink(theme.RoleQuiet, " · ")) + " "
	}

	leftRoom := max(8, tv.width-text.Width(right)-2)
	wsMeta := ""
	if ws != "" {
		wsMeta = " · " + text.Truncate(ws, min(20, max(6, leftRoom/3)))
	}
	branchMeta := ""
	if branch != "" && tv.width >= 80 {
		maxBranch := min(26, max(10, leftRoom/3))
		branchMeta = " · ⌥ " + text.Truncate(branch, maxBranch)
	}
	minTitle := min(leftRoom, max(16, leftRoom/2))
	meta := ""
	if wsMeta != "" && text.Width(wsMeta) <= leftRoom-minTitle {
		meta = wsMeta
	}
	if branchMeta != "" && text.Width(meta+branchMeta) <= leftRoom-minTitle {
		meta += branchMeta
	}
	titleRoom := max(8, leftRoom-text.Width(meta))
	left := " " + st.HeaderTitle.Render(text.Truncate(title, titleRoom))
	if meta != "" {
		left += pal.Ink(theme.RoleQuiet, meta)
	}
	line := joinLeftRight(left, right, tv.width)
	if st.HeaderBarInk != "" {
		line = theme.Surface(line, st.HeaderBarInk)
	}
	return line
}

func ctxBar(pct int, pal *theme.Palette) string {
	const cells = 5
	filled := (pct*cells + 50) / 100
	filled = max(0, min(cells, filled))
	role := theme.RoleAccent
	if pct >= 85 {
		role = theme.RoleWarning
	}
	return pal.Ink(role, strings.Repeat("▰", filled)) + pal.Ink(theme.RoleQuiet, strings.Repeat("▱", cells-filled))
}

func (tv *ThreadViewModel) renderStatusRule(store *Store, pal *theme.Palette, now time.Time, layout LayoutMode, rowY int) string {
	tv.diffBadgeY = -1
	tv.diffBadgeStartX = 0
	tv.diffBadgeEndX = 0

	var themeRev uint64
	if pal != nil {
		themeRev = pal.Revision
	}
	stopArmed := !tv.stopArmedAt.IsZero() && now.Sub(tv.stopArmedAt) <= stopConfirmSpan
	isRunning := store.IsRunning()
	phase := ""
	elapsedLabel := ""
	if isRunning {
		phase = "Thinking"
		if store.ActiveState != nil {
			for _, tl := range store.ActiveState.Tools {
				if tl.Status == "running" {
					phase = "Running " + text.OneLine(tl.Name)
					break
				}
			}
			if len(store.ActiveState.Compactions) > 0 {
				phase = "Compacting"
			}
		}
		if !store.RunStartedAt.IsZero() {
			elapsedLabel = FormatElapsed(now.Sub(store.RunStartedAt))
		}
	}
	attIn, _, _ := store.AttentionCounts()
	stagedSig := ""
	if len(tv.stagedImages) > 0 {
		labels := make([]string, len(tv.stagedImages))
		for i, s := range tv.stagedImages {
			labels[i] = s.label
		}
		stagedSig = strings.Join(labels, "\x00")
	}
	ctx := store.ContextUsage()
	diffFiles, diffAdded, diffRemoved := store.DiffLineTotals()
	sk := statusCacheKey{
		width:          tv.width,
		layout:         layout,
		themeRev:       themeRev,
		stopArmed:      stopArmed,
		isRunning:      isRunning,
		phase:          phase,
		elapsedLabel:   elapsedLabel,
		notice:         store.Notice,
		noticeRole:     store.NoticeRole,
		connectErr:     store.ConnectErr,
		attInput:       attIn,
		archived:       store.ActiveThreadArchived(),
		stagedSig:      stagedSig,
		showReasoning:  tv.showReasoning,
		model:          store.ActiveModelLabel(),
		ctxKnown:       ctx.Known,
		ctxEst:         ctx.Estimated,
		ctxPct:         ctx.Percent,
		liveSubagents:  store.LiveSubagentCount(),
		diffFiles:      diffFiles,
		diffAdded:      diffAdded,
		diffRemoved:    diffRemoved,
		diffNeedsTrust: sdk.GitDiffNeedsTrust(store.GitDiffErr),
	}
	if tv.statusCacheOK && tv.statusCacheKey == sk {
		for _, hr := range tv.statusCacheHits {
			hr.y = rowY
			tv.hitRegions = append(tv.hitRegions, hr)
		}
		if tv.statusCacheDiffEndX > tv.statusCacheDiffStartX {
			tv.diffBadgeY = rowY
			tv.diffBadgeStartX = tv.statusCacheDiffStartX
			tv.diffBadgeEndX = tv.statusCacheDiffEndX
		}
		return tv.statusCacheLine
	}

	st := pal.V2()
	var statePill, midText, leftAction string
	switch {
	case stopArmed:
		statePill = st.PillWarning.Render("STOP")
		midText = " " + pal.Ink(theme.RoleWarning, "Press Esc again to stop")
	case isRunning:
		badge := "THINKING"
		pillStyle := st.PillAccent
		detail := ""
		switch {
		case phase == "Compacting":
			badge = "COMPACTING"
			pillStyle = st.PillWarning
		case strings.HasPrefix(phase, "Running "):
			badge = "RUNNING"
			detail = strings.TrimPrefix(phase, "Running ")
		}
		statePill = pillStyle.Render(badge)
		if elapsedLabel != "" {
			if detail != "" {
				detail += " · " + elapsedLabel
			} else {
				detail = elapsedLabel
			}
		}
		if detail != "" {
			midText = " " + pal.Ink(theme.RoleLive, detail)
		}
	case store.Notice != "":
		pillStyle := st.PillMuted
		switch store.NoticeRole {
		case theme.RoleSuccess:
			pillStyle = st.PillSuccess
		case theme.RoleWarning:
			pillStyle = st.PillWarning
		case theme.RoleError:
			pillStyle = st.PillError
		case theme.RoleAccent:
			pillStyle = st.PillAccent
		}
		statePill = pillStyle.Render("NOTICE")
		midText = " " + pal.Ink(store.NoticeRole, text.OneLine(store.Notice))
	case store.ConnectErr != "":
		statePill = st.PillError.Render("OFFLINE")
		midText = " " + pal.Ink(theme.RoleError, "Disconnected: "+store.ConnectErr)
	case attIn > 0:
		statePill = st.PillWarning.Render("WAITING")
		midText = " " + pal.Ink(theme.RoleWarning, fmt.Sprintf("⏎ %d waiting", attIn)) + " " + pal.Ink(theme.RoleQuiet, "· ctrl+j next")
		leftAction = "next-input"
	default:
		statePill = st.PillIdle.Render("IDLE")
	}

	type barSegment struct {
		text   string
		action string
	}
	// Inline metadata rendered directly on the uniform status bar surface
	// (no nested gray-on-gray boxes or white gaps).
	var inlineSegs []barSegment
	if sk.archived {
		inlineSegs = append(inlineSegs, barSegment{text: pal.Ink(theme.RoleQuiet, "archived"), action: "archive"})
	}
	if len(tv.stagedImages) > 0 {
		labels := make([]string, len(tv.stagedImages))
		for i, s := range tv.stagedImages {
			labels[i] = "▣ " + s.label
		}
		inlineSegs = append(inlineSegs, barSegment{text: pal.Ink(theme.RoleAccent, strings.Join(labels, " "))})
	}
	if sk.showReasoning {
		inlineSegs = append(inlineSegs, barSegment{text: pal.Ink(theme.RoleAccent, "details"), action: "details"})
	}
	if layout == LayoutWide && sk.liveSubagents > 0 {
		inlineSegs = append(inlineSegs, barSegment{text: pal.Ink(theme.RoleQuiet, fmt.Sprintf("Subagents %d", sk.liveSubagents)), action: "agents"})
	}
	if diffFiles > 0 {
		diff := pal.Ink(theme.RoleQuiet, fmt.Sprintf("± %d files", diffFiles))
		if layout != LayoutWide {
			diff = pal.Ink(theme.RoleQuiet, fmt.Sprintf("±%d", diffFiles))
		} else if diffFiles == 1 {
			diff = pal.Ink(theme.RoleQuiet, "± 1 file")
		}
		if diffAdded > 0 || diffRemoved > 0 {
			diff += " " + pal.Ink(theme.RoleSuccess, fmt.Sprintf("+%d", diffAdded)) + " " + pal.Ink(theme.RoleError, fmt.Sprintf("-%d", diffRemoved))
		}
		inlineSegs = append(inlineSegs, barSegment{text: diff, action: "diff"})
	} else if sk.diffNeedsTrust {
		inlineSegs = append(inlineSegs, barSegment{text: pal.Ink(theme.RoleWarning, "± needs trust"), action: "trust"})
	}

	// Flush right-edge anchor pills (ctx on compact + model), zero unpainted gaps.
	var anchorSegs []barSegment
	if layout != LayoutWide && sk.ctxKnown {
		prefix := ""
		if sk.ctxEst {
			prefix = "~"
		}
		anchorSegs = append(anchorSegs, barSegment{text: st.PillIdle.Render(fmt.Sprintf("ctx %s%d%%", prefix, sk.ctxPct)), action: "usage"})
	}
	if sk.model != "" {
		anchorSegs = append(anchorSegs, barSegment{text: st.PillMeta.Render(sk.model), action: "model"})
	}

	leftW := text.Width(statePill)
	right := ""
	var keptAnchors []barSegment
	if len(anchorSegs) > 0 {
		// Always preserve the left live state pill first; keep right anchors
		// only while they fit without starving or clipping statePill.
		budget := max(0, tv.width-leftW)
		used := 0
		for i := len(anchorSegs) - 1; i >= 0; i-- {
			sw := text.Width(anchorSegs[i].text)
			if used+sw > budget {
				continue
			}
			keptAnchors = append([]barSegment{anchorSegs[i]}, keptAnchors...)
			used += sw
		}
		var rb strings.Builder
		for _, s := range keptAnchors {
			rb.WriteString(s.text)
		}
		right = rb.String()
	}
	rw := text.Width(right)

	// Fit inline metadata on the middle bar surface right before the right anchor pills.
	midRight := ""
	var keptInline []barSegment
	if len(inlineSegs) > 0 {
		remBudget := max(0, tv.width-leftW-rw-2) // keep 1 leading + 1 trailing space on strip
		used := 0
		for i := len(inlineSegs) - 1; i >= 0; i-- {
			sw := text.Width(inlineSegs[i].text)
			extra := sw
			if len(keptInline) > 0 {
				extra += 2 // "  " separator on the uniform strip
			}
			if used+extra > remBudget {
				continue
			}
			keptInline = append([]barSegment{inlineSegs[i]}, keptInline...)
			used += extra
		}
		if len(keptInline) > 0 {
			parts := make([]string, len(keptInline))
			for i, s := range keptInline {
				parts[i] = s.text
			}
			midRight = " " + strings.Join(parts, "  ") + " "
		}
	}

	var hits []hitRegion
	diffStartX, diffEndX := 0, 0
	if right != "" && rw <= tv.width {
		cursorX := tv.width
		for i := len(keptAnchors) - 1; i >= 0; i-- {
			sw := text.Width(keptAnchors[i].text)
			startX := max(0, cursorX-sw)
			if keptAnchors[i].action != "" {
				hits = append(hits, hitRegion{
					y:      0,
					startX: startX,
					endX:   cursorX,
					action: keptAnchors[i].action,
				})
			}
			cursorX = startX
		}
	}
	if len(keptInline) > 0 {
		cursorX := tv.width - rw - 1 // skip trailing space before anchor pills
		for i := len(keptInline) - 1; i >= 0; i-- {
			sw := text.Width(keptInline[i].text)
			startX := max(0, cursorX-sw)
			if keptInline[i].action != "" {
				hits = append(hits, hitRegion{
					y:      0,
					startX: startX,
					endX:   cursorX,
					action: keptInline[i].action,
				})
				if keptInline[i].action == "diff" {
					diffStartX = startX
					diffEndX = cursorX
				}
			}
			cursorX = startX - 2
		}
	}
	rightEdgeX := max(0, tv.width-rw-text.Width(midRight))
	if leftAction != "" {
		endX := min(leftW+text.Width(midText), max(0, rightEdgeX-1))
		if endX > 0 {
			hits = append(hits, hitRegion{
				y:      0,
				startX: 0,
				endX:   endX,
				action: leftAction,
			})
		}
	}

	line := renderPillBar(statePill, midText, midRight, right, tv.width, pal)

	tv.statusCacheKey = sk
	tv.statusCacheLine = line
	tv.statusCacheHits = append(tv.statusCacheHits[:0], hits...)
	tv.statusCacheDiffStartX = diffStartX
	tv.statusCacheDiffEndX = diffEndX
	tv.statusCacheOK = true

	for _, hr := range hits {
		hr.y = rowY
		tv.hitRegions = append(tv.hitRegions, hr)
	}
	if diffEndX > diffStartX {
		tv.diffBadgeY = rowY
		tv.diffBadgeStartX = diffStartX
		tv.diffBadgeEndX = diffEndX
	}
	return line
}

func joinLeftRightRule(left, right string, width int, pal *theme.Palette) string {
	if width <= 0 {
		return ""
	}
	rw := text.Width(right)
	if rw >= width {
		return text.Fit(right, width)
	}
	maxLeft := width - rw
	if left != "" && right != "" && maxLeft > 1 {
		maxLeft-- // always preserve at least 1 cell gap between left and right
	}
	lw := text.Width(left)
	if lw > maxLeft {
		left = text.Truncate(left, maxLeft)
		lw = text.Width(left)
	}
	gap := max(0, width-lw-rw)
	if gap >= 3 {
		return left + " " + pal.Ink(theme.RoleQuiet, strings.Repeat("─", gap-2)) + " " + right
	}
	return left + text.Spaces(gap) + right
}

// ComposerCursor returns the terminal hardware cursor aligned with the
// composer textarea (with Blink enabled), accounting for the rounded border frame.
func (tv *ThreadViewModel) ComposerCursor(store *Store, offsetX int) *tea.Cursor {
	if !tv.composerFocused {
		return nil
	}
	c := tv.composer.cachedCursorCopy()
	if c == nil {
		return nil
	}
	leftPad, topPad := 0, 0
	if tv.composerFramed() {
		leftPad = 1
		topPad = 1
	}
	prefixW := leftPad + text.Width(" "+tv.composerPrompt(store.IsRunning()))
	composerTopY := max(0, tv.height-tv.footerRows()-tv.composerOuterHeight()) + topPad
	c.Position.X += offsetX + prefixW
	c.Position.Y += composerTopY
	c.Shape = tea.CursorBlock
	c.Blink = true
	return c
}

func (tv *ThreadViewModel) renderComposer(store *Store, pal *theme.Palette) []string {
	prefix := " " + pal.Ink(theme.RoleAccent, tv.composerPrompt(store.IsRunning()))
	padPrefix := text.Spaces(text.Width(prefix))
	raw := tv.composer.cachedViewLines()
	cRows := tv.composer.Height()

	if !tv.composerFramed() {
		out := make([]string, 0, cRows)
		for i := range cRows {
			line := ""
			if i < len(raw) {
				line = raw[i]
			}
			p := padPrefix
			if i == 0 {
				p = prefix
			}
			out = append(out, text.Fit(p+line, tv.width))
		}
		return out
	}

	var themeRev uint64
	if pal != nil {
		themeRev = pal.Revision
	}
	fk := composerFrameCacheKey{width: tv.width, focused: tv.composerFocused, themeRev: themeRev}
	if !tv.composerFrameOK || tv.composerFrameKey != fk {
		tv.composerFrameTop = renderRoundedTopBorder("", "", tv.width, pal, tv.composerFocused)
		tv.composerFrameBot = renderRoundedBottomBorder("", tv.width, pal, tv.composerFocused)
		tv.composerFrameKey = fk
		tv.composerFrameOK = true
	}

	innerW := max(1, tv.width-2)
	out := make([]string, 0, cRows+2)
	out = append(out, tv.composerFrameTop)
	for i := range cRows {
		line := ""
		if i < len(raw) {
			line = raw[i]
		}
		p := padPrefix
		if i == 0 {
			p = prefix
		}
		out = append(out, renderRoundedFrameRow(p+line, innerW, pal, tv.composerFocused))
	}
	out = append(out, tv.composerFrameBot)
	return out
}

// RenderFooterRule renders the quiet horizontal separator above the footer bar,
// matching the top header bar treatment.
func (tv *ThreadViewModel) RenderFooterRule(pal *theme.Palette, width int) string {
	return pal.Ink(theme.RoleQuiet, strings.Repeat("─", max(0, width)))
}

// RenderFooter renders a single-line contextual hint bar for the active focus
// zone at the given width using bubbles/help (cached per focus/width/theme).
func (tv *ThreadViewModel) RenderFooter(pal *theme.Palette, focus FocusZone, width int) string {
	tv.SyncTheme(pal)
	var themeRev uint64
	if pal != nil {
		themeRev = pal.Revision
	}
	fk := footerCacheKey{focus: focus, width: width, themeRev: themeRev}
	if tv.footerCacheOK && tv.footerCacheKey == fk {
		return tv.footerCacheVal
	}
	var km help.KeyMap = tv.railKeys
	if focus == FocusComposer {
		km = tv.composerKeys
	}
	tv.help.ShowAll = false
	tv.help.SetWidth(max(1, width-2))
	val := text.Fit(" "+tv.help.View(km), width)
	tv.footerCacheKey = fk
	tv.footerCacheVal = val
	tv.footerCacheOK = true
	return val
}

// RenderFullHelp renders the expanded key binding overlay using bubbles/help,
// falling back to stacked rows on narrow viewports so no bindings clip behind "…".
func (tv *ThreadViewModel) RenderFullHelp(pal *theme.Palette, focus FocusZone, width int) []string {
	tv.SyncTheme(pal)
	var km help.KeyMap = tv.composerKeys
	title := "Composer keys"
	if focus == FocusRail {
		km = tv.railKeys
		title = "Rail keys"
	}
	var body []string
	if width >= 100 {
		tv.help.ShowAll = true
		tv.help.SetWidth(max(1, width-4))
		body = strings.Split(tv.help.View(km), "\n")
		tv.help.ShowAll = false
	} else {
		// Stack groups vertically on narrow screens so every key stays visible.
		for _, grp := range km.FullHelp() {
			var parts []string
			for _, b := range grp {
				h := b.Help()
				if h.Key == "" {
					continue
				}
				parts = append(parts, pal.Ink(theme.RoleControl, h.Key)+" "+pal.Ink(theme.RoleQuiet, h.Desc))
			}
			if len(parts) > 0 {
				body = append(body, text.Wrap(strings.Join(parts, "  "), max(12, width-4))...)
			}
		}
	}

	tv.help.SetWidth(max(1, width-2))
	footer := text.Fit(" "+tv.help.View(tv.helpKeys), width)

	out := make([]string, 0, len(body)+4)
	out = append(out, pal.Ink(theme.RoleQuiet, strings.Repeat("─", width)))
	out = append(out, text.Fit(" "+pal.Ink(theme.RoleStrong, title), width))
	for _, line := range body {
		out = append(out, text.Fit("  "+line, width))
	}
	out = append(out, tv.RenderFooterRule(pal, width))
	out = append(out, footer)
	return out
}
