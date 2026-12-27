package v2

import (
	"fmt"
	"image/color"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
	"github.com/javiermolinar/hush/tui/internal/theme"
)

// new28WorkspacePolishFixture builds the full verification fixture:
// 28 workspaces, hush with 155 threads (150+), duplicate thread names
// ("bars rendered"), a subagent thread, and a long 16-finding review result.
func new28WorkspacePolishFixture(t *testing.T) (*Model, time.Time) {
	t.Helper()
	now := time.Date(2026, 4, 10, 12, 19, 17, 0, time.UTC)
	m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "terminal", DisableSpinner: true})
	m.now = now

	var rows []sdk.ThreadDirectoryRow
	var wss []*sdk.ThreadWorkspace
	addRow := func(id, wsID, wsName, cwd, title, status, branch string, ms uint64) {
		rows = append(rows, sdk.ThreadDirectoryRow{
			ID:            sdk.ID(id),
			Title:         title,
			Status:        status,
			LastMessageMS: ms,
			Checkout:      &sdk.ThreadCheckout{Kind: "shared", CWD: cwd, Branch: branch},
		})
		wss = append(wss, &sdk.ThreadWorkspace{ID: wsID, Name: wsName})
	}

	// Workspace 1: hush with 155 threads (including duplicate "bars rendered").
	addRow("3", "ws:hush", "hush", "/work/hush", "bars rendered", "running", "hush/prototype-a-lip-gloss-v2", 900000)
	addRow("2", "ws:hush", "hush", "/work/hush", "v1 opening", "done", "main", 890000)
	addRow("20", "ws:hush", "hush", "/work/hush", "bars rendered", "done", "main", 880000)
	addRow("21", "ws:hush", "hush", "/work/hush", "per-session working", "parked", "main", 870000)
	addRow("22", "ws:hush", "hush", "/work/hush", "theme contrast audit", "done", "main", 860000)
	for i := range 150 {
		id := fmt.Sprintf("%d", 200+i)
		addRow(id, "ws:hush", "hush", "/work/hush", fmt.Sprintf("historic hush task %d", i+1), "done", "main", uint64(500000-i*100))
	}

	// Workspaces 2..28 (total 28 workspaces).
	otherWS := []string{
		"javimolina", "trench-sim", "helix", "infinitecanvas", "bambi-fork",
		"codecrafters", "tensors", "totaldiff", "grafana-app", "enterprise",
		"tempo", "cloud-traces", "default-ws", "go-gantt", "crush-bench",
		"hackathon", "deploy-tools", "gcx", "pr-inbox", "plan-int",
		"grafana", "pi-cmux", "agent-speed", "loki", "mimir", "alloy", "k6",
	}
	for i, name := range otherWS {
		id := fmt.Sprintf("%d", 50+i)
		status := "idle"
		if i == 0 {
			status = "done"
		} else if i == 1 {
			status = "running"
		} else if i == 2 {
			status = "parked"
		}
		addRow(id, "ws:"+name, name, "/work/"+name, name+" main task", status, "main", uint64(800000-i*1000))
	}

	m.store.ApplyDirectory(rows, wss, now)
	// Mark one thread as a subagent thread (must never auto-add to open).
	m.store.Threads["22"].IsSubagent = true

	// Attach long 16-finding review subagent + merged results entry + stopped entry.
	m.store.ApplySubagents("3", sdk.SubagentUpdate{
		Workers: []sdk.Subagent{{
			ID: "166718", Title: "reviewer", CWD: "/work/hush", ReadOnly: true, Status: "ok",
			Model: "anthropic/claude-opus-4-5", Thinking: "high", Text: sampleLongReview,
		}},
	}, now.Add(-134*time.Second))

	st := *m.store.ActiveState
	st.Window.Entries = []sdk.Entry{
		{
			ID: "40", ThreadID: "3", Kind: "pi.user",
			Messages: []sdk.Message{{Role: "user", TimestampMS: uint64(now.UnixMilli()), Blocks: []sdk.Block{{Type: "text", Text: "Continue with the review and apply the fixes."}}}},
		},
		{
			ID: "41", ThreadID: "3", Kind: subagentResultsKind,
			Messages: []sdk.Message{{Role: "assistant", TimestampMS: uint64(now.UnixMilli()), Blocks: []sdk.Block{{Type: "text", Text: "Subagent results\nSubagent 166718 · ok"}}}},
		},
		{
			ID: "42", ThreadID: "3", Kind: "pi.user",
			Messages: []sdk.Message{{Role: "user", TimestampMS: uint64(now.UnixMilli()), Blocks: []sdk.Block{{Type: "text", Text: subagentMergePrompt}}}},
		},
		{
			ID: "43", ThreadID: "3", Kind: "model",
			Messages: []sdk.Message{{
				Role:        "assistant",
				TimestampMS: uint64(now.UnixMilli()),
				StopReason:  "aborted",
				Blocks:      []sdk.Block{{Type: "text", Text: "# 1. Bugs & Edge Cases\n\n## P1 · High Priority\n\nApplied initial patch."}},
			}},
		},
	}
	m.store.SetActiveThread("3")
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 200, State: st}, now)
	m.store.ApplyPlanActivity("3", sdk.PlanActivityUpdate{
		Run: &sdk.PlanActivityRun{
			PlanRunRecord: sdk.PlanRunRecord{ID: "run-1", ThreadID: "3", Revision: 3, State: "running"},
			PlanID:        "p-run-1",
			Title:         "Apply review simplifications",
		},
	})
	m.rail.Sync(m.store)
	return m, now
}

func TestPhase5FullVerificationMatrix(t *testing.T) {
	profiles := []struct {
		name    string
		profile colorprofile.Profile
		light   bool
		bg, fg  color.NRGBA
	}{
		{"dark-truecolor", colorprofile.TrueColor, false, theme.RGB(0x0e1116), theme.RGB(0xe7edf2)},
		{"light-truecolor", colorprofile.TrueColor, true, theme.RGB(0xf8f9fb), theme.RGB(0x1b2230)},
		{"dark-256", colorprofile.ANSI256, false, theme.RGB(0x0e1116), theme.RGB(0xe7edf2)},
		{"light-256", colorprofile.ANSI256, true, theme.RGB(0xf8f9fb), theme.RGB(0x1b2230)},
	}

	for _, pf := range profiles {
		t.Run(pf.name, func(t *testing.T) {
			m, now := new28WorkspacePolishFixture(t)
			defer m.Close()

			m.Update(tea.ColorProfileMsg{Profile: pf.profile})
			m.Update(tea.BackgroundColorMsg{Color: pf.bg})
			m.Update(tea.ForegroundColorMsg{Color: pf.fg})

			checkFrame := func(label string, w, h int) (string, string) {
				t.Helper()
				m.Update(tea.WindowSizeMsg{Width: w, Height: h})
				v := m.View()
				assertFrameGeometry(t, v.Content, w, h)
				if pf.profile == colorprofile.ANSI256 {
					if strings.Contains(v.Content, "38;2;") || strings.Contains(v.Content, "48;2;") {
						t.Fatalf("%s/%s: ANSI256 leaked 24-bit RGB escapes", pf.name, label)
					}
				}
				return v.Content, ansi.Strip(v.Content)
			}

			// Verify 28 workspaces, 150+ threads -> "older · 150", duplicate "bars rendered ·2",
			// subagent thread "22" excluded from open.
			if len(m.store.Workspaces) != 28 {
				t.Fatalf("expected 28 workspaces, got %d", len(m.store.Workspaces))
			}
			m.store.AddOpenThread("22")
			for _, o := range m.store.OpenThreads() {
				if o.ThreadID == "22" {
					t.Fatal("subagent thread 22 must not be auto-added to open")
				}
			}

			// 1. Wide (180x36) with 1 open row + folded subagent card + stopped marker + older · 150.
			_, widePlain := checkFrame("wide-open-1", 180, 36)
			for _, want := range []string{"28", "bars rendered ·2", "older · 150", "▸ reviewer · opus 4.5 · ok", "23 lines", "■ stopped ·"} {
				if !strings.Contains(widePlain, want) {
					t.Errorf("%s wide missing %q", pf.name, want)
				}
			}

			// 2. Open with 0 rows (dismiss current thread).
			m.store.DismissOpenThread("3")
			m.rail.Sync(m.store)
			_, open0Plain := checkFrame("open-0", 180, 36)
			if strings.Contains(open0Plain, "▾ open") || strings.Contains(open0Plain, "▸ open") {
				t.Errorf("%s: expected open row hidden when empty", pf.name)
			}

			// 3. Open with 7 rows and 9 rows (+1 more cap) + collapsed summary + strip/title parity.
			m.store.SetActiveThread("50") // view thread 50 once so finishing later marks it unread in `open`
			m.store.SetActiveThread("3")
			for _, id := range []sdk.ID{"3", "2", "20", "21", "50", "51", "52"} {
				m.store.AddOpenThread(id)
			}
			m.store.MarkUnreadAt("50", now)
			m.rail.Sync(m.store)
			_, open7Plain := checkFrame("open-7", 180, 36)
			if strings.Contains(open7Plain, "+1 more") {
				t.Errorf("%s: 7 open rows must not show +N more", pf.name)
			}
			for _, id := range []sdk.ID{"53", "54"} {
				m.store.AddOpenThread(id)
			}
			m.rail.Sync(m.store)
			_, open9Plain := checkFrame("open-9", 180, 36)
			if !strings.Contains(open9Plain, "+1 more") {
				t.Errorf("%s: 9 open rows must cap at 8 with '+1 more'", pf.name)
			}

			// Collapsed `open` summary matches narrow strip counts and window title state.
			m.store.OpenRowExpanded = false
			m.rail.Sync(m.store)
			_, collapsedPlain := checkFrame("open-collapsed", 180, 36)
			inOpen, runOpen, unreadOpen := m.store.AttentionCounts()
			if inOpen == 0 || runOpen == 0 || unreadOpen == 0 {
				t.Fatalf("expected non-zero open counts, got (%d,%d,%d)", inOpen, runOpen, unreadOpen)
			}
			if !strings.Contains(collapsedPlain, fmt.Sprintf("◐%d ⏎%d ✓%d", runOpen, inOpen, unreadOpen)) {
				t.Errorf("%s: collapsed open summary missing expected counts", pf.name)
			}

			// 4. Narrow mode (90x26): unified Chrome header (HUSH + dot, breadcrumb, ctx/tok/$),
			//    no full-width footer bar, drawer overlays body only.
			_ = inOpen
			_ = runOpen
			_ = unreadOpen
			m.store.OpenRowExpanded = true
			m.rail.Sync(m.store)
			_, narrowPlain := checkFrame("narrow", 90, 26)
			narrowLines := strings.Split(narrowPlain, "\n")
			narrowHdr := narrowLines[0]
			for _, want := range []string{"HUSH", "●", "bars rendered · hush", "ctx", "$25.12"} {
				if !strings.Contains(narrowHdr, want) {
					t.Errorf("%s narrow header missing %q: %q", pf.name, want, narrowHdr)
				}
			}
			if strings.Contains(narrowHdr, "tab") {
				t.Errorf("%s narrow header must not contain 'tab': %q", pf.name, narrowHdr)
			}
			if !strings.Contains(narrowLines[len(narrowLines)-2], "Message…  ·  ? keys") {
				t.Errorf("%s narrow composer placeholder missing '? keys': %q", pf.name, narrowLines[len(narrowLines)-2])
			}
			// Window title derives from the exact same store attention state.
			totIn, totRun, _ := m.store.TotalAttentionCounts()
			wantTitle := fmt.Sprintf("hush ⏎%d ◐%d", totIn, totRun)
			if got := m.View().WindowTitle; got != wantTitle {
				t.Errorf("%s WindowTitle = %q, want %q", pf.name, got, wantTitle)
			}

			// Drawer open in narrow mode: overlays ONLY body below header, rail last row shows contextual hints.
			m.setFocus(FocusRail)
			_, drawerPlain := checkFrame("narrow-drawer", 90, 26)
			drawerLines := strings.Split(drawerPlain, "\n")
			if !strings.Contains(drawerLines[0], "bars rendered · hush") {
				t.Errorf("%s narrow drawer must not cover top header: %q", pf.name, drawerLines[0])
			}
			if !strings.Contains(drawerLines[len(drawerLines)-1], "↵ open") || !strings.Contains(drawerLines[len(drawerLines)-1], "r rename") {
				t.Errorf("%s narrow drawer rail last row missing contextual hints: %q", pf.name, drawerLines[len(drawerLines)-1])
			}

			// 5. Tiny mode (52x20).
			m.setFocus(FocusComposer)
			checkFrame("tiny", 52, 20)

			// 6. Rail focused (wide 180x36).
			m.setFocus(FocusRail)
			checkFrame("rail-focused", 180, 36)

			// 7. Expanded subagent card.
			m.setFocus(FocusComposer)
			m.threadView.toggleSubagentCard(cardToggle{id: cardID{entry: "41", worker: "166718"}})
			_, expCardPlain := checkFrame("subagent-expanded", 180, 36)
			if !strings.Contains(expCardPlain, "▾ reviewer · opus 4.5 · ok") || !strings.Contains(expCardPlain, "+15 more · alt+f full report") {
				t.Errorf("%s expanded subagent card missing expected lines", pf.name)
			}

			// 8. Ctx colour steps (70% Dim, 82% Amber, 95% Red).
			for _, pct := range []uint64{140000, 164000, 190000} {
				rep := pct
				m.store.ApplyIntro(sdk.IntroReport{Context: &sdk.IntroContext{Window: 200000, ReportedTokens: &rep}})
				checkFrame(fmt.Sprintf("ctx-%d", pct/2000), 180, 36)
			}

			// 9. Plan view (160x34).
			m.Update(OpenPlanMsg{PlanID: "p-run-1"})
			checkFrame("plan-view", 160, 34)
		})
	}
}
