package admission_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/admission"
)

type payload struct {
	text  string
	token int
}

func same(a, b payload) bool { return a == b }

func candidate(key string, thread sdk.ID, text string) admission.Candidate[payload] {
	return admission.Candidate[payload]{Key: key, OriginID: thread, ThreadID: thread, Payload: payload{text: text}}
}

func begin(t *testing.T, ledger *admission.Ledger[payload], key string) {
	t.Helper()
	if _, ok := ledger.Begin(key); !ok {
		t.Fatalf("Begin(%q) failed", key)
	}
}

func admit(t *testing.T, ledger *admission.Ledger[payload], key string, thread sdk.ID, id sdk.ID) admission.Settlement[payload] {
	t.Helper()
	begin(t, ledger, key)
	settled, ok := ledger.Settle(key, thread, admission.Result{Kind: admission.Admitted, SubmissionID: id, StopCandidate: true})
	if !ok || settled.Receipt.SubmissionID != id {
		t.Fatalf("Settle(%q) = %+v, %t", key, settled, ok)
	}
	return settled
}

func TestDefiniteAndIndeterminateAdmissionRetrySameKey(t *testing.T) {
	for _, tc := range []struct {
		name  string
		kind  admission.ResultKind
		phase admission.Phase
	}{
		{name: "definite", kind: admission.DefiniteFailure, phase: admission.Rejected},
		{name: "indeterminate", kind: admission.IndeterminateFailure, phase: admission.Indeterminate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ledger := admission.New[payload]()
			r := ledger.Remember(candidate("request-1", "1", "exact input"), same)
			begin(t, ledger, r.Key)
			if _, ok := ledger.Settle(r.Key, "1", admission.Result{Kind: tc.kind}); !ok {
				t.Fatal("failure did not settle")
			}
			if got := ledger.Pending(r.Key); got == nil || got.Phase() != tc.phase || got.Payload.text != "exact input" {
				t.Fatalf("retained request = %+v", got)
			}
			if ledger.ReceiptCount("1") != 0 {
				t.Fatal("failure fabricated receipt evidence")
			}

			retry := ledger.Remember(candidate("new-key", "1", "exact input"), same)
			if retry != r {
				t.Fatal("identical retry did not reuse its retained request")
			}
			settled := admit(t, ledger, retry.Key, "1", "41")
			if settled.Receipt.OriginID != "1" || settled.Receipt.ThreadID != "1" || settled.Receipt.Payload.text != "exact input" || ledger.PendingCount() != 0 {
				t.Fatalf("admitted receipt lost its snapshot: %+v", settled)
			}
		})
	}
}

func TestDuplicateInFlightAndPerThreadIsolation(t *testing.T) {
	ledger := admission.New[payload]()
	one := ledger.Remember(candidate("one", "1", "same"), same)
	two := ledger.Remember(candidate("two", "2", "same"), same)
	if one == two || ledger.PendingCount() != 2 {
		t.Fatal("identical payloads shared request identity across threads")
	}
	begin(t, ledger, one.Key)
	if _, ok := ledger.Begin(one.Key); ok {
		t.Fatal("duplicate in-flight request began twice")
	}
	if _, ok := ledger.Settle(one.Key, "2", admission.Result{Kind: admission.DefiniteFailure}); ok {
		t.Fatal("reply settled against another thread")
	}
	if _, ok := ledger.Settle(one.Key, "1", admission.Result{Kind: admission.Admitted, SubmissionID: "51", StopCandidate: true}); !ok {
		t.Fatal("original reply no longer settles")
	}
	admit(t, ledger, two.Key, "2", "52")
	if ledger.ReceiptCount("1") != 1 || ledger.ReceiptCount("2") != 1 {
		t.Fatal("receipts crossed thread boundaries")
	}
}

func TestFailedStopRetainsAndDefinitiveStopPrunesOnlySnapshot(t *testing.T) {
	ledger := admission.New[payload]()
	ledger.Remember(candidate("one", "1", "first"), same)
	admit(t, ledger, "one", "1", "61")
	snapshot := ledger.SnapshotStop("1")
	if got := snapshot.IDs(); !reflect.DeepEqual(got, []sdk.ID{"61"}) {
		t.Fatalf("candidate IDs = %v", got)
	}
	failed := ledger.SettleStop(snapshot, sdk.StopResult{}, false)
	if len(failed.Withdrawn) != 0 || len(failed.Unknown) != 0 || ledger.ReceiptCount("1") != 1 {
		t.Fatal("failed Stop discarded evidence or selected a withdrawal")
	}

	// This admission was not checked by the in-flight Stop and must survive
	// its later definitive reply.
	ledger.Remember(candidate("two", "1", "second"), same)
	admit(t, ledger, "two", "1", "62")
	settled := ledger.SettleStop(snapshot, sdk.StopResult{Stopped: true, Candidates: []sdk.StopCandidate{{SubmissionID: "61", Outcome: sdk.NotWithdrawn}}}, true)
	if len(settled.Withdrawn) != 0 || ledger.ReceiptCount("1") != 1 {
		t.Fatalf("definitive Stop pruned the wrong receipts: %+v", settled)
	}
	if got := ledger.SnapshotStop("1").IDs(); !reflect.DeepEqual(got, []sdk.ID{"62"}) {
		t.Fatalf("remaining candidates = %v", got)
	}
}

func TestOnlyConfirmedWithdrawalIsSelected(t *testing.T) {
	ledger := admission.New[payload]()
	for i, key := range []string{"one", "two", "three", "four"} {
		ledger.Remember(candidate(key, "1", key), same)
		admit(t, ledger, key, "1", sdk.ID(string(rune('1'+i))))
	}
	snapshot := ledger.SnapshotStop("1")
	settled := ledger.SettleStop(snapshot, sdk.StopResult{Stopped: true, Candidates: []sdk.StopCandidate{
		{SubmissionID: "1", Outcome: sdk.Withdrawn},
		{SubmissionID: "2", Outcome: sdk.NotWithdrawn},
		{SubmissionID: "3", Outcome: sdk.StopUnknown},
		{SubmissionID: "wrong", Outcome: sdk.Withdrawn},
	}}, true)
	if len(settled.Withdrawn) != 1 || settled.Withdrawn[0].SubmissionID != "1" || settled.Withdrawn[0].Payload.text != "one" {
		t.Fatalf("withdrawal selection = %+v", settled.Withdrawn)
	}
	if len(settled.Unknown) != 2 || settled.Unknown[0].SubmissionID != "3" || settled.Unknown[1].SubmissionID != "4" {
		t.Fatalf("unknown selection = %+v", settled.Unknown)
	}
	if ledger.ReceiptCount("1") != 0 {
		t.Fatal("definitive result retained checked receipts")
	}
}

func TestReceiptBoundAndOriginAfterFirstThreadCreation(t *testing.T) {
	ledger := admission.New[payload]()
	for i := range sdk.StopCandidateLimit + 1 {
		key := string(rune('a' + i))
		r := ledger.Remember(admission.Candidate[payload]{Key: key, Payload: payload{text: key}}, same)
		begin(t, ledger, r.Key)
		settled, ok := ledger.Settle(r.Key, "9", admission.Result{Kind: admission.Admitted, SubmissionID: sdk.ID(string(rune('1' + i))), StopCandidate: true})
		if !ok || settled.Receipt.OriginID != "9" {
			t.Fatalf("first-thread receipt = %+v, %t", settled, ok)
		}
		if i < sdk.StopCandidateLimit && settled.Evicted || i == sdk.StopCandidateLimit && !settled.Evicted {
			t.Fatalf("eviction report at %d = %t", i, settled.Evicted)
		}
	}
	if got := ledger.ReceiptCount("9"); got != sdk.StopCandidateLimit {
		t.Fatalf("receipt count = %d", got)
	}
	ids := ledger.SnapshotStop("9").IDs()
	if ids[0] != "2" || ids[len(ids)-1] != sdk.ID(string(rune('1'+sdk.StopCandidateLimit))) {
		t.Fatalf("bounded candidates = %v", ids)
	}
}

func TestIndeterminateClassification(t *testing.T) {
	if !admission.IsIndeterminate(&sdk.TransportError{Err: errors.New("lost"), Indeterminate: true}) ||
		admission.IsIndeterminate(&sdk.TransportError{Err: errors.New("before write")}) ||
		admission.IsIndeterminate(errors.New("definite")) {
		t.Fatal("transport classification changed")
	}
}
