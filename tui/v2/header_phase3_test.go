package v2

import (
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

func TestPhase3HeaderStatusFooterAndTitle(t *testing.T) {
	t.Run("header_plan_chip_subagent_chip_and_click_opens_plan", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "terminal"})
		defer m.Close()
		m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
		m.Update(tea.BackgroundColorMsg{Color: color.NRGBA{0x0e, 0x11, 0x16, 255}})
		m.Update(tea.WindowSizeMsg{Width: 160, Height: 34})

		// Without ActivePlanActivity, no ◇ chip appears in header.
		m.store.ActivePlanActivity = nil
		plainNoPlan := ansi.Strip(m.View().Content)
		headerNoPlan := strings.Split(plainNoPlan, "\n")[0]
		if strings.Contains(headerNoPlan, "◇") {
			t.Fatalf("header must omit plan chip when thread has no plan: %q", headerNoPlan)
		}
		if !strings.Contains(headerNoPlan, "↳ 1") {
			t.Fatalf("expected running subagent chip '↳ 1' in header: %q", headerNoPlan)
		}

		// Attach a plan run to the active thread: ◇ 7/8 appears and is clickable.
		m.store.ApplyPlanActivity("3", sdk.PlanActivityUpdate{
			Run: &sdk.PlanActivityRun{
				PlanRunRecord: sdk.PlanRunRecord{ID: "run-1", ThreadID: "3", Revision: 3, State: "running"},
				PlanID:        "p-run-1",
				Title:         "Apply review simplifications",
			},
		})
		plain := ansi.Strip(m.View().Content)
		header := strings.Split(plain, "\n")[0]
		if !strings.Contains(header, "◇ 7/8") {
			t.Fatalf("expected plan progress chip '◇ 7/8' in header: %q", header)
		}

		// Click ◇ 7/8 chip -> opens plan view.
		idx := strings.Index(header, "◇ 7/8")
		clickX := ansi.StringWidth(header[:idx]) + 1
		_, cmd := m.Update(tea.MouseClickMsg{X: clickX, Y: 0, Button: tea.MouseLeft})
		drainCmds(t, m, cmd, 3)
		if m.mainMode != MainPlan || m.store.ActivePlanID != "p-run-1" {
			t.Fatalf("expected clicking ◇ chip to open p-run-1, got mode=%v plan=%q", m.mainMode, m.store.ActivePlanID)
		}
	})

	t.Run("ctx_bar_color_steps_dim_amber_red", func(t *testing.T) {
		p := theme.Palette{
			Background: theme.RGB(0x0e1116),
			Profile:    colorprofile.TrueColor,
			TrueColor:  true,
		}
		p.Refresh(theme.NamedTheme{Name: theme.TerminalName}, theme.FillOn)

		if got := ctxRole(79); got != theme.RoleQuiet {
			t.Errorf("ctxRole(79) = %v, want RoleQuiet (Dim)", got)
		}
		if got := ctxRole(80); got != theme.RoleWarning {
			t.Errorf("ctxRole(80) = %v, want RoleWarning (Amber)", got)
		}
		if got := ctxRole(91); got != theme.RoleWarning {
			t.Errorf("ctxRole(91) = %v, want RoleWarning (Amber)", got)
		}
		if got := ctxRole(92); got != theme.RoleError {
			t.Errorf("ctxRole(92) = %v, want RoleError (Red)", got)
		}
		bar70 := ctxBar(70, &p)
		if !strings.Contains(bar70, p.Roles[theme.RoleQuiet].Ink.Start) {
			t.Errorf("expected Dim ink for 70%% ctx bar, got %q", bar70)
		}
		bar85 := ctxBar(85, &p)
		if !strings.Contains(bar85, p.Roles[theme.RoleWarning].Ink.Start) {
			t.Errorf("expected Amber ink for 85%% ctx bar, got %q", bar85)
		}
		bar95 := ctxBar(95, &p)
		if !strings.Contains(bar95, p.Roles[theme.RoleError].Ink.Start) {
			t.Errorf("expected Red ink for 95%% ctx bar, got %q", bar95)
		}
	})

	t.Run("status_bar_activity_and_queued_count", func(t *testing.T) {
		m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "terminal"})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

		// Queued steering messages show "+2 queued" on the right and their text under the composer.
		m.store.ActiveState.Queue = []sdk.QueueItem{
			{SubmissionID: "1", Mode: "steer", Text: "first"},
			{SubmissionID: "2", Mode: "steer", Text: "second"},
		}
		plain := ansi.Strip(m.View().Content)
		if !strings.Contains(plain, "+2 queued") {
			t.Fatalf("expected '+2 queued' in status bar:\n%s", plain)
		}
		if !strings.Contains(plain, "↳ steer queued · first") || !strings.Contains(plain, "↳ steer queued · second") {
			t.Fatalf("expected queued steer messages under composer:\n%s", plain)
		}
		if !strings.Contains(plain, "waiting on reviewer") {
			t.Fatalf("expected 'waiting on reviewer' activity text:\n%s", plain)
		}

		// When no subagent is active and bash tool is running, activity shows "running go test".
		m.store.Subagents = nil
		st := *m.store.ActiveState
		st.Tools = []sdk.Tool{{CallID: "c1", Name: "bash", Status: "running"}}
		st.Window = sdk.TranscriptWindow{Entries: []sdk.Entry{{
			ID: "99", ThreadID: "3", Kind: "model",
			Messages: []sdk.Message{{
				Role: "assistant",
				Blocks: []sdk.Block{{
					Type:      "toolCall",
					ID:        "c1",
					Name:      "bash",
					Arguments: []byte(`{"command":"go test ./..."}`),
				}},
			}},
		}}}
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 50, State: st}, m.now)
		badge, act := m.store.ActiveActivityText()
		if badge != "RUNNING" || act != "running go test ./..." {
			t.Fatalf("ActiveActivityText() = (%q, %q), want (RUNNING, running go test ./...)", badge, act)
		}
	})

	t.Run("slash_commands_not_echoed_as_user_message_and_stopped_marker_format", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

		// Submitting /commands opens palette and does NOT submit a user message.
		m.threadView.composer.SetValue("/commands")
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		drainCmds(t, m, cmd, 3)
		if m.Overlay() != OverlayPalette {
			t.Fatalf("expected /commands to open OverlayPalette, got %v", m.Overlay())
		}
		if len(fb.submitted) != 0 {
			t.Fatalf("/commands must not be echoed as a user message, submitted=%+v", fb.submitted)
		}

		// Stopped line formats as "■ stopped · HH:MM" in Dim.
		ts := time.Date(2026, 4, 10, 13, 59, 0, 0, time.Local)
		line := ansi.Strip(renderStoppedLine(&m.palette, uint64(ts.UnixMilli()), 60))
		if !strings.Contains(line, "■ stopped · 13:59") {
			t.Fatalf("unexpected stopped line: %q", line)
		}
	})

	t.Run("window_title_and_optional_attention_notification", func(t *testing.T) {
		t.Setenv("TERM_PROGRAM", "test")
		m, _ := newGoldenFixtureModel(t, Options{NotifyOnAttention: true})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 34})

		v := m.View()
		if !v.ReportFocus {
			t.Fatal("expected ReportFocus enabled on View")
		}
		// Fixture has 1 parked (thread 4) and 2 running (threads 3, 6).
		if v.WindowTitle != "hush ⏎1 ◐2" {
			t.Fatalf("WindowTitle = %q, want %q", v.WindowTitle, "hush ⏎1 ◐2")
		}

		// When unfocused and an open thread transitions to waiting/unread, OSC 9 fires.
		m.store.AddOpenThread("4")
		m.store.Threads["4"].Status = "running"
		m.store.invalidateOpen()
		m.Update(tea.BlurMsg{})
		prev := m.snapshotOpenAttention()
		m.store.Threads["4"].Status = "parked"
		m.store.invalidateOpen()
		notifyCmd := m.notifyOpenTransition(prev)
		if notifyCmd == nil {
			t.Fatal("expected OSC 9 notification cmd when unfocused and open thread becomes waiting")
		}
	})
}

func TestAttentionNotificationOnceInEitherWatchOrder(t *testing.T) {
	t.Setenv("TERM_PROGRAM", "test")
	for _, snapshotFirst := range []bool{false, true} {
		m, fb := newGoldenFixtureModel(t, Options{NotifyOnAttention: true, ReducedMotion: true})
		t.Cleanup(m.Close)
		m.Update(tea.BlurMsg{})
		// No follow-on poll commands: only OSC 9 should be emitted.
		m.threadFeed.ch = nil
		m.dirWatch.ch = nil
		m.backend = nil
		m.scheduleNextTick()
		st := *m.store.ActiveState
		st.Run = nil
		st.Failure = &sdk.Failure{Reason: "failed", TaskID: "123"}
		row := fb.threads[0]
		row.Status = "failed"
		events := []tea.Msg{threadStateMsg{token: m.threadFeed.token, threadID: "3", update: sdk.StateUpdate{Snapshot: sdk.Snapshot{State: st}}}, dirWatchMsg{token: m.dirWatch.token, update: sdk.ThreadDirectoryUpdate{Report: sdk.ThreadDirectoryReport{Threads: []sdk.ThreadDirectoryRow{row}}}}}
		if !snapshotFirst {
			events[0], events[1] = events[1], events[0]
		}
		for i, event := range events {
			_, cmd := m.Update(event)
			if i == 1 && cmd != nil {
				t.Fatalf("duplicate notification (snapshot first: %t)", snapshotFirst)
			}
			if i == 0 {
				if cmd == nil {
					t.Fatalf("missing notification (snapshot first: %t)", snapshotFirst)
				}
				if msg, ok := cmd().(tea.RawMsg); !ok || !strings.HasPrefix(msg.Msg.(string), "\x1b]9;code look · waiting for input") {
					t.Fatalf("unexpected notification: %v", msg)
				}
			}
		}
		if got := m.View().WindowTitle; got != "hush ⏎2 ◐1" {
			t.Fatalf("stale title %s", got)
		}
	}
}

func TestAttentionTransitionDuringIndexing(t *testing.T) {
	t.Setenv("TERM_PROGRAM", "test")
	for _, status := range []string{"parked", "done"} {
		t.Run(status, func(t *testing.T) {
			m := New(t.Context(), nil, Options{NotifyOnAttention: true, NoSaveTheme: true})
			defer m.Close()
			row := sdk.ThreadDirectoryRow{ID: "7", Title: "work", Status: "running", LastMessageMS: 1}
			m.Update(dirLoadedMsg{indexing: true, threads: []sdk.ThreadDirectoryRow{row}})
			m.Update(SwitchThreadMsg{ThreadID: "7"})
			m.Update(SwitchThreadMsg{ThreadID: "9"})
			m.Update(tea.BlurMsg{})
			m.Update(dirRetryMsg{seq: m.dirSeq})
			// Isolate notifications from timers at the last partial page.
			m.dirRetryCount = maxDirectoryRetries
			row.Status = status
			row.LastMessageMS++
			_, notify := m.Update(dirLoadedMsg{seq: m.dirSeq, indexing: true, threads: []sdk.ThreadDirectoryRow{row}})
			if notify == nil {
				t.Fatal("missed transition while indexing")
			}
			if raw, ok := notify().(tea.RawMsg); !ok || !strings.HasPrefix(raw.Msg.(string), "\x1b]9;work · ") {
				t.Fatal("expected an OSC 9 notification")
			}
			if status == "done" && m.store.ThreadOpenAttention("7") != AttentionUnread {
				t.Fatal("re-seeded a known thread")
			}
			m.loadDirectoryCmd()
			if _, cmd := m.Update(dirLoadedMsg{seq: m.dirSeq, threads: []sdk.ThreadDirectoryRow{row}}); cmd != nil {
				t.Fatal("stable page notified twice")
			}
		})
	}
}

func TestActiveStatusDoesNotFlickerOnLaggingDirectory(t *testing.T) {
	t.Run("lagging_running_after_run_finishes", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{ReducedMotion: true})
		defer m.Close()
		m.Update(tea.WindowSizeMsg{Width: 140, Height: 36})

		// Active thread "3" finishes running via its live Watch snapshot.
		st := *m.store.ActiveState
		st.Run = nil
		st.Streaming = nil
		st.Tools = nil
		m.Update(threadStateMsg{
			token:    m.threadFeed.token,
			threadID: "3",
			update:   sdk.StateUpdate{Snapshot: sdk.Snapshot{Epoch: "e1", Rev: 2, State: st}},
		})
		if m.store.IsRunning() || m.store.Threads["3"].Status != "done" {
			t.Fatalf("expected active thread idle/done after snapshot, running=%v status=%q", m.store.IsRunning(), m.store.Threads["3"].Status)
		}

		// A lagging directory watch update still reporting "running" must not
		// flicker the status bar back to THINKING or prompt to "steer ›".
		staleRow := fb.threads[0]
		staleRow.Status = "running"
		m.Update(dirWatchMsg{
			token: m.dirWatch.token,
			update: sdk.ThreadDirectoryUpdate{
				Report: sdk.ThreadDirectoryReport{Threads: []sdk.ThreadDirectoryRow{staleRow}},
			},
		})
		if m.store.IsRunning() || m.store.Threads["3"].Status != "done" {
			t.Fatalf("lagging dirWatchMsg resurrected running state: running=%v status=%q", m.store.IsRunning(), m.store.Threads["3"].Status)
		}
		plain := ansi.Strip(m.View().Content)
		if strings.Contains(plain, "THINKING") || strings.Contains(plain, "steer ›") {
			t.Fatalf("status bar or prompt flickered to running after lagging dirWatchMsg:\n%s", plain)
		}

		// A 60s full directory refresh with stale "running" must also not flicker.
		staleList := append([]sdk.ThreadDirectoryRow(nil), fb.threads...)
		staleList[0].Status = "running"
		m.Update(dirLoadedMsg{seq: m.dirSeq, threads: staleList, workspaces: fb.workspaces})
		if m.store.IsRunning() || m.store.Threads["3"].Status != "done" {
			t.Fatalf("lagging dirLoadedMsg resurrected running state: running=%v status=%q", m.store.IsRunning(), m.store.Threads["3"].Status)
		}
	})

	t.Run("empty_thread_clears_running_and_ignores_lagging_running", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{ReducedMotion: true})
		defer m.Close()
		st := sdk.State{Thread: sdk.Thread{ID: "3"}, Agent: m.store.ActiveState.Agent}
		m.Update(threadStateMsg{
			token:    m.threadFeed.token,
			threadID: "3",
			update:   sdk.StateUpdate{Snapshot: sdk.Snapshot{Epoch: "e1", Rev: 2, State: st}},
		})
		if m.store.IsRunning() || m.store.Threads["3"].Status != "idle" {
			t.Fatalf("empty idle snapshot left thread running: running=%v status=%q", m.store.IsRunning(), m.store.Threads["3"].Status)
		}
		staleRow := fb.threads[0]
		staleRow.Status = "running"
		m.Update(dirWatchMsg{
			token: m.dirWatch.token,
			update: sdk.ThreadDirectoryUpdate{
				Report: sdk.ThreadDirectoryReport{Threads: []sdk.ThreadDirectoryRow{staleRow}},
			},
		})
		if m.store.IsRunning() || m.store.Threads["3"].Status != "idle" {
			t.Fatalf("lagging dirWatchMsg resurrected empty running state: running=%v status=%q", m.store.IsRunning(), m.store.Threads["3"].Status)
		}
	})

	t.Run("lagging_done_while_run_is_active_preserves_running_and_timer", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{ReducedMotion: true})
		defer m.Close()
		started := m.store.Threads["3"].RunStartedAt
		if started.IsZero() {
			t.Fatal("expected non-zero RunStartedAt for running thread")
		}
		staleRow := fb.threads[0]
		staleRow.Status = "done"
		m.Update(dirWatchMsg{
			token: m.dirWatch.token,
			update: sdk.ThreadDirectoryUpdate{
				Report: sdk.ThreadDirectoryReport{Threads: []sdk.ThreadDirectoryRow{staleRow}},
			},
		})
		if !m.store.IsRunning() || m.store.Threads["3"].Status != "running" {
			t.Fatalf("lagging dirWatchMsg downgraded running state: running=%v status=%q", m.store.IsRunning(), m.store.Threads["3"].Status)
		}
		if !m.store.Threads["3"].RunStartedAt.Equal(started) {
			t.Fatalf("lagging dirWatchMsg cleared RunStartedAt: got %v, want %v", m.store.Threads["3"].RunStartedAt, started)
		}
		staleList := append([]sdk.ThreadDirectoryRow(nil), fb.threads...)
		staleList[0].Status = "idle"
		m.Update(dirLoadedMsg{seq: m.dirSeq, threads: staleList, workspaces: fb.workspaces})
		if !m.store.IsRunning() || m.store.Threads["3"].Status != "running" {
			t.Fatalf("lagging dirLoadedMsg downgraded running state: running=%v status=%q", m.store.IsRunning(), m.store.Threads["3"].Status)
		}
	})

	t.Run("warm_thread_finished_in_background_does_not_flash_running_on_switch", func(t *testing.T) {
		m, fb := newGoldenFixtureModel(t, Options{ReducedMotion: true})
		defer m.Close()
		// Leave running thread "3" so its warm snapshot caches Run != nil.
		m.store.SetActiveThread("5")
		doneRow := fb.threads[0]
		doneRow.Status = "done"
		m.Update(dirWatchMsg{
			token: m.dirWatch.token,
			update: sdk.ThreadDirectoryUpdate{
				Report: sdk.ThreadDirectoryReport{Threads: []sdk.ThreadDirectoryRow{doneRow}},
			},
		})
		// Switch back to "3" before a fresh Watch snapshot arrives.
		m.store.SetActiveThread("3")
		if m.store.IsRunning() {
			t.Fatal("warm thread that finished in background flashed IsRunning=true on switch")
		}
	})
}

func TestApplyGitDiffRetainsSummaryOnTransientErrors(t *testing.T) {
	s := NewStore("/work/hush")
	add, rem := int64(12), int64(4)
	s.ApplyGitDiff(sdk.GitDiffUpdate{
		Revision: "rev-1",
		Summary: sdk.GitDiffSummary{
			Revision: "rev-1",
			Range:    sdk.GitDiffHead,
			Branch:   "main",
			Files:    []sdk.GitDiffFile{{Path: "tui/v2/store.go", Status: "M", Added: &add, Removed: &rem, Text: true}},
		},
	})
	for _, code := range []string{"internal", "limit"} {
		s.ApplyGitDiff(sdk.GitDiffUpdate{
			Revision: "err-" + code,
			Err:      &sdk.ServerError{Code: code, Message: "transient failure"},
		})
		files, gotAdd, gotRem := s.DiffLineTotals()
		if files != 1 || gotAdd != 12 || gotRem != 4 {
			t.Fatalf("transient %s error wiped git diff summary: got (%d, +%d, -%d)", code, files, gotAdd, gotRem)
		}
	}
	s.ApplyGitDiff(sdk.GitDiffUpdate{
		Revision: "err-invalid",
		Err:      &sdk.ServerError{Code: "invalid_request", Message: "Git review is unavailable for this worktree."},
	})
	if files, _, _ := s.DiffLineTotals(); files != 0 {
		t.Fatalf("permanent invalid_request error should clear git diff summary, got %d files", files)
	}
}
