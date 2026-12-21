import assert from "node:assert/strict";
import { mkdir, mkdtemp, realpath, rm } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { BACKGROUND_CONTEXT, withAbortSignal } from "@earendil-works/chord/context";
import { createModels, fauxAssistantMessage, fauxProvider, fauxToolCall } from "@earendil-works/pi-ai";
import { getSupportedThinkingLevels } from "@earendil-works/pi-ai/models";
import { getCurrentTools } from "@earendil-works/pi-ai/utils/transcript";
import { AgentDoc, createRegistry, Harness, MemoryStorage } from "@earendil-works/pi-durable";
import { delegateModels } from "../../dist/backend/src/delegate-model.js";
import { modelToolOffer } from "../../dist/backend/src/model-tools.js";
import { LocalEnvironment } from "../../dist/backend/src/resources.js";
import { Subagents } from "../../dist/backend/src/subagents.js";
import { ToolPolicy } from "../../dist/backend/src/tool-policy.js";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";
import { environmentEntry } from "../../dist/server/src/client-environment.js";
import { subagentMergeInput } from "../../dist/server/src/subagents.js";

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
  const explicit = await delegateModels(() => plain, async (ref, level) => { assert.deepEqual([ref, level], [first, "off"]); })
    .choose(undefined, base, "off", ctx.abortSignal);
  assert.deepEqual(explicit, { model: first, thinking: "off" }, "a supported explicit level overrides the inherited level");
});

test("missing credentials fail before the worker starts", { timeout: 10_000 }, async t => {
  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  const { models } = runtime(t);
  const result = await delegateModels(() => models, async () => { throw new Error("no credentials"); })
    .choose("Kimi 3.1", { model: first, thinking: "off" }, undefined, ctx.abortSignal);
  assert.match(result.error, /credentials for Kimi 3\.1 \(faux\/faux-2\) are unavailable/);
});

// Real tool dispatch, workspace policy and worker lifecycle over a faux provider.
async function fixture(t, answer, validate, { extra = [], trusted = true } = {}) {
  const dir = await realpath(await mkdtemp("/tmp/hush-delegate-model-"));
  const repo = join(dir, "repo"), agentDir = join(dir, ".hush");
  await mkdir(repo, { recursive: true });
  await mkdir(agentDir, { mode: 0o700 });
  const trust = new WorkspaceTrust(agentDir);
  if (trusted) await trust.change(repo, "grant", t.signal);
  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  let h;
  const policy = new ToolPolicy(() => h, trust, value => value ?? repo, [agentDir]);
  const promptExtension = { name: "fixture-subagent-prompt", hooks: [modelToolOffer(() => h, policy)] };
  const coding = { name: "fixture-subagent-tools" };
  const { faux, models } = runtime(t, extra);
  faux.setResponses(Array(16).fill(answer));
  const service = new Subagents(() => h, trust, policy, promptExtension, coding, undefined, () => models, validate);
  const registry = createRegistry();
  for (const extension of [promptExtension, service.extension, coding]) registry.install(extension);
  h = await Harness.open(new MemoryStorage(), { models, registry,
    env: () => new LocalEnvironment(repo), settings: { compaction: { enabled: false }, retry: { enabled: false } } }, ctx);
  const parent = await h.root(ctx, { agent: { cwd: repo, model: first, thinkingLevel: "off" } });
  t.after(async () => { await h.close(ctx); await rm(dir, { recursive: true, force: true }); });
  return { h, ctx, parent, models, repo, trust };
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

test("the parent discovers a model by shorthand and starts a fresh worker at the requested thinking level", { timeout: 15_000 }, async t => {
  const request = "Use Opus 5.5 to do a fresh review with high thinking.", brief = "Review the changes independently.";
  const modelId = "claude-opus-5-5", selected = { provider: "faux", modelId }, childLookup = "child-lookup";
  const f = await fixture(t, ({ messages }, _options, _state, model) => {
    const last = messages.findLast(m => m.role !== "system"), text = textOf(last);
    if (text === request) {
      assert.ok(getCurrentTools(messages).some(tool => tool.name === "model_search"));
      return fauxAssistantMessage(fauxToolCall("model_search", { query: "Opus 5.5" }), { stopReason: "toolUse" });
    }
    if (last.toolCallId === childLookup) {
      assert.equal(last.isError, true);
      return fauxAssistantMessage("Fresh review finished.");
    }
    if (last.toolName === "model_search") {
      assert.equal(last.isError, false);
      const { models } = JSON.parse(text);
      assert.equal(models.length, 1);
      const [match] = models;
      assert.equal(match.available, true);
      assert.ok(match.thinkingLevels.includes("high"));
      const model_ref = { provider: match.provider, modelId: match.modelId };
      return fauxAssistantMessage(fauxToolCall("subagent", { prompt: brief, model_ref, thinking: "high" }), { stopReason: "toolUse" });
    }
    if (text === brief) {
      assert.equal(model.id, modelId);
      assert.ok(!getCurrentTools(messages).some(tool => tool.name === "model_search" || tool.name === "subagent"));
      return fauxAssistantMessage(fauxToolCall("model_search", { query: "Opus 5.5" }, { id: childLookup }), { stopReason: "toolUse" });
    }
    if (text === subagentMergeInput) {
      const results = messages.filter(message => message.role === "user").at(-2);
      assert.match(textOf(results), /Fresh review finished/);
      return fauxAssistantMessage("Merged the fresh review.");
    }
    return fauxAssistantMessage("Waiting for the reviewer.");
  }, undefined, { extra: [{ id: modelId, reasoning: true }] });
  const auth = t.mock.method(f.models, "checkAuth");
  const input = await f.parent.submit({ type: "input", content: request }, f.ctx);
  const settled = await input.wait(f.ctx);
  assert.equal(settled.status, "done");
  assert.equal(auth.mock.callCount(), 1, "the worker's denied lookup never probes credentials");
  assert.equal(textOf((await f.h.commit(tx => tx.entry(settled.answer), f.ctx))?.model?.[0]), "Merged the fresh review.");
  const { items: workers } = await f.h.commit(tx => tx.scanTasks({ conversationId: f.parent.id, kind: "hush.subagent" }, 4), f.ctx);
  assert.equal(workers.length, 1);
  assert.equal(workers[0].input.read_only, true);
  assert.deepEqual(workers[0].input.model, selected);
  assert.equal(workers[0].input.thinking, "high");
  const child = await f.h.commit(async tx => (await tx.scanConversations({ ownerTaskId: workers[0].id }, 1)).items[0], f.ctx);
  const childAgent = await f.h.snapshot(AgentDoc, child.id, f.ctx);
  assert.deepEqual(childAgent.model, selected);
  assert.equal(childAgent.thinkingLevel, "high");
  const parentAgent = await f.h.snapshot(AgentDoc, f.parent.id, f.ctx);
  assert.deepEqual(parentAgent.model, first);
  assert.equal(parentAgent.thinkingLevel, "off");
});

test("model search is not offered in an untrusted workspace", { timeout: 10_000 }, async t => {
  const f = await fixture(t, ({ messages }) => {
    const last = messages.findLast(m => m.role !== "system");
    if (last.role === "toolResult") return fauxAssistantMessage("Parent done.");
    assert.ok(!getCurrentTools(messages).some(tool => tool.name === "model_search"));
    return fauxAssistantMessage(fauxToolCall("model_search", { query: "Kimi 3.1" }), { stopReason: "toolUse" });
  }, undefined, { trusted: false });
  const auth = t.mock.method(f.models, "checkAuth");
  const input = await f.parent.submit({ type: "input", content: "Go." }, f.ctx);
  assert.equal((await input.wait(f.ctx)).status, "done");
  assert.equal(auth.mock.callCount(), 0);
  const { items } = await f.parent.entries({}, 8, undefined, f.ctx);
  const result = items.find(e => e.model?.[0]?.toolName === "model_search")?.model[0];
  assert.equal(result?.isError, true);
});

test("an exact model reference that disappears after lookup does not switch providers", { timeout: 10_000 }, async t => {
  const validate = t.mock.fn();
  const f = await fixture(t, ({ messages }) => {
    const last = messages.findLast(m => m.role !== "system");
    if (last.toolName === "model_search") {
      const { models } = JSON.parse(textOf(last));
      assert.equal(models.length, 1);
      const { provider, modelId } = models[0];
      assert.deepEqual({ provider, modelId }, { provider: "direct", modelId: "review" });
      f.models.deleteProvider(provider);
      const model_ref = { provider, modelId };
      return fauxAssistantMessage([
        fauxToolCall("subagent", { prompt: "Check the changes.", model_ref, thinking: "off" }, { id: "stale" }),
        fauxToolCall("subagent", { prompt: "Check the changes.", model_ref, model: "Kimi 3.1" }, { id: "both" }),
      ], { stopReason: "toolUse" });
    }
    if (last.role === "toolResult") return fauxAssistantMessage("No worker started.");
    return fauxAssistantMessage(fauxToolCall("model_search", { query: "direct/review" }), { stopReason: "toolUse" });
  }, validate);
  f.models.setProvider(fauxProvider({ provider: "direct", models: [{ id: "review" }] }).provider);
  f.models.setProvider(fauxProvider({ provider: "relay", models: [{ id: "direct/review" }] }).provider);
  const input = await f.parent.submit({ type: "input", content: "Review via direct." }, f.ctx);
  assert.equal((await input.wait(f.ctx)).status, "done");
  const { items } = await f.parent.entries({}, 16, undefined, f.ctx);
  const results = items.flatMap(e => e.model ?? []).filter(message => message.toolName === "subagent");
  assert.deepEqual(results.map(r => [r.toolCallId, r.isError]).sort(), [["both", true], ["stale", true]]);
  assert.match(textOf(results.find(r => r.toolCallId === "stale")), /Model direct\/review is not installed/);
  assert.match(textOf(results.find(r => r.toolCallId === "both")), /Pass either model or model_ref/);
  assert.equal(validate.mock.callCount(), 0);
  assert.deepEqual((await f.h.commit(tx => tx.scanTasks({ conversationId: f.parent.id, kind: "hush.subagent" }, 4), f.ctx)).items, []);
});

test("an earlier search declaration is hidden on pane-only input and inputless Continue", { timeout: 10_000 }, async t => {
  let phase = "ordinary";
  const hasSearch = messages => messages.some(m => m.role === "system" && m.toolsAdded?.some(tool => tool.name === "model_search"));
  const f = await fixture(t, ({ messages }) => {
    const last = messages.findLast(m => m.role !== "system");
    if (phase === "ordinary") {
      assert.ok(hasSearch(messages));
      return fauxAssistantMessage("", { stopReason: "error", errorMessage: "Fixture failure" });
    }
    assert.ok(!hasSearch(messages), `no positional declaration on ${phase}`);
    if (last.role === "toolResult" && last.toolCallId === phase) {
      assert.equal(last.isError, true);
      return fauxAssistantMessage("Search denied.");
    }
    return fauxAssistantMessage(fauxToolCall("model_search", { query: "Kimi 3.1" }, { id: phase }), { stopReason: "toolUse" });
  });
  const auth = t.mock.method(f.models, "checkAuth");
  const ordinary = await f.parent.submit({ type: "input", content: "Ordinary input." }, f.ctx);
  assert.equal((await ordinary.wait(f.ctx)).status, "unanswered");
  assert.ok(hasSearch((await f.parent.entries({}, 16, undefined, f.ctx)).items.flatMap(e => e.model ?? [])), "stored history has the earlier offer");
  phase = "continue";
  assert.equal((await (await f.parent.submit({ type: "continue" }, f.ctx)).wait(f.ctx)).status, "done");
  phase = "pane";
  const entry = environmentEntry(undefined, { key: "fixture", until: Date.now() + 10_000, launch: true });
  const pane = await f.parent.submit({ type: "input", content: "/pane open a pane", entry }, f.ctx);
  assert.equal((await pane.wait(f.ctx)).status, "done");
  assert.equal(auth.mock.callCount(), 0);
});

test("revoking a workspace after the offer blocks model search and subagent credential checks", { timeout: 10_000 }, async t => {
  const validate = t.mock.fn();
  const f = await fixture(t, async ({ messages }) => {
    const last = messages.findLast(m => m.role !== "system");
    if (last.role === "toolResult") return fauxAssistantMessage("No access.");
    assert.ok(getCurrentTools(messages).some(tool => tool.name === "model_search"));
    await f.trust.change(f.repo, "revoke", t.signal);
    return fauxAssistantMessage([
      fauxToolCall("model_search", { query: "Kimi 3.1" }),
      fauxToolCall("subagent", { prompt: "Review the changes.", model_ref: second }),
    ], { stopReason: "toolUse" });
  }, validate);
  const auth = t.mock.method(f.models, "checkAuth");
  const input = await f.parent.submit({ type: "input", content: "Review the changes using Kimi 3.1." }, f.ctx);
  assert.equal((await input.wait(f.ctx)).status, "done");
  const { items } = await f.parent.entries({}, 16, undefined, f.ctx);
  const results = items.flatMap(e => e.model ?? []).filter(m => m.role === "toolResult");
  assert.deepEqual(results.map(r => [r.toolName, r.isError]).sort(), [["model_search", true], ["subagent", true]]);
  assert.equal(auth.mock.callCount(), 0);
  assert.equal(validate.mock.callCount(), 0);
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

test("model selection resolves shorthand and reordered tokens and filters suggestions by signed-in providers", { timeout: 10_000 }, async t => {
  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  const models = createModels();
  // Register unsigned providers earlier in catalog order to verify they never
  // hide signed-in providers in resolution, ambiguity or close matches.
  models.setProvider(fauxProvider({ provider: "github-copilot", models: [
    { id: "claude-opus-5.5", name: "Claude Opus 5.5", reasoning: true },
    { id: "gpt-6.3-astra", name: "GPT-6.3 Astra", reasoning: true },
  ] }).provider);
  models.setProvider(fauxProvider({ provider: "openrouter", models: [
    { id: "anthropic/claude-opus-5.5", name: "Anthropic: Claude Opus 5.5", reasoning: true },
    { id: "anthropic/claude-opus-5.5:batch", name: "Anthropic: Claude Opus 5.5 (batch)", reasoning: true },
    { id: "openai/gpt-6.3-astra", name: "OpenAI: GPT-6.3 Astra", reasoning: true },
    { id: "openai/gpt-6.3-astra:batch", name: "OpenAI: GPT-6.3 Astra (batch)", reasoning: true },
  ] }).provider);
  models.setProvider(fauxProvider({ provider: "anthropic", models: [
    { id: "claude-opus-5-5", name: "Claude Opus 5.5", reasoning: true },
  ] }).provider);
  models.setProvider(fauxProvider({ provider: "openai", models: [
    { id: "gpt-6.3-astra", name: "GPT-6.3 Astra", reasoning: true },
  ] }).provider);
  models.setProvider(fauxProvider({ provider: "openai-codex", models: [
    { id: "gpt-6.3-astra", name: "GPT-6.3 Astra", reasoning: true },
  ] }).provider);

  const signed = new Set(["anthropic", "openai"]);
  models.checkAuth = async provider => signed.has(provider) ? { source: "fixture", type: "api_key" } : undefined;
  const validate = async ref => { if (!signed.has(ref.provider)) throw new Error("no credentials"); };
  const resolver = delegateModels(() => models, validate);
  const base = { model: { provider: "anthropic", modelId: "claude-opus-5-5" }, thinking: "high" };
  const choose = argument => resolver.choose(argument, base, "high", ctx.abortSignal);

  assert.deepEqual(await choose("opus-5.5"), { model: { provider: "anthropic", modelId: "claude-opus-5-5" }, thinking: "high" });
  assert.deepEqual(await choose("claude-opus-5.5"), { model: { provider: "anthropic", modelId: "claude-opus-5-5" }, thinking: "high" },
    "unqualified exact ID on an unsigned provider falls through to a signed-in normalized match");
  assert.deepEqual(await choose("gpt astra 6.3"), { model: { provider: "openai", modelId: "gpt-6.3-astra" }, thinking: "high" });

  // Explicit provider/modelId never switches providers.
  const explicitUnsigned = await choose("github-copilot/claude-opus-5.5");
  assert.match(explicitUnsigned.error, /credentials for Claude Opus 5\.5 \(github-copilot\/claude-opus-5\.5\) are unavailable/);

  // Close matches filter to signed-in providers and handle separator/word-order differences.
  const nearOpus = await choose("opus-5.6");
  assert.match(nearOpus.error, /Close matches: Claude Opus 5\.5 \(anthropic\/claude-opus-5-5\)/);
  assert.doesNotMatch(nearOpus.error, /github-copilot|openrouter/);

  const nearGpt = await choose("gpt astra 6.4");
  assert.match(nearGpt.error, /Close matches: GPT-6\.3 Astra \(openai\/gpt-6\.3-astra\)/);
  assert.doesNotMatch(nearGpt.error, /github-copilot|openrouter/);

  // When multiple providers are signed in, ambiguity lists only signed-in non-variant matches.
  signed.add("openrouter");
  const ambigOpus = await choose("opus-5.5");
  assert.match(ambigOpus.error, /ambiguous/);
  assert.match(ambigOpus.error, /anthropic\/claude-opus-5-5/);
  assert.match(ambigOpus.error, /openrouter\/anthropic\/claude-opus-5\.5/);
  assert.doesNotMatch(ambigOpus.error, /github-copilot|:batch/);

  const ambigReordered = await choose("gpt astra 6.3");
  assert.match(ambigReordered.error, /ambiguous/);
  assert.match(ambigReordered.error, /openai\/gpt-6\.3-astra/);
  assert.match(ambigReordered.error, /openrouter\/openai\/gpt-6\.3-astra/);
  assert.doesNotMatch(ambigReordered.error, /github-copilot|:batch/);

  signed.add("openai-codex");
  const ambigExact = await choose("GPT-6.3 Astra");
  assert.match(ambigExact.error, /ambiguous/);
  assert.match(ambigExact.error, /openai\/gpt-6\.3-astra/);
  assert.match(ambigExact.error, /openai-codex\/gpt-6\.3-astra/);
  assert.doesNotMatch(ambigExact.error, /github-copilot/);

  // When no signed-in provider matches, errors state that clearly instead of suggesting unsigned providers.
  signed.clear();
  const noneSigned = await choose("opus-5.5");
  assert.match(noneSigned.error, /No signed-in provider has credentials/);
  const noneNear = await choose("opus-5.6");
  assert.match(noneNear.error, /No signed-in provider matches/);
  assert.match(noneNear.error, /unavailable without credentials/);
});

test("subagent model_error reports a sanitized diagnostic without leaking secrets", { timeout: 15_000 }, async t => {
  const f = await fixture(t, ({ messages }) => {
    const last = messages.findLast(m => m.role !== "system"), text = textOf(last);
    if (text === "go") return fauxAssistantMessage(fauxToolCall("subagent", { prompt: "Fail upstream.", read_only: true }), { stopReason: "toolUse" });
    if (text === "Fail upstream.") return fauxAssistantMessage("", { stopReason: "error", errorMessage: "HTTP 402 insufficient credits: Bearer sk-secret-token-42" });
    if (text === subagentMergeInput) {
      const results = messages.filter(message => message.role === "user").at(-2);
      const merged = textOf(results);
      assert.match(merged, /The model request failed \(provider quota exhausted\)\./);
      assert.ok(!merged.includes("sk-secret-token-42"), "raw provider error text must not leak");
      return fauxAssistantMessage("Handled failure.");
    }
    return fauxAssistantMessage("Waiting.");
  }, async () => {});
  const settled = await (await f.parent.submit({ type: "input", content: "go" }, f.ctx)).wait(f.ctx);
  assert.equal(settled.status, "done");
  assert.equal(textOf((await f.h.commit(tx => tx.entry(settled.answer), f.ctx))?.model?.[0]), "Handled failure.");
});
