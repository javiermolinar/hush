package v2

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/markdown"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

func clickMainSubstring(t *testing.T, m *Model, substr string) tea.Cmd {
	t.Helper()
	_ = m.View()
	for y, line := range m.threadView.renderedLines {
		plain := ansi.Strip(line)
		if idx := strings.Index(plain, substr); idx >= 0 {
			col := ansi.StringWidth(plain[:idx])
			originX := m.mainPaneOriginX()
			x := originX + col + 1
			screenY := m.lastTopH + y
			_, pCmd := m.Update(tea.MouseClickMsg{X: x, Y: screenY, Button: tea.MouseLeft})
			_, rCmd := m.Update(tea.MouseReleaseMsg{X: x, Y: screenY, Button: tea.MouseLeft})
			return tea.Batch(pCmd, rCmd)
		}
	}
	t.Fatalf("substring %q not found in rendered main pane:\n%s", substr, ansi.Strip(m.View().Content))
	return nil
}

func TestCodemodeAndBashClickExpandAndLiveStreaming(t *testing.T) {
	t.Run("live_streaming_codemode_click_expand_and_carryover_to_running_and_committed", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
		m.store.SetActiveThread("3")

		st := fb.states["3"]
		st.Window.Entries = []sdk.Entry{
			{
				ID: "100", ThreadID: "3", Kind: "pi.user",
				Messages: []sdk.Message{{Role: "user", TimestampMS: 1700000000000, Blocks: []sdk.Block{{Type: "text", Text: "Inspect go.mod"}}}},
			},
		}
		st.Run = &sdk.Run{TaskID: "500"}
		st.Streaming = &sdk.Streaming{
			Attempt: 1,
			Blocks: []sdk.Block{{
				Type:      "toolCall",
				ID:        "call_cm_live",
				Name:      "codemode",
				Arguments: json.RawMessage(`{"code":"// read module\nconst src = await tools.inspect_file({ path: \"go.mod\" });"}`),
			}},
		}
		st.Tools = nil
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 10, State: st}, m.now)

		// 1. Streaming codemode shows a clickable live row with first non-comment code line preview.
		plain := ansi.Strip(m.View().Content)
		assertFrameGeometry(t, m.View().Content, 140, 34)
		if !strings.Contains(plain, "▸ codemode const src = await tools.inspect_file") || !strings.Contains(plain, "· writing") {
			t.Fatalf("expected collapsed live codemode writing row:\n%s", plain)
		}
		if strings.Contains(plain, "// read module") {
			t.Fatalf("expected full codemode script folded until clicked:\n%s", plain)
		}

		// 2. Clicking the live codemode row expands the streaming JS code.
		clickMainSubstring(t, m, "▸ codemode")
		expanded := ansi.Strip(m.View().Content)
		assertFrameGeometry(t, m.View().Content, 140, 34)
		for _, want := range []string{"▾ codemode · writing", "── js ─", "// read module", `const src = await tools.inspect_file({ path: "go.mod" });`} {
			if !strings.Contains(expanded, want) {
				t.Errorf("expected %q in expanded live streaming codemode:\n%s", want, expanded)
			}
		}

		// 3. Additional streaming tokens update the expanded code immediately.
		st.Streaming.Blocks[0].Arguments = json.RawMessage(`{"code":"// read module\nconst src = await tools.inspect_file({ path: \"go.mod\" });\nreturn src.split(\"\\n\")[0];"}`)
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 11, State: st}, m.now)
		updated := ansi.Strip(m.View().Content)
		if !strings.Contains(updated, `return src.split("\n")[0];`) {
			t.Fatalf("expected updated streaming codemode line to render:\n%s", updated)
		}

		// 4. Transition from streaming -> running preserves expansion by CallID and displays live output.
		st.Window.Entries = append(st.Window.Entries, sdk.Entry{
			ID: "101", ThreadID: "3", Kind: "model",
			Messages: []sdk.Message{{
				Role:        "assistant",
				TimestampMS: 1700000001000,
				Blocks:      []sdk.Block{st.Streaming.Blocks[0]},
			}},
		})
		st.Streaming = nil
		liveOut := "inspecting go.mod...\nmodule github.com/javiermolinar/hush"
		st.Tools = []sdk.Tool{{
			CallID: "call_cm_live",
			Name:   "codemode",
			Status: "running",
			Output: &liveOut,
		}}
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 12, State: st}, m.now)
		running := ansi.Strip(m.View().Content)
		assertFrameGeometry(t, m.View().Content, 140, 34)
		for _, want := range []string{"▾ codemode · running", `return src.split("\n")[0];`, "live output", "module github.com/javiermolinar/hush"} {
			if !strings.Contains(running, want) {
				t.Errorf("expected %q in running codemode:\n%s", want, running)
			}
		}

		// 5. Transition from running -> committed keeps the tool expanded automatically.
		isErr := false
		st.Tools = nil
		st.Run = nil
		st.Window.Entries = append(st.Window.Entries, sdk.Entry{
			ID: "102", ThreadID: "3", Kind: "model",
			Messages: []sdk.Message{{
				Role:        "toolResult",
				TimestampMS: 1700000002000,
				CallID:      "call_cm_live",
				Name:        "codemode",
				IsError:     &isErr,
				Blocks:      []sdk.Block{{Type: "text", Text: "Script completed\nWall time 0.1 seconds\nOutput:\nmodule github.com/javiermolinar/hush"}},
			}},
		})
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 13, State: st}, m.now)
		committed := ansi.Strip(m.View().Content)
		assertFrameGeometry(t, m.View().Content, 140, 34)
		for _, want := range []string{"▾ 1 codemode", "→ codemode const src = await tools.inspect_file", `return src.split("\n")[0];`, "Script completed"} {
			if !strings.Contains(committed, want) {
				t.Errorf("expected %q in committed codemode after live carryover:\n%s", want, committed)
			}
		}

		// 6. Clicking the burst header folds it back.
		clickMainSubstring(t, m, "▾ 1 codemode")
		folded := ansi.Strip(m.View().Content)
		if strings.Contains(folded, "Script completed") || !strings.Contains(folded, "▸ 1 codemode") {
			t.Fatalf("expected clicking burst header to collapse codemode burst:\n%s", folded)
		}
	})

	t.Run("click_single_codemode_and_multi_tool_bash_codemode_bursts", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
		m.store.SetActiveThread("3")

		ok := false
		failed := true
		st := fb.states["3"]
		st.Run = nil
		st.Streaming = nil
		st.Tools = nil
		st.Window.Entries = []sdk.Entry{
			{
				ID: "200", ThreadID: "3", Kind: "pi.user",
				Messages: []sdk.Message{{Role: "user", TimestampMS: 1700000000000, Blocks: []sdk.Block{{Type: "text", Text: "Run checks"}}}},
			},
			// Turn 1: single codemode burst.
			{
				ID: "201", ThreadID: "3", Kind: "model",
				Messages: []sdk.Message{{
					Role: "assistant", TimestampMS: 1700000001000,
					Blocks: []sdk.Block{{
						Type:      "toolCall",
						ID:        "c_single",
						Name:      "codemode",
						Arguments: json.RawMessage(`{"code":"const files = await tools.list_files({ dir: \"tui/v2\" });\nreturn files;"}`),
					}},
				}},
			},
			{
				ID: "202", ThreadID: "3", Kind: "model",
				Messages: []sdk.Message{{
					Role: "toolResult", TimestampMS: 1700000001500, CallID: "c_single", Name: "codemode", IsError: &ok,
					Blocks: []sdk.Block{{Type: "text", Text: "Script completed\nOutput:\nmodel.go\nthread_view.go"}},
				}},
			},
			{
				ID: "203", ThreadID: "3", Kind: "model",
				Messages: []sdk.Message{{
					Role: "assistant", TimestampMS: 1700000002000,
					Blocks: []sdk.Block{{Type: "text", Text: "Listed files, now running tests."}},
				}},
			},
			// Turn 2: multi-tool burst (bash + codemode + failed bash).
			{
				ID: "204", ThreadID: "3", Kind: "model",
				Messages: []sdk.Message{{
					Role: "assistant", TimestampMS: 1700000003000,
					Blocks: []sdk.Block{
						{Type: "toolCall", ID: "c_bash_ok", Name: "bash", Arguments: json.RawMessage(`{"command":"go test ./tui/v2"}`)},
						{Type: "toolCall", ID: "c_cm_multi", Name: "codemode", Arguments: json.RawMessage(`{"code":"return 2 + 2;"}`)},
						{Type: "toolCall", ID: "c_bash_err", Name: "bash", Arguments: json.RawMessage(`{"command":"false"}`)},
					},
				}},
			},
			{
				ID: "205", ThreadID: "3", Kind: "model",
				Messages: []sdk.Message{
					{Role: "toolResult", TimestampMS: 1700000003200, CallID: "c_bash_ok", Name: "bash", IsError: &ok, Blocks: []sdk.Block{{Type: "text", Text: "ok github.com/javiermolinar/hush/tui/v2"}}},
					{Role: "toolResult", TimestampMS: 1700000003400, CallID: "c_cm_multi", Name: "codemode", IsError: &ok, Blocks: []sdk.Block{{Type: "text", Text: "4"}}},
					{Role: "toolResult", TimestampMS: 1700000003600, CallID: "c_bash_err", Name: "bash", IsError: &failed, Blocks: []sdk.Block{{Type: "text", Text: "Command exited with code 1"}}},
				},
			},
		}
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 20, State: st}, m.now)

		// Initially both bursts are folded.
		plain := ansi.Strip(m.View().Content)
		assertFrameGeometry(t, m.View().Content, 140, 34)
		for _, want := range []string{"▸ 1 codemode · const files = await tools.list_files", "▸ ran 2 cmds · 1 codemode · 1 failed"} {
			if !strings.Contains(plain, want) {
				t.Errorf("expected %q when folded:\n%s", want, plain)
			}
		}

		// 1. Clicking the single-item codemode burst expands BOTH burst and code/output in one click.
		clickMainSubstring(t, m, "▸ 1 codemode")
		oneClick := ansi.Strip(m.View().Content)
		for _, want := range []string{"▾ 1 codemode", "→ codemode const files = await tools.list_files", "return files;", "thread_view.go"} {
			if !strings.Contains(oneClick, want) {
				t.Errorf("expected %q after one-click on single codemode burst:\n%s", want, oneClick)
			}
		}

		// 2. Clicking the multi-tool burst expands tool list while keeping individual tool bodies folded.
		clickMainSubstring(t, m, "▸ ran 2 cmds")
		multiOpen := ansi.Strip(m.View().Content)
		for _, want := range []string{"▾ ran 2 cmds · 1 codemode · 1 failed", "→ bash go test ./tui/v2 ▸", "→ codemode return 2 + 2; ▸", "→ bash false · failed ▸"} {
			if !strings.Contains(multiOpen, want) {
				t.Errorf("expected %q in expanded multi-tool burst:\n%s", want, multiOpen)
			}
		}
		if strings.Contains(multiOpen, "ok github.com/javiermolinar/hush/tui/v2") {
			t.Fatalf("expected individual bash output still folded until tool row clicked:\n%s", multiOpen)
		}

		// 3. Click individual bash row -> expands ONLY that bash command & output.
		clickMainSubstring(t, m, "→ bash go test ./tui/v2")
		bashOpen := ansi.Strip(m.View().Content)
		for _, want := range []string{"→ bash go test ./tui/v2 ▾", "── sh ─", "ok github.com/javiermolinar/hush/tui/v2"} {
			if !strings.Contains(bashOpen, want) {
				t.Errorf("expected %q after clicking bash row:\n%s", want, bashOpen)
			}
		}
		if strings.Contains(bashOpen, "Command exited with code 1") {
			t.Fatalf("expected failed bash row still folded:\n%s", bashOpen)
		}

		// 4. Click individual failed bash row -> expands error output too.
		clickMainSubstring(t, m, "→ bash false")
		errOpen := ansi.Strip(m.View().Content)
		if !strings.Contains(errOpen, "Command exited with code 1") || !strings.Contains(errOpen, "error") {
			t.Fatalf("expected failed bash error output after clicking row:\n%s", errOpen)
		}
		assertFrameGeometry(t, m.View().Content, 140, 34)
	})
}

func TestDetailedModeToggleSettingsAndPersistence(t *testing.T) {
	t.Run("slash_detailed_config_leader_and_status_pill", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
		m.store.SetActiveThread("3")

		ok := false
		st := fb.states["3"]
		st.Run = &sdk.Run{TaskID: "600"}
		st.Streaming = &sdk.Streaming{
			Attempt: 1,
			Blocks: []sdk.Block{{
				Type:      "toolCall",
				ID:        "c_stream_det",
				Name:      "codemode",
				Arguments: json.RawMessage(`{"code":"const liveVal = 42;\nreturn liveVal;"}`),
			}},
		}
		st.Tools = nil
		st.Window.Entries = []sdk.Entry{
			{
				ID: "300", ThreadID: "3", Kind: "pi.user",
				Messages: []sdk.Message{{Role: "user", TimestampMS: 1700000000000, Blocks: []sdk.Block{{Type: "text", Text: "Test detailed mode"}}}},
			},
			{
				ID: "301", ThreadID: "3", Kind: "model",
				Messages: []sdk.Message{{
					Role: "assistant", TimestampMS: 1700000001000,
					Blocks: []sdk.Block{{Type: "toolCall", ID: "c_bash_det", Name: "bash", Arguments: json.RawMessage(`{"command":"echo hello-detailed"}`)}},
				}},
			},
			{
				ID: "302", ThreadID: "3", Kind: "model",
				Messages: []sdk.Message{{
					Role: "toolResult", TimestampMS: 1700000001500, CallID: "c_bash_det", Name: "bash", IsError: &ok,
					Blocks: []sdk.Block{{Type: "text", Text: "hello-detailed"}},
				}},
			},
		}
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 30, State: st}, m.now)

		// Folded before /detailed (first line shows in preview, second line and tool output stay hidden).
		before := ansi.Strip(m.View().Content)
		if strings.Contains(before, "return liveVal;") || strings.Contains(before, "── sh ─") {
			t.Fatalf("expected tool contents folded before /detailed:\n%s", before)
		}

		// Enable via /detailed slash command.
		_, cmd := m.Update(SlashCommandMsg{Command: "/detailed", Raw: "/detailed"})
		drainCmds(t, m, cmd, 2)
		if !m.threadView.DetailedTools() {
			t.Fatal("expected /detailed to enable detailed mode")
		}
		detailed := ansi.Strip(m.View().Content)
		assertFrameGeometry(t, m.View().Content, 140, 34)
		for _, want := range []string{"▾ ran 1 cmd", "→ bash echo hello-detailed ▾", "hello-detailed", "▾ codemode · writing", "const liveVal = 42;", "detailed"} {
			if !strings.Contains(detailed, want) {
				t.Errorf("expected %q when detailed mode is on:\n%s", want, detailed)
			}
		}

		// User can still fold an individual tool row while detailed mode stays on.
		clickMainSubstring(t, m, "→ bash echo hello-detailed")
		oneFolded := ansi.Strip(m.View().Content)
		if !strings.Contains(oneFolded, "→ bash echo hello-detailed ▸") || !strings.Contains(oneFolded, "const liveVal = 42;") {
			t.Fatalf("expected individual bash folded while live codemode stayed expanded:\n%s", oneFolded)
		}

		// Toggle off via leader chord ctrl+x i v.
		m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
		m.Update(tea.KeyPressMsg{Text: "i", Code: 'i'})
		m.Update(tea.KeyPressMsg{Text: "v", Code: 'v'})
		if m.threadView.DetailedTools() {
			t.Fatal("expected ctrl+x i v to disable detailed mode")
		}

		// Toggle back on via /config -> row 3 ("Tool details").
		_, cfgCmd := m.Update(SlashCommandMsg{Command: "/config", Raw: "/config"})
		drainCmds(t, m, cfgCmd, 3)
		if m.Overlay() != OverlaySettings {
			t.Fatalf("expected OverlaySettings, got %v", m.Overlay())
		}
		cfgPlain := ansi.Strip(m.View().Content)
		if !strings.Contains(cfgPlain, "Tool details") {
			t.Fatalf("expected Tool details row in /config:\n%s", cfgPlain)
		}
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		_, applyCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
		drainCmds(t, m, applyCmd, 2)
		if !m.threadView.DetailedTools() {
			t.Fatal("expected toggling Tool details in /config to enable detailed mode")
		}
	})

	t.Run("persists_detailed_mode_across_restarts_in_ui_json", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		fb := newFakeBackend()

		m1 := New(context.Background(), fb, Options{CWD: "/work/hush", ThemeName: theme.TerminalName, Fills: FillOff})
		defer m1.Close()
		if m1.threadView.DetailedTools() {
			t.Fatal("expected detailed mode false initially")
		}
		_, cmd := m1.Update(SlashCommandMsg{Command: "/detailed", Raw: "/detailed"})
		drainCmds(t, m1, cmd, 3)
		if !m1.threadView.DetailedTools() {
			t.Fatal("expected detailed mode enabled on m1")
		}
		raw, err := os.ReadFile(filepath.Join(home, ".hush", "state", "ui.json"))
		if err != nil {
			t.Fatalf("expected ui.json written: %v", err)
		}
		if !strings.Contains(string(raw), `"detailedTools":true`) {
			t.Fatalf("expected detailedTools:true in ui.json, got %s", raw)
		}

		m2 := New(context.Background(), fb, Options{CWD: "/work/hush", ThemeName: theme.TerminalName, Fills: FillOff})
		defer m2.Close()
		if !m2.threadView.DetailedTools() {
			t.Fatal("expected fresh model to restore detailedTools=true from ui.json")
		}
	})

	t.Run("sanitizes_control_chars_and_preserves_geometry_across_sizes", func(t *testing.T) {
		enabled := true
		for _, fill := range []FillMode{FillOff, FillOn} {
			m, fb := newGoldenFixtureModel(t, Options{Fills: fill, DetailedTools: &enabled})
			m.store.SetActiveThread("3")
			ok := false
			st := fb.states["3"]
			st.Run = nil
			st.Streaming = nil
			st.Tools = nil
			st.Window.Entries = []sdk.Entry{
				{
					ID: "400", ThreadID: "3", Kind: "model",
					Messages: []sdk.Message{{
						Role: "assistant", TimestampMS: 1700000001000,
						Blocks: []sdk.Block{{
							Type:      "toolCall",
							ID:        "c_ctrl",
							Name:      "codemode",
							Arguments: json.RawMessage(`{"code":"const x = \"\u001b]52;c;bad\u0007\";\nreturn x;"}`),
						}},
					}},
				},
				{
					ID: "401", ThreadID: "3", Kind: "model",
					Messages: []sdk.Message{{
						Role: "toolResult", TimestampMS: 1700000001500, CallID: "c_ctrl", Name: "codemode", IsError: &ok,
						Blocks: []sdk.Block{{Type: "text", Text: "out:\x1b[31mred\x1b[0m\x07"}},
					}},
				},
			}
			m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 40, State: st}, m.now)
			for _, sz := range [][2]int{{140, 34}, {80, 24}, {36, 12}} {
				m.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
				frame := m.View().Content
				assertFrameGeometry(t, frame, sz[0], sz[1])
				if strings.Contains(frame, "\x1b]52;c;bad") {
					t.Fatalf("raw OSC escape leaked into rendered frame at %dx%d", sz[0], sz[1])
				}
			}
			m.Close()
		}
	})
}

func TestScrollBackWithExpandedToolsStreamingAndHistory(t *testing.T) {
	t.Run("mouse_wheel_up_and_pgup_scroll_expanded_codemode_and_live_stream", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 24})
		m.store.SetActiveThread("3")

		var codeLines []string
		for i := range 40 {
			codeLines = append(codeLines, `console.log("line-`+string(rune('A'+i%26))+`");`)
		}
		codeArg, _ := json.Marshal(map[string]string{"code": strings.Join(codeLines, "\n")})
		ok := false
		st := fb.states["3"]
		st.Run = nil
		st.Streaming = nil
		st.Tools = nil
		st.Window.Entries = []sdk.Entry{
			{
				ID: "500", ThreadID: "3", Kind: "pi.user",
				Messages: []sdk.Message{{Role: "user", TimestampMS: 1700000000000, Blocks: []sdk.Block{{Type: "text", Text: "TOP_MARKER_PROMPT"}}}},
			},
			{
				ID: "501", ThreadID: "3", Kind: "model",
				Messages: []sdk.Message{{
					Role: "assistant", TimestampMS: 1700000001000,
					Blocks: []sdk.Block{{Type: "toolCall", ID: "c_scroll", Name: "codemode", Arguments: codeArg}},
				}},
			},
			{
				ID: "502", ThreadID: "3", Kind: "model",
				Messages: []sdk.Message{{
					Role: "toolResult", TimestampMS: 1700000001500, CallID: "c_scroll", Name: "codemode", IsError: &ok,
					Blocks: []sdk.Block{{Type: "text", Text: strings.Repeat("out-line\n", 20)}},
				}},
			},
			{
				ID: "503", ThreadID: "3", Kind: "model",
				Messages: []sdk.Message{{
					Role: "assistant", TimestampMS: 1700000002000,
					Blocks: []sdk.Block{{Type: "text", Text: "BOTTOM_MARKER_REPLY"}},
				}},
			},
		}
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 50, State: st}, m.now)
		_ = m.View()

		// Expand the single codemode burst: its 60+ lines would push its header
		// above the viewport, so H3 pins the viewport to the burst header so the
		// user sees the start of the JS code instead of being jumped past it.
		clickMainSubstring(t, m, "▸ 1 codemode")
		expandedView := ansi.Strip(m.View().Content)
		if !strings.Contains(expandedView, "▾ 1 codemode") || !strings.Contains(expandedView, `console.log("line-A");`) {
			t.Fatalf("expected clicked burst header and start of script to stay visible after expand:\n%s", expandedView)
		}

		// Jump to bottom with End, then verify MouseWheelUp and PgUp scroll back to TOP_MARKER_PROMPT.
		m.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
		atBottom := ansi.Strip(m.View().Content)
		if !strings.Contains(atBottom, "BOTTOM_MARKER_REPLY") || strings.Contains(atBottom, "TOP_MARKER_PROMPT") {
			t.Fatalf("expected End to jump to BOTTOM_MARKER_REPLY:\n%s", atBottom)
		}

		m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
		_ = m.View()
		if m.threadView.vp.AtBottom() {
			t.Fatal("expected PgUp to scroll up from bottom")
		}
		for range 25 {
			m.Update(tea.MouseWheelMsg{X: RailWidth + 10, Y: m.lastTopH + 5, Button: tea.MouseWheelUp})
			_ = m.View()
		}
		scrolled := ansi.Strip(m.View().Content)
		if m.threadView.vp.AtBottom() {
			t.Fatal("expected mouse wheel up to leave bottom")
		}
		if !strings.Contains(scrolled, "TOP_MARKER_PROMPT") {
			t.Fatalf("expected mouse wheel up to reach TOP_MARKER_PROMPT:\n%s", scrolled)
		}
	})

	t.Run("click_live_tool_succeeds_even_when_streaming_rerenders_between_press_and_release", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})
		m.store.SetActiveThread("3")

		st := fb.states["3"]
		st.Window.Entries = []sdk.Entry{{
			ID: "600", ThreadID: "3", Kind: "pi.user",
			Messages: []sdk.Message{{Role: "user", Blocks: []sdk.Block{{Type: "text", Text: "Run script"}}}},
		}}
		st.Run = &sdk.Run{TaskID: "700"}
		st.Streaming = &sdk.Streaming{
			Attempt: 1,
			Blocks: []sdk.Block{{
				Type:      "toolCall",
				ID:        "c_race",
				Name:      "codemode",
				Arguments: json.RawMessage(`{"code":"const a = 1;"}`),
			}},
		}
		st.Tools = nil
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 70, State: st}, m.now)
		_ = m.View()

		// Find coordinates of the live codemode row and send mouse press only.
		var clickX, clickY int
		for y, line := range m.threadView.renderedLines {
			plain := ansi.Strip(line)
			if idx := strings.Index(plain, "▸ codemode"); idx >= 0 {
				clickX = m.mainPaneOriginX() + ansi.StringWidth(plain[:idx]) + 1
				clickY = m.lastTopH + y
				break
			}
		}
		if clickX == 0 {
			t.Fatal("live codemode row not found")
		}
		m.Update(tea.MouseClickMsg{X: clickX, Y: clickY, Button: tea.MouseLeft})

		// Simulate streaming text arriving and re-rendering BEFORE mouse release, bumping TranscriptRev.
		prevRev := m.threadView.TranscriptRev()
		st.Streaming.Blocks = append([]sdk.Block{{Type: "text", Text: "Checking workspace..."}}, st.Streaming.Blocks...)
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 71, State: st}, m.now)
		_ = m.View()
		if m.threadView.TranscriptRev() == prevRev {
			t.Fatal("expected streaming update to bump TranscriptRev between press and release")
		}

		// Release at the same cell must still toggle the captured live tool row.
		m.Update(tea.MouseReleaseMsg{X: clickX, Y: clickY, Button: tea.MouseLeft})
		expanded := ansi.Strip(m.View().Content)
		if !strings.Contains(expanded, "▾ codemode · writing") || !strings.Contains(expanded, "const a = 1;") {
			t.Fatalf("expected live tool click to survive mid-click re-render:\n%s", expanded)
		}
	})

	t.Run("scroll_up_loads_older_history_and_replays_scroll_when_initial_window_fits", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 24})
		m.store.SetActiveThread("3")

		beforeID := sdk.ID("50")
		st := fb.states["3"]
		st.Run = nil
		st.Streaming = nil
		st.Tools = nil
		st.Window = sdk.TranscriptWindow{
			BeforeEntryID: &beforeID,
			Entries: []sdk.Entry{
				{
					ID: "51", ThreadID: "3", Kind: "pi.user",
					Messages: []sdk.Message{{Role: "user", Blocks: []sdk.Block{{Type: "text", Text: "Latest short turn"}}}},
				},
			},
		}
		m.store.HistoryComplete = false
		m.store.OldestEntryID = nil
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 60, State: st}, m.now)
		_ = m.View()

		_, cmd := m.Update(tea.MouseWheelMsg{X: RailWidth + 10, Y: m.lastTopH + 5, Button: tea.MouseWheelUp})
		if cmd == nil {
			t.Fatal("expected MouseWheelUp with unloaded older history to trigger History load even when initial window fits in viewport")
		}

		// Deliver an older page taller than the viewport and verify the queued scroll-up runs automatically.
		var older []sdk.Entry
		for i := 1; i <= 15; i++ {
			older = append(older, sdk.Entry{
				ID: sdk.ID(string(rune('1'+i/10)) + string(rune('0'+i%10))), ThreadID: "3", Kind: "model",
				Messages: []sdk.Message{{Role: "assistant", Blocks: []sdk.Block{{Type: "text", Text: "Older history paragraph\nSecond line of history\nThird line"}}}},
			})
		}
		m.Update(historyLoadedMsg{
			token:    m.threadFeed.token,
			threadID: "3",
			page:     sdk.HistoryPage{ThreadID: "3", Entries: older},
		})
		_ = m.View()
		if m.threadView.vp.AtBottom() {
			t.Fatal("expected queued scroll-up to move viewport off bottom once older history arrived")
		}
	})

	t.Run("minified_output_caps_screen_rows_and_cleans_sgr_and_cr", func(t *testing.T) {
		pal := theme.Palette{NoColor: true}
		md := markdown.Renderer{Palette: &pal}
		hugeLine := strings.Repeat("abcdefghij", 1000) // 10,000 chars on one line
		rows := renderToolDetailLines(md, &pal, 40, "bash", `{"command":"echo hi"}`, "\x1b[32mgreen\x1b[0m\nold\rprogress 100%\n"+hugeLine, false, false)
		// Input code (framed ~3 rows) + output label (1) + capped output rows (<= maxToolOutputRows + 1 marker).
		if len(rows) > maxToolOutputRows+10 {
			t.Fatalf("expected wrapped output capped to screen-row budget, got %d rows", len(rows))
		}
		joined := strings.Join(rows, "\n")
		if strings.Contains(joined, "␛[32m") || !strings.Contains(joined, "green") {
			t.Fatalf("expected SGR stripped cleanly from bash output:\n%s", joined)
		}
		if strings.Contains(joined, "old") || !strings.Contains(joined, "progress 100%") {
			t.Fatalf("expected CR overwrite resolved cleanly:\n%s", joined)
		}
	})
}
