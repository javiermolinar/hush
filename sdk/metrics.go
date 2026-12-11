package sdk

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"strings"
	"unicode/utf8"
)

const (
	MetricsVersion          = 1
	metricsCapability       = "metrics"
	metricsPrefix           = "ext.metrics."
	metricsSummaryMethod    = "ext.metrics.summary"
	metricsBreakdownMethod  = "ext.metrics.breakdown"
	metricsSeriesMethod     = "ext.metrics.series"
	metricsOutliersMethod   = "ext.metrics.outliers"
	metricsMaxTimeMs        = 253402300799999
	metricsMaxWorkspaceRune = 4096
	metricsMaxOutliersLimit = 200
)

type MetricsCallKind string

const (
	MetricsCallKindAll        MetricsCallKind = "all"
	MetricsCallKindGeneration MetricsCallKind = "generation"
	MetricsCallKindSubagent   MetricsCallKind = "subagent"
	MetricsCallKindCompaction MetricsCallKind = "compaction"
	MetricsCallKindTitle      MetricsCallKind = "title"
	MetricsCallKindRouter     MetricsCallKind = "router"
)

type MetricsTurnScope string

const (
	MetricsTurnScopeAll      MetricsTurnScope = "all"
	MetricsTurnScopeFirst    MetricsTurnScope = "first"
	MetricsTurnScopeFollowup MetricsTurnScope = "followup"
	MetricsTurnScopeSwitched MetricsTurnScope = "switched"
)

type MetricsBreakdownBy string

const (
	MetricsBreakdownByModel     MetricsBreakdownBy = "model"
	MetricsBreakdownByWorkspace MetricsBreakdownBy = "workspace"
	MetricsBreakdownByTier      MetricsBreakdownBy = "tier"
	MetricsBreakdownByCallKind  MetricsBreakdownBy = "callKind"
	MetricsBreakdownByRunSource MetricsBreakdownBy = "runSource"
)

type MetricsSeriesBucket string

const (
	MetricsSeriesBucketHour MetricsSeriesBucket = "hour"
	MetricsSeriesBucketDay  MetricsSeriesBucket = "day"
)

type MetricsSeriesGroupBy string

const (
	MetricsSeriesGroupByNone      MetricsSeriesGroupBy = "none"
	MetricsSeriesGroupByModel     MetricsSeriesGroupBy = "model"
	MetricsSeriesGroupByWorkspace MetricsSeriesGroupBy = "workspace"
)

type MetricsFilter struct {
	SinceMs   *int64           `json:"sinceMs,omitempty"`
	UntilMs   *int64           `json:"untilMs,omitempty"`
	Workspace string           `json:"workspace,omitempty"`
	CallKind  MetricsCallKind  `json:"callKind,omitempty"`
	TurnScope MetricsTurnScope `json:"turnScope,omitempty"`
}

type MetricsBreakdownQuery struct {
	MetricsFilter
	By MetricsBreakdownBy `json:"by"`
}

type MetricsSeriesQuery struct {
	MetricsFilter
	Bucket  MetricsSeriesBucket  `json:"bucket,omitempty"`
	GroupBy MetricsSeriesGroupBy `json:"groupBy,omitempty"`
}

type MetricsOutliersQuery struct {
	MetricsFilter
	Limit int `json:"limit,omitempty"`
}

type MetricsTokens struct {
	Input        uint64 `json:"input"`
	Output       uint64 `json:"output"`
	CacheRead    uint64 `json:"cacheRead"`
	CacheWrite   uint64 `json:"cacheWrite"`
	CacheWrite1h uint64 `json:"cacheWrite1h"`
	Reasoning    uint64 `json:"reasoning"`
	Total        uint64 `json:"total"`
}

type MetricsSummary struct {
	Runs                  int           `json:"runs"`
	Calls                 int           `json:"calls"`
	SettledRuns           int           `json:"settledRuns"`
	DoneRuns              int           `json:"doneRuns"`
	ExecutionSuccessRate  *float64      `json:"executionSuccessRate"`
	Tokens                MetricsTokens `json:"tokens"`
	CostInputUSD          float64       `json:"costInputUsd"`
	CostOutputUSD         float64       `json:"costOutputUsd"`
	CostCacheReadUSD      float64       `json:"costCacheReadUsd"`
	CostCacheWriteUSD     float64       `json:"costCacheWriteUsd"`
	CostUSD               float64       `json:"costUsd"`
	BilledCostUSD         float64       `json:"billedCostUsd"`
	EstimatedCostUSD      float64       `json:"estimatedCostUsd"`
	CacheHitRate          *float64      `json:"cacheHitRate"`
	FirstTurnCacheHitRate *float64      `json:"firstTurnCacheHitRate"`
	FollowupCacheHitRate  *float64      `json:"followupCacheHitRate"`
	OutputTokPerSecP50    *float64      `json:"outputTokPerSecP50"`
	OutputTokPerSecP95    *float64      `json:"outputTokPerSecP95"`
	RateLimitRetries      int           `json:"rateLimitRetries"`
	SwitchedRuns          int           `json:"switchedRuns"`
	EscalatedRuns         int           `json:"escalatedRuns"`
	AbortedRuns           int           `json:"abortedRuns"`
	RewoundRuns           int           `json:"rewoundRuns"`
	SwitchedRate          *float64      `json:"switchedRate"`
	EscalatedRate         *float64      `json:"escalatedRate"`
	AbortedRate           *float64      `json:"abortedRate"`
	RewoundRate           *float64      `json:"rewoundRate"`
}

type MetricsBreakdownRow struct {
	Key                string        `json:"key"`
	Label              string        `json:"label"`
	WorkspaceID        string        `json:"workspaceId,omitempty"`
	Provider           string        `json:"provider,omitempty"`
	ModelID            string        `json:"modelId,omitempty"`
	Runs               int           `json:"runs"`
	Calls              int           `json:"calls"`
	Share              float64       `json:"share"`
	Tokens             MetricsTokens `json:"tokens"`
	CacheHitRate       *float64      `json:"cacheHitRate"`
	CostInputUSD       float64       `json:"costInputUsd"`
	CostOutputUSD      float64       `json:"costOutputUsd"`
	CostCacheReadUSD   float64       `json:"costCacheReadUsd"`
	CostCacheWriteUSD  float64       `json:"costCacheWriteUsd"`
	CostUSD            float64       `json:"costUsd"`
	BilledCostUSD      float64       `json:"billedCostUsd"`
	EstimatedCostUSD   float64       `json:"estimatedCostUsd"`
	CostIsBilledRatio  *float64      `json:"costIsBilledRatio"`
	AvgTokens          *float64      `json:"avgTokens"`
	P95Tokens          *float64      `json:"p95Tokens"`
	AvgCostUSD         *float64      `json:"avgCostUsd"`
	P95CostUSD         *float64      `json:"p95CostUsd"`
	TTFTMsP50          *float64      `json:"ttftMsP50"`
	TTFTMsP95          *float64      `json:"ttftMsP95"`
	DurationMsP50      *float64      `json:"durationMsP50"`
	DurationMsP95      *float64      `json:"durationMsP95"`
	OutputTokPerSecP50 *float64      `json:"outputTokPerSecP50"`
	OutputTokPerSecP95 *float64      `json:"outputTokPerSecP95"`
	RateLimitRetries   int           `json:"rateLimitRetries"`
	ToolCalls          int           `json:"toolCalls"`
	ToolErrors         int           `json:"toolErrors"`
	ToolErrorRate      *float64      `json:"toolErrorRate"`
	SwitchedRuns       int           `json:"switchedRuns"`
	EscalatedRuns      int           `json:"escalatedRuns"`
	AbortedRuns        int           `json:"abortedRuns"`
	RewoundRuns        int           `json:"rewoundRuns"`
	SwitchedRate       *float64      `json:"switchedRate"`
	EscalatedRate      *float64      `json:"escalatedRate"`
	AbortedRate        *float64      `json:"abortedRate"`
	RewoundRate        *float64      `json:"rewoundRate"`
}

type MetricsBreakdown struct {
	By   MetricsBreakdownBy    `json:"by"`
	Rows []MetricsBreakdownRow `json:"rows"`
}

type MetricsSeriesPoint struct {
	BucketStartMs     int64         `json:"bucketStartMs"`
	GroupKey          string        `json:"groupKey,omitempty"`
	GroupLabel        string        `json:"groupLabel,omitempty"`
	Runs              int           `json:"runs"`
	Calls             int           `json:"calls"`
	Tokens            MetricsTokens `json:"tokens"`
	CacheHitRate      *float64      `json:"cacheHitRate"`
	CostInputUSD      float64       `json:"costInputUsd"`
	CostOutputUSD     float64       `json:"costOutputUsd"`
	CostCacheReadUSD  float64       `json:"costCacheReadUsd"`
	CostCacheWriteUSD float64       `json:"costCacheWriteUsd"`
	CostUSD           float64       `json:"costUsd"`
	BilledCostUSD     float64       `json:"billedCostUsd"`
	EstimatedCostUSD  float64       `json:"estimatedCostUsd"`
	RateLimitRetries  int           `json:"rateLimitRetries"`
	SwitchedRuns      int           `json:"switchedRuns"`
	EscalatedRuns     int           `json:"escalatedRuns"`
	AbortedRuns       int           `json:"abortedRuns"`
	RewoundRuns       int           `json:"rewoundRuns"`
}

type MetricsSeries struct {
	Bucket  MetricsSeriesBucket  `json:"bucket"`
	GroupBy MetricsSeriesGroupBy `json:"groupBy"`
	Points  []MetricsSeriesPoint `json:"points"`
}

type MetricsOutlier struct {
	RunID             string        `json:"runId"`
	ThreadID          ID            `json:"threadId"`
	SubagentThreadID  ID            `json:"subagentThreadId,omitempty"`
	ThreadTitle       string        `json:"threadTitle"`
	WorkspaceID       string        `json:"workspaceId,omitempty"`
	WorkspaceName     string        `json:"workspaceName"`
	RunSource         string        `json:"runSource"`
	TurnIndex         int           `json:"turnIndex"`
	StartedAt         int64         `json:"startedAt"`
	DurationMs        *float64      `json:"durationMs"`
	Provider          string        `json:"provider"`
	ModelID           string        `json:"modelId"`
	Model             string        `json:"model"`
	ThinkingLevel     string        `json:"thinkingLevel"`
	NextProvider      string        `json:"nextProvider,omitempty"`
	NextModelID       string        `json:"nextModelId,omitempty"`
	NextModel         string        `json:"nextModel,omitempty"`
	NextThinkingLevel string        `json:"nextThinkingLevel,omitempty"`
	Tokens            MetricsTokens `json:"tokens"`
	CacheHitRate      *float64      `json:"cacheHitRate"`
	CostUSD           float64       `json:"costUsd"`
	CostIsBilled      bool          `json:"costIsBilled"`
	RateLimitRetries  int           `json:"rateLimitRetries"`
	ToolErrors        int           `json:"toolErrors"`
	Aborted           bool          `json:"aborted"`
	Rewound           bool          `json:"rewound"`
	SwitchedNextTurn  bool          `json:"switchedNextTurn"`
	Escalated         bool          `json:"escalated"`
	Reason            string        `json:"reason"`
	Reasons           []string      `json:"reasons"`
}

type MetricsOutliers struct {
	Items []MetricsOutlier `json:"items"`
}

func validMetricsCallKind(v MetricsCallKind) bool {
	switch v {
	case "", MetricsCallKindAll, MetricsCallKindGeneration, MetricsCallKindSubagent,
		MetricsCallKindCompaction, MetricsCallKindTitle, MetricsCallKindRouter:
		return true
	}
	return false
}

func validMetricsTurnScope(v MetricsTurnScope) bool {
	switch v {
	case "", MetricsTurnScopeAll, MetricsTurnScopeFirst, MetricsTurnScopeFollowup, MetricsTurnScopeSwitched:
		return true
	}
	return false
}

func validMetricsBreakdownBy(v MetricsBreakdownBy) bool {
	switch v {
	case MetricsBreakdownByModel, MetricsBreakdownByWorkspace, MetricsBreakdownByTier,
		MetricsBreakdownByCallKind, MetricsBreakdownByRunSource:
		return true
	}
	return false
}

func validMetricsSeriesBucket(v MetricsSeriesBucket) bool {
	switch v {
	case "", MetricsSeriesBucketHour, MetricsSeriesBucketDay:
		return true
	}
	return false
}

func validMetricsSeriesGroupBy(v MetricsSeriesGroupBy) bool {
	switch v {
	case "", MetricsSeriesGroupByNone, MetricsSeriesGroupByModel, MetricsSeriesGroupByWorkspace:
		return true
	}
	return false
}

func (f MetricsFilter) valid() bool {
	if f.SinceMs != nil && (*f.SinceMs < 0 || *f.SinceMs > metricsMaxTimeMs) {
		return false
	}
	if f.UntilMs != nil && (*f.UntilMs < 0 || *f.UntilMs > metricsMaxTimeMs) {
		return false
	}
	if f.SinceMs != nil && f.UntilMs != nil && *f.SinceMs > *f.UntilMs {
		return false
	}
	if f.Workspace != "" && (!utf8.ValidString(f.Workspace) || strings.ContainsRune(f.Workspace, 0) || utf8.RuneCountInString(f.Workspace) > metricsMaxWorkspaceRune) {
		return false
	}
	return validMetricsCallKind(f.CallKind) && validMetricsTurnScope(f.TurnScope)
}

func validNonNegFloat(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0
}

func validOptionalRate(v *float64) bool {
	if v == nil {
		return true
	}
	return !math.IsNaN(*v) && !math.IsInf(*v, 0) && *v >= 0 && *v <= 1.000001
}

func validOptionalNonNeg(v *float64) bool {
	if v == nil {
		return true
	}
	return validNonNegFloat(*v)
}

func (c *Client) metricsSession(ctx context.Context) (*session, error) {
	s, err := c.connect(ctx)
	if err != nil {
		return nil, err
	}
	if s.hello.Capabilities[metricsCapability] != MetricsVersion {
		return nil, &ServerError{Code: "unsupported_capability", Capability: metricsCapability, Message: "Metrics were not negotiated"}
	}
	return s, nil
}

func decodeMetricsStrict[T any](raw any) (T, error) {
	var out T
	data, err := json.Marshal(raw)
	if err != nil {
		return out, ErrProtocol
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return out, ErrProtocol
	}
	return out, nil
}

func (c *Client) MetricsSummary(ctx context.Context, filter MetricsFilter) (MetricsSummary, error) {
	if !filter.valid() {
		return MetricsSummary{}, ErrProtocol
	}
	s, err := c.metricsSession(ctx)
	if err != nil {
		return MetricsSummary{}, err
	}
	var out MetricsSummary
	_, err = s.call(ctx, metricsSummaryMethod, filter, func(raw any) error {
		v, err := decodeMetricsStrict[MetricsSummary](raw)
		if err != nil {
			return err
		}
		if v.Runs < 0 || v.Calls < 0 || v.SettledRuns < 0 || v.DoneRuns < 0 || v.DoneRuns > v.SettledRuns ||
			v.RateLimitRetries < 0 || v.SwitchedRuns < 0 || v.EscalatedRuns < 0 || v.AbortedRuns < 0 || v.RewoundRuns < 0 ||
			!validNonNegFloat(v.CostInputUSD) || !validNonNegFloat(v.CostOutputUSD) || !validNonNegFloat(v.CostCacheReadUSD) ||
			!validNonNegFloat(v.CostCacheWriteUSD) || !validNonNegFloat(v.CostUSD) || !validNonNegFloat(v.BilledCostUSD) ||
			!validNonNegFloat(v.EstimatedCostUSD) || !validOptionalRate(v.ExecutionSuccessRate) ||
			!validOptionalRate(v.CacheHitRate) || !validOptionalRate(v.FirstTurnCacheHitRate) || !validOptionalRate(v.FollowupCacheHitRate) ||
			!validOptionalNonNeg(v.OutputTokPerSecP50) || !validOptionalNonNeg(v.OutputTokPerSecP95) ||
			!validOptionalRate(v.SwitchedRate) || !validOptionalRate(v.EscalatedRate) ||
			!validOptionalRate(v.AbortedRate) || !validOptionalRate(v.RewoundRate) {
			return ErrProtocol
		}
		out = v
		return nil
	})
	if err != nil {
		return MetricsSummary{}, err
	}
	return out, nil
}

func (c *Client) MetricsBreakdown(ctx context.Context, query MetricsBreakdownQuery) (MetricsBreakdown, error) {
	if !query.MetricsFilter.valid() || !validMetricsBreakdownBy(query.By) {
		return MetricsBreakdown{}, ErrProtocol
	}
	s, err := c.metricsSession(ctx)
	if err != nil {
		return MetricsBreakdown{}, err
	}
	var out MetricsBreakdown
	_, err = s.call(ctx, metricsBreakdownMethod, query, func(raw any) error {
		v, err := decodeMetricsStrict[MetricsBreakdown](raw)
		if err != nil {
			return err
		}
		if v.By != query.By || v.Rows == nil {
			return ErrProtocol
		}
		for _, r := range v.Rows {
			if r.Key == "" || r.Runs < 0 || r.Calls < 0 || r.RateLimitRetries < 0 || r.ToolCalls < 0 || r.ToolErrors < 0 ||
				r.SwitchedRuns < 0 || r.EscalatedRuns < 0 || r.AbortedRuns < 0 || r.RewoundRuns < 0 ||
				!validNonNegFloat(r.Share) || r.Share > 1.000001 ||
				!validNonNegFloat(r.CostInputUSD) || !validNonNegFloat(r.CostOutputUSD) || !validNonNegFloat(r.CostCacheReadUSD) ||
				!validNonNegFloat(r.CostCacheWriteUSD) || !validNonNegFloat(r.CostUSD) || !validNonNegFloat(r.BilledCostUSD) ||
				!validNonNegFloat(r.EstimatedCostUSD) || !validOptionalRate(r.CacheHitRate) || !validOptionalRate(r.CostIsBilledRatio) ||
				!validOptionalNonNeg(r.AvgTokens) || !validOptionalNonNeg(r.P95Tokens) || !validOptionalNonNeg(r.AvgCostUSD) ||
				!validOptionalNonNeg(r.P95CostUSD) || !validOptionalNonNeg(r.TTFTMsP50) || !validOptionalNonNeg(r.TTFTMsP95) ||
				!validOptionalNonNeg(r.DurationMsP50) || !validOptionalNonNeg(r.DurationMsP95) ||
				!validOptionalNonNeg(r.OutputTokPerSecP50) || !validOptionalNonNeg(r.OutputTokPerSecP95) ||
				!validOptionalRate(r.ToolErrorRate) || !validOptionalRate(r.SwitchedRate) || !validOptionalRate(r.EscalatedRate) ||
				!validOptionalRate(r.AbortedRate) || !validOptionalRate(r.RewoundRate) {
				return ErrProtocol
			}
		}
		out = v
		return nil
	})
	if err != nil {
		return MetricsBreakdown{}, err
	}
	return out, nil
}

func (c *Client) MetricsSeries(ctx context.Context, query MetricsSeriesQuery) (MetricsSeries, error) {
	if !query.MetricsFilter.valid() || !validMetricsSeriesBucket(query.Bucket) || !validMetricsSeriesGroupBy(query.GroupBy) {
		return MetricsSeries{}, ErrProtocol
	}
	s, err := c.metricsSession(ctx)
	if err != nil {
		return MetricsSeries{}, err
	}
	var out MetricsSeries
	_, err = s.call(ctx, metricsSeriesMethod, query, func(raw any) error {
		v, err := decodeMetricsStrict[MetricsSeries](raw)
		if err != nil {
			return err
		}
		if (v.Bucket != MetricsSeriesBucketHour && v.Bucket != MetricsSeriesBucketDay) ||
			(query.Bucket != "" && v.Bucket != query.Bucket) ||
			(query.GroupBy != "" && v.GroupBy != query.GroupBy) ||
			!validMetricsSeriesGroupBy(v.GroupBy) || v.Points == nil {
			return ErrProtocol
		}
		for _, p := range v.Points {
			if p.BucketStartMs < 0 || p.Runs < 0 || p.Calls < 0 || p.RateLimitRetries < 0 ||
				p.SwitchedRuns < 0 || p.EscalatedRuns < 0 || p.AbortedRuns < 0 || p.RewoundRuns < 0 ||
				!validNonNegFloat(p.CostInputUSD) || !validNonNegFloat(p.CostOutputUSD) || !validNonNegFloat(p.CostCacheReadUSD) ||
				!validNonNegFloat(p.CostCacheWriteUSD) || !validNonNegFloat(p.CostUSD) || !validNonNegFloat(p.BilledCostUSD) ||
				!validNonNegFloat(p.EstimatedCostUSD) || !validOptionalRate(p.CacheHitRate) {
				return ErrProtocol
			}
		}
		out = v
		return nil
	})
	if err != nil {
		return MetricsSeries{}, err
	}
	return out, nil
}

func (c *Client) MetricsOutliers(ctx context.Context, query MetricsOutliersQuery) (MetricsOutliers, error) {
	if !query.MetricsFilter.valid() || query.Limit < 0 || query.Limit > metricsMaxOutliersLimit {
		return MetricsOutliers{}, ErrProtocol
	}
	s, err := c.metricsSession(ctx)
	if err != nil {
		return MetricsOutliers{}, err
	}
	var out MetricsOutliers
	_, err = s.call(ctx, metricsOutliersMethod, query, func(raw any) error {
		v, err := decodeMetricsStrict[MetricsOutliers](raw)
		if err != nil {
			return err
		}
		if v.Items == nil || (query.Limit > 0 && len(v.Items) > query.Limit) {
			return ErrProtocol
		}
		for _, item := range v.Items {
			if item.RunID == "" || !item.ThreadID.Valid() || (item.SubagentThreadID != "" && !item.SubagentThreadID.Valid()) ||
				item.TurnIndex < 0 || item.StartedAt < 0 || item.RateLimitRetries < 0 || item.ToolErrors < 0 ||
				!validOptionalNonNeg(item.DurationMs) || !validOptionalRate(item.CacheHitRate) ||
				!validNonNegFloat(item.CostUSD) || item.Reason == "" || len(item.Reasons) == 0 {
				return ErrProtocol
			}
		}
		out = v
		return nil
	})
	if err != nil {
		return MetricsOutliers{}, err
	}
	return out, nil
}
