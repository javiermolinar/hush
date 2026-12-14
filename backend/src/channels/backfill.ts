import { setTimeout as delay } from "node:timers/promises";
import { BACKGROUND_CONTEXT, withAbortSignal, type Context } from "@earendil-works/chord/context";
import {
  AgentDoc,
  type ConversationId,
  type Cursor,
  type EntryRecord,
  type Harness,
  type Storage,
} from "@earendil-works/pi-durable";
import { ThreadPresentationDoc, displayTitle, threadLabel } from "../thread-presentation.js";
import { workspaceId, workspaceIdentity, workspaceName } from "../workspace-identity.js";
import type { WorkspaceTrust } from "../workspace-trust.js";
import { resolveWorkspaceDefaultCwd } from "./admission.js";
import { isPathExcluded, type BackfillConfig, type ChannelsConfig } from "./config.js";
import {
  collectThreadReplayMessages,
  extractMirroredUserPrompt,
  formatRootMessage,
  type ReplayMessage,
} from "./mirror.js";
import { RetryAfterError } from "./progress.js";
import {
  ChannelLinkDoc,
  WorkspaceBindingDoc,
  markWorkspaceArchived,
  recordThreadBinding,
  recordWorkspaceBinding,
  workspaceDocKey,
} from "./state.js";
import type { ChannelAdapter, ReplyTarget, WorkspaceBinding } from "./types.js";

// Slack Tier 2 (~20 req/min) => 3,100 ms spacing stays safely under 20/min.
export const DEFAULT_BACKFILL_PACE_MS = 3_100;
const MAX_SCAN_CONVERSATIONS = 500;
const DAY_MS = 24 * 60 * 60 * 1000;

export interface BackfillOptions {
  readonly harness: Harness;
  readonly storage?: Storage;
  readonly trust: WorkspaceTrust;
  readonly resolveDirectory: (cwd?: string) => string;
  readonly config: ChannelsConfig;
  readonly adapters: readonly ChannelAdapter[];
  readonly workspaceMutex: (key: string, fn: () => Promise<void>) => Promise<void>;
  readonly bindMutex?: (threadId: number, fn: () => Promise<void>) => Promise<void>;
  readonly mirrorMutex?: (threadId: number, fn: () => Promise<void>) => Promise<void>;
  readonly paceMs?: number;
  readonly maxMessagesPerThread?: number;
  readonly now?: () => number;
  readonly onWarn?: (code: string) => void;
  readonly resolveWorkspaceIdentity?: (cwd: string, signal: AbortSignal) => Promise<string>;
}

export interface BackfillReport {
  readonly scanned: number;
  readonly bound: number;
  readonly workspacesProvisioned: number;
  readonly cancelled: boolean;
}

interface CandidateThread {
  readonly threadId: ConversationId;
  readonly wsId: string;
  readonly wsName: string;
  readonly defaultCwd: string;
  readonly title?: string;
  readonly firstUserId: number;
  readonly openingPrompt: string;
  readonly branch?: string;
}

function entryTimestamp(entry: EntryRecord): number {
  const messages = entry.model ?? [];
  for (let i = messages.length - 1; i >= 0; i--) {
    const ts = messages[i]?.timestamp;
    if (typeof ts === "number" && Number.isSafeInteger(ts) && ts > 0) return ts;
  }
  return 0;
}

function formatBackfillRoot(candidate: CandidateThread, truncated: boolean): string {
  const header = formatRootMessage(candidate.title, threadLabel(candidate.openingPrompt, 140), candidate.threadId);
  const meta: string[] = [];
  if (candidate.branch) {
    meta.push(`worktree: ${threadLabel(candidate.branch, 64)}`);
  }
  if (truncated) {
    meta.push("showing latest turns");
  }
  return meta.length > 0 ? `${header}\n_${meta.join(" · ")}_` : header;
}

async function waitPace(ms: number, signal: AbortSignal): Promise<void> {
  if (ms <= 0) {
    signal.throwIfAborted();
    return;
  }
  await delay(ms, undefined, { signal });
}

async function withRetryAfter<T>(fn: () => Promise<T>, signal: AbortSignal): Promise<T> {
  try {
    return await fn();
  } catch (error) {
    if (error instanceof RetryAfterError) {
      await waitPace(error.retryAfterMs, signal);
      return await fn();
    }
    throw error;
  }
}

export async function runChannelBackfill(
  options: BackfillOptions,
  signal: AbortSignal,
): Promise<BackfillReport> {
  const backfill: BackfillConfig = options.config.backfill;
  if (!backfill.enabled) {
    return { scanned: 0, bound: 0, workspacesProvisioned: 0, cancelled: false };
  }

  const adapter = options.adapters.find(a => typeof a.ensureContainer === "function");
  if (!adapter) {
    return { scanned: 0, bound: 0, workspacesProvisioned: 0, cancelled: false };
  }

  const ownerUserId = adapter.platform === "slack"
    ? options.config.slack?.ownerUserId
    : options.config.telegram?.allowedUserIds[0];
  if (!ownerUserId) {
    return { scanned: 0, bound: 0, workspacesProvisioned: 0, cancelled: false };
  }

  // Wait for adapter initial readiness (e.g. Slack auth.test) if exposed.
  const maybeReady = (adapter as { ready?: Promise<void> }).ready;
  if (maybeReady) {
    try {
      await Promise.race([
        maybeReady,
        new Promise<void>((_res, rej) => {
          if (signal.aborted) rej(signal.reason);
          else signal.addEventListener("abort", () => rej(signal.reason), { once: true });
        }),
      ]);
    } catch {
      return { scanned: 0, bound: 0, workspacesProvisioned: 0, cancelled: signal.aborted };
    }
  }

  const now = options.now ? options.now() : Date.now();
  const minTimestampMs = now - backfill.maxAgeDays * DAY_MS;
  const paceMs = options.paceMs ?? DEFAULT_BACKFILL_PACE_MS;
  const resolveIdentity = options.resolveWorkspaceIdentity ?? workspaceIdentity;
  const ctx: Context = withAbortSignal(signal, BACKGROUND_CONTEXT);

  const selectedWorkspaces = new Map<string, CandidateThread[]>();
  const archivedWorkspaces = new Set<string>();
  let scanned = 0;
  let bound = 0;
  let workspacesProvisioned = 0;
  let cursor: Cursor | undefined;

  try {
    // Scan Harness directly (descending by ID) rather than ThreadDirectory.list().
    while (scanned < MAX_SCAN_CONVERSATIONS && !signal.aborted) {
      const page = await options.harness.commit(
        tx => tx.scanConversations({ order: "descending" }, 32, cursor),
        ctx,
      );
      if (page.items.length === 0) break;

      for (const row of page.items) {
        if (signal.aborted) break;
        scanned++;
        if (row.owner) continue;

        const [link, pres, agent] = await Promise.all([
          options.harness.snapshot(ChannelLinkDoc, row.id, ctx),
          options.harness.snapshot(ThreadPresentationDoc, row.id, ctx),
          options.harness.snapshot(AgentDoc, row.id, ctx),
        ]);
        if (link?.binding || pres?.archived) continue;
        // Skip incomplete managed worktrees.
        if (pres?.checkout && !pres.checkout.ready) continue;

        const cwd = options.resolveDirectory(agent?.cwd);
        if (isPathExcluded(cwd, options.config.excludePaths)) continue;

        // Check WorkspaceTrust BEFORE invoking Git / workspaceIdentity probes.
        let trustedPath: string;
        try {
          trustedPath = (await options.trust.binding(cwd, signal)).path;
        } catch {
          if (signal.aborted) break;
          continue;
        }

        const conv = await options.harness.conversation(row.id, ctx);
        if (!conv) continue;

        const newestPage = await conv.entries({ order: "descending" }, 16, undefined, ctx);
        if (newestPage.items.length === 0) continue;

        const latestTs = newestPage.items.reduce((best, entry) => Math.max(best, entryTimestamp(entry)), 0);
        if (latestTs > 0 && latestTs < minTimestampMs) continue;

        const firstPage = await conv.entries({ order: "ascending" }, 16, undefined, ctx);
        const firstUser = firstPage.items.find(entry => extractMirroredUserPrompt(entry) !== undefined);
        if (!firstUser) continue;

        let wsKey: string;
        try {
          wsKey = await resolveIdentity(trustedPath, signal);
        } catch {
          if (signal.aborted) break;
          continue;
        }
        const wsId = workspaceId(wsKey);
        if (archivedWorkspaces.has(wsId)) continue;

        const existingWs = (await options.harness.snapshot(
          WorkspaceBindingDoc,
          workspaceDocKey(adapter.platform, wsId),
          ctx,
        ))?.binding;
        if (existingWs?.archived) {
          archivedWorkspaces.add(wsId);
          continue;
        }

        let bucket = selectedWorkspaces.get(wsId);
        if (!bucket) {
          if (selectedWorkspaces.size >= backfill.maxWorkspaces) continue;
          bucket = [];
          selectedWorkspaces.set(wsId, bucket);
        }
        if (bucket.length >= backfill.maxThreadsPerWorkspace) continue;

        const defaultCwd = await resolveWorkspaceDefaultCwd(wsKey, trustedPath, options.trust, signal);

        bucket.push({
          threadId: row.id,
          wsId,
          wsName: workspaceName(wsKey),
          defaultCwd,
          title: displayTitle(pres),
          firstUserId: firstUser.id,
          openingPrompt: extractMirroredUserPrompt(firstUser) ?? "",
          branch: pres?.checkout?.ready ? pres.checkout.branch : undefined,
        });
      }

      // Stop scanning early once all workspace buckets are full.
      if (
        selectedWorkspaces.size >= backfill.maxWorkspaces &&
        [...selectedWorkspaces.values()].every(list => list.length >= backfill.maxThreadsPerWorkspace)
      ) {
        break;
      }

      cursor = page.next;
      if (!cursor) break;
    }

    let needsPace = false;
    const isPrivate = adapter.platform === "slack" ? (options.config.slack?.private ?? true) : true;

    for (const [wsId, candidates] of selectedWorkspaces) {
      if (signal.aborted) break;
      let wsBinding: WorkspaceBinding | undefined;

      try {
        await options.workspaceMutex(workspaceDocKey(adapter.platform, wsId), async () => {
          if (signal.aborted) return;
          const existing = (await options.harness.snapshot(
            WorkspaceBindingDoc,
            workspaceDocKey(adapter.platform, wsId),
            ctx,
          ))?.binding;

          if (existing) {
            if (existing.archived) return;
            if (adapter.inspectContainer) {
              const info = await adapter.inspectContainer(existing.containerId, signal).catch(() => undefined);
              if (info?.archived) {
                await options.harness.commit(tx => markWorkspaceArchived(tx, adapter.platform, wsId), ctx);
                return;
              }
              if (info?.shared) {
                options.onWarn?.("channel_shared_container_blocked");
                return;
              }
            }
            wsBinding = existing;
            return;
          }

          if (needsPace) await waitPace(paceMs, signal);
          needsPace = true;

          const first = candidates[0]!;
          const created = await withRetryAfter(
            () => adapter.ensureContainer!({
              workspaceId: wsId,
              name: first.wsName,
              ownerUserId,
              isPrivate,
              purpose: `Hush workspace: ${first.wsName}`,
            }, signal),
            signal,
          );

          const next: WorkspaceBinding = {
            platform: adapter.platform,
            workspaceId: wsId,
            workspaceName: first.wsName,
            defaultCwd: first.defaultCwd,
            containerId: created.containerId,
            channelName: created.name,
            ...(created.archived ? { archived: true } : {}),
            createdAtMs: options.now ? options.now() : Date.now(),
          };
          await options.harness.commit(tx => recordWorkspaceBinding(tx, next), ctx);
          if (!next.archived) {
            wsBinding = next;
            workspacesProvisioned++;
          }
        });
      } catch {
        if (signal.aborted) break;
        options.onWarn?.("channel_backfill_workspace_failed");
        continue;
      }

      if (!wsBinding || signal.aborted) continue;

      const withMirror = options.mirrorMutex ?? (async (_id: number, fn: () => Promise<void>) => fn());
      const withBind = options.bindMutex ?? (async (_id: number, fn: () => Promise<void>) => fn());

      for (const candidate of candidates) {
        if (signal.aborted) break;

        await withMirror(candidate.threadId, async () => {
          if (signal.aborted) return;

          let posted: { threadId: string; messageId: string } | undefined;
          let replayMessages: readonly ReplayMessage[] = [];
          await withBind(candidate.threadId, async () => {
            if (signal.aborted) return;
            // Re-check idempotency in case the thread was bound concurrently.
            if ((await options.harness.snapshot(ChannelLinkDoc, candidate.threadId, ctx))?.binding) return;

            const conv = await options.harness.conversation(candidate.threadId, ctx);
            if (!conv) return;
            const replay = await collectThreadReplayMessages(
              conv,
              candidate.firstUserId,
              options.storage,
              ctx,
              options.maxMessagesPerThread !== undefined ? { maxMessages: options.maxMessagesPerThread } : undefined,
            );
            replayMessages = replay.messages;

            if (needsPace) await waitPace(paceMs, signal);
            needsPace = true;

            const rootText = formatBackfillRoot(candidate, replay.truncated);
            try {
              posted = await withRetryAfter(
                () => adapter.postRoot(wsBinding!.containerId, rootText, signal),
                signal,
              );
            } catch {
              if (!signal.aborted) options.onWarn?.("channel_backfill_post_failed");
              return;
            }

            await options.harness.commit(tx => recordThreadBinding(tx, {
              platform: adapter.platform,
              containerId: wsBinding!.containerId,
              threadId: posted!.threadId,
              hushThreadId: candidate.threadId,
              channelName: wsBinding!.channelName,
              createdAtMs: options.now ? options.now() : Date.now(),
            }, {
              lastMirroredEntryId: replay.newestEntryId,
              mirrorFloorEntryId: replay.newestEntryId,
              mirrorFloorSubmissionId: replay.latestSubmissionId,
            }), ctx);
            bound++;
          });

          if (!posted || signal.aborted) return;

          const target: ReplyTarget = {
            platform: adapter.platform,
            containerId: wsBinding!.containerId,
            threadId: posted.threadId,
            messageId: posted.messageId,
          };
          for (const msg of replayMessages) {
            if (signal.aborted) break;
            if (needsPace) await waitPace(paceMs, signal);
            needsPace = true;
            try {
              const sender = msg.role === "user" ? (msg.scheduled ? "scheduled" : "user") : "assistant";
              await withRetryAfter(async () => {
                const handle = await adapter.openResponse(target, signal);
                await handle.complete({ text: msg.text, sender }, signal);
              }, signal);
            } catch {
              if (signal.aborted) break;
              options.onWarn?.("channel_backfill_reply_failed");
              break;
            }
          }
        });
      }
    }

    return { scanned, bound, workspacesProvisioned, cancelled: signal.aborted };
  } catch {
    if (!signal.aborted) options.onWarn?.("channel_backfill_failed");
    return { scanned, bound, workspacesProvisioned, cancelled: signal.aborted };
  }
}
