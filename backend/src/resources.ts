import { realpath } from "node:fs/promises";
import { basename, dirname, join, resolve } from "node:path";
import type { Context } from "@earendil-works/chord/context";
import { NodeExecutionEnv } from "@earendil-works/pi-durable/env/node";
import type { ShellExecOptions } from "@earendil-works/pi-durable/env";
import { defineExtension, section, type Harness, type Extension, type PromptSection } from "@earendil-works/pi-durable";
import { NOOP_TELEMETRY_CONTEXT, type TelemetryContext } from "@earendil-works/pi-telemetry";
import type { InstructionSource } from "../../server/src/loaded-context.js";
import { environmentPrompt } from "./client-environment.js";
import { isObservingTelemetry, startHushSpan, traceHushIn, type HushShellExecOutcome } from "./telemetry.js";
import { readScopedText } from "./workspace-file.js";
import { workspaceAncestors } from "./workspace-ancestors.js";
import { loadSkillName, type StandaloneSkills } from "./workspace-skills.js";

export type Warn = (code: "harness_report" | "closing" | "listening") => void;

// Inherit process.env for bash and stdio MCP (matching Pi Durable's default)
// while stripping Hush/Node/Pi internals and built-in Pi AI provider API keys.
const deniedToolEnvNames = new Set([
  // Hush / Node / session internals
  "HUSH_KEYRING_HELPER",
  "HUSH_FILE_LIST_HELPER",
  "HUSH_PROFILE",
  "HUSH_BACKEND",
  "HUSH_SOCKET",
  "HUSH_MODEL_CATALOG_OFFLINE",
  "NODE_COMPILE_CACHE",
  "NODE_OPTIONS",
  "DBUS_SESSION_BUS_ADDRESS",
  // Built-in Pi AI provider API key / credential env vars
  "OPENAI_API_KEY",
  "ANTHROPIC_API_KEY",
  "ANTHROPIC_AUTH_TOKEN",
  "ANTHROPIC_OAUTH_TOKEN",
  "OPENROUTER_API_KEY",
  "GEMINI_API_KEY",
  "GOOGLE_CLOUD_API_KEY",
  "XAI_API_KEY",
  "DEEPSEEK_API_KEY",
  "MISTRAL_API_KEY",
  "GROQ_API_KEY",
  "CEREBRAS_API_KEY",
  "AZURE_OPENAI_API_KEY",
  "KIMI_API_KEY",
  "MOONSHOT_API_KEY",
  "HF_TOKEN",
  "COPILOT_GITHUB_TOKEN",
  "OPENCODE_API_KEY",
  "FIREWORKS_API_KEY",
  "TOGETHER_API_KEY",
  "BASETEN_API_KEY",
  "NVIDIA_API_KEY",
  "ZAI_API_KEY",
  "ZAI_CODING_CN_API_KEY",
  "MINIMAX_API_KEY",
  "MINIMAX_CN_API_KEY",
  "META_API_KEY",
  "RADIUS_API_KEY",
  "TYPESAFE_API_KEY",
  "AI_GATEWAY_API_KEY",
  "CLOUDFLARE_API_KEY",
  "ANT_LING_API_KEY",
  "AWS_ACCESS_KEY_ID",
  "AWS_SECRET_ACCESS_KEY",
  "AWS_SESSION_TOKEN",
  "AWS_BEARER_TOKEN_BEDROCK",
  "XIAOMI_API_KEY",
  "XIAOMI_TOKEN_PLAN_CN_API_KEY",
  "XIAOMI_TOKEN_PLAN_AMS_API_KEY",
  "XIAOMI_TOKEN_PLAN_SGP_API_KEY",
  "QWEN_TOKEN_PLAN_API_KEY",
  "QWEN_TOKEN_PLAN_CN_API_KEY",
  "QWEN_TOKEN_PLAN_TEAM_API_KEY",
  "QWEN_TOKEN_PLAN_TEAM_CN_API_KEY",
  "QWEN_TOKEN_PLAN_INDIVIDUAL_API_KEY",
  "QWEN_TOKEN_PLAN_INDIVIDUAL_CN_API_KEY",
]);

export function buildToolEnv(extraDenied?: ReadonlySet<string>, source: NodeJS.ProcessEnv = process.env): Record<string, string> {
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(source)) {
    if (v === undefined || k.startsWith("PI_") || deniedToolEnvNames.has(k) || extraDenied?.has(k)) continue;
    out[k] = v;
  }
  return out;
}

// Inlined by backend/bundle.mjs; no runtime prompt asset is needed.
declare const HUSH_SYSTEM_PROMPT: string;
const standaloneKeys = ["preamble", "cwd", "addendum", "project_context", "skills"] as const;
const promptFileLimit = 64 * 1024;
const workspaceLimit = 256 * 1024;

type Instruction = InstructionSource & { text: string; length: number; legacy: boolean };

async function readSupplement(dir: string, name: string, kind: InstructionSource["kind"], limit: number, signal?: AbortSignal): Promise<Instruction | undefined> {
  const path = join(dir, name);
  if (Buffer.byteLength(path) > 4096 || !path.isWellFormed() || /[\x00-\x1f\x7f-\x9f]/.test(path)) return;
  signal?.throwIfAborted();
  try {
    const { text, length } = await readScopedText(dir, name, limit, signal);
    // The v1 context inspector only accepts these legacy locations.
    const legacy = name === (kind === "personal" ? "APPEND_SYSTEM.md" : "AGENTS.md");
    if (text.trim()) return { kind, path, text: text.trim(), length, legacy };
  } catch { signal?.throwIfAborted(); /* Missing, unsafe, or invalid text. */ }
}

async function personalContext(profileDir: string, signal?: AbortSignal) {
  const profile = await realpath(profileDir).catch(() => undefined);
  if (!profile) return [];
  const files = await Promise.all([
    readSupplement(profile, "APPEND_SYSTEM.md", "personal", promptFileLimit, signal),
    readSupplement(profile, "AGENTS.md", "personal", promptFileLimit, signal),
    readSupplement(dirname(profile), ".agents/AGENTS.md", "personal", promptFileLimit, signal),
  ]);
  return files.filter(file => file !== undefined);
}

// Both generation and the inspector project this same ordered resolution. Do
// not read cached prompt bytes, Pi resources or private provider configuration.
async function standaloneInstructions(profileDir: string, cwd: string, includeWorkspace: boolean, signal?: AbortSignal) {
  const [files, parents] = await Promise.all([
    personalContext(profileDir, signal),
    includeWorkspace ? workspaceAncestors(cwd, signal) : [],
  ]);
  const seen = new Set(files.map(file => file.path));
  let remaining = workspaceLimit;
  // Only issue parallel probes when every file in the batch can fit even
  // at the maximum size. Commit results in the original precedence order.
  const paths = parents.reverse().flatMap(dir => ["AGENTS.md", ".agents/AGENTS.md"].map(name => ({ dir, name })));
  for (let i = 0; i < paths.length && remaining;) {
    const width = Math.max(1, Math.min(4, Math.floor(remaining / promptFileLimit)));
    const batch = paths.slice(i, i + width);
    const results = await Promise.all(batch.map(({ dir, name }) => seen.has(join(dir, name)) ? undefined :
      readSupplement(dir, name, "workspace", Math.min(promptFileLimit, remaining), signal)));
    for (const file of results) {
      if (!file || seen.has(file.path)) continue;
      remaining -= file.length;
      seen.add(file.path);
      files.push(file);
    }
    i += width;
  }
  return files;
}

function renderInstruction({ path, text }: Instruction) {
  return `### ${JSON.stringify(path)}\n\n${text}`;
}

async function standalonePromptSections(profileDir: string, cwd: string, workspace: string | undefined, signal?: AbortSignal,
    catalog?: Pick<StandaloneSkills, "promptCatalog">): Promise<Record<string, string>> {
  const [sources, skills] = await Promise.all([
    standaloneInstructions(profileDir, workspace ?? cwd, workspace !== undefined, signal),
    catalog?.promptCatalog(workspace ?? cwd, workspace !== undefined, signal),
  ]);
  const personal = sources.filter(s => s.kind === "personal").map(s => basename(s.path) === "APPEND_SYSTEM.md" ? s.text : renderInstruction(s));
  const files = sources.filter(s => s.kind === "workspace").map(renderInstruction);
  return {
    preamble: HUSH_SYSTEM_PROMPT.trimEnd(),
    cwd: `Working directory: ${JSON.stringify(cwd)}`,
    ...(personal.length && { addendum: `## Personal instructions\n\n${personal.join("\n\n")}` }),
    ...(files.length && { project_context: `## Workspace context\n\n${files.join("\n\n")}` }),
    ...(skills && { skills }),
  };
}

export class LocalEnvironment extends NodeExecutionEnv {
  constructor(cwd: string, readonly requestedCwd = cwd, private readonly deniedEnv?: ReadonlySet<string>) { super({ cwd }); }

  override exec(command: string | readonly string[], options: ShellExecOptions | undefined, ctx: Context) {
    const env = { ...buildToolEnv(this.deniedEnv), ...options?.env };
    if (!isObservingTelemetry(ctx?.telemetry)) {
      return super.exec(command, { ...options, inheritEnv: false, env }, ctx);
    }
    const startedAtMs = Date.now();
    const startMono = performance.now();
    return traceHushIn(
      "hush.shell.exec",
      {
        is_argv: Array.isArray(command),
        has_timeout: options?.timeout !== undefined,
        ...(options?.timeout !== undefined ? { timeout_sec: options.timeout } : {}),
        has_spill: options?.spill !== undefined,
        started_at_ms: startedAtMs,
      },
      async (execCtx) => {
        execCtx.telemetry.addEvent("hush.shell.start", { started_at_ms: startedAtMs });
        let firstOutputAtMs: number | undefined;
        let lastOutputAtMs: number | undefined;
        let firstOutputMono: number | undefined;
        let lastOutputMono: number | undefined;
        let longestSilenceMs = 0;
        let stdoutBytes = 0;
        let stderrBytes = 0;
        let outputChunks = 0;

        const callerOnOutput = options?.onOutput;
        const observedOnOutput: NonNullable<ShellExecOptions["onOutput"]> = (text, callbackCtx, info) => {
          const nowMono = performance.now();
          const nowWall = Date.now();
          const chunkBytes = Buffer.byteLength(text, "utf8") + (info.skipped?.bytes ?? 0);
          if (info.stream === "stderr") stderrBytes += chunkBytes;
          else stdoutBytes += chunkBytes;
          outputChunks += 1;
          if (firstOutputMono === undefined) {
            firstOutputMono = nowMono;
            firstOutputAtMs = nowWall;
          } else if (lastOutputMono !== undefined) {
            const gap = Math.max(0, nowMono - lastOutputMono);
            if (gap > longestSilenceMs) longestSilenceMs = gap;
          }
          lastOutputMono = nowMono;
          lastOutputAtMs = nowWall;
          callerOnOutput?.(text, callbackCtx, info);
        };

        let result: Awaited<ReturnType<NodeExecutionEnv["exec"]>>;
        try {
          result = await super.exec(
            command,
            { ...options, inheritEnv: false, env, onOutput: observedOnOutput },
            execCtx,
          );
        } catch (error) {
          execCtx.telemetry.setStatus({
            status: "error",
            error: { name: "Error", message: "shell_exec_error" },
          });
          throw error;
        }
        const endMono = performance.now();
        const durationMs = Math.max(0, endMono - startMono);
        const outcome: HushShellExecOutcome = result.ok ? "exit" : result.error.code;
        const spilled = result.ok
          ? result.value.spillPath !== undefined
          : result.error.spillPath !== undefined;

        execCtx.telemetry.setAttributes({
          outcome,
          duration_ms: durationMs,
          stdout_bytes: stdoutBytes,
          stderr_bytes: stderrBytes,
          output_bytes: stdoutBytes + stderrBytes,
          output_chunks: outputChunks,
          longest_silence_ms: longestSilenceMs,
          spilled,
          ...(result.ok ? { exit_code: result.value.exitCode } : {}),
          ...(firstOutputAtMs !== undefined ? { first_output_at_ms: firstOutputAtMs } : {}),
          ...(lastOutputAtMs !== undefined ? { last_output_at_ms: lastOutputAtMs } : {}),
          ...(firstOutputMono !== undefined ? { first_output_ms: Math.max(0, firstOutputMono - startMono) } : {}),
          ...(lastOutputMono !== undefined ? { last_output_ms: Math.max(0, lastOutputMono - startMono) } : {}),
          ...(lastOutputMono !== undefined ? { exit_after_last_output_ms: Math.max(0, endMono - lastOutputMono) } : {}),
        });
        if (!result.ok) {
          execCtx.telemetry.setStatus({
            status: "error",
            error: { name: "ExecutionError", message: result.error.code },
          });
        }
        return result;
      },
      ctx,
    );
  }
}

export class StandaloneResources {
  constructor(private readonly cwd: string, private readonly agentDir: string,
      private readonly catalog?: Pick<StandaloneSkills, "promptCatalog">) {}

  directory(cwd?: string) { return resolve(this.cwd, cwd ?? "."); }

  async instructionSources(cwd: string, includeWorkspace: boolean, includeExtended: boolean, signal: AbortSignal): Promise<InstructionSource[]> {
    const sources = await standaloneInstructions(this.agentDir, cwd, includeWorkspace, signal);
    signal.throwIfAborted();
    return sources.filter(source => includeExtended || source.legacy).map(({ kind, path }) => ({ kind, path }));
  }

  async promptSections(cwd: string, includeWorkspace = true, signal?: AbortSignal,
      { workspaceAuthorized = false, includeSkills = false, telemetry }: {
        workspaceAuthorized?: boolean;
        includeSkills?: boolean;
        telemetry?: TelemetryContext;
      } = {}) {
    const assemble = async () => {
      const physical = includeWorkspace && !workspaceAuthorized ? await realpath(cwd).catch(() => undefined) : cwd;
      return standalonePromptSections(this.agentDir, cwd, includeWorkspace ? physical : undefined, signal, includeSkills ? this.catalog : undefined);
    };
    if (!isObservingTelemetry(telemetry)) return assemble();
    return startHushSpan(
      telemetry,
      "hush.resources.prompt_sections",
      {
        include_workspace: includeWorkspace,
        workspace_authorized: workspaceAuthorized,
        include_skills: includeSkills,
      },
      async (ctx) => {
        try {
          const sections = await assemble();
          ctx.telemetry.setAttributes({
            section_count: Object.keys(sections).length,
            has_addendum: sections.addendum !== undefined,
            has_project_context: sections.project_context !== undefined,
            has_skills: sections.skills !== undefined,
          });
          return sections;
        } catch (error) {
          const aborted = signal?.aborted || (error instanceof Error && error.name === "AbortError");
          ctx.telemetry.setStatus({
            status: "error",
            error: {
              name: aborted ? "AbortError" : (error instanceof Error ? (error.name || "Error") : "Error"),
              message: aborted ? "aborted" : "prompt_sections_error",
            },
          });
          throw error;
        }
      },
    );
  }

  extension(getHarness: () => Harness | undefined, requireWorkspaceEnv = false) {
    type Input = Parameters<PromptSection["render"]>[0];
    const prepared = new WeakMap<Input, Promise<Record<string, string>>>();
    const render = (input: Input, ctx: Context) => {
      const cwd = requireWorkspaceEnv && input.env?.cwd || this.directory(input.agent.cwd);
      // Generation can continue without an env after revocation, but must not
      // read fresh workspace instructions on that path.
      return this.promptSections(cwd, !requireWorkspaceEnv || !!input.env, ctx.abortSignal, {
        workspaceAuthorized: requireWorkspaceEnv,
        includeSkills: !!input.env && input.agent.tools.some(tool => tool.name === loadSkillName),
        telemetry: ctx.telemetry,
      });
    };
    return defineExtension({
      name: "hush-standalone-prompt",
      hooks: [environmentPrompt(getHarness)],
      sections: standaloneKeys.map(key => section(key, async (input, ctx) => {
        let sections = prepared.get(input);
        if (!sections) prepared.set(input, sections = render(input, ctx));
        return (await sections)[key];
      }, { tag: false })),
    });
  }
}
