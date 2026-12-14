import { setTimeout as delay } from "node:timers/promises";
import { BACKGROUND_CONTEXT, type Context } from "@earendil-works/chord/context";
import type { Models } from "@earendil-works/pi-ai";
import {
  AgentDoc,
  LiveDoc,
  configure,
  type ConversationId,
  type Harness,
  type Storage,
} from "@earendil-works/pi-durable";
import type { NativeHost } from "../../../server/src/durable.js";
import { planThinkingLevels, type PlanThinking } from "../../../server/src/plan.js";
import { WireError } from "../../../server/src/wire.js";
import { delegateModels } from "../delegate-model.js";
import {
  ThreadPresentationDoc,
  displayTitle,
  markCheckoutReady,
  threadLabel,
} from "../thread-presentation.js";
import { workspaceId, workspaceIdentity } from "../workspace-identity.js";
import type { WorkspaceTrust } from "../workspace-trust.js";
import type { ManagedCheckout, ThreadWorktrees } from "../worktrees.js";
import { validateWireText } from "./admission.js";
import { isPathExcluded } from "./config.js";
import { collectThreadReplayMessages, extractMirroredUserPrompt, formatRootMessage, type ReplayMessage } from "./mirror.js";
import { RetryAfterError } from "./progress.js";
import { ChannelLinkDoc, recordThreadBinding } from "./state.js";
import type { ChannelAdapter, ChannelPlatform, ReplyTarget } from "./types.js";

const ownerless = { kind: "ownerless" } as const;
const sameModelRef = (a: { provider: string; modelId: string } | undefined, b: { provider: string; modelId: string } | undefined) =>
  a?.provider === b?.provider && a?.modelId === b?.modelId;

const slugSource = (prompt: string) => prompt.split(/\s+/).filter(Boolean).slice(0, 6).join(" ");

export async function runCompactCommand(
  harness: Harness,
  host: NativeHost,
  threadId: ConversationId,
  instructions: string,
  ctx: Context,
): Promise<string> {
  const conv = await harness.conversation(threadId, ctx);
  if (!conv) throw new WireError("not_found");
  await host.checkMutation?.(conv, ctx);
  if (host.checkAdmission) {
    await conv.commit(tx => host.checkAdmission!(tx, conv.id, "compact"), ctx);
  }
  const trimmed = instructions.trim();
  const note = trimmed ? validateWireText(trimmed) : undefined;
  const taskId = await conv.compact(note, ctx);
  return `Compaction started (task ${taskId}).`;
}

export async function runModelCommand(
  harness: Harness,
  host: NativeHost,
  runtime: Models | undefined,
  threadId: ConversationId,
  args: string,
  ctx: Context,
  signal: AbortSignal,
): Promise<string> {
  const conv = await harness.conversation(threadId, ctx);
  if (!conv) throw new WireError("not_found");
  await host.checkMutation?.(conv, ctx);

  const before = await harness.snapshot(AgentDoc, conv.id, ctx);
  const query = args.trim();
  if (!query) {
    const current = before?.model ? `${before.model.provider}/${before.model.modelId}` : "(default)";
    return `Current model: ${current} (thinking: ${before?.thinkingLevel ?? "off"})`;
  }
  if (!runtime) {
    throw new WireError("invalid_request");
  }

  // Allow `!model <model> [thinking]` or `!model <thinking>` if the single token is a thinking level.
  const parts = query.split(/\s+/);
  const last = parts.at(-1)?.toLowerCase() as PlanThinking | undefined;
  let modelArg: string | undefined = query;
  let thinkingArg: PlanThinking | undefined;
  if (parts.length === 1 && last && planThinkingLevels.includes(last)) {
    modelArg = undefined;
    thinkingArg = last;
  } else if (parts.length >= 2 && last && planThinkingLevels.includes(last)) {
    modelArg = parts.slice(0, -1).join(" ");
    thinkingArg = last;
  }

  const resolver = delegateModels(() => runtime, host.validateSelection);
  const chosen = await resolver.choose(
    modelArg,
    { model: before?.model, thinking: before?.thinkingLevel },
    thinkingArg,
    signal,
  );
  if ("error" in chosen) {
    const err = new WireError("invalid_request");
    err.message = chosen.error;
    throw err;
  }

  // Atomic pre/post AgentDoc check matching DurableAdapter thread.configure.
  await conv.commit(async tx => {
    await host.checkAdmission?.(tx, conv.id, "configure");
    const doc = await tx.doc(AgentDoc, conv.id);
    if (!sameModelRef(before?.model, doc.model) || before?.thinkingLevel !== doc.thinkingLevel) {
      throw new WireError("busy");
    }
    await configure(tx, conv.id, { model: chosen.model, thinkingLevel: chosen.thinking });
  }, ctx);

  return `Model updated to ${chosen.model.provider}/${chosen.model.modelId} (thinking: ${chosen.thinking}).`;
}

export async function runArchiveCommand(
  harness: Harness,
  threadId: ConversationId,
  ctx: Context,
): Promise<string> {
  // Matches ThreadDirectory.#archive invariants: ownerless only, reject active runs or compactions.
  await harness.commit(async tx => {
    const row = await tx.conversation(threadId);
    if (!row || row.owner) throw new WireError("not_found");
    const live = await tx.doc(LiveDoc, threadId);
    if (live.run || live.compactions?.length) {
      const err = new WireError("busy");
      err.message = "Cannot archive while a run or compaction is active.";
      throw err;
    }
    const doc = await tx.doc(ThreadPresentationDoc, threadId);
    doc.archived = true;
  }, ctx);
  return `Thread ${threadId} archived.`;
}

export async function runThreadsCommand(
  harness: Harness,
  trust: WorkspaceTrust,
  resolveDirectory: (cwd?: string) => string,
  workspaceCwd: string,
  ctx: Context,
  signal: AbortSignal,
  excludePaths: readonly string[] = [],
): Promise<string> {
  const trustedRoot = (await trust.binding(workspaceCwd, signal)).path;
  const targetWsId = workspaceId(await workspaceIdentity(trustedRoot, signal));

  const page = await harness.commit(
    tx => tx.scanConversations({ order: "descending" }, 100),
    ctx,
  );
  const rows: string[] = [];
  for (const row of page.items) {
    if (rows.length >= 10) break;
    if (row.owner) continue;
    const [pres, agent, live, link] = await Promise.all([
      harness.snapshot(ThreadPresentationDoc, row.id, ctx),
      harness.snapshot(AgentDoc, row.id, ctx),
      harness.snapshot(LiveDoc, row.id, ctx),
      harness.snapshot(ChannelLinkDoc, row.id, ctx),
    ]);
    if (pres?.archived || (pres?.checkout && !pres.checkout.ready)) continue;
    const cwd = resolveDirectory(agent?.cwd);
    if (isPathExcluded(cwd, excludePaths)) continue;
    try {
      const candidateTrusted = (await trust.binding(cwd, signal)).path;
      const wsId = workspaceId(await workspaceIdentity(candidateTrusted, signal));
      if (wsId !== targetWsId) continue;
    } catch {
      continue;
    }
    const state = live?.run ? "running" : live?.runFailure ? "failed" : "idle";
    const title = displayTitle(pres) || `Thread ${row.id}`;
    const linked = link?.binding ? " · linked" : "";
    rows.push(`• \`${row.id}\` · ${threadLabel(title, 72)} (${state}${linked})`);
  }
  if (rows.length === 0) return "No recent unarchived threads in this workspace.";
  return `Recent workspace threads:\n${rows.join("\n")}`;
}

export interface AttachCommandOptions {
  readonly storage?: Storage;
  readonly excludePaths?: readonly string[];
  readonly allowRebindSlot?: boolean;
  readonly bindMutex?: (threadId: number, fn: () => Promise<void>) => Promise<void>;
  readonly mirrorMutex?: (threadId: number, fn: () => Promise<void>) => Promise<void>;
}

export async function runAttachCommand(
  harness: Harness,
  trust: WorkspaceTrust,
  resolveDirectory: (cwd?: string) => string,
  adapter: ChannelAdapter,
  platform: ChannelPlatform,
  containerId: string,
  channelName: string | undefined,
  workspaceCwd: string,
  args: string,
  now: number,
  ctx: Context,
  signal: AbortSignal,
  options?: AttachCommandOptions,
): Promise<string> {
  const rawId = args.trim().replace(/^#/, "");
  if (!/^[1-9]\d{0,15}$/.test(rawId)) {
    const err = new WireError("invalid_request");
    err.message = "Usage: !attach <threadId>";
    throw err;
  }
  const threadId = Number(rawId) as ConversationId;

  // Verify container workspace trust and identity.
  const trustedContainerCwd = (await trust.binding(workspaceCwd, signal)).path;
  const containerWsId = workspaceId(await workspaceIdentity(trustedContainerCwd, signal));

  const row = await harness.commit(tx => tx.conversation(threadId), ctx);
  if (!row || row.owner) throw new WireError("not_found");

  const [pres, agent, existingLink] = await Promise.all([
    harness.snapshot(ThreadPresentationDoc, threadId, ctx),
    harness.snapshot(AgentDoc, threadId, ctx),
    harness.snapshot(ChannelLinkDoc, threadId, ctx),
  ]);
  if (pres?.archived) {
    const err = new WireError("invalid_request");
    err.message = "Cannot attach an archived thread.";
    throw err;
  }
  if (pres?.checkout && !pres.checkout.ready) {
    const err = new WireError("invalid_request");
    err.message = "Cannot attach a thread with an incomplete worktree.";
    throw err;
  }
  if (existingLink?.binding) {
    const sameContainer = existingLink.binding.platform === platform && existingLink.binding.containerId === containerId;
    if (!options?.allowRebindSlot || !sameContainer) {
      return `Thread ${threadId} is already linked to a chat thread.`;
    }
    return `Thread ${threadId} is already active in this chat.`;
  }

  // Enforce excludePaths, workspace membership, and WorkspaceTrust on target thread's cwd.
  const targetCwd = resolveDirectory(agent?.cwd);
  if (isPathExcluded(targetCwd, options?.excludePaths ?? [])) {
    const err = new WireError("invalid_request");
    err.message = "Thread directory is excluded from channel mirroring.";
    throw err;
  }
  const trustedTargetCwd = (await trust.binding(targetCwd, signal)).path;
  const targetWsId = workspaceId(await workspaceIdentity(trustedTargetCwd, signal));
  if (targetWsId !== containerWsId) {
    const err = new WireError("invalid_request");
    err.message = "Thread belongs to a different workspace.";
    throw err;
  }

  const withMirror = options?.mirrorMutex ?? (async (_id: number, fn: () => Promise<void>) => fn());
  const withBind = options?.bindMutex ?? (async (_id: number, fn: () => Promise<void>) => fn());
  let alreadyLinked = false;

  await withMirror(threadId, async () => {
    let posted: { threadId: string; messageId: string } | undefined;
    let replayMessages: readonly ReplayMessage[] = [];

    await withBind(threadId, async () => {
      if ((await harness.snapshot(ChannelLinkDoc, threadId, ctx))?.binding) {
        alreadyLinked = true;
        return;
      }

      const conv = await harness.conversation(threadId, ctx);
      if (!conv) throw new WireError("not_found");
      const firstPage = await conv.entries({ order: "ascending" }, 16, undefined, ctx);
      const firstUser = firstPage.items.find(e => extractMirroredUserPrompt(e) !== undefined);
      const promptExcerpt = firstUser ? threadLabel(extractMirroredUserPrompt(firstUser) ?? "", 140) : "";
      const replay = firstUser
        ? await collectThreadReplayMessages(conv, firstUser.id, options?.storage, ctx)
        : {
            messages: [],
            truncated: false,
            newestEntryId: (await conv.entries({ order: "descending" }, 1, undefined, ctx)).items[0]?.id ?? 0,
            latestSubmissionId: 0,
          };
      replayMessages = replay.messages;

      const meta: string[] = [];
      if (pres?.checkout?.ready && pres.checkout.branch) {
        meta.push(`worktree: ${threadLabel(pres.checkout.branch, 64)}`);
      }
      if (replay.truncated) {
        meta.push("showing latest turns");
      }
      const baseRoot = formatRootMessage(displayTitle(pres), promptExcerpt, threadId);
      const rootText = meta.length > 0 ? `${baseRoot}\n_${meta.join(" · ")}_` : baseRoot;

      posted = await adapter.postRoot(containerId, rootText, signal);
      const boundNow = await harness.commit(async tx => {
        const currentLink = await tx.doc(ChannelLinkDoc, threadId);
        if (currentLink.binding) return false;
        await recordThreadBinding(tx, {
          platform,
          containerId,
          threadId: posted!.threadId,
          hushThreadId: threadId,
          ...(channelName ? { channelName } : {}),
          createdAtMs: now,
        }, {
          lastMirroredEntryId: replay.newestEntryId,
          mirrorFloorEntryId: replay.newestEntryId,
          mirrorFloorSubmissionId: replay.latestSubmissionId,
        });
        return true;
      }, ctx);
      if (!boundNow) {
        alreadyLinked = true;
        posted = undefined;
      }
    });

    if (!posted || signal.aborted) return;

    const replyTarget: ReplyTarget = {
      platform,
      containerId,
      threadId: posted.threadId,
      messageId: posted.messageId,
    };
    for (const msg of replayMessages) {
      if (signal.aborted) break;
      const sender = msg.role === "user" ? (msg.scheduled ? "scheduled" : "user") : "assistant";
      const sendOne = async () => {
        const handle = await adapter.openResponse(replyTarget, signal);
        await handle.complete({ text: msg.text, sender }, signal);
      };
      try {
        await sendOne();
      } catch (error) {
        if (error instanceof RetryAfterError) {
          await delay(error.retryAfterMs, undefined, { signal }).catch(() => {});
          if (signal.aborted) break;
          await sendOne().catch(() => {});
        } else {
          break;
        }
      }
    }
  });

  if (alreadyLinked) {
    return `Thread ${threadId} is already linked to a chat thread.`;
  }
  return `Attached thread ${threadId} in this channel.`;
}

export async function createWorktreeThread(
  harness: Harness,
  host: NativeHost,
  worktrees: ThreadWorktrees | undefined,
  workspaceCwd: string,
  prompt: string,
  ctx: Context,
  signal: AbortSignal,
): Promise<{ threadId: ConversationId; cwd: string; branch: string }> {
  const validated = validateWireText(prompt);
  if (!worktrees) {
    const err = new WireError("invalid_request");
    err.message = "Managed worktrees are not available on this backend.";
    throw err;
  }

  // Preflight default model availability before creating a Git worktree.
  const preflightDefaults = await host.defaults?.(workspaceCwd, ctx);
  await host.requireModel?.(preflightDefaults?.model ?? undefined);

  let reserved: ConversationId | undefined;
  const open = async (cwd: string, managed: ManagedCheckout) => {
    const defaults = await host.defaults?.(cwd, ctx);
    const conv = await harness.createConversation({
      ownership: ownerless,
      agent: { ...defaults, cwd },
      init: async (tx, id) => {
        const doc = await tx.doc(ThreadPresentationDoc, id);
        doc.checkout = managed;
      },
    }, ctx);
    return conv.id;
  };

  try {
    const managed = await worktrees.create(workspaceCwd, signal, {
      name: async () => ({ preferred: slugSource(validated), fallback: "channel" }),
      reserve: async ({ cwd, branch, repository }) => {
        reserved = await open(cwd, { cwd, branch, repository });
      },
      created: async ({ cwd }) => {
        if (reserved !== undefined) {
          // ThreadWorktrees finishes creation & trust grant on its own timeout;
          // commit readiness on BACKGROUND_CONTEXT so caller abort cannot leave it unready.
          await harness.commit(tx => markCheckoutReady(tx, reserved!, cwd), BACKGROUND_CONTEXT);
        }
      },
    });
    return { threadId: reserved!, cwd: managed.cwd, branch: managed.branch };
  } catch (error) {
    if (reserved !== undefined) {
      const failure = new WireError("invalid_request");
      failure.message = `Could not finish the worktree for thread ${reserved}. Review it before using it.`;
      throw failure;
    }
    throw error;
  }
}
