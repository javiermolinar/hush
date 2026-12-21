package v2

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/sdk"
)

type admissionBackend struct {
	*fakeBackend
	createFn  func(context.Context, sdk.ThreadCreation) (sdk.ThreadDirectoryRow, error)
	newFn     func(context.Context, sdk.NewThread) (sdk.Thread, error)
	submitFn  func(context.Context, sdk.Input) (sdk.Receipt, error)
	runPlanFn func(context.Context, sdk.ID, sdk.PlanSelection) (sdk.ID, error)
	stopFn    func(context.Context, sdk.ID, []sdk.ID) (sdk.StopResult, error)
}

func (b *admissionBackend) CreateThread(ctx context.Context, in sdk.ThreadCreation) (sdk.ThreadDirectoryRow, error) {
	if b.createFn != nil {
		return b.createFn(ctx, in)
	}
	return b.fakeBackend.CreateThread(ctx, in)
}
func (b *admissionBackend) NewThread(ctx context.Context, in sdk.NewThread) (sdk.Thread, error) {
	if b.newFn != nil {
		return b.newFn(ctx, in)
	}
	return b.fakeBackend.NewThread(ctx, in)
}
func (b *admissionBackend) Submit(ctx context.Context, in sdk.Input) (sdk.Receipt, error) {
	if b.submitFn != nil {
		return b.submitFn(ctx, in)
	}
	return b.fakeBackend.Submit(ctx, in)
}
func (b *admissionBackend) RunPlan(ctx context.Context, id sdk.ID, sel sdk.PlanSelection) (sdk.ID, error) {
	if b.runPlanFn != nil {
		return b.runPlanFn(ctx, id, sel)
	}
	return b.fakeBackend.RunPlan(ctx, id, sel)
}
func (b *admissionBackend) Stop(ctx context.Context, id sdk.ID, ids []sdk.ID) (sdk.StopResult, error) {
	if b.stopFn != nil {
		return b.stopFn(ctx, id, ids)
	}
	return sdk.StopResult{}, &sdk.ServerError{Code: "unsupported_capability", Capability: "nativeStop"}
}

func admissionModel(t *testing.T, b Backend) *Model {
	t.Helper()
	m := New(t.Context(), b, Options{CWD: "/workspace", NoSaveTheme: true, ReducedMotion: true, Fills: FillOff})
	t.Cleanup(m.Close)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.store.SetActiveThread("1")
	return m
}

func composerSubmit(t *testing.T, m *Model) SubmitPromptMsg {
	t.Helper()
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("composer did not submit")
	}
	msg, ok := cmd().(SubmitPromptMsg)
	if !ok {
		t.Fatalf("got %T, want SubmitPromptMsg", cmd())
	}
	return msg
}

func TestSubmitDefiniteFailureRestoresAttachmentAndRetriesSameKey(t *testing.T) {
	b := &admissionBackend{fakeBackend: newFakeBackend()}
	b.submitFn = func(_ context.Context, in sdk.Input) (sdk.Receipt, error) {
		b.submitted = append(b.submitted, in)
		if len(b.submitted) == 1 {
			return sdk.Receipt{}, &sdk.ServerError{Code: "invalid_request", Message: "no admission"}
		}
		return sdk.Receipt{SubmissionID: "900"}, nil
	}
	m := admissionModel(t, b)
	body := strings.Repeat("pasted line\n", 11) + "last line"
	draft := foldedComposerPaste(body, 1)
	m.threadView.composer.setDraftAt(draft, len(draft.text))
	m.threadView.AddStagedImage("evidence.png", sdk.Image{MIMEType: "image/png", Data: []byte("image")})

	prompt := composerSubmit(t, m)
	if !m.threadView.ComposerEmpty() {
		t.Fatal("optimistic composer clear changed")
	}
	_, cmd := m.Update(prompt)
	m.Update(cmd())
	if got := m.threadView.composer.draft().expanded(); got != body {
		t.Fatalf("definite rejection lost folded input: %q", got)
	}
	if len(m.threadView.stagedImages) != 1 || m.threadView.stagedImages[0].label != "evidence.png" {
		t.Fatalf("definite rejection lost attachment: %+v", m.threadView.stagedImages)
	}

	retry := composerSubmit(t, m)
	_, cmd = m.Update(retry)
	m.Update(cmd())
	if len(b.submitted) != 2 || b.submitted[0].RequestID != b.submitted[1].RequestID {
		t.Fatalf("retry changed request key: %+v", b.submitted)
	}
	if !m.threadView.ComposerEmpty() || len(m.threadView.history) != 1 {
		t.Fatal("successful retry did not preserve composer/history behavior")
	}
}

func TestSubmitIndeterminateFailureIsNotRestoredAndSameMessageRetriesSameKey(t *testing.T) {
	b := &admissionBackend{fakeBackend: newFakeBackend()}
	b.submitFn = func(_ context.Context, in sdk.Input) (sdk.Receipt, error) {
		b.submitted = append(b.submitted, in)
		if len(b.submitted) == 1 {
			return sdk.Receipt{}, &sdk.TransportError{Err: errors.New("lost reply"), Indeterminate: true}
		}
		return sdk.Receipt{SubmissionID: "901"}, nil
	}
	m := admissionModel(t, b)
	m.threadView.composer.SetValue("possibly admitted")
	prompt := composerSubmit(t, m)
	_, cmd := m.Update(prompt)
	if _, duplicate := m.Update(prompt); duplicate != nil {
		t.Fatal("identical in-flight input scheduled a duplicate submit")
	}
	m.Update(cmd())
	if !m.threadView.ComposerEmpty() || len(m.submissions) != 1 {
		t.Fatal("indeterminate input was restored or its snapshot discarded")
	}
	if !strings.Contains(m.store.Notice, "not restored or replayed") {
		t.Fatalf("missing indeterminate warning: %q", m.store.Notice)
	}

	_, retry := m.Update(prompt)
	if retry == nil {
		t.Fatal("same keyed message could not be retried")
	}
	m.Update(retry())
	if len(b.submitted) != 2 || b.submitted[0].RequestID != b.submitted[1].RequestID {
		t.Fatalf("indeterminate retry changed key: %+v", b.submitted)
	}
	if !m.threadView.ComposerEmpty() || len(m.submissions) != 0 {
		t.Fatal("successful reconciliation changed the draft or left pending state")
	}
}

func TestBackgroundSubmitFailureRestoresOriginatingThread(t *testing.T) {
	b := &admissionBackend{fakeBackend: newFakeBackend()}
	b.submitFn = func(_ context.Context, in sdk.Input) (sdk.Receipt, error) {
		b.submitted = append(b.submitted, in)
		return sdk.Receipt{}, &sdk.ServerError{Code: "invalid_request", Message: "rejected"}
	}
	m := admissionModel(t, b)
	m.threadView.composer.SetValue("thread one input")
	m.threadView.AddStagedImage("one.png", sdk.Image{MIMEType: "image/png", Data: []byte("one")})
	prompt := composerSubmit(t, m)
	_, cmd := m.Update(prompt)
	m.Update(SwitchThreadMsg{ThreadID: "3"})
	m.threadView.composer.SetValue("thread three draft")
	m.Update(cmd())

	if m.store.ActiveThreadID != "3" || m.threadView.composer.Value() != "thread three draft" {
		t.Fatal("background result changed the selected draft")
	}
	saved := m.threadView.threadDrafts["1"]
	if saved.draft.text != "thread one input" || len(saved.stagedImages) != 1 {
		t.Fatalf("failure was not restored to thread 1: %+v", saved)
	}
	if !strings.Contains(m.store.Notice, "Thread 1") {
		t.Fatalf("background failure was dropped or misattributed: %q", m.store.Notice)
	}
	m.Update(SwitchThreadMsg{ThreadID: "1"})
	if m.threadView.composer.Value() != "thread one input" || len(m.threadView.stagedImages) != 1 {
		t.Fatal("originating thread did not recover its input")
	}
}

func TestCreateThreadFallbackOnlyOnExplicitMethodAbsence(t *testing.T) {
	for _, tc := range []struct {
		name         string
		err          error
		wantFallback bool
	}{
		{name: "unsupported capability", err: &sdk.ServerError{Code: "unsupported_capability", Capability: "threadDirectory"}, wantFallback: true},
		{name: "unknown method", err: &sdk.ServerError{Code: "unknown_method"}, wantFallback: true},
		{name: "definite server failure", err: &sdk.ServerError{Code: "internal"}},
		{name: "transport before write", err: &sdk.TransportError{Err: errors.New("dial")}},
		{name: "commit then indeterminate", err: &sdk.TransportError{Err: errors.New("lost reply"), Indeterminate: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &admissionBackend{fakeBackend: newFakeBackend()}
			created, fallback := 0, 0
			b.createFn = func(context.Context, sdk.ThreadCreation) (sdk.ThreadDirectoryRow, error) {
				created++
				return sdk.ThreadDirectoryRow{}, tc.err
			}
			b.newFn = func(context.Context, sdk.NewThread) (sdk.Thread, error) {
				fallback++
				return sdk.Thread{ID: "999"}, nil
			}
			m := New(t.Context(), b, Options{CWD: "/workspace", NoSaveTheme: true})
			defer m.Close()
			msg := m.createThreadCmd(m.store.newThreadRequest("", "/workspace"), nil)().(threadCreatedMsg)
			want := 0
			if tc.wantFallback {
				want = 1
			}
			if created != 1 || fallback != want || (tc.wantFallback && msg.err != nil) || (!tc.wantFallback && msg.err == nil) {
				t.Fatalf("created=%d fallback=%d msg=%+v", created, fallback, msg)
			}
		})
	}
}

func TestFreshPlanRunPreservesDraftAndRetriesSameRequestWithoutRecreate(t *testing.T) {
	b := &admissionBackend{fakeBackend: newFakeBackend()}
	var threads []sdk.ID
	var selections []sdk.PlanSelection
	b.runPlanFn = func(_ context.Context, id sdk.ID, sel sdk.PlanSelection) (sdk.ID, error) {
		threads = append(threads, id)
		selections = append(selections, sel)
		if len(threads) == 1 {
			return "", &sdk.TransportError{Err: errors.New("lost reply"), Indeterminate: true}
		}
		return "800", nil
	}
	m := New(t.Context(), b, Options{CWD: "/workspace", NoSaveTheme: true, ReducedMotion: true})
	defer m.Close()
	model := sdk.Model{Provider: "openrouter", ModelID: "anthropic/claude-sonnet-4"}
	m.store.DraftModel, m.store.DraftThinking = &model, "high"
	m.threadView.composer.SetValue("unsent draft")
	m.threadView.AddStagedImage("draft.png", sdk.Image{MIMEType: "image/png", Data: []byte("draft")})
	req := PlanRunMsg{PlanID: "p", Revision: 1, StepIDs: []string{"one"}}

	first := m.runPlanCmd(req)
	if duplicate := m.runPlanCmd(req); duplicate != nil {
		t.Fatal("pending plan run scheduled twice")
	}
	msg := first().(planActionMsg)
	if !msg.threadID.Valid() || len(threads) != 1 || !threads[0].Valid() || selections[0].RequestID == "" {
		t.Fatalf("fresh RunPlan used an empty target/key: msg=%+v threads=%v selections=%+v", msg, threads, selections)
	}
	m.Update(msg)
	if m.store.ActiveThreadID != msg.threadID || m.threadView.composer.Value() != "unsent draft" || len(m.threadView.stagedImages) != 1 {
		t.Fatal("fresh plan run did not select the thread and preserve its draft")
	}

	second := m.runPlanCmd(req)
	if second == nil {
		t.Fatal("indeterminate plan run could not be retried")
	}
	m.Update(second())
	if len(b.createdCatalog) != 1 || len(threads) != 2 || threads[0] != threads[1] || selections[0].RequestID != selections[1].RequestID {
		t.Fatalf("retry recreated thread or changed key: catalog=%v threads=%v selections=%+v", b.createdCatalog, threads, selections)
	}
	if len(b.createdCatalog) != 1 || !strings.HasSuffix(b.createdCatalog[0], "@high") || m.threadView.composer.Value() != "unsent draft" {
		t.Fatalf("staged config/draft changed: catalog=%q draft=%q images=%d", b.createdCatalog, m.threadView.composer.Value(), len(m.threadView.stagedImages))
	}
}

func TestNativeStopRestoresOnlyReceiptBackedWithdrawnInput(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "transport failure", err: &sdk.TransportError{Err: errors.New("lost reply"), Indeterminate: true}},
		{name: "server failure", err: &sdk.ServerError{Code: "internal", Message: "stop failed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &admissionBackend{fakeBackend: newFakeBackend()}
			calls := 0
			b.stopFn = func(_ context.Context, _ sdk.ID, ids []sdk.ID) (sdk.StopResult, error) {
				calls++
				if len(ids) != 1 || ids[0] != "501" {
					t.Fatalf("Stop call %d lost receipt candidates: %v", calls, ids)
				}
				if calls == 1 {
					return sdk.StopResult{}, tc.err
				}
				return sdk.StopResult{Stopped: true, Candidates: []sdk.StopCandidate{{SubmissionID: "501", Outcome: sdk.Withdrawn}}}, nil
			}
			m := admissionModel(t, b)
			prompt := SubmitPromptMsg{ThreadID: "1", Text: "queued input"}
			_, cmd := m.Update(prompt)
			m.Update(cmd())
			m.threadView.composer.SetValue("later draft")

			m.Update(m.abortCmd("1")())
			if len(m.admitted["1"]) != 1 || m.threadView.composer.Value() != "later draft" {
				t.Fatal("failed Stop discarded receipt evidence or restored an unverified input")
			}
			m.Update(m.abortCmd("1")())
			if calls != 2 {
				t.Fatalf("got %d Stop calls, want 2", calls)
			}
			if got := m.threadView.composer.Value(); got != "queued input\nlater draft" {
				t.Fatalf("native Stop retry did not restore the withdrawn input: %q", got)
			}
		})
	}
}
