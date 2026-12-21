import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { createServer } from "node:http";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import {
  SlackAdapter,
  chunkSlackText,
  markdownToMrkdwn,
  parseSlackCommand,
  sanitizeSlackChannelName,
} from "../../dist/backend/src/channels/slack.js";

async function waitFor(fn, label, timeoutMs = 5_000) {
  for (const deadline = Date.now() + timeoutMs; Date.now() < deadline; await delay(15)) {
    const out = await fn();
    if (out) return out;
  }
  assert.fail(`timed out waiting for: ${label}`);
}

// Minimal RFC 6455 server helper for deterministic local Socket Mode tests (zero deps).
function encodeWsText(text) {
  const payload = Buffer.from(text, "utf8");
  if (payload.length < 126) {
    return Buffer.concat([Buffer.from([0x81, payload.length]), payload]);
  }
  const header = Buffer.alloc(4);
  header[0] = 0x81;
  header[1] = 126;
  header.writeUInt16BE(payload.length, 2);
  return Buffer.concat([header, payload]);
}

function decodeWsFrames(buf, onText, onClose) {
  let offset = 0;
  while (offset + 2 <= buf.length) {
    const opcode = buf[offset] & 0x0f;
    const masked = (buf[offset + 1] & 0x80) !== 0;
    let len = buf[offset + 1] & 0x7f;
    let pos = offset + 2;
    if (len === 126) {
      if (pos + 2 > buf.length) break;
      len = buf.readUInt16BE(pos);
      pos += 2;
    } else if (len === 127) {
      if (pos + 8 > buf.length) break;
      len = Number(buf.readBigUInt64BE(pos));
      pos += 8;
    }
    const maskLen = masked ? 4 : 0;
    if (pos + maskLen + len > buf.length) break;
    const data = Buffer.alloc(len);
    if (masked) {
      const mask = buf.subarray(pos, pos + 4);
      pos += 4;
      for (let i = 0; i < len; i++) data[i] = buf[pos + i] ^ mask[i & 3];
    } else {
      buf.copy(data, 0, pos, pos + len);
    }
    offset = pos + len;
    if (opcode === 0x1) onText(data.toString("utf8"));
    else if (opcode === 0x8) onClose?.();
  }
  return buf.subarray(offset);
}

async function createMockSlack(t, apiHandlers = {}) {
  const apiCalls = [];
  const wsConnections = [];
  const acks = [];

  const server = createServer(async (req, res) => {
    const chunks = [];
    for await (const c of req) chunks.push(c);
    const raw = Buffer.concat(chunks).toString("utf8");
    const contentType = String(req.headers["content-type"] ?? "").toLowerCase();
    const method = (req.url ?? "").replace(/^\/+/, "");
    // Real Slack rejects JSON bodies on conversations.info and users.info with invalid_arguments.
    if (
      (method === "conversations.info" || method === "users.info") &&
      !contentType.startsWith("application/x-www-form-urlencoded")
    ) {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: false, error: "invalid_arguments" }));
      return;
    }
    const body = !raw
      ? {}
      : contentType.startsWith("application/x-www-form-urlencoded")
        ? Object.fromEntries(new URLSearchParams(raw))
        : JSON.parse(raw);
    const auth = req.headers.authorization ?? "";
    apiCalls.push({ method, auth, body, contentType });

    const handler = apiHandlers[method];
    if (handler) {
      const out = await handler({ body, auth, callIndex: apiCalls.filter(c => c.method === method).length });
      if (out?.status) {
        res.writeHead(out.status, { "Content-Type": "application/json", ...(out.headers ?? {}) });
        res.end(JSON.stringify(out.body ?? { ok: false }));
        return;
      }
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify(out));
      return;
    }

    if (method === "auth.test") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: true, team_id: "T_PINNED", user_id: "UBOT" }));
      return;
    }
    if (method === "apps.connections.open") {
      const addr = server.address();
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: true, url: `ws://127.0.0.1:${addr.port}/socket` }));
      return;
    }
    if (method === "conversations.info") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({
        ok: true,
        channel: { id: body.channel, name: "hush", is_archived: false, is_shared: false, is_ext_shared: false },
      }));
      return;
    }
    if (method === "chat.postMessage") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: true, ts: `1700000001.${apiCalls.length}` }));
      return;
    }
    if (method === "reactions.add" || method === "reactions.remove") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: true }));
      return;
    }
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(JSON.stringify({ ok: true }));
  });

  server.on("upgrade", (req, socket) => {
    const key = req.headers["sec-websocket-key"];
    const accept = createHash("sha1").update(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").digest("base64");
    socket.write(
      "HTTP/1.1 101 Switching Protocols\r\n" +
      "Upgrade: websocket\r\n" +
      "Connection: Upgrade\r\n" +
      `Sec-WebSocket-Accept: ${accept}\r\n\r\n`,
    );
    let pending = Buffer.alloc(0);
    const conn = {
      socket,
      send: obj => socket.write(encodeWsText(JSON.stringify(obj))),
      close: () => socket.end(),
    };
    wsConnections.push(conn);
    socket.on("data", chunk => {
      pending = decodeWsFrames(Buffer.concat([pending, chunk]), text => {
        try {
          const parsed = JSON.parse(text);
          if (parsed.envelope_id) acks.push(parsed.envelope_id);
        } catch { /* ignore */ }
      }, () => {
        try { socket.write(Buffer.from([0x88, 0x00])); } catch { /* ignore */ }
        socket.end();
      });
    });
    conn.send({ type: "hello" });
  });

  await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
  const { port } = server.address();
  t.after(async () => {
    for (const c of wsConnections) c.socket.destroy();
    await new Promise(resolve => server.close(resolve));
  });

  return { baseUrl: `http://127.0.0.1:${port}`, apiCalls, wsConnections, acks };
}

test("markdownToMrkdwn and chunkSlackText preserve code fences and links", () => {
  const md = [
    "# Heading",
    "Check **bold**, ~~old~~, `**keep**`, and [Hush](https://example.com/a?b=1&c=2) with a < b & c > d.",
    "```ts",
    "const x = **notBold** && a < b;",
    "```",
  ].join("\n");
  const out = markdownToMrkdwn(md);
  assert.match(out, /^\*Heading\*/);
  assert.match(out, /\*bold\*/);
  assert.match(out, /~old~/);
  assert.match(out, /`\*\*keep\*\*`/);
  assert.match(out, /<https:\/\/example\.com\/a\?b=1&c=2\|Hush>/);
  assert.match(out, /a &lt; b &amp; c &gt; d/);
  assert.match(out, /const x = \*\*notBold\*\* && a < b;/);

  // Code-fence-aware chunking: every chunk <= limit and has balanced ``` fences.
  const longCode = "```\n" + Array.from({ length: 30 }, (_, i) => `line_${i}_0123456789`).join("\n") + "\n```";
  const chunks = chunkSlackText(longCode, 120);
  assert.ok(chunks.length >= 3);
  for (const chunk of chunks) {
    assert.ok(chunk.length <= 120, `chunk exceeded limit: ${chunk.length}`);
    const fences = (chunk.match(/^```/gm) ?? []).length;
    assert.equal(fences % 2, 0, `unbalanced code fences in chunk:\n${chunk}`);
  }

  // Adversarial long fence line must not infinite-loop chunkSlackText.
  const longFence = "```" + "x".repeat(200) + "\nhello\n```";
  const fenceChunks = chunkSlackText(longFence, 80);
  assert.ok(fenceChunks.length >= 2);
  for (const chunk of fenceChunks) assert.ok(chunk.length <= 80);
});

test("sanitizeSlackChannelName and parseSlackCommand handle edge cases", () => {
  assert.equal(sanitizeSlackChannelName("My Repo / v2!"), "my-repo-v2");
  assert.equal(sanitizeSlackChannelName("!!!"), "workspace");
  assert.deepEqual(parseSlackCommand("  !stop  "), { command: "stop", args: "" });
  assert.deepEqual(parseSlackCommand("!STATUS"), { command: "status", args: "" });
  assert.deepEqual(parseSlackCommand("!model openai/gpt-5"), { command: "model", args: "openai/gpt-5" });
  assert.equal(parseSlackCommand("/status"), undefined);
  assert.equal(parseSlackCommand("!unknown"), undefined);
});

test("Socket Mode pins auth.test, ACKs immediately (<3s), filters events, and reconnects on disconnect", { timeout: 15_000 }, async t => {
  const mock = await createMockSlack(t);
  const adapter = new SlackAdapter({
    config: {
      enabled: true,
      botToken: "xoxb-secret",
      appToken: "xapp-secret",
      ownerUserId: "UOWNER",
      allowedUserIds: ["UOWNER"],
      private: true,
      channels: {},
    },
    apiBaseUrl: mock.baseUrl,
    awaitInitialConnect: true,
    reconnectBaseMs: 25,
    reconnectMaxMs: 100,
  });

  const events = [];
  const blockFirst = Promise.withResolvers();
  t.after(async () => {
    blockFirst.resolve();
    await adapter.stop();
  });

  await adapter.start(async ev => {
    events.push(ev);
    if (ev.eventId.endsWith(":1.1")) await blockFirst.promise;
  }, t.signal);

  assert.equal(adapter.teamId, "T_PINNED");
  assert.equal(adapter.botUserId, "UBOT");
  assert.equal(mock.apiCalls[0].method, "auth.test");
  assert.equal(mock.apiCalls[0].auth, "Bearer xoxb-secret");
  assert.equal(mock.apiCalls[1].method, "apps.connections.open");
  assert.equal(mock.apiCalls[1].auth, "Bearer xapp-secret");

  const ws1 = mock.wsConnections[0];

  // 1. Wrong team_id -> ACKed, rejected before handler.
  ws1.send({
    envelope_id: "env-wrong-team",
    type: "events_api",
    payload: {
      type: "event_callback",
      team_id: "T_EVIL",
      event: { type: "message", channel: "C1", channel_type: "group", user: "UOWNER", text: "evil", ts: "1.0" },
    },
  });

  // 2. Own botUserId, bot_profile, unauthorized user, DM channel, & non-chat subtype -> rejected.
  ws1.send({
    envelope_id: "env-self",
    type: "events_api",
    payload: {
      type: "event_callback",
      team_id: "T_PINNED",
      event: { type: "message", channel: "C1", channel_type: "group", user: "UBOT", text: "echo", ts: "1.01" },
    },
  });
  ws1.send({
    envelope_id: "env-bot-profile",
    type: "events_api",
    payload: {
      type: "event_callback",
      team_id: "T_PINNED",
      event: { type: "message", channel: "C1", channel_type: "group", user: "UOWNER", bot_profile: { id: "B1" }, text: "wf", ts: "1.015" },
    },
  });
  ws1.send({
    envelope_id: "env-unauth",
    type: "events_api",
    payload: {
      type: "event_callback",
      team_id: "T_PINNED",
      event: { type: "message", channel: "C1", channel_type: "group", user: "UOTHER", text: "nope", ts: "1.016" },
    },
  });
  ws1.send({
    envelope_id: "env-dm",
    type: "events_api",
    payload: {
      type: "event_callback",
      team_id: "T_PINNED",
      event: { type: "message", channel: "D1", user: "UOWNER", text: "dm", ts: "1.017" },
    },
  });
  ws1.send({
    envelope_id: "env-subtype",
    type: "events_api",
    payload: {
      type: "event_callback",
      team_id: "T_PINNED",
      event: { type: "message", subtype: "message_changed", channel: "C1", user: "UOWNER", text: "edit", ts: "1.02" },
    },
  });

  // 3. Valid message whose handler blocks -> envelope MUST be ACKed immediately!
  ws1.send({
    envelope_id: "env-valid-1",
    type: "events_api",
    payload: {
      type: "event_callback",
      team_id: "T_PINNED",
      event: { type: "message", channel: "C1", channel_type: "group", user: "UOWNER", text: "hello", ts: "1.1" },
    },
  });

  await waitFor(() => mock.acks.includes("env-valid-1"), "immediate envelope ACK while handler is blocked");
  assert.equal(events.length, 1);
  assert.equal(events[0].kind, "message");
  assert.equal(events[0].requestId, "slack:T_PINNED:C1:1.1");
  blockFirst.resolve();

  // 4. file_share subtype & !stop / !status commands inside threads.
  ws1.send({
    envelope_id: "env-file",
    type: "events_api",
    payload: {
      type: "event_callback",
      team_id: "T_PINNED",
      event: {
        type: "message",
        subtype: "file_share",
        channel: "C1",
        channel_type: "group",
        user: "UOWNER",
        text: "check screenshot",
        ts: "1.2",
        thread_ts: "1.1",
        files: [{ id: "F1", name: "shot.png", mimetype: "image/png", size: 1234, url_private_download: "https://files.slack.com/shot.png" }],
      },
    },
  });
  ws1.send({
    envelope_id: "env-stop",
    type: "events_api",
    payload: {
      type: "event_callback",
      team_id: "T_PINNED",
      event: { type: "message", channel: "C1", channel_type: "group", user: "UOWNER", text: "!stop", ts: "1.3", thread_ts: "1.1" },
    },
  });

  await waitFor(() => events.length === 3, "file_share and !stop received");
  assert.equal(events[1].kind, "message");
  assert.equal(events[1].attachments.length, 1);
  assert.equal(events[1].attachments[0].id, "F1");
  assert.equal(events[2].kind, "command");
  assert.equal(events[2].command, "stop");
  assert.equal(events[2].threadId, "1.1");

  // 5. Disconnect frame triggers automatic reconnect and subsequent event delivery.
  ws1.send({ type: "disconnect", reason: "refresh_requested" });
  await waitFor(() => mock.wsConnections.length >= 2, "reconnected WS");
  const ws2 = mock.wsConnections[1];
  ws2.send({
    envelope_id: "env-after-reconnect",
    type: "events_api",
    payload: {
      type: "event_callback",
      team_id: "T_PINNED",
      event: { type: "message", channel: "C1", channel_type: "group", user: "UOWNER", text: "!status", ts: "1.4" },
    },
  });
  await waitFor(() => events.length === 4, "event after reconnect");
  assert.equal(events[3].kind, "command");
  assert.equal(events[3].command, "status");
});

test("Web API enforces 429 Retry-After, name_taken suffixing, already_in_channel, and is_shared guard", { timeout: 15_000 }, async t => {
  const createdNames = [];
  const mock = await createMockSlack(t, {
    "conversations.create": ({ body }) => {
      createdNames.push(body.name);
      if (body.name === "hush") return { ok: false, error: "name_taken" };
      return { ok: true, channel: { id: "C_NEW", name: body.name } };
    },
    "conversations.invite": () => ({ ok: false, error: "already_in_channel" }),
    "conversations.info": ({ body }) => {
      if (body.channel === "C_SHARED") {
        return { ok: true, channel: { id: "C_SHARED", name: "ext", is_archived: false, is_shared: true, is_ext_shared: true } };
      }
      return { ok: true, channel: { id: body.channel, name: "hush", is_archived: false, is_shared: false } };
    },
    "chat.postMessage": ({ callIndex }) => {
      if (callIndex === 1) {
        return { status: 429, headers: { "Retry-After": "0.05" }, body: { ok: false, error: "ratelimited" } };
      }
      return { ok: true, ts: `1700000009.${callIndex}` };
    },
  });

  const adapter = new SlackAdapter({
    config: {
      enabled: true,
      botToken: "xoxb-secret",
      appToken: "xapp-secret",
      ownerUserId: "UOWNER",
      allowedUserIds: ["UOWNER"],
      private: true,
      channels: {},
    },
    apiBaseUrl: mock.baseUrl,
  });

  // 1. ensureContainer retries with deterministic workspaceId suffix on name_taken and accepts already_in_channel.
  const created = await adapter.ensureContainer({
    workspaceId: "abcdef1234567890",
    name: "hush",
    ownerUserId: "UOWNER",
    isPrivate: true,
    purpose: "Hush workspace: hush",
  }, t.signal);
  assert.deepEqual(createdNames, ["hush", "hush-abcdef12"]);
  assert.equal(created.containerId, "C_NEW");
  assert.equal(created.name, "hush-abcdef12");
  const createCall = mock.apiCalls.find(c => c.method === "conversations.create");
  assert.equal(createCall.body.is_private, true);

  // 2. is_shared channel is refused for postRoot / openResponse.
  const sharedInfo = await adapter.inspectContainer("C_SHARED", t.signal);
  assert.equal(sharedInfo.shared, true);
  await assert.rejects(() => adapter.postRoot("C_SHARED", "leak", t.signal), /slack_shared_channel_refused/);

  // 3. 429 Retry-After backoff succeeds on retry + reactions.add/remove lifecycle.
  const handle = await adapter.openResponse({
    platform: "slack",
    containerId: "C_NEW",
    threadId: "10.1",
    messageId: "10.1",
  }, t.signal);
  await handle.ack("started", t.signal);
  await handle.complete({ text: "Done **now**!" }, t.signal);

  const postCalls = mock.apiCalls.filter(c => c.method === "chat.postMessage");
  assert.equal(postCalls.length, 2, "retried once after 429");
  assert.equal(postCalls[1].body.text, "Done *now*!");
  assert.ok(mock.apiCalls.some(c => c.method === "reactions.add" && c.body.name === "eyes"));
  assert.ok(mock.apiCalls.some(c => c.method === "reactions.remove" && c.body.name === "eyes"));
});

test("multi-chunk final delivery resumes at the failed chunk on the same handle", { timeout: 10_000 }, async t => {
  let failSecond = true;
  const mock = await createMockSlack(t, {
    "chat.postMessage": ({ body, callIndex }) => {
      if (body.text.startsWith("SECOND_") && failSecond) {
        failSecond = false;
        return { ok: false, error: "internal_error" };
      }
      return { ok: true, ts: `1700000010.${callIndex}` };
    },
  });
  const adapter = new SlackAdapter({
    config: {
      enabled: true, botToken: "xoxb-secret", appToken: "xapp-secret", ownerUserId: "UOWNER",
      allowedUserIds: ["UOWNER"], private: true, channels: {},
    },
    apiBaseUrl: mock.baseUrl,
    maxTextChars: 64,
  });
  const handle = await adapter.openResponse({
    platform: "slack", containerId: "C_CHUNKS", threadId: "10.1", messageId: "10.1",
  }, t.signal);
  const text = `FIRST_${"a".repeat(40)}\nSECOND_${"b".repeat(40)}`;
  await assert.rejects(() => handle.complete({ text }, t.signal), /slack_api_internal_error/);
  await handle.complete({ text }, t.signal);

  const posts = mock.apiCalls.filter(c => c.method === "chat.postMessage");
  assert.equal(posts.filter(c => c.body.text.startsWith("FIRST_")).length, 1, "first chunk is never reposted");
  assert.equal(posts.filter(c => c.body.text.startsWith("SECOND_")).length, 2, "only the failed chunk is retried");
});

test("non-blocking offline boot recovers automatically and container verification TTL catches later Slack Connect conversion", { timeout: 15_000 }, async t => {
  let online = false;
  let sharedNow = false;
  const mock = await createMockSlack(t, {
    "auth.test": () => {
      if (!online) return { status: 503, body: { ok: false, error: "unavailable" } };
      return { ok: true, team_id: "T_RECOVER", user_id: "UBOT" };
    },
    "conversations.info": ({ body }) => ({
      ok: true,
      channel: { id: body.channel, name: "hush", is_archived: false, is_shared: sharedNow, is_ext_shared: sharedNow },
    }),
  });

  const adapter = new SlackAdapter({
    config: {
      enabled: true,
      botToken: "xoxb-secret",
      appToken: "xapp-secret",
      ownerUserId: "UOWNER",
      allowedUserIds: ["UOWNER"],
      private: true,
      channels: {},
    },
    apiBaseUrl: mock.baseUrl,
    reconnectBaseMs: 25,
    reconnectMaxMs: 50,
    verifyTtlMs: 30,
  });
  t.after(() => adapter.stop());

  // Default start() does NOT block even when auth.test fails.
  const startedAt = Date.now();
  await adapter.start(async () => {}, t.signal);
  assert.ok(Date.now() - startedAt < 250, "start() must not block on external Slack I/O");

  // Network comes back -> background loop connects automatically.
  online = true;
  await adapter.ready;
  assert.equal(adapter.teamId, "T_RECOVER");

  // Container is safe initially, then converted to Slack Connect after TTL expires -> refused.
  await adapter.postRoot("C_TTL", "safe post", t.signal);
  sharedNow = true;
  await delay(50);
  await assert.rejects(() => adapter.postRoot("C_TTL", "should be refused", t.signal), /slack_shared_channel_refused/);
  await assert.rejects(() => adapter.authorizeContainer("C_TTL", t.signal), /slack_shared_channel_refused/);
});

test("chat:write.customize sets owner username/icon on root and mirrored user prompts, leaves assistant default, and falls back on missing_scope", { timeout: 10_000 }, async t => {
  // 1. With users.info + chat:write.customize: root & user prompts carry owner persona, assistant does not.
  const mock = await createMockSlack(t, {
    "users.info": ({ body }) => ({
      ok: true,
      user: {
        id: body.user,
        name: "javimolina",
        real_name: "Javi Molina",
        profile: {
          display_name: "javimolina",
          image_72: "https://avatars.slack-edge.com/javi_72.png",
        },
      },
    }),
  });

  const adapter = new SlackAdapter({
    config: {
      enabled: true,
      botToken: "xoxb-secret",
      appToken: "xapp-secret",
      ownerUserId: "UOWNER",
      allowedUserIds: ["UOWNER"],
      private: true,
      channels: {},
    },
    apiBaseUrl: mock.baseUrl,
  });

  const root = await adapter.postRoot("C_PERS", "Opening prompt", t.signal);
  const target = { platform: "slack", containerId: "C_PERS", threadId: root.threadId, messageId: root.messageId };
  await (await adapter.openResponse(target, t.signal)).complete({ text: "Agent reply" }, t.signal);
  await (await adapter.openResponse(target, t.signal)).complete({ text: "Follow-up", sender: "user" }, t.signal);
  await (await adapter.openResponse(target, t.signal)).complete({ text: "Nightly", sender: "scheduled" }, t.signal);

  assert.equal(mock.apiCalls.filter(c => c.method === "users.info").length, 1, "users.info is cached after first lookup");
  const posts = mock.apiCalls.filter(c => c.method === "chat.postMessage");
  assert.equal(posts.length, 4);
  assert.equal(posts[0].body.username, "javimolina");
  assert.equal(posts[0].body.icon_url, "https://avatars.slack-edge.com/javi_72.png");
  assert.equal(posts[1].body.username, undefined, "assistant replies stay under default Hush bot");
  assert.equal(posts[1].body.icon_url, undefined);
  assert.equal(posts[2].body.username, "javimolina");
  assert.equal(posts[2].body.icon_url, "https://avatars.slack-edge.com/javi_72.png");
  assert.equal(posts[2].body.text, "Follow-up", "customized user prompt omits [TUI] and blockquote");
  assert.equal(posts[3].body.username, "Hush Schedule");
  assert.equal(posts[3].body.icon_emoji, ":alarm_clock:");
  assert.equal(posts[3].body.text, "Nightly", "customized scheduled prompt omits [Scheduled] and blockquote");

  // 2. Without chat:write.customize (missing_scope): retries cleanly without username/icon_url and remembers.
  const fallbackMock = await createMockSlack(t, {
    "users.info": ({ body }) => ({
      ok: true,
      user: { id: body.user, name: "javimolina", profile: { image_72: "https://avatars.slack-edge.com/javi_72.png" } },
    }),
    "chat.postMessage": ({ body }) => {
      if (body.username || body.icon_url || body.icon_emoji) {
        return { ok: false, error: "missing_scope" };
      }
      return { ok: true, ts: "1700009999.1" };
    },
  });

  const fallbackAdapter = new SlackAdapter({
    config: {
      enabled: true,
      botToken: "xoxb-secret",
      appToken: "xapp-secret",
      ownerUserId: "UOWNER",
      allowedUserIds: ["UOWNER"],
      private: true,
      channels: {},
    },
    apiBaseUrl: fallbackMock.baseUrl,
  });

  const posted1 = await fallbackAdapter.postRoot("C_FALLBACK", "First prompt", t.signal);
  assert.equal(posted1.threadId, "1700009999.1");
  await fallbackAdapter.postRoot("C_FALLBACK", "Second prompt", t.signal);
  const fbTarget = { platform: "slack", containerId: "C_FALLBACK", threadId: posted1.threadId, messageId: posted1.messageId };
  await (await fallbackAdapter.openResponse(fbTarget, t.signal)).complete({ text: "Follow-up without scope", sender: "user" }, t.signal);

  const fbPosts = fallbackMock.apiCalls.filter(c => c.method === "chat.postMessage");
  assert.equal(fbPosts.length, 4, "first post retried once without persona; later posts skip persona immediately");
  assert.equal(fbPosts[0].body.username, "javimolina");
  assert.equal(fbPosts[1].body.username, undefined);
  assert.equal(fbPosts[2].body.username, undefined);
  assert.equal(fbPosts[3].body.username, undefined);
  assert.match(fbPosts[3].body.text, /\*\[TUI\]\*[\s\S]*Follow-up without scope/, "non-customized fallback keeps [TUI] label");
});
