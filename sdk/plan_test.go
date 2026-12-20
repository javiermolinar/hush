package sdk

import (
	"encoding/json"
	"strings"
	"testing"
)

// plan_report accepts details up to 500 characters, and a blocked step keeps
// its detail as the reason, so plans and runs carrying them stay valid.
func TestPlanReportDetailLimit(t *testing.T) {
	plan := func(reason string) Plan {
		return Plan{ID: "p1", Revision: 1, Title: "Plan", Workspace: "/w", Runs: []PlanActiveRun{},
			Steps: []PlanStep{{ID: "a", Title: "A", Prompt: "Do it.", Status: "blocked", Reason: reason}}}
	}
	if !plan(strings.Repeat("é", 500)).valid() || plan(strings.Repeat("x", 501)).valid() {
		t.Fatal("a blocked reason must allow 500 characters and no more")
	}
	run := func(detail string) PlanRunRecord {
		return PlanRunRecord{ID: "1", Revision: 1, ThreadID: "2", StepIDs: []string{"a"}, State: "finished",
			Outcomes: []PlanOutcome{{StepID: "a", Status: "done", Detail: detail}}}
	}
	if !run(strings.Repeat("語", 500)).valid() || run(strings.Repeat("x", 4*500+1)).valid() {
		t.Fatal("an outcome detail must allow 500 characters in any script")
	}
}

// A delegate names another installed model; the field survives the wire and
// is bounded like the rest of the specification.
func TestPlanDelegateModelField(t *testing.T) {
	var delegate PlanDelegate
	if err := json.Unmarshal([]byte(`{"read_only":true,"model":"Kimi 3.1"}`), &delegate); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if delegate.Model != "Kimi 3.1" || delegate.Writes() {
		t.Fatalf("decoded delegate: %+v", delegate)
	}
	encoded, err := json.Marshal(delegate)
	if err != nil || string(encoded) != `{"read_only":true,"model":"Kimi 3.1"}` {
		t.Fatalf("encode: %s, %v", encoded, err)
	}
	var plan Plan
	plan.Steps = []PlanStep{{ID: "review", Title: "Review", Prompt: "Review it.", Status: "pending",
		Delegate: &PlanDelegate{Model: "Kimi 3.1"}}}
	if !planStepID("review") || len(plan.Steps[0].Delegate.Model) > 255 {
		t.Fatal("the delegate model must stay within the plan text limits")
	}
}
