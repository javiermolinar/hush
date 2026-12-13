package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	x "github.com/javiermolinar/hush/tui/extension"
)

const activityID = "hush/activity"
const expandRowID x.ActionID = activityID + ".expand"
const forkPickerID x.ActionID = "hush/menus.fork"

// Display-only entries written by the removed plan review, plan previews and
// review delegation.
const planReviewEntry = "hush.plan.review"
const planPreviewEntry = "hush.plan.preview"
const workerNoticeEntry = "hush.worker.notice"

// A schedule park notice is display-only: it is not the thread's answer.
const scheduleNoticeEntry = "hush.schedule-notice"

// A merge places its subagents' results as one entry, then continues the run
// with a fixed input. Both match server/src/subagents.ts. Neither is the
// thread's answer or a user prompt.
const subagentResultsEntry = "hush.subagent.results"
const subagentMergeInput = "Your subagents finished, and their results are in the previous message. Continue the task with them."

// mergeInput reports the continuation a merge starts, which Durable stores as
// an ordinary user entry.
func mergeInput(e sdk.Entry) bool {
	if e.Kind != "pi.user" || len(e.Messages) != 1 || e.Messages[0].Role != "user" || len(e.Messages[0].Blocks) != 1 {
		return false
	}
	b := e.Messages[0].Blocks[0]
	return b.Type == "text" && b.Text == subagentMergeInput
}

func activityRegistration() x.Registration {
	return x.Registration{ID: activityID, APIVersion: x.APIVersion, Actions: []x.Action{{
		ID: expandRowID, Title: "Expand activity row", Binding: x.Binding{Leader: "a"},
		Available: func(c x.Context) bool { return c.Thread.ID != "" },
		Run: func(_ x.Context, v x.Invocation) x.Outcome {
			if v.Target == "" {
				return x.Outcome{x.Local{Op: x.ToggleDetails}}
			}
			return x.Outcome{x.Local{Op: x.ToggleActivity, Text: v.Target}}
		},
	}}}
}

// blockRange identifies the expanded children, not the summary or the
// surrounding space. Only the built-in activity projection supplies these.
type blockRange struct{ start, end int }

func (m *Model) activityEntry(ctx x.RenderContext, t *threadState, r *record) (x.Content, []blockRange) {
	var out x.Content
	var cards []blockRange
	gap := x.Block{Lines: []x.Line{nil}}
	e := r.entry
	if (e.Record.Kind == "hush.plan.chat" || e.Record.Kind == "hush.plan.run") && len(e.Record.Messages) == 1 && len(e.Record.Messages[0].Blocks) == 1 {
		return x.Content{planRunTranscript(e.Record.Messages[0].Blocks[0].Text, ctx.Width)}, nil
	}
	if e.Record.Kind == planReviewEntry && len(e.Record.Messages) == 1 && len(e.Record.Messages[0].Blocks) == 1 {
		heading, body, _ := strings.Cut(e.Record.Messages[0].Blocks[0].Text, "\n")
		return x.Content{{Text: heading, Tone: x.Accent}, {Text: body}}, nil
	}
	if e.Record.Kind == scheduleNoticeEntry && len(e.Record.Messages) == 1 && len(e.Record.Messages[0].Blocks) == 1 {
		heading, body, _ := strings.Cut(e.Record.Messages[0].Blocks[0].Text, "\n")
		return x.Content{{Text: heading, Tone: x.Warning}, {Text: body}}, nil
	}
	if e.Record.Kind == subagentResultsEntry && len(e.Record.Messages) == 1 && len(e.Record.Messages[0].Blocks) == 1 {
		return subagentResultContent(e.Record.Messages[0].Blocks[0].Text), nil
	}
	if e.Record.Kind == "pi.compaction" {
		out = append(out, x.Block{Text: "─  context compacted", Tone: x.Muted})
		if !ctx.Expanded {
			return out, nil
		}
	} else if len(e.Record.Messages) == 0 && e.Record.Kind != "model" {
		label := "─  " + e.Record.Kind + " · transcript fork"
		if f := m.options.RestorableEntry; f != nil && f(ctx.Thread.ID, e.Record.ID) {
			label = "─  " + e.Record.Kind + " · file snapshot"
		}
		if m.canHintFork() {
			label += " · esc esc"
		}
		return x.Content{{Text: label, Tone: x.Muted}}, nil
	}
	needsGap, shownThought := false, false
	space := func() {
		if needsGap {
			out = append(out, gap)
			needsGap = false
		}
	}
	for i, msg := range e.Record.Messages {
		if msg.Role == "toolResult" {
			if burst := r.bursts[i]; burst != nil {
				out = append(out, gap)
				start := len(out)
				out = append(out, m.burstContent(ctx, t, burst)...)
				if start+1 < len(out) {
					cards = append(cards, blockRange{start + 1, len(out)})
				}
				needsGap = true
			}
			continue
		}
		needsGap = needsGap || r.afterBurst&(1<<i) != 0
		for _, b := range msg.Blocks {
			switch b.Type {
			case "thinking":
				if strings.TrimSpace(b.Text) == "" {
					continue
				}
				if !shownThought {
					space()
					out = append(out, thoughtSummary(ctx, r))
					shownThought = true
				}
				if !ctx.ReasoningExpanded {
					continue
				}
			case "toolCall":
				continue
			case "text":
				if strings.TrimSpace(b.Text) == "" {
					continue
				}
				space()
			}
			out = append(out, messageBlocks(ctx, msg.Role, []sdk.Block{b})...)
		}
		if msg.Error != "" {
			space()
			out = append(out, x.Block{Text: msg.Error, Tone: x.Danger})
		}
	}
	return out, cards
}

// One line per merged worker: its status, with a link to its log. The display
// text holds only lines Hush writes, `Subagent <id> · <status>`; the logs are
// model input and stay out of the transcript.
func subagentResultContent(text string) x.Content {
	out := x.Content{{Text: "Subagent results", Tone: x.Muted}}
	for _, line := range strings.Split(text, "\n") {
		rest, ok := strings.CutPrefix(line, "Subagent ")
		id, status, found := strings.Cut(rest, " · ")
		if !ok || !found || !sdk.ID(id).Valid() {
			continue
		}
		out = append(out, x.Block{Lines: []x.Line{{{Text: "Subagent " + id, Tone: x.Muted},
			{Text: " · " + oneLine(status), Tone: x.Muted},
			{Text: "  open log", Tone: x.Muted, Action: x.ActionRef{ID: subagentLogID, Target: id}, Hint: "open subagent log"}}}})
	}
	return out
}

func thoughtSummary(ctx x.RenderContext, r *record) x.Block {
	label := "Thought"
	if r.thought > 0 {
		label += " · " + elapsedLabel(r.thought)
	}
	if r.thoughts > 1 {
		label += " · " + nounCount(r.thoughts, "part")
	}
	mark, hint := " ▸", "show reasoning"
	if ctx.ReasoningExpanded {
		mark, hint = " ▾", "hide reasoning"
	}
	label = ansi.Truncate(label, max(0, ctx.Width-stringWidth(mark)), "…") + mark
	return activityRow(activityTarget(x.Line{{Text: label, Tone: x.Muted}}, string(r.entry.Record.ID), hint), "", ctx.Width)
}

// Tab toggles the latest visible thought. In a long expanded block its
// header may already be above the viewport, but the visible block still closes.
func thoughtTarget(t *threadState, line transcriptLine) string {
	r := t.entries[line.anchor.id]
	if r == nil || r.thoughts == 0 {
		return ""
	}
	id := string(line.anchor.id)
	if line.thought {
		return id
	}
	for _, hit := range line.hits {
		if hit.action.ID == expandRowID && hit.action.Target == id {
			return id
		}
	}
	return ""
}

func (m *Model) applyActivity(t *threadState, s sdk.State, now time.Time, newRows []*record) {
	old := t.activity
	v := activityState{thinkAt: old.thinkAt, thought: old.thought}
	if s.Run != nil {
		v.task, v.answered = s.Run.TaskID, t.answeredLast()
	}
	if len(s.Compactions) > 0 {
		v.compacting = true
	}
	if s.Failure != nil && failedRunCause(s.Failure.Reason) != "" {
		v.failure = *s.Failure
	}
	v.compactionFailure = deref(s.CompactionFailure)
	phase, tool, _ := t.toolStatus()
	if phase == liveToolRunning {
		v.intent = t.projected.pending[tool.CallID].intent
	}
	if s.Streaming != nil {
		v.attempt = s.Streaming.Attempt
		intent := ""
		for _, b := range s.Streaming.Blocks {
			if b.Type == "toolCall" && phase == liveToolRunning && b.ID == tool.CallID && v.intent == "" {
				v.intent = intent
			}
			if isReasoning(b) {
				v.thinking = true
			}
			if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
				v.responding = true
				v.thinking = false
				if phase == liveToolRunning && v.intent == "" {
					intent = progressIntent(b.Text)
				}
			}
		}
	}
	sameAttempt := v.task == old.task && v.attempt == old.attempt
	elapsed := old.thought
	if old.thinking && !old.thinkAt.IsZero() && (!v.thinking || !sameAttempt) {
		elapsed = max(0, now.Sub(old.thinkAt))
		v.thinkAt = time.Time{}
	}
	v.thought = elapsed
	if v.thinking && (!old.thinking || !sameAttempt) {
		v.thinkAt = now
		v.thought = 0
	}
	for _, r := range newRows {
		hasThought := false
		for _, msg := range r.entry.Record.Messages {
			for _, b := range msg.Blocks {
				if isReasoning(b) {
					hasThought = true
					break
				}
			}
		}
		if hasThought && elapsed > 0 {
			r.thought = elapsed
			r.cache = blockCache{}
			elapsed = 0
			if !v.thinking {
				v.thought = 0
			}
		}
	}
	if v.task != old.task && !v.thinking {
		v.thought = 0
	}
	for _, tool := range t.tools {
		if tool.Status == "done" {
			continue
		}
		if v.tools == nil {
			v.tools = make(map[string]time.Time, len(t.tools))
		}
		started := old.tools[tool.CallID]
		if started.IsZero() || old.task != v.task {
			started = now
		}
		v.tools[tool.CallID] = started
	}
	t.activity = v
	v.phase, _, _ = t.liveStatus()
	if v.phase != old.phase || v.task != old.task || old.since.IsZero() {
		v.since = now
	} else {
		v.since = old.since
	}
	t.activity = v
}

type activityState struct {
	phase                            livePhase
	since                            time.Time
	task                             sdk.ID
	attempt                          uint64
	thinkAt                          time.Time
	thought                          time.Duration
	compacting, thinking, responding bool
	answered                         bool
	failure, compactionFailure       sdk.Failure
	tools                            map[string]time.Time
	intent                           string
}

// Use an explicit, short progress aside immediately before a tool call, not
// arbitrary prose, private reasoning, or the last line printed by the tool.
func progressIntent(text string) string {
	line := strings.TrimSpace(text)
	line = strings.TrimSpace(line[strings.LastIndexByte(line, '\n')+1:])
	if len(line) < 3 || len(line) > 192 || (line[0] != '*' && line[0] != '_') || line[len(line)-1] != line[0] {
		return ""
	}
	inner := strings.TrimSpace(line[1 : len(line)-1])
	if inner == "" || strings.ContainsRune(inner, rune(line[0])) {
		return ""
	}
	return oneLine(inner)
}

func isReasoning(b sdk.Block) bool {
	return b.Type == "thinking" && b.Text != "" || b.Type == "omitted" && b.Kind == "redactedThinking"
}

// answeredLast reports whether the latest model entry is a final answer.
// Durable appends a final answer in the commit that ends its run, unless hook
// tasks decide whether it stands: in Hush, the subagent merge. A run still
// present after its answer therefore waits for them, and input sent then
// queues behind them instead of steering. Entries without model messages,
// such as notices, don't change the model's turn.
func (t *threadState) answeredLast() bool {
	for i := len(t.ids) - 1; i >= 0; i-- {
		r := t.entries[t.ids[i]]
		if r == nil || len(r.entry.Record.Messages) == 0 {
			continue
		}
		last := r.entry.Record.Messages[len(r.entry.Record.Messages)-1]
		return last.Role == "assistant" && (last.StopReason == "stop" || last.StopReason == "length")
	}
	return false
}

func (t *threadState) waitingForModel() bool {
	a := t.activity
	if a.responding || a.thinking || a.compacting || t.stream.Value.Retry != nil {
		return false
	}
	if t.awaiting == "" && a.task == "" && !t.stream.Present {
		return false
	}
	for _, tool := range t.tools {
		if tool.Status != "done" {
			return false
		}
	}
	return true
}

type livePhase uint8

const (
	liveIdle livePhase = iota
	liveCompacting
	liveRetry
	liveToolRunning
	liveToolParked
	liveToolPending
	liveThinking
	liveSending
	liveStarting
	liveWaiting
	liveResponding
	liveWorking
	// liveAnswered is a run that answered and waits for hook tasks: in
	// Hush, the merge of its subagents. A message sent now queues.
	liveAnswered
	liveFailed
)

func (t *threadState) liveStatus() (livePhase, *x.Tool, int) {
	a := t.activity
	if a.compacting {
		return liveCompacting, nil, 0
	}
	if t.stream.Value.Retry != nil {
		return liveRetry, nil, 0
	}
	if phase, tool, count := t.toolStatus(); phase != liveIdle {
		return phase, tool, count
	} else if count > 0 && !a.thinking && !a.responding {
		return liveWaiting, nil, 0
	}
	switch {
	case a.thinking:
		return liveThinking, nil, 0
	case t.sending && a.task == "" && !t.stream.Present:
		return liveSending, nil, 0
	case t.awaiting != "" && a.task == "" && !t.stream.Present:
		return liveStarting, nil, 0
	case a.responding:
		return liveResponding, nil, 0
	case a.answered:
		return liveAnswered, nil, 0
	case t.waitingForModel():
		return liveWaiting, nil, 0
	case t.visibleFailure().TaskID != "" && !t.activeRun:
		return liveFailed, nil, 0
	case threadBusy(t):
		return liveWorking, nil, 0
	default:
		return liveIdle, nil, 0
	}
}

func (t *threadState) toolStatus() (livePhase, *x.Tool, int) {
	var running, parked, pending *x.Tool
	var outstanding int
	for i := range t.tools {
		tool := &t.tools[i]
		switch tool.Status {
		case "sleeping", "waiting":
			if parked == nil {
				parked = tool
			}
		case "done":
			continue
		case "pending":
			if pending == nil {
				pending = tool
			}
		default:
			if tool.Live && running == nil {
				running = tool
			}
		}
		outstanding++
	}
	switch {
	case running != nil:
		return liveToolRunning, running, outstanding
	case parked != nil:
		return liveToolParked, parked, outstanding
	case pending != nil:
		return liveToolPending, pending, outstanding
	}
	return liveIdle, nil, outstanding
}

func (t *threadState) visibleFailure() sdk.Failure {
	f := t.activity.failure
	if f.TaskID != "" && failedRunCause(f.Reason) != "" && !t.dismissedFailure(f.TaskID) {
		return f
	}
	return t.activity.compactionFailure
}

func (m *Model) liveFailureContent(ctx x.RenderContext, t *threadState) x.Content {
	f := t.visibleFailure()
	issue := t.currentIssue()
	var hints x.Line
	if issue != nil && issue.TaskID == f.TaskID {
		f.Detail = issue.Detail
		if m.connection == x.Connected {
			hints = m.recoveryHints(issueActions(t.info.ID, issue), true)
		}
	} else if t.presentation == nil && (f.Reason == "model_error" || f.Reason == "no_model") && m.menuFeatures().Has(x.Catalog) {
		hints = x.Line{{Text: "/model to switch", Tone: x.Muted, Action: x.ActionRef{ID: modelPickerID}, Hint: "choose a model"}}
	}
	label := runFailureText(f.Reason, f.Detail)
	if f == t.activity.compactionFailure {
		label = "compaction failed"
	}
	row := x.Line{{Text: "✗ ", Tone: x.Danger}, {Text: label}}
	return x.Content{activityRow(fitRunHints(row, hints, ctx.Width), "", ctx.Width)}
}

const thinkingSpinnerStep = 200 * time.Millisecond

func (m *Model) liveActivity(t *threadState, width int, phase livePhase, tool *x.Tool, count int) displayRow {
	if phase == liveIdle || width < 4 {
		return displayRow{}
	}
	if tool != nil || phase == liveFailed {
		ctx := m.renderContext(t, width, 1, true)
		ctx.MaxBytes = 4 << 10
		if t.liveOverride {
			ctx.Expanded = t.liveExpanded
		}
		var content x.Content
		var handled bool
		if tool != nil {
			content, handled = m.toolRenderer(ctx, *tool)
		} else {
			content, handled = m.liveFailureContent(ctx, t), true
		}
		if handled {
			if rows := m.layoutContent(ctx, renderKey{liveSlot: tool != nil}, content); len(rows) > 0 {
				return rows[0]
			}
			return displayRow{}
		}
	}
	a := t.activity
	spinner := [...]string{"◌", "◔", "◑", "◕"}
	label, icon := "", spinner[m.phase]
	attention := false
	since := a.since
	switch phase {
	case liveCompacting:
		label = "Compacting context"
	case liveRetry:
		r := t.stream.Value.Retry
		left := max(0, int64(r.AtMS)-m.now.UnixMilli()+999) / 1000
		label = fmt.Sprintf("Retry %d · %ds", t.stream.Value.Attempt, left)
		icon, attention, since = "⟳", true, time.Time{}
	case liveToolRunning:
		label = a.intent
		if label == "" {
			action := toolActionLabel(*tool)
			if action == "bash" {
				action = "shell command"
			}
			label = "Running " + action
		}
		since = a.tools[tool.CallID]
	case liveToolParked:
		icon, attention, since = "◐", tool.Status != "sleeping", a.tools[tool.CallID]
		label = "Waiting on " + tool.Name
		if tool.Status == "sleeping" {
			label = "Sleeping"
		}
	case liveToolPending:
		label = "Waiting for " + tool.Name
	case liveThinking:
		label, since, icon = "Thinking", a.thinkAt, spinner[0]
		if !m.options.ReducedMotion && !since.IsZero() {
			step := max(0, m.now.Sub(since)) / thinkingSpinnerStep
			icon = spinner[step%time.Duration(len(spinner))]
		}
	case liveSending:
		label, since = "Sending", time.Time{}
	case liveStarting:
		label, since = "Starting", time.Time{}
	case liveWaiting:
		label = "Waiting for model"
	case liveResponding:
		label, since, icon = "Writing answer", time.Time{}, spinner[0]
	case liveWorking:
		label, since, icon = "Working", time.Time{}, spinner[0]
	case liveAnswered:
		label, icon = "Finishing", "◐"
		if f := m.subagents; f.ready && f.owner == m.active && m.threads[m.active] == t && f.running > 0 {
			label = "Waiting for " + nounCount(f.running, "subagent")
		}
	}
	suffix := ""
	if count > 1 {
		suffix = fmt.Sprintf(" · +%d", count-1)
	}
	if elapsed := m.now.Sub(since); !since.IsZero() && elapsed >= time.Second {
		suffix += " · " + elapsedLabel(elapsed)
	}
	if stringWidth(suffix) > width-8 {
		suffix = ""
	}
	room := width - stringWidth(icon+" ") - stringWidth(suffix)
	label = strings.TrimSpace(oneLine(limitText(label, 512)))
	label = ansi.Truncate(label, room, "…")
	if attention {
		return displayRow{text: m.ink(roleWarning, icon) + " " + m.ink(roleLive, label+suffix)}
	}
	return displayRow{text: m.ink(roleLive, icon+" "+label+suffix)}
}

func (m *Model) canHintFork() bool {
	_, bound := m.host.byID[forkPickerID]
	t := m.threads[m.active]
	return bound && m.editor.value() == "" && len(t.attachments) == 0 && !t.attaching && !threadBusy(t) && m.connection == x.Connected
}
