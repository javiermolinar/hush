import { constants } from "node:fs";
import { open } from "node:fs/promises";
import type { JsonValue } from "@earendil-works/chord/delta";
import type { Extension, ToolExecutionResult, ToolRegistration } from "@earendil-works/pi-durable";

export const defaultBashTimeoutSec = 300;

const codingOrder = ["read", "bash", "edit", "write"];
// An edit diff run keeps this many lines at each end when its middle is elided.
const runEnds = 2;
const bashHeadBytes = 15 * 1024;
const bashTailBytes = 30 * 1024;
const bashHeadLines = 600;
const bashTailLines = 1250;
// Read twice the head budget so progress-bar collapsing still leaves a full head.
const spillReadBytes = 2 * bashHeadBytes;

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

// Whole lines from the head or the tail of text, within both budgets. A first
// line over the byte budget on its own is cut to its first or last maxBytes
// bytes; decoding turns a split character into U+FFFD, never a lone surrogate.
function takeLines(text: string, from: "head" | "tail", maxBytes: number, maxLines: number): string {
  const lines = text.split("\n");
  if (from === "tail") lines.reverse();
  const kept: string[] = [];
  let bytes = 0;
  for (const line of lines) {
    if (kept.length >= maxLines) break;
    const cost = Buffer.byteLength(line) + (kept.length ? 1 : 0);
    if (bytes + cost > maxBytes) {
      if (!kept.length) {
        const buf = Buffer.from(line);
        kept.push((from === "head" ? buf.subarray(0, maxBytes) : buf.subarray(buf.length - maxBytes)).toString("utf8"));
      }
      break;
    }
    kept.push(line);
    bytes += cost;
  }
  if (from === "tail") kept.reverse();
  return kept.join("\n");
}

// The spill file holds the whole output, and the retained tail is its end.
// Decoding never undercounts the tail's bytes, so a read that stops before
// them cannot repeat the tail. An output that fits in one read comes back whole.
async function readSpill(path: string, retainedBytes: number): Promise<{ text: string; whole: boolean } | undefined> {
  let handle;
  try { handle = await open(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK); }
  catch { return undefined; }
  try {
    const info = await handle.stat();
    if (!info.isFile() || info.size <= retainedBytes) return undefined;
    const whole = info.size <= retainedBytes + spillReadBytes;
    const size = whole ? info.size : spillReadBytes;
    const buf = Buffer.alloc(size);
    for (let offset = 0; offset < size;) {
      const { bytesRead } = await handle.read(buf, offset, size - offset, offset);
      if (!bytesRead) return undefined;
      offset += bytesRead;
    }
    const text = buf.toString("utf8");
    if (whole) return { text, whole };
    // The read stops inside the omitted middle: keep whole lines.
    const end = text.lastIndexOf("\n");
    return { text: end < 0 ? text : text.slice(0, end), whole };
  } catch {
    return undefined;
  } finally {
    await handle.close().catch(() => {});
  }
}

// The head and tail of a spilled bash output. Undefined keeps the harness's
// retained tail and its truncation warning.
export async function formatHeadTailOutput(tailText: string, fullOutputPath: string): Promise<string | undefined> {
  const spill = await readSpill(fullOutputPath, Buffer.byteLength(tailText));
  if (!spill) return undefined;
  const marker = `[... middle output omitted; full output: ${fullOutputPath} ...]`;
  if (spill.whole) {
    // Collapsing progress bars can make the whole output fit (the head, a
    // newline and the tail). Otherwise both halves come from one text that
    // exceeds them together, so the marker always stands for omitted output.
    const full = collapseProgressBars(spill.text);
    if (Buffer.byteLength(full) <= bashHeadBytes + 1 + bashTailBytes && full.split("\n").length <= bashHeadLines + bashTailLines) return full;
    return `${takeLines(full, "head", bashHeadBytes, bashHeadLines)}\n\n${marker}\n\n${takeLines(full, "tail", bashTailBytes, bashTailLines)}`;
  }
  const head = takeLines(collapseProgressBars(spill.text), "head", bashHeadBytes, bashHeadLines);
  if (!head) return undefined;
  return `${head}\n\n${marker}\n\n${takeLines(collapseProgressBars(tailText), "tail", bashTailBytes, bashTailLines)}`;
}

type EditText = { oldText: string; newText: string };
// A removed or added line of pi's edit diff: its sign, padded line number and one space.
const changedLine = /^[-+] *\d+ /;
// Text with pi's line endings between newlines, so one such text found in
// another starts and ends at line boundaries there.
const wholeLines = (text: string) => `\n${text.replace(/\r\n?/g, "\n")}\n`;

// pi's edit diff repeats the call's text as numbered `-` (oldText) and `+`
// (newText) lines. Shorten a long run to its ends when the omitted lines are
// whole lines of one edit's text, so the model loses only lines it sent. A
// loose match shows the file's real text in `-` lines; such a run stays whole.
export function formatEditDiff(diff: string, edits: readonly EditText[]): string {
  const sent = { "-": edits.map(e => wholeLines(e.oldText)), "+": edits.map(e => wholeLines(e.newText)) };
  const lines = diff.split("\n"), out: string[] = [];
  for (let i = 0; i < lines.length;) {
    const sign = lines[i]![0];
    let end = i + 1;
    if (sign === "-" || sign === "+") while (end < lines.length && lines[end]![0] === sign) end++;
    const run = lines.slice(i, end);
    const marker = (sign === "-" || sign === "+") && elision(run, sent[sign]);
    if (marker) out.push(...run.slice(0, runEnds), marker, ...run.slice(-runEnds));
    else for (const line of run) out.push(line);
    i = end;
  }
  return out.join("\n");
}

// The marker line standing for a run's middle, when the run is long and its
// middle lines are consecutive whole lines of one of the texts the call sent.
function elision(run: readonly string[], sent: readonly string[]): string | undefined {
  const prefix = changedLine.exec(run[0]!)?.[0];
  if (!prefix || run.length <= 2 * runEnds + 1) return undefined;
  const middle = wholeLines(run.slice(runEnds, -runEnds).map(line => line.replace(changedLine, "")).join("\n"));
  if (!sent.some(text => text.includes(middle))) return undefined;
  return `${prefix[0]}${" ".repeat(prefix.length - 2)} … ${run.length - 2 * runEnds} lines as sent …`;
}

// The call's edits. The harness runs pi's prepareArguments first, which
// turns a single edit, a JSON string or top-level oldText/newText into this array.
function sentEdits(args: unknown): EditText[] {
  const edits = args && typeof args === "object" ? (args as { edits?: unknown }).edits : undefined;
  return Array.isArray(edits) ? edits.filter((edit): edit is EditText => !!edit && typeof edit === "object" &&
    typeof (edit as EditText).oldText === "string" && typeof (edit as EditText).newText === "string") : [];
}

// pi describes its timeout parameter as having no default; state the injected one.
function withTimeoutDefault(parameters: object): object {
  const { properties } = parameters as { properties?: Record<string, object> };
  if (!properties?.timeout) return parameters;
  const timeout = { ...properties.timeout, description: `Timeout in seconds (default ${defaultBashTimeoutSec})` };
  return { ...parameters, properties: { ...properties, timeout } };
}

const bashTimeoutError = /^Command timed out after (.+) seconds$/;

// Tokenize a single simple shell command. Returns undefined on any shell
// operator (pipes, redirects, chaining, subshells, substitutions, heredocs,
// newlines, or unterminated quotes) so only plain single commands match.
function parseSimpleShellCommand(command: string): string[] | undefined {
  const trimmed = command.trim();
  if (!trimmed || trimmed.includes("\n") || trimmed.includes("\r")) return undefined;
  const tokens: string[] = [];
  let current = "";
  let inToken = false;
  let quote: "'" | '"' | undefined;
  for (let i = 0; i < trimmed.length; i++) {
    const ch = trimmed[i]!;
    if (quote === "'") {
      if (ch === "'") quote = undefined;
      else current += ch;
      continue;
    }
    if (quote === '"') {
      if (ch === '"') {
        quote = undefined;
      } else if (ch === "\\" && i + 1 < trimmed.length) {
        current += trimmed[++i]!;
      } else if (ch === "$" || ch === "`") {
        return undefined;
      } else {
        current += ch;
      }
      continue;
    }
    if (ch === " " || ch === "\t") {
      if (inToken) {
        tokens.push(current);
        current = "";
        inToken = false;
      }
      continue;
    }
    if (ch === "|" || ch === "&" || ch === ";" || ch === "<" || ch === ">" ||
        ch === "(" || ch === ")" || ch === "`" || ch === "$") {
      return undefined;
    }
    if (ch === "'" || ch === '"') {
      quote = ch;
      inToken = true;
      continue;
    }
    if (ch === "\\") {
      if (i + 1 >= trimmed.length) return undefined;
      current += trimmed[++i]!;
      inToken = true;
      continue;
    }
    current += ch;
    inToken = true;
  }
  if (quote) return undefined;
  if (inToken) tokens.push(current);
  return tokens.length ? tokens : undefined;
}

const simpleReadFlags = new Set(["-n", "--lines"]);
const simpleSearchBoolFlags = new Set([
  "n", "i", "I", "H", "l", "F", "E", "w", "r", "R", "s", "S",
]);
const simpleSearchArgFlags = new Set(["-C", "-A", "-B", "-m", "-g", "-t", "-e"]);
const simpleSearchLongBool = new Set([
  "--line-number", "--ignore-case", "--files-with-matches", "--fixed-strings", "--smart-case",
]);
const simpleSearchLongArg = new Set([
  "--context", "--after-context", "--before-context", "--max-count", "--glob", "--type", "--regexp",
]);

export function fileToolNote(command: string): string | undefined {
  const tokens = parseSimpleShellCommand(command);
  if (!tokens?.length) return undefined;
  let idx = 0;
  // Skip plain env assignments? No — env overrides indicate custom behavior.
  const cmd = tokens[idx++]!;
  if (cmd === "cat" || cmd === "head" || cmd === "tail" || cmd === "nl") {
    const files: string[] = [];
    let endOfFlags = false;
    while (idx < tokens.length) {
      const tok = tokens[idx++]!;
      if (!endOfFlags && tok === "--") {
        endOfFlags = true;
        continue;
      }
      if (!endOfFlags && tok.startsWith("-") && tok !== "-") {
        if (cmd === "cat" && tok === "-n") continue;
        if ((cmd === "head" || cmd === "tail") && /^-\d+$/.test(tok)) continue;
        if ((cmd === "head" || cmd === "tail") && simpleReadFlags.has(tok)) {
          const val = tokens[idx++];
          if (!val || !/^[+]?\d+$/.test(val)) return undefined;
          continue;
        }
        if ((cmd === "head" || cmd === "tail") && /^--lines=[+]?\d+$/.test(tok)) continue;
        if (cmd === "nl" && (tok === "-ba" || tok === "-bt")) continue;
        return undefined;
      }
      if (tok === "-") return undefined;
      files.push(tok);
    }
    if (files.length !== 1) return undefined;
    return `[Use dedicated file tools instead of bash: prefer read, index, or codemode over ${cmd}. The command still ran.]`;
  }
  if (cmd === "grep" || cmd === "egrep" || cmd === "fgrep" || cmd === "rg") {
    let positionals = 0;
    let hasPatternFlag = false;
    let endOfFlags = false;
    while (idx < tokens.length) {
      const tok = tokens[idx++]!;
      if (!endOfFlags && tok === "--") {
        endOfFlags = true;
        continue;
      }
      if (!endOfFlags && tok.startsWith("-") && tok !== "-") {
        if (simpleSearchLongBool.has(tok)) continue;
        if (simpleSearchLongArg.has(tok)) {
          if (idx >= tokens.length) return undefined;
          if (tok === "--regexp") hasPatternFlag = true;
          idx++;
          continue;
        }
        if (tok.startsWith("--")) {
          const eq = tok.indexOf("=");
          if (eq > 0 && simpleSearchLongArg.has(tok.slice(0, eq))) {
            if (tok.slice(0, eq) === "--regexp") hasPatternFlag = true;
            continue;
          }
          return undefined;
        }
        if (simpleSearchArgFlags.has(tok)) {
          if (idx >= tokens.length) return undefined;
          if (tok === "-e") hasPatternFlag = true;
          idx++;
          continue;
        }
        if (tok.length > 1 && [...tok.slice(1)].every(flag => simpleSearchBoolFlags.has(flag))) continue;
        return undefined;
      }
      if (tok === "-") return undefined;
      positionals++;
    }
    if (!hasPatternFlag && positionals < 1) return undefined;
    return `[Use dedicated file tools instead of bash: prefer codemode (grep_files) over ${cmd}. The command still ran.]`;
  }
  return undefined;
}

async function formatBashText(
  text: string,
  truncated: boolean,
  fullOutputPath: string | undefined,
): Promise<string | undefined> {
  if (truncated) {
    // Replacing the output drops the harness's truncation warning, so only
    // do it to add a head from the spill file.
    if (typeof fullOutputPath === "string") return formatHeadTailOutput(text, fullOutputPath);
    return undefined;
  }
  if (text.includes("\r")) return collapseProgressBars(text);
  return undefined;
}

function enrichExit124Diagnostics(
  diagnostics: ToolExecutionResult["diagnostics"],
  timeoutSec: number,
): ToolExecutionResult["diagnostics"] {
  if (!diagnostics?.length) return diagnostics;
  return diagnostics.map(d =>
    d.code === "exit_code" && d.message === "Command exited with code 124"
      ? { ...d, message: `Command exited with code 124 (child process exited before the ${timeoutSec}s harness timeout)` }
      : d,
  );
}

function wrapBash(tool: ToolRegistration): ToolRegistration {
  return {
    ...tool,
    description: `Execute a bash command in the workspace. Returns combined stdout and stderr (truncated to head+tail if over 2000 lines or 50KB, full output saved to a temp file). Default timeout: ${defaultBashTimeoutSec}s; pass timeout in seconds to override.`,
    parameters: withTimeoutDefault(tool.parameters),
    execute: async (args, api, ctx) => {
      const input = args && typeof args === "object" ? args as { command: string; timeout?: number } : undefined;
      const effectiveTimeout = input?.timeout ?? defaultBashTimeoutSec;
      const effectiveArgs = input && input.timeout === undefined ? { ...input, timeout: effectiveTimeout } : args;
      let spillPath: string | undefined;
      const trackedApi = api && typeof api === "object" && typeof api.diagnostic === "function"
        ? new Proxy(api, {
          get(target, prop, receiver) {
            if (prop === "diagnostic") {
              return (diagnostic: Parameters<typeof target.diagnostic>[0]) => {
                if (diagnostic?.code === "full_output" && typeof diagnostic.message === "string") {
                  const match = /^Full output:\s*(.+)$/.exec(diagnostic.message);
                  if (match) spillPath = match[1];
                }
                return target.diagnostic(diagnostic);
              };
            }
            const value = Reflect.get(target, prop, receiver);
            return typeof value === "function" ? value.bind(target) : value;
          },
        })
        : api;
      let res: ToolExecutionResult;
      try {
        res = await tool.execute(effectiveArgs, trackedApi, ctx) as ToolExecutionResult;
      } catch (error) {
        if (ctx?.abortSignal?.aborted || !(error instanceof Error)) throw error;
        const timeoutMatch = bashTimeoutError.exec(error.message);
        const isAbort = error.message === "Command aborted";
        if (!timeoutMatch && !isAbort) throw error;
        const retained = typeof api?.retainedOutput === "function" ? api.retainedOutput() : undefined;
        const rawText = retained?.text ?? "";
        const truncated = retained?.truncated === true;
        const formatted = retained ? await formatBashText(rawText, truncated, spillPath) : undefined;
        const hasOutput = (formatted ?? rawText).length > 0;
        const suffix = hasOutput ? " Partial output captured before termination is shown above." : " No output was captured before termination.";
        const diagnostic = timeoutMatch
          ? {
            severity: "error" as const,
            code: "timeout",
            message: `Command timed out after ${timeoutMatch[1]}s (harness timeout; process terminated).${suffix}`,
          }
          : {
            severity: "error" as const,
            code: "aborted",
            message: `Command aborted before exit.${suffix}`,
          };
        // Keep output undefined when truncated without a readable spill file so
        // the harness attaches its retained tail and truncation diagnostic.
        const output = formatted !== undefined
          ? (formatted ? [{ type: "text" as const, text: formatted }] : [])
          : (retained && !truncated ? (rawText ? [{ type: "text" as const, text: rawText }] : []) : undefined);
        return {
          ...(output === undefined ? {} : { output }),
          isError: true,
          diagnostics: [diagnostic],
        };
      }
      const so = res.structuredOutput && typeof res.structuredOutput === "object" && !Array.isArray(res.structuredOutput)
        ? res.structuredOutput as Record<string, JsonValue>
        : undefined;
      if (!so || typeof so.output !== "string") return res;
      const text = await formatBashText(
        so.output,
        so.truncated === true,
        typeof so.fullOutputPath === "string" ? so.fullOutputPath : spillPath,
      );
      const note = process.env.HUSH_FILE_TOOL_NOTE === "1" && input?.command ? fileToolNote(input.command) : undefined;
      let finalText = text;
      if (note) {
        const baseText = text ?? so.output;
        finalText = baseText ? `${baseText.replace(/\n$/, "")}\n\n${note}` : note;
      }
      const diagnostics = so.exitCode === 124 ? enrichExit124Diagnostics(res.diagnostics, effectiveTimeout) : res.diagnostics;
      if (finalText !== undefined && finalText !== so.output) {
        return {
          ...res,
          output: finalText ? [{ type: "text", text: finalText }] : [],
          structuredOutput: { ...so, output: finalText },
          ...(diagnostics === res.diagnostics ? {} : { diagnostics }),
        };
      }
      if (diagnostics !== res.diagnostics) return { ...res, diagnostics };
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
        output: [{ type: "text", text: `${first.text}\n\n${formatEditDiff(diff, sentEdits(args))}` }, ...res.output.slice(1)],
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
        return tool;
      })
      .map(tool => codingOrder.includes(tool.name)
        ? { ...tool, constrainedSampling: { type: "json_schema" as const, strict: "prefer" as const } } : tool),
  };
}
