import assert from "node:assert/strict";
import { createServer } from "node:http";
import { mkdir, mkdtemp, realpath, rm } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { BACKGROUND_CONTEXT, withAbortSignal } from "@earendil-works/chord/context";
import { createModels, fauxAssistantMessage, fauxProvider } from "@earendil-works/pi-ai";
import { createRegistry, Harness, MemoryStorage } from "@earendil-works/pi-durable";
import { ChannelRouter } from "../../dist/backend/src/channels/router.js";
import { ChannelCursorDoc, ChannelLinkDoc, ThreadBindingDoc, recordChannelCursor } from "../../dist/backend/src/channels/state.js";
import {
  TELEGRAM_DM_THREAD_ID,
  TelegramAdapter,
  chunkTelegramHtml,
  isAllowedTelegramDownloadUrl,
  isSafeTelegramFilePath,
  markdownToTelegramHtml,
  parseTelegramCommand,
} from "../../dist/backend/src/channels/telegram.js";
import { LocalEnvironment } from "../../dist/backend/src/resources.js";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";
import { maxImageBytes } from "../../dist/server/src/images.js";

const TINY_PNG = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==",
  "base64",
);

const textOf = value => {
  const content = typeof value === "string" ? value : value?.content;
  return typeof content === "string" ? content : (content ?? []).flatMap(b => b.type === "text" ? [b.text] : []).join("");
};

async function waitFor(fn, label, timeoutMs = 8_000) {
  for (const deadline = Date.now() + timeoutMs; Date.now() < deadline; await delay(15)) {
    const out = await fn();
    if (out) return out;
  }
  assert.fail(`timed out waiting for: ${label}`);
}

async function createMockTelegram(t, handlers = {}) {
  const apiCalls = [];
  const fileCalls = [];
  const updateQueue = [];
  let pollWaiter = null;
  let nextMsgId = 100;
  let nextTopicId = 500;

  const pushUpdate = update => {
    updateQueue.push(update);
    if (pollWaiter) {
      const wake = pollWaiter;
      pollWaiter = null;
      wake();
    }
  };

  const server = createServer(async (req, res) => {
    const url = req.url ?? "";
    const fileMatch = /^\/file\/bot([^/]+)\/(.+)$/.exec(url);
    if (fileMatch) {
      const filePath = fileMatch[2];
      fileCalls.push({ token: decodeURIComponent(fileMatch[1]), filePath });
      if (handlers.file) {
        await handlers.file({ filePath, req, res });
        return;
      }
      res.writeHead(200, { "Content-Type": "image/png" });
      res.end(TINY_PNG);
      return;
    }

    const apiMatch = /^\/bot([^/]+)\/([a-zA-Z0-9_]+)$/.exec(url);
    if (!apiMatch) {
      res.writeHead(404);
      res.end();
      return;
    }
    const token = decodeURIComponent(apiMatch[1]);
    const method = apiMatch[2];
    const chunks = [];
    for await (const c of req) chunks.push(c);
    const body = chunks.length ? JSON.parse(Buffer.concat(chunks).toString("utf8")) : {};
    const call = { method, token, body, at: Date.now() };
    apiCalls.push(call);

    if (handlers[method]) {
      const out = await handlers[method]({ body, token, callIndex: apiCalls.filter(c => c.method === method).length, req });
      if (out?.status) {
        res.writeHead(out.status, { "Content-Type": "application/json", ...(out.headers ?? {}) });
        res.end(JSON.stringify(out.body ?? { ok: false }));
        return;
      }
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify(out));
      return;
    }

    if (method === "getMe") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: true, result: { id: 999001, is_bot: true, username: "hush_test_bot" } }));
      return;
    }

    if (method === "getUpdates") {
      const offset = typeof body.offset === "number" ? body.offset : 0;
      const ready = () => updateQueue.filter(u => u.update_id >= offset);
      if (ready().length === 0) {
        await new Promise(resolve => {
          const timer = setTimeout(() => {
            if (pollWaiter === wake) pollWaiter = null;
            resolve();
          }, 80);
          const wake = () => { clearTimeout(timer); resolve(); };
          pollWaiter = wake;
          req.on("close", wake);
        });
      }
      const batch = ready();
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: true, result: batch }));
      return;
    }

    if (method === "createForumTopic") {
      const topicId = ++nextTopicId;
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: true, result: { message_thread_id: topicId, name: body.name } }));
      return;
    }

    if (method === "sendMessage") {
      const msgId = ++nextMsgId;
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: true, result: { message_id: msgId } }));
      return;
    }

    if (method === "editMessageText" || method === "sendChatAction") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: true, result: true }));
      return;
    }

    if (method === "getFile") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({
        ok: true,
        result: { file_id: body.file_id, file_path: `photos/${body.file_id}.png`, file_size: TINY_PNG.length },
      }));
      return;
    }

    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(JSON.stringify({ ok: true, result: {} }));
  });

  await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
  const { port } = server.address();
  t.after(async () => {
    if (pollWaiter) pollWaiter();
    server.closeAllConnections?.();
    await new Promise(resolve => server.close(resolve));
  });

  return { baseUrl: `http://127.0.0.1:${port}`, apiCalls, fileCalls, pushUpdate };
}

test("markdownToTelegramHtml, chunkTelegramHtml, parseTelegramCommand, and file-path/URL guards", () => {
  const html = markdownToTelegramHtml(
    "# Heading\nUse **bold**, ~~old~~, `a < b & c`, and [docs](https://example.com/?a=1&b=2).\n```ts\nconst x = a < b && c > d;\n```",
  );
  assert.match(html, /^<b>Heading<\/b>/);
  assert.ok(html.includes("<b>bold</b>"));
  assert.ok(html.includes("<s>old</s>"));
  assert.ok(html.includes("<code>a &lt; b &amp; c</code>"));
  assert.ok(html.includes('<a href="https://example.com/?a=1&amp;b=2">docs</a>'));
  assert.ok(html.includes('<pre><code class="language-ts">const x = a &lt; b &amp;&amp; c &gt; d;</code></pre>'));

  // Code-fence-aware HTML chunking stays strictly within maxChars even when HTML entities expand.
  const fenced = "```js\n" + Array.from({ length: 30 }, (_, i) => `if (a < ${i} && b > ${i}) console.log(${i});`).join("\n") + "\n```";
  const chunks = chunkTelegramHtml(fenced, 220);
  assert.ok(chunks.length >= 2);
  for (const chunk of chunks) {
    assert.ok(chunk.length <= 220, `chunk exceeded limit: ${chunk.length}`);
    assert.ok(chunk.startsWith('<pre><code class="language-js">') && chunk.endsWith("</code></pre>"));
  }

  // Command parsing: !cmd, /cmd, /cmd@bot, rejecting /cmd@otherBot and unknown commands.
  assert.deepEqual(parseTelegramCommand("!stop", "hush_bot"), { command: "stop", args: "" });
  assert.deepEqual(parseTelegramCommand("/model sonnet high", "hush_bot"), { command: "model", args: "sonnet high" });
  assert.deepEqual(parseTelegramCommand("/status@Hush_Bot", "hush_bot"), { command: "status", args: "" });
  assert.equal(parseTelegramCommand("/status@other_bot", "hush_bot"), undefined);
  assert.equal(parseTelegramCommand("!unknown arg", "hush_bot"), undefined);

  // File path & URL guards.
  assert.equal(isSafeTelegramFilePath("photos/file_1.jpg"), true);
  assert.equal(isSafeTelegramFilePath("../secret"), false);
  assert.equal(isSafeTelegramFilePath("/etc/passwd"), false);
  assert.equal(isSafeTelegramFilePath("photos/a?token=1"), false);
  assert.ok(isAllowedTelegramDownloadUrl("https://api.telegram.org/file/bot123/photos/a.png"));
  assert.equal(isAllowedTelegramDownloadUrl("http://api.telegram.org/file/bot123/a.png"), undefined);
  assert.equal(isAllowedTelegramDownloadUrl("https://evil.example/file/bot123/a.png"), undefined);
  assert.equal(isAllowedTelegramDownloadUrl("https://user:pass@api.telegram.org/file/bot123/a.png"), undefined);
});

test("long-poll offset persistence across restarts, getMe pinning, and unauthorized/bot filtering", { timeout: 15_000 }, async t => {
  const mock = await createMockTelegram(t);
  const offsetsByBot = new Map();
  const offsetStore = {
    load: async botId => offsetsByBot.get(botId) ?? 0,
    save: async (botId, next) => { offsetsByBot.set(botId, next); },
  };

  const makeAdapter = () => new TelegramAdapter({
    config: {
      enabled: true,
      botToken: "12345:TEST_TOKEN",
      allowedUserIds: ["777"],
      chats: { "-10010": "/tmp/ws" },
      mode: "forum",
    },
    offsetStore,
    apiBaseUrl: mock.baseUrl,
    pollTimeoutSec: 1,
    groupPaceMs: 1,
    typingIntervalMs: 0,
    awaitInitialConnect: true,
  });

  // Boot 1: push bot message, unauthorized user message, and authorized user message.
  mock.pushUpdate({
    update_id: 10,
    message: { message_id: 1, message_thread_id: 42, date: 1700000000, text: "from bot", from: { id: 777, is_bot: true }, chat: { id: -10010 } },
  });
  mock.pushUpdate({
    update_id: 11,
    message: { message_id: 2, message_thread_id: 42, date: 1700000001, text: "unauthorized", from: { id: 888, is_bot: false }, chat: { id: -10010 } },
  });
  mock.pushUpdate({
    update_id: 12,
    message: { message_id: 3, message_thread_id: 42, date: 1700000002, text: "authorized hello", from: { id: 777, is_bot: false, username: "javi" }, chat: { id: -10010 } },
  });

  const received1 = [];
  const a1 = makeAdapter();
  await a1.start(async ev => { received1.push(ev); return "permanent"; }, t.signal);
  assert.equal(a1.botUserId, "999001");
  assert.equal(a1.botUsername, "hush_test_bot");

  await waitFor(() => received1.length === 1 && offsetsByBot.get("999001") === 13, "boot1 processed update 12 and persisted offset 13");
  assert.equal(received1[0].text, "authorized hello");
  assert.equal(received1[0].threadId, "42");
  await a1.stop();

  // Boot 2: starts from persisted offset 13 — update 12 is NOT re-delivered.
  const received2 = [];
  const a2 = makeAdapter();
  t.after(() => a2.stop());
  await a2.start(async ev => { received2.push(ev); return "permanent"; }, t.signal);
  await delay(120);
  assert.equal(received2.length, 0, "must not reprocess updates below persisted offset");

  mock.pushUpdate({
    update_id: 13,
    message: { message_id: 4, message_thread_id: 42, date: 1700000003, text: "after restart", from: { id: 777, is_bot: false }, chat: { id: -10010 } },
  });
  await waitFor(() => received2.length === 1 && offsetsByBot.get("999001") === 14, "boot2 received update 13");
  assert.equal(received2[0].text, "after restart");
});

test("Forum supergroup: topic binding, lazy createForumTopic, supergroup-wide pacing + 429 Retry-After, typing action, and commands", { timeout: 20_000 }, async t => {
  const dir = await realpath(await mkdtemp("/tmp/hush-tg-forum-"));
  const repo = join(dir, "repo");
  const agentDir = join(dir, ".hush");
  await Promise.all([mkdir(repo, { recursive: true }), mkdir(agentDir, { mode: 0o700 })]);
  t.after(() => rm(dir, { recursive: true, force: true }));

  const trust = new WorkspaceTrust(agentDir);
  await trust.change(repo, "grant", t.signal);

  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  const faux = fauxProvider();
  const models = createModels();
  models.setProvider(faux.provider);
  const turnGate = Promise.withResolvers();
  let holdFirst = true;
  faux.setResponses(Array(32).fill(async ({ messages }) => {
    const last = messages.findLast(m => m.role === "user");
    if (holdFirst && textOf(last) === "Forum topic hello") {
      holdFirst = false;
      await turnGate.promise;
    }
    return fauxAssistantMessage(`TG reply: ${textOf(last)}`);
  }));

  const storage = new MemoryStorage();
  const h = await Harness.open(storage, {
    models, registry: createRegistry(), env: () => new LocalEnvironment(repo),
    settings: { compaction: { enabled: false }, retry: { enabled: false } },
  }, ctx);
  t.after(() => h.close(ctx));

  let retry429Once = true;
  const sendTimestamps = [];
  const mock = await createMockTelegram(t, {
    sendMessage: ({ body }) => {
      sendTimestamps.push(Date.now());
      if (retry429Once && typeof body.text === "string" && body.text.includes("Forum topic hello")) {
        retry429Once = false;
        return { status: 429, body: { ok: false, error_code: 429, parameters: { retry_after: 0.06 } } };
      }
      return { ok: true, result: { message_id: 200 + sendTimestamps.length } };
    },
  });

  const config = {
    enabled: true,
    excludePaths: [],
    backfill: { enabled: false, maxWorkspaces: 10, maxThreadsPerWorkspace: 5, maxAgeDays: 14, mode: "summary" },
    telegram: {
      enabled: true,
      botToken: "12345:FORUM_TOKEN",
      allowedUserIds: ["777"],
      chats: { "-100999": repo },
      mode: "forum",
    },
  };

  const adapter = new TelegramAdapter({
    config: config.telegram,
    apiBaseUrl: mock.baseUrl,
    pollTimeoutSec: 1,
    groupPaceMs: 40,
    typingIntervalMs: 35,
    awaitInitialConnect: true,
    offsetStore: {
      load: async (botId, sig) => (await h.snapshot(ChannelCursorDoc, `telegram:updates:${botId}`, withAbortSignal(sig ?? t.signal, BACKGROUND_CONTEXT)))?.offset ?? 0,
      save: async (botId, off, sig) => { await h.commit(tx => recordChannelCursor(tx, `telegram:updates:${botId}`, off), withAbortSignal(sig ?? t.signal, BACKGROUND_CONTEXT)); },
    },
  });

  const defaults = async cwd => ({
    extensions: [], tools: null, cwd: cwd ?? repo,
    model: { provider: "faux", modelId: "faux-1" }, thinkingLevel: "off", compaction: { enabled: false },
  });
  const host = {
    defaults,
    prepare: async ({ cwd, text }, c) => { await trust.require(cwd ?? repo, c.abortSignal); return { text }; },
    requireModel: async () => {},
  };

  const router = new ChannelRouter({
    harness: h, storage, runtime: models, host, trust,
    resolveDirectory: c => c ?? repo,
    config,
    adapters: [adapter],
    progressIntervalMs: 0,
  });
  t.after(() => router.stop());
  await router.start();

  // 1. Inbound message in Forum topic 77 triggers typing indicator, handles 429 Retry-After, and posts reply in topic 77.
  mock.pushUpdate({
    update_id: 1,
    message: { message_id: 10, message_thread_id: 77, date: 1700000100, text: "Forum topic hello", from: { id: 777, is_bot: false }, chat: { id: -100999, is_forum: true } },
  });
  await waitFor(() => mock.apiCalls.filter(c => c.method === "sendChatAction" && c.body.action === "typing").length >= 2, "periodic typing action sent");
  turnGate.resolve();

  await waitFor(
    () => mock.apiCalls.some(c => c.method === "sendMessage" && c.body.message_thread_id === 77 && c.body.text.includes("TG reply: Forum topic hello")),
    "forum reply delivered after 429 retry",
  );
  const topicBinding = (await h.snapshot(ThreadBindingDoc, "telegram:-100999:77", ctx))?.binding;
  assert.ok(topicBinding?.hushThreadId);

  // 2. Topic command !status works in topic 77.
  mock.pushUpdate({
    update_id: 2,
    message: { message_id: 11, message_thread_id: 77, date: 1700000101, text: "!status", from: { id: 777, is_bot: false }, chat: { id: -100999, is_forum: true } },
  });
  await waitFor(
    () => mock.apiCalls.some(c => c.method === "sendMessage" && c.body.message_thread_id === 77 && c.body.text.includes(`Thread ${topicBinding.hushThreadId}`)),
    "!status reply in topic",
  );

  // 3. Lazy TUI-originated thread in bound workspace calls createForumTopic and mirrors answer into the new topic.
  const tuiConv = await h.createConversation({ ownership: { kind: "ownerless" }, agent: await defaults(repo) }, ctx);
  await (await tuiConv.submit({ type: "input", content: "TUI lazy topic prompt" }, ctx)).wait(ctx);

  await waitFor(
    () => mock.apiCalls.some(c => c.method === "createForumTopic" && String(c.body.chat_id) === "-100999"),
    "createForumTopic called for TUI thread",
  );
  const tuiLink = await waitFor(async () => (await h.snapshot(ChannelLinkDoc, tuiConv.id, ctx))?.binding, "TUI thread linked to Telegram topic");
  await waitFor(
    () => mock.apiCalls.some(c => c.method === "sendMessage" && String(c.body.message_thread_id) === tuiLink.threadId && c.body.text.includes("TG reply: TUI lazy topic prompt")),
    "TUI answer mirrored into created topic",
  );

  // 4. Supergroup-wide rate pacing enforced across concurrent sends to DIFFERENT topics in the same supergroup.
  const tBefore = sendTimestamps.length;
  await Promise.all([
    (await adapter.openResponse({ platform: "telegram", containerId: "-100999", threadId: "77", messageId: "10" }, t.signal)).complete({ text: "pace A" }, t.signal),
    (await adapter.openResponse({ platform: "telegram", containerId: "-100999", threadId: tuiLink.threadId, messageId: "11" }, t.signal)).complete({ text: "pace B" }, t.signal),
  ]);
  assert.ok(sendTimestamps.length >= tBefore + 2);
  const gap = sendTimestamps[tBefore + 1] - sendTimestamps[tBefore];
  assert.ok(gap >= 30, `expected supergroup-wide pacing >= 30ms across topics, got ${gap}ms`);
});

test("Telegram multi-chunk final delivery resumes at the failed chunk on the same handle", { timeout: 10_000 }, async t => {
  let failSecond = true;
  let nextId = 900;
  const mock = await createMockTelegram(t, {
    sendMessage: ({ body }) => {
      if (body.text.startsWith("SECOND_") && failSecond) {
        failSecond = false;
        return { ok: false, error_code: 500, description: "transient send failure" };
      }
      return { ok: true, result: { message_id: ++nextId } };
    },
  });
  const adapter = new TelegramAdapter({
    config: {
      enabled: true, botToken: "12345:CHUNK_TOKEN", allowedUserIds: ["777"],
      chats: { "-100777": "/tmp/ws" }, mode: "forum",
    },
    apiBaseUrl: mock.baseUrl,
    groupPaceMs: 0,
    typingIntervalMs: 0,
    maxTextChars: 64,
  });
  const handle = await adapter.openResponse({
    platform: "telegram", containerId: "-100777", threadId: "77", messageId: "10",
  }, t.signal);
  const text = `FIRST_${"a".repeat(40)}\nSECOND_${"b".repeat(40)}`;
  await assert.rejects(() => handle.complete({ text }, t.signal), /telegram_api_500/);
  await handle.complete({ text }, t.signal);

  const posts = mock.apiCalls.filter(c => c.method === "sendMessage");
  assert.equal(posts.filter(c => c.body.text.startsWith("FIRST_")).length, 1, "first chunk is never reposted");
  assert.equal(posts.filter(c => c.body.text.startsWith("SECOND_")).length, 2, "only the failed chunk is retried");
});

test("DM !new never replays after mutation and response gates release after openResponse failure", { timeout: 20_000 }, async t => {
  const dir = await realpath(await mkdtemp("/tmp/hush-tg-dm-"));
  const repo = join(dir, "repo");
  const agentDir = join(dir, ".hush");
  await Promise.all([mkdir(repo, { recursive: true }), mkdir(agentDir, { mode: 0o700 })]);
  t.after(() => rm(dir, { recursive: true, force: true }));

  const trust = new WorkspaceTrust(agentDir);
  await trust.change(repo, "grant", t.signal);

  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  const faux = fauxProvider();
  const models = createModels();
  models.setProvider(faux.provider);
  faux.setResponses(Array(32).fill(({ messages }) => {
    const last = messages.findLast(m => m.role === "user");
    return fauxAssistantMessage(`DM answer: ${textOf(last)}`);
  }));

  const storage = new MemoryStorage();
  const h = await Harness.open(storage, {
    models, registry: createRegistry(), env: () => new LocalEnvironment(repo),
    settings: { compaction: { enabled: false }, retry: { enabled: false } },
  }, ctx);
  t.after(() => h.close(ctx));
  const createConversation = h.createConversation.bind(h);
  let conversationAllocations = 0;
  h.createConversation = async (...args) => {
    conversationAllocations++;
    return createConversation(...args);
  };
  let compactionCalls = 0;
  const conversation = h.conversation.bind(h);
  h.conversation = async (...args) => {
    const conv = await conversation(...args);
    if (conv) {
      const compact = conv.compact.bind(conv);
      conv.compact = async (...compactArgs) => {
        compactionCalls++;
        return compact(...compactArgs);
      };
    }
    return conv;
  };

  const offsets = new Map();
  let failCompactResponse = true;
  let responseMessageId = 1000;
  const mock = await createMockTelegram(t, {
    sendMessage: ({ body }) => {
      if (failCompactResponse && body.text.includes("Compaction started")) {
        failCompactResponse = false;
        return { ok: false, error_code: 500, description: "transient compaction response failure" };
      }
      return { ok: true, result: { message_id: ++responseMessageId } };
    },
  });
  const config = {
    enabled: true,
    excludePaths: [],
    backfill: { enabled: false, maxWorkspaces: 10, maxThreadsPerWorkspace: 5, maxAgeDays: 14, mode: "summary" },
    telegram: {
      enabled: true,
      botToken: "12345:DM_TOKEN",
      allowedUserIds: ["777"],
      chats: { "777": repo },
      mode: "dm",
    },
  };

  const adapter = new TelegramAdapter({
    config: config.telegram,
    apiBaseUrl: mock.baseUrl,
    pollTimeoutSec: 1,
    groupPaceMs: 0,
    typingIntervalMs: 0,
    reconnectBaseMs: 10,
    reconnectMaxMs: 20,
    awaitInitialConnect: true,
    offsetStore: {
      load: async botId => offsets.get(botId) ?? 0,
      save: async (botId, offset) => { offsets.set(botId, offset); },
    },
  });
  const originalOpenResponse = adapter.openResponse.bind(adapter);
  let failCommandOpen = true;
  adapter.openResponse = async (target, signal) => {
    if (target.messageId === "3" && failCommandOpen) {
      failCommandOpen = false;
      throw new Error("transient_command_response_open");
    }
    return originalOpenResponse(target, signal);
  };

  let failAdmission = false;
  const host = {
    defaults: async cwd => ({
      extensions: [], tools: null, cwd: cwd ?? repo,
      model: { provider: "faux", modelId: "faux-1" }, thinkingLevel: "off", compaction: { enabled: false },
    }),
    prepare: async ({ cwd, text }, c) => { await trust.require(cwd ?? repo, c.abortSignal); return { text }; },
    requireModel: async () => {},
    checkAdmission: async () => {
      if (failAdmission) {
        failAdmission = false;
        throw new Error("transient_admission_after_create");
      }
    },
  };

  const router = new ChannelRouter({
    harness: h, storage, runtime: models, host, trust,
    resolveDirectory: c => c ?? repo,
    config,
    adapters: [adapter],
    progressIntervalMs: 0,
  });
  t.after(() => router.stop());
  await router.start();

  // 1. First DM message creates and binds Thread A on the DM slot.
  mock.pushUpdate({
    update_id: 1,
    message: { message_id: 1, date: 1700000200, text: "First DM thread", from: { id: 777, is_bot: false }, chat: { id: 777, type: "private" } },
  });
  await waitFor(() => mock.apiCalls.some(c => c.method === "sendMessage" && c.body.text.includes("DM answer: First DM thread")), "first DM reply");
  const threadA = (await h.snapshot(ThreadBindingDoc, `telegram:777:${TELEGRAM_DM_THREAD_ID}`, ctx)).binding.hushThreadId;

  // 2. A post-create admission failure advances permanently instead of replaying !new.
  failAdmission = true;
  mock.pushUpdate({
    update_id: 2,
    message: { message_id: 2, date: 1700000201, text: "!new Failed DM thread", from: { id: 777, is_bot: false }, chat: { id: 777, type: "private" } },
  });
  await waitFor(
    () => offsets.get("999001") === 3 && conversationAllocations === 2,
    "mutated !new settles without redelivery",
  );
  await delay(40);
  assert.equal(conversationAllocations, 2, "failed admission must not allocate a second conversation");
  assert.ok(!mock.apiCalls.some(c => c.method === "sendMessage" && c.body.text.includes("DM answer: Failed DM thread")));

  // 3. A later !new succeeds; one post-admission openResponse failure releases the settlement gate.
  mock.pushUpdate({
    update_id: 3,
    message: { message_id: 3, date: 1700000202, text: "!new Second DM thread", from: { id: 777, is_bot: false }, chat: { id: 777, type: "private" } },
  });
  await waitFor(() => mock.apiCalls.some(c => c.method === "sendMessage" && c.body.text.includes("DM answer: Second DM thread")), "second DM reply after response-open recovery");
  const threadB = (await h.snapshot(ThreadBindingDoc, `telegram:777:${TELEGRAM_DM_THREAD_ID}`, ctx)).binding.hushThreadId;
  assert.notEqual(threadB, threadA, "!new must switch DM to a new Hush thread");
  assert.equal((await h.snapshot(ChannelLinkDoc, threadA, ctx))?.binding, undefined, "previous DM thread detached cleanly");
  assert.equal(conversationAllocations, 3);
  assert.equal(failCommandOpen, false);
  assert.equal(mock.apiCalls.filter(c => c.method === "createForumTopic").length, 0, "DM mode never calls createForumTopic");

  // 4. !threads lists both Thread A and Thread B.
  mock.pushUpdate({
    update_id: 4,
    message: { message_id: 4, date: 1700000203, text: "!threads", from: { id: 777, is_bot: false }, chat: { id: 777, type: "private" } },
  });
  await waitFor(
    () => mock.apiCalls.some(c => c.method === "sendMessage" && c.body.text.includes(String(threadA)) && c.body.text.includes(String(threadB))),
    "!threads listed both DM threads",
  );

  // 5. !attach <threadA> switches the DM slot back to Thread A and replays its conversation.
  mock.pushUpdate({
    update_id: 5,
    message: { message_id: 5, date: 1700000204, text: `!attach ${threadA}`, from: { id: 777, is_bot: false }, chat: { id: 777, type: "private" } },
  });
  await waitFor(
    () => mock.apiCalls.some(c => c.method === "sendMessage" && c.body.text.includes(`Attached thread ${threadA}`)),
    "!attach switched back to threadA",
  );
  assert.equal((await h.snapshot(ThreadBindingDoc, `telegram:777:${TELEGRAM_DM_THREAD_ID}`, ctx)).binding.hushThreadId, threadA);
  assert.equal((await h.snapshot(ChannelLinkDoc, threadB, ctx))?.binding, undefined, "threadB detached after switching back");

  // 6. A transient response failure after compaction starts must not replay !compact.
  mock.pushUpdate({
    update_id: 6,
    message: { message_id: 6, date: 1700000205, text: "!compact", from: { id: 777, is_bot: false }, chat: { id: 777, type: "private" } },
  });
  await waitFor(() => offsets.get("999001") === 7, "compaction response failure settles the update");
  assert.equal(compactionCalls, 1, "Telegram redelivery must not start a second compaction");
  assert.equal(failCompactResponse, false, "the first compaction response failed transiently");
});

test("Telegram retries transient downloads with stable request ID and survives post-admission openResponse failure", { timeout: 20_000 }, async t => {
  const dir = await realpath(await mkdtemp("/tmp/hush-tg-img-"));
  const repo = join(dir, "repo");
  const agentDir = join(dir, ".hush");
  await Promise.all([mkdir(repo, { recursive: true }), mkdir(agentDir, { mode: 0o700 })]);
  t.after(() => rm(dir, { recursive: true, force: true }));

  const trust = new WorkspaceTrust(agentDir);
  await trust.change(repo, "grant", t.signal);

  const ctx = withAbortSignal(t.signal, BACKGROUND_CONTEXT);
  const faux = fauxProvider();
  const models = createModels();
  models.setProvider(faux.provider);
  let sawImageBlock = false;
  faux.setResponses(Array(8).fill(({ messages }) => {
    const last = messages.findLast(m => m.role === "user");
    if (Array.isArray(last?.content) && last.content.some(b => b.type === "image")) {
      sawImageBlock = true;
    }
    return fauxAssistantMessage(`Saw photo: ${textOf(last)}`);
  }));

  const storage = new MemoryStorage();
  const h = await Harness.open(storage, {
    models, registry: createRegistry(), env: () => new LocalEnvironment(repo),
    settings: { compaction: { enabled: false }, retry: { enabled: false } },
  }, ctx);
  t.after(() => h.close(ctx));

  const secondDownload = Promise.withResolvers();
  const offsets = new Map();
  let goodDownloads = 0;
  let downloadRecovered = false;
  t.after(() => secondDownload.resolve());
  const mock = await createMockTelegram(t, {
    getFile: ({ body }) => {
      if (body.file_id === "EVIL_PATH") return { ok: true, result: { file_id: "EVIL_PATH", file_path: "../etc/passwd" } };
      if (body.file_id === "HUGE_FILE") return { ok: true, result: { file_id: "HUGE_FILE", file_path: "photos/huge.png", file_size: maxImageBytes + 10 } };
      if (body.file_id === "REDIR_FILE") return { ok: true, result: { file_id: "REDIR_FILE", file_path: "photos/redir.png" } };
      return { ok: true, result: { file_id: body.file_id, file_path: `photos/${body.file_id}.png`, file_size: TINY_PNG.length } };
    },
    file: async ({ filePath, res }) => {
      if (filePath.includes("GOOD_PHOTO")) {
        goodDownloads++;
        if (goodDownloads === 1) {
          res.writeHead(503, { "Content-Type": "text/plain" });
          res.end("transient");
          return;
        }
        await secondDownload.promise;
        downloadRecovered = true;
      }
      if (filePath.includes("redir")) {
        res.writeHead(302, { Location: "https://evil.example/steal" });
        res.end();
        return;
      }
      res.writeHead(200, { "Content-Type": "image/png" });
      res.end(TINY_PNG);
    },
  });

  const config = {
    enabled: true,
    excludePaths: [],
    backfill: { enabled: false, maxWorkspaces: 10, maxThreadsPerWorkspace: 5, maxAgeDays: 14, mode: "summary" },
    telegram: {
      enabled: true,
      botToken: "12345:IMG_TOKEN",
      allowedUserIds: ["777"],
      chats: { "-100555": repo },
      mode: "forum",
    },
  };

  const adapter = new TelegramAdapter({
    config: config.telegram,
    apiBaseUrl: mock.baseUrl,
    allowedDownloadHosts: ["127.0.0.1"],
    pollTimeoutSec: 1,
    groupPaceMs: 0,
    typingIntervalMs: 0,
    reconnectBaseMs: 10,
    reconnectMaxMs: 20,
    awaitInitialConnect: true,
    offsetStore: {
      load: async botId => offsets.get(botId) ?? 0,
      save: async (botId, offset) => { offsets.set(botId, offset); },
    },
  });

  const originalOpenResponse = adapter.openResponse.bind(adapter);
  let failPostAdmissionOpen = true;
  adapter.openResponse = async (target, signal) => {
    if (downloadRecovered && failPostAdmissionOpen) {
      failPostAdmissionOpen = false;
      throw new Error("transient_response_open_failure");
    }
    return originalOpenResponse(target, signal);
  };

  // Security guards on downloadAttachment.
  await assert.rejects(() => adapter.downloadAttachment({ id: "EVIL_PATH", name: "a.png", mimeType: "image/png" }, t.signal), /invalid/i);
  await assert.rejects(() => adapter.downloadAttachment({ id: "HUGE_FILE", name: "a.png", mimeType: "image/png" }, t.signal), /5 MiB/i);
  await assert.rejects(() => adapter.downloadAttachment({ id: "REDIR_FILE", name: "a.png", mimeType: "image/png" }, t.signal), /redirect_refused/);

  const fittedCalls = [];
  const fakeImages = {
    async fit(_model, imgs) {
      fittedCalls.push(imgs.length);
      return {
        images: imgs.map(img => ({ type: "image", data: Buffer.from(img.data).toString("base64"), mimeType: img.mimeType })),
        notes: [],
      };
    },
  };

  const router = new ChannelRouter({
    harness: h,
    storage,
    images: fakeImages,
    host: {
      defaults: async cwd => ({
        extensions: [], tools: null, cwd: cwd ?? repo,
        model: { provider: "faux", modelId: "faux-1" }, thinkingLevel: "off", compaction: { enabled: false },
      }),
      prepare: async ({ cwd, text }, c) => { await trust.require(cwd ?? repo, c.abortSignal); return { text }; },
      requireModel: async () => {},
    },
    trust,
    resolveDirectory: c => c ?? repo,
    config,
    adapters: [adapter],
    progressIntervalMs: 0,
  });
  t.after(() => router.stop());
  await router.start();

  // Inbound photo with caption picks largest fitting PhotoSize, downloads via getFile, fits via QueuedImageFitter, and admits image block.
  mock.pushUpdate({
    update_id: 1,
    message: {
      message_id: 20,
      message_thread_id: 88,
      date: 1700000300,
      caption: "Inspect screenshot",
      from: { id: 777, is_bot: false },
      chat: { id: -100555, is_forum: true },
      photo: [
        { file_id: "SMALL_PHOTO", file_size: 50, width: 32, height: 32 },
        { file_id: "GOOD_PHOTO", file_size: TINY_PNG.length, width: 128, height: 128 },
      ],
    },
  });

  await waitFor(() => goodDownloads === 2, "same update retried after transient download");
  assert.notEqual(offsets.get("999001"), 2, "retryable handling must not persist the next offset");
  const binding = (await h.snapshot(ThreadBindingDoc, "telegram:-100555:88", ctx))?.binding;
  assert.ok(binding, "conversation/binding may be reused, but input is not yet admitted");
  const submissionsBeforeRecovery = await storage.scanSubmissions({ conversationId: binding.hushThreadId }, 10, undefined, ctx);
  assert.equal(submissionsBeforeRecovery.items.length, 0);
  secondDownload.resolve();

  await waitFor(
    () => mock.apiCalls.some(c => c.method === "sendMessage" && c.body.message_thread_id === 88 && c.body.text.includes("Saw photo: Inspect screenshot")),
    "reply delivered without restart after post-admission openResponse failure",
  );
  await waitFor(() => offsets.get("999001") === 2, "durable admission advances the offset");
  const submissions = await storage.scanSubmissions({ conversationId: binding.hushThreadId }, 10, undefined, ctx);
  assert.equal(submissions.items.length, 1, "redelivery deduplicates to one submission");
  assert.equal(submissions.items[0].requestId, "telegram:999001:-100555:20", "request ID is stable across polls");
  assert.equal(failPostAdmissionOpen, false, "post-admission response setup failed once");
  assert.equal(sawImageBlock, true);
  assert.deepEqual(fittedCalls, [1]);
  assert.equal(goodDownloads, 2);
});
