import { setTimeout as delay } from "node:timers/promises";
import { maxImageBytes } from "../../../server/src/images.js";
import { WireError } from "../../../server/src/wire.js";
import type { SlackChannelConfig } from "./config.js";
import { inferImageMime } from "./images.js";
import { formatMirroredPrompt } from "./mirror.js";
import { ContainerRateGate, RetryAfterError } from "./progress.js";
import type {
  ChannelAdapter,
  ChannelAttachmentRef,
  ChannelCapabilities,
  ChannelCommand,
  ChannelEventHandler,
  ContainerInspection,
  EnsureContainerInput,
  EnsureContainerResult,
  FinalResponse,
  InboundEvent,
  ReplyTarget,
  ResponseHandle,
} from "./types.js";
import { PermanentChannelError } from "./types.js";

const DEFAULT_API_BASE = "https://slack.com/api";
const SLACK_MAX_CHARS = 3900;
const DEFAULT_RECONNECT_BASE_MS = 500;
const DEFAULT_RECONNECT_MAX_MS = 30_000;
const DEFAULT_REQUEST_TIMEOUT_MS = 30_000;
const DEFAULT_VERIFY_TTL_MS = 5 * 60 * 1000;
const MAX_API_RETRIES = 4;
const MAX_DOWNLOAD_REDIRECTS = 3;
// Slack Web API read methods that reject application/json with `invalid_arguments`.
const FORM_ENCODED_METHODS = new Set(["conversations.info", "users.info"]);

export function isAllowedSlackDownloadUrl(rawUrl: string, allowTestHosts?: readonly string[]): URL | undefined {
  let parsed: URL;
  try {
    parsed = new URL(rawUrl);
  } catch {
    return undefined;
  }
  if (parsed.username || parsed.password) return undefined;
  const host = parsed.hostname.toLowerCase();
  if (parsed.protocol === "https:" && (host === "slack.com" || host.endsWith(".slack.com"))) {
    return parsed;
  }
  if (allowTestHosts?.includes(host) && (parsed.protocol === "http:" || parsed.protocol === "https:")) {
    return parsed;
  }
  return undefined;
}

const KNOWN_COMMANDS = new Set<ChannelCommand>([
  "stop",
  "status",
  "compact",
  "model",
  "wt",
  "archive",
  "threads",
  "attach",
  "new",
]);

export interface SlackAdapterOptions {
  readonly config: SlackChannelConfig;
  readonly apiBaseUrl?: string;
  readonly allowedDownloadHosts?: readonly string[];
  readonly reconnectBaseMs?: number;
  readonly reconnectMaxMs?: number;
  readonly requestTimeoutMs?: number;
  readonly verifyTtlMs?: number;
  readonly awaitInitialConnect?: boolean;
  readonly maxTextChars?: number;
  readonly onWarn?: (code: string) => void;
}

type SlackApiResponse = {
  ok: boolean;
  error?: string;
  [key: string]: unknown;
};

type SocketEnvelope = {
  envelope_id?: string;
  type?: string;
  reason?: string;
  payload?: {
    type?: string;
    team_id?: string;
    event?: {
      type?: string;
      subtype?: string;
      channel?: string;
      channel_type?: string;
      user?: string;
      bot_id?: string;
      bot_profile?: unknown;
      text?: string;
      ts?: string;
      thread_ts?: string;
      files?: Array<{
        id?: string;
        name?: string;
        mimetype?: string;
        size?: number;
        url_private_download?: string;
        url_private?: string;
      }>;
    };
  };
};

export function parseSlackCommand(text: string): { command: ChannelCommand; args: string } | undefined {
  const trimmed = text.trim();
  const match = /^!([a-zA-Z]+)(?:\s+([\s\S]*))?$/.exec(trimmed);
  if (!match) return undefined;
  const cmd = match[1]!.toLowerCase() as ChannelCommand;
  if (!KNOWN_COMMANDS.has(cmd)) return undefined;
  return { command: cmd, args: (match[2] ?? "").trim() };
}

export function sanitizeSlackChannelName(raw: string): string {
  const cleaned = raw
    .toLowerCase()
    .replace(/[^a-z0-9_-]+/g, "-")
    .replace(/-+/g, "-")
    .replace(/^[-_]+|[-_]+$/g, "");
  return (cleaned || "workspace").slice(0, 80);
}

function channelNameCandidate(base: string, workspaceId: string, attempt: number): string {
  if (attempt === 0) return base.slice(0, 80);
  const tag = workspaceId.replace(/[^a-z0-9]/gi, "").toLowerCase().slice(0, 8) || "ws";
  const suffix = attempt === 1 ? `-${tag}` : `-${tag}-${attempt}`;
  const stem = base.slice(0, Math.max(1, 80 - suffix.length)).replace(/[-_]+$/g, "") || "ws";
  return `${stem}${suffix}`;
}

function escapeMrkdwnSegment(segment: string): string {
  // Preserve explicit Slack user/channel mentions like <@U123> or <#C123|name> if present,
  // while escaping stray & / < / > outside markdown links.
  const links: string[] = [];
  const withPlaceholders = segment.replace(
    /\[([^\]\r\n]+)\]\((https?:\/\/[^\s)<>]+|mailto:[^\s)<>]+)\)/g,
    (_full, label: string, url: string) => {
      const safeLabel = label.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/\|/g, "¦");
      const token = `\u0000L${links.length}\u0000`;
      links.push(`<${url}|${safeLabel}>`);
      return token;
    },
  );
  let out = withPlaceholders
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;");
  // Headings -> bold line
  out = out.replace(/^#{1,6}\s+(.+)$/gm, "*$1*");
  // Bold (**text** or __text__) -> *text*
  out = out.replace(/\*\*([^\r\n*]+?)\*\*/g, "*$1*");
  // Strikethrough (~~text~~) -> ~text~
  out = out.replace(/~~([^\r\n~]+?)~~/g, "~$1~");
  // Restore Slack link tokens
  out = out.replace(/\u0000L(\d+)\u0000/g, (_m, idx: string) => links[Number(idx)] ?? "");
  return out;
}

function convertInlineAndText(block: string): string {
  // Split around inline code spans `...` so inline code is never rewritten.
  const parts = block.split(/(`[^`\r\n]+`)/g);
  return parts.map((part, i) => (i % 2 === 1 ? part : escapeMrkdwnSegment(part))).join("");
}

export function markdownToMrkdwn(markdown: string): string {
  const input = markdown.replace(/\r\n/g, "\n");
  const lines = input.split("\n");
  const out: string[] = [];
  let inFence = false;
  let prose: string[] = [];

  const flushProse = () => {
    if (prose.length === 0) return;
    out.push(convertInlineAndText(prose.join("\n")));
    prose = [];
  };

  for (const line of lines) {
    if (/^\s*```/.test(line)) {
      if (!inFence) {
        flushProse();
        inFence = true;
        out.push("```");
      } else {
        inFence = false;
        out.push("```");
      }
      continue;
    }
    if (inFence) {
      out.push(line);
    } else {
      prose.push(line);
    }
  }
  flushProse();
  if (inFence) out.push("```");
  return out.join("\n");
}

export function chunkSlackText(text: string, maxChars = SLACK_MAX_CHARS): string[] {
  const limit = Math.max(64, maxChars);
  if (text.length <= limit) return [text];

  const chunks: string[] = [];
  const lines = text.split("\n");
  let current = "";
  let openFence: string | null = null;

  const pushChunk = (closeFence: boolean) => {
    let body = current;
    if (closeFence && openFence !== null) {
      body = body ? `${body}\n\`\`\`` : "```";
    }
    if (body.length > 0) chunks.push(body);
    current = closeFence && openFence !== null ? openFence : "";
  };

  const reserveForClose = () => (openFence !== null ? 4 : 0); // "\n```"

  for (const rawLine of lines) {
    const isFence = /^\s*```/.test(rawLine);
    let line = rawLine;

    // Handle single lines longer than the chunk budget by slicing safely.
    while (line.length > limit - reserveForClose() - (openFence ? openFence.length + 1 : 0)) {
      const avail = limit - reserveForClose() - (current ? current.length + 1 : 0);
      if (avail <= 16 && current && current !== openFence) {
        pushChunk(openFence !== null);
        continue;
      }
      const sliceLen = Math.max(16, limit - reserveForClose() - (current ? current.length + 1 : 0));
      const piece = line.slice(0, sliceLen);
      current = current ? `${current}\n${piece}` : piece;
      line = line.slice(sliceLen);
      pushChunk(openFence !== null);
    }

    const nextLen = (current ? current.length + 1 : 0) + line.length + (isFence && openFence !== null ? 0 : reserveForClose());
    if (current && current !== openFence && nextLen > limit) {
      pushChunk(openFence !== null);
    }
    current = current ? `${current}\n${line}` : line;

    if (isFence) {
      openFence = openFence === null ? "```" : null;
    }
  }

  if (current && current !== openFence) {
    chunks.push(current);
  }
  return chunks.length > 0 ? chunks : [""];
}

export class SlackAdapter implements ChannelAdapter {
  readonly platform = "slack" as const;
  readonly capabilities: ChannelCapabilities;

  readonly #config: SlackChannelConfig;
  readonly #apiBaseUrl: string;
  readonly #allowedDownloadHosts?: readonly string[];
  readonly #reconnectBaseMs: number;
  readonly #reconnectMaxMs: number;
  readonly #requestTimeoutMs: number;
  readonly #verifyTtlMs: number;
  readonly #awaitInitialConnect: boolean;
  readonly #onWarn?: (code: string) => void;
  readonly #verifiedContainers = new Map<string, number>();
  readonly #rateGate = new ContainerRateGate();

  #life?: AbortController;
  #onEvent?: ChannelEventHandler;
  #teamId?: string;
  #botUserId?: string;
  #ws?: WebSocket;
  #loopPromise?: Promise<void>;
  #readyPromise?: Promise<void>;
  #stopped = false;
  #canCustomize = true;
  #ownerPersonaLoaded = false;
  #ownerPersona?: { readonly username: string; readonly icon_url?: string };
  #ownerPersonaInflight?: Promise<{ readonly username: string; readonly icon_url?: string } | undefined>;

  constructor(options: SlackAdapterOptions) {
    this.#config = options.config;
    this.#apiBaseUrl = (options.apiBaseUrl ?? DEFAULT_API_BASE).replace(/\/+$/, "");
    this.#allowedDownloadHosts = options.allowedDownloadHosts?.map(h => h.toLowerCase());
    this.#reconnectBaseMs = options.reconnectBaseMs ?? DEFAULT_RECONNECT_BASE_MS;
    this.#reconnectMaxMs = options.reconnectMaxMs ?? DEFAULT_RECONNECT_MAX_MS;
    this.#requestTimeoutMs = options.requestTimeoutMs ?? DEFAULT_REQUEST_TIMEOUT_MS;
    this.#verifyTtlMs = options.verifyTtlMs ?? DEFAULT_VERIFY_TTL_MS;
    this.#awaitInitialConnect = options.awaitInitialConnect ?? false;
    this.#onWarn = options.onWarn;
    this.capabilities = {
      canProvisionContainer: true,
      canEditMessages: true,
      canReact: true,
      maxTextChars: options.maxTextChars ?? SLACK_MAX_CHARS,
    };
  }

  get ready(): Promise<void> {
    return this.#readyPromise ?? Promise.resolve();
  }

  get teamId(): string | undefined {
    return this.#teamId;
  }

  get botUserId(): string | undefined {
    return this.#botUserId;
  }

  async start(onEvent: ChannelEventHandler, signal: AbortSignal): Promise<void> {
    if (this.#life) return;
    this.#stopped = false;
    this.#onEvent = onEvent;
    this.#life = new AbortController();
    const abort = () => this.#life?.abort();
    signal.addEventListener("abort", abort, { once: true });

    const firstConnected = Promise.withResolvers<void>();
    this.#readyPromise = firstConnected.promise;
    // Prevent unhandled rejection if caller doesn't await `ready` before stop/abort.
    void firstConnected.promise.catch(() => {});

    this.#loopPromise = this.#runSocketLoop(firstConnected).finally(() => {
      signal.removeEventListener("abort", abort);
    });
    if (this.#awaitInitialConnect) {
      await firstConnected.promise;
    }
  }

  async stop(): Promise<void> {
    if (this.#stopped) return;
    this.#stopped = true;
    this.#life?.abort();
    try {
      this.#ws?.close(1000, "shutdown");
    } catch {
      /* ignore */
    }
    this.#ws = undefined;
    await this.#loopPromise?.catch(() => {});
    this.#loopPromise = undefined;
    this.#life = undefined;
  }

  async authorizeContainer(containerId: string, signal?: AbortSignal): Promise<void> {
    await this.#ensureSafeContainer(containerId, signal);
  }

  async inspectContainer(containerId: string, signal?: AbortSignal): Promise<ContainerInspection> {
    const res = await this.#apiRaw("conversations.info", { channel: containerId }, this.#config.botToken, signal);
    if (!res.ok) {
      if (res.error === "channel_not_found") {
        return { exists: false, archived: false, shared: false };
      }
      throw new Error(`slack_api_${res.error ?? "error"}`);
    }
    const ch = (res.channel ?? {}) as Record<string, unknown>;
    const archived = ch.is_archived === true;
    const shared = ch.is_shared === true || ch.is_ext_shared === true || ch.is_org_shared === true;
    const name = typeof ch.name === "string" ? ch.name : undefined;
    if (!archived && !shared) {
      this.#verifiedContainers.set(containerId, Date.now());
    } else {
      this.#verifiedContainers.delete(containerId);
    }
    return { exists: true, archived, shared, ...(name ? { name } : {}) };
  }

  async ensureContainer(input: EnsureContainerInput, signal?: AbortSignal): Promise<EnsureContainerResult> {
    const base = sanitizeSlackChannelName(input.name);
    for (let attempt = 0; attempt < 6; attempt++) {
      const candidate = channelNameCandidate(base, input.workspaceId, attempt);
      const res = await this.#apiRaw(
        "conversations.create",
        { name: candidate, is_private: input.isPrivate },
        this.#config.botToken,
        signal,
      );
      if (res.ok) {
        const ch = (res.channel ?? {}) as Record<string, unknown>;
        const containerId = typeof ch.id === "string" ? ch.id : "";
        const actualName = typeof ch.name === "string" ? ch.name : candidate;
        if (!containerId) throw new Error("slack_api_missing_channel_id");

        // Bots are the sole member of a newly created private channel until the owner is invited.
        const inv = await this.#apiRaw(
          "conversations.invite",
          { channel: containerId, users: input.ownerUserId },
          this.#config.botToken,
          signal,
        );
        if (!inv.ok && inv.error !== "already_in_channel") {
          throw new Error(`slack_api_${inv.error ?? "invite_failed"}`);
        }

        if (input.purpose) {
          await this.#apiRaw(
            "conversations.setPurpose",
            { channel: containerId, purpose: input.purpose.slice(0, 250) },
            this.#config.botToken,
            signal,
          ).catch(() => {});
        }

        this.#verifiedContainers.set(containerId, Date.now());
        return { containerId, name: actualName, created: true };
      }

      if (res.error === "name_taken") continue;
      throw new Error(`slack_api_${res.error ?? "create_failed"}`);
    }
    throw new Error("slack_api_name_taken");
  }

  async #ensureSafeContainer(containerId: string, signal?: AbortSignal): Promise<void> {
    const verifiedAt = this.#verifiedContainers.get(containerId);
    if (verifiedAt !== undefined && Date.now() - verifiedAt < this.#verifyTtlMs) return;
    const info = await this.inspectContainer(containerId, signal);
    if (!info.exists) throw new PermanentChannelError("slack_container_missing");
    if (info.shared) {
      this.#onWarn?.("slack_shared_channel_refused");
      throw new PermanentChannelError("slack_shared_channel_refused");
    }
    if (info.archived) throw new PermanentChannelError("slack_channel_archived");
  }

  async #resolveOwnerPersona(
    signal?: AbortSignal,
  ): Promise<{ readonly username: string; readonly icon_url?: string } | undefined> {
    if (!this.#canCustomize) return undefined;
    if (this.#ownerPersonaLoaded) return this.#ownerPersona;
    if (this.#ownerPersonaInflight) return this.#ownerPersonaInflight;

    let task!: Promise<{ readonly username: string; readonly icon_url?: string } | undefined>;
    task = (async () => {
      try {
        const res = await this.#apiRaw(
          "users.info",
          { user: this.#config.ownerUserId },
          this.#config.botToken,
          signal,
        );
        if (res.ok && res.user && typeof res.user === "object") {
          const user = res.user as Record<string, unknown>;
          const profile = (user.profile && typeof user.profile === "object"
            ? user.profile
            : {}) as Record<string, unknown>;
          const candidates = [profile.display_name, profile.real_name, user.real_name, user.name];
          const username = candidates
            .find((v): v is string => typeof v === "string" && v.trim().length > 0)
            ?.trim();
          const iconCandidates = [profile.image_72, profile.image_192, profile.image_48];
          const iconUrl = iconCandidates.find(
            (v): v is string => typeof v === "string" && v.startsWith("https://"),
          );
          if (username) {
            this.#ownerPersona = { username, ...(iconUrl ? { icon_url: iconUrl } : {}) };
          }
        }
        this.#ownerPersonaLoaded = true;
        return this.#ownerPersona;
      } catch {
        return undefined;
      } finally {
        if (this.#ownerPersonaInflight === task) this.#ownerPersonaInflight = undefined;
      }
    })();

    this.#ownerPersonaInflight = task;
    return task;
  }

  async #personaFields(
    sender: FinalResponse["sender"],
    signal?: AbortSignal,
  ): Promise<Record<string, unknown>> {
    if (!this.#canCustomize || !sender || sender === "assistant") return {};
    if (sender === "scheduled") {
      return { username: "Hush Schedule", icon_emoji: ":alarm_clock:" };
    }
    const persona = await this.#resolveOwnerPersona(signal);
    if (!persona) return {};
    return {
      username: persona.username,
      ...(persona.icon_url ? { icon_url: persona.icon_url } : {}),
    };
  }

  async #postMessage(
    body: Record<string, unknown>,
    sender: FinalResponse["sender"],
    signal?: AbortSignal,
  ): Promise<SlackApiResponse> {
    const persona = await this.#personaFields(sender, signal);
    const hasPersona = Object.keys(persona).length > 0;
    const res = await this.#apiRaw(
      "chat.postMessage",
      hasPersona ? { ...body, ...persona } : body,
      this.#config.botToken,
      signal,
    );
    if (!res.ok && hasPersona && res.error === "missing_scope") {
      this.#canCustomize = false;
      return this.#api("chat.postMessage", body, this.#config.botToken, signal);
    }
    if (!res.ok) throw new Error(`slack_api_${res.error ?? "error"}`);
    return res;
  }

  async postRoot(containerId: string, text: string, signal?: AbortSignal): Promise<{ threadId: string; messageId: string }> {
    await this.#ensureSafeContainer(containerId, signal);
    const formatted = chunkSlackText(markdownToMrkdwn(text), this.capabilities.maxTextChars)[0] ?? "";
    const res = await this.#postMessage(
      { channel: containerId, text: formatted },
      "user",
      signal,
    );
    const ts = typeof res.ts === "string" ? res.ts : "";
    if (!ts) throw new Error("slack_api_missing_ts");
    return { threadId: ts, messageId: ts };
  }

  async downloadAttachment(
    ref: ChannelAttachmentRef,
    signal?: AbortSignal,
  ): Promise<{ bytes: Uint8Array; mimeType: string; name: string }> {
    if (!ref.url) {
      const err = new WireError("invalid_request");
      err.message = "Attachment has no download URL.";
      throw err;
    }
    if (ref.size !== undefined && ref.size > maxImageBytes) {
      const err = new WireError("limit");
      err.message = "Image attachment exceeds the 5 MiB limit.";
      throw err;
    }

    let currentUrl = isAllowedSlackDownloadUrl(ref.url, this.#allowedDownloadHosts);
    if (!currentUrl) {
      const err = new WireError("invalid_request");
      err.message = "Attachment download URL is not an allowed Slack host.";
      throw err;
    }

    const initialOrigin = currentUrl.origin;
    let sendAuth = true;

    for (let hop = 0; hop <= MAX_DOWNLOAD_REDIRECTS; hop++) {
      signal?.throwIfAborted();
      const timeout = AbortSignal.timeout(this.#requestTimeoutMs);
      const reqSignal = signal ? AbortSignal.any([signal, timeout]) : timeout;
      const response = await fetch(currentUrl.toString(), {
        method: "GET",
        headers: sendAuth ? { Authorization: `Bearer ${this.#config.botToken}` } : {},
        redirect: "manual",
        signal: reqSignal,
      });

      if (response.status >= 300 && response.status < 400) {
        await response.body?.cancel().catch(() => {});
        const loc = response.headers.get("location");
        if (!loc || hop === MAX_DOWNLOAD_REDIRECTS) {
          throw new Error("slack_download_redirect_failed");
        }
        let nextUrl: URL;
        try {
          nextUrl = new URL(loc, currentUrl);
        } catch {
          throw new Error("slack_download_redirect_invalid");
        }
        if (nextUrl.username || nextUrl.password) throw new Error("slack_download_redirect_invalid");
        const nextAllowed = isAllowedSlackDownloadUrl(nextUrl.toString(), this.#allowedDownloadHosts);
        if (!nextAllowed && nextUrl.protocol !== "https:") {
          throw new Error("slack_download_redirect_insecure");
        }
        // Never forward Authorization: Bearer across cross-origin redirects or non-Slack hosts.
        sendAuth = sendAuth && nextUrl.origin === initialOrigin && !!nextAllowed;
        currentUrl = nextUrl;
        continue;
      }

      if (!response.ok || !response.body) {
        await response.body?.cancel().catch(() => {});
        throw new Error(`slack_download_http_${response.status}`);
      }

      const contentLen = response.headers.get("content-length");
      if (contentLen) {
        const declared = Number.parseInt(contentLen, 10);
        if (Number.isFinite(declared) && declared > maxImageBytes) {
          await response.body.cancel().catch(() => {});
          const err = new WireError("limit");
          err.message = "Image attachment exceeds the 5 MiB limit.";
          throw err;
        }
      }

      // Stream with a hard 5 MiB cap so an oversized body never buffers unboundedly.
      const reader = response.body.getReader();
      const chunks: Uint8Array[] = [];
      let total = 0;
      try {
        for (;;) {
          const { done, value } = await reader.read();
          if (done) break;
          if (!value) continue;
          total += value.byteLength;
          if (total > maxImageBytes) {
            await reader.cancel().catch(() => {});
            const err = new WireError("limit");
            err.message = "Image attachment exceeds the 5 MiB limit.";
            throw err;
          }
          chunks.push(value);
        }
      } finally {
        reader.releaseLock();
      }

      if (total === 0) throw new WireError("invalid_request");
      const bytes = new Uint8Array(total);
      let offset = 0;
      for (const chunk of chunks) {
        bytes.set(chunk, offset);
        offset += chunk.byteLength;
      }

      const headerMime = response.headers.get("content-type")?.split(";")[0]?.trim().toLowerCase();
      const mimeType = inferImageMime({ ...ref, ...(headerMime && headerMime.startsWith("image/") ? { mimeType: headerMime } : {}) })
        ?? ref.mimeType
        ?? "application/octet-stream";
      return { bytes, mimeType, name: ref.name };
    }

    throw new Error("slack_download_redirect_failed");
  }

  async openResponse(target: ReplyTarget, signal?: AbortSignal): Promise<ResponseHandle> {
    await this.#ensureSafeContainer(target.containerId, signal);
    let reacted = false;
    let placeholderTs: string | undefined;
    let finalState: {
      chunks: string[];
      cursor: number;
      persona: Record<string, unknown>;
      hasPersona: boolean;
      rawText: string;
      fallbackText: (plain: string) => string;
    } | undefined;

    const clearReaction = async (sig?: AbortSignal) => {
      if (!reacted) return;
      reacted = false;
      await this.#apiRaw(
        "reactions.remove",
        { channel: target.containerId, timestamp: target.messageId, name: "eyes" },
        this.#config.botToken,
        sig,
      ).catch(() => {});
    };

    const postFinal = async (rawText: string, sender: FinalResponse["sender"], sig?: AbortSignal) => {
      if (!finalState) {
        const persona = await this.#personaFields(sender, sig);
        const hasPersona = Object.keys(persona).length > 0;
        const fallbackText = (plain: string) =>
          sender === "user" || sender === "scheduled"
            ? formatMirroredPrompt(plain, sender === "scheduled" ? "hush-schedule-" : undefined)
            : plain;
        const effectiveText = hasPersona ? rawText : fallbackText(rawText);
        finalState = {
          chunks: chunkSlackText(markdownToMrkdwn(effectiveText), this.capabilities.maxTextChars),
          cursor: 0,
          persona,
          hasPersona,
          rawText,
          fallbackText,
        };
        if (placeholderTs && finalState.chunks.length > 0 && (!sender || sender === "assistant")) {
          const updated = await this.#apiRaw(
            "chat.update",
            { channel: target.containerId, ts: placeholderTs, text: finalState.chunks[0]! },
            this.#config.botToken,
            sig,
          ).catch((): SlackApiResponse => ({ ok: false }));
          if (updated.ok) finalState.cursor = 1;
          placeholderTs = undefined;
        }
      }

      const state = finalState;
      while (state.cursor < state.chunks.length) {
        const i = state.cursor;
        const base = { channel: target.containerId, thread_ts: target.threadId, text: state.chunks[i]! };
        if (state.hasPersona && this.#canCustomize) {
          const res = await this.#apiRaw(
            "chat.postMessage",
            { ...base, ...state.persona },
            this.#config.botToken,
            sig,
          );
          if (!res.ok && res.error === "missing_scope") {
            this.#canCustomize = false;
            state.hasPersona = false;
            state.chunks = chunkSlackText(
              markdownToMrkdwn(state.fallbackText(state.rawText)),
              this.capabilities.maxTextChars,
            );
            continue;
          }
          if (!res.ok) throw new Error(`slack_api_${res.error ?? "error"}`);
        } else {
          await this.#api("chat.postMessage", base, this.#config.botToken, sig);
        }
        state.cursor = i + 1;
      }
    };

    return {
      ack: async (_state, sig) => {
        if (reacted) return;
        const res = await this.#apiRaw(
          "reactions.add",
          { channel: target.containerId, timestamp: target.messageId, name: "eyes" },
          this.#config.botToken,
          sig,
        ).catch((): SlackApiResponse => ({ ok: false }));
        if (res.ok || res.error === "already_reacted") reacted = true;
      },
      setActivity: async () => {},
      updatePreview: async (rawText, sig) => {
        const preview = chunkSlackText(markdownToMrkdwn(rawText), this.capabilities.maxTextChars)[0];
        if (!preview) return;
        if (!placeholderTs) {
          const res = await this.#apiRaw(
            "chat.postMessage",
            { channel: target.containerId, thread_ts: target.threadId, text: preview },
            this.#config.botToken,
            sig,
            { throwOn429: true },
          );
          if (!res.ok) throw new Error(`slack_api_${res.error ?? "error"}`);
          if (typeof res.ts === "string" && res.ts) placeholderTs = res.ts;
        } else {
          const res = await this.#apiRaw(
            "chat.update",
            { channel: target.containerId, ts: placeholderTs, text: preview },
            this.#config.botToken,
            sig,
            { throwOn429: true },
          );
          if (!res.ok) throw new Error(`slack_api_${res.error ?? "error"}`);
        }
      },
      complete: async (final: FinalResponse, sig) => {
        await postFinal(final.text, final.sender, sig);
        await clearReaction(sig);
      },
      fail: async (reason, _recoverable, sig) => {
        await postFinal(reason, "assistant", sig);
        await clearReaction(sig);
      },
    };
  }

  async #runSocketLoop(firstConnected: PromiseWithResolvers<void>): Promise<void> {
    let resolvedFirst = false;
    let backoff = this.#reconnectBaseMs;
    const signal = this.#life!.signal;

    while (!signal.aborted && !this.#stopped) {
      try {
        if (!this.#teamId || !this.#botUserId) {
          const auth = await this.#api("auth.test", {}, this.#config.botToken, signal);
          if (typeof auth.team_id !== "string" || !auth.team_id || typeof auth.user_id !== "string" || !auth.user_id) {
            throw new Error("slack_auth_invalid");
          }
          this.#teamId = auth.team_id;
          this.#botUserId = auth.user_id;
        }

        const opened = await this.#api("apps.connections.open", {}, this.#config.appToken, signal);
        const wsUrl = typeof opened.url === "string" ? opened.url : "";
        if (!wsUrl) throw new Error("slack_socket_missing_url");

        await this.#connectSocketOnce(wsUrl, signal, () => {
          backoff = this.#reconnectBaseMs;
          // Clear cached container safety proofs on reconnect so Slack Connect
          // conversions or archival changes are rechecked promptly.
          this.#verifiedContainers.clear();
          if (!resolvedFirst) {
            resolvedFirst = true;
            firstConnected.resolve();
          }
        });
      } catch (error) {
        if (signal.aborted || this.#stopped) {
          if (!resolvedFirst) {
            resolvedFirst = true;
            firstConnected.reject(error);
          }
          return;
        }
        if (this.#awaitInitialConnect && !resolvedFirst) {
          resolvedFirst = true;
          firstConnected.reject(error);
          return;
        }
        this.#onWarn?.("slack_socket_reconnect");
      }

      if (signal.aborted || this.#stopped) return;
      await delay(backoff, undefined, { signal }).catch(() => {});
      backoff = Math.min(backoff * 2, this.#reconnectMaxMs);
    }

    if (!resolvedFirst) {
      resolvedFirst = true;
      firstConnected.reject(new Error("slack_stopped"));
    }
  }

  #connectSocketOnce(wsUrl: string, signal: AbortSignal, onReady: () => void): Promise<void> {
    return new Promise((resolve, reject) => {
      let opened = false;
      let settled = false;
      const ws = new WebSocket(wsUrl);
      this.#ws = ws;

      const onAbort = () => {
        try { ws.close(1000, "abort"); } catch { /* ignore */ }
      };
      signal.addEventListener("abort", onAbort, { once: true });

      const finish = (err?: unknown) => {
        if (settled) return;
        settled = true;
        signal.removeEventListener("abort", onAbort);
        if (this.#ws === ws) this.#ws = undefined;
        if (err && !opened) reject(err);
        else resolve();
      };

      ws.addEventListener("open", () => {
        opened = true;
        onReady();
      });

      ws.addEventListener("message", ev => {
        const raw = typeof ev.data === "string" ? ev.data : "";
        let frame: SocketEnvelope;
        try {
          frame = JSON.parse(raw) as SocketEnvelope;
        } catch {
          return;
        }

        // Slack requires envelope ACK within 3 seconds; always ACK before running any handler work.
        if (typeof frame.envelope_id === "string" && frame.envelope_id) {
          try {
            ws.send(JSON.stringify({ envelope_id: frame.envelope_id }));
          } catch {
            /* close handler will reconnect */
          }
        }

        if (frame.type === "disconnect") {
          try { ws.close(1000, frame.reason ?? "disconnect"); } catch { /* ignore */ }
          return;
        }

        if (frame.type === "events_api" && frame.payload) {
          const parsed = this.#parseEventPayload(frame.payload);
          if (parsed && this.#onEvent) {
            void this.#onEvent(parsed).catch(() => {
              this.#onWarn?.("slack_event_handler_error");
            });
          }
        }
      });

      ws.addEventListener("error", () => {
        if (!opened) finish(new Error("slack_socket_error"));
      });

      ws.addEventListener("close", () => {
        finish(!opened ? new Error("slack_socket_closed_before_open") : undefined);
      });
    });
  }

  #parseEventPayload(payload: NonNullable<SocketEnvelope["payload"]>): InboundEvent | undefined {
    if (payload.type !== "event_callback") return undefined;
    if (!this.#teamId || payload.team_id !== this.#teamId) return undefined;

    const ev = payload.event;
    if (!ev || ev.type !== "message") return undefined;
    if (typeof ev.channel !== "string" || !ev.channel || typeof ev.ts !== "string" || !ev.ts) return undefined;
    const isChannelOrGroup = ev.channel_type === "channel" || ev.channel_type === "group" ||
      (!ev.channel_type && (ev.channel.startsWith("C") || ev.channel.startsWith("G")));
    if (!isChannelOrGroup) return undefined;
    if (typeof ev.user !== "string" || !ev.user || ev.user === this.#botUserId || ev.bot_id || ev.bot_profile) return undefined;
    // Defense-in-depth: check allowedUserIds at adapter boundary as well as in router.
    if (!this.#config.allowedUserIds.includes(ev.user)) return undefined;

    // Allow ordinary messages and file_share; reject edits, deletes, joins, broadcasts, bot messages, etc.
    if (ev.subtype !== undefined && ev.subtype !== "file_share") return undefined;

    const text = typeof ev.text === "string" ? ev.text : "";
    const threadId = typeof ev.thread_ts === "string" && ev.thread_ts && ev.thread_ts !== ev.ts ? ev.thread_ts : undefined;
    const timestampMs = Math.round(Number.parseFloat(ev.ts) * 1000) || Date.now();
    const eventId = `${this.#teamId}:${ev.channel}:${ev.ts}`;

    const command = parseSlackCommand(text);
    if (command) {
      return {
        kind: "command",
        eventId,
        platform: "slack",
        containerId: ev.channel,
        ...(threadId ? { threadId } : {}),
        messageId: ev.ts,
        author: { id: ev.user },
        command: command.command,
        args: command.args,
        timestampMs,
      };
    }

    const attachments: ChannelAttachmentRef[] = (ev.files ?? [])
      .filter(f => typeof f.id === "string" && f.id)
      .map(f => ({
        id: f.id!,
        name: typeof f.name === "string" && f.name ? f.name : "attachment",
        ...(typeof f.mimetype === "string" ? { mimeType: f.mimetype } : {}),
        ...(typeof f.size === "number" ? { size: f.size } : {}),
        ...(typeof f.url_private_download === "string"
          ? { url: f.url_private_download }
          : typeof f.url_private === "string"
            ? { url: f.url_private }
            : {}),
      }));

    if (!text.trim() && attachments.length === 0) return undefined;

    return {
      kind: "message",
      eventId,
      requestId: `slack:${this.#teamId}:${ev.channel}:${ev.ts}`,
      platform: "slack",
      containerId: ev.channel,
      ...(threadId ? { threadId } : {}),
      messageId: ev.ts,
      author: { id: ev.user },
      text,
      attachments,
      timestampMs,
      ...(ev.subtype ? { subtype: ev.subtype } : {}),
    };
  }

  async #api(method: string, body: Record<string, unknown>, token: string, signal?: AbortSignal): Promise<SlackApiResponse> {
    const res = await this.#apiRaw(method, body, token, signal);
    if (!res.ok) throw new Error(`slack_api_${res.error ?? "error"}`);
    return res;
  }

  async #apiRaw(
    method: string,
    body: Record<string, unknown>,
    token: string,
    signal?: AbortSignal,
    opts?: { throwOn429?: boolean },
  ): Promise<SlackApiResponse> {
    const channelId = typeof body.channel === "string" ? body.channel : undefined;
    const useForm = FORM_ENCODED_METHODS.has(method);
    const encodedBody = useForm
      ? new URLSearchParams(
          Object.entries(body)
            .filter(([, v]) => v !== undefined)
            .map(([k, v]) => [k, String(v)]),
        ).toString()
      : JSON.stringify(body);
    let attempt = 0;
    for (;;) {
      signal?.throwIfAborted();
      if (channelId) await this.#rateGate.wait(channelId, signal);
      const timeout = AbortSignal.timeout(this.#requestTimeoutMs);
      const reqSignal = signal ? AbortSignal.any([signal, timeout]) : timeout;
      const response = await fetch(`${this.#apiBaseUrl}/${method}`, {
        method: "POST",
        headers: {
          Authorization: `Bearer ${token}`,
          "Content-Type": useForm
            ? "application/x-www-form-urlencoded; charset=utf-8"
            : "application/json; charset=utf-8",
        },
        body: encodedBody,
        signal: reqSignal,
      });

      if (response.status === 429) {
        await response.body?.cancel().catch(() => {});
        const header = response.headers.get("retry-after");
        const parsed = header ? Number.parseFloat(header) : 1;
        const seconds = Number.isFinite(parsed) && parsed > 0 ? Math.min(parsed, 60) : 1;
        const retryMs = Math.ceil(seconds * 1000);
        if (channelId) this.#rateGate.backoff(channelId, retryMs);
        if (opts?.throwOn429) throw new RetryAfterError(retryMs, "slack_api_rate_limited");
        if (attempt++ >= MAX_API_RETRIES) throw new Error("slack_api_rate_limited");
        await delay(retryMs, undefined, { signal });
        continue;
      }

      if (response.status >= 500 && response.status < 600) {
        await response.body?.cancel().catch(() => {});
        if (attempt++ >= MAX_API_RETRIES) throw new Error(`slack_http_${response.status}`);
        await delay(Math.min(250 * 2 ** (attempt - 1), 4000), undefined, { signal });
        continue;
      }

      if (!response.ok) {
        await response.body?.cancel().catch(() => {});
        throw new Error(`slack_http_${response.status}`);
      }

      const json = (await response.json()) as SlackApiResponse;
      if (method === "auth.test" && json.ok) {
        const scopeHeader = response.headers.get("x-oauth-scopes");
        if (scopeHeader !== null) {
          const scopes = scopeHeader.split(",").map(s => s.trim());
          this.#canCustomize = scopes.includes("chat:write.customize");
        }
      }
      return json;
    }
  }
}
