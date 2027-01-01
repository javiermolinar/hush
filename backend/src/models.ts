import { access } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";
import type { AuthContext, CredentialStore, ModelsStore } from "@earendil-works/pi-ai";
import { builtinModels } from "@earendil-works/pi-ai/providers/all";
import { type TelemetryContext } from "@earendil-works/pi-telemetry";
import { keyringUnavailable } from "./credentials.js";
import { loadModelOverlays } from "./model-overlays.js";
import { usesOfficialOpenRouter, withOpenRouterCatalog } from "./openrouter-catalog.js";
import { isObservingTelemetry, startHushSpan } from "./telemetry.js";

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
    secretVars?: Set<string>, getTelemetry?: () => TelemetryContext | undefined) {
  let runtime: ReturnType<typeof builtinModels>;
  const resilientCredentials: CredentialStore = {
    read: async (id, options) => {
      const telemetry = getTelemetry?.();
      if (!isObservingTelemetry(telemetry)) {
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
      }
      return startHushSpan(telemetry, "hush.credentials.read", { provider: id }, async (ctx) => {
        try {
          const credential = await credentials.read(id, options);
          if (credential) {
            ctx.telemetry.setAttributes({
              outcome: "found",
              keyring_fallback: "none",
              credential_type: credential.type,
            });
          } else {
            ctx.telemetry.setAttributes({
              outcome: "missing",
              keyring_fallback: "none",
            });
          }
          return credential;
        } catch (error) {
          if (keyringUnavailable(error)) {
            const provider = runtime?.getProvider(id);
            if (provider?.auth.apiKey) {
              const signal = options?.signal ?? AbortSignal.timeout(2_000);
              const hasKey = provider.auth.apiKey.check
                ? await provider.auth.apiKey.check({ ctx: ambientAuthContext, signal }).catch(() => undefined)
                : await provider.auth.apiKey.resolve({ ctx: ambientAuthContext, signal }).catch(() => undefined);
              if (hasKey) {
                ctx.telemetry.setAttributes({
                  outcome: "fallback_ambient",
                  keyring_fallback: "ambient_api_key",
                });
                return undefined;
              }
            }
            ctx.telemetry.setAttributes({
              outcome: "keyring_unavailable",
              keyring_fallback: "unavailable",
            });
            ctx.telemetry.setStatus({
              status: "error",
              error: { name: "CredentialError", message: "keyring_unavailable" },
            });
            throw error;
          }
          ctx.telemetry.setAttributes({
            outcome: "error",
            keyring_fallback: "none",
          });
          ctx.telemetry.setStatus({
            status: "error",
            error: { name: "CredentialError", message: "credential_read_error" },
          });
          throw error;
        }
      });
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
