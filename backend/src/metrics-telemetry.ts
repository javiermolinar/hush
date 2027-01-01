import { randomUUID } from "node:crypto";
import { BACKGROUND_CONTEXT, type Context } from "@earendil-works/chord/context";
import type { AssistantMessage, Message } from "@earendil-works/pi-ai";
import { calculateContextTokens } from "@earendil-works/pi-ai/utils/estimate";
import {
  AgentDoc,
  AssistantEntry,
  CompactionEntry,
  createSession,
  LiveDoc,
  ToolResultEntry,
  UserEntry,
  type CommitChange,
  type ConversationId,
  type ConversationRecord,
  type Cursor,
  type DocumentRecord,
  type EntryId,
  type EntryRecord,
  type Harness,
  type Session,
  type Storage,
  type SubmissionId,
  type SubmissionRecord,
  type TaskId,
} from "@earendil-works/pi-durable";
import {
  NOOP_TELEMETRY_CONTEXT,
  type SpanAttributes,
  type SpanOptions,
  type SpanStatus,
  type TelemetryCarrier,
  type TelemetryContext,
  type TelemetryPropagation,
  type TelemetrySpan,
} from "@earendil-works/pi-telemetry";
import {
  resolveWorkspaceSnapshot,
  type CallKind,
  type ConversationMetricsProgress,
  type MetricsStore,
  type RunSettlement,
  type RunSource,
  type WorkspaceSnapshot,
} from "./metrics-store.js";
import { markNonObservingTelemetry, startHushSpan } from "./telemetry.js";

const RATE_LIMIT_PATTERN = /\b429\b|\b529\b|rate[\s_-]?limit|too many requests|overloaded|quota exceeded|resource_exhausted/i;
const MAX_WORKSPACE_CACHE = 512;
const MAX_TIMING_CACHE = 2048;
const MAX_CONV_STATE = 2048;
const MAX_FAILED_ATTEMPT_TASKS = 512;
const MAX_FAILED_ATTEMPT_CONVS = 512;
const MAX_FAILED_ATTEMPTS_PER_KEY = 64;
const MAX_RUN_SOURCE_OVERRIDES = 2048;
const MAX_SEEN_PLAN_SUBMISSIONS = 4096;
const MAX_REWIND_CACHE = 512;

function setBounded<K, V>(map: Map<K, V>, key: K, value: V, max: number): void {
  if (map.has(key)) {
    map.delete(key);
  } else if (map.size >= max) {
    const oldest = map.keys().next().value;
    if (oldest !== undefined) map.delete(oldest);
  }
  map.set(key, value);
}

type ModelRunRef = {
  runId: string;
  provider: string;
  modelId: string;
  thinkingLevel: string;
};

type ConversationWorkspaceInfo = {
  workspace: WorkspaceSnapshot;
  cwd: string;
  isSubagent: boolean;
  parentConversationId: number | null;
  rootConversationId: number;
};

// A disposable subtotal, never a sealed run or a durable cursor. No transcript,
// tool output, task set or span is retained here. Reconcile in full on settlement.
type ActivePrefix = {
  submission: SubmissionId;
  start: EntryId;
  through: EntryId;
  failureVersion: number;
  entryRetries: number;
  entryRateLimitRetries: number;
  promptChars: number;
  hasImages: boolean;
  userStartedAt?: number;
  firstGenStartedAt?: number;
  lastGenEndedAt?: number;
  sumGenDurationMs: number;
  contextTokensStart: number | null;
  provider: string;
  modelId: string;
  thinkingLevel: string;
  turnRounds: number;
  toolCalls: number;
  toolErrors: number;
  compactions: number;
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
};

type ConvProjectionState = {
  active?: ActivePrefix;
  settledSubmissionId: number;
  settledEntryId: number;
  settledTurnIndex: number;
  lastModelRun?: ModelRunRef;
  wsInfo?: ConversationWorkspaceInfo;
};

export function isRateLimitMessage(message: string | null | undefined): boolean {
  return !!message && RATE_LIMIT_PATTERN.test(message);
}

type SpanMeta = {
  spanId: string;
  traceId: string;
  conversationId?: number;
  submissionId?: number;
  taskId?: number;
  taskName?: string;
  phase?: string;
  attempt?: number;
  callKindHint?: CallKind;
  cwdHint?: string;
};

type AiRequestRecord = {
  spanId: string;
  traceId: string;
  conversationId?: number;
  submissionId?: number;
  taskId?: number;
  taskName?: string;
  callKindHint?: CallKind;
  cwdHint?: string;
  provider: string;
  modelId: string;
  thinkingLevel: string;
  stopReason: string | null;
  attempt: number;
  isRateLimitRetry: boolean;
  startedAt: number;
  ttftMs: number | null;
  durationMs: number;
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens: number;
  cacheWriteTokens: number;
  totalTokens: number;
  costUsd: number;
};

type ActiveSpanState = {
  name: string;
  meta: SpanMeta;
  startedMs: number;
  startClock: number;
  attributes: SpanAttributes;
  status: SpanStatus;
  firstChunkMs: number | null;
  committedEntries: Array<{ id: number; kind: string }>;
  settledSubmissions: Array<{ id: number; status: string; answerEntryId?: number }>;
  childAiRequests: AiRequestRecord[];
};

type FailedAttemptRecord = {
  generationId: string;
  taskId?: number;
  conversationId: number;
  startedAt: number;
  isRateLimitRetry: boolean;
};

export interface MetricsCollectorOptions {
  store: MetricsStore;
  defaultCwd?: string;
  onError?: (label: string, error?: unknown) => void;
  /** Optional external TelemetryContext for observing collector overhead (must not be collector.telemetry). */
  telemetry?: TelemetryContext;
}

function asString(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

function asNumber(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? value : undefined;
}

function parseIntString(value: string | undefined): number | undefined {
  if (!value) return undefined;
  const parsed = Number(value);
  return Number.isSafeInteger(parsed) ? parsed : undefined;
}

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function userInputShape(messages: readonly Message[] | undefined): { promptChars: number; hasImages: boolean; timestamp?: number } {
  let promptChars = 0;
  let hasImages = false;
  let timestamp: number | undefined;
  for (const msg of messages ?? []) {
    if (msg.role !== "user") continue;
    if (typeof msg.timestamp === "number" && Number.isFinite(msg.timestamp) && msg.timestamp > 0) {
      timestamp = timestamp === undefined ? msg.timestamp : Math.min(timestamp, msg.timestamp);
    }
    if (typeof msg.content === "string") {
      promptChars += msg.content.length;
    } else if (Array.isArray(msg.content)) {
      for (const part of msg.content) {
        if (part.type === "text") promptChars += part.text.length;
        else if (part.type === "image") hasImages = true;
      }
    }
  }
  return { promptChars, hasImages, timestamp };
}

function assistantFromEntry(entry: EntryRecord): AssistantMessage | undefined {
  if (!AssistantEntry.is(entry) || !Array.isArray(entry.model)) return undefined;
  for (const msg of entry.model) {
    if (msg.role === "assistant") return msg;
  }
  return undefined;
}

function toolResultFromEntry(entry: EntryRecord): { isError: boolean } | undefined {
  if (!ToolResultEntry.is(entry) || !Array.isArray(entry.model)) return undefined;
  for (const msg of entry.model) {
    if (msg.role === "toolResult") return { isError: msg.isError === true };
  }
  return undefined;
}

function entryTimestamp(entry: EntryRecord): number | undefined {
  for (const msg of entry.model ?? []) {
    if (typeof msg.timestamp === "number" && Number.isFinite(msg.timestamp) && msg.timestamp > 0) return msg.timestamp;
  }
  return undefined;
}

export class MetricsCollector {
  readonly #store: MetricsStore;
  readonly #defaultCwd?: string;
  readonly #onError: (label: string, error?: unknown) => void;
  readonly #observerTelemetry?: TelemetryContext;
  readonly #contextMeta = new WeakMap<TelemetryContext, SpanMeta>();
  readonly #propagation: TelemetryPropagation;
  readonly telemetry: TelemetryContext;

  #failureVersion = 0;
  #workspaceVersion = 0;
  readonly #entryTimings = new Map<number, { request: AiRequestRecord; written: boolean; projectedIn?: ConversationId }>();
  readonly #failedAttemptsByTask = new Map<number, FailedAttemptRecord[]>();
  readonly #failedAttemptsByConv = new Map<number, FailedAttemptRecord[]>();
  readonly #workspaceCache = new Map<string, WorkspaceSnapshot>();
  readonly #runSourceOverrides = new Map<number, RunSource>();
  readonly #pendingSourceUpdates = new Map<number, { source: RunSource; threadId?: ConversationId }>();
  readonly #seenPlanSubmissions = new Set<number>();
  readonly #rewindsByConv = new Map<number, number>();
  readonly #convState = new Map<ConversationId, ConvProjectionState>();
  readonly #forceFullReproject = new Set<ConversationId>();
  readonly #unsettledConversations = new Set<ConversationId>();
  readonly #pendingConversations = new Set<ConversationId>();
  #hadProjectionError = false;
  #historyFailed = false;

  #session?: Session;
  #historyOwner?: Pick<Storage, "close">;
  #storage?: Storage;
  #detachCommits?: () => void;
  #life = new AbortController();
  #queue: Promise<void> = Promise.resolve();
  #dirtyScheduled = false;
  #backfillComplete?: boolean; // undefined when backfill was not requested
  #maxObservedWatermark = 0;
  #closed = false;
  #closing?: Promise<void>;

  constructor(options: MetricsCollectorOptions) {
    this.#store = options.store;
    this.#defaultCwd = options.defaultCwd;
    this.#onError = options.onError ?? (() => {});
    this.#observerTelemetry = options.telemetry && options.telemetry !== NOOP_TELEMETRY_CONTEXT
      ? options.telemetry
      : undefined;

    this.#propagation = {
      inject: (ctx: TelemetryContext): TelemetryCarrier | undefined => {
        const meta = this.#contextMeta.get(ctx);
        if (!meta) return undefined;
        const carrier: TelemetryCarrier = {
          "hush-trace": meta.traceId,
          "hush-span": meta.spanId,
        };
        if (meta.conversationId !== undefined) carrier["hush-conv"] = String(meta.conversationId);
        if (meta.submissionId !== undefined) carrier["hush-sub"] = String(meta.submissionId);
        if (meta.taskId !== undefined) carrier["hush-task"] = String(meta.taskId);
        if (meta.taskName) carrier["hush-task-name"] = meta.taskName;
        if (meta.callKindHint) carrier["hush-kind"] = meta.callKindHint;
        if (meta.cwdHint) carrier["hush-cwd"] = meta.cwdHint;
        return carrier;
      },
      extract: (carrier: TelemetryCarrier | undefined): TelemetryContext => {
        if (!carrier || !carrier["hush-trace"]) return this.telemetry;
        const kind = carrier["hush-kind"];
        const callKindHint = kind === "generation" || kind === "compaction" || kind === "subagent" || kind === "title" || kind === "router"
          ? kind : undefined;
        const meta: SpanMeta = {
          traceId: carrier["hush-trace"],
          spanId: carrier["hush-span"] ?? randomUUID(),
          conversationId: parseIntString(carrier["hush-conv"]),
          submissionId: parseIntString(carrier["hush-sub"]),
          taskId: parseIntString(carrier["hush-task"]),
          taskName: carrier["hush-task-name"],
          callKindHint,
          cwdHint: carrier["hush-cwd"],
        };
        return this.#makeContext(meta);
      },
    };

    this.telemetry = this.#makeContext({
      traceId: randomUUID(),
      spanId: "root",
      cwdHint: this.#defaultCwd,
    });
  }

  titleTelemetry(hint?: { conversationId?: number; cwd?: string }): TelemetrySpan {
    return this.#makeSpanContext({
      traceId: randomUUID(),
      spanId: "title-root",
      callKindHint: "title",
      conversationId: hint?.conversationId,
      cwdHint: hint?.cwd ?? this.#defaultCwd,
    });
  }

  routerTelemetry(hint?: { conversationId?: number; cwd?: string }): TelemetrySpan {
    return this.#makeSpanContext({
      traceId: randomUUID(),
      spanId: "router-root",
      callKindHint: "router",
      conversationId: hint?.conversationId,
      cwdHint: hint?.cwd ?? this.#defaultCwd,
    });
  }

  // The backend lends history to Pi. Pi still seals its Session and joins
  // invocations normally, but the physical store must outlive the final
  // telemetry jobs. Bind the methods once (Storage uses private fields).
  retainHistory(store: Storage): Storage {
    this.#historyOwner = store;
    return {
      commit: store.commit.bind(store),
      publishing: store.publishing?.bind(store),
      mintId: store.mintId.bind(store),
      conversation: store.conversation.bind(store),
      scanConversations: store.scanConversations.bind(store),
      entry: store.entry.bind(store),
      findLatestHeadMarker: store.findLatestHeadMarker.bind(store),
      scanEntries: store.scanEntries.bind(store),
      task: store.task.bind(store),
      scanTasks: store.scanTasks.bind(store),
      submission: store.submission.bind(store),
      scanSubmissions: store.scanSubmissions.bind(store),
      submissionByRequest: store.submissionByRequest.bind(store),
      findDocument: store.findDocument.bind(store),
      document: store.document.bind(store),
      scanDocuments: store.scanDocuments.bind(store),
      async close() {},
    };
  }

  closeHarness(harness: Harness): Promise<void> {
    // Serialize the handoff with reads. Phase endings during the join can
    // still enqueue jobs, but none can query the sealed Harness. A plain
    // Session provides typed snapshots without starting another scheduler.
    const stopping = this.#queue.then(async () => {
      try {
        await harness.close(BACKGROUND_CONTEXT);
        // Pi can resolve close() after an earlier fatal storage error.
        const end = await harness.closed;
        if (end.kind === "failed") throw end.error;
        if (this.#historyOwner && this.#storage) {
          this.#session = createSession(this.#storage);
          this.#historyOwner = this.#session;
        }
      } catch (error) {
        this.#historyFailed = true;
        throw error;
      }
    });
    this.#queue = stopping.catch(() => {});
    return stopping;
  }

  attach(harness: Harness, storage: Storage, options?: { runBackfill?: boolean }): void {
    this.#workspaceVersion++;
    for (const state of this.#convState.values()) state.active = undefined;
    this.#session = harness;
    this.#storage = storage;
    this.#detachCommits?.();
    this.#detachCommits = harness.observeCommits({
      advance: ({ changes }) => {
        // Durable dispatches this callback in a microtask after publication.
        // Defer projection; metadata changes also invalidate the recovery cursor.
        try {
          this.#observeChanges(changes);
        } catch (error) {
          this.#onError("metrics_observe_failed", error);
        }
      },
      end: () => {},
    }).detach;
    if (options?.runBackfill !== false) {
      this.#enqueue(() => this.#runBackfill());
    }
  }

  backfill(): Promise<void> {
    return this.#enqueue(() => this.#runBackfill());
  }

  flush(options?: { strict?: boolean }): Promise<void> {
    // Timing jobs ahead of this fence may dirty another conversation. They
    // publish the IDs before returning, so drain those IDs here rather than
    // waiting for a later drain behind unrelated work. Projection itself
    // never enqueues follow-up writes.
    return this.#enqueue(() => this.#drainDirtyConversations(), options?.strict);
  }

  close(): Promise<void> {
    return this.#closing ??= this.#finish();
  }

  async #finish(): Promise<void> {
    this.#detachCommits?.();
    this.#detachCommits = undefined;
    try {
      // Drain accepted work, but only history failures should fail shutdown.
      await this.flush();
    } finally {
      this.#closed = true;
      this.#life.abort();
      try {
        this.#store.close();
      } catch (error) {
        this.#onError("metrics_close_failed", error);
      } finally {
        await this.#historyOwner?.close(BACKGROUND_CONTEXT);
      }
    }
  }

  #makeContext(meta: SpanMeta, parentSpan?: ActiveSpanState): TelemetryContext {
    const ctx: TelemetryContext = {
      propagation: this.#propagation,
      startSpan: <T>(options: SpanOptions, callback: (span: TelemetrySpan) => T | Promise<T>): Promise<T> =>
        this.#startSpan(meta, parentSpan, options, callback),
    };
    this.#contextMeta.set(ctx, meta);
    return markNonObservingTelemetry(ctx);
  }

  #makeSpanContext(meta: SpanMeta, parentSpan?: ActiveSpanState): TelemetrySpan {
    const span: TelemetrySpan = {
      propagation: this.#propagation,
      startSpan: <T>(options: SpanOptions, callback: (child: TelemetrySpan) => T | Promise<T>): Promise<T> =>
        this.#startSpan(meta, parentSpan, options, callback),
      addLink: () => {},
      addEvent: () => {},
      setAttributes: () => {},
      setStatus: () => {},
    };
    this.#contextMeta.set(span, meta);
    return markNonObservingTelemetry(span);
  }

  async #startSpan<T>(
    parentMeta: SpanMeta,
    parentSpan: ActiveSpanState | undefined,
    options: SpanOptions,
    callback: (span: TelemetrySpan) => T | Promise<T>,
  ): Promise<T> {
    const attrs = options.attributes ? { ...options.attributes } : {};
    const spanId = randomUUID();
    const isRootTrace = parentMeta.spanId === "root" || parentMeta.spanId === "title-root" || parentMeta.spanId === "router-root";
    const meta: SpanMeta = {
      spanId,
      traceId: isRootTrace ? randomUUID() : parentMeta.traceId,
      conversationId: asNumber(attrs["conversation.id"]) ?? parentMeta.conversationId,
      submissionId: asNumber(attrs["submission.id"]) ?? parentMeta.submissionId,
      taskId: asNumber(attrs["task.id"]) ?? parentMeta.taskId,
      taskName: asString(attrs["task.name"]) ?? parentMeta.taskName,
      phase: asString(attrs["phase"]) ?? parentMeta.phase,
      attempt: asNumber(attrs["attempt"]) ?? parentMeta.attempt,
      callKindHint: parentMeta.callKindHint,
      cwdHint: parentMeta.cwdHint,
    };

    const state: ActiveSpanState = {
      name: options.name,
      meta,
      startedMs: Date.now(),
      startClock: performance.now(),
      attributes: attrs,
      status: { status: "ok" },
      firstChunkMs: null,
      committedEntries: [],
      settledSubmissions: [],
      childAiRequests: [],
    };

    let settled = false;
    const span: TelemetrySpan = {
      propagation: this.#propagation,
      startSpan: <C>(childOptions: SpanOptions, childCallback: (child: TelemetrySpan) => C | Promise<C>): Promise<C> =>
        this.#startSpan(meta, state, childOptions, childCallback),
      addLink: () => {},
      addEvent: (eventName: string, eventAttrs?: SpanAttributes) => {
        if (settled) return;
        try {
          if (eventName === "pi.ai.first_chunk" && state.firstChunkMs === null) {
            state.firstChunkMs = Math.max(0, performance.now() - state.startClock);
          } else if (eventName === "pi.durable.entry" && eventAttrs) {
            const id = asNumber(eventAttrs["entry.id"]);
            const kind = asString(eventAttrs["entry.kind"]);
            if (id !== undefined && kind) state.committedEntries.push({ id, kind });
          } else if (eventName === "pi.durable.submission" && eventAttrs) {
            const id = asNumber(eventAttrs["submission.id"]);
            const status = asString(eventAttrs["status"]);
            const answerEntryId = asNumber(eventAttrs["answer.entry_id"]);
            if (id !== undefined && status) state.settledSubmissions.push({ id, status, answerEntryId });
          }
        } catch (error) {
          this.#onError("metrics_span_event_failed", error);
        }
      },
      setAttributes: (more: SpanAttributes) => {
        if (settled) return;
        try {
          Object.assign(state.attributes, more);
          const convId = asNumber(more["conversation.id"]);
          if (convId !== undefined) meta.conversationId = convId;
          const subId = asNumber(more["submission.id"]);
          if (subId !== undefined) meta.submissionId = subId;
        } catch (error) {
          this.#onError("metrics_span_attr_failed", error);
        }
      },
      setStatus: (status: SpanStatus) => {
        if (settled) return;
        state.status = status;
      },
    };
    this.#contextMeta.set(span, meta);
    markNonObservingTelemetry(span);

    try {
      return await callback(span);
    } catch (error) {
      if (state.status.status === "ok") {
        state.status = {
          status: "error",
          error: error instanceof Error ? { name: error.name, message: error.message.slice(0, 500) } : { name: "Error", message: String(error).slice(0, 500) },
        };
      }
      throw error;
    } finally {
      settled = true;
      try {
        this.#onSpanEnd(state, parentSpan);
      } catch (error) {
        this.#onError("metrics_span_end_failed", error);
      }
    }
  }

  #onSpanEnd(state: ActiveSpanState, parentSpan: ActiveSpanState | undefined): void {
    if (this.#closed || this.#closing) return;
    if (state.name === "pi.ai.request" || state.name === "pi.ai.poll") {
      const attrs = state.attributes;
      const durationMs = Math.max(0, performance.now() - state.startClock);
      const stopReason = asString(attrs["stop"]) ?? (state.status.status === "error" ? "error" : null);
      const errorMessage = state.status.status === "error" ? state.status.error?.message : undefined;
      const inputTokens = asNumber(attrs["usage.input"]) ?? 0;
      const outputTokens = asNumber(attrs["usage.output"]) ?? 0;
      const cacheReadTokens = asNumber(attrs["usage.cache_read"]) ?? 0;
      const cacheWriteTokens = asNumber(attrs["usage.cache_write"]) ?? 0;
      const aiReq: AiRequestRecord = {
        spanId: state.meta.spanId,
        traceId: state.meta.traceId,
        conversationId: state.meta.conversationId,
        submissionId: state.meta.submissionId,
        taskId: state.meta.taskId,
        taskName: state.meta.taskName,
        callKindHint: state.meta.callKindHint,
        cwdHint: state.meta.cwdHint,
        provider: asString(attrs["provider"]) ?? "",
        modelId: asString(attrs["model"]) ?? "",
        thinkingLevel: asString(attrs["reasoning"]) ?? "off",
        stopReason,
        attempt: state.meta.attempt ?? 1,
        isRateLimitRetry: (stopReason === "error" || state.status.status === "error") && isRateLimitMessage(errorMessage),
        startedAt: state.startedMs,
        ttftMs: state.firstChunkMs,
        durationMs,
        inputTokens,
        outputTokens,
        cacheReadTokens,
        cacheWriteTokens,
        totalTokens: inputTokens + outputTokens + cacheReadTokens + cacheWriteTokens,
        costUsd: asNumber(attrs["cost.total"]) ?? 0,
      };
      if (parentSpan && parentSpan.name === "pi.durable.phase") {
        parentSpan.childAiRequests.push(aiReq);
      } else {
        this.#enqueue(() => this.#recordStandaloneAiRequest(aiReq));
      }
      return;
    }

    if (state.name === "pi.durable.phase" && state.childAiRequests.length > 0) {
      const taskName = state.meta.taskName;
      if (taskName === "pi.compaction") {
        const compactionEntry = state.committedEntries.find(e => e.kind === CompactionEntry.kind)?.id;
        for (const aiReq of state.childAiRequests) {
          this.#enqueue(() => this.#recordCompactionAiRequest(aiReq, compactionEntry));
        }
        return;
      }

      const assistantEntries = state.committedEntries.filter(e => e.kind === AssistantEntry.kind);
      if (assistantEntries.length > 0) {
        // Associate committed AssistantEntry records with the matching AI request spans.
        const offset = Math.max(0, state.childAiRequests.length - assistantEntries.length);
        for (let i = 0; i < assistantEntries.length; i++) {
          const entryId = assistantEntries[i]!.id;
          const aiReq = state.childAiRequests[offset + i] ?? state.childAiRequests.at(-1)!;
          this.#rememberEntryTiming(entryId, aiReq);
          this.#enqueue(() => this.#recordEntryAiTiming(entryId, aiReq));
        }
        for (let i = 0; i < offset; i++) {
          const retryReq = state.childAiRequests[i]!;
          this.#enqueue(() => this.#recordFailedAttempt(retryReq));
        }
      } else {
        // No AssistantEntry was committed in this phase (e.g., retryable 429 or transient error).
        for (const aiReq of state.childAiRequests) {
          if (aiReq.stopReason === "deferred" || aiReq.stopReason === "pending") continue;
          this.#enqueue(() => this.#recordFailedAttempt(aiReq));
        }
      }
    }
  }

  #rememberEntryTiming(entryId: number, aiReq: AiRequestRecord): void {
    // Invalidate only the prefix that consumed the replaced/evicted timing.
    // Use the projected owner, since a phase can lack a conversation hint.
    const replaced = this.#entryTimings.size >= MAX_TIMING_CACHE && !this.#entryTimings.has(entryId)
      ? this.#entryTimings.keys().next().value! : entryId;
    const owner = this.#entryTimings.get(replaced)?.projectedIn;
    const state = owner === undefined ? undefined : this.#convState.get(owner);
    if (state?.active && replaced >= state.active.start && replaced <= state.active.through) {
      state.active = undefined;
    }
    setBounded(this.#entryTimings, entryId, { request: aiReq, written: false }, MAX_TIMING_CACHE);
  }

  #recordFailedAttemptInMemory(record: FailedAttemptRecord): void {
    if (record.taskId !== undefined) {
      this.#failureVersion++;
      let list = this.#failedAttemptsByTask.get(record.taskId);
      if (!list) {
        list = [];
        setBounded(this.#failedAttemptsByTask, record.taskId, list, MAX_FAILED_ATTEMPT_TASKS);
      }
      if (!list.some(item => item.generationId === record.generationId)) {
        if (list.length >= MAX_FAILED_ATTEMPTS_PER_KEY) list.shift();
        list.push(record);
      }
    }
    let byConv = this.#failedAttemptsByConv.get(record.conversationId);
    if (!byConv) {
      byConv = [];
      setBounded(this.#failedAttemptsByConv, record.conversationId, byConv, MAX_FAILED_ATTEMPT_CONVS);
    }
    if (!byConv.some(item => item.generationId === record.generationId)) {
      if (byConv.length >= MAX_FAILED_ATTEMPTS_PER_KEY) byConv.shift();
      byConv.push(record);
    }
  }

  #evictFailedAttempts(records: readonly FailedAttemptRecord[]): void {
    if (records.length === 0) return;
    const genIds = new Set(records.map(r => r.generationId));
    for (const r of records) {
      if (r.taskId !== undefined) {
        const list = this.#failedAttemptsByTask.get(r.taskId);
        if (list) {
          const next = list.filter(item => !genIds.has(item.generationId));
          if (next.length === 0) this.#failedAttemptsByTask.delete(r.taskId);
          else this.#failedAttemptsByTask.set(r.taskId, next);
        }
      }
      const byConv = this.#failedAttemptsByConv.get(r.conversationId);
      if (byConv) {
        const next = byConv.filter(item => !genIds.has(item.generationId));
        if (next.length === 0) this.#failedAttemptsByConv.delete(r.conversationId);
        else this.#failedAttemptsByConv.set(r.conversationId, next);
      }
    }
  }

  #observeChanges(changes: readonly CommitChange[]): void {
    for (const c of changes) {
      if (c.type === "conversation") {
        this.#pendingConversations.add(c.value.id);
      } else if (c.type === "entry") {
        if (c.value.kind === AssistantEntry.kind || c.value.kind === ToolResultEntry.kind ||
            c.value.kind === UserEntry.kind || c.value.kind === CompactionEntry.kind) {
          this.#pendingConversations.add(c.value.conversationId);
        }
      } else if (c.type === "submission") {
        if (c.value.type === "input" || c.value.type === "continue") {
          this.#pendingConversations.add(c.value.conversationId);
        }
      } else if (c.type === "document" && c.kind === "change") {
        const kind = c.record.kind;
        if (kind === "hush.plan-run-log") {
          this.#invalidateBackfillWatermarkForDocs();
          this.#ingestPlanRunLog(c.value, true);
        } else if (kind === "hush.schedule" && c.conversationId !== undefined) {
          this.#invalidateBackfillWatermarkForDocs();
          this.#ingestScheduleDoc(c.conversationId, c.value, true);
        } else if (kind === "hush.rewind" && c.conversationId !== undefined) {
          this.#invalidateBackfillWatermarkForDocs();
          this.#ingestRewindDoc(c.conversationId, c.value, true);
        } else if (kind === AgentDoc.definition.kind && c.conversationId !== undefined) {
          this.#workspaceVersion++;
          // Invalidate cached workspace info for this conversation and any nested subagents inheriting from it.
          for (const [id, st] of this.#convState) {
            if (id === c.conversationId ||
                st.wsInfo?.parentConversationId === c.conversationId ||
                st.wsInfo?.rootConversationId === c.conversationId) {
              st.wsInfo = undefined;
              if (this.#unsettledConversations.has(id)) {
                this.#pendingConversations.add(id);
              }
            }
          }
          this.#pendingConversations.add(c.conversationId);
        } else if (kind === LiveDoc.definition.kind && c.conversationId !== undefined) {
          this.#pendingConversations.add(c.conversationId);
        }
      }
    }
    if (this.#pendingConversations.size > 0 || this.#pendingSourceUpdates.size > 0) this.#scheduleDirtyDrain();
  }

  #invalidateBackfillWatermarkForDocs(): void {
    // Post-settlement metadata docs do not advance submission/entry IDs; clear the
    // persisted watermark until #drainDirtyConversations finishes projecting them.
    try {
      if (this.#store.getMeta().backfillWatermark > 0) {
        this.#store.setBackfillWatermark(0);
      }
    } catch (error) {
      this.#onError("metrics_write_failed", error);
    }
  }

  #recordRunSourceOverride(
    subId: number,
    source: RunSource,
    queueUpdate: boolean,
    threadId?: ConversationId,
  ): boolean {
    const existing = this.#runSourceOverrides.get(subId);
    if (existing === source) return false;
    setBounded(this.#runSourceOverrides, subId, source, MAX_RUN_SOURCE_OVERRIDES);
    if (queueUpdate) setBounded(this.#pendingSourceUpdates, subId, { source, threadId }, MAX_RUN_SOURCE_OVERRIDES);
    return true;
  }

  #ingestPlanRunLog(value: Record<string, unknown>, queueDirty: boolean): Array<{ subId: number; threadId?: ConversationId }> {
    const out: Array<{ subId: number; threadId?: ConversationId }> = [];
    const runs = value.runs;
    if (!Array.isArray(runs)) return out;
    for (const item of runs) {
      if (!isObject(item)) continue;
      const subId = parseIntString(asString(item.submissionId));
      const threadId = parseIntString(asString(item.threadId)) as ConversationId | undefined;
      if (subId !== undefined) {
        out.push({ subId, threadId });
        if (queueDirty && this.#seenPlanSubmissions.has(subId)) continue;
        if (this.#seenPlanSubmissions.size >= MAX_SEEN_PLAN_SUBMISSIONS) {
          const oldest = this.#seenPlanSubmissions.values().next().value;
          if (oldest !== undefined) this.#seenPlanSubmissions.delete(oldest);
        }
        this.#seenPlanSubmissions.add(subId);
        this.#recordRunSourceOverride(subId, "plan", queueDirty, threadId);
        if (queueDirty && threadId !== undefined) this.#pendingConversations.add(threadId);
      } else if (queueDirty && threadId !== undefined) {
        this.#pendingConversations.add(threadId);
      }
    }
    return out;
  }

  #ingestScheduleDoc(conversationId: ConversationId, value: Record<string, unknown>, queueDirty: boolean): number | undefined {
    const row = isObject(value.row) ? value.row : undefined;
    const subId = parseIntString(asString(row?.submissionId));
    if (subId !== undefined) {
      const changed = this.#recordRunSourceOverride(subId, "schedule", queueDirty, conversationId);
      if (queueDirty && changed) this.#pendingConversations.add(conversationId);
    }
    return subId;
  }

  #ingestRewindDoc(conversationId: ConversationId, value: Record<string, unknown>, queueDirty: boolean): void {
    const result = isObject(value.result) ? value.result : undefined;
    if (result?.state !== "ready") return;
    const atEntryId = parseIntString(asString(result.atEntryId));
    if (atEntryId === undefined) return;
    const prev = this.#rewindsByConv.get(conversationId);
    if (prev === undefined || atEntryId < prev) {
      setBounded(this.#rewindsByConv, conversationId, atEntryId, MAX_REWIND_CACHE);
      if (queueDirty) {
        this.#forceFullReproject.add(conversationId);
        this.#pendingConversations.add(conversationId);
      }
    }
  }

  #scheduleDirtyDrain(): void {
    if (this.#dirtyScheduled || this.#closed) return;
    this.#dirtyScheduled = true;
    // The queue already defers execution. Coalesce until this job starts,
    // not merely until the next microtask.
    this.#enqueue(() => {
      this.#dirtyScheduled = false;
      return this.#drainDirtyConversations();
    });
  }

  #enqueue(work: () => Promise<void>, strict = false): Promise<void> {
    const run = this.#queue.then(async () => {
      if (this.#closed) return;
      if (this.#historyFailed) {
        if (strict) throw new Error("Metrics incomplete: history failed");
        return;
      }
      try {
        await work();
      } catch (error) {
        if (this.#life.signal.aborted || this.#closed) return;
        this.#onError("metrics_write_failed", error);
        if (strict) throw error;
      }
      if (strict && this.#backfillComplete === false) {
        throw new Error("Metrics incomplete");
      }
    });
    this.#queue = run.then(() => undefined, () => undefined);
    return run;
  }

  async #resolveWorkspace(cwd: string | undefined): Promise<WorkspaceSnapshot> {
    const target = cwd || this.#defaultCwd;
    if (!target) return { workspaceKey: "", workspaceName: "", workspaceId: "", cwd: "" };
    const cached = this.#workspaceCache.get(target);
    if (cached) return cached;
    try {
      const resolved = await resolveWorkspaceSnapshot(target, this.#life.signal);
      if (this.#workspaceCache.size >= MAX_WORKSPACE_CACHE) {
        const oldest = this.#workspaceCache.keys().next().value;
        if (oldest !== undefined) this.#workspaceCache.delete(oldest);
      }
      this.#workspaceCache.set(target, resolved);
      return resolved;
    } catch {
      return { workspaceKey: "", workspaceName: "", workspaceId: "", cwd: target };
    }
  }

  async #resolveConversationWorkspace(conversationId: ConversationId): Promise<ConversationWorkspaceInfo> {
    if (!this.#session || !this.#storage) {
      const ws = await this.#resolveWorkspace(this.#defaultCwd);
      return { workspace: ws, cwd: ws.cwd, isSubagent: false, parentConversationId: null, rootConversationId: conversationId };
    }
    const ctx = BACKGROUND_CONTEXT;
    const conv = await this.#storage.conversation(conversationId, ctx);
    const isSubagent = !!conv?.owner;
    const parentConversationId = conv?.owner?.conversationId ?? null;
    const ownAgent = await this.#session.snapshot(AgentDoc, conversationId, ctx);
    const ownCwd = ownAgent?.cwd ?? "";

    // Subagent conversations inherit their owning root thread's workspace so
    // workspace spend neither drops nor fragments across worktrees/subdirectories.
    let rootId = conversationId;
    let cursor = conv;
    const seen = new Set<number>([conversationId]);
    while (cursor?.owner && !seen.has(cursor.owner.conversationId)) {
      rootId = cursor.owner.conversationId;
      seen.add(rootId);
      cursor = await this.#storage.conversation(rootId, ctx);
    }
    const rootCwd = rootId === conversationId ? ownCwd : ((await this.#session.snapshot(AgentDoc, rootId, ctx))?.cwd ?? ownCwd);
    const workspace = await this.#resolveWorkspace(rootCwd || ownCwd || this.#defaultCwd);
    return {
      workspace,
      cwd: ownCwd || workspace.cwd,
      isSubagent,
      parentConversationId,
      rootConversationId: rootId,
    };
  }

  async #recordStandaloneAiRequest(aiReq: AiRequestRecord): Promise<void> {
    const ws = aiReq.conversationId !== undefined
      ? (await this.#resolveConversationWorkspace(aiReq.conversationId as ConversationId)).workspace
      : await this.#resolveWorkspace(aiReq.cwdHint ?? this.#defaultCwd);
    this.#store.upsertGeneration({
      generationId: `span:${aiReq.spanId}`,
      runId: null,
      conversationId: aiReq.conversationId ?? 0,
      entryId: null,
      workspaceKey: ws.workspaceKey,
      callKind: aiReq.callKindHint ?? "title",
      provider: aiReq.provider,
      modelId: aiReq.modelId,
      thinkingLevel: aiReq.thinkingLevel,
      stopReason: aiReq.stopReason,
      attempt: aiReq.attempt,
      isRateLimitRetry: aiReq.isRateLimitRetry,
      startedAt: aiReq.startedAt,
      ttftMs: aiReq.ttftMs,
      durationMs: aiReq.durationMs,
      inputTokens: aiReq.inputTokens,
      outputTokens: aiReq.outputTokens,
      cacheReadTokens: aiReq.cacheReadTokens,
      cacheWriteTokens: aiReq.cacheWriteTokens,
      totalTokens: aiReq.totalTokens,
      costUsd: aiReq.costUsd,
    });
  }

  async #resolveAiConversationId(aiReq: AiRequestRecord): Promise<ConversationId> {
    if (aiReq.conversationId !== undefined && aiReq.conversationId > 0) return aiReq.conversationId as ConversationId;
    if (aiReq.taskId !== undefined && this.#storage) {
      const task = await this.#storage.task(aiReq.taskId as TaskId, BACKGROUND_CONTEXT);
      if (task) return task.conversationId;
    }
    return 0 as ConversationId;
  }

  async #recordCompactionAiRequest(aiReq: AiRequestRecord, compactionEntryId: number | undefined): Promise<void> {
    const convId = await this.#resolveAiConversationId(aiReq);
    const info = convId > 0
      ? await this.#resolveConversationWorkspace(convId)
      : { workspace: await this.#resolveWorkspace(aiReq.cwdHint ?? this.#defaultCwd) };
    const generationId = compactionEntryId !== undefined ? `compaction:${compactionEntryId}:${aiReq.attempt}` : `span:${aiReq.spanId}`;
    this.#store.upsertGeneration({
      generationId,
      runId: null,
      conversationId: convId,
      entryId: compactionEntryId ?? null,
      workspaceKey: info.workspace.workspaceKey,
      callKind: "compaction",
      provider: aiReq.provider,
      modelId: aiReq.modelId,
      thinkingLevel: aiReq.thinkingLevel,
      stopReason: aiReq.stopReason,
      attempt: aiReq.attempt,
      isRateLimitRetry: aiReq.isRateLimitRetry,
      startedAt: aiReq.startedAt,
      ttftMs: aiReq.ttftMs,
      durationMs: aiReq.durationMs,
      inputTokens: aiReq.inputTokens,
      outputTokens: aiReq.outputTokens,
      cacheReadTokens: aiReq.cacheReadTokens,
      cacheWriteTokens: aiReq.cacheWriteTokens,
      totalTokens: aiReq.totalTokens,
      costUsd: aiReq.costUsd,
    });
  }

  async #recordEntryAiTiming(entryId: number, aiReq: AiRequestRecord): Promise<void> {
    const convId = await this.#resolveAiConversationId(aiReq);
    const info = convId > 0
      ? await this.#resolveConversationWorkspace(convId)
      : { workspace: await this.#resolveWorkspace(aiReq.cwdHint ?? this.#defaultCwd), isSubagent: false };
    const callKind: CallKind = aiReq.callKindHint ?? (info.isSubagent ? "subagent" : "generation");
    this.#store.upsertGenerationTiming({
      generationId: `entry:${entryId}`,
      runId: aiReq.submissionId !== undefined ? `sub:${aiReq.submissionId}` : null,
      conversationId: convId,
      entryId,
      workspaceKey: info.workspace.workspaceKey,
      callKind,
      provider: aiReq.provider,
      modelId: aiReq.modelId,
      thinkingLevel: aiReq.thinkingLevel,
      stopReason: aiReq.stopReason,
      attempt: aiReq.attempt,
      isRateLimitRetry: aiReq.isRateLimitRetry,
      startedAt: aiReq.startedAt,
      ttftMs: aiReq.ttftMs,
      durationMs: aiReq.durationMs,
      inputTokens: aiReq.inputTokens,
      outputTokens: aiReq.outputTokens,
      cacheReadTokens: aiReq.cacheReadTokens,
      cacheWriteTokens: aiReq.cacheWriteTokens,
      totalTokens: aiReq.totalTokens,
      costUsd: aiReq.costUsd,
    });
    const saved = this.#entryTimings.get(entryId);
    if (saved?.request === aiReq) saved.written = true;
    if (convId > 0) {
      const st = this.#convState.get(convId);
      if (st && entryId <= st.settledEntryId) {
        // Phase span ended after a follow-up already sealed this bucket; re-project to attach duration/timing.
        this.#forceFullReproject.add(convId);
      }
      this.#pendingConversations.add(convId);
      this.#scheduleDirtyDrain();
    }
  }

  async #recordFailedAttempt(aiReq: AiRequestRecord): Promise<void> {
    const convId = await this.#resolveAiConversationId(aiReq);
    const info = convId > 0
      ? await this.#resolveConversationWorkspace(convId)
      : { workspace: await this.#resolveWorkspace(aiReq.cwdHint ?? this.#defaultCwd), isSubagent: false };
    const callKind: CallKind = aiReq.callKindHint ?? (info.isSubagent ? "subagent" : "generation");
    const generationId = `span:${aiReq.spanId}`;
    this.#recordFailedAttemptInMemory({
      generationId,
      taskId: aiReq.taskId,
      conversationId: convId,
      startedAt: aiReq.startedAt,
      isRateLimitRetry: aiReq.isRateLimitRetry,
    });
    this.#store.upsertGeneration({
      generationId,
      runId: aiReq.submissionId !== undefined ? `sub:${aiReq.submissionId}` : null,
      conversationId: convId,
      entryId: null,
      workspaceKey: info.workspace.workspaceKey,
      callKind,
      provider: aiReq.provider,
      modelId: aiReq.modelId,
      thinkingLevel: aiReq.thinkingLevel,
      stopReason: aiReq.stopReason ?? "error",
      attempt: aiReq.attempt,
      isRateLimitRetry: aiReq.isRateLimitRetry,
      startedAt: aiReq.startedAt,
      ttftMs: aiReq.ttftMs,
      durationMs: aiReq.durationMs,
      inputTokens: aiReq.inputTokens,
      outputTokens: aiReq.outputTokens,
      cacheReadTokens: aiReq.cacheReadTokens,
      cacheWriteTokens: aiReq.cacheWriteTokens,
      totalTokens: aiReq.totalTokens,
      costUsd: aiReq.costUsd,
    });
    if (convId > 0) {
      const st = this.#convState.get(convId);
      if (st && st.settledSubmissionId > 0 &&
          (aiReq.submissionId === undefined || aiReq.submissionId <= st.settledSubmissionId)) {
        // Failed-attempt span arrived after its bucket was sealed; re-project to attach retry counts.
        this.#forceFullReproject.add(convId);
      }
      this.#pendingConversations.add(convId);
      this.#scheduleDirtyDrain();
    }
  }

  async #drainDirtyConversations(): Promise<void> {
    if (!this.#session || !this.#storage) return;
    if (!this.#pendingConversations.size && !this.#pendingSourceUpdates.size) return;
    const observer = this.#observerTelemetry;
    if (!observer || observer === NOOP_TELEMETRY_CONTEXT || this.#contextMeta.has(observer)) {
      await this.#runDirtyDrain();
      return;
    }
    const pendingConversations = this.#pendingConversations.size;
    const sourceUpdates = this.#pendingSourceUpdates.size;
    await startHushSpan(
      observer,
      "hush.metrics.drain",
      {
        pending_conversations: pendingConversations,
        source_updates: sourceUpdates,
      },
      async (ctx) => {
        try {
          const stats = await this.#runDirtyDrain();
          ctx.telemetry.setAttributes({
            projected_conversations: stats.projected,
            forced_full_reprojects: stats.forcedFull,
            aborted: stats.aborted,
          });
        } catch (error) {
          ctx.telemetry.setStatus({
            status: "error",
            error: { name: "Error", message: "metrics_drain_error" },
          });
          throw error;
        }
      },
    );
  }

  async #runDirtyDrain(): Promise<{ projected: number; forcedFull: number; aborted: boolean }> {
    // Consume each update only after SQLite acknowledges it. On failure the
    // next drain must still see this submission and the rest of the batch.
    for (const [subId, { source, threadId }] of this.#pendingSourceUpdates) {
      const updated = this.#store.updateRunSourceBySubmission(subId, source);
      if (!updated && threadId !== undefined && !this.#store.hasRunWithSource(subId, source)) {
        // Steered submission collapsed into an earlier bucket; force re-projection.
        this.#forceFullReproject.add(threadId);
        this.#pendingConversations.add(threadId);
      }
      this.#pendingSourceUpdates.delete(subId);
    }
    const batch = [...this.#pendingConversations];
    this.#pendingConversations.clear();
    let projected = 0;
    let forcedFull = 0;
    for (let i = 0; i < batch.length; i++) {
      const id = batch[i]!;
      if (this.#closed || this.#life.signal.aborted) {
        return { projected, forcedFull, aborted: true };
      }
      const forceFull = this.#forceFullReproject.delete(id);
      if (forceFull) forcedFull++;
      try {
        const high = await this.#projectConversation(id, { forceFull });
        if (high > this.#maxObservedWatermark) this.#maxObservedWatermark = high;
        projected++;
      } catch (error) {
        this.#hadProjectionError = true;
        if (forceFull) this.#forceFullReproject.add(id);
        for (let j = i; j < batch.length; j++) {
          this.#pendingConversations.add(batch[j]!);
        }
        throw error;
      }
    }
    this.#maybeAdvanceWatermark();
    return { projected, forcedFull, aborted: false };
  }

  #maybeAdvanceWatermark(): void {
    if (this.#backfillComplete && !this.#hadProjectionError &&
        this.#pendingConversations.size === 0 && this.#unsettledConversations.size === 0) {
      const current = this.#store.getMeta().backfillWatermark;
      if (this.#maxObservedWatermark > current) {
        this.#store.setBackfillWatermark(this.#maxObservedWatermark);
      }
    }
  }

  async #findLatestRunSubmission(conversationId: ConversationId, ctx: Context): Promise<SubmissionRecord | undefined> {
    if (!this.#storage) return undefined;
    let cursor: Cursor | undefined;
    for (;;) {
      const page = await this.#storage.scanSubmissions({ conversationId, order: "descending" }, 8, cursor, ctx);
      for (const sub of page.items) {
        if (sub.type === "input" || sub.type === "continue") return sub;
      }
      if (!page.next) return undefined;
      cursor = page.next;
    }
  }

  async #findLatestOwnEntryId(conversationId: ConversationId, ctx: Context): Promise<number> {
    if (!this.#storage) return 0;
    const page = await this.#storage.scanEntries({ conversationId, order: "descending" }, 1, undefined, ctx);
    const first = page.items[0];
    return first && first.conversationId === conversationId ? first.id : 0;
  }

  async #seedStateFromProgress(
    conversationId: ConversationId,
    prog: ConversationMetricsProgress,
    ctx: Context,
  ): Promise<ConvProjectionState | undefined> {
    if (!this.#storage || prog.hasUnsettledRun || prog.maxSubmissionId <= 0) return undefined;
    const sub = await this.#storage.submission(prog.maxSubmissionId as SubmissionId, ctx);
    if (!sub || sub.status !== "done" || sub.answer === undefined) return undefined;
    const lastModelRun = this.#store.getLatestModelRunForConversation(conversationId);
    return {
      settledSubmissionId: sub.id,
      settledEntryId: sub.answer,
      settledTurnIndex: prog.maxTurnIndex,
      lastModelRun,
    };
  }

  async #runBackfill(): Promise<void> {
    if (!this.#session || !this.#storage) return;
    this.#backfillComplete = false;
    const ctx = BACKGROUND_CONTEXT;

    const initialWatermark = this.#store.getMeta().backfillWatermark;
    const progress = this.#store.getConversationProgress();

    // Scan all conversations: project ownerless threads first, then owned subagents.
    const conversations: ConversationRecord[] = [];
    let cursor: Cursor | undefined;
    for (;;) {
      const page = await this.#storage.scanConversations({}, 64, cursor, ctx);
      conversations.push(...page.items);
      if (!page.next) break;
      cursor = page.next;
    }
    const ordered = [
      ...conversations.filter(c => !c.owner),
      ...conversations.filter(c => !!c.owner),
    ];

    const toProject: Array<{ conv: ConversationRecord; resumeFrom?: ConvProjectionState; forceFull?: boolean }> = [];
    const skippedById = new Map<ConversationId, ConversationRecord>();
    let maxWatermark = initialWatermark;

    for (const conv of ordered) {
      if (this.#closed || this.#life.signal.aborted) return;
      const latestSub = await this.#findLatestRunSubmission(conv.id, ctx);
      if (!latestSub) continue;

      const latestOwnEntryId = await this.#findLatestOwnEntryId(conv.id, ctx);
      if (latestSub.id > maxWatermark) maxWatermark = latestSub.id;
      if (latestOwnEntryId > maxWatermark) maxWatermark = latestOwnEntryId;

      const prog = progress.get(conv.id);
      const subSettled = latestSub.status === "done" || latestSub.status === "unanswered";
      let coversLatestSub = false;
      if (prog !== undefined && prog.maxSubmissionId > 0) {
        if (prog.maxSubmissionId >= latestSub.id) {
          coversLatestSub = true;
        } else if (latestSub.status === "done" && latestSub.answer !== undefined) {
          const prevSub = await this.#storage.submission(prog.maxSubmissionId as SubmissionId, ctx);
          if (prevSub?.status === "done" && prevSub.answer === latestSub.answer) {
            coversLatestSub = true;
          }
        }
      }

      const alreadyProjected = initialWatermark > 0 &&
        latestSub.id <= initialWatermark &&
        latestOwnEntryId <= initialWatermark &&
        subSettled &&
        prog !== undefined &&
        !prog.hasUnsettledRun &&
        coversLatestSub;

      if (alreadyProjected) {
        skippedById.set(conv.id, conv);
        if (!this.#convState.has(conv.id)) {
          const seeded = await this.#seedStateFromProgress(conv.id, prog, ctx);
          if (seeded) setBounded(this.#convState, conv.id, seeded, MAX_CONV_STATE);
        }
        continue;
      }

      let resumeFrom: ConvProjectionState | undefined;
      if (prog && !prog.hasUnsettledRun && prog.maxSubmissionId > 0) {
        resumeFrom = await this.#seedStateFromProgress(conv.id, prog, ctx);
      }
      toProject.push({ conv, resumeFrom });
    }

    if (toProject.length > 0) {
      // Scan session-scoped plan run logs only when at least one conversation needs projection.
      const extraReproject = new Set<ConversationId>();
      await this.#scanDocumentsOfKind({ kind: "session" }, "hush.plan-run-log", (_convId, value) => {
        for (const { subId, threadId } of this.#ingestPlanRunLog(value, false)) {
          if (threadId !== undefined && skippedById.has(threadId) &&
              !this.#store.updateRunSourceBySubmission(subId, "plan") &&
              !this.#store.hasRunWithSource(subId, "plan")) {
            extraReproject.add(threadId);
          }
        }
      }, ctx);
      for (const tid of extraReproject) {
        const conv = skippedById.get(tid);
        if (conv) toProject.push({ conv, forceFull: true });
      }

      for (const { conv, resumeFrom, forceFull: forced } of toProject) {
        if (this.#closed || this.#life.signal.aborted) return;
        const scope = { kind: "conversation" as const, conversationId: conv.id };
        await this.#scanDocumentsOfKind(scope, "hush.schedule", (convId, value) => {
          if (convId !== undefined) this.#ingestScheduleDoc(convId, value, false);
        }, ctx);
        const rewindCount = await this.#scanDocumentsOfKind(scope, "hush.rewind", (convId, value) => {
          if (convId !== undefined) this.#ingestRewindDoc(convId, value, false);
        }, ctx);
        const hadRewind = rewindCount > 0 || forced === true;
        if (resumeFrom && !hadRewind) {
          setBounded(this.#convState, conv.id, resumeFrom, MAX_CONV_STATE);
        } else {
          this.#convState.delete(conv.id);
        }
        const high = await this.#projectConversation(conv.id, { forBackfill: true, forceFull: hadRewind });
        if (high > maxWatermark) maxWatermark = high;
      }
    }

    this.#hadProjectionError = false;
    if (maxWatermark > this.#maxObservedWatermark) this.#maxObservedWatermark = maxWatermark;
    if (this.#unsettledConversations.size === 0 && maxWatermark > this.#store.getMeta().backfillWatermark) {
      this.#store.setBackfillWatermark(maxWatermark);
    }
    this.#backfillComplete = true;
  }

  async #scanDocumentsOfKind(
    scope: DocumentRecord["scope"],
    kind: string,
    onDoc: (conversationId: ConversationId | undefined, value: Record<string, unknown>) => void,
    ctx: Context,
  ): Promise<number> {
    if (!this.#storage) return 0;
    let count = 0;
    let cursor: Cursor | undefined;
    for (;;) {
      const page = await this.#storage.scanDocuments({ scope, at: "current", kind }, 64, cursor, ctx);
      for (const record of page.items) {
        const stored = await this.#storage.document(record.id, "current", ctx);
        if (!stored || !isObject(stored.value)) continue;
        count++;
        const convId = record.scope.kind === "conversation" ? record.scope.conversationId : undefined;
        onDoc(convId, stored.value);
      }
      if (!page.next) break;
      cursor = page.next;
    }
    return count;
  }

  async #scanOwnEntriesAfter(conversationId: ConversationId, afterEntryId: number, ctx: Context): Promise<EntryRecord[]> {
    if (!this.#storage) return [];
    const entries: EntryRecord[] = [];
    let cursor: Cursor | undefined;
    const query = afterEntryId > 0
      ? { conversationId, order: "ascending" as const, minEntryId: (afterEntryId + 1) as EntryId }
      : { conversationId, order: "ascending" as const };
    for (;;) {
      const page = await this.#storage.scanEntries(query, 128, cursor, ctx);
      for (const entry of page.items) {
        if (entry.conversationId === conversationId) entries.push(entry);
      }
      if (!page.next) break;
      cursor = page.next;
    }
    return entries;
  }

  async #scanRunSubmissionsAfter(conversationId: ConversationId, afterSubmissionId: number, ctx: Context): Promise<SubmissionRecord[]> {
    if (!this.#storage) return [];
    if (afterSubmissionId <= 0) {
      const submissions: SubmissionRecord[] = [];
      let cursor: Cursor | undefined;
      for (;;) {
        const page = await this.#storage.scanSubmissions({ conversationId, order: "ascending" }, 128, cursor, ctx);
        for (const sub of page.items) {
          if (sub.type === "input" || sub.type === "continue") submissions.push(sub);
        }
        if (!page.next) break;
        cursor = page.next;
      }
      return submissions;
    }
    const newestFirst: SubmissionRecord[] = [];
    let cursor: Cursor | undefined;
    let reached = false;
    for (;;) {
      const page = await this.#storage.scanSubmissions({ conversationId, order: "descending" }, 32, cursor, ctx);
      for (const sub of page.items) {
        if (sub.id <= afterSubmissionId) {
          reached = true;
          break;
        }
        if (sub.type === "input" || sub.type === "continue") newestFirst.push(sub);
      }
      if (reached || !page.next) break;
      cursor = page.next;
    }
    newestFirst.reverse();
    return newestFirst;
  }

  async #projectConversation(
    conversationId: ConversationId,
    options?: { forBackfill?: boolean; forceFull?: boolean },
  ): Promise<number> {
    if (!this.#session || !this.#storage) return 0;
    const ctx = BACKGROUND_CONTEXT;
    const existingState = options?.forceFull ? undefined : this.#convState.get(conversationId);
    const workspaceVersion = this.#workspaceVersion;
    let wsInfo = existingState?.wsInfo;
    if (!wsInfo) {
      const conv = await this.#storage.conversation(conversationId, ctx);
      if (!conv) return 0;
    }

    const afterSubId = existingState?.settledSubmissionId ?? 0;
    const afterEntryId = existingState?.settledEntryId ?? 0;
    const baseTurnIndex = existingState?.settledTurnIndex ?? 0;

    // Failed spans are attributed by task across the whole bucket. Never
    // discard that evidence by matching them against only the tail.
    const eligible = !options?.forBackfill && !options?.forceFull;
    const prefix = eligible && wsInfo && existingState?.active &&
      existingState.active.failureVersion === this.#failureVersion
      ? existingState.active : undefined;
    const [resolvedWsInfo, entries, rawSubmissions, live] = await Promise.all([
      wsInfo ? Promise.resolve(wsInfo) : this.#resolveConversationWorkspace(conversationId),
      this.#scanOwnEntriesAfter(conversationId, prefix?.through ?? afterEntryId, ctx),
      this.#scanRunSubmissionsAfter(conversationId, afterSubId, ctx),
      this.#session.snapshot(LiveDoc, conversationId, ctx),
    ]);
    wsInfo = resolvedWsInfo;

    // Filter steered submissions whose shared answer was already absorbed into the sealed prefix.
    const submissions = afterEntryId > 0
      ? rawSubmissions.filter(sub => !(sub.status === "done" && sub.answer !== undefined && sub.answer <= afterEntryId))
      : rawSubmissions;

    const only = submissions.length === 1 ? submissions[0] : undefined;
    const active = eligible && only?.type === "input" && only.status === "placed" &&
      workspaceVersion === this.#workspaceVersion ? only : undefined;
    if (prefix && (existingState?.active !== prefix || active?.id !== prefix.submission || active.entry !== prefix.start)) {
      // Steering, settlement or invalidation during the asynchronous reads:
      // discard the partial scan and obtain a consistent full set of inputs.
      existingState!.active = undefined;
      return this.#projectConversation(conversationId, options);
    }
    let nextPrefix = prefix;
    let maxWatermark = Math.max(afterSubId, prefix?.through ?? afterEntryId);
    for (const e of entries) if (e.id > maxWatermark) maxWatermark = e.id;
    for (const s of rawSubmissions) if (s.id > maxWatermark) maxWatermark = s.id;

    // Group submissions into logical runs (steered inputs sharing one `answer` collapse into one run).
    type RunBucket = {
      runId: string;
      primarySubmission: SubmissionRecord;
      submissionIds: number[];
      startEntryId: number | null;
      endEntryId: number | null;
      entries: EntryRecord[];
    };

    const buckets: RunBucket[] = [];
    for (const sub of submissions) {
      const prev = buckets.at(-1);
      if (prev && sub.status === "done" && prev.primarySubmission.status === "done" &&
          sub.answer !== undefined && prev.primarySubmission.answer === sub.answer) {
        prev.submissionIds.push(sub.id);
        continue;
      }
      const startEntryId = sub.type === "input" && sub.entry !== undefined ? sub.entry : null;
      const endEntryId = sub.status === "done" && sub.answer !== undefined ? sub.answer : null;
      buckets.push({
        runId: `sub:${sub.id}`,
        primarySubmission: sub,
        submissionIds: [sub.id],
        startEntryId,
        endEntryId,
        entries: [],
      });
    }

    // Assign each own entry to its owning run bucket by entry ID range in a single linear pass.
    let entryCursor = 0;
    for (let i = 0; i < buckets.length; i++) {
      const bucket = buckets[i]!;
      const prevEnd = i > 0 ? buckets[i - 1]!.endEntryId : (afterEntryId > 0 ? afterEntryId : null);
      const nextStart = i + 1 < buckets.length ? buckets[i + 1]!.startEntryId : null;
      const lower = bucket.startEntryId ?? (prevEnd !== null ? prevEnd + 1 : 0);
      const upper = bucket.endEntryId ?? (nextStart !== null ? nextStart - 1 : Number.MAX_SAFE_INTEGER);
      while (entryCursor < entries.length && entries[entryCursor]!.id < lower) entryCursor++;
      while (entryCursor < entries.length && entries[entryCursor]!.id <= upper) {
        bucket.entries.push(entries[entryCursor]!);
        entryCursor++;
      }
      if (bucket.startEntryId === null && bucket.entries.length > 0) {
        bucket.startEntryId = bucket.entries[0]!.id;
      }
      if (bucket.endEntryId === null && bucket.entries.length > 0) {
        bucket.endEntryId = bucket.entries.at(-1)!.id;
      }
    }

    if (prefix && buckets[0]!.endEntryId === null) buckets[0]!.endEntryId = prefix.through;
    const rewindCutoff = this.#rewindsByConv.get(conversationId);
    const callKind: CallKind = wsInfo.isSubagent ? "subagent" : "generation";
    const convFailures = this.#failedAttemptsByConv.get(conversationId) ?? [];
    const usedFailureGenIds = new Set<string>();

    let prevRun: ModelRunRef | undefined = existingState?.lastModelRun;
    let hasUnsettled = false;
    let sealedCount = 0;
    let nextSettledSubId = afterSubId;
    let nextSettledEntryId = afterEntryId;
    let nextSettledTurnIndex = baseTurnIndex;
    let nextSettledModelRun: ModelRunRef | undefined = existingState?.lastModelRun;
    let canSealMore = true;

    for (let i = 0; i < buckets.length; i++) {
      const bucket = buckets[i]!;
      const sub = bucket.primarySubmission;
      let {
        promptChars = 0, hasImages = false, userStartedAt, firstGenStartedAt, lastGenEndedAt,
        sumGenDurationMs = 0, contextTokensStart = null, provider = "", modelId = "", thinkingLevel = "off",
        turnRounds = 0, toolCalls = 0, toolErrors = 0, compactions = 0,
        inputTokens = 0, outputTokens = 0, cacheReadTokens = 0, cacheWriteTokens = 0,
        cacheWrite1hTokens = 0, reasoningTokens = 0, totalTokens = 0,
        costInputUsd = 0, costOutputUsd = 0, costCacheReadUsd = 0, costCacheWriteUsd = 0, costUsd = 0,
        costIsBilled = false,
      }: Partial<ActivePrefix> = prefix ?? {};
      let stable = true;
      let entryRetries = prefix?.entryRetries ?? 0;
      let entryRateLimitRetries = prefix?.entryRateLimitRetries ?? 0;
      let aborted = sub.status === "unanswered" && sub.reason === "aborted";
      const taskIds = new Set<number>();
      let lastAssistantIdx = -1;
      for (let idx = bucket.entries.length - 1; idx >= 0; idx--) {
        if (assistantFromEntry(bucket.entries[idx]!)) {
          lastAssistantIdx = idx;
          break;
        }
      }

      for (let entryIdx = 0; entryIdx < bucket.entries.length; entryIdx++) {
        const entry = bucket.entries[entryIdx]!;
        if (entry.byTaskId !== undefined) taskIds.add(entry.byTaskId);
        if (UserEntry.is(entry)) {
          const shape = userInputShape(entry.model);
          promptChars += shape.promptChars;
          if (shape.hasImages) hasImages = true;
          if (shape.timestamp !== undefined) {
            userStartedAt = userStartedAt === undefined ? shape.timestamp : Math.min(userStartedAt, shape.timestamp);
          }
          continue;
        }
        if (ToolResultEntry.is(entry)) {
          const tr = toolResultFromEntry(entry);
          if (tr) {
            toolCalls++;
            if (tr.isError) toolErrors++;
          }
          continue;
        }
        if (CompactionEntry.is(entry)) {
          compactions++;
          continue;
        }
        const assistant = assistantFromEntry(entry);
        if (!assistant) continue;
        const isErrorAttempt = assistant.stopReason === "error";
        if (!isErrorAttempt) turnRounds++;
        provider = assistant.provider || provider;
        modelId = assistant.model || modelId;
        const level = (assistant as AssistantMessage & { thinkingLevel?: string }).thinkingLevel;
        if (level) thinkingLevel = level;
        if (assistant.stopReason === "aborted") aborted = true;

        const usage = assistant.usage;
        const gInput = usage?.input ?? 0;
        const gOutput = usage?.output ?? 0;
        const gCacheRead = usage?.cacheRead ?? 0;
        const gCacheWrite = usage?.cacheWrite ?? 0;
        const gCacheWrite1h = usage?.cacheWrite1h ?? 0;
        const gReasoning = usage?.reasoning ?? 0;
        const gTotal = usage?.totalTokens ?? (gInput + gOutput + gCacheRead + gCacheWrite);
        const gCostInput = usage?.cost?.input ?? 0;
        const gCostOutput = usage?.cost?.output ?? 0;
        const gCostCacheRead = usage?.cost?.cacheRead ?? 0;
        const gCostCacheWrite = usage?.cost?.cacheWrite ?? 0;
        const gCostTotal = usage?.cost?.total ?? 0;
        const gCostBilled = (usage?.cost as { billed?: boolean } | undefined)?.billed === true;
        const gContext = usage && gTotal > 0 ? calculateContextTokens(usage) : null;
        if (contextTokensStart === null && gContext !== null) contextTokensStart = gContext;

        const saved = this.#entryTimings.get(entry.id);
        if (saved) saved.projectedIn = conversationId;
        const timing = saved?.request;
        // A trailing error can become a retry. Once a later assistant has
        // committed, its classification is stable along with its timing.
        if (!saved?.written || (isErrorAttempt && entryIdx === lastAssistantIdx) || aborted) stable = false;
        const gStartedAt = timing?.startedAt ?? entryTimestamp(entry) ?? userStartedAt ?? Date.now();
        const gDurationMs = timing?.durationMs ?? null;
        const gTtftMs = timing?.ttftMs ?? null;
        const gAttempt = timing?.attempt ?? 1;
        const gIsRateLimit = timing?.isRateLimitRetry || (isErrorAttempt && isRateLimitMessage(assistant.errorMessage));
        if (isErrorAttempt) {
          if (entryIdx < lastAssistantIdx || gAttempt > 1) entryRetries++;
          if (gIsRateLimit) entryRateLimitRetries++;
        }

        if (firstGenStartedAt === undefined || gStartedAt < firstGenStartedAt) firstGenStartedAt = gStartedAt;
        const gEnd = gDurationMs !== null ? Math.round(gStartedAt + gDurationMs) : (entryTimestamp(entry) ?? gStartedAt);
        if (lastGenEndedAt === undefined || gEnd > lastGenEndedAt) lastGenEndedAt = gEnd;
        if (gDurationMs !== null) sumGenDurationMs += gDurationMs;

        this.#store.upsertGeneration({
          generationId: `entry:${entry.id}`,
          runId: bucket.runId,
          conversationId,
          entryId: entry.id,
          workspaceKey: wsInfo.workspace.workspaceKey,
          callKind,
          provider,
          modelId,
          thinkingLevel,
          stopReason: assistant.stopReason ?? null,
          attempt: gAttempt,
          isRateLimitRetry: gIsRateLimit,
          startedAt: gStartedAt,
          ttftMs: gTtftMs,
          durationMs: gDurationMs,
          contextTokens: gContext,
          inputTokens: gInput,
          outputTokens: gOutput,
          cacheReadTokens: gCacheRead,
          cacheWriteTokens: gCacheWrite,
          cacheWrite1hTokens: gCacheWrite1h,
          reasoningTokens: gReasoning,
          totalTokens: gTotal,
          costInputUsd: gCostInput,
          costOutputUsd: gCostOutput,
          costCacheReadUsd: gCostCacheRead,
          costCacheWriteUsd: gCostCacheWrite,
          costUsd: gCostTotal,
          costIsBilled: gCostBilled,
        });

        inputTokens += gInput;
        outputTokens += gOutput;
        cacheReadTokens += gCacheRead;
        cacheWriteTokens += gCacheWrite;
        cacheWrite1hTokens += gCacheWrite1h;
        reasoningTokens += gReasoning;
        totalTokens += gTotal;
        costInputUsd += gCostInput;
        costOutputUsd += gCostOutput;
        costCacheReadUsd += gCostCacheRead;
        costCacheWriteUsd += gCostCacheWrite;
        costUsd += gCostTotal;
        if (gCostBilled) costIsBilled = true;
      }

      // Snapshot before mutable model fallbacks, source overrides and live
      // failure matching. Publish only after all writes below have succeeded.
      const through = bucket.entries.at(-1)?.id;
      if (active && stable && through !== undefined && (prefix || bucket.entries[0]?.id === active.entry)) {
        nextPrefix = {
          submission: active.id, start: active.entry, through, failureVersion: this.#failureVersion,
          promptChars, hasImages, userStartedAt, firstGenStartedAt, lastGenEndedAt,
          sumGenDurationMs, contextTokensStart, provider, modelId, thinkingLevel,
          turnRounds, toolCalls, toolErrors, compactions, entryRetries, entryRateLimitRetries,
          inputTokens, outputTokens, cacheReadTokens, cacheWriteTokens, cacheWrite1hTokens,
          reasoningTokens, totalTokens, costInputUsd, costOutputUsd, costCacheReadUsd,
          costCacheWriteUsd, costUsd, costIsBilled,
        };
      }

      // Include live.runFailure.taskId when this submission matches the latest failed run.
      if (live?.runFailure && bucket.submissionIds.some(id => live.runFailure!.inputs.includes(id as typeof live.runFailure.inputs[number]))) {
        taskIds.add(live.runFailure.taskId);
      }
      if (live?.run && bucket.submissionIds.some(id => live.run!.inputs.includes(id as typeof live.run.inputs[number]))) {
        taskIds.add(live.run.taskId);
      }

      // Count failed/retry attempts associated with this run's tasks (or time window when no entry committed).
      let retries = entryRetries;
      let rateLimitRetries = entryRateLimitRetries;
      const matchedFailures: FailedAttemptRecord[] = [];
      for (const taskId of taskIds) {
        for (const f of this.#failedAttemptsByTask.get(taskId) ?? []) {
          if (usedFailureGenIds.has(f.generationId)) continue;
          usedFailureGenIds.add(f.generationId);
          matchedFailures.push(f);
        }
      }
      const startedAt = userStartedAt ?? firstGenStartedAt ?? Date.now();
      const nextStartedAt = i + 1 < buckets.length ? (entryTimestamp(buckets[i + 1]!.entries[0] ?? ({} as EntryRecord)) ?? Number.MAX_SAFE_INTEGER) : Number.MAX_SAFE_INTEGER;
      if (matchedFailures.length === 0 && sub.status === "unanswered") {
        for (const f of convFailures) {
          if (usedFailureGenIds.has(f.generationId)) continue;
          if (f.startedAt >= startedAt - 1000 && f.startedAt <= nextStartedAt) {
            usedFailureGenIds.add(f.generationId);
            matchedFailures.push(f);
          }
        }
      }
      if (matchedFailures.length) nextPrefix = undefined;
      for (const f of matchedFailures) {
        retries++;
        if (f.isRateLimitRetry) rateLimitRetries++;
        const existingGen = this.#store.getGeneration(f.generationId);
        if (existingGen && existingGen.runId !== bucket.runId) {
          this.#store.upsertGeneration({ ...existingGen, runId: bucket.runId });
        }
        if (!provider && existingGen?.provider) provider = existingGen.provider;
        if (!modelId && existingGen?.modelId) modelId = existingGen.modelId;
        if (thinkingLevel === "off" && existingGen?.thinkingLevel) thinkingLevel = existingGen.thinkingLevel;
      }

      // Preserve any retries or model/source fields already recorded in SQLite when re-projecting.
      const existingRun = this.#store.getRun(bucket.runId);
      if (existingRun) {
        retries = Math.max(retries, existingRun.retries);
        rateLimitRetries = Math.max(rateLimitRetries, existingRun.rateLimitRetries);
        if (!provider && existingRun.provider) provider = existingRun.provider;
        if (!modelId && existingRun.modelId) modelId = existingRun.modelId;
        if (thinkingLevel === "off" && existingRun.thinkingLevel) thinkingLevel = existingRun.thinkingLevel;
      }

      const settlement: RunSettlement | null = sub.status === "done" || sub.status === "unanswered" ? sub.status : null;
      if (settlement === null) hasUnsettled = true;
      const failureReason = sub.status === "unanswered" ? sub.reason : null;
      const endedAt = settlement !== null ? (lastGenEndedAt ?? startedAt) : null;
      const durationMs = endedAt !== null
        ? Math.max(endedAt - startedAt, sumGenDurationMs)
        : null;

      let runSource: RunSource = wsInfo.isSubagent ? "subagent" : "user";
      if (!wsInfo.isSubagent) {
        let matchedOverride = false;
        for (const subId of bucket.submissionIds) {
          const override = this.#runSourceOverrides.get(subId);
          if (override) {
            runSource = override;
            matchedOverride = true;
            break;
          }
        }
        if (!matchedOverride && existingRun && existingRun.runSource !== "user" && existingRun.runSource !== "subagent") {
          runSource = existingRun.runSource;
        }
      }

      const rewound = rewindCutoff !== undefined && (
        (bucket.startEntryId !== null && bucket.startEntryId > rewindCutoff) ||
        (bucket.endEntryId !== null && bucket.endEntryId > rewindCutoff)
      );

      this.#store.upsertRun({
        runId: bucket.runId,
        conversationId,
        parentConversationId: wsInfo.parentConversationId,
        isSubagent: wsInfo.isSubagent,
        runSource,
        submissionId: sub.id,
        workspaceKey: wsInfo.workspace.workspaceKey,
        workspaceName: wsInfo.workspace.workspaceName,
        cwd: wsInfo.cwd,
        startedAt,
        endedAt,
        durationMs,
        provider,
        modelId,
        thinkingLevel,
        settlement,
        failureReason,
        turnRounds,
        toolCalls,
        toolErrors,
        retries,
        rateLimitRetries,
        compactions,
        turnIndex: baseTurnIndex + i + 1,
        contextTokensStart,
        promptChars,
        hasImages,
        prevProvider: prevRun?.provider ?? null,
        prevModelId: prevRun?.modelId ?? null,
        prevThinkingLevel: prevRun?.thinkingLevel ?? null,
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
        costIsBilled,
        aborted,
        rewound,
      });

      if (provider && modelId) {
        if (prevRun) {
          this.#store.recordNextTurnSwitch(prevRun.runId, { provider, modelId, thinkingLevel });
        }
        prevRun = { runId: bucket.runId, provider, modelId, thinkingLevel };
      }

      // Seal settled buckets that have a subsequent bucket (or all `done` buckets during backfill)
      // and only evict matched failure records when sealing so late retries never drop counts.
      const hasSuccessor = i < buckets.length - 1;
      const sealable = settlement !== null && (hasSuccessor || (options?.forBackfill === true && sub.status === "done"));
      if (canSealMore && sealable) {
        sealedCount++;
        const bucketMaxSub = bucket.submissionIds[bucket.submissionIds.length - 1] ?? sub.id;
        if (bucketMaxSub > nextSettledSubId) nextSettledSubId = bucketMaxSub;
        if (bucket.endEntryId !== null && bucket.endEntryId > nextSettledEntryId) {
          nextSettledEntryId = bucket.endEntryId;
        }
        nextSettledTurnIndex = baseTurnIndex + i + 1;
        nextSettledModelRun = prevRun;
        if (matchedFailures.length > 0) {
          this.#evictFailedAttempts(matchedFailures);
        }
        for (const subId of bucket.submissionIds) {
          this.#runSourceOverrides.delete(subId);
        }
      } else {
        canSealMore = false;
      }
    }

    if (hasUnsettled) {
      this.#unsettledConversations.add(conversationId);
      // A concurrent AgentDoc publication may have missed this child before
      // its ancestry was cached. Join that publication's pending drain so we
      // resolve the current root and remain discoverable on later changes.
      if (workspaceVersion !== this.#workspaceVersion) this.#pendingConversations.add(conversationId);
    } else {
      this.#unsettledConversations.delete(conversationId);
    }

    setBounded(this.#convState, conversationId, {
      settledSubmissionId: nextSettledSubId,
      settledEntryId: nextSettledEntryId,
      settledTurnIndex: nextSettledTurnIndex,
      lastModelRun: nextSettledModelRun,
      active: nextPrefix,
      wsInfo: workspaceVersion === this.#workspaceVersion ? wsInfo : undefined,
    }, MAX_CONV_STATE);

    // Avoid unused warning while documenting sealedCount advancement.
    void sealedCount;
    return maxWatermark;
  }
}
