import { access } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";
import type { AuthContext, CredentialStore, ModelsStore } from "@earendil-works/pi-ai";
import { builtinModels } from "@earendil-works/pi-ai/providers/all";
import { keyringUnavailable } from "./credentials.js";
import { loadModelOverlays } from "./model-overlays.js";
import { usesOfficialOpenRouter, withOpenRouterCatalog } from "./openrouter-catalog.js";

function expandHome(path: string) {
  if (path === "~") return homedir();
  if (path.startsWith("~/")) return join(homedir(), path.slice(2));
  return path;
}

const ambientAuthContext: AuthContext = {
  env: async name => process.env[name],
  fileExists: path => access(expandHome(path)).then(() => true, () => false),
};

export async function createHushModels(credentials: CredentialStore, modelsPath?: string, openRouterStore?: ModelsStore,
    secretVars?: Set<string>) {
  let runtime: ReturnType<typeof builtinModels>;
  const resilientCredentials: CredentialStore = {
    read: async (id, options) => {
      try {
        return await credentials.read(id, options);
      } catch (error) {
        if (keyringUnavailable(error)) {
          const provider = runtime?.getProvider(id);
          if (provider?.auth.apiKey) {
            const signal = options?.signal ?? AbortSignal.timeout(2_000);
            const hasKey = provider.auth.apiKey.check
              ? await provider.auth.apiKey.check({ ctx: ambientAuthContext, signal }).catch(() => undefined)
              : await provider.auth.apiKey.resolve({ ctx: ambientAuthContext, signal }).catch(() => undefined);
            if (hasKey) return undefined;
          }
        }
        throw error;
      }
    },
    list: credentials.list.bind(credentials),
    modify: credentials.modify.bind(credentials),
    delete: credentials.delete.bind(credentials),
  };
  runtime = builtinModels({ credentials: resilientCredentials, modelsStore: openRouterStore });
  const builtin = openRouterStore && runtime.getProvider("openrouter");
  const catalog = builtin && withOpenRouterCatalog(builtin);
  if (catalog) runtime.setProvider(catalog.provider);
  if (modelsPath) await loadModelOverlays(runtime, modelsPath, secretVars);
  // Overlay validation precedes discovery, and a proxy gets only its original
  // catalog. Restore before resolving the default or resuming Durable work.
  if (catalog && openRouterStore && usesOfficialOpenRouter(runtime)) {
    const cached = await openRouterStore.read("openrouter");
    if (cached) catalog.restore(cached.models);
  }
  return runtime;
}
