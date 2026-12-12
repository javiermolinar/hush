import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { chmod, lstat, mkdir, mkdtemp, readFile, readdir, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import { promisify } from "node:util";
import { openNodeSqliteStorage } from "@earendil-works/pi-durable/storage/sqlite/node";
import {
  computeCacheHitRate,
  computeOutputTokPerSec,
  deriveEscalation,
  METRICS_SCHEMA_VERSION,
  MetricsStoreError,
  openMetricsStore,
  resolveWorkspaceSnapshot,
} from "../../dist/backend/src/metrics-store.js";
import { checkStoreProfile, initializeStore, metricsName } from "../../dist/backend/src/profile.js";
import { makeSnapshot, verifySnapshot } from "../../dist/backend/src/store-snapshot.js";
import { workspaceId, workspaceIdentity, workspaceName } from "../../dist/backend/src/workspace-identity.js";

const exec = promisify(execFile);

test("metrics.sqlite schema creation, WAL mode, 0600 permissions, store_id isolation, and ephemeral mode", async t => {
  const dir = await mkdtemp(join(tmpdir(), "hush-metrics-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  await chmod(dir, 0o700);

  // Ephemeral mode disables disk metrics completely.
  const ephemeral = await openMetricsStore({ dataDir: dir, ephemeral: true, storeId: "store-ephemeral" });
  assert.equal(ephemeral, undefined);
  assert.deepEqual(await readdir(dir), []);

  const storeId = "11111111-1111-4111-8111-111111111111";
  const store = await openMetricsStore({ dataDir: dir, storeId });
  assert.ok(store);
  const filePath = join(dir, metricsName);

  const info = await lstat(filePath);
  assert.equal(info.mode & 0o777, 0o600);

  const meta = store.getMeta();
  assert.equal(meta.schemaVersion, METRICS_SCHEMA_VERSION);
  assert.equal(meta.storeId, storeId);
  assert.equal(meta.backfillWatermark, 0);
  store.setBackfillWatermark(42);
  assert.equal(store.getMeta().backfillWatermark, 42);
  store.close();

  // Verify WAL mode, tables, and required indexes directly via read-only SQLite.
  const inspect = new DatabaseSync(filePath, { readOnly: true });
  try {
    const mode = inspect.prepare("PRAGMA journal_mode").get();
    assert.equal(String(mode.journal_mode).toLowerCase(), "wal");
    const tables = inspect.prepare("SELECT name FROM sqlite_schema WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
      .all().map(r => r.name);
    assert.deepEqual(tables, ["generations", "meta", "runs"]);
    const indexes = new Set(inspect.prepare("SELECT name FROM sqlite_schema WHERE type = 'index' AND name NOT LIKE 'sqlite_%'")
      .all().map(r => r.name));
    for (const required of [
      "runs_workspace_started",
      "runs_model_started",
      "runs_conversation_started",
      "generations_workspace_started",
      "generations_model_started",
      "generations_call_kind_started",
      "generations_conversation_started",
    ]) {
      assert.ok(indexes.has(required), `missing index ${required}`);
    }
  } finally {
    inspect.close();
  }

  // Reopening with matching store_id succeeds and preserves watermark.
  const reopened = await openMetricsStore({ dataDir: dir, storeId });
  assert.ok(reopened);
  assert.equal(reopened.getMeta().backfillWatermark, 42);
  reopened.close();

  // Reopening with a different store_id refuses to mix stores.
  await assert.rejects(
    () => openMetricsStore({ dataDir: dir, storeId: "22222222-2222-4222-8222-222222222222" }),
    err => err instanceof MetricsStoreError && err.code === "store_id_mismatch",
  );

  // Non-private file permissions are rejected.
  await chmod(filePath, 0o644);
  await assert.rejects(
    () => openMetricsStore({ dataDir: dir, storeId }),
    err => err instanceof MetricsStoreError && err.code === "invalid_file",
  );
});

test("metrics.sqlite coexists with profile.ts and store-snapshot.ts without modifying history.sqlite", async t => {
  const root = await mkdtemp(join(tmpdir(), "hush-metrics-profile-"));
  t.after(() => rm(root, { recursive: true, force: true }));
  const runtime = join(root, "runtime");
  const out = join(root, "out");
  await mkdir(runtime, { mode: 0o700 });
  await mkdir(out, { mode: 0o700 });

  // Fresh directory containing metrics.sqlite (and WAL sidecar) is still valid for checkStoreProfile.
  const pre = await openMetricsStore({ dataDir: runtime, storeId: "33333333-3333-4333-8333-333333333333" });
  assert.ok(pre);
  assert.equal(await checkStoreProfile(runtime), undefined);
  pre.close();
  await rm(join(runtime, metricsName), { force: true });
  await rm(join(runtime, metricsName + "-wal"), { force: true });
  await rm(join(runtime, metricsName + "-shm"), { force: true });

  // Unrelated stray file still fails fresh-store check.
  await writeFile(join(runtime, "stray.txt"), "nope", { mode: 0o600 });
  await assert.rejects(() => checkStoreProfile(runtime), { code: "store_profile" });
  await rm(join(runtime, "stray.txt"));

  // The cutover snapshot accepts schema 2 only. The Durable tables are empty,
  // so there are no indexed strings to convert to the predecessor encoding.
  const identity = await initializeStore(runtime);
  const history = join(runtime, "history.sqlite");
  const storage = await openNodeSqliteStorage(history);
  await storage.close();
  const db = new DatabaseSync(history);
  try { db.exec("UPDATE durable_schema SET version=2"); }
  finally { db.close(); }
  const before = await readFile(history);

  const store = await openMetricsStore({ dataDir: runtime, storeId: identity.storeId });
  assert.ok(store);
  store.upsertRun({
    runId: "sub:1",
    conversationId: 2,
    workspaceKey: "dir:/tmp/project",
    workspaceName: "project",
    cwd: "/tmp/project",
    startedAt: 1_700_000_000_000,
    provider: "anthropic",
    modelId: "claude-sonnet-4",
    settlement: "done",
  });
  store.close();

  // Both profile validation and history.sqlite snapshot validation remain completely clean.
  const manifest = await checkStoreProfile(runtime);
  assert.equal(manifest?.storeId, identity.storeId);
  const snapshotPath = join(out, "snapshot.sqlite");
  const digest = await makeSnapshot(runtime, out, snapshotPath);
  await verifySnapshot(snapshotPath, digest);
  assert.deepEqual(await readFile(history), before);
});

test("computeCacheHitRate and computeOutputTokPerSec handle valid and edge denominators", () => {
  assert.equal(computeCacheHitRate(200, 800, 0), 0.8);
  assert.equal(computeCacheHitRate(100, 700, 200), 0.7);
  assert.equal(computeCacheHitRate(500, 0, 500), 0);
  assert.equal(computeCacheHitRate(0, 0, 0), null);
  assert.equal(computeCacheHitRate(-1, 100, 0), null);
  assert.equal(computeCacheHitRate(Number.NaN, 100, 0), null);

  // 250 tokens over (2500 - 500)ms = 2.0s => 125 tok/s
  assert.equal(computeOutputTokPerSec(250, 2500, 500), 125);
  assert.equal(computeOutputTokPerSec(100, 1000, 0), 100);
  // Edge denominators / invalid inputs return null
  assert.equal(computeOutputTokPerSec(0, 2500, 500), null);
  assert.equal(computeOutputTokPerSec(100, 500, 500), null);
  assert.equal(computeOutputTokPerSec(100, 400, 500), null);
  assert.equal(computeOutputTokPerSec(100, 2500, null), null);
  assert.equal(computeOutputTokPerSec(100, null, 500), null);
  assert.equal(computeOutputTokPerSec(100, 2500, -10), null);
});

test("idempotent upserts, span-to-entry reconciliation, raw next-turn switches, and escalation derivation", async () => {
  const store = await openMetricsStore({ path: ":memory:", storeId: "44444444-4444-4444-8444-444444444444" });
  assert.ok(store);
  try {
    const run1 = {
      runId: "sub:10",
      conversationId: 7,
      runSource: "user",
      submissionId: 10,
      workspaceKey: "git:/repo/.git",
      workspaceName: "repo",
      cwd: "/repo",
      startedAt: 10_000,
      endedAt: 12_000,
      durationMs: 2_000,
      provider: "openai-codex",
      modelId: "gpt-5-mini",
      thinkingLevel: "low",
      tier: "fast",
      settlement: "done",
      turnRounds: 1,
      toolCalls: 2,
      toolErrors: 1,
      retries: 1,
      rateLimitRetries: 1,
      turnIndex: 1,
      contextTokensStart: 1200,
      promptChars: 84,
      hasImages: false,
      inputTokens: 300,
      outputTokens: 200,
      cacheReadTokens: 700,
      cacheWriteTokens: 0,
      totalTokens: 1200,
      costInputUsd: 0.001,
      costOutputUsd: 0.002,
      costCacheReadUsd: 0.0005,
      costCacheWriteUsd: 0,
      costUsd: 0.0035,
      costIsBilled: false,
    };
    store.upsertRun(run1);
    store.upsertRun(run1); // idempotent repeat
    assert.equal(store.queryRuns().length, 1);

    // Record a telemetry-only generation, then enrich with committed AssistantEntry fields without losing TTFT/duration.
    store.upsertGeneration({
      generationId: "gen:10:1",
      runId: "sub:10",
      conversationId: 7,
      workspaceKey: "git:/repo/.git",
      callKind: "generation",
      provider: "openai-codex",
      modelId: "gpt-5-mini",
      thinkingLevel: "low",
      stopReason: "stop",
      attempt: 1,
      startedAt: 10_050,
      ttftMs: 400,
      durationMs: 2_400,
      inputTokens: 300,
      outputTokens: 200,
      cacheReadTokens: 700,
      cacheWriteTokens: 0,
      totalTokens: 1200,
      costUsd: 0.0035,
    });
    store.upsertGeneration({
      generationId: "gen:10:1",
      conversationId: 7,
      entryId: 99,
      callKind: "generation",
      provider: "openai-codex",
      modelId: "gpt-5-mini",
      thinkingLevel: "low",
      startedAt: 10_050,
      inputTokens: 300,
      outputTokens: 200,
      cacheReadTokens: 700,
      cacheWriteTokens: 0,
      cacheWrite1hTokens: 50,
      reasoningTokens: 40,
      totalTokens: 1200,
      costInputUsd: 0.001,
      costOutputUsd: 0.002,
      costCacheReadUsd: 0.0005,
      costCacheWriteUsd: 0,
      costUsd: 0.0035,
      costIsBilled: true,
    });
    const gen = store.getGeneration("gen:10:1");
    assert.ok(gen);
    assert.equal(gen.entryId, 99);
    assert.equal(gen.runId, "sub:10");
    assert.equal(gen.ttftMs, 400);
    assert.equal(gen.durationMs, 2_400);
    assert.equal(gen.cacheWrite1hTokens, 50);
    assert.equal(gen.reasoningTokens, 40);
    assert.equal(gen.costIsBilled, true);

    // Next turn upgrades thinking on same model => switched + escalated even without tier map.
    assert.equal(store.recordNextTurnSwitch("sub:10", {
      provider: "openai-codex",
      modelId: "gpt-5-mini",
      thinkingLevel: "high",
    }), true);
    const updated1 = store.getRun("sub:10");
    assert.ok(updated1);
    assert.equal(updated1.switchedNextTurn, true);
    assert.equal(updated1.nextThinkingLevel, "high");
    assert.equal(deriveEscalation(updated1), true);

    // Re-upserting run1 without next_* preserves stored transition facts.
    store.upsertRun(run1);
    assert.equal(store.getRun("sub:10")?.switchedNextTurn, true);
    assert.equal(store.getRun("sub:10")?.nextThinkingLevel, "high");

    // Second run switches to a stronger model on the following turn.
    store.upsertRun({
      runId: "sub:11",
      conversationId: 7,
      workspaceKey: "git:/repo/.git",
      workspaceName: "repo",
      cwd: "/repo",
      startedAt: 20_000,
      endedAt: 23_000,
      durationMs: 3_000,
      provider: "openai-codex",
      modelId: "gpt-5-mini",
      thinkingLevel: "high",
      tier: "fast",
      settlement: "done",
      turnIndex: 2,
      prevProvider: "openai-codex",
      prevModelId: "gpt-5-mini",
      prevThinkingLevel: "low",
      inputTokens: 100,
      outputTokens: 300,
      cacheReadTokens: 900,
      cacheWriteTokens: 0,
      totalTokens: 1300,
      costUsd: 0.01,
      costIsBilled: true,
    });
    assert.equal(store.recordNextTurnSwitch("sub:11", {
      provider: "anthropic",
      modelId: "claude-opus-4",
      thinkingLevel: "medium",
    }), true);
    const run2 = store.getRun("sub:11");
    assert.ok(run2);
    // Without tier ordering, cross-model switch is raw switch only (not assumed escalation).
    assert.equal(deriveEscalation(run2), false);
    // With tier ordering, fast -> thinking derives as escalation; reverse is not.
    const tierOrder = new Map([
      ["openai-codex/gpt-5-mini", 0],
      ["anthropic/claude-sonnet-4", 1],
      ["anthropic/claude-opus-4", 2],
      ["fast", 0],
      ["balanced", 1],
      ["thinking", 2],
    ]);
    assert.equal(deriveEscalation(run2, tierOrder), true);
    assert.equal(deriveEscalation({
      provider: "anthropic",
      modelId: "claude-opus-4",
      thinkingLevel: "high",
      switchedNextTurn: true,
      nextProvider: "openai-codex",
      nextModelId: "gpt-5-mini",
      nextThinkingLevel: "max",
    }, tierOrder), false);

    // Same model + lower thinking is a switch, not an escalation.
    assert.equal(deriveEscalation({
      provider: "openai-codex",
      modelId: "gpt-5-mini",
      thinkingLevel: "high",
      switchedNextTurn: true,
      nextProvider: "openai-codex",
      nextModelId: "gpt-5-mini",
      nextThinkingLevel: "low",
    }, tierOrder), false);

    // Unchanged next turn clears switched flag.
    assert.equal(store.recordNextTurnSwitch("sub:11", {
      provider: "openai-codex",
      modelId: "gpt-5-mini",
      thinkingLevel: "high",
    }), false);
    assert.equal(store.getRun("sub:11")?.switchedNextTurn, false);
    assert.equal(store.getRun("sub:11")?.nextModelId, null);

    // Summary aggregates turn-1 vs follow-up cache hit rate, tok/s, billed vs estimated cost, and switched filter.
    const summary = store.summarize({}, tierOrder);
    assert.equal(summary.runs, 2);
    assert.equal(summary.executionSuccessRate, 1);
    assert.equal(summary.firstTurnCacheHitRate, 0.7);
    assert.equal(summary.followupCacheHitRate, 0.9);
    assert.equal(summary.cacheHitRate, 0.8);
    assert.equal(summary.outputTokPerSecP50, 100); // 200 / ((2400 - 400)/1000)
    assert.equal(summary.billedCostUsd, 0.01);
    assert.equal(summary.estimatedCostUsd, 0.0035);
    assert.equal(summary.switchedRuns, 1);
    assert.equal(summary.escalatedRuns, 1);
    assert.equal(store.queryRuns({ turnScope: "first" }).length, 1);
    assert.equal(store.queryRuns({ turnScope: "followup" }).length, 1);
    assert.equal(store.queryRuns({ turnScope: "switched" }).length, 1);
  } finally {
    store.close();
  }
});

test("workspaceIdentity groups repo root, subdirectories, and linked worktrees into one metrics workspace", async t => {
  const root = await mkdtemp(join(tmpdir(), "hush-metrics-ws-"));
  t.after(() => rm(root, { recursive: true, force: true }));
  const repo = join(root, "alpha");
  const sub = join(repo, "packages", "core");
  const wt = join(root, "alpha-wt");
  const plain = join(root, "plain-notes");
  await mkdir(sub, { recursive: true });
  await mkdir(plain, { recursive: true });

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
  await writeFile(join(repo, "README.md"), "alpha\n");
  await exec("git", ["-C", repo, "add", "README.md"], { env: gitEnv });
  await exec("git", ["-C", repo, "commit", "-q", "-m", "init"], { env: gitEnv });
  await exec("git", ["-C", repo, "worktree", "add", "-q", "-b", "feature", wt], { env: gitEnv });

  const signal = AbortSignal.timeout(5_000);
  const [rootSnap, subSnap, wtSnap, plainSnap] = await Promise.all([
    resolveWorkspaceSnapshot(repo, signal),
    resolveWorkspaceSnapshot(sub, signal),
    resolveWorkspaceSnapshot(wt, signal),
    resolveWorkspaceSnapshot(plain, signal),
  ]);

  assert.ok(rootSnap.workspaceKey.startsWith("git:"));
  assert.equal(subSnap.workspaceKey, rootSnap.workspaceKey);
  assert.equal(wtSnap.workspaceKey, rootSnap.workspaceKey);
  assert.equal(wtSnap.workspaceName, "alpha");
  assert.equal(wtSnap.workspaceId, workspaceId(rootSnap.workspaceKey));
  assert.ok(plainSnap.workspaceKey.startsWith("dir:"));
  assert.equal(plainSnap.workspaceName, "plain-notes");
  assert.equal(await workspaceIdentity(sub, signal), rootSnap.workspaceKey);
  assert.equal(workspaceName(rootSnap.workspaceKey), "alpha");

  const store = await openMetricsStore({ path: ":memory:", storeId: "55555555-5555-4555-8555-555555555555" });
  assert.ok(store);
  try {
    store.upsertRun({
      runId: "sub:root",
      conversationId: 1,
      ...rootSnap,
      startedAt: 1000,
      inputTokens: 100,
      cacheReadTokens: 300,
      totalTokens: 500,
      costUsd: 0.02,
    });
    store.upsertRun({
      runId: "sub:wt",
      conversationId: 2,
      ...wtSnap,
      startedAt: 2000,
      inputTokens: 100,
      cacheReadTokens: 100,
      totalTokens: 300,
      costUsd: 0.03,
    });
    store.upsertRun({
      runId: "sub:plain",
      conversationId: 3,
      ...plainSnap,
      startedAt: 3000,
      inputTokens: 200,
      cacheReadTokens: 0,
      totalTokens: 250,
      costUsd: 0.01,
    });

    // Even if the worktree directory is deleted later, snapshotted workspace_key stays grouped.
    await exec("git", ["-C", repo, "worktree", "remove", "--force", wt], { env: gitEnv });

    const workspaces = store.listWorkspaces();
    assert.equal(workspaces.length, 2);
    assert.equal(workspaces[0].workspaceKey, rootSnap.workspaceKey);
    assert.equal(workspaces[0].workspaceName, "alpha");
    assert.equal(workspaces[0].runs, 2);
    assert.equal(workspaces[0].totalTokens, 800);
    assert.ok(Math.abs(workspaces[0].costUsd - 0.05) < 1e-12);
    assert.equal(workspaces[0].cacheHitRate, 400 / 600);
    assert.equal(workspaces[1].workspaceKey, plainSnap.workspaceKey);
    assert.equal(workspaces[1].runs, 1);

    assert.equal(store.queryRuns({ workspaceKey: rootSnap.workspaceKey }).length, 2);
  } finally {
    store.close();
  }
});
