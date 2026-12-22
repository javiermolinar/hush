package v2

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/admission"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

// submissionPayload keeps V2's composer and first-thread state in the shell;
// the shared ledger owns only admission and receipt transitions.
type submissionPayload struct {
	prompt          SubmitPromptMsg
	createUncertain bool
}

type pendingSubmission = admission.Request[submissionPayload]

type pendingPlanRun struct {
	selection       sdk.PlanSelection
	originID        sdk.ID
	threadID        sdk.ID
	worktree        bool
	source          sdk.PlanWorktreeSource
	fresh           bool
	row             sdk.ThreadDirectoryRow
	workspaceID     string
	cwd             string
	model           *sdk.Model
	thinking        string
	sending         bool
	createUncertain bool
}

func isIndeterminate(err error) bool { return admission.IsIndeterminate(err) }

func cloneStagedImages(images []stagedImage) []stagedImage {
	return append([]stagedImage(nil), images...)
}

func promptImages(images []stagedImage) []sdk.Image {
	out := make([]sdk.Image, len(images))
	for i, image := range images {
		out[i] = image.img
	}
	return out
}

func sameImages(a, b []sdk.Image) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].MIMEType != b[i].MIMEType || !bytes.Equal(a[i].Data, b[i].Data) {
			return false
		}
	}
	return true
}

func normalizeSubmissionPrompt(msg SubmitPromptMsg, originID sdk.ID) SubmitPromptMsg {
	if msg.draft.text == "" && msg.Text != "" {
		msg.draft = composerDraft{text: msg.Text}
	}
	if msg.stagedImages == nil && len(msg.Images) != 0 {
		msg.stagedImages = make([]stagedImage, len(msg.Images))
		for i, image := range msg.Images {
			msg.stagedImages[i] = stagedImage{label: fmt.Sprintf("image-%d", i+1), img: image}
		}
	}
	if msg.Images == nil && len(msg.stagedImages) != 0 {
		msg.Images = promptImages(msg.stagedImages)
	}
	msg.originID = originID
	msg.stagedImages = cloneStagedImages(msg.stagedImages)
	return msg
}

func sameSubmission(a, b SubmitPromptMsg) bool {
	return a.Text == b.Text && a.FollowUp == b.FollowUp && sameImages(a.Images, b.Images)
}

// rememberSubmission keeps V2 payload normalization and key generation here;
// the shared ledger finds identical retries and retires only definite failures.
func (m *Model) rememberSubmission(msg SubmitPromptMsg, originID sdk.ID) *pendingSubmission {
	msg = normalizeSubmissionPrompt(msg, originID)
	if msg.requestID == "" {
		msg.requestID = newRequestID()
	}
	return m.submissions.Remember(admission.Candidate[submissionPayload]{
		Key: msg.requestID, OriginID: originID, ThreadID: msg.ThreadID,
		Payload: submissionPayload{prompt: msg},
	}, func(a, b submissionPayload) bool { return sameSubmission(a.prompt, b.prompt) })
}

func (m *Model) admitPrompt(msg SubmitPromptMsg, originID sdk.ID) tea.Cmd {
	p := m.rememberSubmission(msg, originID)
	if p == nil {
		m.store.Notice = "Could not allocate a unique submission request"
		m.store.NoticeRole = theme.RoleWarning
		return nil
	}
	if p.Payload.createUncertain {
		m.setSubmissionNotice(p, "Thread creation unconfirmed; inspect the thread list before retrying", theme.RoleWarning)
		return nil
	}
	if p.Phase() == admission.InFlight {
		m.setSubmissionNotice(p, "Input admission is already pending", theme.RoleQuiet)
		return nil
	}
	if msg.ThreadID.Valid() {
		p.ThreadID = msg.ThreadID
		p.Payload.prompt.ThreadID = msg.ThreadID
	}
	if !p.ThreadID.Valid() {
		return nil
	}
	snapshot, ok := m.submissions.Begin(p.Key)
	if !ok {
		return nil
	}
	whenBusy := map[bool]sdk.BusyMode{true: sdk.FollowUp, false: sdk.Steer}[snapshot.Payload.prompt.FollowUp]
	if m.store.ThreadIsRunning(snapshot.ThreadID) {
		m.store.RememberSendingQueue(snapshot.ThreadID, snapshot.Key, sdk.QueueItem{
			Mode: string(whenBusy),
			Text: snapshot.Payload.prompt.Text,
		})
	}
	b, ctx, env := m.backend, m.ctx, m.opts.ClientEnvironment
	return func() tea.Msg {
		if b == nil {
			return submitResultMsg{requestID: snapshot.Key, threadID: snapshot.ThreadID, err: staticErr("backend unavailable")}
		}
		rec, err := b.Submit(ctx, sdk.Input{
			ThreadID:    snapshot.ThreadID,
			RequestID:   snapshot.Key,
			Text:        snapshot.Payload.prompt.Text,
			WhenBusy:    whenBusy,
			Images:      snapshot.Payload.prompt.Images,
			Environment: env,
			PaneControl: true,
		})
		if err == nil && !rec.SubmissionID.Valid() {
			err = &sdk.TransportError{Err: sdk.ErrProtocol, Indeterminate: true}
		}
		return submitResultMsg{requestID: snapshot.Key, threadID: snapshot.ThreadID, receipt: rec, err: err}
	}
}

// submitCmd retains the direct-call helper used by existing V2 tests while
// routing all real submissions through the same keyed admission lifecycle.
func (m *Model) submitCmd(threadID sdk.ID, prompt string, followUp bool, images []sdk.Image) tea.Cmd {
	return m.admitPrompt(SubmitPromptMsg{ThreadID: threadID, Text: prompt, FollowUp: followUp, Images: images}, threadID)
}

func (m *Model) setSubmissionNotice(p *pendingSubmission, notice string, role theme.Role) {
	if p.OriginID != m.store.ActiveThreadID {
		label := "New thread"
		if p.OriginID.Valid() {
			label = "Thread " + string(p.OriginID)
		}
		notice = label + ": " + notice
	}
	m.store.Notice = notice
	m.store.NoticeRole = role
}

// restoreSubmission returns a definitely rejected input to its originating
// composer without overwriting text or images entered after submission.
func (m *Model) restoreSubmission(id sdk.ID, draft composerDraft, images []stagedImage) bool {
	if m.store.ActiveThreadID == id {
		return m.threadView.restoreActiveSubmission(draft, images)
	}
	return m.threadView.restoreSavedSubmission(id, draft, images)
}

func (m *Model) failSubmission(p *pendingSubmission, err error, action string) {
	m.store.ForgetSendingQueue(p.ThreadID, p.Key)
	kind := admission.DefiniteFailure
	if isIndeterminate(err) {
		kind = admission.IndeterminateFailure
	}
	if _, ok := m.submissions.Settle(p.Key, p.ThreadID, admission.Result{Kind: kind}); !ok {
		return
	}
	p = m.submissions.Pending(p.Key)
	if p == nil {
		return
	}
	if kind == admission.IndeterminateFailure {
		p.Payload.createUncertain = !p.ThreadID.Valid()
		m.setSubmissionNotice(p, action+" unconfirmed; input not restored or replayed (request "+p.Key+")", theme.RoleWarning)
		return
	}
	restored := m.restoreSubmission(p.OriginID, p.Payload.prompt.draft, p.Payload.prompt.stagedImages)
	notice := action + ": " + text.OneLine(err.Error())
	if !restored {
		notice += "; prompt no longer fits in the draft"
	}
	m.setSubmissionNotice(p, notice, theme.RoleError)
}

func (m *Model) finishSubmission(msg submitResultMsg) {
	sentItem, wasSending := m.store.ForgetSendingQueue(msg.threadID, msg.requestID)
	p := m.submissions.Pending(msg.requestID)
	if p == nil || p.Phase() != admission.InFlight || p.ThreadID != msg.threadID {
		return
	}
	if msg.err != nil {
		m.failSubmission(p, msg.err, "Submit failed")
		return
	}
	settled, ok := m.submissions.Settle(msg.requestID, msg.threadID, admission.Result{
		Kind: admission.Admitted, SubmissionID: msg.receipt.SubmissionID, StopCandidate: true,
	})
	if !ok {
		return
	}
	if wasSending && msg.receipt.SubmissionID.Valid() && !m.store.HasObservedSubmission(msg.threadID, msg.receipt.SubmissionID) && m.store.ThreadIsRunning(msg.threadID) {
		sentItem.SubmissionID = msg.receipt.SubmissionID
		m.store.RememberAdmittedQueue(msg.threadID, sentItem, m.now)
	}
	if settled.Receipt.OriginID == m.store.ActiveThreadID {
		m.store.Notice = ""
	}
}

func nativeStopUnsupported(err error) bool {
	var reply *sdk.ServerError
	return errors.As(err, &reply) && reply.Code == "unsupported_capability" && reply.Capability == "nativeStop"
}

func (m *Model) finishAbort(msg abortResultMsg) {
	settled := m.submissions.SettleStop(msg.snapshot, msg.result, msg.err == nil)
	if msg.err != nil {
		m.store.Notice = "Stop failed: " + text.OneLine(msg.err.Error())
		m.store.NoticeRole = theme.RoleWarning
		return
	}
	if msg.result.Stopped {
		m.store.ClearLocalQueue(msg.threadID)
	} else if len(msg.snapshot.Receipts) > 0 {
		m.store.ClearAdmittedQueue(msg.threadID, msg.snapshot.IDs())
	}
	restored := 0
	for _, input := range settled.Withdrawn {
		if m.restoreSubmission(input.OriginID, input.Payload.prompt.draft, input.Payload.prompt.stagedImages) {
			restored++
		}
	}
	notice := "Stopped"
	role := theme.RoleSuccess
	if !msg.result.Stopped {
		notice, role = "Stop not confirmed", theme.RoleWarning
	}
	if restored != 0 {
		notice += fmt.Sprintf("; restored %d withdrawn input(s)", restored)
	}
	if msg.legacy {
		notice += "; host cannot verify withdrawals, none restored"
		role = theme.RoleWarning
	} else if len(settled.Unknown) != 0 {
		notice += fmt.Sprintf("; %d unverified input(s) not restored", len(settled.Unknown))
		role = theme.RoleWarning
	}
	m.store.Notice = notice
	m.store.NoticeRole = role
}

func samePlanSteps(a, b []string) bool { return slices.Equal(a, b) }

func (m *Model) matchingPlanRun(req PlanRunMsg, originID sdk.ID) *pendingPlanRun {
	for _, p := range m.planRuns {
		if p.selection.PlanID == req.PlanID && p.selection.Revision == req.Revision &&
			samePlanSteps(p.selection.StepIDs, req.StepIDs) && p.worktree == req.Worktree &&
			(p.originID == originID || p.threadID == originID) {
			return p
		}
	}
	return nil
}

func planSelection(req PlanRunMsg) sdk.PlanSelection {
	requestID := req.RequestID
	if requestID == "" {
		requestID = newRequestID()
	}
	return sdk.PlanSelection{PlanID: req.PlanID, Revision: req.Revision, StepIDs: slices.Clone(req.StepIDs), RequestID: requestID}
}

func planFailureNotice(err error) string {
	if isIndeterminate(err) {
		return "Run unconfirmed · retry with the same request"
	}
	var reply *sdk.ServerError
	if errors.As(err, &reply) && strings.TrimSpace(reply.Message) != "" {
		return text.OneLine(reply.Message)
	}
	return "Could not run the selected steps: " + text.OneLine(err.Error())
}

// createThreadForPlan materializes a fresh Run Here target. The caller checks
// the returned ID before RunPlan, including when a later configuration step
// fails, so an empty ID can never cross the plan admission boundary.
func createThreadForPlan(ctx context.Context, b Backend, cwd string, model *sdk.Model, thinking string) (sdk.ThreadDirectoryRow, error) {
	var row sdk.ThreadDirectoryRow
	if model != nil {
		thread, err := b.NewCatalogThread(ctx, cwd, *model, thinking)
		if err != nil {
			return row, err
		}
		row = sdk.ThreadDirectoryRow{ID: thread.ID, Status: "idle", Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: cwd}}
	} else {
		var err error
		row, err = b.CreateThread(ctx, sdk.ThreadCreation{CWD: cwd})
		if err != nil && threadDirectoryMethodAbsent(err) {
			thread, fallbackErr := b.NewThread(ctx, sdk.NewThread{CWD: cwd})
			if fallbackErr != nil {
				return sdk.ThreadDirectoryRow{}, fallbackErr
			}
			row = sdk.ThreadDirectoryRow{ID: thread.ID, Status: "idle", Checkout: &sdk.ThreadCheckout{Kind: "shared", CWD: cwd}}
		} else if err != nil {
			return sdk.ThreadDirectoryRow{}, err
		}
	}
	if !row.ID.Valid() {
		return row, &sdk.TransportError{Err: sdk.ErrProtocol, Indeterminate: true}
	}
	if model == nil && thinking != "" {
		if err := b.ConfigureCatalogThread(ctx, row.ID, nil, thinking); err != nil {
			return row, err
		}
	}
	return row, nil
}

func threadDirectoryMethodAbsent(err error) bool {
	return sdk.IsCode(err, "unsupported_capability") || sdk.IsCode(err, "unknown_method")
}
