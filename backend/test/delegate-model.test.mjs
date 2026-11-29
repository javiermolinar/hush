import assert from "node:assert/strict";
import { mkdir, mkdtemp, realpath, rm } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { BACKGROUND_CONTEXT, withAbortSignal } from "@earendil-works/chord/context";
import { createModels, fauxAssistantMessage, fauxProvider, fauxToolCall } from "@earendil-works/pi-ai";
import { getSupportedThinkingLevels } from "@earendil-works/pi-ai/models";
import { AgentDoc, createRegistry, Harness, MemoryStorage } from "@earendil-works/pi-durable";
import { delegateModels } from "../../dist/backend/src/delegate-model.js";
import { modelToolOffer } from "../../dist/backend/src/model-tools.js";
import { LocalEnvironment } from "../../dist/backend/src/resources.js";
import { Subagents } from "../../dist/backend/src/subagents.js";
import { ToolPolicy } from "../../dist/backend/src/tool-policy.js";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";

const textOf = value => {
  const content = typeof value === "string" ? value : value?.content;
  return typeof content === "string" ? content : (content ?? []).flatMap(b => b.type === "text" ? [b.text] : []).join("");
};
const first = { provider: "faux", modelId: "faux-1" }, second = { provider: "faux", modelId: "faux-2" };

function runtime(t, extra = []) {
  const faux = fauxProvider({ models: [
    { id: "faux-1", name: "Fixture Chat" },
    { id: "faux-2", name: "Kimi 3.1", reasoning: true },
    ...extra,
  ] }), models = createModels();
  models.setProvider(faux.provider);
  return { faux, models };
}

test("model selection resolves exact IDs and display names, and rejects others", { timeout: 10_000 }, async t => {
  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  const { models } = runtime(t, [{ id: "faux-nameless" }]);
  const asked = [];
  const resolver = delegateModels(() => models, async (ref, level) => { asked.push([ref, level]); });
  const choose = (argument, base = { model: first, thinking: "off" }, thinking) => resolver.choose(argument, base, thinking, ctx.abortSignal);
  assert.deepEqual(await choose("faux/faux-2"), { model: second, thinking: "off" }, "an exact provider/modelId");
  assert.deepEqual(await choose("Kimi 3.1"), { model: second, thinking: "off" }, "an unambiguous display name");
  assert.deepEqual(await choose("faux-2"), { model: second, thinking: "off" }, "a model ID");
  const unknown = await choose("Kimi 4.0");
  assert.match(unknown.error, /Unknown model "Kimi 4\.0"/);
  assert.match(unknown.error, /Close matches: Kimi 3\.1 \(faux\/faux-2\)/);
  assert.doesNotMatch(unknown.error, /Fixture Chat/, "no prompt-sized catalog");
  assert.doesNotMatch(unknown.error, /faux\/faux-nameless/, "an unnamed model is not a close match for everything");
  assert.match((await choose("")).error, /installed model/);
  assert.deepEqual(asked.at(-1), [second, "off"], "the effective pair is validated");
});

test("a failed credential check is not reported as ambiguity", { timeout: 10_000 }, async t => {
  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  const { models } = runtime(t, [{ id: "faux-3", name: "Same" }, { id: "faux-4", name: "Same" }]);
  models.checkAuth = async () => { throw new Error("temporary failure"); };
  const resolver = delegateModels(() => models, async () => {});
  const out = await resolver.choose("Same", { model: first, thinking: "off" }, undefined, ctx.abortSignal);
  assert.match(out.error, /Could not check the credentials/);
  assert.doesNotMatch(out.error, /ambiguous/);
});

test("ambiguous names and unsupported thinking fail with the options", { timeout: 10_000 }, async t => {
  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  const { models } = runtime(t, [{ id: "faux-3", name: "Same" }, { id: "faux-4", name: "Same" }]);
  const resolver = delegateModels(() => models, async () => {});
  const ambiguous = await resolver.choose("Same", { model: first, thinking: "off" }, undefined, ctx.abortSignal);
  assert.match(ambiguous.error, /ambiguous/);
  assert.match(ambiguous.error, /faux\/faux-3/);
  assert.match(ambiguous.error, /faux\/faux-4/);
  const { models: plain } = runtime(t);
  const base = { model: first, thinking: "max" };
  const supported = getSupportedThinkingLevels(plain.getModel("faux", "faux-1")).join(", ");
  const inherited = await delegateModels(() => plain, async () => {})
    .choose("faux/faux-1", base, undefined, ctx.abortSignal);
  if (getSupportedThinkingLevels(plain.getModel("faux", "faux-1")).includes("max")) {
    assert.deepEqual(inherited, { model: first, thinking: "max" });
  } else {
    assert.match(inherited.error, /Thinking level "max" is not supported by Fixture Chat \(faux\/faux-1\)/);
    assert.ok(inherited.error.includes(supported));
  }
  const explicit = await delegateModels(() => plain, async (ref, level) => { assert.deepEqual([ref, level], [first, "max"]); })
    .choose(undefined, base, "max", ctx.abortSignal);
  assert.deepEqual(explicit, { model: first, thinking: "max" }, "explicit thinking without a model override is validated");
});

test("missing credentials fail before the worker starts", { timeout: 10_000 }, async t => {
  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  const { models } = runtime(t);
  const result = await delegateModels(() => models, async () => { throw new Error("no credentials"); })
    .choose("Kimi 3.1", { model: first, thinking: "off" }, undefined, ctx.abortSignal);
  assert.match(result.error, /credentials for Kimi 3\.1 \(faux\/faux-2\) are unavailable/);
});

// A real subagent tool over a two-model fixture: the resolved pair is pinned
// in the worker intent and the child runs on the selected model.
async function fixture(t, answer, validate) {
  const dir = await realpath(await mkdtemp("/tmp/hush-delegate-model-"));
  const repo = join(dir, "repo"), agentDir = join(dir, ".hush");
  await mkdir(repo, { recursive: true });
  await mkdir(agentDir, { mode: 0o700 });
  const trust = new WorkspaceTrust(agentDir);
  await trust.change(repo, "grant", t.signal);
  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  let h;
  const policy = new ToolPolicy(() => h, trust, value => value ?? repo, [agentDir]);
  const promptExtension = { name: "fixture-subagent-prompt", hooks: [modelToolOffer(() => h, policy)] };
  const coding = { name: "fixture-subagent-tools" };
  const { faux, models } = runtime(t);
  faux.setResponses(Array(16).fill(answer));
  const service = new Subagents(() => h, trust, policy, promptExtension, coding, undefined, () => models, validate);
  const registry = createRegistry();
  for (const extension of [promptExtension, service.extension, coding]) registry.install(extension);
  h = await Harness.open(new MemoryStorage(), { models, registry,
    env: () => new LocalEnvironment(repo), settings: { compaction: { enabled: false }, retry: { enabled: false } } }, ctx);
  const parent = await h.root(ctx, { agent: { cwd: repo, model: first, thinkingLevel: "off" } });
  t.after(async () => { await h.close(ctx); await rm(dir, { recursive: true, force: true }); });
  return { h, ctx, parent, service, models };
}

test("a subagent pins the selected model, and keeps the parent's otherwise", { timeout: 15_000 }, async t => {
  let selected;
  const f = await fixture(t, ({ messages }, _options, _state, model) => {
    const last = messages.findLast(m => m.role !== "system");
    const said = textOf(last);
    if (last.role === "toolResult") return fauxAssistantMessage("Parent done.");
    if (said === "go") return fauxAssistantMessage([
      fauxToolCall("subagent", { prompt: "Selected.", read_only: true, model: "Kimi 3.1" }, { id: "selected" }),
      fauxToolCall("subagent", { prompt: "Inherited.", read_only: true }, { id: "inherited" }),
    ], { stopReason: "toolUse" });
    if (said === "Selected.") selected = model.id;
    return fauxAssistantMessage(`${said} done.`);
  }, async () => {});
  assert.equal((await (await f.parent.submit({ type: "input", content: "go" }, f.ctx)).wait(f.ctx)).status, "done");
  for (let i = 0; i < 600; i++) {
    const states = await f.h.commit(async tx => (await tx.scanTasks({ conversationId: f.parent.id, kind: "hush.subagent" }, 8)).items.map(task => task.state.status), f.ctx);
    if (states.length === 2 && states.every(state => state === "terminal") && selected) break;
    await new Promise(resolve => setTimeout(resolve, 5));
  }
  const workers = await f.h.commit(async tx => (await tx.scanTasks({ conversationId: f.parent.id, kind: "hush.subagent", order: "ascending" }, 8)).items, f.ctx);
  assert.equal(workers.length, 2);
  // Parallel calls commit in either order; match the worker by its prompt.
  const pinned = workers.find(worker => worker.input.prompt === "Selected.");
  const kept = workers.find(worker => worker.input.prompt === "Inherited.");
  assert.ok(pinned && kept);
  assert.deepEqual(pinned.input.model, second, "the worker intent pins the resolved pair");
  assert.equal(pinned.input.thinking, "off");
  assert.deepEqual(kept.input.model, first, "an omitted model keeps the parent's");
  assert.equal(selected, "faux-2", "the selected model served the worker's request");
  const child = await f.h.commit(async tx => (await tx.scanConversations({ ownerTaskId: pinned.id }, 1)).items[0], f.ctx);
  assert.deepEqual((await f.h.snapshot(AgentDoc, child.id, f.ctx)).model, second);
});

test("a subagent start with unavailable credentials fails clearly", { timeout: 10_000 }, async t => {
  const f = await fixture(t, ({ messages }) => {
    const last = messages.findLast(m => m.role !== "system");
    if (last.role === "toolResult") return fauxAssistantMessage("Parent done.");
    return fauxAssistantMessage(fauxToolCall("subagent", { prompt: "Work.", read_only: true, model: "Kimi 3.1" }), { stopReason: "toolUse" });
  }, async () => { throw new Error("no credentials"); });
  const input = await f.parent.submit({ type: "input", content: "go" }, f.ctx);
  await input.wait(f.ctx);
  const { items } = await f.parent.entries({}, 8, undefined, f.ctx);
  const result = items.find(e => e.model?.[0]?.toolName === "subagent")?.model[0];
  assert.ok(result);
  assert.equal(result.isError, true);
  assert.match(textOf(result), /credentials for Kimi 3\.1/);
  assert.equal((await f.h.commit(async tx => (await tx.scanTasks({ conversationId: f.parent.id, kind: "hush.subagent" }, 4)).items, f.ctx)).length, 0,
    "no worker is created");
});
