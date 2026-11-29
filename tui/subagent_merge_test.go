package tui

import (
	"os"
	"strings"
	"testing"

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

// While the parent's answer waits for its merge, the live row says so.
func TestMergeWaitIsOnTheLiveRow(t *testing.T) {
	m, s := mergeModel(t)
	s.info.Status = x.Running
	s.activeRun = true
	m.subagents.running = 2
	frame := ansi.Strip(assertFrame(t, m))
	if !strings.Contains(frame, "Waiting for 2 subagents") {
		t.Fatalf("the merge wait is not shown:\n%s", frame)
	}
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
