import assert from "node:assert/strict";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { BACKGROUND_CONTEXT } from "@earendil-works/chord/context";
import { createModels, InMemoryCredentialStore } from "@earendil-works/pi-ai";
import { createRegistry, Harness, MemoryStorage } from "@earendil-works/pi-durable";
import { createCoreServer } from "../../dist/server/src/index.js";
import { dial } from "./client.mjs";

async function startFixtureServer(t, metricsHost) {
  const dir = await mkdtemp(join(tmpdir(), "hush-server-metrics-"));
  const socket = join(dir, "hush.sock");
  const models = createModels({ credentials: new InMemoryCredentialStore() });
  const harness = await Harness.open(new MemoryStorage(), { models, registry: createRegistry() }, BACKGROUND_CONTEXT);
  const server = createCoreServer(harness, {
    capabilities: metricsHost ? { metrics: metricsHost } : {},
  });
  await server.listen(socket);
  t.after(async () => {
    await server.close();
    await harness.close(BACKGROUND_CONTEXT);
    await rm(dir, { recursive: true, force: true });
  });
  return socket;
}

const emptySummary = {
  runs: 0,
  calls: 0,
  settledRuns: 0,
  doneRuns: 0,
  executionSuccessRate: null,
  tokens: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, cacheWrite1h: 0, reasoning: 0, total: 0 },
  costInputUsd: 0,
  costOutputUsd: 0,
  costCacheReadUsd: 0,
  costCacheWriteUsd: 0,
  costUsd: 0,
  billedCostUsd: 0,
  estimatedCostUsd: 0,
  cacheHitRate: null,
  firstTurnCacheHitRate: null,
  followupCacheHitRate: null,
  outputTokPerSecP50: null,
  outputTokPerSecP95: null,
  rateLimitRetries: 0,
  switchedRuns: 0,
  escalatedRuns: 0,
  abortedRuns: 0,
  rewoundRuns: 0,
  switchedRate: null,
  escalatedRate: null,
  abortedRate: null,
  rewoundRate: null,
};

test("metrics:1 capability negotiation, parameter validation, and dispatch", async t => {
  const seen = [];
  const host = {
    async summary(q) { seen.push(["summary", q]); return emptySummary; },
    async breakdown(q) { seen.push(["breakdown", q]); return { by: q.by, rows: [] }; },
    async series(q) { seen.push(["series", q]); return { bucket: q.bucket, groupBy: q.groupBy, points: [] }; },
    async outliers(q) { seen.push(["outliers", q]); return { items: [] }; },
  };
  const socket = await startFixtureServer(t, host);

  // Without offering metrics, server does not advertise it and rejects ext.metrics.* calls.
  const c0 = await dial(socket);
  t.after(() => c0.close());
  const h0 = await c0.send("hello", { versions: [1] });
  assert.equal(h0.ok, true);
  assert.equal(h0.result.capabilities.metrics, undefined);
  const unneg = await c0.send("ext.metrics.summary", {});
  assert.equal(unneg.ok, false);
  assert.equal(unneg.error.code, "unsupported_capability");
  assert.equal(unneg.error.capability, "metrics");

  // With metrics offered, server negotiates metrics:1 and dispatches all 4 queries.
  const c1 = await dial(socket);
  t.after(() => c1.close());
  const h1 = await c1.send("hello", { versions: [1], capabilities: { metrics: [1] } });
  assert.equal(h1.ok, true);
  assert.equal(h1.result.capabilities.metrics, 1);

  const r1 = await c1.send("ext.metrics.summary", { sinceMs: 100, untilMs: 200, callKind: "all", turnScope: "followup", workspace: "/tmp" });
  assert.equal(r1.ok, true);
  assert.deepEqual(r1.result, emptySummary);

  const r2 = await c1.send("ext.metrics.breakdown", { by: "model" });
  assert.equal(r2.ok, true);
  assert.deepEqual(r2.result, { by: "model", rows: [] });

  const r3 = await c1.send("ext.metrics.series", {});
  assert.equal(r3.ok, true);
  assert.deepEqual(r3.result, { bucket: "day", groupBy: "none", points: [] });

  const r4 = await c1.send("ext.metrics.outliers", { limit: 10 });
  assert.equal(r4.ok, true);
  assert.deepEqual(r4.result, { items: [] });

  assert.equal(seen.length, 4);
  assert.deepEqual(seen[0], ["summary", { sinceMs: 100, untilMs: 200, callKind: "all", turnScope: "followup", workspace: "/tmp" }]);
  assert.deepEqual(seen[1], ["breakdown", { by: "model" }]);
  assert.deepEqual(seen[2], ["series", { bucket: "day", groupBy: "none" }]);
  assert.deepEqual(seen[3], ["outliers", { limit: 10 }]);

  // Invalid parameters and unknown operations return strict errors.
  const invalidCases = [
    ["ext.metrics.summary", { sinceMs: 200, untilMs: 100 }, "invalid_request"],
    ["ext.metrics.summary", { sinceMs: -1 }, "invalid_request"],
    ["ext.metrics.summary", { callKind: "bogus" }, "invalid_request"],
    ["ext.metrics.summary", { turnScope: "second" }, "invalid_request"],
    ["ext.metrics.summary", { workspace: "" }, "invalid_request"],
    ["ext.metrics.summary", { unknown: 1 }, "invalid_request"],
    ["ext.metrics.breakdown", {}, "invalid_request"],
    ["ext.metrics.breakdown", { by: "unknown" }, "invalid_request"],
    ["ext.metrics.series", { bucket: "week" }, "invalid_request"],
    ["ext.metrics.series", { groupBy: "tier" }, "invalid_request"],
    ["ext.metrics.outliers", { limit: 0 }, "invalid_request"],
    ["ext.metrics.outliers", { limit: 201 }, "invalid_request"],
    ["ext.metrics.unknown", {}, "unknown_method"],
  ];
  for (const [method, params, code] of invalidCases) {
    const res = await c1.send(method, params);
    assert.equal(res.ok, false, `${method} ${JSON.stringify(params)} should fail`);
    assert.equal(res.error.code, code, `${method} ${JSON.stringify(params)} error code`);
  }
});

test("metrics:1 is not advertised when metrics host is absent", async t => {
  const socket = await startFixtureServer(t, undefined);
  const c = await dial(socket);
  t.after(() => c.close());
  const h = await c.send("hello", { versions: [1], capabilities: { metrics: [1] } });
  assert.equal(h.ok, true);
  assert.equal(h.result.capabilities.metrics, undefined);
  const res = await c.send("ext.metrics.summary", {});
  assert.equal(res.ok, false);
  assert.equal(res.error.code, "unsupported_capability");
});
