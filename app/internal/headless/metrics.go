package headless

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/javiermolinar/hush/sdk"
	"github.com/spf13/pflag"
)

type metricsOptions struct {
	op        string
	since     string
	workspace string
	by        string
	callKind  string
	turns     string
	bucket    string
	limit     int

	sinceMs    *int64
	callKindV  sdk.MetricsCallKind
	turnScopeV sdk.MetricsTurnScope
	byV        sdk.MetricsBreakdownBy
	groupByV   sdk.MetricsSeriesGroupBy
	bucketV    sdk.MetricsSeriesBucket
}

var metricsFlags = []string{"since", "workspace", "by", "call-kind", "turns", "bucket"}

func (m *metricsOptions) flags(f *pflag.FlagSet) {
	f.StringVar(&m.since, "since", "", "")
	f.StringVar(&m.workspace, "workspace", "", "")
	f.StringVar(&m.by, "by", "", "")
	f.StringVar(&m.callKind, "call-kind", "", "")
	f.StringVar(&m.turns, "turns", "", "")
	f.StringVar(&m.bucket, "bucket", "", "")
}

func (*metricsOptions) haveFlags(f *pflag.FlagSet) bool {
	return slices.ContainsFunc(metricsFlags, f.Changed)
}

func parseSinceWindow(value string, now time.Time) (*int64, error) {
	v := strings.TrimSpace(value)
	if v == "" || v == "all" {
		return nil, nil
	}
	if len(v) >= 2 {
		unit := v[len(v)-1]
		numStr := v[:len(v)-1]
		if n, err := strconv.ParseInt(numStr, 10, 64); err == nil && n > 0 {
			var unitDur time.Duration
			switch unit {
			case 'm':
				unitDur = time.Minute
			case 'h':
				unitDur = time.Hour
			case 'd':
				unitDur = 24 * time.Hour
			case 'w':
				unitDur = 7 * 24 * time.Hour
			}
			if unitDur > 0 {
				const maxDur = time.Duration(1<<63 - 1)
				if n > int64(maxDur/unitDur) {
					return nil, fmt.Errorf("invalid --since %q; duration is too large", value)
				}
				ms := now.Add(-time.Duration(n) * unitDur).UnixMilli()
				if ms < 0 {
					ms = 0
				}
				return &ms, nil
			}
		}
	}
	if dur, err := time.ParseDuration(v); err == nil {
		if dur <= 0 {
			return nil, errors.New("--since duration must be positive (e.g. 24h, 7d, 30d, or all)")
		}
		ms := now.Add(-dur).UnixMilli()
		if ms < 0 {
			ms = 0
		}
		return &ms, nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		ms := t.UnixMilli()
		if ms < 0 {
			return nil, errors.New("--since timestamp must not be negative")
		}
		return &ms, nil
	}
	if t, err := time.Parse("2006-01-02", v); err == nil {
		ms := t.UTC().UnixMilli()
		return &ms, nil
	}
	return nil, fmt.Errorf("invalid --since %q; use a duration like 24h, 7d, 30d, an RFC3339 timestamp, or all", value)
}

func isHexWorkspaceID(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func resolveMetricsWorkspace(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if isHexWorkspaceID(raw) || strings.HasPrefix(raw, "git:") || strings.HasPrefix(raw, "dir:") || filepath.IsAbs(raw) {
		return raw, nil
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("resolve --workspace: %w", err)
	}
	return abs, nil
}

func parseMetricsCallKind(raw string) (sdk.MetricsCallKind, error) {
	switch raw {
	case "":
		return "", nil
	case "all":
		return sdk.MetricsCallKindAll, nil
	case "generation":
		return sdk.MetricsCallKindGeneration, nil
	case "subagent":
		return sdk.MetricsCallKindSubagent, nil
	case "compaction":
		return sdk.MetricsCallKindCompaction, nil
	case "title":
		return sdk.MetricsCallKindTitle, nil
	case "router":
		return sdk.MetricsCallKindRouter, nil
	default:
		return "", fmt.Errorf("invalid --call-kind %q; use all, generation, subagent, compaction, title, or router", raw)
	}
}

func parseMetricsTurns(raw string) (sdk.MetricsTurnScope, error) {
	switch raw {
	case "", "all":
		return sdk.MetricsTurnScopeAll, nil
	case "first":
		return sdk.MetricsTurnScopeFirst, nil
	case "followup":
		return sdk.MetricsTurnScopeFollowup, nil
	case "switched":
		return sdk.MetricsTurnScopeSwitched, nil
	default:
		return "", fmt.Errorf("invalid --turns %q; use all, first, followup, or switched", raw)
	}
}

func parseMetricsBreakdownBy(raw string) (sdk.MetricsBreakdownBy, error) {
	switch raw {
	case "", "model":
		return sdk.MetricsBreakdownByModel, nil
	case "workspace":
		return sdk.MetricsBreakdownByWorkspace, nil
	case "tier":
		return sdk.MetricsBreakdownByTier, nil
	case "call-kind", "callKind":
		return sdk.MetricsBreakdownByCallKind, nil
	case "source", "run-source", "runSource":
		return sdk.MetricsBreakdownByRunSource, nil
	default:
		return "", fmt.Errorf("invalid --by %q; use model, workspace, tier, call-kind, or source", raw)
	}
}

func parseMetricsSeriesGroupBy(raw string) (sdk.MetricsSeriesGroupBy, error) {
	switch raw {
	case "", "none":
		return sdk.MetricsSeriesGroupByNone, nil
	case "model":
		return sdk.MetricsSeriesGroupByModel, nil
	case "workspace":
		return sdk.MetricsSeriesGroupByWorkspace, nil
	default:
		return "", fmt.Errorf("invalid --by %q for series; use none, model, or workspace", raw)
	}
}

func parseMetricsBucket(raw string) (sdk.MetricsSeriesBucket, error) {
	switch raw {
	case "", "day":
		return sdk.MetricsSeriesBucketDay, nil
	case "hour":
		return sdk.MetricsSeriesBucketHour, nil
	default:
		return "", fmt.Errorf("invalid --bucket %q; use hour or day", raw)
	}
}

func (m *metricsOptions) parse(f *pflag.FlagSet, args []string, limit int, now time.Time) error {
	if len(args) == 0 {
		return errors.New("use metrics summary, breakdown, series, or outliers")
	}
	if len(args) != 1 {
		return errors.New("metrics subcommands do not accept extra positional arguments")
	}
	m.op = args[0]
	allowed := []string{"socket", "backend", "profile", "json", "since", "workspace", "call-kind", "turns"}
	switch m.op {
	case "summary":
	case "breakdown":
		allowed = append(allowed, "by")
	case "series":
		allowed = append(allowed, "bucket", "by")
	case "outliers":
		allowed = append(allowed, "limit")
	default:
		return errors.New("use metrics summary, breakdown, series, or outliers")
	}
	var invalid string
	f.Visit(func(v *pflag.Flag) {
		if invalid == "" && !slices.Contains(allowed, v.Name) {
			invalid = v.Name
		}
	})
	if invalid != "" {
		return fmt.Errorf("--%s is not valid for metrics %s", invalid, m.op)
	}
	for _, name := range []string{"since", "workspace", "by", "call-kind", "turns", "bucket", "socket", "backend"} {
		if f.Changed(name) && f.Lookup(name).Value.String() == "" {
			return fmt.Errorf("--%s must not be empty", name)
		}
	}
	var err error
	if f.Changed("since") {
		if m.sinceMs, err = parseSinceWindow(m.since, now); err != nil {
			return err
		}
	}
	if f.Changed("call-kind") {
		if m.callKindV, err = parseMetricsCallKind(m.callKind); err != nil {
			return err
		}
	}
	if f.Changed("turns") {
		if m.turnScopeV, err = parseMetricsTurns(m.turns); err != nil {
			return err
		}
	}
	switch m.op {
	case "breakdown":
		if m.byV, err = parseMetricsBreakdownBy(m.by); err != nil {
			return err
		}
	case "series":
		if m.bucketV, err = parseMetricsBucket(m.bucket); err != nil {
			return err
		}
		if m.groupByV, err = parseMetricsSeriesGroupBy(m.by); err != nil {
			return err
		}
	case "outliers":
		if f.Changed("limit") {
			if limit < 1 || limit > 200 {
				return errors.New("--limit must be between 1 and 200")
			}
			m.limit = limit
		} else {
			m.limit = 25
		}
	}
	return nil
}

func (m metricsOptions) filter() (sdk.MetricsFilter, error) {
	ws, err := resolveMetricsWorkspace(m.workspace)
	if err != nil {
		return sdk.MetricsFilter{}, err
	}
	return sdk.MetricsFilter{
		SinceMs:   m.sinceMs,
		Workspace: ws,
		CallKind:  m.callKindV,
		TurnScope: m.turnScopeV,
	}, nil
}

func (m metricsOptions) run(ctx context.Context, c *sdk.Client, asJSON bool, out io.Writer) error {
	filter, err := m.filter()
	if err != nil {
		return err
	}
	switch m.op {
	case "summary":
		res, err := c.MetricsSummary(ctx, filter)
		if err != nil {
			return err
		}
		if asJSON {
			return writeValue(out, true, res, "")
		}
		return formatMetricsSummary(out, res)
	case "breakdown":
		res, err := c.MetricsBreakdown(ctx, sdk.MetricsBreakdownQuery{MetricsFilter: filter, By: m.byV})
		if err != nil {
			return err
		}
		if asJSON {
			return writeValue(out, true, res, "")
		}
		return formatMetricsBreakdown(out, res)
	case "series":
		res, err := c.MetricsSeries(ctx, sdk.MetricsSeriesQuery{MetricsFilter: filter, Bucket: m.bucketV, GroupBy: m.groupByV})
		if err != nil {
			return err
		}
		if asJSON {
			return writeValue(out, true, res, "")
		}
		return formatMetricsSeries(out, res)
	case "outliers":
		res, err := c.MetricsOutliers(ctx, sdk.MetricsOutliersQuery{MetricsFilter: filter, Limit: m.limit})
		if err != nil {
			return err
		}
		if asJSON {
			return writeValue(out, true, res, "")
		}
		return formatMetricsOutliers(out, res)
	default:
		return errors.New("unknown metrics command")
	}
}

func fmtPct(rate *float64) string {
	if rate == nil {
		return "—"
	}
	return fmt.Sprintf("%.1f%%", *rate*100)
}

func fmtTokPerSec(v *float64) string {
	if v == nil {
		return "—"
	}
	return fmt.Sprintf("%.1f", *v)
}

func fmtTokens(n uint64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1fB", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	default:
		return strconv.FormatUint(n, 10)
	}
}

func fmtUSD(v float64) string {
	if v == 0 {
		return "$0.00"
	}
	if v < 0.01 {
		return fmt.Sprintf("$%.4f", v)
	}
	return fmt.Sprintf("$%.2f", v)
}

func fmtBillingLabel(billed, est float64, ratio *float64) string {
	if billed > 0 && est > 0 {
		if ratio != nil {
			return fmt.Sprintf("mixed (%.0f%% billed)", *ratio*100)
		}
		return "mixed"
	}
	if billed > 0 {
		return "billed"
	}
	if est > 0 {
		return "est."
	}
	if ratio != nil {
		if *ratio >= 0.999 {
			return "billed"
		}
		if *ratio <= 0.001 {
			return "est."
		}
		return fmt.Sprintf("mixed (%.0f%% billed)", *ratio*100)
	}
	return "—"
}

func fmtSummaryCostCue(s sdk.MetricsSummary) string {
	if s.BilledCostUSD > 0 && s.EstimatedCostUSD > 0 {
		return fmt.Sprintf("%s total (%s billed, %s est.)", fmtUSD(s.CostUSD), fmtUSD(s.BilledCostUSD), fmtUSD(s.EstimatedCostUSD))
	}
	if s.BilledCostUSD > 0 {
		return fmt.Sprintf("%s (billed)", fmtUSD(s.CostUSD))
	}
	if s.EstimatedCostUSD > 0 {
		return fmt.Sprintf("%s (est.)", fmtUSD(s.CostUSD))
	}
	return fmtUSD(s.CostUSD)
}

func formatMetricsSummary(out io.Writer, s sdk.MetricsSummary) error {
	_, err := fmt.Fprintf(out,
		"Runs:     %d (%s ok, %d calls)\n"+
			"Tokens:   %s total (%s in, %s out, %s cache read, %s cache write)\n"+
			"Cache %%:  %s overall (Turn 1: %s | Follow-up: %s)\n"+
			"tok/s:    %s p50 (%s p95)\n"+
			"Cost:     %s [cache read %s, cache write %s]\n"+
			"Signals:  429s: %d | Switch %%: %s (%d) | Escalated: %s (%d) | Aborted: %s (%d) | Rewound: %s (%d)\n",
		s.Runs, fmtPct(s.ExecutionSuccessRate), s.Calls,
		fmtTokens(s.Tokens.Total), fmtTokens(s.Tokens.Input), fmtTokens(s.Tokens.Output), fmtTokens(s.Tokens.CacheRead), fmtTokens(s.Tokens.CacheWrite),
		fmtPct(s.CacheHitRate), fmtPct(s.FirstTurnCacheHitRate), fmtPct(s.FollowupCacheHitRate),
		fmtTokPerSec(s.OutputTokPerSecP50), fmtTokPerSec(s.OutputTokPerSecP95),
		fmtSummaryCostCue(s), fmtUSD(s.CostCacheReadUSD), fmtUSD(s.CostCacheWriteUSD),
		s.RateLimitRetries,
		fmtPct(s.SwitchedRate), s.SwitchedRuns,
		fmtPct(s.EscalatedRate), s.EscalatedRuns,
		fmtPct(s.AbortedRate), s.AbortedRuns,
		fmtPct(s.RewoundRate), s.RewoundRuns,
	)
	return err
}

// metricCell keeps external text inside one terminal-table cell. Leave
// ordinary labels unchanged, but quote cells containing controls so tabs and
// newlines cannot change the table and ESC cannot reach the terminal.
func metricCell(s string) string {
	if strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return strconv.QuoteToGraphic(s)
	}
	return s
}

func formatMetricsBreakdown(out io.Writer, b sdk.MetricsBreakdown) error {
	if len(b.Rows) == 0 {
		_, err := fmt.Fprintln(out, "No metrics rows.")
		return err
	}
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	groupHeader := strings.ToUpper(string(b.By))
	fmt.Fprintf(w, "%s\tRUNS\tCALLS\tSHARE\tTOKENS\tCache %%\ttok/s\t429s\tSwitch %%\tCOST\tBILLING\n", groupHeader)
	for _, r := range b.Rows {
		label := r.Label
		if label == "" {
			label = r.Key
		}
		fmt.Fprintf(w, "%s\t%d\t%d\t%.1f%%\t%s\t%s\t%s\t%d\t%s\t%s\t%s\n",
			metricCell(label),
			r.Runs,
			r.Calls,
			r.Share*100,
			fmtTokens(r.Tokens.Total),
			fmtPct(r.CacheHitRate),
			fmtTokPerSec(r.OutputTokPerSecP50),
			r.RateLimitRetries,
			fmtPct(r.SwitchedRate),
			fmtUSD(r.CostUSD),
			fmtBillingLabel(r.BilledCostUSD, r.EstimatedCostUSD, r.CostIsBilledRatio),
		)
	}
	return w.Flush()
}

func formatMetricsSeries(out io.Writer, s sdk.MetricsSeries) error {
	if len(s.Points) == 0 {
		_, err := fmt.Fprintln(out, "No metrics series points.")
		return err
	}
	grouped := s.GroupBy != "" && s.GroupBy != sdk.MetricsSeriesGroupByNone
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	if grouped {
		fmt.Fprintln(w, "BUCKET\tGROUP\tRUNS\tCALLS\tTOKENS\tCache %\t429s\tSwitch\tAbort\tCOST\tBILLING")
	} else {
		fmt.Fprintln(w, "BUCKET\tRUNS\tCALLS\tTOKENS\tCache %\t429s\tSwitch\tAbort\tCOST\tBILLING")
	}
	for _, p := range s.Points {
		ts := time.UnixMilli(p.BucketStartMs).UTC()
		bucketStr := ts.Format("2006-01-02")
		if s.Bucket == sdk.MetricsSeriesBucketHour {
			bucketStr = ts.Format("2006-01-02 15:00Z")
		}
		billing := fmtBillingLabel(p.BilledCostUSD, p.EstimatedCostUSD, nil)
		if grouped {
			label := p.GroupLabel
			if label == "" {
				label = p.GroupKey
			}
			fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%s\t%s\t%d\t%d\t%d\t%s\t%s\n",
				bucketStr, metricCell(label), p.Runs, p.Calls, fmtTokens(p.Tokens.Total), fmtPct(p.CacheHitRate),
				p.RateLimitRetries, p.SwitchedRuns, p.AbortedRuns, fmtUSD(p.CostUSD), billing)
		} else {
			fmt.Fprintf(w, "%s\t%d\t%d\t%s\t%s\t%d\t%d\t%d\t%s\t%s\n",
				bucketStr, p.Runs, p.Calls, fmtTokens(p.Tokens.Total), fmtPct(p.CacheHitRate),
				p.RateLimitRetries, p.SwitchedRuns, p.AbortedRuns, fmtUSD(p.CostUSD), billing)
		}
	}
	return w.Flush()
}

func formatMetricsOutliers(out io.Writer, o sdk.MetricsOutliers) error {
	if len(o.Items) == 0 {
		_, err := fmt.Fprintln(out, "No outlier runs.")
		return err
	}
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "TIME\tTHREAD\tWORKSPACE\tMODEL\tTURN\tREASON\tCache %\t429s\tCOST")
	for _, item := range o.Items {
		when := time.UnixMilli(item.StartedAt).UTC().Format("2006-01-02 15:04Z")
		thread := "#" + string(item.ThreadID)
		if item.ThreadTitle != "" {
			title := item.ThreadTitle
			if len([]rune(title)) > 32 {
				title = string([]rune(title)[:31]) + "…"
			}
			thread += " " + title
		}
		model := item.Model
		if item.SwitchedNextTurn && item.NextModel != "" {
			if item.NextModel == item.Model && item.NextThinkingLevel != "" && item.NextThinkingLevel != item.ThinkingLevel {
				model = fmt.Sprintf("%s (%s->%s)", item.Model, item.ThinkingLevel, item.NextThinkingLevel)
			} else {
				model = fmt.Sprintf("%s -> %s", item.Model, item.NextModel)
			}
		}
		turn := fmt.Sprintf("T%d", item.TurnIndex)
		if item.RunSource != "" && item.RunSource != "user" {
			turn += " [" + item.RunSource + "]"
		}
		reason := strings.Join(item.Reasons, ",")
		if reason == "" {
			reason = item.Reason
		}
		cue := "est."
		if item.CostIsBilled {
			cue = "billed"
		}
		costStr := fmt.Sprintf("%s (%s)", fmtUSD(item.CostUSD), cue)
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\n",
			when, metricCell(thread), metricCell(item.WorkspaceName), metricCell(model), metricCell(turn), metricCell(reason), fmtPct(item.CacheHitRate), item.RateLimitRetries, costStr)
	}
	return w.Flush()
}
