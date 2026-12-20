package v2

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/imgrender"
	"github.com/javiermolinar/hush/tui/internal/markdown"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

const (
	maxComposerBytes = 32 << 10
	stopConfirmSpan  = 2 * time.Second
)

type entryCacheKey struct {
	entryID       sdk.ID
	width         int
	themeRev      uint64
	burstCount    int
	showReasoning bool
	imagesRev     uint64
}

// ThreadViewModel owns the main pane: top header, transcript viewport with
// per-entry render cache, live status rule, textarea composer, and help footer.
type ThreadViewModel struct {
	vp       viewport.Model
	composer textarea.Model
	help     help.Model

	composerKeys ComposerKeys
	railKeys     RailKeys
	helpKeys     HelpKeys

	width      int
	height     int
	vpHeight   int
	headerRows int

	cache           map[entryCacheKey][]string
	cacheThreadID   sdk.ID
	lastCacheWidth  int
	atBottom        bool
	lastRenderedSig string
	lastThemeRev    uint64
	stopArmedAt     time.Time
	composerFocused bool
	showReasoning   bool
	hideImages      bool
	slashCursor     int
	slashDismissed  bool
	stagedImages    []stagedImage
	history         []string
	historyIdx      int
	historyScratch  string
}

type stagedImage struct {
	label string
	img   sdk.Image
}

func NewThreadViewModel(cKeys ComposerKeys, rKeys RailKeys, pal *theme.Palette) ThreadViewModel {
	vp := viewport.New(viewport.WithWidth(80), viewport.WithHeight(16))
	vp.MouseWheelEnabled = true
	vp.MouseWheelDelta = 3
	vp.SoftWrap = false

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
		composer:        ta,
		help:            h,
		composerKeys:    cKeys,
		railKeys:        rKeys,
		helpKeys:        DefaultHelpKeys(),
		cache:           make(map[entryCacheKey][]string),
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
	tv.historyScratch = ""
	tv.resizeInternal()
}

func (tv *ThreadViewModel) recordHistory(prompt string) {
	if prompt == "" {
		return
	}
	if len(tv.history) > 0 && tv.history[len(tv.history)-1] == prompt {
		return
	}
	const maxHistory = 100
	tv.history = append(tv.history, prompt)
	if len(tv.history) > maxHistory {
		tv.history = tv.history[len(tv.history)-maxHistory:]
	}
}

func (tv *ThreadViewModel) recallHistory(delta int) bool {
	if len(tv.history) == 0 {
		return false
	}
	if delta < 0 {
		if tv.historyIdx == -1 {
			tv.historyScratch = tv.composer.Value()
			tv.historyIdx = len(tv.history) - 1
		} else if tv.historyIdx > 0 {
			tv.historyIdx--
		} else {
			return false
		}
		tv.composer.SetValue(tv.history[tv.historyIdx])
		tv.composer.CursorEnd()
		tv.resizeInternal()
		return true
	}
	if tv.historyIdx == -1 {
		return false
	}
	if tv.historyIdx+1 < len(tv.history) {
		tv.historyIdx++
		tv.composer.SetValue(tv.history[tv.historyIdx])
	} else {
		tv.historyIdx = -1
		tv.composer.SetValue(tv.historyScratch)
		tv.historyScratch = ""
	}
	tv.composer.CursorEnd()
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
	if !tv.composerFocused || tv.slashDismissed {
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
	out = append(out, pal.Ink(theme.RoleQuiet, strings.Repeat("─", tv.width)))
	for i := start; i < end; i++ {
		a := matches[i]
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
	return out
}

func (tv *ThreadViewModel) composerPrompt(running bool) string {
	if running {
		return "steer › "
	}
	return "you › "
}

func (tv *ThreadViewModel) composerRows() int {
	maxRows := max(1, min(6, tv.height/4))
	val := tv.composer.Value()
	if val == "" {
		return 1
	}
	lines := strings.Count(val, "\n") + 1
	pw := max(10, tv.composer.Width())
	for line := range strings.SplitSeq(val, "\n") {
		if w := text.Width(line); w > pw {
			lines += w / pw
		}
	}
	return max(1, min(maxRows, lines))
}

func (tv *ThreadViewModel) footerRows() int {
	if tv.composerFocused {
		return 0
	}
	return 2
}

func (tv *ThreadViewModel) resizeInternal() {
	promptW := text.Width("steer › ") + 1
	cw := max(8, tv.width-promptW-1)
	tv.composer.SetWidth(cw)
	cRows := tv.composerRows()
	tv.composer.SetHeight(cRows)

	hRows := max(1, tv.headerRows)
	// Chrome rows: top header (1 or 2) + header rule (1) + live rule (1) + composer (cRows) + optional footer (0 or 2).
	chrome := hRows + 2 + cRows + tv.footerRows()
	vpH := max(0, tv.height-chrome)
	tv.vpHeight = vpH
	tv.vp.SetWidth(tv.width)
	tv.vp.SetHeight(max(1, vpH))
	if tv.atBottom {
		tv.vp.GotoBottom()
	}
}

func (tv *ThreadViewModel) submitComposer(followUp bool) tea.Cmd {
	body := strings.TrimSpace(tv.composer.Value())
	if body == "" && len(tv.stagedImages) == 0 {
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
	if len(images) == 0 && strings.HasPrefix(body, "/") {
		fields := strings.Fields(body)
		rawCmd := fields[0]
		if isSlashCommandToken(rawCmd) {
			cmd := strings.ToLower(rawCmd)
			return func() tea.Msg { return SlashCommandMsg{Command: cmd, Raw: rawCmd} }
		}
	}
	tv.recordHistory(body)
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
		var cmd tea.Cmd
		tv.composer, cmd = tv.composer.Update(m)
		tv.resizeInternal()
		return tv, cmd

	case tea.MouseWheelMsg:
		var cmd tea.Cmd
		tv.vp, cmd = tv.vp.Update(m)
		tv.atBottom = tv.vp.AtBottom()
		return tv, cmd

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
			// Recall older prompt history when on the first line of the composer.
			if tv.composer.Line() == 0 && tv.recallHistory(-1) {
				return tv, nil
			}
		case m.String() == "down":
			// Recall newer prompt history when on the last line of the composer.
			if tv.composer.Line() == tv.composer.LineCount()-1 && tv.recallHistory(1) {
				return tv, nil
			}
		case m.String() == "alt+enter":
			return tv, tv.submitComposer(true)
		case key.Matches(m, tv.composerKeys.Send):
			// Trailing "\" + Enter inserts a newline on terminals without enhanced key reporting.
			if val := tv.composer.Value(); strings.HasSuffix(val, `\`) && !strings.HasSuffix(val, `\\`) {
				tv.composer.SetValue(strings.TrimSuffix(val, `\`) + "\n")
				tv.composer.CursorEnd()
				tv.resizeInternal()
				return tv, nil
			}
			return tv, tv.submitComposer(false)
		}

		tv.stopArmedAt = time.Time{}
		tv.slashDismissed = false
		tv.slashCursor = 0
		var cmd tea.Cmd
		tv.composer, cmd = tv.composer.Update(m)
		tv.resizeInternal()
		return tv, cmd
	}

	if focused {
		var cmd tea.Cmd
		tv.composer, cmd = tv.composer.Update(msg)
		return tv, cmd
	}
	return tv, nil
}

// SyncTranscript refreshes the viewport content only when the active thread,
// width, theme revision, entries, or live streaming payload actually changed.
func (tv *ThreadViewModel) SyncTranscript(store *Store, pal *theme.Palette) {
	tv.SyncTheme(pal)
	if tv.cacheThreadID != store.ActiveThreadID {
		clear(tv.cache)
		tv.cacheThreadID = store.ActiveThreadID
		tv.lastRenderedSig = ""
		tv.atBottom = true
	}

	entries := store.Entries()
	sig := transcriptSignature(store, len(entries), tv.width, pal.Revision, tv.showReasoning)
	if sig == tv.lastRenderedSig {
		return
	}
	tv.lastRenderedSig = sig

	lines := tv.buildTranscriptLines(store, entries, pal)
	tv.vp.SetContent(strings.Join(lines, "\n"))
	if tv.atBottom {
		tv.vp.GotoBottom()
	}
}

func transcriptSignature(store *Store, entryCount, width int, themeRev uint64, showReasoning bool) string {
	var b strings.Builder
	b.WriteString(string(store.ActiveThreadID))
	b.WriteByte('|')
	b.WriteString(strconv.Itoa(entryCount))
	b.WriteByte('|')
	b.WriteString(strconv.Itoa(width))
	b.WriteByte('|')
	b.WriteString(strconv.FormatUint(themeRev, 10))
	if showReasoning {
		b.WriteString("|r1")
	}
	if store.ImagesRev > 0 {
		b.WriteString("|img:")
		b.WriteString(strconv.FormatUint(store.ImagesRev, 10))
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
	name   string
	target string
	failed bool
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
		name:   msg.Name,
		target: extractToolTarget(msg.Name, callArgs),
		failed: failed,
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
			if it.target != "" {
				line += " " + it.target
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

func (tv *ThreadViewModel) buildTranscriptLines(store *Store, entries []sdk.Entry, pal *theme.Palette) []string {
	bodyW := max(10, tv.width-3) // 2-cell left margin + 1 right margin
	if tv.lastCacheWidth != 0 && tv.lastCacheWidth != bodyW {
		// Evict stale-width entries so resizes never grow the cache unboundedly.
		clear(tv.cache)
	}
	tv.lastCacheWidth = bodyW
	md := markdown.Renderer{Palette: pal, Workspace: store.FocusedWorkspaceCWD()}

	if len(entries) == 0 && (store.ActiveState == nil || store.ActiveState.Streaming == nil) {
		wsName := store.ActiveWorkspaceName()
		if wsName == "" {
			wsName = "this workspace"
		}
		return []string{
			"",
			"  " + pal.Ink(theme.RoleQuiet, "Start a conversation in "+wsName+" or press Tab to open the rail."),
		}
	}

	// Group consecutive tool results into collapsed bursts while keeping prose
	// entries individually cached by (entryID, width, themeRev).
	type pendingCall struct {
		args string
		at   uint64
	}
	pending := make(map[string]pendingCall)
	burstByOwner := make(map[sdk.ID]*collapsedBurst)
	hidden := make(map[sdk.ID]bool)
	var curBurst *collapsedBurst
	var pendingThoughts []sdk.ID

	flushStandaloneThoughts := func() {
		// When multiple consecutive thought-only entries appear without a tool
		// burst between them, keep at most one folded "▸ Thought" row.
		if len(pendingThoughts) > 1 {
			for _, id := range pendingThoughts[1:] {
				hidden[id] = true
			}
		}
		pendingThoughts = pendingThoughts[:0]
	}

	for _, e := range entries {
		hasText := false
		hasThought := false
		hasOtherVisible := false
		onlyToolResults := len(e.Messages) > 0
		for _, msg := range e.Messages {
			if msg.Role != "toolResult" {
				onlyToolResults = false
			}
			switch msg.Role {
			case "user":
				flushStandaloneThoughts()
				curBurst = nil
				hasOtherVisible = true
			case "toolResult":
				call := pending[msg.CallID]
				delete(pending, msg.CallID)
				if curBurst == nil {
					curBurst = &collapsedBurst{ownerID: e.ID}
					burstByOwner[e.ID] = curBurst
					// Thoughts leading directly into this tool burst fold into it when collapsed.
					if !tv.showReasoning {
						for _, id := range pendingThoughts {
							hidden[id] = true
						}
					}
					pendingThoughts = pendingThoughts[:0]
				} else {
					hidden[e.ID] = true
				}
				curBurst.add(msg, call.args, call.at)
			case "assistant":
				if msg.StopReason == "aborted" || msg.Error != "" {
					flushStandaloneThoughts()
					curBurst = nil
					hasOtherVisible = true
				}
				for _, blk := range msg.Blocks {
					switch blk.Type {
					case "text":
						if strings.TrimSpace(blk.Text) != "" {
							hasText = true
							flushStandaloneThoughts()
							curBurst = nil
						}
					case "thinking":
						if strings.TrimSpace(blk.Text) != "" {
							hasThought = true
						}
					case "toolCall":
						pending[blk.ID] = pendingCall{args: string(blk.Arguments), at: msg.TimestampMS}
					}
				}
			}
		}
		if onlyToolResults && burstByOwner[e.ID] == nil {
			hidden[e.ID] = true
		}
		isThoughtOnly := hasThought && !hasText && !hasOtherVisible && !onlyToolResults
		if isThoughtOnly && !tv.showReasoning {
			if curBurst != nil {
				// Intermediate thinking inside an ongoing tool burst folds into the burst.
				hidden[e.ID] = true
			} else {
				pendingThoughts = append(pendingThoughts, e.ID)
			}
		}
	}
	if !tv.showReasoning {
		flushStandaloneThoughts()
	}

	var out []string
	appendBlock := func(rows []string) {
		if len(rows) == 0 {
			return
		}
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, rows...)
	}

	for _, e := range entries {
		if hidden[e.ID] {
			continue
		}
		burst := burstByOwner[e.ID]
		burstCount := 0
		if burst != nil {
			burstCount = burst.count
		}
		ck := entryCacheKey{
			entryID:       e.ID,
			width:         bodyW,
			themeRev:      pal.Revision,
			burstCount:    burstCount,
			showReasoning: tv.showReasoning,
			imagesRev:     store.ImagesRev,
		}
		rows, ok := tv.cache[ck]
		if !ok {
			rows = renderEntry(store, e, burst, md, pal, bodyW, tv.showReasoning, tv.hideImages)
			tv.cache[ck] = rows
		}
		appendBlock(rows)
	}

	// Render live streaming content & active tools at the tail (never invalidating cached history).
	if store.ActiveState != nil {
		var stoppedAtMS uint64
		if !store.StoppedAt.IsZero() {
			stoppedAtMS = uint64(store.StoppedAt.UnixMilli())
		}
		if liveRows := renderLiveTail(store.ActiveState, lastEntryAborted(entries), stoppedAtMS, md, pal, bodyW, tv.showReasoning); len(liveRows) > 0 {
			appendBlock(liveRows)
		}
	}

	return out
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

func renderEntry(store *Store, e sdk.Entry, burst *collapsedBurst, md markdown.Renderer, pal *theme.Palette, bodyW int, showReasoning bool, hideImages bool) []string {
	var out []string
	if burst != nil {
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
					out = append(out, "  "+pal.Ink(theme.RoleQuiet, "▾ Thought"))
					rendered := md.Render(strings.Join(thoughtParts, "\n\n"), max(6, bodyW-2), true)
					for _, line := range rendered {
						out = append(out, "    "+pal.Ink(theme.RoleQuiet, line))
					}
				} else if len(textParts) == 0 {
					out = append(out, "  "+pal.Ink(theme.RoleQuiet, "▸ Thought"))
				}
			} else if redactedThoughts > 0 && showReasoning {
				out = append(out, "  "+pal.Ink(theme.RoleQuiet, "▸ Thought (redacted)"))
			}
			if len(textParts) > 0 {
				rendered := md.Render(strings.Join(textParts, "\n\n"), bodyW, false)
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
	return out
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

func renderLiveTail(st *sdk.State, alreadyAborted bool, stoppedAtMS uint64, md markdown.Renderer, pal *theme.Palette, bodyW int, showReasoning bool) []string {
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
			if showReasoning {
				out = append(out, "  "+pal.Ink(theme.RoleQuiet, "▾ Thinking"))
				for _, line := range md.Render(strings.Join(thinking, "\n\n"), max(6, bodyW-2), true) {
					out = append(out, "    "+pal.Ink(theme.RoleQuiet, line))
				}
			} else if len(prose) == 0 {
				preview := text.Truncate(text.OneLine(thinking[len(thinking)-1]), max(4, bodyW-12))
				out = append(out, "  "+pal.Ink(theme.RoleQuiet, "▸ Thinking: "+preview))
			}
		}
		if len(prose) > 0 {
			rendered := md.Render(strings.Join(prose, "\n\n"), bodyW, false)
			for _, line := range rendered {
				out = append(out, "  "+line)
			}
		}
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

// ViewLines renders the main pane as exactly height lines of exact width cells.
func (tv *ThreadViewModel) ViewLines(store *Store, pal *theme.Palette, focus FocusZone, now time.Time, layout LayoutMode) []string {
	tv.composerFocused = focus == FocusComposer
	headerLines := tv.renderHeaderLines(store, pal, layout)
	tv.headerRows = len(headerLines)
	tv.resizeInternal()
	tv.SyncTranscript(store, pal)

	lines := make([]string, 0, tv.height)

	// 1. Top header (wide: 1 row, narrow: 1 or 2-line strip, tiny: 1-line breadcrumb) + rule.
	lines = append(lines, headerLines...)
	lines = append(lines, pal.Ink(theme.RoleQuiet, strings.Repeat("─", tv.width)))

	// 2. Transcript viewport (with optional docked "/" slash completion popup at bottom).
	if tv.vpHeight > 0 {
		vpLines := strings.Split(tv.vp.View(), "\n")
		renderedVP := make([]string, tv.vpHeight)
		for i := range tv.vpHeight {
			line := ""
			if i < len(vpLines) {
				line = vpLines[i]
			}
			renderedVP[i] = text.Fit(line, tv.width)
		}
		if popup := tv.renderSlashPopup(pal, tv.vpHeight); len(popup) > 0 {
			renderedVP = overlayBottom(renderedVP, popup)
		}
		lines = append(lines, renderedVP...)
	}

	// 3. Live status rule above composer.
	lines = append(lines, tv.renderStatusRule(store, pal, now, layout))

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
	return lines[:tv.height]
}

func (tv *ThreadViewModel) renderHeaderLines(store *Store, pal *theme.Palette, layout LayoutMode) []string {
	switch layout {
	case LayoutNarrow:
		return tv.renderNarrowStrip(store, pal)
	case LayoutTiny:
		return []string{tv.renderTinyHeader(store, pal)}
	default:
		return []string{tv.renderWideHeader(store, pal)}
	}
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
	ws := store.ActiveWorkspaceName()
	title := store.ActiveThreadTitle()

	// Line 1: "workspace › thread", attention counts ("⏎1 ◐3 ✓1"), hint "tab ▸ rail".
	railKey := tv.composerKeys.FocusRail.Help().Key
	if railKey == "" {
		railKey = "tab"
	}
	var rightParts []string
	if counts := renderAttentionCountsInline(store, pal); counts != "" {
		rightParts = append(rightParts, counts)
	}
	rightParts = append(rightParts, pal.Ink(theme.RoleQuiet, railKey+" ▸ rail"))
	right := strings.Join(rightParts, "   ") + " "

	crumb := title
	if ws != "" {
		crumb = ws + " › " + title
	}
	leftRoom := max(8, tv.width-text.Width(right)-2)
	line1 := joinLeftRight(" "+pal.Ink(theme.RoleStrong, text.Truncate(crumb, leftRoom)), right, tv.width)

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
	}
	line2 := joinLeftRight(planLeft, agentRight, tv.width)
	return []string{line1, line2}
}

func (tv *ThreadViewModel) renderTinyHeader(store *Store, pal *theme.Palette) string {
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
	return joinLeftRight(" "+pal.Ink(theme.RoleStrong, text.Truncate(crumb, leftRoom)), right, tv.width)
}

func (tv *ThreadViewModel) renderWideHeader(store *Store, pal *theme.Palette) string {
	ws := store.ActiveWorkspaceName()
	title := store.ActiveThreadTitle()
	branch := store.ActiveBranchName()

	// Right side: ctx meter + tokens/spend.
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
	// Give title priority, then workspace, then a bounded branch name so
	// long managed worktree branch names never crush the thread title.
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
	left := " " + pal.Ink(theme.RoleStrong, text.Truncate(title, titleRoom))
	if meta != "" {
		left += pal.Ink(theme.RoleQuiet, meta)
	}
	return joinLeftRight(left, right, tv.width)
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

func (tv *ThreadViewModel) renderStatusRule(store *Store, pal *theme.Palette, now time.Time, layout LayoutMode) string {
	var left string
	switch {
	case !tv.stopArmedAt.IsZero() && now.Sub(tv.stopArmedAt) <= stopConfirmSpan:
		left = " " + pal.Ink(theme.RoleWarning, "Press Esc again to stop")
	case store.IsRunning():
		phase := "Thinking"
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
		elapsed := ""
		if !store.RunStartedAt.IsZero() {
			elapsed = " · " + FormatElapsed(now.Sub(store.RunStartedAt))
		}
		left = " " + pal.Ink(theme.RoleAccent, "●") + " " + pal.Ink(theme.RoleLive, phase+elapsed)
	case store.Notice != "":
		left = " " + pal.Ink(store.NoticeRole, text.OneLine(store.Notice))
	case store.ConnectErr != "":
		left = " " + pal.Ink(theme.RoleError, "Disconnected: "+store.ConnectErr)
	default:
		if input, _, _ := store.AttentionCounts(); input > 0 {
			left = " " + pal.Ink(theme.RoleWarning, fmt.Sprintf("⏎ %d waiting", input)) + " " + pal.Ink(theme.RoleQuiet, "· ctrl+j next")
		}
	}

	var rightParts []string
	if len(tv.stagedImages) > 0 {
		labels := make([]string, len(tv.stagedImages))
		for i, s := range tv.stagedImages {
			labels[i] = "▣ " + s.label
		}
		rightParts = append(rightParts, pal.Ink(theme.RoleAccent, strings.Join(labels, " ")))
	}
	if tv.showReasoning {
		rightParts = append(rightParts, pal.Ink(theme.RoleAccent, "details"))
	}
	if model := store.ActiveModelLabel(); model != "" {
		rightParts = append(rightParts, pal.Ink(theme.RoleQuiet, model))
	}
	if layout != LayoutWide {
		if ctx := store.ContextUsage(); ctx.Known {
			prefix := ""
			if ctx.Estimated {
				prefix = "~"
			}
			rightParts = append(rightParts, pal.Ink(theme.RoleQuiet, fmt.Sprintf("ctx %s%d%%", prefix, ctx.Percent)))
		}
	}
	if layout == LayoutWide {
		if n := store.LiveSubagentCount(); n > 0 {
			rightParts = append(rightParts, pal.Ink(theme.RoleQuiet, fmt.Sprintf("Subagents %d", n)))
		}
	}
	if files, added, removed := store.DiffLineTotals(); files > 0 {
		diff := pal.Ink(theme.RoleQuiet, fmt.Sprintf("± %d files", files))
		if layout != LayoutWide {
			diff = pal.Ink(theme.RoleQuiet, fmt.Sprintf("±%d", files))
		} else if files == 1 {
			diff = pal.Ink(theme.RoleQuiet, "± 1 file")
		}
		if added > 0 || removed > 0 {
			diff += " " + pal.Ink(theme.RoleSuccess, fmt.Sprintf("+%d", added)) + " " + pal.Ink(theme.RoleError, fmt.Sprintf("-%d", removed))
		}
		rightParts = append(rightParts, diff)
	}
	right := ""
	if len(rightParts) > 0 {
		right = strings.Join(rightParts, "  ") + " "
	}

	if left == "" && right == "" {
		return pal.Ink(theme.RoleQuiet, strings.Repeat("─", tv.width))
	}
	if left == "" {
		rw := text.Width(right)
		ruleW := max(0, tv.width-rw-1)
		return pal.Ink(theme.RoleQuiet, strings.Repeat("─", ruleW)) + " " + right
	}
	return joinLeftRightRule(left, right, tv.width, pal)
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
// composer textarea (with Blink enabled), matching hush v1's cursor behavior.
func (tv *ThreadViewModel) ComposerCursor(store *Store, offsetX int) *tea.Cursor {
	if !tv.composerFocused {
		return nil
	}
	c := tv.composer.Cursor()
	if c == nil {
		return nil
	}
	prefixW := text.Width(" " + tv.composerPrompt(store.IsRunning()))
	composerTopY := max(0, tv.height-tv.footerRows()-tv.composer.Height())
	c.Position.X += offsetX + prefixW
	c.Position.Y += composerTopY
	c.Shape = tea.CursorBlock
	c.Blink = true
	return c
}

func (tv *ThreadViewModel) renderComposer(store *Store, pal *theme.Palette) []string {
	prefix := " " + pal.Ink(theme.RoleAccent, tv.composerPrompt(store.IsRunning()))
	padPrefix := text.Spaces(text.Width(prefix))
	raw := strings.Split(tv.composer.View(), "\n")
	cRows := tv.composer.Height()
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

// RenderFooterRule renders the quiet horizontal separator above the footer bar,
// matching the top header bar treatment.
func (tv *ThreadViewModel) RenderFooterRule(pal *theme.Palette, width int) string {
	return pal.Ink(theme.RoleQuiet, strings.Repeat("─", max(0, width)))
}

// RenderFooter renders a single-line contextual hint bar for the active focus
// zone at the given width using bubbles/help.
func (tv *ThreadViewModel) RenderFooter(pal *theme.Palette, focus FocusZone, width int) string {
	tv.SyncTheme(pal)
	var km help.KeyMap = tv.railKeys
	if focus == FocusComposer {
		km = tv.composerKeys
	}
	tv.help.ShowAll = false
	tv.help.SetWidth(max(1, width-2))
	return text.Fit(" "+tv.help.View(km), width)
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
