import { setTimeout as delay } from "node:timers/promises";
import { Progress, type ProgressClock } from "@earendil-works/chord/output";
import type { AssistantMessage } from "@earendil-works/pi-ai";
import { type ConversationId, type Harness, type LiveState } from "@earendil-works/pi-durable";
import type { Context } from "@earendil-works/chord/context";
import type { ResponseHandle } from "./types.js";

export const DEFAULT_PROGRESS_INTERVAL_MS = 1_800;
const MAX_PREVIEW_TEXT_CHARS = 2400;

export class RetryAfterError extends Error {
  readonly retryAfterMs: number;
  constructor(retryAfterMs: number, message = "rate_limited") {
    super(message);
    this.retryAfterMs = Math.max(10, retryAfterMs);
  }
}

/**
 * Container-scoped rate gate honoring explicit HTTP 429 `Retry-After` deadlines
 * and optional minimum spacing between requests in the same container (e.g.
 * Slack channel or Telegram supergroup).
 */
export class ContainerRateGate {
  readonly #nextAt = new Map<string, number>();
  readonly #now: () => number;

  constructor(now: () => number = () => Date.now()) {
    this.#now = now;
  }

  nextAllowedAt(containerId: string): number {
    return this.#nextAt.get(containerId) ?? 0;
  }

  backoff(containerId: string, retryAfterMs: number): void {
    const until = this.#now() + Math.max(10, retryAfterMs);
    const prev = this.#nextAt.get(containerId) ?? 0;
    if (until > prev) this.#nextAt.set(containerId, until);
  }

  recordSuccess(containerId: string, minGapMs: number): void {
    if (minGapMs <= 0) return;
    const until = this.#now() + minGapMs;
    const prev = this.#nextAt.get(containerId) ?? 0;
    if (until > prev) this.#nextAt.set(containerId, until);
  }

  async wait(containerId: string, signal?: AbortSignal): Promise<void> {
    for (;;) {
      signal?.throwIfAborted();
      const remaining = (this.#nextAt.get(containerId) ?? 0) - this.#now();
      if (remaining <= 0) return;
      await delay(remaining, undefined, { signal });
    }
  }
}

export interface ProgressPacerOptions {
  readonly containerId: string;
  readonly gate: ContainerRateGate;
  readonly send: (text: string, signal?: AbortSignal) => Promise<void>;
  readonly minIntervalMs?: number;
  readonly signal?: AbortSignal;
  readonly clock?: ProgressClock;
  readonly onWarn?: (code: string) => void;
}

/**
 * Uses `@earendil-works/chord/output` `Progress` strictly for single-flight
 * coalescing, layered over `ContainerRateGate` so HTTP 429 `Retry-After`
 * deadlines are respected rather than retried on a fixed interval.
 */
export class ProgressPacer {
  readonly #opts: ProgressPacerOptions;
  readonly #minIntervalMs: number;
  readonly #progress: Progress;
  readonly #stop = new AbortController();
  #latestText = "";
  #lastSentText = "";
  #stopped = false;

  constructor(options: ProgressPacerOptions) {
    this.#opts = options;
    this.#minIntervalMs = options.minIntervalMs ?? DEFAULT_PROGRESS_INTERVAL_MS;
    this.#progress = new Progress(
      () => this.#flush(),
      () => {
        if (!this.#stopped && !this.#opts.signal?.aborted) {
          this.#opts.onWarn?.("channel_progress_edit_failed");
        }
      },
      this.#minIntervalMs,
      options.clock,
    );
  }

  update(text: string): void {
    if (this.#stopped) return;
    const trimmed = text.trim();
    if (!trimmed || trimmed === this.#latestText) return;
    this.#latestText = trimmed;
    this.#progress.mark();
  }

  async stop(): Promise<void> {
    if (this.#stopped) return;
    this.#stopped = true;
    this.#stop.abort();
    const waiters = await this.#progress.stop();
    for (const waiter of waiters) waiter.resolve();
  }

  #flushSignal(): AbortSignal {
    return this.#opts.signal ? AbortSignal.any([this.#stop.signal, this.#opts.signal]) : this.#stop.signal;
  }

  async #flush(): Promise<number> {
    if (this.#stopped || this.#opts.signal?.aborted) return 0;
    const snapshot = this.#latestText;
    if (!snapshot || snapshot === this.#lastSentText) return 0;

    const signal = this.#flushSignal();
    try {
      await this.#opts.gate.wait(this.#opts.containerId, signal);
    } catch {
      if (this.#stopped || this.#opts.signal?.aborted) return 0;
      throw new Error("progress_wait_aborted");
    }
    if (this.#stopped || this.#opts.signal?.aborted) return 0;

    // Re-read latest coalesced text after waiting on the rate gate.
    const toSend = this.#latestText;
    if (!toSend || toSend === this.#lastSentText) return 0;

    try {
      await this.#opts.send(toSend, signal);
      this.#lastSentText = toSend;
      this.#opts.gate.recordSuccess(this.#opts.containerId, this.#minIntervalMs);
      // Return 0 bytes so Chord's 100 KiB/s byte pacing does not distort minIntervalMs.
      return 0;
    } catch (error) {
      if (this.#stopped || this.#opts.signal?.aborted) return 0;
      if (error instanceof RetryAfterError) {
        this.#opts.gate.backoff(this.#opts.containerId, error.retryAfterMs);
        if (!this.#stopped && !this.#opts.signal?.aborted) {
          this.#progress.mark();
        }
        return 0;
      }
      throw error;
    }
  }
}

export function formatLiveProgress(live: LiveState | undefined): string | undefined {
  if (!live) return undefined;
  const statusParts: string[] = [];

  const activeTools = (live.tools ?? [])
    .filter(slot => slot.status === "running" || slot.status === "pending")
    .map(slot => slot.name);
  if (activeTools.length > 0) {
    const names = [...new Set(activeTools)].slice(0, 4).join(", ");
    statusParts.push(`Running: ${names}`);
  } else if (live.run?.yield) {
    statusParts.push("Waiting for subagents");
  } else if (live.compactions?.length) {
    statusParts.push("Compacting context");
  } else if (live.generation?.retry) {
    statusParts.push("Retrying model request");
  }

  const genMsg = live.generation?.message as AssistantMessage | undefined;
  const streamText = Array.isArray(genMsg?.content)
    ? genMsg.content
        .filter((b): b is { type: "text"; text: string } => b.type === "text" && typeof b.text === "string")
        .map(b => b.text)
        .join("")
        .trim()
    : "";

  const footer = statusParts.length > 0 ? `_${statusParts.join(" · ")}…_` : (live.run ? "_Working…_" : "");
  if (!streamText && !footer) return undefined;
  if (!streamText) return footer;

  const bounded = streamText.length > MAX_PREVIEW_TEXT_CHARS
    ? "…" + streamText.slice(streamText.length - (MAX_PREVIEW_TEXT_CHARS - 1)).toWellFormed()
    : streamText;
  return footer ? `${bounded}\n\n${footer}` : bounded;
}

/**
 * Attaches an off-line `LiveDoc` observer to drive paced preview edits on one
 * active `ResponseHandle`. Safe on the Durable commit line: `advance()` only
 * retains the newest immutable snapshot and schedules a `setImmediate` pump.
 */
export async function attachLiveProgress(
  harness: Harness,
  threadId: ConversationId,
  containerId: string,
  handle: ResponseHandle,
  gate: ContainerRateGate,
  ctx: Context,
  options?: { minIntervalMs?: number; onWarn?: (code: string) => void },
): Promise<{ stop(): Promise<void> }> {
  const pacer = new ProgressPacer({
    containerId,
    gate,
    send: (text, sig) => handle.updatePreview(text, sig),
    minIntervalMs: options?.minIntervalMs ?? DEFAULT_PROGRESS_INTERVAL_MS,
    signal: ctx.abortSignal,
    onWarn: options?.onWarn,
  });

  let pendingLive: LiveState | undefined;
  let scheduled: NodeJS.Immediate | undefined;
  let closed = false;

  const pump = () => {
    scheduled = undefined;
    if (closed) return;
    const text = formatLiveProgress(pendingLive);
    if (text) pacer.update(text);
  };

  let detach: (() => void) | undefined;
  try {
    const obs = await harness.observeConversation(threadId, {
      advance: call => {
        if (closed || call.kind !== "value") return;
        pendingLive = call.value.docs["pi.live"] as LiveState | undefined;
        if (!scheduled) scheduled = setImmediate(pump);
      },
      end: () => {
        closed = true;
        if (scheduled) {
          clearImmediate(scheduled);
          scheduled = undefined;
        }
      },
    }, ctx, { min: 1, max: 2 });
    detach = obs.detach;
    const initial = formatLiveProgress(obs.value.docs["pi.live"] as LiveState | undefined);
    if (initial) pacer.update(initial);
  } catch {
    /* non-fatal */
  }

  return {
    async stop() {
      closed = true;
      if (scheduled) {
        clearImmediate(scheduled);
        scheduled = undefined;
      }
      detach?.();
      detach = undefined;
      await pacer.stop();
    },
  };
}
