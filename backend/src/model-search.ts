import type { Models } from "@earendil-works/pi-ai";
import { getSupportedThinkingLevels } from "@earendil-works/pi-ai/models";
import { modelKey, publicCatalogText, type CatalogRow } from "../../server/src/model-catalog.js";
import { catalogAvailability } from "./model-catalog.js";

export const modelSearchName = "model_search";
// Each public field can occupy up to 1024 UTF-8 bytes. Five rows, each
// with three such fields, fit with metadata inside the 16 KiB tool result.
const limit = 5;
export type ModelMatchKind = "exact" | "suffix" | "variant";
export type ModelMatch = { rank: number; kind: ModelMatchKind; extra: number };
type SearchRow = CatalogRow & { match: ModelMatchKind };

// Treat 5.5, 5-5 and 5_5 alike, but keep the version whole: a query for
// 5.5 must not match 5.50 or 5.5.1. A long numeric ID suffix (e.g. a
// release date after a dash) is not part of the version.
export const modelWords = (value: string) =>
  (value.match(/\p{L}+|\p{N}+(?:\.\p{N}+|[-_]\p{N}{1,3}(?!\p{N}))*/gu) ?? [])
    .map(word => word.replace(/[-_]/g, "."));

function containsAllTerms(tokens: readonly string[], terms: readonly string[]) {
  if (terms.length > tokens.length) return false;
  const counts = new Map<string, number>();
  for (const token of tokens) counts.set(token, (counts.get(token) ?? 0) + 1);
  for (const term of terms) {
    const remaining = counts.get(term) ?? 0;
    if (remaining <= 0) return false;
    counts.set(term, remaining - 1);
  }
  return true;
}

function scoreText(text: string, query: string, terms: readonly string[]): ModelMatch | undefined {
  if (text === query) return { rank: 0, kind: "exact", extra: 0 };
  if (!terms.length) return undefined;
  const tokens = modelWords(text);
  if (tokens.length < terms.length) return undefined;
  const extra = tokens.length - terms.length;
  const matchesAt = (start: number) =>
    start >= 0 && start + terms.length <= tokens.length && terms.every((term, i) => tokens[start + i] === term);
  if (matchesAt(extra)) return { rank: 1, kind: "suffix", extra };
  if (containsAllTerms(tokens.slice(extra), terms)) return { rank: 2, kind: "suffix", extra };
  if (tokens.some((_, i) => matchesAt(i))) return { rank: 3, kind: "variant", extra };
  if (containsAllTerms(tokens, terms)) return { rank: 4, kind: "variant", extra };
  return undefined;
}

export function bestModelMatch(id: string, name: string | undefined, query: string, terms: readonly string[]): ModelMatch | undefined {
  const byId = scoreText(id.toLowerCase(), query, terms);
  const byName = name ? scoreText(name.trim().toLowerCase(), query, terms) : undefined;
  if (!byId) return byName;
  if (!byName) return byId;
  return byId.rank < byName.rank || byId.rank === byName.rank && byId.extra <= byName.extra ? byId : byName;
}

export async function searchModels(runtime: Models, query: string, provider: string | undefined, signal: AbortSignal) {
  signal.throwIfAborted();
  const literal = query.trim().toLowerCase(), slash = literal.indexOf("/");
  const prefix = slash > 0 ? literal.slice(0, slash) : undefined;
  const scope = provider?.trim().toLowerCase() ??
    (prefix && runtime.getProviders().some(p => p.id.toLowerCase() === prefix) ? prefix : undefined);
  const term = prefix !== undefined && scope === prefix ? literal.slice(slash + 1).trim() : literal;
  const terms = modelWords(term);
  const seen = new Set<string>();
  const matches = runtime.getModels().flatMap(model => {
    const ref = { provider: model.provider, modelId: model.id };
    if (scope !== undefined && ref.provider.toLowerCase() !== scope) return [];
    const qualified = `${ref.provider}/${ref.modelId}`, key = modelKey(ref);
    if (seen.has(key) || !publicCatalogText(ref.provider) || !publicCatalogText(ref.modelId)) return [];
    seen.add(key);
    const label = publicCatalogText(model.name) ? model.name : model.id;
    const exactRef = qualified.toLowerCase() === literal;
    const matched = exactRef ? { rank: 0, kind: "exact" as const, extra: 0 } : bestModelMatch(model.id, label, term, terms);
    return matched ? [{ ref, label, model, exactRef, rank: matched.rank, match: matched.kind }] : [];
  });
  // An exact qualified ID is a specific selection, not a request for
  // alternatives, even if its provider has no credentials.
  const exact = matches.filter(match => match.exactRef);
  const availability = catalogAvailability(runtime, signal);
  const rows = await Promise.all((exact.length ? exact : matches).map(async ({ ref, label, model, rank, match }) => {
    const reason = await availability(ref.provider);
    return { rank, row: { ...ref, label, match, available: reason === null, reason,
      thinkingLevels: getSupportedThinkingLevels(model) } satisfies SearchRow };
  }));
  signal.throwIfAborted();
  rows.sort((a, b) => Number(b.row.available) - Number(a.row.available) || a.rank - b.rank);
  // Make credential uncertainty and further available choices visible even
  // when those rows fall outside the shortlist.
  return { models: rows.slice(0, limit).map(({ row }) => row), truncated: rows.length > limit,
    availableCount: rows.filter(({ row }) => row.available).length,
    uncheckedCount: rows.filter(({ row }) => row.reason === "availability_unknown").length };
}
