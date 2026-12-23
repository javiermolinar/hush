import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { chmod, mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { promisify } from "node:util";
import { BACKGROUND_CONTEXT as context } from "@earendil-works/chord/context";
import { createModels, createProvider } from "@earendil-works/pi-ai";
import { createAssistantMessageEventStream } from "@earendil-works/pi-ai/utils/event-stream";
import { createRegistry, defineDocFamily, defineExtension, defineTool, Harness, MemoryStorage } from "@earendil-works/pi-durable";
import { openNodeSqliteStorage } from "@earendil-works/pi-durable/storage/sqlite/node";
import {
  computeCacheHitRate,
  computeOutputTokPerSec,
  deriveEscalation,
  openMetricsStore,
} from "../../dist/backend/src/metrics-store.js";
import { isRateLimitMessage, MetricsCollector } from "../../dist/backend/src/metrics-telemetry.js";
import { initializeStore, metricsName } from "../../dist/backend/src/profile.js";
import { threadTitleGenerator } from "../../dist/backend/src/thread-title-model.js";
import { workspaceIdentity } from "../../dist/backend/src/workspace-identity.js";
import { startBackend } from "../../dist/hush-backend.mjs";

const exec = promisify(execFile);

// Scripted provider that emits realistic streaming events with controllable TTFT,
// duration, itemized usage/cost (including cacheWrite1h, reasoning, billed), and errors.
function scriptedProvider(providerName, modelSpecs, responder) {
  const api = `scripted-${providerName}`;
  let callIndex = 0;
  const models = modelSpecs.map(spec => ({
    id: spec.id,
    name: spec.id,
    api,
    provider: providerName,
    baseUrl: "http://127.0.0.1",
    reasoning: true,
    input: ["text", "image"],
    cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
    contextWindow: 128_000,
    maxTokens: 16_384,
  }));
  const stream = (model, promptCtx, options) => {
    const out = createAssistantMessageEventStream();
    const index = callIndex++;
    void (async () => {
      try {
        const plan = await responder({ index, model, promptCtx, options });
        if (plan.ttftDelayMs) await delay(plan.ttftDelayMs, undefined, { signal: options?.signal });
        const message = {
          role: "assistant",
          content: plan.content ?? [{ type: "text", text: plan.text ?? "ok" }],
          api: model.api,
          provider: model.provider,
          model: model.id,
          usage: plan.usage ?? (plan.stopReason === "error" ? {
            input: 0,
            output: 0,
            cacheRead: 0,
            cacheWrite: 0,
            totalTokens: 0,
            cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
          } : {
            input: 200,
            output: 100,
            cacheRead: 800,
            cacheWrite: 0,
            cacheWrite1h: 0,
            reasoning: 0,
            totalTokens: 1100,
            cost: { input: 0.002, output: 0.004, cacheRead: 0.0008, cacheWrite: 0, total: 0.0068, billed: false },
          }),
          stopReason: plan.stopReason ?? "stop",
          ...(plan.errorMessage ? { errorMessage: plan.errorMessage } : {}),
          timestamp: plan.timestamp ?? Date.now(),
        };
        if (message.stopReason === "error") {
          out.push({ type: "error", reason: "error", error: message });
          out.end(message);
          return;
        }
        out.push({ type: "start", partial: { ...message, content: [] } });
        if (plan.text !== undefined) {
          out.push({ type: "text_start", contentIndex: 0, partial: message });
          out.push({ type: "text_delta", contentIndex: 0, delta: plan.text, partial: message });
          if (plan.decodeDelayMs) await delay(plan.decodeDelayMs, undefined, { signal: options?.signal });
          out.push({ type: "text_end", contentIndex: 0, content: plan.text, partial: message });
        } else if (plan.decodeDelayMs) {
          await delay(plan.decodeDelayMs, undefined, { signal: options?.signal });
        }
        out.push({ type: "done", reason: message.stopReason, message });
        out.end(message);
      } catch (err) {
        const aborted = options?.signal?.aborted === true;
        const msg = {
          role: "assistant",
          content: [],
          api: model.api,
          provider: model.provider,
          model: model.id,
          usage: {
            input: 0, output: 0, cacheRead: 0, cacheWrite: 0, totalTokens: 0,
            cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
          },
          stopReason: aborted ? "aborted" : "error",
          errorMessage: aborted ? "Aborted" : String(err),
          timestamp: Date.now(),
        };
        out.push({ type: "error", reason: aborted ? "aborted" : "error", error: msg });
        out.end(msg);
      }
    })();
    return out;
  };
  return createProvider({
    id: providerName,
    auth: { apiKey: { name: "Scripted", resolve: async () => ({ auth: {} }) } },
    models,
    api: { stream, streamSimple: stream },
  });
}

test("live telemetry captures TTFT, duration, itemized cache costs, compaction/title separation, 429 retries, and tool errors", async t => {
  const dir = await mkdtemp(join(tmpdir(), "hush-telemetry-live-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const wsDir = join(dir, "workspace");
  await mkdir(wsDir, { recursive: true });

  const store = await openMetricsStore({ path: ":memory:", storeId: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" });
  assert.ok(store);
  const errors = [];
  const collector = new MetricsCollector({ store, defaultCwd: wsDir, onError: label => errors.push(label) });
  t.after(() => collector.close());

  const models = createModels();
  let streamCalls = 0;
  const provider = scriptedProvider("scripted", [{ id: "m-fast" }, { id: "m-pro" }], ({ promptCtx }) => {
    const allText = [
      promptCtx.systemPrompt ?? "",
      ...(promptCtx.messages ?? []).map(m => typeof m.content === "string" ? m.content : JSON.stringify(m.content)),
    ].join("\n");
    if (allText.includes("plain-text title")) {
      return {
        ttftDelayMs: 5,
        decodeDelayMs: 5,
        text: "Metrics Title",
        usage: {
          input: 50, output: 10, cacheRead: 0, cacheWrite: 0, totalTokens: 60,
          cost: { input: 0.0001, output: 0.0001, cacheRead: 0, cacheWrite: 0, total: 0.0002 },
        },
      };
    }
    // Compaction request (Durable's compaction prompt includes "<conversation>")
    if (allText.includes("<conversation>")) {
      return {
        ttftDelayMs: 8,
        decodeDelayMs: 8,
        text: "## Goal\nSummary of conversation.",
        usage: {
          input: 400, output: 80, cacheRead: 0, cacheWrite: 0, totalTokens: 480,
          cost: { input: 0.001, output: 0.002, cacheRead: 0, cacheWrite: 0, total: 0.003 },
        },
      };
    }
    const call = streamCalls++;
    // Turn 1, attempt 1: 429 rate-limit error (triggers retry)
    if (call === 0) {
      return {
        ttftDelayMs: 5,
        stopReason: "error",
        errorMessage: "429 Too Many Requests: rate limit exceeded",
      };
    }
    // Turn 1, attempt 2: issues 2 tool calls (one ok, one error)
    if (call === 1) {
      return {
        ttftDelayMs: 12,
        decodeDelayMs: 18,
        stopReason: "toolUse",
        content: [
          { type: "toolCall", id: "tc-1", name: "probe", arguments: { fail: false } },
          { type: "toolCall", id: "tc-2", name: "probe", arguments: { fail: true } },
        ],
        usage: {
          input: 200,
          output: 60,
          cacheRead: 700,
          cacheWrite: 100,
          cacheWrite1h: 40,
          reasoning: 25,
          totalTokens: 1060,
          cost: { input: 0.002, output: 0.003, cacheRead: 0.0007, cacheWrite: 0.0015, total: 0.0072, billed: true },
        },
      };
    }
    // Turn 1, round 2: final answer after tool results
    return {
      ttftDelayMs: 10,
      decodeDelayMs: 25,
      text: "Completed with one tool error.",
      usage: {
        input: 100,
        output: 120,
        cacheRead: 900,
        cacheWrite: 0,
        cacheWrite1h: 0,
        reasoning: 35,
        totalTokens: 1120,
        cost: { input: 0.001, output: 0.006, cacheRead: 0.0009, cacheWrite: 0, total: 0.0079, billed: true },
      },
    };
  });
  models.setProvider(provider);

  const probeTool = defineExtension({
    name: "probe-ext",
    tools: [defineTool({
      name: "probe",
      description: "Test tool",
      parameters: { type: "object", properties: { fail: { type: "boolean" } }, required: ["fail"], additionalProperties: false },
      async execute(args) {
        if (args.fail) throw new Error("boom");
        return { output: [{ type: "text", text: "ok" }] };
      },
    })],
  });
  const registry = createRegistry();
  registry.install(probeTool);

  const storage = new MemoryStorage();
  const harness = await Harness.open(storage, {
    models,
    registry,
    telemetry: collector.telemetry,
    settings: {
      compaction: { enabled: true, keepRecentTokens: 1, reserveTokens: 1000 },
      retry: { enabled: true, maxRetries: 2, baseDelayMs: 10, maxAgentDelayMs: 50 },
    },
  }, context);
  t.after(() => harness.close(context));
  collector.attach(harness, storage, { runBackfill: false });

  const conv = await harness.root(context, {
    agent: {
      cwd: wsDir,
      model: { provider: "scripted", modelId: "m-fast" },
      thinkingLevel: "medium",
      extensions: [probeTool],
    },
  });
  harness.resume();

  const sub = await conv.submit({
    type: "input",
    requestId: "req-1",
    content: [
      { type: "text", text: "Run probe twice" },
      { type: "image", data: "AAAA", mimeType: "image/png" },
    ],
  }, context);
  const settled = await sub.wait(context);
  assert.equal(settled.status, "done");

  // Also trigger a title call via titleTelemetry (call_kind = "title").
  const titleGen = threadTitleGenerator(models, { provider: "scripted", modelId: "m-fast" }, collector.titleTelemetry({ cwd: wsDir }));
  const generatedTitle = await titleGen("Run probe twice", "Completed", AbortSignal.timeout(5_000));
  assert.equal(generatedTitle, "Metrics Title");

  // Also trigger a compaction call (call_kind = "compaction").
  const compactTask = await conv.compact(undefined, context);
  await harness.waitForTask(compactTask, context);
  await collector.flush();

  assert.deepEqual(errors, []);
  const wsKey = await workspaceIdentity(wsDir, AbortSignal.timeout(5_000));

  const runs = store.queryRuns();
  assert.equal(runs.length, 1);
  const run = runs[0];
  assert.equal(run.settlement, "done");
  assert.equal(run.runSource, "user");
  assert.equal(run.workspaceKey, wsKey);
  assert.equal(run.workspaceName, "workspace");
  assert.equal(run.provider, "scripted");
  assert.equal(run.modelId, "m-fast");
  assert.equal(run.thinkingLevel, "medium");
  assert.equal(run.turnIndex, 1);
  assert.equal(run.promptChars, "Run probe twice".length);
  assert.equal(run.hasImages, true);
  assert.equal(run.turnRounds, 2);
  assert.equal(run.toolCalls, 2);
  assert.equal(run.toolErrors, 1);
  assert.equal(run.retries, 1);
  assert.equal(run.rateLimitRetries, 1);
  assert.equal(run.compactions, 0); // compaction was triggered after turn 1 settled
  assert.equal(run.inputTokens, 300);
  assert.equal(run.outputTokens, 180);
  assert.equal(run.cacheReadTokens, 1600);
  assert.equal(run.cacheWriteTokens, 100);
  assert.equal(run.cacheWrite1hTokens, 40);
  assert.equal(run.reasoningTokens, 60);
  assert.equal(run.totalTokens, 2180);
  assert.ok(Math.abs(run.costInputUsd - 0.003) < 1e-12);
  assert.ok(Math.abs(run.costOutputUsd - 0.009) < 1e-12);
  assert.ok(Math.abs(run.costCacheReadUsd - 0.0016) < 1e-12);
  assert.ok(Math.abs(run.costCacheWriteUsd - 0.0015) < 1e-12);
  assert.ok(Math.abs(run.costUsd - 0.0151) < 1e-12);
  assert.equal(run.costIsBilled, true);
  assert.equal(computeCacheHitRate(run.inputTokens, run.cacheReadTokens, run.cacheWriteTokens), 1600 / 2000);

  // Verify generation call_kind separation and live TTFT/duration capture.
  const userGens = store.queryGenerations({ callKinds: ["generation"] });
  assert.equal(userGens.length, 3); // 1 failed 429 retry + 2 committed assistant entries
  const failedRetry = userGens.find(g => g.stopReason === "error");
  assert.ok(failedRetry);
  assert.equal(failedRetry.isRateLimitRetry, true);
  assert.equal(failedRetry.attempt, 1);
  assert.equal(failedRetry.runId, run.runId);

  const succeededGens = userGens.filter(g => g.stopReason !== "error");
  assert.equal(succeededGens.length, 2);
  for (const g of succeededGens) {
    assert.ok(g.entryId !== null);
    assert.ok(g.ttftMs !== null && g.ttftMs >= 0);
    assert.ok(g.durationMs !== null && g.durationMs > g.ttftMs);
    assert.ok(computeOutputTokPerSec(g.outputTokens, g.durationMs, g.ttftMs) > 0);
    assert.equal(g.costIsBilled, true);
  }
  assert.ok(succeededGens.some(g => g.attempt === 2 && g.cacheWrite1hTokens === 40 && g.reasoningTokens === 25));

  const titleGens = store.queryGenerations({ callKinds: ["title"] });
  assert.equal(titleGens.length, 1);
  assert.equal(titleGens[0].workspaceKey, wsKey);
  assert.equal(titleGens[0].inputTokens, 50);

  const compactGens = store.queryGenerations({ callKinds: ["compaction"] });
  assert.equal(compactGens.length, 1);
  assert.equal(compactGens[0].workspaceKey, wsKey);
  assert.equal(compactGens[0].inputTokens, 400);

  assert.equal(isRateLimitMessage("HTTP 429 Too Many Requests"), true);
  assert.equal(isRateLimitMessage("syntax error"), false);
});

test("next-turn model/thinking switches, abort, checkpoint rewind, and subagent workspace attribution", async t => {
  const dir = await mkdtemp(join(tmpdir(), "hush-telemetry-proxies-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const repo = join(dir, "repo");
  const childDir = join(dir, "child-other");
  await mkdir(repo, { recursive: true });
  await mkdir(childDir, { recursive: true });

  const gitEnv = {
    ...process.env,
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_AUTHOR_NAME: "Hush",
    GIT_AUTHOR_EMAIL: "hush@example.com",
    GIT_COMMITTER_NAME: "Hush",
    GIT_COMMITTER_EMAIL: "hush@example.com",
  };
  await exec("git", ["init", "-q", repo], { env: gitEnv });
  await writeFile(join(repo, "a.txt"), "hello\n");
  await exec("git", ["-C", repo, "add", "a.txt"], { env: gitEnv });
  await exec("git", ["-C", repo, "commit", "-q", "-m", "init"], { env: gitEnv });

  const store = await openMetricsStore({ path: ":memory:", storeId: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" });
  assert.ok(store);
  const collector = new MetricsCollector({ store, defaultCwd: repo });
  t.after(() => collector.close());

  const models = createModels();
  let holdAbort = false;
  models.setProvider(scriptedProvider("prov", [{ id: "small" }, { id: "large" }], async ({ options }) => {
    if (holdAbort) {
      await delay(5_000, undefined, { signal: options?.signal });
    }
    return { ttftDelayMs: 2, decodeDelayMs: 2, text: "done" };
  }));

  const RewindDoc = defineDocFamily({
    kind: "hush.rewind",
    version: 1,
    family: true,
    scope: "conversation",
    history: "latest",
    fork: "initial",
    initial: () => ({}),
    checkpointWhen: () => true,
  });

  const registry = createRegistry();
  const storage = new MemoryStorage();
  const harness = await Harness.open(storage, {
    models,
    registry,
    telemetry: collector.telemetry,
    settings: { compaction: { enabled: false }, retry: { enabled: false } },
  }, context);
  t.after(() => harness.close(context));
  collector.attach(harness, storage, { runBackfill: false });

  const conv = await harness.root(context, {
    agent: { cwd: repo, model: { provider: "prov", modelId: "small" }, thinkingLevel: "low" },
  });
  harness.resume();

  // Turn 1: prov/small, thinking=low
  const s1 = await conv.submit({ type: "input", requestId: "t1", content: "turn one" }, context);
  const r1 = await s1.wait(context);
  assert.equal(r1.status, "done");

  // Turn 2: upgrade thinking to high on same model
  await conv.configure({ thinkingLevel: "high" }, context);
  const s2 = await conv.submit({ type: "input", requestId: "t2", content: "turn two" }, context);
  const r2 = await s2.wait(context);
  assert.equal(r2.status, "done");

  // Turn 3: switch model to prov/large, thinking=medium
  await conv.configure({ model: { provider: "prov", modelId: "large" }, thinkingLevel: "medium" }, context);
  const s3 = await conv.submit({ type: "input", requestId: "t3", content: "turn three" }, context);
  const r3 = await s3.wait(context);
  assert.equal(r3.status, "done");

  // Turn 4: abort mid-flight
  holdAbort = true;
  const s4 = await conv.submit({ type: "input", requestId: "t4", content: "turn four" }, context);
  await delay(30);
  await conv.abort(context);
  const r4 = await s4.wait(context);
  assert.equal(r4.status, "unanswered");
  holdAbort = false;

  // Checkpoint rewind back to Turn 1's answer entry => marks Turns 2, 3, 4 rewound, keeps Turn 1 untouched.
  await conv.commit(async tx => {
    const doc = await tx.doc(RewindDoc, conv.id, "rw-1", null);
    doc.result = { id: "rw-1", threadId: String(conv.id), atEntryId: String(r1.answer), mode: "transcript", state: "ready" };
  }, context);

  // Owned child conversation (subagent) with a different cwd still attributes to parent's repo workspace.
  const childId = await conv.commit(async tx => {
    const ownerTask = await tx.createTask({
      definition: {
        name: "fixture.owner",
        version: 1,
        initial: () => ({ phase: "done" }),
        phases: { done: async (_task, runtime, ctx) => { await runtime.commit(() => ({ status: "terminal", outcome: { status: "completed", result: null } }), ctx); } },
      },
    }, {}, { ownership: { kind: "conversation" }, conversationId: conv.id });
    const created = await tx.createConversation({
      ownership: { kind: "task", conversationId: conv.id, taskId: ownerTask },
    });
    return created.id;
  }, context);
  const child = await harness.conversation(childId, context);
  assert.ok(child);
  await child.configure({ cwd: childDir, model: { provider: "prov", modelId: "small" }, thinkingLevel: "off" }, context);
  const childSub = await child.submit({ type: "input", requestId: "c1", content: "subagent task" }, context);
  assert.equal((await childSub.wait(context)).status, "done");

  await collector.flush();

  const repoKey = await workspaceIdentity(repo, AbortSignal.timeout(5_000));
  const tierOrder = new Map([["prov/small", 0], ["prov/large", 1]]);

  const run1 = store.getRun(`sub:${s1.id}`);
  const run2 = store.getRun(`sub:${s2.id}`);
  const run3 = store.getRun(`sub:${s3.id}`);
  const run4 = store.getRun(`sub:${s4.id}`);
  const childRun = store.getRun(`sub:${childSub.id}`);

  assert.ok(run1 && run2 && run3 && run4 && childRun);
  // Turn 1 -> Turn 2: thinking escalated on same model
  assert.equal(run1.turnIndex, 1);
  assert.equal(run1.switchedNextTurn, true);
  assert.equal(run1.nextModelId, "small");
  assert.equal(run1.nextThinkingLevel, "high");
  assert.equal(deriveEscalation(run1), true);
  assert.equal(run1.rewound, false);

  // Turn 2 -> Turn 3: model upgraded small -> large
  assert.equal(run2.turnIndex, 2);
  assert.equal(run2.prevModelId, "small");
  assert.equal(run2.prevThinkingLevel, "low");
  assert.equal(run2.switchedNextTurn, true);
  assert.equal(run2.nextModelId, "large");
  assert.equal(deriveEscalation(run2), false);
  assert.equal(deriveEscalation(run2, tierOrder), true);
  assert.equal(run2.rewound, true);

  assert.equal(run3.turnIndex, 3);
  assert.equal(run3.prevModelId, "small");
  assert.equal(run3.rewound, true);

  // Turn 4: aborted
  assert.equal(run4.aborted, true);
  assert.equal(run4.settlement, "unanswered");
  assert.equal(run4.failureReason, "aborted");
  assert.equal(run4.rewound, true);

  // Subagent inherits parent's repo workspace without double-counting into parent runs
  assert.equal(childRun.isSubagent, true);
  assert.equal(childRun.parentConversationId, conv.id);
  assert.equal(childRun.runSource, "subagent");
  assert.equal(childRun.workspaceKey, repoKey);
  assert.equal(childRun.workspaceName, "repo");
  assert.equal(childRun.cwd, childDir);
  const subGens = store.queryGenerations({ callKinds: ["subagent"] });
  assert.equal(subGens.length, 1);
  assert.equal(subGens[0].workspaceKey, repoKey);
});

test("idempotent history.sqlite backfill and fault-tolerant writes when metrics.sqlite fails", async t => {
  const dir = await mkdtemp(join(tmpdir(), "hush-telemetry-backfill-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const runtime = join(dir, "runtime");
  const wsDir = join(dir, "proj");
  await mkdir(runtime, { mode: 0o700 });
  await mkdir(wsDir, { recursive: true });
  const identity = await initializeStore(runtime);

  const models = createModels();
  models.setProvider(scriptedProvider("bf", [{ id: "m1" }, { id: "m2" }], () => ({
    text: "historical answer",
    usage: {
      input: 150,
      output: 75,
      cacheRead: 350,
      cacheWrite: 50,
      cacheWrite1h: 20,
      reasoning: 15,
      totalTokens: 625,
      cost: { input: 0.001, output: 0.002, cacheRead: 0.0003, cacheWrite: 0.0005, total: 0.0038, billed: true },
    },
  })));

  // Phase 1: create history in history.sqlite BEFORE MetricsCollector exists.
  const historyPath = join(runtime, "history.sqlite");
  let storage = await openNodeSqliteStorage(historyPath);
  let harness = await Harness.open(storage, {
    models,
    registry: createRegistry(),
    settings: { compaction: { enabled: false }, retry: { enabled: false } },
  }, context);
  const conv1 = await harness.root(context, {
    agent: { cwd: wsDir, model: { provider: "bf", modelId: "m1" }, thinkingLevel: "low" },
  });
  harness.resume();
  await (await conv1.submit({ type: "input", requestId: "h1", content: "first historical prompt" }, context)).wait(context);
  await conv1.configure({ model: { provider: "bf", modelId: "m2" }, thinkingLevel: "high" }, context);
  await (await conv1.submit({ type: "input", requestId: "h2", content: "second historical prompt" }, context)).wait(context);
  await harness.close(context);

  // Phase 2: reopen history.sqlite, attach MetricsCollector, run backfill twice (idempotent).
  storage = await openNodeSqliteStorage(historyPath);
  const metricsStore = await openMetricsStore({ dataDir: runtime, storeId: identity.storeId });
  assert.ok(metricsStore);
  const errors = [];
  const collector = new MetricsCollector({ store: metricsStore, defaultCwd: wsDir, onError: label => errors.push(label) });
  harness = await Harness.open(storage, {
    models,
    registry: createRegistry(),
    telemetry: collector.telemetry,
    settings: { compaction: { enabled: false }, retry: { enabled: false } },
  }, context);
  t.after(() => harness.close(context));
  collector.attach(harness, storage, { runBackfill: true });
  await collector.flush();

  assert.equal(errors.length, 0);
  assert.equal(metricsStore.queryRuns().length, 2);
  assert.equal(metricsStore.queryGenerations().length, 2);
  const watermarkAfterFirst = metricsStore.getMeta().backfillWatermark;
  assert.ok(watermarkAfterFirst > 0);

  // Second backfill produces zero duplicates.
  await collector.backfill();
  assert.equal(metricsStore.queryRuns().length, 2);
  assert.equal(metricsStore.queryGenerations().length, 2);

  const runsAsc = metricsStore.queryRuns().reverse();
  assert.equal(runsAsc[0].modelId, "m1");
  assert.equal(runsAsc[0].switchedNextTurn, true);
  assert.equal(runsAsc[0].nextModelId, "m2");
  assert.equal(runsAsc[0].cacheWrite1hTokens, 20);
  assert.equal(runsAsc[0].reasoningTokens, 15);
  assert.equal(runsAsc[0].costIsBilled, true);
  assert.equal(runsAsc[0].promptChars, "first historical prompt".length);
  assert.equal(runsAsc[1].prevModelId, "m1");

  // Phase 3: fault tolerance — force metricsStore failure (close DB underneath) and verify live run still succeeds.
  metricsStore.close();
  const root = await harness.root(context);
  harness.resume();
  const liveRes = await (await root.submit({ type: "input", requestId: "h3", content: "must survive metrics failure" }, context)).wait(context);
  assert.equal(liveRes.status, "done");
  await collector.flush();
  assert.ok(errors.includes("metrics_write_failed"), "expected safe error report when metrics DB is closed");
  // A current query must fail, but the broken metrics store cannot block shutdown.
  await assert.rejects(collector.flush({ strict: true }), { code: "ERR_INVALID_STATE" });
  await collector.close();
});

test("startBackend wires MetricsCollector into Harness.open and writes metrics.sqlite in --data-dir", t => checkBackendMetrics(t, false));
test("a linked timing received while Harness closes survives reopen", t => checkBackendMetrics(t, true));

async function checkBackendMetrics(t, lateTiming) {
  const dir = await mkdtemp(join(tmpdir(), "hush-telemetry-backend-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const agentDir = join(dir, "profile");
  const dataDir = join(dir, "runtime");
  const cwd = join(dir, "work");
  await mkdir(agentDir, { mode: 0o700 });
  await mkdir(dataDir, { mode: 0o700 });
  await mkdir(cwd, { recursive: true });
  await chmod(agentDir, 0o700);
  await chmod(dataDir, 0o700);

  const app = await startBackend({
    agentDir,
    dataDir,
    socket: join(dataDir, "hush.sock"),
    cwd,
    faux: true,
    ephemeral: false,
    idleMs: 60_000,
    scheduleLateMs: 900_000,
    supervisor: false,
  });
  let closed = false;
  t.after(async () => { if (!closed) await app.close(); });

  const sub = await app.root.submit({ type: "input", requestId: "smoke-1", content: "hello metrics" }, context);
  const result = await sub.wait(context);
  assert.equal(result.status, "done");
  await app.metrics.flush();
  if (lateTiming) {
    // Force a final linked timing after Pi seals admission but before close
    // returns. The collector must still be able to read the agent and run.
    const closeHarness = app.harness.close.bind(app.harness);
    app.harness.close = async ctx => {
      const closing = closeHarness(ctx);
      await app.metrics.telemetry.startSpan({ name: "pi.durable.phase", attributes: {
        "conversation.id": app.root.id, attempt: 7,
      } }, async phase => {
        await phase.startSpan({ name: "pi.ai.request" }, async span => span.addEvent("pi.ai.first_chunk"));
        phase.addEvent("pi.durable.entry", { "entry.id": result.answer, "entry.kind": "pi.assistant" });
      });
      await closing;
    };
  }
  await app.close();
  closed = true;

  // Verify metrics.sqlite exists beside history.sqlite with the recorded run and generation.
  const manifestStore = await openMetricsStore({
    dataDir,
    storeId: (await import("../../dist/backend/src/profile.js")).checkStoreProfile
      ? (await (await import("../../dist/backend/src/profile.js")).checkStoreProfile(dataDir)).storeId
      : "",
  });
  assert.ok(manifestStore);
  try {
    const runs = manifestStore.queryRuns();
    assert.equal(runs.length, 1);
    assert.equal(runs[0].settlement, "done");
    assert.equal(runs[0].promptChars, "hello metrics".length);
    assert.equal(runs[0].workspaceName, "work");
    const gens = manifestStore.queryGenerations();
    assert.equal(gens.length, 1);
    assert.equal(gens[0].attempt, lateTiming ? 7 : 1);
    assert.ok(gens[0].ttftMs !== null && gens[0].ttftMs >= 0);
    assert.ok(gens[0].durationMs !== null && gens[0].durationMs >= gens[0].ttftMs);
    assert.ok(metricsName === "metrics.sqlite");
  } finally {
    manifestStore.close();
  }
}

test("incremental per-turn projection avoids full-history rescans and backfill skips up-to-date conversations", async t => {
  const dir = await mkdtemp(join(tmpdir(), "hush-telemetry-inc-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const runtime = join(dir, "runtime");
  const wsDir = join(dir, "proj");
  await mkdir(runtime, { mode: 0o700 });
  await mkdir(wsDir, { recursive: true });
  const identity = await initializeStore(runtime);

  const models = createModels();
  models.setProvider(scriptedProvider("inc", [{ id: "m1" }, { id: "m2" }], () => ({
    ttftDelayMs: 1,
    decodeDelayMs: 1,
    text: "ok",
  })));

  const historyPath = join(runtime, "history.sqlite");
  let rawStorage = await openNodeSqliteStorage(historyPath);
  const entryQueries = [];
  const docScans = [];
  const wrapStorage = s => new Proxy(s, {
    get(target, prop, receiver) {
      if (prop === "scanEntries") {
        return (query, limit, cursor, ctx) => {
          entryQueries.push({ ...query, limit });
          return target.scanEntries(query, limit, cursor, ctx);
        };
      }
      if (prop === "scanDocuments") {
        return (query, limit, cursor, ctx) => {
          docScans.push({ ...query });
          return target.scanDocuments(query, limit, cursor, ctx);
        };
      }
      const value = Reflect.get(target, prop, receiver);
      return typeof value === "function" ? value.bind(target) : value;
    },
  });

  let storage = wrapStorage(rawStorage);
  let metricsStore = await openMetricsStore({ dataDir: runtime, storeId: identity.storeId });
  assert.ok(metricsStore);
  let collector = new MetricsCollector({ store: metricsStore, defaultCwd: wsDir });
  let harness = await Harness.open(collector.retainHistory(storage), {
    models,
    registry: createRegistry(),
    telemetry: collector.telemetry,
    settings: { compaction: { enabled: false }, retry: { enabled: false } },
  }, context);

  let closedAll = false;
  t.after(async () => {
    if (closedAll) return;
    await collector.closeHarness(harness);
    await collector.close();
  });

  collector.attach(harness, storage, { runBackfill: true });
  await collector.flush();

  const conv = await harness.root(context, {
    agent: { cwd: wsDir, model: { provider: "inc", modelId: "m1" }, thinkingLevel: "low" },
  });
  harness.resume();

  // Run 8 turns sequentially and verify later turns only scan entries after earlier settled answers.
  const answers = [];
  for (let i = 0; i < 8; i++) {
    if (i === 4) await conv.configure({ model: { provider: "inc", modelId: "m2" }, thinkingLevel: "high" }, context);
    entryQueries.length = 0;
    const sub = await conv.submit({ type: "input", requestId: `inc-${i}`, content: `prompt ${i}` }, context);
    const res = await sub.wait(context);
    assert.equal(res.status, "done");
    answers.push(res.answer);
    await collector.flush();
    if (i >= 2) {
      const ascendingScans = entryQueries.filter(q => q.order === "ascending" && q.conversationId === conv.id);
      assert.ok(ascendingScans.length > 0);
      assert.ok(
        ascendingScans.every(q => typeof q.minEntryId === "number" && q.minEntryId > answers[i - 2]),
        `turn ${i + 1} should scan incrementally after turn ${i - 1}'s answer (${answers[i - 2]}), saw ${JSON.stringify(ascendingScans)}`,
      );
    }
  }

  const runsAfterLive = metricsStore.queryRuns().reverse();
  assert.equal(runsAfterLive.length, 8);
  assert.deepEqual(runsAfterLive.map(r => r.turnIndex), [1, 2, 3, 4, 5, 6, 7, 8]);
  assert.equal(runsAfterLive[3].switchedNextTurn, true);
  assert.equal(runsAfterLive[3].nextModelId, "m2");
  assert.equal(runsAfterLive[4].prevModelId, "m1");
  assert.ok(metricsStore.getMeta().backfillWatermark >= answers[7]);

  await collector.closeHarness(harness);
  await collector.close();

  // Reopen on the same store: startup backfill should skip the up-to-date conversation completely.
  rawStorage = await openNodeSqliteStorage(historyPath);
  storage = wrapStorage(rawStorage);
  metricsStore = await openMetricsStore({ dataDir: runtime, storeId: identity.storeId });
  assert.ok(metricsStore);
  collector = new MetricsCollector({ store: metricsStore, defaultCwd: wsDir });
  harness = await Harness.open(collector.retainHistory(storage), {
    models,
    registry: createRegistry(),
    telemetry: collector.telemetry,
    settings: { compaction: { enabled: false }, retry: { enabled: false } },
  }, context);

  entryQueries.length = 0;
  docScans.length = 0;
  collector.attach(harness, storage, { runBackfill: true });
  await collector.flush();

  const reopened = metricsStore.queryGenerations();
  assert.equal(reopened.length, 8);
  assert.ok(reopened.every(g => g.durationMs !== null && g.ttftMs !== null));
  const fullEntryScansOnReboot = entryQueries.filter(q => q.order === "ascending");
  assert.equal(fullEntryScansOnReboot.length, 0, `expected 0 ascending entry scans on clean reboot, saw ${JSON.stringify(fullEntryScansOnReboot)}`);
  const metricsDocScans = docScans.filter(q => q.kind === "hush.plan-run-log" || q.kind === "hush.schedule" || q.kind === "hush.rewind");
  assert.equal(metricsDocScans.length, 0, `expected 0 doc scans on clean reboot, saw ${JSON.stringify(metricsDocScans)}`);

  // Submitting turn 9 after reboot still projects incrementally with turnIndex = 9 and minEntryId > answers[7].
  const rootAfterReboot = await harness.root(context);
  harness.resume();
  entryQueries.length = 0;
  const sub9 = await rootAfterReboot.submit({ type: "input", requestId: "inc-8", content: "prompt 8" }, context);
  assert.equal((await sub9.wait(context)).status, "done");
  await collector.flush();

  const turn9Scans = entryQueries.filter(q => q.order === "ascending" && q.conversationId === rootAfterReboot.id);
  assert.ok(turn9Scans.length > 0);
  assert.ok(
    turn9Scans.every(q => typeof q.minEntryId === "number" && q.minEntryId > answers[7]),
    `turn 9 after reboot should scan incrementally after answer ${answers[7]}, saw ${JSON.stringify(turn9Scans)}`,
  );
  const runsAfter9 = metricsStore.queryRuns().reverse();
  assert.equal(runsAfter9.length, 9);
  assert.equal(runsAfter9[8].turnIndex, 9);
  assert.equal(runsAfter9[8].prevModelId, "m2");

  await collector.closeHarness(harness);
  await collector.close();
  closedAll = true;
});

test("active turn projects a bounded tail and reconciles all rows at settlement", t => checkActiveTurn(t, false));
test("active turn projects a bounded tail after a 429 retry", t => checkActiveTurn(t, true));

async function checkActiveTurn(t, retry) {
  const rounds = 24;
  const store = await openMetricsStore({ path: ":memory:", storeId: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" });
  const errors = [];
  const collector = new MetricsCollector({ store, onError: label => errors.push(label) });
  t.after(() => collector.close());
  const models = createModels();
  let midway;
  models.setProvider(scriptedProvider("tail", [{ id: "test" }], async ({ index }) => {
    if (retry && index === 0) return { stopReason: "error", errorMessage: "429 Too Many Requests" };
    const round = index - Number(retry);
    if (round === rounds / 2) {
      await collector.flush({ strict: true });
      midway = { run: store.queryRuns()[0], rows: store.queryGenerations() };
    }
    return round < rounds ? {
      stopReason: "toolUse",
      content: [{ type: "toolCall", id: `call-${index}`, name: "probe", arguments: {} }],
    } : { text: "done" };
  }));
  const extension = defineExtension({
    name: "probe-ext",
    tools: [defineTool({
      name: "probe", description: "Test tool",
      parameters: { type: "object", properties: {}, additionalProperties: false },
      async execute() { return { output: [{ type: "text", text: "ok" }] }; },
    })],
  });
  const registry = createRegistry();
  registry.install(extension);
  const storage = new MemoryStorage();
  const harness = await Harness.open(storage, {
    models, registry, telemetry: collector.telemetry,
    settings: { compaction: { enabled: false }, retry: { enabled: retry, maxRetries: 2, baseDelayMs: 10, maxAgentDelayMs: 50 } },
  }, context);
  t.after(() => harness.close(context));
  let read = 0, upserts = 0;
  const write = store.upsertGeneration.bind(store);
  store.upsertGeneration = gen => { upserts++; write(gen); };
  collector.attach(harness, new Proxy(storage, {
    get(target, key) {
      if (key === "scanEntries") return async (...args) => {
        const page = await target.scanEntries(...args);
        read += page.items.length;
        return page;
      };
      const value = target[key];
      return typeof value === "function" ? value.bind(target) : value;
    },
  }), { runBackfill: false });
  const conv = await harness.root(context, {
    agent: { model: { provider: "tail", modelId: "test" }, extensions: [extension] },
  });
  harness.resume();
  const sub = await conv.submit({ type: "input", requestId: "tail-1", content: "test" }, context);
  assert.equal((await sub.wait(context)).status, "done");
  // The submission can resolve before the final phase publishes its timing.
  for (let i = 0; i < 100; i++) {
    await delay(1);
    await collector.flush();
    const timed = store.queryGenerations().filter(g => g.entryId !== null && g.durationMs !== null);
    if (timed.length === rounds + 1 + Number(retry)) break;
  }
  assert.deepEqual(errors, []);
  assert.equal(midway.run.settlement, null);
  assert.equal(midway.run.turnRounds, rounds / 2);
  assert.equal(midway.run.toolCalls, rounds / 2);
  assert.equal(midway.run.inputTokens, rounds / 2 * 200);
  assert.equal(midway.run.retries, Number(retry));
  assert.equal(midway.run.rateLimitRetries, Number(retry));
  assert.equal(midway.rows.length, rounds / 2 + Number(retry));
  assert.ok(midway.rows.every(g => g.runId === midway.run.runId && g.durationMs !== null));
  const [run] = store.queryRuns();
  assert.equal(run.retries, Number(retry));
  assert.equal(run.rateLimitRetries, Number(retry));
  assert.equal(run.settlement, "done");
  assert.equal(run.toolCalls, rounds);
  assert.equal(run.turnRounds, rounds + 1);
  assert.equal(run.inputTokens, (rounds + 1) * 200);
  const rows = store.queryGenerations();
  assert.equal(rows.length, rounds + 1 + Number(retry));
  assert.ok(rows.every(g => g.runId === run.runId && g.durationMs !== null));
  assert.ok(upserts <= 8 * rounds, `generation writes: ${upserts}`);
  assert.ok(read <= 20 * rounds, `scanned entries: ${read}`);
}

function barrierFixture(t) {
  const events = [];
  const collector = new MetricsCollector({
    store: {
      getRun() {},
      upsertRun() { events.push("run"); },
      upsertGenerationTiming() { events.push("timing"); },
      upsertGeneration() { events.push("standalone"); },
      close() { events.push("close"); },
    },
    onError: label => events.push(label),
  });
  let publish;
  const storage = {
    async conversation(id) { return { id }; },
    async scanEntries() { return { items: [{ id: 3, conversationId: 1, kind: "pi.user", model: [] }] }; },
    async scanSubmissions() { return { items: [{ id: 2, conversationId: 1, type: "input", entry: 3, status: "placed" }] }; },
  };
  collector.attach({
    observeCommits(observer) {
      publish = () => observer.advance({ changes: [{ type: "conversation", value: { id: 1 } }] });
      return { detach() { events.push("detach"); } };
    },
    async snapshot() { return {}; },
  }, storage, { runBackfill: false });
  t.after(() => collector.close());
  return { collector, storage, events, publish };
}

test("flush includes a same-stack commit and close drains before closing SQLite exactly once", async t => {
  const { collector, events, publish } = barrierFixture(t);
  publish();
  await collector.flush();
  assert.deepEqual(events, ["run"]);
  publish();
  const closing = collector.close();
  assert.equal(collector.close(), closing);
  await closing;
  assert.deepEqual(events, ["run", "detach", "run", "close"]);
});

test("close includes the projection scheduled by an accepted phase timing", async t => {
  const { collector, events } = barrierFixture(t);
  await collector.telemetry.startSpan({ name: "pi.durable.phase", attributes: { "conversation.id": 1 } }, async phase => {
    await phase.startSpan({ name: "pi.ai.request" }, async () => {});
    phase.addEvent("pi.durable.entry", { "entry.id": 4, "entry.kind": "pi.assistant" });
  });
  await collector.close();
  assert.deepEqual(events, ["detach", "timing", "run", "close"]);
});

test("a lost span write is logged without disabling later reads or shutdown", async () => {
  let attempts = 0, closes = 0;
  const errors = [];
  const collector = new MetricsCollector({ onError: label => errors.push(label), store: {
    upsertGeneration() { if (++attempts === 1) throw Error("injected"); },
    close() { closes++; },
  } });
  for (let i = 0; i < 2; i++) {
    await collector.telemetry.startSpan({ name: "pi.ai.request" }, async () => {});
  }
  await collector.flush();
  assert.equal(attempts, 2);
  await collector.flush({ strict: true });
  await collector.close();
  assert.deepEqual(errors, ["metrics_write_failed"]);
  assert.equal(closes, 1);
});

test("strict flush rejects after an incomplete backfill until a successful rerun", async t => {
  let fail = true;
  const collector = new MetricsCollector({ store: {
    getMeta() { return { backfillWatermark: 0 }; },
    getConversationProgress() {
      if (fail) throw Error("injected");
      return new Map();
    },
    close() {},
  } });
  t.after(() => collector.close());
  collector.attach({ observeCommits() { return { detach() {} }; } }, {
    async scanConversations() { return { items: [] }; },
  });
  await assert.rejects(collector.flush({ strict: true }), /incomplete/);
  fail = false;
  await collector.backfill();
  await collector.flush({ strict: true });
});

test("metrics close errors are logged without masking a history close failure", async () => {
  const errors = [];
  const collector = new MetricsCollector({
    store: { close() { throw Error("metrics"); } },
    onError: label => errors.push(label),
  });
  const history = new MemoryStorage();
  history.close = async () => { throw Error("history"); };
  collector.retainHistory(history);
  await assert.rejects(collector.close(), /history/);
  assert.deepEqual(errors, ["metrics_close_failed"]);
});

test("failed history is closed exactly once and never lent to a final Session", async () => {
  let closes = 0, reads = 0;
  const store = new MemoryStorage();
  store.close = async () => { closes++; };
  store.conversation = async () => { reads++; throw Error("unexpected read"); };
  const collector = new MetricsCollector({ store: { close() {} } });
  const harness = {
    observeCommits() { return { detach() {} }; },
    async close() {},
    closed: Promise.resolve({ kind: "failed", error: Error("failed history") }),
  };
  collector.retainHistory(store);
  collector.attach(harness, store, { runBackfill: false });
  await assert.rejects(collector.closeHarness(harness), /failed history/);
  await collector.telemetry.startSpan({ name: "pi.ai.request", attributes: { "conversation.id": 1 } }, async () => {});
  await assert.rejects(collector.flush({ strict: true }), /incomplete/);
  await collector.close();
  assert.equal(reads, 0);
  assert.equal(closes, 1);
});

test("flush does not follow a later blocked telemetry job", async t => {
  const { collector, events, storage, publish } = barrierFixture(t);
  const gate = Promise.withResolvers();
  storage.conversation = async id => {
    if (id === 9) await gate.promise;
    return { id };
  };
  publish();
  const flushed = collector.flush();
  try {
    await collector.telemetry.startSpan({ name: "pi.ai.request", attributes: { "conversation.id": 9 } }, async () => {});
    assert.equal(await Promise.race([flushed.then(() => true), new Promise(resolve => setImmediate(() => resolve(false)))]), true);
    assert.deepEqual(events, ["run"]);
  } finally {
    gate.resolve();
  }
  await collector.flush();
  assert.deepEqual(events, ["run", "standalone"]);
});

test("a failed source update leaves the rest of the batch available to flush", async t => {
  const attempts = [];
  const collector = new MetricsCollector({ store: {
    getMeta() { return { backfillWatermark: 0 }; },
    updateRunSourceBySubmission(id) {
      attempts.push(id);
      if (attempts.length === 1) throw Error("injected");
      return true;
    },
    close() {},
  } });
  t.after(() => collector.close());
  let publish;
  collector.attach({ observeCommits(observer) { publish = observer.advance; return { detach() {} }; } }, {}, { runBackfill: false });
  publish({ changes: [{ type: "document", kind: "change", record: { kind: "hush.plan-run-log" },
    value: { runs: [{ submissionId: "1" }, { submissionId: "2" }] } }] });
  await collector.flush();
  assert.deepEqual(attempts, [1, 1, 2]);
});

test("an AgentDoc change during the first child scan cannot orphan workspace invalidation", async t => {
  const dir = await mkdtemp(join(tmpdir(), "hush-workspace-race-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const other = join(dir, "other");
  await mkdir(other);
  let cwd = dir;
  const store = await openMetricsStore({ path: ":memory:", storeId: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" });
  const collector = new MetricsCollector({ store });
  t.after(() => collector.close());
  const reading = Promise.withResolvers(), resume = Promise.withResolvers();
  let publish;
  collector.attach({
    observeCommits(observer) { publish = observer.advance; return { detach() {} }; },
    async snapshot(token, id) {
      if (id !== 1 || token.definition.kind !== "pi.agent") return {};
      const agent = { cwd };
      reading.resolve();
      await resume.promise;
      return agent;
    },
  }, {
    async conversation(id) { return id === 2 ? { id, owner: { conversationId: 1 } } : { id }; },
    async scanEntries({ conversationId }) {
      return { items: conversationId === 2 ? [{ id: 4, conversationId, kind: "pi.user", model: [] }] : [] };
    },
    async scanSubmissions({ conversationId }) {
      return { items: conversationId === 2 ? [{ id: 3, conversationId, type: "input", entry: 4, status: "placed" }] : [] };
    },
  }, { runBackfill: false });
  const changed = conversationId => publish({ changes: [{ type: "document", kind: "change",
    record: { kind: "pi.agent" }, conversationId, value: {} }] });
  changed(2);
  await reading.promise;
  changed(9); // unrelated publication while the child is resolving its root
  resume.resolve();
  await collector.flush({ strict: true });
  assert.equal(store.getRun("sub:3").workspaceKey, await workspaceIdentity(dir, new AbortController().signal));
  cwd = other;
  changed(1); // no subsequent child activity
  await collector.flush({ strict: true });
  assert.equal(store.getRun("sub:3").workspaceKey, await workspaceIdentity(other, new AbortController().signal));
});

test("timing changes invalidate the projected conversation, not all older active turns", async t => {
  const store = await openMetricsStore({ path: ":memory:", storeId: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" });
  const collector = new MetricsCollector({ store });
  t.after(() => collector.close());
  const scans = new Map();
  let publish, pause;
  collector.attach({
    observeCommits(observer) { publish = observer.advance; return { detach() {} }; },
    async snapshot() { return {}; },
  }, {
    async conversation(id) { return { id }; },
    async scanSubmissions({ conversationId }) {
      return { items: [{ id: conversationId + 2, conversationId, entry: conversationId + 4, type: "input", status: "placed" }] };
    },
    async scanEntries({ conversationId, minEntryId = 0 }) {
      scans.set(conversationId, minEntryId);
      if (pause) await pause(minEntryId);
      const user = { id: conversationId + 4, conversationId, kind: "pi.user", model: [] };
      const assistant = id => ({ id, conversationId, kind: "pi.assistant", model: [
        { role: "assistant", provider: "test", model: "test", stopReason: "toolUse" },
      ] });
      const items = [user, assistant(conversationId + 6)];
      if (conversationId === 1 && secondRound) items.push(assistant(9));
      return { items: items.filter(e => e.id >= minEntryId) };
    },
  }, { runBackfill: false });
  let secondRound = false;
  async function emitTiming(conversationId, entry, attempt = 1) {
    await collector.telemetry.startSpan({ name: "pi.durable.phase", attributes: { "conversation.id": conversationId, attempt } }, async phase => {
      await phase.startSpan({ name: "pi.ai.request" }, async () => {});
      phase.addEvent("pi.durable.entry", { "entry.id": entry, "entry.kind": "pi.assistant" });
    });
  }
  async function timing(...args) {
    await emitTiming(...args);
    await collector.flush({ strict: true });
  }
  await timing(1, 7);
  await timing(2, 8);
  await timing(2, 8, 2);
  assert.equal(scans.get(2), 0);
  secondRound = true;
  await timing(1, 9);
  assert.equal(scans.get(1), 8);
  assert.equal(store.getRun("sub:3").turnRounds, 2);
  assert.equal(store.getGeneration("entry:8").attempt, 2);

  // Move 7 behind 8 and 9, then evict 8 alone from the 2,048-slot cache.
  await timing(1, 7, 2);
  for (let i = 0; i < 2046; i++) await timing(0, 10 + i);
  scans.clear();
  publish({ changes: [1, 2].map(id => ({ type: "conversation", value: { id } })) });
  await collector.flush({ strict: true });
  assert.equal(scans.get(1), 10);
  assert.equal(scans.get(2), 0);
  assert.equal(store.getGeneration("entry:8").attempt, 2);

  // Replace a consumed timing while the partial read is suspended. The
  // original drain must restart before the correction's queued write runs.
  const started = Promise.withResolvers(), resume = Promise.withResolvers();
  const reads = [];
  pause = async min => {
    reads.push(min);
    started.resolve();
    await resume.promise;
  };
  publish({ changes: [{ type: "conversation", value: { id: 1 } }] });
  await started.promise;
  try {
    await emitTiming(1, 7, 3);
  } finally {
    resume.resolve();
  }
  await collector.flush({ strict: true });
  assert.deepEqual(reads.slice(0, 2), [10, 0]);
  assert.equal(store.getGeneration("entry:7").attempt, 3);
  assert.equal(store.getRun("sub:3").turnRounds, 2);
});
