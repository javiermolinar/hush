import { constants } from "node:fs";
import { open } from "node:fs/promises";
import { join } from "node:path";
import type { Models, ModelThinkingLevel } from "@earendil-works/pi-ai";
import { getSupportedThinkingLevels } from "@earendil-works/pi-ai/models";
import { publicCatalogText } from "../../server/src/model-catalog.js";
import type { SettingsChange, SettingsView, ThinkingLevel } from "../../server/src/settings.js";
import { replaceStoreJSON } from "./store-files.js";
import { WireError } from "../../server/src/wire.js";
import { BackendError } from "./config.js";
import { hushDefaultModel, privateFile } from "./profile.js";

const levels = new Set(["off", "minimal", "low", "medium", "high", "xhigh", "max"]);

// This is the backend host's private Hush profile, never a project settings file.
export async function readStandaloneSettings(agentDir: string): Promise<Record<string, unknown>> {
  const path = join(agentDir, "settings.json");
  if (!await privateFile(path)) return {};
  let value: unknown;
  try {
    const file = await open(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
    try {
      const info = await file.stat();
      if (!info.isFile() || info.nlink !== 1 || info.uid !== process.getuid?.() || (info.mode & 0o077) !== 0) {
        throw new BackendError("configuration");
      }
      value = JSON.parse(await file.readFile("utf8"));
    } finally { await file.close(); }
  } catch { throw new BackendError("configuration"); }
  if (!value || typeof value !== "object" || Array.isArray(value)) throw new BackendError("configuration");
  return value as Record<string, unknown>;
}

type SelectionSource = "saved" | "requested";

// Pi-compatible global keys; existing threads retain their committed model.
export function standaloneModelDefault(settings: Record<string, unknown>, runtime: Models, source: SelectionSource = "saved") {
  const provider = settings.defaultProvider, modelId = settings.defaultModel;
  const thinking = settings.defaultThinkingLevel;
  if ((provider !== undefined && !publicCatalogText(provider)) ||
      (modelId !== undefined && !publicCatalogText(modelId)) ||
      (thinking !== undefined && (typeof thinking !== "string" || !levels.has(thinking)))) {
    throw new BackendError("configuration");
  }
  if ((provider === undefined) !== (modelId === undefined)) throw new BackendError("configuration");
  const model = provider === undefined ? hushDefaultModel : { provider: provider as string, modelId: modelId as string };
  const thinkingLevel = (thinking ?? "off") as ModelThinkingLevel;
  // OpenRouter discovery is cached, not part of the installed bundle. A saved
  // choice can disappear or lose a tier without invalidating the profile.
  const mayBeUnavailable = source === "saved" && model.provider === "openrouter";
  if (!mayBeUnavailable) {
    const physical = runtime.getModel(model.provider, model.modelId);
    if (!physical || (source === "requested" || thinking !== undefined) && !getSupportedThinkingLevels(physical).includes(thinkingLevel)) {
      throw new BackendError("configuration");
    }
  }
  return { model, thinkingLevel };
}

export function standaloneSettingsView(settings: Record<string, unknown>, runtime: Models, source?: SelectionSource): SettingsView {
  const selected = standaloneModelDefault(settings, runtime, source);
  const display = settings.display;
  if (display !== undefined && (!display || typeof display !== "object" || Array.isArray(display))) {
    throw new BackendError("configuration");
  }
  const reasoning = (display as Record<string, unknown> | undefined)?.reasoning;
  if (reasoning !== undefined && reasoning !== "folded" && reasoning !== "expanded") throw new BackendError("configuration");
  return { model: selected.model, thinkingLevel: selected.thinkingLevel as ThinkingLevel, reasoning: reasoning ?? "folded" };
}

// Mutations are serialized so concurrent clients cannot overwrite each other's
// unrelated changes. The on-disk file remains private and unrelated Pi-compatible
// settings survive every update.
export class StandaloneSettingsHost {
  #tail: Promise<void> = Promise.resolve();
  constructor(private readonly agentDir: string, private readonly runtime: Models,
      private settings: Record<string, unknown>, private readonly changed: (settings: Record<string, unknown>) => void) {}

  async get(): Promise<SettingsView> {
    await this.#tail;
    return standaloneSettingsView(this.settings, this.runtime);
  }

  set(change: SettingsChange): Promise<SettingsView> {
    const run = this.#tail.then(() => this.#set(change));
    this.#tail = run.then(() => undefined, () => undefined);
    return run;
  }

  async #set(change: SettingsChange): Promise<SettingsView> {
    const next: Record<string, unknown> = { ...this.settings };
    if (change.model) {
      next.defaultProvider = change.model.provider;
      next.defaultModel = change.model.modelId;
    }
    if (change.thinkingLevel !== undefined) next.defaultThinkingLevel = change.thinkingLevel;
    if (change.reasoning !== undefined) {
      next.display = { ...(this.settings.display as Record<string, unknown> | undefined), reasoning: change.reasoning };
    }
    let view: SettingsView;
    try {
      view = standaloneSettingsView(next, this.runtime, change.model || change.thinkingLevel !== undefined ? "requested" : "saved");
    } catch {
      const error = new WireError("invalid_request");
      error.message = "Selected model or thinking level is unavailable.";
      throw error;
    }
    const path = join(this.agentDir, "settings.json");
    await replaceStoreJSON(path, next);
    if (!await privateFile(path)) throw new BackendError("configuration");
    this.settings = next;
    this.changed(next);
    return view;
  }
}
