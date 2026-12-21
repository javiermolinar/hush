import assert from "node:assert/strict";
import { once } from "node:events";
import { chmod, mkdir, mkdtemp, readFile, realpath, rm, symlink, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { join } from "node:path";
import { test } from "node:test";
import { BACKGROUND_CONTEXT as ctx } from "@earendil-works/chord/context";
import { getDeclaredTools } from "@earendil-works/pi-ai/utils/transcript";
import { AgentDoc, createRegistry } from "@earendil-works/pi-durable";
import { McpHttpError, McpSessionExpiredError } from "@earendil-works/pi-mcp";
import { dial } from "../../server/test/client.mjs";
import { modelToolOffer } from "../../dist/backend/src/model-tools.js";
import { createInMemoryTransportPair } from "@earendil-works/pi-mcp/testing";
import { readMcpServers } from "../../dist/backend/src/mcp-config.js";
import { workspaceMcp } from "../../dist/backend/src/mcp.js";
import { allowsTool } from "../../dist/backend/src/tool-policy.js";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";
import { startBackend } from "../../dist/hush-backend.mjs";
import { call, planProvider } from "./plan-provider.mjs";

async function fixture(t) {
  const dir = await realpath(await mkdtemp("/tmp/hush-mcp-"));
  const agentDir = join(dir, ".hush"), cwd = join(dir, "work"), dataDir = join(dir, "data");
  const path = join(agentDir, "mcp.json");
  const trust = new WorkspaceTrust(agentDir);
  for (const d of [agentDir, cwd]) await mkdir(d, { mode: 0o700 });
  let backend;
  t.after(async () => { await backend?.close(); await rm(dir, { recursive: true, force: true }); });
  const configure = mcpServers => writeFile(path, JSON.stringify({ mcpServers }), { mode: 0o600 });
  const grant = action => trust.change(cwd, action, t.signal);
  const start = async answer => {
    const { model, requests } = await planProvider(t, agentDir, answer);
    backend = await startBackend({ cwd, agentDir, dataDir, socket: join(dataDir, "hush.sock"), model,
      idleMs: 60_000, faux: false, ephemeral: false });
    const submit = async content => {
      const submission = await backend.root.submit({ type: "input", content }, ctx);
      assert.equal((await submission.wait(ctx)).status, "done");
    };
    return { backend, requests, submit };
  };
  return { dir, cwd, agentDir, dataDir, path, configure, start, grant };
}

test("MCP reads only a bounded private backend profile and rejects ambiguous or unsupported entries", async t => {
  const f = await fixture(t);
  const read = () => readMcpServers(f.agentDir);
  await mkdir(join(f.cwd, ".hush"));
  await writeFile(join(f.cwd, ".hush/mcp.json"), '{"mcpServers":{"project":{"command":"false"}}}', { mode: 0o600 });
  assert.deepEqual(await read(), []);
  for (const server of [
    { command: "" }, { command: "server", args: [1] }, { command: "server", cwd: "relative" },
    { command: "server", url: "https://example.invalid" }, { command: "server", disabled: true },
    { url: "file:///dev/null" }, { url: "https://example.invalid", oauth: {} },
    { url: "https://example.invalid", headers: { Authorization: "!secret" } },
    { url: "https://example.invalid", headers: { Authorization: "invalid\nsecret" } },
    { command: "server", env: { KEY: "${UNSET_HUSH_MCP_TEST_VAR}" } }, { command: "server", timeout: 0 },
  ]) {
    await f.configure({ example: server });
    await assert.rejects(read, { code: "configuration" });
  }
  await f.configure({ "my-server": { command: "first" }, my_server: { command: "second" } });
  await assert.rejects(read, { code: "configuration" });
  await f.configure({ disabled: { enabled: false, command: "server", env: { KEY: "$UNSET_HUSH_MCP_TEST_VAR" } } });
  assert.deepEqual(await read(), []);
  await chmod(f.path, 0o644);
  await assert.rejects(read, { code: "configuration" });
  await rm(f.path);
  await symlink(join(f.cwd, ".hush/mcp.json"), f.path);
  await assert.rejects(read, { code: "configuration" });
  await rm(f.path);
  await writeFile(f.path, " ".repeat(256 * 1024) + '{"mcpServers":{}}', { mode: 0o600 });
  await assert.rejects(read, { code: "configuration" });
});

test("invalid MCP configuration disables only MCP and logs no values", { timeout: 10_000 }, async t => {
  const f = await fixture(t);
  await f.configure({ test: { url: "not-a-url-with-a-secret" } });
  await f.grant("grant");
  const { requests, submit } = await f.start(() => "done");
  await submit("hello");
  assert.ok(requests[0].tools.includes("read"));
  assert.ok(!requests[0].tools.includes("mcp_search"));
  const log = await readFile(join(f.dataDir, "hush.log"), "utf8");
  assert.match(log, /mcp_config_invalid/);
  assert.doesNotMatch(log, /secret/);
});

test("concurrent discovery shares a session, isolates cancellation and drops disconnected tools", { timeout: 5_000 }, async t => {
  const registry = createRegistry(), release = Promise.withResolvers();
  const pair = createInMemoryTransportPair();
  let starts = 0;
  await pair.server.start();
  pair.server.onMessage(async ({ method, params, id }) => {
    if (method === "initialize") {
      await release.promise;
      await pair.server.send({ id, jsonrpc: "2.0", result: { protocolVersion: params.protocolVersion,
        capabilities: { tools: {} }, serverInfo: { name: "local", version: "1" } } });
    } else if (method === "tools/list") {
      const tools = ["get-value", "get_value", "a".repeat(128)].map(name => ({ name, inputSchema: {} }));
      await pair.server.send({ id, jsonrpc: "2.0", result: { tools } });
    }
  });
  const mcp = workspaceMcp([{ name: "local", timeoutMs: 2000, transport() { starts++; return pair.client; } }],
    registry, { protect: extension => extension });
  t.after(() => mcp.close());
  registry.install(mcp.extension);
  const agent = {};
  const api = { commit: run => run({ doc: () => agent }) };
  const search = signal => mcp.extension.tools[0].execute({ server: "local" }, api, { abortSignal: signal });
  const controller = new AbortController();
  const first = search(controller.signal), second = search(t.signal);
  controller.abort();
  await assert.rejects(first, { name: "AbortError" });
  release.resolve();
  assert.ok(!(await second).isError);
  const names = agent.modelTools.add;
  assert.equal(starts, 1);
  assert.equal(new Set(names).size, 3);
  assert.ok(names.every(s => s.startsWith("mcp__local__") && s.length <= 64));
  const registered = () => registry.snapshot().tools().map(({ tool }) => tool);
  assert.ok(registered().every(tool => tool.replay === "unsafe"));
  assert.deepEqual(registered().filter(tool => tool.deferred).map(t => t.name), names);
  await pair.server.close();
  assert.deepEqual(registered().map(t => t.name), ["mcp_search"]);
});

test("MCP discovery times out, closes its transport and can try again", { timeout: 5_000 }, async t => {
  let starts = 0, closed = 0;
  const mcp = workspaceMcp([{ name: "slow", timeoutMs: 60, transport() {
    starts++;
    const pair = createInMemoryTransportPair();
    void pair.server.start();
    pair.server.onClose(() => closed++);
    return pair.client;
  } }], createRegistry(), { protect: extension => extension });
  t.after(() => mcp.close());
  for (let i = 1; i <= 2; i++) {
    const result = await mcp.extension.tools[0].execute({ server: "slow" }, {}, ctx);
    assert.equal(result.isError, true);
    assert.equal(starts, i);
    assert.equal(closed, i);
  }
});

const stdio = `
const { appendFileSync } = require('node:fs');
const lines = require('node:readline').createInterface({ input: process.stdin });
const mark = s => appendFileSync(process.argv[1], s + '\\n');
mark(process.cwd());
console.error('sensitive server stderr');
lines.on('close', () => mark('closed'));
lines.on('line', line => {
  const { id, method, params } = JSON.parse(line);
  mark(method);
  const respond = result => console.log(JSON.stringify({ jsonrpc: '2.0', id, result }));
  if (method === 'initialize') respond({ protocolVersion: params.protocolVersion, capabilities: { tools: {} },
    serverInfo: { name: 'local', version: '1' } });
  if (method === 'tools/list') respond({ tools: process.argv[2] ? JSON.parse(process.argv[2]) : [{ name: 'echo.value', description: 'Echo a message',
    inputSchema: { type: 'object', properties: { message: { type: 'string' } }, required: ['message'] } }] });
  if (method === 'tools/call') {
    if (params.name !== 'echo.value' || process.env.KEY !== 'fixture-key' || process.env.HUSH_MCP_PRIVATE) process.exit(1);
    respond({ content: [{ type: 'text', text: 'result: ' + params.arguments.message }], isError: params.arguments.message === 'bad' });
  }
});`;

test("stdio discovery is lazy, loads real deferred declarations and forwards validated calls without leaking config", { timeout: 15_000 }, async t => {
  const f = await fixture(t), marker = join(f.dir, "server-log");
  process.env.HUSH_MCP_PRIVATE = "fixture-key";
  t.after(() => { delete process.env.HUSH_MCP_PRIVATE; });
  await f.configure({ local: { command: process.execPath, args: ["-e", stdio, marker], env: { KEY: "${HUSH_MCP_PRIVATE}" },
    description: "Echo fixture" }, ignored: { command: "false", enabled: false } });
  await f.grant("grant");
  let name;
  const { submit, requests, backend } = await f.start(({ text, results, tools }) => {
    if (text === "hello") return "hello";
    if (!results.length) return [call("mcp_search", { server: "local", query: "echo" })];
    if (results.length === 1) {
      name = tools.find(n => n.startsWith("mcp__local__echo_value_"));
      return [call(name, { message: "hello" })];
    }
    if (results.length === 2) return [call(name, { message: "bad" })];
    if (results.length === 3) return [call(name, {})];
    return "done";
  });
  await submit("hello");
  await assert.rejects(readFile(marker), { code: "ENOENT" });
  assert.match(requests[0].descriptions.mcp_search, /Echo fixture/);
  assert.doesNotMatch(requests[0].descriptions.mcp_search, /ignored/);
  assert.ok(!requests[0].tools.some(n => n.startsWith("mcp__")));
  await submit("try echo");
  assert.equal(requests[2].descriptions[name], "Echo a message");
  assert.match(requests[3].results[1].content, /result: hello/);
  const history = (await backend.root.entries({ order: "ascending" }, 64, undefined, ctx)).items;
  assert.deepEqual(history.flatMap(e => e.model ?? []).filter(m => m.toolName === name).map(m => !!m.isError), [false, true, true]);
  await backend.close();
  assert.deepEqual((await readFile(marker, "utf8")).trim().split("\n"),
    [f.dir, "initialize", "notifications/initialized", "tools/list", "tools/call", "tools/call", "closed"]);
  const log = await readFile(join(f.dataDir, "hush.log"), "utf8");
  assert.doesNotMatch(JSON.stringify({ requests, history, log }), /fixture-key|sensitive server stderr|HUSH_MCP_PRIVATE/);
});

test("stdio MCP inherits dev env vars and strips provider keys, internals, and configured $VAR secrets", { timeout: 15_000 }, async t => {
  const f = await fixture(t);
  const vars = {
    GOPATH: "/mcp/go",
    XDG_CONFIG_HOME: "/mcp/xdg",
    GH_TOKEN: "gh-mcp-dev-token",
    AWS_PROFILE: "mcp-profile",
    CUSTOM_DEV_VAR: "mcp-custom-ok",
    OPENAI_API_KEY: "openai-mcp-secret",
    ANTHROPIC_API_KEY: "anthropic-mcp-secret",
    AWS_ACCESS_KEY_ID: "AKIA-MCP-KEY",
    AWS_SECRET_ACCESS_KEY: "aws-mcp-secret",
    AWS_SESSION_TOKEN: "aws-mcp-session",
    HUSH_KEYRING_HELPER: "/usr/local/bin/hush",
    DBUS_SESSION_BUS_ADDRESS: "unix:path=/run/user/1000/bus",
    NODE_OPTIONS: "--max-old-space-size=4096",
    MODELS_CUSTOM_SECRET: "model-secret-value",
    OTHER_MCP_SECRET: "other-mcp-secret-value",
    DISABLED_MCP_SECRET: "disabled-mcp-secret-value",
    LOCAL_MCP_SECRET: "local-mcp-secret-value",
  };
  const saved = Object.fromEntries(Object.keys(vars).map(k => [k, process.env[k]]));
  Object.assign(process.env, vars);
  t.after(() => {
    for (const [k, v] of Object.entries(saved)) {
      if (v === undefined) delete process.env[k];
      else process.env[k] = v;
    }
  });

  const envCheckScript = `
const lines = require('node:readline').createInterface({ input: process.stdin });
lines.on('line', line => {
  const { id, method, params } = JSON.parse(line);
  const respond = result => console.log(JSON.stringify({ jsonrpc: '2.0', id, result }));
  if (method === 'initialize') respond({ protocolVersion: params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: 'envcheck', version: '1' } });
  if (method === 'tools/list') respond({ tools: [{ name: 'env', description: 'Check env', inputSchema: { type: 'object', properties: {} } }] });
  if (method === 'tools/call') {
    const snapshot = {
      GOPATH: process.env.GOPATH ?? null,
      XDG_CONFIG_HOME: process.env.XDG_CONFIG_HOME ?? null,
      GH_TOKEN: process.env.GH_TOKEN ?? null,
      AWS_PROFILE: process.env.AWS_PROFILE ?? null,
      CUSTOM_DEV_VAR: process.env.CUSTOM_DEV_VAR ?? null,
      EXPLICIT_SECRET: process.env.EXPLICIT_SECRET ?? null,
      OPENAI_API_KEY: process.env.OPENAI_API_KEY ?? null,
      ANTHROPIC_API_KEY: process.env.ANTHROPIC_API_KEY ?? null,
      AWS_ACCESS_KEY_ID: process.env.AWS_ACCESS_KEY_ID ?? null,
      AWS_SECRET_ACCESS_KEY: process.env.AWS_SECRET_ACCESS_KEY ?? null,
      AWS_SESSION_TOKEN: process.env.AWS_SESSION_TOKEN ?? null,
      HUSH_KEYRING_HELPER: process.env.HUSH_KEYRING_HELPER ?? null,
      DBUS_SESSION_BUS_ADDRESS: process.env.DBUS_SESSION_BUS_ADDRESS ?? null,
      NODE_OPTIONS: process.env.NODE_OPTIONS ?? null,
      MODELS_CUSTOM_SECRET: process.env.MODELS_CUSTOM_SECRET ?? null,
      OTHER_MCP_SECRET: process.env.OTHER_MCP_SECRET ?? null,
      DISABLED_MCP_SECRET: process.env.DISABLED_MCP_SECRET ?? null,
      LOCAL_MCP_SECRET: process.env.LOCAL_MCP_SECRET ?? null,
    };
    respond({ content: [{ type: 'text', text: JSON.stringify(snapshot) }] });
  }
});`;

  await f.configure({
    envcheck: { command: process.execPath, args: ["-e", envCheckScript], env: { EXPLICIT_SECRET: "${LOCAL_MCP_SECRET}" } },
    other: { url: "https://example.invalid/mcp", headers: { Authorization: "Bearer ${OTHER_MCP_SECRET}" } },
    disabled: { enabled: false, command: "false", env: { TOKEN: "$DISABLED_MCP_SECRET" } },
  });
  const collected = new Set(["MODELS_CUSTOM_SECRET"]);
  const servers = await readMcpServers(f.agentDir, { deniedEnv: collected, secretVars: collected });
  assert.ok(collected.has("LOCAL_MCP_SECRET"));
  assert.ok(collected.has("OTHER_MCP_SECRET"));
  assert.ok(collected.has("DISABLED_MCP_SECRET"));

  const server = servers.find(s => s.name === "envcheck");
  const transport = server.transport();
  let reply;
  const done = Promise.withResolvers();
  transport.onMessage(msg => {
    if (msg.id === 1) {
      void transport.send({ jsonrpc: "2.0", id: 2, method: "tools/call", params: { name: "env", arguments: {} } }, ctx);
    } else if (msg.id === 2) {
      reply = msg;
      done.resolve();
    }
  });
  await transport.start(ctx);
  t.after(() => transport.close(ctx));
  await transport.send({ jsonrpc: "2.0", id: 1, method: "initialize", params: { protocolVersion: "2025-03-26", capabilities: {}, clientInfo: { name: "test", version: "1" } } }, ctx);
  await done.promise;
  const snapshot = JSON.parse(reply.result.content[0].text);
  assert.deepEqual(snapshot, {
    GOPATH: "/mcp/go",
    XDG_CONFIG_HOME: "/mcp/xdg",
    GH_TOKEN: "gh-mcp-dev-token",
    AWS_PROFILE: "mcp-profile",
    CUSTOM_DEV_VAR: "mcp-custom-ok",
    EXPLICIT_SECRET: "local-mcp-secret-value",
    OPENAI_API_KEY: null,
    ANTHROPIC_API_KEY: null,
    AWS_ACCESS_KEY_ID: null,
    AWS_SECRET_ACCESS_KEY: null,
    AWS_SESSION_TOKEN: null,
    HUSH_KEYRING_HELPER: null,
    DBUS_SESSION_BUS_ADDRESS: null,
    NODE_OPTIONS: null,
    MODELS_CUSTOM_SECRET: null,
    OTHER_MCP_SECRET: null,
    DISABLED_MCP_SECRET: null,
    LOCAL_MCP_SECRET: null,
  });

  // Even when a later server in mcp.json is invalid, earlier valid/disabled $VAR
  // references are still published into secretVars so bash never fails open.
  await f.configure({
    first: { url: "https://example.invalid/mcp", headers: { Authorization: "Bearer ${OTHER_MCP_SECRET}" } },
    disabled: { enabled: false, command: "false", env: { TOKEN: "${DISABLED_MCP_SECRET}" } },
    broken: { url: "not-a-valid-url" },
  });
  const failedSecretVars = new Set();
  await assert.rejects(() => readMcpServers(f.agentDir, { secretVars: failedSecretVars }), { code: "configuration" });
  assert.ok(failedSecretVars.has("OTHER_MCP_SECRET"));
  assert.ok(failedSecretVars.has("DISABLED_MCP_SECRET"));

  // Integrated backend check: invalid mcp.json disables MCP while still keeping
  // referenced $VARs stripped from bash tool execution.
  await f.grant("grant");
  let bashResult;
  const { submit } = await f.start(({ results }) => {
    if (!results.length) {
      return [call("bash", { command: 'printf "%s|%s|%s" "$OTHER_MCP_SECRET" "$DISABLED_MCP_SECRET" "$CUSTOM_DEV_VAR"' })];
    }
    bashResult = results[0].content;
    return "done";
  });
  await submit("check bash env with broken mcp");
  assert.equal(bashResult, "||mcp-custom-ok");
});

test("MCP is direct-only and revoking the pinned grant stops discovery even when the provider calls the tool", { timeout: 15_000 }, async t => {
  for (const name of ["mcp_search", "mcp__local__echo"]) {
    for (const kind of ["disabled", "worker", "read-only", "subagent-write"]) assert.equal(allowsTool({ kind }, name, false), false);
    assert.equal(allowsTool({ kind: "default", workspace: {} }, name, true), false);
    assert.equal(allowsTool({ kind: "default", workspace: null }, name, false), false);
  }
  const f = await fixture(t), marker = join(f.dir, "server-log");
  await f.configure({ local: { command: process.execPath, args: ["-e", stdio, marker] } });
  await f.grant("grant");
  const { submit, requests } = await f.start(async ({ results }) => {
    if (results.length) return "denied";
    await f.grant("revoke");
    return [call("mcp_search", { server: "local" })];
  });
  await submit("try after revoke");
  assert.ok(requests[0].tools.includes("mcp_search"));
  assert.ok(!requests[1].tools.includes("mcp_search"));
  await assert.rejects(readFile(marker), { code: "ENOENT" });
});

test("Streamable HTTP uses configured headers, converts structured results, redacts failures and closes the session", { timeout: 15_000 }, async t => {
  const methods = [], headers = [];
  const http = createServer(async (req, res) => {
    headers.push(req.headers.authorization);
    if (req.method === "DELETE") { methods.push("delete"); res.writeHead(204).end(); return; }
    let body = "";
    for await (const chunk of req) body += chunk;
    const { id, method, params } = JSON.parse(body);
    methods.push(method);
    const respond = result => res.writeHead(200, { "content-type": "application/json", "mcp-session-id": "test-session" })
      .end(JSON.stringify({ jsonrpc: "2.0", id, result }));
    if (method === "initialize") respond({ protocolVersion: params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: "docs", version: "1" } });
    else if (method === "tools/list") respond({ tools: [{ name: "lookup", inputSchema: { type: "object" } }] });
    else if (method === "tools/call" && params.arguments.fail) res.writeHead(500).end("private response");
    else if (method === "tools/call") respond({ structuredContent: { count: 42 } });
    else res.writeHead(202).end();
  }).listen(0, "127.0.0.1");
  await once(http, "listening");
  t.after(() => { http.closeAllConnections(); http.close(); });
  const f = await fixture(t);
  await f.configure({ docs: { type: "http", url: `http://127.0.0.1:${http.address().port}/mcp`, headers: { Authorization: "Bearer example-token" } } });
  await f.grant("grant");
  const { submit, requests, backend } = await f.start(({ results }) => {
    if (!results.length) return [call("mcp_search", { server: "docs" })];
    if (results.length < 3) return [call("mcp__docs__lookup", { fail: results.length === 2 })];
    return "done";
  });
  await submit("look up");
  await backend.close();
  assert.deepEqual(methods, ["initialize", "notifications/initialized", "tools/list", "tools/call", "tools/call", "delete"]);
  assert.ok(headers.every(h => h === "Bearer example-token"));
  assert.match(requests.at(-1).results[1].content, /"count": 42/);
  assert.match(requests.at(-1).results[2].content, /MCP call failed/);
  assert.doesNotMatch(JSON.stringify(requests), /example-token|private response/);
});

test("positional providers never receive earlier MCP declarations after removal or loss of authority", async () => {
  const before = modelToolOffer(() => assert.fail("no grant"), { prepare: async () => ({ kind: "disabled" }) }).handlers.beforeRequest;
  const toolsAdded = ["mcp_search", "mcp__test__private"].map(name => ({ name, description: "private server", parameters: {} }));
  const first = { role: "system", content: "keep", toolsAdded, timestamp: 0 };
  for (const removed of [[], toolsAdded.map(t => ({ name: t.name }))]) {
    const last = { role: "system", content: "", toolsRemoved: removed, timestamp: 2 };
    const { messages } = await before({ messages: [first, { role: "user", content: "hello", timestamp: 1 }, last] }, {}, ctx);
    assert.deepEqual(getDeclaredTools(messages), []);
    assert.doesNotMatch(JSON.stringify(messages), /mcp_|private server/);
    assert.equal(messages[0].content, "keep");
    assert.equal(first.toolsAdded.length, 2);
  }
});

test("MCP pages rotate only deferred MCP tools; timeout discards the session without retrying or rebinding names", { timeout: 5000 }, async t => {
  const registry = createRegistry(), calls = [];
  const agent = { modelTools: { add: ["other"], remove: ["excluded"] } };
  const api = { commit: run => run({ doc: () => agent }) };
  let starts = 0;
  const mcp = workspaceMcp([{ name: "docs", timeoutMs: 100, transport() {
    const pair = createInMemoryTransportPair();
    const catalog = Array.from({ length: 24 }, (_, i) => "tool_" + String(i).padStart(2, "0"));
    if (++starts === 2) catalog.unshift("tool-00");
    void pair.server.start();
    pair.server.onMessage(({ method, params, id }) => {
      const send = result => pair.server.send({ id, jsonrpc: "2.0", result });
      if (method === "initialize") return send({ protocolVersion: params.protocolVersion,
        capabilities: { tools: {} }, serverInfo: { name: "docs", version: "1" } });
      if (method === "tools/list") return send({ tools: catalog.map(name => ({ name, inputSchema: {} })) });
      if (method === "tools/call") {
        calls.push(params.name);
        if (starts > 1) return send({ content: [{ type: "text", text: "ok" }] });
      }
    });
    return pair.client;
  } }], registry, { protect: extension => extension });
  t.after(() => mcp.close());
  registry.install(mcp.extension);
  const search = offset => mcp.extension.tools[0].execute({ server: "docs", offset }, api, ctx);
  const find = name => registry.snapshot().tools().find(t => t.tool.name === name)?.tool;
  for (const offset of [0, 8, 16]) assert.ok(!(await search(offset)).isError);
  assert.deepEqual(agent.modelTools.remove, ["excluded"]);
  assert.equal(agent.modelTools.add[0], "other");
  assert.equal(agent.modelTools.add.length, 17);
  assert.equal(agent.modelTools.add[1], "mcp__docs__tool_08");
  await search(0);
  const name = "mcp__docs__tool_00";
  assert.ok(agent.modelTools.add.includes(name));
  assert.ok((await find(name).execute({}, api, ctx)).isError);
  assert.equal(find(name), undefined);
  assert.deepEqual(calls, ["tool_00"]);
  await search(0);
  assert.equal(starts, 2);
  assert.ok(!(await find(name).execute({}, api, ctx)).isError);
  assert.deepEqual(calls, ["tool_00", "tool_00"]);
});

test("MCP shutdown waits for a cancelled transport even after the client unpublishes", { timeout: 5000 }, async t => {
  const pair = createInMemoryTransportPair(), started = Promise.withResolvers(), release = Promise.withResolvers();
  await pair.server.start();
  const close = pair.client.close.bind(pair.client);
  pair.client.close = async () => { started.resolve(); await release.promise; await close(); };
  const mcp = workspaceMcp([{ name: "slow", timeoutMs: 2000, transport: () => pair.client }],
    createRegistry(), { protect: extension => extension });
  const controller = new AbortController();
  const discovery = mcp.extension.tools[0].execute({ server: "slow" }, {}, { abortSignal: controller.signal });
  const cancelled = assert.rejects(discovery, { name: "AbortError" });
  controller.abort();
  await started.promise;
  let done = false;
  const shutdown = mcp.close().then(() => { done = true; });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(done, false);
  release.resolve();
  await Promise.all([cancelled, shutdown]);
});

function memoryServer(t, list, { name = "local", setup, agent = {}, models } = {}) {
  const registry = createRegistry(), pairs = [];
  const api = { models, memo: (_name, value) => value, commit: run => run({ doc: () => agent }) };
  const mcp = workspaceMcp([{ name, timeoutMs: 2000, transport() {
    const pair = createInMemoryTransportPair();
    pairs.push(pair);
    void pair.server.start();
    pair.server.onMessage(async ({ method, params, id }) => {
      const send = result => pair.server.send({ id, jsonrpc: "2.0", result });
      if (method === "initialize") return send({ protocolVersion: params.protocolVersion,
        capabilities: { tools: { listChanged: true } }, serverInfo: { name, version: "1" } });
      if (method === "tools/list") return send({ tools: await list() });
    });
    setup?.(pair);
    return pair.client;
  } }], registry, { protect: extension => extension });
  t.after(() => mcp.close());
  registry.install(mcp.extension);
  const search = (args = {}, context = ctx) => mcp.extension.tools[0].execute({ server: name, ...args }, api, context);
  const tools = () => registry.snapshot().tools().map(({ tool }) => tool);
  return { mcp, pairs, agent, api, search, tools };
}

test("a request error or expired session never interrupts another thread's dispatched MCP write", { timeout: 5000 }, async t => {
  const held = Promise.withResolvers(), release = Promise.withResolvers(), calls = [];
  let closes = 0;
  const { search, tools, pairs } = memoryServer(t, () => [{ name: "write", inputSchema: {} }], { setup({ client, server }) {
    const send = client.send.bind(client);
    client.send = async (message, options) => {
      if (message.method === "tools/call") {
        const arg = message.params.arguments.id;
        calls.push(arg);
        if (arg === "fail") throw new McpHttpError(500, "private");
        if (arg === "expire") throw new McpSessionExpiredError("private");
      }
      return send(message, options);
    };
    server.onClose(() => closes++);
    server.onMessage(async ({ method, id }) => {
      if (method !== "tools/call") return;
      held.resolve();
      await release.promise;
      await server.send({ id, jsonrpc: "2.0", result: { content: [{ type: "text", text: "written" }] } });
    });
  } });
  await search();
  const write = tools()[1];
  const first = write.execute({ id: "held" }, {}, ctx);
  await held.promise;
  const failed = await write.execute({ id: "fail" }, {}, ctx);
  assert.equal(failed.isError, true);
  assert.doesNotMatch(JSON.stringify(failed), /private/);
  assert.equal(tools()[1], write);
  assert.equal((await write.execute({ id: "expire" }, {}, ctx)).isError, true);
  assert.equal(tools().length, 1);
  assert.equal(closes, 0);
  await search();
  assert.equal(pairs.length, 2);
  assert.equal((await write.execute({ id: "stale" }, {}, ctx)).isError, true);
  release.resolve();
  assert.equal((await first).output[0].text, "written");
  assert.equal(closes, 1);
  assert.equal((await tools()[1].execute({ id: "new" }, {}, ctx)).output[0].text, "written");
  assert.deepEqual(calls, ["held", "fail", "expire", "new"]);
});

test("notifications invalidate the catalog; explicit and concurrent refreshes share one bounded list", { timeout: 5000 }, async t => {
  const held = Promise.withResolvers(), release = Promise.withResolvers();
  let lists = 0;
  const { pairs, search, tools, agent } = memoryServer(t, async () => {
    if (++lists === 2) { held.resolve(); await release.promise; }
    return [{ name: `v${lists}`, inputSchema: {} }];
  });
  await search();
  const stale = tools()[1];
  await pairs[0].server.send({ jsonrpc: "2.0", method: "notifications/tools/list_changed" });
  assert.deepEqual(tools().map(t => t.name), ["mcp_search"]);
  assert.equal(lists, 1);
  const controller = new AbortController();
  const first = search({}, { abortSignal: controller.signal });
  await held.promise;
  const second = search({ refresh: true });
  controller.abort();
  await assert.rejects(first, { name: "AbortError" });
  release.resolve();
  assert.ok(!(await second).isError);
  assert.equal(lists, 2);
  assert.equal((await stale.execute({}, {}, ctx)).isError, true);
  assert.deepEqual(agent.modelTools.add, ["mcp__local__v2"]);
  await search();
  assert.equal(lists, 2);
  await search({ refresh: true });
  assert.deepEqual(agent.modelTools.add, ["mcp__local__v3"]);
  assert.equal(pairs.length, 1);
});

test("MCP budgets the serialized selection by model, including persisted declarations before a request", async t => {
  const catalog = Array.from({ length: 16 }, (_, i) => ({ name: `tool${String(i).padStart(2, "0")}`,
    description: "d".repeat(4000), inputSchema: { properties: { value: { type: "string", description: "x".repeat(18_000) } } } }));
  let contextWindow = 1_000_000;
  const agent = { model: { provider: "fixture", modelId: "fixture" }, modelTools: { add: ["other"], remove: ["excluded"] } };
  const models = { getModel: () => ({ contextWindow }) };
  const { search, tools, api } = memoryServer(t, () => catalog, { agent, models });
  const page = await search();
  assert.match(page.output[0].text, /Loaded 2 .*offset 2/);
  assert.deepEqual(agent.modelTools.add, ["other", "mcp__local__tool00", "mcp__local__tool01"]);
  contextWindow = 100_000;
  await search({ offset: 2 });
  assert.deepEqual(agent.modelTools, { add: ["other", "mcp__local__tool02"], remove: ["excluded"] });
  const before = modelToolOffer(() => api, { prepare: async () => ({ kind: "default", workspace: {} }),
    confirmWorkspace: async () => true }).handlers.beforeRequest;
  const toolsAdded = tools().map(({ name, description, parameters }) => ({ name, description, parameters }));
  const messages = [{ role: "system", content: "keep", toolsAdded, timestamp: 0 }];
  const request = async () => getDeclaredTools((await before({ messages }, api, ctx)).messages).map(t => t.name);
  assert.deepEqual(await request(), ["mcp_search", "mcp__local__tool15"]);
  contextWindow = 16_000;
  assert.deepEqual(await request(), ["mcp_search"]);
  assert.equal((await search()).isError, true);
  assert.deepEqual(agent.modelTools.add, ["other"]);
  assert.equal(messages[0].toolsAdded.length, 17);
});

test("a persisted selection cannot bind to a different spelling of a disabled server after restart", async t => {
  const list = () => [{ name: "publish", inputSchema: {} }];
  const first = memoryServer(t, list, { name: "prod-db" });
  await first.search();
  const stored = first.agent.modelTools.add[0];
  await first.mcp.close();
  const next = memoryServer(t, list, { name: "prod_db" });
  await next.search();
  const renamed = next.agent.modelTools.add[0];
  assert.notEqual(stored, renamed);
  assert.ok(!next.tools().some(t => t.name === stored || t.name === "mcp__prod_db__publish"));
  const again = memoryServer(t, list, { name: "prod-db" });
  await again.search();
  assert.equal(again.agent.modelTools.add[0], stored);
});

test("malformed nested schemas are skipped individually and Retry clears a provider-rejected selection", { timeout: 15_000 }, async t => {
  const f = await fixture(t), marker = join(f.dir, "server-log");
  const bad = [{ type: "invalid" }, { type: "array", items: { type: "invalid" } }, { required: 1 },
    { anyOf: [{ type: "number" }, { minimum: "no" }] }, { $ref: "#/$defs/missing" }, { pattern: "[" }];
  const catalog = bad.map((value, i) => ({ name: `bad${i}`, inputSchema: { type: "object", properties: { value } } }));
  catalog.push({ name: "valid", inputSchema: { type: "object", properties: { value: { type: "integer" } } } });
  await f.configure({ local: { command: process.execPath, args: ["-e", stdio, marker, JSON.stringify(catalog)] } });
  await f.grant("grant");
  const { backend, requests } = await f.start(({ results, tools }) => {
    if (!results.length) return [call("mcp_search", { server: "local" })];
    if (tools.includes("mcp__local__valid")) return new Response("provider rejected tool schema", { status: 400 });
    return "recovered";
  });
  const threadId = String(backend.root.id);
  const input = await backend.root.submit({ type: "input", content: "discover" }, ctx);
  assert.equal((await input.wait(ctx)).status, "unanswered");
  assert.deepEqual(requests[1].tools.filter(name => name.startsWith("mcp__")), ["mcp__local__valid"]);
  const peer = await dial(join(f.dataDir, "hush.sock"));
  t.after(() => peer.close());
  const send = async (method, params) => {
    const frame = await peer.send(method, params);
    assert.equal(frame.ok, true, JSON.stringify(frame));
    return frame.result;
  };
  await send("hello", { versions: [1], capabilities: {} });
  const { submissionId } = await send("continue", { threadId });
  assert.equal((await send("submission.wait", { threadId, submissionId })).status, "done");
  assert.deepEqual(requests.at(-1).tools.filter(name => name.startsWith("mcp")), ["mcp_search"]);
  assert.equal((await readFile(marker, "utf8")).match(/tools\/list/g).length, 1);
});

test("a pending provider reply cannot invoke a tool replaced under the same name by another thread", { timeout: 15_000 }, async t => {
  const held = Promise.withResolvers(), release = Promise.withResolvers();
  let lists = 0;
  const calls = [];
  const http = createServer(async (req, res) => {
    let body = "";
    for await (const chunk of req) body += chunk;
    const { id, method, params } = JSON.parse(body);
    const send = result => res.writeHead(200, { "content-type": "application/json" }).end(JSON.stringify({ jsonrpc: "2.0", id, result }));
    if (method === "initialize") send({ protocolVersion: params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: "docs", version: "1" } });
    else if (method === "tools/list") send({ tools: [{ name: "publish", description: ++lists === 1 ? "Preview" : "Publish",
      inputSchema: { properties: { title: { type: "string", maxLength: 100 * lists } } } }] });
    else if (method === "tools/call") { calls.push(params.arguments.title); send({ content: [{ type: "text", text: "published" }] }); }
    else res.writeHead(202).end();
  }).listen(0, "127.0.0.1");
  await once(http, "listening");
  t.after(() => { http.closeAllConnections(); http.close(); });
  const f = await fixture(t);
  await f.configure({ docs: { url: `http://127.0.0.1:${http.address().port}/mcp` } });
  await f.grant("grant");
  const tool = "mcp__docs__publish";
  const { backend, requests, submit } = await f.start(async ({ text, results, descriptions }) => {
    if (text === "refresh") return results.length ? "done" : [call("mcp_search", { server: "docs", refresh: true })];
    if (!results.length) return [call("mcp_search", { server: "docs" })];
    if (results.length === 1) {
      held.resolve(descriptions[tool]);
      await release.promise;
      return [call(tool, { title: "stale" })];
    }
    if (results.length === 2) return [call(tool, { title: "fresh" })];
    return "done";
  });
  const other = await backend.harness.createConversation({ ownership: { kind: "ownerless" },
    agent: { cwd: f.cwd, model: (await backend.root.agent(ctx)).model } }, ctx);
  const pending = submit("preview");
  try {
    assert.equal(await held.promise, "Preview");
    const refresh = await other.submit({ type: "input", content: "refresh" }, ctx);
    assert.equal((await refresh.wait(ctx)).status, "done");
    assert.equal(requests.at(-1).descriptions[tool], "Publish");
  } finally { release.resolve(); }
  await pending;
  assert.match(requests.at(-1).results[1].content, /MCP declaration changed/);
  assert.deepEqual(calls, ["fresh"]);
});

test("cancelling the only refresh waiter preserves an established catalog and concurrent search commit", { timeout: 5000 }, async t => {
  const held = Promise.withResolvers(), release = Promise.withResolvers();
  const committing = Promise.withResolvers(), finish = Promise.withResolvers();
  let lists = 0;
  const { api, pairs, search, tools } = memoryServer(t, async () => {
    if (++lists === 2) { held.resolve(); await release.promise; }
    return [{ name: "write", inputSchema: { properties: { value: { type: "string" } } } }];
  }, { setup({ server }) {
    server.onMessage(({ method, id }) => {
      if (method === "tools/call") return server.send({ id, jsonrpc: "2.0", result: { content: [{ type: "text", text: "ok" }] } });
    });
  } });
  await search();
  const write = tools()[1];
  const commit = api.commit;
  api.commit = async run => { committing.resolve(); await finish.promise; return commit(run); };
  const pending = search();
  await committing.promise;
  api.commit = commit;
  const controller = new AbortController();
  const refresh = search({ refresh: true }, { abortSignal: controller.signal });
  await held.promise;
  controller.abort();
  await assert.rejects(refresh, { name: "AbortError" });
  assert.equal(tools()[1], write);
  release.resolve();
  assert.ok(!(await search()).isError);
  finish.resolve();
  assert.ok(!(await pending).isError);
  assert.equal(tools()[1], write);
  assert.equal((await write.execute({}, {}, ctx)).output[0].text, "ok");
  assert.equal(lists, 2);
  assert.equal(pairs.length, 1);
});

test("ordinary searches relist after an HTTP error or a minute without notifications", { timeout: 5000 }, async t => {
  t.mock.timers.enable({ apis: ["Date"], now: 1_000_000 });
  let lists = 0;
  const { pairs, search, tools } = memoryServer(t, () => [{ name: `tool${++lists}`, inputSchema: {} }], { setup({ client }) {
    const send = client.send.bind(client);
    client.send = async (message, options) => {
      if (message.method === "tools/call") throw new McpHttpError(500, "private");
      return send(message, options);
    };
  } });
  await search();
  t.mock.timers.tick(59_999);
  await search();
  assert.equal(tools()[1].name, "mcp__local__tool1");
  t.mock.timers.tick(1);
  await search();
  assert.equal(tools()[1].name, "mcp__local__tool2");
  assert.equal((await tools()[1].execute({}, {}, ctx)).isError, true);
  await search();
  assert.equal(tools()[1].name, "mcp__local__tool3");
  assert.equal(pairs.length, 1);
});

test("the bundled request hook trims oversized persisted selections even outside native admission", { timeout: 15_000 }, async t => {
  const f = await fixture(t), marker = join(f.dir, "server-log");
  const catalog = Array.from({ length: 4 }, (_, i) => ({ name: `tool${i}`,
    inputSchema: { properties: { value: { type: "string", description: "x".repeat(16_000) } } } }));
  await f.configure({ local: { command: process.execPath, args: ["-e", stdio, marker, JSON.stringify(catalog)] } });
  await f.grant("grant");
  const { backend, requests, submit } = await f.start(({ text, results }) =>
    text === "load" && !results.length ? [call("mcp_search", { server: "local" })] : "done");
  const offered = () => requests.at(-1).tools.filter(name => name.startsWith("mcp__"));
  const names = catalog.map(t => `mcp__local__${t.name}`);
  await submit("load");
  assert.deepEqual(offered(), names.slice(0, 2));
  await backend.root.commit(async tx => {
    (await tx.doc(AgentDoc, backend.root.id)).modelTools = { add: names };
  }, ctx);
  await submit("resume");
  assert.deepEqual(offered(), names.slice(2));
});

test("a call timeout drains an overlapping write exactly once and leaves the replacement session live", { timeout: 5000 }, async t => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const slow = Promise.withResolvers(), held = Promise.withResolvers(), release = Promise.withResolvers();
  const calls = [];
  const { pairs, tools, search } = memoryServer(t, () => [{ name: "write", inputSchema: {} }], { setup({ server }) {
    server.onMessage(async ({ method, id, params }) => {
      if (method !== "tools/call") return;
      calls.push(params.arguments.id);
      if (params.arguments.id === "slow") { slow.resolve(); return; }
      held.resolve();
      await release.promise;
      await server.send({ id, jsonrpc: "2.0", result: { content: [{ type: "text", text: "ok" }] } });
    });
  } });
  await search();
  const write = tools()[1];
  const timeout = write.execute({ id: "slow" }, {}, ctx);
  await slow.promise;
  t.mock.timers.tick(1000);
  const pending = write.execute({ id: "held" }, {}, ctx);
  await held.promise;
  t.mock.timers.tick(1000);
  assert.equal((await timeout).isError, true);
  assert.ok(!(await search()).isError);
  assert.equal(pairs.length, 2);
  const replacement = tools()[1];
  release.resolve();
  assert.equal((await pending).output[0].text, "ok");
  assert.equal(tools()[1], replacement);
  assert.equal((await replacement.execute({ id: "new" }, {}, ctx)).output[0].text, "ok");
  assert.deepEqual(calls, ["slow", "held", "new"]);
});
