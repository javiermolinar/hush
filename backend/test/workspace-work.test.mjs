import assert from "node:assert/strict";
import { mkdir, mkdtemp, realpath, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { startBackend } from "../../dist/hush-backend.mjs";
import { WorkspaceTrust, directoryBirth, overlayFsMagic, resolveDirectoryIdentity } from "../../dist/backend/src/workspace-trust.js";
import { dial } from "../../server/test/client.mjs";

const ok = frame => { assert.equal(frame.ok, true, JSON.stringify(frame)); return frame.result; };
const range = { kind: "before", beforeEntryId: null };
const denied = { code: "invalid_request",
  message: "Workspace is not trusted for tool execution. Run 'hush trust grant --cwd PATH' on the backend host." };

async function fixture(t) {
  const home = await realpath(await mkdtemp("/tmp/hush-work-"));
  const cwd = join(home, "workspace"), agentDir = join(home, ".hush"), dataDir = join(agentDir, "runtime");
  const socket = join(dataDir, "hush.sock");
  let app, peer;
  t.after(async () => { peer?.close(); await app?.close(); await rm(home, { recursive: true, force: true }); });
  await mkdir(cwd);
  app = await startBackend({ cwd, agentDir, dataDir, socket, idleMs: 30_000, ephemeral: false, faux: true });
  peer = await dial(socket);
  const hello = ok(await peer.send("hello", { versions: [1], capabilities: { threadDirectory: [2], images: [1], workspaceWorkTrust: [1] } }));
  assert.equal(hello.capabilities.workspaceWorkTrust, 1);
  const trust = new WorkspaceTrust(agentDir);
  const call = async (method, params) => ok(await peer.send(method, params));
  const newThread = async path => (await call("thread.new", { cwd: path })).id;
  const history = async threadId => (await call("history", { threadId, range, limit: 30 })).entries;
  const work = (action, path = cwd) => trust.change(path, action, AbortSignal.timeout(5000));
  const wait = (threadId, submissionId) => call("submission.wait", { threadId, submissionId });
  return { cwd, peer, call, work, newThread, history, wait };
}

test("work admission checks the stored exact cwd and never grants permission on the socket", { timeout: 12_000 }, async t => {
  const { cwd, peer, call, work, newThread, history, wait } = await fixture(t);
  const sub = join(cwd, "child");
  await mkdir(sub);
  await work("grant");
  const threadId = await newThread(sub);
  const input = { threadId, text: "first prompt", requestId: "first", whenBusy: "reject" };
  assert.equal((await peer.send("ext.workspaceTrust.grant", { cwd: sub })).error.code, "unsupported_capability");
  assert.deepEqual((await peer.send("submit", input)).error, denied);
  assert.deepEqual((await peer.send("continue", { threadId })).error, denied);
  assert.deepEqual((await peer.send("ext.images.submit", { ...input, images: [{ mimeType: "image/png", data: "YQ==" }] })).error, denied);
  assert.equal((await peer.send("submission.get", { threadId, requestId: "first" })).error.code, "not_found");
  assert.deepEqual(await history(threadId), []);
  await work("grant", sub);
  const receipt = await call("submit", input);
  assert.equal((await wait(threadId, receipt.submissionId)).status, "done");
  await work("revoke", sub);
  assert.deepEqual(await call("submit", input), receipt, "a receipt lookup must not restart accepted work");
  assert.deepEqual((await peer.send("submit", { ...input, requestId: "another" })).error, denied);
  assert.ok((await history(threadId)).some(e => e.kind === "pi.user"));
});

test("revocation stops both a parked tool and a file read admitted in the queue", { timeout: 12_000 }, async t => {
  const { cwd, call, work, newThread, history, wait } = await fixture(t);
  const marker = "revoked workspace must not read this";
  await writeFile(join(cwd, "workspace-marker.txt"), marker);
  await work("grant");
  const threadId = await newThread(cwd);
  const input = (text, requestId, whenBusy) => call("submit", { threadId, text, requestId, whenBusy });
  const parked = await input("!sleep 1500", "parked", "reject");
  let sleeping = false;
  for (const deadline = Date.now() + 1000; !sleeping && Date.now() < deadline; await delay(15)) {
    const page = await call("ext.threadDirectory.list", { limit: 10 });
    sleeping = page.threads.some(row => row.id === threadId && row.status === "parked");
  }
  assert.ok(sleeping, "fixture should enter a committed tool sleep");
  const queued = await input("!workspace-read", "queued", "followUp");
  await work("revoke");
  await wait(threadId, parked.submissionId);
  await wait(threadId, queued.submissionId);
  const entries = await history(threadId);
  const results = entries.filter(e => e.kind === "pi.tool-result").flatMap(e => e.messages);
  assert.deepEqual(results.map(row => row.name), ["hush_fixture_wait", "read"]);
  for (const result of results) {
    assert.equal(result.isError, true, JSON.stringify(result));
    assert.match(JSON.stringify(result), /not trusted for tool execution/);
  }
  assert.doesNotMatch(JSON.stringify(entries), new RegExp(marker));
});

test("Linux OverlayFS copy-up birth-time changes preserve identity without weakening non-OverlayFS or swap checks", async () => {
  const dirStat = (dev, ino, birthtimeNs, isDir = true) => ({
    dev, ino, birthtimeNs, isDirectory: () => isDir,
  });
  const canonical = Buffer.from("/app");
  const realpathOp = async () => canonical;
  // An execute-only directory can't be opened, so the probe falls back to bracketed lstat and statfs.
  const executeOnly = async () => { throw Object.assign(new Error("EACCES"), { code: "EACCES" }); };

  assert.equal(directoryBirth(123n, overlayFsMagic), 0n);
  assert.equal(directoryBirth(123n, 0xef53n), 123n);

  // Simulated OverlayFS copy-up: lowerdir birthtime -> upperdir birthtime with constant dev/ino.
  const before = await resolveDirectoryIdentity("/app", {
    realpath: realpathOp,
    open: executeOnly,
    lstat: async () => dirStat(51n, 59137068n, 1000n),
    statfs: async () => ({ type: overlayFsMagic }),
    platform: "linux",
  });
  const after = await resolveDirectoryIdentity("/app", {
    realpath: realpathOp,
    open: executeOnly,
    lstat: async () => dirStat(51n, 59137068n, 2000n),
    statfs: async () => ({ type: overlayFsMagic }),
    platform: "linux",
  });
  assert.deepEqual(before, { path: "/app", device: 51n, inode: 59137068n, birth: 0n });
  assert.deepEqual(after, before);

  // Replaced directory on OverlayFS (new inode) still produces a distinct identity.
  const replaced = await resolveDirectoryIdentity("/app", {
    realpath: realpathOp,
    open: executeOnly,
    lstat: async () => dirStat(51n, 59137069n, 3000n),
    statfs: async () => ({ type: overlayFsMagic }),
    platform: "linux",
  });
  assert.notEqual(replaced.inode, before.inode);

  // Concurrent swap between initial lstat and statfs (fallback path) is rejected:
  // inode change, device change, symlink/non-directory replacement, and statfs errors.
  let calls = 0;
  await assert.rejects(resolveDirectoryIdentity("/app", {
    realpath: realpathOp,
    open: executeOnly,
    lstat: async () => (++calls === 1 ? dirStat(51n, 59137068n, 1000n) : dirStat(51n, 59137069n, 2000n)),
    statfs: async () => ({ type: overlayFsMagic }),
    platform: "linux",
  }), /Invalid workspace on the backend host\./);

  calls = 0;
  await assert.rejects(resolveDirectoryIdentity("/app", {
    realpath: realpathOp,
    open: executeOnly,
    lstat: async () => (++calls === 1 ? dirStat(51n, 59137068n, 1000n) : dirStat(52n, 59137068n, 2000n)),
    statfs: async () => ({ type: overlayFsMagic }),
    platform: "linux",
  }), /Invalid workspace on the backend host\./);

  calls = 0;
  await assert.rejects(resolveDirectoryIdentity("/app", {
    realpath: realpathOp,
    open: executeOnly,
    lstat: async () => (++calls === 1 ? dirStat(51n, 59137068n, 1000n) : dirStat(51n, 59137068n, 1000n, false)),
    statfs: async () => ({ type: overlayFsMagic }),
    platform: "linux",
  }), /Invalid workspace on the backend host\./);

  await assert.rejects(resolveDirectoryIdentity("/app", {
    realpath: realpathOp,
    open: executeOnly,
    lstat: async () => dirStat(51n, 59137068n, 1000n),
    statfs: async () => { throw Object.assign(new Error("ENOSYS"), { code: "ENOSYS" }); },
    platform: "linux",
  }), /Invalid workspace on the backend host\./);

  // Pinned descriptor path on Linux inspects /proc/self/fd/<fd> directly and closes the handle.
  let closed = false, statfsTarget = "";
  const pinned = await resolveDirectoryIdentity("/app", {
    realpath: realpathOp,
    lstat: async () => dirStat(51n, 59137068n, 1000n),
    open: async () => ({ fd: 42, stat: async () => dirStat(51n, 59137068n, 1500n), close: async () => { closed = true; } }),
    statfs: async target => { statfsTarget = String(target); return { type: overlayFsMagic }; },
    platform: "linux",
  });
  assert.equal(closed, true);
  assert.equal(statfsTarget, "/proc/self/fd/42");
  assert.deepEqual(pinned, { path: "/app", device: 51n, inode: 59137068n, birth: 0n });

  // Standard Linux filesystems and macOS keep birthtimeNs pinning intact.
  const ext4Before = await resolveDirectoryIdentity("/app", {
    realpath: realpathOp,
    open: executeOnly,
    lstat: async () => dirStat(20n, 42n, 1000n),
    statfs: async () => ({ type: 0xef53n }),
    platform: "linux",
  });
  const ext4After = await resolveDirectoryIdentity("/app", {
    realpath: realpathOp,
    open: executeOnly,
    lstat: async () => dirStat(20n, 42n, 2000n),
    statfs: async () => ({ type: 0xef53n }),
    platform: "linux",
  });
  assert.equal(ext4Before.birth, 1000n);
  assert.notEqual(ext4Before.birth, ext4After.birth);

  let darwinStatfsCalled = false;
  const darwinId = await resolveDirectoryIdentity("/app", {
    realpath: realpathOp,
    lstat: async () => dirStat(1n, 7n, 999n),
    statfs: async () => { darwinStatfsCalled = true; return { type: overlayFsMagic }; },
    platform: "darwin",
  });
  assert.equal(darwinStatfsCalled, false);
  assert.equal(darwinId.birth, 999n);
});

test("replacing a trusted directory on disk invalidates its grant", async t => {
  const home = await realpath(await mkdtemp("/tmp/hush-swap-"));
  t.after(() => rm(home, { recursive: true, force: true }));
  const cwd = join(home, "workspace"), agentDir = join(home, ".hush");
  await mkdir(cwd);
  const trust = new WorkspaceTrust(agentDir);
  await trust.change(cwd, "grant", AbortSignal.timeout(5000));
  assert.equal((await trust.review(cwd, AbortSignal.timeout(5000))).trusted, true);
  await rm(cwd, { recursive: true });
  await mkdir(cwd);
  assert.equal((await trust.review(cwd, AbortSignal.timeout(5000))).trusted, false);
  await assert.rejects(trust.require(cwd, AbortSignal.timeout(5000)), /not trusted for tool execution/);
});

test("legacy root workspace-work-v1 migrates atomically into state/", async t => {
  const home = await realpath(await mkdtemp("/tmp/hush-migrate-trust-"));
  t.after(() => rm(home, { recursive: true, force: true }));
  const cwd = join(home, "workspace"), agentDir = join(home, ".hush");
  await mkdir(cwd);
  const trust = new WorkspaceTrust(agentDir);
  await trust.change(cwd, "grant", AbortSignal.timeout(5000));
  const stateGrantDir = join(agentDir, "state", "workspace-work-v1");
  const legacyGrantDir = join(agentDir, "workspace-work-v1");
  const { rename, lstat } = await import("node:fs/promises");
  await rename(stateGrantDir, legacyGrantDir);
  await rm(join(agentDir, "state"), { recursive: true, force: true });
  // Reading from legacy layout migrates it into state/ without losing trust.
  assert.equal((await trust.review(cwd, AbortSignal.timeout(5000))).trusted, true);
  assert.equal((await lstat(stateGrantDir)).isDirectory(), true);
  await assert.rejects(lstat(legacyGrantDir), { code: "ENOENT" });
});

test("unsafe non-directory state path fails closed with storage error across work and home", async t => {
  const home = await realpath(await mkdtemp("/tmp/hush-bad-state-"));
  t.after(() => rm(home, { recursive: true, force: true }));
  const cwd = join(home, "workspace"), agentDir = join(home, ".hush");
  await mkdir(cwd);
  await mkdir(agentDir, { mode: 0o700 });
  await mkdir(join(agentDir, "workspace-work-v1"), { mode: 0o700 });
  await mkdir(join(agentDir, "workspace-browse-v1"), { mode: 0o700 });
  await writeFile(join(agentDir, "state"), "not a directory\n", { mode: 0o600 });
  const trust = new WorkspaceTrust(agentDir);
  await assert.rejects(trust.review(cwd, AbortSignal.timeout(5000)), {
    code: "invalid_request", message: /trust storage is unavailable or unsafe/,
  });
  await assert.rejects(trust.homeBinding(AbortSignal.timeout(5000)), {
    code: "invalid_request", message: /trust storage is unavailable or unsafe/,
  });
});
