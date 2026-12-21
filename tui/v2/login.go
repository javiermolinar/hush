package v2

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/javiermolinar/hush/tui/internal/text"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

// ProviderLoginChoice describes one locally selectable OAuth provider.
type ProviderLoginChoice struct {
	ID          string
	Label       string
	Description string
}

// ProviderLoginOptions is supplied by the local host, never the backend socket.
// Command prepares a trusted interactive command for a selected provider ID.
// It runs off the update loop and must leave terminal input and output to the
// shell. Bind the process to the supplied lifetime, not to preparation work.
type ProviderLoginOptions struct {
	Providers []ProviderLoginChoice
	Command   func(context.Context, string) (*exec.Cmd, error)
}

// StartProviderLoginMsg requests launching the local interactive OAuth login
// flow for a provider selected from the picker.
type StartProviderLoginMsg struct {
	ProviderID string
}

type providerLoginPreparedMsg struct {
	provider string
	cmd      *exec.Cmd
	err      error
}

type providerLoginFinishedMsg struct {
	provider string
	err      error
}

// Test seam for inspecting tea.ExecProcess invocation without spawning a TTY child.
var execLoginProcess = func(cmd *exec.Cmd, fn tea.ExecCallback) tea.Cmd {
	return tea.ExecProcess(cmd, fn)
}

const maxLoginProviders = 64

func cloneProviderLogin(opts *ProviderLoginOptions) *ProviderLoginOptions {
	if opts == nil {
		return nil
	}
	copyOpts := *opts
	n := min(len(opts.Providers), maxLoginProviders)
	copyOpts.Providers = slices.Clone(opts.Providers[:n])
	return &copyOpts
}

func (m *Model) providerLoginAvailable() bool {
	return m.opts.ProviderLogin != nil && m.opts.ProviderLogin.Command != nil && len(m.opts.ProviderLogin.Providers) > 0
}

func (m *Model) openProviderLogin() tea.Cmd {
	if !m.providerLoginAvailable() {
		return nil
	}
	m.overlay.OpenProviderLogin(m.opts.ProviderLogin.Providers)
	return m.setFocus(FocusComposer)
}

func (m *Model) startProviderLogin(id string) tea.Cmd {
	if !m.providerLoginAvailable() {
		return nil
	}
	label := ""
	for _, p := range m.opts.ProviderLogin.Providers {
		if p.ID == id {
			label = text.Truncate(text.OneLine(p.Label), 256)
			if label == "" {
				label = text.Truncate(text.OneLine(p.ID), 256)
			}
			break
		}
	}
	if label == "" {
		return nil
	}
	m.overlay.Close()
	m.store.Notice = "Preparing sign-in for " + label + "…"
	m.store.NoticeRole = theme.RoleQuiet
	prepare, life := m.opts.ProviderLogin.Command, m.ctx
	return func() tea.Msg {
		cmd, err := prepare(life, id)
		return providerLoginPreparedMsg{provider: label, cmd: cmd, err: err}
	}
}

func (m *Model) handleProviderLoginPrepared(msg providerLoginPreparedMsg) tea.Cmd {
	if msg.err != nil {
		m.store.Notice = text.OneLine(msg.err.Error())
		m.store.NoticeRole = theme.RoleError
		return nil
	}
	if msg.cmd == nil {
		m.store.Notice = "Provider sign-in unavailable"
		m.store.NoticeRole = theme.RoleWarning
		return nil
	}
	provider := msg.provider
	// Bubble Tea releases and restores the terminal. Auth input never goes
	// through the composer, a Tea message, or the SDK.
	return execLoginProcess(msg.cmd, func(err error) tea.Msg {
		return providerLoginFinishedMsg{provider: provider, err: err}
	})
}

func (m *Model) handleProviderLoginFinished(msg providerLoginFinishedMsg) tea.Cmd {
	if msg.err == nil {
		m.store.Notice = "Signed in to " + msg.provider
		m.store.NoticeRole = theme.RoleSuccess
		if m.backend != nil && (m.store.ActiveThreadID.Valid() || m.canSearchModelCatalog()) {
			return m.loadCatalogCmd("", 0)
		}
		return nil
	}
	var exit *exec.ExitError
	if errors.As(msg.err, &exit) && exit.ExitCode() == 130 {
		m.store.Notice = "Sign-in cancelled"
		m.store.NoticeRole = theme.RoleWarning
		return nil
	}
	m.store.Notice = "Sign-in failed. Check the terminal output or retry from the shell."
	m.store.NoticeRole = theme.RoleError
	return nil
}

func (o *OverlayModel) OpenProviderLogin(providers []ProviderLoginChoice) {
	o.Close()
	o.kind = OverlayProviderLogin
	o.loginProviders = slices.Clone(providers)
}

func (o OverlayModel) filteredLoginProviders() []ProviderLoginChoice {
	q := strings.ToLower(strings.TrimSpace(o.query))
	if q == "" {
		return o.loginProviders
	}
	var out []ProviderLoginChoice
	for _, p := range o.loginProviders {
		hay := strings.ToLower(p.Label + " " + p.ID + " " + p.Description)
		if strings.Contains(hay, q) {
			out = append(out, p)
		}
	}
	return out
}

func (o OverlayModel) updateProviderLogin(k tea.KeyPressMsg) (OverlayModel, tea.Cmd) {
	items := o.filteredLoginProviders()
	switch k.String() {
	case "esc":
		return o, func() tea.Msg { return CloseOverlayMsg{} }
	case "up":
		if o.cursor > 0 {
			o.cursor--
		}
		return o, nil
	case "down":
		if o.cursor+1 < len(items) {
			o.cursor++
		}
		return o, nil
	case "enter", "tab":
		if o.cursor >= 0 && o.cursor < len(items) {
			id := items[o.cursor].ID
			return o, func() tea.Msg { return StartProviderLoginMsg{ProviderID: id} }
		}
		return o, nil
	}
	o.handleFilterKey(k)
	return o, nil
}
