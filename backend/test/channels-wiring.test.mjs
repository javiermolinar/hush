import assert from "node:assert/strict";
import { createServer } from "node:http";
import { chmod, mkdir, mkdtemp, realpath, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { startBackend } from "../../dist/backend/src/index.js";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";
import { dial } from "../../server/test/client.mjs";

const ok = frame => { assert.equal(frame.ok, true, JSON.stringify(frame)); return frame.result; };

async function waitFor(fn, label, timeoutMs = 8_000) {
  for (const deadline = Date.now() + timeoutMs; Date.now() < deadline; await delay(15)) {
    const out = await fn();
    if (out) return out;
  }
  assert.fail(`timed out waiting for: ${label}`);
}

class WiringFakeAdapter {
  platform = "slack";
  capabilities = { canProvisionContainer: true, canEditMessages: true, canReact: true, maxTextChars: 3900 };
  onEvent;
  started = 0;
  stopped = 0;
  containers = [];
  roots = [];
  handles = [];
  #seq = 0;

  async start(onEvent) {
    this.started++;
    this.onEvent = onEvent;
  }
  async stop() {
    this.stopped++;
  }
  async ensureContainer(input) {
    const containerId = `CW${++this.#seq}`;
    const row = { containerId, name: input.name.toLowerCase(), created: true };
    this.containers.push({ ...input, ...row });
    return row;
  }
  async inspectContainer(containerId) {
    return { exists: true, archived: false, shared: false, name: `ch-${containerId.toLowerCase()}` };
  }
  async postRoot(containerId, text) {
    const ts = `1700001000.${++this.#seq}`;
    this.roots.push({ containerId, text, threadId: ts, messageId: ts });
    return { threadId: ts, messageId: ts };
  }
  async openResponse(target) {
    const log = { target, acks: [], completed: [], failed: [] };
    this.handles.push(log);
    return {
      ack: async s => { log.acks.push(s); },
      setActivity: async () => {},
      updatePreview: async () => {},
      complete: async f => { log.completed.push(f); },
      fail: async (reason, recoverable) => { log.failed.push({ reason, recoverable }); },
    };
  }
  emit(event) {
    return this.onEvent(event);
  }
}

async function createLoopbackModel(t) {
  const requests = [];
  const server = createServer(async (req, res) => {
    const chunks = [];
    for await (const c of req) chunks.push(c);
    const body = JSON.parse(Buffer.concat(chunks).toString("utf8"));
    requests.push(body);
    const userMsg = [...(body.messages ?? [])].reverse().find(m => m.role === "user");
    const text = typeof userMsg?.content === "string"
      ? userMsg.content
      : (userMsg?.content ?? []).filter(p => p.type === "text").map(p => p.text).join("");
    const reply = `Loopback reply: ${text}`;
    res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
    const chunk1 = {
      id: "chatcmpl-1",
      object: "chat.completion.chunk",
      created: Math.floor(Date.now() / 1000),
      model: body.model ?? "echo-1",
      choices: [{ index: 0, delta: { role: "assistant", content: reply }, finish_reason: null }],
    };
    const chunk2 = {
      id: "chatcmpl-1",
      object: "chat.completion.chunk",
      created: Math.floor(Date.now() / 1000),
      model: body.model ?? "echo-1",
      choices: [{ index: 0, delta: {}, finish_reason: "stop" }],
      usage: { prompt_tokens: 10, completion_tokens: 5, total_tokens: 15 },
    };
    res.write(`data: ${JSON.stringify(chunk1)}\n\n`);
    res.write(`data: ${JSON.stringify(chunk2)}\n\n`);
    res.write("data: [DONE]\n\n");
    res.end();
  });
  await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
  const { port } = server.address();
  t.after(() => new Promise(resolve => server.close(resolve)));
  return { baseUrl: `http://127.0.0.1:${port}/v1`, requests };
}

async function writePrivateJSON(path, value) {
  await writeFile(path, JSON.stringify(value), { mode: 0o600 });
  await chmod(path, 0o600);
}

test("channels stay strictly disabled in --faux, --no-session, and read-only store modes", { timeout: 20_000 }, async t => {
  const dir = await realpath(await mkdtemp("/tmp/hush-channels-guards-"));
  const repo = join(dir, "repo");
  const agentDir = join(dir, ".hush");
  const dataDir = join(agentDir, "runtime");
  await mkdir(repo, { recursive: true });
  await mkdir(agentDir, { mode: 0o700 });
  t.after(() => rm(dir, { recursive: true, force: true }));

  await writePrivateJSON(join(agentDir, "channels.json"), {
    slack: { botToken: "xoxb-test", appToken: "xapp-test", ownerUserId: "UOWNER" },
  });

  // 1. --faux guard
  const fauxAdapter = new WiringFakeAdapter();
  const fauxApp = await startBackend({
    cwd: repo,
    agentDir,
    dataDir,
    socket: join(dataDir, "hush.sock"),
    idleMs: 60_000,
    faux: true,
    ephemeral: false,
    parentStdin: false,
  }, { channelAdapters: [fauxAdapter] });
  assert.equal(fauxApp.channels, undefined);
  assert.equal(fauxAdapter.started, 0);
  await fauxApp.close();

  // 2. --no-session (ephemeral) guard (with faux: false so ephemeral alone is verified)
  const ephDir = join(dir, "ephemeral");
  await mkdir(ephDir, { mode: 0o700 });
  const ephAdapter = new WiringFakeAdapter();
  const ephApp = await startBackend({
    cwd: repo,
    agentDir,
    socket: join(ephDir, "hush.sock"),
    idleMs: 60_000,
    faux: false,
    ephemeral: true,
    parentStdin: false,
  }, { channelAdapters: [ephAdapter] });
  assert.equal(ephApp.channels, undefined);
  assert.equal(ephAdapter.started, 0);
  await ephApp.close();

  // 3. Read-only store (invalid models.json on existing store) guard
  await writePrivateJSON(join(agentDir, "models.json"), { providers: { bad: { api: "no-such-api", models: [{ id: "x" }] } } });
  const roAdapter = new WiringFakeAdapter();
  const roApp = await startBackend({
    cwd: repo,
    agentDir,
    dataDir,
    socket: join(dataDir, "hush.sock"),
    idleMs: 60_000,
    faux: false,
    ephemeral: false,
    parentStdin: false,
  }, { channelAdapters: [roAdapter] });
  assert.ok(roApp.readOnlyReason, "store opened read-only due to invalid models.json");
  assert.equal(roApp.channels, undefined);
  assert.equal(roAdapter.started, 0);
  await roApp.close();
});

test("wired persistent backend keeps alive, lazily creates workspace channels without injecting channel prompt, and shuts down cleanly", { timeout: 25_000 }, async t => {
  const dir = await realpath(await mkdtemp("/tmp/hush-channels-wiring-"));
  const repo = join(dir, "myrepo");
  const agentDir = join(dir, ".hush");
  const dataDir = join(agentDir, "runtime");
  await mkdir(repo, { recursive: true });
  await mkdir(agentDir, { mode: 0o700 });
  t.after(() => rm(dir, { recursive: true, force: true }));

  const trust = new WorkspaceTrust(agentDir);
  await trust.change(repo, "grant", t.signal);
  const loopback = await createLoopbackModel(t);

  await writePrivateJSON(join(agentDir, "models.json"), {
    providers: {
      local: {
        api: "openai-completions",
        baseUrl: loopback.baseUrl,
        apiKey: "test-key",
        models: [{ id: "echo-1", name: "Echo 1" }],
      },
    },
  });
  await writePrivateJSON(join(agentDir, "channels.json"), {
    slack: { botToken: "xoxb-test", appToken: "xapp-test", ownerUserId: "UOWNER" },
  });

  const adapter = new WiringFakeAdapter();
  const app = await startBackend({
    cwd: repo,
    agentDir,
    dataDir,
    socket: join(dataDir, "hush.sock"),
    model: { provider: "local", modelId: "echo-1" },
    idleMs: 120,
    faux: false,
    ephemeral: false,
    parentStdin: false,
  }, { channelAdapters: [adapter] });

  let peer;
  t.after(async () => {
    peer?.close();
    await app.close().catch(() => {});
  });

  assert.ok(app.channels?.active);
  assert.equal(adapter.started, 1);

  // Keep-alive check: wait > 2.5x idleMs with zero socket connections; backend stays alive.
  let closedEarly = false;
  void app.closed.then(() => { closedEarly = true; });
  await delay(320);
  assert.equal(closedEarly, false, "active channels must keep persistent backend alive past idleMs");

  // Connect a local client over the Unix socket: empty thread.new does NOT lazily create a channel.
  peer = await dial(join(dataDir, "hush.sock"));
  ok(await peer.send("hello", { versions: [1] }));
  const created = ok(await peer.send("thread.new", { cwd: repo }));
  await delay(80);
  assert.equal(adapter.containers.length, 0);

  // First committed user message triggers lazy workspace channel creation + root message.
  const sub = ok(await peer.send("submit", {
    threadId: created.id,
    text: "local TUI start",
    requestId: "tui-req-1",
    whenBusy: "reject",
  }));
  ok(await peer.send("submission.wait", { threadId: created.id, submissionId: sub.submissionId }));
  await waitFor(() => adapter.roots.length === 1, "lazy workspace channel + root created");
  assert.equal(adapter.containers.length, 1);
  assert.equal(adapter.containers[0].name, "myrepo");
  const boundContainer = adapter.containers[0].containerId;

  // Wait for the lazily bound TUI turn's answer to mirror into Slack.
  await waitFor(() => adapter.handles.some(h => h.completed.some(c => c.text === "Loopback reply: local TUI start")), "mirrored TUI answer");

  // Inbound top-level Slack message in the lazily created channel runs end-to-end without leaking channel info into the prompt.
  await adapter.emit({
    kind: "message",
    eventId: "w1",
    requestId: "slack:T1:" + boundContainer + ":50.1",
    platform: "slack",
    containerId: boundContainer,
    messageId: "50.1",
    author: { id: "UOWNER" },
    text: "from slack",
    attachments: [],
    timestampMs: Date.now(),
  });
  await waitFor(() => adapter.handles.some(h => h.target.messageId === "50.1" && h.completed.length === 1), "slack inbound answer");
  const slackHandle = adapter.handles.find(h => h.target.messageId === "50.1");
  assert.equal(slackHandle.completed[0].text, "Loopback reply: from slack");

  const slackReq = loopback.requests.at(-1);
  const sysText = (slackReq.messages ?? [])
    .filter(m => m.role === "system" || m.role === "developer")
    .map(m => typeof m.content === "string" ? m.content : JSON.stringify(m.content))
    .join("\n");
  assert.doesNotMatch(sysText, /## Channel|Slack thread/, "channels stay transparent in the system prompt");

  // !status command works on the bound Slack thread.
  await adapter.emit({
    kind: "command",
    eventId: "w2",
    platform: "slack",
    containerId: boundContainer,
    threadId: "50.1",
    messageId: "50.2",
    author: { id: "UOWNER" },
    command: "status",
    args: "",
    timestampMs: Date.now(),
  });
  const statusHandle = adapter.handles.find(h => h.target.messageId === "50.2");
  assert.match(statusHandle?.completed[0]?.text ?? "", /local\/echo-1/);

  // Clean shutdown stops adapter and resolves closed.
  peer.close();
  peer = undefined;
  await app.close();
  await app.closed;
  assert.equal(adapter.stopped, 1);
});
