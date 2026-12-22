import providers from "../../app/internal/authproviders/providers.json" with { type: "json" };

// Shared with the Go TUI and keyring helper. These flows must work with the
// bundled Pi AI version, without models.json overlays.
export const defaultAuthProvider = "openai-codex";
export type AuthProvider = (typeof providers)[number];
export const authProviders: readonly AuthProvider[] = providers;
export const authProvider = (id: string) => authProviders.find(p => p.id === id);

// Pi's literal dynamic imports keep every flow in the standalone bundle
// without initializing callback servers and provider code on every start.
export { registerLazyOAuthFlows as registerBundledOAuthFlows } from "@earendil-works/pi-ai/lazy-oauth";
