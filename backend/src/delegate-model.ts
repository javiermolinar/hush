import type { Models } from "@earendil-works/pi-ai";
import { getSupportedThinkingLevels } from "@earendil-works/pi-ai/models";
import type { AgentState } from "@earendil-works/pi-durable";
import type { NativeHost } from "../../server/src/durable.js";
import { planThinkingLevels, type PlanThinking } from "../../server/src/plan.js";
import { catalogAvailability } from "./model-catalog.js";
import { bestModelMatch, modelWords } from "./model-search.js";

type ModelRef = NonNullable<AgentState["model"]>;
type Installed = { provider: string; id: string; name?: string };

export const modelArgumentMax = 255;
export type ModelBase = { model?: AgentState["model"]; thinking?: AgentState["thinkingLevel"] };
export type ModelChoice = { model: ModelRef; thinking: PlanThinking };
export type ModelResult = ModelChoice | { error: string };
export type ModelResolver = {
  /** A reference selects only that installed model; a string may resolve as an alias. */
  choose(argument: ModelRef | string | undefined, base: ModelBase, thinking: PlanThinking | undefined, signal: AbortSignal): Promise<ModelResult>;
};

const refText = (model: ModelRef) => `${model.provider}/${model.modelId}`;
const named = (model: ModelRef, name: string | undefined) => {
  const display = name?.trim();
  return display && display !== model.modelId ? `${display} (${refText(model)})` : refText(model);
};
const label = (model: ModelRef, models: Models) => named(model, models.getModel(model.provider, model.modelId)?.name);

function selectionIssue(runtime: Models, ref: ModelRef, level: PlanThinking) {
  const model = runtime.getModel(ref.provider, ref.modelId);
  if (!model) return `Model ${refText(ref)} is not installed on this host.`;
  const supported = getSupportedThinkingLevels(model);
  if (!planThinkingLevels.includes(level) || !supported.includes(level)) {
    return `Thinking level "${level}" is not supported by ${named(ref, model.name)}. Supported levels: ${supported.join(", ") || "none"}.`;
  }
}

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

const refOf = (model: Installed): ModelRef => ({ provider: model.provider, modelId: model.id });
const sortedWords = (tokens: readonly string[]) => [...tokens].sort().join(" ");

function fuzzyScore(term: string, terms: readonly string[], sortedTerm: string, candidate: string) {
  const low = candidate.trim().toLowerCase();
  if (!term || !low) return Number.POSITIVE_INFINITY;
  if (low.includes(term) || term.includes(low)) return 0;
  const tokens = modelWords(low);
  if (!tokens.length) return Number.POSITIVE_INFINITY;
  let best = distance(term, low);
  if (sortedTerm) {
    best = Math.min(best, distance(sortedTerm, sortedWords(tokens)));
    if (terms.length >= 2 && tokens.length > terms.length) {
      best = Math.min(best, distance(sortedTerm, sortedWords(tokens.slice(tokens.length - terms.length))));
    }
  }
  return best;
}

// Only close matches, never the whole catalog, so an unknown name stays a
// short correction instead of a prompt-sized list.
function rankCloseMatches(query: string, terms: readonly string[], pool: readonly Installed[]) {
  if (!query) return [];
  const sortedTerm = sortedWords(terms);
  const threshold = Math.max(2, Math.floor(query.length / 3));
  return pool.map(model => {
    const tokenMatch = bestModelMatch(model.id, model.name, query, terms);
    const score = tokenMatch ? 0 : Math.min(
      fuzzyScore(query, terms, sortedTerm, model.id),
      fuzzyScore(query, terms, sortedTerm, model.name ?? ""),
    );
    return { model, score, idTokens: modelWords(model.id.toLowerCase()).length };
  }).filter(({ score }) => score <= threshold)
    .sort((a, b) => a.score - b.score || a.idTokens - b.idTokens);
}

function installedModels(models: Models): Installed[] {
  const seen = new Set<string>(), list: Installed[] = [];
  for (const model of models.getModels()) {
    const key = `${model.provider}/${model.id}`;
    if (seen.has(key)) continue;
    seen.add(key);
    list.push({ provider: model.provider, id: model.id, ...(model.name ? { name: model.name } : {}) });
  }
  return list;
}

function find(installed: readonly Installed[], text: string) {
  const lower = text.toLowerCase();
  return installed.filter(model => `${model.provider}/${model.id}`.toLowerCase() === lower ||
    model.id.toLowerCase() === lower || model.name?.trim().toLowerCase() === lower);
}

function formatRefs(items: readonly Installed[]) {
  return items.slice(0, 3).map(model => refText(refOf(model))).join(", ");
}

function formatNamed(items: readonly Installed[]) {
  return items.slice(0, 3).map(model => named(refOf(model), model.name)).join(", ");
}

async function match(text: string, models: Models, signal: AbortSignal): Promise<{ model: ModelRef } | { error: string }> {
  const installed = installedModels(models);
  const slash = text.indexOf("/");
  if (slash > 0) {
    const exact = find(installed, text).find(model => model.provider === text.slice(0, slash) && model.id === text.slice(slash + 1));
    if (exact) return { model: refOf(exact) };
  }
  const literal = text.toLowerCase();
  const prefix = slash > 0 ? literal.slice(0, slash) : undefined;
  const scope = prefix && models.getProviders().some(p => p.id.toLowerCase() === prefix) ? prefix : undefined;
  const query = scope !== undefined ? literal.slice(slash + 1).trim() : literal;
  const terms = modelWords(query);
  const availability = catalogAvailability(models, signal);
  const partition = async (items: readonly Installed[]) => {
    const checked = await Promise.all(items.map(async model => ({ model, reason: await availability(model.provider) })));
    signal.throwIfAborted();
    const usable: Installed[] = [], unchecked: Installed[] = [], unavailable: Installed[] = [];
    for (const { model, reason } of checked) {
      if (reason === null) usable.push(model);
      else if (reason === "availability_unknown") unchecked.push(model);
      else unavailable.push(model);
    }
    return { usable, unchecked, unavailable };
  };
  const resolveCandidates = async (items: readonly Installed[], fallbackSingle?: Installed) => {
    const { usable, unchecked } = await partition(items);
    if (usable.length === 1) return { model: refOf(usable[0]!) };
    if (usable.length > 1) {
      return { error: `Model "${text}" is ambiguous. Use a provider/modelId: ${formatRefs(usable)}.` };
    }
    if (fallbackSingle) return { model: refOf(fallbackSingle) };
    if (unchecked.length) {
      const providers = [...new Set(unchecked.map(model => model.provider))];
      return { error: `Could not check the credentials for ${providers.join(", ")}. ` +
        `Try again, or name the model as provider/modelId.` };
    }
    return { error: `No signed-in provider has credentials for "${text}" (installed on: ${formatRefs(items)}). ` +
      `Check credentials on the backend host or choose another model.` };
  };

  const candidates = [...new Map(find(installed, text).map(model => [`${model.provider}/${model.id}`, model])).values()];
  let unsignedExact: Installed | undefined;
  if (candidates.length === 1) {
    const only = candidates[0]!;
    if (scope !== undefined || await availability(only.provider) !== "credentials_required") {
      signal.throwIfAborted();
      return { model: refOf(only) };
    }
    signal.throwIfAborted();
    unsignedExact = only;
  } else if (candidates.length > 1) {
    return resolveCandidates(candidates);
  }

  const pool = scope !== undefined ? installed.filter(model => model.provider.toLowerCase() === scope) : installed;
  const suffixMatches = query ? pool.flatMap(model => {
    const hit = bestModelMatch(model.id, model.name, query, terms);
    return hit && hit.kind !== "variant" && (terms.length >= 2 || hit.extra === 0)
      ? [{ model, rank: hit.rank, extra: hit.extra, idTokens: modelWords(model.id.toLowerCase()).length }]
      : [];
  }).sort((a, b) => a.rank - b.rank || a.extra - b.extra || a.idTokens - b.idTokens).map(({ model }) => model) : [];
  if (suffixMatches.length) return resolveCandidates(suffixMatches, unsignedExact);
  if (unsignedExact) return { model: refOf(unsignedExact) };

  const near = rankCloseMatches(query, terms, pool).map(({ model }) => model);
  if (!near.length) return { error: `Unknown model "${text}".` };
  const { usable, unchecked, unavailable } = await partition(near);
  if (usable.length) return { error: `Unknown model "${text}". Close matches: ${formatNamed(usable)}.` };
  if (unchecked.length) return { error: `Unknown model "${text}". Close matches (credentials unchecked): ${formatNamed(unchecked)}.` };
  return { error: `Unknown model "${text}". No signed-in provider matches (unavailable without credentials: ${formatNamed(unavailable)}).` };
}

// Model selection for delegated work. An omitted model keeps the caller's
// complete selection; an explicit one must resolve to one installed model and
// inherit the caller's thinking level only when that model supports it.
export function delegateModels(models: () => Models, validate?: NativeHost["validateSelection"]): ModelResolver {
  return { async choose(argument, base, thinking, signal) {
    signal.throwIfAborted();
    const runtime = models(), level = thinking ?? base.thinking ?? "off";
    let model = base.model;
    if (typeof argument === "string") {
      const text = argument.trim();
      if (!text || !text.isWellFormed() || /[\p{Cc}\p{Zl}\p{Zp}]/u.test(text) || Buffer.byteLength(text) > modelArgumentMax) {
        return { error: `The model must name an installed model, or use provider/modelId, in at most ${modelArgumentMax} bytes.` };
      }
      const found = await match(text, runtime, signal);
      if ("error" in found) return found;
      model = found.model;
    } else if (argument !== undefined) {
      // Do not feed a reference through the alias resolver. A gateway can
      // have a model ID equal to another provider's qualified model name.
      model = { provider: argument.provider, modelId: argument.modelId };
    }
    if (!model) return { error: "The parent has no available model selection." };
    const issue = selectionIssue(runtime, model, level);
    if (issue) return { error: issue };
    try { await validate?.(model, level); }
    catch {
      signal.throwIfAborted();
      return { error: selectionIssue(runtime, model, level) ??
        `The provider credentials for ${label(model, runtime)} are unavailable on the backend host. Check credentials there or choose another model.` };
    }
    signal.throwIfAborted();
    return { model: { provider: model.provider, modelId: model.modelId }, thinking: level };
  } };
}
