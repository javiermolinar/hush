package v2

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

const workspaceTrustTimeout = 30 * time.Second

// WorkspaceTrustOptions enables /trust and automatic first-entry prompts.
// Review must be nil on attached clients, even when sharing the backend's
// filesystem for links.
type WorkspaceTrustOptions struct {
	Review func(context.Context, string) (WorkspaceTrustPreview, error)
}

// WorkspaceTrustPreview describes the grant for one exact workspace directory.
// Decide must reject a changed directory, and persist either trust or Not now.
type WorkspaceTrustPreview struct {
	Path               string
	Trusted, Dismissed bool
	Decide             func(context.Context, bool) error
}

type workspaceTrustProbe struct {
	cwd     string
	request uint64
	cancel  context.CancelFunc
	pending *WorkspaceTrustPreview
}

type workspaceTrustState struct {
	cwd, path, notice string
	pathCells         int
	attached, trusted bool
	grantVisible      bool
	request           uint64
	cancel            context.CancelFunc
	decide            func(context.Context, bool) error
}

type workspaceTrustMsg struct {
	request                 uint64
	preview                 WorkspaceTrustPreview
	err                     error
	auto, decision, granted bool
}

func (o *OverlayModel) cancelTrust() {
	if o.trust.cancel != nil {
		o.trust.cancel()
		o.trust.cancel = nil
	}
}

func (m *Model) workspaceTrustCWD() string {
	if m.store.ActiveThreadID.Valid() {
		if m.store.ActiveState != nil && m.store.ActiveState.Agent.CWD != "" {
			return m.store.ActiveState.Agent.CWD
		}
		if info := m.store.Threads[m.store.ActiveThreadID]; info != nil && info.Checkout != nil && info.Checkout.CWD != "" {
			return info.Checkout.CWD
		}
		return ""
	}
	if m.opts.ThreadID.Valid() {
		return ""
	}
	return m.store.FocusedWorkspaceCWD()
}

func validWorkspaceTrustPreview(p WorkspaceTrustPreview) bool {
	return filepath.IsAbs(p.Path) && len(p.Path) <= 16<<10 && (p.Trusted || p.Decide != nil)
}

func (w *workspaceTrustState) apply(p WorkspaceTrustPreview, err error) {
	if err != nil || !validWorkspaceTrustPreview(p) {
		w.notice = "Could not read local workspace trust"
		return
	}
	// Display the full scope, with escapes and directional controls visible.
	w.path = strconv.QuoteToGraphic(p.Path)
	w.pathCells = text.Width(w.path)
	w.trusted = p.Trusted
	if !p.Trusted {
		w.decide = p.Decide
	}
}

func reviewWorkspaceTrust(ctx context.Context, cancel context.CancelFunc, review func(context.Context, string) (WorkspaceTrustPreview, error), cwd string, request uint64, auto bool) tea.Cmd {
	return func() tea.Msg {
		defer cancel()
		preview, err := review(ctx, cwd)
		return workspaceTrustMsg{request: request, preview: preview, err: err, auto: auto}
	}
}

// syncWorkspaceTrust probes the active workspace on first entry and opens the
// trust prompt when local review reports an untrusted, non-dismissed directory.
// It never steals focus from another overlay.
func (m *Model) syncWorkspaceTrust() tea.Cmd {
	opt := m.opts.WorkspaceTrust
	if opt == nil || opt.Review == nil {
		return nil
	}
	cwd := m.workspaceTrustCWD()
	if cwd == "" {
		return nil
	}
	p := &m.workspaceTrust
	if p.cwd != cwd {
		if p.cancel != nil {
			p.cancel()
		}
		*p = workspaceTrustProbe{cwd: cwd}
	}
	if m.overlay.Active() || m.showHelp {
		return nil
	}
	if p.request == 0 && filepath.IsAbs(cwd) {
		ctx, cancel := context.WithTimeout(m.ctx, workspaceTrustTimeout)
		p.request, p.cancel = m.allocToken(), cancel
		return reviewWorkspaceTrust(ctx, cancel, opt.Review, cwd, p.request, true)
	}
	if p.pending != nil {
		preview := *p.pending
		p.pending = nil
		m.overlay.Close()
		m.overlay.kind = OverlayWorkspaceTrust
		m.overlay.trust = workspaceTrustState{
			cwd:     cwd,
			request: m.allocToken(),
		}
		m.overlay.trust.apply(preview, nil)
		return m.setFocus(FocusComposer)
	}
	return nil
}

func (m *Model) openWorkspaceTrust() tea.Cmd {
	opt := m.opts.WorkspaceTrust
	if opt == nil {
		m.store.Notice = "Workspace trust is unavailable in this session"
		m.store.NoticeRole = theme.RoleWarning
		return nil
	}
	cwd := m.workspaceTrustCWD()
	if opt.Review == nil && !m.store.ActiveThreadID.Valid() {
		// Never suggest the local client's cwd to an attached remote backend.
		cwd = ""
	}
	m.overlay.Close()
	m.overlay.kind = OverlayWorkspaceTrust
	req := m.allocToken()
	m.overlay.trust = workspaceTrustState{
		cwd:      cwd,
		attached: opt.Review == nil,
		request:  req,
	}
	focusCmd := m.setFocus(FocusComposer)
	if m.overlay.trust.attached {
		return focusCmd
	}
	if !filepath.IsAbs(cwd) {
		m.overlay.trust.notice = "Workspace path not available yet"
		return focusCmd
	}
	// Explicit /trust supersedes an automatic probe for the same workspace.
	p := &m.workspaceTrust
	if p.cancel != nil {
		p.cancel()
	}
	*p = workspaceTrustProbe{cwd: cwd, request: m.allocToken()}
	ctx, cancel := context.WithTimeout(m.ctx, workspaceTrustTimeout)
	m.overlay.trust.cancel = cancel
	return tea.Batch(focusCmd, reviewWorkspaceTrust(ctx, cancel, opt.Review, cwd, req, false))
}

func (m *Model) receiveWorkspaceTrust(msg workspaceTrustMsg) tea.Cmd {
	if msg.auto {
		p := &m.workspaceTrust
		if p.request == msg.request {
			p.cancel = nil
			if msg.err == nil && validWorkspaceTrustPreview(msg.preview) && !msg.preview.Trusted && !msg.preview.Dismissed {
				cp := msg.preview
				p.pending = &cp
				return m.syncWorkspaceTrust()
			}
		}
		return nil
	}
	if m.overlay.Kind() != OverlayWorkspaceTrust || m.overlay.trust.request != msg.request {
		return nil
	}
	w := &m.overlay.trust
	w.cancel = nil
	if w.cwd != m.workspaceTrustCWD() {
		w.decide = nil
		w.notice = "Workspace changed · reopen /trust"
		return nil
	}
	if !msg.decision {
		w.apply(msg.preview, msg.err)
		return nil
	}
	if msg.err != nil {
		w.notice = "Could not save workspace trust · reopen /trust"
		return nil
	}
	m.overlay.Close()
	if msg.granted {
		m.store.Notice = "Workspace trusted"
		m.store.NoticeRole = theme.RoleSuccess
		var cmds []tea.Cmd
		if m.store.ActiveThreadID.Valid() {
			cmds = append(cmds, m.startGitDiffWatch(m.store.ActiveThreadID, ""))
		} else if cwd := m.store.FocusedWorkspaceCWD(); cwd != "" {
			cmds = append(cmds, m.startGitDiffWatch("", cwd))
		}
		if cwd := m.store.FocusedWorkspaceCWD(); cwd != "" {
			m.plansFeed.stop()
			m.plansFeedCWD = ""
			cmds = append(cmds, m.startPlansWatch(cwd))
		}
		return tea.Batch(cmds...)
	}
	return nil
}

func (m *Model) handleWorkspaceTrustKey(msg tea.KeyPressMsg) tea.Cmd {
	k := msg.String()
	grant := k == "t"
	if k != "n" && k != "esc" && !grant {
		return nil
	}
	w := &m.overlay.trust
	if w.cancel != nil {
		if k == "esc" {
			m.overlay.Close()
		}
		return nil
	}
	if w.decide == nil {
		if k == "esc" {
			m.overlay.Close()
		}
		return nil
	}
	if w.cwd != m.workspaceTrustCWD() {
		if k == "esc" {
			m.overlay.Close()
			return nil
		}
		w.decide = nil
		w.notice = "Workspace changed · reopen /trust"
		return nil
	}
	if grant && !w.grantVisible {
		return nil
	}
	decide := w.decide
	w.decide = nil
	w.grantVisible = false
	ctx, cancel := context.WithTimeout(m.ctx, workspaceTrustTimeout)
	w.cancel = cancel
	req := w.request
	return func() tea.Msg {
		defer cancel()
		return workspaceTrustMsg{request: req, decision: true, granted: grant, err: decide(ctx, grant)}
	}
}

func (m *Model) renderWorkspaceTrust(width, height int, layout LayoutMode) []string {
	if m.mainMode != MainThread {
		return m.overlay.ViewLines(m.store, &m.palette, width, height)
	}
	tv := &m.threadView
	tv.archiveDock = true
	defer func() { tv.archiveDock = false }()
	rows := tv.ViewLines(m.store, &m.palette, m.focus, m.now, layout)
	available := min(tv.vpHeight, max(0, height-tv.vpStartY))
	if available == 0 {
		m.overlay.trust.grantVisible = false
		return rows
	}
	end := tv.vpStartY + available
	panelH := m.overlay.workspaceTrustPanelHeight(width, available)
	panel := m.overlay.ViewLines(m.store, &m.palette, width, panelH)
	for i, line := range panel {
		rows[end-len(panel)+i] = theme.Surface(line, m.palette.PanelInk)
	}
	return rows
}

func (o *OverlayModel) workspaceTrustPanelHeight(width, available int) int {
	if available <= 0 {
		return 0
	}
	innerW := max(1, width-2)
	wt := &o.trust
	desiredBody := 3
	switch {
	case wt.cancel != nil:
		desiredBody = 1
	case wt.decide != nil || wt.trusted:
		access := strings.Split(ansi.Wrap("Tools, file browsing, and Git (whole checkout)", innerW, ""), "\n")
		pathLines := 1
		if wt.path != "" {
			pathLines = len(strings.Split(ansi.Hardwrap(wt.path, innerW, true), "\n"))
		}
		desiredBody = len(access) + pathLines
		if !wt.trusted {
			desiredBody += 2 // blank separator + consequence line
		}
	default:
		desiredBody = 4
		if wt.notice != "" {
			desiredBody++
		}
	}
	// Overlay shell chrome uses 2 header rows + up to 2 footer rows.
	desired := desiredBody + 4
	if desired < 6 {
		desired = 6
	}
	return min(available, desired)
}

func (o *OverlayModel) workspaceTrustPanelContent(pal *theme.Palette, width, height int) (title, right, footer string, body []string) {
	wt := &o.trust
	wt.grantVisible = false
	title = "Workspace trust"
	footer = "esc back"
	footerH := min(2, max(0, height-2))
	bodyH := max(0, height-2-footerH)
	innerW := max(1, width-2)

	if wt.cancel != nil {
		status := "Checking workspace trust…"
		if wt.path != "" {
			status = "Saving workspace trust…"
		}
		return title, "", footer, []string{"  " + pal.Ink(theme.RoleQuiet, text.Truncate(status, innerW))}
	}

	if wt.decide != nil || wt.trusted {
		title = "Trusted workspace"
		if !wt.trusted {
			title = "Trust this workspace?"
			footer = "n not now  esc back"
		}
		access := strings.Split(ansi.Wrap("Tools, file browsing, and Git (whole checkout)", innerW, ""), "\n")
		for _, line := range access {
			if len(body) >= bodyH {
				break
			}
			body = append(body, "  "+pal.Ink(theme.RoleQuiet, line))
		}
		room := bodyH - len(body)
		consequencePlain := "t trust  Allow access to this checkout"
		consequenceNeed := 0
		if !wt.trusted {
			consequenceNeed = 1
		}
		if room > consequenceNeed && wt.path != "" {
			pathLines := strings.Split(ansi.Hardwrap(wt.path, innerW, true), "\n")
			if len(pathLines)+consequenceNeed <= room {
				for _, line := range pathLines {
					body = append(body, "  "+line)
				}
				if !wt.trusted {
					if text.Width(consequencePlain) <= innerW {
						if len(body)+2 <= bodyH {
							body = append(body, "")
						}
						body = append(body, "  "+pal.Ink(theme.RoleStrong, "t trust")+"  "+pal.Ink(theme.RoleQuiet, "Allow access to this checkout"))
						wt.grantVisible = true
						footer = "t trust  n not now  esc back"
					} else if len(body) < bodyH {
						body = append(body, "  "+pal.Ink(theme.RoleQuiet, text.Truncate("Enlarge terminal to trust", innerW)))
					}
				}
				return title, "", footer, body
			}
		}
		if len(body) < bodyH {
			body = append(body, "  "+pal.Ink(theme.RoleQuiet, text.Truncate("Full path does not fit · enlarge terminal", innerW)))
		}
		return title, "", footer, body
	}

	if wt.notice != "" && len(body) < bodyH {
		body = append(body, "  "+pal.Ink(theme.RoleWarning, text.Truncate(wt.notice, innerW)))
	}
	if len(body) < bodyH {
		body = append(body, "  "+pal.Ink(theme.RoleQuiet, text.Truncate("On the backend host, run:", innerW)))
	}
	for _, line := range strings.Split(ansi.Wrap("hush trust grant --cwd PATH", innerW, ""), "\n") {
		if len(body) >= bodyH {
			break
		}
		body = append(body, "  "+pal.Ink(theme.RoleQuiet, line))
	}
	if wt.cwd != "" && len(body) < bodyH {
		quoted := "PATH = " + strconv.QuoteToGraphic(wt.cwd)
		body = append(body, "  "+pal.Ink(theme.RoleQuiet, text.Truncate(quoted, innerW)))
	}
	return title, "", footer, body
}
