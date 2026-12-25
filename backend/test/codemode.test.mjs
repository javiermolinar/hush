import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { once } from "node:events";
import { copyFile, link, mkdir, mkdtemp, readdir, realpath, rm, symlink, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { pathToFileURL } from "node:url";
import { assertFrame } from "../../protocol/v1/replay.mjs";
import { dial } from "../../server/test/client.mjs";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";

const bundle = new URL("../../dist/hush-backend.mjs", import.meta.url);
const ok = frame => { assert.equal(frame.ok, true, JSON.stringify(frame)); return frame.result; };
const range = { kind: "before", beforeEntryId: null };
const submit = async (wire, threadId, text, requestId) => ok(await wire.send("submit", { threadId, text, requestId, whenBusy: "reject" }));
const settle = async (wire, threadId, submissionId) => ok(await wire.send("submission.wait", { threadId, submissionId }));
const inspectionTasks = db => db.prepare("select status from tasks where json_extract(record, '$.input.call.arguments.path') = ?");

async function setup(t) {
  const root = await realpath(await mkdtemp("/tmp/hcm-"));
  const home = join(root, "home"), cwd = join(root, "workspace"), tmp = join(root, "tmp");
  const agent = join(home, ".hush"), pi = join(home, ".pi", "agent");
  const entry = join(root, "standalone.mjs");
  const backends = [];
  t.after(async () => {
    try {
      await Promise.all(backends.map(async ({ child, exit }) => { child.kill("SIGKILL"); await exit; }));
    } finally { await rm(root, { recursive: true, force: true }); }
  });
  for (const dir of [cwd, tmp, agent, pi, join(cwd, ".hush"), join(cwd, ".pi")])
    await mkdir(dir, { mode: 0o700, recursive: true });
  await copyFile(bundle, entry);
  await copyFile(new URL(bundle.href + ".wasm-pack"), entry + ".wasm-pack");
  const trust = new WorkspaceTrust(agent);
  await trust.change(cwd, "grant", AbortSignal.timeout(5000));
  const save = (path, data) => writeFile(path, data, { mode: 0o600 });
  async function settings(value, dir = agent) { await save(join(dir, "settings.json"), JSON.stringify({ codemode: value })); }
  const storage = join(agent, "runtime");
  async function boot({ privateRun = false, preload } = {}) {
    const socket = privateRun ? join(tmp, "p.sock") : join(storage, "hush.sock");
    const args = [...(preload ? ["--import", pathToFileURL(preload).href] : []),
      entry, "--faux", "--cwd", cwd,
      ...(privateRun ? ["--no-session", "--socket", socket] : [])];
    const child = spawn(process.execPath, args, { cwd, env: { HOME: home, PATH: "/usr/bin:/bin", TMPDIR: tmp, NODE_NO_WARNINGS: "1" },
      stdio: ["ignore", "pipe", "pipe"] });
    let stderr = "";
    child.stderr.on("data", chunk => { stderr += chunk; });
    const exit = once(child, "exit");
    backends.push({ child, exit });
    const stdout = createInterface({ input: child.stdout })[Symbol.asyncIterator]();
    const ready = await stdout.next();
    assert.deepEqual(JSON.parse(ready.value ?? "null"), { ready: true, socket }, stderr);
    const wire = await dial(socket, assertFrame);
    const hello = ok(await wire.send("hello", { versions: [1] }));
    assert.equal(hello.version, 1);
    async function stop(signal = "SIGTERM") {
      child.kill(signal);
      assert.deepEqual(await exit, signal === "SIGKILL" ? [null, "SIGKILL"] : [0, null], stderr);
      await wire.ended;
    }
    return { wire, hello, stop, stdout };
  }
  return { root, cwd, tmp, storage, boot, save, settings, pi, trust };
}

async function thread(wire, cwd) { return ok(await wire.send("thread.new", cwd ? { cwd } : {})).id; }
async function history(wire, threadId) { return ok(await wire.send("history", { threadId, range, limit: 20 })).entries; }
async function script(wire, threadId, code, requestId = "script") {
  const { submissionId } = await submit(wire, threadId, "!codemode\n" + code, requestId);
  assert.equal((await settle(wire, threadId, submissionId)).status, "done");
  const entries = await history(wire, threadId);
  const result = entries.slice(entries.findLastIndex(e => e.kind === "pi.user") + 1)
    .find(e => e.kind === "pi.tool-result")?.messages[0];
  assert.equal(result?.name, "codemode");
  return { ...result, text: result.blocks.map(b => b.text).join("\n") };
}

const batch = `const parts = await Promise.all(['one.txt', 'two.txt'].map(path => tools.inspect_file({path})));\n` +
  `return parts.map(part => part.split('\\n')[1]).join(' ');`;

test("host-only opt-in, no private tools, and workspace batching", { timeout: 20_000 }, async t => {
  const { cwd, boot, save, settings } = await setup(t);
  await settings(true, join(cwd, ".hush"));
  await settings(true, join(cwd, ".pi"));
  await save(join(cwd, "one.txt"), "not selected\none\n");
  await save(join(cwd, "two.txt"), "not selected\ntwo\n");
  const off = await boot();
  const id = await thread(off.wire);
  const denied = await script(off.wire, id, batch);
  assert.equal(denied.isError, true);
  assert.match(denied.text, /not offered|not available/i);
  await off.stop();

  await settings(true);
  const privateRun = await boot({ privateRun: true });
  const privateId = ok(await privateRun.wire.send("thread.list", { limit: 1 })).threads[0].id;
  const submission = await submit(privateRun.wire, privateId, "!codemode\n" + batch, "private");
  assert.equal((await settle(privateRun.wire, privateId, submission.submissionId)).status, "done");
  assert.ok(!(await history(privateRun.wire, privateId)).some(e => e.kind === "pi.tool-result"));
  await privateRun.stop();

  const on = await boot();
  const result = await script(on.wire, id, batch, "enabled-on-existing-thread");
  assert.equal(result.isError, false, result.text);
  assert.match(result.text, /one two/);
  assert.doesNotMatch(result.text, /not selected/);
  await on.stop();
  await settings(false);
  const disabled = await boot();
  assert.equal((await script(disabled.wire, id, batch, "disabled-on-existing-thread")).isError, true);
  await disabled.stop();
});

test("Codemode only inspects bounded, regular workspace text files", { timeout: 15_000 }, async t => {
  const { root, cwd, boot, save, settings, trust } = await setup(t);
  const outside = join(root, "outside"), sentinel = "outside-not-for-codemode";
  await mkdir(outside);
  await Promise.all([save(join(outside, "secret"), sentinel), save(join(cwd, "valid"), "safe"),
    save(join(cwd, "large"), "b".repeat(64 * 1024)),
    save(join(cwd, "too-big"), "a".repeat(256 * 1024 + 1)), save(join(cwd, "binary"), Buffer.from([0xff, 0, 0xcf]))]);
  await Promise.all([symlink(outside, join(cwd, "link-dir")), symlink(join(outside, "secret"), join(cwd, "link-file")),
    symlink(join(cwd, "valid"), join(cwd, "link-inside")), link(join(outside, "secret"), join(cwd, "hard-link"))]);
  execFileSync("mkfifo", [join(cwd, "fifo")]);
  await settings(true);
  const { wire } = await boot();
  const id = await thread(wire);
  const calls = ["bash", "write", "edit", "read", "codemode", "mcp__fixture__read", "hush_fixture_fast", "pi.codemode.classify"];
  const restricted = await script(wire, id, `
    return { inspect: typeof tools.inspect_file, denied: ${JSON.stringify(calls)}.every(name => !(name in tools)),
      models: typeof models, node: typeof process, network: typeof fetch, tools: ALL_TOOLS.map(tool => tool.name) };
  `);
  assert.equal(restricted.isError, false, restricted.text);
  assert.match(restricted.text, /{"inspect":"function","denied":true,"models":"undefined","node":"undefined","network":"undefined","tools":\["inspect_file","list_files","grep_files","index_file"\]}/);
  const discovered = await script(wire, id, `return await api("inspect_file");`, "discovery");
  assert.equal(discovered.isError, false, discovered.text);
  assert.match(discovered.text, /inspect_file/);
  assert.doesNotMatch(discovered.text, /\bbash\b|\bwrite\b/);
  const attempted = await script(wire, id, `return await tools.bash({command: 'printf unexpected'});`, "no-shell");
  assert.equal(attempted.isError, true);
  const paths = ["../outside/secret", join(outside, "secret"), "link-dir/secret", "link-file", "link-inside", "hard-link",
    "too-big", "binary", "fifo", ".", "missing"];
  // Keep the batch under the host's call ceiling, including the permitted files.
  const inspected = await script(wire, id, `
    const outcomes = await Promise.allSettled(${JSON.stringify([...paths, "valid", "large"])}.map(path => tools.inspect_file({path})));
    return outcomes.map((outcome, i) => outcome.status === 'fulfilled'
      ? (i === outcomes.length - 1 ? String(outcome.value.length) : outcome.value) : 'denied').join(',');`, "bounded");
  assert.equal(inspected.isError, false, inspected.text);
  assert.match(inspected.text, new RegExp("denied,".repeat(paths.length) + "safe,65536"));
  assert.doesNotMatch(inspected.text, new RegExp(sentinel));
  const tooBig = await script(wire, id, `return await tools.inspect_file({path: 'too-big'});`, "too-big-error");
  assert.equal(tooBig.isError, true);
  assert.match(tooBig.text, /at most 256 KiB/);
  // The inspection root is the thread cwd, not the backend's startup cwd.
  await mkdir(join(cwd, "sub"));
  await trust.change(join(cwd, "sub"), "grant", AbortSignal.timeout(5000));
  await trust.change(outside, "grant", AbortSignal.timeout(5000));
  await save(join(cwd, "sub", "valid"), "thread-root");
  const other = await script(wire, await thread(wire, join(cwd, "sub")), `return await tools.inspect_file({path: 'valid'});`);
  assert.match(other.text, /thread-root/);
  const linkedWorkspace = await script(wire, await thread(wire, join(cwd, "link-dir")),
    `return await tools.inspect_file({path: 'secret'});`);
  assert.equal(linkedWorkspace.isError, true);
  assert.doesNotMatch(linkedWorkspace.text, new RegExp(sentinel));
});

test("Codemode caps output and wall time, cancels spinning code, and admits the next run", { timeout: 15_000 }, async t => {
  const { cwd, tmp, storage, boot, save, settings } = await setup(t);
  await settings(true);
  await save(join(cwd, "file.txt"), "inspection-done");
  await save(join(cwd, "before-spin.txt"), "the worker started");
  const { wire } = await boot();
  const id = await thread(wire);
  const medium = await script(wire, id, `return 'x'.repeat(16000);`, "medium-output");
  assert.equal(medium.isError, false, medium.text);
  assert.doesNotMatch(medium.text, /truncated output/);
  assert.ok(medium.text.includes("x".repeat(16000)));
  const excess = await script(wire, id, `// @options: {"max_output_tokens": 99999999}\nreturn 'ä'.repeat(100000);`, "output");
  assert.equal(excess.isError, false, excess.text);
  assert.match(excess.text, /truncated output/);
  assert.ok(Buffer.byteLength(excess.text) <= 48 * 1024 + 512);
  assert.doesNotMatch(excess.text, /\[Full output:|pi-codemode-/);
  const image = await script(wire, id, `image('data:image/png;base64,iVBORw0KGgo='); return 'text only';`, "no-images");
  assert.equal(image.isError, false, image.text);
  assert.match(image.text, /text only/);
  assert.ok(image.blocks.every(block => block.type === "text"));
  assert.deepEqual(await readdir(tmp), []);
  const fanout = await script(wire, id, `await Promise.all(Array.from({length: 17}, () => tools.inspect_file({path: 'file.txt'})));`, "call-limit");
  assert.equal(fanout.isError, true);
  assert.match(fanout.text, /at most 16 calls/);
  const short = await script(wire, id, `// @options: {"timeout_ms": 500}\nwhile (true) {}`, "timeout");
  assert.equal(short.isError, true);
  assert.match(short.text, /timed out/);
  const { submissionId } = await submit(wire, id, "!codemode\nawait tools.inspect_file({path: 'before-spin.txt'}); while (true) {}", "abort");
  // Wait for a nested read before cancelling, not just a pending tool receipt.
  const db = new DatabaseSync(join(storage, "history.sqlite"), { readOnly: true });
  try {
    const task = inspectionTasks(db);
    for (let i = 0; task.get("before-spin.txt")?.status !== "terminal"; i++) {
      assert.ok(i < 250, "the worker did not commit its inspection");
      await delay(10);
    }
  } finally { db.close(); }
  ok(await wire.send("thread.abort", { threadId: id }));
  const terminal = await settle(wire, id, submissionId);
  assert.equal(terminal.status, "unanswered");
  assert.equal(terminal.reason, "aborted");
  const next = await script(wire, id, `return await tools.inspect_file({path: 'file.txt'});`, "after-abort");
  assert.equal(next.isError, false, next.text);
  assert.match(next.text, /inspection-done/);
});

async function codemodeRecovery(t, trustChange) {
  const { root, cwd, storage, boot, save, settings, trust } = await setup(t);
  await settings(true);
  const original = join(cwd, "record.txt"), second = join(cwd, "second.txt"), preload = join(root, "stall.mjs");
  await save(original, "before-restart-marker");
  await save(second, "after-replay-marker");
  // Stop the real second inspection just before open(), only in the first
  // process. Reaching it proves that the first result was delivered to the VM.
  await save(preload, `
    import fs from "node:fs/promises";
    import { syncBuiltinESMExports } from "node:module";
    const open = fs.open;
    fs.open = (path, ...args) => {
      if (path !== ${JSON.stringify(second)}) return open(path, ...args);
      process.stdout.write("second inspection is waiting\\n");
      return new Promise(() => {});
    };
    syncBuiltinESMExports();
  `);
  const first = await boot({ preload });
  const id = await thread(first.wire);
  const source = `// @options: {"timeout_ms": 60000}\n` +
    `const prior = await tools.inspect_file({path:'record.txt'});\n` +
    `return [prior, await tools.inspect_file({path:'second.txt'})];`;
  const { submissionId } = await submit(first.wire, id, "!codemode\n" + source, "kill-after-committed-inspection");
  assert.equal((await first.stdout.next()).value, "second inspection is waiting");
  const db = new DatabaseSync(join(storage, "history.sqlite"), { readOnly: true });
  try {
    const task = inspectionTasks(db);
    assert.deepEqual(task.all("record.txt").map(row => row.status), ["terminal"]);
    assert.deepEqual(task.all("second.txt").map(row => row.status), ["running"]);
    const start = db.prepare(`select r.content from documents d join document_revisions r on r.document_id = d.id
      where d.kind = 'pi.codemode.run' and r.kind = 'base'`).get();
    const { deadline, startedAt } = JSON.parse(start.content).start;
    assert.equal(deadline - startedAt, 10_000, "a requested deadline cannot extend the host limit");
    await first.stop("SIGKILL");
  } finally { db.close(); }
  await save(original, "must-not-read-again");
  if (trustChange) await trust.change(cwd, "revoke", AbortSignal.timeout(5000));
  if (trustChange === "regrant") await trust.change(cwd, "grant", AbortSignal.timeout(5000));
  const after = await boot();
  assert.notEqual(after.hello.epoch, first.hello.epoch);
  assert.equal((await settle(after.wire, id, submissionId)).status, "done");
  const entries = await history(after.wire, id);
  assert.equal(entries.filter(e => e.kind === "pi.user").length, 1);
  const results = entries.filter(e => e.kind === "pi.tool-result");
  assert.equal(results.length, 1);
  const result = results[0].messages[0];
  assert.equal(result.isError, !!trustChange, JSON.stringify(result));
  if (trustChange) {
    assert.match(JSON.stringify(result), trustChange === "regrant" ? /Workspace trust or directory changed/ : /not trusted for tool execution/);
    assert.doesNotMatch(JSON.stringify(result), /before-restart-marker|after-replay-marker/);
  } else {
    assert.match(JSON.stringify(result), /before-restart-marker.*after-replay-marker/);
  }
  assert.doesNotMatch(JSON.stringify(result), /must-not-read-again/);
}

test("SIGKILL replay reuses a committed nested inspection instead of reopening its file", { timeout: 20_000 },
  t => codemodeRecovery(t));

test("revoked workspace trust blocks Codemode replay even after execution intent", { timeout: 20_000 },
  t => codemodeRecovery(t, "revoke"));

test("a replacement grant cannot authorize replay of a previously admitted Codemode attempt", { timeout: 20_000 },
  t => codemodeRecovery(t, "regrant"));

test("workspaceCodemode retries lazy worker and WASM loading after a transient read failure", async () => {
  const { workspaceCodemode } = await import("../../dist/backend/src/codemode.js");
  let attempts = 0;
  const fakeAssets = {
    async read() {
      attempts++;
      if (attempts === 1) throw new Error("transient read error");
      // Minimal valid empty WASM module header.
      return Buffer.from([0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00]);
    },
    async readWorkerUrl() {
      return new URL("data:text/javascript;base64,");
    },
  };
  const { sandbox } = workspaceCodemode(fakeAssets);
  // Access the private options via a run attempt or verify via sandbox.execute failure -> retry.
  // First execution fails during wasm load (transient error); second attempt retries fakeAssets.read().
  const first = await sandbox.execute("return 1;", { timeoutMs: 1000 });
  assert.equal(first.ok, false);
  assert.equal(attempts, 1);
  await sandbox.execute("return 1;", { timeoutMs: 1000 });
  assert.equal(attempts, 2);
  await sandbox.close();
});

test("codemode prompt section exposes workspace primitives only when codemode is offered and stays under +150 token budget", async () => {
  const { workspaceCodemode } = await import("../../dist/backend/src/codemode.js");
  const { extension, sandbox } = workspaceCodemode(undefined);
  try {
    const [section] = extension.sections ?? [];
    assert.ok(section, "codemode extension registers a prompt section");
    const [codemodeTool, ...nestedTools] = extension.tools ?? [];
    const active = section.render({ agent: { tools: [codemodeTool], callable: nestedTools, extensions: [extension] } });
    assert.equal(typeof active, "string");
    assert.match(active, /inspect_file/);
    assert.match(active, /list_files/);
    assert.match(active, /grep_files/);
    assert.match(active, /index_file/);
    const toolJson = JSON.stringify({ name: codemodeTool.name, description: codemodeTool.description, parameters: codemodeTool.parameters });
    // Previous codemode tool JSON (562B) + section (227B) = 789B (~198 tok).
    // Keep incremental overhead under +150 tokens (<600 extra bytes, total <= 1389B).
    const totalBytes = Buffer.byteLength(toolJson) + Buffer.byteLength(active);
    assert.ok(totalBytes <= 1389, `codemode prompt overhead exceeded +150 token budget: ${totalBytes} bytes`);
    const inactive = section.render({ agent: { tools: [], callable: nestedTools, extensions: [extension] } });
    assert.equal(inactive, undefined);
  } finally {
    await sandbox.close();
  }
});

test("Codemode collapses list_files, grep_files, index_file (.wasm-pack), and inspect_file into one turn with strict symlink bounds", { timeout: 20_000 }, async t => {
  const { root, cwd, boot, save, settings } = await setup(t);
  await settings(true);
  const outside = join(root, "outside");
  await mkdir(outside);
  await mkdir(join(cwd, "src"));
  await save(join(outside, "secret.ts"), "export const SECRET_NEEDLE = 'do-not-leak';\n");
  await save(join(cwd, "src", "router.ts"), [
    'import { parse } from "./parser";',
    "",
    "export class Router {",
    "  match(path: string): string {",
    "    // NEEDLE_TOKEN inside match",
    "    return parse(path);",
    "  }",
    "}",
  ].join("\n"));
  await save(join(cwd, "src", "parser.py"), "def parse(text: str) -> str:\n    return text.strip()\n");
  await symlink(outside, join(cwd, "src", "linked-outside"));
  await symlink(join(outside, "secret.ts"), join(cwd, "src", "linked-secret.ts"));

  const { wire } = await boot();
  const id = await thread(wire);
  const combined = await script(wire, id, `
    const files = await tools.list_files({ dir: "src" });
    const hits = await tools.grep_files({ pattern: "NEEDLE_TOKEN", dir: "src" });
    const tsIndex = await tools.index_file({ path: "src/router.ts" });
    const pyIndex = await tools.index_file({ path: "src/parser.py" });
    const body = await tools.inspect_file({ path: "src/router.ts" });
    return { files, hits, tsIndex, pyIndex, matchLine: body.split("\\n")[4].trim() };
  `, "multi-primitive-one-turn");
  assert.equal(combined.isError, false, combined.text);
  assert.match(combined.text, /src\/router\.ts/);
  assert.match(combined.text, /src\/parser\.py/);
  assert.doesNotMatch(combined.text, /linked-secret|linked-outside|SECRET_NEEDLE/);
  assert.match(combined.text, /src\/router\.ts:5:.*NEEDLE_TOKEN/);
  assert.match(combined.text, /\[3-8\] export class Router/);
  assert.match(combined.text, /\[1-2\] def parse\(text: str\) -> str/);

  // Traversal and symlink rejection across all new primitives.
  const denied = await script(wire, id, `
    const results = await Promise.allSettled([
      tools.list_files({ dir: "../outside" }),
      tools.list_files({ dir: "src/linked-outside" }),
      tools.grep_files({ pattern: "SECRET_NEEDLE", dir: "../outside" }),
      tools.grep_files({ pattern: "SECRET_NEEDLE", dir: "src/linked-outside" }),
      tools.index_file({ path: "src/linked-secret.ts" }),
      tools.index_file({ path: "../outside/secret.ts" }),
    ]);
    return results.map(r => r.status).join(",");
  `, "search-security-bounds");
  assert.equal(denied.isError, false, denied.text);
  assert.match(denied.text, /rejected,rejected,rejected,rejected,rejected,rejected/);
  assert.doesNotMatch(denied.text, /do-not-leak/);
});
