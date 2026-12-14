import assert from "node:assert/strict";
import { createServer } from "node:http";
import { mkdir, mkdtemp, realpath, rm } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { BACKGROUND_CONTEXT, withAbortSignal } from "@earendil-works/chord/context";
import { createModels, fauxAssistantMessage, fauxProvider } from "@earendil-works/pi-ai";
import { createRegistry, Harness, MemoryStorage } from "@earendil-works/pi-durable";
import { QueuedImageFitter } from "../../dist/backend/src/channels/images.js";
import { ChannelRouter } from "../../dist/backend/src/channels/router.js";
import { SlackAdapter, isAllowedSlackDownloadUrl } from "../../dist/backend/src/channels/slack.js";
import { ThreadBindingDoc } from "../../dist/backend/src/channels/state.js";
import { LocalEnvironment } from "../../dist/backend/src/resources.js";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";
import { projectView } from "../../dist/server/src/durable.js";
import { maxImageBytes } from "../../dist/server/src/images.js";
import { WireError } from "../../dist/server/src/wire.js";

// Valid 1x1 PNG bytes.
const TINY_PNG = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==",
  "base64",
);

async function waitFor(fn, label, timeoutMs = 8_000) {
  for (const deadline = Date.now() + timeoutMs; Date.now() < deadline; await delay(15)) {
    const out = await fn();
    if (out) return out;
  }
  assert.fail(`timed out waiting for: ${label}`);
}

test("isAllowedSlackDownloadUrl enforces strict HTTPS *.slack.com with no userinfo", () => {
  assert.ok(isAllowedSlackDownloadUrl("https://files.slack.com/files-pri/T1-F1/download/a.png"));
  assert.ok(isAllowedSlackDownloadUrl("https://slack.com/files/a.png"));
  assert.equal(isAllowedSlackDownloadUrl("http://files.slack.com/a.png"), undefined);
  assert.equal(isAllowedSlackDownloadUrl("https://evil.example/a.png"), undefined);
  assert.equal(isAllowedSlackDownloadUrl("https://slack.com.evil.example/a.png"), undefined);
  assert.equal(isAllowedSlackDownloadUrl("https://u:p@files.slack.com/a.png"), undefined);
});

test("SlackAdapter.downloadAttachment strips Bearer on cross-origin redirect and enforces 5 MiB streaming cap", { timeout: 15_000 }, async t => {
  const seenAuth = { origin1: [], origin2: [] };

  // Origin 2: separate port simulating cross-origin CDN redirect target.
  const cdn = createServer((req, res) => {
    seenAuth.origin2.push(req.headers.authorization ?? null);
    res.writeHead(200, { "Content-Type": "image/png" });
    res.end(TINY_PNG);
  });
  await new Promise(resolve => cdn.listen(0, "127.0.0.1", resolve));
  const cdnPort = cdn.address().port;
  t.after(() => new Promise(resolve => cdn.close(resolve)));

  // Origin 1: simulated Slack file host.
  const slackHost = createServer((req, res) => {
    seenAuth.origin1.push(req.headers.authorization ?? null);
    if (req.url === "/ok.png") {
      res.writeHead(200, { "Content-Type": "image/png" });
      res.end(TINY_PNG);
      return;
    }
    if (req.url === "/redirect.png") {
      res.writeHead(302, { Location: `http://127.0.0.1:${cdnPort}/signed.png` });
      res.end();
      return;
    }
    if (req.url === "/too-big-stream.png") {
      // Chunked response without Content-Length exceeding 5 MiB.
      res.writeHead(200, { "Content-Type": "image/png" });
      const chunk = Buffer.alloc(1024 * 1024, 0x41);
      for (let i = 0; i < 6; i++) res.write(chunk);
      res.end();
      return;
    }
    res.writeHead(404);
    res.end();
  });
  await new Promise(resolve => slackHost.listen(0, "127.0.0.1", resolve));
  const hostPort = slackHost.address().port;
  t.after(() => new Promise(resolve => slackHost.close(resolve)));

  const adapter = new SlackAdapter({
    config: {
      enabled: true,
      botToken: "xoxb-secret-token",
      appToken: "xapp-test",
      ownerUserId: "UOWNER",
      allowedUserIds: ["UOWNER"],
      private: true,
      channels: {},
    },
    allowedDownloadHosts: ["127.0.0.1"],
  });

  // 1. Disallowed host rejected before fetch.
  await assert.rejects(
    () => adapter.downloadAttachment({ id: "F0", name: "a.png", url: "https://attacker.example/a.png" }, t.signal),
    /not an allowed Slack host/i,
  );

  // 2. Same-origin download sends Bearer token and returns exact PNG bytes.
  const okRes = await adapter.downloadAttachment(
    { id: "F1", name: "ok.png", mimeType: "image/png", url: `http://127.0.0.1:${hostPort}/ok.png` },
    t.signal,
  );
  assert.deepEqual(Buffer.from(okRes.bytes), TINY_PNG);
  assert.equal(seenAuth.origin1[0], "Bearer xoxb-secret-token");

  // 3. Cross-origin redirect MUST NOT forward Authorization: Bearer.
  const redirRes = await adapter.downloadAttachment(
    { id: "F2", name: "redirect.png", mimeType: "image/png", url: `http://127.0.0.1:${hostPort}/redirect.png` },
    t.signal,
  );
  assert.deepEqual(Buffer.from(redirRes.bytes), TINY_PNG);
  assert.equal(seenAuth.origin2[0], null, "Authorization header must never cross origin boundary on redirect");

  // 4. Streaming body > 5 MiB aborts with WireError("limit").
  await assert.rejects(
    () => adapter.downloadAttachment(
      { id: "F3", name: "huge.png", mimeType: "image/png", url: `http://127.0.0.1:${hostPort}/too-big-stream.png` },
      t.signal,
    ),
    err => err instanceof WireError && err.code === "limit",
  );

  // 5. Declared size > 5 MiB rejected immediately.
  await assert.rejects(
    () => adapter.downloadAttachment(
      { id: "F4", name: "huge2.png", size: maxImageBytes + 1, url: `http://127.0.0.1:${hostPort}/ok.png` },
      t.signal,
    ),
    err => err instanceof WireError && err.code === "limit",
  );
});

test("QueuedImageFitter queues concurrent calls FIFO and retries on single-flight limit contention", { timeout: 10_000 }, async t => {
  let active = 0;
  let maxConcurrent = 0;
  let externalContention = 2; // Simulate TUI holding ImageFitter for first 2 attempts.
  const order = [];

  const inner = {
    async fit(_model, images) {
      if (externalContention > 0) {
        externalContention--;
        throw new WireError("limit");
      }
      active++;
      maxConcurrent = Math.max(maxConcurrent, active);
      const tag = images[0].data[0];
      order.push(tag);
      await delay(25);
      active--;
      return { images: [{ type: "image", data: Buffer.from(images[0].data).toString("base64"), mimeType: "image/png" }] };
    },
  };

  const queued = new QueuedImageFitter(inner, { retryDelayMs: 15 });
  const results = await Promise.all([
    queued.fit({ provider: "faux", modelId: "faux-1" }, [{ mimeType: "image/png", data: new Uint8Array([1]) }], t.signal),
    queued.fit({ provider: "faux", modelId: "faux-1" }, [{ mimeType: "image/png", data: new Uint8Array([2]) }], t.signal),
    queued.fit({ provider: "faux", modelId: "faux-1" }, [{ mimeType: "image/png", data: new Uint8Array([3]) }], t.signal),
  ]);

  assert.equal(maxConcurrent, 1, "must strictly serialize calls to single-flight ImageFitter");
  assert.deepEqual(order, [1, 2, 3], "FIFO order preserved");
  assert.equal(results.length, 3);
});

test("ChannelRouter admits file_share image attachments through QueuedImageFitter and preserves TUI projection", { timeout: 15_000 }, async t => {
  const dir = await realpath(await mkdtemp("/tmp/hush-channels-img-"));
  const repo = join(dir, "repo");
  const agentDir = join(dir, ".hush");
  await mkdir(repo, { recursive: true });
  await mkdir(agentDir, { mode: 0o700 });
  const trust = new WorkspaceTrust(agentDir);
  await trust.change(repo, "grant", t.signal);
  t.after(() => rm(dir, { recursive: true, force: true }));

  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  let sawImageBlock = false;
  const faux = fauxProvider();
  const models = createModels();
  models.setProvider(faux.provider);
  faux.setResponses(Array(16).fill(({ messages }) => {
    const user = messages.findLast(m => m.role === "user");
    if (Array.isArray(user?.content) && user.content.some(b => b.type === "image")) sawImageBlock = true;
    return fauxAssistantMessage("Saw your image!");
  }));

  const storage = new MemoryStorage();
  const h = await Harness.open(storage, {
    models, registry: createRegistry(), env: () => new LocalEnvironment(repo),
    settings: { compaction: { enabled: false }, retry: { enabled: false } },
  }, ctx);
  t.after(() => h.close(ctx));

  const mockImagesHost = {
    async fit(_model, images) {
      return {
        images: images.map(img => ({
          type: "image",
          mimeType: img.mimeType,
          data: Buffer.from(img.data).toString("base64"),
        })),
      };
    },
  };

  const posts = [];
  let onEvent;
  const adapter = {
    platform: "slack",
    capabilities: { canProvisionContainer: false, canEditMessages: false, canReact: false, maxTextChars: 3900 },
    start: async cb => { onEvent = cb; },
    stop: async () => {},
    postRoot: async () => ({ threadId: "1.0", messageId: "1.0" }),
    downloadAttachment: async ref => ({ bytes: new Uint8Array(TINY_PNG), mimeType: "image/png", name: ref.name }),
    openResponse: async target => ({
      ack: async () => {},
      setActivity: async () => {},
      updatePreview: async () => {},
      complete: async f => { posts.push({ target, text: f.text }); },
      fail: async reason => { posts.push({ target, error: reason }); },
    }),
  };

  const router = new ChannelRouter({
    harness: h,
    storage,
    images: mockImagesHost,
    host: {
      defaults: async cwd => ({ extensions: [], tools: null, cwd: cwd ?? repo, model: { provider: "faux", modelId: "faux-1" }, thinkingLevel: "off", compaction: { enabled: false } }),
      prepare: async ({ cwd, text }, c) => { await trust.require(cwd ?? repo, c.abortSignal); return { text }; },
      requireModel: async () => {},
    },
    trust,
    resolveDirectory: c => c ?? repo,
    config: {
      enabled: true,
      excludePaths: [],
      backfill: { enabled: false, maxWorkspaces: 10, maxThreadsPerWorkspace: 5, maxAgeDays: 14, mode: "summary" },
      slack: { enabled: true, botToken: "xoxb-t", appToken: "xapp-t", ownerUserId: "UOWNER", allowedUserIds: ["UOWNER"], private: true, channels: { CIMG: repo } },
    },
    adapters: [adapter],
  });
  t.after(() => router.stop());
  await router.start();

  await onEvent({
    kind: "message",
    eventId: "img1",
    requestId: "slack:T1:CIMG:9.1",
    platform: "slack",
    containerId: "CIMG",
    messageId: "9.1",
    author: { id: "UOWNER" },
    text: "what is in this screenshot?",
    attachments: [{ id: "F9", name: "shot.png", mimeType: "image/png", size: TINY_PNG.length, url: "https://files.slack.com/shot.png" }],
    timestampMs: Date.now(),
    subtype: "file_share",
  });

  await waitFor(() => posts.some(p => p.text === "Saw your image!"), "image reply");
  assert.equal(sawImageBlock, true, "model received fitted image content block");

  // Verify TUI wire projection succeeds on the image-containing entry.
  const tid = (await h.snapshot(ThreadBindingDoc, "slack:CIMG:9.1", ctx)).binding.hushThreadId;
  const obs = await h.observeConversation(tid, { advance() {}, end() {} }, ctx, { min: 50, max: 100 });
  const projected = projectView(obs.value);
  obs.detach();
  assert.ok(projected.window.entries.length >= 2);
});
