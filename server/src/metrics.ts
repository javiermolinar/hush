import { object, WireError } from "./wire.js";

export const metricsVersion = 1;

const MAX_TIME_MS = 253402300799999; // 9999-12-31T23:59:59.999Z
const MAX_WORKSPACE_CHARS = 4096;
const MAX_OUTLIERS_LIMIT = 200;
export const DEFAULT_OUTLIERS_LIMIT = 25;

export type MetricsCallKindFilter = "all" | "generation" | "subagent" | "compaction" | "title" | "router";
export type MetricsTurnScope = "all" | "first" | "followup" | "switched";
export type MetricsBreakdownBy = "model" | "workspace" | "tier" | "callKind" | "runSource";
export type MetricsSeriesBucket = "hour" | "day";
export type MetricsSeriesGroupBy = "none" | "model" | "workspace";
export type MetricsRunSource = "user" | "plan" | "schedule" | "subagent";

export interface MetricsFilterQuery {
  sinceMs?: number;
  untilMs?: number;
  workspace?: string;
  callKind?: MetricsCallKindFilter;
  turnScope?: MetricsTurnScope;
}

export type MetricsSummaryQuery = MetricsFilterQuery;

export interface MetricsBreakdownQuery extends MetricsFilterQuery {
  by: MetricsBreakdownBy;
}

export interface MetricsSeriesQuery extends MetricsFilterQuery {
  bucket: MetricsSeriesBucket;
  groupBy: MetricsSeriesGroupBy;
}

export interface MetricsOutliersQuery extends MetricsFilterQuery {
  limit: number;
}

export interface MetricsTokens {
  input: number;
  output: number;
  cacheRead: number;
  cacheWrite: number;
  cacheWrite1h: number;
  reasoning: number;
  total: number;
}

export interface MetricsSummaryResult {
  runs: number;
  calls: number;
  settledRuns: number;
  doneRuns: number;
  executionSuccessRate: number | null;
  tokens: MetricsTokens;
  costInputUsd: number;
  costOutputUsd: number;
  costCacheReadUsd: number;
  costCacheWriteUsd: number;
  costUsd: number;
  billedCostUsd: number;
  estimatedCostUsd: number;
  cacheHitRate: number | null;
  firstTurnCacheHitRate: number | null;
  followupCacheHitRate: number | null;
  outputTokPerSecP50: number | null;
  outputTokPerSecP95: number | null;
  rateLimitRetries: number;
  switchedRuns: number;
  escalatedRuns: number;
  abortedRuns: number;
  rewoundRuns: number;
  switchedRate: number | null;
  escalatedRate: number | null;
  abortedRate: number | null;
  rewoundRate: number | null;
}

export interface MetricsBreakdownRow {
  key: string;
  label: string;
  workspaceId?: string;
  provider?: string;
  modelId?: string;
  runs: number;
  calls: number;
  share: number;
  tokens: MetricsTokens;
  cacheHitRate: number | null;
  costInputUsd: number;
  costOutputUsd: number;
  costCacheReadUsd: number;
  costCacheWriteUsd: number;
  costUsd: number;
  billedCostUsd: number;
  estimatedCostUsd: number;
  costIsBilledRatio: number | null;
  avgTokens: number | null;
  p95Tokens: number | null;
  avgCostUsd: number | null;
  p95CostUsd: number | null;
  ttftMsP50: number | null;
  ttftMsP95: number | null;
  durationMsP50: number | null;
  durationMsP95: number | null;
  outputTokPerSecP50: number | null;
  outputTokPerSecP95: number | null;
  rateLimitRetries: number;
  toolCalls: number;
  toolErrors: number;
  toolErrorRate: number | null;
  switchedRuns: number;
  escalatedRuns: number;
  abortedRuns: number;
  rewoundRuns: number;
  switchedRate: number | null;
  escalatedRate: number | null;
  abortedRate: number | null;
  rewoundRate: number | null;
}

export interface MetricsBreakdownResult {
  by: MetricsBreakdownBy;
  rows: MetricsBreakdownRow[];
}

export interface MetricsSeriesPoint {
  bucketStartMs: number;
  groupKey?: string;
  groupLabel?: string;
  runs: number;
  calls: number;
  tokens: MetricsTokens;
  cacheHitRate: number | null;
  costInputUsd: number;
  costOutputUsd: number;
  costCacheReadUsd: number;
  costCacheWriteUsd: number;
  costUsd: number;
  billedCostUsd: number;
  estimatedCostUsd: number;
  rateLimitRetries: number;
  switchedRuns: number;
  escalatedRuns: number;
  abortedRuns: number;
  rewoundRuns: number;
}

export interface MetricsSeriesResult {
  bucket: MetricsSeriesBucket;
  groupBy: MetricsSeriesGroupBy;
  points: MetricsSeriesPoint[];
}

export interface MetricsOutlierRow {
  runId: string;
  threadId: string;
  subagentThreadId?: string;
  threadTitle: string;
  workspaceId?: string;
  workspaceName: string;
  runSource: MetricsRunSource;
  turnIndex: number;
  startedAt: number;
  durationMs: number | null;
  provider: string;
  modelId: string;
  model: string;
  thinkingLevel: string;
  nextProvider?: string;
  nextModelId?: string;
  nextModel?: string;
  nextThinkingLevel?: string;
  tokens: MetricsTokens;
  cacheHitRate: number | null;
  costUsd: number;
  costIsBilled: boolean;
  rateLimitRetries: number;
  toolErrors: number;
  aborted: boolean;
  rewound: boolean;
  switchedNextTurn: boolean;
  escalated: boolean;
  reason: string;
  reasons: string[];
}

export interface MetricsOutliersResult {
  items: MetricsOutlierRow[];
}

export interface MetricsHost {
  summary(query: MetricsSummaryQuery, signal: AbortSignal): Promise<MetricsSummaryResult>;
  breakdown(query: MetricsBreakdownQuery, signal: AbortSignal): Promise<MetricsBreakdownResult>;
  series(query: MetricsSeriesQuery, signal: AbortSignal): Promise<MetricsSeriesResult>;
  outliers(query: MetricsOutliersQuery, signal: AbortSignal): Promise<MetricsOutliersResult>;
}

const CALL_KINDS = new Set<string>(["all", "generation", "subagent", "compaction", "title", "router"]);
const TURN_SCOPES = new Set<string>(["all", "first", "followup", "switched"]);
const BREAKDOWN_BY = new Set<string>(["model", "workspace", "tier", "callKind", "runSource"]);
const SERIES_BUCKETS = new Set<string>(["hour", "day"]);
const SERIES_GROUPS = new Set<string>(["none", "model", "workspace"]);
const FILTER_KEYS = new Set<string>(["sinceMs", "untilMs", "workspace", "callKind", "turnScope"]);

function validTimeMs(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0 && value <= MAX_TIME_MS;
}

function validWorkspace(value: unknown): value is string {
  return typeof value === "string" && value.length > 0 && value.isWellFormed() && !value.includes("\0") &&
    Array.from(value).length <= MAX_WORKSPACE_CHARS;
}

function parseFilter(params: Record<string, unknown>, extraAllowed: readonly string[] = []): MetricsFilterQuery {
  if (!object(params)) throw new WireError("invalid_request");
  const allowed = extraAllowed.length ? new Set([...FILTER_KEYS, ...extraAllowed]) : FILTER_KEYS;
  for (const key of Object.keys(params)) {
    if (!allowed.has(key)) throw new WireError("invalid_request");
  }
  const out: MetricsFilterQuery = {};
  if (params.sinceMs !== undefined) {
    if (!validTimeMs(params.sinceMs)) throw new WireError("invalid_request");
    out.sinceMs = params.sinceMs;
  }
  if (params.untilMs !== undefined) {
    if (!validTimeMs(params.untilMs)) throw new WireError("invalid_request");
    out.untilMs = params.untilMs;
  }
  if (out.sinceMs !== undefined && out.untilMs !== undefined && out.sinceMs > out.untilMs) {
    throw new WireError("invalid_request");
  }
  if (params.workspace !== undefined) {
    if (!validWorkspace(params.workspace)) throw new WireError("invalid_request");
    out.workspace = params.workspace;
  }
  if (params.callKind !== undefined) {
    if (typeof params.callKind !== "string" || !CALL_KINDS.has(params.callKind)) throw new WireError("invalid_request");
    out.callKind = params.callKind as MetricsCallKindFilter;
  }
  if (params.turnScope !== undefined) {
    if (typeof params.turnScope !== "string" || !TURN_SCOPES.has(params.turnScope)) throw new WireError("invalid_request");
    out.turnScope = params.turnScope as MetricsTurnScope;
  }
  return out;
}

export function parseMetricsSummary(params: Record<string, unknown>): MetricsSummaryQuery {
  return parseFilter(params);
}

export function parseMetricsBreakdown(params: Record<string, unknown>): MetricsBreakdownQuery {
  const filter = parseFilter(params, ["by"]);
  if (typeof params.by !== "string" || !BREAKDOWN_BY.has(params.by)) throw new WireError("invalid_request");
  return { ...filter, by: params.by as MetricsBreakdownBy };
}

export function parseMetricsSeries(params: Record<string, unknown>): MetricsSeriesQuery {
  const filter = parseFilter(params, ["bucket", "groupBy"]);
  const bucket = params.bucket === undefined ? "day" : params.bucket;
  if (typeof bucket !== "string" || !SERIES_BUCKETS.has(bucket)) throw new WireError("invalid_request");
  const groupBy = params.groupBy === undefined ? "none" : params.groupBy;
  if (typeof groupBy !== "string" || !SERIES_GROUPS.has(groupBy)) throw new WireError("invalid_request");
  return { ...filter, bucket: bucket as MetricsSeriesBucket, groupBy: groupBy as MetricsSeriesGroupBy };
}

export function parseMetricsOutliers(params: Record<string, unknown>): MetricsOutliersQuery {
  const filter = parseFilter(params, ["limit"]);
  let limit = DEFAULT_OUTLIERS_LIMIT;
  if (params.limit !== undefined) {
    if (typeof params.limit !== "number" || !Number.isSafeInteger(params.limit) || params.limit < 1 || params.limit > MAX_OUTLIERS_LIMIT) {
      throw new WireError("invalid_request");
    }
    limit = params.limit;
  }
  return { ...filter, limit };
}
