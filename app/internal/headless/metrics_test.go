package headless

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/javiermolinar/hush/sdk"
)

func TestParseMetricsFlags(t *testing.T) {
	now := time.Date(2026, 4, 15, 12, 0, 0, 0, time.UTC)

	// Valid since windows.
	for _, tc := range []struct {
		raw  string
		want *int64
	}{
		{"all", nil},
		{"24h", ptrInt64(now.Add(-24 * time.Hour).UnixMilli())},
		{"7d", ptrInt64(now.Add(-7 * 24 * time.Hour).UnixMilli())},
		{"30d", ptrInt64(now.Add(-30 * 24 * time.Hour).UnixMilli())},
		{"2w", ptrInt64(now.Add(-14 * 24 * time.Hour).UnixMilli())},
		{"30m", ptrInt64(now.Add(-30 * time.Minute).UnixMilli())},
		{"2026-04-01", ptrInt64(time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC).UnixMilli())},
		{"2026-04-01T06:30:00Z", ptrInt64(time.Date(2026, 4, 1, 6, 30, 0, 0, time.UTC).UnixMilli())},
	} {
		got, err := parseSinceWindow(tc.raw, now)
		if err != nil {
			t.Fatalf("parseSinceWindow(%q) unexpected error: %v", tc.raw, err)
		}
		if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
			t.Fatalf("parseSinceWindow(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
	for _, bad := range []string{"0d", "-5h", "yesterday", "7x", "999999999999w"} {
		if _, err := parseSinceWindow(bad, now); err == nil {
			t.Errorf("parseSinceWindow(%q) unexpectedly succeeded", bad)
		}
	}

	// Valid metrics subcommand parses.
	o, err := parse([]string{"metrics", "summary", "--since", "7d", "--workspace", strings.Repeat("a", 64), "--call-kind", "all", "--turns", "followup", "--json"})
	if err != nil || o.command != metricsCommand || o.metrics.op != "summary" || !o.json ||
		o.metrics.callKindV != sdk.MetricsCallKindAll || o.metrics.turnScopeV != sdk.MetricsTurnScopeFollowup || o.metrics.sinceMs == nil {
		t.Fatalf("metrics summary parse = %+v, %v", o, err)
	}

	for _, tc := range []struct {
		by   string
		want sdk.MetricsBreakdownBy
	}{
		{"model", sdk.MetricsBreakdownByModel},
		{"workspace", sdk.MetricsBreakdownByWorkspace},
		{"tier", sdk.MetricsBreakdownByTier},
		{"call-kind", sdk.MetricsBreakdownByCallKind},
		{"source", sdk.MetricsBreakdownByRunSource},
	} {
		o, err := parse([]string{"metrics", "breakdown", "--by", tc.by})
		if err != nil || o.metrics.byV != tc.want {
			t.Fatalf("breakdown --by %s = %+v, %v", tc.by, o.metrics, err)
		}
	}

	o, err = parse([]string{"metrics", "series", "--bucket", "hour", "--by", "model", "--since", "24h"})
	if err != nil || o.metrics.bucketV != sdk.MetricsSeriesBucketHour || o.metrics.groupByV != sdk.MetricsSeriesGroupByModel {
		t.Fatalf("metrics series parse = %+v, %v", o.metrics, err)
	}

	o, err = parse([]string{"metrics", "outliers", "--limit", "10", "--turns", "switched"})
	if err != nil || o.metrics.limit != 10 || o.metrics.turnScopeV != sdk.MetricsTurnScopeSwitched {
		t.Fatalf("metrics outliers parse = %+v, %v", o.metrics, err)
	}
	o, err = parse([]string{"metrics", "outliers"})
	if err != nil || o.metrics.limit != 25 {
		t.Fatalf("metrics outliers default limit = %+v, %v", o.metrics, err)
	}

	// Relative workspace path resolves to absolute; 64-hex workspaceId stays untouched.
	hexID := strings.Repeat("b", 64)
	if got, err := resolveMetricsWorkspace(hexID); err != nil || got != hexID {
		t.Fatalf("resolveMetricsWorkspace(hex) = %q, %v", got, err)
	}
	if got, err := resolveMetricsWorkspace("."); err != nil || !filepath.IsAbs(got) {
		t.Fatalf("resolveMetricsWorkspace(.) = %q, %v", got, err)
	}

	// Invalid invocations.
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"metrics"}, "use metrics summary"},
		{[]string{"metrics", "unknown"}, "use metrics summary"},
		{[]string{"metrics", "summary", "extra"}, "extra positional"},
		{[]string{"metrics", "summary", "--by", "model"}, "--by is not valid"},
		{[]string{"metrics", "summary", "--bucket", "day"}, "--bucket is not valid"},
		{[]string{"metrics", "summary", "--limit", "5"}, "--limit is not valid"},
		{[]string{"metrics", "summary", "--no-session"}, "--no-session disables"},
		{[]string{"metrics", "summary", "--backend", "a.mjs", "--socket", "/tmp/x.sock"}, "cannot be combined"},
		{[]string{"metrics", "breakdown", "--by", "bogus"}, "invalid --by"},
		{[]string{"metrics", "series", "--bucket", "week"}, "invalid --bucket"},
		{[]string{"metrics", "series", "--by", "tier"}, "invalid --by"},
		{[]string{"metrics", "outliers", "--limit", "0"}, "--limit must be"},
		{[]string{"metrics", "outliers", "--limit", "201"}, "--limit must be"},
		{[]string{"metrics", "summary", "--call-kind", "bogus"}, "invalid --call-kind"},
		{[]string{"metrics", "summary", "--turns", "third"}, "invalid --turns"},
		{[]string{"status", "--since", "7d"}, "for metrics"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			if _, err := parse(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("parse(%v) = %v, want error containing %q", tc.args, err, tc.want)
			}
		})
	}
}

func TestFormatMetricsOutput(t *testing.T) {
	f := func(v float64) *float64 { return &v }

	var sumBuf bytes.Buffer
	err := formatMetricsSummary(&sumBuf, sdk.MetricsSummary{
		Runs:                  10,
		Calls:                 14,
		SettledRuns:           10,
		DoneRuns:              9,
		ExecutionSuccessRate:  f(0.9),
		Tokens:                sdk.MetricsTokens{Input: 2000, Output: 1000, CacheRead: 8000, CacheWrite: 500, Total: 11500},
		CostCacheReadUSD:      0.008,
		CostCacheWriteUSD:     0.004,
		CostUSD:               0.15,
		BilledCostUSD:         0.10,
		EstimatedCostUSD:      0.05,
		CacheHitRate:          f(0.7619),
		FirstTurnCacheHitRate: f(0.2),
		FollowupCacheHitRate:  f(0.88),
		OutputTokPerSecP50:    f(95.4),
		OutputTokPerSecP95:    f(132.1),
		RateLimitRetries:      2,
		SwitchedRuns:          1,
		EscalatedRuns:         1,
		SwitchedRate:          f(0.1),
		EscalatedRate:         f(0.1),
		AbortedRate:           f(0),
		RewoundRate:           f(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	sumOut := sumBuf.String()
	for _, want := range []string{"Cache %:", "76.2%", "Turn 1: 20.0%", "Follow-up: 88.0%", "tok/s:", "95.4 p50", "$0.10 billed, $0.05 est.", "429s: 2", "Switch %: 10.0%"} {
		if !strings.Contains(sumOut, want) {
			t.Errorf("summary output missing %q:\n%s", want, sumOut)
		}
	}

	var bdBuf bytes.Buffer
	err = formatMetricsBreakdown(&bdBuf, sdk.MetricsBreakdown{
		By: sdk.MetricsBreakdownByModel,
		Rows: []sdk.MetricsBreakdownRow{{
			Key:                "openai-codex/gpt-5-mini",
			Label:              "openai-codex/gpt-5-mini",
			Runs:               4,
			Calls:              5,
			Share:              0.6,
			Tokens:             sdk.MetricsTokens{Total: 15000},
			CacheHitRate:       f(0.75),
			OutputTokPerSecP50: f(102.5),
			RateLimitRetries:   1,
			SwitchedRate:       f(0.25),
			CostUSD:            0.05,
			EstimatedCostUSD:   0.05,
			CostIsBilledRatio:  f(0),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	bdOut := bdBuf.String()
	for _, want := range []string{"MODEL", "Cache %", "tok/s", "429s", "Switch %", "75.0%", "102.5", "25.0%", "est."} {
		if !strings.Contains(bdOut, want) {
			t.Errorf("breakdown output missing %q:\n%s", want, bdOut)
		}
	}

	var serBuf bytes.Buffer
	err = formatMetricsSeries(&serBuf, sdk.MetricsSeries{
		Bucket:  sdk.MetricsSeriesBucketDay,
		GroupBy: sdk.MetricsSeriesGroupByModel,
		Points: []sdk.MetricsSeriesPoint{{
			BucketStartMs:    time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC).UnixMilli(),
			GroupKey:         "anthropic/claude-sonnet-4",
			GroupLabel:       "anthropic/claude-sonnet-4",
			Runs:             2,
			Calls:            3,
			Tokens:           sdk.MetricsTokens{Total: 4200},
			CacheHitRate:     f(0.5),
			CostUSD:          0.02,
			BilledCostUSD:    0.02,
			RateLimitRetries: 1,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	serOut := serBuf.String()
	for _, want := range []string{"BUCKET", "GROUP", "2026-04-10", "anthropic/claude-sonnet-4", "50.0%", "billed"} {
		if !strings.Contains(serOut, want) {
			t.Errorf("series output missing %q:\n%s", want, serOut)
		}
	}

	var outBuf bytes.Buffer
	err = formatMetricsOutliers(&outBuf, sdk.MetricsOutliers{
		Items: []sdk.MetricsOutlier{{
			RunID:             "run:1",
			ThreadID:          "7",
			ThreadTitle:       "Metrics CLI",
			WorkspaceName:     "hush",
			RunSource:         "user",
			TurnIndex:         2,
			StartedAt:         time.Date(2026, 4, 10, 14, 30, 0, 0, time.UTC).UnixMilli(),
			Model:             "openai-codex/gpt-5-mini",
			ThinkingLevel:     "low",
			NextModel:         "anthropic/claude-sonnet-4",
			NextThinkingLevel: "high",
			CacheHitRate:      f(0.8),
			CostUSD:           0.005,
			CostIsBilled:      true,
			RateLimitRetries:  1,
			SwitchedNextTurn:  true,
			Reason:            "rate_limited",
			Reasons:           []string{"rate_limited", "switched"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	outStr := outBuf.String()
	for _, want := range []string{"#7 Metrics CLI", "openai-codex/gpt-5-mini -> anthropic/claude-sonnet-4", "rate_limited,switched", "$0.0050 (billed)"} {
		if !strings.Contains(outStr, want) {
			t.Errorf("outliers output missing %q:\n%s", want, outStr)
		}
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestMetricsEndToEndAgainstBundledBackend(t *testing.T) {
	bundle, err := filepath.Abs(filepath.Join("..", "..", "..", "dist", "hush-backend.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bundle); err != nil {
		t.Skipf("bundled backend %s not built: %v", bundle, err)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not in PATH")
	}

	root, err := os.MkdirTemp("/tmp", "hush-metrics-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	dataDir := filepath.Join(root, "data")
	workDir := filepath.Join(root, "workspace")
	for _, d := range []string{dataDir, workDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	socket := filepath.Join(dataDir, "hush.sock")
	env := append(os.Environ(), "HOME="+root)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Grant trust for workDir so --print works cleanly on persistent host.
	trustCmd := exec.CommandContext(ctx, node, bundle, "trust", "grant", "--cwd", workDir)
	trustCmd.Env = env
	if out, err := trustCmd.CombinedOutput(); err != nil {
		t.Fatalf("trust grant failed: %v\n%s", err, out)
	}

	// Start the bundled backend with --faux over a real Unix socket.
	cmd := exec.CommandContext(ctx, node, bundle,
		"--data-dir", dataDir,
		"--cwd", workDir,
		"--faux",
		"--idle-ms", "60000",
	)
	cmd.Env = env
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderrBuf lockedBuffer
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Signal(os.Interrupt)
		_ = cmd.Wait()
	}()

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || !strings.Contains(line, `"ready":true`) {
		t.Fatalf("backend failed to start: line=%q err=%v stderr=%s", line, err, stderrBuf.String())
	}

	runCLI := func(args ...string) (string, string, int) {
		t.Helper()
		inFile, err := os.CreateTemp(root, "in-*")
		if err != nil {
			t.Fatal(err)
		}
		defer inFile.Close()
		outFile, err := os.CreateTemp(root, "out-*")
		if err != nil {
			t.Fatal(err)
		}
		defer outFile.Close()
		errFile, err := os.CreateTemp(root, "err-*")
		if err != nil {
			t.Fatal(err)
		}
		defer errFile.Close()

		code := Run(ctx, args, inFile, outFile, errFile, func(context.Context, InteractiveOptions) error {
			t.Fatal("unexpected interactive UI launch")
			return nil
		})
		outBytes, _ := os.ReadFile(outFile.Name())
		errBytes, _ := os.ReadFile(errFile.Name())
		return string(outBytes), string(errBytes), code
	}

	// Run two turns through headless CLI so live telemetry records metrics into metrics.sqlite.
	if _, errOut, code := runCLI("--socket", socket, "--print", "--thread", "1", "hello metrics turn 1"); code != 0 {
		t.Fatalf("turn 1 failed (%d): %s", code, errOut)
	}
	if _, errOut, code := runCLI("--socket", socket, "--print", "--thread", "1", "follow-up turn 2"); code != 0 {
		t.Fatalf("turn 2 failed (%d): %s", code, errOut)
	}

	// 1. metrics summary --json
	sumJSON, errOut, code := runCLI("metrics", "summary", "--socket", socket, "--since", "24h", "--json")
	if code != 0 {
		t.Fatalf("metrics summary --json failed (%d): %s", code, errOut)
	}
	var sum sdk.MetricsSummary
	if err := json.Unmarshal([]byte(sumJSON), &sum); err != nil {
		t.Fatalf("decode summary JSON: %v\n%s", err, sumJSON)
	}
	if sum.Runs < 2 || sum.Calls < 2 || sum.Tokens.Total == 0 {
		t.Fatalf("unexpected summary metrics: %+v", sum)
	}

	// 2. metrics summary human-readable
	sumText, errOut, code := runCLI("metrics", "summary", "--socket", socket)
	if code != 0 {
		t.Fatalf("metrics summary text failed (%d): %s", code, errOut)
	}
	for _, want := range []string{"Runs:", "Cache %:", "tok/s:", "429s:", "Switch %:"} {
		if !strings.Contains(sumText, want) {
			t.Errorf("summary text missing %q:\n%s", want, sumText)
		}
	}

	// 3. metrics breakdown --by model --json and --by workspace --workspace <workDir>
	bdJSON, errOut, code := runCLI("metrics", "breakdown", "--socket", socket, "--by", "model", "--json")
	if code != 0 {
		t.Fatalf("metrics breakdown --json failed (%d): %s", code, errOut)
	}
	var bd sdk.MetricsBreakdown
	if err := json.Unmarshal([]byte(bdJSON), &bd); err != nil {
		t.Fatalf("decode breakdown JSON: %v\n%s", err, bdJSON)
	}
	if bd.By != sdk.MetricsBreakdownByModel || len(bd.Rows) == 0 || bd.Rows[0].Runs < 2 {
		t.Fatalf("unexpected model breakdown: %+v", bd)
	}

	wsJSON, errOut, code := runCLI("metrics", "breakdown", "--socket", socket, "--by", "workspace", "--workspace", workDir, "--json")
	if code != 0 {
		t.Fatalf("metrics breakdown --by workspace failed (%d): %s", code, errOut)
	}
	var wsBD sdk.MetricsBreakdown
	if err := json.Unmarshal([]byte(wsJSON), &wsBD); err != nil {
		t.Fatalf("decode workspace breakdown JSON: %v\n%s", err, wsJSON)
	}
	if len(wsBD.Rows) != 1 || wsBD.Rows[0].WorkspaceID == "" {
		t.Fatalf("unexpected workspace breakdown: %+v", wsBD)
	}

	// 4. metrics series --bucket day --by model --json
	serJSON, errOut, code := runCLI("metrics", "series", "--socket", socket, "--bucket", "day", "--by", "model", "--json")
	if code != 0 {
		t.Fatalf("metrics series --json failed (%d): %s", code, errOut)
	}
	var ser sdk.MetricsSeries
	if err := json.Unmarshal([]byte(serJSON), &ser); err != nil {
		t.Fatalf("decode series JSON: %v\n%s", err, serJSON)
	}
	if ser.Bucket != sdk.MetricsSeriesBucketDay || ser.GroupBy != sdk.MetricsSeriesGroupByModel || len(ser.Points) == 0 {
		t.Fatalf("unexpected series: %+v", ser)
	}

	// 5. metrics outliers --limit 5 --json
	outJSON, errOut, code := runCLI("metrics", "outliers", "--socket", socket, "--limit", "5", "--json")
	if code != 0 {
		t.Fatalf("metrics outliers --json failed (%d): %s", code, errOut)
	}
	var outliers sdk.MetricsOutliers
	if err := json.Unmarshal([]byte(outJSON), &outliers); err != nil {
		t.Fatalf("decode outliers JSON: %v\n%s", err, outJSON)
	}
	if outliers.Items == nil {
		t.Fatalf("outliers.Items should be non-nil slice: %s", outJSON)
	}
}

func ptrInt64(v int64) *int64 { return &v }
