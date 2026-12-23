import assert from "node:assert/strict";
import childProcess, { execFile, spawn } from "node:child_process";
import { EventEmitter, once } from "node:events";
import { syncBuiltinESMExports } from "node:module";
import { mkdir, mkdtemp, readFile, rm, stat, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { dial } from "../../server/test/client.mjs";
import { hushCredentialStore } from "../../dist/backend/src/credentials.js";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";

const bundle = fileURLToPath(new URL("../../dist/hush-backend.mjs", import.meta.url));

test("a keyring timeout after the header discards the incomplete response pipe", async t => {
  const previous = process.env.HUSH_KEYRING_HELPER;
  process.env.HUSH_KEYRING_HELPER = "/fixture/hush";
  t.after(() => {
    if (previous === undefined) delete process.env.HUSH_KEYRING_HELPER;
    else process.env.HUSH_KEYRING_HELPER = previous;
    t.mock.restoreAll();
    syncBuiltinESMExports();
  });
  const { credentials } = await hushCredentialStore(process.cwd());
  const children = [];
  const channel = () => Object.assign(new EventEmitter(), { unref() {} });
  t.mock.method(childProcess, "spawn", () => {
    const child = Object.assign(channel(), {
      stdin: Object.assign(channel(), { write() {} }), stdout: channel(), kill: t.mock.fn(),
    });
    children.push(child);
    return child;
  });
  syncBuiltinESMExports();
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const first = credentials.read("openai-codex");
  children[0].stdout.emit("data", Buffer.from([0, 0, 0, 0, 7]));
  t.mock.timers.tick(4000);
  await assert.rejects(first, /locked or unavailable/);
  assert.equal(children[0].kill.mock.callCount(), 1);

  const next = credentials.read("openai-codex");
  assert.equal(children.length, 2);
  children[0].stdout.emit("data", Buffer.from('{"a":1}'));
  children[1].stdout.emit("data", Buffer.alloc(5));
  assert.equal(await next, undefined);
});

test("keyring unavailable fails closed for OAuth and never reads or creates plaintext auth.json", { timeout: 60_000 }, async t => {
  const root = await mkdtemp("/tmp/hkr-missing-");
  const profile = join(root, ".hush"), dir = join(profile, "runtime");
  const auth = join(profile, "auth.json");
  const fileSecret = "synthetic-file-secret";
  const old = JSON.stringify({ "openai-codex": { type: "oauth", access: fileSecret,
    refresh: "synthetic-file-refresh", expires: Date.now() + 3_600_000, accountId: "fixture-account" } });
  await mkdir(profile, { mode: 0o700 });
  const preload = join(root, "no-network.mjs");
  await writeFile(preload, "globalThis.WebSocket=undefined; globalThis.fetch=()=>{throw Error('No provider in this fixture')};\n");
  const env = { HOME: root, PATH: "/usr/bin:/bin", NODE_NO_WARNINGS: "1", LANG: "C", NODE_OPTIONS: `--import=${preload}`,
    HUSH_KEYRING_HELPER: join(root, "missing-helper"), OPENAI_API_KEY: "fixture-env-api-key" };
  await writeFile(auth, old, { mode: 0o600 });
  const authCommand = action => new Promise((resolve, reject) => {
    // Bound the whole fixture process, including cold bundle startup on CI.
    // A timeout or signal is not the expected fail-closed status (exit 1).
    execFile(process.execPath, [bundle, "auth", action], { cwd: root, env, timeout: 15_000, killSignal: "SIGKILL" }, (err, stdout, stderr) => {
      if (err && (err.killed || err.signal || typeof err.code !== "number")) {
        reject(new Error(`auth ${action} did not exit normally (${err.signal ?? err.code ?? "unknown"})`, { cause: err }));
      } else resolve({ code: err?.code ?? 0, stdout, stderr });
    });
  });
  const stop = [];
  t.after(async () => { for (const fn of stop.reverse()) await fn(); await rm(root, { recursive: true, force: true }); });
  for (const action of ["status", "logout"]) {
    const { code, stdout, stderr } = await authCommand(action);
    assert.equal(code, 1);
    assert.equal(stdout, "");
    assert.match(stderr, /^Hush keyring helper is unavailable\./);
    assert.doesNotMatch(stderr, /synthetic-file|\[1\] Browser|password:/);
  }
  assert.equal(await readFile(auth, "utf8"), old);
  await new WorkspaceTrust(profile).change(root, "grant", AbortSignal.timeout(5000));
  const child = spawn(process.execPath, [bundle, "--cwd", root], { cwd: root, env, stdio: ["ignore", "pipe", "pipe"] });
  const exit = once(child, "exit");
  stop.push(async () => { child.kill("SIGTERM"); await exit; });
  const ready = await createInterface({ input: child.stdout })[Symbol.asyncIterator]().next();
  assert.deepEqual(JSON.parse(ready.value), { ready: true, socket: join(dir, "hush.sock") });
  const peer = await dial(join(dir, "hush.sock"));
  stop.push(async () => peer.close());
  assert.equal((await peer.send("hello", { versions: [1], capabilities: { modelCatalog: [2] } })).ok, true);
  const thread = await peer.send("thread.new", {});
  assert.equal(thread.ok, true);
  const threadId = thread.result.id;
  // Env API keys remain usable in the model catalog even when the keyring helper is unavailable.
  const openaiCatalog = await peer.send("ext.modelCatalog.list", { threadId, query: "openai/" });
  assert.equal(openaiCatalog.ok, true);
  assert.ok(openaiCatalog.result.models.some(row => row.provider === "openai" && row.available));
  // OAuth-only default provider fails closed with the keyring helper diagnostic, ignoring legacy auth.json.
  const rejected = await peer.send("submit", { threadId, requestId: "unavailable", text: "must not reach a provider", whenBusy: "reject" });
  assert.equal(rejected.error?.code, "invalid_request");
  assert.match(rejected.error.message, /^Hush keyring helper is unavailable\./);
  assert.equal((await peer.send("submission.get", { threadId, requestId: "unavailable" })).error?.code, "not_found");
  assert.doesNotMatch(JSON.stringify(peer.frames), /synthetic-file/);
  assert.equal(await readFile(auth, "utf8"), old);

  // A fresh profile never creates auth.json on startup.
  const fresh = await mkdtemp("/tmp/hkr-fresh-");
  t.after(() => rm(fresh, { recursive: true, force: true }));
  const freshChild = spawn(process.execPath, [bundle, "--cwd", fresh], {
    cwd: fresh, env: { ...env, HOME: fresh }, stdio: ["ignore", "pipe", "pipe"],
  });
  const freshExit = once(freshChild, "exit");
  stop.push(async () => { freshChild.kill("SIGTERM"); await freshExit; });
  const freshReady = await createInterface({ input: freshChild.stdout })[Symbol.asyncIterator]().next();
  assert.equal(JSON.parse(freshReady.value).ready, true);
  await assert.rejects(stat(join(fresh, ".hush", "auth.json")), { code: "ENOENT" });
});
