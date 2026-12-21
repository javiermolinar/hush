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
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

// pendingSubmission owns the exact user input until admission is definite.
// originID is the composer to restore on a definite rejection; it can be the
// empty startup thread. threadID becomes known after first-thread creation.
type pendingSubmission struct {
	requestID       string
	originID        sdk.ID
	threadID        sdk.ID
	prompt          SubmitPromptMsg
	sending         bool
	failed          bool
	createUncertain bool
}

// admittedSubmission retains receipt evidence for native Stop. Inputs whose
// admission is indeterminate never enter this ledger and are never restored as
// withdrawn.
type admittedSubmission struct {
	id       sdk.ID
	originID sdk.ID
	draft    composerDraft
	images   []stagedImage
}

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

func isIndeterminate(err error) bool {
	var transport *sdk.TransportError
	return errors.As(err, &transport) && transport.Indeterminate
}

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

func sameSubmission(p *pendingSubmission, msg SubmitPromptMsg) bool {
	return p.threadID == msg.ThreadID && p.prompt.Text == msg.Text &&
		p.prompt.FollowUp == msg.FollowUp && sameImages(p.prompt.Images, msg.Images)
}

// rememberSubmission finds an identical retry before allocating a key. Failed
// snapshots are retained so restoring a draft does not lose its idempotency
// key; a different input retires only those definite failures, never an
// in-flight or indeterminate submission.
func (m *Model) rememberSubmission(msg SubmitPromptMsg, originID sdk.ID) *pendingSubmission {
	msg = normalizeSubmissionPrompt(msg, originID)
	if msg.requestID != "" {
		if p := m.submissions[msg.requestID]; p != nil && sameSubmission(p, msg) {
			return p
		}
	}
	for _, p := range m.submissions {
		if !p.sending && sameSubmission(p, msg) {
			return p
		}
	}
	for key, p := range m.submissions {
		if p.failed && p.originID == originID {
			delete(m.submissions, key)
		}
	}
	if msg.requestID == "" {
		msg.requestID = newRequestID()
	}
	p := &pendingSubmission{
		requestID: msg.requestID,
		originID:  originID,
		threadID:  msg.ThreadID,
		prompt:    msg,
	}
	m.submissions[msg.requestID] = p
	return p
}

func (m *Model) admitPrompt(msg SubmitPromptMsg, originID sdk.ID) tea.Cmd {
	p := m.rememberSubmission(msg, originID)
	if p.createUncertain {
		m.setSubmissionNotice(p, "Thread creation unconfirmed; inspect the thread list before retrying", theme.RoleWarning)
		return nil
	}
	if p.sending {
		m.setSubmissionNotice(p, "Input admission is already pending", theme.RoleQuiet)
		return nil
	}
	if msg.ThreadID.Valid() {
		p.threadID = msg.ThreadID
		p.prompt.ThreadID = msg.ThreadID
	}
	if !p.threadID.Valid() {
		return nil
	}
	p.failed = false
	p.sending = true
	snapshot := *p
	b, ctx, env := m.backend, m.ctx, m.opts.ClientEnvironment
	return func() tea.Msg {
		if b == nil {
			return submitResultMsg{requestID: snapshot.requestID, threadID: snapshot.threadID, err: staticErr("backend unavailable")}
		}
		rec, err := b.Submit(ctx, sdk.Input{
			ThreadID:    snapshot.threadID,
			RequestID:   snapshot.requestID,
			Text:        snapshot.prompt.Text,
			WhenBusy:    map[bool]sdk.BusyMode{true: sdk.FollowUp, false: sdk.Steer}[snapshot.prompt.FollowUp],
			Images:      snapshot.prompt.Images,
			Environment: env,
			PaneControl: true,
		})
		if err == nil && !rec.SubmissionID.Valid() {
			err = &sdk.TransportError{Err: sdk.ErrProtocol, Indeterminate: true}
		}
		return submitResultMsg{requestID: snapshot.requestID, threadID: snapshot.threadID, receipt: rec, err: err}
	}
}

// submitCmd retains the direct-call helper used by existing V2 tests while
// routing all real submissions through the same keyed admission lifecycle.
func (m *Model) submitCmd(threadID sdk.ID, prompt string, followUp bool, images []sdk.Image) tea.Cmd {
	return m.admitPrompt(SubmitPromptMsg{ThreadID: threadID, Text: prompt, FollowUp: followUp, Images: images}, threadID)
}

func (m *Model) setSubmissionNotice(p *pendingSubmission, notice string, role theme.Role) {
	if p.originID != m.store.ActiveThreadID {
		label := "New thread"
		if p.originID.Valid() {
			label = "Thread " + string(p.originID)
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
	p.sending = false
	if isIndeterminate(err) {
		p.createUncertain = !p.threadID.Valid()
		m.setSubmissionNotice(p, action+" unconfirmed; input not restored or replayed (request "+p.requestID+")", theme.RoleWarning)
		return
	}
	p.failed = true
	restored := m.restoreSubmission(p.originID, p.prompt.draft, p.prompt.stagedImages)
	notice := action + ": " + text.OneLine(err.Error())
	if !restored {
		notice += "; prompt no longer fits in the draft"
	}
	m.setSubmissionNotice(p, notice, theme.RoleError)
}

func (m *Model) finishSubmission(msg submitResultMsg) {
	p := m.submissions[msg.requestID]
	if p == nil || !p.sending || p.threadID != msg.threadID {
		return
	}
	if msg.err != nil {
		m.failSubmission(p, msg.err, "Submit failed")
		return
	}
	delete(m.submissions, msg.requestID)
	input := admittedSubmission{
		id:       msg.receipt.SubmissionID,
		originID: p.originID,
		draft:    p.prompt.draft,
		images:   cloneStagedImages(p.prompt.stagedImages),
	}
	m.admitted[p.threadID] = append(m.admitted[p.threadID], input)
	if len(m.admitted[p.threadID]) > sdk.StopCandidateLimit {
		m.admitted[p.threadID] = m.admitted[p.threadID][len(m.admitted[p.threadID])-sdk.StopCandidateLimit:]
	}
	if p.originID == m.store.ActiveThreadID {
		m.store.Notice = ""
	}
}

func nativeStopUnsupported(err error) bool {
	var reply *sdk.ServerError
	return errors.As(err, &reply) && reply.Code == "unsupported_capability" && reply.Capability == "nativeStop"
}

func (m *Model) finishAbort(msg abortResultMsg) {
	if msg.err != nil {
		// A failed Stop supplies no withdrawal evidence. Retain every receipt
		// so a later Stop can check the same inputs.
		m.store.Notice = "Stop failed: " + text.OneLine(msg.err.Error())
		m.store.NoticeRole = theme.RoleWarning
		return
	}
	// Prune only the snapshot checked by this definitive result; admissions
	// completed while it was in flight retain their own receipt evidence.
	if len(msg.inputs) != 0 {
		checked := make(map[sdk.ID]bool, len(msg.inputs))
		for _, input := range msg.inputs {
			checked[input.id] = true
		}
		m.admitted[msg.threadID] = slices.DeleteFunc(m.admitted[msg.threadID], func(input admittedSubmission) bool {
			return checked[input.id]
		})
	}
	restored, unknown := 0, 0
	for i, input := range msg.inputs {
		if i >= len(msg.result.Candidates) || msg.result.Candidates[i].SubmissionID != input.id {
			unknown++
			continue
		}
		switch msg.result.Candidates[i].Outcome {
		case sdk.Withdrawn:
			if m.restoreSubmission(input.originID, input.draft, input.images) {
				restored++
			}
		case sdk.NotWithdrawn:
		default:
			unknown++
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
	} else if unknown != 0 {
		notice += fmt.Sprintf("; %d unverified input(s) not restored", unknown)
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
