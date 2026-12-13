import { chmod, lstat, open } from "node:fs/promises";
import { join } from "node:path";
import { DatabaseSync, type SQLInputValue, type StatementSync } from "node:sqlite";
import { metricsName, sidecars } from "./profile.js";
import { workspaceId, workspaceIdentity, workspaceName } from "./workspace-identity.js";

export const METRICS_SCHEMA_VERSION = 1;

export type RunSource = "user" | "plan" | "schedule" | "subagent";
export type RunSettlement = "done" | "unanswered";
export type CallKind = "generation" | "compaction" | "subagent" | "title" | "router";
export type TurnScope = "all" | "first" | "followup" | "switched";

export const THINKING_LEVEL_RANK: Readonly<Record<string, number>> = Object.freeze({
  off: 0,
  minimal: 1,
  low: 2,
  medium: 3,
  high: 4,
  xhigh: 5,
  max: 6,
});

export function thinkingLevelRank(level: string | null | undefined): number | undefined {
  if (!level) return undefined;
  return Object.hasOwn(THINKING_LEVEL_RANK, level) ? THINKING_LEVEL_RANK[level] : undefined;
}

export function modelKey(provider: string, modelId: string): string {
  return `${provider}/${modelId}`;
}

// Pi AI reports `input` as uncached input tokens, `cacheRead` as cached prompt
// hits, and `cacheWrite` as prompt tokens written to cache.
export function computeCacheHitRate(inputTokens: number, cacheReadTokens: number, cacheWriteTokens: number): number | null {
  if (!Number.isFinite(inputTokens) || !Number.isFinite(cacheReadTokens) || !Number.isFinite(cacheWriteTokens)) return null;
  if (inputTokens < 0 || cacheReadTokens < 0 || cacheWriteTokens < 0) return null;
  const denom = inputTokens + cacheReadTokens + cacheWriteTokens;
  if (denom <= 0) return null;
  return cacheReadTokens / denom;
}

export function computeOutputTokPerSec(
  outputTokens: number,
  durationMs: number | null | undefined,
  ttftMs: number | null | undefined,
): number | null {
  if (!Number.isFinite(outputTokens) || outputTokens <= 0) return null;
  if (durationMs == null || ttftMs == null || !Number.isFinite(durationMs) || !Number.isFinite(ttftMs)) return null;
  if (ttftMs < 0 || durationMs <= ttftMs) return null;
  const decodeSeconds = (durationMs - ttftMs) / 1000;
  if (decodeSeconds <= 0) return null;
  return outputTokens / decodeSeconds;
}

export interface RunTransition {
  provider: string;
  modelId: string;
  thinkingLevel: string;
  tier?: string | null;
  switchedNextTurn: boolean;
  nextProvider?: string | null;
  nextModelId?: string | null;
  nextThinkingLevel?: string | null;
  nextTier?: string | null;
}

// Derive escalation dynamically from raw next-turn transition facts:
// - With a tier ordering map (keyed by "provider/modelId" and/or tier name),
//   a higher tier rank is an escalation and a lower tier rank is a de-escalation.
// - On the same model (or equal tier rank), a higher thinking level is an escalation.
// - Cross-model switches without tier ordering stay ambiguous (false), while
//   `switchedNextTurn` preserves the raw switch fact.
export function deriveEscalation(transition: RunTransition, tierOrder?: ReadonlyMap<string, number>): boolean {
  if (!transition.switchedNextTurn) return false;
  const nextProvider = transition.nextProvider ?? transition.provider;
  const nextModelId = transition.nextModelId ?? transition.modelId;
  const nextThinkingLevel = transition.nextThinkingLevel ?? transition.thinkingLevel;
  const sameModel = nextProvider === transition.provider && nextModelId === transition.modelId;
  const currThinking = thinkingLevelRank(transition.thinkingLevel);
  const nextThinking = thinkingLevelRank(nextThinkingLevel);
  const thinkingIncreased = currThinking !== undefined && nextThinking !== undefined && nextThinking > currThinking;

  if (sameModel) return thinkingIncreased;
  if (!tierOrder) return false;

  const currRank = tierOrder.get(modelKey(transition.provider, transition.modelId)) ??
    (transition.tier ? tierOrder.get(transition.tier) : undefined);
  const nextRank = tierOrder.get(modelKey(nextProvider, nextModelId)) ??
    (transition.nextTier ? tierOrder.get(transition.nextTier) : undefined);
  if (currRank === undefined || nextRank === undefined) return false;
  if (nextRank > currRank) return true;
  if (nextRank < currRank) return false;
  return thinkingIncreased;
}

export function percentile(values: readonly number[], p: number): number | null {
  if (values.length === 0 || !Number.isFinite(p) || p < 0 || p > 1) return null;
  const sorted = [...values].filter(Number.isFinite).sort((a, b) => a - b);
  if (sorted.length === 0) return null;
  if (sorted.length === 1) return sorted[0]!;
  const idx = (sorted.length - 1) * p;
  const low = Math.floor(idx), high = Math.ceil(idx);
  if (low === high) return sorted[low]!;
  return sorted[low]! + (sorted[high]! - sorted[low]!) * (idx - low);
}

export interface WorkspaceSnapshot {
  workspaceKey: string;
  workspaceName: string;
  workspaceId: string;
  cwd: string;
}

export async function resolveWorkspaceSnapshot(cwd: string, signal?: AbortSignal): Promise<WorkspaceSnapshot> {
  const key = await workspaceIdentity(cwd, signal ?? AbortSignal.timeout(5_000));
  return {
    workspaceKey: key,
    workspaceName: workspaceName(key),
    workspaceId: workspaceId(key),
    cwd,
  };
}

export type MetricsStoreErrorCode = "store_id_mismatch" | "invalid_file" | "unsupported_schema";

export class MetricsStoreError extends Error {
  constructor(public readonly code: MetricsStoreErrorCode, message: string) {
    super(message);
    this.name = "MetricsStoreError";
  }
}

export interface MetricsMeta {
  schemaVersion: number;
  storeId: string;
  backfillWatermark: number;
  updatedAt: number;
}

export interface RunRecordInput {
  runId: string;
  conversationId: number;
  parentConversationId?: number | null;
  isSubagent?: boolean;
  runSource?: RunSource;
  submissionId?: number | null;
  workspaceKey?: string;
  workspaceName?: string;
  cwd?: string;
  startedAt: number;
  endedAt?: number | null;
  durationMs?: number | null;
  provider?: string;
  modelId?: string;
  thinkingLevel?: string;
  tier?: string | null;
  settlement?: RunSettlement | null;
  failureReason?: string | null;
  turnRounds?: number;
  toolCalls?: number;
  toolErrors?: number;
  retries?: number;
  rateLimitRetries?: number;
  compactions?: number;
  turnIndex?: number;
  contextTokensStart?: number | null;
  promptChars?: number;
  hasImages?: boolean;
  prevProvider?: string | null;
  prevModelId?: string | null;
  prevThinkingLevel?: string | null;
  inputTokens?: number;
  outputTokens?: number;
  cacheReadTokens?: number;
  cacheWriteTokens?: number;
  cacheWrite1hTokens?: number;
  reasoningTokens?: number;
  totalTokens?: number;
  costInputUsd?: number;
  costOutputUsd?: number;
  costCacheReadUsd?: number;
  costCacheWriteUsd?: number;
  costUsd?: number;
  costIsBilled?: boolean;
  aborted?: boolean;
  rewound?: boolean;
  switchedNextTurn?: boolean;
  nextProvider?: string | null;
  nextModelId?: string | null;
  nextThinkingLevel?: string | null;
}

export interface RunRow {
  runId: string;
  conversationId: number;
  parentConversationId: number | null;
  isSubagent: boolean;
  runSource: RunSource;
  submissionId: number | null;
  workspaceKey: string;
  workspaceName: string;
  cwd: string;
  startedAt: number;
  endedAt: number | null;
  durationMs: number | null;
  provider: string;
  modelId: string;
  thinkingLevel: string;
  tier: string | null;
  settlement: RunSettlement | null;
  failureReason: string | null;
  turnRounds: number;
  toolCalls: number;
  toolErrors: number;
  retries: number;
  rateLimitRetries: number;
  compactions: number;
  turnIndex: number;
  contextTokensStart: number | null;
  promptChars: number;
  hasImages: boolean;
  prevProvider: string | null;
  prevModelId: string | null;
  prevThinkingLevel: string | null;
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens: number;
  cacheWriteTokens: number;
  cacheWrite1hTokens: number;
  reasoningTokens: number;
  totalTokens: number;
  costInputUsd: number;
  costOutputUsd: number;
  costCacheReadUsd: number;
  costCacheWriteUsd: number;
  costUsd: number;
  costIsBilled: boolean;
  aborted: boolean;
  rewound: boolean;
  switchedNextTurn: boolean;
  nextProvider: string | null;
  nextModelId: string | null;
  nextThinkingLevel: string | null;
}

export interface GenerationRecordInput {
  generationId: string;
  runId?: string | null;
  conversationId: number;
  entryId?: number | null;
  workspaceKey?: string;
  callKind?: CallKind;
  provider?: string;
  modelId?: string;
  thinkingLevel?: string;
  stopReason?: string | null;
  attempt?: number;
  isRateLimitRetry?: boolean;
  startedAt: number;
  ttftMs?: number | null;
  durationMs?: number | null;
  contextTokens?: number | null;
  inputTokens?: number;
  outputTokens?: number;
  cacheReadTokens?: number;
  cacheWriteTokens?: number;
  cacheWrite1hTokens?: number;
  reasoningTokens?: number;
  totalTokens?: number;
  costInputUsd?: number;
  costOutputUsd?: number;
  costCacheReadUsd?: number;
  costCacheWriteUsd?: number;
  costUsd?: number;
  costIsBilled?: boolean;
}

export interface GenerationRow {
  generationId: string;
  runId: string | null;
  conversationId: number;
  entryId: number | null;
  workspaceKey: string;
  callKind: CallKind;
  provider: string;
  modelId: string;
  thinkingLevel: string;
  stopReason: string | null;
  attempt: number;
  isRateLimitRetry: boolean;
  startedAt: number;
  ttftMs: number | null;
  durationMs: number | null;
  contextTokens: number | null;
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens: number;
  cacheWriteTokens: number;
  cacheWrite1hTokens: number;
  reasoningTokens: number;
  totalTokens: number;
  costInputUsd: number;
  costOutputUsd: number;
  costCacheReadUsd: number;
  costCacheWriteUsd: number;
  costUsd: number;
  costIsBilled: boolean;
}

export interface MetricsFilter {
  sinceMs?: number;
  untilMs?: number;
  workspaceKey?: string;
  callKinds?: readonly CallKind[];
  turnScope?: TurnScope;
}

export interface WorkspaceMetricRow {
  workspaceKey: string;
  workspaceId: string;
  workspaceName: string;
  runs: number;
  totalTokens: number;
  costUsd: number;
  cacheHitRate: number | null;
  lastRunAt: number;
}

export interface MetricsSummary {
  runs: number;
  settledRuns: number;
  doneRuns: number;
  executionSuccessRate: number | null;
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens: number;
  cacheWriteTokens: number;
  cacheWrite1hTokens: number;
  reasoningTokens: number;
  totalTokens: number;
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

export interface ConversationMetricsProgress {
  conversationId: number;
  maxSubmissionId: number;
  maxTurnIndex: number;
  hasUnsettledRun: boolean;
  maxEntryId: number;
}

export interface OpenMetricsStoreOptions {
  dataDir?: string;
  ephemeral?: boolean;
  storeId: string;
  path?: string;
}

const SCHEMA_SQL = `
CREATE TABLE IF NOT EXISTS meta (
  singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
  schema_version INTEGER NOT NULL,
  store_id TEXT NOT NULL,
  backfill_watermark INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL
) STRICT;

CREATE TABLE IF NOT EXISTS runs (
  run_id TEXT PRIMARY KEY,
  conversation_id INTEGER NOT NULL,
  parent_conversation_id INTEGER,
  is_subagent INTEGER NOT NULL DEFAULT 0 CHECK (is_subagent IN (0, 1)),
  run_source TEXT NOT NULL DEFAULT 'user' CHECK (run_source IN ('user', 'plan', 'schedule', 'subagent')),
  submission_id INTEGER,
  workspace_key TEXT NOT NULL DEFAULT '',
  workspace_name TEXT NOT NULL DEFAULT '',
  cwd TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL,
  ended_at INTEGER,
  duration_ms REAL,
  provider TEXT NOT NULL DEFAULT '',
  model_id TEXT NOT NULL DEFAULT '',
  thinking_level TEXT NOT NULL DEFAULT 'off',
  tier TEXT,
  settlement TEXT CHECK (settlement IS NULL OR settlement IN ('done', 'unanswered')),
  failure_reason TEXT,
  turn_rounds INTEGER NOT NULL DEFAULT 0,
  tool_calls INTEGER NOT NULL DEFAULT 0,
  tool_errors INTEGER NOT NULL DEFAULT 0,
  retries INTEGER NOT NULL DEFAULT 0,
  rate_limit_retries INTEGER NOT NULL DEFAULT 0,
  compactions INTEGER NOT NULL DEFAULT 0,
  turn_index INTEGER NOT NULL DEFAULT 1,
  context_tokens_start INTEGER,
  prompt_chars INTEGER NOT NULL DEFAULT 0,
  has_images INTEGER NOT NULL DEFAULT 0 CHECK (has_images IN (0, 1)),
  prev_provider TEXT,
  prev_model_id TEXT,
  prev_thinking_level TEXT,
  input_tokens INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens INTEGER NOT NULL DEFAULT 0,
  cache_write_tokens INTEGER NOT NULL DEFAULT 0,
  cache_write_1h_tokens INTEGER NOT NULL DEFAULT 0,
  reasoning_tokens INTEGER NOT NULL DEFAULT 0,
  total_tokens INTEGER NOT NULL DEFAULT 0,
  cost_input_usd REAL NOT NULL DEFAULT 0,
  cost_output_usd REAL NOT NULL DEFAULT 0,
  cost_cache_read_usd REAL NOT NULL DEFAULT 0,
  cost_cache_write_usd REAL NOT NULL DEFAULT 0,
  cost_usd REAL NOT NULL DEFAULT 0,
  cost_is_billed INTEGER NOT NULL DEFAULT 0 CHECK (cost_is_billed IN (0, 1)),
  aborted INTEGER NOT NULL DEFAULT 0 CHECK (aborted IN (0, 1)),
  rewound INTEGER NOT NULL DEFAULT 0 CHECK (rewound IN (0, 1)),
  switched_next_turn INTEGER NOT NULL DEFAULT 0 CHECK (switched_next_turn IN (0, 1)),
  next_provider TEXT,
  next_model_id TEXT,
  next_thinking_level TEXT
) STRICT;

CREATE INDEX IF NOT EXISTS runs_workspace_started ON runs (workspace_key, started_at);
CREATE INDEX IF NOT EXISTS runs_model_started ON runs (provider, model_id, started_at);
CREATE INDEX IF NOT EXISTS runs_conversation_started ON runs (conversation_id, started_at);
CREATE INDEX IF NOT EXISTS runs_submission ON runs (submission_id) WHERE submission_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS generations (
  generation_id TEXT PRIMARY KEY,
  run_id TEXT,
  conversation_id INTEGER NOT NULL,
  entry_id INTEGER,
  workspace_key TEXT NOT NULL DEFAULT '',
  call_kind TEXT NOT NULL DEFAULT 'generation' CHECK (call_kind IN ('generation', 'compaction', 'subagent', 'title', 'router')),
  provider TEXT NOT NULL DEFAULT '',
  model_id TEXT NOT NULL DEFAULT '',
  thinking_level TEXT NOT NULL DEFAULT 'off',
  stop_reason TEXT,
  attempt INTEGER NOT NULL DEFAULT 1,
  is_rate_limit_retry INTEGER NOT NULL DEFAULT 0 CHECK (is_rate_limit_retry IN (0, 1)),
  started_at INTEGER NOT NULL,
  ttft_ms REAL,
  duration_ms REAL,
  context_tokens INTEGER,
  input_tokens INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens INTEGER NOT NULL DEFAULT 0,
  cache_write_tokens INTEGER NOT NULL DEFAULT 0,
  cache_write_1h_tokens INTEGER NOT NULL DEFAULT 0,
  reasoning_tokens INTEGER NOT NULL DEFAULT 0,
  total_tokens INTEGER NOT NULL DEFAULT 0,
  cost_input_usd REAL NOT NULL DEFAULT 0,
  cost_output_usd REAL NOT NULL DEFAULT 0,
  cost_cache_read_usd REAL NOT NULL DEFAULT 0,
  cost_cache_write_usd REAL NOT NULL DEFAULT 0,
  cost_usd REAL NOT NULL DEFAULT 0,
  cost_is_billed INTEGER NOT NULL DEFAULT 0 CHECK (cost_is_billed IN (0, 1))
) STRICT;

CREATE INDEX IF NOT EXISTS generations_workspace_started ON generations (workspace_key, started_at);
CREATE INDEX IF NOT EXISTS generations_model_started ON generations (provider, model_id, started_at);
CREATE INDEX IF NOT EXISTS generations_call_kind_started ON generations (call_kind, started_at);
CREATE INDEX IF NOT EXISTS generations_conversation_started ON generations (conversation_id, started_at);
CREATE INDEX IF NOT EXISTS generations_run ON generations (run_id) WHERE run_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS generations_entry ON generations (entry_id) WHERE entry_id IS NOT NULL;
`;

async function assertPrivateMetricsFile(filePath: string): Promise<boolean> {
  const info = await lstat(filePath).catch((err: NodeJS.ErrnoException) => {
    if (err.code !== "ENOENT") throw err;
  });
  if (!info) return false;
  if (!info.isFile() || info.nlink !== 1 || (process.getuid && info.uid !== process.getuid()) || (info.mode & 0o077) !== 0) {
    throw new MetricsStoreError("invalid_file", `Refusing to open non-private metrics file: ${filePath}`);
  }
  return true;
}

export async function openMetricsStore(options: OpenMetricsStoreOptions): Promise<MetricsStore | undefined> {
  if (options.ephemeral) return undefined;
  const target = options.path ?? (options.dataDir ? join(options.dataDir, metricsName) : undefined);
  if (!target) return undefined;
  if (!options.storeId) throw new MetricsStoreError("store_id_mismatch", "storeId is required to open metrics store.");

  const isMemory = target === ":memory:";
  if (!isMemory) {
    const exists = await assertPrivateMetricsFile(target);
    for (const suffix of sidecars) await assertPrivateMetricsFile(target + suffix);
    if (!exists) {
      const handle = await open(target, "wx", 0o600).catch((err: NodeJS.ErrnoException) => {
        if (err.code !== "EEXIST") throw err;
      });
      await handle?.close();
      await assertPrivateMetricsFile(target);
    }
  }

  const db = new DatabaseSync(target);
  try {
    if (!isMemory) {
      db.exec("PRAGMA journal_mode = WAL; PRAGMA synchronous = NORMAL; PRAGMA busy_timeout = 5000;");
    }
    db.exec("PRAGMA foreign_keys = OFF;");
    db.exec("BEGIN IMMEDIATE;");
    try {
      db.exec(SCHEMA_SQL);
      const existing = db.prepare("SELECT schema_version, store_id, backfill_watermark, updated_at FROM meta WHERE singleton = 1").get() as
        { schema_version: number; store_id: string; backfill_watermark: number; updated_at: number } | undefined;
      if (!existing) {
        db.prepare("INSERT INTO meta (singleton, schema_version, store_id, backfill_watermark, updated_at) VALUES (1, ?, ?, 0, ?)")
          .run(METRICS_SCHEMA_VERSION, options.storeId, Date.now());
      } else {
        if (existing.schema_version > METRICS_SCHEMA_VERSION) {
          throw new MetricsStoreError("unsupported_schema", `Unsupported metrics schema version ${existing.schema_version}.`);
        }
        if (existing.store_id !== options.storeId) {
          throw new MetricsStoreError("store_id_mismatch",
            `Metrics store belongs to store_id ${existing.store_id}, expected ${options.storeId}.`);
        }
      }
      db.exec("COMMIT;");
    } catch (error) {
      try { db.exec("ROLLBACK;"); } catch { /* ignore rollback errors */ }
      throw error;
    }
    if (!isMemory) {
      await chmod(target, 0o600).catch(() => {});
      for (const suffix of sidecars) await chmod(target + suffix, 0o600).catch(() => {});
    }
  } catch (error) {
    db.close();
    throw error;
  }

  return new MetricsStore(db, target, options.storeId);
}

type RawRunRow = {
  run_id: string;
  conversation_id: number;
  parent_conversation_id: number | null;
  is_subagent: number;
  run_source: RunSource;
  submission_id: number | null;
  workspace_key: string;
  workspace_name: string;
  cwd: string;
  started_at: number;
  ended_at: number | null;
  duration_ms: number | null;
  provider: string;
  model_id: string;
  thinking_level: string;
  tier: string | null;
  settlement: RunSettlement | null;
  failure_reason: string | null;
  turn_rounds: number;
  tool_calls: number;
  tool_errors: number;
  retries: number;
  rate_limit_retries: number;
  compactions: number;
  turn_index: number;
  context_tokens_start: number | null;
  prompt_chars: number;
  has_images: number;
  prev_provider: string | null;
  prev_model_id: string | null;
  prev_thinking_level: string | null;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  cache_write_1h_tokens: number;
  reasoning_tokens: number;
  total_tokens: number;
  cost_input_usd: number;
  cost_output_usd: number;
  cost_cache_read_usd: number;
  cost_cache_write_usd: number;
  cost_usd: number;
  cost_is_billed: number;
  aborted: number;
  rewound: number;
  switched_next_turn: number;
  next_provider: string | null;
  next_model_id: string | null;
  next_thinking_level: string | null;
};

type RawGenerationRow = {
  generation_id: string;
  run_id: string | null;
  conversation_id: number;
  entry_id: number | null;
  workspace_key: string;
  call_kind: CallKind;
  provider: string;
  model_id: string;
  thinking_level: string;
  stop_reason: string | null;
  attempt: number;
  is_rate_limit_retry: number;
  started_at: number;
  ttft_ms: number | null;
  duration_ms: number | null;
  context_tokens: number | null;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  cache_write_1h_tokens: number;
  reasoning_tokens: number;
  total_tokens: number;
  cost_input_usd: number;
  cost_output_usd: number;
  cost_cache_read_usd: number;
  cost_cache_write_usd: number;
  cost_usd: number;
  cost_is_billed: number;
};

function mapRunRow(row: RawRunRow): RunRow {
  return {
    runId: row.run_id,
    conversationId: row.conversation_id,
    parentConversationId: row.parent_conversation_id,
    isSubagent: row.is_subagent === 1,
    runSource: row.run_source,
    submissionId: row.submission_id,
    workspaceKey: row.workspace_key,
    workspaceName: row.workspace_name,
    cwd: row.cwd,
    startedAt: row.started_at,
    endedAt: row.ended_at,
    durationMs: row.duration_ms,
    provider: row.provider,
    modelId: row.model_id,
    thinkingLevel: row.thinking_level,
    tier: row.tier,
    settlement: row.settlement,
    failureReason: row.failure_reason,
    turnRounds: row.turn_rounds,
    toolCalls: row.tool_calls,
    toolErrors: row.tool_errors,
    retries: row.retries,
    rateLimitRetries: row.rate_limit_retries,
    compactions: row.compactions,
    turnIndex: row.turn_index,
    contextTokensStart: row.context_tokens_start,
    promptChars: row.prompt_chars,
    hasImages: row.has_images === 1,
    prevProvider: row.prev_provider,
    prevModelId: row.prev_model_id,
    prevThinkingLevel: row.prev_thinking_level,
    inputTokens: row.input_tokens,
    outputTokens: row.output_tokens,
    cacheReadTokens: row.cache_read_tokens,
    cacheWriteTokens: row.cache_write_tokens,
    cacheWrite1hTokens: row.cache_write_1h_tokens,
    reasoningTokens: row.reasoning_tokens,
    totalTokens: row.total_tokens,
    costInputUsd: row.cost_input_usd,
    costOutputUsd: row.cost_output_usd,
    costCacheReadUsd: row.cost_cache_read_usd,
    costCacheWriteUsd: row.cost_cache_write_usd,
    costUsd: row.cost_usd,
    costIsBilled: row.cost_is_billed === 1,
    aborted: row.aborted === 1,
    rewound: row.rewound === 1,
    switchedNextTurn: row.switched_next_turn === 1,
    nextProvider: row.next_provider,
    nextModelId: row.next_model_id,
    nextThinkingLevel: row.next_thinking_level,
  };
}

function mapGenerationRow(row: RawGenerationRow): GenerationRow {
  return {
    generationId: row.generation_id,
    runId: row.run_id,
    conversationId: row.conversation_id,
    entryId: row.entry_id,
    workspaceKey: row.workspace_key,
    callKind: row.call_kind,
    provider: row.provider,
    modelId: row.model_id,
    thinkingLevel: row.thinking_level,
    stopReason: row.stop_reason,
    attempt: row.attempt,
    isRateLimitRetry: row.is_rate_limit_retry === 1,
    startedAt: row.started_at,
    ttftMs: row.ttft_ms,
    durationMs: row.duration_ms,
    contextTokens: row.context_tokens,
    inputTokens: row.input_tokens,
    outputTokens: row.output_tokens,
    cacheReadTokens: row.cache_read_tokens,
    cacheWriteTokens: row.cache_write_tokens,
    cacheWrite1hTokens: row.cache_write_1h_tokens,
    reasoningTokens: row.reasoning_tokens,
    totalTokens: row.total_tokens,
    costInputUsd: row.cost_input_usd,
    costOutputUsd: row.cost_output_usd,
    costCacheReadUsd: row.cost_cache_read_usd,
    costCacheWriteUsd: row.cost_cache_write_usd,
    costUsd: row.cost_usd,
    costIsBilled: row.cost_is_billed === 1,
  };
}

function buildRunWhere(filter: MetricsFilter | undefined): { sql: string; params: SQLInputValue[] } {
  const clauses: string[] = [];
  const params: SQLInputValue[] = [];
  if (filter?.sinceMs !== undefined) {
    clauses.push("started_at >= ?");
    params.push(filter.sinceMs);
  }
  if (filter?.untilMs !== undefined) {
    clauses.push("started_at <= ?");
    params.push(filter.untilMs);
  }
  if (filter?.workspaceKey !== undefined) {
    clauses.push("workspace_key = ?");
    params.push(filter.workspaceKey);
  }
  if (filter?.callKinds && filter.callKinds.length > 0) {
    const hasGen = filter.callKinds.includes("generation");
    const hasSub = filter.callKinds.includes("subagent");
    if (hasGen && !hasSub) {
      clauses.push("is_subagent = 0");
    } else if (!hasGen && hasSub) {
      clauses.push("is_subagent = 1");
    } else if (!hasGen && !hasSub) {
      clauses.push("1 = 0");
    }
  }
  if (filter?.turnScope === "first") {
    clauses.push("turn_index = 1");
  } else if (filter?.turnScope === "followup") {
    clauses.push("turn_index > 1");
  } else if (filter?.turnScope === "switched") {
    clauses.push("prev_model_id IS NOT NULL AND (prev_provider IS NOT provider OR prev_model_id IS NOT model_id OR prev_thinking_level IS NOT thinking_level)");
  }
  return { sql: clauses.length ? "WHERE " + clauses.join(" AND ") : "", params };
}

function buildGenerationWhere(filter: MetricsFilter | undefined): { sql: string; params: SQLInputValue[] } {
  const clauses: string[] = [];
  const params: SQLInputValue[] = [];
  if (filter?.sinceMs !== undefined) {
    clauses.push("started_at >= ?");
    params.push(filter.sinceMs);
  }
  if (filter?.untilMs !== undefined) {
    clauses.push("started_at <= ?");
    params.push(filter.untilMs);
  }
  if (filter?.workspaceKey !== undefined) {
    clauses.push("workspace_key = ?");
    params.push(filter.workspaceKey);
  }
  if (filter?.callKinds && filter.callKinds.length > 0) {
    clauses.push(`call_kind IN (${filter.callKinds.map(() => "?").join(", ")})`);
    params.push(...filter.callKinds);
  }
  return { sql: clauses.length ? "WHERE " + clauses.join(" AND ") : "", params };
}

const MAX_DYNAMIC_STATEMENTS = 64;

export class MetricsStore {
  readonly #db: DatabaseSync;
  readonly #stmtGetMeta: StatementSync;
  readonly #stmtSetBackfillWatermark: StatementSync;
  readonly #stmtUpsertRun: StatementSync;
  readonly #stmtUpsertGeneration: StatementSync;
  readonly #stmtUpsertGenerationTiming: StatementSync;
  readonly #stmtGetRun: StatementSync;
  readonly #stmtGetGeneration: StatementSync;
  readonly #stmtGetLatestRun: StatementSync;
  readonly #stmtGetLatestRunBefore: StatementSync;
  readonly #stmtMarkRunAborted: StatementSync;
  readonly #stmtMarkRunRewound: StatementSync;
  readonly #stmtMarkConvRunsRewound: StatementSync;
  readonly #stmtGetRunModel: StatementSync;
  readonly #stmtUpdateNextTurnSwitch: StatementSync;
  readonly #stmtListWorkspaceKeys: StatementSync;
  readonly #stmtConvRunProgress: StatementSync;
  readonly #stmtConvGenProgress: StatementSync;
  readonly #stmtConvLatestModelRun: StatementSync;
  readonly #stmtUpdateRunSourceBySubmission: StatementSync;
  readonly #dynamicStmts = new Map<string, StatementSync>();
  #closed = false;

  constructor(db: DatabaseSync, public readonly path: string, public readonly storeId: string) {
    this.#db = db;
    this.#stmtGetMeta = db.prepare("SELECT schema_version, store_id, backfill_watermark, updated_at FROM meta WHERE singleton = 1");
    this.#stmtSetBackfillWatermark = db.prepare("UPDATE meta SET backfill_watermark = ?, updated_at = ? WHERE singleton = 1");
    this.#stmtUpsertRun = db.prepare(`
      INSERT INTO runs (
        run_id, conversation_id, parent_conversation_id, is_subagent, run_source, submission_id,
        workspace_key, workspace_name, cwd, started_at, ended_at, duration_ms,
        provider, model_id, thinking_level, tier, settlement, failure_reason,
        turn_rounds, tool_calls, tool_errors, retries, rate_limit_retries, compactions,
        turn_index, context_tokens_start, prompt_chars, has_images,
        prev_provider, prev_model_id, prev_thinking_level,
        input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cache_write_1h_tokens, reasoning_tokens, total_tokens,
        cost_input_usd, cost_output_usd, cost_cache_read_usd, cost_cache_write_usd, cost_usd, cost_is_billed,
        aborted, rewound, switched_next_turn, next_provider, next_model_id, next_thinking_level
      ) VALUES (
        ?, ?, ?, ?, ?, ?,
        ?, ?, ?, ?, ?, ?,
        ?, ?, ?, ?, ?, ?,
        ?, ?, ?, ?, ?, ?,
        ?, ?, ?, ?,
        ?, ?, ?,
        ?, ?, ?, ?, ?, ?, ?,
        ?, ?, ?, ?, ?, ?,
        ?, ?, ?, ?, ?, ?
      )
      ON CONFLICT(run_id) DO UPDATE SET
        parent_conversation_id = COALESCE(excluded.parent_conversation_id, runs.parent_conversation_id),
        is_subagent = MAX(runs.is_subagent, excluded.is_subagent),
        run_source = excluded.run_source,
        submission_id = COALESCE(excluded.submission_id, runs.submission_id),
        workspace_key = CASE WHEN excluded.workspace_key != '' THEN excluded.workspace_key ELSE runs.workspace_key END,
        workspace_name = CASE WHEN excluded.workspace_name != '' THEN excluded.workspace_name ELSE runs.workspace_name END,
        cwd = CASE WHEN excluded.cwd != '' THEN excluded.cwd ELSE runs.cwd END,
        started_at = MIN(runs.started_at, excluded.started_at),
        ended_at = COALESCE(excluded.ended_at, runs.ended_at),
        duration_ms = COALESCE(excluded.duration_ms, runs.duration_ms),
        provider = CASE WHEN excluded.provider != '' THEN excluded.provider ELSE runs.provider END,
        model_id = CASE WHEN excluded.model_id != '' THEN excluded.model_id ELSE runs.model_id END,
        thinking_level = excluded.thinking_level,
        tier = COALESCE(excluded.tier, runs.tier),
        settlement = COALESCE(excluded.settlement, runs.settlement),
        failure_reason = COALESCE(excluded.failure_reason, runs.failure_reason),
        turn_rounds = excluded.turn_rounds,
        tool_calls = excluded.tool_calls,
        tool_errors = excluded.tool_errors,
        retries = excluded.retries,
        rate_limit_retries = excluded.rate_limit_retries,
        compactions = excluded.compactions,
        turn_index = excluded.turn_index,
        context_tokens_start = COALESCE(excluded.context_tokens_start, runs.context_tokens_start),
        prompt_chars = excluded.prompt_chars,
        has_images = MAX(runs.has_images, excluded.has_images),
        prev_provider = COALESCE(excluded.prev_provider, runs.prev_provider),
        prev_model_id = COALESCE(excluded.prev_model_id, runs.prev_model_id),
        prev_thinking_level = COALESCE(excluded.prev_thinking_level, runs.prev_thinking_level),
        input_tokens = excluded.input_tokens,
        output_tokens = excluded.output_tokens,
        cache_read_tokens = excluded.cache_read_tokens,
        cache_write_tokens = excluded.cache_write_tokens,
        cache_write_1h_tokens = excluded.cache_write_1h_tokens,
        reasoning_tokens = excluded.reasoning_tokens,
        total_tokens = excluded.total_tokens,
        cost_input_usd = excluded.cost_input_usd,
        cost_output_usd = excluded.cost_output_usd,
        cost_cache_read_usd = excluded.cost_cache_read_usd,
        cost_cache_write_usd = excluded.cost_cache_write_usd,
        cost_usd = excluded.cost_usd,
        cost_is_billed = MAX(runs.cost_is_billed, excluded.cost_is_billed),
        aborted = MAX(runs.aborted, excluded.aborted),
        rewound = MAX(runs.rewound, excluded.rewound),
        switched_next_turn = MAX(runs.switched_next_turn, excluded.switched_next_turn),
        next_provider = COALESCE(excluded.next_provider, runs.next_provider),
        next_model_id = COALESCE(excluded.next_model_id, runs.next_model_id),
        next_thinking_level = COALESCE(excluded.next_thinking_level, runs.next_thinking_level)
    `);
    this.#stmtUpsertGeneration = db.prepare(`
      INSERT INTO generations (
        generation_id, run_id, conversation_id, entry_id, workspace_key, call_kind,
        provider, model_id, thinking_level, stop_reason, attempt, is_rate_limit_retry,
        started_at, ttft_ms, duration_ms, context_tokens,
        input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cache_write_1h_tokens, reasoning_tokens, total_tokens,
        cost_input_usd, cost_output_usd, cost_cache_read_usd, cost_cache_write_usd, cost_usd, cost_is_billed
      ) VALUES (
        ?, ?, ?, ?, ?, ?,
        ?, ?, ?, ?, ?, ?,
        ?, ?, ?, ?,
        ?, ?, ?, ?, ?, ?, ?,
        ?, ?, ?, ?, ?, ?
      )
      ON CONFLICT(generation_id) DO UPDATE SET
        run_id = COALESCE(excluded.run_id, generations.run_id),
        entry_id = COALESCE(excluded.entry_id, generations.entry_id),
        workspace_key = CASE WHEN excluded.workspace_key != '' THEN excluded.workspace_key ELSE generations.workspace_key END,
        call_kind = excluded.call_kind,
        provider = CASE WHEN excluded.provider != '' THEN excluded.provider ELSE generations.provider END,
        model_id = CASE WHEN excluded.model_id != '' THEN excluded.model_id ELSE generations.model_id END,
        thinking_level = excluded.thinking_level,
        stop_reason = COALESCE(excluded.stop_reason, generations.stop_reason),
        attempt = MAX(generations.attempt, excluded.attempt),
        is_rate_limit_retry = MAX(generations.is_rate_limit_retry, excluded.is_rate_limit_retry),
        started_at = MIN(generations.started_at, excluded.started_at),
        ttft_ms = COALESCE(excluded.ttft_ms, generations.ttft_ms),
        duration_ms = COALESCE(excluded.duration_ms, generations.duration_ms),
        context_tokens = COALESCE(excluded.context_tokens, generations.context_tokens),
        input_tokens = excluded.input_tokens,
        output_tokens = excluded.output_tokens,
        cache_read_tokens = excluded.cache_read_tokens,
        cache_write_tokens = excluded.cache_write_tokens,
        cache_write_1h_tokens = excluded.cache_write_1h_tokens,
        reasoning_tokens = excluded.reasoning_tokens,
        total_tokens = excluded.total_tokens,
        cost_input_usd = excluded.cost_input_usd,
        cost_output_usd = excluded.cost_output_usd,
        cost_cache_read_usd = excluded.cost_cache_read_usd,
        cost_cache_write_usd = excluded.cost_cache_write_usd,
        cost_usd = excluded.cost_usd,
        cost_is_billed = MAX(generations.cost_is_billed, excluded.cost_is_billed)
    `);
    this.#stmtUpsertGenerationTiming = db.prepare(`
      INSERT INTO generations (
        generation_id, run_id, conversation_id, entry_id, workspace_key, call_kind,
        provider, model_id, thinking_level, stop_reason, attempt, is_rate_limit_retry,
        started_at, ttft_ms, duration_ms, context_tokens,
        input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cache_write_1h_tokens, reasoning_tokens, total_tokens,
        cost_input_usd, cost_output_usd, cost_cache_read_usd, cost_cache_write_usd, cost_usd, cost_is_billed
      ) VALUES (
        ?, ?, ?, ?, ?, ?,
        ?, ?, ?, ?, ?, ?,
        ?, ?, ?, ?,
        ?, ?, ?, ?, ?, ?, ?,
        ?, ?, ?, ?, ?, ?
      )
      ON CONFLICT(generation_id) DO UPDATE SET
        run_id = COALESCE(generations.run_id, excluded.run_id),
        entry_id = COALESCE(generations.entry_id, excluded.entry_id),
        workspace_key = CASE WHEN generations.workspace_key != '' THEN generations.workspace_key ELSE excluded.workspace_key END,
        provider = CASE WHEN generations.provider != '' THEN generations.provider ELSE excluded.provider END,
        model_id = CASE WHEN generations.model_id != '' THEN generations.model_id ELSE excluded.model_id END,
        thinking_level = CASE WHEN generations.thinking_level != 'off' THEN generations.thinking_level ELSE excluded.thinking_level END,
        stop_reason = COALESCE(generations.stop_reason, excluded.stop_reason),
        attempt = MAX(generations.attempt, excluded.attempt),
        is_rate_limit_retry = MAX(generations.is_rate_limit_retry, excluded.is_rate_limit_retry),
        started_at = MIN(generations.started_at, excluded.started_at),
        ttft_ms = COALESCE(excluded.ttft_ms, generations.ttft_ms),
        duration_ms = COALESCE(excluded.duration_ms, generations.duration_ms)
    `);
    this.#stmtGetRun = db.prepare("SELECT * FROM runs WHERE run_id = ?");
    this.#stmtGetGeneration = db.prepare("SELECT * FROM generations WHERE generation_id = ?");
    this.#stmtGetLatestRun = db.prepare("SELECT * FROM runs WHERE conversation_id = ? ORDER BY started_at DESC, rowid DESC LIMIT 1");
    this.#stmtGetLatestRunBefore = db.prepare("SELECT * FROM runs WHERE conversation_id = ? AND started_at < ? ORDER BY started_at DESC, rowid DESC LIMIT 1");
    this.#stmtMarkRunAborted = db.prepare("UPDATE runs SET aborted = 1 WHERE run_id = ?");
    this.#stmtMarkRunRewound = db.prepare("UPDATE runs SET rewound = 1 WHERE run_id = ?");
    this.#stmtMarkConvRunsRewound = db.prepare("UPDATE runs SET rewound = 1 WHERE conversation_id = ? AND started_at >= ?");
    this.#stmtGetRunModel = db.prepare("SELECT provider, model_id, thinking_level FROM runs WHERE run_id = ?");
    this.#stmtUpdateNextTurnSwitch = db.prepare(`
      UPDATE runs
      SET switched_next_turn = ?, next_provider = ?, next_model_id = ?, next_thinking_level = ?
      WHERE run_id = ?
    `);
    this.#stmtListWorkspaceKeys = db.prepare(`
      SELECT workspace_key FROM runs WHERE workspace_key != ''
      UNION
      SELECT workspace_key FROM generations WHERE workspace_key != ''
    `);
    this.#stmtConvRunProgress = db.prepare(`
      SELECT
        conversation_id,
        MAX(COALESCE(submission_id, 0)) AS max_submission_id,
        MAX(turn_index) AS max_turn_index,
        MAX(CASE WHEN settlement IS NULL THEN 1 ELSE 0 END) AS has_unsettled
      FROM runs
      GROUP BY conversation_id
    `);
    this.#stmtConvGenProgress = db.prepare(`
      SELECT
        conversation_id,
        MAX(COALESCE(entry_id, 0)) AS max_entry_id
      FROM generations
      GROUP BY conversation_id
    `);
    this.#stmtConvLatestModelRun = db.prepare(`
      SELECT run_id, provider, model_id, thinking_level
      FROM runs
      WHERE conversation_id = ? AND provider != '' AND model_id != ''
      ORDER BY turn_index DESC, started_at DESC, rowid DESC
      LIMIT 1
    `);
    this.#stmtUpdateRunSourceBySubmission = db.prepare(
      "UPDATE runs SET run_source = ? WHERE submission_id = ? AND is_subagent = 0 AND run_source != ?",
    );
  }

  #prepareCached(sql: string): StatementSync {
    const cached = this.#dynamicStmts.get(sql);
    if (cached) return cached;
    if (this.#dynamicStmts.size >= MAX_DYNAMIC_STATEMENTS) {
      const oldest = this.#dynamicStmts.keys().next().value;
      if (oldest !== undefined) this.#dynamicStmts.delete(oldest);
    }
    const stmt = this.#db.prepare(sql);
    this.#dynamicStmts.set(sql, stmt);
    return stmt;
  }

  getMeta(): MetricsMeta {
    const row = this.#stmtGetMeta.get() as
      { schema_version: number; store_id: string; backfill_watermark: number; updated_at: number };
    return {
      schemaVersion: row.schema_version,
      storeId: row.store_id,
      backfillWatermark: row.backfill_watermark,
      updatedAt: row.updated_at,
    };
  }

  setBackfillWatermark(watermark: number): void {
    this.#stmtSetBackfillWatermark.run(watermark, Date.now());
  }

  getConversationProgress(): Map<number, ConversationMetricsProgress> {
    const out = new Map<number, ConversationMetricsProgress>();
    const runRows = this.#stmtConvRunProgress.all() as Array<{
      conversation_id: number;
      max_submission_id: number;
      max_turn_index: number;
      has_unsettled: number;
    }>;
    for (const row of runRows) {
      out.set(row.conversation_id, {
        conversationId: row.conversation_id,
        maxSubmissionId: row.max_submission_id,
        maxTurnIndex: row.max_turn_index,
        hasUnsettledRun: row.has_unsettled === 1,
        maxEntryId: 0,
      });
    }
    const genRows = this.#stmtConvGenProgress.all() as Array<{
      conversation_id: number;
      max_entry_id: number;
    }>;
    for (const row of genRows) {
      const existing = out.get(row.conversation_id);
      if (existing) {
        existing.maxEntryId = row.max_entry_id;
      }
    }
    return out;
  }

  hasRunWithSource(submissionId: number, runSource: RunSource): boolean {
    const row = this.#prepareCached(
      "SELECT 1 AS hit FROM runs WHERE submission_id = ? AND is_subagent = 0 AND run_source = ? LIMIT 1",
    ).get(submissionId, runSource) as { hit: number } | undefined;
    return row !== undefined;
  }

  getLatestModelRunForConversation(
    conversationId: number,
  ): { runId: string; provider: string; modelId: string; thinkingLevel: string } | undefined {
    const row = this.#stmtConvLatestModelRun.get(conversationId) as
      { run_id: string; provider: string; model_id: string; thinking_level: string } | undefined;
    return row
      ? { runId: row.run_id, provider: row.provider, modelId: row.model_id, thinkingLevel: row.thinking_level }
      : undefined;
  }

  updateRunSourceBySubmission(submissionId: number, runSource: RunSource): boolean {
    return Number(this.#stmtUpdateRunSourceBySubmission.run(runSource, submissionId, runSource).changes) > 0;
  }

  upsertRun(run: RunRecordInput): void {
    this.#stmtUpsertRun.run(
      run.runId,
      run.conversationId,
      run.parentConversationId ?? null,
      run.isSubagent ? 1 : 0,
      run.runSource ?? (run.isSubagent ? "subagent" : "user"),
      run.submissionId ?? null,
      run.workspaceKey ?? "",
      run.workspaceName ?? (run.workspaceKey ? workspaceName(run.workspaceKey) : ""),
      run.cwd ?? "",
      run.startedAt,
      run.endedAt ?? null,
      run.durationMs ?? null,
      run.provider ?? "",
      run.modelId ?? "",
      run.thinkingLevel ?? "off",
      run.tier ?? null,
      run.settlement ?? null,
      run.failureReason ?? null,
      run.turnRounds ?? 0,
      run.toolCalls ?? 0,
      run.toolErrors ?? 0,
      run.retries ?? 0,
      run.rateLimitRetries ?? 0,
      run.compactions ?? 0,
      run.turnIndex ?? 1,
      run.contextTokensStart ?? null,
      run.promptChars ?? 0,
      run.hasImages ? 1 : 0,
      run.prevProvider ?? null,
      run.prevModelId ?? null,
      run.prevThinkingLevel ?? null,
      run.inputTokens ?? 0,
      run.outputTokens ?? 0,
      run.cacheReadTokens ?? 0,
      run.cacheWriteTokens ?? 0,
      run.cacheWrite1hTokens ?? 0,
      run.reasoningTokens ?? 0,
      run.totalTokens ?? 0,
      run.costInputUsd ?? 0,
      run.costOutputUsd ?? 0,
      run.costCacheReadUsd ?? 0,
      run.costCacheWriteUsd ?? 0,
      run.costUsd ?? 0,
      run.costIsBilled ? 1 : 0,
      run.aborted ? 1 : 0,
      run.rewound ? 1 : 0,
      run.switchedNextTurn ? 1 : 0,
      run.nextProvider ?? null,
      run.nextModelId ?? null,
      run.nextThinkingLevel ?? null,
    );
  }

  upsertGeneration(gen: GenerationRecordInput): void {
    this.#stmtUpsertGeneration.run(
      gen.generationId,
      gen.runId ?? null,
      gen.conversationId,
      gen.entryId ?? null,
      gen.workspaceKey ?? "",
      gen.callKind ?? "generation",
      gen.provider ?? "",
      gen.modelId ?? "",
      gen.thinkingLevel ?? "off",
      gen.stopReason ?? null,
      gen.attempt ?? 1,
      gen.isRateLimitRetry ? 1 : 0,
      gen.startedAt,
      gen.ttftMs ?? null,
      gen.durationMs ?? null,
      gen.contextTokens ?? null,
      gen.inputTokens ?? 0,
      gen.outputTokens ?? 0,
      gen.cacheReadTokens ?? 0,
      gen.cacheWriteTokens ?? 0,
      gen.cacheWrite1hTokens ?? 0,
      gen.reasoningTokens ?? 0,
      gen.totalTokens ?? 0,
      gen.costInputUsd ?? 0,
      gen.costOutputUsd ?? 0,
      gen.costCacheReadUsd ?? 0,
      gen.costCacheWriteUsd ?? 0,
      gen.costUsd ?? 0,
      gen.costIsBilled ? 1 : 0,
    );
  }

  // Merge live telemetry timing fields onto a generation without clobbering
  // AssistantEntry-enriched fields (cache_write_1h, reasoning, itemized costs)
  // if the committed entry was projected before the span finished.
  upsertGenerationTiming(gen: GenerationRecordInput): void {
    this.#stmtUpsertGenerationTiming.run(
      gen.generationId,
      gen.runId ?? null,
      gen.conversationId,
      gen.entryId ?? null,
      gen.workspaceKey ?? "",
      gen.callKind ?? "generation",
      gen.provider ?? "",
      gen.modelId ?? "",
      gen.thinkingLevel ?? "off",
      gen.stopReason ?? null,
      gen.attempt ?? 1,
      gen.isRateLimitRetry ? 1 : 0,
      gen.startedAt,
      gen.ttftMs ?? null,
      gen.durationMs ?? null,
      gen.contextTokens ?? null,
      gen.inputTokens ?? 0,
      gen.outputTokens ?? 0,
      gen.cacheReadTokens ?? 0,
      gen.cacheWriteTokens ?? 0,
      gen.cacheWrite1hTokens ?? 0,
      gen.reasoningTokens ?? 0,
      gen.totalTokens ?? 0,
      gen.costInputUsd ?? 0,
      gen.costOutputUsd ?? 0,
      gen.costCacheReadUsd ?? 0,
      gen.costCacheWriteUsd ?? 0,
      gen.costUsd ?? 0,
      gen.costIsBilled ? 1 : 0,
    );
  }

  getRun(runId: string): RunRow | undefined {
    const row = this.#stmtGetRun.get(runId) as RawRunRow | undefined;
    return row ? mapRunRow(row) : undefined;
  }

  getGeneration(generationId: string): GenerationRow | undefined {
    const row = this.#stmtGetGeneration.get(generationId) as RawGenerationRow | undefined;
    return row ? mapGenerationRow(row) : undefined;
  }

  getLatestRunForConversation(conversationId: number, beforeStartedAt?: number): RunRow | undefined {
    const row = (beforeStartedAt === undefined
      ? this.#stmtGetLatestRun.get(conversationId)
      : this.#stmtGetLatestRunBefore.get(conversationId, beforeStartedAt)) as RawRunRow | undefined;
    return row ? mapRunRow(row) : undefined;
  }

  markRunAborted(runId: string): boolean {
    return Number(this.#stmtMarkRunAborted.run(runId).changes) > 0;
  }

  markRunRewound(runId: string): boolean {
    return Number(this.#stmtMarkRunRewound.run(runId).changes) > 0;
  }

  markConversationRunsRewound(conversationId: number, fromStartedAt: number): number {
    return Number(this.#stmtMarkConvRunsRewound.run(conversationId, fromStartedAt).changes);
  }

  recordNextTurnSwitch(
    prevRunId: string,
    next: { provider: string; modelId: string; thinkingLevel: string },
  ): boolean {
    const prev = this.#stmtGetRunModel.get(prevRunId) as
      { provider: string; model_id: string; thinking_level: string } | undefined;
    if (!prev) return false;
    const changed = prev.provider !== next.provider || prev.model_id !== next.modelId || prev.thinking_level !== next.thinkingLevel;
    this.#stmtUpdateNextTurnSwitch.run(
      changed ? 1 : 0,
      changed ? next.provider : null,
      changed ? next.modelId : null,
      changed ? next.thinkingLevel : null,
      prevRunId,
    );
    return changed;
  }

  queryRuns(filter?: MetricsFilter): RunRow[] {
    const { sql, params } = buildRunWhere(filter);
    const rows = this.#prepareCached(`SELECT * FROM runs ${sql} ORDER BY started_at DESC, rowid DESC`).all(...params) as RawRunRow[];
    return rows.map(mapRunRow);
  }

  queryGenerations(filter?: MetricsFilter): GenerationRow[] {
    const { sql, params } = buildGenerationWhere(filter);
    const rows = this.#prepareCached(`SELECT * FROM generations ${sql} ORDER BY started_at DESC, rowid DESC`).all(...params) as RawGenerationRow[];
    return rows.map(mapGenerationRow);
  }

  listWorkspaceKeys(): string[] {
    const rows = this.#stmtListWorkspaceKeys.all() as Array<{ workspace_key: string }>;
    return rows.map(row => row.workspace_key);
  }

  listWorkspaces(filter?: MetricsFilter): WorkspaceMetricRow[] {
    const { sql, params } = buildRunWhere(filter);
    const where = sql ? `${sql} AND workspace_key != ''` : "WHERE workspace_key != ''";
    const rows = this.#prepareCached(`
      SELECT
        workspace_key,
        MAX(workspace_name) AS workspace_name,
        COUNT(*) AS runs,
        SUM(input_tokens) AS input_tokens,
        SUM(cache_read_tokens) AS cache_read_tokens,
        SUM(cache_write_tokens) AS cache_write_tokens,
        SUM(total_tokens) AS total_tokens,
        SUM(cost_usd) AS cost_usd,
        MAX(started_at) AS last_run_at
      FROM runs
      ${where}
      GROUP BY workspace_key
      ORDER BY cost_usd DESC, total_tokens DESC, last_run_at DESC
    `).all(...params) as Array<{
      workspace_key: string;
      workspace_name: string;
      runs: number;
      input_tokens: number;
      cache_read_tokens: number;
      cache_write_tokens: number;
      total_tokens: number;
      cost_usd: number;
      last_run_at: number;
    }>;
    return rows.map(row => ({
      workspaceKey: row.workspace_key,
      workspaceId: workspaceId(row.workspace_key),
      workspaceName: row.workspace_name || workspaceName(row.workspace_key),
      runs: row.runs,
      totalTokens: row.total_tokens,
      costUsd: row.cost_usd,
      cacheHitRate: computeCacheHitRate(row.input_tokens, row.cache_read_tokens, row.cache_write_tokens),
      lastRunAt: row.last_run_at,
    }));
  }

  summarize(filter?: MetricsFilter, tierOrder?: ReadonlyMap<string, number>): MetricsSummary {
    const runs = this.queryRuns(filter);
    const generations = this.queryGenerations(filter);
    let settledRuns = 0, doneRuns = 0;
    let inputTokens = 0, outputTokens = 0, cacheReadTokens = 0, cacheWriteTokens = 0;
    let cacheWrite1hTokens = 0, reasoningTokens = 0, totalTokens = 0;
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
      inputTokens += run.inputTokens;
      outputTokens += run.outputTokens;
      cacheReadTokens += run.cacheReadTokens;
      cacheWriteTokens += run.cacheWriteTokens;
      cacheWrite1hTokens += run.cacheWrite1hTokens;
      reasoningTokens += run.reasoningTokens;
      totalTokens += run.totalTokens;
      if (run.turnIndex === 1) {
        firstInput += run.inputTokens;
        firstCacheRead += run.cacheReadTokens;
        firstCacheWrite += run.cacheWriteTokens;
      } else {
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
      if (deriveEscalation(run, tierOrder)) escalatedRuns++;
      if (run.aborted) abortedRuns++;
      if (run.rewound) rewoundRuns++;
    }

    const tokPerSecValues: number[] = [];
    for (const gen of generations) {
      const rate = computeOutputTokPerSec(gen.outputTokens, gen.durationMs, gen.ttftMs);
      if (rate !== null) tokPerSecValues.push(rate);
    }

    const count = runs.length;
    return {
      runs: count,
      settledRuns,
      doneRuns,
      executionSuccessRate: settledRuns > 0 ? doneRuns / settledRuns : null,
      inputTokens,
      outputTokens,
      cacheReadTokens,
      cacheWriteTokens,
      cacheWrite1hTokens,
      reasoningTokens,
      totalTokens,
      costInputUsd,
      costOutputUsd,
      costCacheReadUsd,
      costCacheWriteUsd,
      costUsd,
      billedCostUsd,
      estimatedCostUsd,
      cacheHitRate: computeCacheHitRate(inputTokens, cacheReadTokens, cacheWriteTokens),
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

  close(): void {
    if (this.#closed) return;
    this.#closed = true;
    this.#db.close();
  }
}
