import assert from "node:assert/strict";
import { mkdir, mkdtemp, realpath, rm } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { BACKGROUND_CONTEXT, withAbortSignal } from "@earendil-works/chord/context";
import { createModels, fauxAssistantMessage, fauxProvider, fauxToolCall } from "@earendil-works/pi-ai";
import { createRegistry, defineExtension, defineSignal, defineTask, Harness, MemoryStorage } from "@earendil-works/pi-durable";
import { modelToolOffer } from "../../dist/backend/src/model-tools.js";
import { LocalEnvironment } from "../../dist/backend/src/resources.js";
import { ThreadPresentationDoc } from "../../dist/backend/src/thread-presentation.js";
import { threadRead } from "../../dist/backend/src/thread-read.js";
import { ToolPolicy } from "../../dist/backend/src/tool-policy.js";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";

const model = { provider: "faux", modelId: "faux-1" };
const Wake = defineSignal({ name: "fixture.thread-read.wake", version: 1, schema: { type: "boolean" } });
const Park = defineTask({ name: "fixture-thread-read-park", version: 1, initial: () => ({ phase: "wait" }),
  phases: { wait: (task, runtime, ctx) => runtime.commit(() => ({ status: "sleeping", checkpoint: { phase: "wait" },
    signals: [Wake.key("wake")] }), ctx) } });
const fixtureTasks = defineExtension({ name: "fixture-thread-read-tasks", tasks: [Park] });
const textOf = value => {
  const content = typeof value === "string" ? value : value?.content;
  return typeof content === "string" ? content : (content ?? []).flatMap(b => b.type === "text" ? [b.text] : []).join("");
};
const at = () => Date.now();

async function fixture(t, { policyHook } = {}) {
  const dir = await realpath(await mkdtemp("/tmp/hush-thread-read-"));
  const repo = join(dir, "repo"), other = join(dir, "other"), agentDir = join(dir, ".hush");
  await mkdir(repo, { recursive: true });
  await mkdir(other, { recursive: true });
  await mkdir(agentDir, { mode: 0o700 });
  const trust = new WorkspaceTrust(agentDir);
  await trust.change(repo, "grant", t.signal);
  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  let h;
  const policy = new ToolPolicy(() => h, trust, value => value ?? repo, [agentDir]);
  if (policyHook) for (const [name, wrap] of Object.entries(policyHook)) policy[name] = wrap(policy[name].bind(policy));
  const promptExtension = { name: "fixture-thread-read-prompt", hooks: [modelToolOffer(() => h, policy)] };
  const read = threadRead({ harness: () => h, trust, policy });
  const faux = fauxProvider(), models = createModels();
  models.setProvider(faux.provider);
  const registry = createRegistry();
  for (const extension of [promptExtension, read, fixtureTasks]) registry.install(extension);
  h = await Harness.open(new MemoryStorage(), { models, registry, env: ({ cwd }) => new LocalEnvironment(cwd ?? repo),
    settings: { compaction: { enabled: false }, retry: { enabled: false } } }, ctx);
  const caller = await h.root(ctx, { agent: { cwd: repo, model } });
  t.after(async () => { await h.close(ctx); await rm(dir, { recursive: true, force: true }); });
  const target = async (cwd, entries = []) => {
    const conversation = await h.createConversation({ ownership: { kind: "ownerless" }, agent: { cwd, model } }, ctx);
    for (const entry of entries) await conversation.commit(tx => tx.appendEntry(conversation.id, entry), ctx);
    return conversation.id;
  };
  const user = (text, id) => ({ model: [{ role: "user", content: text, timestamp: at() }] });
  const answer = (text) => ({ model: [{ role: "assistant", content: [{ type: "text", text }], stopReason: "stop", timestamp: at() }] });
  const ask = async args => {
    faux.setResponses(Array(8).fill((({ messages }) => {
      const last = messages.findLast(m => m.role !== "system");
      if (last.role === "toolResult") return fauxAssistantMessage("Done.");
      return fauxAssistantMessage(fauxToolCall("thread_read", args), { stopReason: "toolUse" });
    })));
    const input = await caller.submit({ type: "input", content: "read a thread" }, ctx);
    assert.equal((await input.wait(ctx)).status, "done");
    const { items } = await caller.entries({}, 16, undefined, ctx);
    const result = items.filter(e => e.model?.[0]?.toolName === "thread_read").at(0)?.model[0];
    assert.ok(result, "thread_read must be offered and called");
    const body = textOf(result);
    let parsed;
    try { parsed = JSON.parse(body); } catch { /* an error text */ }
    return { isError: !!result.isError, body, result: parsed };
  };
  return { h, ctx, caller, target, user, answer, ask, trust, repo, other };
}

test("thread_read pages another thread's public text, oldest first", { timeout: 15_000 }, async t => {
  const f = await fixture(t);
  const entries = [];
  for (let i = 1; i <= 25; i++) entries.push(f.user(`Question ${i}`, i));
  const target = await f.target(f.repo, entries);
  const first = await f.ask({ threadId: String(target), limit: 10 });
  assert.equal(first.isError, false, first.body);
  assert.equal(first.result.threadId, String(target));
  assert.deepEqual(first.result.entries.map(e => e.text), Array.from({ length: 10 }, (_, i) => `Question ${16 + i}`));
  assert.ok(first.result.entries.every(e => e.role === "user" && /^[1-9][0-9]*$/.test(e.entryId)));
  const second = await f.ask({ threadId: String(target), limit: 10, before: first.result.before });
  assert.deepEqual(second.result.entries.map(e => e.text), Array.from({ length: 10 }, (_, i) => `Question ${6 + i}`));
  const third = await f.ask({ threadId: String(target), limit: 10, before: second.result.before });
  assert.deepEqual(third.result.entries.map(e => e.text), ["Question 1", "Question 2", "Question 3", "Question 4", "Question 5"]);
  const ids = [...first.result.entries, ...second.result.entries, ...third.result.entries].map(e => e.entryId);
  assert.equal(new Set(ids).size, 25, "pages do not overlap");
});

test("thread_read shows text and tool names, never reasoning or tool output", { timeout: 15_000 }, async t => {
  const f = await fixture(t);
  const target = await f.target(f.repo, [
    f.user("Look at the file."),
    { model: [{ role: "assistant", stopReason: "toolUse", timestamp: at(), content: [
      { type: "thinking", thinking: "private reasoning" },
      { type: "text", text: "Reading it now." },
      { type: "toolCall", id: "call-1", name: "read", arguments: { path: "secret.txt", offset: 3 } },
    ] }] },
    { model: [{ role: "toolResult", toolCallId: "call-1", toolName: "read", isError: false, timestamp: at(),
      content: [{ type: "text", text: "raw file contents" }] }] },
    f.answer("It has three lines."),
  ]);
  const read = await f.ask({ threadId: String(target) });
  assert.equal(read.isError, false, read.body);
  const all = read.result.entries.map(e => `${e.role}: ${e.text}`).join("\n");
  assert.match(all, /user: Look at the file\./);
  assert.match(all, /assistant: Reading it now\.\n\[tool: read\]/);
  assert.match(all, /assistant: It has three lines\./);
  assert.doesNotMatch(all, /private reasoning/);
  assert.doesNotMatch(all, /secret\.txt|offset/);
  assert.doesNotMatch(all, /raw file contents/);
});

test("thread_read refuses self, delegates, archived and untrusted targets as not found", { timeout: 15_000 }, async t => {
  const f = await fixture(t);
  const target = await f.target(f.repo, [f.user("Hello.")]);
  const self = await f.ask({ threadId: String(f.caller.id) });
  assert.equal(self.isError, true);
  assert.match(self.body, /Thread not found\./);
  // A delegate is task-owned.
  const delegate = await f.h.commit(async tx => {
    const owner = await tx.createConversation({ ownership: { kind: "ownerless" } });
    const task = await tx.createTask(Park, null, { ownership: { kind: "conversation" }, conversationId: owner.id });
    const worker = await tx.createConversation({ ownership: { kind: "task", taskId: task } });
    return worker.id;
  }, f.ctx);
  const denied = await f.ask({ threadId: String(delegate) });
  assert.equal(denied.isError, true);
  assert.match(denied.body, /Thread not found\./);
  // Archived.
  await f.h.commit(async tx => { (await tx.doc(ThreadPresentationDoc, target)).archived = true; }, f.ctx);
  const archived = await f.ask({ threadId: String(target) });
  assert.equal(archived.isError, true);
  assert.match(archived.body, /Thread not found\./);
  // A thread outside the caller's grant.
  await f.trust.change(f.other, "grant", t.signal);
  const outside = await f.target(f.other, [f.user("Elsewhere.")]);
  const untrusted = await f.ask({ threadId: String(outside) });
  assert.equal(untrusted.isError, true);
  assert.match(untrusted.body, /Thread not found\./);
});

test("thread_read rechecks the caller's grant before releasing a page", { timeout: 15_000 }, async t => {
  const f = await fixture(t, { policyHook: { threadReadWorkspace: original => async (...args) => {
    const workspace = await original(...args);
    await f.trust.change(f.repo, "revoke", t.signal);
    return workspace;
  } } });
  const target = await f.target(f.repo, [f.user("Secret plans.")]);
  const read = await f.ask({ threadId: String(target) });
  assert.equal(read.isError, true);
  assert.match(read.body, /Thread not found\./);
});

test("thread_read caps bytes and marks the page truncated", { timeout: 15_000 }, async t => {
  const f = await fixture(t);
  const huge = "x".repeat(40 * 1024);
  const target = await f.target(f.repo, [f.user("small first"), f.user(huge)]);
  const read = await f.ask({ threadId: String(target), limit: 10 });
  assert.equal(read.isError, false, read.body);
  assert.equal(read.result.truncated, true);
  assert.equal(read.result.entries.length, 1);
  assert.ok(Buffer.byteLength(read.result.entries[0].text) <= 32 * 1024 + 64);
  assert.match(read.result.entries[0].text, /\[Text truncated\]$/);
});
