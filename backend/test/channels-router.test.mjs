import assert from "node:assert/strict";
import { chmod, mkdir, mkdtemp, realpath, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { BACKGROUND_CONTEXT, withAbortSignal } from "@earendil-works/chord/context";
import { createModels, fauxAssistantMessage, fauxProvider, fauxToolCall } from "@earendil-works/pi-ai";
import { createRegistry, defineExtension, defineTool, Harness, LiveDoc, MemoryStorage } from "@earendil-works/pi-durable";
import { openNodeSqliteStorage } from "@earendil-works/pi-durable/storage/sqlite/node";
import { isPathExcluded, readChannelsConfig } from "../../dist/backend/src/channels/config.js";
import { ChannelRouter } from "../../dist/backend/src/channels/router.js";
import { ChannelLinkDoc, ThreadBindingDoc } from "../../dist/backend/src/channels/state.js";
import { PermanentChannelError } from "../../dist/backend/src/channels/types.js";
import { WireError } from "../../dist/server/src/wire.js";
import { modelToolOffer } from "../../dist/backend/src/model-tools.js";
import { LocalEnvironment } from "../../dist/backend/src/resources.js";
import { Subagents } from "../../dist/backend/src/subagents.js";
import { ToolPolicy } from "../../dist/backend/src/tool-policy.js";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";
import { projectView } from "../../dist/server/src/durable.js";
import { subagentMergeInput } from "../../dist/server/src/subagents.js";

const textOf = value => {
  const content = typeof value === "string" ? value : value?.content;
  return typeof content === "string" ? content : (content ?? []).flatMap(b => b.type === "text" ? [b.text] : []).join("");
};

const merged = messages => {
  const users = messages.filter(m => m.role === "user");
  return users.at(-1) && textOf(users.at(-1)) === subagentMergeInput ? textOf(users.at(-2)) : undefined;
};

async function waitFor(fn, label, timeoutMs = 8_000) {
  for (const deadline = Date.now() + timeoutMs; Date.now() < deadline; await delay(15)) {
    const out = await fn();
    if (out) return out;
  }
  assert.fail(`timed out waiting for: ${label}`);
}

class FakeAdapter {
  platform = "slack";
  capabilities = { canProvisionContainer: true, canEditMessages: true, canReact: true, maxTextChars: 3900 };
  onEvent;
  started = false;
  stopped = false;
  containers = [];
  inspected = new Map();
  roots = [];
  handles = [];
  failCompleteCount = 0;
  completeError;
  shared = false;
  #seq = 0;

  async start(onEvent) {
    this.started = true;
    this.onEvent = onEvent;
  }

  async stop() {
    this.stopped = true;
  }

  async authorizeContainer() {
    if (this.shared) throw new PermanentChannelError("slack_shared_channel_refused");
  }

  async ensureContainer(input) {
    const id = `C${++this.#seq}`;
    const row = { containerId: id, name: input.name.toLowerCase(), created: true };
    this.containers.push({ ...input, ...row });
    return row;
  }

  async inspectContainer(containerId) {
    return this.inspected.get(containerId) ?? { exists: true, archived: false, shared: false, name: "repo" };
  }

  async postRoot(containerId, text) {
    const ts = `1700000000.${++this.#seq}`;
    this.roots.push({ containerId, text, threadId: ts, messageId: ts });
    return { threadId: ts, messageId: ts };
  }

  async openResponse(target) {
    const log = { target, acks: [], activities: [], previews: [], completeAttempts: 0, completed: [], failed: [] };
    this.handles.push(log);
    return {
      ack: async state => { log.acks.push(state); },
      setActivity: async status => { log.activities.push(status); },
      updatePreview: async text => { log.previews.push(text); },
      complete: async final => {
        log.completeAttempts++;
        if (this.failCompleteCount > 0) {
          this.failCompleteCount--;
          throw this.completeError ?? new Error("transient_slack_500");
        }
        log.completed.push(final);
      },
      fail: async (reason, recoverable) => { log.failed.push({ reason, recoverable }); },
    };
  }

  emit(event) {
    return this.onEvent(event);
  }
}

async function setupFixture(t, answer, {
  grantTrust = true,
  channelsMap,
  sqlitePath,
  withSubagents = false,
  fauxFlag = false,
  extraTools = [],
  checkAdmission,
  requireModel,
  worktrees,
  deliveryRetryBaseMs,
  deliveryRetryMaxMs,
} = {}) {
  const dir = await realpath(await mkdtemp("/tmp/hush-channels-router-"));
  const repo = join(dir, "repo");
  const agentDir = join(dir, ".hush");
  await mkdir(repo, { recursive: true });
  await mkdir(agentDir, { mode: 0o700 });
  const trust = new WorkspaceTrust(agentDir);
  if (grantTrust) await trust.change(repo, "grant", t.signal);

  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  let h;
  const policy = new ToolPolicy(() => h, trust, v => v ?? repo, [agentDir]);
  const promptExt = {
    name: "hush-standalone-prompt",
    hooks: [modelToolOffer(() => h, policy)],
  };
  const coding = extraTools.length ? defineExtension({ name: "fixture-coding", tools: extraTools }) : { name: "fixture-coding" };
  const registry = createRegistry();
  registry.install(promptExt);
  registry.install(coding);

  let subagents;
  let stopSubagentWatch;
  const baseExts = [promptExt, coding];
  if (withSubagents) {
    subagents = new Subagents(() => h, trust, policy, promptExt, coding);
    registry.install(subagents.extension);
    baseExts.push(subagents.extension);
  }

  const faux = fauxProvider();
  const models = createModels();
  models.setProvider(faux.provider);
  faux.setResponses(Array(64).fill(answer));

  const storage = sqlitePath ? await openNodeSqliteStorage(sqlitePath) : new MemoryStorage();
  h = await Harness.open(storage, {
    models,
    registry,
    env: ({ cwd }) => new LocalEnvironment(cwd ?? repo),
    settings: { compaction: { enabled: false }, retry: { enabled: false } },
  }, ctx);
  if (subagents) stopSubagentWatch = subagents.watchFailures();

  const defaults = async cwd => ({
    extensions: baseExts,
    tools: null,
    cwd: cwd ?? repo,
    model: { provider: "faux", modelId: "faux-1" },
    thinkingLevel: "off",
    compaction: { enabled: false },
  });

  const host = {
    defaults,
    ...(checkAdmission ? { checkAdmission } : {}),
    async checkMutation(conv, c) {
      if ((await h.commit(tx => tx.conversation(conv.id), c))?.owner) {
        const err = new Error("not_found");
        throw err;
      }
    },
    async prepare({ cwd, text }, c) {
      await trust.require(cwd ?? repo, c.abortSignal);
      return { text, agent: { extensions: baseExts, tools: null } };
    },
    requireModel: requireModel ?? (async () => {}),
  };

  const config = {
    enabled: true,
    excludePaths: [],
    backfill: { enabled: false, maxWorkspaces: 10, maxThreadsPerWorkspace: 5, maxAgeDays: 14, mode: "summary" },
    slack: {
      enabled: true,
      botToken: "xoxb-test",
      appToken: "xapp-test",
      ownerUserId: "UOWNER",
      allowedUserIds: ["UOWNER"],
      private: true,
      channels: channelsMap ?? { CBOUND: repo },
    },
  };

  const adapter = new FakeAdapter();
  const router = new ChannelRouter({
    harness: h,
    storage,
    host,
    trust,
    resolveDirectory: cwd => cwd ?? repo,
    config,
    adapters: [adapter],
    ...(worktrees ? { worktrees } : {}),
    ...(deliveryRetryBaseMs !== undefined ? { deliveryRetryBaseMs } : {}),
    ...(deliveryRetryMaxMs !== undefined ? { deliveryRetryMaxMs } : {}),
    faux: fauxFlag,
  });

  t.after(async () => {
    await router.stop();
    stopSubagentWatch?.();
    await h.close(ctx);
    await rm(dir, { recursive: true, force: true });
  });

  return { dir, repo, agentDir, trust, ctx, h, storage, host, config, adapter, router, faux, models, registry, baseExts };
}

test("readChannelsConfig enforces mode 0600 and parses Slack defaults", async t => {
  const dir = await realpath(await mkdtemp("/tmp/hush-channels-cfg-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const path = join(dir, "channels.json");

  await writeFile(path, JSON.stringify({
    slack: { botToken: "xoxb-1", appToken: "xapp-1", ownerUserId: "U1" },
  }), { mode: 0o644 });
  await chmod(path, 0o644);
  await assert.rejects(() => readChannelsConfig(dir));

  await chmod(path, 0o600);
  const cfg = await readChannelsConfig(dir);
  assert.equal(cfg.enabled, true);
  assert.equal(cfg.slack.private, true);
  assert.deepEqual(cfg.slack.allowedUserIds, ["U1"]);
  assert.equal(cfg.backfill.enabled, false);
});

test("new thread, follow-up, TUI wire projection, and fork isolation", { timeout: 20_000 }, async t => {
  const seenSystem = [];
  const f = await setupFixture(t, async ({ messages }) => {
    const sys = messages.findLast(m => m.role === "system");
    if (sys?.sections?.hushChannel) seenSystem.push(sys.sections.hushChannel);
    const last = messages.findLast(m => m.role === "user");
    return fauxAssistantMessage(`Echo: ${textOf(last)}`);
  });
  await f.router.start();

  await f.adapter.emit({
    kind: "message",
    eventId: "e1",
    requestId: "slack:T1:CBOUND:100.1",
    platform: "slack",
    containerId: "CBOUND",
    messageId: "100.1",
    author: { id: "UOWNER" },
    text: "hello hush",
    attachments: [],
    timestampMs: Date.now(),
  });

  await waitFor(() => f.adapter.handles[0]?.completed.length === 1, "first reply");
  assert.equal(f.adapter.handles[0].completed[0].text, "Echo: hello hush");
  assert.deepEqual(f.adapter.handles[0].acks, ["started"]);
  assert.equal(seenSystem.length, 0, "no channel prompt injected");

  // Follow-up in same Slack thread continues the exact same Hush thread.
  await f.adapter.emit({
    kind: "message",
    eventId: "e2",
    requestId: "slack:T1:CBOUND:100.2",
    platform: "slack",
    containerId: "CBOUND",
    threadId: "100.1",
    messageId: "100.2",
    author: { id: "UOWNER" },
    text: "second turn",
    attachments: [],
    timestampMs: Date.now(),
  });

  await waitFor(() => f.adapter.handles[1]?.completed.length === 1, "follow-up reply");
  assert.equal(f.adapter.handles[1].completed[0].text, "Echo: second turn");

  // Verify binding, TUI wire projection safety, and fork isolation (fork: "initial").
  const tb = await f.h.snapshot(ThreadBindingDoc, "slack:CBOUND:100.1", f.ctx);
  assert.ok(tb?.binding?.hushThreadId);
  const tid = tb.binding.hushThreadId;
  const conv = await f.h.conversation(tid, f.ctx);
  const obs = await f.h.observeConversation(tid, { advance() {}, end() {} }, f.ctx, { min: 50, max: 100 });
  const projected = projectView(obs.value);
  obs.detach();
  assert.ok(projected.window.entries.length >= 4);

  const lastEntry = projected.window.entries.at(-1);
  const forked = await conv.fork(Number(lastEntry.id), { ownership: { kind: "ownerless" } }, f.ctx);
  const forkedLink = await f.h.snapshot(ChannelLinkDoc, forked.id, f.ctx);
  assert.equal(forkedLink?.binding, undefined, "fork must not inherit parent Slack binding");
});

test("steer dedupe coalesces into one answerEntryId, shares one ResponseHandle, and posts exactly once", { timeout: 20_000 }, async t => {
  const toolStarted = Promise.withResolvers();
  const toolGate = Promise.withResolvers();
  t.after(() => toolGate.resolve());

  const pauseTool = defineTool({
    name: "pause_tool",
    description: "Wait on a test gate",
    parameters: { type: "object", properties: {} },
    execute: async () => {
      toolStarted.resolve();
      await toolGate.promise;
      return { output: [{ type: "text", text: "tool done" }] };
    },
  });

  const f = await setupFixture(t, async ({ messages }) => {
    const last = messages.findLast(m => m.role !== "system");
    if (textOf(last) === "part one") {
      return fauxAssistantMessage([fauxToolCall("pause_tool", {}, { id: "p1" })], { stopReason: "toolUse" });
    }
    const users = messages.filter(m => m.role === "user").map(textOf);
    return fauxAssistantMessage(`Combined: ${users.join(" + ")}`);
  }, { extraTools: [pauseTool] });
  await f.router.start();

  // M1 starts a run that enters pause_tool.
  await f.adapter.emit({
    kind: "message",
    eventId: "s1",
    requestId: "slack:T1:CBOUND:200.1",
    platform: "slack",
    containerId: "CBOUND",
    messageId: "200.1",
    author: { id: "UOWNER" },
    text: "part one",
    attachments: [],
    timestampMs: Date.now(),
  });
  await toolStarted.promise;

  // M2 steers while pause_tool is running -> Durable places M2 into the exact same run after tool round.
  await f.adapter.emit({
    kind: "message",
    eventId: "s2",
    requestId: "slack:T1:CBOUND:200.2",
    platform: "slack",
    containerId: "CBOUND",
    threadId: "200.1",
    messageId: "200.2",
    author: { id: "UOWNER" },
    text: "part two",
    attachments: [],
    timestampMs: Date.now(),
  });
  assert.equal(f.adapter.handles.length, 1, "steer must reuse the single active ResponseHandle");
  assert.deepEqual(f.adapter.handles[0].acks, ["started", "steered"]);

  toolGate.resolve();
  await waitFor(() => f.adapter.handles[0].completed.length === 1, "steered completion");
  await delay(100);

  const tb = await f.h.snapshot(ThreadBindingDoc, "slack:CBOUND:200.1", f.ctx);
  const tid = tb.binding.hushThreadId;
  const s1 = await f.h.commit(tx => tx.submissionByRequest(tid, "slack:T1:CBOUND:200.1"), f.ctx);
  const s2 = await f.h.commit(tx => tx.submissionByRequest(tid, "slack:T1:CBOUND:200.2"), f.ctx);
  assert.equal(s1.status, "done");
  assert.equal(s2.status, "done");
  assert.equal(s1.answer, s2.answer, "both steered submissions settled to the exact same answerEntryId");

  const totalCompleted = f.adapter.handles.reduce((n, h) => n + h.completed.length, 0);
  assert.equal(totalCompleted, 1, "shared answerEntryId must be posted exactly once");
  assert.equal(f.adapter.handles[0].completed[0].text, "Combined: part one + part two");
});

test("subagent onYield merge posts only the final merged standing answer once", { timeout: 20_000 }, async t => {
  const f = await setupFixture(t, async ({ messages }) => {
    const last = messages.findLast(m => m.role !== "system");
    const text = textOf(last);
    if (text === "Run parallel review") {
      return fauxAssistantMessage([fauxToolCall("subagent", { prompt: "Check A", read_only: true }, { id: "tc1" })], { stopReason: "toolUse" });
    }
    if (last.role === "toolResult") {
      return fauxAssistantMessage("Pre-merge interim note");
    }
    if (merged(messages) !== undefined) {
      return fauxAssistantMessage("Final merged verdict: all good.");
    }
    return fauxAssistantMessage("Worker A checked.");
  }, { withSubagents: true });
  await f.router.start();

  await f.adapter.emit({
    kind: "message",
    eventId: "sub1",
    requestId: "slack:T1:CBOUND:300.1",
    platform: "slack",
    containerId: "CBOUND",
    messageId: "300.1",
    author: { id: "UOWNER" },
    text: "Run parallel review",
    attachments: [],
    timestampMs: Date.now(),
  });

  await waitFor(() => f.adapter.handles[0]?.completed.length === 1, "merged final answer");
  await delay(100);
  assert.equal(f.adapter.handles.length, 1);
  assert.equal(f.adapter.handles[0].completed.length, 1);
  assert.equal(f.adapter.handles[0].completed[0].text, "Final merged verdict: all good.");
});

test("unauthorized user is dropped silently and untrusted workspace is rejected", { timeout: 20_000 }, async t => {
  const f = await setupFixture(t, () => fauxAssistantMessage("should not run"), { grantTrust: false });
  await f.router.start();

  // Unauthorized user -> zero responses.
  await f.adapter.emit({
    kind: "message",
    eventId: "u1",
    requestId: "slack:T1:CBOUND:400.1",
    platform: "slack",
    containerId: "CBOUND",
    messageId: "400.1",
    author: { id: "UOTHER" },
    text: "hijack",
    attachments: [],
    timestampMs: Date.now(),
  });
  assert.equal(f.adapter.handles.length, 0);

  // Authorized owner in untrusted workspace -> sanitized rejection, no thread run.
  await f.adapter.emit({
    kind: "message",
    eventId: "u2",
    requestId: "slack:T1:CBOUND:400.2",
    platform: "slack",
    containerId: "CBOUND",
    messageId: "400.2",
    author: { id: "UOWNER" },
    text: "run tools",
    attachments: [],
    timestampMs: Date.now(),
  });
  await waitFor(() => f.adapter.handles[0]?.failed.length === 1, "trust rejection");
  assert.match(f.adapter.handles[0].failed[0].reason, /not trusted/i);
});

test("provider failure detail is sanitized via failureDetail (no secret leakage)", { timeout: 20_000 }, async t => {
  const f = await setupFixture(t, () => {
    throw new Error("HTTP 401 unauthorized: Authorization: Bearer sk-super-secret-token-999");
  });
  await f.router.start();

  await f.adapter.emit({
    kind: "message",
    eventId: "err1",
    requestId: "slack:T1:CBOUND:500.1",
    platform: "slack",
    containerId: "CBOUND",
    messageId: "500.1",
    author: { id: "UOWNER" },
    text: "trigger error",
    attachments: [],
    timestampMs: Date.now(),
  });

  await waitFor(() => f.adapter.handles[0]?.failed.length === 1, "sanitized failure");
  const msg = f.adapter.handles[0].failed[0].reason;
  assert.match(msg, /provider authentication failed/);
  assert.ok(!msg.includes("sk-super-secret-token-999"), "must never leak raw provider error text");
});

test("!stop runs immediately outside lane and !status reports thread state", { timeout: 20_000 }, async t => {
  const gate = Promise.withResolvers();
  t.after(() => gate.resolve());
  const f = await setupFixture(t, async (_req, options) => {
    await new Promise(resolve => {
      gate.promise.then(resolve);
      if (options?.signal?.aborted) resolve();
      options?.signal?.addEventListener("abort", () => resolve(), { once: true });
    });
    return fauxAssistantMessage("never finishes");
  });
  await f.router.start();

  await f.adapter.emit({
    kind: "message",
    eventId: "st1",
    requestId: "slack:T1:CBOUND:600.1",
    platform: "slack",
    containerId: "CBOUND",
    messageId: "600.1",
    author: { id: "UOWNER" },
    text: "long task",
    attachments: [],
    timestampMs: Date.now(),
  });
  const tb = await waitFor(() => f.h.snapshot(ThreadBindingDoc, "slack:CBOUND:600.1", f.ctx), "binding");
  await waitFor(async () => !!(await f.h.snapshot(LiveDoc, tb.binding.hushThreadId, f.ctx))?.run, "run active");

  // !status reports running state.
  await f.adapter.emit({
    kind: "command",
    eventId: "st2",
    platform: "slack",
    containerId: "CBOUND",
    threadId: "600.1",
    messageId: "600.2",
    author: { id: "UOWNER" },
    command: "status",
    args: "",
    timestampMs: Date.now(),
  });
  const statusHandle = f.adapter.handles.find(h => h.target.messageId === "600.2");
  assert.ok(statusHandle?.completed[0]?.text.includes("running"));

  // !stop aborts immediately.
  await f.adapter.emit({
    kind: "command",
    eventId: "st3",
    platform: "slack",
    containerId: "CBOUND",
    threadId: "600.1",
    messageId: "600.3",
    author: { id: "UOWNER" },
    command: "stop",
    args: "",
    timestampMs: Date.now(),
  });
  const stopHandle = f.adapter.handles.find(h => h.target.messageId === "600.3");
  assert.equal(stopHandle?.completed[0]?.text, "Stopped.");
  await waitFor(() => f.adapter.handles[0]?.failed.length === 1, "stopped failure notice");
  assert.equal(f.adapter.handles[0].failed[0].reason, "Stopped.");
});

test("shared Slack container is refused at ingress before conversations, submissions, tasks, or Git", { timeout: 20_000 }, async t => {
  let worktreeCalls = 0;
  const f = await setupFixture(t, () => fauxAssistantMessage("bound"), {
    worktrees: { create: async () => { worktreeCalls++; throw new Error("must not run"); } },
  });
  await f.router.start();
  await f.adapter.emit({
    kind: "message", eventId: "safe1", requestId: "slack:T1:CBOUND:650.1", platform: "slack",
    containerId: "CBOUND", messageId: "650.1", author: { id: "UOWNER" },
    text: "bind first", attachments: [], timestampMs: Date.now(),
  });
  await waitFor(() => f.adapter.handles[0]?.completed.length === 1, "initial bound reply");
  const tid = (await f.h.snapshot(ThreadBindingDoc, "slack:CBOUND:650.1", f.ctx)).binding.hushThreadId;
  const counts = async () => ({
    conversations: (await f.h.commit(tx => tx.scanConversations({ order: "ascending" }, 100), f.ctx)).items.length,
    submissions: (await f.storage.scanSubmissions({ conversationId: tid }, 100, undefined, f.ctx)).items.length,
    tasks: (await f.h.commit(tx => tx.scanTasks({ conversationId: tid }, 100), f.ctx)).items.length,
    handles: f.adapter.handles.length,
  });
  const before = await counts();
  f.adapter.shared = true;

  assert.equal(await f.router.handleEvent({
    kind: "command", eventId: "shared-command", platform: "slack", containerId: "CBOUND",
    threadId: "650.1", messageId: "650.2", author: { id: "UOWNER" },
    command: "wt", args: "must not allocate", timestampMs: Date.now(),
  }), "permanent");
  assert.equal(await f.router.handleEvent({
    kind: "message", eventId: "shared-message", requestId: "slack:T1:CBOUND:650.3", platform: "slack",
    containerId: "CBOUND", messageId: "650.3", author: { id: "UOWNER" },
    text: "must not admit", attachments: [], timestampMs: Date.now(),
  }), "permanent");

  assert.deepEqual(await counts(), before);
  assert.equal(worktreeCalls, 0, "shared ingress must not reach Git/worktree creation");
});

test("outbound delivery recovers after the initial burst and stops permanent errors without restart", { timeout: 20_000 }, async t => {
  const f = await setupFixture(t, () => fauxAssistantMessage("Eventually delivered"), {
    deliveryRetryBaseMs: 1,
    deliveryRetryMaxMs: 4,
  });
  f.adapter.failCompleteCount = 5;
  await f.router.start();
  await f.adapter.emit({
    kind: "message", eventId: "retry1", requestId: "slack:T1:CBOUND:675.1", platform: "slack",
    containerId: "CBOUND", messageId: "675.1", author: { id: "UOWNER" },
    text: "retry me", attachments: [], timestampMs: Date.now(),
  });
  await waitFor(() => f.adapter.handles.some(h => h.completed.length === 1), "delivery beyond four attempts");
  assert.equal(f.adapter.handles.length, 1, "retries reuse one response handle");
  assert.equal(f.adapter.handles[0].completeAttempts, 6, "five transient failures precede in-process success");
  assert.equal(f.adapter.handles.reduce((n, h) => n + h.completed.length, 0), 1);

  const permanent = await setupFixture(t, () => fauxAssistantMessage("must not loop"), {
    deliveryRetryBaseMs: 1,
    deliveryRetryMaxMs: 4,
  });
  permanent.adapter.failCompleteCount = 20;
  permanent.adapter.completeError = new PermanentChannelError("slack_api_channel_not_found");
  await permanent.router.start();
  await permanent.adapter.emit({
    kind: "message", eventId: "permanent1", requestId: "slack:T1:CBOUND:676.1", platform: "slack",
    containerId: "CBOUND", messageId: "676.1", author: { id: "UOWNER" },
    text: "stop retrying", attachments: [], timestampMs: Date.now(),
  });
  await waitFor(() => permanent.adapter.handles.length === 1, "permanent delivery attempt");
  await delay(30);
  assert.equal(permanent.adapter.handles.length, 1, "permanent send errors are not retried forever");
  assert.equal(permanent.adapter.handles[0].completeAttempts, 1);
});

test("restart reconciliation delivers settled reply once across SQLite reopen", { timeout: 25_000 }, async t => {
  const dir = await realpath(await mkdtemp("/tmp/hush-channels-restart-"));
  const repo = join(dir, "repo");
  const agentDir = join(dir, ".hush");
  const dbPath = join(dir, "history.sqlite");
  await mkdir(repo, { recursive: true });
  await mkdir(agentDir, { mode: 0o700 });
  const trust = new WorkspaceTrust(agentDir);
  await trust.change(repo, "grant", t.signal);
  t.after(() => rm(dir, { recursive: true, force: true }));

  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  const config = {
    enabled: true,
    excludePaths: [],
    backfill: { enabled: false, maxWorkspaces: 10, maxThreadsPerWorkspace: 5, maxAgeDays: 14, mode: "summary" },
    slack: {
      enabled: true,
      botToken: "xoxb-test",
      appToken: "xapp-test",
      ownerUserId: "UOWNER",
      allowedUserIds: ["UOWNER"],
      private: true,
      channels: { CBOUND: repo },
    },
  };

  const openRun = async (answerFn, deliveryRetryBaseMs) => {
    const faux = fauxProvider();
    const models = createModels();
    models.setProvider(faux.provider);
    faux.setResponses(Array(16).fill(answerFn));
    const registry = createRegistry();
    const storage = await openNodeSqliteStorage(dbPath);
    const h = await Harness.open(storage, {
      models,
      registry,
      env: () => new LocalEnvironment(repo),
      settings: { compaction: { enabled: false }, retry: { enabled: false } },
    }, ctx);
    const host = {
      defaults: async cwd => ({ extensions: [], tools: null, cwd: cwd ?? repo, model: { provider: "faux", modelId: "faux-1" }, thinkingLevel: "off", compaction: { enabled: false } }),
      prepare: async ({ cwd, text }, c) => { await trust.require(cwd ?? repo, c.abortSignal); return { text }; },
      requireModel: async () => {},
    };
    const adapter = new FakeAdapter();
    const router = new ChannelRouter({
      harness: h, storage, host, trust, resolveDirectory: c => c ?? repo, config, adapters: [adapter],
      ...(deliveryRetryBaseMs !== undefined ? { deliveryRetryBaseMs } : {}),
    });
    return { h, adapter, router };
  };

  // Boot 1: admit input while model is gated, then stop router before model answers, let Harness settle or reopen.
  const gate1 = Promise.withResolvers();
  const run1 = await openRun(async () => {
    await gate1.promise;
    return fauxAssistantMessage("Recovered answer after restart");
  });
  await run1.router.start();
  await run1.adapter.emit({
    kind: "message",
    eventId: "r1",
    requestId: "slack:T1:CBOUND:700.1",
    platform: "slack",
    containerId: "CBOUND",
    messageId: "700.1",
    author: { id: "UOWNER" },
    text: "survive restart",
    attachments: [],
    timestampMs: Date.now(),
  });
  await waitFor(() => run1.adapter.handles.length === 1, "boot1 handle");
  // Stop router first so boot1 does NOT deliver the reply, then let boot1's Harness finish or close cleanly.
  await run1.router.stop();
  gate1.resolve();
  await run1.h.close(ctx);

  // Boot 2: transient delivery failure on complete() must NOT lose the reply!
  const run2 = await openRun(async () => fauxAssistantMessage("Recovered answer after restart"), 60_000);
  run2.adapter.failCompleteCount = 1;
  run2.h.resume();
  await run2.router.start();
  await waitFor(() => run2.adapter.handles.length === 1, "boot2 attempted delivery");
  await delay(100);
  assert.equal(run2.adapter.handles[0].completed.length, 0, "transient send error failed first attempt");
  await run2.router.stop();
  await run2.h.close(ctx);

  // Boot 3: reopen SQLite storage -> pending reply is still intact and delivers cleanly once!
  const run3 = await openRun(async () => fauxAssistantMessage("Recovered answer after restart"));
  await run3.router.start();
  await waitFor(() => run3.adapter.handles[0]?.completed.length === 1, "boot3 reconciled reply after prior send failure");
  assert.equal(run3.adapter.handles[0].completed[0].text, "Recovered answer after restart");
  await run3.router.stop();
  await run3.h.close(ctx);

  // Boot 4: reopen again -> settledAnswers committed -> zero duplicate posts.
  const run4 = await openRun(async () => fauxAssistantMessage("should not repost"));
  await run4.router.start();
  await delay(100);
  assert.equal(run4.adapter.handles.length, 0);
  await run4.router.stop();
  await run4.h.close(ctx);
});

test("admission guards reject >128 KiB text, checkAdmission/requireModel errors, unauthorized commands, and normalize lone surrogates", { timeout: 20_000 }, async t => {
  // 1. >128 KiB rejection, lone surrogate normalization, unauthorized commands
  const f1 = await setupFixture(t, async ({ messages }) => {
    const last = messages.findLast(m => m.role === "user");
    return fauxAssistantMessage(`Got: ${textOf(last)}`);
  });
  await f1.router.start();

  // Unauthorized !stop and !status are silently ignored.
  await f1.adapter.emit({
    kind: "command", eventId: "uc1", platform: "slack", containerId: "CBOUND",
    messageId: "800.1", author: { id: "UOTHER" }, command: "stop", args: "", timestampMs: Date.now(),
  });
  await f1.adapter.emit({
    kind: "command", eventId: "uc2", platform: "slack", containerId: "CBOUND",
    messageId: "800.2", author: { id: "UOTHER" }, command: "status", args: "", timestampMs: Date.now(),
  });
  assert.equal(f1.adapter.handles.length, 0);

  // >128 KiB payload is rejected cleanly without poisoning transcript.
  await f1.adapter.emit({
    kind: "message", eventId: "big1", requestId: "slack:T1:CBOUND:800.3", platform: "slack",
    containerId: "CBOUND", messageId: "800.3", author: { id: "UOWNER" },
    text: "a".repeat(128 * 1024 + 10), attachments: [], timestampMs: Date.now(),
  });
  await waitFor(() => f1.adapter.handles[0]?.failed.length === 1, "oversized rejection");
  assert.match(f1.adapter.handles[0].failed[0].reason, /128 KiB/);

  // Unpaired UTF-16 surrogate is normalized so TUI projectView succeeds.
  await f1.adapter.emit({
    kind: "message", eventId: "sur1", requestId: "slack:T1:CBOUND:800.4", platform: "slack",
    containerId: "CBOUND", messageId: "800.4", author: { id: "UOWNER" },
    text: "bad\uD800surrogate", attachments: [], timestampMs: Date.now(),
  });
  await waitFor(() => f1.adapter.handles[1]?.completed.length === 1, "surrogate normalized answer");
  const tb = await f1.h.snapshot(ThreadBindingDoc, "slack:CBOUND:800.4", f1.ctx);
  const obs = await f1.h.observeConversation(tb.binding.hushThreadId, { advance() {}, end() {} }, f1.ctx, { min: 50, max: 100 });
  const projected = projectView(obs.value);
  obs.detach();
  assert.ok(projected.window.entries.length >= 2);

  // 2. host.checkAdmission and host.requireModel rejections are enforced.
  const f2 = await setupFixture(t, () => fauxAssistantMessage("no"), {
    requireModel: async () => {
      const err = new WireError("invalid_request");
      err.message = "Selected model unavailable.";
      throw err;
    },
  });
  await f2.router.start();
  await f2.adapter.emit({
    kind: "message", eventId: "rm1", requestId: "slack:T1:CBOUND:801.1", platform: "slack",
    containerId: "CBOUND", messageId: "801.1", author: { id: "UOWNER" },
    text: "hi", attachments: [], timestampMs: Date.now(),
  });
  await waitFor(() => f2.adapter.handles[0]?.failed.length === 1, "requireModel rejection");
  assert.match(f2.adapter.handles[0].failed[0].reason, /Selected model unavailable/);

  const f3 = await setupFixture(t, () => fauxAssistantMessage("no"), {
    checkAdmission: async () => {
      const err = new WireError("busy");
      err.message = "Plan run active.";
      throw err;
    },
  });
  await f3.router.start();
  await f3.adapter.emit({
    kind: "message", eventId: "ca1", requestId: "slack:T1:CBOUND:802.1", platform: "slack",
    containerId: "CBOUND", messageId: "802.1", author: { id: "UOWNER" },
    text: "hi", attachments: [], timestampMs: Date.now(),
  });
  await waitFor(() => f3.adapter.handles[0]?.failed.length === 1, "checkAdmission rejection");
  assert.match(f3.adapter.handles[0].failed[0].reason, /Plan run active/);

  // 3. isPathExcluded handles root "/" and symlinked paths (e.g. /tmp -> /private/tmp on macOS).
  assert.equal(isPathExcluded(f1.repo, ["/"]), true);
  assert.equal(isPathExcluded(f1.repo, ["/tmp"]), true);
  assert.equal(isPathExcluded(f1.repo, ["/nonexistent-unrelated-dir"]), false);
});

test("lazy creation ignores empty thread.new and creates channel on first user message", { timeout: 20_000 }, async t => {
  const f = await setupFixture(t, () => fauxAssistantMessage("ok"), { channelsMap: {} });
  await f.router.start();

  // Empty thread does not create a workspace channel.
  const empty = await f.h.createConversation({
    ownership: { kind: "ownerless" },
    agent: await f.host.defaults(f.repo, f.ctx),
  }, f.ctx);
  await delay(80);
  assert.equal(f.adapter.containers.length, 0);
  assert.equal(f.adapter.roots.length, 0);

  // First committed user message triggers lazy channel creation + root post.
  const sub = await empty.submit({ type: "input", content: "first local TUI prompt" }, f.ctx);
  await sub.wait(f.ctx);
  await waitFor(() => f.adapter.roots.length === 1, "lazy root posted");
  assert.equal(f.adapter.containers.length, 1);
  assert.equal(f.adapter.containers[0].isPrivate, true);
  assert.equal(f.adapter.containers[0].ownerUserId, "UOWNER");
  const link = await f.h.snapshot(ChannelLinkDoc, empty.id, f.ctx);
  assert.equal(link?.binding?.containerId, f.adapter.containers[0].containerId);
  assert.equal(link?.binding?.threadId, f.adapter.roots[0].threadId);
});
