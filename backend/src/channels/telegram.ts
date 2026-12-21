import { setTimeout as delay } from "node:timers/promises";
import { maxImageBytes } from "../../../server/src/images.js";
import { WireError } from "../../../server/src/wire.js";
import type { TelegramChannelConfig } from "./config.js";
import { inferImageMime, isImageAttachment } from "./images.js";
import { formatMirroredPrompt } from "./mirror.js";
import { ContainerRateGate, RetryAfterError } from "./progress.js";
import type {
  ChannelAdapter,
  ChannelAttachmentRef,
  ChannelCapabilities,
  ChannelCommand,
  ChannelEventHandler,
  ChannelEventOutcome,
  FinalResponse,
  InboundEvent,
  ReplyTarget,
  ResponseHandle,
} from "./types.js";

const DEFAULT_API_BASE = "https://api.telegram.org";
const TELEGRAM_MAX_CHARS = 4096;
const DEFAULT_POLL_TIMEOUT_SEC = 25;
const DEFAULT_RECONNECT_BASE_MS = 500;
const DEFAULT_RECONNECT_MAX_MS = 30_000;
const DEFAULT_REQUEST_TIMEOUT_MS = 30_000;
const DEFAULT_GROUP_PACE_MS = 3_100; // <20 msg/min across all topics in a supergroup
const DEFAULT_TYPING_INTERVAL_MS = 4_000;
const MAX_API_RETRIES = 4;
export const TELEGRAM_DM_THREAD_ID = "dm";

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

export interface TelegramOffsetStore {
  load(botUserId: string, signal?: AbortSignal): Promise<number>;
  save(botUserId: string, offset: number, signal?: AbortSignal): Promise<void>;
}

export interface TelegramAdapterOptions {
  readonly config: TelegramChannelConfig;
  readonly offsetStore?: TelegramOffsetStore;
  readonly apiBaseUrl?: string;
  readonly allowedDownloadHosts?: readonly string[];
  readonly pollTimeoutSec?: number;
  readonly reconnectBaseMs?: number;
  readonly reconnectMaxMs?: number;
  readonly requestTimeoutMs?: number;
  readonly groupPaceMs?: number;
  readonly typingIntervalMs?: number;
  readonly awaitInitialConnect?: boolean;
  readonly maxTextChars?: number;
  readonly onWarn?: (code: string) => void;
}

type TelegramApiResponse<T = Record<string, unknown>> = {
  ok: boolean;
  result?: T;
  error_code?: number;
  description?: string;
  parameters?: { retry_after?: number };
};

type TelegramPhotoSize = {
  file_id?: string;
  file_size?: number;
  width?: number;
  height?: number;
};

type TelegramDocument = {
  file_id?: string;
  file_name?: string;
  mime_type?: string;
  file_size?: number;
};

type TelegramMessage = {
  message_id?: number;
  message_thread_id?: number;
  date?: number;
  text?: string;
  caption?: string;
  from?: { id?: number; is_bot?: boolean; username?: string; first_name?: string };
  chat?: { id?: number; type?: string; is_forum?: boolean };
  photo?: TelegramPhotoSize[];
  document?: TelegramDocument;
};

type TelegramUpdate = {
  update_id?: number;
  message?: TelegramMessage;
};

export function parseTelegramCommand(
  text: string,
  botUsername?: string,
): { command: ChannelCommand; args: string } | undefined {
  const trimmed = text.trim();
  const match = /^([!/])([a-zA-Z]+)(?:@([a-zA-Z0-9_]+))?(?:\s+([\s\S]*))?$/.exec(trimmed);
  if (!match) return undefined;
  const [, prefix, rawCmd, mention, rest] = match;
  if (prefix === "!" && mention) return undefined;
  if (mention && botUsername && mention.toLowerCase() !== botUsername.toLowerCase()) return undefined;
  if (mention && !botUsername) return undefined;
  const cmd = rawCmd!.toLowerCase() as ChannelCommand;
  if (!KNOWN_COMMANDS.has(cmd)) return undefined;
  return { command: cmd, args: (rest ?? "").trim() };
}

export function isSafeTelegramFilePath(filePath: string): boolean {
  if (!filePath || filePath.length > 512) return false;
  if (filePath.startsWith("/") || filePath.includes("\\") || filePath.includes("?")) return false;
  if (filePath.includes("#") || /[\0-\x1f\x7f]/.test(filePath)) return false;
  const segments = filePath.split("/");
  return segments.every(seg => seg.length > 0 && seg !== "." && seg !== "..");
}

export function isAllowedTelegramDownloadUrl(
  rawUrl: string,
  allowTestHosts?: readonly string[],
): URL | undefined {
  let parsed: URL;
  try {
    parsed = new URL(rawUrl);
  } catch {
    return undefined;
  }
  if (parsed.username || parsed.password) return undefined;
  const host = parsed.hostname.toLowerCase();
  if (parsed.protocol === "https:" && host === "api.telegram.org") return parsed;
  if (allowTestHosts?.includes(host) && (parsed.protocol === "http:" || parsed.protocol === "https:")) {
    return parsed;
  }
  return undefined;
}

function escapeHtml(text: string): string {
  return text.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
}

function escapeHtmlAttr(url: string): string {
  return url.replace(/&/g, "&amp;").replace(/"/g, "&quot;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
}

function convertProseSegment(segment: string): string {
  const tokens: string[] = [];
  const stash = (html: string) => {
    const id = `\u0000T${tokens.length}\u0000`;
    tokens.push(html);
    return id;
  };

  let out = segment.replace(
    /\[([^\]\r\n]+)\]\((https?:\/\/[^\s)<>]+|mailto:[^\s)<>]+)\)/g,
    (_full, label: string, url: string) => stash(`<a href="${escapeHtmlAttr(url)}">${escapeHtml(label)}</a>`),
  );
  out = escapeHtml(out);
  out = out.replace(/^#{1,6}\s+(.+)$/gm, "<b>$1</b>");
  out = out.replace(/\*\*([^\r\n*]+?)\*\*/g, "<b>$1</b>");
  out = out.replace(/~~([^\r\n~]+?)~~/g, "<s>$1</s>");
  out = out.replace(/\u0000T(\d+)\u0000/g, (_m, idx: string) => tokens[Number(idx)] ?? "");
  return out;
}

function convertInlineAndProse(block: string): string {
  const parts = block.split(/(`[^`\r\n]+`)/g);
  return parts
    .map((part, i) => (i % 2 === 1 ? `<code>${escapeHtml(part.slice(1, -1))}</code>` : convertProseSegment(part)))
    .join("");
}

export function markdownToTelegramHtml(markdown: string): string {
  const lines = markdown.replace(/\r\n/g, "\n").split("\n");
  const out: string[] = [];
  let inFence = false;
  let fenceLang = "";
  let codeLines: string[] = [];
  let proseLines: string[] = [];

  const flushProse = () => {
    if (proseLines.length === 0) return;
    out.push(convertInlineAndProse(proseLines.join("\n")));
    proseLines = [];
  };

  const flushCode = () => {
    const body = escapeHtml(codeLines.join("\n"));
    const lang = /^[a-zA-Z0-9_+-]{1,32}$/.test(fenceLang) ? fenceLang : "";
    out.push(lang ? `<pre><code class="language-${lang}">${body}</code></pre>` : `<pre><code>${body}</code></pre>`);
    codeLines = [];
    fenceLang = "";
  };

  for (const line of lines) {
    const fenceMatch = /^\s*```([a-zA-Z0-9_+-]*)\s*$/.exec(line);
    if (fenceMatch) {
      if (!inFence) {
        flushProse();
        inFence = true;
        fenceLang = fenceMatch[1] ?? "";
      } else {
        inFence = false;
        flushCode();
      }
      continue;
    }
    if (inFence) codeLines.push(line);
    else proseLines.push(line);
  }
  flushProse();
  if (inFence) flushCode();
  return out.join("\n");
}

function renderChunk(raw: string, openFence: string | null): string {
  const body = openFence !== null ? (raw ? `${raw}\n\`\`\`` : "```") : raw;
  return markdownToTelegramHtml(body);
}

/**
 * Splits Markdown into code-fence-balanced chunks whose rendered Telegram HTML
 * fits strictly within `maxChars` (default 4096).
 */
export function chunkTelegramHtml(markdown: string, maxChars = TELEGRAM_MAX_CHARS): string[] {
  const limit = Math.max(64, maxChars);
  const fullHtml = markdownToTelegramHtml(markdown);
  if (fullHtml.length <= limit) return [fullHtml];

  const chunks: string[] = [];
  const lines = markdown.replace(/\r\n/g, "\n").split("\n");
  let current = "";
  let openFence: string | null = null;

  const pushChunk = (closeFence: boolean) => {
    const html = renderChunk(current, closeFence ? openFence : null);
    if (html.length > 0) chunks.push(html);
    current = closeFence && openFence !== null ? openFence : "";
  };

  const fits = (candidate: string, fence: string | null) => renderChunk(candidate, fence).length <= limit;

  for (const rawLine of lines) {
    const fenceMatch = /^\s*```([a-zA-Z0-9_+-]*)\s*$/.exec(rawLine);
    const isFence = !!fenceMatch;
    let line = rawLine;

    // Slice single lines whose rendered HTML exceeds the chunk budget.
    const nextFenceIfSingle = isFence ? (openFence === null ? "```" : null) : openFence;
    while (!fits(openFence ? `${openFence}\n${line}` : line, nextFenceIfSingle) && !isFence) {
      if (current && current !== openFence) {
        pushChunk(openFence !== null);
      }
      let lo = 1;
      let hi = line.length;
      while (lo < hi) {
        const mid = Math.ceil((lo + hi) / 2);
        const trial = current ? `${current}\n${line.slice(0, mid)}` : line.slice(0, mid);
        if (fits(trial, openFence)) lo = mid;
        else hi = mid - 1;
      }
      const piece = line.slice(0, lo);
      current = current ? `${current}\n${piece}` : piece;
      line = line.slice(lo);
      pushChunk(openFence !== null);
    }

    const candidate = current ? `${current}\n${line}` : line;
    const candidateFence = isFence ? (openFence === null ? `\`\`\`${fenceMatch[1] ?? ""}` : null) : openFence;
    if (current && current !== openFence && !fits(candidate, candidateFence)) {
      pushChunk(openFence !== null);
    }
    current = current ? `${current}\n${line}` : line;
    if (isFence) {
      openFence = openFence === null ? `\`\`\`${fenceMatch[1] ?? ""}` : null;
    }
  }

  if (current && current !== openFence) {
    chunks.push(renderChunk(current, openFence));
  }
  return chunks.length > 0 ? chunks : [""];
}

function topicTitleFromRoot(text: string): string {
  const firstLine = text
    .replace(/\r\n/g, "\n")
    .split("\n")
    .map(s => s.trim())
    .find(Boolean) ?? "Hush thread";
  const cleaned = firstLine.replace(/[*_`~]/g, "").replace(/\s+/g, " ").trim();
  return (cleaned || "Hush thread").slice(0, 128);
}

function parseTopicId(threadId: string | undefined): number | undefined {
  if (!threadId || threadId === TELEGRAM_DM_THREAD_ID) return undefined;
  if (!/^[1-9]\d{0,15}$/.test(threadId)) return undefined;
  const n = Number(threadId);
  return Number.isSafeInteger(n) ? n : undefined;
}

export class TelegramAdapter implements ChannelAdapter {
  readonly platform = "telegram" as const;
  readonly capabilities: ChannelCapabilities;

  readonly #config: TelegramChannelConfig;
  readonly #offsetStore?: TelegramOffsetStore;
  readonly #apiBaseUrl: string;
  readonly #allowedDownloadHosts?: readonly string[];
  readonly #pollTimeoutSec: number;
  readonly #reconnectBaseMs: number;
  readonly #reconnectMaxMs: number;
  readonly #requestTimeoutMs: number;
  readonly #groupPaceMs: number;
  readonly #typingIntervalMs: number;
  readonly #awaitInitialConnect: boolean;
  readonly #onWarn?: (code: string) => void;
  readonly #rateGate = new ContainerRateGate();
  readonly #chatQueues = new Map<string, Promise<void>>();
  readonly #typingTimers = new Set<ReturnType<typeof setInterval>>();

  #life?: AbortController;
  #onEvent?: ChannelEventHandler;
  #botUserId?: string;
  #botUsername?: string;
  #offset = 0;
  #loopPromise?: Promise<void>;
  #readyPromise?: Promise<void>;
  #stopped = false;

  constructor(options: TelegramAdapterOptions) {
    this.#config = options.config;
    this.#offsetStore = options.offsetStore;
    this.#apiBaseUrl = (options.apiBaseUrl ?? DEFAULT_API_BASE).replace(/\/+$/, "");
    this.#allowedDownloadHosts = options.allowedDownloadHosts?.map(h => h.toLowerCase());
    this.#pollTimeoutSec = options.pollTimeoutSec ?? DEFAULT_POLL_TIMEOUT_SEC;
    this.#reconnectBaseMs = options.reconnectBaseMs ?? DEFAULT_RECONNECT_BASE_MS;
    this.#reconnectMaxMs = options.reconnectMaxMs ?? DEFAULT_RECONNECT_MAX_MS;
    this.#requestTimeoutMs = options.requestTimeoutMs ?? DEFAULT_REQUEST_TIMEOUT_MS;
    this.#groupPaceMs = options.groupPaceMs ?? DEFAULT_GROUP_PACE_MS;
    this.#typingIntervalMs = options.typingIntervalMs ?? DEFAULT_TYPING_INTERVAL_MS;
    this.#awaitInitialConnect = options.awaitInitialConnect ?? false;
    this.#onWarn = options.onWarn;
    this.capabilities = {
      canProvisionContainer: false,
      canEditMessages: true,
      canReact: false,
      maxTextChars: options.maxTextChars ?? TELEGRAM_MAX_CHARS,
      singleThreadContainer: options.config.mode === "dm",
    };
  }

  get ready(): Promise<void> {
    return this.#readyPromise ?? Promise.resolve();
  }

  get botUserId(): string | undefined {
    return this.#botUserId;
  }

  get botUsername(): string | undefined {
    return this.#botUsername;
  }

  async start(onEvent: ChannelEventHandler, signal: AbortSignal): Promise<void> {
    if (this.#life) return;
    this.#stopped = false;
    this.#onEvent = onEvent;
    this.#life = new AbortController();
    const abort = () => this.#life?.abort();
    signal.addEventListener("abort", abort, { once: true });

    const firstReady = Promise.withResolvers<void>();
    this.#readyPromise = firstReady.promise;
    void firstReady.promise.catch(() => {});

    this.#loopPromise = this.#runPollLoop(firstReady).finally(() => {
      signal.removeEventListener("abort", abort);
    });
    if (this.#awaitInitialConnect) {
      await firstReady.promise;
    }
  }

  async stop(): Promise<void> {
    if (this.#stopped) return;
    this.#stopped = true;
    this.#life?.abort();
    for (const timer of this.#typingTimers) clearInterval(timer);
    this.#typingTimers.clear();
    await this.#loopPromise?.catch(() => {});
    this.#loopPromise = undefined;
    this.#life = undefined;
  }

  #paceGapMs(containerId: string): number {
    // Supergroups/groups use negative chat IDs and enforce ~20 msg/min across all topics.
    if (this.#config.mode === "forum" || containerId.startsWith("-")) {
      return this.#groupPaceMs;
    }
    return 0;
  }

  async postRoot(
    containerId: string,
    text: string,
    signal?: AbortSignal,
  ): Promise<{ threadId: string; messageId: string }> {
    const html = chunkTelegramHtml(text, this.capabilities.maxTextChars)[0] ?? "";
    if (this.#config.mode === "forum") {
      const topic = await this.#api<{ message_thread_id?: number }>(
        "createForumTopic",
        { chat_id: containerId, name: topicTitleFromRoot(text) },
        signal,
        { paced: true },
      );
      const topicId = topic.message_thread_id;
      if (typeof topicId !== "number" || !Number.isSafeInteger(topicId)) {
        throw new Error("telegram_api_missing_topic_id");
      }
      const sent = await this.#sendHtml(containerId, html, text, topicId, signal);
      return { threadId: String(topicId), messageId: sent };
    }

    const sent = await this.#sendHtml(containerId, html, text, undefined, signal);
    return { threadId: TELEGRAM_DM_THREAD_ID, messageId: sent };
  }

  async downloadAttachment(
    ref: ChannelAttachmentRef,
    signal?: AbortSignal,
  ): Promise<{ bytes: Uint8Array; mimeType: string; name: string }> {
    if (ref.size !== undefined && ref.size > maxImageBytes) {
      const err = new WireError("limit");
      err.message = "Image attachment exceeds the 5 MiB limit.";
      throw err;
    }

    const fileInfo = await this.#api<{ file_path?: string; file_size?: number }>(
      "getFile",
      { file_id: ref.id },
      signal,
    );
    if (typeof fileInfo.file_size === "number" && fileInfo.file_size > maxImageBytes) {
      const err = new WireError("limit");
      err.message = "Image attachment exceeds the 5 MiB limit.";
      throw err;
    }
    const filePath = typeof fileInfo.file_path === "string" ? fileInfo.file_path : "";
    if (!isSafeTelegramFilePath(filePath)) {
      const err = new WireError("invalid_request");
      err.message = "Telegram file path is invalid.";
      throw err;
    }

    const rawUrl = `${this.#apiBaseUrl}/file/bot${encodeURIComponent(this.#config.botToken)}/${filePath}`;
    const url = isAllowedTelegramDownloadUrl(rawUrl, this.#allowedDownloadHosts);
    if (!url) {
      const err = new WireError("invalid_request");
      err.message = "Attachment download URL is not an allowed Telegram host.";
      throw err;
    }

    signal?.throwIfAborted();
    const timeout = AbortSignal.timeout(this.#requestTimeoutMs);
    const reqSignal = signal ? AbortSignal.any([signal, timeout]) : timeout;
    // Never follow redirects on Telegram file downloads (URL path embeds the bot token).
    const response = await fetch(url.toString(), {
      method: "GET",
      redirect: "manual",
      signal: reqSignal,
    });

    if (response.status >= 300 && response.status < 400) {
      await response.body?.cancel().catch(() => {});
      throw new Error("telegram_download_redirect_refused");
    }
    if (!response.ok || !response.body) {
      await response.body?.cancel().catch(() => {});
      throw new Error(`telegram_download_http_${response.status}`);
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
    const mimeType = inferImageMime({
      ...ref,
      name: ref.name || filePath,
      ...(headerMime && headerMime.startsWith("image/") ? { mimeType: headerMime } : {}),
    }) ?? ref.mimeType ?? "image/jpeg";
    return { bytes, mimeType, name: ref.name || filePath.split("/").pop() || "photo.jpg" };
  }

  async openResponse(target: ReplyTarget, signal?: AbortSignal): Promise<ResponseHandle> {
    const topicId = this.#config.mode === "forum" ? parseTopicId(target.threadId) : undefined;
    let placeholderId: number | undefined;
    let finalState: { chunks: string[]; cursor: number; plainFallback: string } | undefined;
    let typingTimer: ReturnType<typeof setInterval> | undefined;

    const stopTyping = () => {
      if (!typingTimer) return;
      clearInterval(typingTimer);
      this.#typingTimers.delete(typingTimer);
      typingTimer = undefined;
    };

    if (signal) {
      signal.addEventListener("abort", stopTyping, { once: true });
    }

    const sendTypingOnce = (sig?: AbortSignal) => {
      if (this.#stopped || sig?.aborted) return;
      // Skip typing action while container is in 429 backoff so it never competes with real posts.
      if (this.#rateGate.nextAllowedAt(target.containerId) > Date.now()) return;
      void this.#apiRaw(
        "sendChatAction",
        {
          chat_id: target.containerId,
          action: "typing",
          ...(topicId !== undefined ? { message_thread_id: topicId } : {}),
        },
        sig,
      ).catch(() => {});
    };

    const startTyping = (sig?: AbortSignal) => {
      sendTypingOnce(sig);
      if (typingTimer || this.#typingIntervalMs <= 0) return;
      typingTimer = setInterval(() => sendTypingOnce(sig), this.#typingIntervalMs);
      typingTimer.unref?.();
      this.#typingTimers.add(typingTimer);
    };

    const postFinal = async (rawText: string, sender: FinalResponse["sender"], sig?: AbortSignal) => {
      stopTyping();
      if (!finalState) {
        const effective = sender === "user" || sender === "scheduled"
          ? formatMirroredPrompt(rawText, sender === "scheduled" ? "hush-schedule-" : undefined)
          : rawText;
        finalState = {
          chunks: chunkTelegramHtml(effective, this.capabilities.maxTextChars),
          cursor: 0,
          plainFallback: effective,
        };
        if (placeholderId !== undefined && finalState.chunks.length > 0 && (!sender || sender === "assistant")) {
          const edited = await this.#editHtml(
            target.containerId,
            placeholderId,
            finalState.chunks[0]!,
            finalState.plainFallback,
            sig,
          ).then(() => true).catch(() => false);
          if (edited) finalState.cursor = 1;
          placeholderId = undefined;
        }
      }

      const state = finalState;
      while (state.cursor < state.chunks.length) {
        const i = state.cursor;
        await this.#sendHtml(target.containerId, state.chunks[i]!, state.plainFallback, topicId, sig);
        state.cursor = i + 1;
      }
    };

    return {
      ack: async (_state, sig) => {
        startTyping(sig);
      },
      setActivity: async (_status, sig) => {
        sendTypingOnce(sig);
      },
      updatePreview: async (rawText, sig) => {
        const html = chunkTelegramHtml(rawText, this.capabilities.maxTextChars)[0];
        if (!html) return;
        if (placeholderId === undefined) {
          const res = await this.#apiRaw<{ message_id?: number }>(
            "sendMessage",
            {
              chat_id: target.containerId,
              text: html,
              parse_mode: "HTML",
              ...(topicId !== undefined ? { message_thread_id: topicId } : {}),
            },
            sig,
            { throwOn429: true, paced: true },
          );
          if (!res.ok) throw new Error(`telegram_api_${res.error_code ?? "error"}`);
          if (typeof res.result?.message_id === "number") placeholderId = res.result.message_id;
        } else {
          const res = await this.#apiRaw(
            "editMessageText",
            {
              chat_id: target.containerId,
              message_id: placeholderId,
              text: html,
              parse_mode: "HTML",
            },
            sig,
            { throwOn429: true, paced: true },
          );
          if (!res.ok && !/message is not modified/i.test(res.description ?? "")) {
            throw new Error(`telegram_api_${res.error_code ?? "error"}`);
          }
        }
      },
      complete: async (final: FinalResponse, sig) => {
        await postFinal(final.text, final.sender, sig);
      },
      fail: async (reason, _recoverable, sig) => {
        await postFinal(reason, "assistant", sig);
      },
    };
  }

  async #sendHtml(
    containerId: string,
    html: string,
    plainFallback: string,
    topicId: number | undefined,
    signal?: AbortSignal,
  ): Promise<string> {
    const body = {
      chat_id: containerId,
      text: html,
      parse_mode: "HTML",
      ...(topicId !== undefined ? { message_thread_id: topicId } : {}),
    };
    const res = await this.#apiRaw<{ message_id?: number }>("sendMessage", body, signal, { paced: true });
    if (res.ok && typeof res.result?.message_id === "number") {
      return String(res.result.message_id);
    }
    // If Telegram rejects HTML entity formatting, fall back cleanly to plain text.
    if (!res.ok && /can't parse entities/i.test(res.description ?? "")) {
      const plain = await this.#api<{ message_id?: number }>(
        "sendMessage",
        {
          chat_id: containerId,
          text: plainFallback.slice(0, this.capabilities.maxTextChars),
          ...(topicId !== undefined ? { message_thread_id: topicId } : {}),
        },
        signal,
        { paced: true },
      );
      if (typeof plain.message_id === "number") return String(plain.message_id);
    }
    throw new Error(`telegram_api_${res.error_code ?? "error"}`);
  }

  async #editHtml(
    containerId: string,
    messageId: number,
    html: string,
    plainFallback: string,
    signal?: AbortSignal,
  ): Promise<void> {
    const res = await this.#apiRaw(
      "editMessageText",
      { chat_id: containerId, message_id: messageId, text: html, parse_mode: "HTML" },
      signal,
      { paced: true },
    );
    if (res.ok || /message is not modified/i.test(res.description ?? "")) return;
    if (/can't parse entities/i.test(res.description ?? "")) {
      const plain = await this.#apiRaw(
        "editMessageText",
        { chat_id: containerId, message_id: messageId, text: plainFallback.slice(0, this.capabilities.maxTextChars) },
        signal,
        { paced: true },
      );
      if (plain.ok || /message is not modified/i.test(plain.description ?? "")) return;
    }
    throw new Error(`telegram_api_${res.error_code ?? "error"}`);
  }

  async #runPollLoop(firstReady: PromiseWithResolvers<void>): Promise<void> {
    let resolvedFirst = false;
    let offsetLoaded = false;
    let backoff = this.#reconnectBaseMs;
    const signal = this.#life!.signal;

    while (!signal.aborted && !this.#stopped) {
      try {
        if (!this.#botUserId) {
          const me = await this.#api<{ id?: number; username?: string }>("getMe", {}, signal);
          if (typeof me.id !== "number" || !Number.isSafeInteger(me.id)) {
            throw new Error("telegram_auth_invalid");
          }
          this.#botUserId = String(me.id);
          if (typeof me.username === "string" && me.username) this.#botUsername = me.username;
          if (!offsetLoaded && this.#offsetStore) {
            const stored = await this.#offsetStore.load(this.#botUserId, signal).catch(() => 0);
            if (Number.isSafeInteger(stored) && stored > this.#offset) this.#offset = stored;
            offsetLoaded = true;
          }
          if (!resolvedFirst) {
            resolvedFirst = true;
            firstReady.resolve();
          }
          backoff = this.#reconnectBaseMs;
        }

        const pollTimeoutMs = (this.#pollTimeoutSec + 10) * 1000;
        const updates = await this.#api<TelegramUpdate[]>(
          "getUpdates",
          {
            offset: this.#offset,
            timeout: this.#pollTimeoutSec,
            allowed_updates: ["message"],
          },
          signal,
          { timeoutMs: pollTimeoutMs },
        );
        backoff = this.#reconnectBaseMs;

        if (!Array.isArray(updates) || updates.length === 0) continue;
        const sorted = [...updates].sort((a, b) => (a.update_id ?? 0) - (b.update_id ?? 0));
        let retryEvent = false;
        for (const update of sorted) {
          if (signal.aborted || this.#stopped) return;
          const uid = update.update_id;
          if (typeof uid !== "number" || !Number.isSafeInteger(uid)) continue;
          if (uid < this.#offset) continue;

          const parsed = this.#parseUpdate(update);
          if (parsed && this.#onEvent) {
            let outcome: ChannelEventOutcome | void = undefined;
            try {
              outcome = await this.#onEvent(parsed);
            } catch {
              this.#onWarn?.("telegram_event_handler_error");
              retryEvent = true;
            }
            if (outcome === "retryable") retryEvent = true;
          }

          // A retryable event keeps both cursors unchanged. The next poll therefore
          // reconstructs the exact same request ID from the same Telegram update.
          if (retryEvent) break;
          this.#offset = uid + 1;
          if (this.#offsetStore && this.#botUserId) {
            await this.#offsetStore.save(this.#botUserId, this.#offset, signal).catch(() => {
              this.#onWarn?.("telegram_offset_save_failed");
            });
          }
        }
        if (retryEvent) {
          await delay(backoff, undefined, { signal }).catch(() => {});
          backoff = Math.min(backoff * 2, this.#reconnectMaxMs);
        }
      } catch (error) {
        if (signal.aborted || this.#stopped) {
          if (!resolvedFirst) {
            resolvedFirst = true;
            firstReady.reject(error);
          }
          return;
        }
        if (this.#awaitInitialConnect && !resolvedFirst) {
          resolvedFirst = true;
          firstReady.reject(error);
          return;
        }
        this.#onWarn?.("telegram_poll_reconnect");
        await delay(backoff, undefined, { signal }).catch(() => {});
        backoff = Math.min(backoff * 2, this.#reconnectMaxMs);
      }
    }

    if (!resolvedFirst) {
      resolvedFirst = true;
      firstReady.reject(new Error("telegram_stopped"));
    }
  }

  #parseUpdate(update: TelegramUpdate): InboundEvent | undefined {
    const msg = update.message;
    if (!msg || !msg.from || !msg.chat) return undefined;
    if (msg.from.is_bot) return undefined;
    if (typeof msg.from.id !== "number" || typeof msg.chat.id !== "number" || typeof msg.message_id !== "number") {
      return undefined;
    }
    const authorId = String(msg.from.id);
    if (!this.#botUserId || authorId === this.#botUserId) return undefined;
    // Defense-in-depth allowlist check at adapter boundary.
    if (!this.#config.allowedUserIds.includes(authorId)) return undefined;

    const containerId = String(msg.chat.id);
    const messageId = String(msg.message_id);
    const threadId = this.#config.mode === "dm"
      ? TELEGRAM_DM_THREAD_ID
      : (typeof msg.message_thread_id === "number" ? String(msg.message_thread_id) : undefined);
    const timestampMs = typeof msg.date === "number" ? msg.date * 1000 : Date.now();
    const eventId = `${this.#botUserId}:${containerId}:${messageId}`;
    const text = typeof msg.text === "string" ? msg.text : (typeof msg.caption === "string" ? msg.caption : "");

    const command = parseTelegramCommand(text, this.#botUsername);
    if (command) {
      return {
        kind: "command",
        eventId,
        platform: "telegram",
        containerId,
        ...(threadId ? { threadId } : {}),
        messageId,
        author: {
          id: authorId,
          ...(msg.from.username ? { displayName: msg.from.username } : {}),
        },
        command: command.command,
        args: command.args,
        timestampMs,
      };
    }

    const attachments: ChannelAttachmentRef[] = [];
    if (Array.isArray(msg.photo) && msg.photo.length > 0) {
      // Pick the largest photo within maxImageBytes (falling back to largest overall if size omitted).
      const valid = msg.photo.filter(p => typeof p.file_id === "string" && p.file_id);
      const fitting = valid.filter(p => p.file_size === undefined || p.file_size <= maxImageBytes);
      const chosen = (fitting.length > 0 ? fitting : valid).at(-1);
      if (chosen?.file_id) {
        attachments.push({
          id: chosen.file_id,
          name: "photo.jpg",
          mimeType: "image/jpeg",
          ...(typeof chosen.file_size === "number" ? { size: chosen.file_size } : {}),
        });
      }
    }
    if (msg.document && typeof msg.document.file_id === "string" && msg.document.file_id) {
      const ref: ChannelAttachmentRef = {
        id: msg.document.file_id,
        name: typeof msg.document.file_name === "string" && msg.document.file_name ? msg.document.file_name : "document",
        ...(typeof msg.document.mime_type === "string" ? { mimeType: msg.document.mime_type } : {}),
        ...(typeof msg.document.file_size === "number" ? { size: msg.document.file_size } : {}),
      };
      if (isImageAttachment(ref)) attachments.push(ref);
    }

    if (!text.trim() && attachments.length === 0) return undefined;

    return {
      kind: "message",
      eventId,
      requestId: `telegram:${this.#botUserId}:${containerId}:${messageId}`,
      platform: "telegram",
      containerId,
      ...(threadId ? { threadId } : {}),
      messageId,
      author: {
        id: authorId,
        ...(msg.from.username ? { displayName: msg.from.username } : {}),
      },
      text,
      attachments,
      timestampMs,
    };
  }

  async #api<T = Record<string, unknown>>(
    method: string,
    body: Record<string, unknown>,
    signal?: AbortSignal,
    opts?: { throwOn429?: boolean; paced?: boolean; timeoutMs?: number },
  ): Promise<T> {
    const res = await this.#apiRaw<T>(method, body, signal, opts);
    if (!res.ok || res.result === undefined) {
      throw new Error(`telegram_api_${res.error_code ?? "error"}`);
    }
    return res.result;
  }

  async #withChatQueue<T>(chatId: string, fn: () => Promise<T>): Promise<T> {
    const prev = this.#chatQueues.get(chatId) ?? Promise.resolve();
    const run = prev.catch(() => {}).then(fn);
    const tail = run.then(() => {}, () => {}).finally(() => {
      if (this.#chatQueues.get(chatId) === tail) this.#chatQueues.delete(chatId);
    });
    this.#chatQueues.set(chatId, tail);
    return run;
  }

  async #apiRaw<T = Record<string, unknown>>(
    method: string,
    body: Record<string, unknown>,
    signal?: AbortSignal,
    opts?: { throwOn429?: boolean; paced?: boolean; timeoutMs?: number },
  ): Promise<TelegramApiResponse<T>> {
    const chatId = body.chat_id !== undefined ? String(body.chat_id) : undefined;
    if (opts?.paced && chatId) {
      return this.#withChatQueue(chatId, () => this.#apiRawOnce<T>(method, body, signal, opts));
    }
    return this.#apiRawOnce<T>(method, body, signal, opts);
  }

  async #apiRawOnce<T = Record<string, unknown>>(
    method: string,
    body: Record<string, unknown>,
    signal?: AbortSignal,
    opts?: { throwOn429?: boolean; paced?: boolean; timeoutMs?: number },
  ): Promise<TelegramApiResponse<T>> {
    const chatId = body.chat_id !== undefined ? String(body.chat_id) : undefined;
    const minGapMs = opts?.paced && chatId ? this.#paceGapMs(chatId) : 0;
    const url = `${this.#apiBaseUrl}/bot${encodeURIComponent(this.#config.botToken)}/${method}`;
    let attempt = 0;

    for (;;) {
      signal?.throwIfAborted();
      if (opts?.paced && chatId) await this.#rateGate.wait(chatId, signal);
      const timeout = AbortSignal.timeout(opts?.timeoutMs ?? this.#requestTimeoutMs);
      const reqSignal = signal ? AbortSignal.any([signal, timeout]) : timeout;

      const response = await fetch(url, {
        method: "POST",
        headers: { "Content-Type": "application/json; charset=utf-8" },
        body: JSON.stringify(body),
        signal: reqSignal,
      });

      if (response.status === 429) {
        let retrySec = 1;
        const header = response.headers.get("retry-after");
        if (header) {
          const parsed = Number.parseFloat(header);
          if (Number.isFinite(parsed) && parsed > 0) retrySec = parsed;
        }
        try {
          const json = (await response.json()) as TelegramApiResponse;
          if (typeof json.parameters?.retry_after === "number" && json.parameters.retry_after > 0) {
            retrySec = json.parameters.retry_after;
          }
        } catch {
          /* ignore */
        }
        const retryMs = Math.ceil(Math.min(retrySec, 60) * 1000);
        if (chatId) this.#rateGate.backoff(chatId, retryMs);
        if (opts?.throwOn429) throw new RetryAfterError(retryMs, "telegram_api_rate_limited");
        if (attempt++ >= MAX_API_RETRIES) throw new Error("telegram_api_rate_limited");
        await delay(retryMs, undefined, { signal });
        continue;
      }

      if (response.status >= 500 && response.status < 600) {
        await response.body?.cancel().catch(() => {});
        if (attempt++ >= MAX_API_RETRIES) throw new Error(`telegram_http_${response.status}`);
        await delay(Math.min(250 * 2 ** (attempt - 1), 4000), undefined, { signal });
        continue;
      }

      let json: TelegramApiResponse<T>;
      try {
        json = (await response.json()) as TelegramApiResponse<T>;
      } catch {
        throw new Error(`telegram_http_${response.status}`);
      }

      if (json.ok && minGapMs > 0 && chatId) {
        this.#rateGate.recordSuccess(chatId, minGapMs);
      }
      return json;
    }
  }
}
