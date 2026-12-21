package v2

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/javiermolinar/hush/sdk"
)

type v2ProgramLoop struct {
	t    *testing.T
	m    *Model
	msgs chan tea.Msg
}

func newV2ProgramLoop(t *testing.T, m *Model) *v2ProgramLoop {
	return &v2ProgramLoop{t: t, m: m, msgs: make(chan tea.Msg, 4096)}
}

func (l *v2ProgramLoop) run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	go func() {
		switch msg := cmd().(type) {
		case nil:
		case tea.BatchMsg:
			for _, c := range msg {
				l.run(c)
			}
		default:
			select {
			case l.msgs <- msg:
			case <-l.m.ctx.Done():
			}
		}
	}()
}

func (l *v2ProgramLoop) deliver(msg tea.Msg) string {
	_, cmd := l.m.Update(msg)
	l.run(cmd)
	return ansi.Strip(l.m.View().Content)
}

func (l *v2ProgramLoop) until(what string, done func(frame string) bool) {
	l.t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case msg := <-l.msgs:
			if done(l.deliver(msg)) {
				return
			}
		case <-deadline:
			l.t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func (l *v2ProgramLoop) time(key tea.KeyPressMsg, what string, done func(frame string) bool) time.Duration {
	l.t.Helper()
	start := time.Now()
	if done(l.deliver(key)) {
		return time.Since(start)
	}
	l.until(what, done)
	return time.Since(start)
}

func v2DelayedSocket(t *testing.T, target string, oneWay time.Duration) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "hush-v2-rtt-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "hush.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("unix", target)
			if err != nil {
				_ = client.Close()
				continue
			}
			go v2DelayCopy(server, client, oneWay)
			go v2DelayCopy(client, server, oneWay)
		}
	}()
	return path
}

func v2DelayCopy(dst, src net.Conn, d time.Duration) {
	type chunk struct {
		due  time.Time
		data []byte
	}
	queue := make(chan chunk, 1024)
	go func() {
		defer close(queue)
		for {
			buf := make([]byte, 64<<10)
			n, err := src.Read(buf)
			if n > 0 {
				queue <- chunk{time.Now().Add(d), buf[:n]}
			}
			if err != nil {
				return
			}
		}
	}()
	for c := range queue {
		time.Sleep(time.Until(c.due))
		if _, err := dst.Write(c.data); err != nil {
			break
		}
	}
	_ = dst.Close()
	_ = src.Close()
}

func v2FixtureEnv(root string) []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + root, "PI_CODING_AGENT_DIR=" + filepath.Join(root, "ignored-pi"), "NODE_NO_WARNINGS=1"}
}

func startV2SwitchFixture(t *testing.T, root, cwd string) (context.Context, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	t.Cleanup(cancel)
	grantCtx, grantCancel := context.WithTimeout(ctx, 5*time.Second)
	defer grantCancel()
	grant := exec.CommandContext(grantCtx, "node", os.Getenv("HUSH_TEST_BACKEND"), "trust", "grant", "--scope=work", "--cwd="+cwd)
	grant.Dir, grant.Env = cwd, v2FixtureEnv(root)
	if out, err := grant.CombinedOutput(); err != nil {
		t.Fatalf("fixture workspace grant: %v: %s", err, out)
	}
	cmd := exec.CommandContext(ctx, "node", os.Getenv("HUSH_TEST_BACKEND"), "--faux")
	cmd.Dir, cmd.Env, cmd.Stderr = cwd, v2FixtureEnv(root), os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Signal(os.Interrupt); _ = cmd.Wait() })
	if scan := bufio.NewScanner(stdout); !scan.Scan() || !strings.Contains(scan.Text(), `"ready":true`) {
		t.Fatalf("standalone backend not ready: %q %v", scan.Text(), scan.Err())
	}
	return ctx, filepath.Join(root, ".hush", "runtime", "hush.sock")
}

func v2SwitchClient(t *testing.T, socket string) *sdk.Client {
	caps := map[string][]uint64{
		"intro":           {sdk.IntroActionsVersion, sdk.IntroVersion},
		"modelCatalog":    {sdk.ModelCatalogDraftVersion, sdk.ModelCatalogSearchVersion, sdk.ModelCatalogVersion},
		"threadDirectory": {sdk.ThreadManagementVersion, sdk.ThreadDirectoryVersion},
		"threadWorkspace": {sdk.ThreadWorkspaceSearchVersion, sdk.ThreadWorkspaceVersion},
		"gitDiff":         {sdk.GitDiffLaunchVersion, sdk.GitDiffVersion},
		"gitDiffWatch":    {sdk.GitDiffWatchVersion},
		"plan":            {sdk.PlanVersion},
		"subagents":       {sdk.SubagentOverviewVersion},
		"nativeStop":      {sdk.NativeStopVersion},
	}
	client := sdk.NewClient(socket, sdk.ClientOptions{
		Capabilities:         caps,
		RequiredCapabilities: map[string]uint64{"hushProfile": 1},
	})
	t.Cleanup(client.Close)
	return client
}

// TestThreadSwitchLatency mirrors tui.TestThreadSwitchLatency end-to-end
// against the native faux backend on both a local socket and a 50 ms RTT link.
func TestThreadSwitchLatency(t *testing.T) {
	if testing.Short() {
		t.Skip("timing is not measured in short/race runs")
	}
	if os.Getenv("HUSH_TEST_BACKEND") == "" {
		t.Skip("set HUSH_TEST_BACKEND to the built backend bundle")
	}
	root, err := os.MkdirTemp("/tmp", "hush-v2-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	cwd := filepath.Join(root, "project")
	if err := os.Mkdir(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, socket := startV2SwitchFixture(t, root, cwd)
	seed := v2SwitchClient(t, socket)
	const opened = 8
	ids := make([]sdk.ID, opened+1)
	for i := range ids {
		thread, err := seed.NewThread(ctx, sdk.NewThread{CWD: cwd})
		if err != nil {
			t.Fatal(err)
		}
		receipt, err := seed.Submit(ctx, sdk.Input{
			ThreadID:  thread.ID,
			RequestID: fmt.Sprint("v2-switch-", i),
			Text:      fmt.Sprintf("switch marker %d", i),
			WhenBusy:  sdk.RejectBusy,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := seed.WaitSubmission(ctx, thread.ID, receipt.SubmissionID); err != nil {
			t.Fatal(err)
		}
		ids[i] = thread.ID
	}

	shows := func(m *Model, i int) func(string) bool {
		return func(frame string) bool {
			return m.store.ActiveThreadID == ids[i] && strings.Contains(frame, fmt.Sprintf("Faux: switch marker %d", i))
		}
	}

	for _, scenario := range []struct {
		name   string
		oneWay time.Duration
	}{{"local", 0}, {"rtt-50ms", 25 * time.Millisecond}} {
		t.Run(scenario.name, func(t *testing.T) {
			path := socket
			if scenario.oneWay > 0 {
				path = v2DelayedSocket(t, socket, scenario.oneWay)
			}
			m := New(ctx, v2SwitchClient(t, path), Options{
				ThreadID:    ids[0],
				CWD:         cwd,
				NoSaveTheme: true,
			})
			t.Cleanup(m.Close)
			l := newV2ProgramLoop(t, m)
			l.deliver(tea.WindowSizeMsg{Width: 140, Height: 42})

			startupStart := time.Now()
			l.run(m.Init())
			l.until("startup first thread", shows(m, 0))
			startupFirst := time.Since(startupStart)
			l.until("directory populated", func(string) bool { return len(m.store.Threads) >= opened+1 })
			startupDir := time.Since(startupStart)
			t.Logf("startup: first thread %s, directory (%d threads) %s", startupFirst, len(m.store.Threads), startupDir)

			// Show all threads in the workspace so rail Enter can target every thread directly.
			if ws := m.store.WorkspaceByID(m.store.FocusedWorkspaceID); ws != nil {
				m.store.ShowAllThreadsWorkspace[ws.ID] = true
				m.rail.Sync(m.store)
			}

			var first, warm []time.Duration
			for i := 1; i <= opened; i++ {
				l.deliver(tea.KeyPressMsg{Code: tea.KeyTab})
				m.rail.FocusByKey("th:" + string(ids[i]))
				first = append(first, l.time(tea.KeyPressMsg{Code: tea.KeyEnter}, "cold rail thread switch", shows(m, i)))
				for _, back := range []int{i - 1, i} {
					l.deliver(tea.KeyPressMsg{Code: tea.KeyTab})
					m.rail.FocusByKey("th:" + string(ids[back]))
					warm = append(warm, l.time(tea.KeyPressMsg{Code: tea.KeyEnter}, "warm rail thread switch", shows(m, back)))
				}
			}
			for _, r := range []struct {
				name string
				ds   []time.Duration
			}{{"first-time", first}, {"already-open", warm}} {
				slices.Sort(r.ds)
				t.Logf("%s thread: %d switches, p50 %s, p95 %s, max %s", r.name, len(r.ds),
					r.ds[len(r.ds)/2], r.ds[len(r.ds)*95/100], r.ds[len(r.ds)-1])
			}
		})
	}
}
