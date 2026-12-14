import type { Context } from "@earendil-works/chord/context";
import type { AssistantMessage } from "@earendil-works/pi-ai";
import {
  AssistantEntry,
  UserEntry,
  type Conversation,
  type Cursor,
  type EntryId,
  type EntryRecord,
  type Storage,
} from "@earendil-works/pi-durable";
import { environmentInputKind } from "../../../server/src/client-environment.js";
import { planChatKind } from "../../../server/src/plan.js";
import { subagentMergeInput } from "../../../server/src/subagents.js";
import { object } from "../../../server/src/wire.js";
import { extractAssistantText, extractUserText } from "./admission.js";

const MAX_MIRRORED_PROMPT_CHARS = 3000;
export const DEFAULT_REPLAY_MAX_MESSAGES = 20;
const DEFAULT_REPLAY_MAX_SCAN_ENTRIES = 256;
const MAX_REPLAY_SCAN_SUBMISSIONS = 128;
const subagentMergeFallback = "Your subagents finished, but Hush could not record their results.";

export interface ReplayMessage {
  readonly role: "user" | "assistant";
  readonly entryId: number;
  readonly text: string;
  readonly scheduled?: boolean;
}

export interface ThreadReplay {
  readonly messages: readonly ReplayMessage[];
  readonly truncated: boolean;
  readonly newestEntryId: number;
  readonly latestSubmissionId: number;
}

export function isChannelOriginRequest(requestId: string | undefined): boolean {
  if (!requestId) return false;
  return requestId.startsWith("slack:") || requestId.startsWith("telegram:");
}

export function isMirrorablePromptEntry(kind: string): boolean {
  return kind === UserEntry.kind || kind === environmentInputKind || kind === planChatKind;
}

/**
 * Extract display text for user-initiated entries eligible for channel mirroring.
 * Strictly allows only `pi.user`, `environmentInputKind`, and the short display
 * heading (`entry.data.text`) of `planChatKind`. Never leaks `hush.subagent.results`,
 * raw `planChatKind` `entry.model` JSON, or `pi.reset` handoffs.
 */
export function extractMirroredUserPrompt(entry: EntryRecord): string | undefined {
  if (entry.kind === planChatKind) {
    const heading = object(entry.data) && typeof entry.data.text === "string" ? entry.data.text.trim() : "";
    return heading || undefined;
  }
  if (UserEntry.is(entry) || entry.kind === environmentInputKind) {
    const text = extractUserText(entry).trim();
    if (!text || text === subagentMergeInput || text === subagentMergeFallback) return undefined;
    return text;
  }
  return undefined;
}

export function boundMirroredPrompt(text: string): string {
  const trimmed = text.trim();
  return trimmed.length > MAX_MIRRORED_PROMPT_CHARS
    ? trimmed.slice(0, MAX_MIRRORED_PROMPT_CHARS - 1) + "…"
    : trimmed;
}

export function formatMirroredPrompt(text: string, requestId?: string): string {
  const bounded = boundMirroredPrompt(text);
  const label = requestId?.startsWith("hush-schedule-") ? "Scheduled" : "TUI";
  const quoted = bounded.split("\n").map(line => `> ${line}`).join("\n");
  return `**[${label}]**\n${quoted}`;
}

export function formatRootMessage(title: string | undefined, promptExcerpt: string, threadId: number): string {
  const heading = title || promptExcerpt || `Thread ${threadId}`;
  // Avoid `#<6-digit-id>` which Slack renders as a `#RRGGBB` hex-color swatch.
  if (!promptExcerpt || heading === promptExcerpt) {
    return `${heading} (thread ${threadId})`;
  }
  return `**${heading}** (thread ${threadId})\n${promptExcerpt}`;
}

function extractFinalAssistantText(entry: EntryRecord): string | undefined {
  if (!AssistantEntry.is(entry)) return undefined;
  const message = entry.model?.[0];
  if (!message || message.role !== "assistant") return undefined;
  const stop = (message as AssistantMessage).stopReason;
  if (stop !== "stop" && stop !== "length") return undefined;
  const text = extractAssistantText(message).trim();
  return text || undefined;
}

/**
 * Collect chronological conversation messages (follow-up user prompts and final
 * assistant answers) strictly after `firstUserId` (which is already shown in the
 * channel root message). Filters out tool calls, tool results, `hush.subagent.results`,
 * interim pre-merge assistant notes, raw `planChatKind` JSON, and `pi.reset` handoffs.
 */
export async function collectThreadReplayMessages(
  conv: Conversation,
  firstUserId: number,
  storage: Storage | undefined,
  ctx: Context,
  options?: { maxMessages?: number; maxScanEntries?: number },
): Promise<ThreadReplay> {
  const maxMessages = options?.maxMessages ?? DEFAULT_REPLAY_MAX_MESSAGES;
  const maxScanEntries = options?.maxScanEntries ?? DEFAULT_REPLAY_MAX_SCAN_ENTRIES;

  const settledAnswerIds = new Set<number>();
  const entryRequestIds = new Map<number, string>();
  let maxTerminalSubId = 0;
  let minActiveSubId: number | undefined;
  let minCoveredEntryId: number | undefined;
  let completeSubmissions = false;

  if (storage) {
    let subCursor: Cursor | undefined;
    let scannedSubs = 0;
    while (scannedSubs < MAX_REPLAY_SCAN_SUBMISSIONS) {
      const page = await storage.scanSubmissions(
        { conversationId: conv.id, order: "descending" },
        Math.min(64, MAX_REPLAY_SCAN_SUBMISSIONS - scannedSubs),
        subCursor,
        ctx,
      );
      if (page.items.length === 0) break;
      for (const sub of page.items) {
        scannedSubs++;
        if (sub.type === "input" && sub.entry !== undefined) {
          if (sub.requestId) entryRequestIds.set(sub.entry, sub.requestId);
          minCoveredEntryId = minCoveredEntryId === undefined ? sub.entry : Math.min(minCoveredEntryId, sub.entry);
        }
        if (sub.type !== "write") {
          if (sub.status === "done" || sub.status === "unanswered") {
            if (sub.id > maxTerminalSubId) maxTerminalSubId = sub.id;
            if (sub.status === "done" && sub.answer !== undefined) {
              settledAnswerIds.add(sub.answer);
              minCoveredEntryId = minCoveredEntryId === undefined ? sub.answer : Math.min(minCoveredEntryId, sub.answer);
            }
          } else {
            minActiveSubId = minActiveSubId === undefined ? sub.id : Math.min(minActiveSubId, sub.id);
          }
        }
      }
      subCursor = page.next;
      if (!subCursor) break;
    }
    completeSubmissions = !subCursor;
  }

  const latestSubmissionId = minActiveSubId !== undefined
    ? Math.max(0, minActiveSubId - 1)
    : maxTerminalSubId;

  const scannedDesc: EntryRecord[] = [];
  let entryCursor: Cursor | undefined;
  while (scannedDesc.length < maxScanEntries) {
    const remaining = maxScanEntries - scannedDesc.length;
    const page = await conv.entries(
      { order: "descending", minEntryId: (firstUserId + 1) as EntryId },
      Math.min(64, remaining),
      entryCursor,
      ctx,
    );
    if (page.items.length === 0) break;
    scannedDesc.push(...page.items);
    entryCursor = page.next;
    if (!entryCursor) break;
  }
  const newestEntryId = scannedDesc[0]?.id ?? firstUserId;
  const scanTruncated = !!entryCursor;
  const entriesAsc = scannedDesc.reverse();

  const allMessages: ReplayMessage[] = [];
  let segment: EntryRecord[] = [];

  const flushSegment = () => {
    if (segment.length === 0) return;
    const settledInSegment: ReplayMessage[] = [];
    for (const entry of segment) {
      if (!settledAnswerIds.has(entry.id)) continue;
      const msg = entry.model?.[0];
      if (!msg || msg.role !== "assistant") continue;
      if ((msg as AssistantMessage).stopReason === "aborted") continue;
      const text = extractAssistantText(msg).trim();
      if (text) {
        settledInSegment.push({ role: "assistant", entryId: entry.id, text });
      }
    }
    const beforeSubmissionWindow = !completeSubmissions &&
      minCoveredEntryId !== undefined &&
      segment.every(e => e.id < minCoveredEntryId);
    if (settledInSegment.length > 0) {
      allMessages.push(...settledInSegment);
    } else if (!storage || beforeSubmissionWindow || segment.every(e => e.conversationId !== conv.id)) {
      // Fallback only when storage is absent, segment precedes the 128-submission scan window,
      // or entries are inherited from a parent fork.
      for (let i = segment.length - 1; i >= 0; i--) {
        const text = extractFinalAssistantText(segment[i]!);
        if (text) {
          allMessages.push({ role: "assistant", entryId: segment[i]!.id, text });
          break;
        }
      }
    }
    segment = [];
  };

  for (const entry of entriesAsc) {
    const prompt = extractMirroredUserPrompt(entry);
    if (prompt !== undefined) {
      flushSegment();
      const requestId = entryRequestIds.get(entry.id);
      const scheduled = requestId?.startsWith("hush-schedule-") ?? false;
      allMessages.push({
        role: "user",
        entryId: entry.id,
        text: boundMirroredPrompt(prompt),
        ...(scheduled ? { scheduled: true } : {}),
      });
    } else {
      segment.push(entry);
    }
  }
  flushSegment();

  const truncated = scanTruncated || allMessages.length > maxMessages;
  const messages = allMessages.length > maxMessages
    ? allMessages.slice(allMessages.length - maxMessages)
    : allMessages;
  return { messages, truncated, newestEntryId, latestSubmissionId };
}
