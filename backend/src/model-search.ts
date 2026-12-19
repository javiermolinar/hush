import type { Models } from "@earendil-works/pi-ai";
import { getSupportedThinkingLevels } from "@earendil-works/pi-ai/models";
import { modelKey, publicCatalogText, type CatalogRow } from "../../server/src/model-catalog.js";
import { catalogAvailability } from "./model-catalog.js";

export const modelSearchName = "model_search";
// Each public field can occupy up to 1024 UTF-8 bytes. Five rows, each
// with three such fields, fit with metadata inside the 16 KiB tool result.
const limit = 5;
const matchKinds = ["exact", "suffix", "variant"] as const;
type SearchRow = CatalogRow & { match: typeof matchKinds[number] };

// Treat 5.5, 5-5 and 5_5 alike, but keep the version whole: a query for
// 5.5 must not match 5.50 or 5.5.1. A long numeric ID suffix (e.g. a
// release date after a dash) is not part of the version.
const words = (value: string) => (value.match(/\p{L}+|\p{N}+(?:\.\p{N}+|[-_]\p{N}{1,3}(?!\p{N}))*/gu) ?? [])
  .map(word => word.replace(/[-_]/g, "."));

function score(text: string, query: string, terms: string[]) {
  if (text === query) return 0;
  if (!terms.length) return 3;
  const tokens = words(text);
  const matchesAt = (start: number) => terms.every((term, i) => tokens[start + i] === term);
  if (matchesAt(tokens.length - terms.length)) return 1;
  return tokens.some((_, i) => matchesAt(i)) ? 2 : 3;
}

export async function searchModels(runtime: Models, query: string, provider: string | undefined, signal: AbortSignal) {
  signal.throwIfAborted();
  const literal = query.trim().toLowerCase(), slash = literal.indexOf("/");
  const prefix = slash > 0 ? literal.slice(0, slash) : undefined;
  const scope = provider?.trim().toLowerCase() ??
    (prefix && runtime.getProviders().some(p => p.id.toLowerCase() === prefix) ? prefix : undefined);
  const term = prefix !== undefined && scope === prefix ? literal.slice(slash + 1).trim() : literal;
  const terms = words(term);
  const seen = new Set<string>();
  const matches = runtime.getModels().flatMap(model => {
    const ref = { provider: model.provider, modelId: model.id };
    if (scope !== undefined && ref.provider.toLowerCase() !== scope) return [];
    const qualified = `${ref.provider}/${ref.modelId}`, key = modelKey(ref);
    if (seen.has(key) || !publicCatalogText(ref.provider) || !publicCatalogText(ref.modelId)) return [];
    seen.add(key);
    const label = publicCatalogText(model.name) ? model.name : model.id;
    const exactRef = qualified.toLowerCase() === literal;
    const rank = exactRef ? 0 : Math.min(score(model.id.toLowerCase(), term, terms), score(label.trim().toLowerCase(), term, terms));
    const match = matchKinds[rank];
    return match ? [{ ref, label, model, exactRef, rank, match }] : [];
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
