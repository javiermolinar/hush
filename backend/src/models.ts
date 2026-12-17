import type { CredentialStore, ModelsStore } from "@earendil-works/pi-ai";
import { builtinModels } from "@earendil-works/pi-ai/providers/all";
import { loadModelOverlays } from "./model-overlays.js";
import { usesOfficialOpenRouter, withOpenRouterCatalog } from "./openrouter-catalog.js";

export async function createHushModels(credentials: CredentialStore, modelsPath?: string, openRouterStore?: ModelsStore) {
  const runtime = builtinModels({ credentials, modelsStore: openRouterStore });
  const builtin = openRouterStore && runtime.getProvider("openrouter");
  const catalog = builtin && withOpenRouterCatalog(builtin);
  if (catalog) runtime.setProvider(catalog.provider);
  if (modelsPath) await loadModelOverlays(runtime, modelsPath);
  // Overlay validation precedes discovery, and a proxy gets only its original
  // catalog. Restore before resolving the default or resuming Durable work.
  if (catalog && openRouterStore && usesOfficialOpenRouter(runtime)) {
    const cached = await openRouterStore.read("openrouter");
    if (cached) catalog.restore(cached.models);
  }
  return runtime;
}
