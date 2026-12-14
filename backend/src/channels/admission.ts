import { basename, dirname } from "node:path";
import type { Context } from "@earendil-works/chord/context";
import type { AssistantMessage, Message } from "@earendil-works/pi-ai";
import {
  AgentDoc,
  LiveDoc,
  UsageDoc,
  configure,
  type Conversation,
  type ConversationId,
  type EntryRecord,
  type Harness,
  type SubmissionId,
  type UsageState,
} from "@earendil-works/pi-durable";
import { checkPreparedModel, type NativeHost } from "../../../server/src/durable.js";
import type { ImageBytes, ImagesHost } from "../../../server/src/images.js";
import { WireError, cleanJSON } from "../../../server/src/wire.js";
import { ThreadPresentationDoc } from "../thread-presentation.js";
import type { WorkspaceTrust } from "../workspace-trust.js";
import {
  ChannelIndexDoc,
  PendingReplyDoc,
  addPendingReply,
  pendingDocKey,
} from "./state.js";
import type {
  InboundMessageEvent,
  PendingReply,
  ReplyTarget,
  UsageSummary,
} from "./types.js";

export const MAX_INPUT_BYTES = 128 * 1024;

export function sumUsage(doc: UsageState | undefined): UsageSummary {
  let input = 0, output = 0, totalTokens = 0, costUsd = 0;
  for (const bucket of [doc?.models, doc?.tools]) {
    if (!bucket) continue;
    for (const row of Object.values(bucket)) {
      input += row.input ?? 0;
      output += row.output ?? 0;
      totalTokens += row.totalTokens ?? 0;
      costUsd += row.cost?.total ?? 0;
    }
  }
  return { input, output, totalTokens, costUsd };
}

export function extractUserText(entry: EntryRecord): string {
  for (const msg of entry.model ?? []) {
    if (msg.role !== "user") continue;
    if (typeof msg.content === "string") return msg.content;
    const text = msg.content.filter(part => part.type === "text").map(part => part.text).join("\n");
    if (text) return text;
  }
  return "";
}

export function extractAssistantText(message: Message | undefined): string {
  if (!message || message.role !== "assistant") return "";
  const content = (message as AssistantMessage).content;
  if (!Array.isArray(content)) return "";
  return content.filter(part => part.type === "text").map(part => part.text).join("");
}

export function validateWireText(text: string, allowEmpty = false): string {
  const normalized = text.toWellFormed();
  if (!allowEmpty && !normalized.trim()) throw new WireError("invalid_request");
  if (Buffer.byteLength(normalized, "utf8") > MAX_INPUT_BYTES) {
    const err = new WireError("limit");
    err.message = "Message exceeds the 128 KiB limit.";
    throw err;
  }
  if (!cleanJSON({ text: normalized }, 6)) throw new WireError("invalid_request");
  return normalized;
}

export function publicErrorMessage(error: unknown): string {
  if (error instanceof WireError) return error.message;
  return "Request could not be completed.";
}

export async function resolveWorkspaceDefaultCwd(
  wsKey: string,
  fallbackCwd: string,
  trust: WorkspaceTrust,
  signal: AbortSignal,
): Promise<string> {
  if (wsKey.startsWith("git:")) {
    const commonDir = wsKey.slice(4);
    if (basename(commonDir) === ".git") {
      const primaryRoot = dirname(commonDir);
      try {
        return (await trust.binding(primaryRoot, signal)).path;
      } catch {
        signal.throwIfAborted();
      }
    }
  }
  return (await trust.binding(fallbackCwd, signal)).path;
}

const sameModelRef = (a: { provider: string; modelId: string } | undefined, b: { provider: string; modelId: string } | undefined) =>
  a?.provider === b?.provider && a?.modelId === b?.modelId;

export async function admitChannelInput(
  harness: Harness,
  host: NativeHost,
  conv: Conversation,
  event: InboundMessageEvent,
  target: ReplyTarget,
  now: number,
  ctx: Context,
  media?: { images: readonly ImageBytes[]; fitter?: ImagesHost },
): Promise<{ submissionId: SubmissionId; pending: PendingReply; existing: boolean }> {
  const hasImages = (media?.images.length ?? 0) > 0;
  const validatedText = validateWireText(event.text, hasImages);
  await host.checkMutation?.(conv, ctx);

  const previous = await conv.commit(tx => tx.submissionByRequest(conv.id, event.requestId), ctx);
  if (previous) {
    const pending: PendingReply = {
      key: pendingDocKey(conv.id, previous.id),
      requestId: event.requestId,
      platform: target.platform,
      containerId: target.containerId,
      threadId: target.threadId,
      messageId: target.messageId,
      hushThreadId: conv.id,
      submissionId: previous.id,
      createdAtMs: now,
    };
    return { submissionId: previous.id, pending, existing: true };
  }

  const agentDoc = await harness.snapshot(AgentDoc, conv.id, ctx);
  const startModel = agentDoc?.model ? { provider: agentDoc.model.provider, modelId: agentDoc.model.modelId } : undefined;
  const prepared = host.prepare
    ? await host.prepare({ threadId: String(conv.id), cwd: agentDoc?.cwd, text: validatedText }, ctx)
    : undefined;
  const body = validateWireText(prepared?.text ?? validatedText, hasImages);
  const verifyModel = await checkPreparedModel(host.requireModel, agentDoc?.model, prepared?.agent);

  let fitted: Awaited<ReturnType<ImagesHost["fit"]>> | undefined;
  if (hasImages) {
    if (!media?.fitter) {
      const err = new WireError("invalid_request");
      err.message = "Image attachments are not supported on this backend.";
      throw err;
    }
    const timeout = AbortSignal.timeout(30_000);
    const signal = ctx.abortSignal ? AbortSignal.any([ctx.abortSignal, timeout]) : timeout;
    fitted = await media.fitter.fit(startModel, media.images, signal);
    if (fitted.images.length !== media.images.length) throw new WireError("internal");
  }

  await prepared?.confirm?.(ctx.abortSignal);

  let resultPending!: PendingReply;
  let existed = false;
  const submissionId = await conv.commit(async tx => {
    const raced = await tx.submissionByRequest(conv.id, event.requestId);
    if (raced) {
      existed = true;
      resultPending = {
        key: pendingDocKey(conv.id, raced.id),
        requestId: event.requestId,
        platform: target.platform,
        containerId: target.containerId,
        threadId: target.threadId,
        messageId: target.messageId,
        hushThreadId: conv.id,
        submissionId: raced.id,
        createdAtMs: now,
      };
      return raced.id;
    }

    await host.checkAdmission?.(tx, conv.id, "input");
    const current = await tx.doc(AgentDoc, conv.id);
    verifyModel?.(current.model);
    if (fitted) {
      const effective = prepared?.agent?.model === undefined ? current.model : (prepared.agent.model ?? undefined);
      if (!sameModelRef(effective, startModel)) throw new WireError("busy");
    }
    if (prepared?.agent) await configure(tx, conv.id, prepared.agent);

    // Standard `pi.user` entry only — never write custom unprojected entry kinds.
    const content = fitted
      ? [...(body ? [{ type: "text" as const, text: body }] : []), ...fitted.images, ...(fitted.notes ?? [])]
      : body;
    const subId = await conv.admit(tx, {
      type: "input",
      content,
      requestId: event.requestId,
      whenBusy: "steer",
    });

    resultPending = {
      key: pendingDocKey(conv.id, subId),
      requestId: event.requestId,
      platform: target.platform,
      containerId: target.containerId,
      threadId: target.threadId,
      messageId: target.messageId,
      hushThreadId: conv.id,
      submissionId: subId,
      createdAtMs: now,
    };
    await addPendingReply(tx, resultPending);
    return subId;
  }, ctx);

  harness.resume();
  return { submissionId, pending: resultPending, existing: existed };
}

export async function stopChannelThread(
  harness: Harness,
  threadId: ConversationId,
  ctx: Context,
): Promise<boolean> {
  const conv = await harness.conversation(threadId, ctx);
  if (!conv) return false;
  const record = await harness.commit(tx => tx.conversation(conv.id), ctx);
  if (!record || record.owner) return false;

  const index = await harness.snapshot(ChannelIndexDoc, ctx);
  const prefix = `${threadId}:`;
  const candidateKeys = (index?.pendingKeys ?? []).filter(key => key.startsWith(prefix));
  for (const key of candidateKeys) {
    const pDoc = await harness.snapshot(PendingReplyDoc, key, ctx);
    const subId = pDoc?.pending?.submissionId;
    if (subId === undefined) continue;
    try {
      const sub = await harness.submission(subId as SubmissionId, ctx);
      const st = await sub?.status(ctx);
      if (sub && st && st.conversationId === conv.id && st.type === "input" && st.status === "queued" && st.entry === undefined) {
        await sub.abort(ctx);
      }
    } catch {
      /* continue to ordinary conversation abort */
    }
  }
  try {
    await conv.abort(ctx);
    return true;
  } catch {
    return false;
  }
}

export async function formatThreadStatus(
  harness: Harness,
  threadId: ConversationId,
  ctx: Context,
): Promise<string> {
  const [agent, live, usage, pres] = await Promise.all([
    harness.snapshot(AgentDoc, threadId, ctx),
    harness.snapshot(LiveDoc, threadId, ctx),
    harness.snapshot(UsageDoc, threadId, ctx),
    harness.snapshot(ThreadPresentationDoc, threadId, ctx),
  ]);
  const state = live?.run ? "running"
    : live?.runFailure ? `failed (${live.runFailure.reason})`
    : pres?.archived ? "archived"
    : "idle";
  const model = agent?.model ? `${agent.model.provider}/${agent.model.modelId}` : "default";
  const thinking = agent?.thinkingLevel ?? "off";
  const totals = sumUsage(usage);
  return [
    `Thread ${threadId} · ${state}`,
    `Model: ${model} (thinking: ${thinking})`,
    `CWD: ${agent?.cwd ?? "(default)"}`,
    `Usage: ${totals.totalTokens} tokens ($${totals.costUsd.toFixed(4)})`,
  ].join("\n");
}
