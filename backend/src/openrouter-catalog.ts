import { rm } from "node:fs/promises";
import { dirname } from "node:path";
import { formatUserAgent, getModelType, type Api, type Model, type Models, type ModelsStore,
  type Provider, type RefreshModelsContext } from "@earendil-works/pi-ai";
import { CompatSchemasByApi, ProviderCompatSchema } from "@earendil-works/pi-ai/providers/compat-schema";
import { ModelCostSchema, ModelInputLimitsSchema, ModelInputModalitySchema, ModelPromptCacheSchema,
  ThinkingLevelMapSchema } from "@earendil-works/pi-ai/providers/model-schema";
import { arr, bool, compile, int, obj, oneOf, opt, str } from "@earendil-works/pi-schema";
import { publicCatalogText } from "../../server/src/model-catalog.js";
import { object, parseRecord } from "../../server/src/wire.js";
import { readProfileText } from "./profile-json.js";
import { privateDirectory, type ProfileWrites } from "./profile.js";
import { replaceStoreJSON } from "./store-files.js";
import { lockFile } from "./store-lock.js";

const providerId = "openrouter";
const openRouterURL = "https://openrouter.ai/api";
const catalogURL = "https://pi.dev/api/models/providers/openrouter?types=chat";
const accountURL = `${openRouterURL}/v1/models/user`;
const sizeLimit = 4 * 1024 * 1024;
const modelLimit = 2048;
const interval = 4 * 60 * 60_000;
const retryDelay = 5 * 60_000;

const official = (url?: string) => url?.replace(/\/+$/, "") === `${openRouterURL}/v1`;
export const usesOfficialOpenRouter = (runtime: Models) => official(runtime.getProvider(providerId)?.baseUrl);

const tokenLimit = int({ minimum: 1, maximum: Number.MAX_SAFE_INTEGER });
const schema = obj({
  id: str({ minLength: 1, maxLength: 512 }), name: str({ minLength: 1, maxLength: 512 }),
  api: oneOf(["openai-completions", "anthropic-messages"]), reasoning: bool(),
  input: arr(ModelInputModalitySchema, { minItems: 1, maxItems: 2 }),
  contextWindow: tokenLimit, maxTokens: tokenLimit, cost: ModelCostSchema,
  inputLimits: opt(ModelInputLimitsSchema), thinkingLevelMap: opt(ThinkingLevelMapSchema),
  promptCache: opt(ModelPromptCacheSchema), compat: opt(ProviderCompatSchema),
});
let validator: ReturnType<typeof compile<typeof schema>> | undefined;

const routingFields = new Set(["openRouterRouting", "vercelGatewayRouting", "allowedFallbackModels"]);
function compatibility(api: "openai-completions" | "anthropic-messages", value: unknown) {
  if (!object(value)) return value;
  const supported = CompatSchemasByApi[api].properties as object;
  return Object.fromEntries(Object.entries(value).filter(([key]) => Object.hasOwn(supported, key) && !routingFields.has(key)));
}

function catalogModels(value: unknown): Model<Api>[] {
  if (!Array.isArray(value) || value.length > modelLimit) throw new Error("OpenRouter catalog shape");
  const models = new Map<string, Model<Api>>();
  for (const raw of value) {
    if (!object(raw) || raw.provider !== providerId || raw.type !== undefined && raw.type !== "chat") continue;
    const { id, name, api, reasoning, input, contextWindow, maxTokens, cost, inputLimits, thinkingLevelMap, promptCache, compat } = raw;
    if (!publicCatalogText(id) || !publicCatalogText(name) || api !== "openai-completions" && api !== "anthropic-messages") continue;
    const model = (validator ??= compile(schema)).validate({ id, name, api, reasoning, input, contextWindow, maxTokens, cost,
      ...(inputLimits !== undefined && { inputLimits }), ...(thinkingLevelMap !== undefined && { thinkingLevelMap }),
      ...(promptCache !== undefined && { promptCache }), ...(compat !== undefined && { compat: compatibility(api, compat) }),
    });
    if (!model.ok) continue;
    if (models.has(id)) throw new Error("Duplicate OpenRouter model");
    // Only local configuration may supply endpoints, headers or routing policy.
    models.set(id, { ...model.value, provider: providerId,
      baseUrl: api === "anthropic-messages" ? openRouterURL : `${openRouterURL}/v1`,
    });
  }
  return [...models.values()];
}

export function openRouterModelsStore(path: string, writes?: ProfileWrites,
    options?: { legacyPath?: string }): ModelsStore {
  const legacyPath = options?.legacyPath && options.legacyPath !== path ? options.legacyPath : undefined;
  const readFile = async (candidate: string, checkDir: boolean) => {
    try {
      if (checkDir) await privateDirectory(dirname(candidate), false, true);
      const content = await readProfileText(candidate, sizeLimit);
      const value = content === undefined ? undefined : parseRecord(Buffer.from(content));
      if (object(value) && value.format === 1) return { models: catalogModels(value.models) };
    } catch { /* A missing or invalid cache is not invalid user configuration. */ }
  };
  const read = async (id: string) => {
    if (id !== providerId) return;
    const current = await readFile(path, true);
    if (current || !legacyPath) return current;
    return readFile(legacyPath, false);
  };
  const mutate = (id: string, signal: AbortSignal | undefined, fn: () => Promise<void>) => {
    if (id !== providerId) return Promise.resolve();
    const work = (async () => {
      signal?.throwIfAborted();
      await privateDirectory(dirname(path), true);
      const unlock = await lockFile(`${path}.lock.sqlite`, { attempts: 24, signal });
      try { signal?.throwIfAborted(); await fn(); }
      finally { unlock(); }
    })();
    return writes?.track(work) ?? work;
  };
  return {
    read,
    write: (id, { models }, options) => mutate(id, options?.signal, async () => {
      // Backends with different runtimes can share an agent profile. Merge
      // additions under the lock so neither can overwrite the other's cache.
      const current = new Map((await read(id))?.models.map(model => [model.id, model]));
      for (const model of catalogModels(models)) if (!current.has(model.id)) current.set(model.id, model);
      const value = { format: 1, models: [...current.values()] };
      if (current.size > modelLimit || Buffer.byteLength(JSON.stringify(value)) + 1 > sizeLimit) throw new Error("OpenRouter catalog size");
      await replaceStoreJSON(path, value, async () => options?.signal?.throwIfAborted());
      if (legacyPath) await rm(legacyPath, { force: true }).catch(() => {});
    }),
    delete: (id, options) => mutate(id, options?.signal, async () => {
      await rm(path, { force: true });
      if (legacyPath) await rm(legacyPath, { force: true }).catch(() => {});
    }),
  };
}

async function fetchJSON(url: string, signal: AbortSignal, headers: Record<string, string>) {
  const response = await fetch(url, { signal, redirect: "error", headers: { accept: "application/json", ...headers } });
  if (!response.ok || !response.body || Number(response.headers.get("content-length")) > sizeLimit) {
    await response.body?.cancel();
    throw new Error("OpenRouter catalog fetch");
  }
  const reader = response.body.getReader(), chunks: Uint8Array[] = [];
  let size = 0;
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) break;
      size += value.byteLength;
      if (size > sizeLimit) throw new Error("OpenRouter catalog size");
      chunks.push(value);
    }
  } finally {
    await reader.cancel().catch(() => {});
    reader.releaseLock();
  }
  signal.throwIfAborted();
  return parseRecord(Buffer.concat(chunks, size));
}

async function accountModels(key: string, signal: AbortSignal) {
  const value = await fetchJSON(accountURL, signal, { authorization: `Bearer ${key}` });
  if (!object(value) || !Array.isArray(value.data) || value.data.length > modelLimit) throw new Error("OpenRouter account catalog shape");
  return new Set(value.data.flatMap(row => object(row) && publicCatalogText(row.id) ? [row.id] : []));
}

export function withOpenRouterCatalog(builtin: Provider) {
  const bundled = [...builtin.getModels()];
  const other = (builtin.getAllModels?.() ?? []).filter(model => getModelType(model) !== "chat");
  const bundledIds = new Set(bundled.map(model => model.id));
  let discovered = new Map<string, Model<Api>>();
  const getModels = () => [...bundled, ...discovered.values()];
  const additions = (models: readonly Model<Api>[]) => {
    const next = new Map(discovered);
    for (const model of models) {
      if (next.size === modelLimit) break;
      if (!bundledIds.has(model.id) && !next.has(model.id)) next.set(model.id, model);
    }
    return next;
  };
  const restore = (models: unknown) => { discovered = additions(catalogModels(models)); };
  const provider: Provider = {
    ...builtin, getModels, getAllModels: () => [...getModels(), ...other],
    async refreshModels(context: RefreshModelsContext) {
      // Do not probe a configured proxy, or send its key to a public endpoint.
      if (!official(context.baseUrl)) return;
      const { signal, stored, credential } = context;
      if (!context.allowNetwork) {
        if (stored) await context.publish({ update: () => restore(stored.models) });
        return;
      }
      const key = credential?.type === "oauth" ? credential.access : credential?.key;
      if (!key) return;
      // Pi AI's compatibility version selects a consumable public shard.
      // Never send the credential to Pi, or cache account-specific metadata.
      const remote = catalogModels(await fetchJSON(catalogURL, signal, { "user-agent": formatUserAgent() }))
        .filter(model => !bundledIds.has(model.id) && !discovered.has(model.id));
      if (!remote.length) return;
      const allowed = await accountModels(key, signal);
      const next = additions(remote.filter(model => allowed.has(model.id)));
      if (next.size === discovered.size) return;
      // Discovery is additive. A failed refresh or a changed account must not
      // remove a model already saved as the Hush default or on a thread.
      await context.publish({ persist: { models: [...next.values()] }, update: () => { discovered = next; } });
    },
  };
  return { provider, restore };
}

export function startOpenRouterRefresh(runtime: Models, warn: (label: string) => void) {
  if (process.env.HUSH_MODEL_CATALOG_OFFLINE === "1" || !usesOfficialOpenRouter(runtime)) return;
  const stop = new AbortController();
  let pending: Promise<void> | undefined, timer: NodeJS.Timeout | undefined;
  const refresh = () => {
    if (stop.signal.aborted) return;
    pending = (async () => {
      let failed: boolean;
      try {
        const result = await runtime.refresh({ providers: [providerId], allowNetwork: true,
          signal: AbortSignal.any([stop.signal, AbortSignal.timeout(6_000)]),
        });
        failed = result.aborted || result.errors.size > 0;
      } catch { failed = true; }
      if (stop.signal.aborted) return;
      if (failed) warn("openrouter_catalog_refresh_failed");
      timer = setTimeout(refresh, failed ? retryDelay : interval).unref();
    })();
  };
  refresh();
  return async () => {
    clearTimeout(timer);
    stop.abort();
    await pending;
  };
}
