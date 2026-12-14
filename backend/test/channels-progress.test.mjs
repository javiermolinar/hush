import assert from "node:assert/strict";
import { createServer } from "node:http";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import {
  ContainerRateGate,
  ProgressPacer,
  RetryAfterError,
  formatLiveProgress,
} from "../../dist/backend/src/channels/progress.js";
import { SlackAdapter } from "../../dist/backend/src/channels/slack.js";

test("ProgressPacer coalesces rapid updates and respects HTTP 429 Retry-After backoff", { timeout: 10_000 }, async t => {
  const gate = new ContainerRateGate();
  const sent = [];
  let attempts = 0;

  const pacer = new ProgressPacer({
    containerId: "C1",
    gate,
    minIntervalMs: 30,
    signal: t.signal,
    send: async text => {
      attempts++;
      const at = Date.now();
      if (attempts === 1) {
        throw new RetryAfterError(90, "429");
      }
      sent.push({ text, at });
    },
  });

  const startedAt = Date.now();
  pacer.update("step 1");
  pacer.update("step 2");
  pacer.update("step 3");

  for (let i = 0; i < 60 && sent.length === 0; i++) await delay(15);
  await pacer.stop();

  assert.equal(attempts, 2);
  assert.equal(sent.length, 1);
  assert.equal(sent[0].text, "step 3", "coalesced to latest text after 429 retry");
  assert.ok(sent[0].at - startedAt >= 80, `waited for Retry-After backoff (${sent[0].at - startedAt}ms)`);
});

test("ProgressPacer.stop() cancels an active 429 Retry-After wait promptly without spurious warnings", { timeout: 5_000 }, async t => {
  const gate = new ContainerRateGate();
  const warnings = [];
  gate.backoff("C_LONG", 10_000);

  const pacer = new ProgressPacer({
    containerId: "C_LONG",
    gate,
    minIntervalMs: 10,
    signal: t.signal,
    onWarn: code => warnings.push(code),
    send: async () => {},
  });

  pacer.update("waiting on long backoff");
  await delay(30);
  const stopAt = Date.now();
  await pacer.stop();
  assert.ok(Date.now() - stopAt < 300, "stop() must not wait for 10s Retry-After backoff");
  assert.deepEqual(warnings, []);
});

test("formatLiveProgress renders active tools, subagent yield, and streaming preview cleanly", () => {
  assert.equal(formatLiveProgress(undefined), undefined);
  const tools = formatLiveProgress({
    run: { taskId: 1, inputs: [1] },
    tools: [
      { callId: "c1", name: "bash", status: "running" },
      { callId: "c2", name: "read", status: "done" },
    ],
  });
  assert.match(tools, /Running: bash/);

  const yielding = formatLiveProgress({
    run: { taskId: 1, inputs: [1], yield: { taskId: 2 } },
  });
  assert.match(yielding, /Waiting for subagents/);

  const streaming = formatLiveProgress({
    run: { taskId: 1, inputs: [1] },
    generation: {
      attempt: 1,
      message: { role: "assistant", content: [{ type: "text", text: "Partial reply text" }] },
    },
  });
  assert.match(streaming, /Partial reply text/);
});

test("SlackAdapter updatePreview posts placeholder, edits via chat.update, surfaces 429 RetryAfterError, and replaces on complete with overflow", { timeout: 10_000 }, async t => {
  const calls = [];
  let update429Once = true;

  const server = createServer(async (req, res) => {
    const chunks = [];
    for await (const c of req) chunks.push(c);
    const raw = Buffer.concat(chunks).toString("utf8");
    const contentType = String(req.headers["content-type"] ?? "").toLowerCase();
    const method = (req.url ?? "").replace(/^\/+/, "");
    if (method === "conversations.info" && !contentType.startsWith("application/x-www-form-urlencoded")) {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: false, error: "invalid_arguments" }));
      return;
    }
    const body = !raw
      ? {}
      : contentType.startsWith("application/x-www-form-urlencoded")
        ? Object.fromEntries(new URLSearchParams(raw))
        : JSON.parse(raw);
    calls.push({ method, body });

    if (method === "conversations.info") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: true, channel: { id: body.channel, name: "hush", is_archived: false, is_shared: false } }));
      return;
    }
    if (method === "chat.postMessage") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: true, ts: `1700003000.${calls.length}` }));
      return;
    }
    if (method === "chat.update") {
      if (update429Once && body.text.includes("second preview")) {
        update429Once = false;
        res.writeHead(429, { "Content-Type": "application/json", "Retry-After": "0.04" });
        res.end(JSON.stringify({ ok: false, error: "ratelimited" }));
        return;
      }
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: true, ts: body.ts }));
      return;
    }
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(JSON.stringify({ ok: true }));
  });
  await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
  const { port } = server.address();
  t.after(() => new Promise(resolve => server.close(resolve)));

  const adapter = new SlackAdapter({
    config: {
      enabled: true,
      botToken: "xoxb-test",
      appToken: "xapp-test",
      ownerUserId: "UOWNER",
      allowedUserIds: ["UOWNER"],
      private: true,
      channels: {},
    },
    apiBaseUrl: `http://127.0.0.1:${port}`,
    maxTextChars: 80,
  });

  const handle = await adapter.openResponse({
    platform: "slack",
    containerId: "C1",
    threadId: "1.1",
    messageId: "1.1",
  }, t.signal);

  // First preview creates placeholder via chat.postMessage.
  await handle.updatePreview("_Working…_", t.signal);
  // Second preview hits 429 and throws RetryAfterError so ProgressPacer backs off cleanly.
  await assert.rejects(() => handle.updatePreview("second preview", t.signal), RetryAfterError);
  // Third preview after backoff edits placeholder via chat.update.
  await delay(50);
  await handle.updatePreview("third preview", t.signal);

  // Final multi-chunk answer replaces placeholder with chunk 0 via chat.update and posts chunk 1+ via chat.postMessage.
  const longFinal = Array.from({ length: 6 }, (_, i) => `Paragraph ${i} with enough text to exceed 80 chars.`).join("\n");
  await handle.complete({ text: longFinal }, t.signal);

  const posts = calls.filter(c => c.method === "chat.postMessage");
  const updates = calls.filter(c => c.method === "chat.update");
  assert.ok(posts.length >= 2, "placeholder + overflow chunks posted");
  assert.ok(updates.length >= 3, "preview edits + final placeholder replacement via chat.update");
  assert.equal(updates.at(-1).body.ts, posts[0].body.ts ?? updates[0].body.ts);
});
