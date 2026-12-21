import { dirname, isAbsolute, join } from "node:path";
import { StdioTransport, StreamableHttpTransport, validateMcpServerConfig, type McpProtocolMode, type McpTransport } from "@earendil-works/pi-mcp";
import { object } from "../../server/src/wire.js";
import { BackendError } from "./config.js";
import { configValue, referencedEnvVars } from "./config-value.js";
import { readProfileJSON } from "./profile-json.js";
import { buildToolEnv } from "./resources.js";

export interface McpServer {
  name: string;
  description?: string;
  protocol?: McpProtocolMode;
  timeoutMs: number;
  transport(): McpTransport;
}

function invalid(): never { throw new BackendError("configuration"); }

function resolveValues(raw: Record<string, string> = {}, secretVars?: Set<string>) {
  return Object.fromEntries(Object.entries(raw).map(([key, text]) => {
    if (secretVars) for (const name of referencedEnvVars(text)) secretVars.add(name);
    const value = configValue(text);
    if (value === undefined || value.includes("\0")) invalid();
    return [key, value];
  }));
}

export interface ReadMcpServersOptions {
  readonly deniedEnv?: ReadonlySet<string>;
  readonly secretVars?: Set<string>;
}

function collectRawMcpSecretVars(rawServers: Record<string, unknown>, target: Set<string>) {
  for (const raw of Object.values(rawServers)) {
    if (!object(raw)) continue;
    for (const field of ["env", "headers"] as const) {
      const map = raw[field];
      if (!object(map)) continue;
      for (const value of Object.values(map)) {
        if (typeof value !== "string") continue;
        for (const name of referencedEnvVars(value)) target.add(name);
      }
    }
  }
}

// Only the backend owner's private profile can name an executable or endpoint.
// Server descriptions, unlike the rest of the configuration, go to the model.
export async function readMcpServers(agentDir: string, options?: ReadMcpServersOptions): Promise<McpServer[]> {
  const file = await readProfileJSON(join(agentDir, "mcp.json"), 256 * 1024);
  if (!file) return [];
  if (!object(file.mcpServers) || Object.keys(file).some(key => key !== "mcpServers")) invalid();
  const referenced = new Set<string>();
  // Pre-scan every entry (including disabled ones) and publish to secretVars
  // before validation can throw so a later invalid entry never fails open.
  collectRawMcpSecretVars(file.mcpServers, referenced);
  for (const name of referenced) options?.secretVars?.add(name);
  const entries = Object.entries(file.mcpServers);
  if (entries.length > 32) invalid();
  const combinedDenied = new Set<string>(options?.deniedEnv);
  type PendingStdio = { common: Omit<McpServer, "transport">; command: string; args: string[]; cwd: string; resolvedEnv: Record<string, string> };
  const pending: (McpServer | PendingStdio)[] = [];
  const namespaces = new Set<string>();
  for (const [name, raw] of entries) {
    const entry = validateMcpServerConfig(name, raw);
    if (entry.kind === "invalid") invalid();
    const fields = entry.kind === "stdio" ? ["command", "args", "cwd", "env"] : ["url", "headers"];
    const allowed = ["type", "enabled", "description", "protocol", "timeout", ...fields];
    if (Object.keys(entry.config).some(key => !allowed.includes(key))) invalid();
    const { enabled, description, protocol, timeout = 60 } = entry.config;
    if (enabled === false) continue;
    // Keep mcp__<server>__ unambiguous even after Pi sanitizes and shortens tool names.
    const namespace = name.replaceAll("-", "_");
    if (namespace.length > 40 || namespace.includes("__") || namespace.endsWith("_") || namespaces.has(namespace) ||
        timeout > 600 || timeout < 0.001 || (description?.length ?? 0) > 512) invalid();
    namespaces.add(namespace);
    const common = { name, description, protocol, timeoutMs: Math.ceil(timeout * 1000) };
    if (entry.kind === "stdio") {
      const { command, args = [], cwd = dirname(agentDir), env } = entry.config;
      if (!command.trim() || !isAbsolute(cwd) || [command, cwd, ...args].some(s => s.includes("\0")) ||
          Object.keys(env ?? {}).some(key => !/^[A-Za-z_]\w*$/.test(key))) invalid();
      pending.push({ common, command, args, cwd, resolvedEnv: resolveValues(env, referenced) });
    } else {
      const url = new URL(entry.config.url);
      if (url.username || url.password) invalid();
      const headers = resolveValues(entry.config.headers, referenced);
      try { new Headers(headers); } catch { invalid(); }
      pending.push({ ...common, transport: () => new StreamableHttpTransport({ url, headers, openGetStream: false,
        // Don't forward credentials on redirect. Also bound notifications and
        // response streams that outlive a cancelled JSON-RPC request.
        fetch: (input, init) => {
          const limit = AbortSignal.timeout(common.timeoutMs);
          const signal = init?.signal ? AbortSignal.any([init.signal, limit]) : limit;
          return fetch(input, { ...init, redirect: "error", signal });
        },
      }) });
    }
  }
  for (const name of referenced) {
    combinedDenied.add(name);
    options?.secretVars?.add(name);
  }
  return pending.map(item => "transport" in item ? item : {
    ...item.common,
    transport: () => new StdioTransport({
      command: item.command, args: item.args, cwd: item.cwd,
      env: { ...buildToolEnv(combinedDenied), ...item.resolvedEnv },
      inheritEnv: false,
    }),
  });
}
