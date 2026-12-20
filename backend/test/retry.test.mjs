import assert from "node:assert/strict";
import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { BACKGROUND_CONTEXT as context } from "@earendil-works/chord/context";
import { fauxAssistantMessage, fauxProvider } from "@earendil-works/pi-ai";
import { LiveDoc } from "@earendil-works/pi-durable";
import { dial } from "../../server/test/client.mjs";
import { startBackend } from "../../dist/hush-backend.mjs";
import { isPermanentProviderError } from "../../dist/backend/src/retry-guard.js";

const ok = frame => { assert.equal(frame.ok, true, JSON.stringify(frame)); return frame.result; };
const transient = () => fauxAssistantMessage("", { stopReason: "error", errorMessage: "503 service temporarily unavailable" });

async function nextRetry(app, attempt) {
  const deadline = performance.now() + 2_000;
  for (;;) {
    const live = await app.harness.snapshot(LiveDoc, app.root.id, context);
    if (live?.generation?.attempt === attempt && live.generation.retry) return live.generation.retry;
    if (performance.now() >= deadline) assert.fail(`retry ${attempt} was not scheduled: ${JSON.stringify(live)}`);
    await new Promise(resolve => setImmediate(resolve));
  }
}

test("the original submission survives an outage past the old retry limit, with capped backoff and Stop", { timeout: 10_000 }, async t => {
  const dir = await mkdtemp("/tmp/hush-retry-");
  const cwd = join(dir, "project"), agentDir = join(dir, "agent"), privateDir = join(dir, "private");
  const socket = join(privateDir, "hush.sock");
  await Promise.all([cwd, agentDir, privateDir].map(path => mkdir(path, { mode: 0o700 })));
  let app, wire;
  t.mock.timers.enable({ apis: ["Date", "setTimeout"], now: Date.now() });
  t.after(async () => {
    wire?.close();
    await app?.close();
    await rm(dir, { recursive: true, force: true });
  });
  app = await startBackend({ cwd, agentDir, socket, idleMs: 10_000,
    ephemeral: true, faux: false, model: { provider: "faux", modelId: "faux-1" } });
  const faux = fauxProvider();
  app.runtime.setProvider(faux.provider);
  wire = await dial(socket);
  ok(await wire.send("hello", { versions: [1], capabilities: { nativeStop: [1] } }));

  let attempts = 0;
  faux.setResponses(Array(8).fill(() => ++attempts <= 7 ? transient() : fauxAssistantMessage("Recovered after the outage.")));
  const threadId = String(app.root.id);
  const receipt = ok(await wire.send("submit", { threadId, text: "Recover this submission", requestId: "recover-original", whenBusy: "reject" }));
  const original = await app.harness.submission(Number(receipt.submissionId), context);
  assert.ok(original);
  const settling = original.wait(context);
  void settling.catch(() => {});

  for (const [index, delay] of [2_000, 4_000, 8_000, 16_000, 32_000, 60_000, 60_000].entries()) {
    const retry = await nextRetry(app, index + 1);
    assert.equal(retry.at - retry.from, delay);
    t.mock.timers.tick(delay);
  }
  assert.equal((await settling).status, "done");
  assert.equal(attempts, 8, "the same submission succeeded after seven transient failures");

  let stoppedAttempts = 0;
  faux.setResponses(Array(16).fill(() => { stoppedAttempts++; return transient(); }));
  const stoppedReceipt = ok(await wire.send("submit", { threadId, text: "Stop this retry", requestId: "stop-retry", whenBusy: "reject" }));
  const stopped = await app.harness.submission(Number(stoppedReceipt.submissionId), context);
  assert.ok(stopped);
  const stoppedSettling = stopped.wait(context);
  void stoppedSettling.catch(() => {});
  await nextRetry(app, 1);
  assert.deepEqual(ok(await wire.send("ext.nativeStop.stop", { threadId, submissionIds: [stoppedReceipt.submissionId] })),
    { stopped: true, candidates: [{ submissionId: stoppedReceipt.submissionId, outcome: "not_withdrawn" }] });
  const stoppedResult = await stoppedSettling;
  assert.equal(stoppedResult.status, "unanswered");
  assert.equal(stoppedResult.reason, "aborted");
  t.mock.timers.tick(120_000);
  for (let i = 0; i < 5; i++) await new Promise(resolve => setImmediate(resolve));
  assert.equal(stoppedAttempts, 1, "Stop prevents every later retry");
});

test("permanent 4xx gateway-wrapped rejections (e.g. 403 guardrail_violation) fail immediately without retrying", { timeout: 10_000 }, async t => {
  const dir = await mkdtemp("/tmp/hush-retry-perm-");
  const cwd = join(dir, "project"), agentDir = join(dir, "agent"), privateDir = join(dir, "private");
  const socket = join(privateDir, "hush.sock");
  await Promise.all([cwd, agentDir, privateDir].map(path => mkdir(path, { mode: 0o700 })));
  let app, wire;
  t.after(async () => {
    wire?.close();
    await app?.close();
    await rm(dir, { recursive: true, force: true });
  });
  app = await startBackend({ cwd, agentDir, socket, idleMs: 10_000,
    ephemeral: true, faux: false, model: { provider: "faux", modelId: "faux-1" } });
  const faux = fauxProvider();
  app.runtime.setProvider(faux.provider);
  wire = await dial(socket);
  ok(await wire.send("hello", { versions: [1], capabilities: { nativeStop: [1] } }));
  const threadId = String(app.root.id);

  for (const [label, errorMessage] of [
    ["mistral-403-guardrail", '403: {"message":"Provider returned error","code":403,"metadata":{"raw":"{\\"object\\":\\"error\\",\\"message\\":\\"Request blocked by guardrail policy\\",\\"type\\":\\"guardrail_violation\\"}"}}'],
    ["openrouter-404-zdr", '404: {"message":"Provider returned error","code":404,"metadata":{"raw":"ZDR violation (guardrail)"}}'],
    ["openrouter-400-invalid", '400: {"message":"Provider returned error","code":400,"metadata":{"raw":"{\\"error\\":{\\"type\\":\\"invalid_request_error\\",\\"message\\":\\"bad request\\"}}"}}'],
  ]) {
    let attempts = 0;
    faux.setResponses(Array(5).fill(() => {
      attempts++;
      return fauxAssistantMessage("", { stopReason: "error", errorMessage });
    }));
    const receipt = ok(await wire.send("submit", { threadId, text: label, requestId: label, whenBusy: "reject" }));
    const sub = await app.harness.submission(Number(receipt.submissionId), context);
    const result = await sub.wait(context);
    assert.equal(result.status, "unanswered", label);
    assert.equal(result.reason, "model_error", label);
    assert.equal(attempts, 1, `${label} must fail on attempt 1 without retrying`);
  }

  // Genuine transient 503 inside the same OpenRouter wrapper still retries and recovers.
  let transientAttempts = 0;
  faux.setResponses([
    () => { transientAttempts++; return fauxAssistantMessage("", { stopReason: "error", errorMessage: '503: {"message":"Provider returned error","code":503}' }); },
    () => { transientAttempts++; return fauxAssistantMessage("Recovered from 503."); },
  ]);
  const r503 = ok(await wire.send("submit", { threadId, text: "recover-503", requestId: "recover-503", whenBusy: "reject" }));
  const s503 = await app.harness.submission(Number(r503.submissionId), context);
  assert.equal((await s503.wait(context)).status, "done");
  assert.equal(transientAttempts, 2, "503 wrapped in Provider returned error must still retry");

  // Context overflow 400 must never be misclassified as a permanent rejection (compaction handles it).
  assert.equal(
    isPermanentProviderError(fauxAssistantMessage("", {
      stopReason: "error",
      errorMessage: '400: {"message":"Provider returned error","code":400,"metadata":{"raw":"This model\'s maximum context length is 128000 tokens"}}',
    })),
    false,
  );
});
