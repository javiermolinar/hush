package sdk

import (
	"bufio"
	"errors"
	"net"
	"reflect"
	"testing"
)

func f64ptr(v float64) *float64 { return &v }
func i64ptr(v int64) *int64     { return &v }

func TestMetricsClient(t *testing.T) {
	ctx, path := runContext(t)
	wantSummary := MetricsSummary{
		Runs:                  3,
		Calls:                 4,
		SettledRuns:           3,
		DoneRuns:              2,
		ExecutionSuccessRate:  f64ptr(2.0 / 3.0),
		Tokens:                MetricsTokens{Input: 1000, Output: 500, CacheRead: 2000, CacheWrite: 200, CacheWrite1h: 50, Reasoning: 100, Total: 3700},
		CostInputUSD:          0.01,
		CostOutputUSD:         0.02,
		CostCacheReadUSD:      0.002,
		CostCacheWriteUSD:     0.003,
		CostUSD:               0.035,
		BilledCostUSD:         0.02,
		EstimatedCostUSD:      0.015,
		CacheHitRate:          f64ptr(0.625),
		FirstTurnCacheHitRate: f64ptr(0.25),
		FollowupCacheHitRate:  f64ptr(0.8),
		OutputTokPerSecP50:    f64ptr(95.5),
		OutputTokPerSecP95:    f64ptr(120.0),
		RateLimitRetries:      1,
		SwitchedRuns:          1,
		EscalatedRuns:         1,
		AbortedRuns:           1,
		RewoundRuns:           0,
		SwitchedRate:          f64ptr(1.0 / 3.0),
		EscalatedRate:         f64ptr(1.0 / 3.0),
		AbortedRate:           f64ptr(1.0 / 3.0),
		RewoundRate:           f64ptr(0),
	}
	wantBreakdown := MetricsBreakdown{
		By: MetricsBreakdownByModel,
		Rows: []MetricsBreakdownRow{{
			Key:                "anthropic/claude-sonnet-4",
			Label:              "anthropic/claude-sonnet-4",
			Provider:           "anthropic",
			ModelID:            "claude-sonnet-4",
			Runs:               3,
			Calls:              4,
			Share:              1,
			Tokens:             wantSummary.Tokens,
			CacheHitRate:       f64ptr(0.625),
			CostUSD:            0.035,
			BilledCostUSD:      0.02,
			EstimatedCostUSD:   0.015,
			CostIsBilledRatio:  f64ptr(0.02 / 0.035),
			AvgTokens:          f64ptr(1233.3),
			P95Tokens:          f64ptr(1800),
			AvgCostUSD:         f64ptr(0.011),
			P95CostUSD:         f64ptr(0.02),
			TTFTMsP50:          f64ptr(320),
			TTFTMsP95:          f64ptr(600),
			DurationMsP50:      f64ptr(2400),
			DurationMsP95:      f64ptr(4000),
			OutputTokPerSecP50: f64ptr(95.5),
			OutputTokPerSecP95: f64ptr(120),
			RateLimitRetries:   1,
			ToolCalls:          4,
			ToolErrors:         1,
			ToolErrorRate:      f64ptr(0.25),
			SwitchedRuns:       1,
			EscalatedRuns:      1,
			AbortedRuns:        1,
			SwitchedRate:       f64ptr(1.0 / 3.0),
			EscalatedRate:      f64ptr(1.0 / 3.0),
			AbortedRate:        f64ptr(1.0 / 3.0),
			RewoundRate:        f64ptr(0),
		}},
	}
	wantSeries := MetricsSeries{
		Bucket:  MetricsSeriesBucketDay,
		GroupBy: MetricsSeriesGroupByModel,
		Points: []MetricsSeriesPoint{{
			BucketStartMs:    1775779200000,
			GroupKey:         "anthropic/claude-sonnet-4",
			GroupLabel:       "anthropic/claude-sonnet-4",
			Runs:             3,
			Calls:            4,
			Tokens:           wantSummary.Tokens,
			CacheHitRate:     f64ptr(0.625),
			CostUSD:          0.035,
			BilledCostUSD:    0.02,
			EstimatedCostUSD: 0.015,
			RateLimitRetries: 1,
			SwitchedRuns:     1,
			EscalatedRuns:    1,
			AbortedRuns:      1,
		}},
	}
	wantOutliers := MetricsOutliers{
		Items: []MetricsOutlier{{
			RunID:             "run:1",
			ThreadID:          "7",
			ThreadTitle:       "Refactor routing",
			WorkspaceName:     "hush",
			RunSource:         "user",
			TurnIndex:         2,
			StartedAt:         1775779200000,
			DurationMs:        f64ptr(2400),
			Provider:          "openai-codex",
			ModelID:           "gpt-5-mini",
			Model:             "openai-codex/gpt-5-mini",
			ThinkingLevel:     "low",
			NextProvider:      "openai-codex",
			NextModelID:       "gpt-5-mini",
			NextModel:         "openai-codex/gpt-5-mini",
			NextThinkingLevel: "high",
			Tokens:            MetricsTokens{Input: 200, Output: 100, CacheRead: 800, Total: 1100},
			CacheHitRate:      f64ptr(0.8),
			CostUSD:           0.005,
			CostIsBilled:      true,
			RateLimitRetries:  1,
			SwitchedNextTurn:  true,
			Escalated:         true,
			Reason:            "rate_limited",
			Reasons:           []string{"rate_limited", "escalated", "switched"},
		}},
	}

	listener(t, path, func(c net.Conn, r *bufio.Reader) {
		q, err := readReq(r)
		if err != nil || q.Method != "hello" {
			return
		}
		reply(c, q, Hello{Version: 1, Epoch: "metrics-fixture", Capabilities: map[string]uint64{metricsCapability: MetricsVersion}})

		q, err = readReq(r)
		if err != nil || q.Method != metricsSummaryMethod || q.Params["callKind"] != "all" || q.Params["turnScope"] != "followup" {
			t.Errorf("summary req = %+v, %v", q, err)
			return
		}
		reply(c, q, wantSummary)

		q, err = readReq(r)
		if err != nil || q.Method != metricsBreakdownMethod || q.Params["by"] != "model" {
			t.Errorf("breakdown req = %+v, %v", q, err)
			return
		}
		reply(c, q, wantBreakdown)

		q, err = readReq(r)
		if err != nil || q.Method != metricsSeriesMethod || q.Params["bucket"] != "day" || q.Params["groupBy"] != "model" {
			t.Errorf("series req = %+v, %v", q, err)
			return
		}
		reply(c, q, wantSeries)

		q, err = readReq(r)
		if err != nil || q.Method != metricsOutliersMethod {
			t.Errorf("outliers req = %+v, %v", q, err)
			return
		}
		reply(c, q, wantOutliers)
	})

	client := NewClient(path, ClientOptions{Capabilities: map[string][]uint64{metricsCapability: {MetricsVersion}}})
	defer client.Close()

	gotSum, err := client.MetricsSummary(ctx, MetricsFilter{
		SinceMs:   i64ptr(1000),
		UntilMs:   i64ptr(2000),
		CallKind:  MetricsCallKindAll,
		TurnScope: MetricsTurnScopeFollowup,
		Workspace: "/tmp/repo",
	})
	if err != nil || !reflect.DeepEqual(gotSum, wantSummary) {
		t.Fatalf("MetricsSummary = %+v, %v", gotSum, err)
	}

	gotBD, err := client.MetricsBreakdown(ctx, MetricsBreakdownQuery{By: MetricsBreakdownByModel})
	if err != nil || !reflect.DeepEqual(gotBD, wantBreakdown) {
		t.Fatalf("MetricsBreakdown = %+v, %v", gotBD, err)
	}

	gotSeries, err := client.MetricsSeries(ctx, MetricsSeriesQuery{Bucket: MetricsSeriesBucketDay, GroupBy: MetricsSeriesGroupByModel})
	if err != nil || !reflect.DeepEqual(gotSeries, wantSeries) {
		t.Fatalf("MetricsSeries = %+v, %v", gotSeries, err)
	}

	gotOutliers, err := client.MetricsOutliers(ctx, MetricsOutliersQuery{Limit: 10})
	if err != nil || !reflect.DeepEqual(gotOutliers, wantOutliers) {
		t.Fatalf("MetricsOutliers = %+v, %v", gotOutliers, err)
	}

	// Client-side validation rejects invalid filters before hitting the socket.
	if _, err := client.MetricsSummary(ctx, MetricsFilter{SinceMs: i64ptr(200), UntilMs: i64ptr(100)}); !errors.Is(err, ErrProtocol) {
		t.Fatalf("reversed bounds = %v", err)
	}
	if _, err := client.MetricsBreakdown(ctx, MetricsBreakdownQuery{By: "bogus"}); !errors.Is(err, ErrProtocol) {
		t.Fatalf("invalid breakdown by = %v", err)
	}
	if _, err := client.MetricsSeries(ctx, MetricsSeriesQuery{Bucket: "week"}); !errors.Is(err, ErrProtocol) {
		t.Fatalf("invalid series bucket = %v", err)
	}
	if _, err := client.MetricsOutliers(ctx, MetricsOutliersQuery{Limit: 201}); !errors.Is(err, ErrProtocol) {
		t.Fatalf("invalid outliers limit = %v", err)
	}
}

func TestMetricsUnsupportedCapability(t *testing.T) {
	ctx, path := runContext(t)
	listener(t, path, func(c net.Conn, r *bufio.Reader) {
		q, err := readReq(r)
		if err != nil || q.Method != "hello" {
			return
		}
		reply(c, q, Hello{Version: 1, Epoch: "no-metrics", Capabilities: map[string]uint64{}})
		if q, err := readReq(r); err == nil {
			t.Errorf("metrics request sent without negotiation: %+v", q)
		}
	})
	client := NewClient(path, ClientOptions{Capabilities: map[string][]uint64{metricsCapability: {MetricsVersion}}})
	defer client.Close()
	_, err := client.MetricsSummary(ctx, MetricsFilter{})
	var serverErr *ServerError
	if !errors.As(err, &serverErr) || serverErr.Code != "unsupported_capability" || serverErr.Capability != metricsCapability {
		t.Fatalf("err = %v, want unsupported_capability for metrics", err)
	}
}
