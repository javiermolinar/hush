package tui

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	x "github.com/javiermolinar/hush/tui/extension"
)

// The display text a merge writes: one Hush-authored line per worker.
const mergedResultsText = "Subagent results\nSubagent 11 · ok\nSubagent 12 · failed"

func mergeModel(t *testing.T) (*Model, *threadState) {
	t.Helper()
	m, s := demo(t, Options{Fills: FillOff, ReducedMotion: true})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.menuFeaturesFromBackend |= x.Subagents
	m.subagents = subagentFeed{feedLease: feedLease{owner: m.active}, ready: true, update: sdk.SubagentUpdate{Workers: []sdk.Subagent{
		{ID: "11", Title: "Check the retry path", CWD: "/repo", ReadOnly: true, Status: "ok"},
		{ID: "12", Title: "Check cancellation", CWD: "/repo", ReadOnly: true, Status: "failed"},
	}}}
	return m, s
}

// The merged results are one quiet line per worker with a link to its log,
// and the merge input is a marker, not a user prompt. Neither is an answer.
func TestMergedSubagentResultsAreMarkers(t *testing.T) {
	m, s := mergeModel(t)
	results := entry(10, "assistant", mergedResultsText)
	results.Kind = "hush.subagent.results"
	input := entry(11, "user", subagentMergeInput)
	input.Kind = "pi.user"
	s.merge([]sdk.Entry{results, input})
	if s.lastAnswerID != "2" {
		t.Fatalf("merged results replaced the last answer: %s %q", s.lastAnswerID, s.lastAnswer)
	}
	frame := ansi.Strip(assertFrame(t, m))
	for _, want := range []string{"Subagent results", "Subagent 11 · ok", "Subagent 12 · failed", "Merging subagent results"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("missing %q:\n%s", want, frame)
		}
	}
	for _, unwanted := range []string{subagentMergeInput} {
		if strings.Contains(frame, unwanted) {
			t.Fatalf("the transcript shows model input %q:\n%s", unwanted, frame)
		}
	}
	if got := strings.Count(frame, "open log"); got != 2 {
		t.Fatalf("expected a log link per worker, got %d:\n%s", got, frame)
	}
	if got := strings.Count(frame, "Subagent results"); got != 1 {
		t.Fatalf("expected one heading, got %d:\n%s", got, frame)
	}
	if s.entries["11"].startsTurn() {
		t.Fatal("the merge input continues its run; it does not start a turn")
	}
}

// A user message with other text is not a merge marker.
func TestOrdinaryUserTextIsNotAMergeInput(t *testing.T) {
	e := entry(3, "user", subagentMergeInput+" Please.")
	e.Kind = "pi.user"
	if mergeInput(e) {
		t.Fatal("only the exact merge input is a marker")
	}
}

// While the parent's answer waits for its merge, the live row says so and
// the prompt offers to queue, since Durable queues a message sent then. Until
// the run answers, running subagents don't change either.
func TestMergeWaitIsOnTheLiveRow(t *testing.T) {
	m, s := mergeModel(t)
	s.info.Status = x.Running
	s.activeRun = true
	m.subagents.running = 2
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 24}) // room for every footer hint
	m.editor.set("also check B")
	run := sdk.State{Run: &sdk.Run{TaskID: "900", SubmissionIDs: []sdk.ID{"901"}}}
	frames := map[bool]string{}
	for i, answered := range []bool{false, true} {
		// A tool round, then the final answer and a notice without model messages.
		reply := withStop(entry(10+2*i, "assistant", "Started both."), map[bool]string{false: "toolUse", true: "stop"}[answered])
		s.merge([]sdk.Entry{reply, {ID: sdk.ID(fmt.Sprint(11 + 2*i)), ThreadID: "1", Kind: scheduleNoticeEntry}})
		m.applyActivity(s, run, m.now, nil)
		frames[answered] = ansi.Strip(assertFrame(t, m))
	}
	for answered, wants := range map[bool][]string{
		false: {"Waiting for model", "steer › also check B", "enter steer", "alt+enter follow-up"},
		true:  {"Waiting for 2 subagents", "queue › also check B", "enter queue"},
	} {
		for _, want := range wants {
			if !strings.Contains(frames[answered], want) {
				t.Fatalf("answered=%v: missing %q:\n%s", answered, want, frames[answered])
			}
		}
	}
	for _, unwanted := range []string{"steer ›", "follow-up", "Waiting for model"} {
		if strings.Contains(frames[true], unwanted) {
			t.Fatalf("the merge wait shows %q:\n%s", unwanted, frames[true])
		}
	}
	if strings.Contains(frames[false], "Waiting for 2 subagents") {
		t.Fatalf("a run that has not answered is not waiting to merge:\n%s", frames[false])
	}
}

// At a common pane width, badges do not squeeze the merge wait's label, and
// a message queued during the wait is not called a steer: it waits for the
// merge and starts the next run.
func TestMergeWaitFitsBesideBadges(t *testing.T) {
	m, s := mergeModel(t)
	enableGitDiffFixture(m, s)
	s.info.Status = x.Running
	s.activeRun = true
	m.subagents.running = 1
	s.info.Model, s.info.Thinking = sdk.Model{Provider: "openai-codex", ModelID: "gpt-6.2-sol"}, "max"
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	s.queue = []sdk.QueueItem{{SubmissionID: "902", Mode: string(sdk.Steer), Text: "What did it find?"}}
	run := sdk.State{Run: &sdk.Run{TaskID: "900", SubmissionIDs: []sdk.ID{"901"}}}
	s.merge([]sdk.Entry{withStop(entry(10, "assistant", "Started a reviewer."), "stop")})
	m.applyActivity(s, run, m.now, nil)
	s.activity.since = m.now.Add(-13 * time.Second)
	frame := ansi.Strip(assertFrame(t, m))
	for _, want := range []string{"Waiting for 1 subagent · 13s", "Subagents 2 · 1 running", "↳ input queued · What did it find?"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("missing %q:\n%s", want, frame)
		}
	}
	if strings.Contains(frame, "steer queued") {
		t.Fatalf("a message queued during the merge wait is labeled a steer:\n%s", frame)
	}
	s.merge([]sdk.Entry{entry(11, "user", subagentMergeInput)}) // the merge continues the run
	m.applyActivity(s, run, m.now, nil)
	if frame := ansi.Strip(assertFrame(t, m)); !strings.Contains(frame, "↳ steer queued · What did it find?") {
		t.Fatalf("a steer queued while the run works keeps its label:\n%s", frame)
	}
}

func withStop(e sdk.Entry, reason string) sdk.Entry {
	e.Messages[0].StopReason = reason
	return e
}

// The TUI copies the backend's merge markers; keep them in step.
func TestMergeMarkersMatchTheBackend(t *testing.T) {
	source, err := os.ReadFile("../server/src/subagents.ts")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"` + subagentResultsEntry + `"`, `"` + subagentMergeInput + `"`} {
		if !strings.Contains(string(source), want) {
			t.Fatalf("server/src/subagents.ts does not define %s", want)
		}
	}
}

// An open log link opens that worker's public log.
func TestMergedResultOpensTheWorkerLog(t *testing.T) {
	m, _ := mergeModel(t)
	m.subagents.update.Workers[0].Text = "The retry path is fine."
	budget := maxEffects
	m.invoke(m.route(m.active, ""), x.ActionRef{ID: subagentLogID, Target: "11"}, &budget)
	frame := ansi.Strip(assertFrame(t, m))
	for _, want := range []string{"Subagent log", "The retry path is fine."} {
		if !strings.Contains(frame, want) {
			t.Fatalf("the log did not open, missing %q:\n%s", want, frame)
		}
	}
}
