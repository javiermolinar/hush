import { createHash, randomUUID } from "node:crypto";
import type { Socket } from "node:net";
import { BACKGROUND_CONTEXT, withAbortSignal, type Context } from "@earendil-works/chord/context";
import {
  AgentDoc, InboxDoc, LiveDoc, defineDoc, type ConversationId, type EntryId, type Harness, type SubmissionId, type SubmissionRecord,
} from "@earendil-works/pi-durable";
import {
  DurableAdapter, projectPublicEntry, projectView, requestError, type StructuralView,
} from "./durable.js";
import type { StoreIdentity } from "./store-identity.js";
import type { ManagedThreadRow, ThreadDirectoryHost } from "./thread-directory.js";
import { encode, object, WireError, type Params } from "./wire.js";

const MAX_BACKLOG = 16 * 1024 * 1024 + 1024;
const MAX_ACP_PENDING = 32;
const MAX_JOURNAL_PENDING = 64;
const MAX_JOURNAL_SETTLED = 32;
const MAX_HISTORY_PAGE = 100;
const subagentMergeInput = "Your subagents finished, and their results are in the previous message. Continue the task with them.";

type Json = Record<string, unknown>;
type AcpError = Error & { rpcCode?: number; safeMessage?: string };
type Entry = Awaited<ReturnType<DurableAdapter["historyPage"]>>["entries"][number];

type JournalRequest = {
  id: string;
  requestKey: string;
  fingerprint: string;
  submissionId?: number;
  entryId?: number;
  state: "pending" | "done" | "unanswered";
  answerEntryId?: number;
  reason?: string;
  cancelRequested?: boolean;
};
type AcpJournal = { requests: JournalRequest[] };

// Per-conversation ACP ownership survives a disposable stdio connection and a
// backend restart. Forks do not inherit another conversation's prompt ownership.
export const AcpJournalDoc = defineDoc<AcpJournal>({
  kind: "hush.acp.prompts", version: 1, scope: "conversation", history: "latest", fork: "initial",
  initial: () => ({ requests: [] }), checkpointWhen: () => true,
});

function failure(message: string, rpcCode = -32603): AcpError {
  return Object.assign(new Error(message), { rpcCode, safeMessage: message });
}
function publicError(error: unknown): AcpError {
  if (object(error) && typeof error.rpcCode === "number" && typeof error.safeMessage === "string")
    return error as unknown as AcpError;
  const wire = requestError(error);
  switch (wire.code) {
    case "busy": return failure("The thread cannot accept steering at this boundary", -32000);
    case "not_found": return failure("Unknown Hush session", -32001);
    case "invalid_cursor": return failure("Invalid or expired cursor", -32602);
    case "invalid_request": return failure(wire.message || "Hush rejected the request", -32602);
    case "limit": return failure("Hush resource limit exceeded", -32000);
    default: return failure("Hush ACP backend request failed");
  }
}

type AdmissionToken = { thread: ConversationId; submission: number };

// Durable 1.10 has no conditional compare-and-abort. Every production input
// admission passes this check inside its Durable commit. Once cancellation
// starts, later inputs fail closed; inputs admitted before it are visible in
// the cancellation proof's inbox read. Follow-ups cannot join the active run.
export class AcpAdmissionControl {
  readonly #placed = new Map<number, AdmissionToken>();

  check(thread: ConversationId, operation: string) {
    if (operation === "input" && this.#placed.has(Number(thread))) throw new WireError("busy");
  }

  begin(thread: ConversationId, submission: number): AdmissionToken | undefined {
    if (this.#placed.has(Number(thread))) return undefined;
    const token = { thread, submission };
    this.#placed.set(Number(thread), token);
    return token;
  }

  end(token: AdmissionToken) {
    if (this.#placed.get(Number(token.thread)) === token) this.#placed.delete(Number(token.thread));
  }
}

export interface AcpHost {
  readonly admission: AcpAdmissionControl;
  readonly directory: ThreadDirectoryHost;
  readonly identity: StoreIdentity;
  canonicalDirectory(path: string): Promise<string>;
  readonly onWarn?: (code: "acp_mcp_ignored") => void;
}

type PromptRuntime = {
  request: JournalRequest;
  thread: ConversationId;
  text?: string;
  done: Promise<SubmissionRecord | undefined>;
  settle(value: SubmissionRecord | undefined): void;
  fail(error: unknown): void;
  admitted: Promise<number>;
  admit(value: number): void;
  admissionFailed(error: unknown): void;
  settled: boolean;
  cancelRequested: boolean;
  cancelConfirmed: boolean;
  cancelWork?: Promise<void>;
  mixedNoticeSent: boolean;
};

function runtime(thread: ConversationId, request: JournalRequest, text?: string): PromptRuntime {
  let settle!: (value: SubmissionRecord | undefined) => void, fail!: (error: unknown) => void;
  let admit!: (value: number) => void, admissionFailed!: (error: unknown) => void;
  const done = new Promise<SubmissionRecord | undefined>((resolve, reject) => { settle = resolve; fail = reject; });
  // Admission and settlement failures are also observed by the prompt waiter.
  done.catch(() => {});
  const admitted = new Promise<number>((resolve, reject) => { admit = resolve; admissionFailed = reject; });
  admitted.catch(() => {});
  return { thread, request, text, done, settle, fail, admitted, admit, admissionFailed,
    settled: false, cancelRequested: !!request.cancelRequested, cancelConfirmed: false, mixedNoticeSent: false };
}

function terminal(row: SubmissionRecord) { return row.status === "done" || row.status === "unanswered"; }
function numericID(value: string | undefined) { return value === undefined ? undefined : Number(value); }

export class AcpService {
  readonly #life = new AbortController();
  readonly #ctx: Context;
  readonly #runtimes = new Map<string, PromptRuntime>();
  readonly #cancelTokens = new Set<AdmissionToken>();

  constructor(readonly harness: Harness, readonly adapter: DurableAdapter, readonly host: AcpHost) {
    this.#ctx = withAbortSignal(this.#life.signal, BACKGROUND_CONTEXT);
  }

  close() {
    this.#life.abort();
    for (const token of this.#cancelTokens) this.host.admission.end(token);
    this.#cancelTokens.clear();
  }

  sessionID(thread: ConversationId) {
    return "hush_" + Buffer.from(`${this.host.identity.storeId}:${this.host.identity.generation}:${thread}`).toString("base64url");
  }

  #thread(sessionID: string): ConversationId {
    if (!sessionID.startsWith("hush_") || sessionID.length > 192) throw failure("Unknown Hush session", -32001);
    let value: string;
    try { value = Buffer.from(sessionID.slice(5), "base64url").toString("utf8"); } catch { throw failure("Unknown Hush session", -32001); }
    const parts = value.split(":");
    const id = Number(parts[2]);
    if (parts.length !== 3 || parts[0] !== this.host.identity.storeId || parts[1] !== this.host.identity.generation ||
        !Number.isSafeInteger(id) || id <= 0 || String(id) !== parts[2] || this.sessionID(id as ConversationId) !== sessionID)
      throw failure("Unknown Hush session", -32001);
    return id as ConversationId;
  }

  async #cwd(path: string) {
    if (!path || !path.startsWith("/") || path.includes("\0") || [...path].length > 4096)
      throw failure("cwd must be an absolute existing directory", -32602);
    try { return await this.host.canonicalDirectory(path); }
    catch { throw failure("cwd must be an absolute existing directory", -32602); }
  }

  async #rowCwd(row: ManagedThreadRow) {
    const path = row.checkout.cwd;
    if (!path) return undefined;
    try { return await this.#cwd(path); } catch { return undefined; }
  }

  async list(params: Json, signal: AbortSignal) {
    const filter = params.cwd === undefined ? "" : await this.#cwd(stringParam(params.cwd, "cwd"));
    const nativeCursor = params.cursor === undefined ? "" : this.#decodeCursor(stringParam(params.cursor, "cursor"), filter);
    const page = await this.host.directory.list({ limit: MAX_HISTORY_PAGE, ...(nativeCursor && { cursor: nativeCursor }) }, signal, 2);
    if (page.indexing) throw failure("Hush is still indexing threads; retry shortly", -32000);
    const sessions: Json[] = [];
    for (const row of page.threads as ManagedThreadRow[]) {
      // Empty threads have no chat to replay. Omit them from discovery but
      // keep them attachable by session ID.
      if (row.lastMessageMs === undefined) continue;
      const cwd = await this.#rowCwd(row);
      if (!cwd || filter && cwd !== filter) continue;
      const item: Json = { sessionId: this.sessionID(Number(row.id) as ConversationId), cwd };
      if (row.title) item.title = row.title;
      item.updatedAt = new Date(row.lastMessageMs).toISOString();
      sessions.push(item);
    }
    return { sessions, ...(page.nextCursor ? { nextCursor: this.#encodeCursor(page.nextCursor, filter) } : {}) };
  }

  #encodeCursor(native: string, filter: string): string {
    const body = Buffer.from(JSON.stringify({ n: native, f: createHash("sha256").update(filter).digest("base64url") })).toString("base64url");
    if (body.length > 1024) throw failure("Cursor too large");
    return body;
  }

  #decodeCursor(value: string, filter: string): string {
    const digest = createHash("sha256").update(filter).digest("base64url");
    try {
      const parsed: unknown = JSON.parse(Buffer.from(value, "base64url").toString("utf8"));
      if (!object(parsed) || typeof parsed.n !== "string" || !parsed.n || parsed.f !== digest) throw new Error();
      return parsed.n;
    } catch { throw failure("Invalid cursor", -32602); }
  }

  async create(params: Json, signal: AbortSignal) {
    const cwd = await this.#cwd(stringParam(params.cwd, "cwd"));
    this.#mcp(params);
    const management = this.host.directory.management;
    if (!management) throw failure("Thread creation is unavailable");
    const row = await management.create({ cwd }, signal);
    if (row.archived || await this.#rowCwd(row) !== cwd) throw failure("Hush did not create the requested thread");
    return { sessionId: this.sessionID(Number(row.id) as ConversationId) };
  }

  #mcp(params: Json) {
    if (Array.isArray(params.mcpServers) && params.mcpServers.length) this.host.onWarn?.("acp_mcp_ignored");
  }

  async resolve(sessionID: string, cwd: string, signal: AbortSignal) {
    const thread = this.#thread(sessionID);
    const requested = await this.#cwd(cwd);
    const record = await this.harness.commit(async tx => {
      const row = await tx.conversation(thread);
      if (!row || row.owner) throw new WireError("not_found");
      return { row, cwd: (await tx.doc(AgentDoc, thread)).cwd };
    }, withAbortSignal(signal, BACKGROUND_CONTEXT));
    if (!record.cwd || await this.#cwd(record.cwd) !== requested) throw failure("Thread working directory does not match cwd", -32001);
    return { thread, cwd: requested };
  }

  async replay(thread: ConversationId, range: Params["history"]["range"], ctx: Context) {
    return this.adapter.historyPage(String(thread), range, MAX_HISTORY_PAGE, ctx);
  }

  async attach(thread: ConversationId, observer: Parameters<DurableAdapter["observe"]>[1], ctx: Context) {
    return this.adapter.observe({ threadId: String(thread) }, observer, ctx);
  }

  async #journal(thread: ConversationId) {
    return (await this.harness.snapshot(AcpJournalDoc, thread, this.#ctx)) ?? { requests: [] };
  }

  async #save(request: JournalRequest, thread: ConversationId) {
    await this.harness.commit(async tx => {
      const doc = await tx.doc(AcpJournalDoc, thread);
      const clean = Object.fromEntries(Object.entries(request).filter(([, value]) => value !== undefined)) as unknown as JournalRequest;
      const index = doc.requests.findIndex(row => row.id === request.id);
      if (index >= 0) doc.requests[index] = clean;
      else doc.requests.push(clean);
      // Pending requests are never evicted. Keep a bounded terminal tail.
      const pending = doc.requests.filter(row => row.state === "pending");
      const settled = doc.requests.filter(row => row.state !== "pending").slice(-MAX_JOURNAL_SETTLED);
      doc.requests = [...pending, ...settled];
    }, this.#ctx);
  }

  async restore(thread: ConversationId) {
    const journal = await this.#journal(thread);
    for (const request of journal.requests) {
      if (request.state === "pending") void this.#restore(request, thread).catch(() => {});
    }
  }

  async #restore(request: JournalRequest, thread: ConversationId) {
    const existing = this.#runtimes.get(request.id);
    if (existing) return existing;
    const run = runtime(thread, request);
    this.#runtimes.set(request.id, run);
    try {
      const found = await this.harness.commit(tx => tx.submissionByRequest(thread, request.requestKey), this.#ctx);
      if (!found) {
        // The durable intent was committed before admission. On a fresh backend
        // absence proves admission never happened; never replay it automatically.
        request.state = "unanswered"; request.reason = "interrupted";
        run.settled = true;
        await this.#save(request, thread);
        run.admissionFailed(failure("Prompt was interrupted before admission"));
        run.settle(undefined);
        this.#runtimes.delete(request.id);
        return run;
      }
      run.request.submissionId = Number(found.id);
      run.admit(Number(found.id));
      if (run.cancelRequested) void this.cancel(run, () => {});
      await this.#watch(run);
    } catch (error) {
      run.admissionFailed(error); run.settled = true; run.fail(publicError(error));
      this.#runtimes.delete(request.id);
    }
    return run;
  }

  async prompt(thread: ConversationId, text: string, onIntent?: (run: PromptRuntime) => void) {
    const request: JournalRequest = {
      id: randomUUID(), requestKey: "acp:" + randomUUID(), fingerprint: createHash("sha256").update(text).digest("hex"), state: "pending",
    };
    const run = runtime(thread, request, text);
    this.#runtimes.set(request.id, run);
    try {
      await this.harness.commit(async tx => {
        const doc = await tx.doc(AcpJournalDoc, thread);
        if (doc.requests.filter(row => row.state === "pending").length >= MAX_JOURNAL_PENDING) throw new WireError("limit");
        doc.requests.push({ ...request });
      }, this.#ctx);
    } catch (error) {
      this.#runtimes.delete(request.id); run.settled = true; run.fail(error); throw publicError(error);
    }
    onIntent?.(run);
    void this.#admit(run);
    return run;
  }

  async #admit(run: PromptRuntime) {
    try {
      const receipt = await this.adapter.submitText(String(run.thread), run.text!, run.request.requestKey, this.#ctx);
      const id = Number(receipt.submissionId);
      if (!Number.isSafeInteger(id) || id <= 0) throw new WireError("internal");
      run.request.submissionId = id;
      run.admit(id);
      // Once Durable admits, the exact receipt is authoritative even if a
      // later journal checkpoint fails. Keep watching instead of losing it.
      await this.#save(run.request, run.thread).catch(() => {});
      await this.#watch(run);
    } catch (error) {
      // Reconcile an uncertain admission by its immutable key before recording
      // failure. A found receipt still wins and is never submitted again.
      try {
        const found = await this.harness.commit(tx => tx.submissionByRequest(run.thread, run.request.requestKey), this.#ctx);
        if (found) {
          const id = Number(found.id);
          run.request.submissionId = id;
          run.admit(id);
          await this.#watch(run);
          return;
        }
        run.request.state = "unanswered"; run.request.reason = "admission_failed";
        await this.#save(run.request, run.thread).catch(() => {});
      } catch { /* A later load can reconcile the still-pending journal entry. */ }
      run.admissionFailed(error);
      run.settled = true;
      run.fail(publicError(error));
      this.#runtimes.delete(run.request.id);
    }
  }

  async #watch(run: PromptRuntime) {
    const id = run.request.submissionId!;
    try {
      const sub = await this.harness.submission(id as SubmissionId, this.#ctx);
      if (!sub) throw new WireError("not_found");
      let row = await sub.status(this.#ctx);
      if (row?.conversationId !== run.thread || row.type !== "input") throw new WireError("not_found");
      run.request.entryId = numericID(row.entry?.toString());
      if (!terminal(row)) row = await sub.wait(this.#ctx);
      run.request.entryId = numericID(row.entry?.toString());
      run.request.state = row.status === "done" ? "done" : "unanswered";
      run.request.answerEntryId = numericID(row.answer?.toString());
      run.request.reason = row.status === "unanswered" ? row.reason : undefined;
      run.settled = true;
      await this.#save(run.request, run.thread).catch(() => {});
      run.settle(row);
    } catch (error) { run.fail(publicError(error)); }
    finally { if (this.#runtimes.get(run.request.id) === run) this.#runtimes.delete(run.request.id); }
  }

  async resolveEntryIDs(thread: ConversationId, requests: readonly JournalRequest[]) {
    if (!requests.length) return;
    await this.harness.commit(async tx => {
      for (const request of requests) {
        const row = request.submissionId ? await tx.submission(request.submissionId as SubmissionId)
          : await tx.submissionByRequest(thread, request.requestKey);
        if (row?.entry !== undefined) request.entryId = Number(row.entry);
      }
    }, this.#ctx);
  }

  async cancel(run: PromptRuntime, notice: () => void) {
    if (run.cancelWork) return run.cancelWork;
    run.cancelRequested = true; run.request.cancelRequested = true;
    run.cancelWork = (async () => {
      await this.#save(run.request, run.thread);
      let id: number;
      try { id = await run.admitted; } catch { return; }
      const sub = await this.harness.submission(id as SubmissionId, this.#ctx);
      const before = await sub?.status(this.#ctx);
      if (!before || before.conversationId !== run.thread || before.type !== "input" || terminal(before)) return;
      if (before.status === "queued") {
        const outcome = await this.harness.abortSubmission(id as SubmissionId, this.#ctx, run.thread);
        if (outcome === "aborted") { run.cancelConfirmed = true; return; }
        if (outcome === "settled" || outcome === "not_found") return;
      }
      // Hold the admission barrier across every proof/handoff/abort attempt.
      // Any admission that won before the barrier is visible in this inbox.
      const token = this.host.admission.begin(run.thread, id);
      if (!token) {
        if (!run.mixedNoticeSent) { run.mixedNoticeSent = true; notice(); }
        return;
      }
      this.#cancelTokens.add(token);
      try {
        for (let attempts = 0; attempts < 16 && !this.#life.signal.aborted; attempts++) {
          const proof = await this.harness.commit(async tx => {
            const conversation = await tx.conversation(run.thread);
            if (!conversation || conversation.owner) throw new WireError("not_found");
            const live = await tx.doc(LiveDoc, run.thread);
            const inbox = await tx.doc(InboxDoc, run.thread);
            return { taskId: live.run?.taskId, inputs: live.run ? [...live.run.inputs] : [],
              otherSteers: inbox.items.filter(item => item.mode === "steer" && Number(item.id) !== id).length };
          }, this.#ctx);
          if (!proof.taskId) { await delay(5, this.#life.signal); continue; }
          if (proof.inputs.length !== 1 || Number(proof.inputs[0]) !== id || proof.otherSteers !== 0) {
            if (!run.mixedNoticeSent) { run.mixedNoticeSent = true; notice(); }
            return; // Never abort a shared run on behalf of one client.
          }
          const outcome = await this.harness.abortTask(proof.taskId, this.#ctx);
          await this.harness.waitForTask(proof.taskId, this.#ctx).catch(() => undefined);
          const after = await sub?.status(this.#ctx);
          if (after?.status === "unanswered" && after.reason === "aborted") { run.cancelConfirmed = true; return; }
          if (after && terminal(after)) return;
          if (outcome === "terminal") await delay(5, this.#life.signal);
        }
      } finally {
        this.#cancelTokens.delete(token);
        this.host.admission.end(token);
      }
    })().catch(error => { run.cancelWork = undefined; throw error; })
      .finally(() => { if (!run.cancelConfirmed) run.cancelWork = undefined; });
    run.cancelWork.catch(() => {});
    return run.cancelWork;
  }

  async cancelOwned(runs: readonly PromptRuntime[], notice: () => void) {
    const owned = [...new Set(runs)];
    let shouldNotice = false;
    // Withdrawing one queued input can make another placed input sole. Retry
    // after the whole batch instead of letting insertion order decide.
    for (let round = 0; round <= owned.length; round++) {
      for (const run of owned) {
        if (!run.settled && !run.cancelConfirmed) await this.cancel(run, () => { shouldNotice = true; });
      }
      if (owned.every(run => run.settled || run.cancelConfirmed)) return;
    }
    if (shouldNotice) notice();
  }

  async answer(thread: ConversationId, entry: EntryId, ctx: Context) {
    const conv = await this.harness.conversation(thread, ctx);
    const page = await conv?.entries({ minEntryId: entry, maxEntryId: entry }, 1, undefined, ctx);
    if (!page || page.items[0]?.id !== entry) throw new WireError("not_found");
    const projected = projectPublicEntry(page.items[0]!);
    const message = projected.messages.findLast(message => message.role === "assistant");
    return message && "stopReason" in message ? message.stopReason : undefined;
  }
}

function stringParam(value: unknown, name: string) {
  if (typeof value !== "string") throw failure(`${name} must be a string`, -32602);
  return value;
}

function delay(ms: number, signal: AbortSignal) {
  return new Promise<void>((resolve, reject) => {
    const timer = setTimeout(resolve, ms);
    signal.addEventListener("abort", () => { clearTimeout(timer); reject(signal.reason); }, { once: true });
  });
}

class AcpView {
  readonly initial: StructuralView;
  readonly #observation: { detach(): void };
  #latest?: StructuralView;
  #scheduled = false;
  #syncing = false;
  #writeChain: Promise<void> = Promise.resolve();
  #live = false;
  #closed = false;
  #anchor?: string;
  #ready: Promise<void> = Promise.resolve();
  #suppressed = new Map<string, JournalRequest>();

  private constructor(readonly service: AcpService, readonly connection: AcpConnection, readonly thread: ConversationId,
      readonly sessionID: string, observation: { value: StructuralView; detach(): void }) {
    this.initial = observation.value;
    this.#observation = observation;
  }

  static async attach(service: AcpService, connection: AcpConnection, thread: ConversationId, sessionID: string, ctx: Context) {
    let view: AcpView;
    const observation = await service.attach(thread, {
      advance: call => {
        if (!view || call.kind !== "value" || view.closed) return;
        view.#latest = call.value;
        view.#schedule();
      },
      end: () => view?.close(),
    }, ctx);
    view = new AcpView(service, connection, thread, sessionID, observation);
    return view;
  }

  get replaying() { return !this.#live && !this.#closed; }
  get closed() { return this.#closed; }

  suppress(run: PromptRuntime) { this.#suppressed.set(run.request.id, run.request); }
  unsuppress(run: PromptRuntime) { this.#suppressed.delete(run.request.id); }

  live() {
    this.#anchor = projectView(this.initial).window.lastEntryId ?? undefined;
    this.#live = true;
    this.#schedule();
  }

  replay(ctx: Context) {
    this.#ready = this.#atom(async () => {
      const upper = projectView(this.initial).window.lastEntryId ?? undefined;
      if (upper) await this.#range(undefined, upper, ctx, true);
      this.#anchor = upper;
      this.#live = true;
      await this.connection.drain(this);
      this.#schedule();
    });
    return this.#ready;
  }

  #atom(task: () => Promise<void>): Promise<void> {
    const next = this.#writeChain.then(task, task);
    this.#writeChain = next.catch(() => {});
    return next;
  }

  #schedule() {
    if (!this.#live || this.#closed || this.#scheduled || this.#syncing || !this.#latest) return;
    this.#scheduled = true;
    setImmediate(() => {
      this.#scheduled = false;
      void this.#atom(() => this.#sync()).catch(() => this.close());
    });
  }

  async #sync() {
    if (this.#syncing || this.#closed) return;
    this.#syncing = true;
    try {
      while (this.#latest && this.#live && !this.#closed) {
        const next = this.#latest;
        this.#latest = undefined;
        const upper = projectView(next).window.lastEntryId ?? undefined;
        if (upper && upper !== this.#anchor) {
          await this.#range(this.#anchor, upper, this.connection.context, false);
          this.#anchor = upper;
        }
        await this.connection.drain(this);
      }
    } finally {
      this.#syncing = false;
      if (this.#latest) this.#schedule();
    }
  }

  async catchup(answer: string | undefined) {
    await this.#ready;
    if (this.#closed) return;
    return this.#atom(async () => {
      await this.#sync();
      if (answer && (!this.#anchor || Number(this.#anchor) < Number(answer))) {
        await this.#range(this.#anchor, answer, this.connection.context, false);
        this.#anchor = answer;
      }
      await this.connection.drain(this);
    });
  }

  async #range(lower: string | undefined, upper: string, ctx: Context, replay: boolean) {
    if (this.#closed) throw failure("ACP view was replaced");
    if (!replay) await this.service.resolveEntryIDs(this.thread, [...this.#suppressed.values()]);
    let range: Params["history"]["range"] = { kind: "after", afterEntryId: lower ?? null, throughEntryId: upper };
    for (let pages = 0; pages < 1_000_000; pages++) {
      const page = await this.service.replay(this.thread, range, ctx);
      for (const entry of page.entries) {
        if (this.#closed) throw failure("ACP view was replaced");
        if (lower && Number(entry.id) <= Number(lower)) continue;
        await this.#entry(entry, replay);
      }
      await this.connection.drain(this);
      if (!page.nextCursor) return;
      range = { kind: "cursor", cursor: page.nextCursor };
    }
    throw new WireError("limit");
  }

  async #entry(entry: Entry, replay: boolean) {
    if (this.#closed) throw failure("ACP view was replaced");
    if (entry.kind !== "pi.user" && entry.kind !== "pi.assistant") return;
    for (const message of entry.messages) {
      if (message.role !== "user" && message.role !== "assistant") continue;
      const text = message.blocks.filter(block => block.type === "text").map(block => block.text).join("");
      if (!text || message.role === "user" && entry.kind === "pi.user" && entry.messages.length === 1 && text === subagentMergeInput) continue;
      if (!replay && message.role === "user") {
        const own = [...this.#suppressed.values()].find(request => request.entryId === Number(entry.id));
        if (own) { this.#suppressed.delete(own.id); continue; }
      }
      await this.connection.update(this.sessionID, {
        sessionUpdate: message.role === "user" ? "user_message_chunk" : "agent_message_chunk",
        content: { type: "text", text },
      }, this);
    }
  }

  close() {
    if (this.#closed) return;
    this.#closed = true;
    this.#latest = undefined;
    this.#observation.detach();
  }
}

type PendingPrompt = { run?: PromptRuntime; cancelRequested: boolean };

export class AcpConnection {
  readonly #life = new AbortController();
  readonly context: Context;
  readonly #views = new Map<string, AcpView>();
  readonly #known = new Map<string, { thread: ConversationId; cwd: string }>();
  readonly #loading = new Set<string>();
  readonly #pending = new Map<string, Set<PendingPrompt>>();
  #initialized = false;
  #pendingCount = 0;
  #notices = false;

  constructor(readonly service: AcpService, readonly socket: Socket) {
    this.context = service.adapter.context(this.#life.signal);
    socket.once("close", () => this.close());
  }

  close() {
    if (this.#life.signal.aborted) return;
    this.#life.abort();
    for (const view of this.#views.values()) view.close();
    this.#views.clear();
  }

  #write(value: object) {
    if (!this.socket.writable || this.socket.destroyed) return false;
    try {
      const data = encode(value);
      if (this.socket.writableLength + Buffer.byteLength(data) <= MAX_BACKLOG) {
        this.socket.write(data);
        return true;
      }
    } catch {
      // Even an error reply can fail to encode. Never retry it on this connection.
    }
    this.socket.destroy();
    return false;
  }

  async drain(source?: AcpView) {
    if (source && (source.closed || this.#views.get(source.sessionID) !== source)) throw failure("ACP view was replaced");
    while (this.socket.writableNeedDrain && !this.socket.destroyed && !this.#life.signal.aborted) {
      await new Promise<void>(resolve => {
        const done = () => { cleanup(); resolve(); };
        const cleanup = () => {
          this.socket.off("drain", done); this.socket.off("close", done);
          this.#life.signal.removeEventListener("abort", done);
        };
        this.socket.once("drain", done); this.socket.once("close", done);
        this.#life.signal.addEventListener("abort", done, { once: true });
      });
    }
  }

  update(sessionID: string, update: Json, source?: AcpView) {
    if (source && (source.closed || this.#views.get(sessionID) !== source)) throw failure("ACP view was replaced");
    if (!this.#write({ jsonrpc: "2.0", method: "session/update", params: { sessionId: sessionID, update } }))
      throw failure("ACP connection closed");
  }

  notice(sessionID: string, title: string, description: string) {
    if (this.#notices) this.update(sessionID, { sessionUpdate: "notice", severity: "warning", title, description });
  }

  parseError() {
    this.#write({ jsonrpc: "2.0", id: null, error: { code: -32700, message: "Parse error" } });
  }

  accept(raw: unknown) {
    if (!object(raw) || raw.jsonrpc !== "2.0") { this.socket.destroy(); return; }
    const hasID = typeof raw.id === "string" || typeof raw.id === "number" && Number.isFinite(raw.id);
    if (typeof raw.method !== "string") return; // A response or unsupported notification.
    if (Object.hasOwn(raw, "id") && !hasID) { this.#reply(null, undefined, failure("Invalid request", -32600)); return; }
    if (Object.hasOwn(raw, "params") && !object(raw.params)) { this.#reply(hasID ? raw.id : null, undefined, failure("Invalid params", -32602)); return; }
    if (!hasID) {
      if (raw.method === "session/cancel" && object(raw.params)) void this.#cancel(raw.params).catch(() => {});
      return;
    }
    if (this.#pendingCount >= MAX_ACP_PENDING) {
      this.#reply(raw.id, undefined, failure("Too many pending ACP requests", -32000)); return;
    }
    this.#pendingCount++;
    void this.#call(raw.method, object(raw.params) ? raw.params : {}).then(result => {
      this.#reply(raw.id, result);
    }).catch(error => {
      const publicFailure = publicError(error);
      this.#reply(raw.id, undefined, publicFailure);
    }).finally(() => { this.#pendingCount--; });
  }

  #reply(id: unknown, result?: unknown, error?: AcpError) {
    if (this.socket.destroyed) return;
    if (error) this.#write({ jsonrpc: "2.0", id, error: { code: error.rpcCode ?? -32603, message: error.safeMessage ?? "Hush ACP request failed" } });
    else this.#write({ jsonrpc: "2.0", id, result });
  }

  async #call(method: string, params: Json): Promise<unknown> {
    if (method === "initialize") {
      if (this.#initialized) throw failure("Already initialized", -32600);
      if (typeof params.protocolVersion !== "number" || !Number.isInteger(params.protocolVersion) || params.protocolVersion < 1)
        throw failure("Unsupported ACP version", -32602);
      const capabilities = object(params.clientCapabilities) ? params.clientCapabilities : {};
      this.#notices = object(capabilities.session) && object(capabilities.session.notices);
      this.#initialized = true;
      return { protocolVersion: 1, agentInfo: { name: "hush", title: "Hush" }, authMethods: [],
        agentCapabilities: { loadSession: true, sessionCapabilities: { list: {} } } };
    }
    if (!this.#initialized) throw failure("Initialize first", -32600);
    switch (method) {
      case "session/list": return this.service.list(params, this.#life.signal);
      case "session/new": {
        const result = await this.service.create(params, this.#life.signal);
        const resolved = await this.service.resolve(result.sessionId, stringParam(params.cwd, "cwd"), this.#life.signal);
        this.#known.set(result.sessionId, resolved);
        return result;
      }
      case "session/load": return this.#load(params);
      case "session/prompt": return this.#prompt(params);
      default: throw failure("Method not found", -32601);
    }
  }

  async #load(params: Json) {
    const sessionID = stringParam(params.sessionId, "sessionId");
    if (this.#loading.has(sessionID)) throw failure("A session replay is already in progress", -32000);
    this.#loading.add(sessionID);
    try {
    const resolved = await this.service.resolve(sessionID, stringParam(params.cwd, "cwd"), this.#life.signal);
    if (Array.isArray(params.mcpServers) && params.mcpServers.length) {
      this.service.host.onWarn?.("acp_mcp_ignored");
      this.notice(sessionID, "MCP servers ignored", "Client-supplied MCP servers are not supported; continuing with Hush tools");
    }
    const previous = this.#views.get(sessionID);
    if (previous?.replaying) throw failure("A session replay is already in progress", -32000);
    previous?.close();
    const view = await AcpView.attach(this.service, this, resolved.thread, sessionID, this.context);
    this.#views.set(sessionID, view);
    this.#known.set(sessionID, resolved);
    await this.service.restore(resolved.thread);
    await view.replay(this.context);
    return {};
    } finally { this.#loading.delete(sessionID); }
  }

  async #view(sessionID: string) {
    const known = this.#known.get(sessionID);
    if (!known) throw failure("Create or load the session first", -32001);
    let view = this.#views.get(sessionID);
    if (!view || view.closed) {
      view = await AcpView.attach(this.service, this, known.thread, sessionID, this.context);
      this.#views.set(sessionID, view);
      view.live();
    }
    return view;
  }

  async #prompt(params: Json) {
    const sessionID = stringParam(params.sessionId, "sessionId");
    const text = promptText(params.prompt);
    const operation: PendingPrompt = { cancelRequested: false };
    let pending = this.#pending.get(sessionID);
    if (!pending) this.#pending.set(sessionID, pending = new Set());
    pending.add(operation); // Before the first await: cancel cannot miss it.
    let view: AcpView | undefined, run: PromptRuntime | undefined;
    const notice = () => this.notice(sessionID, "Shared turn not cancelled",
      "This turn also contains Hush or other client input; it cannot be cancelled selectively");
    try {
      view = await this.#view(sessionID);
      if (operation.cancelRequested) return { stopReason: "cancelled" };
      const known = this.#known.get(sessionID)!;
      run = await this.service.prompt(known.thread, text, current => {
        operation.run = current;
        view!.suppress(current);
        if (operation.cancelRequested) void this.service.cancelOwned([current], notice).catch(() => {});
      });
      const row = await abortable(run.done, this.#life.signal);
      // Use the current view if this session was reloaded while the prompt ran.
      // catchup is fenced by immutable entry IDs, not an adapter-side run queue.
      await this.#views.get(sessionID)?.catchup(row?.answer?.toString());
      if (!row) throw failure("Prompt was interrupted before admission; retry manually", -32000);
      if (row.type !== "input") throw failure("Hush returned an invalid submission receipt");
      if (row.status === "unanswered") {
        if (row.reason === "aborted" && run.cancelConfirmed) return { stopReason: "cancelled" };
        if (row.reason === "turn_limit") return { stopReason: "max_turn_requests" };
        throw failure(`Hush prompt ended unanswered (${row.reason})`, -32000);
      }
      if (row.answer === undefined) throw failure("Hush returned an incomplete submission receipt");
      const stop = await this.service.answer(run.thread, row.answer, this.context);
      if (stop === "length") return { stopReason: "max_tokens" };
      if (stop === "error" || stop === "aborted") throw failure("Hush model request did not complete", -32000);
      return { stopReason: "end_turn" };
    } finally { pending.delete(operation); if (run) view?.unsuppress(run); }
  }

  async #cancel(params: Json) {
    const sessionID = stringParam(params.sessionId, "sessionId");
    const pending = this.#pending.get(sessionID);
    if (!pending) return;
    const runs: PromptRuntime[] = [];
    for (const operation of pending) {
      operation.cancelRequested = true;
      if (operation.run) runs.push(operation.run);
    }
    await this.service.cancelOwned(runs, () => this.notice(sessionID, "Shared turn not cancelled",
      "This turn also contains Hush or other client input; it cannot be cancelled selectively"));
  }
}

function promptText(value: unknown) {
  if (!Array.isArray(value) || value.length === 0 || value.length > 256) throw failure("Invalid prompt content", -32602);
  const parts: string[] = [];
  let bytes = 0;
  for (const item of value) {
    if (!object(item) || typeof item.type !== "string") throw failure("Invalid prompt content", -32602);
    let text: string;
    if (item.type === "text") {
      if (typeof item.text !== "string") throw failure("Invalid prompt text", -32602);
      text = item.text;
    } else if (item.type === "resource_link") {
      if (typeof item.uri !== "string" || typeof item.name !== "string" || !item.uri || !item.name ||
          item.uri.length > 4096 || item.name.length > 1024) throw failure("Invalid resource link", -32602);
      text = `Resource reference: ${item.name} (${item.uri})`;
    } else throw failure(`Unsupported prompt content: ${item.type}`, -32602);
    bytes += Buffer.byteLength(text);
    if (bytes > 128 * 1024) throw failure("Prompt exceeds Hush's text limit", -32602);
    parts.push(text);
  }
  const text = parts.join("\n");
  if (!text.trim()) throw failure("Prompt must not be empty", -32602);
  return text;
}

function abortable<T>(promise: Promise<T>, signal: AbortSignal): Promise<T> {
  if (signal.aborted) return Promise.reject(signal.reason);
  return new Promise<T>((resolve, reject) => {
    const abort = () => reject(signal.reason);
    signal.addEventListener("abort", abort, { once: true });
    promise.then(resolve, reject).finally(() => signal.removeEventListener("abort", abort));
  });
}
