import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { mkdir, mkdtemp, realpath, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { promisify } from "node:util";
import { BACKGROUND_CONTEXT, withAbortSignal } from "@earendil-works/chord/context";
import { createModels, fauxAssistantMessage, fauxProvider } from "@earendil-works/pi-ai";
import { AgentDoc, createRegistry, Harness, LiveDoc, MemoryStorage } from "@earendil-works/pi-durable";
import { ChannelRouter } from "../../dist/backend/src/channels/router.js";
import { isPathExcluded } from "../../dist/backend/src/channels/config.js";
import { ChannelLinkDoc, ThreadBindingDoc } from "../../dist/backend/src/channels/state.js";
import { LocalEnvironment } from "../../dist/backend/src/resources.js";
import { ThreadPresentationDoc } from "../../dist/backend/src/thread-presentation.js";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";
import { ThreadWorktrees } from "../../dist/backend/src/worktrees.js";

const exec = promisify(execFile);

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

class CmdFakeAdapter {
  platform = "slack";
  capabilities = { canProvisionContainer: true, canEditMessages: true, canReact: true, maxTextChars: 3900 };
  onEvent;
  roots = [];
  posts = [];
  fails = [];
  #seq = 0;

  async start(onEvent) { this.onEvent = onEvent; }
  async stop() {}
  async inspectContainer() { return { exists: true, archived: false, shared: false, name: "repo" }; }
  async postRoot(containerId, text) {
    const ts = `1700004000.${++this.#seq}`;
    this.roots.push({ containerId, text, threadId: ts, messageId: ts });
    return { threadId: ts, messageId: ts };
  }
  async openResponse(target) {
    return {
      ack: async () => {},
      setActivity: async () => {},
      updatePreview: async () => {},
      complete: async final => { this.posts.push({ target, text: final.text }); },
      fail: async (reason, recoverable) => { this.fails.push({ target, reason, recoverable }); },
    };
  }
  emit(event) { return this.onEvent(event); }
}

async function initGitRepo(dir) {
  await mkdir(dir, { recursive: true });
  await exec("git", ["init", "-b", "main"], { cwd: dir });
  await exec("git", ["config", "user.email", "test@example.com"], { cwd: dir });
  await exec("git", ["config", "user.name", "Test"], { cwd: dir });
  await writeFile(join(dir, "README.md"), "# repo\n");
  await exec("git", ["add", "README.md"], { cwd: dir });
  await exec("git", ["commit", "-m", "init"], { cwd: dir });
}

async function setupCmdFixture(t, answer) {
  const dir = await realpath(await mkdtemp("/tmp/hush-channels-cmd-"));
  const repo = join(dir, "repo");
  const excludedSub = join(repo, "..secrets");
  const otherRepo = join(dir, "other");
  const agentDir = join(dir, ".hush");
  const dataDir = join(agentDir, "runtime");
  await initGitRepo(repo);
  await mkdir(excludedSub, { recursive: true });
  await mkdir(otherRepo, { recursive: true });
  await mkdir(agentDir, { mode: 0o700 });
  await mkdir(dataDir, { mode: 0o700 });

  const trust = new WorkspaceTrust(agentDir);
  await trust.change(repo, "grant", t.signal);
  await trust.change(otherRepo, "grant", t.signal);
  const worktrees = new ThreadWorktrees(dataDir, trust);

  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  const faux = fauxProvider({
    models: [
      { id: "faux-1", name: "Faux One", reasoning: false },
      { id: "faux-2", name: "Faux Two", reasoning: true },
    ],
  });
  const models = createModels();
  models.setProvider(faux.provider);
  faux.setResponses(Array(64).fill(answer));

  const storage = new MemoryStorage();
  const h = await Harness.open(storage, {
    models,
    registry: createRegistry(),
    env: ({ cwd }) => new LocalEnvironment(cwd ?? repo),
    settings: { compaction: { enabled: false }, retry: { enabled: false } },
  }, ctx);

  const defaults = async cwd => ({
    extensions: [],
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
      return { text };
    },
    async requireModel() {},
    async validateSelection(model, level) {
      if (!model || !models.getModel(model.provider, model.modelId)) throw new Error("unknown");
      if (model.modelId === "faux-1" && level !== "off") throw new Error("unsupported thinking");
    },
  };

  const config = {
    enabled: true,
    excludePaths: [excludedSub],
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

  const adapter = new CmdFakeAdapter();
  const router = new ChannelRouter({
    harness: h,
    storage,
    runtime: models,
    worktrees,
    host,
    trust,
    resolveDirectory: cwd => cwd ?? repo,
    config,
    adapters: [adapter],
    progressIntervalMs: 0,
  });

  t.after(async () => {
    await router.stop();
    await h.close(ctx);
    await rm(dir, { recursive: true, force: true });
  });

  return { dir, repo, excludedSub, otherRepo, dataDir, trust, worktrees, ctx, h, host, adapter, router };
}

test("!model validates selection atomically, !archive rejects busy runs and archives when idle, !compact admits compaction", { timeout: 20_000 }, async t => {
  const gate = Promise.withResolvers();
  t.after(() => gate.resolve());
  let holdNext = false;

  const f = await setupCmdFixture(t, async ({ messages }, options) => {
    const last = messages.findLast(m => m.role === "user");
    if (holdNext) {
      holdNext = false;
      await new Promise(resolve => {
        gate.promise.then(resolve);
        options?.signal?.addEventListener("abort", () => resolve(), { once: true });
      });
    }
    return fauxAssistantMessage(`OK: ${textOf(last)}`);
  });
  await f.router.start();

  // Start a bound thread in CBOUND.
  await f.adapter.emit({
    kind: "message", eventId: "m1", requestId: "slack:T1:CBOUND:1.1",
    platform: "slack", containerId: "CBOUND", messageId: "1.1",
    author: { id: "UOWNER" }, text: "hello", attachments: [], timestampMs: Date.now(),
  });
  await waitFor(() => f.adapter.posts.some(p => p.text === "OK: hello"), "first turn");
  const tid = (await f.h.snapshot(ThreadBindingDoc, "slack:CBOUND:1.1", f.ctx)).binding.hushThreadId;

  // 1. !model rejects unknown model without changing AgentDoc.
  await f.adapter.emit({
    kind: "command", eventId: "c1", platform: "slack", containerId: "CBOUND",
    threadId: "1.1", messageId: "1.2", author: { id: "UOWNER" },
    command: "model", args: "nonexistent/model", timestampMs: Date.now(),
  });
  assert.ok(f.adapter.fails.some(x => x.target.messageId === "1.2" && /Unknown model/.test(x.reason)));
  assert.equal((await f.h.snapshot(AgentDoc, tid, f.ctx)).model.modelId, "faux-1");

  // 2. !model switches to valid model + supported thinking level.
  await f.adapter.emit({
    kind: "command", eventId: "c2", platform: "slack", containerId: "CBOUND",
    threadId: "1.1", messageId: "1.3", author: { id: "UOWNER" },
    command: "model", args: "faux/faux-2 high", timestampMs: Date.now(),
  });
  assert.ok(f.adapter.posts.some(p => p.target.messageId === "1.3" && p.text.includes("faux/faux-2") && p.text.includes("high")));
  const afterModel = await f.h.snapshot(AgentDoc, tid, f.ctx);
  assert.equal(afterModel.model.modelId, "faux-2");
  assert.equal(afterModel.thinkingLevel, "high");

  // 3. !archive rejects while a run is active.
  holdNext = true;
  await f.adapter.emit({
    kind: "message", eventId: "m2", requestId: "slack:T1:CBOUND:1.4",
    platform: "slack", containerId: "CBOUND", threadId: "1.1", messageId: "1.4",
    author: { id: "UOWNER" }, text: "busy work", attachments: [], timestampMs: Date.now(),
  });
  await waitFor(async () => !!(await f.h.snapshot(LiveDoc, tid, f.ctx))?.run, "run active");

  await f.adapter.emit({
    kind: "command", eventId: "c3", platform: "slack", containerId: "CBOUND",
    threadId: "1.1", messageId: "1.5", author: { id: "UOWNER" },
    command: "archive", args: "", timestampMs: Date.now(),
  });
  assert.ok(f.adapter.fails.some(x => x.target.messageId === "1.5" && /Cannot archive/.test(x.reason)));

  gate.resolve();
  await waitFor(() => f.adapter.posts.some(p => p.text === "OK: busy work"), "busy work settled");

  // 4. !compact starts compaction task cleanly.
  await f.adapter.emit({
    kind: "command", eventId: "c4", platform: "slack", containerId: "CBOUND",
    threadId: "1.1", messageId: "1.6", author: { id: "UOWNER" },
    command: "compact", args: "keep decisions", timestampMs: Date.now(),
  });
  assert.ok(f.adapter.posts.some(p => p.target.messageId === "1.6" && /Compaction started/.test(p.text)));

  // Wait for compaction to settle, then !archive succeeds.
  await waitFor(async () => !((await f.h.snapshot(LiveDoc, tid, f.ctx))?.compactions?.length), "compaction settled");
  await f.adapter.emit({
    kind: "command", eventId: "c5", platform: "slack", containerId: "CBOUND",
    threadId: "1.1", messageId: "1.7", author: { id: "UOWNER" },
    command: "archive", args: "", timestampMs: Date.now(),
  });
  assert.ok(f.adapter.posts.some(p => p.target.messageId === "1.7" && /archived/.test(p.text)));
  assert.equal((await f.h.snapshot(ThreadPresentationDoc, tid, f.ctx))?.archived, true);
});

test("!threads, !attach workspace/trust enforcement, and !wt managed Git worktree creation", { timeout: 25_000 }, async t => {
  const f = await setupCmdFixture(t, async ({ messages }) => {
    const last = messages.findLast(m => m.role === "user");
    return fauxAssistantMessage(`WT reply: ${textOf(last)}`);
  });

  // Create one local thread in `repo`, one in excluded subdir `repo/..secrets`, and one in `otherRepo` BEFORE starting router.
  const localConv = await f.h.createConversation({ ownership: { kind: "ownerless" }, agent: await f.host.defaults(f.repo, f.ctx) }, f.ctx);
  await (await localConv.submit({ type: "input", content: "Existing local repo thread" }, f.ctx)).wait(f.ctx);
  const excludedConv = await f.h.createConversation({ ownership: { kind: "ownerless" }, agent: await f.host.defaults(f.excludedSub, f.ctx) }, f.ctx);
  await (await excludedConv.submit({ type: "input", content: "Secret subdir thread" }, f.ctx)).wait(f.ctx);
  const otherConv = await f.h.createConversation({ ownership: { kind: "ownerless" }, agent: await f.host.defaults(f.otherRepo, f.ctx) }, f.ctx);
  await (await otherConv.submit({ type: "input", content: "Different workspace thread" }, f.ctx)).wait(f.ctx);

  assert.equal(isPathExcluded(join(f.repo, "..secrets"), [f.repo]), true, "child starting with .. must be excluded");
  assert.equal(isPathExcluded(f.otherRepo, [f.repo]), false);

  await f.router.start();

  // 1. !threads lists localConv and excludes otherConv and excludedConv.
  await f.adapter.emit({
    kind: "command", eventId: "t1", platform: "slack", containerId: "CBOUND",
    messageId: "2.1", author: { id: "UOWNER" }, command: "threads", args: "", timestampMs: Date.now(),
  });
  const listPost = f.adapter.posts.find(p => p.target.messageId === "2.1");
  assert.ok(listPost?.text.includes(String(localConv.id)));
  assert.ok(!listPost?.text.includes(String(excludedConv.id)), "!threads must skip excludePaths subdirs");
  assert.ok(!listPost?.text.includes(String(otherConv.id)));

  // 2. !attach rejects a thread in an excluded subdirectory AND a thread belonging to a different workspace.
  await f.adapter.emit({
    kind: "command", eventId: "t2-ex", platform: "slack", containerId: "CBOUND",
    messageId: "2.2a", author: { id: "UOWNER" }, command: "attach", args: String(excludedConv.id), timestampMs: Date.now(),
  });
  assert.ok(f.adapter.fails.some(x => x.target.messageId === "2.2a" && /excluded/i.test(x.reason)));
  await f.adapter.emit({
    kind: "command", eventId: "t2", platform: "slack", containerId: "CBOUND",
    messageId: "2.2", author: { id: "UOWNER" }, command: "attach", args: String(otherConv.id), timestampMs: Date.now(),
  });
  assert.ok(f.adapter.fails.some(x => x.target.messageId === "2.2" && /different workspace/i.test(x.reason)));

  // 3. !attach succeeds for localConv, binds it to a new Slack root thread, and replays its conversation into the thread.
  await f.adapter.emit({
    kind: "command", eventId: "t3", platform: "slack", containerId: "CBOUND",
    messageId: "2.3", author: { id: "UOWNER" }, command: "attach", args: String(localConv.id), timestampMs: Date.now(),
  });
  assert.ok(f.adapter.posts.some(p => p.target.messageId === "2.3" && p.text.includes(`Attached thread ${localConv.id}`)));
  assert.equal(f.adapter.roots.length, 1);
  assert.match(f.adapter.roots[0].text, /Existing local repo thread/);
  const attachedLink = (await f.h.snapshot(ChannelLinkDoc, localConv.id, f.ctx))?.binding;
  assert.equal(attachedLink?.threadId, f.adapter.roots[0].threadId);
  assert.ok(
    f.adapter.posts.some(p => p.target.threadId === f.adapter.roots[0].threadId && p.text === "WT reply: Existing local repo thread"),
    "!attach must replay conversation messages as thread replies",
  );

  // 4. !wt creates a managed Git worktree, marks checkout ready, binds Slack thread, and runs prompt.
  await f.adapter.emit({
    kind: "command", eventId: "t4", platform: "slack", containerId: "CBOUND",
    messageId: "2.4", author: { id: "UOWNER" }, command: "wt", args: "isolate refactor", timestampMs: Date.now(),
  });
  await waitFor(() => f.adapter.posts.some(p => p.text === "WT reply: isolate refactor"), "worktree prompt settled");
  const wtBinding = (await f.h.snapshot(ThreadBindingDoc, "slack:CBOUND:2.4", f.ctx))?.binding;
  assert.ok(wtBinding?.hushThreadId);
  const wtPres = await f.h.snapshot(ThreadPresentationDoc, wtBinding.hushThreadId, f.ctx);
  assert.equal(wtPres?.checkout?.ready, true, "managed checkout must be marked ready");
  assert.match(wtPres?.checkout?.branch ?? "", /^hush\//);
});

test("!wt post-create admission failure is permanent and never allocates twice on redelivery", { timeout: 20_000 }, async t => {
  const f = await setupCmdFixture(t, () => fauxAssistantMessage("must not replay"));
  const createWorktree = f.worktrees.create.bind(f.worktrees);
  const createConversation = f.h.createConversation.bind(f.h);
  let worktreeAllocations = 0;
  let conversationAllocations = 0;
  f.worktrees.create = async (...args) => {
    worktreeAllocations++;
    return createWorktree(...args);
  };
  f.h.createConversation = async (...args) => {
    conversationAllocations++;
    return createConversation(...args);
  };
  let failAdmission = true;
  f.host.checkAdmission = async () => {
    if (failAdmission) {
      failAdmission = false;
      throw new Error("transient_admission_after_worktree");
    }
  };
  await f.router.start();
  const event = {
    kind: "command", eventId: "wt-no-replay", platform: "slack", containerId: "CBOUND",
    messageId: "3.1", author: { id: "UOWNER" }, command: "wt", args: "allocate once", timestampMs: Date.now(),
  };

  const first = await f.adapter.emit(event);
  const outcome = first === "retryable" ? await f.adapter.emit(event) : first;
  assert.equal(outcome, "permanent");
  assert.equal(worktreeAllocations, 1, "Telegram-style retryable redelivery must not create another worktree");
  assert.equal(conversationAllocations, 1, "Telegram-style retryable redelivery must not create another conversation");
});
