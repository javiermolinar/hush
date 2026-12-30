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
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/imgrender"
	"github.com/javiermolinar/hush/tui/internal/markdown"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

const stopConfirmSpan = 2 * time.Second

type entryCacheKey struct{ threadID, entryID sdk.ID }
type toolStateKey struct {
	threadID sdk.ID
	key      string
}

// Keep one rendering per entry. Width, theme and detail mode apply to the
// whole cache; these inputs can change independently for a single entry.
type entryRenderInputs struct {
	burstCount              int
	imagesRev, subagentsRev uint64
	spawnsSig               uint64
	cwd                     string
}

type hitRegion struct {
	y      int
	startX int
	endX   int
	action string
	arg    string
}

type cacheEnvKey struct {
	width          int
	themeRev       uint64
	showReasoning  bool
	sessionDetails bool
	detailedTools  bool
	hideImages     bool
	canRunInPane   bool
}

type cachedEntry struct {
	lines         []string
	toggleYs      map[int]transcriptToggle // offsets inside lines that toggle bursts, tools, or thoughts
	codeRowYs     map[int]codeRowHit       // offsets inside lines that are code-block header rules
	inputs        entryRenderInputs
	cardToggleYs  map[int]cardToggle // offsets inside lines that toggle a subagent card
	cardOpenLogYs map[int]sdk.ID     // offsets inside lines that open a subagent's full report
}

type headerCacheKey struct {
	width           int
	railW           int
	brandLeft       string
	brandDiv        string
	connected       bool
	layout          LayoutMode
	themeRev        uint64
	ws              string
	title           string
	branch          string
	ctxKnown        bool
	ctxEst          bool
	ctxPct          int
	spendTokens     uint64
	spendCost       float64
	attInput        int
	attRunning      int
	attUnread       int
	stripPlanID     string
	stripPlanTitle  string
	stripPlanDone   int
	stripPlanTotal  int
	stripPlanRun    bool
	threadPlanID    string
	threadPlanDone  int
	threadPlanTotal int
	threadPlanRun   bool
	liveAgents      int
	railKey         string
}

type statusCacheKey struct {
	width          int
	layout         LayoutMode
	themeRev       uint64
	stopArmed      bool
	isRunning      bool
	badge          string
	activity       string
	elapsedLabel   string
	spinnerFrame   int
	notice         string
	noticeRole     theme.Role
	connectErr     string
	attInput       int
	archived       bool
	stagedSig      string
	showReasoning  bool
	detailedTools  bool
	queuedCount    int
	model          string
	ctxKnown       bool
	ctxEst         bool
	ctxPct         int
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
	width             int
	height            int
	layout            LayoutMode
	focus             FocusZone
	themeRev          uint64
	threadID          sdk.ID
	entryCount        int
	firstEntryID      sdk.ID
	lastEntryID       sdk.ID
	imagesRev         uint64
	cwd               string
	showReasoning     bool
	sessionDetails    bool
	detailedTools     bool
	toolStateRev      uint64
	hideImages        bool
	canRunInPane      bool
	composerRev       uint64
	slashCursor       int
	slashDismissed    bool
	filesRev          uint64
	archiveDock       bool
	stagedImgCount    int
	notice            string
	noticeRole        theme.Role
	connectErr        string
	isRunning         bool
	archived          bool
	stopArmed         bool
	elapsedSec        int
	spinnerFrame      int
	liveSubagents     int
	queuedCount       int
	pendingQueueCount int
	pendingQueueSig   uint64
	activityBadge     string
	activityText      string
	diffFiles         int
	diffAdded         int64
	diffRemoved       int64
	diffNeedsTrust    bool
	branch            string
	ctxKnown          bool
	ctxEst            bool
	ctxPct            int
	spendTokens       uint64
	spendCost         float64
	modelLabel        string
	wsName            string
	threadTitle       string
	attInput          int
	attRunning        int
	attUnread         int
	stripPlanID       string
	stripPlanDone     int
	stripPlanTotal    int
	stripPlanRun      bool
	threadPlanID      string
	threadPlanDone    int
	threadPlanTotal   int
	threadPlanRun     bool
	vpAtBottom        bool
	vpAnchor          blockAnchor
	vpPendingScroll   int
	streamAttempt     uint64
	streamBlocks      int
	streamSig         uint64
	toolsSig          uint64
	compactions       int
	failureTask       sdk.ID
	failureReason     string
	failureDetail     string
	stoppedAtUnix     int64
	subagentsRev      uint64
	introRev          uint64
	introConnected    bool
	introThreads      int
	introMinute       int64
}

// ThreadViewModel owns the transcript, status, composer and help.
type ThreadViewModel struct {
	vp       transcriptViewport
	composer composerEditor
	help     help.Model

	composerKeys ComposerKeys
	railKeys     RailKeys
	helpKeys     HelpKeys

	width         int // body width (main pane)
	height        int // body height (transcript viewport)
	vpHeight      int
	lastQueueRows int

	cache                  map[entryCacheKey]cachedEntry
	cacheThreadID          sdk.ID
	lastCacheEnv           cacheEnvKey
	blocks                 []transcriptBlock
	blockState             blockIndexState
	lastBlockKey           blockIndexKey
	liveProseStream        markdown.Stream
	liveThinkStream        markdown.Stream
	atBottom               bool
	lastRenderedSig        string
	lastThemeRev           uint64
	stopArmedAt            time.Time
	composerFocused        bool
	loginEnabled           bool
	archiveDock            bool // suppress slash completions under the archive sheet
	showReasoning          bool
	sessionDetails         bool
	detailedTools          bool
	toolStateRev           uint64
	pendingHistoryScroll   int
	pinExpandedEntry       sdk.ID
	burstExpanded          map[entryCacheKey]bool
	thoughtExpanded        map[entryCacheKey]bool
	toolExpanded           map[toolStateKey]bool
	hideImages             bool
	canRunInPane           bool
	disableSpinner         bool
	statusInComposerBorder bool
	updateNotice           string
	cardExpanded           map[cardID]bool
	slashCursor            int
	slashDismissed         bool
	files                  filePicker
	fileOwner              sdk.ID
	fileScope              sdk.WorkspaceFileScope
	fileWorkspacePath      string
	fileSearchEnabled      bool
	stagedImages           []stagedImage
	history                []composerDraft
	historyIdx             int
	historyScratch         composerDraft
	threadDrafts           map[sdk.ID]savedThreadDraft

	// Memoized chrome & full main-pane frame (skips main-pane render on rail nav,
	// and avoids rebuilding Lip Gloss pills/borders on typing & streaming).

	headerCacheKey   headerCacheKey
	headerCacheLines []string
	headerCacheHits  []hitRegion
	headerCacheOK    bool
	statusCacheKey   statusCacheKey
	statusCacheLine  string
	statusCacheHits  []hitRegion

	statusCacheOK    bool
	composerFrameKey composerFrameCacheKey
	composerFrameTop string
	composerFrameBot string
	composerFrameOK  bool
	mainCacheKey     mainPaneCacheKey
	mainCacheValid   bool
	mainFrameRev     uint64
	transcriptRev    uint64

	// Exact rendered hit-boxes & last rendered lines for mouse click hit-testing.
	hitRegions      []hitRegion
	introHits       []introHitRegion
	selectableRects []selRect
	slashPopupY     int
	slashPopupEndY  int
	slashPopupIDs   []string
	filePopupY      int
	filePopupEndY   int
	filePopupPaths  []string
	vpStartY        int
	renderedLines   []string
}

type stagedImage struct {
	label string
	img   sdk.Image
}

type savedThreadDraft struct {
	historyIdx     int
	historyScratch composerDraft
	draft          composerDraft
	caretByte      int
	stagedImages   []stagedImage
}

func NewThreadViewModel(cKeys ComposerKeys, rKeys RailKeys, pal *theme.Palette) ThreadViewModel {
	vp := newTranscriptViewport(80, 16)

	ta := textarea.New()
	ta.Prompt = ""
	ta.ShowLineNumbers = false
	ta.CharLimit = maxComposerBytes
	ta.MaxHeight = 0
	ta.Placeholder = "Message…  ·  ? keys"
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
	tv.height = max(0, height)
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
		tv.mainCacheValid = false
	}
}

func (tv *ThreadViewModel) SetShowReasoning(v bool) {
	if tv.showReasoning != v {
		tv.showReasoning = v
		clear(tv.burstExpanded)
		clear(tv.thoughtExpanded)
		clear(tv.toolExpanded)
		tv.toolStateRev++
		tv.lastRenderedSig = ""
		tv.mainCacheValid = false
	}
}

func (tv *ThreadViewModel) ShowReasoning() bool { return tv.showReasoning }

// SetSessionDetails toggles the session-wide Ctrl+O /details mode (expanding
// both reasoning and tool details without changing saved preferences).
func (tv *ThreadViewModel) SetSessionDetails(v bool) {
	if tv.showReasoning != v || tv.sessionDetails != v {
		tv.showReasoning = v
		tv.sessionDetails = v
		clear(tv.burstExpanded)
		clear(tv.thoughtExpanded)
		clear(tv.toolExpanded)
		tv.toolStateRev++
		tv.lastRenderedSig = ""
		tv.mainCacheValid = false
	}
}

func (tv *ThreadViewModel) SetDetailedTools(v bool) {
	if tv.detailedTools != v {
		tv.detailedTools = v
		clear(tv.burstExpanded)
		clear(tv.toolExpanded)
		tv.toolStateRev++
		tv.lastRenderedSig = ""
		tv.mainCacheValid = false
	}
}

func (tv *ThreadViewModel) DetailedTools() bool { return tv.detailedTools }

func (tv *ThreadViewModel) isBurstExpanded(threadID sdk.ID, b *collapsedBurst) bool {
	if b == nil {
		return false
	}
	if v, ok := tv.burstExpanded[entryCacheKey{threadID: threadID, entryID: b.ownerID}]; ok {
		return v
	}
	if tv.detailedTools || tv.showReasoning || tv.sessionDetails {
		return true
	}
	if len(tv.toolExpanded) > 0 {
		for i, it := range b.items {
			if tv.toolExpanded[toolStateKey{threadID: threadID, key: toolToggleKey(it.callID, b.ownerID, i)}] {
				return true
			}
		}
	}
	return false
}

func (tv *ThreadViewModel) isToolExpanded(threadID sdk.ID, key string) bool {
	if v, ok := tv.toolExpanded[toolStateKey{threadID: threadID, key: key}]; ok {
		return v
	}
	return tv.detailedTools || tv.sessionDetails
}

func (tv *ThreadViewModel) isThoughtExpanded(threadID, entryID sdk.ID) bool {
	if v, ok := tv.thoughtExpanded[entryCacheKey{threadID: threadID, entryID: entryID}]; ok {
		return v
	}
	return tv.showReasoning
}

func (tv *ThreadViewModel) QueueHistoryScroll(delta int) {
	if delta < 0 {
		tv.pendingHistoryScroll = delta
	}
}

func (tv *ThreadViewModel) ApplyPendingHistoryScroll() {
	if tv.pendingHistoryScroll != 0 {
		if !tv.vp.atBottom {
			tv.vp.pendingScroll += tv.pendingHistoryScroll
			tv.pendingHistoryScroll = 0
		}
		tv.lastRenderedSig = ""
		tv.mainCacheValid = false
	}
}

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
	tv.files.reset()
	tv.historyIdx = -1
	tv.historyScratch = composerDraft{}
	tv.resizeInternal()
}

// SaveDraftFor snapshots the current unsent composer text, caret position, and
// attached images for thread id so switching threads preserves drafts per thread.
func (tv *ThreadViewModel) SaveDraftFor(id sdk.ID) {
	if tv.threadDrafts == nil {
		tv.threadDrafts = make(map[sdk.ID]savedThreadDraft)
	}
	d := tv.composer.draft()
	if d.text == "" && len(tv.stagedImages) == 0 && tv.historyIdx < 0 {
		delete(tv.threadDrafts, id)
		return
	}
	tv.threadDrafts[id] = savedThreadDraft{draft: d, caretByte: tv.composer.caret(d.text), stagedImages: cloneStagedImages(tv.stagedImages), historyIdx: tv.historyIdx, historyScratch: tv.historyScratch}
}

// RestoreDraftFor transfers a saved draft, including a history detour, back to the editor.
func (tv *ThreadViewModel) RestoreDraftFor(id sdk.ID) {
	tv.ClearComposer()
	if saved, ok := tv.threadDrafts[id]; ok {
		delete(tv.threadDrafts, id)
		tv.composer.setDraftAt(saved.draft, saved.caretByte)
		tv.stagedImages = cloneStagedImages(saved.stagedImages)
		tv.historyIdx, tv.historyScratch = saved.historyIdx, saved.historyScratch
		tv.resizeInternal()
	}
	tv.mainCacheValid = false
}

// restoreDraftAt merges restored before current, renumbering paste markers if
// necessary so their payload ranges remain unambiguous.
func restoreDraftAt(current, restored composerDraft) (composerDraft, int, bool) {
	if restored.text == "" {
		return current, 0, true
	}
	caret := len(restored.text)
	if current.text != "" {
		if len(current.pastes) != 0 && len(restored.pastes) != 0 {
			restored = foldedComposerPaste(restored.expanded(), current.lastPaste+1)
		}
		restored.text += "\n"
		caret = len(restored.text)
	}
	next := current.splice(0, 0, restored)
	if !next.fits() {
		return current, 0, false
	}
	if len(next.text) > maxComposerBytes {
		next = foldedComposerPaste(next.expanded(), 1)
	}
	return next, caret, true
}

func restoredImagesFit(current, restored []stagedImage) bool {
	if len(current)+len(restored) > sdk.MaxImageCount {
		return false
	}
	total := 0
	for _, images := range [][]stagedImage{current, restored} {
		for _, image := range images {
			total += len(image.img.Data)
		}
	}
	return total <= sdk.MaxImageBytes
}

func (tv *ThreadViewModel) restoreActiveSubmission(restored composerDraft, images []stagedImage) bool {
	current := tv.composer.draft()
	next, caret, textOK := restoreDraftAt(current, restored)
	imagesOK := restoredImagesFit(tv.stagedImages, images)
	if textOK {
		tv.composer.setDraftAt(next, caret)
	}
	if imagesOK {
		tv.stagedImages = append(tv.stagedImages, cloneStagedImages(images)...)
	}
	tv.historyIdx, tv.historyScratch = -1, composerDraft{}
	tv.resizeInternal()
	tv.mainCacheValid = false
	return textOK && imagesOK
}

func (tv *ThreadViewModel) restoreSavedSubmission(id sdk.ID, restored composerDraft, images []stagedImage) bool {
	if tv.threadDrafts == nil {
		tv.threadDrafts = make(map[sdk.ID]savedThreadDraft)
	}
	saved := tv.threadDrafts[id]
	next, caret, textOK := restoreDraftAt(saved.draft, restored)
	imagesOK := restoredImagesFit(saved.stagedImages, images)
	if textOK {
		saved.draft, saved.caretByte = next, caret
	}
	if imagesOK {
		saved.stagedImages = append(saved.stagedImages, cloneStagedImages(images)...)
	}
	saved.historyIdx, saved.historyScratch = -1, composerDraft{}
	tv.threadDrafts[id] = saved
	return textOK && imagesOK
}

// MoveDraft transfers an unsent startup draft to a thread created by Run Here.
// The source may already have been background-saved after a thread switch.
func (tv *ThreadViewModel) MoveDraft(from, to, active sdk.ID) {
	var saved savedThreadDraft
	if from == active {
		saved = savedThreadDraft{draft: tv.composer.draft(), caretByte: tv.composer.caret(tv.composer.Value()), stagedImages: cloneStagedImages(tv.stagedImages), historyIdx: tv.historyIdx, historyScratch: tv.historyScratch}
	} else {
		var ok bool
		saved, ok = tv.threadDrafts[from]
		if !ok {
			// A retry against the already selected fresh thread has nothing
			// further to transfer; leave its current composer untouched.
			return
		}
	}
	delete(tv.threadDrafts, from)
	if to == active {
		tv.composer.setDraftAt(saved.draft, saved.caretByte)
		tv.stagedImages = cloneStagedImages(saved.stagedImages)
		tv.historyIdx, tv.historyScratch = saved.historyIdx, saved.historyScratch
		tv.resizeInternal()
		return
	}
	if tv.threadDrafts == nil {
		tv.threadDrafts = make(map[sdk.ID]savedThreadDraft)
	}
	tv.threadDrafts[to] = saved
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
	// Terminal file drops shell-escape spaces and other special characters.
	// Decode those escapes before checking or opening the path.
	var unescaped strings.Builder
	unescaped.Grow(len(s))
	escaped := false
	for _, r := range s {
		switch {
		case escaped:
			unescaped.WriteRune(r)
			escaped = false
		case r == '\\':
			escaped = true
		default:
			unescaped.WriteRune(r)
		}
	}
	if escaped {
		return ""
	}
	s = unescaped.String()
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
	matches := matchSlashActionsFor(val, tv.loginEnabled)
	if val == "/" && tv.composer.atEnd() && tv.pathRootsAvailable() {
		idx := min(1, len(matches))
		out := make([]paletteAction, len(matches)+1)
		copy(out, matches[:idx])
		out[idx] = browsePathsPaletteAction
		copy(out[idx+1:], matches[idx:])
		matches = out
	}
	return matches, true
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

const (
	mainContentInset = 2
	mainContentPad   = "  "
)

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
	return tv.height >= 8 && tv.width >= 24
}

func (tv *ThreadViewModel) composerOuterHeight() int {
	if tv.composerFramed() {
		return tv.composer.Height() + 2
	}
	return tv.composer.Height()
}

// HeaderBandHeight returns the exact row count of the top Chrome header band
// (no bottom rule, no blank gap between header and body).
func (tv *ThreadViewModel) HeaderBandHeight(store *Store, layout LayoutMode) int {
	if layout == LayoutNarrow && store != nil {
		plan, _ := store.StripPlan()
		if plan != nil || store.LiveSubagentCount() > 0 {
			return 2 // unified Chrome header row + plan/agents strip row
		}
	}
	return 1 // single unified Chrome header row
}

func (tv *ThreadViewModel) resizeComposer() {
	bodyW := max(1, tv.width)
	bodyH := max(1, tv.height)
	rightBorder := 0
	if tv.composerFramed() {
		rightBorder = 1 // right rounded border glyph (left border + space share mainContentInset)
	}
	promptW := mainContentInset + text.Width("steer › ")
	tv.composer.resize(max(8, bodyW-promptW-rightBorder-1), max(1, min(6, bodyH/4)))
}

func (tv *ThreadViewModel) statusRowCount() int {
	if tv.statusInComposerBorder && tv.composerFramed() {
		return 0
	}
	return 1
}

// queueRowCount returns how many rows are reserved below the composer for
// queued/pending steer and follow-up previews at the given body height.
func (tv *ThreadViewModel) queueRowCount(store *Store, bodyH int) int {
	if store == nil {
		return 0
	}
	total := store.ActivePendingQueueCount()
	if total == 0 {
		return 0
	}
	avail := bodyH - tv.statusRowCount() - tv.composerOuterHeight() - 1
	if avail <= 0 {
		return 0
	}
	return min(total, min(maxQueueRows, avail))
}

func (tv *ThreadViewModel) transcriptGapRows(bodyH, queueRows int) int {
	if bodyH-tv.statusRowCount()-tv.composerOuterHeight()-queueRows >= 2 {
		return 1
	}
	return 0
}

func (tv *ThreadViewModel) setViewportHeight(vpH int) {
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

func (tv *ThreadViewModel) resizeInternal() {
	tv.resizeComposer()
	// Main column owns: transcript + 1 blank gap row + status line (0 when embedded in composer border, else 1) + composer box + optional queue rows.
	statusRows := tv.statusRowCount()
	qRows := tv.lastQueueRows
	if avail := tv.height - statusRows - tv.composerOuterHeight() - 1; avail < qRows {
		qRows = max(0, avail)
	}
	gapRows := tv.transcriptGapRows(tv.height, qRows)
	vpH := max(0, tv.height-statusRows-gapRows-tv.composerOuterHeight()-qRows)
	tv.setViewportHeight(vpH)
}

func (tv *ThreadViewModel) submitComposer(store *Store, followUp bool) tea.Cmd {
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
	staged := cloneStagedImages(tv.stagedImages)
	var images []sdk.Image
	if len(staged) > 0 {
		images = make([]sdk.Image, len(staged))
		for i, s := range staged {
			images[i] = s.img
		}
	}
	tv.ClearComposer()
	tv.stopArmedAt = time.Time{}
	if len(images) == 0 && len(draft.pastes) == 0 && !sdk.PaneLaunchPrompt(body) {
		trimmed := strings.TrimSpace(body)
		if strings.HasPrefix(trimmed, "/") && !strings.ContainsAny(trimmed, "\r\n") {
			fields := strings.Fields(trimmed)
			rawCmd := fields[0]
			if isSlashCommandToken(rawCmd) {
				cmd := strings.ToLower(rawCmd)
				args := strings.TrimSpace(trimmed[len(rawCmd):])
				return func() tea.Msg { return SlashCommandMsg{Command: cmd, Args: args, Raw: rawCmd} }
			}
		}
	}
	tv.recordHistory(draft, body)
	tv.atBottom = true
	prompt := SubmitPromptMsg{
		ThreadID: store.ActiveThreadID, Text: body, FollowUp: followUp, Images: images,
		requestID: newRequestID(), originID: store.ActiveThreadID, draft: draft, stagedImages: staged,
	}
	if !prompt.ThreadID.Valid() {
		prompt.newThread = store.newThreadRequest(store.FocusedWorkspaceID, store.FocusedWorkspaceCWD())
	}
	return func() tea.Msg { return prompt }
}

func (tv ThreadViewModel) Update(msg tea.Msg, store *Store, focused bool) (ThreadViewModel, tea.Cmd) {
	switch m := msg.(type) {
	case tea.PasteMsg:
		if !focused {
			return tv, nil
		}
		if p := detectPastedImagePath(m.Content); p != "" {
			id := store.ActiveThreadID
			return tv, func() tea.Msg { return PasteImagePathMsg{ThreadID: id, Path: p} }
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
		// An armed Stop confirmation takes priority over suggestion popups.
		if m.String() == "esc" && !tv.stopArmedAt.IsZero() {
			if store.IsRunning() && time.Since(tv.stopArmedAt) <= stopConfirmSpan {
				tv.stopArmedAt = time.Time{}
				id := store.ActiveThreadID
				return tv, func() tea.Msg { return AbortThreadMsg{ThreadID: id} }
			}
			tv.stopArmedAt = time.Time{}
		}
		// Live "@", "~", and workspace-path completion takes priority while active.
		if _, files, open := tv.fileSuggestions(); open {
			switch m.String() {
			case "esc":
				tv.files.hidden = true
				tv.files.rev++
				tv.stopArmedAt = time.Time{}
				return tv, nil
			case "up":
				if tv.files.selected > 0 {
					tv.files.selected--
					tv.files.rev++
				}
				return tv, nil
			case "down":
				if tv.files.selected+1 < len(files) {
					tv.files.selected++
					tv.files.rev++
				}
				return tv, nil
			case "tab", "enter":
				if len(files) > 0 {
					tv.replaceFile("")
					return tv, nil
				}
				return tv, nil
			}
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
					if matches[idx].id == browsePathsActionID {
						tv.openPathRoots()
						return tv, nil
					}
					tv.composer.SetValue(matches[idx].slash)
					tv.slashCursor = 0
					tv.resizeInternal()
				}
				return tv, nil
			case "enter":
				if len(matches) > 0 {
					idx := max(0, min(tv.slashCursor, len(matches)-1))
					id := matches[idx].id
					if id == browsePathsActionID {
						tv.openPathRoots()
						return tv, nil
					}
					tv.ClearComposer()
					tv.stopArmedAt = time.Time{}
					return tv, func() tea.Msg { return RunPaletteActionMsg{ActionID: id} }
				}
				return tv, tv.submitComposer(store, false)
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
			switch {
			case key.Matches(m, tv.composerKeys.PrevTurn):
				tv.jumpUserTurn(-1)
				return tv, nil
			case key.Matches(m, tv.composerKeys.NextTurn):
				tv.jumpUserTurn(1)
				return tv, nil
			case m.String() == "end":
				tv.vp.GotoBottom()
				tv.atBottom = true
				return tv, nil
			case key.Matches(m, tv.composerKeys.FullReport):
				if wid := tv.latestVisibleCardWorker(); wid.Valid() {
					return tv, func() tea.Msg { return OpenAgentLogMsg{WorkerID: wid} }
				}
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
					id := store.ActiveThreadID
					return tv, func() tea.Msg { return AbortThreadMsg{ThreadID: id} }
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
			return tv, tv.submitComposer(store, true)
		case key.Matches(m, tv.composerKeys.Send):
			// Trailing "\" + Enter inserts a newline on terminals without enhanced key reporting.
			if draft := tv.composer.draft(); strings.HasSuffix(draft.text, `\`) && !strings.HasSuffix(draft.text, `\\`) {
				draft.text = strings.TrimSuffix(draft.text, `\`) + "\n"
				tv.composer.setDraftAt(draft, len(draft.text))
				tv.resizeInternal()
				return tv, nil
			}
			return tv, tv.submitComposer(store, false)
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
func (tv *ThreadViewModel) SyncTranscript(store *Store, pal *theme.Palette, now time.Time) {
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
	sig := tv.transcriptSignature(store, len(entries), tv.width, tv.vpHeight, pal.Revision, &tv.vp, now)
	if sig == tv.lastRenderedSig {
		return
	}

	tv.renderVisibleTranscript(store, entries, pal, now)
	tv.lastRenderedSig = tv.transcriptSignature(store, len(entries), tv.width, tv.vpHeight, pal.Revision, &tv.vp, now)
	tv.transcriptRev++
}

func (tv *ThreadViewModel) transcriptSignature(store *Store, entryCount, width, vpHeight int, themeRev uint64, vp *transcriptViewport, now time.Time) string {
	var b strings.Builder
	b.WriteString(string(store.ActiveThreadID))
	b.WriteByte('|')
	b.WriteString(strconv.Itoa(entryCount))
	b.WriteByte('|')
	b.WriteString(strconv.FormatUint(store.subagentsRev, 10))
	b.WriteByte('|')
	b.WriteString(strconv.Itoa(width))
	b.WriteByte('x')
	b.WriteString(strconv.Itoa(vpHeight))
	b.WriteByte('|')
	b.WriteString(strconv.FormatUint(themeRev, 10))
	if !store.ActiveThreadID.Valid() {
		b.WriteString("|intro:")
		b.WriteString(strconv.FormatUint(store.IntroRev, 10))
		if store.Connected {
			b.WriteString(":1:")
		} else {
			b.WriteString(":0:")
		}
		b.WriteString(strconv.Itoa(len(store.Threads)))
		b.WriteByte(':')
		b.WriteString(strconv.FormatInt(introAgeMinute(store, now), 10))
		b.WriteByte(':')
		b.WriteString(store.ActiveWorkspaceName())
		b.WriteByte(':')
		b.WriteString(store.ConnectErr)
		b.WriteByte(':')
		b.WriteString(store.IntroErr)
	}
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
	if tv.showReasoning {
		b.WriteString("|r1")
	}
	if tv.sessionDetails {
		b.WriteString("|sd1")
	}
	if tv.detailedTools {
		b.WriteString("|d1")
	}
	if tv.toolStateRev > 0 {
		b.WriteString("|tr:")
		b.WriteString(strconv.FormatUint(tv.toolStateRev, 10))
	}
	if tv.canRunInPane {
		b.WriteString("|run1")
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
		tid := store.ActiveThreadID
		if st := store.ActiveState.Streaming; st != nil {
			b.WriteString("|s:")
			b.WriteString(strconv.FormatUint(st.Attempt, 10))
			for i, blk := range st.Blocks {
				b.WriteByte(':')
				b.WriteString(blk.Type)
				b.WriteByte('=')
				b.WriteString(strconv.Itoa(len(blk.Text)))
				if blk.Type == "toolCall" {
					key := toolToggleKey(blk.ID, "stream", i)
					if tv.isToolExpanded(tid, key) {
						b.WriteByte(',')
						b.WriteString(strconv.Itoa(len(blk.Arguments)))
						if n := len(blk.Arguments); n > 0 {
							b.WriteByte(':')
							b.Write(blk.Arguments[max(0, n-16):])
						}
					} else {
						// Folded live tool rows only show a short preview prefix.
						prefixLen := min(len(blk.Arguments), 160)
						b.WriteByte(',')
						b.WriteString(strconv.Itoa(prefixLen))
					}
				}
				b.WriteString(blk.Name)
			}
		}
		if len(store.ActiveState.Tools) > 0 {
			b.WriteString("|t:")
			for i, tl := range store.ActiveState.Tools {
				b.WriteString(tl.CallID)
				b.WriteByte('=')
				b.WriteString(tl.Status)
				if tl.Output != nil && tv.isToolExpanded(tid, toolToggleKey(tl.CallID, "tool", i)) {
					out := *tl.Output
					b.WriteByte(',')
					b.WriteString(strconv.Itoa(len(out)))
					if n := len(out); n > 0 {
						b.WriteByte(':')
						b.WriteString(out[max(0, n-16):])
					}
				}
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
	callID    string
	name      string
	rawArgs   string
	entryIdx  int
	msgIdx    int
	hasResult bool
	failed    bool
}

type collapsedBurst struct {
	ownerID   sdk.ID
	reads     int
	edits     map[string]struct{}
	commands  int
	codemodes int
	other     int
	failures  int
	startMS   uint64
	endMS     uint64
	count     int
	items     []burstToolItem
}

func (b *collapsedBurst) add(entryIdx, msgIdx int, msg sdk.Message, callArgs string, callAt uint64) {
	b.count++
	failed := msg.IsError != nil && *msg.IsError
	if failed {
		b.failures++
	}
	b.items = append(b.items, burstToolItem{
		callID:    msg.CallID,
		name:      msg.Name,
		rawArgs:   callArgs,
		entryIdx:  entryIdx,
		msgIdx:    msgIdx,
		hasResult: messageHasText(msg),
		failed:    failed,
	})
	switch msg.Name {
	case "bash":
		b.commands++
	case "codemode":
		b.codemodes++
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

func (b *collapsedBurst) summaryHeader(pal *theme.Palette, bodyWidth int, expanded bool) string {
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
	if b.codemodes == 1 {
		parts = append(parts, "1 codemode")
	} else if b.codemodes > 1 {
		parts = append(parts, fmt.Sprintf("%d codemode", b.codemodes))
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
	left := pal.Ink(theme.RoleSecondary, arrow+strings.Join(parts, " · "))
	if !expanded && len(b.items) == 1 && (b.items[0].name == "codemode" || b.items[0].name == "bash") {
		if target := extractToolTarget(b.items[0].name, b.items[0].rawArgs); target != "" {
			leftW := text.Width(left)
			reserve := 10
			if b.failures > 0 {
				reserve += 12
			}
			if b.startMS > 0 && b.endMS > b.startMS {
				reserve += 10
			}
			if avail := bodyWidth - leftW - reserve; avail >= 10 {
				left += pal.Ink(theme.RoleQuiet, " · "+text.Truncate(target, avail))
			}
		}
	}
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
	return joinLeftRight(left, stamp, bodyWidth)
}

func (b *collapsedBurst) renderLines(pal *theme.Palette, bodyWidth int, expanded bool) []string {
	lines, _ := b.renderDetailedLines(nil, markdown.Renderer{Palette: pal}, pal, bodyWidth, expanded, nil)
	return lines
}

func (b *collapsedBurst) renderDetailedLines(entries []sdk.Entry, md markdown.Renderer, pal *theme.Palette, bodyWidth int, expanded bool, itemExpanded func(string) bool) ([]string, map[int]transcriptToggle) {
	toggles := make(map[int]transcriptToggle)
	headerToggle := transcriptToggle{kind: toggleBurst, entryID: b.ownerID, expanded: expanded}
	if len(b.items) == 1 && hasExpandableToolContent(b.items[0].name, b.items[0].rawArgs, b.items[0].hasResult) {
		headerToggle.singleToolKey = toolToggleKey(b.items[0].callID, b.ownerID, 0)
	}
	toggles[0] = headerToggle
	out := []string{b.summaryHeader(pal, bodyWidth, expanded)}
	if !expanded {
		return out, toggles
	}
	for i, it := range b.items {
		key := toolToggleKey(it.callID, b.ownerID, i)
		expandable := hasExpandableToolContent(it.name, it.rawArgs, it.hasResult)
		itemOpen := expandable && itemExpanded != nil && itemExpanded(key)
		line := "→ " + text.OneLine(it.name)
		if target := extractToolTarget(it.name, it.rawArgs); target != "" {
			line += " " + target
		}
		suffix := ""
		if it.failed {
			suffix = " · failed"
		}
		indicator := ""
		if expandable {
			if itemOpen {
				indicator = " ▾"
			} else {
				indicator = " ▸"
			}
		}
		maxLineW := max(8, bodyWidth-2-text.Width(suffix)-text.Width(indicator))
		line = text.Truncate(line, maxLineW)
		var rendered string
		if it.failed {
			rendered = "  " + pal.Ink(theme.RoleError, line+suffix)
		} else {
			rendered = "  " + pal.Ink(theme.RoleSecondary, line)
		}
		if indicator != "" {
			rendered += pal.Ink(theme.RoleQuiet, indicator)
			toggles[len(out)] = transcriptToggle{kind: toggleToolItem, entryID: b.ownerID, key: key, expanded: itemOpen}
		}
		out = append(out, rendered)
		if itemOpen {
			resultText := ""
			if it.hasResult && it.entryIdx >= 0 && it.entryIdx < len(entries) && it.msgIdx >= 0 && it.msgIdx < len(entries[it.entryIdx].Messages) {
				resultText = extractToolResultText(entries[it.entryIdx].Messages[it.msgIdx])
			}
			detailLines := renderToolDetailLines(md, pal, max(10, bodyWidth-2), it.name, it.rawArgs, resultText, it.failed, false)
			for _, dl := range detailLines {
				out = append(out, "  "+dl)
			}
		}
	}
	return out, toggles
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

func (tv *ThreadViewModel) renderVisibleTranscript(store *Store, entries []sdk.Entry, pal *theme.Palette, now time.Time) {
	vpH := max(1, tv.vpHeight)
	bodyW := max(10, tv.width-3) // 2-cell left margin + 1 right margin
	cwd := store.ActiveThreadCWD()
	env := cacheEnvKey{
		width:          bodyW,
		themeRev:       pal.Revision,
		showReasoning:  tv.showReasoning,
		sessionDetails: tv.sessionDetails,
		detailedTools:  tv.detailedTools,
		hideImages:     tv.hideImages,
		canRunInPane:   tv.canRunInPane,
	}
	if tv.lastCacheEnv != env {
		// Evict stale entries whenever width, theme, details, image mode, or pane run state changes.
		clear(tv.cache)
		tv.lastCacheEnv = env
	}
	md := markdown.Renderer{Palette: pal, Workspace: cwd, CanRun: tv.canRunInPane}

	if !store.ActiveThreadID.Valid() {
		rows, hits := tv.renderStartupIntro(store, pal, now, vpH)
		tv.introHits = hits
		tv.blocks = nil
		tv.blockState = blockIndexState{}
		tv.lastBlockKey = blockIndexKey{}
		tv.vp.atBottom = true
		tv.atBottom = true
		tv.vp.pendingScroll = 0
		tv.vp.setVisibleRows(rows, tv.width, vpH, false)
		return
	}
	tv.introHits = tv.introHits[:0]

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
			wasLiveAnchor := !tv.vp.atBottom && tv.vp.anchor.block >= len(tv.blocks)
			prevAnchorEntry := sdk.ID("")
			if !tv.vp.atBottom && tv.vp.anchor.block >= 0 && tv.vp.anchor.block < len(tv.blocks) {
				prevAnchorEntry = tv.blocks[tv.vp.anchor.block].entryID
			}
			tv.blockState = blockIndexState{}
			tv.blocks = tv.blockState.appendEntries(tv.blocks[:0], entries, 0, tv.showReasoning)
			if wasLiveAnchor {
				tv.vp.atBottom = true
				tv.atBottom = true
				tv.vp.pendingScroll = 0
			} else if prevAnchorEntry.Valid() {
				matched := false
				fallback := -1
				for i, tb := range tv.blocks {
					if tb.entryID == prevAnchorEntry {
						tv.vp.anchor.block = i
						matched = true
						break
					}
					if fallback < 0 && cmpIDAsc(tb.entryID, prevAnchorEntry) > 0 {
						fallback = i
					}
				}
				if !matched {
					if fallback >= 0 {
						tv.vp.anchor = blockAnchor{block: fallback, row: 0}
					} else if len(tv.blocks) > 0 {
						tv.vp.anchor = blockAnchor{block: len(tv.blocks) - 1, row: 0}
					} else {
						tv.vp.atBottom = true
						tv.atBottom = true
					}
				}
			}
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
		liveMD := md
		liveMD.CanRun = false
		if liveRows, liveToggles := tv.renderLiveTail(store.ActiveThreadID, store.ActiveState, entries, lastEntryAborted(entries), stoppedAtMS, liveMD, pal, bodyW); len(liveRows) > 0 {
			liveEntry = cachedEntry{lines: liveRows, toggleYs: liveToggles}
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
		ck := entryCacheKey{threadID: store.ActiveThreadID, entryID: tb.entryID}
		inputs := entryRenderInputs{cwd: md.Workspace}
		if tb.burst != nil {
			inputs.burstCount = tb.burst.count
		}
		if tb.hasImage {
			inputs.imagesRev = store.ImagesRev
		}
		card := isSubagentResultsEntry(entries[tb.entryIdx])
		hasSpawns := len(tb.spawns) > 0
		if card || hasSpawns {
			inputs.subagentsRev = store.subagentsRev
		}
		if hasSpawns {
			inputs.spawnsSig = hashSubagentSpawns(tb.spawns)
		}
		if ce, ok := tv.cache[ck]; ok && ce.inputs == inputs {
			return ce
		}
		var ce cachedEntry
		switch {
		case card:
			ce = renderSubagentResultEntry(store, entries[tb.entryIdx], pal, bodyW, tv.width, tv.cardExpanded)
		case hasSpawns && tb.burst == nil && entryOnlyToolResults(entries[tb.entryIdx]):
			ce = renderSubagentSpawnEntry(store, tb.spawns, pal, bodyW, tv.width)
		default:
			tid := store.ActiveThreadID
			ce = renderEntry(store, entries, entries[tb.entryIdx], tb.burst, tb.spawns, md, pal, bodyW, tv.width, tv.isThoughtExpanded(tid, tb.entryID), tv.isBurstExpanded(tid, tb.burst), func(k string) bool { return tv.isToolExpanded(tid, k) }, tv.hideImages)
		}
		ce.inputs = inputs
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
		if len(ce.toggleYs) > 0 {
			if tok, ok := ce.toggleYs[relY]; ok {
				r.toggle = tok
			}
		}
		if len(ce.codeRowYs) > 0 {
			if hit, ok := ce.codeRowYs[relY]; ok {
				r.hasCodeRow = true
				r.codeRow = hit
			}
		}
		if len(ce.cardToggleYs) > 0 {
			if ck, ok := ce.cardToggleYs[relY]; ok {
				r.cardToggle = ck
			}
		}
		if len(ce.cardOpenLogYs) > 0 {
			if wid, ok := ce.cardOpenLogYs[relY]; ok {
				r.cardOpenLog = wid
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

	if tv.vp.atBottom {
		rows, hasAbove := collectTail()
		if pin := tv.pinExpandedEntry; pin.Valid() {
			tv.pinExpandedEntry = ""
			pinBlock := -1
			for i, tb := range tv.blocks {
				if tb.entryID == pin {
					pinBlock = i
					break
				}
			}
			if pinBlock >= 0 && len(rows) > 0 {
				headerVisible := false
				for _, r := range rows {
					if r.anchor.block == pinBlock && r.anchor.row == 0 {
						headerVisible = true
						break
					}
				}
				if !headerVisible {
					tv.vp.atBottom = false
					tv.atBottom = false
					tv.vp.anchor = blockAnchor{block: pinBlock, row: 0}
					tv.vp.pendingScroll = 0
					goto renderAnchored
				}
			}
		}
		if tv.pendingHistoryScroll < 0 && hasAbove && len(rows) > 0 {
			tv.vp.atBottom = false
			tv.atBottom = false
			tv.vp.anchor = rows[0].anchor
			tv.vp.pendingScroll += tv.pendingHistoryScroll
			tv.pendingHistoryScroll = 0
		} else {
			tv.pendingHistoryScroll = 0
			tv.atBottom = true
			tv.vp.setVisibleRows(rows, tv.width, vpH, hasAbove)
			tv.evictOffscreenCache(store.ActiveThreadID, rows)
			return
		}
	}
renderAnchored:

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
	rowsBelow := 0
	if len(rows) == vpH {
		last := rows[len(rows)-1].anchor
		ce := getBlock(last.block)
		if last.row+1 < len(ce.lines) {
			rowsBelow += len(ce.lines) - (last.row + 1)
		}
		// Estimate unseen history from the block index. Only probe the next
		// nonempty entry if needed to distinguish the exact end of the transcript.
		if last.block < liveIdx {
			rowsBelow += len(liveEntry.lines)
			next := last.block + 1
			if rowsBelow == 0 {
				for next < liveIdx && len(getBlock(next).lines) == 0 {
					next++
				}
			}
			rowsBelow += 4 * (liveIdx - next)
		}
	}
	if rowsBelow == 0 {
		tv.vp.atBottom = true
		tv.vp.screensUp = 0
		tv.atBottom = true
		tailRows, hasAbove := collectTail()
		tv.vp.setVisibleRows(tailRows, tv.width, vpH, hasAbove)
		tv.evictOffscreenCache(store.ActiveThreadID, tailRows)
		return
	}
	tv.vp.screensUp = max(1, (rowsBelow+vpH-1)/max(1, vpH))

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
	label := "■ stopped"
	if tsMS > 0 {
		label += " · " + time.UnixMilli(int64(tsMS)).Local().Format("15:04")
	}
	return text.Fit(pal.Ink(theme.RoleQuiet, label), bodyWidth)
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

func entryOnlyToolResults(e sdk.Entry) bool {
	if len(e.Messages) == 0 {
		return false
	}
	for _, msg := range e.Messages {
		if msg.Role != "toolResult" {
			return false
		}
	}
	return true
}

func renderEntry(store *Store, entries []sdk.Entry, e sdk.Entry, burst *collapsedBurst, spawns []subagentSpawnSpec, md markdown.Renderer, pal *theme.Palette, bodyW, paneW int, showThought, burstOpen bool, itemOpen func(string) bool, hideImages bool) cachedEntry {
	var out []string
	var toggles map[int]transcriptToggle
	addToggle := func(relY int, tok transcriptToggle) {
		if toggles == nil {
			toggles = make(map[int]transcriptToggle)
		}
		toggles[relY] = tok
	}
	var codeHits map[int]codeRowHit
	if burst != nil {
		base := len(out)
		lines, burstToggles := burst.renderDetailedLines(entries, md, pal, bodyW, burstOpen, itemOpen)
		for relY, tok := range burstToggles {
			addToggle(base+relY, tok)
		}
		for _, line := range lines {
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
					out = append(out, pal.Ink(theme.RoleAccent, "│ ")+line)
				}
			}
			for _, bi := range imgBlocks {
				ref := sdk.ImageRef{ThreadID: store.ActiveThreadID, EntryID: e.ID, MessageIndex: mi, BlockIndex: bi}
				out = append(out, renderImageBlock(store, ref, pal, bodyW, pal.Ink(theme.RoleAccent, "│ "), hideImages)...)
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
				if showThought {
					addToggle(len(out), transcriptToggle{kind: toggleThought, entryID: e.ID, expanded: true})
					out = append(out, "  "+pal.Ink(theme.RoleQuiet, "▾ Thought"))
					thoughtW := max(6, bodyW-4) // account for 4-space indent so lines never overflow horizontally
					rendered := md.Render(strings.Join(thoughtParts, "\n\n"), thoughtW, true)
					for _, line := range rendered {
						out = append(out, "    "+pal.Ink(theme.RoleQuiet, text.Cut(line, thoughtW)))
					}
				} else if len(textParts) == 0 {
					addToggle(len(out), transcriptToggle{kind: toggleThought, entryID: e.ID, expanded: false})
					out = append(out, "  "+pal.Ink(theme.RoleQuiet, "▸ Thought"))
				}
			} else if redactedThoughts > 0 && showThought {
				out = append(out, "  "+pal.Ink(theme.RoleQuiet, "▸ Thought (redacted)"))
			}
			if len(textParts) > 0 {
				base := len(out)
				rendered, codeRows := md.RenderAnnotated(strings.Join(textParts, "\n\n"), bodyW, false)
				for relY, cr := range codeRows {
					if codeHits == nil {
						codeHits = make(map[int]codeRowHit)
					}
					hit := codeRowHit{
						threadID: store.ActiveThreadID,
						entryID:  e.ID,
						msgIdx:   mi,
						index:    cr.Index,
					}
					if cr.Runnable {
						// Account for the 2-cell left margin prepended below.
						hit.runnable = true
						hit.runStart = cr.RunStart + 2
						hit.runEnd = cr.RunEnd + 2
					}
					codeHits[base+relY] = hit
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
	ce := cachedEntry{lines: out, toggleYs: toggles, codeRowYs: codeHits}
	if len(spawns) > 0 {
		appendSubagentSpawnCards(&ce, store, spawns, pal, bodyW, paneW)
	}
	return ce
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

func (tv *ThreadViewModel) lookupToolCallArgs(callID, name string, st *sdk.State, entries []sdk.Entry) string {
	if callID != "" && tv.blockState.pending != nil {
		if p, ok := tv.blockState.pending[callID]; ok && p.args != "" {
			return p.args
		}
	}
	if st != nil && st.Streaming != nil {
		for _, blk := range st.Streaming.Blocks {
			if blk.Type == "toolCall" && ((callID != "" && blk.ID == callID) || (callID == "" && blk.Name == name)) {
				return string(blk.Arguments)
			}
		}
	}
	for i := len(entries) - 1; i >= 0 && i >= len(entries)-8; i-- {
		for _, msg := range entries[i].Messages {
			for _, blk := range msg.Blocks {
				if blk.Type != "toolCall" || blk.Name != name {
					continue
				}
				if callID == "" || blk.ID == callID {
					return string(blk.Arguments)
				}
			}
		}
	}
	return ""
}

func (tv *ThreadViewModel) renderLiveTail(threadID sdk.ID, st *sdk.State, entries []sdk.Entry, alreadyAborted bool, stoppedAtMS uint64, md markdown.Renderer, pal *theme.Palette, bodyW int) ([]string, map[int]transcriptToggle) {
	var out []string
	var toggles map[int]transcriptToggle
	addToggle := func(relY int, tok transcriptToggle) {
		if toggles == nil {
			toggles = make(map[int]transcriptToggle)
		}
		toggles[relY] = tok
	}

	var activeToolIDs map[string]bool
	for _, tl := range st.Tools {
		if (tl.Status == "running" || tl.Status == "pending") && tl.CallID != "" {
			if activeToolIDs == nil {
				activeToolIDs = make(map[string]bool, len(st.Tools))
			}
			activeToolIDs[tl.CallID] = true
		}
	}

	renderLiveTool := func(key, name, status, rawArgs, output string) {
		expanded := tv.isToolExpanded(threadID, key)
		arrow := "▸ "
		if expanded {
			arrow = "▾ "
		}
		header := arrow + text.OneLine(name)
		if !expanded {
			if target := extractToolTarget(name, rawArgs); target != "" {
				header += " " + target
			}
		}
		suffix := " · " + status
		maxHeaderW := max(8, bodyW-text.Width(suffix))
		header = text.Truncate(header, maxHeaderW) + suffix
		addToggle(len(out), transcriptToggle{kind: toggleLiveTool, key: key, expanded: expanded})
		out = append(out, "  "+pal.Ink(theme.RoleLive, header))
		if expanded {
			detailLines := renderToolDetailLines(md, pal, bodyW, name, rawArgs, output, false, true)
			for _, dl := range detailLines {
				out = append(out, "  "+dl)
			}
		}
	}

	if st.Streaming != nil {
		var thinking, prose []string
		var streamTools []struct {
			idx int
			blk sdk.Block
		}
		for i, blk := range st.Streaming.Blocks {
			switch blk.Type {
			case "thinking":
				if strings.TrimSpace(blk.Text) != "" {
					thinking = append(thinking, blk.Text)
				}
			case "text":
				if strings.TrimSpace(blk.Text) != "" {
					prose = append(prose, blk.Text)
				}
			case "toolCall":
				if blk.ID == "" || !activeToolIDs[blk.ID] {
					streamTools = append(streamTools, struct {
						idx int
						blk sdk.Block
					}{idx: i, blk: blk})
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
			} else if len(prose) == 0 && len(streamTools) == 0 {
				preview := text.Truncate(markdown.PlainSummary(thinking[len(thinking)-1]), max(4, bodyW-12))
				out = append(out, mainContentPad+pal.Ink(theme.RoleQuiet, "▸ Thinking: "+preview))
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
		for _, item := range streamTools {
			key := toolToggleKey(item.blk.ID, "stream", item.idx)
			renderLiveTool(key, item.blk.Name, "writing", string(item.blk.Arguments), "")
		}
	} else {
		tv.liveProseStream = markdown.Stream{}
		tv.liveThinkStream = markdown.Stream{}
	}
	for i, tl := range st.Tools {
		if tl.Status == "running" || tl.Status == "pending" {
			key := toolToggleKey(tl.CallID, "tool", i)
			rawArgs := tv.lookupToolCallArgs(tl.CallID, tl.Name, st, entries)
			output := ""
			if tl.Output != nil {
				output = *tl.Output
			}
			renderLiveTool(key, tl.Name, tl.Status, rawArgs, output)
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
	return out, toggles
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
			tid := store.ActiveThreadID
			h := uint64(14695981039346656037)
			for i, blk := range st.Streaming.Blocks {
				h = fnvMix(h, blk.Type)
				h = fnvMix(h, blk.Name)
				h ^= uint64(len(blk.Text))
				h *= 1099511628211
				if n := len(blk.Text); n > 0 {
					tail := blk.Text[max(0, n-16):]
					h = fnvMix(h, tail)
				}
				if blk.Type == "toolCall" {
					if tv.isToolExpanded(tid, toolToggleKey(blk.ID, "stream", i)) {
						h ^= uint64(len(blk.Arguments))
						h *= 1099511628211
						if n := len(blk.Arguments); n > 0 {
							tail := string(blk.Arguments[max(0, n-16):])
							h = fnvMix(h, tail)
						}
					} else {
						h ^= uint64(min(len(blk.Arguments), 160))
						h *= 1099511628211
					}
				}
			}
			streamSig = h
		}
		if len(st.Tools) > 0 {
			tid := store.ActiveThreadID
			h := uint64(14695981039346656037)
			for i, tl := range st.Tools {
				h = fnvMix(h, tl.CallID)
				h = fnvMix(h, tl.Name)
				h = fnvMix(h, tl.Status)
				if tl.Output != nil && tv.isToolExpanded(tid, toolToggleKey(tl.CallID, "tool", i)) {
					out := *tl.Output
					h ^= uint64(len(out))
					h *= 1099511628211
					if n := len(out); n > 0 {
						h = fnvMix(h, out[max(0, n-16):])
					}
				}
			}
			toolsSig = h
		}
		if st.Failure != nil {
			failTask = st.Failure.TaskID
			failReason = st.Failure.Reason
			failDetail = st.Failure.Detail
		}
	}

	tpID, tpDone, tpTotal, tpRun, _ := store.ActiveThreadPlan()
	actBadge, actText := store.ActiveActivityText()
	pendingQueueCount, pendingQueueSig := queueSignature(store)
	spinFrame := 0
	if isRunning {
		spinFrame = SpinnerFrame(now, tv.disableSpinner)
	}
	key := mainPaneCacheKey{
		width:             tv.width,
		height:            tv.height,
		layout:            layout,
		focus:             focus,
		themeRev:          pal.Revision,
		threadID:          store.ActiveThreadID,
		entryCount:        len(entries),
		firstEntryID:      firstID,
		lastEntryID:       lastID,
		imagesRev:         store.ImagesRev,
		cwd:               store.ActiveThreadCWD(),
		showReasoning:     tv.showReasoning,
		sessionDetails:    tv.sessionDetails,
		detailedTools:     tv.detailedTools,
		toolStateRev:      tv.toolStateRev,
		hideImages:        tv.hideImages,
		canRunInPane:      tv.canRunInPane,
		composerRev:       tv.composer.rev,
		slashCursor:       tv.slashCursor,
		slashDismissed:    tv.slashDismissed,
		filesRev:          tv.files.rev,
		archiveDock:       tv.archiveDock,
		stagedImgCount:    len(tv.stagedImages),
		notice:            store.Notice,
		noticeRole:        store.NoticeRole,
		connectErr:        store.ConnectErr,
		isRunning:         isRunning,
		archived:          store.ActiveThreadArchived(),
		stopArmed:         stopArmed,
		elapsedSec:        elapsedSec,
		spinnerFrame:      spinFrame,
		liveSubagents:     store.LiveSubagentCount(),
		queuedCount:       store.ActiveQueuedCount(),
		pendingQueueCount: pendingQueueCount,
		pendingQueueSig:   pendingQueueSig,
		activityBadge:     actBadge,
		activityText:      actText,
		diffFiles:         files,
		diffAdded:         added,
		diffRemoved:       removed,
		diffNeedsTrust:    sdk.GitDiffNeedsTrust(store.GitDiffErr),
		branch:            store.ActiveBranchName(),
		ctxKnown:          ctx.Known,
		ctxEst:            ctx.Estimated,
		ctxPct:            ctx.Percent,
		spendTokens:       usage.TotalTokens,
		spendCost:         usage.CostUSD,
		modelLabel:        store.ActiveModelLabel(),
		wsName:            store.ActiveWorkspaceName(),
		threadTitle:       store.ActiveThreadTitle(),
		attInput:          attIn,
		attRunning:        attRun,
		attUnread:         attUnread,
		stripPlanID:       spID,
		stripPlanDone:     spDone,
		stripPlanTotal:    spTotal,
		stripPlanRun:      spRun,
		threadPlanID:      tpID,
		threadPlanDone:    tpDone,
		threadPlanTotal:   tpTotal,
		threadPlanRun:     tpRun,
		vpAtBottom:        tv.vp.atBottom,
		vpAnchor:          tv.vp.anchor,
		vpPendingScroll:   tv.vp.pendingScroll,
		streamAttempt:     streamAttempt,
		streamBlocks:      streamBlocks,
		streamSig:         streamSig,
		toolsSig:          toolsSig,
		compactions:       compactions,
		failureTask:       failTask,
		failureReason:     failReason,
		failureDetail:     failDetail,
		stoppedAtUnix:     store.StoppedAt.UnixMilli(),
		subagentsRev:      store.subagentsRev,
	}
	if !key.threadID.Valid() {
		key.introRev = store.IntroRev
		key.introConnected = store.Connected
		key.introThreads = len(store.Threads)
		key.introMinute = introAgeMinute(store, now)
	}
	return key
}

// FrameRev returns a monotonic counter bumped whenever renderedLines actually changed.
func (tv *ThreadViewModel) FrameRev() uint64 { return tv.mainFrameRev }

// TranscriptRev returns a monotonic counter bumped only when the transcript viewport re-renders.
func (tv *ThreadViewModel) TranscriptRev() uint64 { return tv.transcriptRev }

// InSlashPopup reports whether body-relative row y lies inside an active
// completion popup (slash commands or file paths).
func (tv *ThreadViewModel) InSlashPopup(y int) bool {
	return (tv.slashPopupY >= 0 && y >= tv.slashPopupY && y < tv.slashPopupEndY) ||
		(tv.filePopupY >= 0 && y >= tv.filePopupY && y < tv.filePopupEndY)
}

// ViewBodyLines renders Band 2's main thread column (bodyW x bodyH):
// top-to-bottom: transcript viewport, thread status bar, and thread composer
// box — sharing bodyW and left/right edges exactly.
func (tv *ThreadViewModel) ViewBodyLines(store *Store, pal *theme.Palette, focus FocusZone, now time.Time, layout LayoutMode, bodyW, bodyH int) []string {
	if bodyH <= 0 || bodyW <= 0 {
		tv.vpStartY = 0
		tv.vpHeight = 0
		tv.renderedLines = nil
		return nil
	}
	if tv.lastRenderedSig != "" {
		key := tv.buildMainCacheKey(store, pal, focus, now, layout)
		if tv.mainCacheValid && tv.mainCacheKey == key && len(tv.renderedLines) == bodyH {
			return tv.renderedLines
		}
	}

	tv.hitRegions = tv.hitRegions[:0]
	tv.slashPopupY = -1
	tv.slashPopupEndY = -1
	tv.slashPopupIDs = nil
	tv.filePopupY = -1
	tv.filePopupEndY = -1
	tv.filePopupPaths = nil

	qRows := tv.queueRowCount(store, bodyH)
	gapRows := tv.transcriptGapRows(bodyH, qRows)
	vpH := max(0, bodyH-tv.statusRowCount()-gapRows-tv.composerOuterHeight()-qRows)
	tv.lastQueueRows = qRows
	tv.setViewportHeight(vpH)

	tv.SyncTranscript(store, pal, now)

	vpH = tv.vpHeight
	lines := make([]string, 0, bodyH)
	tv.vpStartY = 0
	tv.selectableRects = tv.selectableRects[:0]
	if vpH > 0 {
		tv.selectableRects = append(tv.selectableRects, selRect{
			minX: 0, maxX: bodyW - 1,
			minY: 0, maxY: vpH - 1,
		})
		if popup := tv.renderSlashPopup(pal, vpH); len(popup) > 0 {
			renderedVP := make([]string, vpH)
			copy(renderedVP, tv.vp.visibleLines)
			renderedVP = overlayBottom(renderedVP, popup)
			start := len(renderedVP) - len(popup)
			tv.slashPopupY = start + 1 // skip top divider row of popup
			tv.slashPopupEndY = len(renderedVP)
			lines = append(lines, renderedVP...)
		} else if popup := tv.renderFilePopup(pal, vpH); len(popup) > 0 {
			renderedVP := make([]string, vpH)
			copy(renderedVP, tv.vp.visibleLines)
			renderedVP = overlayBottom(renderedVP, popup)
			start := len(renderedVP) - len(popup)
			tv.filePopupY = start + 1 // skip top divider row of popup
			tv.filePopupEndY = len(renderedVP)
			lines = append(lines, renderedVP...)
		} else {
			lines = append(lines, tv.vp.visibleLines[:min(vpH, len(tv.vp.visibleLines))]...)
			blank := text.Spaces(bodyW)
			for len(lines) < vpH {
				lines = append(lines, blank)
			}
			// Bottom-right scroll-away chip when scrolled away from the bottom.
			if !tv.vp.AtBottom() && tv.vp.screensUp > 0 && vpH >= 2 && bodyW >= 30 {
				label := fmt.Sprintf("↑ %d screens up · ", tv.vp.screensUp)
				if tv.vp.screensUp == 1 {
					label = "↑ 1 screen up · "
				}
				chipText := pal.PaintChrome(" " + pal.Ink(theme.RoleQuiet, label) + pal.Ink(theme.RoleStrong, "end") + pal.Ink(theme.RoleQuiet, " to jump") + " ")
				chipW := text.Width(chipText)
				if chipW+2 < bodyW {
					chipY := vpH - 1
					startX := bodyW - chipW - 1
					baseRow := text.Fit(lines[chipY], bodyW)
					lines[chipY] = ansi.Cut(baseRow, 0, startX) + chipText + " "
					tv.hitRegions = append(tv.hitRegions, hitRegion{
						y:      chipY,
						startX: startX,
						endX:   startX + chipW,
						action: "scroll-bottom",
					})
				}
			}
		}
	}

	if gapRows > 0 {
		blank := text.Spaces(bodyW)
		for range gapRows {
			lines = append(lines, blank)
		}
	}

	// The status cache stores local hits. Position them once, whether the
	// row is above the composer or inside its "╭─ " and " ─╮" border.
	inset := 0
	if tv.statusInComposerBorder && tv.composerFramed() {
		inset = 3
	}
	// Outside the composer border, offset the status row by one cell so its
	// pill text (which has one cell of padding) aligns with the composer prompt.
	statusPad := 0
	if inset == 0 {
		statusPad = 1
	}
	status, hits := tv.renderStatusRule(store, pal, now, layout, bodyW-2*inset-statusPad)
	for _, hit := range hits {
		hit.y = len(lines)
		hit.startX += inset + statusPad
		hit.endX += inset + statusPad
		tv.hitRegions = append(tv.hitRegions, hit)
	}
	compRows := tv.renderComposerAt(store, pal, bodyW)
	if inset == 0 {
		lines = append(lines, text.Spaces(statusPad)+status)
	} else if len(compRows) > 0 {
		compRows[0] = renderRoundedTopBorder(status, "", bodyW, pal, tv.composerFocused)
	}
	lines = append(lines, compRows...)
	if qRows > 0 {
		lines = append(lines, tv.renderQueueRows(store, pal, bodyW, qRows)...)
	}

	blank := text.Spaces(bodyW)
	for len(lines) < bodyH {
		lines = append(lines, blank)
	}
	tv.renderedLines = lines[:bodyH]
	tv.mainFrameRev++
	tv.mainCacheKey = tv.buildMainCacheKey(store, pal, focus, now, layout)
	tv.mainCacheValid = true
	return tv.renderedLines
}

// DispatchHitAction executes a hitRegion action from the header or body.
func (tv *ThreadViewModel) DispatchHitAction(hr hitRegion) tea.Cmd {
	switch hr.action {
	case "focus-rail":
		return func() tea.Msg { return FocusRailMsg{} }
	case "scroll-bottom":
		tv.vp.GotoBottom()
		tv.atBottom = true
		tv.mainCacheValid = false
		return nil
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

// HandleClick hit-tests rendered interactive elements in the thread pane:
// slash popup items, status/strip badges, OSC 8 URL/file/code-copy links, and
// collapsible tool bursts & thought disclosures.
func (tv *ThreadViewModel) HandleClick(localX, y int, store *Store) tea.Cmd {
	if localX < 0 || y < 0 || y >= len(tv.renderedLines) {
		return nil
	}
	// 1. Live "/" slash and "@" file completion popup rows.
	if tv.slashPopupY >= 0 && y >= tv.slashPopupY && y < tv.slashPopupEndY {
		idx := y - tv.slashPopupY
		if idx >= 0 && idx < len(tv.slashPopupIDs) {
			id := tv.slashPopupIDs[idx]
			if id == browsePathsActionID {
				tv.openPathRoots()
				return nil
			}
			tv.ClearComposer()
			return func() tea.Msg { return RunPaletteActionMsg{ActionID: id} }
		}
		return nil
	}
	if tv.filePopupY >= 0 && y >= tv.filePopupY && y < tv.filePopupEndY {
		idx := y - tv.filePopupY
		if idx >= 0 && idx < len(tv.filePopupPaths) {
			tv.replaceFile(tv.filePopupPaths[idx])
		}
		return nil
	}
	// 2. Registered badge & strip hit-regions.
	for _, hr := range tv.hitRegions {
		if y == hr.y && localX >= hr.startX && localX < hr.endX {
			switch hr.action {
			case "focus-rail":
				return func() tea.Msg { return FocusRailMsg{} }
			case "scroll-bottom":
				tv.vp.GotoBottom()
				tv.atBottom = true
				tv.mainCacheValid = false
				return nil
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
	// 4. Transcript-internal interactive rows: startup links, subagent cards, code-block copy rules & burst/thought toggles.
	if y >= tv.vpStartY && y < tv.vpStartY+tv.vpHeight {
		row := y - tv.vpStartY
		for _, ih := range tv.introHits {
			if row == ih.row && localX >= ih.startX && localX < ih.endX {
				if ih.threadID.Valid() {
					tid := ih.threadID
					return func() tea.Msg { return SwitchThreadMsg{ThreadID: tid} }
				}
				if ih.action != "" {
					act := ih.action
					return func() tea.Msg { return RunPaletteActionMsg{ActionID: act} }
				}
			}
		}
		if row >= 0 && row < len(tv.vp.visibleCardOpenLog) && tv.vp.visibleCardOpenLog[row].Valid() {
			wid := tv.vp.visibleCardOpenLog[row]
			return func() tea.Msg { return OpenAgentLogMsg{WorkerID: wid} }
		}
		if row >= 0 && row < len(tv.vp.visibleCardToggle) && tv.vp.visibleCardToggle[row].id.worker.Valid() {
			tv.toggleSubagentCard(tv.vp.visibleCardToggle[row])
			return nil
		}
		if row >= 0 && row < len(tv.vp.visibleHasCodeRow) && tv.vp.visibleHasCodeRow[row] {
			hit := tv.vp.visibleCodeRows[row]
			if hit.runnable && localX >= hit.runStart && localX < hit.runEnd {
				if !hit.threadID.Valid() || hit.threadID != store.ActiveThreadID {
					return nil
				}
				return func() tea.Msg {
					return RunCodeBlockMsg{ThreadID: hit.threadID, EntryID: hit.entryID, MsgIdx: hit.msgIdx, Index: hit.index}
				}
			}
			return func() tea.Msg {
				return CopyCodeBlockMsg{EntryID: hit.entryID, MsgIdx: hit.msgIdx, Index: hit.index}
			}
		}
		if row >= 0 && row < len(tv.vp.visibleToggles) && tv.vp.visibleToggles[row].kind != toggleNone {
			tv.toggleTranscriptRow(tv.vp.visibleToggles[row])
			return nil
		}
	}
	return nil
}

// ToggleAt returns the collapsible transcript toggle rendered at body-relative
// coordinate (localX, y), if any, so clicks can be captured at mouse-down time
// without being dropped by live streaming re-renders before mouse-up.
func (tv *ThreadViewModel) ToggleAt(localX, y int) transcriptToggle {
	if localX < 0 || y < tv.vpStartY || y >= tv.vpStartY+tv.vpHeight {
		return transcriptToggle{}
	}
	if y >= len(tv.renderedLines) || linkAt(tv.renderedLines[y], localX) != "" {
		return transcriptToggle{}
	}
	row := y - tv.vpStartY
	if row < 0 || row >= len(tv.vp.visibleToggles) {
		return transcriptToggle{}
	}
	if row < len(tv.vp.visibleCardOpenLog) && tv.vp.visibleCardOpenLog[row].Valid() {
		return transcriptToggle{}
	}
	if row < len(tv.vp.visibleCardToggle) && tv.vp.visibleCardToggle[row].id.worker.Valid() {
		return transcriptToggle{}
	}
	if row < len(tv.vp.visibleHasCodeRow) && tv.vp.visibleHasCodeRow[row] {
		return transcriptToggle{}
	}
	return tv.vp.visibleToggles[row]
}

func (tv *ThreadViewModel) toggleTranscriptRow(hit transcriptToggle) {
	next := !hit.expanded
	tid := tv.cacheThreadID
	switch hit.kind {
	case toggleBurst:
		if tv.burstExpanded == nil {
			tv.burstExpanded = make(map[entryCacheKey]bool)
		} else if len(tv.burstExpanded) >= maxToggleEntries {
			clear(tv.burstExpanded)
			clear(tv.cache)
		}
		tv.burstExpanded[entryCacheKey{threadID: tid, entryID: hit.entryID}] = next
		if next && hit.singleToolKey != "" {
			if tv.toolExpanded == nil {
				tv.toolExpanded = make(map[toolStateKey]bool)
			} else if len(tv.toolExpanded) >= maxToggleEntries {
				clear(tv.toolExpanded)
				clear(tv.cache)
			}
			tv.toolExpanded[toolStateKey{threadID: tid, key: hit.singleToolKey}] = true
		}
		delete(tv.cache, entryCacheKey{threadID: tid, entryID: hit.entryID})
	case toggleToolItem:
		if tv.toolExpanded == nil {
			tv.toolExpanded = make(map[toolStateKey]bool)
		} else if len(tv.toolExpanded) >= maxToggleEntries {
			clear(tv.toolExpanded)
			clear(tv.cache)
		}
		tv.toolExpanded[toolStateKey{threadID: tid, key: hit.key}] = next
		delete(tv.cache, entryCacheKey{threadID: tid, entryID: hit.entryID})
	case toggleLiveTool:
		if tv.toolExpanded == nil {
			tv.toolExpanded = make(map[toolStateKey]bool)
		} else if len(tv.toolExpanded) >= maxToggleEntries {
			clear(tv.toolExpanded)
			clear(tv.cache)
		}
		tv.toolExpanded[toolStateKey{threadID: tid, key: hit.key}] = next
	case toggleThought:
		if tv.thoughtExpanded == nil {
			tv.thoughtExpanded = make(map[entryCacheKey]bool)
		} else if len(tv.thoughtExpanded) >= maxToggleEntries {
			clear(tv.thoughtExpanded)
			clear(tv.cache)
		}
		tv.thoughtExpanded[entryCacheKey{threadID: tid, entryID: hit.entryID}] = next
		delete(tv.cache, entryCacheKey{threadID: tid, entryID: hit.entryID})
	default:
		return
	}
	// When expanding a committed item while pinned to the bottom, if its
	// expanded body would push its own header above the viewport, anchor on its
	// header so the user sees the top of the expanded code/output (small items
	// that fit stay pinned to the bottom so both header and children are visible).
	if next && hit.kind != toggleLiveTool && tv.vp.atBottom && hit.entryID.Valid() {
		tv.pinExpandedEntry = hit.entryID
	} else {
		tv.pinExpandedEntry = ""
	}
	tv.toolStateRev++
	tv.lastRenderedSig = ""
	tv.mainCacheValid = false
}

func (tv *ThreadViewModel) toggleSubagentCard(hit cardToggle) {
	if tv.cardExpanded == nil {
		tv.cardExpanded = make(map[cardID]bool)
	}
	tv.cardExpanded[hit.id] = !hit.expanded
	delete(tv.cache, entryCacheKey{threadID: tv.cacheThreadID, entryID: hit.id.entry})
	tv.lastRenderedSig = ""
	tv.mainCacheValid = false
}

func (tv *ThreadViewModel) latestVisibleCardWorker() sdk.ID {
	n := max(len(tv.vp.visibleCardOpenLog), len(tv.vp.visibleCardToggle))
	for i := n - 1; i >= 0; i-- {
		if i < len(tv.vp.visibleCardOpenLog) && tv.vp.visibleCardOpenLog[i].Valid() {
			return tv.vp.visibleCardOpenLog[i]
		}
		if i < len(tv.vp.visibleCardToggle) {
			if id := tv.vp.visibleCardToggle[i].id.worker; id.Valid() {
				return id
			}
		}
	}
	return ""
}

// jumpUserTurn moves the transcript viewport to the previous (delta < 0) or
// next (delta > 0) user message block.
func (tv *ThreadViewModel) jumpUserTurn(delta int) bool {
	if len(tv.blocks) == 0 || delta == 0 {
		return false
	}
	// The last turn can already be entirely visible. Move relative to the
	// first visible row, not the end of the transcript.
	start := tv.vp.topAnchor.block + delta
	if delta < 0 && tv.vp.topAnchor.row > 0 {
		start = tv.vp.topAnchor.block
	}
	for i := start; i >= 0 && i < len(tv.blocks); i += delta {
		if !tv.blocks[i].isUser {
			continue
		}
		tv.vp.atBottom = false
		tv.vp.pendingScroll = 0
		tv.vp.anchor = blockAnchor{block: i}
		tv.atBottom = false
		tv.mainCacheValid = false
		return true
	}
	if delta < 0 {
		return false
	}
	tv.vp.GotoBottom()
	tv.atBottom = true
	tv.mainCacheValid = false
	return true
}

// RenderHeaderBand returns the header and screen-global hit regions for its chips.
func (tv *ThreadViewModel) RenderHeaderBand(store *Store, pal *theme.Palette, layout LayoutMode, totalW, railW int, brandLeft, brandDiv string) ([]string, []hitRegion) {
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
	tpID, tpDone, tpTotal, tpRun, _ := store.ActiveThreadPlan()
	railKey := tv.composerKeys.FocusRail.Help().Key
	if railKey == "" {
		railKey = "tab"
	}
	hk := headerCacheKey{
		width:           totalW,
		railW:           railW,
		brandLeft:       brandLeft,
		brandDiv:        brandDiv,
		connected:       store.Connected,
		layout:          layout,
		themeRev:        themeRev,
		ws:              store.ActiveWorkspaceName(),
		title:           store.ActiveThreadTitle(),
		branch:          store.ActiveBranchName(),
		ctxKnown:        ctx.Known,
		ctxEst:          ctx.Estimated,
		ctxPct:          ctx.Percent,
		spendTokens:     usage.TotalTokens,
		spendCost:       usage.CostUSD,
		attInput:        attIn,
		attRunning:      attRun,
		attUnread:       attUnread,
		stripPlanID:     planID,
		stripPlanTitle:  planTitle,
		stripPlanDone:   planDone,
		stripPlanTotal:  planTotal,
		stripPlanRun:    planRun,
		threadPlanID:    tpID,
		threadPlanDone:  tpDone,
		threadPlanTotal: tpTotal,
		threadPlanRun:   tpRun,
		liveAgents:      store.LiveSubagentCount(),
		railKey:         railKey,
	}
	if tv.headerCacheOK && tv.headerCacheKey == hk {
		return tv.headerCacheLines, tv.headerCacheHits
	}

	var hits []hitRegion
	var lines []string
	switch layout {
	case LayoutNarrow:
		lines = tv.renderNarrowStripAt(store, pal, totalW, brandLeft, &hits)
	case LayoutTiny:
		lines = []string{tv.renderTinyHeaderAt(store, pal, totalW, brandLeft)}
	default:
		rightW := max(1, totalW-railW-1)
		rightSeg := tv.renderWideHeaderAt(store, pal, rightW, railW+1, &hits)
		lines = []string{brandLeft + pal.PaintChrome(brandDiv) + rightSeg}
	}

	tv.headerCacheKey = hk
	tv.headerCacheLines = lines
	tv.headerCacheHits = append(tv.headerCacheHits[:0], hits...)
	tv.headerCacheOK = true
	return lines, tv.headerCacheHits
}

func renderAttentionCountsInline(store *Store, pal *theme.Palette) string {
	input, running, unread := store.AttentionCounts()
	var parts []string
	if input > 0 {
		parts = append(parts, pal.Ink(theme.RoleWarning, fmt.Sprintf("⏎%d", input)))
	}
	if running > 0 {
		parts = append(parts, pal.Ink(theme.RoleRunning, fmt.Sprintf("◐%d", running)))
	}
	if unread > 0 {
		parts = append(parts, pal.Ink(theme.RoleSuccess, fmt.Sprintf("✓%d", unread)))
	}
	return strings.Join(parts, " ")
}

// formatHeaderMetrics formats the right-hand ctx / tok / $ block with
// progressive degradation: drops `tok` before `$`, then drops bar cells,
// preserving ctx colour steps (<80% Dim, 80-91% Amber, >=92% Red).
func formatHeaderMetrics(store *Store, pal *theme.Palette, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	ctx := store.ContextUsage()
	usage := store.SpendUsage()
	sep := pal.Ink(theme.RoleQuiet, " · ")

	var ctxFull, ctxCompact string
	if ctx.Known {
		prefix := ""
		if ctx.Estimated {
			prefix = "~"
		}
		pctRole := ctxRole(ctx.Percent)
		ctxFull = pal.Ink(theme.RoleQuiet, "ctx ") + ctxBar(ctx.Percent, pal) + " " + pal.Ink(pctRole, fmt.Sprintf("%s%d%%", prefix, ctx.Percent))
		ctxCompact = pal.Ink(pctRole, fmt.Sprintf("ctx %s%d%%", prefix, ctx.Percent))
	}
	var tokStr, costStr string
	if usage.TotalTokens > 0 {
		tokStr = pal.Ink(theme.RoleQuiet, FormatTokens(usage.TotalTokens))
	}
	if usage.CostUSD > 0 {
		costStr = pal.Ink(theme.RoleQuiet, FormatCost(usage.CostUSD))
	}

	joinNonEmpty := func(parts ...string) string {
		var kept []string
		for _, p := range parts {
			if p != "" {
				kept = append(kept, p)
			}
		}
		if len(kept) == 0 {
			return ""
		}
		return strings.Join(kept, sep) + " "
	}

	// Candidate order: full (ctx bar % · tok · $) -> drop tok (ctx bar % · $) ->
	// compact ctx + cost (ctx % · $) -> ctx only (ctx %) -> cost only ($).
	candidates := []string{
		joinNonEmpty(ctxFull, tokStr, costStr),
		joinNonEmpty(ctxFull, costStr),
		joinNonEmpty(ctxCompact, costStr),
		joinNonEmpty(ctxCompact),
		joinNonEmpty(costStr),
	}
	for _, cand := range candidates {
		if cand != "" && text.Width(cand) <= maxW {
			return cand
		}
	}
	return ""
}

func formatHeaderBreadcrumb(ws, title, branch string, room int, pal *theme.Palette) string {
	st := pal.V2()
	if room <= 0 {
		return ""
	}
	wsMeta := ""
	if ws != "" {
		wsMeta = " · " + text.Truncate(ws, min(20, max(6, room/3)))
	}
	branchMeta := ""
	if branch != "" && room >= 28 {
		maxBranch := min(26, max(8, room/3))
		branchMeta = " · ⌥ " + text.Truncate(branch, maxBranch)
	}
	minTitle := min(room, max(10, room/2))
	meta := ""
	if wsMeta != "" && text.Width(wsMeta) <= room-minTitle {
		meta = wsMeta
	}
	if branchMeta != "" && text.Width(meta+branchMeta) <= room-minTitle {
		meta += branchMeta
	}
	titleRoom := max(4, room-text.Width(meta))
	out := st.HeaderTitle.Render(text.Truncate(title, titleRoom))
	if meta != "" {
		out += pal.Ink(theme.RoleQuiet, meta)
	}
	return out
}

func (tv *ThreadViewModel) renderNarrowStripAt(store *Store, pal *theme.Palette, totalW int, wave string, hits *[]hitRegion) []string {
	st := pal.V2()
	ws := store.ActiveWorkspaceName()
	title := store.ActiveThreadTitle()
	branch := store.ActiveBranchName()

	// Narrow left cell collapses to HUSH + daemon dot only (text aligned at col 3).
	dot := pal.Ink(theme.RoleQuiet, "○")
	if store.Connected {
		dot = pal.Ink(theme.RoleAccent, "●")
	}
	leftCell := "  " + st.BrandBadge.Render("HUSH") + " " + dot + "  "
	if wave != "" {
		leftCell += wave + "  "
	}
	leftCellW := text.Width(leftCell)
	remW := max(1, totalW-leftCellW)

	// Breadcrumb truncates first (down to minCrumb), then ctx/tok/$ drops tok before cost.
	const minCrumb = 16
	rightBudget := max(0, remW-minCrumb-2)
	right := formatHeaderMetrics(store, pal, rightBudget)
	if right == "" {
		if counts := renderAttentionCountsInline(store, pal); counts != "" && text.Width(counts)+1 <= rightBudget {
			right = counts + " "
		}
	}

	crumbRoom := max(4, remW-text.Width(right)-1)
	crumb := formatHeaderBreadcrumb(ws, title, branch, crumbRoom, pal)
	line1 := pal.PaintChrome(joinLeftRight(leftCell+crumb, right, totalW))

	// Line 2 (only when a live plan / always-plan or live subagents exist):
	// truncated plan name + "7/8" on left, "↳ N agents" on right.
	plan, running := store.StripPlan()
	liveAgents := store.LiveSubagentCount()
	if plan == nil && liveAgents == 0 {
		return []string{line1}
	}

	var agentRight string
	if liveAgents == 1 {
		agentRight = pal.Ink(theme.RoleSubagent, "↳ 1 agent") + " "
	} else if liveAgents > 1 {
		agentRight = pal.Ink(theme.RoleSubagent, fmt.Sprintf("↳ %d agents", liveAgents)) + " "
	}
	if agentRight != "" {
		aw := text.Width(agentRight) - 1
		*hits = append(*hits, hitRegion{
			y:      1,
			startX: max(0, totalW-1-aw),
			endX:   totalW - 1,
			action: "agents",
		})
	}

	var planLeft string
	if plan != nil {
		glyph := pal.Ink(theme.RoleQuiet, "○")
		fracRole := theme.RoleQuiet
		if running {
			glyph = pal.Ink(theme.RoleRunning, "◐")
			fracRole = theme.RoleRunning
		}
		frac := fmt.Sprintf(" %d/%d", plan.Done, plan.Total)
		nameRoom := max(8, totalW-text.Width(agentRight)-text.Width(frac)-5)
		planLeft = " " + glyph + " " + pal.Ink(theme.RoleSecondary, text.Truncate(text.OneLine(plan.Title), nameRoom)) + pal.Ink(fracRole, frac)
		*hits = append(*hits, hitRegion{
			y:      1,
			startX: 1,
			endX:   min(totalW, text.Width(planLeft)),
			action: "open-plan",
			arg:    plan.ID,
		})
	}
	line2 := pal.PaintChrome(joinLeftRight(planLeft, agentRight, totalW))
	return []string{line1, line2}
}

func (tv *ThreadViewModel) renderTinyHeaderAt(store *Store, pal *theme.Palette, totalW int, wave string) string {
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
	if wave != "" {
		right = wave + " " + right
	}
	leftRoom := max(4, totalW-text.Width(right)-mainContentInset-1)
	return pal.PaintChrome(joinLeftRight(mainContentPad+st.HeaderTitle.Render(text.Truncate(crumb, leftRoom)), right, totalW))
}

func (tv *ThreadViewModel) renderWideHeaderAt(store *Store, pal *theme.Palette, segW, offsetX int, hits *[]hitRegion) string {
	ws := store.ActiveWorkspaceName()
	title := store.ActiveThreadTitle()
	branch := store.ActiveBranchName()

	// Right side: ctx bar % · tok · $ (dropping tok before cost if tight).
	right := formatHeaderMetrics(store, pal, max(0, segW-16))

	planID, planDone, planTotal, planRun, hasPlan := store.ActiveThreadPlan()
	liveAgents := store.LiveSubagentCount()
	var planChip, agentChip string
	if hasPlan {
		pRole := theme.RoleAccent
		if planRun {
			pRole = theme.RoleRunning
		}
		planChip = pal.Ink(pRole, fmt.Sprintf("◇ %d/%d", planDone, planTotal))
	}
	if liveAgents > 0 {
		agentChip = pal.Ink(theme.RoleSubagent, fmt.Sprintf("↳ %d", liveAgents))
	}

	leftRoom := max(6, segW-text.Width(right)-mainContentInset-1)
	baseRoom := leftRoom
	showPlanChip, showAgentChip := false, false
	if planChip != "" && leftRoom-text.Width(planChip)-2 >= 12 {
		showPlanChip = true
		baseRoom -= text.Width(planChip) + 2
	}
	if agentChip != "" && baseRoom-text.Width(agentChip)-2 >= 12 {
		showAgentChip = true
		baseRoom -= text.Width(agentChip) + 2
	}

	left := mainContentPad + formatHeaderBreadcrumb(ws, title, branch, baseRoom, pal)
	if showPlanChip {
		startX := offsetX + text.Width(left) + 2
		left += "  " + planChip
		*hits = append(*hits, hitRegion{
			y:      0,
			startX: startX,
			endX:   offsetX + text.Width(left),
			action: "open-plan",
			arg:    planID,
		})
	}
	if showAgentChip {
		startX := offsetX + text.Width(left) + 2
		left += "  " + agentChip
		*hits = append(*hits, hitRegion{
			y:      0,
			startX: startX,
			endX:   offsetX + text.Width(left),
			action: "agents",
		})
	}
	return pal.PaintChrome(joinLeftRight(left, right, segW))
}

func ctxRole(pct int) theme.Role {
	switch {
	case pct >= 92:
		return theme.RoleError
	case pct >= 80:
		return theme.RoleWarning
	default:
		return theme.RoleQuiet
	}
}

func ctxBar(pct int, pal *theme.Palette) string {
	const cells = 5
	filled := (pct*cells + 50) / 100
	filled = max(0, min(cells, filled))
	role := ctxRole(pct)
	return pal.Ink(role, strings.Repeat("▰", filled)) + pal.Ink(theme.RoleFaint, strings.Repeat("▱", cells-filled))
}

func (tv *ThreadViewModel) renderStatusRule(store *Store, pal *theme.Palette, now time.Time, layout LayoutMode, barW int) (string, []hitRegion) {
	var themeRev uint64
	if pal != nil {
		themeRev = pal.Revision
	}
	stopArmed := !tv.stopArmedAt.IsZero() && now.Sub(tv.stopArmedAt) <= stopConfirmSpan
	isRunning := store.IsRunning()
	badge, activity := store.ActiveActivityText()
	elapsedLabel := ""
	if isRunning && !store.RunStartedAt.IsZero() {
		elapsedLabel = FormatElapsed(now.Sub(store.RunStartedAt))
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
	var ctx ContextMeter
	if layout == LayoutTiny {
		ctx = store.ContextUsage()
	}
	diffFiles, diffAdded, diffRemoved := store.DiffLineTotals()
	queuedCount := store.ActiveQueuedCount()
	spinFrame := 0
	if isRunning {
		spinFrame = SpinnerFrame(now, tv.disableSpinner)
	}
	sk := statusCacheKey{
		width:          barW,
		layout:         layout,
		themeRev:       themeRev,
		stopArmed:      stopArmed,
		isRunning:      isRunning,
		badge:          badge,
		activity:       activity,
		elapsedLabel:   elapsedLabel,
		spinnerFrame:   spinFrame,
		notice:         store.Notice,
		noticeRole:     store.NoticeRole,
		connectErr:     store.ConnectErr,
		attInput:       attIn,
		archived:       store.ActiveThreadArchived(),
		stagedSig:      stagedSig,
		showReasoning:  tv.showReasoning,
		detailedTools:  tv.detailedTools,
		queuedCount:    queuedCount,
		model:          store.ActiveModelLabel(),
		ctxKnown:       ctx.Known,
		ctxEst:         ctx.Estimated,
		ctxPct:         ctx.Percent,
		diffFiles:      diffFiles,
		diffAdded:      diffAdded,
		diffRemoved:    diffRemoved,
		diffNeedsTrust: sdk.GitDiffNeedsTrust(store.GitDiffErr),
	}
	if tv.statusCacheOK && tv.statusCacheKey == sk {
		return tv.statusCacheLine, tv.statusCacheHits
	}

	st := pal.V2()
	var statePill, midText, leftAction string
	switch {
	case stopArmed:
		statePill = st.PillWarning.Render("STOP")
		midText = " " + pal.Ink(theme.RoleWarning, "Press Esc again to stop")
	case isRunning:
		pillStyle := st.PillAccent
		switch badge {
		case "COMPACTING":
			pillStyle = st.PillWarning
		case "RUNNING":
			pillStyle = st.PillRunning
		}
		statePill = pillStyle.Render(badge)
		spin := SpinnerGlyph(now, tv.disableSpinner)
		if !tv.disableSpinner {
			midText = " " + pal.Ink(theme.RoleRunning, spin)
		}
		if elapsedLabel != "" {
			if midText != "" {
				midText += " " + pal.Ink(theme.RoleAccent, elapsedLabel)
			} else {
				midText = " " + pal.Ink(theme.RoleAccent, elapsedLabel)
			}
		}
		if activity != "" {
			if midText != "" {
				midText += pal.Ink(theme.RoleQuiet, " · "+activity)
			} else {
				midText = " " + pal.Ink(theme.RoleQuiet, activity)
			}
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
		// Idle shows nothing on the left (never "Stopped" or an IDLE badge).
	}

	type barSegment struct {
		text   string
		action string
	}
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
	} else if sk.detailedTools {
		inlineSegs = append(inlineSegs, barSegment{text: pal.Ink(theme.RoleAccent, "detailed"), action: "detailed"})
	}
	if queuedCount > 0 {
		inlineSegs = append(inlineSegs, barSegment{text: pal.Ink(theme.RoleQuiet, fmt.Sprintf("+%d queued", queuedCount))})
	}
	if diffFiles > 0 {
		diff := pal.Ink(theme.RoleQuiet, fmt.Sprintf("±%d", diffFiles))
		if diffAdded > 0 || diffRemoved > 0 {
			diff += " " + pal.Ink(theme.RoleSuccess, fmt.Sprintf("+%d", diffAdded)) + " " + pal.Ink(theme.RoleError, fmt.Sprintf("-%d", diffRemoved))
		}
		inlineSegs = append(inlineSegs, barSegment{text: diff, action: "diff"})
	} else if sk.diffNeedsTrust {
		inlineSegs = append(inlineSegs, barSegment{text: pal.Ink(theme.RoleWarning, "± needs trust"), action: "trust"})
	}

	var anchorSegs []barSegment
	if layout == LayoutTiny && sk.ctxKnown {
		prefix := ""
		if sk.ctxEst {
			prefix = "~"
		}
		anchorSegs = append(anchorSegs, barSegment{text: st.PillIdle.Render(pal.Ink(ctxRole(sk.ctxPct), fmt.Sprintf("ctx %s%d%%", prefix, sk.ctxPct))), action: "usage"})
	}
	if sk.model != "" {
		anchorSegs = append(anchorSegs, barSegment{text: st.PillMeta.Render(sk.model), action: "model"})
	}

	leftW := text.Width(statePill)
	right := ""
	var keptAnchors []barSegment
	if len(anchorSegs) > 0 {
		budget := max(0, barW-leftW)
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

	midRight := ""
	var keptInline []barSegment
	if len(inlineSegs) > 0 {
		remBudget := max(0, barW-leftW-rw-2)
		used := 0
		for i := len(inlineSegs) - 1; i >= 0; i-- {
			sw := text.Width(inlineSegs[i].text)
			extra := sw
			if len(keptInline) > 0 {
				extra += 2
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
	if right != "" && rw <= barW {
		cursorX := barW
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
		cursorX := barW - rw - 1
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

			}
			cursorX = startX - 2
		}
	}
	rightEdgeX := max(0, barW-rw-text.Width(midRight))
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

	line := renderPillBar(statePill, midText, midRight, right, barW, pal)

	tv.statusCacheKey = sk
	tv.statusCacheLine = line
	tv.statusCacheHits = hits
	tv.statusCacheOK = true
	return line, hits
}

// ComposerCursor returns the terminal hardware cursor aligned with the
// main-column composer textarea inside Band 2 (with Blink enabled).
func (tv *ThreadViewModel) ComposerCursor(store *Store, offsetX, bodyTopY int) *tea.Cursor {
	if !tv.composerFocused {
		return nil
	}
	c := tv.composer.cachedCursorCopy()
	if c == nil {
		return nil
	}
	topPad := 0
	if tv.composerFramed() {
		topPad = 1
	}
	prefixW := mainContentInset + text.Width(tv.composerPrompt(store.IsRunning()))
	qRows := tv.queueRowCount(store, tv.height)
	composerTopY := bodyTopY + max(0, tv.height-tv.composerOuterHeight()-qRows) + topPad
	c.Position.X += offsetX + prefixW
	c.Position.Y += composerTopY
	c.Shape = tea.CursorBlock
	c.Blink = true
	return c
}

func queueModeLabel(mode string) string {
	switch sdk.BusyMode(mode) {
	case sdk.Steer:
		return "steer"
	case sdk.FollowUp:
		return "follow-up"
	default:
		return "input"
	}
}

func queueSignature(store *Store) (int, uint64) {
	if store == nil {
		return 0, 0
	}
	queued, admitted, sending := store.activeQueueParts()
	seen, adm, send := len(queued), len(admitted), len(sending)
	total := seen + adm + send
	if total == 0 {
		return 0, 0
	}
	h := uint64(14695981039346656037)
	h ^= uint64(seen)
	h *= 1099511628211
	h ^= uint64(adm)
	h *= 1099511628211
	h ^= uint64(send)
	h *= 1099511628211
	start := max(0, total-maxQueueRows)
	for i := start; i < total; i++ {
		var item sdk.QueueItem
		var kind byte
		switch {
		case i < seen:
			item = queued[i]
			kind = 'q'
		case i < seen+adm:
			item = admitted[i-seen].item
			kind = 'a'
		default:
			item = sending[i-seen-adm].item
			kind = 's'
		}
		h ^= uint64(kind)
		h *= 1099511628211
		h = fnvMix(h, string(item.SubmissionID))
		h = fnvMix(h, item.Mode)
		h ^= uint64(len(item.Text))
		h *= 1099511628211
		body := item.Text
		if len(body) > 512 {
			body = body[:512]
		}
		h = fnvMix(h, body)
	}
	return total, h
}

func (tv *ThreadViewModel) renderQueueRows(store *Store, pal *theme.Palette, bodyW, limit int) []string {
	if store == nil || limit <= 0 || bodyW <= 0 {
		return nil
	}
	queued, admitted, sending := store.activeQueueParts()
	seen, adm, send := len(queued), len(admitted), len(sending)
	total := seen + adm + send
	if total == 0 {
		return nil
	}
	limit = min(limit, total)
	rows := make([]string, 0, limit)
	inset := mainContentPad
	availW := bodyW - mainContentInset
	if bodyW < 24 {
		inset = " "
		availW = bodyW - 1
	}
	if availW <= 0 {
		blank := text.Spaces(bodyW)
		for range limit {
			rows = append(rows, blank)
		}
		return rows
	}

	start := max(0, total-limit)
	if start > 0 && limit > 1 {
		start++ // Reserve one row for earlier-pending summary without scanning hidden items.
		summary := fmt.Sprintf("… %d earlier pending", start)
		rows = append(rows, text.Fit(inset+pal.Ink(theme.RoleQuiet, text.Truncate(summary, availW)), bodyW))
	}
	for i := start; i < total; i++ {
		var item sdk.QueueItem
		var lead string
		switch {
		case i < seen:
			item = queued[i]
			lead = queueModeLabel(item.Mode) + " queued"
		case i < seen+adm:
			item = admitted[i-seen].item
			lead = queueModeLabel(item.Mode) + " admitted"
		default:
			item = sending[i-seen-adm].item
			lead = "sending " + queueModeLabel(item.Mode)
		}
		if limit == 1 && start > 0 {
			lead += fmt.Sprintf(" (+%d)", start)
		}
		prefix := "↳ " + lead + " · "
		prefixW := text.Width(prefix)
		preview := strings.TrimSpace(text.OneLine(text.Limit(item.Text, 512)))
		if preview == "" {
			preview = "(no text)"
		}
		var line string
		if prefixW >= availW {
			line = inset + pal.Ink(theme.RoleQuiet, text.Truncate("↳ "+lead, availW))
		} else {
			body := text.Truncate(preview, availW-prefixW)
			line = inset + pal.Ink(theme.RoleQuiet, prefix) + pal.Ink(theme.RoleSecondary, body)
		}
		rows = append(rows, text.Fit(line, bodyW))
	}
	return rows
}

func (tv *ThreadViewModel) renderComposerAt(store *Store, pal *theme.Palette, totalW int) []string {
	promptRole := theme.RoleAccent
	if !tv.composerFocused {
		promptRole = theme.RoleQuiet
	}
	promptStr := pal.Ink(promptRole, tv.composerPrompt(store.IsRunning()))
	raw := tv.composer.cachedViewLines()
	cRows := tv.composer.Height()

	if !tv.composerFramed() {
		prefix := mainContentPad + promptStr
		padPrefix := text.Spaces(text.Width(prefix))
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
			out = append(out, text.Fit(p+line, totalW))
		}
		return out
	}

	prefix := strings.Repeat(" ", max(0, mainContentInset-1)) + promptStr
	padPrefix := text.Spaces(text.Width(prefix))

	var themeRev uint64
	if pal != nil {
		themeRev = pal.Revision
	}
	fk := composerFrameCacheKey{width: totalW, focused: tv.composerFocused, themeRev: themeRev}
	if !tv.composerFrameOK || tv.composerFrameKey != fk {
		tv.composerFrameTop = renderRoundedTopBorder("", "", totalW, pal, tv.composerFocused)
		tv.composerFrameBot = renderRoundedBottomBorder("", totalW, pal, tv.composerFocused)
		tv.composerFrameKey = fk
		tv.composerFrameOK = true
	}

	innerW := max(1, totalW-2)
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

// RenderFooterRule renders the faint horizontal separator above the footer bar,
// matching the top header bar treatment.
func (tv *ThreadViewModel) RenderFooterRule(pal *theme.Palette, width int) string {
	return pal.Ink(theme.RoleFaint, strings.Repeat("─", max(0, width)))
}

// RenderFooter renders a standalone contextual hint bar for the active focus.
func (tv *ThreadViewModel) RenderFooter(pal *theme.Palette, focus FocusZone, width int) string {
	tv.SyncTheme(pal)
	var km help.KeyMap = tv.railKeys
	if focus == FocusComposer {
		km = tv.composerKeys
	}
	tv.help.ShowAll = false
	tv.help.SetWidth(max(1, width-2))
	return pal.PaintChrome(text.Fit(" "+tv.help.View(km), width))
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
				parts = append(parts, pal.Ink(theme.RoleSecondary, h.Key)+" "+pal.Ink(theme.RoleQuiet, h.Desc))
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
