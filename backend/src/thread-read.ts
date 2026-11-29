import { AgentDoc, defineExtension, defineTool, LiveDoc, UserEntry, type ConversationId, type EntryId, type EntryRecord,
  type Harness, type TaskId, type Tx } from "@earendil-works/pi-durable";
import { environmentInputKind } from "../../server/src/client-environment.js";
import { planChatKind } from "../../server/src/plan.js";
import { withinDirectory, type ExecutionWorkspace } from "./execution-workspace.js";
import { ThreadPresentationDoc } from "./thread-presentation.js";
import { requireExecutionWorkspace } from "./execution-workspace.js";
import { workspaceDirectoryIdentity, type WorkspaceTrust } from "./workspace-trust.js";
import type { ToolPolicy } from "./tool-policy.js";

export const threadReadName = "thread_read";
const defaultLimit = 20, maxLimit = 50, pageBytes = 32 * 1024;
// Every refusal looks the same: a target's ownership, archive state, trust or
// directory is not something another thread can probe for.
const notFound = "Thread not found.";

type Row = { entryId: string; role: "user" | "assistant"; text: string };
type Page = { threadId: string; entries: Row[]; before?: string; truncated?: boolean };

const clean = (text: string) => text.toWellFormed()
  .replace(/[\p{Cc}\p{Zl}\p{Zp}\u202a-\u202e\u2066-\u2069]/gu, char => char === "\n" || char === "\t" ? char : " ");

function clip(text: string, bytes: number) {
  const raw = Buffer.from(text);
  if (raw.length <= bytes) return text;
  let offset = bytes;
  while (offset && (raw[offset]! & 0xc0) === 0x80) offset--;
  return raw.toString("utf8", 0, offset).toWellFormed() + "\n[Text truncated]";
}

// Public conversation text only: user and assistant text, with a tool call
// reduced to its name. Reasoning, tool arguments and tool output never leave.
function project(entry: EntryRecord): Row | undefined {
  const messages = entry.model ?? [], parts: string[] = [];
  let role: Row["role"] | undefined;
  for (const message of messages) {
    if (message.role !== "user" && message.role !== "assistant") continue;
    role ??= message.role;
    const blocks = typeof message.content === "string" ? [{ type: "text" as const, text: message.content }] : message.content;
    for (const block of blocks) {
      if (block.type === "text" && block.text) parts.push(block.text);
      else if (block.type === "toolCall" && message.role === "assistant") parts.push(`[tool: ${block.name}]`);
    }
  }
  if (!role || !parts.length) return undefined;
  return { entryId: String(entry.id), role, text: clean(parts.join("\n")) };
}

function page(tx: Tx, threadId: ConversationId, before: EntryId | undefined, limit: number) {
  return tx.scanEntries({ conversationId: threadId, order: "descending", ...(before && { maxEntryId: before }) }, Math.min(256, limit * 8));
}

// The newest page before `before`, returned oldest-first. The byte cap keeps
// the newest rows and marks the page truncated; `before` continues below the
// oldest row returned, so paging never skips a committed entry.
async function readPage(tx: Tx, threadId: ConversationId, before: EntryId | undefined, limit: number): Promise<Pick<Page, "entries" | "before" | "truncated">> {
  const { items } = await page(tx, threadId, before, limit);
  // `before` is exclusive: the page continues strictly below its cursor.
  const start = before !== undefined && items[0]?.id === before ? 1 : 0;
  const rows: Row[] = [];
  let bytes = 0, truncated = false;
  for (const entry of items.slice(start)) {
    const row = project(entry);
    if (!row) continue;
    const size = Buffer.byteLength(row.text);
    if (size > pageBytes) {
      rows.push({ ...row, text: clip(row.text, pageBytes) });
      truncated = true;
      break;
    }
    if (rows.length && bytes + size > pageBytes) { truncated = true; break; }
    rows.push(row);
    bytes += size;
    if (rows.length >= limit) break;
  }
  rows.reverse();
  // With no visible rows, advance past the scanned ones so paging terminates.
  const scanned = items.slice(start);
  const cursor = rows.length ? rows[0]!.entryId : scanned.length ? String(scanned.at(-1)!.id) : undefined;
  return { entries: rows, ...(cursor !== undefined && { before: cursor }), ...(truncated && { truncated: true }) };
}

// The turn a tool may read from: an ordinary placed input or a plan run
// input. Nested calls and subagent profiles never reach this.
export async function canOfferThreadRead(tx: Tx, owner: ConversationId, generation?: TaskId) {
  const { run } = await tx.doc(LiveDoc, owner);
  if (!run || !run.inputs.length || (generation !== undefined && run.taskId !== generation) ||
      (await tx.conversation(owner))?.owner) return false;
  const input = await tx.submission(run.inputs[0]!);
  if (input?.type !== "input" || input.status !== "placed" || input.conversationId !== owner) return false;
  const entry = await tx.entry(input.entry);
  return entry?.conversationId === owner && (UserEntry.is(entry) || entry.kind === environmentInputKind ||
    entry.kind === planChatKind);
}

async function target(tx: Tx, id: ConversationId, source: ExecutionWorkspace, caller: ConversationId) {
  if (id === caller) return;
  const record = await tx.conversation(id);
  if (!record || record.owner) return;
  if ((await tx.doc(ThreadPresentationDoc, id)).archived) return;
  const cwd = (await tx.doc(AgentDoc, id)).cwd;
  return cwd && withinDirectory(source.root, cwd) ? cwd : undefined;
}

export function threadRead({ harness, policy, trust }: { harness: () => Harness; policy: ToolPolicy; trust: WorkspaceTrust }) {
  return defineExtension({ name: "hush-thread-read", tools: [defineTool({ name: threadReadName,
    description: "Read a bounded page of another thread's committed user and assistant text, oldest first, with entry IDs for paging. " +
      "Excludes reasoning, tool arguments and tool output; a tool call appears by name only. Reads only threads in a workspace this " +
      "thread's grant covers. Reads only: starts nothing and changes nothing.",
    callers: ["model"], replay: "safe", executionMode: "parallel", outputLimits: { maxBytes: pageBytes + 8192, maxLines: 1024 },
    parameters: { type: "object", properties: {
      threadId: { type: "string", pattern: "^[1-9][0-9]*$", maxLength: 20 },
      before: { type: "string", pattern: "^[1-9][0-9]*$", maxLength: 20 },
      limit: { type: "integer", minimum: 1, maximum: maxLimit },
    }, required: ["threadId"], additionalProperties: false } as const,
    async execute({ threadId, before, limit = defaultLimit }: { threadId: string; before?: string; limit?: number }, api, ctx) {
      const owner = api.conversationId, signal = ctx.abortSignal ?? new AbortController().signal, targetId = Number(threadId) as ConversationId;
      const source = await policy.threadReadWorkspace(api, ctx);
      if (!source) return failure(notFound);
      // The offer was made for this run; a newer run in the thread must not
      // inherit it. The call belongs to the run when its task is owned by the
      // current generation.
      const offered = await api.commit(async tx => {
        const { run } = await tx.doc(LiveDoc, owner);
        if (!run) return false;
        const tool = await tx.task(api.taskId);
        return tool?.owner === run.taskId && await canOfferThreadRead(tx, owner, run.taskId);
      }, ctx);
      if (!offered) return failure(notFound);
      const first = await api.commit(tx => target(tx, targetId, source, owner), ctx);
      if (first === undefined) return failure(notFound);
      // Directory identity is pinned before the read and checked again before
      // the page leaves: a replaced checkout is not the thread that was read.
      const identity = await workspaceDirectoryIdentity(first).catch(() => undefined);
      if (!identity) return failure(notFound);
      const result = await api.commit(tx => readPage(tx, targetId, before === undefined ? undefined : Number(before) as EntryId, limit), ctx);
      try { await requireExecutionWorkspace(trust, source, signal); }
      catch { signal.throwIfAborted(); return failure(notFound); }
      const now = await workspaceDirectoryIdentity(first).catch(() => undefined);
      if (!now || now.path !== identity.path || String(now.device) !== String(identity.device) ||
          String(now.inode) !== String(identity.inode) || String(now.birth) !== String(identity.birth)) return failure(notFound);
      const current = await api.commit(tx => target(tx, targetId, source, owner), ctx);
      if (current !== first) return failure(notFound);
      const payload: Page = { threadId: String(targetId), ...result };
      return { output: [{ type: "text", text: JSON.stringify(payload) }] };
    },
  })] });
}

function failure(message: string) {
  return { output: [{ type: "text" as const, text: message }], isError: true };
}
