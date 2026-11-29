package sdk

import (
	"encoding/json"
	"testing"
)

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
