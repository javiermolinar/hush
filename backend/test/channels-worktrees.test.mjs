import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { mkdir, mkdtemp, realpath, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { promisify } from "node:util";
import { BACKGROUND_CONTEXT, withAbortSignal } from "@earendil-works/chord/context";
import { createModels, fauxAssistantMessage, fauxProvider, fauxToolCall } from "@earendil-works/pi-ai";
import { createRegistry, Harness, MemoryStorage } from "@earendil-works/pi-durable";
import { channelPrompt } from "../../dist/backend/src/channels/prompt.js";
import { ChannelRouter } from "../../dist/backend/src/channels/router.js";
import { ChannelLinkDoc, ThreadBindingDoc } from "../../dist/backend/src/channels/state.js";
import { modelToolOffer } from "../../dist/backend/src/model-tools.js";
import { LocalEnvironment } from "../../dist/backend/src/resources.js";
import { ThreadPresentationDoc } from "../../dist/backend/src/thread-presentation.js";
import { threadStart } from "../../dist/backend/src/thread-start.js";
import { ToolPolicy } from "../../dist/backend/src/tool-policy.js";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";
import { ThreadWorktrees } from "../../dist/backend/src/worktrees.js";

const exec = promisify(execFile);

const textOf = value => {
  const content = typeof value === "string" ? value : value?.content;
  return typeof content === "string" ? content : (content ?? []).flatMap(b => b.type === "text" ? [b.text] : []).join("");
};

async function waitFor(fn, label, timeoutMs = 10_000) {
  for (const deadline = Date.now() + timeoutMs; Date.now() < deadline; await delay(15)) {
    const out = await fn();
    if (out) return out;
  }
  assert.fail(`timed out waiting for: ${label}`);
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

test("worktree prompt guidance distinguishes shared vs managed checkout and thread_start links child Slack thread to parent", { timeout: 25_000 }, async t => {
  const dir = await realpath(await mkdtemp("/tmp/hush-channels-wt-"));
  const repo = join(dir, "repo");
  const agentDir = join(dir, ".hush");
  const dataDir = join(agentDir, "runtime");
  await initGitRepo(repo);
  await mkdir(agentDir, { mode: 0o700 });
  await mkdir(dataDir, { mode: 0o700 });
  t.after(() => rm(dir, { recursive: true, force: true }));

  const trust = new WorkspaceTrust(agentDir);
  await trust.change(repo, "grant", t.signal);
  const worktrees = new ThreadWorktrees(dataDir, trust);
  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);

  let h;
  const seenSectionsByThread = new Map();
  const policy = new ToolPolicy(() => h, trust, v => v ?? repo, [agentDir, dataDir]);
  const promptExt = {
    name: "hush-standalone-prompt",
    hooks: [modelToolOffer(() => h, policy), channelPrompt(() => h)],
  };

  const faux = fauxProvider();
  const models = createModels();
  models.setProvider(faux.provider);

  const defaults = async cwd => ({
    extensions: [promptExt, startExt],
    tools: null,
    cwd: cwd ?? repo,
    model: { provider: "faux", modelId: "faux-1" },
    thinkingLevel: "off",
    compaction: { enabled: false },
  });

  const startExt = threadStart({
    harness: () => h,
    policy,
    trust,
    defaults: (cwd, c) => defaults(cwd, c),
    requireModel: () => async () => {},
    models: () => models,
    validate: async () => {},
    worktrees: () => worktrees,
  });

  faux.setResponses(Array(32).fill(async ({ messages }) => {
    const sys = messages.findLast(m => m.role === "system");
    const last = messages.findLast(m => m.role !== "system");
    const text = textOf(last);
    if (sys?.sections?.hushChannel) {
      const bucket = text.includes("Work in isolated branch") ? "child" : "parent";
      const arr = seenSectionsByThread.get(bucket) ?? [];
      arr.push(sys.sections.hushChannel);
      seenSectionsByThread.set(bucket, arr);
    }
    if (text === "Spawn isolated task") {
      return fauxAssistantMessage([
        fauxToolCall("thread_start", { prompt: "Work in isolated branch", worktree: "new" }, { id: "ts1" }),
      ], { stopReason: "toolUse" });
    }
    if (last.role === "toolResult") {
      return fauxAssistantMessage("Spawned isolated worktree thread.");
    }
    return fauxAssistantMessage(`Done: ${text}`);
  }));

  const registry = createRegistry();
  registry.install(promptExt);
  registry.install(startExt);

  const storage = new MemoryStorage();
  h = await Harness.open(storage, {
    models,
    registry,
    env: ({ cwd }) => new LocalEnvironment(cwd ?? repo),
    settings: { compaction: { enabled: false }, retry: { enabled: false } },
  }, ctx);
  t.after(() => h.close(ctx));

  const containers = [];
  const roots = [];
  const posts = [];
  let seq = 0;
  let onEvent;
  const adapter = {
    platform: "slack",
    capabilities: { canProvisionContainer: true, canEditMessages: false, canReact: false, maxTextChars: 3900 },
    start: async cb => { onEvent = cb; },
    stop: async () => {},
    ensureContainer: async input => {
      const id = `CW${++seq}`;
      containers.push({ ...input, containerId: id });
      return { containerId: id, name: input.name, created: true };
    },
    inspectContainer: async () => ({ exists: true, archived: false, shared: false, name: "repo" }),
    postRoot: async (containerId, text) => {
      const ts = `1700005000.${++seq}`;
      roots.push({ containerId, text, threadId: ts, messageId: ts });
      return { threadId: ts, messageId: ts };
    },
    openResponse: async target => ({
      ack: async () => {},
      setActivity: async () => {},
      updatePreview: async () => {},
      complete: async f => { posts.push({ target, text: f.text }); },
      fail: async reason => { posts.push({ target, error: reason }); },
    }),
  };

  const router = new ChannelRouter({
    harness: h,
    storage,
    runtime: models,
    worktrees,
    host: {
      defaults,
      prepare: async ({ cwd, text }, c) => { await trust.require(cwd ?? repo, c.abortSignal); return { text, agent: { extensions: [promptExt, startExt], tools: null } }; },
      requireModel: async () => {},
    },
    trust,
    resolveDirectory: c => c ?? repo,
    config: {
      enabled: true,
      excludePaths: [],
      backfill: { enabled: false, maxWorkspaces: 10, maxThreadsPerWorkspace: 5, maxAgeDays: 14, mode: "summary" },
      slack: { enabled: true, botToken: "xoxb-t", appToken: "xapp-t", ownerUserId: "UOWNER", allowedUserIds: ["UOWNER"], private: true, channels: { CPARENT: repo } },
    },
    adapters: [adapter],
  });
  t.after(() => router.stop());
  await router.start();

  // Parent message on shared checkout triggers `thread_start({ worktree: "new" })`.
  await onEvent({
    kind: "message",
    eventId: "p1",
    requestId: "slack:T1:CPARENT:10.1",
    platform: "slack",
    containerId: "CPARENT",
    messageId: "10.1",
    author: { id: "UOWNER" },
    text: "Spawn isolated task",
    attachments: [],
    timestampMs: Date.now(),
  });

  // Wait for parent answer + child root posted in workspace channel + cross-link notice in parent thread.
  await waitFor(() =>
    posts.some(p => p.text === "Spawned isolated worktree thread.") &&
    roots.length === 1 &&
    posts.some(p => p.target.threadId === "10.1" && /Started linked thread \d+/.test(p.text ?? "")),
    "child worktree thread linked to Slack and parent cross-linked",
  );

  // Verify parent prompt section advertised shared checkout guidance.
  const parentSections = seenSectionsByThread.get("parent") ?? [];
  assert.ok(parentSections.length >= 1);
  assert.match(parentSections[0], /shared workspace directory/);
  assert.match(parentSections[0], /thread_start\(\{ worktree: "new"/);

  // Verify child root message carries worktree branch & parent thread reference.
  const parentId = (await h.snapshot(ThreadBindingDoc, "slack:CPARENT:10.1", ctx)).binding.hushThreadId;
  assert.match(roots[0].text, /worktree: hush\//);
  assert.match(roots[0].text, new RegExp(`from thread ${parentId}`));

  // Follow up inside the newly linked child Slack thread -> prompt section advertises isolated managed worktree!
  await onEvent({
    kind: "message",
    eventId: "c1",
    requestId: "slack:T1:CPARENT:10.2",
    platform: "slack",
    containerId: "CPARENT",
    threadId: roots[0].threadId,
    messageId: "10.2",
    author: { id: "UOWNER" },
    text: "Work in isolated branch followup",
    attachments: [],
    timestampMs: Date.now(),
  });
  await waitFor(() => posts.some(p => p.text === "Done: Work in isolated branch followup"), "child followup settled");

  const childSections = seenSectionsByThread.get("child") ?? [];
  assert.ok(childSections.length >= 1);
  assert.match(childSections.at(-1), /isolated managed worktree \(hush\//);
});
