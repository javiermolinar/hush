package v2

import (
	"context"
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

func TestQueuedSteerAndFollowUpLifecycleUnderComposer(t *testing.T) {
	b := &admissionBackend{fakeBackend: newFakeBackend()}
	nextSub := 100
	b.submitFn = func(_ context.Context, in sdk.Input) (sdk.Receipt, error) {
		b.submitted = append(b.submitted, in)
		nextSub++
		return sdk.Receipt{SubmissionID: sdk.ID(fmt.Sprintf("%d", nextSub))}, nil
	}
	m := admissionModel(t, b)
	t0 := time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)
	m.now = t0
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})

	// Put thread 1 into a running state.
	st := sdk.State{
		Thread: sdk.Thread{ID: "1"},
		Run:    &sdk.Run{TaskID: "run-1"},
		Window: sdk.TranscriptWindow{Entries: []sdk.Entry{{
			ID: "1", ThreadID: "1", Kind: "model",
			Messages: []sdk.Message{{Role: "assistant", Blocks: []sdk.Block{{Type: "text", Text: "Working on it."}}}},
		}}},
	}
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 1, State: st}, t0)

	viewLines := func() ([]string, *tea.Cursor) {
		t.Helper()
		v := m.View()
		assertFrameGeometry(t, v.Content, 100, 24)
		return strings.Split(ansi.Strip(v.Content), "\n"), v.Cursor
	}

	// Baseline with no queued items: composer sits at the bottom (row 21..23, cursor Y=22).
	lines, cur := viewLines()
	if cur == nil || cur.Position.Y != 22 {
		t.Fatalf("baseline cursor = %+v, want Y=22", cur)
	}
	if !strings.Contains(lines[23], "╰─") {
		t.Fatalf("expected composer bottom border on row 23, got %q", lines[23])
	}

	// 1. Submit a steer while running -> immediately shows "sending steer" under the composer.
	const steerText = "use the cache instead"
	m.threadView.composer.SetValue(steerText)
	prompt := composerSubmit(t, m)
	_, cmd := m.Update(prompt)
	if cmd == nil {
		t.Fatal("expected async submit command")
	}
	lines, cur = viewLines()
	if !strings.Contains(lines[23], "↳ sending steer · "+steerText) {
		t.Fatalf("expected sending steer row under composer on row 23, got:\n%s", strings.Join(lines[18:], "\n"))
	}
	if !strings.Contains(lines[22], "╰─") {
		t.Fatalf("expected composer bottom border shifted up to row 22, got %q", lines[22])
	}
	if cur == nil || cur.Position.Y != 21 {
		t.Fatalf("cursor with 1 queue row = %+v, want Y=21", cur)
	}

	// 2. Submit reply arrives before the watch snapshot -> transitions to "steer admitted".
	m.Update(cmd())
	lines, cur = viewLines()
	if !strings.Contains(lines[23], "↳ steer admitted · "+steerText) {
		t.Fatalf("expected steer admitted row on row 23, got:\n%s", strings.Join(lines[18:], "\n"))
	}
	if strings.Contains(strings.Join(lines, "\n"), "sending steer") {
		t.Fatal("sending steer preview was not replaced after admission")
	}
	if cur == nil || cur.Position.Y != 21 {
		t.Fatalf("cursor with admitted row = %+v, want Y=21", cur)
	}

	// 3. Watch snapshot arrives with the steer + a follow-up -> shows both under the composer, no duplicates.
	st.Queue = []sdk.QueueItem{
		{SubmissionID: "101", Mode: string(sdk.Steer), Text: steerText},
		{SubmissionID: "102", Mode: string(sdk.FollowUp), Text: "then run the tests"},
	}
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 2, State: st}, t0.Add(time.Second))
	m.threadView.composer.SetValue("next draft")

	// Even after local admission TTL elapses, snapshot-backed queue items must remain visible.
	m.Update(tickMsg{gen: m.tickGen, now: t0.Add(10 * time.Second)})
	lines, cur = viewLines()
	full := strings.Join(lines, "\n")
	if strings.Count(full, steerText) != 1 {
		t.Fatalf("steer text duplicated or missing:\n%s", full)
	}
	if !strings.Contains(lines[22], "↳ steer queued · "+steerText) {
		t.Fatalf("expected steer queued on row 22, got:\n%s", strings.Join(lines[17:], "\n"))
	}
	if !strings.Contains(lines[23], "↳ follow-up queued · then run the tests") {
		t.Fatalf("expected follow-up queued on row 23, got:\n%s", strings.Join(lines[17:], "\n"))
	}
	if !strings.Contains(lines[21], "╰─") {
		t.Fatalf("expected composer bottom border on row 21, got %q", lines[21])
	}
	if cur == nil || cur.Position.Y != 20 {
		t.Fatalf("cursor with 2 queue rows = %+v, want Y=20", cur)
	}
	if !strings.Contains(lines[20], "next draft") {
		t.Fatalf("draft clipped or misplaced on row 20: %q", lines[20])
	}

	// 4. Steer is placed into the transcript -> steer row disappears, follow-up and draft stay intact.
	st.Run.SubmissionIDs = []sdk.ID{"101"}
	st.Queue = st.Queue[1:]
	st.Window.Entries = append(st.Window.Entries, sdk.Entry{
		ID: "2", ThreadID: "1", Kind: "user",
		Messages: []sdk.Message{{Role: "user", Blocks: []sdk.Block{{Type: "text", Text: steerText}}}},
	})
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 3, State: st}, t0.Add(11*time.Second))
	lines, cur = viewLines()
	full = strings.Join(lines, "\n")
	if strings.Contains(full, "steer queued") {
		t.Fatalf("placed steer still rendered in queue:\n%s", full)
	}
	if !strings.Contains(lines[23], "↳ follow-up queued · then run the tests") {
		t.Fatalf("remaining follow-up missing on row 23:\n%s", strings.Join(lines[18:], "\n"))
	}
	if cur == nil || cur.Position.Y != 21 || m.threadView.composer.Value() != "next draft" {
		t.Fatalf("bad post-placement state: cur=%+v draft=%q", cur, m.threadView.composer.Value())
	}

	// 5. Queue empties -> composer returns cleanly to the bottom row.
	st.Queue = nil
	m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 4, State: st}, t0.Add(12*time.Second))
	lines, cur = viewLines()
	if strings.Contains(strings.Join(lines, "\n"), "follow-up queued") {
		t.Fatal("withdrawn follow-up remained visible")
	}
	if !strings.Contains(lines[23], "╰─") || cur == nil || cur.Position.Y != 22 {
		t.Fatalf("composer did not return to bottom after queue cleared: row23=%q cur=%+v", lines[23], cur)
	}
}

func TestIdleSubmitDoesNotShowSendingSteerPreview(t *testing.T) {
	b := &admissionBackend{fakeBackend: newFakeBackend()}
	b.submitFn = func(_ context.Context, in sdk.Input) (sdk.Receipt, error) {
		b.submitted = append(b.submitted, in)
		return sdk.Receipt{SubmissionID: "200"}, nil
	}
	m := admissionModel(t, b)
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.threadView.composer.SetValue("hello idle")
	prompt := composerSubmit(t, m)
	_, cmd := m.Update(prompt)
	plain := ansi.Strip(m.View().Content)
	if strings.Contains(plain, "sending steer") || strings.Contains(plain, "↳ ") {
		t.Fatalf("idle submit must not show steer queue preview:\n%s", plain)
	}
	m.Update(cmd())
	plain = ansi.Strip(m.View().Content)
	if strings.Contains(plain, "steer admitted") || strings.Contains(plain, "↳ ") {
		t.Fatalf("idle admitted submit must not show steer queue preview:\n%s", plain)
	}
}

func TestLocalAdmittedQueuePreviewExpiresAndClearsOnFailureOrAbort(t *testing.T) {
	t.Run("definite_failure_clears_sending_preview", func(t *testing.T) {
		b := &admissionBackend{fakeBackend: newFakeBackend()}
		b.submitFn = func(_ context.Context, in sdk.Input) (sdk.Receipt, error) {
			return sdk.Receipt{}, &sdk.ServerError{Code: "invalid_request", Message: "rejected"}
		}
		m := admissionModel(t, b)
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 1, State: sdk.State{
			Thread: sdk.Thread{ID: "1"},
			Run:    &sdk.Run{TaskID: "r1"},
		}}, m.now)
		m.threadView.composer.SetValue("rejected steer")
		_, cmd := m.Update(composerSubmit(t, m))
		if !strings.Contains(ansi.Strip(m.View().Content), "↳ sending steer · rejected steer") {
			t.Fatal("expected sending steer preview while in flight")
		}
		m.Update(cmd())
		plain := ansi.Strip(m.View().Content)
		if strings.Contains(plain, "sending steer") || strings.Contains(plain, "steer admitted") {
			t.Fatalf("failed submit left queue preview behind:\n%s", plain)
		}
		if got := m.threadView.composer.Value(); got != "rejected steer" {
			t.Fatalf("rejected draft = %q, want restored", got)
		}
	})

	t.Run("admitted_preview_expires_on_tick_and_clears_on_abort", func(t *testing.T) {
		b := &admissionBackend{fakeBackend: newFakeBackend()}
		b.submitFn = func(_ context.Context, in sdk.Input) (sdk.Receipt, error) {
			return sdk.Receipt{SubmissionID: "99"}, nil
		}
		m := admissionModel(t, b)
		t0 := time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC)
		m.now = t0
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
		m.store.ApplySnapshot(sdk.Snapshot{Epoch: "e1", Rev: 1, State: sdk.State{
			Thread: sdk.Thread{ID: "1"},
			Run:    &sdk.Run{TaskID: "r1"},
		}}, t0)

		m.threadView.composer.SetValue("fast steer")
		_, cmd := m.Update(composerSubmit(t, m))
		m.Update(cmd())
		if !strings.Contains(ansi.Strip(m.View().Content), "↳ steer admitted · fast steer") {
			t.Fatal("expected admitted steer preview")
		}
		// Advance past TTL -> local admitted preview expires cleanly.
		m.Update(tickMsg{gen: m.tickGen, now: t0.Add(admittedPreviewTTL + time.Second)})
		if strings.Contains(ansi.Strip(m.View().Content), "steer admitted") {
			t.Fatal("expired admitted preview remained visible")
		}

		// Re-admit and verify Stop clears it immediately.
		m.threadView.composer.SetValue("stopped steer")
		_, cmd = m.Update(composerSubmit(t, m))
		m.Update(cmd())
		if !strings.Contains(ansi.Strip(m.View().Content), "↳ steer admitted · stopped steer") {
			t.Fatal("expected second admitted steer preview")
		}
		m.Update(abortResultMsg{threadID: "1", result: sdk.StopResult{Stopped: true}})
		if strings.Contains(ansi.Strip(m.View().Content), "steer admitted") {
			t.Fatal("aborted admitted preview remained visible")
		}
	})
}

func TestQueueOverflowSanitizationTinyHeightsAndThemes(t *testing.T) {
	m, _ := newGoldenFixtureModel(t, Options{Fills: FillOn, ThemeName: "terminal"})
	defer m.Close()

	// 5 items with control chars, newlines, and wide runes -> capped to 3 rows with earlier summary.
	m.store.ActiveState.Queue = []sdk.QueueItem{
		{SubmissionID: "1", Mode: "steer", Text: "one"},
		{SubmissionID: "2", Mode: "steer", Text: "two"},
		{SubmissionID: "3", Mode: "steer", Text: "three"},
		{SubmissionID: "4", Mode: "steer", Text: "wide 界界\n\x1b[31minjected " + strings.Repeat("x", 200)},
		{SubmissionID: "5", Mode: "followUp", Text: "   "},
	}

	// Test 80x24 snapshot geometry across light & dark palettes and transparent/tinted/solid surfaces.
	for _, pal := range []struct {
		name string
		bg   color.Color
		fg   color.Color
	}{
		{"dark", theme.RGB(0x0e1116), theme.RGB(0xe7edf2)},
		{"light", theme.RGB(0xfaf8f5), theme.RGB(0x1f2328)},
	} {
		for _, surface := range []theme.SurfaceMode{theme.SurfaceTransparent, theme.SurfaceTinted, theme.SurfaceSolid} {
			t.Run(pal.name+"-"+string(surface), func(t *testing.T) {
				m.Update(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
				m.Update(tea.BackgroundColorMsg{Color: pal.bg})
				m.Update(tea.ForegroundColorMsg{Color: pal.fg})
				named := theme.ResolveNamed("panther")
				named.Surface = surface
				m.palette.Refresh(named, FillOn)
				m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
				v := m.View()
				assertFrameGeometry(t, v.Content, 80, 24)
				plain := ansi.Strip(v.Content)
				if !strings.Contains(plain, "… 3 earlier pending") {
					t.Fatalf("missing earlier pending summary:\n%s", plain)
				}
				if !strings.Contains(plain, "↳ steer queued · wide 界界 ␛[31minjected") {
					t.Fatalf("expected sanitized steer preview:\n%s", plain)
				}
				if !strings.Contains(plain, "↳ follow-up queued · (no text)") {
					t.Fatalf("expected empty-text fallback preview:\n%s", plain)
				}
				if strings.Contains(plain, "\x1b") {
					t.Fatal("raw escape leaked into stripped frame")
				}
				// Composer bottom border sits directly above the 3 queue rows (rows 21..23).
				rows := strings.Split(plain, "\n")
				if !strings.Contains(rows[20], "╰─") {
					t.Fatalf("expected composer bottom border on row 20, got %q", rows[20])
				}
				if v.Cursor == nil || v.Cursor.Position.Y != 19 {
					t.Fatalf("cursor with 3 queue rows = %+v, want Y=19", v.Cursor)
				}
			})
		}
	}

	// Verify statusInComposerBorder mode also positions queue rows and cursor accurately.
	m.threadView.statusInComposerBorder = true
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	vBorder := m.View()
	assertFrameGeometry(t, vBorder.Content, 80, 24)
	if vBorder.Cursor == nil || vBorder.Cursor.Position.Y != 19 {
		t.Fatalf("statusInComposerBorder cursor with 3 queue rows = %+v, want Y=19", vBorder.Cursor)
	}
	m.threadView.statusInComposerBorder = false

	// Tight height (2 header rows + 4 body rows = 1 transcript + 1 status + 1 unframed composer + 1 queue row):
	// collapses to single row with (+4).
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 6})
	vTight := m.View()
	assertFrameGeometry(t, vTight.Content, 80, 6)
	if plain := ansi.Strip(vTight.Content); !strings.Contains(plain, "↳ follow-up queued (+4) · (no text)") {
		t.Fatalf("expected 1-row collapsed queue indicator at height=6:\n%s", plain)
	}

	// Ultra-short height: queue rows drop gracefully before clipping composer or status.
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 5})
	vTiny := m.View()
	assertFrameGeometry(t, vTiny.Content, 40, 5)
	if vTiny.Cursor == nil || vTiny.Cursor.Position.Y < 0 || vTiny.Cursor.Position.Y >= 5 {
		t.Fatalf("cursor out of bounds at 40x5: %+v", vTiny.Cursor)
	}

	// Switching to an idle thread hides the running thread's queue rows cleanly.
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 24})
	m.Update(SwitchThreadMsg{ThreadID: "1"})
	vIdle := m.View()
	assertFrameGeometry(t, vIdle.Content, 140, 24)
	if strings.Contains(ansi.Strip(vIdle.Content), "earlier pending") {
		t.Fatal("queued rows leaked onto idle thread after switch")
	}
	if vIdle.Cursor == nil || vIdle.Cursor.Position.Y != 22 {
		t.Fatalf("idle thread cursor = %+v, want Y=22", vIdle.Cursor)
	}
}

func TestLargeQueueRendersInConstantTime(t *testing.T) {
	m, _ := newGoldenFixtureModel(t, Options{Fills: FillOff, ThemeName: "terminal"})
	defer m.Close()
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	payload := strings.Repeat("queued input\n界界 ", 128)
	q := make([]sdk.QueueItem, 2000)
	for i := range q {
		q[i] = sdk.QueueItem{SubmissionID: sdk.ID(fmt.Sprint(i + 1)), Mode: "steer", Text: payload}
	}
	m.store.ActiveState.Queue = q

	start := time.Now()
	for range 20 {
		m.threadView.mainCacheValid = false
		v := m.View()
		assertFrameGeometry(t, v.Content, 120, 30)
	}
	elapsed := time.Since(start)
	if elapsed > 200*time.Millisecond {
		t.Fatalf("20 renders with 2000 queued items took %v, expected O(1) rendering", elapsed)
	}
	plain := ansi.Strip(m.View().Content)
	if !strings.Contains(plain, "… 1998 earlier pending") {
		t.Fatalf("missing summary for 2000 queued items:\n%s", plain)
	}
}
