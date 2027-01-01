import { BACKGROUND_CONTEXT, withAbortSignal } from "@earendil-works/chord/context";
import type { Models } from "@earendil-works/pi-ai";
import type { Harness, Storage } from "@earendil-works/pi-durable";
import type { TelemetryContext } from "@earendil-works/pi-telemetry";
import type { NativeHost } from "../../../server/src/durable.js";
import type { ImagesHost } from "../../../server/src/images.js";
import type { WorkspaceTrust } from "../workspace-trust.js";
import type { ThreadWorktrees } from "../worktrees.js";
import { readChannelsConfig, type ChannelsConfig } from "./config.js";
import { ChannelRouter } from "./router.js";
import { SlackAdapter } from "./slack.js";
import { ChannelCursorDoc, recordChannelCursor } from "./state.js";
import { TelegramAdapter } from "./telegram.js";
import type { ChannelAdapter } from "./types.js";

export { readChannelsConfig, parseChannelsConfig, type ChannelsConfig } from "./config.js";
export { ChannelRouter } from "./router.js";
export { SlackAdapter } from "./slack.js";
export { TelegramAdapter } from "./telegram.js";
export type { ChannelAdapter, ChannelEventOutcome } from "./types.js";

export interface ChannelRuntime {
  readonly active: boolean;
  readonly router: ChannelRouter;
  close(): Promise<void>;
}

export interface StartChannelRuntimeOptions {
  readonly agentDir: string;
  readonly harness: Harness;
  readonly storage: Storage;
  readonly runtime?: Models;
  readonly worktrees?: ThreadWorktrees;
  readonly images?: ImagesHost;
  readonly host: NativeHost;
  readonly trust: WorkspaceTrust;
  readonly resolveDirectory: (cwd?: string) => string;
  readonly onWarn?: (code: string) => void;
  readonly adapters?: readonly ChannelAdapter[];
  readonly configOverride?: ChannelsConfig;
  readonly telemetry?: TelemetryContext;
}

export async function startChannelRuntime(
  options: StartChannelRuntimeOptions,
): Promise<ChannelRuntime | undefined> {
  let config: ChannelsConfig | undefined;
  try {
    config = options.configOverride ?? await readChannelsConfig(options.agentDir);
  } catch {
    options.onWarn?.("channels_config_invalid");
    return undefined;
  }
  if (!config || !config.enabled) return undefined;

  const adapters: ChannelAdapter[] = options.adapters
    ? [...options.adapters]
    : [];

  if (!options.adapters) {
    if (config.slack?.enabled) {
      adapters.push(new SlackAdapter({
        config: config.slack,
        onWarn: options.onWarn,
      }));
    }
    if (config.telegram?.enabled) {
      adapters.push(new TelegramAdapter({
        config: config.telegram,
        onWarn: options.onWarn,
        offsetStore: {
          load: async (botId, signal) => {
            const ctx = signal ? withAbortSignal(signal, BACKGROUND_CONTEXT) : BACKGROUND_CONTEXT;
            return (await options.harness.snapshot(ChannelCursorDoc, `telegram:updates:${botId}`, ctx))?.offset ?? 0;
          },
          save: async (botId, offset, signal) => {
            const ctx = signal ? withAbortSignal(signal, BACKGROUND_CONTEXT) : BACKGROUND_CONTEXT;
            await options.harness.commit(tx => recordChannelCursor(tx, `telegram:updates:${botId}`, offset), ctx);
          },
        },
      }));
    }
  }

  if (adapters.length === 0) return undefined;

  const router = new ChannelRouter({
    harness: options.harness,
    storage: options.storage,
    runtime: options.runtime,
    worktrees: options.worktrees,
    images: options.images,
    host: options.host,
    trust: options.trust,
    resolveDirectory: options.resolveDirectory,
    config,
    adapters,
    onWarn: options.onWarn,
    telemetry: options.telemetry,
  });

  try {
    await router.start();
  } catch {
    options.onWarn?.("channels_start_failed");
    await router.stop().catch(() => {});
    return undefined;
  }

  return {
    get active() { return router.active; },
    router,
    close: () => router.stop(),
  };
}
