import assert from "node:assert/strict";
import { test } from "node:test";
import { createModels, fauxProvider } from "@earendil-works/pi-ai";
import { getSupportedThinkingLevels } from "@earendil-works/pi-ai/models";
import { searchModels } from "../../dist/backend/src/model-search.js";

const install = (runtime, provider, models) => runtime.setProvider(fauxProvider({ provider, models }).provider);

test("model search matches names and normalized IDs without changing versions", async t => {
  const runtime = createModels();
  install(runtime, "direct", [
    { id: "claude-opus-5-5", name: "Fixture Reasoner", reasoning: true },
    { id: "claude-opus-5-5-20261119", reasoning: true },
    { id: "opus-preview", name: "Claude Opus 5.5" },
    { id: "claude-opus-5.50" },
    { id: "claude-opus-5-5-1" },
    { id: "claude-opus-5.4" },
    { id: "claude-opusnext-5.5" },
  ]);
  install(runtime, "gateway", [{ id: "anthropic/claude-opus-5.5", name: "Opus 5.5" }]);
  install(runtime, "unchecked", [{ id: "claude-opus-5-5" }]);
  install(runtime, "unrelated", [{ id: "claude-opus-4-8" }]);
  const checked = [];
  runtime.checkAuth = async provider => {
    checked.push(provider);
    if (provider === "unchecked") throw new Error("Private credential store detail");
    return provider === "direct" ? { source: "fixture", type: "api_key" } : undefined;
  };

  const found = await searchModels(runtime, " oPuS 5.5 ", undefined, t.signal);
  assert.deepEqual(found.models.map(({ provider, modelId, match, available, reason }) => [provider, modelId, match, available, reason]), [
    ["direct", "claude-opus-5-5", "suffix", true, null],
    ["direct", "opus-preview", "suffix", true, null],
    ["direct", "claude-opus-5-5-20261119", "variant", true, null],
    ["gateway", "anthropic/claude-opus-5.5", "exact", false, "credentials_required"],
    ["unchecked", "claude-opus-5-5", "suffix", false, "availability_unknown"],
  ]);
  assert.deepEqual(found.models[0].thinkingLevels, getSupportedThinkingLevels(runtime.getModel("direct", "claude-opus-5-5")));
  assert.equal(found.truncated, false);
  assert.equal(found.availableCount, 3);
  assert.equal(found.uncheckedCount, 1);
  assert.deepEqual(checked.sort(), ["direct", "gateway", "unchecked"], "check only matching providers, once each");

  const exact = await searchModels(runtime, "gateway/anthropic/claude-opus-5.5", undefined, t.signal);
  assert.deepEqual(exact.models, [found.models[3]], "do not suggest another provider for an exact qualified ID");
  const scoped = await searchModels(runtime, "Opus 5_5", "DIRECT", t.signal);
  assert.deepEqual(scoped.models, found.models.slice(0, 3));
  const qualified = await searchModels(runtime, "gateway/Opus 5-5", undefined, t.signal);
  assert.deepEqual(qualified.models.map(({ provider, modelId, available }) => [provider, modelId, available]),
    [["gateway", "anthropic/claude-opus-5.5", false]], "a qualified shorthand does not fall back to another provider");
  assert.deepEqual(await searchModels(runtime, "Opus 5.6", undefined, t.signal),
    { models: [], truncated: false, availableCount: 0, uncheckedCount: 0 });
});

test("model search ranks available matches before limiting results", async t => {
  const runtime = createModels();
  install(runtime, "unsigned", Array.from({ length: 10 }, (_, i) => ({ id: `relay-${i}-opus-5-5` })));
  install(runtime, "direct", [
    ...Array.from({ length: 70 }, (_, i) => ({ id: `unrelated-${i}` })),
    { id: "claude-opus-5-5" },
  ]);
  install(runtime, "unchecked", [{ id: "claude-opus-5-5" }]);
  runtime.checkAuth = async provider => {
    if (provider === "unchecked") throw new Error("Unavailable credential store");
    return provider === "direct" ? { source: "fixture", type: "api_key" } : undefined;
  };
  const { models, truncated, availableCount, uncheckedCount } = await searchModels(runtime, "Opus 5.5", undefined, t.signal);
  assert.equal(truncated, true);
  assert.equal(models.length, 5);
  assert.equal(models[0].provider, "direct", "usable matches outside the unfiltered catalog limit are discoverable");
  assert.equal(models[0].available, true);
  assert.equal(availableCount, 1);
  assert.equal(uncheckedCount, 1, "truncation does not hide uncertainty about a candidate");
  assert.ok(!models.some(model => model.provider === "unchecked"));
});

test("model search matches reordered tokens without substituting versions", async t => {
  const runtime = createModels();
  install(runtime, "azure", [{ id: "gpt-6.3-astra", name: "GPT-6.3 Astra" }]);
  install(runtime, "openai", [
    { id: "gpt-6.2-astra", name: "GPT-6.2 Astra" },
    { id: "gpt-6.3-astra", name: "GPT-6.3 Astra" },
  ]);
  install(runtime, "openrouter", [
    { id: "openai/gpt-6.3-astra", name: "OpenAI: GPT-6.3 Astra" },
    { id: "openai/gpt-6.3-astra:batch", name: "OpenAI: GPT-6.3 Astra (batch)" },
  ]);
  runtime.checkAuth = async provider => (provider === "openai" || provider === "openrouter")
    ? { source: "fixture", type: "api_key" } : undefined;

  const found = await searchModels(runtime, "gpt astra 6.3", undefined, t.signal);
  assert.deepEqual(found.models.map(({ provider, modelId, match, available }) => [provider, modelId, match, available]), [
    ["openai", "gpt-6.3-astra", "suffix", true],
    ["openrouter", "openai/gpt-6.3-astra", "suffix", true],
    ["openrouter", "openai/gpt-6.3-astra:batch", "variant", true],
    ["azure", "gpt-6.3-astra", "suffix", false],
  ]);
  assert.equal(found.availableCount, 3);
  assert.deepEqual(await searchModels(runtime, "gpt astra 6.4", undefined, t.signal),
    { models: [], truncated: false, availableCount: 0, uncheckedCount: 0 });
});
