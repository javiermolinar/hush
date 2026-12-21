package v2

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

func v2LoginFixture(fn func(context.Context, string) (*exec.Cmd, error)) *ProviderLoginOptions {
	return &ProviderLoginOptions{
		Providers: []ProviderLoginChoice{
			{ID: "openai-codex", Label: "OpenAI Codex", Description: "Browser or device code"},
			{ID: "anthropic", Label: "Anthropic (Claude)", Description: "Browser or copy code"},
		},
		Command: fn,
	}
}

func TestV2ProviderLoginHiddenWithoutOption(t *testing.T) {
	b := newFakeBackend()
	m := New(t.Context(), b, Options{ThemeName: theme.TerminalName, ReducedMotion: true, NoSaveTheme: true})
	t.Cleanup(m.Close)

	m.threadView.composer.SetValue("/lo")
	matches, open := m.threadView.slashSuggestions()
	if !open {
		t.Fatal("expected slash suggestions open for /lo")
	}
	if slices.ContainsFunc(matches, func(a paletteAction) bool { return a.id == "login" }) {
		t.Fatal("attach-only / nil ProviderLogin model offered /login in slash suggestions")
	}

	_, cmd := m.Update(SlashCommandMsg{Command: "/login", Raw: "/login"})
	if cmd != nil || m.Overlay() != OverlayNone {
		t.Fatalf("expected /login rejected when unavailable, overlay=%v cmd=%v", m.Overlay(), cmd)
	}
	if !strings.Contains(m.store.Notice, "Unknown command") {
		t.Fatalf("expected unknown command notice, got %q", m.store.Notice)
	}
}

func TestV2ProviderLoginRejectsArgsAndOpensPicker(t *testing.T) {
	var prepared []string
	b := newFakeBackend()
	m := New(t.Context(), b, Options{
		ThemeName:     theme.TerminalName,
		ReducedMotion: true,
		NoSaveTheme:   true,
		ProviderLogin: v2LoginFixture(func(_ context.Context, id string) (*exec.Cmd, error) {
			prepared = append(prepared, id)
			return exec.Command("/usr/bin/true", id), nil
		}),
	})
	t.Cleanup(m.Close)

	m.threadView.composer.SetValue("/lo")
	matches, open := m.threadView.slashSuggestions()
	if !open || !slices.ContainsFunc(matches, func(a paletteAction) bool { return a.id == "login" }) {
		t.Fatalf("expected /login in slash suggestions, got %+v", matches)
	}

	// Free-form arguments submitted via composer must be rejected without preparing a command.
	m.threadView.composer.SetValue("/login openai-codex")
	_, submitCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if submitCmd == nil {
		t.Fatal("expected SlashCommandMsg from composer submit")
	}
	slashMsg, ok := submitCmd().(SlashCommandMsg)
	if !ok || slashMsg.Command != "/login" || slashMsg.Args != "openai-codex" {
		t.Fatalf("unexpected slash msg: %+v", slashMsg)
	}
	_, cmd := m.Update(slashMsg)
	if cmd != nil || m.Overlay() != OverlayNone || len(prepared) != 0 {
		t.Fatalf("free-form /login arg was not rejected: overlay=%v prepared=%v", m.Overlay(), prepared)
	}
	if !strings.Contains(m.store.Notice, "without arguments") || m.store.NoticeRole != theme.RoleWarning {
		t.Fatalf("unexpected warning notice: %q (%v)", m.store.Notice, m.store.NoticeRole)
	}

	// Bare /login opens the docked provider picker.
	_, _ = m.Update(SlashCommandMsg{Command: "/login", Raw: "/login"})
	if m.Overlay() != OverlayProviderLogin {
		t.Fatalf("expected OverlayProviderLogin, got %v", m.Overlay())
	}
	plain := ansi.Strip(m.View().Content)
	if !strings.Contains(plain, "Sign in to a provider") || !strings.Contains(plain, "OpenAI Codex") || !strings.Contains(plain, "Anthropic (Claude)") {
		t.Fatalf("login picker view missing expected providers:\n%s", plain)
	}
	if len(prepared) != 0 {
		t.Fatalf("opening /login picker must not prepare a command yet: %v", prepared)
	}
}

func TestV2ProviderLoginFlowExecutesCommandAndRefreshesCatalog(t *testing.T) {
	origExec := execLoginProcess
	t.Cleanup(func() { execLoginProcess = origExec })

	var executedCmd *exec.Cmd
	var execCallback tea.ExecCallback
	execLoginProcess = func(cmd *exec.Cmd, fn tea.ExecCallback) tea.Cmd {
		executedCmd = cmd
		execCallback = fn
		return func() tea.Msg { return fn(nil) }
	}

	b := newFakeBackend()
	tid := sdk.ID("1")
	var catalogCalls int
	b.searchCatalogFn = func(_ context.Context, _ sdk.ID, _ string) (sdk.ModelCatalog, error) {
		catalogCalls++
		return sdk.ModelCatalog{
			Models: []sdk.ModelCatalogRow{{Model: sdk.Model{Provider: "anthropic", ModelID: "claude"}, Label: "Claude", Available: true}},
		}, nil
	}

	m := New(t.Context(), b, Options{
		ThreadID:      tid,
		ThemeName:     theme.TerminalName,
		ReducedMotion: true,
		NoSaveTheme:   true,
		ProviderLogin: v2LoginFixture(func(_ context.Context, id string) (*exec.Cmd, error) {
			return exec.Command("/usr/local/bin/hush", "auth", "login", id), nil
		}),
	})
	t.Cleanup(m.Close)
	m.store.ActiveThreadID = tid
	m.store.Capabilities = map[string]uint64{"modelCatalog": sdk.ModelCatalogDraftVersion}

	// Open picker, filter for anthropic, press Enter.
	_, _ = m.Update(SlashCommandMsg{Command: "/login", Raw: "/login"})
	_, _ = m.Update(tea.KeyPressMsg{Code: 'a', Text: "anth"})
	_, selectCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if selectCmd == nil {
		t.Fatal("expected StartProviderLoginMsg on Enter")
	}
	startMsg, ok := selectCmd().(StartProviderLoginMsg)
	if !ok || startMsg.ProviderID != "anthropic" {
		t.Fatalf("unexpected start msg: %+v", startMsg)
	}

	// StartProviderLoginMsg closes overlay and prepares command off the update loop.
	_, prepCmd := m.Update(startMsg)
	if m.Overlay() != OverlayNone || prepCmd == nil {
		t.Fatalf("expected overlay closed and async prepare cmd, overlay=%v cmd=%v", m.Overlay(), prepCmd)
	}
	preparedMsg := prepCmd()
	_, runCmd := m.Update(preparedMsg)
	if runCmd == nil || executedCmd == nil || execCallback == nil {
		t.Fatalf("expected execLoginProcess invoked, cmd=%v", executedCmd)
	}
	if !slices.Equal(executedCmd.Args, []string{"/usr/local/bin/hush", "auth", "login", "anthropic"}) {
		t.Fatalf("unexpected executed args: %v", executedCmd.Args)
	}

	// Successful finish sets notice and refreshes the model catalog.
	finishMsg := runCmd()
	_, refreshCmd := m.Update(finishMsg)
	if m.store.Notice != "Signed in to Anthropic (Claude)" || m.store.NoticeRole != theme.RoleSuccess {
		t.Fatalf("unexpected success notice: %q (%v)", m.store.Notice, m.store.NoticeRole)
	}
	if refreshCmd == nil {
		t.Fatal("expected catalog refresh command after successful login")
	}
	catMsg := refreshCmd()
	_, _ = m.Update(catMsg)
	if catalogCalls != 1 || m.overlay.catalog == nil || len(m.overlay.catalog.Models) != 1 {
		t.Fatalf("expected refreshed catalog after login, calls=%d catalog=%+v", catalogCalls, m.overlay.catalog)
	}

	// Error and prepare-failure recovery leave UI clean.
	_, _ = m.Update(providerLoginPreparedMsg{provider: "Anthropic (Claude)", err: errors.New("boom")})
	if m.store.Notice != "boom" || m.store.NoticeRole != theme.RoleError {
		t.Fatalf("unexpected prepare error notice: %q (%v)", m.store.Notice, m.store.NoticeRole)
	}
	_, _ = m.Update(providerLoginFinishedMsg{provider: "Anthropic (Claude)", err: errors.New("exit status 1")})
	if !strings.Contains(m.store.Notice, "Sign-in failed") || m.store.NoticeRole != theme.RoleError {
		t.Fatalf("unexpected finish error notice: %q (%v)", m.store.Notice, m.store.NoticeRole)
	}
}

func TestV2ProviderLoginPrepareIsNonblockingAndCancelsOnClose(t *testing.T) {
	started := make(chan struct{})
	cancelled := make(chan error, 1)
	b := newFakeBackend()
	m := New(t.Context(), b, Options{
		ThemeName:     theme.TerminalName,
		ReducedMotion: true,
		NoSaveTheme:   true,
		ProviderLogin: v2LoginFixture(func(ctx context.Context, _ string) (*exec.Cmd, error) {
			close(started)
			<-ctx.Done()
			cancelled <- ctx.Err()
			return nil, ctx.Err()
		}),
	})

	// Update must return immediately without running Command inline.
	_, prepCmd := m.Update(StartProviderLoginMsg{ProviderID: "openai-codex"})
	if prepCmd == nil {
		t.Fatal("expected async prepare command")
	}
	select {
	case <-started:
		t.Fatal("Command ran synchronously inside Update")
	default:
	}

	// Running prepCmd off-loop starts Command while Update stays responsive.
	done := make(chan tea.Msg, 1)
	go func() { done <- prepCmd() }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("prepare command did not start")
	}

	// Update handles unrelated events while preparation is blocked.
	_, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	if m.width != 100 || m.height != 30 {
		t.Fatalf("Update did not remain responsive during blocked prepare: %dx%d", m.width, m.height)
	}

	// Closing the model cancels the lifetime context passed to Command.
	m.Close()
	select {
	case err := <-cancelled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("model Close did not cancel in-flight Command preparation")
	}
	msg := <-done
	if prep, ok := msg.(providerLoginPreparedMsg); !ok || !errors.Is(prep.err, context.Canceled) {
		t.Fatalf("unexpected prepared msg after cancel: %+v", msg)
	}
}
