import { randomUUID } from "node:crypto";
import { BACKGROUND_CONTEXT, type Context } from "@earendil-works/chord/context";
import type { AssistantMessage, Message } from "@earendil-works/pi-ai";
import { calculateContextTokens } from "@earendil-works/pi-ai/utils/estimate";
import {
  AgentDoc,
  AssistantEntry,
  CompactionEntry,
  LiveDoc,
  ToolResultEntry,
  UserEntry,
  type CommitChange,
  type ConversationId,
  type ConversationRecord,
  type Cursor,
  type DocumentRecord,
  type EntryRecord,
  type Harness,
  type Storage,
  type SubmissionRecord,
  type TaskId,
} from "@earendil-works/pi-durable";
import type {
  SpanAttributes,
  SpanOptions,
  SpanStatus,
  TelemetryCarrier,
  TelemetryContext,
  TelemetryPropagation,
  TelemetrySpan,
} from "@earendil-works/pi-telemetry";
import {
  resolveWorkspaceSnapshot,
  type CallKind,
  type MetricsStore,
  type RunSettlement,
  type RunSource,
  type WorkspaceSnapshot,
} from "./metrics-store.js";

const RATE_LIMIT_PATTERN = /\b429\b|\b529\b|rate[\s_-]?limit|too many requests|overloaded|quota exceeded|resource_exhausted/i;
const MAX_WORKSPACE_CACHE = 512;
const MAX_TIMING_CACHE = 2048;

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
  readonly #contextMeta = new WeakMap<TelemetryContext, SpanMeta>();
  readonly #propagation: TelemetryPropagation;
  readonly telemetry: TelemetryContext;

  readonly #entryTimings = new Map<number, AiRequestRecord>();
  readonly #failedAttemptsByTask = new Map<number, FailedAttemptRecord[]>();
  readonly #failedAttemptsByConv = new Map<number, FailedAttemptRecord[]>();
  readonly #workspaceCache = new Map<string, WorkspaceSnapshot>();
  readonly #runSourceOverrides = new Map<number, RunSource>();
  readonly #rewindsByConv = new Map<number, number[]>();
  readonly #pendingConversations = new Set<ConversationId>();

  #harness?: Harness;
  #storage?: Storage;
  #detachCommits?: () => void;
  #life = new AbortController();
  #queue: Promise<void> = Promise.resolve();
  #dirtyScheduled = false;
  #closed = false;

  constructor(options: MetricsCollectorOptions) {
    this.#store = options.store;
    this.#defaultCwd = options.defaultCwd;
    this.#onError = options.onError ?? (() => {});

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

  attach(harness: Harness, storage: Storage, options?: { runBackfill?: boolean }): void {
    this.#harness = harness;
    this.#storage = storage;
    this.#detachCommits?.();
    this.#detachCommits = harness.observeCommits({
      advance: ({ changes }) => {
        // Synchronous commit observer: enqueue IDs only, never perform SQLite or
        // filesystem I/O on Durable's commit line.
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

  flush(): Promise<void> {
    if (this.#pendingConversations.size > 0 && !this.#dirtyScheduled && !this.#closed) {
      this.#scheduleDirtyDrain();
    }
    return this.#queue;
  }

  async close(): Promise<void> {
    if (this.#closed) return;
    this.#closed = true;
    this.#detachCommits?.();
    this.#detachCommits = undefined;
    // Drain any already-queued writes before aborting and closing SQLite.
    await this.#queue.catch(() => {});
    this.#life.abort();
    try {
      this.#store.close();
    } catch (error) {
      this.#onError("metrics_close_failed", error);
    }
  }

  #makeContext(meta: SpanMeta, parentSpan?: ActiveSpanState): TelemetryContext {
    const ctx: TelemetryContext = {
      propagation: this.#propagation,
      startSpan: <T>(options: SpanOptions, callback: (span: TelemetrySpan) => T | Promise<T>): Promise<T> =>
        this.#startSpan(meta, parentSpan, options, callback),
    };
    this.#contextMeta.set(ctx, meta);
    return ctx;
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
    return span;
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
    if (this.#closed) return;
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
    if (this.#entryTimings.size >= MAX_TIMING_CACHE) {
      const oldest = this.#entryTimings.keys().next().value;
      if (oldest !== undefined) this.#entryTimings.delete(oldest);
    }
    this.#entryTimings.set(entryId, aiReq);
  }

  #recordFailedAttemptInMemory(record: FailedAttemptRecord): void {
    if (record.taskId !== undefined) {
      let list = this.#failedAttemptsByTask.get(record.taskId);
      if (!list) this.#failedAttemptsByTask.set(record.taskId, list = []);
      if (!list.some(item => item.generationId === record.generationId)) list.push(record);
    }
    let byConv = this.#failedAttemptsByConv.get(record.conversationId);
    if (!byConv) this.#failedAttemptsByConv.set(record.conversationId, byConv = []);
    if (!byConv.some(item => item.generationId === record.generationId)) byConv.push(record);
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
          this.#ingestPlanRunLog(c.value);
        } else if (kind === "hush.schedule" && c.conversationId !== undefined) {
          this.#ingestScheduleDoc(c.conversationId, c.value);
        } else if (kind === "hush.rewind" && c.conversationId !== undefined) {
          this.#ingestRewindDoc(c.conversationId, c.value);
        } else if ((kind === LiveDoc.definition.kind || kind === AgentDoc.definition.kind) && c.conversationId !== undefined) {
          this.#pendingConversations.add(c.conversationId);
        }
      }
    }
    if (this.#pendingConversations.size > 0) this.#scheduleDirtyDrain();
  }

  #ingestPlanRunLog(value: Record<string, unknown>): void {
    const runs = value.runs;
    if (!Array.isArray(runs)) return;
    for (const item of runs) {
      if (!isObject(item)) continue;
      const subId = parseIntString(asString(item.submissionId));
      const threadId = parseIntString(asString(item.threadId));
      if (subId !== undefined) this.#runSourceOverrides.set(subId, "plan");
      if (threadId !== undefined) this.#pendingConversations.add(threadId as ConversationId);
    }
  }

  #ingestScheduleDoc(conversationId: ConversationId, value: Record<string, unknown>): void {
    const row = isObject(value.row) ? value.row : undefined;
    const subId = parseIntString(asString(row?.submissionId));
    if (subId !== undefined) {
      this.#runSourceOverrides.set(subId, "schedule");
      this.#pendingConversations.add(conversationId);
    }
  }

  #ingestRewindDoc(conversationId: ConversationId, value: Record<string, unknown>): void {
    const result = isObject(value.result) ? value.result : undefined;
    if (result?.state !== "ready") return;
    const atEntryId = parseIntString(asString(result.atEntryId));
    if (atEntryId === undefined) return;
    let marks = this.#rewindsByConv.get(conversationId);
    if (!marks) this.#rewindsByConv.set(conversationId, marks = []);
    if (!marks.includes(atEntryId)) marks.push(atEntryId);
    this.#pendingConversations.add(conversationId);
  }

  #scheduleDirtyDrain(): void {
    if (this.#dirtyScheduled || this.#closed) return;
    this.#dirtyScheduled = true;
    queueMicrotask(() => {
      this.#dirtyScheduled = false;
      this.#enqueue(() => this.#drainDirtyConversations());
    });
  }

  #enqueue(work: () => Promise<void>): Promise<void> {
    const run = this.#queue.then(async () => {
      if (this.#closed) return;
      try {
        await work();
      } catch (error) {
        if (this.#life.signal.aborted || this.#closed) return;
        this.#onError("metrics_write_failed", error);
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

  async #resolveConversationWorkspace(conversationId: ConversationId): Promise<{
    workspace: WorkspaceSnapshot;
    cwd: string;
    isSubagent: boolean;
    parentConversationId: number | null;
  }> {
    if (!this.#harness || !this.#storage) {
      const ws = await this.#resolveWorkspace(this.#defaultCwd);
      return { workspace: ws, cwd: ws.cwd, isSubagent: false, parentConversationId: null };
    }
    const ctx = BACKGROUND_CONTEXT;
    const conv = await this.#storage.conversation(conversationId, ctx);
    const isSubagent = !!conv?.owner;
    const parentConversationId = conv?.owner?.conversationId ?? null;
    const ownAgent = await this.#harness.snapshot(AgentDoc, conversationId, ctx);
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
    const rootCwd = rootId === conversationId ? ownCwd : ((await this.#harness.snapshot(AgentDoc, rootId, ctx))?.cwd ?? ownCwd);
    const workspace = await this.#resolveWorkspace(rootCwd || ownCwd || this.#defaultCwd);
    return {
      workspace,
      cwd: ownCwd || workspace.cwd,
      isSubagent,
      parentConversationId,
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
    if (convId > 0) {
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
      this.#pendingConversations.add(convId);
      this.#scheduleDirtyDrain();
    }
  }

  async #drainDirtyConversations(): Promise<void> {
    if (!this.#harness || !this.#storage) return;
    const batch = [...this.#pendingConversations];
    this.#pendingConversations.clear();
    for (const id of batch) {
      if (this.#closed || this.#life.signal.aborted) return;
      await this.#projectConversation(id);
    }
  }

  async #runBackfill(): Promise<void> {
    if (!this.#harness || !this.#storage) return;
    const ctx = BACKGROUND_CONTEXT;

    // 1. Scan session-scoped plan run logs first so plan submissions are tagged.
    await this.#scanDocumentsOfKind({ kind: "session" }, "hush.plan-run-log", (_convId, value) => this.#ingestPlanRunLog(value), ctx);

    // 2. Scan all conversations: project ownerless threads first, then owned subagents.
    const conversations: ConversationRecord[] = [];
    let cursor: Cursor | undefined;
    for (;;) {
      const page = await this.#storage.scanConversations({}, 64, cursor, ctx);
      conversations.push(...page.items);
      if (!page.next) break;
      cursor = page.next;
    }
    const ownerless = conversations.filter(c => !c.owner);
    const owned = conversations.filter(c => !!c.owner);
    let maxWatermark = this.#store.getMeta().backfillWatermark;
    for (const conv of [...ownerless, ...owned]) {
      if (this.#closed || this.#life.signal.aborted) return;
      const scope = { kind: "conversation" as const, conversationId: conv.id };
      await this.#scanDocumentsOfKind(scope, "hush.schedule", (convId, value) => {
        if (convId !== undefined) this.#ingestScheduleDoc(convId, value);
      }, ctx);
      await this.#scanDocumentsOfKind(scope, "hush.rewind", (convId, value) => {
        if (convId !== undefined) this.#ingestRewindDoc(convId, value);
      }, ctx);
      const high = await this.#projectConversation(conv.id);
      if (high > maxWatermark) maxWatermark = high;
    }
    if (maxWatermark > this.#store.getMeta().backfillWatermark) {
      this.#store.setBackfillWatermark(maxWatermark);
    }
  }

  async #scanDocumentsOfKind(
    scope: DocumentRecord["scope"],
    kind: string,
    onDoc: (conversationId: ConversationId | undefined, value: Record<string, unknown>) => void,
    ctx: Context,
  ): Promise<void> {
    if (!this.#storage) return;
    let cursor: Cursor | undefined;
    for (;;) {
      const page = await this.#storage.scanDocuments({ scope, at: "current", kind }, 64, cursor, ctx);
      for (const record of page.items) {
        const stored = await this.#storage.document(record.id, "current", ctx);
        if (!stored || !isObject(stored.value)) continue;
        const convId = record.scope.kind === "conversation" ? record.scope.conversationId : undefined;
        onDoc(convId, stored.value);
      }
      if (!page.next) break;
      cursor = page.next;
    }
  }

  async #scanOwnEntries(conversationId: ConversationId, ctx: Context): Promise<EntryRecord[]> {
    if (!this.#storage) return [];
    const entries: EntryRecord[] = [];
    let cursor: Cursor | undefined;
    for (;;) {
      const page = await this.#storage.scanEntries({ conversationId, order: "ascending" }, 128, cursor, ctx);
      for (const entry of page.items) {
        if (entry.conversationId === conversationId) entries.push(entry);
      }
      if (!page.next) break;
      cursor = page.next;
    }
    return entries;
  }

  async #scanRunSubmissions(conversationId: ConversationId, ctx: Context): Promise<SubmissionRecord[]> {
    if (!this.#storage) return [];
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

  async #projectConversation(conversationId: ConversationId): Promise<number> {
    if (!this.#harness || !this.#storage) return 0;
    const ctx = BACKGROUND_CONTEXT;
    const conv = await this.#storage.conversation(conversationId, ctx);
    if (!conv) return 0;

    const [wsInfo, entries, submissions, live] = await Promise.all([
      this.#resolveConversationWorkspace(conversationId),
      this.#scanOwnEntries(conversationId, ctx),
      this.#scanRunSubmissions(conversationId, ctx),
      this.#harness.snapshot(LiveDoc, conversationId, ctx),
    ]);

    let maxWatermark = 0;
    for (const e of entries) if (e.id > maxWatermark) maxWatermark = e.id;
    for (const s of submissions) if (s.id > maxWatermark) maxWatermark = s.id;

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

    // Assign each own entry to its owning run bucket by entry ID range.
    const assignedEntryIds = new Set<number>();
    for (let i = 0; i < buckets.length; i++) {
      const bucket = buckets[i]!;
      const prevEnd = i > 0 ? buckets[i - 1]!.endEntryId : null;
      const nextStart = i + 1 < buckets.length ? buckets[i + 1]!.startEntryId : null;
      const lower = bucket.startEntryId ?? (prevEnd !== null ? prevEnd + 1 : 0);
      const upper = bucket.endEntryId ?? (nextStart !== null ? nextStart - 1 : Number.MAX_SAFE_INTEGER);
      for (const entry of entries) {
        if (assignedEntryIds.has(entry.id)) continue;
        if (entry.id >= lower && entry.id <= upper) {
          bucket.entries.push(entry);
          assignedEntryIds.add(entry.id);
        }
      }
      if (bucket.startEntryId === null && bucket.entries.length > 0) {
        bucket.startEntryId = bucket.entries[0]!.id;
      }
      if (bucket.endEntryId === null && bucket.entries.length > 0) {
        bucket.endEntryId = bucket.entries.at(-1)!.id;
      }
    }

    const rewindCutoffs = this.#rewindsByConv.get(conversationId) ?? [];
    const callKind: CallKind = wsInfo.isSubagent ? "subagent" : "generation";
    const convFailures = this.#failedAttemptsByConv.get(conversationId) ?? [];
    const usedFailureGenIds = new Set<string>();

    let prevRun: { runId: string; provider: string; modelId: string; thinkingLevel: string } | undefined;

    for (let i = 0; i < buckets.length; i++) {
      const bucket = buckets[i]!;
      const sub = bucket.primarySubmission;
      let promptChars = 0;
      let hasImages = false;
      let userStartedAt: number | undefined;
      let firstGenStartedAt: number | undefined;
      let lastGenEndedAt: number | undefined;
      let sumGenDurationMs = 0;
      let contextTokensStart: number | null = null;
      let provider = "";
      let modelId = "";
      let thinkingLevel = "off";
      let turnRounds = 0;
      let toolCalls = 0;
      let toolErrors = 0;
      let compactions = 0;
      let entryRetries = 0;
      let entryRateLimitRetries = 0;
      let inputTokens = 0, outputTokens = 0, cacheReadTokens = 0, cacheWriteTokens = 0;
      let cacheWrite1hTokens = 0, reasoningTokens = 0, totalTokens = 0;
      let costInputUsd = 0, costOutputUsd = 0, costCacheReadUsd = 0, costCacheWriteUsd = 0, costUsd = 0;
      let costIsBilled = false;
      let aborted = sub.status === "unanswered" && sub.reason === "aborted";
      const taskIds = new Set<number>();
      const assistantEntryIndices = bucket.entries.reduce<number[]>((acc, e, idx) => {
        if (assistantFromEntry(e)) acc.push(idx);
        return acc;
      }, []);
      const lastAssistantIdx = assistantEntryIndices.at(-1) ?? -1;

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

        const timing = this.#entryTimings.get(entry.id);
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

      // Preserve any retries already recorded in SQLite (e.g., across restarts) when re-projecting.
      const existingRun = this.#store.getRun(bucket.runId);
      if (existingRun) {
        retries = Math.max(retries, existingRun.retries);
        rateLimitRetries = Math.max(rateLimitRetries, existingRun.rateLimitRetries);
      }

      const settlement: RunSettlement | null = sub.status === "done" || sub.status === "unanswered" ? sub.status : null;
      const failureReason = sub.status === "unanswered" ? sub.reason : null;
      const endedAt = settlement !== null ? (lastGenEndedAt ?? startedAt) : null;
      const durationMs = endedAt !== null
        ? Math.max(endedAt - startedAt, sumGenDurationMs)
        : null;

      let runSource: RunSource = wsInfo.isSubagent ? "subagent" : "user";
      if (!wsInfo.isSubagent) {
        for (const subId of bucket.submissionIds) {
          const override = this.#runSourceOverrides.get(subId);
          if (override) {
            runSource = override;
            break;
          }
        }
      }

      const rewound = rewindCutoffs.some(atEntryId =>
        (bucket.startEntryId !== null && bucket.startEntryId > atEntryId) ||
        (bucket.endEntryId !== null && bucket.endEntryId > atEntryId));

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
        turnIndex: i + 1,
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
    }

    return maxWatermark;
  }
}
