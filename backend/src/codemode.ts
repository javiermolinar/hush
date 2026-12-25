import { readScopedText, workspaceFileErrorFor } from "./workspace-file.js";
import { grepWorkspaceFiles, listWorkspaceFiles, workspaceSearchError } from "./workspace-search.js";
import { indexWorkspaceFile } from "./tree-sitter-index.js";
import { LocalEnvironment } from "./resources.js";
import { CodemodeSandbox, type CodemodeRunOptions } from "@earendil-works/pi-codemode";
import { parseCodemodeSource } from "@earendil-works/pi-codemode/source";
import { defineTool, type Agent, type Extension, type ToolRegistration } from "@earendil-works/pi-durable";
import { CODEMODE_TOOL_NAME, createCodemodeExtension, type CodemodeToolInput } from "@earendil-works/pi-durable/codemode";

import type { WasmAssets } from "./wasm-assets.js";

const maxScriptBytes = 32 * 1024;
const maxInspectBytes = 256 * 1024;
const maxOutputTokens = 10_000; // Pi's estimate, backed by the byte limit below.
const maxOutputBytes = 48 * 1024;
const maxOutputLines = 2000;
const maxTimeMs = 10_000;
const maxCalls = 16;
const maxWorkers = 4;
const declarationBudget = 512;
const inspectFileError = workspaceFileErrorFor(maxInspectBytes);

function physicalCwd(env: unknown): string {
  if (!(env instanceof LocalEnvironment) || env.requestedCwd !== env.cwd) throw new Error(inspectFileError);
  return env.cwd;
}

const inspectFile = defineTool({
  name: "inspect_file",
  description: `Read workspace UTF-8 file (<=${maxInspectBytes / 1024} KiB, no links).`,
  callers: ["tools"],
  replay: "safe",
  parameters: {
    type: "object", properties: { path: { type: "string" } }, required: ["path"], additionalProperties: false,
  },
  structuredOutputSchema: { type: "string" },
  async execute(args, api, ctx) {
    try {
      const { path } = args as { path: string };
      const { text } = await readScopedText(physicalCwd(api.env), path, maxInspectBytes, ctx.abortSignal);
      return { output: [], structuredOutput: text };
    } catch {
      ctx.abortSignal?.throwIfAborted();
      // Do not expose host paths or platform filesystem error messages.
      return { output: [{ type: "text", text: inspectFileError }], isError: true };
    }
  },
});

const listFiles = defineTool({
  name: "list_files",
  description: "List workspace files (limit<=500, no links).",
  callers: ["tools"],
  replay: "safe",
  parameters: {
    type: "object",
    properties: {
      dir: { type: "string" },
      glob: { type: "string" },
      limit: { type: "number" },
    },
    additionalProperties: false,
  },
  structuredOutputSchema: { type: "string" },
  async execute(args, api, ctx) {
    try {
      const opts = (args ?? {}) as { dir?: string; glob?: string; limit?: number };
      const text = await listWorkspaceFiles(physicalCwd(api.env), opts, ctx.abortSignal);
      return { output: [], structuredOutput: text };
    } catch {
      ctx.abortSignal?.throwIfAborted();
      return { output: [{ type: "text", text: workspaceSearchError }], isError: true };
    }
  },
});

const grepFiles = defineTool({
  name: "grep_files",
  description: "Search files by regex/literal (path:line: text, limit<=200).",
  callers: ["tools"],
  replay: "safe",
  parameters: {
    type: "object",
    properties: {
      pattern: { type: "string" },
      dir: { type: "string" },
      glob: { type: "string" },
      literal: { type: "boolean" },
      ignore_case: { type: "boolean" },
      limit: { type: "number" },
    },
    required: ["pattern"],
    additionalProperties: false,
  },
  structuredOutputSchema: { type: "string" },
  async execute(args, api, ctx) {
    try {
      const opts = args as { pattern: string; dir?: string; glob?: string; literal?: boolean; ignore_case?: boolean; limit?: number };
      const text = await grepWorkspaceFiles(physicalCwd(api.env), opts, ctx.abortSignal);
      return { output: [], structuredOutput: text };
    } catch (err) {
      ctx.abortSignal?.throwIfAborted();
      const message = err instanceof Error && err.message === "Invalid regular expression pattern."
        ? err.message : workspaceSearchError;
      return { output: [{ type: "text", text: message }], isError: true };
    }
  },
});

function createIndexFileTool(wasm: WasmAssets | undefined) {
  return defineTool({
    name: "index_file",
    description: "File AST skeleton (imports/types/functions + line ranges).",
    callers: ["tools"],
    replay: "safe",
    parameters: {
      type: "object", properties: { path: { type: "string" } }, required: ["path"], additionalProperties: false,
    },
    structuredOutputSchema: { type: "string" },
    async execute(args, api, ctx) {
      try {
        const { path } = args as { path: string };
        const text = await indexWorkspaceFile(physicalCwd(api.env), path, wasm, ctx.abortSignal);
        return { output: [], structuredOutput: text };
      } catch {
        ctx.abortSignal?.throwIfAborted();
        return { output: [{ type: "text", text: inspectFileError }], isError: true };
      }
    },
  });
}

const allowedTools = new Set(["inspect_file", "list_files", "grep_files", "index_file"]);
const discovery = new Set(["api", "searchTools", "describeTool", "describeNamespace"]);
class WorkspaceSandbox extends CodemodeSandbox {
  override start(code: string, options: CodemodeRunOptions) {
    const run = super.start(code, { ...options, onCall(call) {
      // Enforce the capability at the bridge, including during replay: the
      // persisted tool discovery list from an earlier attempt is not authority.
      if (call.target === "tool" ? !allowedTools.has(call.name) : !discovery.has(call.name))
        throw new Error("Call is not allowed in Hush Codemode");
      if (call.id > maxCalls) throw new Error(`Codemode permits at most ${maxCalls} calls per script`);
      if (Buffer.byteLength(JSON.stringify(call.args) ?? "") > 4096) throw new Error("Codemode call arguments are too large");
      options.onCall(call);
    } });
    return {
      get finished() { return run.finished; },
      deliver: run.deliver,
      // Drop synthetic image output before Durable persists or renders it.
      result: run.result.then(result => ({ ...result, output: result.output.filter(item => item.type === "text") })),
    };
  }
}

function scriptAgent(agent: Agent): Agent {
  return { ...agent, callable: agent.callable.filter(tool => allowedTools.has(tool.name)), extensions: [] };
}

export function workspaceCodemode(assets: WasmAssets | undefined) {
  let wasm: Promise<WebAssembly.Module> | undefined;
  let workerUrl: URL | undefined;
  let workers = 0;
  const sandbox = new WorkspaceSandbox({
    // The worker launcher awaits this getter before reading workerUrl on the
    // first execution, not when Durable registers the tool. Deduplicate concurrent calls.
    get wasm() {
      return assets && (wasm ??= Promise.all([
        assets.read("quickjs").then(bytes => WebAssembly.compile(bytes)),
        assets.readWorkerUrl("codemodeWorker"),
      ]).then(([mod, url]) => {
        workerUrl = url;
        return mod;
      }, err => {
        wasm = undefined;
        throw err;
      }));
    },
    get workerUrl() { return workerUrl; },
    memoryLimitBytes: 32 * 1024 * 1024,
    acquireWorker() {
      if (workers >= maxWorkers) throw new Error("Codemode worker limit reached");
      workers++;
      return () => { workers--; };
    },
  });
  const indexFile = createIndexFileTool(assets);
  const upstream = createCodemodeExtension({ sandbox, models: false, inlineBudget: declarationBudget });
  const tool = upstream.tools?.find(tool => tool.name === CODEMODE_TOOL_NAME);
  if (!tool) throw new Error("Durable did not register Codemode");
  const boundedCodemode: ToolRegistration = {
    ...tool,
    description: "Explore several workspace files in one script and return only needed excerpts; for one file, use read. " +
      "Raw async JS body, no fences; batch with Promise.all/Promise.allSettled. " +
      `Tools: inspect_file, list_files, grep_files, index_file (max ${maxCalls} calls). Lower limits with ` +
      `// @options: {"max_output_tokens": ${maxOutputTokens}, "timeout_ms": ${maxTimeMs}}.`,
    outputLimits: { maxBytes: maxOutputBytes, maxLines: maxOutputLines },
    async execute(args, api, ctx) {
      const { code: source } = args as CodemodeToolInput;
      if (Buffer.byteLength(source) > maxScriptBytes)
        return { output: [{ type: "text", text: "Codemode source exceeds 32 KiB" }], isError: true };
      const { code, options } = parseCodemodeSource(source);
      const limits = {
        timeout_ms: Math.min(options.timeoutMs ?? maxTimeMs, maxTimeMs),
        max_output_tokens: Math.min(options.maxOutputTokens ?? maxOutputTokens, maxOutputTokens),
      };
      // Supply a deadline even if the model omits one; Durable saves it in
      // the replay journal. Hide env from Codemode itself so it cannot spill
      // output to disk. Nested tools get their own unmodified execution API.
      return tool.execute({ code: `// @options: ${JSON.stringify(limits)}\n${code}` }, {
        ...api, env: undefined,
        agent: async context => scriptAgent(await api.agent(context)),
      }, ctx);
    },
  };
  const extension: Extension = {
    ...upstream,
    tools: [boundedCodemode, inspectFile, listFiles, grepFiles, indexFile],
    sections: upstream.sections?.map(section => ({ ...section, render: (input, ctx) =>
      input.agent.tools.some(t => t.name === CODEMODE_TOOL_NAME)
        ? section.render({ ...input, agent: scriptAgent(input.agent) }, ctx)
        : undefined,
    })),
  };
  return { sandbox, extension, toolName: CODEMODE_TOOL_NAME };
}
