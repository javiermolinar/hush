package v2

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

func runCatalogCmd(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	queue := []tea.Cmd{cmd}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == nil {
			continue
		}
		msg := cur()
		if msg == nil {
			continue
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			queue = append(queue, batch...)
			continue
		}
		switch msg.(type) {
		case tickMsg, dirRefreshTickMsg:
			continue
		}
		_, next := m.Update(msg)
		if next != nil {
			queue = append(queue, next)
		}
	}
}

func typePickerQuery(t *testing.T, m *Model, query string) tea.Cmd {
	t.Helper()
	var last tea.Cmd
	for _, r := range query {
		_, cmd := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		if cmd == nil {
			continue
		}
		msg := cmd()
		if msg != nil {
			_, last = m.Update(msg)
		}
	}
	return last
}

func TestModelPickerSearchesOpenRouterBeyondFirst64Models(t *testing.T) {
	oldDelay := catalogSearchDelay
	catalogSearchDelay = 0
	t.Cleanup(func() { catalogSearchDelay = oldDelay })

	m, fb := newGoldenFixtureModel(t, Options{})
	defer m.Close()
	m.Update(helloMsg{hello: sdk.Hello{Version: 1, Epoch: "e1", Capabilities: map[string]uint64{
		"modelCatalog": sdk.ModelCatalogDraftVersion,
	}}})
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

	cur := sdk.Model{Provider: "anthropic", ModelID: "claude-opus-4"}
	rows := make([]sdk.ModelCatalogRow, 0, sdk.ModelCatalogLimit+4)
	rows = append(rows, sdk.ModelCatalogRow{
		Model: cur, Label: "Claude Opus 4", Available: true, ThinkingLevels: allThinkingLevels,
	})
	for i := 1; i < sdk.ModelCatalogLimit+2; i++ {
		rows = append(rows, sdk.ModelCatalogRow{
			Model:          sdk.Model{Provider: "openai", ModelID: fmt.Sprintf("gpt-fill-%02d", i)},
			Label:          fmt.Sprintf("GPT Fill %02d", i),
			Available:      true,
			ThinkingLevels: []string{"off", "medium", "high"},
		})
	}
	openRouterModel := sdk.Model{Provider: "openrouter", ModelID: "moonshotai/kimi-k3.1-pro"}
	rows = append(rows, sdk.ModelCatalogRow{
		Model:          openRouterModel,
		Label:          "Kimi K3.1 Pro",
		Available:      true,
		ThinkingLevels: []string{"off", "low", "medium", "high"},
	})
	fb.catalog = sdk.ModelCatalog{Current: &cur, Default: cur, Models: rows}

	// Initial open fetches only the capped 64-row default page (no OpenRouter yet).
	_, openCmd := m.Update(tea.KeyPressMsg{Code: 'l', Mod: tea.ModCtrl})
	runCatalogCmd(t, m, openCmd)
	if m.Overlay() != OverlayModelPicker {
		t.Fatalf("expected OverlayModelPicker, got %v", m.Overlay())
	}
	initial := ansi.Strip(m.View().Content)
	if strings.Contains(initial, "Kimi K3.1 Pro") || strings.Contains(initial, "openrouter") {
		t.Fatalf("expected OpenRouter model to be past the first 64 rows:\n%s", initial)
	}

	// Typing a subsequence query searches the backend and reveals OpenRouter models.
	searchCmd := typePickerQuery(t, m, "or kimi")
	if searchCmd == nil {
		t.Fatal("expected backend search command on query change")
	}
	runCatalogCmd(t, m, searchCmd)

	plain := ansi.Strip(m.View().Content)
	if !strings.Contains(plain, "Kimi K3.1 Pro") || !strings.Contains(plain, "openrouter") {
		t.Fatalf("expected OpenRouter model after backend search:\n%s", plain)
	}

	// Pressing Enter selects the OpenRouter model with a compatible thinking level.
	_, applyCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	runCatalogCmd(t, m, applyCmd)
	if m.store.NoticeRole == theme.RoleError {
		t.Fatalf("unexpected error notice: %q", m.store.Notice)
	}
	if len(fb.configured) == 0 || fb.configured[len(fb.configured)-1] != "3:openrouter/moonshotai/kimi-k3.1-pro@medium" {
		t.Fatalf("expected OpenRouter selection configured, got %#v", fb.configured)
	}
}

func TestModelPickerIgnoresStaleSearchResults(t *testing.T) {
	oldDelay := catalogSearchDelay
	catalogSearchDelay = 0
	t.Cleanup(func() { catalogSearchDelay = oldDelay })

	m, fb := newGoldenFixtureModel(t, Options{})
	defer m.Close()
	m.Update(helloMsg{hello: sdk.Hello{Version: 1, Epoch: "e1", Capabilities: map[string]uint64{
		"modelCatalog": sdk.ModelCatalogDraftVersion,
	}}})
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

	cur := sdk.Model{Provider: "anthropic", ModelID: "claude-opus-4"}
	first := sdk.Model{Provider: "openrouter", ModelID: "stale/model"}
	second := sdk.Model{Provider: "openrouter", ModelID: "fresh/kimi"}
	fb.searchCatalogFn = func(_ context.Context, _ sdk.ID, q string) (sdk.ModelCatalog, error) {
		switch q {
		case "o":
			return sdk.ModelCatalog{Current: &cur, Default: cur, Models: []sdk.ModelCatalogRow{
				{Model: first, Label: "Stale Model", Available: true, ThinkingLevels: []string{"off", "high"}},
			}}, nil
		case "or":
			return sdk.ModelCatalog{Current: &cur, Default: cur, Models: []sdk.ModelCatalogRow{
				{Model: second, Label: "Fresh Kimi", Available: true, ThinkingLevels: []string{"off", "high"}},
			}}, nil
		default:
			return sdk.ModelCatalog{Current: &cur, Default: cur, Models: []sdk.ModelCatalogRow{
				{Model: cur, Label: "Claude Opus 4", Available: true, ThinkingLevels: allThinkingLevels},
			}}, nil
		}
	}

	_, openCmd := m.Update(tea.KeyPressMsg{Code: 'l', Mod: tea.ModCtrl})
	runCatalogCmd(t, m, openCmd)

	// Start first search ("o") without delivering its result yet, then type "r" ("or").
	_, cmd1 := m.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	_, search1 := m.Update(cmd1())
	// Capture first message before starting the second search cancels its context.
	staleMsg := search1()

	_, cmd2 := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	_, search2 := m.Update(cmd2())
	runCatalogCmd(t, m, search2)

	// Late delivery of the first search must not clobber the newer results.
	m.Update(staleMsg)

	plain := ansi.Strip(m.View().Content)
	if !strings.Contains(plain, "Fresh Kimi") || strings.Contains(plain, "Stale Model") {
		t.Fatalf("expected fresh results preserved against stale response:\n%s", plain)
	}
}

func TestModelPickerFallsBackToLocalFilterOnV1Catalog(t *testing.T) {
	oldDelay := catalogSearchDelay
	catalogSearchDelay = 0
	t.Cleanup(func() { catalogSearchDelay = oldDelay })

	m, fb := newGoldenFixtureModel(t, Options{})
	defer m.Close()
	m.Update(helloMsg{hello: sdk.Hello{Version: 1, Epoch: "e1", Capabilities: map[string]uint64{
		"modelCatalog": sdk.ModelCatalogVersion,
	}}})
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

	_, openCmd := m.Update(tea.KeyPressMsg{Code: 'l', Mod: tea.ModCtrl})
	runCatalogCmd(t, m, openCmd)
	if len(fb.catalogQueries) != 0 {
		t.Fatalf("expected v1 capability not to call SearchModelCatalog, got %#v", fb.catalogQueries)
	}

	searchCmd := typePickerQuery(t, m, "gpt")
	if searchCmd != nil {
		t.Fatal("expected v1 capability to filter locally without backend search")
	}
	plain := ansi.Strip(m.View().Content)
	if !strings.Contains(plain, "GPT-5") || strings.Contains(plain, "Claude Opus 4") {
		t.Fatalf("expected local filter to show only GPT-5:\n%s", plain)
	}
}

func TestDefaultModelPickerUsesDraftCatalogWithoutActiveThread(t *testing.T) {
	oldDelay := catalogSearchDelay
	catalogSearchDelay = 0
	t.Cleanup(func() { catalogSearchDelay = oldDelay })

	fb := newFakeBackend()
	orModel := sdk.Model{Provider: "openrouter", ModelID: "anthropic/claude-sonnet-4"}
	defModel := sdk.Model{Provider: "anthropic", ModelID: "claude-opus-4"}
	fb.catalog = sdk.ModelCatalog{
		Default: defModel,
		Models: []sdk.ModelCatalogRow{
			{Model: defModel, Label: "Claude Opus 4", Available: true, ThinkingLevels: allThinkingLevels},
			{Model: orModel, Label: "Claude Sonnet 4", Available: true, ThinkingLevels: []string{"off", "high"}},
		},
	}

	m := New(t.Context(), fb, Options{NoSaveTheme: true})
	defer m.Close()
	m.Update(helloMsg{hello: sdk.Hello{Version: 1, Epoch: "e1", Capabilities: map[string]uint64{
		"modelCatalog": sdk.ModelCatalogDraftVersion,
	}}})
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

	// No active thread (startup intro screen). Open /config -> Default scope -> Model.
	_, cfgCmd := m.Update(SlashCommandMsg{Command: "/config", Raw: "/config"})
	runCatalogCmd(t, m, cfgCmd)
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	_, openModelCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	runCatalogCmd(t, m, openModelCmd)

	if m.overlay.catalogErr != "" {
		t.Fatalf("expected draft catalog load without active thread, got err %q", m.overlay.catalogErr)
	}
	if len(fb.catalogThreads) == 0 || fb.catalogThreads[0] != "" {
		t.Fatalf("expected draft catalog call with empty thread ID, got %#v", fb.catalogThreads)
	}

	searchCmd := typePickerQuery(t, m, "openrouter")
	runCatalogCmd(t, m, searchCmd)
	_, applyCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	runCatalogCmd(t, m, applyCmd)
	if fb.settings.Model != orModel {
		t.Fatalf("expected default settings model updated to %+v, got %+v", orModel, fb.settings.Model)
	}
}

func TestModelPickerQuerySanitizationAndDebounceCancel(t *testing.T) {
	if got := sanitizeCatalogQuery("open\x00router\u200b/kimi"); got != "openrouter/kimi" {
		t.Fatalf("sanitizeCatalogQuery stripped control/format = %q, want %q", got, "openrouter/kimi")
	}
	long := strings.Repeat("a", 200)
	if got := sanitizeCatalogQuery(long); len(got) != modelCatalogQueryMaxBytes {
		t.Fatalf("sanitizeCatalogQuery length = %d, want %d", len(got), modelCatalogQueryMaxBytes)
	}

	oldDelay := catalogSearchDelay
	catalogSearchDelay = 200 * time.Millisecond
	t.Cleanup(func() { catalogSearchDelay = oldDelay })

	m, fb := newGoldenFixtureModel(t, Options{})
	defer m.Close()
	m.Update(helloMsg{hello: sdk.Hello{Version: 1, Epoch: "e1", Capabilities: map[string]uint64{
		"modelCatalog": sdk.ModelCatalogDraftVersion,
	}}})
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

	_, openCmd := m.Update(tea.KeyPressMsg{Code: 'l', Mod: tea.ModCtrl})
	runCatalogCmd(t, m, openCmd)

	_, keyCmd := m.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	_, debounced := m.Update(keyCmd())

	// Closing overlay cancels the pending debounced search immediately.
	m.Update(CloseOverlayMsg{})
	done := make(chan tea.Msg, 1)
	go func() { done <- debounced() }()
	select {
	case msg := <-done:
		if msg != nil {
			t.Fatalf("expected nil message from canceled debounced search, got %#v", msg)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("debounced search did not cancel promptly on overlay close")
	}
	if len(fb.catalogQueries) != 1 { // only the initial "" load
		t.Fatalf("expected canceled search not to hit backend, got queries %#v", fb.catalogQueries)
	}
}
