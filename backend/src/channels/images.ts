import { setTimeout as delay } from "node:timers/promises";
import type { AgentState } from "@earendil-works/pi-durable";
import { maxImageBytes, type ImageBytes, type ImagesHost } from "../../../server/src/images.js";
import { WireError } from "../../../server/src/wire.js";
import type { ChannelAttachmentRef } from "./types.js";

const MAX_QUEUED_FIT_JOBS = 16;
const MAX_CONTENTION_RETRIES = 40;
const MAX_CONTENTION_ATTEMPT_MS = 1_000;
const MAX_CONTENTION_WAIT_MS = 10_000;

const IMAGE_MIMES = new Set([
  "image/png",
  "image/jpeg",
  "image/jpg",
  "image/gif",
  "image/webp",
]);

const IMAGE_EXT_TO_MIME: Readonly<Record<string, string>> = {
  ".png": "image/png",
  ".jpg": "image/jpeg",
  ".jpeg": "image/jpeg",
  ".gif": "image/gif",
  ".webp": "image/webp",
};

export function inferImageMime(ref: ChannelAttachmentRef): string | undefined {
  const mime = ref.mimeType?.toLowerCase().split(";")[0]?.trim();
  if (mime && IMAGE_MIMES.has(mime)) return mime === "image/jpg" ? "image/jpeg" : mime;
  const lowerName = ref.name.toLowerCase();
  for (const [ext, inferred] of Object.entries(IMAGE_EXT_TO_MIME)) {
    if (lowerName.endsWith(ext)) return inferred;
  }
  return undefined;
}

export function isImageAttachment(ref: ChannelAttachmentRef): boolean {
  return inferImageMime(ref) !== undefined;
}

export function checkAggregateImageBytes(images: readonly ImageBytes[]): void {
  let total = 0;
  for (const img of images) {
    if (img.data.byteLength === 0) throw new WireError("invalid_request");
    total += img.data.byteLength;
    if (total > maxImageBytes) {
      const err = new WireError("limit");
      err.message = "Image attachments exceed the 5 MiB limit.";
      throw err;
    }
  }
}

type FittedResult = Awaited<ReturnType<ImagesHost["fit"]>>;

/**
 * Bounded FIFO queue + retry-on-`limit` wrapper around Hush's single-flight
 * `ImageFitter` so concurrent Slack/Telegram uploads or contention with a local
 * TUI image upload queue cleanly instead of failing immediately with `limit`.
 */
export class QueuedImageFitter implements ImagesHost {
  readonly #inner: ImagesHost;
  readonly #retryDelayMs: number;
  readonly #maxQueue: number;
  #pending = 0;
  #tail: Promise<void> = Promise.resolve();

  constructor(
    inner: ImagesHost,
    options?: { retryDelayMs?: number; maxQueue?: number },
  ) {
    this.#inner = inner;
    this.#retryDelayMs = options?.retryDelayMs ?? 50;
    this.#maxQueue = options?.maxQueue ?? MAX_QUEUED_FIT_JOBS;
  }

  async fit(
    model: AgentState["model"],
    images: readonly ImageBytes[],
    signal: AbortSignal,
  ): Promise<FittedResult> {
    checkAggregateImageBytes(images);
    signal.throwIfAborted();
    if (this.#pending >= this.#maxQueue) {
      const err = new WireError("limit");
      err.message = "Too many image uploads in progress. Try again shortly.";
      throw err;
    }

    this.#pending++;
    const turn = Promise.withResolvers<void>();
    const prev = this.#tail;
    this.#tail = turn.promise;

    try {
      await Promise.race([
        prev,
        new Promise<never>((_resolve, reject) => {
          if (signal.aborted) reject(signal.reason);
          else signal.addEventListener("abort", () => reject(signal.reason), { once: true });
        }),
      ]);
      signal.throwIfAborted();
      return await this.#fitWithRetry(model, images, signal);
    } finally {
      this.#pending--;
      turn.resolve();
    }
  }

  async #fitWithRetry(
    model: AgentState["model"],
    images: readonly ImageBytes[],
    signal: AbortSignal,
  ): Promise<FittedResult> {
    const deadline = Date.now() + MAX_CONTENTION_WAIT_MS;
    let waitMs = this.#retryDelayMs;
    for (let attempt = 0; attempt <= MAX_CONTENTION_RETRIES; attempt++) {
      signal.throwIfAborted();
      const startedAt = Date.now();
      try {
        return await this.#inner.fit(model, images, signal);
      } catch (error) {
        const elapsed = Date.now() - startedAt;
        // Only retry fast single-flight contention (`< 1s`), never a 20s worker timeout.
        if (
          error instanceof WireError &&
          error.code === "limit" &&
          elapsed < MAX_CONTENTION_ATTEMPT_MS &&
          attempt < MAX_CONTENTION_RETRIES &&
          Date.now() < deadline
        ) {
          await delay(waitMs, undefined, { signal });
          waitMs = Math.min(waitMs * 2, 500);
          continue;
        }
        throw error;
      }
    }
    throw new WireError("limit");
  }
}
