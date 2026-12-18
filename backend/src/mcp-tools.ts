import { createHash } from "node:crypto";
import type { Models, Tool } from "@earendil-works/pi-ai";
import type { AgentState, TaskId, ToolRegistration, Tx } from "@earendil-works/pi-durable";
import { createMcpToolName, isMcpInputSchemaDeclarable, normalizeMcpInputSchema, type Tool as ServerTool } from "@earendil-works/pi-mcp";
import { compile } from "@earendil-works/pi-schema";
import { jsonSchema2020 } from "../../server/src/validators.js";
import { object } from "../../server/src/wire.js";

export const searchName = "mcp_search";
export const isMcpTool = (name: string) => name === searchName || name.startsWith("mcp__");
export type McpTool = ToolRegistration<Record<string, unknown>>;

// Durable resolves a tool by name again when its task runs. Bind the call to
// the declaration in the issuing generation, not a later registry snapshot.
export const mcpOfferMemo = "hush.mcp.offer";
export const mcpFingerprint = ({ name, description, parameters }: Tool) =>
  createHash("sha256").update(JSON.stringify([name, description, parameters])).digest("base64url");

export async function matchesMcpOffer(tx: Tx, taskId: TaskId, tool: Tool) {
  const owner = (await tx.task(taskId))?.owner;
  const offer = owner !== undefined && (await tx.task(owner))?.memos?.[mcpOfferMemo];
  return object(offer) && offer[tool.name] === mcpFingerprint(tool);
}

function inputSchema(schema: ServerTool["inputSchema"]) {
  try {
    const parameters = normalizeMcpInputSchema(schema);
    if (schema.type === null || parameters.type !== "object" || !object(parameters.properties) ||
        Buffer.byteLength(JSON.stringify(parameters)) > 32 * 1024 || !isMcpInputSchemaDeclarable(parameters) ||
        !jsonSchema2020(parameters)) return;
    // The meta-schema checks keyword shapes. Also reject bad references and
    // patterns using the same schema compiler as Durable's argument checks.
    compile(parameters);
    return parameters;
  } catch { return; }
}

export function registrations(server: string, tools: ServerTool[], execute: (name: string, registered: string) => McpTool["execute"]) {
  const registered: McpTool[] = [];
  const names = new Set<string>();
  for (const tool of tools.toSorted((a, b) => a.name < b.name ? -1 : a.name > b.name ? 1 : 0)) {
    if (!tool.name || tool.name.length > 256) continue;
    const parameters = inputSchema(tool.inputSchema);
    if (!parameters) continue;
    // Pi hashes the original server/tool pair. Reserve its suffix and hash
    // both spellings of ambiguous server names, even across config changes.
    const name = createMcpToolName(server, tool.name, () => /[-_]/.test(server) || /[^A-Za-z0-9_]|_[a-f0-9]{8}$/.test(tool.name));
    if (names.has(name)) throw new Error("Duplicate MCP tool name");
    names.add(name);
    registered.push({
      name, parameters, description: typeof tool.description === "string" && tool.description ? tool.description.slice(0, 4096) : tool.name,
      callers: ["model"], deferred: true, replay: "unsafe", executionMode: "sequential",
      outputLimits: { maxBytes: 20 * 1024, maxLines: 500 }, execute: execute(tool.name, name),
    });
  }
  return registered;
}

// Reserve at most an estimated eighth of the window, capped even on large
// models. Count UTF-8 bytes at 3 per token (Pi estimates 3.5 chars/token),
// including descriptions, the loader and some room for provider wrappers.
export function mcpSelection(models: Models, model: AgentState["model"], search: Tool | undefined,
    previous: Tool[], page: Tool[] = []) {
  const window = model && models.getModel(model.provider, model.modelId)?.contextWindow;
  let remaining = Math.min(48 * 1024, Math.floor((window ?? 128_000) * 3 / 8));
  const take = ({ name, description, parameters }: Tool) => {
    const bytes = Buffer.byteLength(JSON.stringify({ name, description, parameters })) + 64;
    if (bytes > remaining) return false;
    remaining -= bytes;
    return true;
  };
  const loader = search && take(search);
  const loaded: string[] = [], kept: string[] = [];
  // Prefer the best matches on this page. Then fit older selections, newest
  // first, restoring their original order for Durable's additive prompt.
  for (const tool of page) {
    if (!take(tool)) break;
    loaded.push(tool.name);
  }
  for (const tool of previous.toReversed()) {
    if (kept.length + loaded.length >= 16) break;
    if (!loaded.includes(tool.name) && take(tool)) kept.push(tool.name);
  }
  return { loader, loaded, keep: [...kept.reverse(), ...loaded] };
}
