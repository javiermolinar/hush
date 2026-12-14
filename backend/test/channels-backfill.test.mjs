import assert from "node:assert/strict";
import { mkdir, mkdtemp, realpath, rm } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { BACKGROUND_CONTEXT, withAbortSignal } from "@earendil-works/chord/context";
import { createModels, fauxAssistantMessage, fauxProvider, fauxToolCall } from "@earendil-works/pi-ai";
import { createRegistry, defineExtension, defineTool, Harness, MemoryStorage } from "@earendil-works/pi-durable";
import { runChannelBackfill } from "../../dist/backend/src/channels/backfill.js";
import { ChannelRouter } from "../../dist/backend/src/channels/router.js";
import { ChannelLinkDoc } from "../../dist/backend/src/channels/state.js";
import { LocalEnvironment } from "../../dist/backend/src/resources.js";
import { ThreadPresentationDoc } from "../../dist/backend/src/thread-presentation.js";
import { workspaceIdentity } from "../../dist/backend/src/workspace-identity.js";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";
import { planChatKind } from "../../dist/server/src/plan.js";

const textOf = value => {
  const content = typeof value === "string" ? value : value?.content;
  return typeof content === "string" ? content : (content ?? []).flatMap(b => b.type === "text" ? [b.text] : []).join("");
};

async function waitFor(fn, label, timeoutMs = 8_000) {
  for (const deadline = Date.now() + timeoutMs; Date.now() < deadline; await delay(15)) {
    const out = await fn();
    if (out) return out;
  }
  assert.fail(`timed out waiting for: ${label}`);
}

class BackfillFakeAdapter {
  platform = "slack";
  capabilities = { canProvisionContainer: true, canEditMessages: false, canReact: false, maxTextChars: 3900 };
  containers = [];
  roots = [];
  posts = [];
  callTimestamps = [];
  #seq = 0;

  async start() {}
  async stop() {}
  async inspectContainer() { return { exists: true, archived: false, shared: false, name: "ws" }; }
  async ensureContainer(input) {
    this.callTimestamps.push(Date.now());
    const containerId = `CB${++this.#seq}`;
    const row = { containerId, name: input.name.toLowerCase(), created: true };
    this.containers.push({ ...input, ...row });
    return row;
  }
  async postRoot(containerId, text) {
    this.callTimestamps.push(Date.now());
    const ts = `1700006000.${++this.#seq}`;
    this.roots.push({ containerId, text, threadId: ts, messageId: ts });
    return { threadId: ts, messageId: ts };
  }
  async openResponse(target) {
    return {
      ack: async () => {},
      setActivity: async () => {},
      updatePreview: async () => {},
      complete: async f => {
        this.callTimestamps.push(Date.now());
        this.posts.push({ target, text: f.text, sender: f.sender });
      },
      fail: async () => {},
    };
  }
}

async function setupBackfillEnv(t) {
  const dir = await realpath(await mkdtemp("/tmp/hush-channels-bf-"));
  const wsA = join(dir, "alpha");
  const wsB = join(dir, "beta");
  const wsUntrusted = join(dir, "untrusted");
  const wsExcluded = join(dir, "excluded");
  const agentDir = join(dir, ".hush");
  await Promise.all([
    mkdir(wsA, { recursive: true }),
    mkdir(wsB, { recursive: true }),
    mkdir(wsUntrusted, { recursive: true }),
    mkdir(wsExcluded, { recursive: true }),
    mkdir(agentDir, { mode: 0o700 }),
  ]);
  t.after(() => rm(dir, { recursive: true, force: true }));

  const trust = new WorkspaceTrust(agentDir);
  await trust.change(wsA, "grant", t.signal);
  await trust.change(wsB, "grant", t.signal);
  await trust.change(wsExcluded, "grant", t.signal);
  // wsUntrusted intentionally NOT granted.

  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  const faux = fauxProvider();
  const models = createModels();
  models.setProvider(faux.provider);
  faux.setResponses(Array(64).fill(({ messages }) => {
    const last = messages.findLast(m => m.role === "user");
    return fauxAssistantMessage(`Summary answer for ${textOf(last)}`);
  }));

  const storage = new MemoryStorage();
  const h = await Harness.open(storage, {
    models, registry: createRegistry(), env: ({ cwd }) => new LocalEnvironment(cwd ?? wsA),
    settings: { compaction: { enabled: false }, retry: { enabled: false } },
  }, ctx);
  t.after(() => h.close(ctx));

  const defaults = async cwd => ({
    extensions: [], tools: null, cwd, model: { provider: "faux", modelId: "faux-1" }, thinkingLevel: "off", compaction: { enabled: false },
  });

  const makeThread = async (cwd, prompt, { archived = false, unreadyWorktree = false } = {}) => {
    const conv = await h.createConversation({
      ownership: { kind: "ownerless" },
      agent: await defaults(cwd),
      init: async (tx, id) => {
        const doc = await tx.doc(ThreadPresentationDoc, id);
        if (archived) doc.archived = true;
        if (unreadyWorktree) doc.checkout = { cwd, branch: "hush/incomplete", repository: cwd };
      },
    }, ctx);
    if (prompt) {
      await (await conv.submit({ type: "input", content: prompt }, ctx)).wait(ctx);
    }
    return conv;
  };

  return { dir, wsA, wsB, wsUntrusted, wsExcluded, trust, ctx, h, storage, defaults, makeThread };
}

test("backfill enforces bounds, checks WorkspaceTrust before workspaceIdentity probes, skips unready/archived/excluded/empty, paces writes, and is idempotent", { timeout: 20_000 }, async t => {
  const env = await setupBackfillEnv(t);

  // Create threads across workspaces:
  const a1 = await env.makeThread(env.wsA, "alpha older thread");
  const a2 = await env.makeThread(env.wsA, "alpha newer thread 1");
  const a3 = await env.makeThread(env.wsA, "alpha newer thread 2");
  const aEmpty = await env.makeThread(env.wsA, null);
  const aArchived = await env.makeThread(env.wsA, "archived prompt", { archived: true });
  const aUnready = await env.makeThread(env.wsA, "unready worktree prompt", { unreadyWorktree: true });
  const b1 = await env.makeThread(env.wsB, "beta thread");
  await env.makeThread(env.wsUntrusted, "untrusted prompt");
  await env.makeThread(env.wsExcluded, "excluded prompt");

  const probedDirs = [];
  const spyIdentity = async (cwd, sig) => {
    probedDirs.push(cwd);
    return workspaceIdentity(cwd, sig);
  };

  const config = {
    enabled: true,
    excludePaths: [env.wsExcluded],
    backfill: { enabled: true, maxWorkspaces: 2, maxThreadsPerWorkspace: 2, maxAgeDays: 14, mode: "summary" },
    slack: {
      enabled: true, botToken: "xoxb-t", appToken: "xapp-t", ownerUserId: "UOWNER",
      allowedUserIds: ["UOWNER"], private: true, channels: {},
    },
  };

  const adapter = new BackfillFakeAdapter();
  const report1 = await runChannelBackfill({
    harness: env.h,
    storage: env.storage,
    trust: env.trust,
    resolveDirectory: c => c ?? env.wsA,
    config,
    adapters: [adapter],
    workspaceMutex: async (_k, fn) => fn(),
    paceMs: 35,
    resolveWorkspaceIdentity: spyIdentity,
  }, t.signal);

  assert.equal(report1.cancelled, false);
  // Bounded: max 2 threads in alpha (a3, a2; skipping a1, empty, archived, unready) + 1 in beta (b1) = 3 total.
  assert.equal(report1.bound, 3);
  assert.equal(report1.workspacesProvisioned, 2);
  assert.equal(adapter.containers.length, 2);
  assert.equal(adapter.roots.length, 3);

  // Security invariant: untrusted & excluded directories were NEVER passed to workspaceIdentity / Git probes.
  assert.ok(!probedDirs.includes(env.wsUntrusted), "must check WorkspaceTrust before workspaceIdentity");
  assert.ok(!probedDirs.includes(env.wsExcluded), "must skip excludePaths before workspaceIdentity");

  // Verify exact threads bound vs skipped.
  assert.ok((await env.h.snapshot(ChannelLinkDoc, a3.id, env.ctx))?.binding);
  assert.ok((await env.h.snapshot(ChannelLinkDoc, a2.id, env.ctx))?.binding);
  assert.ok((await env.h.snapshot(ChannelLinkDoc, b1.id, env.ctx))?.binding);
  assert.equal((await env.h.snapshot(ChannelLinkDoc, a1.id, env.ctx))?.binding, undefined, "capped at maxThreadsPerWorkspace=2");
  assert.equal((await env.h.snapshot(ChannelLinkDoc, aEmpty.id, env.ctx))?.binding, undefined);
  assert.equal((await env.h.snapshot(ChannelLinkDoc, aArchived.id, env.ctx))?.binding, undefined);
  assert.equal((await env.h.snapshot(ChannelLinkDoc, aUnready.id, env.ctx))?.binding, undefined);

  // Root message contains the opening prompt only (never inlines Latest reply),
  // and each agent answer is posted as an actual Slack thread reply.
  const a3Root = adapter.roots.find(r => r.text.includes("alpha newer thread 2"));
  assert.ok(a3Root, "a3 root posted");
  assert.ok(!a3Root.text.includes("Latest reply:"), "root must not inline Latest reply");
  const a3Replies = adapter.posts.filter(p => p.target.threadId === a3Root.threadId);
  assert.equal(a3Replies.length, 1);
  assert.equal(a3Replies[0].text, "Summary answer for alpha newer thread 2");
  assert.equal(adapter.posts.length, 3, "one thread reply per single-turn backfilled thread");

  // Rate pacing respected between consecutive writes (containers, roots, and thread replies).
  assert.ok(adapter.callTimestamps.length >= 8);
  for (let i = 1; i < adapter.callTimestamps.length; i++) {
    assert.ok(adapter.callTimestamps[i] - adapter.callTimestamps[i - 1] >= 25, "paced under Tier-2 interval");
  }

  // Idempotency on restart: re-running backfill with maxThreadsPerWorkspace=1 does not duplicate already-bound threads.
  const prevRoots = adapter.roots.length;
  const prevPosts = adapter.posts.length;
  const report2 = await runChannelBackfill({
    harness: env.h,
    storage: env.storage,
    trust: env.trust,
    resolveDirectory: c => c ?? env.wsA,
    config: { ...config, backfill: { ...config.backfill, maxThreadsPerWorkspace: 1 } },
    adapters: [adapter],
    workspaceMutex: async (_k, fn) => fn(),
    paceMs: 1,
  }, t.signal);
  // Only a1 (the previously unbound alpha thread) fits now; a2/a3/b1 are skipped cleanly.
  assert.equal(report2.bound, 1);
  assert.equal(adapter.roots.length, prevRoots + 1);
  assert.equal(adapter.posts.length, prevPosts + 1);
  assert.ok((await env.h.snapshot(ChannelLinkDoc, a1.id, env.ctx))?.binding);
});

test("backfill replays multi-turn conversations as chronological thread replies without leaking internal entries", { timeout: 20_000 }, async t => {
  const dir = await realpath(await mkdtemp("/tmp/hush-channels-bf-multi-"));
  const ws = join(dir, "repo");
  const agentDir = join(dir, ".hush");
  await Promise.all([mkdir(ws, { recursive: true }), mkdir(agentDir, { mode: 0o700 })]);
  t.after(() => rm(dir, { recursive: true, force: true }));

  const trust = new WorkspaceTrust(agentDir);
  await trust.change(ws, "grant", t.signal);

  const pingTool = defineTool({
    name: "ping_tool",
    description: "Ping",
    parameters: { type: "object", properties: {} },
    execute: async () => ({ output: [{ type: "text", text: "pong" }] }),
  });
  const ext = defineExtension({ name: "bf-tools", tools: [pingTool] });
  const registry = createRegistry();
  registry.install(ext);

  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  const faux = fauxProvider();
  const models = createModels();
  models.setProvider(faux.provider);
  faux.setResponses(Array(32).fill(({ messages }) => {
    const last = messages.findLast(m => m.role !== "system");
    if (last.role === "user" && textOf(last) === "Turn 1 with tool") {
      return fauxAssistantMessage([
        { type: "text", text: "INTERIM_TOOL_NOTE" },
        fauxToolCall("ping_tool", {}, { id: "p1" }),
      ], { stopReason: "toolUse" });
    }
    if (last.role === "toolResult") {
      return fauxAssistantMessage("Final answer 1");
    }
    if (textOf(last).includes("SECRET_PLAN_JSON")) {
      return fauxAssistantMessage("Plan answer");
    }
    return fauxAssistantMessage(`Reply: ${textOf(last)}`);
  }));

  const storage = new MemoryStorage();
  const h = await Harness.open(storage, {
    models, registry, env: () => new LocalEnvironment(ws),
    settings: { compaction: { enabled: false }, retry: { enabled: false } },
  }, ctx);
  t.after(() => h.close(ctx));

  const conv = await h.createConversation({
    ownership: { kind: "ownerless" },
    agent: {
      extensions: [ext], tools: null, cwd: ws,
      model: { provider: "faux", modelId: "faux-1" }, thinkingLevel: "off", compaction: { enabled: false },
    },
  }, ctx);
  await (await conv.submit({ type: "input", content: "Turn 1 with tool" }, ctx)).wait(ctx);
  await (await conv.submit({ type: "input", content: "Turn 2 follow-up" }, ctx)).wait(ctx);
  await (await conv.submit({
    type: "input",
    content: "{\"secret\":\"SECRET_PLAN_JSON\"}",
    entry: { kind: planChatKind, data: { planId: "p1", revision: 1, timestampMs: Date.now(), text: "Plan step 1" } },
  }, ctx)).wait(ctx);
  await conv.reset("INTERNAL_RESET_HANDOFF", ctx);
  await (await conv.submit({ type: "input", content: "Turn 4 nightly", requestId: "hush-schedule-occ-9" }, ctx)).wait(ctx);

  const adapter = new BackfillFakeAdapter();
  const report = await runChannelBackfill({
    harness: h,
    storage,
    trust,
    resolveDirectory: c => c ?? ws,
    config: {
      enabled: true, excludePaths: [],
      backfill: { enabled: true, maxWorkspaces: 5, maxThreadsPerWorkspace: 5, maxAgeDays: 14, mode: "summary" },
      slack: { enabled: true, botToken: "xoxb-t", appToken: "xapp-t", ownerUserId: "UOWNER", allowedUserIds: ["UOWNER"], private: true, channels: {} },
    },
    adapters: [adapter],
    workspaceMutex: async (_k, fn) => fn(),
    paceMs: 0,
  }, t.signal);

  assert.equal(report.bound, 1);
  assert.equal(adapter.roots.length, 1);
  assert.match(adapter.roots[0].text, /Turn 1 with tool/);
  assert.ok(!adapter.roots[0].text.includes("Latest reply:"));

  const replies = adapter.posts
    .filter(p => p.target.threadId === adapter.roots[0].threadId)
    .map(p => ({ sender: p.sender, text: p.text }));
  assert.deepEqual(replies, [
    { sender: "assistant", text: "Final answer 1" },
    { sender: "user", text: "Turn 2 follow-up" },
    { sender: "assistant", text: "Reply: Turn 2 follow-up" },
    { sender: "user", text: "Plan step 1" },
    { sender: "assistant", text: "Plan answer" },
    { sender: "scheduled", text: "Turn 4 nightly" },
    { sender: "assistant", text: "Reply: Turn 4 nightly" },
  ]);
  assert.ok(!replies.some(r => r.text.includes("INTERIM_TOOL_NOTE") || r.text.includes("SECRET_PLAN_JSON") || r.text.includes("INTERNAL_RESET_HANDOFF")));

  // Bounded replay cap keeps the latest messages and annotates root when truncated.
  const conv2 = await h.createConversation({
    ownership: { kind: "ownerless" },
    agent: {
      extensions: [], tools: null, cwd: ws,
      model: { provider: "faux", modelId: "faux-1" }, thinkingLevel: "off", compaction: { enabled: false },
    },
  }, ctx);
  await (await conv2.submit({ type: "input", content: "Capped opening" }, ctx)).wait(ctx);
  await (await conv2.submit({ type: "input", content: "Capped turn 2" }, ctx)).wait(ctx);
  await (await conv2.submit({ type: "input", content: "Capped turn 3" }, ctx)).wait(ctx);

  const report2 = await runChannelBackfill({
    harness: h,
    storage,
    trust,
    resolveDirectory: c => c ?? ws,
    config: {
      enabled: true, excludePaths: [],
      backfill: { enabled: true, maxWorkspaces: 5, maxThreadsPerWorkspace: 5, maxAgeDays: 14, mode: "summary" },
      slack: { enabled: true, botToken: "xoxb-t", appToken: "xapp-t", ownerUserId: "UOWNER", allowedUserIds: ["UOWNER"], private: true, channels: {} },
    },
    adapters: [adapter],
    workspaceMutex: async (_k, fn) => fn(),
    paceMs: 0,
    maxMessagesPerThread: 2,
  }, t.signal);
  assert.equal(report2.bound, 1);
  const cappedRoot = adapter.roots[1];
  assert.match(cappedRoot.text, /Capped opening/);
  assert.match(cappedRoot.text, /showing latest turns/);
  const cappedReplies = adapter.posts
    .filter(p => p.target.threadId === cappedRoot.threadId)
    .map(p => ({ sender: p.sender, text: p.text }));
  assert.deepEqual(cappedReplies, [
    { sender: "user", text: "Capped turn 3" },
    { sender: "assistant", text: "Reply: Capped turn 3" },
  ]);
});

test("backfill is disabled by default, cancels promptly on router.stop(), and subsequent TUI turns continue seamlessly", { timeout: 20_000 }, async t => {
  const env = await setupBackfillEnv(t);
  const t1 = await env.makeThread(env.wsA, "history turn 1");
  await env.makeThread(env.wsA, "history turn 2");
  await env.makeThread(env.wsB, "history turn 3");

  const host = {
    defaults: env.defaults,
    prepare: async ({ cwd, text }, c) => { await env.trust.require(cwd ?? env.wsA, c.abortSignal); return { text }; },
    requireModel: async () => {},
  };

  // 1. Default disabled -> zero backfill activity.
  const disabledAdapter = new BackfillFakeAdapter();
  const disabledRouter = new ChannelRouter({
    harness: env.h, storage: env.storage, host, trust: env.trust,
    resolveDirectory: c => c ?? env.wsA,
    config: {
      enabled: true, excludePaths: [],
      backfill: { enabled: false, maxWorkspaces: 10, maxThreadsPerWorkspace: 5, maxAgeDays: 14, mode: "summary" },
      slack: { enabled: true, botToken: "xoxb-t", appToken: "xapp-t", ownerUserId: "UOWNER", allowedUserIds: ["UOWNER"], private: true, channels: {} },
    },
    adapters: [disabledAdapter],
  });
  await disabledRouter.start();
  await delay(60);
  assert.equal(disabledAdapter.roots.length, 0);
  await disabledRouter.stop();

  // 2. Enabled with long paceMs -> router.stop() cancels immediately without waiting for paceMs!
  const cancelAdapter = new BackfillFakeAdapter();
  const cancelRouter = new ChannelRouter({
    harness: env.h, storage: env.storage, host, trust: env.trust,
    resolveDirectory: c => c ?? env.wsA,
    config: {
      enabled: true, excludePaths: [],
      backfill: { enabled: true, maxWorkspaces: 10, maxThreadsPerWorkspace: 5, maxAgeDays: 14, mode: "summary" },
      slack: { enabled: true, botToken: "xoxb-t", appToken: "xapp-t", ownerUserId: "UOWNER", allowedUserIds: ["UOWNER"], private: true, channels: {} },
    },
    adapters: [cancelAdapter],
    backfillPaceMs: 10_000,
  });
  await cancelRouter.start();
  await waitFor(() => cancelAdapter.containers.length >= 1, "backfill started");
  const stopAt = Date.now();
  await cancelRouter.stop();
  assert.ok(Date.now() - stopAt < 500, "router.stop() must cancel backfill promptly without waiting for paceMs");

  // 3. Enabled with fast pace -> backfills t1 (opening prompt root + thread reply) and subsequent TUI turn mirrors ONLY the new turn.
  const liveAdapter = new BackfillFakeAdapter();
  const liveRouter = new ChannelRouter({
    harness: env.h, storage: env.storage, host, trust: env.trust,
    resolveDirectory: c => c ?? env.wsA,
    config: {
      enabled: true, excludePaths: [],
      backfill: { enabled: true, maxWorkspaces: 10, maxThreadsPerWorkspace: 5, maxAgeDays: 14, mode: "summary" },
      slack: { enabled: true, botToken: "xoxb-t", appToken: "xapp-t", ownerUserId: "UOWNER", allowedUserIds: ["UOWNER"], private: true, channels: {} },
    },
    adapters: [liveAdapter],
    backfillPaceMs: 5,
  });
  t.after(() => liveRouter.stop());
  await liveRouter.start();
  await waitFor(
    () => liveAdapter.posts.some(p => p.text === "Summary answer for history turn 1"),
    "t1 backfilled with thread reply",
  );
  await delay(60);
  const t1Binding = (await env.h.snapshot(ChannelLinkDoc, t1.id, env.ctx))?.binding;
  assert.ok(t1Binding, "t1 bound");
  assert.equal(
    liveAdapter.posts.filter(p => p.target.threadId === t1Binding.threadId && p.text === "Summary answer for history turn 1").length,
    1,
    "historical answer posted once in thread",
  );

  // New TUI turn on t1 mirrors cleanly without duplicating historical turns.
  await (await t1.submit({ type: "input", content: "fresh turn after backfill" }, env.ctx)).wait(env.ctx);
  await waitFor(() => liveAdapter.posts.some(p => p.text === "Summary answer for fresh turn after backfill"), "fresh turn mirrored");
  assert.equal(
    liveAdapter.posts.filter(p => p.text === "Summary answer for history turn 1").length,
    1,
    "old history not duplicated by mirror",
  );
});
