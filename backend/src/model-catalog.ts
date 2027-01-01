import { BACKGROUND_CONTEXT, withAbortSignal } from "@earendil-works/chord/context";
import { getSupportedThinkingLevels } from "@earendil-works/pi-ai/models";
import type { Models } from "@earendil-works/pi-ai";
import type { TelemetryContext } from "@earendil-works/pi-telemetry";
import { AgentDoc, type ConversationId, type Harness } from "@earendil-works/pi-durable";
import type { NativeHost } from "../../server/src/index.js";
import { modelCatalogLimit, modelKey, publicCatalogText, type Catalog, type CatalogRow, type ModelCatalogHost,
  type CatalogReason, type ModelRef } from "../../server/src/model-catalog.js";
import { WireError } from "../../server/src/wire.js";
import {
  normalizeThinkingLevel,
  recordRequestRejected,
  type HushAdmissionOperation,
  type HushRejectionReason,
  type HushRejectionStage,
  type HushRequestRole,
} from "./telemetry.js";

export interface SelectionTelemetryOptions {
  readonly telemetry?: TelemetryContext | (() => TelemetryContext | undefined);
  readonly role?: HushRequestRole;
  readonly stage?: HushRejectionStage;
  readonly conversationId?: ConversationId;
  readonly operation?: HushAdmissionOperation;
}

const projectRef = ({ provider, modelId }: ModelRef): ModelRef => ({ provider, modelId });
const publicRef = (ref: ModelRef) => publicCatalogText(ref.provider) && publicCatalogText(ref.modelId);

// One credential check per matching provider and one deadline per lookup.
export function catalogAvailability(runtime: Models, signal: AbortSignal) {
  const budget = AbortSignal.any([signal, AbortSignal.timeout(2_000)]);
  const checks = new Map<string, Promise<CatalogReason | null>>();
  async function check(provider: string): Promise<CatalogReason | null> {
    try {
      if (!budget.aborted) return await runtime.checkAuth(provider, { signal: budget }) ? null : "credentials_required";
    } catch { /* Do not expose provider or store diagnostics. */ }
    return "availability_unknown";
  }
  return (provider: string) => {
    let pending = checks.get(provider);
    if (!pending) checks.set(provider, pending = check(provider));
    return pending;
  };
}

export function nativeModelCatalog(h: Harness, runtime: Models,
    defaultModel: () => ModelRef): ModelCatalogHost {
  async function list(threadId: string | undefined, signal: AbortSignal, query = ""): Promise<Catalog> {
    let current: ModelRef | null = null;
    if (threadId !== undefined) {
      const ctx = withAbortSignal(signal, BACKGROUND_CONTEXT);
      const id = Number(threadId) as ConversationId;
      if (!await h.conversation(id, ctx)) throw new WireError("not_found");
      const stored = (await h.snapshot(AgentDoc, id, ctx))?.model;
      if (stored) current = projectRef(stored);
    }
    const fallback = projectRef(defaultModel());
    const priority: CatalogRow[] = [], usable: CatalogRow[] = [], disabled: CatalogRow[] = [];
    const seen = new Set<string>();
    const availability = catalogAvailability(runtime, signal);
    const term = query.toLowerCase();
    const matches = (ref: ModelRef, label: string) => {
      if (!term) return true;
      const value = `${ref.provider}/${ref.modelId} ${label}`.toLowerCase();
      let offset = 0;
      for (const char of term) {
        const at = value.indexOf(char, offset);
        if (at < 0) return false;
        offset = at + char.length;
      }
      return true;
    };
    const add = async (ref: ModelRef, pinned: boolean) => {
      signal.throwIfAborted();
      const key = modelKey(ref);
      if (seen.has(key) || !publicRef(ref)) return;
      seen.add(key);
      const physical = runtime.getModel(ref.provider, ref.modelId);
      const label = publicCatalogText(physical?.name) ? physical.name : ref.modelId;
      if (!matches(ref, label)) return;
      if (!physical) {
        if (pinned) priority.push({ ...ref, label, available: false, reason: "missing_model", thinkingLevels: [] });
        return;
      }
      const reason = await availability(ref.provider);
      const available = reason === null;
      if (pinned || available || disabled.length < modelCatalogLimit) {
        const row: CatalogRow = { ...ref, label, available, reason, thinkingLevels: getSupportedThinkingLevels(physical) };
        (pinned ? priority : available ? usable : disabled).push(row);
      }
    };
    if (current) await add(current, true);
    await add(fallback, true);
    // Cap matching rows, not the inventory. Check credentials only for
    // matching providers and preserve runtime order within each bucket.
    for (const model of runtime.getModels()) {
      if (priority.length + usable.length >= modelCatalogLimit) break;
      await add({ provider: model.provider, modelId: model.id }, false);
    }
    signal.throwIfAborted();
    return { current, default: fallback, models: [...priority, ...usable, ...disabled].slice(0, modelCatalogLimit) };
  }
  return { list, search: (threadId, query, signal) => list(threadId, signal, query),
    draft: (query, signal) => list(undefined, signal, query) };
}

export function requireInstalledSelection(
  runtime: Models,
  ref: ModelRef | undefined,
  level: string,
  options?: SelectionTelemetryOptions,
) {
  const model = ref && runtime.getModel(ref.provider, ref.modelId);
  if (!model || !getSupportedThinkingLevels(model).some(tier => tier === level)) {
    const telemetry = typeof options?.telemetry === "function" ? options.telemetry() : options?.telemetry;
    if (telemetry) {
      const reason: HushRejectionReason = model ? "unsupported_thinking_level" : "missing_model";
      const knownProvider = ref?.provider && runtime.getProvider(ref.provider) ? ref.provider : undefined;
      const boundedLevel = model ? normalizeThinkingLevel(level) : undefined;
      void recordRequestRejected(telemetry, {
        role: options?.role ?? "turn",
        reason,
        stage: options?.stage ?? "selection",
        ...(knownProvider !== undefined ? { provider: knownProvider } : {}),
        ...(model ? { model: model.id } : {}),
        ...(boundedLevel !== undefined ? { "thinking.level": boundedLevel } : {}),
        ...(options?.conversationId !== undefined ? { "conversation.id": options.conversationId } : {}),
        ...(options?.operation !== undefined ? { operation: options.operation } : {}),
      }).catch(() => {});
    }
    const error = new WireError("invalid_request");
    error.message = model ? "Thinking level is not supported by the selected model. Reopen /thinking or /model." :
      "Selected model is not installed. Select an available model with /model.";
    throw error;
  }
}

export function nativeSelectionValidator(
  runtime: Models,
  requireModel: NativeHost["requireModel"],
  options?: SelectionTelemetryOptions,
): NonNullable<NativeHost["validateSelection"]> {
  return async (ref, level) => {
    requireInstalledSelection(runtime, ref, level, options);
    await requireModel?.(ref);
  };
}
