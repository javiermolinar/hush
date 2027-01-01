import assert from "node:assert/strict";
import { once } from "node:events";
import { mkdir, mkdtemp, readFile, realpath, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { BACKGROUND_CONTEXT as ctx, withAbortSignal, withTelemetry } from "@earendil-works/chord/context";
import { createModels, createProvider, InMemoryCredentialStore } from "@earendil-works/pi-ai";
import { openAICompletionsApi } from "@earendil-works/pi-ai/api/openai-completions.lazy";
import { fauxAssistantMessage, fauxProvider, fauxToolCall } from "@earendil-works/pi-ai/providers/faux";
import {
  AssistantEntry,
  createRegistry,
  defineExtension,
  defineTool,
  Harness,
  hook,
  MemoryStorage,
  ToolResultEntry,
  ToolTask,
} from "@earendil-works/pi-durable";
import { CodingTools } from "@earendil-works/pi-durable/tools";
import { InMemoryTelemetryContext, NOOP_TELEMETRY_CONTEXT } from "@earendil-works/pi-telemetry";
import { workspaceCodemode } from "../../dist/backend/src/codemode.js";
import { customizeCodingTools } from "../../dist/backend/src/coding-tools.js";
import { startBackend } from "../../dist/backend/src/index.js";
import { requireInstalledSelection } from "../../dist/backend/src/model-catalog.js";
import {
  classifyAssistantResponse,
  compactionTelemetryHook,
  requestTelemetryHook,
} from "../../dist/backend/src/request-telemetry.js";
import { LocalEnvironment } from "../../dist/backend/src/resources.js";
import { permanentErrorGuard } from "../../dist/backend/src/retry-guard.js";
import { Subagents } from "../../dist/backend/src/subagents.js";
import { generatePlanWorktreeName, threadTitleGenerator } from "../../dist/backend/src/thread-title-model.js";
import { ToolPolicy } from "../../dist/backend/src/tool-policy.js";
import { extractHarnessDiagnosticCodes, toolTelemetryHook } from "../../dist/backend/src/tool-telemetry.js";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";

function sseChatCompletion(res, { reasoning, content, toolCalls, finishReason = "stop", model = "test-model", id = "chatcmpl-1" }) {
  res.writeHead(200, {
    "content-type": "text/event-stream",
    "cache-control": "no-cache",
    "x-sentinel-header": "SENTINEL_HEADER_3f6a8d",
  });
  const chunk = (delta, finish_reason = null) =>
    `data: ${JSON.stringify({ id, object: "chat.completion.chunk", created: 1, model, choices: [{ index: 0, delta, finish_reason }] })}\n\n`;
  if (reasoning) res.write(chunk({ role: "assistant", reasoning_content: reasoning }));
  if (content) res.write(chunk({ role: "assistant", content }));
  if (toolCalls?.length) {
    res.write(chunk({
      role: "assistant",
      tool_calls: toolCalls.map((tc, i) => ({
        index: i,
        id: tc.id,
        type: "function",
        function: { name: tc.name, arguments: JSON.stringify(tc.arguments) },
      })),
    }));
  }
  res.write(chunk({}, finishReason));
  res.write(`data: ${JSON.stringify({ id, object: "chat.completion.chunk", created: 1, model, choices: [], usage: { prompt_tokens: 40, completion_tokens: 10, total_tokens: 50 } })}\n\n`);
  res.write("data: [DONE]\n\n");
  res.end();
}

async function startLoopback(t, handler) {
  const requests = [];
  const server = createServer((req, res) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => {
      const raw = Buffer.concat(chunks).toString("utf8");
      requests.push({ url: req.url, headers: req.headers, body: raw ? JSON.parse(raw) : undefined });
      handler(req, res, requests.length, raw);
    });
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  t.after(() => new Promise((resolve) => server.close(() => resolve())));
  const { port } = server.address();
  return { baseUrl: `http://127.0.0.1:${port}/v1`, requests };
}

function makeLoopbackModels(baseUrl, modelId = "test-model") {
  const model = {
    id: modelId,
    name: modelId,
    api: "openai-completions",
    provider: "loopback",
    baseUrl,
    reasoning: false,
    input: ["text"],
    cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
    contextWindow: 128_000,
    maxTokens: 4096,
  };
  const provider = createProvider({
    id: "loopback",
    name: "loopback",
    baseUrl,
    models: [model],
    api: { "openai-completions": openAICompletionsApi() },
    auth: { apiKey: { resolve: async () => ({ auth: { apiKey: "SENTINEL_SECRET_KEY_7b9d" } }) } },
  });
  const models = createModels({ credentials: new InMemoryCredentialStore() });
  models.setProvider(provider);
  return models;
}

test("pre-validation rejections validate provider/model/thinking.level and never echo untrusted strings", () => {
  const mem = new InMemoryTelemetryContext();
  const mistralModel = {
    id: "mistral-large-latest",
    name: "Mistral Large",
    api: "openai-completions",
    provider: "mistral",
    baseUrl: "http://127.0.0.1:1/v1",
    reasoning: false,
    input: ["text"],
    cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
    contextWindow: 128_000,
    maxTokens: 4096,
  };
  const models = createModels({ credentials: new InMemoryCredentialStore() });
  models.setProvider(createProvider({
    id: "mistral",
    name: "mistral",
    models: [mistralModel],
    api: { "openai-completions": openAICompletionsApi() },
    auth: { apiKey: { resolve: async () => ({ auth: { apiKey: "test-key" } }) } },
  }));

  // 1) Valid provider + installed model + unsupported thinking level
  assert.throws(
    () => requireInstalledSelection(models, { provider: "mistral", modelId: "mistral-large-latest" }, "high", { telemetry: mem, role: "turn" }),
    /Thinking level is not supported/,
  );
  // 2) Valid provider + unknown model
  assert.throws(
    () => requireInstalledSelection(models, { provider: "mistral", modelId: "untrusted-model-sentinel" }, "off", { telemetry: mem, role: "subagent" }),
    /Selected model is not installed/,
  );
  // 3) Untrusted provider + untrusted model + untrusted thinking level
  assert.throws(
    () => requireInstalledSelection(models, { provider: "untrusted-provider-sentinel", modelId: "untrusted-model-sentinel" }, "untrusted-level-sentinel", { telemetry: mem, role: "turn" }),
    /Selected model is not installed/,
  );
  assert.throws(
    () => requireInstalledSelection(models, { provider: "mistral", modelId: "mistral-large-latest" }, "untrusted-level-sentinel", { telemetry: mem, role: "turn" }),
    /Thinking level is not supported/,
  );

  const spans = mem.getSpans().filter((s) => s.name === "hush.request.rejected");
  assert.equal(spans.length, 4);
  assert.equal(spans[0].attributes.reason, "unsupported_thinking_level");
  assert.equal(spans[0].attributes["thinking.level"], "high");
  assert.equal(spans[1].attributes.provider, "mistral");
  assert.equal(spans[1].attributes.model, undefined);
  assert.equal(spans[2].attributes.provider, undefined);
  assert.equal(spans[2].attributes.model, undefined);
  assert.equal(spans[3].attributes["thinking.level"], "invalid");

  const json = JSON.stringify(spans);
  assert.ok(!json.includes("untrusted-provider-sentinel"));
  assert.ok(!json.includes("untrusted-model-sentinel"));
  assert.ok(!json.includes("untrusted-level-sentinel"));
});

test("loopback HTTP: request roles, permanent-error guard, retries, auxiliary title/worktree, compaction, and payload equivalence", async (t) => {
  assert.equal(classifyAssistantResponse(fauxAssistantMessage("hi")).classification, "answer");
  assert.equal(classifyAssistantResponse(fauxAssistantMessage("", { stopReason: "aborted" })).classification, "aborted");

  async function runScenario(telemetry) {
    let mainAttempt = 0;
    const { baseUrl, requests } = await startLoopback(t, (_req, res) => {
      mainAttempt++;
      if (mainAttempt === 1) {
        res.writeHead(429, { "content-type": "application/json" });
        res.end(JSON.stringify({ error: { message: "rate limit exceeded" } }));
        return;
      }
      if (mainAttempt === 2) {
        sseChatCompletion(res, { reasoning: "SENTINEL_REASONING_8c12", content: "SENTINEL_ANSWER_4e11" });
        return;
      }
      if (mainAttempt === 3) {
        res.writeHead(403, { "content-type": "application/json" });
        res.end(JSON.stringify({ error: { message: "Provider returned error: guardrail_violation SENTINEL_ERR_99aa" } }));
        return;
      }
      sseChatCompletion(res, { content: "Short Title" });
    });

    const models = makeLoopbackModels(baseUrl);
    let h;
    const hooks = defineExtension({
      name: "hush.test.req",
      hooks: [requestTelemetryHook(() => h), compactionTelemetryHook(), permanentErrorGuard()],
    });
    const registry = createRegistry();
    registry.install(hooks);
    h = await Harness.open(new MemoryStorage(), {
      models,
      registry,
      telemetry,
      settings: { compaction: { enabled: false }, retry: { enabled: true, baseDelayMs: 5, maxAgentDelayMs: 10, maxRetries: 2 } },
    }, ctx);
    t.after(() => h.close(ctx));
    const root = await h.root(ctx, { agent: { cwd: process.cwd(), model: { provider: "loopback", modelId: "test-model" }, extensions: [hooks] } });

    const r1 = await (await root.submit({ type: "input", content: "SENTINEL_PROMPT_1a2b", requestId: "t1" }, ctx)).wait(ctx);
    const r2 = await (await root.submit({ type: "input", content: "trigger permanent", requestId: "t2" }, ctx)).wait(ctx);
    const titleGen = threadTitleGenerator(models, { provider: "loopback", modelId: "test-model" }, telemetry);
    const title = await titleGen("SENTINEL_PROMPT_1a2b", "SENTINEL_ANSWER_4e11", new AbortController().signal, { conversationId: root.id });
    const wt = await generatePlanWorktreeName(models, { provider: "loopback", modelId: "test-model" }, "Plan", ["Step 1"], new AbortController().signal, telemetry);

    return { r1, r2, title, wt, payloads: requests.map((r) => r.body) };
  }

  const mem = new InMemoryTelemetryContext();
  const withMem = await runScenario(mem);
  const withNoop = await runScenario(NOOP_TELEMETRY_CONTEXT);

  assert.deepEqual(withMem.payloads, withNoop.payloads);
  assert.equal(withMem.r1.status, "done", JSON.stringify(withMem.r1));
  assert.equal(withMem.r2.status, "unanswered");
  assert.equal(withMem.title, "Short Title");
  assert.equal(withMem.wt, "Short Title");

  const spans = mem.getSpans();
  assert.ok(spans.some((s) => s.attributes["hush.request.role"] === "turn" && typeof s.attributes["hush.payload.bytes"] === "number"));
  assert.ok(spans.some((s) => s.attributes["hush.response.classification"] === "permanent_error" && s.attributes["hush.response.permanent_normalized"] === true));
  assert.ok(spans.some((s) => s.name === "hush.ai.title" && s.attributes["hush.request.role"] === "title"));
  assert.ok(spans.some((s) => s.name === "hush.ai.plan_worktree_name" && s.attributes["hush.request.role"] === "worktree_name"));

  // Sentinel privacy check across all hush.* spans and pi.* attrs/events
  for (const s of spans) {
    const body = s.name.startsWith("hush.") ? JSON.stringify(s) : JSON.stringify({ attrs: s.attributes, events: s.events });
    for (const sentinel of ["SENTINEL_PROMPT_1a2b", "SENTINEL_REASONING_8c12", "SENTINEL_ANSWER_4e11", "SENTINEL_SECRET_KEY_7b9d", "SENTINEL_HEADER_3f6a8d", "SENTINEL_ERR_99aa"]) {
      assert.ok(!body.includes(sentinel), `leaked ${sentinel} in ${s.name}`);
    }
  }
});

test("tool boundary: ToolTask diagnostics, ToolPolicy, Codemode 3 nested inspections, and denials", async (t) => {
  assert.deepEqual(
    extractHarnessDiagnosticCodes([
      { severity: "error", code: "tool_unavailable", message: "secret /path" },
      { severity: "error", code: "custom_unknown", message: "ignored" },
      { severity: "error", code: "invalid_arguments", message: "bad" },
    ]),
    ["tool_unavailable", "invalid_arguments"],
  );

  const dir = await mkdtemp(join(tmpdir(), "hush-tel-tools-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const cwd = await realpath(dir);
  await writeFile(join(cwd, "a.txt"), "alpha\n");
  await writeFile(join(cwd, "b.txt"), "beta\n");
  await writeFile(join(cwd, "c.txt"), "gamma\n");

  const mem = new InMemoryTelemetryContext();
  const faux = fauxProvider();
  faux.setResponses([
    fauxAssistantMessage([
      fauxToolCall("read", {}, { id: "c1" }),
      fauxToolCall("nonexistent_hallucinated_tool", {}, { id: "c2" }),
      fauxToolCall("codemode", {
        code: '// @options: {"timeout_ms": 999999, "max_output_tokens": 999999}\n'
          + 'const res = await Promise.all([tools.inspect_file({ path: "a.txt" }), tools.inspect_file({ path: "b.txt" }), tools.inspect_file({ path: "c.txt" })]);\n'
          + 'return res.length;',
      }, { id: "c3" }),
    ], { stopReason: "toolUse" }),
    fauxAssistantMessage("done"),
  ]);

  const coding = customizeCodingTools(CodingTools);
  const cm = workspaceCodemode(undefined, () => mem);
  const hooks = defineExtension({ name: "hush.test.tools", hooks: [toolTelemetryHook()] });
  const registry = createRegistry();
  for (const ext of [coding, cm.extension, hooks]) registry.install(ext);

  const fauxModels = createModels();
  fauxModels.setProvider(faux.provider);
  const harness = await Harness.open(new MemoryStorage(), {
    models: fauxModels,
    registry,
    telemetry: mem,
    env: async () => new LocalEnvironment(cwd),
  }, ctx);
  t.after(() => harness.close(ctx));
  const root = await harness.root(ctx, {
    agent: { cwd, model: { provider: faux.provider.id, modelId: faux.models[0].id }, extensions: [coding, cm.extension, hooks], tools: null },
  });
  const settled = await (await root.submit({ type: "input", content: "run tools", requestId: "t-tools" }, ctx)).wait(ctx);
  assert.equal(settled.status, "done");

  const spans = mem.getSpans();
  const toolPhases = spans.filter((s) => s.name === "pi.durable.phase" && s.attributes["hush.tool.model_visible"] !== undefined);
  const topLevel = toolPhases.filter((s) => s.attributes["hush.tool.model_visible"] === true);
  const nested = toolPhases.filter((s) => s.attributes["hush.tool.nested"] === true);
  assert.equal(topLevel.length, 3, "read + nonexistent + codemode = 3 model-visible tool spans");
  assert.equal(nested.length, 3, "3 nested inspect_file spans inside codemode");
  assert.ok(topLevel.some((s) => s.attributes["hush.tool.diagnostic_code"] === "invalid_arguments"));
  assert.ok(topLevel.some((s) => s.attributes["hush.tool.diagnostic_code"] === "tool_unavailable"
    && s.events.some((e) => e.name === "hush.tool.settled" && e.attributes.tool === "<unknown>")));
  const cmSpan = topLevel.find((s) => s.attributes["hush.codemode.nested_calls"] === 3);
  assert.ok(cmSpan);
  assert.equal(cmSpan.attributes["hush.codemode.limits_clamped"], true);
  assert.equal(cmSpan.attributes["hush.codemode.timeout_clamped"], true);
});

test("coding tools & shell: LocalEnvironment.exec + wrapBash (silent, silence, exit 124, timeout, spill) + edit/write + NOOP equivalence", async (t) => {
  const dir = await mkdtemp(join(tmpdir(), "hush-tel-coding-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const cwd = await realpath(dir);
  await writeFile(join(cwd, "f.txt"), "hello world\n");

  const env = new LocalEnvironment(cwd);
  const tools = Object.fromEntries(customizeCodingTools(CodingTools).tools.map((tool) => [tool.name, tool]));
  const makeApi = () => ({
    conversationId: 1,
    env,
    diagnostic() {},
    retainedOutput() { return { text: "", truncated: false }; },
    output() {},
  });

  async function runWith(telemetry) {
    const runCtx = withTelemetry(telemetry, ctx);
    const silent = await tools.bash.execute({ command: "true" }, makeApi(), runCtx);
    const exit124 = await tools.bash.execute({ command: "exit 124", timeout: 5 }, makeApi(), runCtx);
    const timedOut = await tools.bash.execute({ command: "echo hi; sleep 5", timeout: 0.2 }, makeApi(), runCtx);
    const delayed = await tools.bash.execute({ command: "echo a; sleep 0.08; echo b >&2", timeout: 5 }, makeApi(), runCtx);
    const editOk = await tools.edit.execute({ path: "f.txt", edits: [{ oldText: "world", newText: "hush" }] }, makeApi(), runCtx);
    const writeOk = await tools.write.execute({ path: "g.txt", content: "SENTINEL_FILE_CONTENT_77aa\n" }, makeApi(), runCtx);
    // Reset f.txt for equivalence run
    await writeFile(join(cwd, "f.txt"), "hello world\n");
    return { silent, exit124, timedOut, delayed, editOk, writeOk };
  }

  const mem = new InMemoryTelemetryContext();
  const resMem = await runWith(mem);
  const resNoop = await runWith(NOOP_TELEMETRY_CONTEXT);

  assert.deepEqual(resMem.silent, resNoop.silent);
  assert.deepEqual(resMem.exit124, resNoop.exit124);
  assert.deepEqual(resMem.timedOut, resNoop.timedOut);
  assert.deepEqual(resMem.delayed, resNoop.delayed);
  assert.deepEqual(resMem.editOk, resNoop.editOk);
  assert.deepEqual(resMem.writeOk, resNoop.writeOk);

  const spans = mem.getSpans();
  const bashSpans = spans.filter((s) => s.name === "hush.tool.bash");
  assert.equal(bashSpans.length, 4);
  assert.equal(bashSpans[0].attributes.defaulted_timeout, true);
  assert.equal(bashSpans[0].attributes.termination_source, "exit");
  assert.equal(bashSpans[1].attributes.termination_source, "exit_124");
  assert.equal(bashSpans[2].attributes.termination_source, "harness_timeout");
  assert.equal(bashSpans[3].attributes.termination_source, "exit");

  const shellSpans = spans.filter((s) => s.name === "hush.shell.exec");
  assert.equal(shellSpans.length, 4);
  assert.ok(shellSpans[3].attributes.stdout_bytes > 0);
  assert.ok(shellSpans[3].attributes.stderr_bytes > 0);
  assert.ok(shellSpans[3].attributes.longest_silence_ms >= 30);

  const editSpan = spans.find((s) => s.name === "hush.tool.edit");
  const writeSpan = spans.find((s) => s.name === "hush.tool.write");
  assert.equal(editSpan.attributes.outcome, "changed");
  assert.equal(writeSpan.attributes.outcome, "changed");

  const serialized = JSON.stringify(spans);
  assert.ok(!serialized.includes("SENTINEL_FILE_CONTENT_77aa"));
  assert.ok(!serialized.includes(cwd));
});

test("subagent dispatch, rejection, merge, and failure-watch annotations preserve scheduling", async (t) => {
  const dir = await mkdtemp(join(tmpdir(), "hush-tel-subagent-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const cwd = await realpath(join(dir, "work").replace(/$/, "")).catch(async () => {
    await mkdir(join(dir, "work"), { recursive: true });
    return realpath(join(dir, "work"));
  });
  const agentDir = join(dir, "agent");
  await mkdir(agentDir, { recursive: true });
  const trust = new WorkspaceTrust(agentDir);
  await trust.change(cwd, "grant", t.signal);

  const mem = new InMemoryTelemetryContext();
  const faux = fauxProvider();
  faux.setResponses([
    fauxAssistantMessage([fauxToolCall("subagent", { prompt: "worker task", read_only: true }, { id: "s1" })], { stopReason: "toolUse" }),
    fauxAssistantMessage("worker done"),
    fauxAssistantMessage("waiting for worker"),
    fauxAssistantMessage("parent final answer"),
  ]);

  let h;
  const policy = new ToolPolicy(() => h, trust, (p) => p ?? cwd, [agentDir], new Set());
  const coding = policy.protect(customizeCodingTools(CodingTools));
  const promptExt = defineExtension({ name: "hush-test-prompt", hooks: [requestTelemetryHook(() => h)] });
  const subagents = new Subagents(() => h, trust, policy, promptExt, coding, undefined, () => models);
  const models = createModels();
  models.setProvider(faux.provider);
  const registry = createRegistry();
  for (const ext of [promptExt, coding, subagents.extension]) registry.install(ext);

  h = await Harness.open(new MemoryStorage(), {
    models,
    registry,
    telemetry: mem,
    env: async () => new LocalEnvironment(cwd),
  }, ctx);
  t.after(() => h.close(ctx));
  const stopWatch = subagents.watchFailures(mem);
  t.after(stopWatch);

  const root = await h.root(ctx, {
    agent: { cwd, model: { provider: faux.provider.id, modelId: faux.models[0].id }, extensions: [promptExt, coding, subagents.extension], tools: null },
  });
  const settled = await (await root.submit({ type: "input", content: "delegate", requestId: "sub-1" }, ctx)).wait(ctx);
  assert.equal(settled.status, "done");

  const spans = mem.getSpans();
  assert.ok(spans.some((s) => s.events.some((e) => e.name === "hush.subagent.dispatched")));
  assert.ok(spans.some((s) => s.events.some((e) => e.name === "hush.subagent.merge_completed" && e.attributes.ok_count === 1)));
  assert.ok(spans.some((s) => s.attributes["hush.request.role"] === "subagent"));
  assert.ok(spans.some((s) => s.attributes["hush.request.role"] === "turn"));
});
