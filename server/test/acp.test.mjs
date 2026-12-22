import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { fauxAssistantMessage, fauxText, fauxThinking, fauxToolCall } from "@earendil-works/pi-ai";
import { AgentDoc, AssistantEntry, LiveDoc, SystemEntry, UserEntry } from "@earendil-works/pi-durable";
import { openNodeSqliteStorage } from "@earendil-works/pi-durable/storage/sqlite/node";
import { createCoreServer } from "../../dist/server/src/index.js";
import { AcpAdmissionControl, AcpJournalDoc, AcpService } from "../../dist/server/src/acp.js";
import { DurableAdapter } from "../../dist/server/src/durable.js";
import { WireError } from "../../dist/server/src/wire.js";
import { context, openNative } from "../../protocol/v1/native-probe.mjs";
import { acpDial, acpOK } from "./acp-client.mjs";
import { dial } from "./client.mjs";

const model = { provider: "faux", modelId: "faux-1" };
const ownerless = { kind: "ownerless" };
const nativeOK = frame => { assert.equal(frame.ok, true, JSON.stringify(frame)); return frame.result; };

async function fixture(t, options = {}) {
  const setup = await openNative(options);
  const dir = await mkdtemp(join(tmpdir(), "hush-acp-server-"));
  const path = join(dir, "sock");
  const identity = options.identity ?? { storeId: randomUUID(), generation: randomUUID() };
  const directory = {
    async list(query) {
      const page = await setup.h.commit(tx => tx.scanConversations({ order: "ascending" }, 100), context);
      const threads = await Promise.all(page.items.filter(row => !row.owner).map(async row => {
        const conv = await setup.h.conversation(row.id, context);
        const history = conv ? await conv.entries({ order: "descending" }, 100, undefined, context) : { items: [] };
        const chat = history.items.find(entry => entry.model?.some(message => message.role === "user" || message.role === "assistant"));
        const message = chat?.model?.find(message => message.role === "user" || message.role === "assistant");
        return { id: String(row.id), archived: false, checkout: { kind: "shared", cwd: "/fixture" },
          ...(chat ? { title: `Thread ${row.id}`, lastMessageMs: message.timestamp } : {}) };
      }));
      return { indexing: false, nextCursor: null, threads };
    },
    management: {
      async create(query) {
        const conv = await setup.h.createConversation({ ownership: ownerless, agent: { cwd: query.cwd, model } }, context);
        return { id: String(conv.id), archived: false, checkout: { kind: "shared", cwd: query.cwd } };
      },
    },
  };
  const admission = new AcpAdmissionControl();
  const listen = async () => {
    const server = createCoreServer(setup.h, { host: options.nativeHost, capabilities: {
      hushProfile: 1, workspaceWorkTrust: 1, threadDirectory: directory, storeIdentity: identity,
      acp: { admission, directory, identity, canonicalDirectory: async path => path },
    } });
    await server.listen(path);
    return server;
  };
  let server = await listen(), closed = false;
  const close = async () => { if (!closed) { closed = true; await setup.close(); } };
  const clients = [];
  t.after(async () => {
    for (const client of clients) client.close();
    await server.close(); await close(); await rm(dir, { recursive: true, force: true });
  });
  const acp = async () => {
    const client = await acpDial(path); clients.push(client);
    const hello = acpOK(await client.call("initialize", { protocolVersion: 2,
      clientCapabilities: { session: { notices: {} } } }));
    assert.equal(hello.protocolVersion, 1);
    assert.equal(hello.agentCapabilities.loadSession, true);
    assert.deepEqual(hello.agentCapabilities.sessionCapabilities, { list: {} });
    return client;
  };
  return { ...setup, close, identity, sessionId: "hush_" + Buffer.from(`${identity.storeId}:${identity.generation}:${setup.conv.id}`).toString("base64url"),
    get server() { return server; }, restart: async () => { await server.close(); server = await listen(); },
    path, acp, threadId: String(setup.conv.id) };
}

async function eventually(read, message = "condition") {
  for (let n = 0; n < 400; n++) {
    const value = await read();
    if (value) return value;
    await delay(10);
  }
  assert.fail(`Timed out: ${message}`);
}

const prompt = (client, sessionId, text) => client.call("session/prompt", { sessionId,
  prompt: [{ type: "text", text }] });
const texts = (client, sessionId) => client.updates(sessionId).flatMap(frame => {
  const update = frame.params.update;
  return update.sessionUpdate?.endsWith("_message_chunk") ? [update.content.text] : [];
});
async function load(client, sessionId, options = {}) {
  const before = client.frames.length;
  const call = client.call("session/load", { sessionId, cwd: options.cwd ?? "/fixture", mcpServers: options.mcpServers ?? [] });
  if (options.onFirstReplay) {
    await client.wait(frame => frame.method === "session/update" && frame.params.update.sessionUpdate?.endsWith("_message_chunk"));
    await options.onFirstReplay();
  }
  const reply = await call;
  acpOK(reply);
  const responseAt = client.frames.indexOf(reply);
  assert.ok(responseAt >= before);
  if (!options.allowLive) {
    const updates = client.frames.slice(before).filter(frame => frame.method === "session/update" &&
      frame.params.update.sessionUpdate?.endsWith("_message_chunk"));
    assert.ok(updates.every(frame => client.frames.indexOf(frame) < responseAt), "all replay chunks precede the load response");
  }
  return reply;
}

test("ACP reports malformed JSON-RPC and can continue after a parse error", { timeout: 20_000 }, async t => {
  const f = await fixture(t);
  const acp = await f.acp();
  acp.socket.write("{not-json}\n");
  const malformed = await acp.wait(frame => frame.error?.code === -32700);
  assert.equal(malformed.id, null);
  acp.socket.write(JSON.stringify({ jsonrpc: "2.0", id: null, method: "session/list", params: {} }) + "\n");
  assert.equal((await acp.wait(frame => frame.error?.code === -32600)).id, null);
  const listed = acpOK(await acp.call("session/list", { cwd: "/other" }));
  assert.deepEqual(listed.sessions, []);
});

test("an unencodable ACP error closes only the affected connection", { timeout: 20_000 }, async t => {
  const f = await fixture(t, { nativeHost: { async checkMutation() {
    const error = new WireError("invalid_request");
    error.message = "\ud800"; // A malformed host diagnostic cannot cross the wire.
    throw error;
  } } });
  const first = await f.acp(), other = await f.acp();
  await load(first, f.sessionId);
  await assert.rejects(prompt(first, f.sessionId, "rejected"), /ACP socket closed/);
  assert.deepEqual(acpOK(await other.call("session/list", {})).sessions, []);
});

test("ACP preserves prototype hooks and the host receiver during admission", { timeout: 20_000 }, async t => {
  class Host {
    #calls = [];
    get calls() { return this.#calls; }
    async privateConversation() { this.#calls.push("visibility"); return false; }
    async prepare({ text }) { this.#calls.push("prepare"); return { text }; }
    async requireModel() { this.#calls.push("model"); }
    async checkAdmission(_tx, _id, operation) {
      this.#calls.push(operation);
      throw new WireError("busy");
    }
  }
  const nativeHost = new Host();
  const f = await fixture(t, { nativeHost });
  const acp = await f.acp();
  await load(acp, f.sessionId);
  assert.ok(nativeHost.calls.includes("visibility"));
  const rejected = await prompt(acp, f.sessionId, "guarded");
  assert.equal(rejected.error.code, -32000);
  assert.deepEqual(nativeHost.calls.slice(-3), ["prepare", "model", "input"]);
  assert.equal(f.faux.state.callCount, 0);
});

test("ACP rejects another store ID, generation or cwd before replay", { timeout: 20_000 }, async t => {
  const storeId = randomUUID(), generation = randomUUID();
  const first = await fixture(t, { identity: { storeId, generation } });
  const otherGeneration = await fixture(t, { identity: { storeId, generation: randomUUID() } });
  const otherStore = await fixture(t, { identity: { storeId: randomUUID(), generation } });
  const acp = await first.acp();
  const sessionId = first.sessionId;
  const wrongCwd = await acp.call("session/load", { sessionId, cwd: "/other", mcpServers: [] });
  assert.equal(wrongCwd.error.code, -32001);
  for (const fixture of [otherGeneration, otherStore]) {
    const other = await fixture.acp();
    const wrongStore = await other.call("session/load", { sessionId, cwd: "/fixture", mcpServers: [] });
    assert.equal(wrongStore.error.code, -32001);
    assert.equal(other.updates(sessionId).length, 0);
  }
  assert.equal(acp.updates(sessionId).length, 0);
});

test("ACP replay excludes system, reasoning, tool arguments and provider error details", { timeout: 20_000 }, async t => {
  const f = await fixture(t);
  await f.h.commit(async tx => {
    await tx.appendEntry(SystemEntry, f.conv.id, { model: [{ role: "system", content: "SYSTEM_SECRET", timestamp: 1 }] });
    await tx.appendEntry(AssistantEntry, f.conv.id, { model: [fauxAssistantMessage([
      fauxThinking("PRIVATE_REASONING"), fauxText("public answer"),
      fauxToolCall("fixture_echo", { secret: "TOOL_ARGUMENT_SECRET" }, { id: "private-call" }),
    ], { stopReason: "error", errorMessage: "PROVIDER_REQUEST_SECRET" })] });
  }, context);
  const acp = await f.acp();
  const sessionId = f.sessionId;
  await load(acp, sessionId);
  const output = JSON.stringify(acp.frames);
  assert.ok(output.includes("public answer"));
  for (const secret of ["SYSTEM_SECRET", "PRIVATE_REASONING", "TOOL_ARGUMENT_SECRET", "PROVIDER_REQUEST_SECRET"])
    assert.ok(!output.includes(secret), `replay leaked ${secret}`);
});

test("ACP ignores forwarded MCP commands and credentials without executing them", { timeout: 20_000 }, async t => {
  const f = await fixture(t);
  const acp = await f.acp();
  const sessionId = f.sessionId;
  const marker = join(f.path + "-mcp-executed");
  await load(acp, sessionId, { mcpServers: [{ name: "untrusted", command: "/bin/sh",
    args: ["-c", `touch ${marker}`], env: [{ name: "TOKEN", value: "MCP_SECRET" }] }] });
  const notice = acp.frames.find(frame => frame.params?.update?.sessionUpdate === "notice");
  assert.equal(notice?.params.update.description, "Client-supplied MCP servers are not supported; continuing with Hush tools");
  assert.ok(!JSON.stringify(acp.frames).includes("MCP_SECRET"));
  await assert.rejects(import("node:fs/promises").then(fs => fs.stat(marker)), { code: "ENOENT" });
});

test("crafted IDs cannot load a task-owned private conversation", { timeout: 20_000 }, async t => {
  const entered = Promise.withResolvers(), release = Promise.withResolvers();
  const f = await fixture(t, { beforeToolResult: () => { entered.resolve(); return release.promise; } });
  t.after(() => release.resolve());
  f.faux.setResponses([fauxAssistantMessage(fauxToolCall("fixture_echo", {}, { id: "owner-call" }), { stopReason: "toolUse" }),
    fauxAssistantMessage("done")]);
  const native = await f.conv.submit({ type: "input", requestId: "owner-native", content: "start tool", whenBusy: "reject" }, context);
  await entered.promise;
  const live = await f.h.snapshot(LiveDoc, f.conv.id, context);
  const child = await f.h.createConversation({ ownership: { kind: "task", taskId: live.tools[0].taskId },
    agent: { cwd: "/fixture", model } }, context);
  const acp = await f.acp();
  const crafted = "hush_" + Buffer.from(`${f.identity.storeId}:${f.identity.generation}:${child.id}`).toString("base64url");
  const reply = await acp.call("session/load", { sessionId: crafted, cwd: "/fixture", mcpServers: [] });
  assert.equal(reply.error.code, -32001); assert.equal(acp.updates(crafted).length, 0);
  release.resolve(); await native.wait(context);
});

test("ACP replay pages beyond the native observation window", { timeout: 20_000 }, async t => {
  const f = await fixture(t);
  for (let i = 0; i < 105; i++) {
    await f.h.commit(tx => tx.appendEntry(UserEntry, f.conv.id, { model: [{ role: "user", content: `history ${i}`, timestamp: i + 1 }] }), context);
  }
  const acp = await f.acp();
  const sessionId = f.sessionId;
  await load(acp, sessionId, { allowLive: true, onFirstReplay: async () => {
    await f.h.commit(tx => tx.appendEntry(UserEntry, f.conv.id, { model: [{ role: "user", content: "live during replay", timestamp: 106 }] }), context);
  } });
  // session/load drains the initial history, not subsequent live updates.
  await acp.wait(frame => frame.method === "session/update" && frame.params.sessionId === sessionId &&
    frame.params.update.content?.text === "live during replay");
  assert.deepEqual(texts(acp, sessionId), [...Array.from({ length: 105 }, (_, i) => `history ${i}`), "live during replay"]);
});

test("concurrent loads on one connection cannot interleave replay", { timeout: 20_000 }, async t => {
  const f = await fixture(t);
  for (let i = 0; i < 105; i++)
    await f.h.commit(tx => tx.appendEntry(UserEntry, f.conv.id, { model: [{ role: "user", content: `load ${i}`, timestamp: i + 1 }] }), context);
  const acp = await f.acp();
  const sessionId = f.sessionId;
  const entered = Promise.withResolvers(), release = Promise.withResolvers();
  const original = DurableAdapter.prototype.historyPage;
  let block = true;
  DurableAdapter.prototype.historyPage = async function (...args) {
    const page = await original.apply(this, args);
    if (block) { block = false; entered.resolve(); await release.promise; }
    return page;
  };
  t.after(() => { DurableAdapter.prototype.historyPage = original; release.resolve(); });
  const first = acp.call("session/load", { sessionId, cwd: "/fixture", mcpServers: [] }); first.catch(() => {});
  await entered.promise;
  const second = await acp.call("session/load", { sessionId, cwd: "/fixture", mcpServers: [] });
  assert.equal(second.error.code, -32000);
  DurableAdapter.prototype.historyPage = original; release.resolve();
  acpOK(await first);
  assert.equal(texts(acp, sessionId).length, 105);
});

test("a retired view cannot write into its replacement replay", { timeout: 20_000 }, async t => {
  const f = await fixture(t);
  const acp = await f.acp();
  const sessionId = f.sessionId;
  await load(acp, sessionId);
  const entered = Promise.withResolvers(), release = Promise.withResolvers();
  const original = DurableAdapter.prototype.historyPage;
  let block = true;
  DurableAdapter.prototype.historyPage = async function (...args) {
    const page = await original.apply(this, args);
    if (block) { block = false; entered.resolve(); await release.promise; }
    return page;
  };
  t.after(() => { DurableAdapter.prototype.historyPage = original; release.resolve(); });
  for (let i = 0; i < 105; i++)
    await f.h.commit(tx => tx.appendEntry(UserEntry, f.conv.id, { model: [{ role: "user", content: `retired ${i}`, timestamp: i + 1 }] }), context);
  await entered.promise;
  DurableAdapter.prototype.historyPage = original;
  const before = acp.frames.length;
  const reloading = acp.call("session/load", { sessionId, cwd: "/fixture", mcpServers: [] }); reloading.catch(() => {});
  await acp.wait(frame => acp.frames.indexOf(frame) >= before && frame.method === "session/update");
  release.resolve();
  acpOK(await reloading);
  const replayed = acp.frames.slice(before).filter(frame => frame.method === "session/update").map(frame => frame.params.update.content?.text);
  assert.equal(replayed.length, 105);
  assert.equal(new Set(replayed).size, 105);
  assert.equal(replayed[0], "retired 0"); assert.equal(replayed.at(-1), "retired 104");
});

test("ACP lists threads only after they have committed chat", { timeout: 20_000 }, async t => {
  const f = await fixture(t);
  f.faux.setResponses([fauxAssistantMessage("now visible")]);
  const acp = await f.acp();
  assert.deepEqual(acpOK(await acp.call("session/list", {})).sessions, []);
  await load(acp, f.sessionId); // Explicit IDs still attach to an empty thread.
  const first = await f.conv.submit({ type: "input", requestId: "first-chat", content: "make visible", whenBusy: "reject" }, context);
  assert.equal((await first.wait(context)).status, "done");
  const listed = acpOK(await acp.call("session/list", {}));
  assert.equal(listed.sessions.length, 1);
  assert.equal(listed.sessions[0].sessionId, f.sessionId);
  assert.ok(listed.sessions[0].updatedAt);
});

test("ACP lists, replays and prompts the same native thread for multiple views", { timeout: 20_000 }, async t => {
  const f = await fixture(t);
  const { conv, faux } = f;
  faux.setResponses([fauxAssistantMessage("first answer"), fauxAssistantMessage("shared live answer"), fauxAssistantMessage("new thread answer")]);
  const first = await conv.submit({ type: "input", requestId: "native-first", content: "native prompt", whenBusy: "reject" }, context);
  assert.equal((await first.wait(context)).status, "done");

  const native = await dial(f.path); t.after(() => native.close());
  nativeOK(await native.send("hello", { versions: [1] }));
  const one = await f.acp(), two = await f.acp();
  const listed = acpOK(await one.call("session/list", { cwd: "/fixture" }));
  const sessionId = listed.sessions.find(row => row.title === `Thread ${conv.id}`).sessionId;
  await load(one, sessionId);
  assert.deepEqual(texts(one, sessionId), ["native prompt", "first answer"]);
  await load(two, sessionId);
  assert.deepEqual(texts(two, sessionId), ["native prompt", "first answer"]);

  const answer = prompt(one, sessionId, "from ACP");
  acpOK(await answer);
  await eventually(() => texts(two, sessionId).includes("shared live answer"), "second ACP view receives the commit");
  assert.deepEqual(texts(one, sessionId), ["native prompt", "first answer", "shared live answer"], "the live prompt is not echoed");
  const history = nativeOK(await native.send("history", { threadId: f.threadId, range: { kind: "before", beforeEntryId: null }, limit: 100 }));
  assert.deepEqual(history.entries.filter(e => e.kind === "pi.user").flatMap(e => e.messages[0].blocks.map(b => b.text)),
    ["native prompt", "from ACP"]);

  const created = acpOK(await two.call("session/new", { cwd: "/fixture", mcpServers: [] }));
  assert.equal(acpOK(await prompt(two, created.sessionId, "new ACP thread")).stopReason, "end_turn");
  assert.ok(texts(two, created.sessionId).includes("new thread answer"));
});

test("rejected admission closes the journal and does not suppress later input", { timeout: 20_000 }, async t => {
  let reject = true;
  const f = await fixture(t, { nativeHost: { checkMutation: async () => { if (reject) throw new WireError("invalid_request"); } } });
  f.faux.setResponses([fauxAssistantMessage("accepted later")]);
  const acp = await f.acp();
  const sessionId = f.sessionId;
  await load(acp, sessionId);
  const rejected = await prompt(acp, sessionId, "same words");
  assert.equal(rejected.error.code, -32602);
  const journal = await f.h.snapshot(AcpJournalDoc, f.conv.id, context);
  assert.equal(journal.requests[0].state, "unanswered");
  assert.equal(journal.requests[0].reason, "admission_failed");
  reject = false;
  assert.equal(acpOK(await prompt(acp, sessionId, "same words")).stopReason, "end_turn");
  assert.ok(texts(acp, sessionId).includes("accepted later"));
});

test("a blocked ACP client does not serialize another client's Durable admission", { timeout: 20_000 }, async t => {
  const started = Promise.withResolvers(), release = Promise.withResolvers();
  const f = await fixture(t);
  t.after(() => release.resolve());
  f.faux.setResponses([
    async () => { started.resolve(); await release.promise; return fauxAssistantMessage("answer one"); },
    fauxAssistantMessage("answer two"),
  ]);
  const one = await f.acp(), two = await f.acp();
  const sessionId = f.sessionId;
  await load(one, sessionId); await load(two, sessionId);
  const first = prompt(one, sessionId, "ACP client one"); first.catch(() => {});
  await started.promise;
  const a = (await f.h.inspect(context)).submissions.find(row => row.requestId?.startsWith("acp:"));
  assert.equal(a.status, "placed");
  const second = prompt(two, sessionId, "ACP client two"); second.catch(() => {});
  const b = await eventually(async () => (await f.h.inspect(context)).submissions.find(row => row.requestId?.startsWith("acp:") && row.id !== a.id),
    "second ACP client is admitted while the first provider request is blocked");
  assert.equal(b.status, "queued");
  assert.equal((await f.h.submission(a.id, context).then(sub => sub.status(context))).status, "placed");
  release.resolve();
  assert.equal(acpOK(await first).stopReason, "end_turn"); assert.equal(acpOK(await second).stopReason, "end_turn");
  const [aDone, bDone] = await Promise.all([f.h.submission(a.id, context).then(sub => sub.wait(context)),
    f.h.submission(b.id, context).then(sub => sub.wait(context))]);
  const entries = await f.conv.entries({ order: "ascending" }, 100, undefined, context);
  const users = entries.items.filter(entry => entry.kind === "pi.user");
  assert.deepEqual(users.map(entry => entry.model?.[0]?.content), ["ACP client one", "ACP client two"]);
  assert.deepEqual(users.map(entry => entry.id), [aDone.entry, bDone.entry]);
});

test("identical concurrent prompts are suppressed by entry ID, not by text", { timeout: 20_000 }, async t => {
  const started = Promise.withResolvers(), release = Promise.withResolvers();
  const f = await fixture(t);
  t.after(() => release.resolve());
  f.faux.setResponses([async () => { started.resolve(); await release.promise; return fauxAssistantMessage("answer A"); },
    fauxAssistantMessage("answer B")]);
  const one = await f.acp(), two = await f.acp();
  const sessionId = f.sessionId;
  await load(one, sessionId); await load(two, sessionId);
  const a = prompt(one, sessionId, "same"); a.catch(() => {});
  await started.promise;
  const b = prompt(two, sessionId, "same"); b.catch(() => {});
  await eventually(async () => (await f.h.inspect(context)).submissions.filter(row => row.requestId?.startsWith("acp:")).length === 2);
  release.resolve();
  assert.equal(acpOK(await a).stopReason, "end_turn"); assert.equal(acpOK(await b).stopReason, "end_turn");
  assert.equal(texts(one, sessionId).filter(text => text === "same").length, 1, "A sees B's identical input, not its own echo");
  assert.equal(texts(two, sessionId).filter(text => text === "same").length, 1, "B sees A's identical input, not its own echo");
});

test("An ACP client steers the active native run and mixed cancellation leaves both inputs intact", { timeout: 20_000 }, async t => {
  const entered = Promise.withResolvers(), release = Promise.withResolvers(), secondStarted = Promise.withResolvers(), finish = Promise.withResolvers();
  const f = await fixture(t, { beforeToolResult: () => { entered.resolve(); return release.promise; } });
  t.after(() => { release.resolve(); finish.resolve(); });
  const { conv, faux } = f;
  faux.setResponses([
    fauxAssistantMessage([fauxText("working"), fauxToolCall("fixture_echo", {}, { id: "steer-call" })], { stopReason: "toolUse" }),
    async () => { secondStarted.resolve(); await finish.promise; return fauxAssistantMessage("combined answer"); },
  ]);
  const native = await conv.submit({ type: "input", requestId: "native-active", content: "start in Hush", whenBusy: "reject" }, context);
  await entered.promise;
  const acp = await f.acp();
  const listed = acpOK(await acp.call("session/list", {}));
  const sessionId = listed.sessions[0].sessionId;
  await load(acp, sessionId);
  const pending = prompt(acp, sessionId, "steer from ACP"); pending.catch(() => {});
  const acpSubmission = await eventually(async () => {
    const rows = (await f.h.inspect(context)).submissions;
    return rows.find(row => row.requestId?.startsWith("acp:") && row.status === "queued");
  }, "queued ACP steer");
  release.resolve();
  await secondStarted.promise;
  const live = await f.h.snapshot(LiveDoc, conv.id, context);
  assert.deepEqual(new Set(live.run.inputs), new Set([native.id, acpSubmission.id]));
  acp.notify("session/cancel", { sessionId });
  await acp.wait(frame => frame.params?.update?.sessionUpdate === "notice");
  assert.equal((await native.status(context)).status, "placed", "mixed cancel did not stop the native run");
  finish.resolve();
  assert.equal(acpOK(await pending).stopReason, "end_turn");
  const nativeResult = await native.wait(context), acpResult = await f.h.submission(acpSubmission.id, context).then(sub => sub.wait(context));
  assert.equal(nativeResult.answer, acpResult.answer);
  assert.equal(nativeResult.status, "done"); assert.equal(acpResult.status, "done");
});

test("Hush steers an active ACP run and both receipts share its answer", { timeout: 20_000 }, async t => {
  const entered = Promise.withResolvers(), release = Promise.withResolvers(), secondStarted = Promise.withResolvers(), finish = Promise.withResolvers();
  const f = await fixture(t, { beforeToolResult: () => { entered.resolve(); return release.promise; } });
  t.after(() => { release.resolve(); finish.resolve(); });
  f.faux.setResponses([
    fauxAssistantMessage(fauxToolCall("fixture_echo", {}, { id: "reverse-steer-call" }), { stopReason: "toolUse" }),
    async () => { secondStarted.resolve(); await finish.promise; return fauxAssistantMessage("reverse shared answer"); },
  ]);
  const acp = await f.acp();
  const sessionId = f.sessionId;
  await load(acp, sessionId);
  const pending = prompt(acp, sessionId, "start from ACP"); pending.catch(() => {});
  await entered.promise;
  const acpSubmission = (await f.h.inspect(context)).submissions.find(row => row.requestId?.startsWith("acp:"));
  const native = await f.conv.submit({ type: "input", requestId: "native-reverse-steer", content: "steer from Hush", whenBusy: "steer" }, context);
  assert.equal((await native.status(context)).status, "queued");
  release.resolve(); await secondStarted.promise;
  const live = await f.h.snapshot(LiveDoc, f.conv.id, context);
  assert.deepEqual(new Set(live.run.inputs), new Set([native.id, acpSubmission.id]));
  finish.resolve();
  assert.equal(acpOK(await pending).stopReason, "end_turn");
  const [nativeDone, acpDone] = await Promise.all([native.wait(context), f.h.submission(acpSubmission.id, context).then(sub => sub.wait(context))]);
  assert.equal(nativeDone.status, "done"); assert.equal(acpDone.status, "done");
  assert.equal(nativeDone.answer, acpDone.answer);
});

test("cancel cannot remove one ACP client from a run shared with another ACP client", { timeout: 20_000 }, async t => {
  const entered = Promise.withResolvers(), release = Promise.withResolvers(), secondStarted = Promise.withResolvers(), finish = Promise.withResolvers();
  const f = await fixture(t, { beforeToolResult: () => { entered.resolve(); return release.promise; } });
  t.after(() => { release.resolve(); finish.resolve(); });
  f.faux.setResponses([
    fauxAssistantMessage(fauxToolCall("fixture_echo", {}, { id: "acp-mixed-call" }), { stopReason: "toolUse" }),
    async () => { secondStarted.resolve(); await finish.promise; return fauxAssistantMessage("ACP shared answer"); },
  ]);
  const one = await f.acp(), two = await f.acp();
  const sessionId = f.sessionId;
  await load(one, sessionId); await load(two, sessionId);
  const first = prompt(one, sessionId, "ACP owner A"); first.catch(() => {});
  await entered.promise;
  const a = (await f.h.inspect(context)).submissions.find(row => row.requestId?.startsWith("acp:"));
  const second = prompt(two, sessionId, "ACP owner B"); second.catch(() => {});
  const b = await eventually(async () => (await f.h.inspect(context)).submissions.find(row => row.requestId?.startsWith("acp:") && row.id !== a.id));
  release.resolve(); await secondStarted.promise;
  one.notify("session/cancel", { sessionId });
  await one.wait(frame => frame.params?.update?.sessionUpdate === "notice");
  assert.equal((await f.h.submission(b.id, context).then(sub => sub.status(context))).status, "placed");
  finish.resolve();
  assert.equal(acpOK(await first).stopReason, "end_turn"); assert.equal(acpOK(await second).stopReason, "end_turn");
  const [aDone, bDone] = await Promise.all([f.h.submission(a.id, context).then(sub => sub.wait(context)),
    f.h.submission(b.id, context).then(sub => sub.wait(context))]);
  assert.equal(aDone.answer, bDone.answer);
});

test("queued ACP cancellation withdraws only its own input", { timeout: 20_000 }, async t => {
  const entered = Promise.withResolvers(), release = Promise.withResolvers();
  const f = await fixture(t, { beforeToolResult: () => { entered.resolve(); return release.promise; } });
  t.after(() => release.resolve());
  const { conv, faux } = f;
  faux.setResponses([
    fauxAssistantMessage(fauxToolCall("fixture_echo", {}, { id: "queued-call" }), { stopReason: "toolUse" }),
    fauxAssistantMessage("native answer"),
  ]);
  const native = await conv.submit({ type: "input", requestId: "native-still-running", content: "native work", whenBusy: "reject" }, context);
  await entered.promise;
  const acp = await f.acp();
  const sessionId = f.sessionId;
  await load(acp, sessionId);
  const pending = prompt(acp, sessionId, "withdraw this"); pending.catch(() => {});
  await eventually(async () => (await f.h.inspect(context)).submissions.some(row => row.requestId?.startsWith("acp:") && row.status === "queued"));
  acp.notify("session/cancel", { sessionId });
  assert.equal(acpOK(await pending).stopReason, "cancelled");
  assert.equal((await native.status(context)).status, "placed");
  release.resolve();
  assert.equal((await native.wait(context)).status, "done");
});

test("placed sole ACP work cancels through its exact generation task", { timeout: 20_000 }, async t => {
  const entered = Promise.withResolvers(), release = Promise.withResolvers(), secondStarted = Promise.withResolvers();
  const f = await fixture(t, { beforeToolResult: () => { entered.resolve(); return release.promise; } });
  t.after(() => release.resolve());
  f.faux.setResponses([
    fauxAssistantMessage(fauxToolCall("fixture_echo", {}, { id: "sole-call" }), { stopReason: "toolUse" }),
    async (_input, options) => {
      secondStarted.resolve();
      try { await delay(60_000, undefined, { signal: options?.signal }); }
      catch { return fauxAssistantMessage("", { stopReason: "aborted" }); }
      return fauxAssistantMessage("too late");
    },
  ]);
  const acp = await f.acp();
  const created = acpOK(await acp.call("session/new", { cwd: "/fixture", mcpServers: [] }));
  const pending = prompt(acp, created.sessionId, "cancel sole work"); pending.catch(() => {});
  await entered.promise;
  release.resolve();
  await secondStarted.promise;
  acp.notify("session/cancel", { sessionId: created.sessionId });
  assert.equal(acpOK(await pending).stopReason, "cancelled");
  const row = (await f.h.inspect(context)).submissions.find(row => row.requestId?.startsWith("acp:"));
  assert.equal(row, undefined, "the cancelled submission is no longer live");
});

test("cancel before the first asynchronous view attachment is not lost", { timeout: 20_000 }, async t => {
  const f = await fixture(t);
  const acp = await f.acp();
  const created = acpOK(await acp.call("session/new", { cwd: "/fixture", mcpServers: [] }));
  const entered = Promise.withResolvers(), release = Promise.withResolvers(), cancelled = Promise.withResolvers();
  const originalCancel = AcpService.prototype.cancelOwned;
  AcpService.prototype.cancelOwned = async function (...args) { cancelled.resolve(); return originalCancel.apply(this, args); };
  const original = DurableAdapter.prototype.observe;
  let block = true;
  DurableAdapter.prototype.observe = async function (...args) {
    if (block) { block = false; entered.resolve(); await release.promise; }
    return original.apply(this, args);
  };
  t.after(() => { DurableAdapter.prototype.observe = original; AcpService.prototype.cancelOwned = originalCancel; release.resolve(); });
  const pending = prompt(acp, created.sessionId, "cancel before view"); pending.catch(() => {});
  await entered.promise;
  acp.notify("session/cancel", { sessionId: created.sessionId });
  await cancelled.promise;
  DurableAdapter.prototype.observe = original; release.resolve();
  assert.equal(acpOK(await pending).stopReason, "cancelled");
  assert.equal((await f.h.inspect(context)).submissions.length, 0);
  const thread = Number(Buffer.from(created.sessionId.slice(5), "base64url").toString().split(":")[2]);
  const journal = await f.h.snapshot(AcpJournalDoc, thread, context);
  assert.equal((journal?.requests ?? []).length, 0);
});

test("one cancellation handles queued and placed prompts from the same client", { timeout: 20_000 }, async t => {
  const entered = Promise.withResolvers(), release = Promise.withResolvers(), secondStarted = Promise.withResolvers();
  const f = await fixture(t, { beforeToolResult: () => { entered.resolve(); return release.promise; } });
  t.after(() => release.resolve());
  f.faux.setResponses([
    fauxAssistantMessage(fauxToolCall("fixture_echo", {}, { id: "same-client-cancel" }), { stopReason: "toolUse" }),
    async (_input, options) => {
      secondStarted.resolve();
      try { await delay(60_000, undefined, { signal: options?.signal }); }
      catch { return fauxAssistantMessage("", { stopReason: "aborted" }); }
      return fauxAssistantMessage("too late");
    },
  ]);
  const acp = await f.acp();
  await load(acp, f.sessionId);
  const first = prompt(acp, f.sessionId, "placed first"); first.catch(() => {});
  await entered.promise; release.resolve(); await secondStarted.promise;
  const second = prompt(acp, f.sessionId, "queued second"); second.catch(() => {});
  await eventually(async () => (await f.h.inspect(context)).submissions.filter(row => row.requestId?.startsWith("acp:") && row.status === "queued").length === 1);
  acp.notify("session/cancel", { sessionId: f.sessionId });
  assert.equal(acpOK(await first).stopReason, "cancelled");
  assert.equal(acpOK(await second).stopReason, "cancelled");
  assert.ok(!acp.frames.some(frame => frame.params?.update?.sessionUpdate === "notice"));
  assert.equal((await f.h.inspect(context)).submissions.length, 0);
});

test("pending journal capacity is enforced atomically across concurrent prompts", { timeout: 20_000 }, async t => {
  const f = await fixture(t);
  const started = Promise.withResolvers(), finish = Promise.withResolvers();
  f.faux.setResponses([async () => { started.resolve(); await finish.promise; return fauxAssistantMessage("within capacity"); }]);
  t.after(() => finish.resolve());
  const acp = await f.acp();
  await load(acp, f.sessionId);
  await f.h.commit(async tx => {
    const doc = await tx.doc(AcpJournalDoc, f.conv.id);
    doc.requests = Array.from({ length: 63 }, (_, i) => ({ id: `seed-${i}`, requestKey: `seed-${i}`, fingerprint: "seed", state: "pending" }));
  }, context);
  const first = prompt(acp, f.sessionId, "capacity A"); first.catch(() => {});
  const second = prompt(acp, f.sessionId, "capacity B"); second.catch(() => {});
  await started.promise;
  const early = await Promise.race([first, second]);
  assert.equal(early.error.code, -32000);
  const journal = await f.h.snapshot(AcpJournalDoc, f.conv.id, context);
  assert.equal(journal.requests.filter(request => request.state === "pending").length, 64);
  finish.resolve();
  const responses = await Promise.all([first, second]);
  assert.equal(responses.filter(response => response.error).length, 1);
  assert.equal(acpOK(responses.find(response => !response.error)).stopReason, "end_turn");
});

test("restart before Durable admission never replays the journaled intent", { timeout: 20_000 }, async t => {
  const admission = Promise.withResolvers(), release = Promise.withResolvers();
  const f = await fixture(t, { nativeHost: { checkMutation: async () => { admission.resolve(); await release.promise; } } });
  t.after(() => release.resolve());
  f.faux.setResponses([fauxAssistantMessage("replacement answer")]);
  const acp = await f.acp();
  const sessionId = f.sessionId;
  await load(acp, sessionId);
  const pending = prompt(acp, sessionId, "never admitted before restart"); pending.catch(() => {});
  await admission.promise;
  await f.restart();
  const reopened = await f.acp();
  await load(reopened, sessionId);
  release.resolve();
  await delay(30);
  assert.equal(f.faux.state.callCount, 0);
  let journal = await f.h.snapshot(AcpJournalDoc, f.conv.id, context);
  assert.equal(journal.requests[0].reason, "interrupted");
  assert.equal(acpOK(await prompt(reopened, sessionId, "safe replacement")).stopReason, "end_turn");
  const entries = await f.conv.entries({}, 100, undefined, context);
  assert.deepEqual(entries.items.filter(entry => entry.kind === "pi.user").flatMap(entry => entry.model?.[0]?.content), ["safe replacement"]);
  journal = await f.h.snapshot(AcpJournalDoc, f.conv.id, context);
  assert.equal(journal.requests.filter(request => request.state === "pending").length, 0);
});

test("restart after Durable admission but before ACP receipt recording reconciles by request key", { timeout: 20_000 }, async t => {
  const started = Promise.withResolvers(), receipt = Promise.withResolvers(), receiptRelease = Promise.withResolvers(), finish = Promise.withResolvers();
  const f = await fixture(t);
  t.after(() => { receiptRelease.resolve(); finish.resolve(); });
  f.faux.setResponses([async () => { started.resolve(); await finish.promise; return fauxAssistantMessage("reconciled receipt"); }]);
  const original = DurableAdapter.prototype.submitText;
  let inject = true;
  DurableAdapter.prototype.submitText = async function (...args) {
    const result = await original.apply(this, args);
    if (inject) { receipt.resolve(); await receiptRelease.promise; }
    return result;
  };
  t.after(() => { DurableAdapter.prototype.submitText = original; });
  const acp = await f.acp();
  const sessionId = f.sessionId;
  await load(acp, sessionId);
  const pending = prompt(acp, sessionId, "admitted before receipt journal"); pending.catch(() => {});
  await started.promise; await receipt.promise;
  inject = false; DurableAdapter.prototype.submitText = original;
  await f.restart();
  const reopened = await f.acp();
  await load(reopened, sessionId);
  await eventually(async () => (await f.h.snapshot(AcpJournalDoc, f.conv.id, context)).requests[0]?.submissionId > 0,
    "restored journal records the reconciled submission ID");
  receiptRelease.resolve(); finish.resolve();
  await f.conv.waitForIdle(context);
  await load(reopened, sessionId);
  assert.ok(texts(reopened, sessionId).includes("reconciled receipt"));
  assert.equal((await f.conv.entries({}, 100, undefined, context)).items.filter(entry => entry.kind === "pi.user").length, 1);
});

test("immediate disconnect before admission still leaves backend-owned work durable", { timeout: 20_000 }, async t => {
  const admission = Promise.withResolvers(), release = Promise.withResolvers();
  const f = await fixture(t, { nativeHost: { checkMutation: async () => { admission.resolve(); await release.promise; } } });
  t.after(() => release.resolve());
  f.faux.setResponses([fauxAssistantMessage("after early disconnect")]);
  const acp = await f.acp();
  const sessionId = f.sessionId;
  await load(acp, sessionId);
  const pending = prompt(acp, sessionId, "disconnect while admitting"); pending.catch(() => {});
  await admission.promise;
  acp.close(); release.resolve();
  await f.conv.waitForIdle(context);
  const reopened = await f.acp();
  await load(reopened, sessionId);
  assert.deepEqual(texts(reopened, sessionId), ["disconnect while admitting", "after early disconnect"]);
});

test("a native steer admitted after the cancellation proof is rejected before abort", { timeout: 20_000 }, async t => {
  const entered = Promise.withResolvers(), release = Promise.withResolvers(), secondStarted = Promise.withResolvers();
  const abort = Promise.withResolvers(), abortRelease = Promise.withResolvers();
  const f = await fixture(t, { beforeToolResult: () => { entered.resolve(); return release.promise; } });
  t.after(() => { release.resolve(); abortRelease.resolve(); });
  f.faux.setResponses([
    fauxAssistantMessage(fauxToolCall("fixture_echo", {}, { id: "proof-race-call" }), { stopReason: "toolUse" }),
    async (_input, options) => {
      secondStarted.resolve();
      try { await delay(60_000, undefined, { signal: options?.signal }); }
      catch { return fauxAssistantMessage("", { stopReason: "aborted" }); }
      return fauxAssistantMessage("too late");
    },
  ]);
  const acp = await f.acp();
  const sessionId = f.sessionId;
  await load(acp, sessionId);
  const pending = prompt(acp, sessionId, "sole before cancel"); pending.catch(() => {});
  await entered.promise; release.resolve(); await secondStarted.promise;
  const originalAbort = f.h.abortTask;
  f.h.abortTask = async (id, ctx) => { abort.resolve(); await abortRelease.promise; return originalAbort.call(f.h, id, ctx); };
  acp.notify("session/cancel", { sessionId });
  await abort.promise;
  const native = await dial(f.path); t.after(() => native.close());
  nativeOK(await native.send("hello", { versions: [1] }));
  const other = await native.send("submit", { threadId: f.threadId, requestId: "late-native-steer",
    text: "must not join", whenBusy: "steer" });
  assert.equal(other.ok, false); assert.equal(other.error.code, "busy");
  assert.equal(await f.h.commit(tx => tx.submissionByRequest(f.conv.id, "late-native-steer"), context), undefined);
  f.h.abortTask = originalAbort; abortRelease.resolve();
  assert.equal(acpOK(await pending).stopReason, "cancelled");
});

test("a queued peer steer makes sole-looking placed cancellation fail closed", { timeout: 20_000 }, async t => {
  const entered = Promise.withResolvers(), release = Promise.withResolvers(), secondStarted = Promise.withResolvers(), finish = Promise.withResolvers();
  const f = await fixture(t, { beforeToolResult: () => { entered.resolve(); return release.promise; } });
  t.after(() => { release.resolve(); finish.resolve(); });
  f.faux.setResponses([
    fauxAssistantMessage(fauxToolCall("fixture_echo", {}, { id: "queued-before-proof" }), { stopReason: "toolUse" }),
    async () => { secondStarted.resolve(); await finish.promise; return fauxAssistantMessage("ACP answer"); },
    fauxAssistantMessage("peer answer"),
  ]);
  const acp = await f.acp();
  const sessionId = f.sessionId;
  await load(acp, sessionId);
  const pending = prompt(acp, sessionId, "ACP sole live input"); pending.catch(() => {});
  await entered.promise; release.resolve(); await secondStarted.promise;
  const native = await f.conv.submit({ type: "input", requestId: "queued-native-before-proof", content: "native queued steer", whenBusy: "steer" }, context);
  assert.equal((await native.status(context)).status, "queued");
  acp.notify("session/cancel", { sessionId });
  await acp.wait(frame => frame.params?.update?.sessionUpdate === "notice");
  assert.equal((await native.status(context)).status, "queued");
  finish.resolve();
  assert.equal(acpOK(await pending).stopReason, "end_turn");
  assert.equal((await native.wait(context)).status, "done");
});

test("restart resumes an explicitly journaled cancellation without aborting another run", { timeout: 20_000 }, async t => {
  const entered = Promise.withResolvers(), release = Promise.withResolvers(), secondStarted = Promise.withResolvers();
  const abortEntered = Promise.withResolvers(), abortRelease = Promise.withResolvers();
  const f = await fixture(t, { beforeToolResult: () => { entered.resolve(); return release.promise; } });
  t.after(() => { release.resolve(); abortRelease.resolve(); });
  f.faux.setResponses([
    fauxAssistantMessage(fauxToolCall("fixture_echo", {}, { id: "cancel-restart-call" }), { stopReason: "toolUse" }),
    async (_input, options) => {
      secondStarted.resolve();
      try { await delay(60_000, undefined, { signal: options?.signal }); }
      catch { return fauxAssistantMessage("", { stopReason: "aborted" }); }
      return fauxAssistantMessage("too late");
    },
  ]);
  const acp = await f.acp();
  const sessionId = f.sessionId;
  await load(acp, sessionId);
  const pending = prompt(acp, sessionId, "cancel across restart"); pending.catch(() => {});
  await entered.promise; release.resolve(); await secondStarted.promise;
  const submission = (await f.h.inspect(context)).submissions.find(row => row.requestId?.startsWith("acp:"));
  const originalAbort = f.h.abortTask;
  f.h.abortTask = async (id, ctx) => { abortEntered.resolve(); await abortRelease.promise; return originalAbort.call(f.h, id, ctx); };
  acp.notify("session/cancel", { sessionId });
  await abortEntered.promise;
  f.h.abortTask = originalAbort;
  await f.restart();
  const reopened = await f.acp();
  await load(reopened, sessionId);
  await f.conv.waitForIdle(context);
  const settled = await f.h.submission(submission.id, context).then(sub => sub.status(context));
  assert.equal(settled.status, "unanswered"); assert.equal(settled.reason, "aborted");
  const journal = await f.h.snapshot(AcpJournalDoc, f.conv.id, context);
  assert.equal(journal.requests[0].cancelRequested, true); assert.equal(journal.requests[0].state, "unanswered");
  abortRelease.resolve();
});

test("ACP service restart reconciles the journal without re-admitting", { timeout: 20_000 }, async t => {
  const started = Promise.withResolvers(), finish = Promise.withResolvers();
  const f = await fixture(t);
  t.after(() => finish.resolve());
  f.faux.setResponses([async () => { started.resolve(); await finish.promise; return fauxAssistantMessage("after ACP restart"); }]);
  const acp = await f.acp();
  const sessionId = f.sessionId;
  await load(acp, sessionId);
  const pending = prompt(acp, sessionId, "recover this exact input"); pending.catch(() => {});
  await started.promise;
  await f.restart();
  const reopened = await f.acp(), other = await f.acp();
  await Promise.all([load(reopened, sessionId), load(other, sessionId)]);
  finish.resolve();
  await f.conv.waitForIdle(context);
  await Promise.all([load(reopened, sessionId), load(other, sessionId)]);
  assert.deepEqual(texts(reopened, sessionId).slice(-2), ["recover this exact input", "after ACP restart"]);
  assert.deepEqual(texts(other, sessionId).slice(-2), ["recover this exact input", "after ACP restart"]);
  assert.equal((await f.conv.entries({}, 100, undefined, context)).items.filter(entry => entry.kind === "pi.user").length, 1);
  const journal = await f.h.snapshot(AcpJournalDoc, f.conv.id, context);
  assert.equal(journal.requests.length, 1); assert.equal(journal.requests[0].state, "done");
});

test("full backend reopen reconciles ACP receipts without replaying input", { timeout: 20_000 }, async t => {
  const home = await mkdtemp(join(tmpdir(), "hush-acp-reopen-"));
  t.after(() => rm(home, { recursive: true, force: true }));
  const identity = { storeId: randomUUID(), generation: randomUUID() };
  const started = Promise.withResolvers();
  const first = await fixture(t, { storage: await openNodeSqliteStorage(join(home, "history.sqlite")), identity });
  first.faux.setResponses([async (_input, options) => {
    started.resolve();
    try { await delay(60_000, undefined, { signal: options?.signal }); }
    catch { return fauxAssistantMessage("", { stopReason: "aborted" }); }
    return fauxAssistantMessage("unexpected completion");
  }]);
  const acp = await first.acp();
  const sessionId = first.sessionId;
  await load(acp, sessionId);
  const pending = prompt(acp, sessionId, "persist exactly once"); pending.catch(() => {});
  await started.promise;
  acp.close();
  await first.server.close();
  await first.close();

  const second = await fixture(t, { storage: await openNodeSqliteStorage(join(home, "history.sqlite")), identity });
  second.faux.setResponses([fauxAssistantMessage("recovered after full reopen")]);
  const reopened = await second.acp();
  await load(reopened, sessionId, { allowLive: true });
  await second.conv.waitForIdle(context);
  await load(reopened, sessionId);
  assert.equal(second.faux.state.callCount, 1, "Durable resumed the interrupted request, not a new user input");
  const journal = await second.h.snapshot(AcpJournalDoc, second.conv.id, context);
  assert.equal(journal.requests.filter(request => request.state === "pending").length, 0);
  assert.equal(journal.requests[0].state, "done");
  const entries = await second.conv.entries({}, 100, undefined, context);
  assert.equal(entries.items.filter(entry => entry.kind === "pi.user").length, 1);
  assert.ok(texts(reopened, sessionId).includes("persist exactly once"));
  assert.ok(texts(reopened, sessionId).includes("recovered after full reopen"));
});

test("disconnect leaves admitted ACP work running and reload replays it once", { timeout: 20_000 }, async t => {
  const started = Promise.withResolvers(), finish = Promise.withResolvers();
  const f = await fixture(t);
  t.after(() => finish.resolve());
  f.faux.setResponses([async () => { started.resolve(); await finish.promise; return fauxAssistantMessage("survived disconnect"); }]);
  const acp = await f.acp();
  const sessionId = f.sessionId;
  await load(acp, sessionId);
  const pending = prompt(acp, sessionId, "keep running"); pending.catch(() => {});
  await started.promise;
  acp.close();
  await eventually(() => f.server.connections === 0, "disposable ACP connection cleanup");
  finish.resolve();
  await f.conv.waitForIdle(context);
  const reopened = await f.acp();
  await load(reopened, sessionId);
  assert.deepEqual(texts(reopened, sessionId), ["keep running", "survived disconnect"]);
  const entries = await f.conv.entries({}, 100, undefined, context);
  assert.equal(entries.items.filter(entry => entry.kind === "pi.user").length, 1);
});
