import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { chmod, mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { promisify } from "node:util";
import { BACKGROUND_CONTEXT } from "@earendil-works/chord/context";
import { createModels, InMemoryCredentialStore } from "@earendil-works/pi-ai";
import { createRegistry, Harness, MemoryStorage } from "@earendil-works/pi-durable";
import { openNodeSqliteStorage } from "@earendil-works/pi-durable/storage/sqlite/node";
import { startBackend } from "../../dist/backend/src/index.js";
import { MetricsQueryService } from "../../dist/backend/src/metrics-query.js";
import { openMetricsStore, resolveWorkspaceSnapshot } from "../../dist/backend/src/metrics-store.js";
import { ThreadPresentationDoc } from "../../dist/backend/src/thread-presentation.js";
import { workspaceId } from "../../dist/backend/src/workspace-identity.js";
import { dial } from "../../server/test/client.mjs";

const exec = promisify(execFile);

test("MetricsQueryService: summary, breakdown, series, outliers, callKind, turnScope, and linked worktree filtering", async t => {
  const root = await mkdtemp(join(tmpdir(), "hush-metrics-query-"));
  t.after(() => rm(root, { recursive: true, force: true }));
  await chmod(root, 0o700);

  // Set up a real Git repository + subdirectory + linked worktree + second plain workspace.
  const repo = join(root, "alpha");
  const sub = join(repo, "pkg", "api");
  const wt = join(root, "alpha-wt");
  const beta = join(root, "beta");
  await mkdir(sub, { recursive: true });
  await mkdir(beta, { recursive: true });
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
  await exec("git", ["-C", repo, "worktree", "add", "-q", "-b", "wt-branch", wt], { env: gitEnv });

  const signal = AbortSignal.timeout(5_000);
  const alphaSnap = await resolveWorkspaceSnapshot(repo, signal);
  const wtSnap = await resolveWorkspaceSnapshot(wt, signal);
  const betaSnap = await resolveWorkspaceSnapshot(beta, signal);
  assert.equal(wtSnap.workspaceKey, alphaSnap.workspaceKey);

  // Open an in-memory Harness so ThreadPresentationDoc titles can be resolved for outliers.
  const models = createModels({ credentials: new InMemoryCredentialStore() });
  const harness = await Harness.open(new MemoryStorage(), { models, registry: createRegistry() }, BACKGROUND_CONTEXT);
  t.after(() => harness.close(BACKGROUND_CONTEXT));
  const conv1 = await harness.createConversation({
    ownership: { kind: "ownerless" },
    init: async (tx, id) => {
      const doc = await tx.doc(ThreadPresentationDoc, id);
      doc.title = "Refactor routing metrics";
    },
  }, BACKGROUND_CONTEXT);
  const conv2 = await harness.createConversation({
    ownership: { kind: "ownerless" },
    init: async (tx, id) => {
      const doc = await tx.doc(ThreadPresentationDoc, id);
      doc.title = "Beta workspace audit";
    },
  }, BACKGROUND_CONTEXT);

  const store = await openMetricsStore({ path: ":memory:", storeId: "11111111-1111-4111-8111-111111111111" });
  assert.ok(store);
  t.after(() => store.close());

  const day1 = Date.UTC(2026, 3, 10, 10, 0, 0);
  const day2 = Date.UTC(2026, 3, 11, 14, 30, 0);

  // Run 1: alpha, turn 1 (cold start), gpt-5-mini, estimated cost, switched on next turn (escalated thinking low -> high).
  store.upsertRun({
    runId: "run:1",
    conversationId: conv1.id,
    runSource: "user",
    workspaceKey: alphaSnap.workspaceKey,
    workspaceName: alphaSnap.workspaceName,
    cwd: sub,
    startedAt: day1,
    endedAt: day1 + 2400,
    durationMs: 2400,
    provider: "openai-codex",
    modelId: "gpt-5-mini",
    thinkingLevel: "low",
    tier: "fast",
    settlement: "done",
    turnRounds: 1,
    toolCalls: 2,
    toolErrors: 1,
    turnIndex: 1,
    promptChars: 120,
    inputTokens: 800,
    outputTokens: 200,
    cacheReadTokens: 200, // cacheHitRate = 200 / (800+200+0) = 0.2
    cacheWriteTokens: 0,
    totalTokens: 1200,
    costInputUsd: 0.002,
    costOutputUsd: 0.001,
    costCacheReadUsd: 0.0002,
    costCacheWriteUsd: 0,
    costUsd: 0.0032,
    costIsBilled: false,
    switchedNextTurn: true,
    nextProvider: "openai-codex",
    nextModelId: "gpt-5-mini",
    nextThinkingLevel: "high",
  });
  store.upsertGeneration({
    generationId: "gen:1",
    runId: "run:1",
    conversationId: conv1.id,
    workspaceKey: alphaSnap.workspaceKey,
    callKind: "generation",
    provider: "openai-codex",
    modelId: "gpt-5-mini",
    thinkingLevel: "low",
    stopReason: "stop",
    startedAt: day1,
    ttftMs: 400,
    durationMs: 2400, // decode = 2s -> 100 tok/s
    inputTokens: 800,
    outputTokens: 200,
    cacheReadTokens: 200,
    cacheWriteTokens: 0,
    totalTokens: 1200,
    costInputUsd: 0.002,
    costOutputUsd: 0.001,
    costCacheReadUsd: 0.0002,
    costCacheWriteUsd: 0,
    costUsd: 0.0032,
    costIsBilled: false,
  });

  // Run 2: alpha (linked worktree), turn 2 (followup + switched from low -> high), billed cost, rate-limited + rewound.
  store.upsertRun({
    runId: "run:2",
    conversationId: conv1.id,
    runSource: "user",
    workspaceKey: wtSnap.workspaceKey,
    workspaceName: wtSnap.workspaceName,
    cwd: wt,
    startedAt: day1 + 3_600_000,
    endedAt: day1 + 3_600_000 + 3500,
    durationMs: 3500,
    provider: "openai-codex",
    modelId: "gpt-5-mini",
    thinkingLevel: "high",
    tier: "fast",
    settlement: "done",
    turnRounds: 1,
    toolCalls: 2,
    toolErrors: 0,
    retries: 1,
    rateLimitRetries: 1,
    turnIndex: 2,
    prevProvider: "openai-codex",
    prevModelId: "gpt-5-mini",
    prevThinkingLevel: "low",
    inputTokens: 100,
    outputTokens: 300,
    cacheReadTokens: 800, // cacheHitRate = 800 / (100+800+100) = 0.8
    cacheWriteTokens: 100,
    cacheWrite1hTokens: 50,
    reasoningTokens: 150,
    totalTokens: 1300,
    costInputUsd: 0.001,
    costOutputUsd: 0.003,
    costCacheReadUsd: 0.0005,
    costCacheWriteUsd: 0.0005,
    costUsd: 0.005,
    costIsBilled: true,
    rewound: true,
  });
  store.upsertGeneration({
    generationId: "gen:2",
    runId: "run:2",
    conversationId: conv1.id,
    workspaceKey: wtSnap.workspaceKey,
    callKind: "generation",
    provider: "openai-codex",
    modelId: "gpt-5-mini",
    thinkingLevel: "high",
    stopReason: "stop",
    startedAt: day1 + 3_600_000,
    ttftMs: 500,
    durationMs: 3500, // decode = 3s -> 100 tok/s
    inputTokens: 100,
    outputTokens: 300,
    cacheReadTokens: 800,
    cacheWriteTokens: 100,
    cacheWrite1hTokens: 50,
    reasoningTokens: 150,
    totalTokens: 1300,
    costInputUsd: 0.001,
    costOutputUsd: 0.003,
    costCacheReadUsd: 0.0005,
    costCacheWriteUsd: 0.0005,
    costUsd: 0.005,
    costIsBilled: true,
  });

  // Run 3: subagent in alpha (owned child conv 99, parent = conv1.id), failed with turn_limit.
  store.upsertRun({
    runId: "run:3",
    conversationId: 99,
    parentConversationId: conv1.id,
    isSubagent: true,
    runSource: "subagent",
    workspaceKey: alphaSnap.workspaceKey,
    workspaceName: alphaSnap.workspaceName,
    cwd: repo,
    startedAt: day2,
    endedAt: day2 + 1200,
    durationMs: 1200,
    provider: "anthropic",
    modelId: "claude-sonnet-4",
    thinkingLevel: "medium",
    tier: "balanced",
    settlement: "unanswered",
    failureReason: "turn_limit",
    turnIndex: 1,
    inputTokens: 500,
    outputTokens: 100,
    cacheReadTokens: 500, // cacheHitRate = 500 / 1000 = 0.5
    cacheWriteTokens: 0,
    totalTokens: 1100,
    costInputUsd: 0.004,
    costOutputUsd: 0.002,
    costCacheReadUsd: 0.0005,
    costCacheWriteUsd: 0,
    costUsd: 0.0065,
    costIsBilled: false,
  });
  store.upsertGeneration({
    generationId: "gen:3",
    runId: "run:3",
    conversationId: 99,
    workspaceKey: alphaSnap.workspaceKey,
    callKind: "subagent",
    provider: "anthropic",
    modelId: "claude-sonnet-4",
    thinkingLevel: "medium",
    stopReason: "stop",
    startedAt: day2,
    ttftMs: 200,
    durationMs: 1200, // decode = 1s -> 100 tok/s
    inputTokens: 500,
    outputTokens: 100,
    cacheReadTokens: 500,
    cacheWriteTokens: 0,
    totalTokens: 1100,
    costInputUsd: 0.004,
    costOutputUsd: 0.002,
    costCacheReadUsd: 0.0005,
    costCacheWriteUsd: 0,
    costUsd: 0.0065,
    costIsBilled: false,
  });

  // Overhead calls in alpha: compaction + title (excluded by default, included with callKind: "all").
  store.upsertGeneration({
    generationId: "compact:1",
    conversationId: conv1.id,
    workspaceKey: alphaSnap.workspaceKey,
    callKind: "compaction",
    provider: "anthropic",
    modelId: "claude-haiku-4",
    thinkingLevel: "off",
    stopReason: "stop",
    startedAt: day2 + 1000,
    ttftMs: 100,
    durationMs: 600, // decode = 0.5s -> 200 tok/s
    inputTokens: 400,
    outputTokens: 100,
    cacheReadTokens: 0,
    cacheWriteTokens: 0,
    totalTokens: 500,
    costInputUsd: 0.0004,
    costOutputUsd: 0.0004,
    costCacheReadUsd: 0,
    costCacheWriteUsd: 0,
    costUsd: 0.0008,
    costIsBilled: false,
  });
  store.upsertGeneration({
    generationId: "title:1",
    conversationId: conv1.id,
    workspaceKey: alphaSnap.workspaceKey,
    callKind: "title",
    provider: "anthropic",
    modelId: "claude-haiku-4",
    thinkingLevel: "off",
    stopReason: "stop",
    startedAt: day2 + 2000,
    ttftMs: 50,
    durationMs: 250,
    inputTokens: 100,
    outputTokens: 20,
    cacheReadTokens: 0,
    cacheWriteTokens: 0,
    totalTokens: 120,
    costInputUsd: 0.0001,
    costOutputUsd: 0.0001,
    costCacheReadUsd: 0,
    costCacheWriteUsd: 0,
    costUsd: 0.0002,
    costIsBilled: false,
  });

  // Run 4: beta workspace, aborted plan run.
  store.upsertRun({
    runId: "run:4",
    conversationId: conv2.id,
    runSource: "plan",
    workspaceKey: betaSnap.workspaceKey,
    workspaceName: betaSnap.workspaceName,
    cwd: beta,
    startedAt: day2 + 5000,
    endedAt: day2 + 6000,
    durationMs: 1000,
    provider: "anthropic",
    modelId: "claude-opus-4",
    thinkingLevel: "high",
    tier: "thinking",
    settlement: "unanswered",
    failureReason: "aborted",
    aborted: true,
    turnIndex: 1,
    inputTokens: 1000,
    outputTokens: 50,
    cacheReadTokens: 0,
    cacheWriteTokens: 0,
    totalTokens: 1050,
    costInputUsd: 0.015,
    costOutputUsd: 0.003,
    costCacheReadUsd: 0,
    costCacheWriteUsd: 0,
    costUsd: 0.018,
    costIsBilled: true,
  });
  store.upsertGeneration({
    generationId: "gen:4",
    runId: "run:4",
    conversationId: conv2.id,
    workspaceKey: betaSnap.workspaceKey,
    callKind: "generation",
    provider: "anthropic",
    modelId: "claude-opus-4",
    thinkingLevel: "high",
    stopReason: "aborted",
    startedAt: day2 + 5000,
    ttftMs: 500,
    durationMs: 1000, // decode = 0.5s -> 100 tok/s
    inputTokens: 1000,
    outputTokens: 50,
    cacheReadTokens: 0,
    cacheWriteTokens: 0,
    totalTokens: 1050,
    costInputUsd: 0.015,
    costOutputUsd: 0.003,
    costCacheReadUsd: 0,
    costCacheWriteUsd: 0,
    costUsd: 0.018,
    costIsBilled: true,
  });

  const svc = new MetricsQueryService({ store, defaultCwd: root, harness: () => harness });

  // 1. Default summary (user-facing: generation + subagent, excludes compaction/title).
  const sumDefault = await svc.summary({}, signal);
  assert.equal(sumDefault.runs, 4);
  assert.equal(sumDefault.calls, 4);
  assert.equal(sumDefault.settledRuns, 4);
  assert.equal(sumDefault.doneRuns, 2);
  assert.equal(sumDefault.executionSuccessRate, 0.5);
  assert.equal(sumDefault.tokens.total, 1200 + 1300 + 1100 + 1050);
  assert.equal(sumDefault.tokens.cacheWrite1h, 50);
  assert.equal(sumDefault.tokens.reasoning, 150);
  assert.ok(Math.abs(sumDefault.costUsd - (0.0032 + 0.005 + 0.0065 + 0.018)) < 1e-9);
  assert.ok(Math.abs(sumDefault.billedCostUsd - (0.005 + 0.018)) < 1e-9);
  assert.ok(Math.abs(sumDefault.estimatedCostUsd - (0.0032 + 0.0065)) < 1e-9);
  assert.ok(Math.abs(sumDefault.costCacheReadUsd - 0.0012) < 1e-9);
  assert.ok(Math.abs(sumDefault.costCacheWriteUsd - 0.0005) < 1e-9);
  // cacheHitRate: total cacheRead=1500, denom = (800+100+500+1000) + 1500 + 100 = 4000 -> 0.375
  assert.ok(Math.abs(sumDefault.cacheHitRate - 0.375) < 1e-9);
  // firstTurnCacheHitRate: runs 1,3,4 -> cacheRead=700, denom=(800+500+1000)+700+0 = 3000 -> 7/30
  assert.ok(Math.abs(sumDefault.firstTurnCacheHitRate - 7 / 30) < 1e-9);
  // followupCacheHitRate: run 2 -> 800/1000 = 0.8
  assert.ok(Math.abs(sumDefault.followupCacheHitRate - 0.8) < 1e-9);
  assert.equal(sumDefault.outputTokPerSecP50, 100);
  assert.equal(sumDefault.rateLimitRetries, 1);
  assert.equal(sumDefault.switchedRuns, 1);
  assert.equal(sumDefault.escalatedRuns, 1);
  assert.equal(sumDefault.abortedRuns, 1);
  assert.equal(sumDefault.rewoundRuns, 1);

  // 2. callKind: "all" includes compaction + title overhead; callKind: "compaction" returns only compaction.
  const sumAll = await svc.summary({ callKind: "all" }, signal);
  assert.equal(sumAll.runs, 4);
  assert.equal(sumAll.calls, 6);
  assert.equal(sumAll.tokens.total, sumDefault.tokens.total + 500 + 120);
  assert.ok(Math.abs(sumAll.costUsd - (sumDefault.costUsd + 0.001)) < 1e-9);

  const sumCompact = await svc.summary({ callKind: "compaction" }, signal);
  assert.equal(sumCompact.runs, 0);
  assert.equal(sumCompact.calls, 1);
  assert.equal(sumCompact.tokens.total, 500);
  assert.equal(sumCompact.outputTokPerSecP50, 200);

  // 3. turnScope filtering (first / followup / switched).
  const sumFirst = await svc.summary({ turnScope: "first" }, signal);
  assert.equal(sumFirst.runs, 3);
  assert.equal(sumFirst.followupCacheHitRate, null);
  assert.ok(Math.abs(sumFirst.firstTurnCacheHitRate - 7 / 30) < 1e-9);

  const sumFollowup = await svc.summary({ turnScope: "followup" }, signal);
  assert.equal(sumFollowup.runs, 1);
  assert.equal(sumFollowup.firstTurnCacheHitRate, null);
  assert.ok(Math.abs(sumFollowup.followupCacheHitRate - 0.8) < 1e-9);

  const sumSwitched = await svc.summary({ turnScope: "switched" }, signal);
  assert.equal(sumSwitched.runs, 1);
  assert.equal(sumSwitched.tokens.total, 1300);

  // 4. Workspace filtering via repo root, subdirectory, linked worktree, and workspaceId all match alpha identically!
  const alphaId = workspaceId(alphaSnap.workspaceKey);
  const [byRoot, bySub, byWt, byId] = await Promise.all([
    svc.summary({ workspace: repo }, signal),
    svc.summary({ workspace: sub }, signal),
    svc.summary({ workspace: wt }, signal),
    svc.summary({ workspace: alphaId }, signal),
  ]);
  for (const res of [byRoot, bySub, byWt, byId]) {
    assert.equal(res.runs, 3); // runs 1, 2, and subagent run 3 (not beta run 4)
    assert.equal(res.tokens.total, 1200 + 1300 + 1100);
  }
  // Unknown workspaceId returns empty result (not an error).
  const unknownWs = await svc.summary({ workspace: "f".repeat(64) }, signal);
  assert.equal(unknownWs.runs, 0);
  assert.equal(unknownWs.cacheHitRate, null);

  // 5. Breakdown by model, workspace, tier, callKind, runSource.
  const bdModel = await svc.breakdown({ by: "model" }, signal);
  assert.equal(bdModel.rows.length, 3);
  assert.equal(bdModel.rows[0].key, "anthropic/claude-opus-4"); // highest cost (0.018)
  assert.equal(bdModel.rows[0].costIsBilledRatio, 1);
  const miniRow = bdModel.rows.find(r => r.key === "openai-codex/gpt-5-mini");
  assert.ok(miniRow);
  assert.equal(miniRow.runs, 2);
  assert.equal(miniRow.toolCalls, 4);
  assert.equal(miniRow.toolErrors, 1);
  assert.equal(miniRow.toolErrorRate, 0.25);

  const bdWs = await svc.breakdown({ by: "workspace" }, signal);
  assert.equal(bdWs.rows.length, 2);
  const alphaRow = bdWs.rows.find(r => r.workspaceId === alphaId);
  assert.ok(alphaRow);
  assert.equal(alphaRow.label, "alpha");
  assert.equal(alphaRow.runs, 3);

  const bdCallKind = await svc.breakdown({ by: "callKind", callKind: "all" }, signal);
  const kinds = new Set(bdCallKind.rows.map(r => r.key));
  assert.deepEqual(kinds, new Set(["generation", "subagent", "compaction", "title"]));

  const bdTier = await svc.breakdown({ by: "tier" }, signal);
  assert.deepEqual(new Set(bdTier.rows.map(r => r.key)), new Set(["fast", "balanced", "thinking"]));

  const bdSource = await svc.breakdown({ by: "runSource" }, signal);
  assert.deepEqual(new Set(bdSource.rows.map(r => r.key)), new Set(["user", "subagent", "plan"]));

  // 6. Series by day and hour, ungrouped and grouped by model/workspace.
  const seriesDay = await svc.series({ bucket: "day", groupBy: "none" }, signal);
  assert.equal(seriesDay.points.length, 2);
  assert.equal(seriesDay.points[0].runs, 2); // day1: runs 1 & 2
  assert.equal(seriesDay.points[1].runs, 2); // day2: runs 3 & 4

  const seriesModel = await svc.series({ bucket: "day", groupBy: "model" }, signal);
  assert.equal(seriesModel.points.length, 3);
  assert.ok(seriesModel.points.every(p => p.groupKey && p.groupLabel));

  const seriesHour = await svc.series({ bucket: "hour", groupBy: "workspace", workspace: alphaId }, signal);
  assert.equal(seriesHour.points.length, 3); // 3 distinct hours for alpha runs 1, 2, 3

  // 7. Outliers: all 4 runs are outliers; subagent points to owning parent threadId with parent title!
  const outliers = await svc.outliers({ limit: 10 }, signal);
  assert.equal(outliers.items.length, 4);
  // Ordered newest first: run:4 (aborted), run:3 (turn_limit subagent), run:2 (rewound+rate_limited), run:1 (escalated+switched).
  assert.equal(outliers.items[0].runId, "run:4");
  assert.equal(outliers.items[0].reason, "aborted");
  assert.equal(outliers.items[0].threadTitle, "Beta workspace audit");

  assert.equal(outliers.items[1].runId, "run:3");
  assert.equal(outliers.items[1].reason, "turn_limit");
  assert.equal(outliers.items[1].threadId, String(conv1.id)); // visible parent thread
  assert.equal(outliers.items[1].subagentThreadId, "99");
  assert.equal(outliers.items[1].threadTitle, "Refactor routing metrics");

  assert.equal(outliers.items[2].runId, "run:2");
  assert.equal(outliers.items[2].reason, "rewound");
  assert.deepEqual(outliers.items[2].reasons, ["rewound", "rate_limited"]);

  assert.equal(outliers.items[3].runId, "run:1");
  assert.equal(outliers.items[3].reason, "escalated");
  assert.equal(outliers.items[3].nextModel, "openai-codex/gpt-5-mini");
  assert.equal(outliers.items[3].nextThinkingLevel, "high");

  // Limit bounds outliers.
  const limited = await svc.outliers({ limit: 2 }, signal);
  assert.equal(limited.items.length, 2);

  // Nonexistent local workspace path returns invalid_request (matching protocol/v1/metrics.md).
  await assert.rejects(
    () => svc.summary({ workspace: join(root, "does-not-exist") }, signal),
    err => err?.code === "invalid_request",
  );

  // Outliers resolves titles via read-only snapshot (works on readOnly harness and tolerates missing conversation IDs).
  store.upsertRun({
    runId: "run:missing-conv",
    conversationId: 99999,
    runSource: "user",
    workspaceKey: alphaSnap.workspaceKey,
    workspaceName: alphaSnap.workspaceName,
    cwd: repo,
    startedAt: day2 + 9000,
    provider: "anthropic",
    modelId: "claude-sonnet-4",
    thinkingLevel: "off",
    settlement: "unanswered",
    failureReason: "aborted",
    aborted: true,
    turnIndex: 1,
    totalTokens: 100,
    costUsd: 0.001,
  });
  const roHistoryPath = join(root, "ro-history.sqlite");
  const rwStorage = await openNodeSqliteStorage(roHistoryPath);
  const rwHarness = await Harness.open(rwStorage, { models, registry: createRegistry() }, BACKGROUND_CONTEXT);
  const roConv = await rwHarness.createConversation({
    ownership: { kind: "ownerless" },
    init: async (tx, id) => {
      const doc = await tx.doc(ThreadPresentationDoc, id);
      doc.title = "Read-only title check";
    },
  }, BACKGROUND_CONTEXT);
  await rwHarness.close(BACKGROUND_CONTEXT);
  const roStorage = await openNodeSqliteStorage(roHistoryPath);
  const roHarness = await Harness.open(roStorage, { models, registry: createRegistry(), readOnly: true }, BACKGROUND_CONTEXT);
  t.after(() => roHarness.close(BACKGROUND_CONTEXT));
  const roStore = await openMetricsStore({ path: ":memory:", storeId: "22222222-2222-4222-8222-222222222222" });
  assert.ok(roStore);
  t.after(() => roStore.close());
  roStore.upsertRun({
    runId: "ro:1",
    conversationId: roConv.id,
    runSource: "user",
    workspaceKey: alphaSnap.workspaceKey,
    workspaceName: alphaSnap.workspaceName,
    startedAt: day2,
    provider: "anthropic",
    modelId: "claude-sonnet-4",
    thinkingLevel: "off",
    settlement: "unanswered",
    failureReason: "aborted",
    aborted: true,
    turnIndex: 1,
    totalTokens: 50,
  });
  roStore.upsertRun({
    runId: "ro:missing",
    conversationId: 88888,
    runSource: "user",
    workspaceKey: alphaSnap.workspaceKey,
    workspaceName: alphaSnap.workspaceName,
    startedAt: day2 + 1000,
    provider: "anthropic",
    modelId: "claude-sonnet-4",
    thinkingLevel: "off",
    settlement: "unanswered",
    failureReason: "aborted",
    aborted: true,
    turnIndex: 1,
    totalTokens: 50,
  });
  const roSvc = new MetricsQueryService({ store: roStore, defaultCwd: root, harness: () => roHarness });
  const roOutliers = await roSvc.outliers({ limit: 10 }, signal);
  assert.equal(roOutliers.items.length, 2);
  assert.equal(roOutliers.items[0].threadTitle, "");
  assert.equal(roOutliers.items[1].threadTitle, "Read-only title check");
});

test("startBackend wires metrics:1 on persistent store and omits it in ephemeral mode", async t => {
  const dir = await mkdtemp(join(tmpdir(), "hush-metrics-wire-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const agentDir = join(dir, "agent");
  const dataDir = join(dir, "data");
  await mkdir(agentDir, { mode: 0o700 });
  await mkdir(dataDir, { mode: 0o700 });

  // 1. Persistent store advertises metrics:1 and serves empty metrics cleanly.
  const persistent = await startBackend({
    agentDir,
    dataDir,
    socket: join(dataDir, "hush.sock"),
    cwd: dir,
    ephemeral: false,
    faux: true,
    idleMs: 60_000,
    scheduleLateMs: 900_000,
  });
  t.after(() => persistent.close());

  const c1 = await dial(join(dataDir, "hush.sock"));
  t.after(() => c1.close());
  const h1 = await c1.send("hello", { versions: [1], capabilities: { metrics: [1] } });
  assert.equal(h1.ok, true);
  assert.equal(h1.result.capabilities.metrics, 1);

  const empty = await c1.send("ext.metrics.summary", {});
  assert.equal(empty.ok, true);
  assert.equal(empty.result.runs, 0);
  assert.equal(empty.result.cacheHitRate, null);

  // 2. Ephemeral (--no-session) backend does NOT advertise metrics:1.
  const ephSock = join(dir, "eph.sock");
  const ephemeral = await startBackend({
    agentDir,
    socket: ephSock,
    cwd: dir,
    ephemeral: true,
    faux: true,
    idleMs: 60_000,
    scheduleLateMs: 900_000,
  });
  t.after(() => ephemeral.close());

  const c2 = await dial(ephSock);
  t.after(() => c2.close());
  const h2 = await c2.send("hello", { versions: [1], capabilities: { metrics: [1] } });
  assert.equal(h2.ok, true);
  assert.equal(h2.result.capabilities.metrics, undefined);
  const denied = await c2.send("ext.metrics.summary", {});
  assert.equal(denied.ok, false);
  assert.equal(denied.error.code, "unsupported_capability");
});

test("metrics queries never read past a failed or timed-out fence", async () => {
  let reads = 0;
  for (const flush of [async () => { throw Error("failed"); }, () => new Promise(() => {})]) {
    const service = new MetricsQueryService({
      store: { queryRuns() { reads++; return []; }, queryGenerations() { reads++; return []; } },
      flush, defaultCwd: ".",
    });
    await assert.rejects(service.summary({}, new AbortController().signal), { code: "internal" });
  }
  assert.equal(reads, 0);
});
