import { constants } from "node:fs";
import { open } from "node:fs/promises";
import type { JsonValue } from "@earendil-works/chord/delta";
import type { Extension, ToolExecutionResult, ToolRegistration } from "@earendil-works/pi-durable";

export const defaultBashTimeoutSec = 300;

const codingOrder = ["read", "bash", "edit", "write"];
const maxEditDiffBytes = 8 * 1024;
const maxEditDiffLines = 160;
const bashHeadBytes = 15 * 1024;
const bashTailBytes = 30 * 1024;
const bashHeadLines = 600;
const bashTailLines = 1250;

// Collapse carriage-return progress overwrites (e.g. "10%\r50%\r100%\n" -> "100%\n")
// while preserving standard CRLF ("\r\n") line endings as "\n".
export function collapseProgressBars(text: string): string {
  if (!text.includes("\r")) return text;
  const normalized = text.replace(/\r\n/g, "\n");
  if (!normalized.includes("\r")) return normalized;
  return normalized.split("\n").map(line => {
    if (!line.includes("\r")) return line;
    const segments = line.split("\r");
    // Keep the last non-empty overwrite segment (or empty if all segments were blank).
    for (let i = segments.length - 1; i >= 0; i--) {
      if (segments[i] !== "") return segments[i]!;
    }
    return "";
  }).join("\n");
}

function takeHead(text: string, maxBytes: number, maxLines: number): string {
  const lines = text.split("\n");
  const kept: string[] = [];
  let bytes = 0;
  for (const line of lines) {
    if (kept.length >= maxLines) break;
    const cost = Buffer.byteLength(line) + (kept.length ? 1 : 0);
    if (bytes + cost > maxBytes) {
      if (!kept.length) kept.push(Buffer.from(line).subarray(0, maxBytes).toString("utf8").toWellFormed());
      break;
    }
    kept.push(line);
    bytes += cost;
  }
  return kept.join("\n");
}

function takeTail(text: string, maxBytes: number, maxLines: number): string {
  const lines = text.split("\n");
  const kept: string[] = [];
  let bytes = 0;
  for (let i = lines.length - 1; i >= 0; i--) {
    if (kept.length >= maxLines) break;
    const line = lines[i]!;
    const cost = Buffer.byteLength(line) + (kept.length ? 1 : 0);
    if (bytes + cost > maxBytes) {
      if (!kept.length) kept.push(Buffer.from(line).subarray(Math.max(0, Buffer.byteLength(line) - maxBytes)).toString("utf8").toWellFormed());
      break;
    }
    kept.push(line);
    bytes += cost;
  }
  kept.reverse();
  return kept.join("\n");
}

async function readHeadFromFile(path: string, maxBytes: number): Promise<string | undefined> {
  let handle;
  try { handle = await open(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK); }
  catch { return undefined; }
  try {
    const info = await handle.stat();
    if (!info.isFile() || info.size === 0) return undefined;
    const size = Math.min(info.size, maxBytes);
    const buf = Buffer.alloc(size);
    let offset = 0;
    while (offset < size) {
      const { bytesRead } = await handle.read(buf, offset, size - offset, offset);
      if (!bytesRead) break;
      offset += bytesRead;
    }
    return buf.subarray(0, offset).toString("utf8").toWellFormed();
  } catch {
    return undefined;
  } finally {
    await handle.close().catch(() => {});
  }
}

export async function formatHeadTailOutput(tailText: string, fullOutputPath?: string): Promise<string> {
  const cleanTail = collapseProgressBars(tailText);
  const tailSlice = takeTail(cleanTail, bashTailBytes, bashTailLines);
  if (!fullOutputPath) return tailSlice;
  // Read slightly more than bashHeadBytes so progress-bar collapsing still leaves a full head slice.
  const rawHead = await readHeadFromFile(fullOutputPath, bashHeadBytes * 2);
  if (!rawHead) return tailSlice;
  const headSlice = takeHead(collapseProgressBars(rawHead), bashHeadBytes, bashHeadLines);
  if (!headSlice || headSlice === tailSlice || tailSlice.startsWith(headSlice)) return tailSlice;
  return `${headSlice}\n\n[... middle output omitted; full output: ${fullOutputPath} ...]\n\n${tailSlice}`;
}

export function formatEditDiff(diff: string): string {
  const lines = diff.split("\n");
  const kept: string[] = [];
  let bytes = 0, truncated = false;
  for (const line of lines) {
    if (kept.length >= maxEditDiffLines) { truncated = true; break; }
    const cost = Buffer.byteLength(line) + (kept.length ? 1 : 0);
    if (bytes + cost > maxEditDiffBytes) { truncated = true; break; }
    kept.push(line);
    bytes += cost;
  }
  return truncated ? `${kept.join("\n")}\n[diff truncated]` : kept.join("\n");
}

function wrapBash(tool: ToolRegistration): ToolRegistration {
  return {
    ...tool,
    description: `Execute a bash command in the workspace. Returns combined stdout and stderr (truncated to head+tail if over 2000 lines or 50KB, full output saved to a temp file). Default timeout: ${defaultBashTimeoutSec}s; pass timeout in seconds to override.`,
    execute: async (args, api, ctx) => {
      const input = args && typeof args === "object" ? args as { command: string; timeout?: number } : undefined;
      const effectiveArgs = input && input.timeout === undefined ? { ...input, timeout: defaultBashTimeoutSec } : args;
      const res = await tool.execute(effectiveArgs, api, ctx) as ToolExecutionResult;
      const so = res.structuredOutput && typeof res.structuredOutput === "object" && !Array.isArray(res.structuredOutput)
        ? res.structuredOutput as Record<string, JsonValue>
        : undefined;
      if (!so || typeof so.output !== "string") return res;
      if (so.truncated === true && typeof so.fullOutputPath === "string") {
        const combined = await formatHeadTailOutput(so.output, so.fullOutputPath);
        return {
          ...res,
          output: [{ type: "text", text: combined }],
          structuredOutput: { ...so, output: combined },
        };
      }
      if (so.output.includes("\r")) {
        const cleaned = collapseProgressBars(so.output);
        if (cleaned !== so.output) {
          return {
            ...res,
            output: cleaned ? [{ type: "text", text: cleaned }] : [],
            structuredOutput: { ...so, output: cleaned },
          };
        }
      }
      return res;
    },
  };
}

function wrapEdit(tool: ToolRegistration): ToolRegistration {
  return {
    ...tool,
    description: "Replace exact text in one file (supports multiple edits in one call). Keep replacements small; returns a diff.",
    execute: async (args, api, ctx) => {
      const res = await tool.execute(args, api, ctx) as ToolExecutionResult;
      if (res.isError) return res;
      const diff = res.details && typeof res.details === "object" && typeof (res.details as { diff?: unknown }).diff === "string"
        ? (res.details as { diff: string }).diff : undefined;
      if (!diff || !res.output?.length) return res;
      const first = res.output[0];
      if (first?.type !== "text") return res;
      return {
        ...res,
        output: [{ type: "text", text: `${first.text}\n\n${formatEditDiff(diff)}` }, ...res.output.slice(1)],
      };
    },
  };
}

function wrapRead(tool: ToolRegistration): ToolRegistration {
  return {
    ...tool,
    execute: async (args, api, ctx) => {
      const res = await tool.execute(args, api, ctx) as ToolExecutionResult;
      if (res.isError || !res.output?.length) return res;
      const hasImage = res.output.some(block => block.type === "image");
      const path = args && typeof args === "object" && typeof (args as { path?: unknown }).path === "string"
        ? (args as { path: string }).path : undefined;
      if (!hasImage || !path) return res;
      return {
        ...res,
        output: [{ type: "text", text: `Image file: ${path}` }, ...res.output],
      };
    },
  };
}

export function customizeCodingTools(base: Extension): Extension {
  return {
    ...base,
    tools: [...(base.tools ?? [])]
      .sort((a, b) => codingOrder.indexOf(a.name) - codingOrder.indexOf(b.name))
      .map(tool => {
        if (tool.name === "bash") return wrapBash(tool as ToolRegistration);
        if (tool.name === "edit") return wrapEdit(tool as ToolRegistration);
        if (tool.name === "read") return wrapRead(tool as ToolRegistration);
        return tool;
      }),
  };
}
