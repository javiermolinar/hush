import type { Models } from "@earendil-works/pi-ai";
import { getSupportedThinkingLevels } from "@earendil-works/pi-ai/models";
import type { AgentState } from "@earendil-works/pi-durable";
import type { NativeHost } from "../../server/src/durable.js";
import { planThinkingLevels, type PlanThinking } from "../../server/src/plan.js";

type ModelRef = NonNullable<AgentState["model"]>;
type Installed = { provider: string; id: string; name?: string };

export const modelArgumentMax = 255;
export type ModelBase = { model?: AgentState["model"]; thinking?: AgentState["thinkingLevel"] };
export type ModelChoice = { model: ModelRef; thinking: PlanThinking };
export type ModelResult = ModelChoice | { error: string };
export type ModelResolver = {
  /** Resolve an optional model argument and thinking level against the installed models. */
  choose(argument: string | undefined, base: ModelBase, thinking: PlanThinking | undefined, signal: AbortSignal): Promise<ModelResult>;
};

const refText = (model: ModelRef) => `${model.provider}/${model.modelId}`;
const named = (model: ModelRef, name: string | undefined) => {
  const display = name?.trim();
  return display && display !== model.modelId ? `${display} (${refText(model)})` : refText(model);
};
const label = (model: ModelRef, models: Models) => named(model, models.getModel(model.provider, model.modelId)?.name);
const levels = (model: ModelRef, models: Models): readonly PlanThinking[] => {
  const physical = models.getModel(model.provider, model.modelId);
  return physical ? (getSupportedThinkingLevels(physical) as readonly PlanThinking[]) : [];
};
const levelText = (supported: readonly PlanThinking[]) => supported.join(", ") || "none";

function distance(a: string, b: string) {
  const row = Array.from({ length: b.length + 1 }, (_, index) => index);
  for (let i = 1; i <= a.length; i++) {
    let previous = row[0]!;
    row[0] = i;
    for (let j = 1; j <= b.length; j++) {
      const current = row[j]!;
      row[j] = Math.min(row[j]! + 1, row[j - 1]! + 1, previous + (a[i - 1] === b[j - 1] ? 0 : 1));
      previous = current;
    }
  }
  return row[b.length]!;
}

// Only close matches, never the whole catalog, so an unknown name stays a
// short correction instead of a prompt-sized list.
function closeMatches(text: string, installed: readonly Installed[]) {
  const term = text.toLowerCase();
  return installed.map(model => {
    const name = model.name?.trim().toLowerCase() ?? "", id = model.id.toLowerCase();
    const contained = id.includes(term) || name !== "" && (name.includes(term) || term.includes(name));
    return { model, score: contained ? 0 : Math.min(distance(term, name), distance(term, id)) };
  }).filter(({ score }) => score <= Math.max(2, Math.floor(term.length / 3)))
    .sort((a, b) => a.score - b.score).slice(0, 3)
    .map(({ model }) => named({ provider: model.provider, modelId: model.id }, model.name));
}

function installedModels(models: Models): Installed[] {
  return models.getModels().map(model => ({ provider: model.provider, id: model.id, ...(model.name ? { name: model.name } : {}) }));
}

function find(installed: readonly Installed[], text: string) {
  const lower = text.toLowerCase();
  return installed.filter(model => `${model.provider}/${model.id}`.toLowerCase() === lower ||
    model.id.toLowerCase() === lower || model.name?.trim().toLowerCase() === lower);
}

// true/false is a definitive answer; undefined means the check itself failed,
// which must not be mistaken for "not signed in".
async function signedIn(models: Models, provider: string, signal: AbortSignal): Promise<boolean | undefined> {
  const budget = AbortSignal.any([signal, AbortSignal.timeout(2_000)]);
  try { return !!(await models.checkAuth(provider, { signal: budget })); }
  catch { signal.throwIfAborted(); return undefined; }
}

async function match(text: string, models: Models, signal: AbortSignal): Promise<{ model: ModelRef } | { error: string }> {
  const installed = installedModels(models);
  const slash = text.indexOf("/");
  if (slash > 0) {
    const exact = find(installed, text).find(model => model.provider === text.slice(0, slash) && model.id === text.slice(slash + 1));
    if (exact) return { model: { provider: exact.provider, modelId: exact.id } };
  }
  const candidates = [...new Map(find(installed, text).map(model => [`${model.provider}/${model.id}`, model])).values()];
  if (candidates.length === 1) return { model: { provider: candidates[0]!.provider, modelId: candidates[0]!.id } };
  if (candidates.length > 1) {
    const usable: Installed[] = [], unchecked: string[] = [];
    for (const candidate of candidates) {
      const state = await signedIn(models, candidate.provider, signal);
      if (state === true) usable.push(candidate);
      else if (state === undefined) unchecked.push(candidate.provider);
    }
    if (usable.length === 1) return { model: { provider: usable[0]!.provider, modelId: usable[0]!.id } };
    if (!usable.length && unchecked.length) {
      return { error: `Could not check the credentials for ${[...new Set(unchecked)].join(", ")}. ` +
        `Try again, or name the model as provider/modelId.` };
    }
    return { error: `Model "${text}" is ambiguous. Use a provider/modelId: ` +
      `${candidates.slice(0, 3).map(model => refText({ provider: model.provider, modelId: model.id })).join(", ")}.` };
  }
  const near = closeMatches(text, installed);
  return { error: `Unknown model "${text}"${near.length ? `. Close matches: ${near.join(", ")}` : ""}.` };
}

// Model selection for delegated work. An omitted model keeps the caller's
// complete selection; an explicit one must resolve to one installed model and
// inherit the caller's thinking level only when that model supports it.
export function delegateModels(models: () => Models, validate?: NativeHost["validateSelection"]): ModelResolver {
  return { async choose(argument, base, thinking, signal) {
    let model = base.model;
    let level = (thinking ?? base.thinking ?? "off") as PlanThinking;
    if (argument !== undefined) {
      const text = argument.trim();
      if (!text || !text.isWellFormed() || /[\p{Cc}\p{Zl}\p{Zp}]/u.test(text) || Buffer.byteLength(text) > modelArgumentMax) {
        return { error: `The model must name an installed model, or use provider/modelId, in at most ${modelArgumentMax} bytes.` };
      }
      const runtime = models();
      const found = await match(text, runtime, signal);
      if ("error" in found) return found;
      model = found.model;
      if (thinking === undefined) {
        const inherited = (base.thinking ?? "off") as PlanThinking;
        const supported = levels(model, runtime);
        if (!supported.includes(inherited)) {
          return { error: `Thinking level "${inherited}" is not supported by ${label(model, runtime)}. Supported levels: ${levelText(supported)}.` };
        }
        level = inherited;
      }
    }
    if (!model) return { error: "The parent has no available model selection." };
    const runtime = models(), supported = levels(model, runtime);
    try {
      if (validate) await validate(model, level);
      else if (!runtime.getModel(model.provider, model.modelId) || !supported.includes(level)) throw new Error("selection");
    } catch {
      signal.throwIfAborted();
      if (!runtime.getModel(model.provider, model.modelId)) return { error: `Model ${refText(model)} is not installed on this host.` };
      if (!supported.includes(level)) {
        return { error: `Thinking level "${level}" is not supported by ${label(model, runtime)}. Supported levels: ${levelText(supported)}.` };
      }
      return { error: `The provider credentials for ${label(model, runtime)} are unavailable on the backend host. ` +
        "Check credentials there or choose another model." };
    }
    if (!planThinkingLevels.includes(level)) {
      return { error: `Thinking level "${level}" is not supported by ${label(model, runtime)}. Supported levels: ${levelText(supported)}.` };
    }
    return { model: { provider: model.provider, modelId: model.modelId }, thinking: level };
  } };
}
