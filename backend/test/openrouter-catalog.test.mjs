import assert from "node:assert/strict";
import { chmod, mkdir, mkdtemp, readFile, realpath, rm, stat, symlink, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { setTimeout } from "node:timers/promises";
import { InMemoryCredentialStore } from "@earendil-works/pi-ai";
import { startBackend } from "../../dist/hush-backend.mjs";
import { createHushModels } from "../../dist/backend/src/models.js";
import { openRouterModelsStore, startOpenRouterRefresh } from "../../dist/backend/src/openrouter-catalog.js";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";
import { dial } from "../../server/test/client.mjs";

const piCatalog = "https://pi.dev/api/models/providers/openrouter?types=chat";
const accountCatalog = "https://openrouter.ai/api/v1/models/user";
const completions = "https://openrouter.ai/api/v1/chat/completions";
const fixtureKey = "fixture-account-key";
const provider = "openrouter";
const model = { provider, modelId: "fixture/refresh-1214" };
const row = (id, fields = {}) => ({
  provider, id, name: id, api: "openai-completions", reasoning: true, input: ["text", "image"],
  contextWindow: 100_000, maxTokens: 10_000, cost: { input: 0.1, output: 0.2, cacheRead: 0, cacheWrite: 0 },
  thinkingLevelMap: { high: "high", max: "max" }, compat: { requiresReasoningContentOnAssistantMessages: true },
  ...fields,
});
const save = (path, body) => writeFile(path, JSON.stringify(body), { mode: 0o600 });
const ok = frame => { assert.equal(frame.ok, true, JSON.stringify(frame)); return frame.result; };

async function until(read) {
  const deadline = performance.now() + 3000;
  do {
    const result = await read();
    if (result) return result;
    await setTimeout(10);
  } while (performance.now() < deadline);
  assert.fail("Timed out waiting for catalog refresh");
}

async function layout(t) {
  const dir = await realpath(await mkdtemp("/tmp/hush-or-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const agentDir = join(dir, "profile"), dataDir = join(dir, "runtime"), socket = join(dataDir, "hush.sock");
  await mkdir(agentDir, { mode: 0o700 });
  return { agentDir, dataDir, socket, cwd: dir, idleMs: 30_000, faux: false, ephemeral: false };
}

const offline = (t, value) => {
  const previous = process.env.HUSH_MODEL_CATALOG_OFFLINE;
  process.env.HUSH_MODEL_CATALOG_OFFLINE = value;
  t.after(() => {
    if (previous === undefined) delete process.env.HUSH_MODEL_CATALOG_OFFLINE;
    else process.env.HUSH_MODEL_CATALOG_OFFLINE = previous;
  });
};

test("OpenRouter discoveries can run, survive offline, and remain saved if the cache is lost", { timeout: 12_000 }, async t => {
  const config = await layout(t);
  offline(t, "0");
  await new WorkspaceTrust(config.agentDir).change(config.cwd, "grant", AbortSignal.timeout(5_000));
  const cache = join(config.agentDir, "cache", "openrouter-models.json");
  const localId = "fixture/configured", deniedId = "fixture/not-authorized", invalidId = "fixture/invalid";
  await save(join(config.agentDir, "models.json"), { providers: { [provider]: {
    apiKey: fixtureKey, models: [{ id: localId, name: "Configured", api: "openai-completions", maxTokens: 500 }],
    modelOverrides: { [model.modelId]: { name: "Local name", compat: { openRouterRouting: { zdr: true } } } },
  } } });
  const release = Promise.withResolvers();
  const requests = [];
  t.mock.method(globalThis, "fetch", async (input, init) => {
    const url = String(input), headers = new Headers(init.headers);
    requests.push({ url, headers, redirect: init.redirect });
    if (url === piCatalog) {
      await release.promise;
      return Response.json([
        row(model.modelId, { baseUrl: "https://not-openrouter.invalid", headers: { "X-Untrusted": "discard" },
          compat: { requiresReasoningContentOnAssistantMessages: true, openRouterRouting: { data_collection: "allow" } } }),
        row(localId), row(deniedId), row(invalidId, { contextWindow: -1 }),
      ]);
    }
    if (url === accountCatalog) return Response.json({ data: [
      { id: model.modelId, top_provider: { context_length: 90_000, max_completion_tokens: 8000 }, pricing: { prompt: "0.01" } },
      { id: localId }, { id: invalidId },
    ] });
    assert.equal(url, completions);
    const request = JSON.parse(init.body);
    assert.equal(request.model, model.modelId);
    assert.deepEqual(request.provider, { zdr: true });
    const chunk = (delta, finish_reason) => `data: ${JSON.stringify({ id: "fixture-chat", object: "chat.completion.chunk",
      created: 1, model: request.model, choices: [{ index: 0, delta, finish_reason }] })}\n\n`;
    return new Response(chunk({ content: "from the discovered model" }, null) + chunk({}, "stop") + "data: [DONE]\n\n",
      { headers: { "content-type": "text/event-stream" } });
  });
  let app, peer;
  const close = async () => { peer?.close(); await app?.close(); };
  t.after(async () => { release.resolve(); await close(); });
  const boot = async () => {
    app = await startBackend(config);
    peer = await dial(config.socket);
    ok(await peer.send("hello", { versions: [1], capabilities: { modelCatalog: [3], settings: [1] } }));
  };
  const search = async query => ok(await peer.send("ext.modelCatalog.list", { query }));
  await boot();
  assert.equal((await search(model.modelId)).models.length, 0, "boot and catalog reads do not wait for the public feed");
  release.resolve();
  const selected = await until(async () => (await search(model.modelId)).models.find(candidate => candidate.modelId === model.modelId));
  assert.equal(selected.available, true);
  assert.equal(selected.label, "Local name");
  assert.ok(selected.thinkingLevels.includes("max"));
  assert.deepEqual(requests.map(request => request.url), [piCatalog, accountCatalog]);
  assert.equal(requests[0].headers.get("authorization"), null);
  assert.match(requests[0].headers.get("user-agent"), /^pi\/\d/);
  assert.equal(requests[1].headers.get("authorization"), `Bearer ${fixtureKey}`);
  assert.ok(requests.every(request => request.redirect === "error"));
  const installed = app.runtime.getModel(provider, model.modelId);
  assert.equal(installed.baseUrl, "https://openrouter.ai/api/v1");
  assert.doesNotMatch(JSON.stringify(installed.headers ?? {}), /X-Untrusted/i);
  assert.equal(installed.contextWindow, 100_000);
  assert.equal(installed.maxTokens, 10_000);
  assert.equal(installed.cost.input, 0.1);
  assert.deepEqual(installed.compat, { requiresReasoningContentOnAssistantMessages: true, openRouterRouting: { zdr: true } });
  assert.equal(app.runtime.getModel(provider, localId).name, "Configured");
  assert.equal(app.runtime.getModel(provider, localId).maxTokens, 500);
  assert.equal(app.runtime.getModel(provider, deniedId), undefined);
  assert.equal(app.runtime.getModel(provider, invalidId), undefined);
  assert.ok((await search("deepseek-v4.1-flash")).models.some(candidate => candidate.provider === provider));
  const saved = await readFile(cache, "utf8");
  assert.equal((await stat(cache)).mode & 0o777, 0o600);
  assert.ok(!saved.includes(fixtureKey) && !saved.includes("not-openrouter.invalid") && !saved.includes("X-Untrusted"));
  const { id: threadId } = ok(await peer.send("ext.modelCatalog.new", { model, thinkingLevel: "max" }));
  const readHistory = async () => ok(await peer.send("history", { threadId, limit: 20, range: { kind: "before", beforeEntryId: null } }));
  const input = { threadId, text: "test discovered model", requestId: "fixture-discovered", whenBusy: "reject" };
  const receipt = ok(await peer.send("submit", input));
  const complete = ok(await peer.send("submission.wait", { threadId, ...receipt }));
  assert.equal(complete.status, "done");
  const history = await readHistory();
  assert.match(JSON.stringify(history), /from the discovered model/);
  assert.deepEqual(requests.map(request => request.url), [piCatalog, accountCatalog, completions]);
  const settings = ok(await peer.send("ext.settings.set", { model, thinkingLevel: "max" }));
  await close();

  process.env.HUSH_MODEL_CATALOG_OFFLINE = "1";
  await boot();
  assert.deepEqual((await search(model.modelId)).default, model);
  assert.equal((await search(model.modelId)).models[0].available, true);
  assert.equal(await readFile(cache, "utf8"), saved);
  await close();

  // A lost cache and a cache restored with different thinking levels both
  // leave the persisted default and history intact, but cannot admit work.
  for (const [cacheContent, reason, message] of [
    ["{ broken cache", "missing_model", /not installed/],
    [JSON.stringify({ format: 1, models: [row(model.modelId, { thinkingLevelMap: { max: null } })] }), null, /Thinking level/],
  ]) {
    await writeFile(cache, cacheContent);
    await boot();
    assert.deepEqual(ok(await peer.send("ext.settings.get", {})), settings);
    const catalog = await search(model.modelId);
    assert.deepEqual(catalog.default, model);
    assert.equal(catalog.models[0].reason, reason);
    assert.deepEqual(await readHistory(), history);
    assert.deepEqual(ok(await peer.send("submit", input)), receipt);
    const denied = await peer.send("submit", { ...input, requestId: "must-not-retarget" });
    assert.equal(denied.error.code, "invalid_request");
    assert.match(denied.error.message, message);
    assert.equal((await peer.send("ext.settings.set", { model, thinkingLevel: "max" })).error.code, "invalid_request");
    await close();
  }
  assert.equal(requests.length, 3);
});

test("OpenRouter refresh failure keeps prior discoveries; proxies and invalid caches fall back", { timeout: 10_000 }, async t => {
  const { agentDir } = await layout(t);
  offline(t, "0");
  const cache = join(agentDir, "openrouter-models.json"), config = join(agentDir, "models.json");
  await save(cache, { format: 1, models: [row(model.modelId)] });
  await save(config, { providers: { [provider]: { apiKey: fixtureKey } } });
  const requests = t.mock.method(globalThis, "fetch", async url => {
    assert.equal(String(url), piCatalog);
    return new Response("public feed unavailable", { status: 503 });
  });
  const load = () => createHushModels(new InMemoryCredentialStore(), config, openRouterModelsStore(cache));
  const runtime = await load();
  const label = Promise.withResolvers();
  const stop = startOpenRouterRefresh(runtime, label.resolve);
  t.after(() => stop());
  assert.equal(await label.promise, "openrouter_catalog_refresh_failed");
  await stop();
  assert.ok(runtime.getModel(provider, model.modelId));
  assert.equal(requests.mock.callCount(), 1);

  await save(config, { providers: { [provider]: { apiKey: fixtureKey, baseUrl: "https://proxy.invalid/v1" } } });
  const proxy = await load();
  assert.equal(startOpenRouterRefresh(proxy, () => assert.fail("proxy refresh")), undefined);
  assert.equal(proxy.getModel(provider, model.modelId), undefined);
  assert.equal(requests.mock.callCount(), 1);

  await save(config, { providers: { [provider]: { apiKey: fixtureKey } } });
  await chmod(cache, 0o644);
  const untrustedCache = await load();
  assert.equal(untrustedCache.getModel(provider, model.modelId), undefined);
  assert.ok(untrustedCache.getModels(provider).length > 0);
  const target = cache + ".target";
  await save(target, { format: 1, models: [row(model.modelId)] });
  await rm(cache);
  await symlink(target, cache);
  const linkedCache = await load();
  assert.equal(linkedCache.getModel(provider, model.modelId), undefined);
});

test("malformed and failed catalog responses do not install new models", async t => {
  const { agentDir } = await layout(t);
  const cache = join(agentDir, "openrouter-models.json"), config = join(agentDir, "models.json");
  await save(config, { providers: { [provider]: { apiKey: fixtureKey } } });
  const runtime = await createHushModels(new InMemoryCredentialStore(), config, openRouterModelsStore(cache));
  let shard, account;
  t.mock.method(globalThis, "fetch", async (url, init) => {
    assert.equal(init.redirect, "error");
    if (url === piCatalog) return shard;
    assert.equal(url, accountCatalog);
    return account;
  });
  for (const response of [
    new Response(null, { status: 304 }),
    new Response(null, { status: 401 }),
    new Response(null, { status: 429 }),
    new Response(null, { status: 302, headers: { location: "https://elsewhere.invalid" } }),
    Response.json({ data: {} }),
    new Response(new Uint8Array(4 * 1024 * 1024 + 1)),
  ]) {
    shard = Response.json([row(model.modelId)]);
    account = response;
    const result = await runtime.refresh({ providers: [provider] });
    assert.ok(result.errors.has(provider));
    assert.equal(runtime.getModel(provider, model.modelId), undefined);
  }
  shard = Response.json([row(model.modelId), row(model.modelId, { reasoning: false })]);
  account = Response.json({ data: [{ id: model.modelId }] });
  assert.ok((await runtime.refresh({ providers: [provider] })).errors.has(provider));
  assert.equal(runtime.getModel(provider, model.modelId), undefined);
  await assert.rejects(stat(cache), { code: "ENOENT" });
});

test("runtime stop cancels a stalled account body without publishing a catalog", { timeout: 5000 }, async t => {
  const config = await layout(t);
  offline(t, "0");
  await save(join(config.agentDir, "models.json"), { providers: { [provider]: { apiKey: fixtureKey } } });
  const started = Promise.withResolvers(), canceled = Promise.withResolvers();
  const requests = t.mock.method(globalThis, "fetch", async (url, { signal }) => {
    if (url === piCatalog) return Response.json([row(model.modelId)]);
    assert.equal(url, accountCatalog);
    return new Response(new ReadableStream({ start(controller) {
      signal.addEventListener("abort", () => { controller.error(signal.reason); canceled.resolve(); }, { once: true });
      started.resolve();
    } }));
  });
  let app = await startBackend(config);
  const peer = await dial(config.socket);
  t.after(async () => { peer.close(); await app.close(); });
  ok(await peer.send("hello", { versions: [1], capabilities: { modelCatalog: [3], runtime: [1] } }));
  await started.promise;
  assert.equal(ok(await peer.send("ext.modelCatalog.list", { query: model.modelId })).models.length, 0);
  ok(await peer.send("ext.runtime.stop", {}));
  await Promise.all([app.closed, canceled.promise]);
  await assert.rejects(stat(join(config.agentDir, "cache", "openrouter-models.json")), { code: "ENOENT" });
  process.env.HUSH_MODEL_CATALOG_OFFLINE = "1";
  app = await startBackend(config);
  assert.equal(app.runtime.getModel(provider, model.modelId), undefined);
  assert.equal(requests.mock.callCount(), 2);
});

test("two cache writers sharing a profile keep both discoveries", async t => {
  const { agentDir } = await layout(t);
  const cache = join(agentDir, "cache", "openrouter-models.json");
  const first = openRouterModelsStore(cache), second = openRouterModelsStore(cache);
  await Promise.all([
    first.write(provider, { models: [row("fixture/one")] }),
    second.write(provider, { models: [row("fixture/two")] }),
  ]);
  const saved = await first.read(provider);
  assert.deepEqual(saved.models.map(model => model.id).sort(), ["fixture/one", "fixture/two"]);
});

test("legacy root openrouter-models.json is read and migrated into cache/", async t => {
  const { agentDir } = await layout(t);
  const legacy = join(agentDir, "openrouter-models.json");
  const cache = join(agentDir, "cache", "openrouter-models.json");
  await save(legacy, { format: 1, models: [row("fixture/legacy")] });
  const store = openRouterModelsStore(cache, undefined, { legacyPath: legacy });
  assert.deepEqual((await store.read(provider)).models.map(m => m.id), ["fixture/legacy"]);
  await store.write(provider, { models: [row("fixture/new")] });
  assert.deepEqual((await store.read(provider)).models.map(m => m.id).sort(), ["fixture/legacy", "fixture/new"]);
  assert.equal((await stat(cache)).mode & 0o777, 0o600);
  await assert.rejects(stat(legacy), { code: "ENOENT" });
});

test("openRouterModelsStore ignores unsafe or symlinked cache directories on read", async t => {
  const { agentDir } = await layout(t);
  const targetDir = join(agentDir, "external-cache");
  await mkdir(targetDir, { mode: 0o700 });
  await save(join(targetDir, "openrouter-models.json"), { format: 1, models: [row("fixture/linked")] });
  const cacheDir = join(agentDir, "cache");
  await symlink(targetDir, cacheDir);
  const store = openRouterModelsStore(join(cacheDir, "openrouter-models.json"));
  assert.equal(await store.read(provider), undefined);
  await rm(cacheDir);
  await mkdir(cacheDir, { mode: 0o700 });
  await chmod(cacheDir, 0o755);
  await save(join(cacheDir, "openrouter-models.json"), { format: 1, models: [row("fixture/world-dir")] });
  assert.equal(await store.read(provider), undefined);
});
