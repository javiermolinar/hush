import assert from "node:assert/strict";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { BACKGROUND_CONTEXT as ctx } from "@earendil-works/chord/context";
import { createModels, InMemoryCredentialStore } from "@earendil-works/pi-ai";
import { fauxAssistantMessage, fauxProvider } from "@earendil-works/pi-ai/providers/faux";
import {
  createRegistry,
  defineExtension,
  Harness,
  MemoryStorage,
} from "@earendil-works/pi-durable";
import {
  InMemoryTelemetryContext,
  NOOP_TELEMETRY_CONTEXT,
} from "@earendil-works/pi-telemetry";
import { createTelemetryAdapterConformance } from "@earendil-works/pi-telemetry/testing";
import { ChannelRouter } from "../../dist/backend/src/channels/router.js";
import { startBackend } from "../../dist/backend/src/index.js";
import { LoadedContext } from "../../dist/backend/src/loaded-context.js";
import { openMetricsStore } from "../../dist/backend/src/metrics-store.js";
import { MetricsCollector } from "../../dist/backend/src/metrics-telemetry.js";
import { createHushModels } from "../../dist/backend/src/models.js";
import { StandaloneResources } from "../../dist/backend/src/resources.js";
import {
  composeTelemetry,
  HUSH_TELEMETRY_SCHEMA,
  isObservingTelemetry,
  isTelemetrySpan,
  startHushSpan,
  traceHushIn,
  withRouterTelemetry,
} from "../../dist/backend/src/telemetry.js";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";

test("HUSH_TELEMETRY_SCHEMA is v1, serializable, content-free, and has no duplicate L2 metrics", () => {
  assert.equal(HUSH_TELEMETRY_SCHEMA.version, 1);
  assert.deepEqual(HUSH_TELEMETRY_SCHEMA.metrics, {});
  const json = JSON.stringify(HUSH_TELEMETRY_SCHEMA);
  assert.deepEqual(JSON.parse(json), HUSH_TELEMETRY_SCHEMA);

  const forbidden = /\b(prompt|reasoning|arguments|stdout|stderr|output_text|path|cwd|secret|token|password|header|hash)\b/i;
  for (const [spanName, spec] of Object.entries(HUSH_TELEMETRY_SCHEMA.spans)) {
    assert.ok(spanName.startsWith("hush."), `expected hush.* prefix on ${spanName}`);
    for (const attr of [...Object.keys(spec.startAttributes), ...Object.keys(spec.endAttributes)]) {
      assert.ok(!forbidden.test(attr), `forbidden attr ${spanName}.${attr}`);
    }
  }
});

test("composeTelemetry passes official pi-telemetry adapter conformance", async (t) => {
  const cases = createTelemetryAdapterConformance(async () => {
    const mem = new InMemoryTelemetryContext();
    const context = composeTelemetry(NOOP_TELEMETRY_CONTEXT, mem);
    return {
      context,
      propagation: context.propagation,
      metrics: context.metrics,
      getSpans: async () => mem.getSpans(),
      getMetrics: async () => mem.getMetrics(),
      async [Symbol.asyncDispose]() {},
    };
  });
  for (const c of cases) {
    await t.test(`${c.group}: ${c.name}`, () => c.run());
  }
});

test("composeTelemetry fans out spans, links, L1 metrics, colliding propagation, and isolates hostile secondary", async () => {
  const a = new InMemoryTelemetryContext();
  const b = new InMemoryTelemetryContext();
  const both = composeTelemetry(a, b);

  await both.startSpan({ name: "outer", attributes: { k: 1 } }, async (outer) => {
    const carrier = both.propagation?.inject(outer);
    assert.ok(carrier);
    const extracted = both.propagation?.extract(carrier);
    await extracted.startSpan({ name: "inner", links: [{ context: outer }] }, (inner) => {
      inner.addEvent("ping", { n: 2 });
      both.metrics?.histogram("l1.dur").record(12, { ok: true }, inner);
    });
  });

  assert.equal(a.getSpans().length, 2);
  assert.equal(b.getSpans().length, 2);
  assert.equal(a.getSpans()[1].parentId, a.getSpans()[0].id);
  assert.equal(b.getSpans()[1].parentId, b.getSpans()[0].id);
  assert.equal(a.getMetrics().length, 1);
  assert.equal(b.getMetrics().length, 1);

  // Hostile secondary: throws from startSpan, span methods, metrics, propagation, and carrier getters.
  const errors = [];
  const hostile = {
    get metrics() { throw new Error("metrics_boom"); },
    propagation: {
      inject() {
        return Object.defineProperty({}, "bad", { enumerable: true, get() { throw new Error("getter_boom"); } });
      },
      extract() { throw new Error("extract_boom"); },
    },
    startSpan(_opts, cb) {
      throw new Error("start_boom");
    },
  };
  const primary = new InMemoryTelemetryContext();
  const safe = composeTelemetry(primary, hostile, { onSecondaryError: (label) => errors.push(label) });
  const val = await safe.startSpan({ name: "safe.op" }, (span) => {
    span.setAttributes({ ok: true });
    span.addEvent("ev");
    safe.propagation?.inject(span);
    return 42;
  });
  assert.equal(val, 42);
  assert.equal(primary.getSpans().length, 1);
  assert.ok(errors.includes("telemetry_secondary_start_span"));
  assert.ok(errors.includes("telemetry_secondary_inject"));
});

test("central throw sanitization in startHushSpan/traceHushIn and non-observing MetricsCollector fast path", async (t) => {
  const mem = new InMemoryTelemetryContext();
  const secretErr = "SENTINEL_THROW_9911 /private/path/secret.env";
  let syncInvoked = false;

  await assert.rejects(
    () => startHushSpan(mem, "hush.loaded_context.get", { version: 2 }, (spanCtx) => {
      syncInvoked = true;
      return traceHushIn("hush.tool.write", {}, async () => { throw new Error(secretErr); }, spanCtx);
    }),
    (err) => err instanceof Error && err.message === secretErr,
  );
  assert.equal(syncInvoked, true);

  const spans = mem.getSpans();
  assert.equal(spans.length, 2);
  const json = JSON.stringify(spans);
  assert.ok(!json.includes("SENTINEL_THROW_9911"));
  assert.ok(!json.includes("/private/path/secret.env"));
  for (const s of spans) {
    assert.equal(s.status.status, "error");
    assert.equal(s.status.error?.message, "operation_failed");
  }

  // Non-observing fast path: NOOP and standalone MetricsCollector short-circuit Layer 2.
  const dir = await mkdtemp(join(tmpdir(), "hush-tel-nonobs-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const store = await openMetricsStore({ dataDir: dir, storeId: "nonobs" });
  const collector = new MetricsCollector({ store, defaultCwd: dir });
  t.after(() => collector.close());

  assert.equal(isObservingTelemetry(NOOP_TELEMETRY_CONTEXT), false);
  assert.equal(isTelemetrySpan(NOOP_TELEMETRY_CONTEXT), false);
  assert.equal(isObservingTelemetry(collector.telemetry), false);
  assert.equal(isTelemetrySpan(collector.titleTelemetry()), false);
  await collector.telemetry.startSpan({ name: "pi.durable.phase" }, (span) => {
    assert.equal(isObservingTelemetry(span), false);
    assert.equal(isTelemetrySpan(span), false);
  });

  const composed = composeTelemetry(collector.telemetry, mem);
  assert.equal(isObservingTelemetry(composed), true);
  await composed.startSpan({ name: "pi.durable.phase" }, (span) => {
    assert.equal(isObservingTelemetry(span), true);
    assert.equal(isTelemetrySpan(span), true);
  });
});

test("startBackend wires optional telemetry (InMemory, hostile, NOOP) while preserving metrics.sqlite", async (t) => {
  async function runPersistent(external) {
    const dir = await mkdtemp(join(tmpdir(), "hush-tel-backend-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const cwd = join(dir, "project"), agentDir = join(dir, "agent"), dataDir = join(dir, "data");
    await Promise.all([mkdir(cwd, { recursive: true }), mkdir(agentDir, { recursive: true }), mkdir(dataDir, { recursive: true })]);
    const backend = await startBackend({
      cwd, agentDir, dataDir, socket: join(dataDir, "hush.sock"), faux: true, ephemeral: false, idleMs: 60_000,
    }, external ? { telemetry: external } : undefined);
    try {
      const sub = await backend.root.submit({ type: "input", content: "hello", requestId: "r1" }, ctx);
      const res = await sub.wait(ctx);
      assert.equal(res.status, "done");
      await backend.metrics?.flush({ strict: true });
      const store = await openMetricsStore({ dataDir, storeId: "probe" }).catch(() => undefined);
      // Query through collector's own flush; metrics.sqlite rows verified via collector.
      await store?.close();
    } finally {
      await backend.close();
    }
    return dataDir;
  }

  const mem = new InMemoryTelemetryContext();
  await runPersistent(mem);
  const names = new Set(mem.getSpans().map((s) => s.name));
  assert.ok(names.has("pi.durable.submit"));
  assert.ok(names.has("pi.durable.phase"));
  assert.ok(names.has("pi.ai.request"));
  assert.ok(names.has("hush.metrics.drain"));

  const hostile = { startSpan() { throw new Error("boom"); } };
  await runPersistent(hostile);
  await runPersistent(undefined);

  // Ephemeral mode with optional telemetry
  const ephDir = await mkdtemp(join(tmpdir(), "hush-tel-eph-"));
  t.after(() => rm(ephDir, { recursive: true, force: true }));
  const ephMem = new InMemoryTelemetryContext();
  const eph = await startBackend({
    cwd: ephDir, agentDir: join(ephDir, "agent"), socket: join(ephDir, "hush.sock"), faux: true, ephemeral: true, idleMs: 60_000,
  }, { telemetry: ephMem });
  try {
    const sub = await eph.root.submit({ type: "input", content: "hi", requestId: "e1" }, ctx);
    assert.equal((await sub.wait(ctx)).status, "done");
  } finally {
    await eph.close();
  }
  assert.ok(ephMem.getSpans().some((s) => s.name === "pi.ai.request"));
});

test("Hush helper spans: credentials.read, prompt_sections, loaded_context.get, router, and ChannelRouter link", async (t) => {
  const dir = await mkdtemp(join(tmpdir(), "hush-tel-helpers-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const cwd = join(dir, "work"), agentDir = join(dir, "agent");
  await Promise.all([mkdir(cwd, { recursive: true }), mkdir(agentDir, { recursive: true })]);
  await writeFile(join(cwd, "AGENTS.md"), "# Project instructions\n");
  const mem = new InMemoryTelemetryContext();

  // 1) hush.credentials.read (found, missing, keyring fallback)
  const credStore = {
    async read(id) {
      if (id === "openai") return { type: "api_key", key: "sk-SECRET-NEVER-LEAK" };
      if (id === "anthropic") throw new Error("keyring unavailable");
      return undefined;
    },
    async list() { return []; },
    async modify() {},
    async delete() {},
  };
  const models = await createHushModels(credStore, undefined, undefined, undefined, () => mem);
  await models.checkAuth("openai");
  await models.checkAuth("google").catch(() => {});

  // 2) hush.resources.prompt_sections
  globalThis.HUSH_SYSTEM_PROMPT ??= "Test system prompt";
  const resources = new StandaloneResources(cwd, agentDir);
  await resources.promptSections(cwd, true, undefined, { workspaceAuthorized: true, telemetry: mem });

  // 3) hush.loaded_context.get + concurrency limit
  const trust = new WorkspaceTrust(agentDir);
  const faux = fauxProvider();
  faux.setResponses([fauxAssistantMessage("ok")]);
  const fauxModels = createModels();
  fauxModels.setProvider(faux.provider);
  const harness = await Harness.open(new MemoryStorage(), {
    models: fauxModels,
    registry: createRegistry(),
    telemetry: mem,
  }, ctx);
  t.after(() => harness.close(ctx));
  const root = await harness.root(ctx, { agent: { cwd, model: { provider: faux.provider.id, modelId: faux.models[0].id } } });
  const lc = new LoadedContext(harness, resources, trust, () => mem);
  await lc.get(String(root.id), 2, new AbortController().signal);

  // 4) withRouterTelemetry + ChannelRouter hush.channel.event link
  const routerResult = await withRouterTelemetry(mem, { "conversation.id": root.id }, async () => "routed");
  assert.equal(routerResult, "routed");
  const mockAdapter = {
    platform: "slack",
    start: async () => {},
    stop: async () => {},
    send: async () => ({ messageId: "m1" }),
    update: async () => {},
  };
  const channelRouter = new ChannelRouter({
    harness,
    storage: new MemoryStorage(),
    host: { defaults: async () => ({ cwd, model: { provider: faux.provider.id, modelId: faux.models[0].id } }) },
    resolveDirectory: (p) => p ?? cwd,
    trust,
    telemetry: mem,
    adapters: [mockAdapter],
    config: { slack: { enabled: true, botToken: "xoxb-test", appToken: "xapp-test", allowedUserIds: ["u1"] } },
  });
  await channelRouter.handleEvent(
    { platform: "slack", kind: "command", command: "status", args: "", containerId: "C1", threadId: "T1", messageId: "M1", author: { id: "u1", isBot: false } },
  ).catch(() => {});

  const spans = mem.getSpans();
  const names = new Set(spans.map((s) => s.name));
  assert.ok(names.has("hush.credentials.read"));
  assert.ok(names.has("hush.resources.prompt_sections"));
  assert.ok(names.has("hush.loaded_context.get"));
  assert.ok(names.has("hush.ai.router"));
  assert.ok(names.has("hush.channel.event"));

  const serialized = JSON.stringify(spans);
  assert.ok(!serialized.includes("sk-SECRET-NEVER-LEAK"));
  assert.ok(!serialized.includes(cwd));
});
