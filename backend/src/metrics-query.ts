import { resolve } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { BACKGROUND_CONTEXT, withAbortSignal } from "@earendil-works/chord/context";
import type { ConversationId, Harness } from "@earendil-works/pi-durable";
import type {
  MetricsBreakdownBy,
  MetricsBreakdownQuery,
  MetricsBreakdownResult,
  MetricsBreakdownRow,
  MetricsCallKindFilter,
  MetricsFilterQuery,
  MetricsHost,
  MetricsOutlierRow,
  MetricsOutliersQuery,
  MetricsOutliersResult,
  MetricsSeriesGroupBy,
  MetricsSeriesPoint,
  MetricsSeriesQuery,
  MetricsSeriesResult,
  MetricsSummaryQuery,
  MetricsSummaryResult,
  MetricsTokens,
} from "../../server/src/metrics.js";
import { WireError } from "../../server/src/wire.js";
import {
  computeCacheHitRate,
  computeOutputTokPerSec,
  deriveEscalation,
  modelKey,
  percentile,
  type CallKind,
  type GenerationRow,
  type MetricsStore,
  type RunRow,
} from "./metrics-store.js";
import { displayTitle, ThreadPresentationDoc } from "./thread-presentation.js";
import { workspaceId, workspaceIdentity, workspaceName } from "./workspace-identity.js";

const DEFAULT_CALL_KINDS: readonly CallKind[] = ["generation", "subagent"];
const ALL_CALL_KINDS: readonly CallKind[] = ["generation", "subagent", "compaction", "title", "router"];
const WORKSPACE_ID_PATTERN = /^[a-f0-9]{64}$/;
const HOUR_MS = 3_600_000;
const DAY_MS = 86_400_000;
const FLUSH_WAIT_MS = 2_000;

export interface MetricsQueryServiceOptions {
  store: MetricsStore;
  defaultCwd: string;
  harness?: () => Harness | undefined;
  flush?: () => Promise<void>;
  tierOrder?: ReadonlyMap<string, number>;
}

function resolveCallKinds(callKind: MetricsCallKindFilter | undefined): readonly CallKind[] {
  if (callKind === undefined) return DEFAULT_CALL_KINDS;
  if (callKind === "all") return ALL_CALL_KINDS;
  return [callKind];
}

function emptyTokens(): MetricsTokens {
  return { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, cacheWrite1h: 0, reasoning: 0, total: 0 };
}

function formatModelLabel(provider: string, modelId: string): string {
  if (provider && modelId) return modelKey(provider, modelId);
  return modelId || provider || "unknown";
}

function tokensFromRun(run: RunRow): MetricsTokens {
  return {
    input: run.inputTokens,
    output: run.outputTokens,
    cacheRead: run.cacheReadTokens,
    cacheWrite: run.cacheWriteTokens,
    cacheWrite1h: run.cacheWrite1hTokens,
    reasoning: run.reasoningTokens,
    total: run.totalTokens,
  };
}

function addTokens(target: MetricsTokens, src: {
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens: number;
  cacheWriteTokens: number;
  cacheWrite1hTokens: number;
  reasoningTokens: number;
  totalTokens: number;
}): void {
  target.input += src.inputTokens;
  target.output += src.outputTokens;
  target.cacheRead += src.cacheReadTokens;
  target.cacheWrite += src.cacheWriteTokens;
  target.cacheWrite1h += src.cacheWrite1hTokens;
  target.reasoning += src.reasoningTokens;
  target.total += src.totalTokens;
}

function isOverheadCall(callKind: CallKind): boolean {
  return callKind !== "generation" && callKind !== "subagent";
}

function outlierReasons(run: RunRow, escalated: boolean): string[] {
  const reasons: string[] = [];
  if (run.failureReason === "turn_limit") {
    reasons.push("turn_limit");
  } else if (run.settlement === "unanswered" && run.failureReason && run.failureReason !== "aborted") {
    reasons.push(run.failureReason);
  } else if (run.settlement === "unanswered" && !run.aborted) {
    reasons.push("failed");
  }
  if (run.aborted || run.failureReason === "aborted") reasons.push("aborted");
  if (run.rewound) reasons.push("rewound");
  if (run.rateLimitRetries > 0) reasons.push("rate_limited");
  if (escalated) reasons.push("escalated");
  if (run.switchedNextTurn) reasons.push("switched");
  return reasons;
}

type GroupMeta = {
  key: string;
  label: string;
  workspaceId?: string;
  provider?: string;
  modelId?: string;
};

type ScopedData = {
  runs: RunRow[];
  generations: GenerationRow[];
  overheadGens: GenerationRow[];
};

export class MetricsQueryService implements MetricsHost {
  readonly #store: MetricsStore;
  readonly #defaultCwd: string;
  readonly #harness?: () => Harness | undefined;
  readonly #flush?: () => Promise<void>;
  readonly #tierOrder?: ReadonlyMap<string, number>;

  constructor(options: MetricsQueryServiceOptions) {
    this.#store = options.store;
    this.#defaultCwd = options.defaultCwd;
    this.#harness = options.harness;
    this.#flush = options.flush;
    this.#tierOrder = options.tierOrder;
  }

  async #waitReady(signal: AbortSignal): Promise<void> {
    signal.throwIfAborted();
    if (!this.#flush) return;
    const wait = new AbortController();
    try {
      const ready = await Promise.race([
        this.#flush().then(() => true, () => false),
        delay(FLUSH_WAIT_MS, false, { signal: AbortSignal.any([signal, wait.signal]) }).catch(() => false),
      ]);
      signal.throwIfAborted();
      if (!ready) throw new WireError("internal");
    } finally {
      wait.abort();
    }
  }

  async #resolveWorkspace(workspace: string | undefined, signal: AbortSignal): Promise<{ matched: boolean; workspaceKey?: string }> {
    if (workspace === undefined) return { matched: true };
    if (WORKSPACE_ID_PATTERN.test(workspace)) {
      for (const key of this.#store.listWorkspaceKeys()) {
        if (workspaceId(key) === workspace) return { matched: true, workspaceKey: key };
      }
      return { matched: false };
    }
    if (workspace.startsWith("git:") || workspace.startsWith("dir:")) {
      return { matched: true, workspaceKey: workspace };
    }
    try {
      const key = await workspaceIdentity(resolve(this.#defaultCwd, workspace), signal);
      return { matched: true, workspaceKey: key };
    } catch (error) {
      if (error instanceof WireError && error.code === "not_found") {
        throw new WireError("invalid_request");
      }
      throw error;
    }
  }

  async #loadScoped(filter: MetricsFilterQuery, signal: AbortSignal): Promise<ScopedData> {
    await this.#waitReady(signal);
    const ws = await this.#resolveWorkspace(filter.workspace, signal);
    signal.throwIfAborted();
    if (!ws.matched) return { runs: [], generations: [], overheadGens: [] };
    const callKinds = resolveCallKinds(filter.callKind);
    const turnScope = filter.turnScope ?? "all";
    const runs = this.#store.queryRuns({
      sinceMs: filter.sinceMs,
      untilMs: filter.untilMs,
      workspaceKey: ws.workspaceKey,
      callKinds,
      turnScope,
    });
    let generations = this.#store.queryGenerations({
      sinceMs: filter.sinceMs,
      untilMs: filter.untilMs,
      workspaceKey: ws.workspaceKey,
      callKinds,
    });
    if (turnScope !== "all") {
      const runIds = new Set(runs.map(r => r.runId));
      generations = generations.filter(g => g.runId !== null && runIds.has(g.runId));
    }
    const overheadGens = generations.filter(g => isOverheadCall(g.callKind));
    return { runs, generations, overheadGens };
  }

  async summary(query: MetricsSummaryQuery, signal: AbortSignal): Promise<MetricsSummaryResult> {
    const { runs, generations, overheadGens } = await this.#loadScoped(query, signal);
    const tokens = emptyTokens();
    let settledRuns = 0, doneRuns = 0;
    let firstInput = 0, firstCacheRead = 0, firstCacheWrite = 0;
    let followInput = 0, followCacheRead = 0, followCacheWrite = 0;
    let costInputUsd = 0, costOutputUsd = 0, costCacheReadUsd = 0, costCacheWriteUsd = 0, costUsd = 0;
    let billedCostUsd = 0, estimatedCostUsd = 0;
    let rateLimitRetries = 0, switchedRuns = 0, escalatedRuns = 0, abortedRuns = 0, rewoundRuns = 0;

    for (const run of runs) {
      if (run.settlement !== null) {
        settledRuns++;
        if (run.settlement === "done") doneRuns++;
      }
      addTokens(tokens, run);
      if (run.turnIndex === 1) {
        firstInput += run.inputTokens;
        firstCacheRead += run.cacheReadTokens;
        firstCacheWrite += run.cacheWriteTokens;
      } else if (run.turnIndex > 1) {
        followInput += run.inputTokens;
        followCacheRead += run.cacheReadTokens;
        followCacheWrite += run.cacheWriteTokens;
      }
      costInputUsd += run.costInputUsd;
      costOutputUsd += run.costOutputUsd;
      costCacheReadUsd += run.costCacheReadUsd;
      costCacheWriteUsd += run.costCacheWriteUsd;
      costUsd += run.costUsd;
      if (run.costIsBilled) billedCostUsd += run.costUsd;
      else estimatedCostUsd += run.costUsd;
      rateLimitRetries += run.rateLimitRetries;
      if (run.switchedNextTurn) switchedRuns++;
      if (deriveEscalation(run, this.#tierOrder)) escalatedRuns++;
      if (run.aborted) abortedRuns++;
      if (run.rewound) rewoundRuns++;
    }

    for (const gen of overheadGens) {
      addTokens(tokens, gen);
      costInputUsd += gen.costInputUsd;
      costOutputUsd += gen.costOutputUsd;
      costCacheReadUsd += gen.costCacheReadUsd;
      costCacheWriteUsd += gen.costCacheWriteUsd;
      costUsd += gen.costUsd;
      if (gen.costIsBilled) billedCostUsd += gen.costUsd;
      else estimatedCostUsd += gen.costUsd;
      if (gen.isRateLimitRetry) rateLimitRetries++;
    }

    const tokPerSecValues: number[] = [];
    for (const gen of generations) {
      const rate = computeOutputTokPerSec(gen.outputTokens, gen.durationMs, gen.ttftMs);
      if (rate !== null) tokPerSecValues.push(rate);
    }

    const count = runs.length;
    return {
      runs: count,
      calls: generations.length,
      settledRuns,
      doneRuns,
      executionSuccessRate: settledRuns > 0 ? doneRuns / settledRuns : null,
      tokens,
      costInputUsd,
      costOutputUsd,
      costCacheReadUsd,
      costCacheWriteUsd,
      costUsd,
      billedCostUsd,
      estimatedCostUsd,
      cacheHitRate: computeCacheHitRate(tokens.input, tokens.cacheRead, tokens.cacheWrite),
      firstTurnCacheHitRate: computeCacheHitRate(firstInput, firstCacheRead, firstCacheWrite),
      followupCacheHitRate: computeCacheHitRate(followInput, followCacheRead, followCacheWrite),
      outputTokPerSecP50: percentile(tokPerSecValues, 0.5),
      outputTokPerSecP95: percentile(tokPerSecValues, 0.95),
      rateLimitRetries,
      switchedRuns,
      escalatedRuns,
      abortedRuns,
      rewoundRuns,
      switchedRate: count > 0 ? switchedRuns / count : null,
      escalatedRate: count > 0 ? escalatedRuns / count : null,
      abortedRate: count > 0 ? abortedRuns / count : null,
      rewoundRate: count > 0 ? rewoundRuns / count : null,
    };
  }

  async breakdown(query: MetricsBreakdownQuery, signal: AbortSignal): Promise<MetricsBreakdownResult> {
    const { runs, generations, overheadGens } = await this.#loadScoped(query, signal);
    const wsNames = new Map<string, string>();
    const runById = new Map<string, RunRow>();
    for (const run of runs) {
      runById.set(run.runId, run);
      if (run.workspaceKey && run.workspaceName) wsNames.set(run.workspaceKey, run.workspaceName);
    }

    const groupForRun = (run: RunRow, by: MetricsBreakdownBy): GroupMeta => {
      switch (by) {
        case "model": {
          const label = formatModelLabel(run.provider, run.modelId);
          return { key: label, label, provider: run.provider, modelId: run.modelId };
        }
        case "workspace": {
          if (!run.workspaceKey) return { key: "unknown", label: "Unknown" };
          const id = workspaceId(run.workspaceKey);
          const label = run.workspaceName || workspaceName(run.workspaceKey);
          return { key: id, label, workspaceId: id };
        }
        case "tier": {
          const tier = run.tier || "unassigned";
          return { key: tier, label: tier };
        }
        case "callKind": {
          const kind = run.isSubagent ? "subagent" : "generation";
          return { key: kind, label: kind };
        }
        case "runSource":
          return { key: run.runSource, label: run.runSource };
      }
    };

    const groupForGen = (gen: GenerationRow, by: MetricsBreakdownBy): GroupMeta => {
      const parentRun = gen.runId ? runById.get(gen.runId) : undefined;
      switch (by) {
        case "model": {
          const label = formatModelLabel(gen.provider, gen.modelId);
          return { key: label, label, provider: gen.provider, modelId: gen.modelId };
        }
        case "workspace": {
          const key = gen.workspaceKey || parentRun?.workspaceKey || "";
          if (!key) return { key: "unknown", label: "Unknown" };
          const id = workspaceId(key);
          const label = wsNames.get(key) || workspaceName(key);
          return { key: id, label, workspaceId: id };
        }
        case "tier": {
          const tier = parentRun?.tier || "unassigned";
          return { key: tier, label: tier };
        }
        case "callKind":
          return { key: gen.callKind, label: gen.callKind };
        case "runSource": {
          const source = parentRun?.runSource ?? (gen.callKind === "subagent" ? "subagent" : "background");
          return { key: source, label: source };
        }
      }
    };

    type Bucket = {
      meta: GroupMeta;
      runs: number;
      calls: number;
      overheadCalls: number;
      tokens: MetricsTokens;
      costInputUsd: number;
      costOutputUsd: number;
      costCacheReadUsd: number;
      costCacheWriteUsd: number;
      costUsd: number;
      billedCostUsd: number;
      estimatedCostUsd: number;
      billedItems: number;
      totalItems: number;
      itemTokens: number[];
      itemCosts: number[];
      ttftValues: number[];
      durationValues: number[];
      tokPerSecValues: number[];
      rateLimitRetries: number;
      toolCalls: number;
      toolErrors: number;
      switchedRuns: number;
      escalatedRuns: number;
      abortedRuns: number;
      rewoundRuns: number;
    };

    const buckets = new Map<string, Bucket>();
    const getBucket = (meta: GroupMeta): Bucket => {
      let b = buckets.get(meta.key);
      if (!b) {
        b = {
          meta,
          runs: 0,
          calls: 0,
          overheadCalls: 0,
          tokens: emptyTokens(),
          costInputUsd: 0,
          costOutputUsd: 0,
          costCacheReadUsd: 0,
          costCacheWriteUsd: 0,
          costUsd: 0,
          billedCostUsd: 0,
          estimatedCostUsd: 0,
          billedItems: 0,
          totalItems: 0,
          itemTokens: [],
          itemCosts: [],
          ttftValues: [],
          durationValues: [],
          tokPerSecValues: [],
          rateLimitRetries: 0,
          toolCalls: 0,
          toolErrors: 0,
          switchedRuns: 0,
          escalatedRuns: 0,
          abortedRuns: 0,
          rewoundRuns: 0,
        };
        buckets.set(meta.key, b);
      }
      return b;
    };

    for (const run of runs) {
      const b = getBucket(groupForRun(run, query.by));
      b.runs++;
      b.totalItems++;
      if (run.costIsBilled) b.billedItems++;
      addTokens(b.tokens, run);
      b.costInputUsd += run.costInputUsd;
      b.costOutputUsd += run.costOutputUsd;
      b.costCacheReadUsd += run.costCacheReadUsd;
      b.costCacheWriteUsd += run.costCacheWriteUsd;
      b.costUsd += run.costUsd;
      if (run.costIsBilled) b.billedCostUsd += run.costUsd;
      else b.estimatedCostUsd += run.costUsd;
      b.itemTokens.push(run.totalTokens);
      b.itemCosts.push(run.costUsd);
      if (run.durationMs !== null && Number.isFinite(run.durationMs) && run.durationMs >= 0) {
        b.durationValues.push(run.durationMs);
      }
      b.rateLimitRetries += run.rateLimitRetries;
      b.toolCalls += run.toolCalls;
      b.toolErrors += run.toolErrors;
      if (run.switchedNextTurn) b.switchedRuns++;
      if (deriveEscalation(run, this.#tierOrder)) b.escalatedRuns++;
      if (run.aborted) b.abortedRuns++;
      if (run.rewound) b.rewoundRuns++;
    }

    for (const gen of overheadGens) {
      const b = getBucket(groupForGen(gen, query.by));
      b.overheadCalls++;
      b.totalItems++;
      if (gen.costIsBilled) b.billedItems++;
      addTokens(b.tokens, gen);
      b.costInputUsd += gen.costInputUsd;
      b.costOutputUsd += gen.costOutputUsd;
      b.costCacheReadUsd += gen.costCacheReadUsd;
      b.costCacheWriteUsd += gen.costCacheWriteUsd;
      b.costUsd += gen.costUsd;
      if (gen.costIsBilled) b.billedCostUsd += gen.costUsd;
      else b.estimatedCostUsd += gen.costUsd;
      b.itemTokens.push(gen.totalTokens);
      b.itemCosts.push(gen.costUsd);
      if (gen.durationMs !== null && Number.isFinite(gen.durationMs) && gen.durationMs >= 0) {
        b.durationValues.push(gen.durationMs);
      }
      if (gen.isRateLimitRetry) b.rateLimitRetries++;
    }

    for (const gen of generations) {
      const b = getBucket(groupForGen(gen, query.by));
      b.calls++;
      if (gen.ttftMs !== null && Number.isFinite(gen.ttftMs) && gen.ttftMs >= 0) {
        b.ttftValues.push(gen.ttftMs);
      }
      const rate = computeOutputTokPerSec(gen.outputTokens, gen.durationMs, gen.ttftMs);
      if (rate !== null) b.tokPerSecValues.push(rate);
    }

    let grandCost = 0, grandTokens = 0, grandItems = 0;
    for (const b of buckets.values()) {
      grandCost += b.costUsd;
      grandTokens += b.tokens.total;
      grandItems += b.totalItems > 0 ? b.totalItems : b.calls;
    }

    const rows: MetricsBreakdownRow[] = [...buckets.values()].map(b => {
      const share = grandCost > 0 ? b.costUsd / grandCost
        : grandTokens > 0 ? b.tokens.total / grandTokens
        : grandItems > 0 ? (b.totalItems > 0 ? b.totalItems : b.calls) / grandItems
        : 0;
      const costIsBilledRatio = b.costUsd > 0 ? b.billedCostUsd / b.costUsd
        : b.totalItems > 0 ? b.billedItems / b.totalItems
        : null;
      const avgTokens = b.itemTokens.length > 0 ? b.itemTokens.reduce((a, v) => a + v, 0) / b.itemTokens.length : null;
      const avgCostUsd = b.itemCosts.length > 0 ? b.itemCosts.reduce((a, v) => a + v, 0) / b.itemCosts.length : null;
      return {
        key: b.meta.key,
        label: b.meta.label,
        ...(b.meta.workspaceId !== undefined && { workspaceId: b.meta.workspaceId }),
        ...(b.meta.provider !== undefined && { provider: b.meta.provider }),
        ...(b.meta.modelId !== undefined && { modelId: b.meta.modelId }),
        runs: b.runs,
        calls: b.calls,
        share,
        tokens: b.tokens,
        cacheHitRate: computeCacheHitRate(b.tokens.input, b.tokens.cacheRead, b.tokens.cacheWrite),
        costInputUsd: b.costInputUsd,
        costOutputUsd: b.costOutputUsd,
        costCacheReadUsd: b.costCacheReadUsd,
        costCacheWriteUsd: b.costCacheWriteUsd,
        costUsd: b.costUsd,
        billedCostUsd: b.billedCostUsd,
        estimatedCostUsd: b.estimatedCostUsd,
        costIsBilledRatio,
        avgTokens,
        p95Tokens: percentile(b.itemTokens, 0.95),
        avgCostUsd,
        p95CostUsd: percentile(b.itemCosts, 0.95),
        ttftMsP50: percentile(b.ttftValues, 0.5),
        ttftMsP95: percentile(b.ttftValues, 0.95),
        durationMsP50: percentile(b.durationValues, 0.5),
        durationMsP95: percentile(b.durationValues, 0.95),
        outputTokPerSecP50: percentile(b.tokPerSecValues, 0.5),
        outputTokPerSecP95: percentile(b.tokPerSecValues, 0.95),
        rateLimitRetries: b.rateLimitRetries,
        toolCalls: b.toolCalls,
        toolErrors: b.toolErrors,
        toolErrorRate: b.toolCalls > 0 ? b.toolErrors / b.toolCalls : null,
        switchedRuns: b.switchedRuns,
        escalatedRuns: b.escalatedRuns,
        abortedRuns: b.abortedRuns,
        rewoundRuns: b.rewoundRuns,
        switchedRate: b.runs > 0 ? b.switchedRuns / b.runs : null,
        escalatedRate: b.runs > 0 ? b.escalatedRuns / b.runs : null,
        abortedRate: b.runs > 0 ? b.abortedRuns / b.runs : null,
        rewoundRate: b.runs > 0 ? b.rewoundRuns / b.runs : null,
      };
    });

    rows.sort((a, b) =>
      b.costUsd - a.costUsd ||
      b.tokens.total - a.tokens.total ||
      b.runs - a.runs ||
      b.calls - a.calls ||
      a.key.localeCompare(b.key));

    return { by: query.by, rows };
  }

  async series(query: MetricsSeriesQuery, signal: AbortSignal): Promise<MetricsSeriesResult> {
    const { runs, generations, overheadGens } = await this.#loadScoped(query, signal);
    const bucketMs = query.bucket === "hour" ? HOUR_MS : DAY_MS;
    const wsNames = new Map<string, string>();
    const runById = new Map<string, RunRow>();
    for (const run of runs) {
      runById.set(run.runId, run);
      if (run.workspaceKey && run.workspaceName) wsNames.set(run.workspaceKey, run.workspaceName);
    }

    const groupFor = (
      groupBy: MetricsSeriesGroupBy,
      provider: string,
      modelId: string,
      wsKey: string,
      wsName?: string,
    ): { key: string; label?: string } => {
      if (groupBy === "none") return { key: "" };
      if (groupBy === "model") {
        const label = formatModelLabel(provider, modelId);
        return { key: label, label };
      }
      if (!wsKey) return { key: "unknown", label: "Unknown" };
      return { key: workspaceId(wsKey), label: wsName || wsNames.get(wsKey) || workspaceName(wsKey) };
    };

    type SeriesBucket = {
      bucketStartMs: number;
      groupKey?: string;
      groupLabel?: string;
      runs: number;
      calls: number;
      tokens: MetricsTokens;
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
    };

    const map = new Map<string, SeriesBucket>();
    const getPoint = (startedAt: number, group: { key: string; label?: string }): SeriesBucket => {
      const bucketStartMs = Math.floor(startedAt / bucketMs) * bucketMs;
      const composite = `${bucketStartMs}:${group.key}`;
      let p = map.get(composite);
      if (!p) {
        p = {
          bucketStartMs,
          ...(query.groupBy !== "none" && { groupKey: group.key, groupLabel: group.label }),
          runs: 0,
          calls: 0,
          tokens: emptyTokens(),
          costInputUsd: 0,
          costOutputUsd: 0,
          costCacheReadUsd: 0,
          costCacheWriteUsd: 0,
          costUsd: 0,
          billedCostUsd: 0,
          estimatedCostUsd: 0,
          rateLimitRetries: 0,
          switchedRuns: 0,
          escalatedRuns: 0,
          abortedRuns: 0,
          rewoundRuns: 0,
        };
        map.set(composite, p);
      }
      return p;
    };

    for (const run of runs) {
      const p = getPoint(run.startedAt, groupFor(query.groupBy, run.provider, run.modelId, run.workspaceKey, run.workspaceName));
      p.runs++;
      addTokens(p.tokens, run);
      p.costInputUsd += run.costInputUsd;
      p.costOutputUsd += run.costOutputUsd;
      p.costCacheReadUsd += run.costCacheReadUsd;
      p.costCacheWriteUsd += run.costCacheWriteUsd;
      p.costUsd += run.costUsd;
      if (run.costIsBilled) p.billedCostUsd += run.costUsd;
      else p.estimatedCostUsd += run.costUsd;
      p.rateLimitRetries += run.rateLimitRetries;
      if (run.switchedNextTurn) p.switchedRuns++;
      if (deriveEscalation(run, this.#tierOrder)) p.escalatedRuns++;
      if (run.aborted) p.abortedRuns++;
      if (run.rewound) p.rewoundRuns++;
    }

    for (const gen of overheadGens) {
      const parentRun = gen.runId ? runById.get(gen.runId) : undefined;
      const wsKey = gen.workspaceKey || parentRun?.workspaceKey || "";
      const p = getPoint(gen.startedAt, groupFor(query.groupBy, gen.provider, gen.modelId, wsKey, parentRun?.workspaceName));
      addTokens(p.tokens, gen);
      p.costInputUsd += gen.costInputUsd;
      p.costOutputUsd += gen.costOutputUsd;
      p.costCacheReadUsd += gen.costCacheReadUsd;
      p.costCacheWriteUsd += gen.costCacheWriteUsd;
      p.costUsd += gen.costUsd;
      if (gen.costIsBilled) p.billedCostUsd += gen.costUsd;
      else p.estimatedCostUsd += gen.costUsd;
      if (gen.isRateLimitRetry) p.rateLimitRetries++;
    }

    for (const gen of generations) {
      const parentRun = gen.runId ? runById.get(gen.runId) : undefined;
      const wsKey = gen.workspaceKey || parentRun?.workspaceKey || "";
      const p = getPoint(gen.startedAt, groupFor(query.groupBy, gen.provider, gen.modelId, wsKey, parentRun?.workspaceName));
      p.calls++;
    }

    const points: MetricsSeriesPoint[] = [...map.values()].map(p => ({
      bucketStartMs: p.bucketStartMs,
      ...(p.groupKey !== undefined && { groupKey: p.groupKey }),
      ...(p.groupLabel !== undefined && { groupLabel: p.groupLabel }),
      runs: p.runs,
      calls: p.calls,
      tokens: p.tokens,
      cacheHitRate: computeCacheHitRate(p.tokens.input, p.tokens.cacheRead, p.tokens.cacheWrite),
      costInputUsd: p.costInputUsd,
      costOutputUsd: p.costOutputUsd,
      costCacheReadUsd: p.costCacheReadUsd,
      costCacheWriteUsd: p.costCacheWriteUsd,
      costUsd: p.costUsd,
      billedCostUsd: p.billedCostUsd,
      estimatedCostUsd: p.estimatedCostUsd,
      rateLimitRetries: p.rateLimitRetries,
      switchedRuns: p.switchedRuns,
      escalatedRuns: p.escalatedRuns,
      abortedRuns: p.abortedRuns,
      rewoundRuns: p.rewoundRuns,
    }));

    points.sort((a, b) => a.bucketStartMs - b.bucketStartMs || (a.groupKey ?? "").localeCompare(b.groupKey ?? ""));
    return { bucket: query.bucket, groupBy: query.groupBy, points };
  }

  async outliers(query: MetricsOutliersQuery, signal: AbortSignal): Promise<MetricsOutliersResult> {
    const { runs } = await this.#loadScoped(query, signal);
    const matched: Array<{ run: RunRow; escalated: boolean; reasons: string[] }> = [];
    for (const run of runs) {
      const escalated = deriveEscalation(run, this.#tierOrder);
      const reasons = outlierReasons(run, escalated);
      if (reasons.length === 0) continue;
      matched.push({ run, escalated, reasons });
      if (matched.length >= query.limit) break;
    }

    const titles = new Map<number, string>();
    const harness = this.#harness?.();
    if (harness && matched.length > 0) {
      const ids = new Set<number>();
      for (const { run } of matched) {
        const visibleId = run.isSubagent && run.parentConversationId !== null ? run.parentConversationId : run.conversationId;
        if (visibleId > 0) ids.add(visibleId);
      }
      if (ids.size > 0) {
        const ctx = withAbortSignal(signal, BACKGROUND_CONTEXT);
        await Promise.all([...ids].map(async id => {
          try {
            const doc = await harness.snapshot(ThreadPresentationDoc, id as ConversationId, ctx);
            const title = displayTitle(doc);
            if (title) titles.set(id, title);
          } catch {
            // Presentation title lookup is best-effort and read-only; skip missing threads.
          }
        }));
      }
    }

    const items: MetricsOutlierRow[] = matched.map(({ run, escalated, reasons }) => {
      const visibleId = run.isSubagent && run.parentConversationId !== null ? run.parentConversationId : run.conversationId;
      const model = formatModelLabel(run.provider, run.modelId);
      const nextModel = run.switchedNextTurn && (run.nextProvider || run.nextModelId)
        ? formatModelLabel(run.nextProvider ?? "", run.nextModelId ?? "")
        : undefined;
      return {
        runId: run.runId,
        threadId: String(visibleId),
        ...(run.isSubagent && run.parentConversationId !== null && { subagentThreadId: String(run.conversationId) }),
        threadTitle: titles.get(visibleId) ?? "",
        ...(run.workspaceKey && { workspaceId: workspaceId(run.workspaceKey) }),
        workspaceName: run.workspaceName || (run.workspaceKey ? workspaceName(run.workspaceKey) : "Unknown"),
        runSource: run.runSource,
        turnIndex: run.turnIndex,
        startedAt: run.startedAt,
        durationMs: run.durationMs,
        provider: run.provider,
        modelId: run.modelId,
        model,
        thinkingLevel: run.thinkingLevel,
        ...(run.nextProvider && { nextProvider: run.nextProvider }),
        ...(run.nextModelId && { nextModelId: run.nextModelId }),
        ...(nextModel && { nextModel }),
        ...(run.nextThinkingLevel && { nextThinkingLevel: run.nextThinkingLevel }),
        tokens: tokensFromRun(run),
        cacheHitRate: computeCacheHitRate(run.inputTokens, run.cacheReadTokens, run.cacheWriteTokens),
        costUsd: run.costUsd,
        costIsBilled: run.costIsBilled,
        rateLimitRetries: run.rateLimitRetries,
        toolErrors: run.toolErrors,
        aborted: run.aborted,
        rewound: run.rewound,
        switchedNextTurn: run.switchedNextTurn,
        escalated,
        reason: reasons[0]!,
        reasons,
      };
    });

    return { items };
  }
}
