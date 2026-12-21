package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/extension"
	"github.com/javiermolinar/hush/tui/internal/admission"
)

const maxPromptBytes = 32 << 10
const maxPromptHistory = 100

var shellKeys = struct {
	send, followUp, newline, older, newer, up, down, pageUp, pageDown, top, follow, leader, escape, clear, quit, complete key.Binding
}{
	send: binding("enter", "send"), followUp: binding("alt+enter", "follow-up"),
	newline: key.NewBinding(key.WithKeys("shift+enter", "ctrl+j"), key.WithHelp("shift+enter", "newline")),
	older:   binding("up", "history"), newer: binding("down", "history"),
	up: binding("shift+up", "scroll up"), down: binding("shift+down", "scroll down"),
	pageUp: binding("pgup", "page up"), pageDown: binding("pgdown", "page down"),
	top: binding("ctrl+home", "top"), follow: binding("ctrl+end", "to the end"),
	leader: binding("ctrl+x", "leader"), escape: binding("esc", "stop"), clear: binding("ctrl+c", "clear"),
	quit: binding("ctrl+d", "quit"), complete: binding("tab", "complete"),
}

func binding(chord, label string) key.Binding {
	return key.NewBinding(key.WithKeys(chord), key.WithHelp(chord, label))
}
func keyLabel(k key.Binding) string { h := k.Help(); return h.Key + " " + h.Desc }

type promptEditor struct {
	promptDraft
	area         textarea.Model
	revision     uint64
	historyIndex int
	scratch      promptDraft
	memo         *promptLayout

	lines      []promptLine
	tailColumn int // rune index at EOF, matching textarea.Column
	appended   *strings.Builder
	tailDirty  bool // textarea's viewport hasn't seen the append(s)
}

func newPromptArea() textarea.Model {
	t := textarea.New()
	t.Prompt = ""
	t.ShowLineNumbers = false
	t.CharLimit = maxPromptBytes
	t.MaxHeight = 0
	t.SetStyles(textarea.Styles{})
	return t
}

func newPrompt() promptEditor {
	t := newPromptArea()
	t.SetWidth(68)
	t.SetHeight(6)
	return promptEditor{area: t, historyIndex: -1, memo: &promptLayout{}, lines: []promptLine{{}}}
}

func cleanPrompt(value string) string {
	return sanitizePrompt(limitText(value, maxPromptBytes), false)
}

func sanitizePrompt(value string, keepTabs bool) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	value = strings.ReplaceAll(value, "\r", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t':
			if keepTabs {
				return r
			}
			return ' '
		case unicode.IsControl(r):
			return -1
		default:
			return r
		}
	}, value)
}

// value is the editor text, not the expanded input sent to the backend.
func (p *promptEditor) value() string { return p.text }

func (p *promptEditor) set(text string) {
	p.area.SetValue(cleanPrompt(text))
	p.adoptDraft(promptDraft{text: p.area.Value()})
	p.syncViewport()
}

func (p *promptEditor) setDraft(d promptDraft) {
	if p.setDraftAt(d, len(d.text)) {
		return
	}
	// A restored draft can have more logical lines than the textarea can
	// show inline. Fold it instead of truncating it or keeping a prior draft.
	d = pasteDraft(d.expanded(), 1)
	if !p.setDraftAt(d, len(d.text)) {
		p.set("")
	}
}

func (p *promptEditor) setDraftAt(d promptDraft, at int) bool {
	set := func(text string, at int) {
		if at == len(text) {
			p.area.SetValue(text)
			return
		}
		// Inserting the prefix in front of the suffix leaves the caret at
		// the splice without walking every visual row from the end.
		p.area.SetValue(text[at:])
		p.area.MoveToBegin()
		p.area.InsertString(text[:at])
	}
	oldAt := p.cursorByte()
	set(d.text, at)
	if p.area.Value() != d.text {
		set(p.text, oldAt)
		p.syncViewport()
		return false
	}
	p.adoptDraft(d)
	p.syncViewport()
	return true
}

func (p *promptEditor) adoptDraft(d promptDraft) {
	p.indexText(d.text)
	p.pastes, p.lastPaste = d.pastes, d.lastPaste
	p.revision++
}

// Whole-draft operations (paste, history, and Bubbles editing commands) can
// rebuild the index. An ordinary append only changes the last entry.
func (p *promptEditor) indexText(text string) {
	if p.text == text {
		return
	}
	p.text, p.appended = text, nil
	clear(p.lines)
	p.lines = append(p.lines[:0], promptLine{})
	start := 0
	for line := range strings.SplitSeq(text, "\n") {
		start += len(line) + 1
		if start <= len(text) {
			p.lines = append(p.lines, promptLine{start: start})
		} else {
			p.tailColumn = utf8.RuneCountInString(line)
		}
	}
}

func (p *promptEditor) lineText(row int) string {
	end := len(p.text)
	if row+1 < len(p.lines) {
		end = p.lines[row+1].start - 1
	}
	return p.text[p.lines[row].start:end]
}

func (p *promptEditor) atEnd() bool {
	return p.area.Line() == len(p.lines)-1 && p.area.Column() == p.tailColumn
}

// History starts only when there is no more draft in the direction of travel.
func (p *promptEditor) hasVerticalNeighbor(up bool) bool {
	line := p.area.Line()
	if up && line > 0 || !up && line+1 < len(p.lines) {
		return true
	}
	info := p.area.LineInfo()
	if up {
		return info.RowOffset > 0
	}
	return info.RowOffset+1 < info.Height
}

func (p *promptEditor) cursorByte() int {
	if p.atEnd() {
		return len(p.text)
	}
	return p.byteAt(p.area.Line(), p.area.Column())
}

func (p *promptEditor) byteAt(row, col int) int {
	if row >= len(p.lines) {
		return len(p.text)
	}
	line, start := p.lineText(row), p.lines[row].start
	for i := range line {
		if col == 0 {
			return start + i
		}
		col--
	}
	return start + len(line)
}

func (p *promptEditor) replace(start, end int, value string) {
	p.replaceAt(start, end, value, len(value))
}

func (p *promptEditor) replaceAt(start, end int, value string, cursor int) {
	if !byteBoundary(p.text, start) || !byteBoundary(p.text, end) || !byteBoundary(value, cursor) || start > end || p.overlapsPaste(start, end) {
		return
	}
	insert := promptDraft{text: sanitizePrompt(value, false)}
	if p.fits(start, end, insert) {
		p.setDraftAt(p.splice(start, end, insert), start+len(sanitizePrompt(value[:cursor], false)))
	}
}

func (p *promptEditor) resetHistory() { p.historyIndex = -1; p.scratch = promptDraft{} }
func (p *promptEditor) update(msg tea.Msg, multiline bool) tea.Cmd {
	p.memo.rows = nil
	if paste, ok := msg.(tea.PasteMsg); ok {
		text := cleanPrompt(paste.Content)
		if !multiline {
			text = strings.ReplaceAll(text, "\n", " ")
		}
		p.restoreViewport()
		p.area, _ = p.area.Update(tea.PasteMsg{Content: limitText(text, maxPromptBytes-len(p.text))})
		p.indexText(p.area.Value())
		p.revision++
		return nil
	}
	if k, ok := msg.(tea.KeyPressMsg); ok {
		if k.String() == "ctrl+v" { // terminal bracketed paste is handled above
			return nil
		}
		if p.appendKey(k) {
			p.revision++
			return nil
		}
		if len(p.pastes) != 0 {
			return p.updateFoldedKey(k)
		}
	}
	p.restoreViewport()
	var cmd tea.Cmd
	p.area, cmd = p.area.Update(msg)
	if _, ok := msg.(tea.KeyPressMsg); ok {
		text := p.area.Value()
		clean := cleanPrompt(text)
		if !multiline {
			clean = strings.ReplaceAll(clean, "\n", " ")
		}
		if clean != text {
			p.set(clean)
		} else {
			p.indexText(text)
			p.revision++
		}
	}
	return cmd
}

func (p *promptEditor) newline() {
	if len(p.pastes) != 0 {
		p.insertDraft(promptDraft{text: "\n"})
		return
	}
	if len(p.text) >= maxPromptBytes {
		return
	}
	p.restoreViewport()
	p.memo.rows = nil
	p.area, _ = p.area.Update(tea.PasteMsg{Content: "\n"})
	p.indexText(p.area.Value())
	p.revision++
}

// The real-cursor prompt can append without Bubbles laying out the draft.
// Editing elsewhere, selections, and virtual-cursor dialogs keep using Update.
func (p *promptEditor) appendKey(k tea.KeyPressMsg) bool {
	if !p.area.Focused() || p.area.VirtualCursor() || p.area.HasSelection() || p.area.Placeholder != "" ||
		!p.atEnd() || k.Mod&^tea.ModShift != 0 || k.Text == "" || len(k.Text) > maxPromptBytes-len(p.text) || !utf8.ValidString(k.Text) {
		return false
	}
	for _, r := range k.Text {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return false
		}
	}
	if len(p.pastes) != 0 && len(k.Text)+p.expandedBytes() > maxPromptBytes {
		return false
	}
	// The byte check implies the default character limit. Avoid counting
	// the whole draft against it on each append; keep it for other edits.
	limit := p.area.CharLimit
	p.area.CharLimit = 0
	p.area.InsertString(k.Text)
	p.area.CharLimit = limit
	if p.appended == nil {
		p.appended = &strings.Builder{}
		p.appended.Grow(len(p.text) + len(k.Text))
		p.appended.WriteString(p.text)
	}
	p.appended.WriteString(k.Text)
	p.text = p.appended.String()
	p.tailColumn = p.area.Column()
	last := &p.lines[len(p.lines)-1]
	last.depth, last.count = 0, 0
	p.tailDirty = true
	return true
}

func (p *promptEditor) restoreViewport() {
	if p.tailDirty {
		p.syncViewport()
	}
}

// SetValue and SetHeight reposition using Bubble Tea's previous viewport
// content. Refresh it on the loop, after programmatic changes and when
// handing a run of fast appends back to the textarea's editing commands.
func (p *promptEditor) syncViewport() {
	p.memo.rows, p.tailDirty = nil, false
	p.area, _ = p.area.Update(nil)
}

func (m *Model) resizeEditors() tea.Cmd {
	pane := m.pane()
	m.editor.area.SetWidth(pane.editorWidth)
	m.editor.area.SetHeight(pane.editorRows)
	m.editor.syncViewport()
	if m.sheet != nil {
		m.resizeDialogEditor(m.sheet)
	}
	for _, d := range m.overlays {
		m.resizeDialogEditor(d)
		if d.review || d.loadedContext != nil {
			d.output.reflowReview(m.pane().width)
		}
	}
	return nil
}

func (m *Model) updatePrompt(msg tea.Msg) tea.Cmd {
	old, folds := m.editor.value(), len(m.editor.pastes)
	cmd := m.editor.update(msg, true)
	if old != m.editor.value() || folds != len(m.editor.pastes) {
		m.promptChanged()
	}
	return cmd
}

func (m *Model) promptChanged() {
	m.slashHidden = false
	m.slashIndex = 0
	m.editor.resetHistory()
}

func (m *Model) recallHistory(older bool) {
	h := m.threads[m.active].history
	p := &m.editor
	if len(h) == 0 {
		return
	}
	if p.historyIndex < 0 {
		if !older {
			return
		}
		p.scratch = p.promptDraft
		p.historyIndex = len(h)
	}
	if older {
		p.historyIndex = max(0, p.historyIndex-1)
	} else {
		p.historyIndex++
	}
	if p.historyIndex >= len(h) {
		p.setDraft(p.scratch)
		p.resetHistory()
	} else {
		p.setDraft(h[p.historyIndex])
	}
	m.slashHidden = false
}

func (m *Model) promptKey(k tea.KeyPressMsg) tea.Cmd {
	chord := k.String()
	if !key.Matches(k, shellKeys.escape) {
		m.escapeAt, m.stopAt = time.Time{}, time.Time{}
	}
	if m.leader != "" {
		return m.advanceLeader(normalizeChord(chord))
	}
	if key.Matches(k, shellKeys.leader) {
		m.leader = " "
		return nil
	}
	if i, ok := m.host.direct[normalizeChord(chord)]; ok && (chord != "ctrl+[" || m.disambiguated) && (chord != "ctrl+f" || m.editor.value() == "") && m.eligible(m.host.actions[i], m.active) {
		return m.runAction(i, "")
	}
	t := m.threads[m.active]
	if chord == "esc" && !m.stopAt.IsZero() {
		if time.Since(m.stopAt) <= 2*time.Second && threadBusy(t) {
			return m.stopKey() // an advertised confirmation takes priority over suggestions
		}
		m.stopAt = time.Time{}
	}
	if _, files, open := m.fileSuggestions(); open {
		switch chord {
		case "esc":
			m.files.hidden = true
			m.stopFileRequest()
			return nil
		case "up":
			m.files.selected = max(0, m.files.selected-1)
			return nil
		case "down":
			m.files.selected = min(max(0, len(files)-1), m.files.selected+1)
			return nil
		case "tab", "enter":
			if len(files) > 0 {
				return m.replaceFile("")
			}
			if chord == "tab" || m.files.waiting || m.options.Services.Files == nil {
				return nil
			}
		}
	}
	if list := m.slashMatches(); len(list) > 0 {
		switch chord {
		case "up":
			m.slashIndex = max(0, m.slashIndex-1)
			return nil
		case "down":
			m.slashIndex = min(len(list)-1, m.slashIndex+1)
			return nil
		}
	}
	if m.planPeek != "" || m.frame.planStrip != "" && (chord == "up" || chord == "enter") {
		if handled, cmd := m.planStripKey(t, chord); handled {
			return cmd
		}
	}
	switch {
	case key.Matches(k, shellKeys.send):
		if len(m.editor.pastes) != 0 {
			return m.sendPrompt(sdk.Steer)
		}
		text := m.editor.value()
		if paneSlashWithSeparator(text) || text == "/pane" && !m.options.paneCommandsAvailable() {
			return m.sendPrompt(sdk.Steer)
		}
		if strings.HasPrefix(text, "/"+skillSlashPrefix) && (m.menuFeatures().Has(extension.Skills) || t.stagedSkill.token != "") {
			if m.nativeSkills && t.stagedSkill.token == "" {
				if list := m.slashMatches(); len(list) > 0 {
					return m.runSlash(list[min(m.slashIndex, len(list)-1)])
				}
			}
			return m.sendPrompt(sdk.Steer)
		}
		if strings.HasPrefix(text, "/") && !strings.Contains(text, "\n") {
			name, args, _ := slashParts(text)
			// A second slash in the first word denotes a path, not a command.
			if !strings.ContainsRune(name, '/') {
				if list := m.slashMatches(); len(list) > 0 {
					return m.runSlash(list[min(m.slashIndex, len(list)-1)])
				}
				if i, ok := m.host.slash[name]; ok {
					if !m.eligible(m.host.actions[i], m.active) {
						return m.notify(m.active, "Command unavailable", extension.Warning)
					}
					return m.runSlashWithArgs(m.host.actions[i], args)
				}
				return m.notify(m.active, "Unknown slash command", extension.Warning)
			}
		}
		if m.editor.value() == "" && len(t.attachments) == 0 && !t.attaching && m.currentFrame() && m.frame.openActivity != "" {
			b := maxEffects
			return m.invoke(m.route(m.active, coreID), extension.ActionRef{ID: expandRowID, Target: m.frame.openActivity}, &b)
		}
		return m.sendPrompt(sdk.Steer)
	case key.Matches(k, shellKeys.followUp):
		return m.sendPrompt(sdk.FollowUp)
	case key.Matches(k, shellKeys.newline):
		m.editor.newline()
		m.editor.resetHistory()
		m.slashHidden = false
	case key.Matches(k, shellKeys.older, shellKeys.newer):
		up := key.Matches(k, shellKeys.older)
		if m.editor.hasVerticalNeighbor(up) {
			return m.updatePrompt(k)
		}
		m.recallHistory(up)
	case key.Matches(k, shellKeys.up):
		return m.scroll(-1)
	case key.Matches(k, shellKeys.down):
		return m.scroll(1)
	case key.Matches(k, shellKeys.pageUp):
		return m.scroll(-max(1, m.frame.transcriptHeight-1))
	case key.Matches(k, shellKeys.pageDown):
		return m.scroll(max(1, m.frame.transcriptHeight-1))
	case key.Matches(k, shellKeys.top):
		if m.canScrollTranscript() && (t.intro != nil || len(t.ids) > 0 || t.stream.Present) {
			t.following = false
			anchor := t.idAt(t.firstBlock())
			if anchor == "" && len(t.ids) > 0 {
				anchor = t.ids[0]
			}
			t.anchor = rowAnchor{anchor, 0}
			return m.maybeOlder(true)
		}
	case key.Matches(k, shellKeys.follow):
		if m.canScrollTranscript() {
			t.following = true
		}
	case key.Matches(k, shellKeys.escape):
		if len(m.slashMatches()) > 0 {
			m.slashHidden = true
			return nil
		}
		if !threadBusy(t) && m.canHintFork() && !t.sending && !t.aborting {
			now := time.Now()
			if !m.escapeAt.IsZero() && now.Sub(m.escapeAt) <= 450*time.Millisecond {
				m.escapeAt = time.Time{}
				return m.runAction(m.host.byID[forkPickerID], "")
			}
			m.escapeAt = now
			return nil
		}
		return m.stopKey()
	case key.Matches(k, shellKeys.clear):
		if t.attaching {
			return m.notify(m.active, "Wait for the pending attachment", extension.Warning)
		}
		if m.editor.value() != "" || len(t.attachments) != 0 {
			t.attachments = nil
			m.editor.set("")
			m.editor.resetHistory()
		} else {
			m.quitting = true
			return tea.Quit
		}
	case key.Matches(k, shellKeys.quit) && m.editor.value() == "" && len(t.attachments) == 0 && !t.attaching:
		m.quitting = true
		return tea.Quit
	case key.Matches(k, shellKeys.complete):
		if m.completeSlash() {
			return nil
		}
		if id := m.adjacentTab(1); id.Valid() {
			return m.switchThread(id)
		}
		// With no other open tab, keep the empty-prompt thought shortcut.
		if m.editor.value() == "" && len(t.attachments) == 0 && !t.attaching && m.currentFrame() && m.frame.toggleThought != "" {
			b := maxEffects
			return m.invoke(m.route(m.active, coreID), extension.ActionRef{ID: expandRowID, Target: m.frame.toggleThought}, &b)
		}
	case len(m.editor.pastes) != 0 && key.Matches(k, m.editor.area.KeyMap.CopySelection):
		if start, end, ok := m.editor.selectionBytes(); ok {
			start, end = m.editor.coverPastes(start, end)
			budget := maxEffects
			return m.copyText(m.route(m.active, coreID), m.editor.expandedRange(start, end), &budget)
		}
	case chord == "?" && m.editor.value() == "":
		if i, ok := m.host.byID[paletteID]; ok {
			return m.runAction(i, "")
		}
	default:
		return m.updatePrompt(k)
	}
	return nil
}

func (m *Model) runAction(i int, args string) tea.Cmd {
	budget := maxEffects
	return m.invoke(m.route(m.active, ""), extension.ActionRef{ID: m.host.actions[i].action.ID, Args: args}, &budget)
}

func slashParts(text string) (name, args string, start int) {
	at := strings.IndexAny(text, " \t")
	if at < 0 {
		return strings.TrimPrefix(text, "/"), "", len(text)
	}
	start = at
	for start < len(text) && (text[start] == ' ' || text[start] == '\t') {
		start++
	}
	return text[1:at], text[start:], start
}

func (m *Model) slashMatches() []registeredAction {
	text := m.editor.value()
	if len(m.editor.pastes) != 0 || m.slashHidden || !strings.HasPrefix(text, "/") || strings.ContainsAny(text[1:], " \t\n/") {
		return nil
	}
	query := strings.ToLower(text[1:])
	if name, qualified := strings.CutPrefix(query, skillSlashPrefix); qualified {
		prefixes, others := m.skillSlashMatches(name, true)
		return append(prefixes, others...)
	}

	var out, fuzzy []registeredAction
	if i, ok := m.host.slash[query]; ok {
		a := m.host.actions[i]
		if !m.eligible(a, m.active) {
			// An unavailable exact command must not select another action.
			return nil
		}
		out = append(out, a)
	}
	for _, i := range m.host.slashOrder {
		a := m.host.actions[i]
		name := a.action.Slash.Name
		prefix := strings.HasPrefix(name, query)
		if name == query || (!prefix && !fuzzyMatch(name, query)) || !m.eligible(a, m.active) {
			continue
		}
		if prefix {
			out = append(out, a)
		} else {
			fuzzy = append(fuzzy, a)
		}
	}
	skillPrefixes, skillOthers := m.skillSlashMatches(query, false)
	if query == "" {
		out = slices.Insert(out, min(3, len(out)), skillPrefixes...)
		if m.editor.atEnd() && m.pathRootsAvailable() {
			// Make browsing visible without changing the default command.
			out = slices.Insert(out, min(1, len(out)), browsePathsAction)
		}
		return out
	}
	out = append(out, skillPrefixes...)
	out = append(out, fuzzy...)
	return append(out, skillOthers...)
}

func (m *Model) runSlash(a registeredAction) tea.Cmd {
	return m.runSlashWithArgs(a, "")
}

func (m *Model) runSlashWithArgs(a registeredAction, args string) tea.Cmd {
	if a.action.ID == browsePathsID {
		m.openPathRoots()
		return nil
	}
	if a.action.ID == stageSkillID {
		m.stageSkill(a.skill)
		return nil
	}
	m.editor.set("")
	m.slashIndex = 0
	return m.runAction(m.host.byID[a.action.ID], args)
}

func (m *Model) slashCompleter() func(extension.Context, extension.CompletionRequest) []extension.Completion {
	text := m.editor.value()
	if len(m.editor.pastes) != 0 || !strings.HasPrefix(text, "/") || strings.Contains(text, "\n") {
		return nil
	}
	name, _, start := slashParts(text)
	if start == len(text) && !strings.HasSuffix(text, " ") || m.editor.cursorByte() < start {
		return nil
	}
	i, ok := m.host.slash[name]
	if !ok || !m.eligible(m.host.actions[i], m.active) {
		return nil
	}
	return m.host.actions[i].action.Slash.Complete
}

// Convert only declared shell bindings into the key events shared with the editor.
func paletteShellKey(chord string) tea.KeyPressMsg {
	var k tea.KeyPressMsg
	for _, mod := range []struct {
		name string
		mask tea.KeyMod
	}{{"ctrl+", tea.ModCtrl}, {"alt+", tea.ModAlt}, {"shift+", tea.ModShift}} {
		if rest, ok := strings.CutPrefix(chord, mod.name); ok {
			chord, k.Mod = rest, k.Mod|mod.mask
		}
	}
	switch chord {
	case "enter":
		k.Code = tea.KeyEnter
	case "tab":
		k.Code = tea.KeyTab
	case "up":
		k.Code = tea.KeyUp
	case "down":
		k.Code = tea.KeyDown
	case "pgup":
		k.Code = tea.KeyPgUp
	case "pgdown":
		k.Code = tea.KeyPgDown
	case "home":
		k.Code = tea.KeyHome
	case "end":
		k.Code = tea.KeyEnd
	default:
		k.Code, _ = utf8.DecodeRuneInString(chord)
	}
	return k
}

func byteBoundary(s string, i int) bool {
	return i >= 0 && i <= len(s) && (i == len(s) || utf8.RuneStart(s[i]))
}

// completeSlash reports whether a command name or argument completer owns Tab.
func (m *Model) completeSlash() bool {
	text := m.editor.value()
	if !strings.HasPrefix(text, "/") || strings.Contains(text, "\n") {
		return false
	}
	if list := m.slashMatches(); len(list) > 0 {
		a := list[min(m.slashIndex, len(list)-1)]
		switch a.action.ID {
		case browsePathsID:
			m.openPathRoots()
		case stageSkillID:
			m.stageSkill(a.skill)
		default:
			m.editor.set("/" + a.action.Slash.Name + " ")
		}
		m.slashIndex = 0
		return true
	}
	_, args, start := slashParts(text)
	complete := m.slashCompleter()
	if complete == nil {
		return false
	}
	cursor := m.editor.cursorByte()
	for j, item := range complete(m.contextFor(m.active), extension.CompletionRequest{Args: args, Cursor: cursor - start, Limit: 20}) {
		if j >= 20 {
			break
		}
		e := item.Replace
		if e.Start <= e.End && byteBoundary(args, e.Start) && byteBoundary(args, e.End) && utf8.ValidString(e.Text) && !strings.ContainsAny(e.Text, "\r\n") && len(text)-(e.End-e.Start)+len(e.Text) <= maxPromptBytes {
			m.editor.replace(start+e.Start, start+e.End, e.Text)
			break
		}
	}
	return true
}

type sendResult struct {
	id      sdk.ID
	key     string
	receipt sdk.Receipt
}

type localInput struct {
	id     sdk.ID
	text   string
	images []draftImage
	skill  stagedSkill
}

// promptSubmission is V1's immutable shell payload. The shared ledger does not
// interpret drafts, attachments, skills, or client environment facts.
type promptSubmission struct {
	draft       promptDraft
	input       localInput
	intent      sdk.BusyMode // explicit user intent used to identify retries
	mode        sdk.BusyMode // original effective mode used for Submit and queue previews
	environment sdk.ClientEnvironment
}

func samePromptSubmission(a, b promptSubmission) bool {
	if a.input.text != b.input.text || a.intent != b.intent || a.input.skill.token != b.input.skill.token || a.environment != b.environment || len(a.input.images) != len(b.input.images) {
		return false
	}
	for i := range a.input.images {
		aa, bb := a.input.images[i].image, b.input.images[i].image
		if aa.MIMEType != bb.MIMEType || !bytes.Equal(aa.Data, bb.Data) {
			return false
		}
	}
	return true
}

func localStopInputs(receipts []admission.Receipt[promptSubmission]) []localInput {
	inputs := make([]localInput, len(receipts))
	for i, receipt := range receipts {
		inputs[i] = receipt.Payload.input
		inputs[i].id = receipt.SubmissionID
	}
	return inputs
}

type admissionExpired struct {
	owner, submission sdk.ID
	life              uint64
}

func (t *threadState) hasSubmission(id sdk.ID) bool {
	if slices.Contains(t.runInputs, id) {
		return true
	}
	return slices.ContainsFunc(t.queue, func(item sdk.QueueItem) bool { return item.SubmissionID == id })
}

func (m *Model) sendPrompt(mode sdk.BusyMode) tea.Cmd {
	draft := m.editor.promptDraft
	text := draft.expanded()
	r := m.route(m.active, coreID)
	t := m.threads[r.owner]
	if text == "/pane" || paneSlashWithSeparator(text) {
		if !m.options.PaneCommands || !sdk.PaneLaunchPrompt(text) && !m.options.paneCommandsAvailable() {
			return m.notifyRoute(r, "Command panes are unavailable in this terminal", extension.Warning)
		}
		if !sdk.PaneLaunchPrompt(text) {
			return m.notifyRoute(r, "Describe what to run in the pane", extension.Warning)
		}
	}
	if t.attaching {
		return m.notifyRoute(r, "Wait for the pending attachment", extension.Warning)
	}
	if strings.TrimSpace(text) == "" && len(t.attachments) == 0 {
		return nil
	}
	if t.sending || t.aborting {
		return m.notifyRoute(r, "Wait for the pending request", extension.Warning)
	}
	intent := mode
	if mode == sdk.Steer && !threadBusy(t) {
		mode = sdk.RejectBusy
	}
	backend, options, environment := m.backend, m.options.NewThread, m.options.ClientEnvironment
	skill := t.stagedSkill
	if skill.name != skillOf(text) {
		skill = stagedSkill{}
	}
	sent := t.attachments
	p := m.submissions.Remember(admission.Candidate[promptSubmission]{
		Key: submissionKey(), OriginID: r.owner, ThreadID: r.owner,
		Payload: promptSubmission{
			draft: draft, input: localInput{text: text, images: sent, skill: skill}, intent: intent, mode: mode, environment: environment,
		},
	}, samePromptSubmission)
	if p == nil {
		return m.notifyRoute(r, "Could not allocate a unique submission request", extension.Warning)
	}
	snapshot, ok := m.submissions.Begin(p.Key)
	if !ok {
		return m.notifyRoute(r, "Wait for the pending request", extension.Warning)
	}
	// An identical retry uses the original immutable payload and request key.
	draft, mode, environment = snapshot.Payload.draft, snapshot.Payload.mode, snapshot.Payload.environment
	text, skill, sent = snapshot.Payload.input.text, snapshot.Payload.input.skill, snapshot.Payload.input.images
	requestKey := snapshot.Key
	model, thinking := t.info.Model, t.info.Thinking
	before := t.info.LastEntryID
	m.freezeIntro(t)
	t.sending = true
	var pendingInput sdk.QueueItem
	if mode == sdk.Steer || mode == sdk.FollowUp {
		pendingInput = sdk.QueueItem{Mode: string(mode), Text: text}
		t.sendingInput = pendingInput
	}
	t.attachments = nil
	var images []sdk.Image
	for _, item := range sent {
		images = append(images, item.image)
	}
	m.editor.set("")
	m.editor.resetHistory()
	m.slashHidden = false
	budget := maxEffects
	return m.startWork(r, func(ctx context.Context) (any, error) {
		out := sendResult{id: r.owner}
		if out.id == "" {
			if sdk.PaneLaunchPrompt(text) {
				if host, ok := backend.(interface {
					CheckPaneCommand(context.Context) error
				}); ok {
					if err := host.CheckPaneCommand(ctx); err != nil {
						return out, err
					}
				}
			}
			id, err := createDraftThread(ctx, backend, options, model, thinking)
			if err != nil {
				return out, err
			}
			out.id = id
		}
		if err := ctx.Err(); err != nil {
			return out, err
		}
		var err error
		out.key = requestKey
		out.receipt, err = backend.Submit(ctx, sdk.Input{
			ThreadID: out.id, RequestID: out.key, Text: text, WhenBusy: mode, Images: images, Environment: environment, SkillToken: skill.token,
			PaneControl: true,
		})
		if err == nil && !out.receipt.SubmissionID.Valid() {
			err = &sdk.TransportError{Err: sdk.ErrProtocol, Indeterminate: true}
		}
		return out, err
	}, func(v any, err error, _ *int) tea.Cmd {
		t.sending = false
		t.sendingInput = sdk.QueueItem{}
		out, _ := v.(sendResult)
		admissionTarget := out.id
		if admissionTarget == "" {
			admissionTarget = r.owner
		}
		kind := admission.DefiniteFailure
		switch {
		case err == nil:
			kind = admission.Admitted
		case isIndeterminate(err):
			kind = admission.IndeterminateFailure
		}
		settled, ok := m.submissions.Settle(requestKey, admissionTarget, admission.Result{
			Kind: kind, SubmissionID: out.receipt.SubmissionID, StopCandidate: mode != sdk.RejectBusy,
		})
		if !ok {
			return nil
		}
		target := r.owner
		var attach tea.Cmd
		show := m.foreground(r)
		if r.owner == "" && out.id.Valid() {
			target = out.id
			dst := m.prepareDraftThread(target, model, thinking)
			if show {
				if dst.draft.text == "" {
					dst.draft = m.editor.promptDraft
					m.editor.set("")
				}
				attach = m.switchThread(target)
			}
		}
		dst := m.threads[target]
		if err == nil && settled.Evicted {
			dst.stopEvicted = true
		}
		if text != "" && err == nil {
			if len(dst.history) == maxPromptHistory {
				copy(dst.history, dst.history[1:])
				dst.history = dst.history[:maxPromptHistory-1]
			}
			dst.history = append(dst.history, draft)
		}
		if err != nil {
			note := err.Error()
			uncertain := isIndeterminate(err)
			if !uncertain || out.key == "" {
				restored := m.restoreDraft(target, draft)
				if skill.token != "" && restored {
					dst.stagedSkill = skill
				}
				dst.addImages(sent)
				if uncertain {
					note = "Thread creation unconfirmed; prompt not sent. Check /threads before retrying."
				}
				if !restored {
					note += "; prompt no longer fits in the draft"
				}
			} else {
				note = "Input admission unconfirmed; not restored or replayed (request " + out.key + ")"
				dst.status[coreID+":admission"] = extension.SetStatus{Text: note, Tone: extension.Warning}
			}
			if show {
				return tea.Batch(attach, m.notify(target, note, extension.Danger))
			}
		}
		// The reply can beat the watch. Bridge the idle-to-run transition or
		// show that a steer/follow-up was admitted, not necessarily queued.
		if id := out.receipt.SubmissionID; err == nil && id.Valid() && !dst.hasSubmission(id) {
			starting := dst.info.LastEntryID == before && !threadBusy(dst)
			if starting {
				dst.awaiting = id
			}
			var probe tea.Cmd
			if pendingInput.Mode != "" {
				pendingInput.SubmissionID = id
				dst.rememberAdmission(pendingInput)
				probe = m.probeQueuePlacement(target, id, dst.life)
			}
			if starting || pendingInput.Mode != "" {
				msg := admissionExpired{target, id, dst.life}
				return tea.Batch(attach, probe, tea.Tick(5*time.Second, func(time.Time) tea.Msg { return msg }))
			}
		}
		return attach
	}, &budget)
}

func (m *Model) restoreText(id sdk.ID, text string) bool {
	return m.restoreDraft(id, pasteDraft(sanitizePrompt(text, true), 1))
}

func (m *Model) restoreDraft(id sdk.ID, insert promptDraft) bool {
	if insert.text == "" {
		return true
	}
	t := m.threads[id]
	draft := t.draft
	if id == m.active {
		draft = m.editor.promptDraft
	}
	if draft.text != "" {
		if len(draft.pastes) != 0 && len(insert.pastes) != 0 {
			// The restored and current drafts may have used the same numbers.
			insert = pasteDraft(insert.expanded(), draft.lastPaste+1)
		}
		insert.text += "\n"
	}
	if draft.expandedBytes()+insert.expandedBytes() > maxPromptBytes {
		return false
	}
	next := draft.splice(0, 0, insert)
	if len(next.text) > maxPromptBytes {
		next = pasteDraft(next.expanded(), 1)
	}
	if id == m.active {
		m.editor.setDraft(next)
		m.promptChanged()
	} else {
		t.draft = next
	}
	return true
}

type stopBackend interface {
	Stop(context.Context, sdk.ID, []sdk.ID) (sdk.StopResult, error)
}

type stopResult struct {
	sdk.StopResult
	legacy bool
}

func (m *Model) stopKey() tea.Cmd {
	t := m.threads[m.active]
	if !threadBusy(t) || t.aborting || t.sending {
		m.stopAt = time.Time{}
		return nil
	}
	now := time.Now()
	if m.stopAt.IsZero() || now.Sub(m.stopAt) > 2*time.Second {
		m.stopAt = now
		return m.notify(m.active, "Esc again to stop", extension.Warning)
	}
	m.stopAt = time.Time{}
	if len(m.pending) >= maxPending {
		return m.notify(m.active, "Too many pending requests; stop not sent", extension.Warning)
	}
	r := m.route(m.active, coreID)
	t.aborting = true
	snapshot, evicted, backend := m.submissions.SnapshotStop(r.owner), t.stopEvicted, m.backend
	ids := snapshot.IDs()
	budget := maxEffects
	return m.startWork(r, func(ctx context.Context) (any, error) {
		call, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if native, ok := backend.(stopBackend); ok {
			result, err := native.Stop(call, r.owner, ids)
			var unsupported *sdk.ServerError
			if !errors.As(err, &unsupported) || unsupported.Code != "unsupported_capability" || unsupported.Capability != "nativeStop" {
				return stopResult{StopResult: result}, err
			}
		}
		err := backend.Abort(call, r.owner)
		return stopResult{StopResult: sdk.StopResult{Stopped: err == nil}, legacy: true}, err
	}, func(v any, err error, _ *int) tea.Cmd {
		t.aborting = false
		out, _ := v.(stopResult)
		settled := m.submissions.SettleStop(snapshot, out.StopResult, err == nil)
		if err == nil {
			t.stopEvicted = false
		} else {
			// Preserve V1's diagnostic without treating a failed Stop as evidence.
			settled.Unknown = snapshot.Receipts
		}
		return m.finishStop(r, localStopInputs(settled.Withdrawn), localStopInputs(settled.Unknown), evicted, out, err)
	}, &budget)
}

func (m *Model) finishStop(r ownerRoute, withdrawn, unverified []localInput, evicted bool, out stopResult, err error) tea.Cmd {
	t := m.threads[r.owner]
	current := t.draft
	if r.owner == m.active {
		current = m.editor.promptDraft
	}
	left := maxPromptBytes - current.expandedBytes()
	var texts, unknown []string
	for _, input := range unverified {
		unknown = append(unknown, "#"+string(input.id))
	}
	var firstSkill stagedSkill
	restored, tooLarge := 0, 0
	for _, input := range withdrawn {
		cost := len(input.text)
		if cost != 0 && (current.text != "" || len(texts) != 0) {
			cost++
		}
		if cost > left || !t.restoreInputImages(input.images) {
			tooLarge++
			continue
		}
		if input.text != "" {
			if len(texts) == 0 {
				firstSkill = input.skill
			}
			texts = append(texts, input.text)
			left -= cost
		}
		restored++
	}
	m.restoreText(r.owner, strings.Join(texts, "\n"))
	if len(texts) != 0 {
		t.stagedSkill = firstSkill
	}
	message, tone := "Stopped", extension.Good
	if err != nil || !out.Stopped {
		message, tone = "Stop not confirmed", extension.Warning
	}
	if err != nil && !isIndeterminate(err) {
		message += ": " + err.Error()
	}
	if restored != 0 {
		message += fmt.Sprintf("; restored %d withdrawn input(s)", restored)
	}
	if out.legacy {
		message += "; host cannot verify withdrawals, none restored"
		if len(unknown) != 0 {
			message += ": " + strings.Join(unknown, ", ")
		}
		tone = extension.Warning
	} else if len(unknown) != 0 {
		message += "; unverified inputs not restored: " + strings.Join(unknown, ", ")
		tone = extension.Warning
	}
	if evicted {
		message += "; older receipts not checked"
		tone = extension.Warning
	}
	if tooLarge != 0 {
		message += fmt.Sprintf("; %d withdrawn input(s) did not fit in the draft", tooLarge)
		tone = extension.Warning
	}
	delete(t.status, coreID+":stop")
	if tone == extension.Warning {
		t.status[coreID+":stop"] = extension.SetStatus{Text: message, Tone: tone}
	}
	return m.notifyRoute(r, message, tone)
}

func (t *threadState) restoreInputImages(images []draftImage) bool {
	if len(images) == 0 {
		return true
	}
	before := slices.Clone(t.attachments)
	if t.addImages(images) {
		return true
	}
	t.attachments = before
	return false
}
