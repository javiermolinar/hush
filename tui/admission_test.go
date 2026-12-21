package tui

import (
	"context"
	"errors"
	"testing"

	"github.com/javiermolinar/hush/sdk"
)

type submitRetryBackend struct {
	inertBackend
	inputs        []sdk.Input
	indeterminate bool
}

func (b *submitRetryBackend) Submit(_ context.Context, input sdk.Input) (sdk.Receipt, error) {
	b.inputs = append(b.inputs, input)
	if len(b.inputs) == 1 {
		if b.indeterminate {
			return sdk.Receipt{}, &sdk.TransportError{Err: errors.New("lost admission reply"), Indeterminate: true}
		}
		return sdk.Receipt{}, &sdk.ServerError{Code: "invalid_request", Message: "rejected"}
	}
	return sdk.Receipt{SubmissionID: "42"}, nil
}

func TestSubmitRetryReusesRequestKey(t *testing.T) {
	for _, indeterminate := range []bool{false, true} {
		t.Run(map[bool]string{false: "definite", true: "indeterminate"}[indeterminate], func(t *testing.T) {
			backend := &submitRetryBackend{indeterminate: indeterminate}
			m, state := demo(t, Options{ReducedMotion: true})
			m.backend = backend
			state.activeRun = true
			m.editor.set("retry exactly")
			msg := m.sendPrompt(sdk.Steer)().(workMsg)
			m.finishWork(msg)
			if isIndeterminate(msg.err) != indeterminate {
				t.Fatalf("first admission error = %v", msg.err)
			}
			if indeterminate {
				if m.editor.value() != "" {
					t.Fatal("indeterminate admission restored the input")
				}
				m.editor.set("retry exactly")
			} else if m.editor.value() != "retry exactly" {
				t.Fatalf("definite rejection did not restore input: %q", m.editor.value())
			}
			workflowWork(t, m, m.sendPrompt(sdk.Steer))
			if len(backend.inputs) != 2 || backend.inputs[0].RequestID == "" || backend.inputs[0].RequestID != backend.inputs[1].RequestID {
				t.Fatalf("retry changed request identity: %+v", backend.inputs)
			}
			if got := m.submissions.PendingCount(); got != 0 {
				t.Fatalf("successful retry left %d pending requests", got)
			}
		})
	}
}

func TestIndeterminateSteerRetryAfterIdlePreservesRequest(t *testing.T) {
	for _, tc := range []struct {
		name      string
		retryMode sdk.BusyMode
		wantSame  bool
		wantMode  sdk.BusyMode
		wantQueue string
	}{
		{name: "identical Steer", retryMode: sdk.Steer, wantSame: true, wantMode: sdk.Steer, wantQueue: "steer"},
		{name: "explicit FollowUp differs", retryMode: sdk.FollowUp, wantMode: sdk.FollowUp, wantQueue: "followUp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &submitRetryBackend{indeterminate: true}
			m, state := demo(t, Options{ReducedMotion: true})
			m.backend = backend
			state.activeRun = true
			m.editor.set("retry after idle")
			msg := m.sendPrompt(sdk.Steer)().(workMsg)
			m.finishWork(msg)
			if !isIndeterminate(msg.err) {
				t.Fatalf("first admission error = %v", msg.err)
			}

			// The watch now reports idle. A fresh Steer would locally become
			// RejectBusy, but it must still match the original user's intent.
			m.receiveFeed(feedMsg{owner: "1", ok: true, update: sdk.StateUpdate{Snapshot: sdk.Snapshot{State: sdk.State{
				Thread: sdk.Thread{ID: "1"},
			}}}})
			if threadBusy(state) {
				t.Fatal("fixture did not become idle")
			}
			m.editor.set("retry after idle")
			workflowWork(t, m, m.sendPrompt(tc.retryMode))

			if len(backend.inputs) != 2 || backend.inputs[0].WhenBusy != sdk.Steer || backend.inputs[1].WhenBusy != tc.wantMode {
				t.Fatalf("submission modes = %+v", backend.inputs)
			}
			sameKey := backend.inputs[0].RequestID == backend.inputs[1].RequestID
			if backend.inputs[0].RequestID == "" || backend.inputs[1].RequestID == "" || sameKey != tc.wantSame {
				t.Fatalf("request identity reuse = %t, want %t: %+v", sameKey, tc.wantSame, backend.inputs)
			}
			if len(state.admittedInputs) != 1 || state.admittedInputs[0].Mode != tc.wantQueue {
				t.Fatalf("queue preview = %+v, want original mode %q", state.admittedInputs, tc.wantQueue)
			}
		})
	}
}

type stopRetryBackend struct {
	admitOnlyBackend
	calls int
	ids   [][]sdk.ID
}

func (b *stopRetryBackend) Stop(_ context.Context, _ sdk.ID, ids []sdk.ID) (sdk.StopResult, error) {
	b.calls++
	b.ids = append(b.ids, append([]sdk.ID(nil), ids...))
	if b.calls == 1 {
		return sdk.StopResult{}, &sdk.TransportError{Err: errors.New("lost Stop reply"), Indeterminate: true}
	}
	return sdk.StopResult{Stopped: true, Candidates: []sdk.StopCandidate{{SubmissionID: "42", Outcome: sdk.Withdrawn}}}, nil
}

func TestFailedStopRetainsReceiptForRetry(t *testing.T) {
	backend := &stopRetryBackend{}
	m, state := demo(t, Options{ReducedMotion: true})
	m.backend = backend
	state.activeRun = true
	m.editor.set("queued input")
	workflowWork(t, m, m.sendPrompt(sdk.Steer))
	m.editor.set("later draft")
	if got := m.submissions.ReceiptCount("1"); got != 1 {
		t.Fatalf("admitted receipt count = %d", got)
	}

	stop := func() workMsg {
		t.Helper()
		m.stopKey() // arm confirmation
		cmd := m.stopKey()
		if cmd == nil {
			t.Fatal("confirmed Stop did not schedule work")
		}
		msg := cmd().(workMsg)
		m.finishWork(msg)
		return msg
	}
	if msg := stop(); !isIndeterminate(msg.err) {
		t.Fatalf("first Stop error = %v", msg.err)
	}
	if got := m.submissions.ReceiptCount("1"); got != 1 || m.editor.value() != "later draft" {
		t.Fatalf("failed Stop lost evidence or restored input: receipts=%d draft=%q", got, m.editor.value())
	}

	if msg := stop(); msg.err != nil {
		t.Fatalf("Stop retry failed: %v", msg.err)
	}
	if backend.calls != 2 || len(backend.ids) != 2 || len(backend.ids[0]) != 1 || backend.ids[0][0] != "42" || len(backend.ids[1]) != 1 || backend.ids[1][0] != "42" {
		t.Fatalf("Stop retry candidates = %v", backend.ids)
	}
	if got := m.editor.value(); got != "queued input\nlater draft" {
		t.Fatalf("confirmed withdrawal was not restored: %q", got)
	}
	if got := m.submissions.ReceiptCount("1"); got != 0 {
		t.Fatalf("definitive Stop retained checked receipts: %d", got)
	}
}
