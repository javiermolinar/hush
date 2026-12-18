import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { execFile, spawn } from "node:child_process";
import { EventEmitter, once } from "node:events";
import { mkdir, mkdtemp, realpath, rm, symlink } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { promisify } from "node:util";
import { fileURLToPath } from "node:url";
import { startBackend } from "../../dist/hush-backend.mjs";
import { createCoreServer } from "../../dist/server/src/index.js";
import { openNative } from "../../protocol/v1/native-probe.mjs";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";
import { acpOK } from "../../server/test/acp-client.mjs";
import { dial } from "../../server/test/client.mjs";

const exec = promisify(execFile);
const repo = fileURLToPath(new URL("../../", import.meta.url));
const ok = frame => { assert.equal(frame.ok, true, JSON.stringify(frame)); return frame.result; };

function processACP(child) {
  const events = new EventEmitter(), frames = [];
  let buffer = "", next = 0;
  child.stdout.setEncoding("utf8");
  child.stdout.on("data", text => {
    buffer += text;
    for (;;) {
      const end = buffer.indexOf("\n");
      if (end < 0) break;
      const line = buffer.slice(0, end); buffer = buffer.slice(end + 1);
      const frame = JSON.parse(line); frames.push(frame); events.emit("frame", frame);
    }
  });
  return {
    frames,
    call(method, params) {
      const id = ++next;
      child.stdin.write(JSON.stringify({ jsonrpc: "2.0", id, method, params }) + "\n");
      const existing = frames.find(frame => frame.id === id);
      if (existing) return Promise.resolve(existing);
      return new Promise((resolve, reject) => {
        const timer = setTimeout(() => { events.off("frame", on); reject(new Error("ACP CLI response timeout")); }, 8000);
        const on = frame => { if (frame.id === id) { clearTimeout(timer); events.off("frame", on); resolve(frame); } };
        events.on("frame", on);
      });
    },
  };
}

test("hush acp is a disposable stdio relay to the standalone backend", { timeout: 30_000 }, async t => {
  const home = await realpath(await mkdtemp("/tmp/hush-acp-cli-"));
  const agentDir = join(home, ".hush"), dataDir = join(home, "data"), cwd = join(home, "work"), socket = join(dataDir, "hush.sock");
  await Promise.all([mkdir(agentDir, { mode: 0o700 }), mkdir(cwd, { mode: 0o700 })]);
  const trust = new WorkspaceTrust(agentDir);
  await trust.change(cwd, "grant", AbortSignal.timeout(5_000));
  const host = await startBackend({ faux: true, ephemeral: false, idleMs: 60_000, cwd, agentDir, dataDir, socket });
  const binary = join(home, "hush");
  await exec("go", ["build", "-o", binary, "./app/cmd/hush"], { cwd: repo, timeout: 20_000 });
  const child = spawn(binary, ["acp", "--socket", socket], { cwd, env: { HOME: home, PATH: process.env.PATH }, stdio: ["pipe", "pipe", "pipe"] });
  let stderr = ""; child.stderr.setEncoding("utf8").on("data", text => { stderr += text; });
  const exit = once(child, "close");
  const native = await dial(socket);
  t.after(async () => {
    native.close(); child.kill("SIGKILL"); await exit.catch(() => {});
    await host.close(); await rm(home, { recursive: true, force: true });
  });

  ok(await native.send("hello", { versions: [1], capabilities: { storeIdentity: [1] } }));
  const identity = ok(await native.send("ext.storeIdentity.get", {}));
  const { id: threadId } = ok(await native.send("thread.new", {}));
  const { submissionId } = ok(await native.send("submit", { threadId, requestId: "relay-native", text: "native via relay", whenBusy: "reject" }));
  assert.equal(ok(await native.send("submission.wait", { threadId, submissionId })).status, "done");
  const sessionId = "hush_" + Buffer.from(`${identity.storeId}:${identity.generation}:${threadId}`).toString("base64url");

  const acp = processACP(child);
  const hello = acpOK(await acp.call("initialize", { protocolVersion: 1, clientCapabilities: {} }));
  assert.equal(hello.agentInfo.name, "hush");
  const listed = acpOK(await acp.call("session/list", { cwd }));
  assert.ok(listed.sessions.some(row => row.sessionId === sessionId), JSON.stringify(listed));
  acpOK(await acp.call("session/load", { sessionId, cwd, mcpServers: [] }));
  const replay = acp.frames.filter(frame => frame.method === "session/update").map(frame => frame.params.update.content?.text);
  assert.deepEqual(replay, ["native via relay", "Faux: native via relay"]);
  const linked = join(home, "linked-work");
  await symlink(cwd, linked, "dir");
  const linkedList = acpOK(await acp.call("session/list", { cwd: linked }));
  assert.ok(linkedList.sessions.some(row => row.sessionId === sessionId));
  acpOK(await acp.call("session/load", { sessionId, cwd: linked, mcpServers: [] }));
  const missing = await acp.call("session/list", { cwd: join(home, "missing") });
  assert.equal(missing.error.code, -32602);
  assert.equal(acpOK(await acp.call("session/prompt", { sessionId,
    prompt: [{ type: "text", text: "follow up through the relay" }] })).stopReason, "end_turn");

  const history = ok(await native.send("history", { threadId, range: { kind: "before", beforeEntryId: null }, limit: 100 }));
  assert.deepEqual(history.entries.filter(e => e.kind === "pi.user").flatMap(e => e.messages[0].blocks.map(b => b.text)),
    ["native via relay", "follow up through the relay"]);
  child.stdin.end();
  const [code] = await exit;
  assert.equal(code, 0, stderr);
  assert.equal(stderr, "");
});

test("hush acp rejects a running daemon without ACP support before relaying", { timeout: 15_000 }, async t => {
  const home = await mkdtemp("/tmp/hush-acp-old-daemon-");
  const setup = await openNative();
  const server = createCoreServer(setup.h, { capabilities: { hushProfile: 1, workspaceWorkTrust: 1,
    storeIdentity: { storeId: randomUUID(), generation: randomUUID() } } });
  const runtime = join(home, ".hush", "runtime");
  await mkdir(runtime, { recursive: true, mode: 0o700 });
  const socket = join(runtime, "hush.sock");
  await server.listen(socket);
  const binary = join(home, "hush");
  await exec("go", ["build", "-o", binary, "./app/cmd/hush"], { cwd: repo, timeout: 20_000 });
  t.after(async () => { await server.close(); await setup.close(); await rm(home, { recursive: true, force: true }); });
  await assert.rejects(exec(binary, ["acp"], { env: { HOME: home } }), error => {
    assert.equal(error.code, 1); assert.equal(error.stdout, "");
    assert.match(error.stderr, /Listener does not support the required runtime profile or store identity/);
    return true;
  });
});

test("hush acp rejects native output flags before starting work", { timeout: 10_000 }, async t => {
  const home = await mkdtemp("/tmp/hush-acp-options-");
  t.after(() => rm(home, { recursive: true, force: true }));
  const binary = join(home, "hush");
  await exec("go", ["build", "-o", binary, "./app/cmd/hush"], { cwd: repo, timeout: 20_000 });
  const [result] = await once(spawn(binary, ["acp", "--json"], { env: { HOME: home }, stdio: "ignore" }), "close");
  assert.equal(result, 1);
});
