import { basename } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { BACKGROUND_CONTEXT, withAbortSignal, type Context } from "@earendil-works/chord/context";
import type { AssistantMessage, Models } from "@earendil-works/pi-ai";
import { NOOP_TELEMETRY_CONTEXT, type TelemetryContext } from "@earendil-works/pi-telemetry";
import {
  AgentDoc,
  LiveDoc,
  UsageDoc,
  type Conversation,
  type ConversationId,
  type EntryId,
  type Harness,
  type RunFailure,
  type Storage,
  type SubmissionId,
  type SubmissionRecord,
} from "@earendil-works/pi-durable";
import type { NativeHost } from "../../../server/src/durable.js";
import type { ImageBytes, ImagesHost } from "../../../server/src/images.js";
import { threadStartNoticeKind } from "../../../server/src/pane-control.js";
import { WireError, object } from "../../../server/src/wire.js";
import { startHushSpan } from "../telemetry.js";
import {
  ThreadPresentationDoc,
  actionableFailure,
  displayTitle,
  failureDetail,
  threadLabel,
} from "../thread-presentation.js";
import { StartedThread, threadStartRequest } from "../thread-start.js";
import { workspaceId, workspaceIdentity, workspaceName } from "../workspace-identity.js";
import type { WorkspaceTrust } from "../workspace-trust.js";
import type { ThreadWorktrees } from "../worktrees.js";
import {
  admitChannelInput,
  extractAssistantText,
  formatThreadStatus,
  publicErrorMessage,
  resolveWorkspaceDefaultCwd,
  stopChannelThread,
  sumUsage,
} from "./admission.js";
import {
  createWorktreeThread,
  runArchiveCommand,
  runAttachCommand,
  runCompactCommand,
  runModelCommand,
  runThreadsCommand,
} from "./commands.js";
import { runChannelBackfill } from "./backfill.js";
import { isPathExcluded, type ChannelsConfig } from "./config.js";
import { QueuedImageFitter, checkAggregateImageBytes, isImageAttachment } from "./images.js";
import { ContainerRateGate, RetryAfterError, attachLiveProgress } from "./progress.js";
import {
  ChannelIndexDoc,
  ChannelLinkDoc,
  ContainerWorkspaceDoc,
  PendingReplyDoc,
  ThreadBindingDoc,
  WorkspaceBindingDoc,
  advanceMirroredEntry,
  claimSettledAnswer,
  claimSettledFailure,
  containerDocKey,
  markWorkspaceArchived,
  pendingDocKey,
  recordThreadBinding,
  recordWorkspaceBinding,
  removePendingReply,
  threadDocKey,
  workspaceDocKey,
  type MirrorInit,
} from "./state.js";
import {
  boundMirroredPrompt,
  extractMirroredUserPrompt,
  formatRootMessage,
  isChannelOriginRequest,
  isMirrorablePromptEntry,
} from "./mirror.js";
import type {
  ChannelAdapter,
  ChannelEventOutcome,
  ChannelPlatform,
  InboundCommandEvent,
  InboundEvent,
  InboundMessageEvent,
  PendingReply,
  ReplyTarget,
  ResponseHandle,
  WorkspaceBinding,
} from "./types.js";
import { PermanentChannelError } from "./types.js";

const MAX_OBSERVED_QUEUE = 256;
const DEFAULT_DELIVERY_RETRY_BASE_MS = 250;
const DEFAULT_DELIVERY_RETRY_MAX_MS = 30_000;
const ownerless = { kind: "ownerless" } as const;

function failureOutcome(error: unknown): ChannelEventOutcome {
  if (error instanceof PermanentChannelError) return "permanent";
  // Wire errors other than internal are deterministic request/admission rejections.
  // Busy inputs are intentionally rejected rather than retried into a later run.
  if (error instanceof WireError && error.code !== "internal") return "permanent";
  return "retryable";
}

function permanentDeliveryError(error: unknown): boolean {
  if (failureOutcome(error) === "permanent") return true;
  const message = error instanceof Error ? error.message : "";
  return /^(?:slack|telegram)_http_4\d\d\b/.test(message)
    || /^telegram_api_(?:400|401|403|404)\b/.test(message)
    || /^slack_api_(?:channel_not_found|invalid_channel|is_archived|not_in_channel|invalid_auth|not_authed|account_inactive|no_permission|missing_scope|not_allowed_token_type|restricted_action|cannot_post)\b/.test(message);
}

export { resolveWorkspaceDefaultCwd } from "./admission.js";

export interface ChannelRouterOptions {
  readonly harness: Harness;
  readonly storage?: Storage;
  readonly runtime?: Models;
  readonly worktrees?: ThreadWorktrees;
  readonly images?: ImagesHost;
  readonly host: NativeHost;
  readonly trust: WorkspaceTrust;
  readonly resolveDirectory: (cwd?: string) => string;
  readonly config: ChannelsConfig;
  readonly adapters: readonly ChannelAdapter[];
  readonly progressIntervalMs?: number;
  readonly backfillPaceMs?: number;
  readonly deliveryRetryBaseMs?: number;
  readonly deliveryRetryMaxMs?: number;
  readonly faux?: boolean;
  readonly onWarn?: (code: string) => void;
  readonly now?: () => number;
  readonly telemetry?: TelemetryContext;
}

interface ActiveResponse {
  handle: ResponseHandle;
  target: ReplyTarget;
  waiters: number;
  finalized: boolean;
  progress?: { stop(): Promise<void> };
}

export class ChannelRouter {
  readonly #opts: ChannelRouterOptions;
  readonly #telemetry: TelemetryContext;
  readonly #adapters = new Map<ChannelPlatform, ChannelAdapter>();
  readonly #threadLanes = new Map<string, Promise<void>>();
  readonly #workspaceLocks = new Map<string, Promise<void>>();
  readonly #bindLocks = new Map<number, Promise<void>>();
  readonly #mirrorLocks = new Map<number, Promise<void>>();
  readonly #activeResponses = new Map<number, ActiveResponse>();
  readonly #watchingKeys = new Set<string>();
  readonly #delivering = new Map<string, Promise<boolean>>();
  readonly #rateGate = new ContainerRateGate();
  readonly #imageFitter?: QueuedImageFitter;
  readonly #threadStartParents = new Map<number, ConversationId>();
  readonly #waiters = new Set<Promise<void>>();
  readonly #pendingObserve = new Set<ConversationId>();
  readonly #observedSubs = new Map<ConversationId, SubmissionRecord[]>();
  readonly #life = new AbortController();
  #observeScheduled?: NodeJS.Immediate;
  #detachCommits?: () => void;
  #started = false;
  #closed = false;

  constructor(options: ChannelRouterOptions) {
    this.#opts = options;
    this.#telemetry = options.telemetry ?? NOOP_TELEMETRY_CONTEXT;
    if (options.images) {
      this.#imageFitter = new QueuedImageFitter(options.images);
    }
    for (const adapter of options.adapters) {
      this.#adapters.set(adapter.platform, adapter);
    }
  }

  get active(): boolean {
    return this.#started && !this.#closed && this.#adapters.size > 0;
  }

  #now(): number {
    return this.#opts.now ? this.#opts.now() : Date.now();
  }

  #ctx(signal: AbortSignal = this.#life.signal): Context {
    return withAbortSignal(signal, BACKGROUND_CONTEXT);
  }

  #warn(code: string): void {
    this.#opts.onWarn?.(code);
  }

  async start(): Promise<void> {
    if (this.#started || this.#closed) return;
    this.#started = true;

    await this.#syncExplicitBindingsLocal();

    for (const adapter of this.#adapters.values()) {
      await adapter.start(event => this.handleEvent(event), this.#life.signal);
    }

    this.#attachCommitObserver();
    await this.reconcilePending();

    if (this.#opts.config.backfill.enabled) {
      this.#trackWaiter(
        runChannelBackfill({
          harness: this.#opts.harness,
          storage: this.#opts.storage,
          trust: this.#opts.trust,
          resolveDirectory: this.#opts.resolveDirectory,
          config: this.#opts.config,
          adapters: [...this.#adapters.values()],
          workspaceMutex: (key, fn) => this.#withMutex(this.#workspaceLocks, key, fn),
          bindMutex: (id, fn) => this.#withMutex(this.#bindLocks, id, fn),
          mirrorMutex: (id, fn) => this.#withMutex(this.#mirrorLocks, id, fn),
          ...(this.#opts.backfillPaceMs !== undefined ? { paceMs: this.#opts.backfillPaceMs } : {}),
          now: this.#opts.now,
          onWarn: code => this.#warn(code),
        }, this.#life.signal).then(() => {}),
      );
    }
  }

  async stop(): Promise<void> {
    if (this.#closed) return;
    this.#closed = true;
    this.#life.abort();
    if (this.#observeScheduled) {
      clearImmediate(this.#observeScheduled);
      this.#observeScheduled = undefined;
    }
    this.#detachCommits?.();
    this.#detachCommits = undefined;
    this.#pendingObserve.clear();

    await Promise.allSettled([...this.#activeResponses.values()].map(a => a.progress?.stop()));
    await Promise.allSettled([...this.#adapters.values()].map(adapter => adapter.stop()));
    await Promise.allSettled([...this.#waiters]);
    this.#activeResponses.clear();
  }

  // Record explicit config mappings locally without blocking startup on external API I/O.
  // Container safety (`is_shared` / `is_archived`) is enforced by the adapter before any send.
  async #syncExplicitBindingsLocal(): Promise<void> {
    const groups: Array<{ platform: ChannelPlatform; entries: Readonly<Record<string, string>> }> = [];
    if (this.#opts.config.slack) {
      groups.push({ platform: "slack", entries: this.#opts.config.slack.channels });
    }
    if (this.#opts.config.telegram) {
      groups.push({ platform: "telegram", entries: this.#opts.config.telegram.chats });
    }
    for (const group of groups) {
      for (const [containerId, rawCwd] of Object.entries(group.entries)) {
        if (this.#life.signal.aborted) return;
        try {
          const cwd = this.#opts.resolveDirectory(rawCwd);
          const trustedPath = (await this.#opts.trust.binding(cwd, this.#life.signal)).path;
          const wsKey = await workspaceIdentity(trustedPath, this.#life.signal);
          const wsId = workspaceId(wsKey);
          const wsName = workspaceName(wsKey);
          const defaultCwd = await resolveWorkspaceDefaultCwd(wsKey, trustedPath, this.#opts.trust, this.#life.signal);
          const binding: WorkspaceBinding = {
            platform: group.platform,
            workspaceId: wsId,
            workspaceName: wsName,
            defaultCwd,
            containerId,
            channelName: wsName,
            createdAtMs: this.#now(),
          };
          await this.#opts.harness.commit(tx => recordWorkspaceBinding(tx, binding), this.#ctx());
        } catch {
          this.#warn("channel_explicit_binding_skipped");
        }
      }
    }
  }

  #attachCommitObserver(): void {
    this.#detachCommits = this.#opts.harness.observeCommits({
      advance: ({ changes }) => {
        // Strictly off-line: never run commits, snapshots, FS, Git, or network I/O here.
        if (this.#closed) return;
        for (const change of changes) {
          if (change.type === "entry") {
            if (change.value.kind === threadStartNoticeKind) {
              const text = object(change.value.data) && typeof change.value.data.text === "string"
                ? change.value.data.text : "";
              const match = /^Thread (\d+) (?:allocated|admitted)/.exec(text);
              if (match) {
                if (this.#threadStartParents.size >= MAX_OBSERVED_QUEUE) {
                  const firstKey = this.#threadStartParents.keys().next().value;
                  if (firstKey !== undefined) this.#threadStartParents.delete(firstKey);
                }
                this.#threadStartParents.set(Number(match[1]), change.value.conversationId);
              }
              continue;
            }
            if (!isMirrorablePromptEntry(change.value.kind)) continue;
            if (this.#pendingObserve.size < MAX_OBSERVED_QUEUE) {
              this.#pendingObserve.add(change.value.conversationId);
            }
          } else if (change.type === "submission") {
            const sub = change.value;
            if (sub.type === "write") continue;
            if (!this.#opts.storage) {
              const list = this.#observedSubs.get(sub.conversationId) ?? [];
              const idx = list.findIndex(item => item.id === sub.id);
              if (idx >= 0) list[idx] = sub;
              else list.push(sub);
              if (list.length > 64) list.splice(0, list.length - 64);
              this.#observedSubs.set(sub.conversationId, list);
            }
            if (sub.status !== "done" && sub.status !== "unanswered") continue;
            if (this.#pendingObserve.size < MAX_OBSERVED_QUEUE) {
              this.#pendingObserve.add(sub.conversationId);
            }
          }
        }
        if (this.#pendingObserve.size > 0 && !this.#observeScheduled) {
          this.#observeScheduled = setImmediate(() => {
            this.#observeScheduled = undefined;
            void this.#drainObserved();
          });
        }
      },
      end: () => {
        this.#pendingObserve.clear();
      },
    }).detach;
  }

  async #drainObserved(): Promise<void> {
    if (this.#closed) return;
    const ids = [...this.#pendingObserve];
    this.#pendingObserve.clear();
    for (const threadId of ids) {
      if (this.#closed) return;
      const task = this.syncThread(threadId, this.#life.signal).catch(() => {
        this.#warn("channel_lazy_bind_failed");
      });
      this.#trackWaiter(task);
      await task;
    }
  }

  /**
   * Ensure a thread is lazily bound if eligible, then mirror any new non-channel
   * prompts and settled standing answers/failures into its bound channel thread.
   */
  async syncThread(threadId: ConversationId, signal: AbortSignal = this.#life.signal): Promise<void> {
    if (this.#closed || signal.aborted) return;
    await this.ensureThreadBound(threadId, signal);
    await this.mirrorThread(threadId, signal);
  }

  #isAuthorized(platform: ChannelPlatform, authorId: string, isBot?: boolean): boolean {
    if (isBot) return false;
    if (platform === "slack") return !!this.#opts.config.slack?.allowedUserIds.includes(authorId);
    if (platform === "telegram") return !!this.#opts.config.telegram?.allowedUserIds.includes(authorId);
    return false;
  }

  #ownerUserId(platform: ChannelPlatform): string | undefined {
    if (platform === "slack") return this.#opts.config.slack?.ownerUserId;
    return this.#opts.config.telegram?.allowedUserIds[0];
  }

  #isPrivateDefault(platform: ChannelPlatform): boolean {
    return platform === "slack" ? (this.#opts.config.slack?.private ?? true) : true;
  }

  #withMutex<K>(map: Map<K, Promise<void>>, key: K, fn: () => Promise<void>): Promise<void> {
    const prev = map.get(key) ?? Promise.resolve();
    const next = prev.catch(() => {}).then(fn);
    const wrapped = next.finally(() => {
      if (map.get(key) === wrapped) map.delete(key);
    });
    map.set(key, wrapped);
    return wrapped;
  }

  #trackWaiter(promise: Promise<void>): void {
    const tracked = promise.catch(() => {}).finally(() => {
      this.#waiters.delete(tracked);
    });
    this.#waiters.add(tracked);
  }

  async handleEvent(event: InboundEvent): Promise<ChannelEventOutcome> {
    if (this.#closed) return "permanent";
    const adapter = this.#adapters.get(event.platform);
    if (!adapter) return "permanent";
    if (!this.#isAuthorized(event.platform, event.author.id, event.author.isBot)) return "permanent";

    const platform = event.platform === "slack" || event.platform === "telegram" ? event.platform : "other";
    return startHushSpan(
      this.#telemetry,
      "hush.channel.event",
      { platform, kind: event.kind },
      async (ctx) => {
        let outcome: ChannelEventOutcome = "permanent";
        try {
          // This boundary precedes conversation lookup/creation, commands, Git, downloads,
          // and submission admission. Slack applies its normal verified-container TTL here.
          try {
            await adapter.authorizeContainer?.(event.containerId, this.#life.signal);
          } catch (error) {
            if (!this.#life.signal.aborted) this.#warn("channel_container_unauthorized");
            outcome = failureOutcome(error);
            return outcome;
          }

          if (event.kind === "command") {
            // Commands (!stop, !status) execute immediately outside per-thread delivery lanes.
            outcome = (await this.#handleCommand(adapter, event, ctx)) ?? "permanent";
            return outcome;
          }

          const threadKey = event.threadId ?? event.messageId;
          const laneKey = `${event.platform}:${event.containerId}:${threadKey}`;
          await this.#withMutex(this.#threadLanes, laneKey, async () => {
            outcome = await this.#handleMessage(adapter, event, ctx);
          });
          return outcome;
        } catch (error) {
          ctx.telemetry.setStatus({
            status: "error",
            error: { name: "Error", message: "channel_event_error" },
          });
          throw error;
        } finally {
          ctx.telemetry.setAttributes({ outcome });
        }
      },
      this.#ctx(),
    );
  }

  async #handleCommand(adapter: ChannelAdapter, event: InboundCommandEvent, ctx: Context): Promise<ChannelEventOutcome | void> {
    const target: ReplyTarget = {
      platform: event.platform,
      containerId: event.containerId,
      threadId: event.threadId ?? event.messageId,
      messageId: event.messageId,
    };
    let admitted = false;
    let mutated = false;
    try {
      if (event.command === "stop") {
        const bound = await this.#lookupBoundThread(event.platform, event.containerId, target.threadId, ctx);
        const handle = await adapter.openResponse(target, this.#life.signal);
        if (!bound) {
          await handle.complete({ text: "No Hush thread is linked to this conversation." }, this.#life.signal);
          return;
        }
        mutated = true;
        const stopped = await stopChannelThread(this.#opts.harness, bound.hushThreadId as ConversationId, ctx);
        await handle.complete({ text: stopped ? "Stopped." : "Could not confirm stop." }, this.#life.signal);
        return;
      }

      if (event.command === "status") {
        const text = await this.#formatStatus(event.platform, event.containerId, event.threadId, ctx);
        const handle = await adapter.openResponse(target, this.#life.signal);
        await handle.complete({ text }, this.#life.signal);
        return;
      }

      if (event.command === "compact") {
        const bound = await this.#lookupBoundThread(event.platform, event.containerId, target.threadId, ctx);
        const handle = await adapter.openResponse(target, this.#life.signal);
        if (!bound) {
          await handle.complete({ text: "No Hush thread is linked to this conversation." }, this.#life.signal);
          return;
        }
        mutated = true;
        const reply = await runCompactCommand(this.#opts.harness, this.#opts.host, bound.hushThreadId as ConversationId, event.args, ctx);
        await handle.complete({ text: reply }, this.#life.signal);
        return;
      }

      if (event.command === "model") {
        const bound = await this.#lookupBoundThread(event.platform, event.containerId, target.threadId, ctx);
        const handle = await adapter.openResponse(target, this.#life.signal);
        if (!bound) {
          await handle.complete({ text: "No Hush thread is linked to this conversation." }, this.#life.signal);
          return;
        }
        mutated = true;
        const reply = await runModelCommand(
          this.#opts.harness,
          this.#opts.host,
          this.#opts.runtime,
          bound.hushThreadId as ConversationId,
          event.args,
          ctx,
          this.#life.signal,
        );
        await handle.complete({ text: reply }, this.#life.signal);
        return;
      }

      if (event.command === "archive") {
        const bound = await this.#lookupBoundThread(event.platform, event.containerId, target.threadId, ctx);
        const handle = await adapter.openResponse(target, this.#life.signal);
        if (!bound) {
          await handle.complete({ text: "No Hush thread is linked to this conversation." }, this.#life.signal);
          return;
        }
        mutated = true;
        const reply = await runArchiveCommand(this.#opts.harness, bound.hushThreadId as ConversationId, ctx);
        await handle.complete({ text: reply }, this.#life.signal);
        return;
      }

      if (event.command === "threads") {
        const ws = await this.#resolveContainerWorkspace(event.platform, event.containerId, ctx);
        const handle = await adapter.openResponse(target, this.#life.signal);
        if (!ws) {
          await handle.complete({ text: "This channel is not bound to a Hush workspace." }, this.#life.signal);
          return;
        }
        const reply = await runThreadsCommand(
          this.#opts.harness,
          this.#opts.trust,
          this.#opts.resolveDirectory,
          ws.defaultCwd,
          ctx,
          this.#life.signal,
          this.#opts.config.excludePaths,
        );
        await handle.complete({ text: reply }, this.#life.signal);
        return;
      }

      if (event.command === "attach") {
        const ws = await this.#resolveContainerWorkspace(event.platform, event.containerId, ctx);
        const handle = await adapter.openResponse(target, this.#life.signal);
        if (!ws || ws.archived) {
          await handle.complete({ text: "This channel is not bound to an active Hush workspace." }, this.#life.signal);
          return;
        }
        mutated = true;
        const reply = await runAttachCommand(
          this.#opts.harness,
          this.#opts.trust,
          this.#opts.resolveDirectory,
          adapter,
          event.platform,
          event.containerId,
          ws.channelName ?? ws.workspaceName,
          ws.defaultCwd,
          event.args,
          this.#now(),
          ctx,
          this.#life.signal,
          {
            storage: this.#opts.storage,
            excludePaths: this.#opts.config.excludePaths,
            allowRebindSlot: !!adapter.capabilities.singleThreadContainer,
            bindMutex: (id, fn) => this.#withMutex(this.#bindLocks, id, fn),
            mirrorMutex: (id, fn) => this.#withMutex(this.#mirrorLocks, id, fn),
          },
        );
        await handle.complete({ text: reply }, this.#life.signal);
        return;
      }

      if (event.command === "wt") {
        const laneKey = `${event.platform}:${event.containerId}:${target.threadId}`;
        await this.#withMutex(this.#threadLanes, laneKey, async () => {
          const ws = await this.#resolveContainerWorkspace(event.platform, event.containerId, ctx);
          if (!ws || ws.archived) {
            const handle = await adapter.openResponse(target, this.#life.signal);
            await handle.complete({ text: "This channel is not bound to an active Hush workspace." }, this.#life.signal);
            return;
          }
          if (!event.args.trim()) {
            const handle = await adapter.openResponse(target, this.#life.signal);
            await handle.complete({ text: "Usage: !wt <prompt>" }, this.#life.signal);
            return;
          }
          const created = await createWorktreeThread(
            this.#opts.harness,
            this.#opts.host,
            this.#opts.worktrees,
            ws.defaultCwd,
            event.args,
            ctx,
            this.#life.signal,
          );
          mutated = true;
          await this.#opts.harness.commit(tx => recordThreadBinding(tx, {
            platform: event.platform,
            containerId: event.containerId,
            threadId: target.threadId,
            hushThreadId: created.threadId,
            channelName: ws.channelName ?? ws.workspaceName,
            createdAtMs: this.#now(),
          }), ctx);
          const conv = await this.#opts.harness.conversation(created.threadId, ctx);
          if (!conv) return;
          const syntheticMsg: InboundMessageEvent = {
            kind: "message",
            eventId: event.eventId,
            requestId: `${event.platform}:wt:${event.eventId}`,
            platform: event.platform,
            containerId: event.containerId,
            threadId: target.threadId,
            messageId: event.messageId,
            author: event.author,
            text: event.args,
            attachments: [],
            timestampMs: event.timestampMs,
          };
          const { submissionId, pending } = await admitChannelInput(
            this.#opts.harness,
            this.#opts.host,
            conv,
            syntheticMsg,
            target,
            this.#now(),
            ctx,
          );
          admitted = true;
          const responseReady = Promise.withResolvers<void>();
          this.#startSettlementWatch(adapter, pending, submissionId, responseReady.promise);
          try {
            const active = await this.#acquireResponseHandle(adapter, conv.id, target);
            await active.handle.ack("started", this.#life.signal).catch(() => {});
          } catch {
            this.#warn("channel_response_open_failed");
          } finally {
            responseReady.resolve();
          }
        });
        return;
      }

      if (event.command === "new") {
        const laneKey = `${event.platform}:${event.containerId}:${target.threadId}`;
        await this.#withMutex(this.#threadLanes, laneKey, async () => {
          const ws = await this.#resolveContainerWorkspace(event.platform, event.containerId, ctx);
          if (!ws || ws.archived) {
            const handle = await adapter.openResponse(target, this.#life.signal);
            await handle.complete({ text: "This channel is not bound to an active Hush workspace." }, this.#life.signal);
            return;
          }
          const prompt = event.args.trim();
          if (!adapter.capabilities.singleThreadContainer && !prompt) {
            const handle = await adapter.openResponse(target, this.#life.signal);
            await handle.complete({ text: "Usage: !new <prompt> (or send a new message/topic to start a thread)." }, this.#life.signal);
            return;
          }

          const trustedCwd = await this.#opts.trust.require(ws.defaultCwd, this.#life.signal);
          const defaults = await this.#opts.host.defaults?.(trustedCwd, ctx);
          const conv = await this.#opts.harness.createConversation({
            ownership: ownerless,
            agent: { ...defaults, cwd: trustedCwd },
          }, ctx);
          mutated = true;
          const channelName = ws.channelName ?? ws.workspaceName;

          let bindTarget = target;
          if (!adapter.capabilities.singleThreadContainer) {
            const rootText = formatRootMessage(undefined, threadLabel(prompt, 140), conv.id);
            const posted = await adapter.postRoot(event.containerId, rootText, this.#life.signal);
            bindTarget = {
              platform: event.platform,
              containerId: event.containerId,
              threadId: posted.threadId,
              messageId: posted.messageId,
            };
          }

          await this.#opts.harness.commit(tx => recordThreadBinding(tx, {
            platform: event.platform,
            containerId: event.containerId,
            threadId: bindTarget.threadId,
            hushThreadId: conv.id,
            ...(channelName ? { channelName } : {}),
            createdAtMs: this.#now(),
          }), ctx);

          if (!prompt) {
            const handle = await adapter.openResponse(bindTarget, this.#life.signal);
            await handle.complete({ text: `Started new thread ${conv.id}.` }, this.#life.signal);
            return;
          }

          const syntheticMsg: InboundMessageEvent = {
            kind: "message",
            eventId: event.eventId,
            requestId: `${event.platform}:new:${event.eventId}`,
            platform: event.platform,
            containerId: event.containerId,
            threadId: bindTarget.threadId,
            messageId: bindTarget.messageId,
            author: event.author,
            text: prompt,
            attachments: [],
            timestampMs: event.timestampMs,
          };
          const { submissionId, pending } = await admitChannelInput(
            this.#opts.harness,
            this.#opts.host,
            conv,
            syntheticMsg,
            bindTarget,
            this.#now(),
            ctx,
          );
          admitted = true;
          const responseReady = Promise.withResolvers<void>();
          this.#startSettlementWatch(adapter, pending, submissionId, responseReady.promise);
          try {
            const active = await this.#acquireResponseHandle(adapter, conv.id, bindTarget);
            await active.handle.ack("started", this.#life.signal).catch(() => {});
          } catch {
            this.#warn("channel_response_open_failed");
          } finally {
            responseReady.resolve();
          }
        });
        return;
      }

      const handle = await adapter.openResponse(target, this.#life.signal);
      await handle.complete({ text: `Command \`!${event.command}\` is not available yet.` }, this.#life.signal);
    } catch (error) {
      if (!admitted && !mutated && this.#life.signal.aborted) return "retryable";
      if (!this.#life.signal.aborted) {
        this.#warn("channel_command_failed");
        try {
          const handle = await adapter.openResponse(target, this.#life.signal);
          await handle.fail(publicErrorMessage(error), false, this.#life.signal);
        } catch {
          /* best effort */
        }
      }
      return admitted ? "admitted" : mutated ? "permanent" : failureOutcome(error);
    }
  }

  async #formatStatus(
    platform: ChannelPlatform,
    containerId: string,
    extThreadId: string | undefined,
    ctx: Context,
  ): Promise<string> {
    if (extThreadId) {
      const bound = await this.#lookupBoundThread(platform, containerId, extThreadId, ctx);
      if (bound) return formatThreadStatus(this.#opts.harness, bound.hushThreadId as ConversationId, ctx);
    }
    const ws = await this.#resolveContainerWorkspace(platform, containerId, ctx);
    if (!ws) return "This channel is not bound to a Hush workspace.";
    let trusted = false;
    try {
      await this.#opts.trust.binding(ws.defaultCwd, this.#life.signal);
      trusted = true;
    } catch {
      trusted = false;
    }
    return [
      `Workspace: ${ws.workspaceName}`,
      `CWD: ${ws.defaultCwd}`,
      `Trust: ${trusted ? "trusted" : "not trusted"}`,
      ...(ws.archived ? ["State: archived"] : []),
    ].join("\n");
  }

  async #lookupBoundThread(platform: ChannelPlatform, containerId: string, extThreadId: string, ctx: Context) {
    return (await this.#opts.harness.snapshot(ThreadBindingDoc, threadDocKey(platform, containerId, extThreadId), ctx))?.binding;
  }

  async #resolveContainerWorkspace(
    platform: ChannelPlatform,
    containerId: string,
    ctx: Context,
  ): Promise<{ workspaceId?: string; workspaceName: string; defaultCwd: string; channelName?: string; archived?: boolean } | undefined> {
    const stored = await this.#opts.harness.snapshot(ContainerWorkspaceDoc, containerDocKey(platform, containerId), ctx);
    if (stored?.defaultCwd) {
      return {
        workspaceId: stored.workspaceId,
        workspaceName: stored.workspaceName ?? stored.channelName ?? basename(stored.defaultCwd),
        defaultCwd: stored.defaultCwd,
        channelName: stored.channelName,
        archived: stored.archived,
      };
    }
    const explicitCwd = platform === "slack"
      ? this.#opts.config.slack?.channels[containerId]
      : this.#opts.config.telegram?.chats[containerId];
    if (!explicitCwd) return undefined;
    const cwd = this.#opts.resolveDirectory(explicitCwd);
    return { workspaceName: basename(cwd), defaultCwd: cwd };
  }

  async #handleMessage(adapter: ChannelAdapter, event: InboundMessageEvent, ctx: Context): Promise<ChannelEventOutcome> {
    const target: ReplyTarget = {
      platform: event.platform,
      containerId: event.containerId,
      threadId: event.threadId ?? event.messageId,
      messageId: event.messageId,
    };

    let bound = await this.#lookupBoundThread(event.platform, event.containerId, target.threadId, ctx);
    let conv: Conversation | undefined;
    let channelName = bound?.channelName;

    if (bound) {
      const existing = await this.#opts.harness.conversation(bound.hushThreadId as ConversationId, ctx);
      const row = existing ? await this.#opts.harness.commit(tx => tx.conversation(existing.id), ctx) : undefined;
      if (existing && row && !row.owner) conv = existing;
      else bound = undefined;
    }

    if (!conv) {
      const ws = await this.#resolveContainerWorkspace(event.platform, event.containerId, ctx);
      if (!ws || ws.archived) return "permanent";
      channelName = ws.channelName ?? ws.workspaceName;
      try {
        const trustedCwd = await this.#opts.trust.require(ws.defaultCwd, this.#life.signal);
        const defaults = await this.#opts.host.defaults?.(trustedCwd, ctx);
        conv = await this.#opts.harness.createConversation({
          ownership: ownerless,
          agent: { ...defaults, cwd: trustedCwd },
          init: async (tx, threadId) => {
            await recordThreadBinding(tx, {
              platform: event.platform,
              containerId: event.containerId,
              threadId: target.threadId,
              hushThreadId: threadId,
              ...(channelName ? { channelName } : {}),
              createdAtMs: this.#now(),
            });
          },
        }, ctx);
      } catch (error) {
        if (this.#life.signal.aborted) return "retryable";
        this.#warn("channel_thread_create_failed");
        try {
          const handle = await adapter.openResponse(target, this.#life.signal);
          await handle.fail(publicErrorMessage(error), true, this.#life.signal);
        } catch {
          /* best effort */
        }
        return failureOutcome(error);
      }
    }

    try {
      const downloadedImages: ImageBytes[] = [];
      const imageRefs = event.attachments.filter(isImageAttachment);
      if (imageRefs.length > 0 && adapter.downloadAttachment) {
        for (const ref of imageRefs) {
          const fetched = await adapter.downloadAttachment(ref, this.#life.signal);
          downloadedImages.push({ data: fetched.bytes, mimeType: fetched.mimeType });
          checkAggregateImageBytes(downloadedImages);
        }
      }

      const { submissionId, pending, existing } = await admitChannelInput(
        this.#opts.harness,
        this.#opts.host,
        conv,
        event,
        target,
        this.#now(),
        ctx,
        downloadedImages.length > 0 ? { images: downloadedImages, fitter: this.#imageFitter } : undefined,
      );
      if (existing && this.#watchingKeys.has(pending.key)) return "admitted";

      // Arm durable recovery before any response-network setup. The readiness gate
      // only preserves ack/response-handle ordering; it never gates watch creation.
      const responseReady = Promise.withResolvers<void>();
      this.#startSettlementWatch(adapter, pending, submissionId, responseReady.promise);
      try {
        const active = await this.#acquireResponseHandle(adapter, conv.id, target);
        await active.handle.ack(active.waiters > 1 ? "steered" : "started", this.#life.signal).catch(() => {});
      } catch {
        this.#warn("channel_response_open_failed");
      } finally {
        responseReady.resolve();
      }
      return "admitted";
    } catch (error) {
      if (this.#life.signal.aborted) return "retryable";
      this.#warn("channel_submit_failed");
      try {
        const handle = await adapter.openResponse(target, this.#life.signal);
        await handle.fail(publicErrorMessage(error), true, this.#life.signal);
      } catch {
        /* best effort */
      }
      return failureOutcome(error);
    }
  }

  async #acquireResponseHandle(adapter: ChannelAdapter, threadId: ConversationId, target: ReplyTarget): Promise<ActiveResponse> {
    const current = this.#activeResponses.get(threadId);
    if (current && !current.finalized) {
      current.waiters += 1;
      return current;
    }
    const handle = await adapter.openResponse(target, this.#life.signal);
    const created: ActiveResponse = { handle, target, waiters: 1, finalized: false };
    if (adapter.capabilities.canEditMessages && (this.#opts.progressIntervalMs ?? 1) > 0) {
      created.progress = await attachLiveProgress(
        this.#opts.harness,
        threadId,
        target.containerId,
        handle,
        this.#rateGate,
        this.#ctx(),
        {
          ...(this.#opts.progressIntervalMs !== undefined ? { minIntervalMs: this.#opts.progressIntervalMs } : {}),
          onWarn: code => this.#warn(code),
        },
      );
    }
    this.#activeResponses.set(threadId, created);
    return created;
  }

  async #consumeResponseHandle(adapter: ChannelAdapter, threadId: ConversationId, target: ReplyTarget): Promise<ResponseHandle> {
    const current = this.#activeResponses.get(threadId);
    if (current && !current.finalized) {
      current.finalized = true;
      current.waiters = Math.max(0, current.waiters - 1);
      if (this.#activeResponses.get(threadId) === current) this.#activeResponses.delete(threadId);
      await current.progress?.stop();
      return current.handle;
    }
    return adapter.openResponse(target, this.#life.signal);
  }

  #releaseResponseWaiter(threadId: ConversationId): void {
    const current = this.#activeResponses.get(threadId);
    if (!current) return;
    current.waiters = Math.max(0, current.waiters - 1);
    if (current.waiters === 0 && this.#activeResponses.get(threadId) === current) {
      this.#activeResponses.delete(threadId);
      void current.progress?.stop();
    }
  }

  /**
   * Deliver-then-claim single-flight guard: prevents duplicate in-process posts
   * for steered submissions sharing one answer/failure key, and only persists
   * settled/removed state AFTER the external channel send succeeds so transient
   * HTTP errors or crashes never permanently drop a reply.
   */
  async #deliverOnce(
    deliveryKey: string,
    alreadySettled: () => Promise<boolean>,
    send: () => Promise<void>,
    commitSettled: () => Promise<void>,
    cleanupDuplicatePending: () => Promise<void>,
  ): Promise<boolean> {
    const inflight = this.#delivering.get(deliveryKey);
    if (inflight) {
      const ok = await inflight;
      if (ok) await cleanupDuplicatePending();
      return ok;
    }

    // Register in-flight promise synchronously before any `await` so concurrent
    // steered waiters waking in the same tick coalesce into one delivery.
    let work!: Promise<boolean>;
    work = (async () => {
      try {
        if (await alreadySettled()) {
          await cleanupDuplicatePending();
          return true;
        }
        let delivered = false;
        for (let attempt = 0; !delivered; attempt++) {
          try {
            await send();
            delivered = true;
          } catch (error) {
            if (this.#life.signal.aborted || permanentDeliveryError(error)) return false;
            this.#warn("channel_delivery_failed");
            const base = this.#opts.deliveryRetryBaseMs ?? DEFAULT_DELIVERY_RETRY_BASE_MS;
            const cap = this.#opts.deliveryRetryMaxMs ?? DEFAULT_DELIVERY_RETRY_MAX_MS;
            const backoff = Math.min(base * 2 ** Math.min(attempt, 20), cap);
            const retryMs = error instanceof RetryAfterError ? Math.max(backoff, error.retryAfterMs) : backoff;
            await delay(retryMs, undefined, { signal: this.#life.signal }).catch(() => {});
            if (this.#life.signal.aborted) return false;
          }
        }
        // Never repeat a successful external send because its durable claim failed.
        await commitSettled();
        return true;
      } catch {
        if (!this.#life.signal.aborted) this.#warn("channel_delivery_failed");
        return false;
      } finally {
        if (this.#delivering.get(deliveryKey) === work) this.#delivering.delete(deliveryKey);
      }
    })();
    this.#delivering.set(deliveryKey, work);
    return work;
  }

  async #watchSettlement(
    adapter: ChannelAdapter,
    pending: PendingReply,
    submissionId: SubmissionId,
    responseReady?: Promise<void>,
  ): Promise<void> {
    const ctx = this.#ctx();
    const threadId = pending.hushThreadId as ConversationId;
    const target: ReplyTarget = {
      platform: pending.platform,
      containerId: pending.containerId,
      threadId: pending.threadId,
      messageId: pending.messageId,
    };

    try {
      const sub = await this.#opts.harness.submission(submissionId, ctx);
      if (!sub) {
        await this.#opts.harness.commit(tx => removePendingReply(tx, pending.key), ctx).catch(() => {});
        this.#releaseResponseWaiter(threadId);
        return;
      }

      const settled = await sub.wait(ctx);
      if (this.#life.signal.aborted) return;
      await responseReady;

      if (settled.status === "done" && settled.type === "input") {
        const answerId = settled.answer as EntryId;
        const deliveryKey = `${threadId}:a:${answerId}`;
        let handle: ResponseHandle | undefined;
        await this.#deliverOnce(
          deliveryKey,
          async () => !!(await this.#opts.harness.snapshot(ChannelLinkDoc, threadId, ctx))?.settledAnswers?.includes(answerId),
          async () => {
            const conv = await this.#opts.harness.conversation(threadId, ctx);
            const page = conv ? await conv.entries({ minEntryId: answerId, maxEntryId: answerId }, 1, undefined, ctx) : undefined;
            const message = page?.items[0]?.model?.[0];
            handle ??= await this.#consumeResponseHandle(adapter, threadId, target);
            if (message?.role === "assistant" && (message as AssistantMessage).stopReason === "aborted") {
              await handle.fail("Stopped.", false, this.#life.signal);
              return;
            }
            const text = extractAssistantText(message) || "(No response text.)";
            const usage = sumUsage(await this.#opts.harness.snapshot(UsageDoc, threadId, ctx));
            await handle.complete({ text, usage }, this.#life.signal);
          },
          async () => {
            await this.#opts.harness.commit(tx => claimSettledAnswer(tx, threadId, answerId, pending.key), ctx);
          },
          async () => {
            await this.#opts.harness.commit(tx => removePendingReply(tx, pending.key), ctx).catch(() => {});
            this.#releaseResponseWaiter(threadId);
          },
        );
        return;
      }

      if (settled.status === "unanswered") {
        const live = await this.#opts.harness.snapshot(LiveDoc, threadId, ctx);
        const failure: RunFailure = live?.runFailure ?? {
          taskId: settled.id as unknown as RunFailure["taskId"],
          inputs: [settled.id],
          reason: settled.reason as RunFailure["reason"],
          ...(typeof settled.detail === "string" ? { detail: settled.detail } : {}),
        };
        const failureKey = live?.runFailure?.taskId ?? settled.id;
        const deliveryKey = `${threadId}:f:${failureKey}`;
        let handle: ResponseHandle | undefined;
        await this.#deliverOnce(
          deliveryKey,
          async () => !!(await this.#opts.harness.snapshot(ChannelLinkDoc, threadId, ctx))?.settledFailures?.includes(failureKey),
          async () => {
            handle ??= await this.#consumeResponseHandle(adapter, threadId, target);
            if (settled.reason === "aborted") {
              await handle.fail("Stopped.", false, this.#life.signal);
              return;
            }
            const detail = failureDetail(failure, !!this.#opts.faux);
            const summary = detail
              ? `Turn ended without an answer (${settled.reason}): ${detail}`
              : `Turn ended without an answer (${settled.reason}).`;
            await handle.fail(summary, actionableFailure(failure.reason), this.#life.signal);
          },
          async () => {
            await this.#opts.harness.commit(tx => claimSettledFailure(tx, threadId, failureKey, pending.key), ctx);
          },
          async () => {
            await this.#opts.harness.commit(tx => removePendingReply(tx, pending.key), ctx).catch(() => {});
            this.#releaseResponseWaiter(threadId);
          },
        );
        return;
      }

      await this.#opts.harness.commit(tx => removePendingReply(tx, pending.key), ctx).catch(() => {});
      this.#releaseResponseWaiter(threadId);
    } catch {
      if (this.#life.signal.aborted) return;
      this.#warn("channel_settlement_failed");
      this.#releaseResponseWaiter(threadId);
    }
  }

  #startSettlementWatch(
    adapter: ChannelAdapter,
    pending: PendingReply,
    submissionId: SubmissionId,
    responseReady?: Promise<void>,
  ): void {
    if (this.#watchingKeys.has(pending.key)) return;
    this.#watchingKeys.add(pending.key);
    this.#trackWaiter(
      this.#watchSettlement(adapter, pending, submissionId, responseReady).finally(() => {
        this.#watchingKeys.delete(pending.key);
      }),
    );
  }

  async reconcilePending(): Promise<void> {
    const ctx = this.#ctx();
    const index = await this.#opts.harness.snapshot(ChannelIndexDoc, ctx);
    for (const key of index?.pendingKeys ?? []) {
      if (this.#closed) return;
      const doc = await this.#opts.harness.snapshot(PendingReplyDoc, key, ctx);
      const pending = doc?.pending;
      if (!pending) {
        await this.#opts.harness.commit(tx => removePendingReply(tx, key), ctx).catch(() => {});
        continue;
      }
      const adapter = this.#adapters.get(pending.platform);
      if (!adapter) continue;
      this.#startSettlementWatch(adapter, pending, pending.submissionId as SubmissionId);
    }
    // Catch up any bound threads that had TUI turns settle while the backend was restarting.
    for (const tid of index?.boundThreadIds ?? []) {
      if (this.#closed) return;
      this.#trackWaiter(this.mirrorThread(tid as ConversationId, this.#life.signal).catch(() => {
        this.#warn("channel_mirror_catchup_failed");
      }));
    }
  }

  async #recentSubmissions(threadId: ConversationId, limit: number, ctx: Context): Promise<readonly SubmissionRecord[]> {
    if (this.#opts.storage) {
      const page = await this.#opts.storage.scanSubmissions({ conversationId: threadId, order: "descending" }, limit, undefined, ctx);
      return page.items;
    }
    return [...(this.#observedSubs.get(threadId) ?? [])].sort((a, b) => b.id - a.id).slice(0, limit);
  }

  async mirrorThread(threadId: ConversationId, signal: AbortSignal = this.#life.signal): Promise<void> {
    if (this.#closed || signal.aborted) return;
    await this.#withMutex(this.#mirrorLocks, threadId, async () => {
      if (this.#closed || signal.aborted) return;
      const ctx = this.#ctx(signal);
      const link = await this.#opts.harness.snapshot(ChannelLinkDoc, threadId, ctx);
      if (!link?.binding) return;

      const adapter = this.#adapters.get(link.binding.platform);
      if (!adapter) return;

      // Skip mirroring if the workspace container was archived.
      const ctDoc = await this.#opts.harness.snapshot(
        ContainerWorkspaceDoc,
        containerDocKey(link.binding.platform, link.binding.containerId),
        ctx,
      );
      if (ctDoc?.archived) return;

      const conv = await this.#opts.harness.conversation(threadId, ctx);
      if (!conv) return;
      const row = await this.#opts.harness.commit(tx => tx.conversation(threadId), ctx);
      if (!row || row.owner) return;

      const target: ReplyTarget = {
        platform: link.binding.platform,
        containerId: link.binding.containerId,
        threadId: link.binding.threadId,
        messageId: link.binding.threadId,
      };

      // Scan recent submissions once so we know which entries came from a channel (never echo)
      // and which non-channel submissions have settled.
      const recentSubs = await this.#recentSubmissions(threadId, 64, ctx);
      const channelEntryIds = new Set<number>();
      const entryRequestIds = new Map<number, string>();
      for (const sub of recentSubs) {
        if (sub.type === "input" && sub.entry !== undefined) {
          if (isChannelOriginRequest(sub.requestId)) channelEntryIds.add(sub.entry);
          if (sub.requestId) entryRequestIds.set(sub.entry, sub.requestId);
        }
      }

      // 1. Mirror new non-channel user prompts since lastMirroredEntryId.
      const lastMirrored = link.lastMirroredEntryId ?? 0;
      const page = await conv.entries(
        { order: "ascending", ...(lastMirrored > 0 ? { minEntryId: (lastMirrored + 1) as EntryId } : {}) },
        64,
        undefined,
        ctx,
      );
      let cursor = lastMirrored;
      for (const entry of page.items) {
        if (this.#closed || signal.aborted) return;
        if (entry.id <= cursor) continue;
        const promptText = extractMirroredUserPrompt(entry);
        if (promptText && !channelEntryIds.has(entry.id)) {
          const reqId = entryRequestIds.get(entry.id);
          const handle = await adapter.openResponse(target, signal);
          const sender = reqId?.startsWith("hush-schedule-") ? "scheduled" : "user";
          await handle.complete({ text: boundMirroredPrompt(promptText), sender }, signal);
        }
        cursor = entry.id;
        await this.#opts.harness.commit(tx => advanceMirroredEntry(tx, threadId, entry.id), ctx);
      }

      // 2. Mirror settled standing answers and failures in ascending submission order,
      // sharing the exact same `#deliverOnce` + `ChannelLinkDoc` ledger as Slack-origin turns.
      const floorEntry = link.mirrorFloorEntryId ?? 0;
      const floorSub = link.mirrorFloorSubmissionId ?? 0;
      const orderedSubs = [...recentSubs].reverse();
      for (const sub of orderedSubs) {
        if (this.#closed || signal.aborted) return;
        if (sub.type === "write") continue;
        // Channel-originated submissions are owned by `#watchSettlement` / `reconcilePending`.
        if (isChannelOriginRequest(sub.requestId)) continue;
        if (this.#watchingKeys.has(pendingDocKey(threadId, sub.id))) continue;

        if (sub.status === "done") {
          const answerId = sub.answer as EntryId;
          if (answerId <= floorEntry) continue;
          const deliveryKey = `${threadId}:a:${answerId}`;
          let handle: ResponseHandle | undefined;
          await this.#deliverOnce(
            deliveryKey,
            async () => !!(await this.#opts.harness.snapshot(ChannelLinkDoc, threadId, ctx))?.settledAnswers?.includes(answerId),
            async () => {
              const ansPage = await conv.entries({ minEntryId: answerId, maxEntryId: answerId }, 1, undefined, ctx);
              const message = ansPage.items[0]?.model?.[0];
              handle ??= await this.#consumeResponseHandle(adapter, threadId, target);
              if (message?.role === "assistant" && (message as AssistantMessage).stopReason === "aborted") {
                await handle.fail("Stopped.", false, signal);
                return;
              }
              const text = extractAssistantText(message) || "(No response text.)";
              const usage = sumUsage(await this.#opts.harness.snapshot(UsageDoc, threadId, ctx));
              await handle.complete({ text, usage }, signal);
            },
            async () => {
              await this.#opts.harness.commit(tx => claimSettledAnswer(tx, threadId, answerId), ctx);
            },
            async () => {
              this.#releaseResponseWaiter(threadId);
            },
          );
        } else if (sub.status === "unanswered") {
          if (sub.id <= floorSub) continue;
          const live = await this.#opts.harness.snapshot(LiveDoc, threadId, ctx);
          const failure: RunFailure = live?.runFailure ?? {
            taskId: sub.id as unknown as RunFailure["taskId"],
            inputs: [sub.id],
            reason: sub.reason as RunFailure["reason"],
            ...(typeof sub.detail === "string" ? { detail: sub.detail } : {}),
          };
          const failureKey = live?.runFailure?.taskId ?? sub.id;
          const deliveryKey = `${threadId}:f:${failureKey}`;
          let handle: ResponseHandle | undefined;
          await this.#deliverOnce(
            deliveryKey,
            async () => !!(await this.#opts.harness.snapshot(ChannelLinkDoc, threadId, ctx))?.settledFailures?.includes(failureKey),
            async () => {
              handle ??= await this.#consumeResponseHandle(adapter, threadId, target);
              if (sub.reason === "aborted") {
                await handle.fail("Stopped.", false, signal);
                return;
              }
              const detail = failureDetail(failure, !!this.#opts.faux);
              const summary = detail
                ? `Turn ended without an answer (${sub.reason}): ${detail}`
                : `Turn ended without an answer (${sub.reason}).`;
              await handle.fail(summary, actionableFailure(failure.reason), signal);
            },
            async () => {
              await this.#opts.harness.commit(tx => claimSettledFailure(tx, threadId, failureKey), ctx);
            },
            async () => {
              this.#releaseResponseWaiter(threadId);
            },
          );
        }
      }
    });
  }

  async ensureThreadBound(threadId: ConversationId, signal: AbortSignal = this.#life.signal): Promise<void> {
    if (this.#closed || signal.aborted) return;
    await this.#withMutex(this.#bindLocks, threadId, async () => {
      if (this.#closed || signal.aborted) return;
      const ctx = this.#ctx(signal);
      const row = await this.#opts.harness.commit(tx => tx.conversation(threadId), ctx);
      if (!row || row.owner) return;

      const [link, pres, agent] = await Promise.all([
        this.#opts.harness.snapshot(ChannelLinkDoc, threadId, ctx),
        this.#opts.harness.snapshot(ThreadPresentationDoc, threadId, ctx),
        this.#opts.harness.snapshot(AgentDoc, threadId, ctx),
      ]);
      if (link?.binding || pres?.archived || (pres?.checkout && !pres.checkout.ready)) return;

      const cwd = this.#opts.resolveDirectory(agent?.cwd);
      if (isPathExcluded(cwd, this.#opts.config.excludePaths)) return;

      // Verify WorkspaceTrust BEFORE invoking Git / workspaceIdentity probes.
      let trustedPath: string;
      try {
        trustedPath = (await this.#opts.trust.binding(cwd, signal)).path;
      } catch {
        return;
      }

      const conv = await this.#opts.harness.conversation(threadId, ctx);
      if (!conv) return;
      // Scan ascending so we always pick the thread's opening prompt (EntryQuery defaults to descending).
      const firstPage = await conv.entries({ order: "ascending" }, 16, undefined, ctx);
      const firstUser = firstPage.items.find(entry => extractMirroredUserPrompt(entry) !== undefined);
      if (!firstUser) return;

      // Inspect the newest entry and submissions so binding a pre-existing multi-turn thread
      // mirrors only the triggering turn rather than replaying historical turns.
      const newestPage = await conv.entries({ order: "descending" }, 16, undefined, ctx);
      const newestUser = newestPage.items.find(entry => extractMirroredUserPrompt(entry) !== undefined);
      const existingSubs = await this.#recentSubmissions(threadId, 16, ctx);
      let mirrorInit: MirrorInit;
      if (newestUser && newestUser.id > firstUser.id) {
        const floorEntry = newestUser.id - 1;
        const priorSub = existingSubs.find(s => s.type === "input" && s.entry !== undefined && s.entry <= floorEntry);
        mirrorInit = {
          lastMirroredEntryId: floorEntry,
          mirrorFloorEntryId: floorEntry,
          mirrorFloorSubmissionId: priorSub?.id ?? 0,
        };
      } else {
        // Brand-new thread: opening prompt is already shown in the root message, so start mirroring after it.
        mirrorInit = {
          lastMirroredEntryId: firstUser.id,
          mirrorFloorEntryId: 0,
          mirrorFloorSubmissionId: 0,
        };
      }

      const wsKey = await workspaceIdentity(trustedPath, signal);
      const wsId = workspaceId(wsKey);
      const wsName = workspaceName(wsKey);
      const defaultCwd = await resolveWorkspaceDefaultCwd(wsKey, trustedPath, this.#opts.trust, signal);

      const promptExcerpt = threadLabel(extractMirroredUserPrompt(firstUser) ?? "", 140);
      const title = displayTitle(pres);

      // Detect threads spawned via `thread_start` so we include worktree/parent context
      // and post a cross-link in the parent's Slack thread when bound.
      const startedDoc = await this.#opts.harness.snapshot(StartedThread, threadId, ctx);
      const startSub = startedDoc?.first
        ? undefined
        : await this.#opts.harness.commit(tx => tx.submissionByRequest(threadId, threadStartRequest), ctx);
      const isThreadStartChild = !!(startedDoc?.first || startSub);
      const parentId = isThreadStartChild
        ? (row.parent?.conversationId ?? this.#threadStartParents.get(threadId))
        : undefined;
      const parentLink = parentId !== undefined
        ? (await this.#opts.harness.snapshot(ChannelLinkDoc, parentId, ctx))?.binding
        : undefined;

      const metaNotes: string[] = [];
      if (pres?.checkout?.ready && pres.checkout.branch) {
        metaNotes.push(`worktree: ${threadLabel(pres.checkout.branch, 64)}`);
      }
      if (parentId !== undefined) {
        metaNotes.push(`from thread ${parentId}`);
      }
      const baseRoot = formatRootMessage(title, promptExcerpt, threadId);
      const rootText = metaNotes.length > 0 ? `${baseRoot}\n_${metaNotes.join(" · ")}_` : baseRoot;

      for (const adapter of this.#adapters.values()) {
        if (adapter.capabilities.singleThreadContainer) continue;

        let wsBinding: WorkspaceBinding | undefined;
        await this.#withMutex(this.#workspaceLocks, workspaceDocKey(adapter.platform, wsId), async () => {
          const existing = (await this.#opts.harness.snapshot(
            WorkspaceBindingDoc,
            workspaceDocKey(adapter.platform, wsId),
            ctx,
          ))?.binding;

          if (existing) {
            if (existing.archived) return;
            if (adapter.inspectContainer) {
              const info = await adapter.inspectContainer(existing.containerId, signal).catch(() => undefined);
              if (info?.archived) {
                await this.#opts.harness.commit(tx => markWorkspaceArchived(tx, adapter.platform, wsId), ctx);
                return;
              }
              if (info?.shared) {
                this.#warn("channel_shared_container_blocked");
                return;
              }
            }
            wsBinding = existing;
            return;
          }

          if (!adapter.ensureContainer) return;
          const ownerUserId = this.#ownerUserId(adapter.platform);
          if (!ownerUserId) return;

          const created = await adapter.ensureContainer({
            workspaceId: wsId,
            name: wsName,
            ownerUserId,
            isPrivate: this.#isPrivateDefault(adapter.platform),
            purpose: `Hush workspace: ${wsName}`,
          }, signal);

          const next: WorkspaceBinding = {
            platform: adapter.platform,
            workspaceId: wsId,
            workspaceName: wsName,
            defaultCwd,
            containerId: created.containerId,
            channelName: created.name,
            ...(created.archived ? { archived: true } : {}),
            createdAtMs: this.#now(),
          };
          await this.#opts.harness.commit(tx => recordWorkspaceBinding(tx, next), ctx);
          if (!next.archived) wsBinding = next;
        });

        if (!wsBinding) continue;
        if ((await this.#opts.harness.snapshot(ChannelLinkDoc, threadId, ctx))?.binding) return;

        const posted = await adapter.postRoot(wsBinding.containerId, rootText, signal);
        await this.#opts.harness.commit(tx => recordThreadBinding(tx, {
          platform: adapter.platform,
          containerId: wsBinding!.containerId,
          threadId: posted.threadId,
          hushThreadId: threadId,
          channelName: wsBinding!.channelName,
          createdAtMs: this.#now(),
        }, mirrorInit), ctx);

        // If spawned via `thread_start` from a bound parent thread, post a short cross-link notice there.
        if (isThreadStartChild && parentLink && parentLink.platform === adapter.platform) {
          const branchInfo = pres?.checkout?.ready && pres.checkout.branch
            ? ` (worktree: \`${threadLabel(pres.checkout.branch, 64)}\`)`
            : "";
          const parentTarget: ReplyTarget = {
            platform: parentLink.platform,
            containerId: parentLink.containerId,
            threadId: parentLink.threadId,
            messageId: parentLink.threadId,
          };
          await adapter.openResponse(parentTarget, signal)
            .then(h => h.complete({
              text: `Started linked thread ${threadId} in ${wsBinding!.channelName}${branchInfo}.`,
            }, signal))
            .catch(() => {});
        }
        return;
      }
    });
  }
}
