import assert from "node:assert/strict";
import { mkdir, mkdtemp, realpath, rm } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { BACKGROUND_CONTEXT, withAbortSignal } from "@earendil-works/chord/context";
import { createModels, fauxAssistantMessage, fauxProvider, fauxToolCall } from "@earendil-works/pi-ai";
import { createRegistry, defineExtension, defineTool, Harness, MemoryStorage } from "@earendil-works/pi-durable";
import { openNodeSqliteStorage } from "@earendil-works/pi-durable/storage/sqlite/node";
import { channelPrompt } from "../../dist/backend/src/channels/prompt.js";
import { ChannelRouter } from "../../dist/backend/src/channels/router.js";
import { ChannelLinkDoc, ThreadBindingDoc } from "../../dist/backend/src/channels/state.js";
import { modelToolOffer } from "../../dist/backend/src/model-tools.js";
import { LocalEnvironment } from "../../dist/backend/src/resources.js";
import { Subagents } from "../../dist/backend/src/subagents.js";
import { ToolPolicy } from "../../dist/backend/src/tool-policy.js";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";
import { planChatKind } from "../../dist/server/src/plan.js";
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

class MirrorFakeAdapter {
  platform = "slack";
  capabilities = { canProvisionContainer: true, canEditMessages: true, canReact: true, maxTextChars: 3900 };
  onEvent;
  containers = [];
  roots = [];
  posts = [];
  fails = [];
  #seq = 0;

  async start(onEvent) { this.onEvent = onEvent; }
  async stop() {}
  async ensureContainer(input) {
    const containerId = `CM${++this.#seq}`;
    const row = { containerId, name: input.name.toLowerCase(), created: true };
    this.containers.push({ ...input, ...row });
    return row;
  }
  async inspectContainer(containerId) {
    return { exists: true, archived: false, shared: false, name: "repo" };
  }
  async postRoot(containerId, text) {
    const ts = `1700002000.${++this.#seq}`;
    this.roots.push({ containerId, text, threadId: ts, messageId: ts });
    return { threadId: ts, messageId: ts };
  }
  async openResponse(target) {
    return {
      ack: async () => {},
      setActivity: async () => {},
      updatePreview: async () => {},
      complete: async final => { this.posts.push({ target, text: final.text, sender: final.sender }); },
      fail: async (reason, recoverable) => { this.fails.push({ target, reason, recoverable }); },
    };
  }
  emit(event) { return this.onEvent(event); }
}

async function setupMirrorFixture(t, answer, { withSubagents = false, extraTools = [], channelsMap = {} } = {}) {
  const dir = await realpath(await mkdtemp("/tmp/hush-channels-mirror-"));
  const repo = join(dir, "repo");
  const agentDir = join(dir, ".hush");
  await mkdir(repo, { recursive: true });
  await mkdir(agentDir, { mode: 0o700 });
  const trust = new WorkspaceTrust(agentDir);
  await trust.change(repo, "grant", t.signal);

  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  let h;
  const policy = new ToolPolicy(() => h, trust, v => v ?? repo, [agentDir]);
  const promptExt = {
    name: "hush-standalone-prompt",
    hooks: [modelToolOffer(() => h, policy), channelPrompt(() => h)],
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

  const storage = new MemoryStorage();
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
    async checkMutation(conv, c) {
      if ((await h.commit(tx => tx.conversation(conv.id), c))?.owner) throw new Error("not_found");
    },
    async prepare({ cwd, text }, c) {
      await trust.require(cwd ?? repo, c.abortSignal);
      return { text, agent: { extensions: baseExts, tools: null } };
    },
    async requireModel() {},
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
      channels: channelsMap,
    },
  };

  const adapter = new MirrorFakeAdapter();
  const router = new ChannelRouter({
    harness: h,
    storage,
    host,
    trust,
    resolveDirectory: cwd => cwd ?? repo,
    config,
    adapters: [adapter],
  });

  t.after(async () => {
    await router.stop();
    stopSubagentWatch?.();
    await h.close(ctx);
    await rm(dir, { recursive: true, force: true });
  });

  return { dir, repo, agentDir, trust, ctx, h, host, adapter, router };
}

test("root message uses opening prompt (ascending order) and (thread <id>) format without # hex swatch", { timeout: 20_000 }, async t => {
  const f = await setupMirrorFixture(t, async ({ messages }) => {
    const last = messages.findLast(m => m.role === "user");
    return fauxAssistantMessage(`Reply to: ${textOf(last)}`);
  });

  // Create a multi-turn thread BEFORE starting the router.
  const conv = await f.h.createConversation({
    ownership: { kind: "ownerless" },
    agent: await f.host.defaults(f.repo, f.ctx),
  }, f.ctx);
  await (await conv.submit({ type: "input", content: "Original opening prompt about architecture" }, f.ctx)).wait(f.ctx);
  await (await conv.submit({ type: "input", content: "Second follow-up turn" }, f.ctx)).wait(f.ctx);

  await f.router.start();

  // Third TUI turn triggers lazy binding on an already multi-turn thread.
  await (await conv.submit({ type: "input", content: "Third trigger turn" }, f.ctx)).wait(f.ctx);

  await waitFor(() => f.adapter.roots.length === 1 && f.adapter.posts.length >= 2, "root + third turn mirrored");
  assert.match(f.adapter.roots[0].text, /Original opening prompt about architecture/);
  assert.match(f.adapter.roots[0].text, new RegExp(`\\(thread ${conv.id}\\)`));
  assert.ok(!f.adapter.roots[0].text.includes(`(#${conv.id})`), "must not use #id format that triggers Slack hex color swatch");

  // Only the triggering 3rd turn was mirrored (not replaying old turns 1 & 2).
  assert.equal(f.adapter.posts.length, 2);
  assert.equal(f.adapter.posts[0].sender, "user");
  assert.equal(f.adapter.posts[0].text, "Third trigger turn");
  assert.equal(f.adapter.posts[1].text, "Reply to: Third trigger turn");
});

test("two-way mirroring: TUI turns mirror cleanly, Slack turns do not echo, plan/reset/subagent internal entries never leak", { timeout: 20_000 }, async t => {
  const f = await setupMirrorFixture(t, async ({ messages }) => {
    const last = messages.findLast(m => m.role !== "system");
    const text = textOf(last);
    if (text === "Run subagent from TUI") {
      return fauxAssistantMessage([fauxToolCall("subagent", { prompt: "Inspect code", read_only: true }, { id: "s1" })], { stopReason: "toolUse" });
    }
    if (last.role === "toolResult") {
      return fauxAssistantMessage("Interim pre-merge note");
    }
    if (merged(messages) !== undefined) {
      return fauxAssistantMessage("Final merged TUI answer.");
    }
    if (text.includes("SECRET_PLAN_JSON_PAYLOAD")) {
      return fauxAssistantMessage("Plan steps complete.");
    }
    return fauxAssistantMessage(`Answered: ${text}`);
  }, { withSubagents: true });
  await f.router.start();

  // 1. Brand-new TUI thread: opening prompt goes into root, answer mirrors into thread.
  const conv = await f.h.createConversation({
    ownership: { kind: "ownerless" },
    agent: await f.host.defaults(f.repo, f.ctx),
  }, f.ctx);
  await (await conv.submit({ type: "input", content: "Start from TUI" }, f.ctx)).wait(f.ctx);
  await waitFor(() => f.adapter.roots.length === 1 && f.adapter.posts.length === 1, "initial TUI answer mirrored");
  assert.equal(f.adapter.posts[0].text, "Answered: Start from TUI");

  // 2. Slack-originated turn in that thread: must NOT echo Slack prompt as *[TUI]* and posts answer once.
  const link = (await f.h.snapshot(ChannelLinkDoc, conv.id, f.ctx)).binding;
  await f.adapter.emit({
    kind: "message",
    eventId: "sl1",
    requestId: `slack:T1:${link.containerId}:10.1`,
    platform: "slack",
    containerId: link.containerId,
    threadId: link.threadId,
    messageId: "10.1",
    author: { id: "UOWNER" },
    text: "Hello from Slack",
    attachments: [],
    timestampMs: Date.now(),
  });
  await waitFor(() => f.adapter.posts.some(p => p.text === "Answered: Hello from Slack"), "slack reply");
  await delay(100);
  assert.ok(!f.adapter.posts.some(p => p.sender === "user" && p.text.includes("Hello from Slack")), "no Slack echo");
  assert.equal(f.adapter.posts.filter(p => p.text === "Answered: Hello from Slack").length, 1);

  // 3. TUI turn with subagent onYield merge: never leaks hush.subagent.results and posts ONLY final merged answer once.
  await (await conv.submit({ type: "input", content: "Run subagent from TUI" }, f.ctx)).wait(f.ctx);
  await waitFor(() => f.adapter.posts.some(p => p.text === "Final merged TUI answer."), "merged TUI answer");
  await delay(100);
  assert.ok(!f.adapter.posts.some(p => p.text.includes("Subagent results")), "must never leak hush.subagent.results");
  assert.ok(!f.adapter.posts.some(p => p.text === "Interim pre-merge note"), "must not post interim pre-merge assistant entry");
  assert.equal(f.adapter.posts.filter(p => p.text === "Final merged TUI answer.").length, 1);

  // 4. planChatKind entry mirrors ONLY its short display heading, never raw model JSON.
  await (await conv.submit({
    type: "input",
    content: "{\"plan\":\"SECRET_PLAN_JSON_PAYLOAD\",\"steps\":[1,2,3]}",
    entry: { kind: planChatKind, data: { planId: "p1", revision: 1, timestampMs: Date.now(), text: "Plan run: 2 steps" } },
  }, f.ctx)).wait(f.ctx);
  await waitFor(() => f.adapter.posts.some(p => p.text === "Plan steps complete."), "plan reply mirrored");
  assert.ok(f.adapter.posts.some(p => p.text.includes("Plan run: 2 steps")), "plan display heading mirrored");
  assert.ok(!f.adapter.posts.some(p => p.text.includes("SECRET_PLAN_JSON_PAYLOAD")), "raw plan model JSON must never leak");

  // 5. pi.reset handoff must NOT be mirrored as a user prompt; scheduled submission labels [Scheduled].
  await conv.reset("INTERNAL_RESET_HANDOFF_TEXT", f.ctx);
  await (await conv.submit({ type: "input", content: "Run nightly check", requestId: "hush-schedule-occ-1" }, f.ctx)).wait(f.ctx);
  await waitFor(() => f.adapter.posts.some(p => p.text === "Answered: Run nightly check"), "scheduled answer");
  await delay(80);
  assert.ok(!f.adapter.posts.some(p => p.text.includes("INTERNAL_RESET_HANDOFF_TEXT")), "pi.reset handoff must not leak");
  assert.ok(f.adapter.posts.some(p => p.sender === "scheduled" && p.text === "Run nightly check"));
});

test("TUI turn steered by Slack settles to one answerEntryId and posts once; continue submission mirrors cleanly", { timeout: 20_000 }, async t => {
  const toolStarted = Promise.withResolvers();
  const toolGate = Promise.withResolvers();
  t.after(() => toolGate.resolve());

  const waitTool = defineTool({
    name: "wait_tool",
    description: "Pause on gate",
    parameters: { type: "object", properties: {} },
    execute: async () => {
      toolStarted.resolve();
      await toolGate.promise;
      return { output: [{ type: "text", text: "ok" }] };
    },
  });

  let failOnce = false;
  const f = await setupMirrorFixture(t, async ({ messages }) => {
    const last = messages.findLast(m => m.role !== "system");
    if (textOf(last) === "TUI start with tool") {
      return fauxAssistantMessage([fauxToolCall("wait_tool", {}, { id: "wt1" })], { stopReason: "toolUse" });
    }
    if (textOf(last) === "Fail then continue") {
      if (!failOnce) {
        failOnce = true;
        throw new Error("HTTP 503 overloaded");
      }
      return fauxAssistantMessage("Continued answer!");
    }
    const users = messages.filter(m => m.role === "user").map(textOf);
    return fauxAssistantMessage(`Steered combined: ${users.slice(-2).join(" + ")}`);
  }, { extraTools: [waitTool] });
  await f.router.start();

  // Bind a thread first.
  const conv = await f.h.createConversation({
    ownership: { kind: "ownerless" },
    agent: await f.host.defaults(f.repo, f.ctx),
  }, f.ctx);
  await (await conv.submit({ type: "input", content: "Init" }, f.ctx)).wait(f.ctx);
  await waitFor(() => f.adapter.roots.length === 1 && f.adapter.posts.length === 1, "bound");
  const link = (await f.h.snapshot(ChannelLinkDoc, conv.id, f.ctx)).binding;

  // TUI starts a tool turn; Slack steers it mid-tool.
  const tuiSub = await conv.submit({ type: "input", content: "TUI start with tool" }, f.ctx);
  await toolStarted.promise;

  await f.adapter.emit({
    kind: "message",
    eventId: "st-sl",
    requestId: `slack:T1:${link.containerId}:20.1`,
    platform: "slack",
    containerId: link.containerId,
    threadId: link.threadId,
    messageId: "20.1",
    author: { id: "UOWNER" },
    text: "Slack steer",
    attachments: [],
    timestampMs: Date.now(),
  });
  toolGate.resolve();
  await tuiSub.wait(f.ctx);

  await waitFor(() => f.adapter.posts.some(p => p.text === "Steered combined: TUI start with tool + Slack steer"), "steered combined answer");
  await delay(100);
  assert.equal(
    f.adapter.posts.filter(p => p.text === "Steered combined: TUI start with tool + Slack steer").length,
    1,
    "TUI + Slack steer sharing answerEntryId must post exactly once",
  );

  // Failed turn followed by a `continue` submission (no user entry) mirrors failure + continued answer.
  await (await conv.submit({ type: "input", content: "Fail then continue" }, f.ctx)).wait(f.ctx);
  await waitFor(() => f.adapter.fails.length >= 1, "failed turn mirrored");
  await (await conv.submit({ type: "continue" }, f.ctx)).wait(f.ctx);
  await waitFor(() => f.adapter.posts.some(p => p.text === "Continued answer!"), "continue answer mirrored");
});

test("restart catch-up mirrors TUI turns that settled while router was stopped", { timeout: 25_000 }, async t => {
  const dir = await realpath(await mkdtemp("/tmp/hush-channels-mirror-restart-"));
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
      enabled: true, botToken: "xoxb-t", appToken: "xapp-t", ownerUserId: "UOWNER",
      allowedUserIds: ["UOWNER"], private: true, channels: {},
    },
  };

  const open = async () => {
    const faux = fauxProvider();
    const models = createModels();
    models.setProvider(faux.provider);
    faux.setResponses(Array(16).fill(({ messages }) => {
      const last = messages.findLast(m => m.role === "user");
      return fauxAssistantMessage(`Ack: ${textOf(last)}`);
    }));
    const storage = await openNodeSqliteStorage(dbPath);
    const h = await Harness.open(storage, {
      models, registry: createRegistry(), env: () => new LocalEnvironment(repo),
      settings: { compaction: { enabled: false }, retry: { enabled: false } },
    }, ctx);
    const host = {
      defaults: async cwd => ({ extensions: [], tools: null, cwd: cwd ?? repo, model: { provider: "faux", modelId: "faux-1" }, thinkingLevel: "off", compaction: { enabled: false } }),
      prepare: async ({ cwd, text }, c) => { await trust.require(cwd ?? repo, c.abortSignal); return { text }; },
      requireModel: async () => {},
    };
    const adapter = new MirrorFakeAdapter();
    const router = new ChannelRouter({ harness: h, storage, host, trust, resolveDirectory: c => c ?? repo, config, adapters: [adapter] });
    return { h, host, adapter, router };
  };

  // Boot 1: bind a TUI thread, then stop router while a second TUI turn runs & settles.
  const b1 = await open();
  await b1.router.start();
  const conv1 = await b1.h.createConversation({ ownership: { kind: "ownerless" }, agent: await b1.host.defaults(repo, ctx) }, ctx);
  await (await conv1.submit({ type: "input", content: "Turn 1" }, ctx)).wait(ctx);
  await waitFor(() => b1.adapter.roots.length === 1 && b1.adapter.posts.length === 1, "turn 1 mirrored");
  await b1.router.stop();

  // Turn 2 settles with router offline.
  await (await conv1.submit({ type: "input", content: "Turn 2 offline" }, ctx)).wait(ctx);
  await b1.h.close(ctx);

  // Boot 2: startup catch-up mirrors Turn 2 prompt + answer.
  const b2 = await open();
  await b2.router.start();
  await waitFor(() => b2.adapter.posts.some(p => p.text === "Ack: Turn 2 offline"), "boot2 caught up Turn 2");
  assert.ok(b2.adapter.posts.some(p => p.sender === "user" && p.text === "Turn 2 offline"));
  await b2.router.stop();
  await b2.h.close(ctx);

  // Boot 3: zero duplicate posts on next restart.
  const b3 = await open();
  await b3.router.start();
  await delay(100);
  assert.equal(b3.adapter.posts.length, 0);
  await b3.router.stop();
  await b3.h.close(ctx);
});
