import { randomUUID } from "node:crypto";
import { appendFileSync, closeSync, fstatSync, lstatSync, realpathSync, renameSync, writeSync } from "node:fs";
import { chmod, realpath } from "node:fs/promises";
import { flushCompileCache } from "node:module";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { BACKGROUND_CONTEXT as context, type Context } from "@earendil-works/chord/context";
import { createModels, InMemoryCredentialStore, type Models } from "@earendil-works/pi-ai";
import { NOOP_TELEMETRY_CONTEXT, type TelemetryContext } from "@earendil-works/pi-telemetry";
import {
  AgentDoc, createRegistry, Harness, hook, LiveDoc, MemoryStorage, ROOT_CONVERSATION_ID, ToolTask, type AgentChange, type Conversation,
  type ConversationId, type Extension, type HarnessSettings,
} from "@earendil-works/pi-durable";
import { openNodeSqliteStorage } from "@earendil-works/pi-durable/storage/sqlite/node";
import { CodingTools } from "@earendil-works/pi-durable/tools";
import { createCoreServer, type NativeHost } from "../../server/src/index.js";
import { AcpAdmissionControl } from "../../server/src/acp.js";
import { PaneRoutes } from "../../server/src/pane-control.js";
import { WireError } from "../../server/src/wire.js";
import { subagentToolName } from "../../server/src/subagents.js";
import { runAuthCommand } from "./auth.js";
import { registerBundledOAuthFlows } from "./auth-providers.js";
import { credentialAdvice, hushCredentialStore } from "./credentials.js";
import { nativeModelCatalog, nativeSelectionValidator, requireInstalledSelection } from "./model-catalog.js";
import { delegateGit } from "./delegate-git.js";
import { ModelOverlayError } from "./model-overlays.js";
import { createHushModels } from "./models.js";
import { openRouterModelsStore, startOpenRouterRefresh } from "./openrouter-catalog.js";
import { IntroReports } from "./intro.js";
import { ThreadDirectory } from "./thread-directory.js";
import { generatePlanWorktreeName, threadTitleGenerator } from "./thread-title-model.js";
import { Scheduling } from "./scheduling.js";
import { CheckpointService } from "./checkpoints.js";
import { GitDiffService } from "./git-diff.js";
import { WorkspaceFiles, workspaceFileHelper } from "./workspace-files.js";
import { checkPlanContinue, planRunGuard, Plans } from "./plan.js";
import { retiredTasks } from "./retired-tasks.js";
import { planAuthor } from "./plan-author.js";
import { modelSearchName } from "./model-search.js";
import { modelToolOffer } from "./model-tools.js";
import { readMcpServers } from "./mcp-config.js";
import { workspaceMcp } from "./mcp.js";
import { isParentWriter } from "./subagent-writers.js";
import { ToolPolicy } from "./tool-policy.js";
import { PaneRouting } from "./pane-routing.js";
import { submitPaneAwareContinue } from "./pane-intent.js";
import { isPaneTool } from "./pane-contract.js";
import { paneTools } from "./pane-tools.js";
import { threadStart, threadStartName } from "./thread-start.js";
import { Subagents } from "./subagents.js";
import { LoadedContext } from "./loaded-context.js";
import { loadSkillTool, skillUnavailable, StandaloneSkills } from "./workspace-skills.js";
import { readStandaloneSettings, StandaloneSettingsHost, standaloneModelDefault, standaloneSettingsView } from "./standalone-settings.js";
import type { workspaceCodemode } from "./codemode.js";
import { existingDirectory, managedCheckouts, ThreadWorktrees } from "./worktrees.js";
import { runWorkspaceTrustCommand, workspaceDirectoryIdentity, WorkspaceTrust } from "./workspace-trust.js";
import { ImageFitter } from "./images.js";
import { WasmAssets } from "./wasm-assets.js";
import { BackendError, parseConfig, type BackendConfig } from "./config.js";
import { fauxModel, fauxTools, makeFaux } from "./faux.js";
import { checkStoreProfile, hushDefaultModel, initializeStore, privateDirectory, privateFile, ProfileWrites } from "./profile.js";
import { activeCutover, allowManagedOpen, managedRuntime, managedWriter, runStoreCommand } from "./cutover.js";
import { dataLock } from "./store-lock.js";
import { checkSupervisor, claimSupervisor } from "./supervisor.js";
import { StoreValidationError, verifyLegacyStore } from "./store-snapshot.js";
import { checkSocket } from "./store-socket.js";
import { LocalEnvironment, StandaloneResources, type Warn } from "./resources.js";
import { threadRead } from "./thread-read.js";
import { openMetricsStore, type MetricsStore } from "./metrics-store.js";
import { MetricsCollector } from "./metrics-telemetry.js";
import { MetricsQueryService } from "./metrics-query.js";
import { composeTelemetry, recordRequestRejected, type HushRejectionReason, type HushRequestRole } from "./telemetry.js";
import { startChannelRuntime, type ChannelAdapter, type ChannelRuntime } from "./channels/index.js";
import { customizeCodingTools } from "./coding-tools.js";
import { createIndexExtension } from "./tree-sitter-index.js";
import { compactionTelemetryHook, requestTelemetryHook } from "./request-telemetry.js";
import { toolTelemetryHook } from "./tool-telemetry.js";
import { permanentErrorGuard } from "./retry-guard.js";

const coding: Extension = customizeCodingTools(CodingTools);

// Freeze the standalone profile's existing policy. The Durable agent loop
// still owns retry, context trimming and compaction, not the model adapter.
const hushSettings: HarnessSettings = {
  compaction: { enabled: true, reserveTokens: 16384, keepRecentTokens: 20000 },
  retry: { enabled: true, maxRetries: Infinity, baseDelayMs: 2000, maxAgentDelayMs: 60000 },
  stream: { maxRetryDelayMs: 60000, transport: "auto" },
  steeringMode: "one-at-a-time", followUpMode: "one-at-a-time",
};

export async function loadModels(config: BackendConfig, getTelemetry?: () => TelemetryContext | undefined) {
  registerBundledOAuthFlows();
  await privateDirectory(config.agentDir, !config.ephemeral, config.ephemeral);
  const writes = new ProfileWrites();
  const credentials = config.faux ? new InMemoryCredentialStore() : (await hushCredentialStore(config.agentDir, {
    readOnly: config.ephemeral, writes,
  })).credentials;
  const openRouterStore = config.faux ? undefined : openRouterModelsStore(
    join(config.agentDir, "cache", "openrouter-models.json"), writes,
    { legacyPath: join(config.agentDir, "openrouter-models.json") },
  );
  const secretVars = new Set<string>();
  const runtime = await createHushModels(credentials, join(config.agentDir, "models.json"), openRouterStore, secretVars, getTelemetry);
  if (config.faux) runtime.setProvider(makeFaux(config.ephemeral));
  return { runtime, writes, secretVars };
}

export interface RunningBackend {
  harness: Harness;
  root: Conversation;
  server: ReturnType<typeof createCoreServer>;
  runtime: Models;
  metrics?: MetricsCollector;
  channels?: ChannelRuntime;
  readOnlyReason?: string;
  closed: Promise<void>;
  close(): Promise<void>;
}

export interface StartBackendOptions {
  readonly channelAdapters?: readonly ChannelAdapter[];
  readonly telemetry?: TelemetryContext;
}

export async function startBackend(config: BackendConfig, options?: StartBackendOptions): Promise<RunningBackend> {
  if (config.ephemeral ? config.dataDir !== undefined : config.socket !== join(config.dataDir ?? "", "hush.sock")) {
    throw new BackendError("configuration");
  }
  await privateDirectory(config.agentDir, !config.ephemeral, config.ephemeral);
  const directory = dirname(config.socket);
  let unlockRuntime: (() => void) | undefined, unlockManaged: (() => void) | undefined;
  let compatibleStore = false;
  const maxLogBytes = 1024 * 1024;
  const log = (message: string) => {
    if (config.dataDir && compatibleStore) {
      try {
        const logPath = join(config.dataDir, "hush.log");
        const uid = process.getuid?.();
        try {
          const info = lstatSync(logPath);
          if (!info.isFile() || info.nlink !== 1 || info.uid !== uid || (info.mode & 0o077) !== 0) return;
          if (info.size >= maxLogBytes) {
            const rotated = `${logPath}.1`;
            try {
              const old = lstatSync(rotated);
              if (!old.isFile() || old.nlink !== 1 || old.uid !== uid || (old.mode & 0o077) !== 0) return;
            } catch (err) {
              if ((err as NodeJS.ErrnoException).code !== "ENOENT") return;
            }
            renameSync(logPath, rotated);
          }
        } catch (err) {
          if ((err as NodeJS.ErrnoException).code !== "ENOENT") return;
        }
        appendFileSync(logPath, new Date().toISOString() + " " + message + "\n", { mode: 0o600 });
      } catch { /* logging is not a condition of scheduler progress */ }
    }
  };
  const warn: Warn = log;
  const registry = createRegistry();
  const startedAtMs = Date.now();
  let intro: IntroReports | undefined;
  let threadDirectory: ThreadDirectory | undefined;
  let images: ImageFitter | undefined;
  let wasm: WasmAssets | undefined;
  let workspaceFiles: WorkspaceFiles | undefined;
  let gitDiff: GitDiffService | undefined;
  let stopSubagentWatch: (() => void) | undefined;
  let stopGrantWatch: (() => void) | undefined;
  let metricsStore: MetricsStore | undefined;
  let metrics: MetricsCollector | undefined;
  let channels: ChannelRuntime | undefined;
  let mcp: ReturnType<typeof workspaceMcp> | undefined;
  let codemode: Awaited<ReturnType<typeof workspaceCodemode>> | undefined;
  let h: Harness | undefined, server: ReturnType<typeof createCoreServer> | undefined;
  let hushModels: Awaited<ReturnType<typeof loadModels>> | undefined;
  let stopModelRefresh: ReturnType<typeof startOpenRouterRefresh>;
  let timer: NodeJS.Timeout | undefined;
  let closing: Promise<void> | undefined;
  const stopped = Promise.withResolvers<void>();
  void stopped.promise.catch(() => {});
  const close = () => closing ??= (async () => {
    clearInterval(timer);
    warn("closing");
    const tasks = [
      () => stopModelRefresh?.(),
      () => intro?.close(),
      // Publish this boot's cache before the socket disappears so a CLI
      // restart can use it immediately. No-op when Node caching is disabled.
      () => flushCompileCache(),
      () => server?.close(),
      () => channels?.close(),
      () => images?.close(),
      () => stopGrantWatch?.(),
      () => gitDiff?.close(),
      () => workspaceFiles?.close(),
      () => threadDirectory?.close(),
      () => stopSubagentWatch?.(),
      () => h && metrics ? metrics.closeHarness(h) : h?.close(context),
      () => mcp?.close(),
      () => metrics?.close(),
      () => codemode?.sandbox.close(),
      () => wasm?.close(),
      () => hushModels?.writes.settle(),
      () => unlockRuntime?.(),
      () => unlockManaged?.(),
    ];
    let failed = false;
    for (const stop of tasks) {
      try { await stop(); } catch { failed = true; }
    }
    if (failed) {
      const error = new BackendError("shutdown_failed");
      stopped.reject(error);
      throw error;
    }
    stopped.resolve();
  })();
  try {
    const managed = config.dataDir ? await managedRuntime(config.agentDir, config.dataDir) : undefined;
    if (managed) unlockManaged = await managedWriter(managed);
    await checkSupervisor(managed?.agent, config.supervisor);
    const gate = managed && await activeCutover(managed);
    await privateDirectory(directory, !config.ephemeral && !gate);
    if (config.dataDir) unlockRuntime = await dataLock(config.dataDir);
    let localSettings = (config.dataDir || !config.faux && !config.model)
      ? await readStandaloneSettings(config.agentDir) : {};
    const allowLegacy = managed && !gate && localSettings.allowLegacyStore === true;
    const manifest = config.dataDir ? await checkStoreProfile(config.dataDir, allowLegacy ? "either" : undefined) : undefined;
    await allowManagedOpen(managed, gate, manifest, fileURLToPath(import.meta.url));
    if (config.dataDir) wasm = await WasmAssets.open(import.meta.url);
    if (manifest?.format !== 1) await checkSocket(config.socket, config.ephemeral ? "refuse" : "clean");
    compatibleStore = manifest?.format !== 1;
    const externalTelemetry = options?.telemetry ?? NOOP_TELEMETRY_CONTEXT;
    const secondaryTelemetryError = (label: string) => log(label);
    let telemetry: TelemetryContext = externalTelemetry !== NOOP_TELEMETRY_CONTEXT
      ? composeTelemetry(NOOP_TELEMETRY_CONTEXT, externalTelemetry, { onSecondaryError: secondaryTelemetryError })
      : NOOP_TELEMETRY_CONTEXT;
    let modelIssue: ModelOverlayError | undefined;
    const runtime = await loadModels(config, () => telemetry).then(models => (hushModels = models).runtime).catch(error => {
      if (!(error instanceof ModelOverlayError)) throw error;
      if (!manifest) {
        log(error.message); // bounded and redacted by the overlay loader
        throw error;
      }
      modelIssue = error;
      // A broken proxy override must never send work to a built-in endpoint,
      // including a submission or tool that Durable would otherwise recover.
      return createModels({ credentials: new InMemoryCredentialStore() });
    });
    const storeIdentity = manifest ? { storeId: manifest.storeId, generation: manifest.generation } :
      config.dataDir ? await initializeStore(config.dataDir) : { storeId: randomUUID(), generation: randomUUID() };
    const readOnlyReason = modelIssue?.message;
    const refuseWork = readOnlyReason ? () => {
      const error = new WireError("invalid_request");
      error.message = readOnlyReason;
      throw error;
    } : undefined;
    const trust = !config.ephemeral ? new WorkspaceTrust(config.agentDir) : undefined;
    const workspaceSkills = trust && config.dataDir && ["darwin", "linux"].includes(process.platform)
      ? new StandaloneSkills(() => h!, config.agentDir, trust) : undefined;
    const resources = new StandaloneResources(config.cwd, config.agentDir, workspaceSkills);
    const authorizeWork = trust && ((cwd: string | undefined, ctx: Context) =>
      trust.require(resources.directory(cwd), ctx.abortSignal));
    const modernStore = !!config.dataDir && !config.ephemeral && manifest?.format !== 1;
    const protectedDirs = modernStore ? await Promise.all([config.agentDir, config.dataDir!].map(dir => realpath(dir))) : [];
    // protectedDirs[1] is the data directory's real path.
    const policy = modernStore && trust ? new ToolPolicy(() => h!, trust, cwd => resources.directory(cwd), protectedDirs,
      managedCheckouts(protectedDirs[1]!)) : undefined;
    const paneRouting = policy && !modelIssue ? new PaneRouting(new PaneRoutes()) : undefined;
    const rawPrompt = resources.extension(() => h, !!trust);
    const prompt: Extension = {
      ...rawPrompt,
      hooks: [
        ...rawPrompt.hooks ?? [],
        requestTelemetryHook(() => h),
        compactionTelemetryHook(),
        toolTelemetryHook(),
        permanentErrorGuard(),
      ],
    };
    // Keep the prompt extension name so persisted threads get the same
    // request policy and the new loader without changing their selection.
    const withWorkspaceChanges: Extension = trust ? {
      ...prompt,
      ...(policy && workspaceSkills && { tools: [loadSkillTool(workspaceSkills, policy)] }),
      hooks: [
        // Offer tools before deriving client shell hints.
        ...(policy ? [modelToolOffer(() => h!, policy, paneRouting)] : []),
        ...prompt.hooks ?? [],
        hook(ToolTask, {
          // Observe even failed writes; they may have already changed files.
          afterTool: call => {
            if (!isParentWriter(call.name) && call.name !== "pane_open") return;
            // Tool results don't identify all destinations. Shell commands and
            // writes through aliases can change a different checkout.
            gitDiff?.invalidate();
            workspaceFiles?.invalidateSearch();
          },
        }),
      ],
    } : prompt;
    if (config.dataDir && localSettings.codemode === true) {
      codemode = (await import("./codemode.js")).workspaceCodemode(wasm, () => telemetry);
    }
    const indexTool = config.dataDir && (localSettings.indexTool === true || process.env.HUSH_INDEX_TOOL === "1")
      ? createIndexExtension(wasm) : undefined;
    const browser = trust && config.dataDir ? await workspaceFileHelper() : undefined;
    const protect = (ext: Extension) => policy?.protect(ext) ?? ext;
    const codingTools = protect(coding);
    const base = config.ephemeral ? [prompt] : [withWorkspaceChanges, codingTools];
    if (!config.ephemeral) {
      if (indexTool) base.push(protect(indexTool));
      if (codemode) base.push(protect(codemode.extension));
      if (config.faux) base.push(protect(fauxTools));
      if (policy && !config.faux && !modelIssue) {
        const servers = await readMcpServers(config.agentDir, {
          deniedEnv: hushModels?.secretVars,
          secretVars: hushModels?.secretVars,
        }).catch(() => { log("mcp_config_invalid"); return []; });
        if (servers.length) {
          mcp = workspaceMcp(servers, registry, policy);
          base.push(mcp.extension);
        }
      }
      if (policy) base.push(protect(planAuthor(cwd => resources.directory(cwd))));
      if (paneRouting && policy) base.push(paneTools(paneRouting, policy));
      if (policy && trust && !modelIssue) {
        base.push(threadStart({ harness: () => h!, policy, trust, defaults: (cwd, ctx) => defaults(cwd, ctx), requireModel: () => requireModel,
          models: () => runtime, validate: (ref, level) => validateSelection(ref, level), worktrees: () => worktrees, routing: paneRouting }));
        base.push(threadRead({ harness: () => h!, policy, trust }));
      }
    }
    // Read-only subagents get Git through their own extension; parents never offer it.
    const subagentGit = policy && trust && !config.faux && !modelIssue ? delegateGit(trust, policy) : undefined;
    const subagents = policy && trust && subagentGit
      ? new Subagents(() => h!, trust, policy, withWorkspaceChanges, codingTools, subagentGit,
        () => runtime, (model, level) => validateSubagentSelection(model, level)) : undefined;
    // The tool calls ToolPolicy directly so it can carry the authorized pin.
    if (subagents) base.push(subagents.extension);
    // Registered after subagents so pending workers merge before unreported
    // plan steps are checked on yield.
    if (policy) base.push(planRunGuard(() => h!));
    if (subagentGit) registry.install(subagentGit);
    const planAdmission = modernStore ? checkPlanContinue : undefined;
    const schedules = config.dataDir ? new Scheduling(() => h!, config.scheduleLateMs, authorizeWork) : undefined;
    const checkpoints = trust && config.dataDir ? new CheckpointService(() => h!, config.dataDir, trust) : undefined;
    for (const extension of base) registry.install(extension);
    if (modernStore) registry.install(retiredTasks);
    if (schedules) registry.install(schedules.extension);
    if (checkpoints) registry.install(checkpoints.extension);
    if (manifest?.format === 1) {
      if (!managed || !allowLegacy) throw new BackendError("store_profile");
      try { await verifyLegacyStore(managed.runtime, managed.control, registry.snapshot()); }
      catch { throw new BackendError("store_profile"); }
      await checkSocket(config.socket, "clean");
      compatibleStore = true;
    }
    if (readOnlyReason) log(readOnlyReason);
    const selection: AgentChange = { extensions: base, tools: config.ephemeral ? [] : null };
    const useStoredDefaults = !modelIssue && !config.faux && !config.model;
    const nativeSelection = () => useStoredDefaults ? standaloneModelDefault(localSettings, runtime) : undefined;
    const nativeDefault = () => config.faux ? fauxModel : config.model ?? nativeSelection()?.model ?? hushDefaultModel;
    if (useStoredDefaults) standaloneSettingsView(localSettings, runtime);
    const defaultModel = () => ({ model: nativeDefault(), thinkingLevel: nativeSelection()?.thinkingLevel ?? "off" as const });
    const defaults: NonNullable<NativeHost["defaults"]> = async cwd => ({
      ...selection, cwd: resources.directory(cwd), ...defaultModel(),
      compaction: config.faux ? { enabled: false } : hushSettings.compaction,
    });
    const makeRequireModel = (role: HushRequestRole): NativeHost["requireModel"] => refuseWork ? async model => {
      const knownProvider = model?.provider && runtime.getProvider(model.provider) ? model.provider : undefined;
      const installed = !!(model && runtime.getModel(model.provider, model.modelId));
      await recordRequestRejected(telemetry, {
        role,
        reason: "read_only",
        stage: "require_model",
        ...(knownProvider !== undefined ? { provider: knownProvider } : {}),
        ...(installed && model ? { model: model.modelId } : {}),
      });
      refuseWork();
    } : !config.faux ? async model => {
      // Pi AI reads and resolves auth at each provider request.
      let installed = false, diagnostic: string | undefined, authThrew = false;
      try {
        installed = !!(model && runtime.getModel(model.provider, model.modelId));
        if (installed && model && await runtime.checkAuth(model.provider, { signal: AbortSignal.timeout(5_000) })) return;
      } catch (error) {
        authThrew = true;
        // Only Hush's fixed diagnostic strings may cross the socket.
        diagnostic = credentialAdvice(error);
      }
      const reason: HushRejectionReason = !installed ? "missing_model" : authThrew ? "credential_error" : "missing_credentials";
      const knownProvider = model?.provider && runtime.getProvider(model.provider) ? model.provider : undefined;
      await recordRequestRejected(telemetry, {
        role,
        reason,
        stage: "require_model",
        ...(knownProvider !== undefined ? { provider: knownProvider } : {}),
        ...(installed && model ? { model: model.modelId } : {}),
      });
      const error = new WireError("invalid_request");
      error.message = diagnostic ?? (!installed ? "Selected model unavailable. Restore the model on the backend host or choose another with /model."
        : model?.provider === "openai-codex" ?
          "Selected model unavailable. Run 'hush auth status' or sign in with 'hush auth login' on the backend host, or choose another with /model." +
          (config.ephemeral ? " Private runs require a current credential and do not refresh OAuth." : "")
        : "Selected model unavailable. Configure provider credentials on the backend host or choose another with /model.");
      throw error;
    } : undefined;
    const requireModel = makeRequireModel("turn");
    const validateSelection = nativeSelectionValidator(runtime, requireModel, { telemetry: () => telemetry, role: "turn" });
    const validateSubagentSelection = nativeSelectionValidator(runtime, makeRequireModel("subagent"), { telemetry: () => telemetry, role: "subagent" });
    const admissionRole = async (
      tx: Parameters<NonNullable<NativeHost["checkAdmission"]>>[0],
      id: ConversationId,
      operation: Parameters<NonNullable<NativeHost["checkAdmission"]>>[2],
    ): Promise<HushRequestRole> => {
      if (operation === "compact") return "compaction";
      try {
        if ((await tx.conversation(id))?.owner) return "subagent";
      } catch { /* fall back to turn */ }
      return "turn";
    };
    const checkAdmission: NativeHost["checkAdmission"] = async (tx, id, operation) => {
      if (planAdmission) {
        try {
          await planAdmission(tx, id, operation);
        } catch (error) {
          await recordRequestRejected(telemetry, {
            role: await admissionRole(tx, id, operation),
            reason: "admission_blocked",
            stage: "admission",
            "conversation.id": id,
            operation,
          });
          throw error;
        }
      }
      if (config.faux || modelIssue) return;
      if (operation === "configure" || operation === "reset") return;
      const agent = await tx.doc(AgentDoc, id);
      const { model, thinkingLevel, modelTools } = agent;
      // Trim persisted MCP declarations before Durable estimates compaction.
      // After a provider rejection, let Retry proceed with just the loader.
      if (mcp && operation !== "compact" && !Array.isArray(modelTools) && modelTools?.add?.some(name => name.startsWith("mcp__"))) {
        mcp.select(agent, runtime, [], (await tx.doc(LiveDoc, id)).runFailure?.reason === "model_error");
      }
      // A cached selection can disappear while history and settings remain usable.
      // Guard the effective selection in the same commit, without resolving auth.
      if (model?.provider === "openrouter") {
        try {
          requireInstalledSelection(runtime, model, thinkingLevel ?? "off");
        } catch {
          requireInstalledSelection(runtime, model, thinkingLevel ?? "off", {
            telemetry,
            role: await admissionRole(tx, id, operation),
            stage: "admission",
            conversationId: id,
            operation,
          });
        }
      }
    };
    const acpAdmission = new AcpAdmissionControl();
    const guardedAdmission: NativeHost["checkAdmission"] = async (tx, id, operation) => {
      try {
        acpAdmission.check(id, operation);
      } catch (error) {
        await recordRequestRejected(telemetry, {
          role: await admissionRole(tx, id, operation),
          reason: "admission_blocked",
          stage: "admission",
          "conversation.id": id,
          operation,
        });
        throw error;
      }
      await checkAdmission(tx, id, operation);
    };
    const host: NativeHost = {
      defaults, requireModel, checkAdmission: guardedAdmission, validateSelection,
      submitContinue: policy ? submitPaneAwareContinue : undefined,
      privateConversation: policy && ((id, ctx) => h!.commit(async tx => {
        const child = await tx.conversation(id), owner = child?.owner;
        if (!child || !owner) return false;
        // A task kind alone does not make an owned conversation public.
        const task = await tx.task(owner.taskId);
        if (child.parent || !task || task.conversationId !== owner.conversationId || task.owner !== undefined) return true;
        return true;
      }, ctx)),
      async paneWorkspace(owner, cwd, ctx) {
        if (!cwd) throw new WireError("invalid_request");
        const { path: dir, device, inode, birth } = await workspaceDirectoryIdentity(resources.directory(cwd));
        return { dir, directory: { device: String(device), inode: String(inode), birth: String(birth) } };
      },
      async checkMutation(conv, ctx) {
        // Task-owned conversations, such as subagents, take no client mutations.
        if (modernStore && (await h!.commit(tx => tx.conversation(conv.id), ctx))?.owner) throw new WireError("not_found");
      },
      async prepare({ threadId, cwd, text, skillToken }, ctx) {
        // Native text, images, Continue and Retry share this admission path.
        refuseWork?.();
        await authorizeWork?.(cwd, ctx);
        if (!config.ephemeral && text?.startsWith("/skill:")) {
          if (!workspaceSkills || !threadId) throw skillUnavailable();
          const skill = await workspaceSkills.expand(threadId, cwd, text, skillToken, ctx.abortSignal);
          return { ...skill, agent: selection };
        }
        if (skillToken) throw skillUnavailable();
        return { text, agent: selection };
      },
    };
    const worktrees = config.dataDir && trust ? new ThreadWorktrees(config.dataDir, trust) : undefined;
    const metricsObserverTelemetry = externalTelemetry !== NOOP_TELEMETRY_CONTEXT
      ? composeTelemetry(NOOP_TELEMETRY_CONTEXT, externalTelemetry, { onSecondaryError: secondaryTelemetryError })
      : undefined;
    if (modernStore) {
      try {
        metricsStore = await openMetricsStore({
          dataDir: config.dataDir,
          ephemeral: config.ephemeral,
          storeId: storeIdentity.storeId,
        });
        if (metricsStore) {
          metrics = new MetricsCollector({
            store: metricsStore,
            defaultCwd: config.cwd,
            onError: label => log(label),
            telemetry: metricsObserverTelemetry,
          });
        }
      } catch {
        log("metrics_open_failed");
      }
    }
    telemetry = composeTelemetry(
      metrics?.telemetry ?? NOOP_TELEMETRY_CONTEXT,
      externalTelemetry,
      { onSecondaryError: secondaryTelemetryError },
    );
    const titleTelemetry = (hint?: { conversationId?: number; cwd?: string }) => composeTelemetry(
      metrics?.titleTelemetry(hint) ?? NOOP_TELEMETRY_CONTEXT,
      externalTelemetry,
      { onSecondaryError: secondaryTelemetryError },
    );
    const routerTelemetry = (hint?: { conversationId?: number; cwd?: string }) => composeTelemetry(
      metrics?.routerTelemetry(hint) ?? NOOP_TELEMETRY_CONTEXT,
      externalTelemetry,
      { onSecondaryError: secondaryTelemetryError },
    );
    const plans = modernStore && !modelIssue && trust && authorizeWork && worktrees
      ? new Plans(() => h!, () => store, cwd => resources.directory(cwd), { authorize: authorizeWork, requireModel, agent: selection, trust },
        { checkout: worktrees, defaults, validateSelection,
          name: (ref, title, steps, signal, cwd) => generatePlanWorktreeName(runtime, ref, title, steps, signal, titleTelemetry({ cwd: cwd ?? config.cwd })) }) : undefined;
    if (plans) registry.install(plans.extension);
    const store = config.dataDir ? await openNodeSqliteStorage(join(config.dataDir, "history.sqlite")) : new MemoryStorage();
    const settings = { ...hushSettings, extensions: base,
      ...(config.faux ? { retry: { enabled: false }, compaction: { enabled: false }, progress: { outputIntervalMs: 10 } } : {}),
    };
    const harness = h = await Harness.open(metrics?.retainHistory(store) ?? store, {
      models: runtime, registry, settings, readOnly: !!modelIssue,
      telemetry,
      env: async ({ cwd, conversationId, read }, ctx) => {
        const deniedEnv = hushModels?.secretVars;
        const assigned = await policy?.assignedEnvironment(conversationId, cwd, read, ctx);
        if (assigned !== undefined) return assigned ? new LocalEnvironment(assigned.root, assigned.cwd, deniedEnv) : undefined;
        const started = await policy?.threadStartEnvironment(conversationId, cwd, read, ctx);
        if (started !== undefined) return started ? new LocalEnvironment(started.root, started.cwd, deniedEnv) : undefined;
        const path = resources.directory(cwd);
        // Durable builds the env for every tool attempt, also after a wake or
        // recovery that skips beforeTool. Do not hand a tool an unchecked cwd.
        const authorized = authorizeWork ? await authorizeWork(cwd, ctx) : path;
        return new LocalEnvironment(authorized, path, deniedEnv);
      },
      onReport: () => warn("harness_report"),
    }, context);
    metrics?.attach(harness, store);
    const root = modelIssue ? await h.conversation(ROOT_CONVERSATION_ID, context)
      : await h.root(context, { agent: await defaults(config.cwd, context) });
    if (!root) throw modelIssue; // A store without a root has no history to serve.
    // A failed run's workers end with it; see Subagents.watchFailures.
    if (subagents && !modelIssue) stopSubagentWatch = subagents.watchFailures(telemetry);
    let connected = false;
    let quiescentSince: number | undefined;
    const check = () => {
      if (closing || !server) return;
      connected ||= server.connections > 0;
      if (config.ephemeral && connected && server.connections === 0) {
        void close().catch(() => {});
        return;
      }
      if (config.supervisor) return; // Only its login supervisor owns this lifetime.
      // The server reports every attach/detach. Only poll Durable while
      // disconnected: a live client already rules out idle shutdown.
      if (server.connections !== 0) {
        clearInterval(timer);
        timer = undefined;
        quiescentSince = undefined;
        return;
      }
      timer ??= setInterval(check, Math.min(250, Math.max(15, Math.ceil(config.idleMs / 4))));
      const wake = harness.wake();
      if (wake.active || wake.at !== undefined || channels?.active) {
        quiescentSince = undefined;
        return;
      }
      quiescentSince ??= performance.now();
      const grace = config.ephemeral ? 10_000 : config.idleMs;
      if (performance.now() - quiescentSince >= grace) void close().catch(() => {});
    };
    if (!config.ephemeral) {
      const tools = base.flatMap(ext => ext.tools ?? [])
        .filter(tool => tool.name !== subagentToolName && tool.name !== modelSearchName &&
          !isPaneTool(tool.name) && tool.name !== threadStartName && !tool.deferred && (tool.callers === undefined || tool.callers.includes("model")));
      intro = new IntroReports(harness, root, resources, runtime, startedAtMs, () => ({ ...defaultModel(), tools }),
        host.prepare!, host.requireModel, host.checkAdmission, host.submitContinue);
    }
    if (worktrees) {
      const title = !modelIssue && config.threadTitleModel
        ? threadTitleGenerator(runtime, config.threadTitleModel, meta => titleTelemetry({ conversationId: meta?.conversationId, cwd: meta?.cwd ?? config.cwd })) : undefined;
      threadDirectory = new ThreadDirectory(harness, config.cwd, defaults, worktrees, title, readOnlyReason);
      images = new ImageFitter(runtime, wasm);
    }
    const modelCatalog = modelIssue ? undefined : nativeModelCatalog(harness, runtime, nativeDefault);
    gitDiff = trust && checkpoints ? new GitDiffService(harness, trust, checkpoints) : undefined;
    workspaceFiles = trust && browser ? new WorkspaceFiles(harness, trust, browser) : undefined;
    if (gitDiff || workspaceFiles) stopGrantWatch = trust?.watchGrants(() => {
      gitDiff?.invalidate();
      workspaceFiles?.grantsChanged();
    });
    const loadedContext = trust && config.dataDir ? new LoadedContext(harness, resources, trust, () => telemetry) : undefined;
    const settingsHost = config.dataDir && useStoredDefaults
      ? new StandaloneSettingsHost(config.agentDir, runtime, localSettings, settings => { localSettings = settings; }) : undefined;
    const metricsQuery = metricsStore && metrics
      ? new MetricsQueryService({ store: metricsStore, defaultCwd: config.cwd, harness: () => h, flush: () => metrics!.flush({ strict: true }) })
      : undefined;
    server = createCoreServer(harness, { host, onConnections: check, readOnlyReason, capabilities: { intro, threadDirectory, images,
      schedules: modelIssue ? undefined : schedules, checkpoints: modelIssue ? undefined : checkpoints,
      plan: plans, subagents, metrics: metricsQuery,
      gitDiff, workspaceFiles, workspaceSkills, loadedContext, hushProfile: 1, nativeStop: modelIssue ? undefined : 1,
      workspaceWorkTrust: trust ? 1 : undefined, settings: settingsHost, clientEnvironment: 1, paneControl: paneRouting?.routes, modelCatalog, storeIdentity,
      acp: config.dataDir && trust && threadDirectory ? { admission: acpAdmission, directory: threadDirectory, identity: storeIdentity,
        canonicalDirectory: existingDirectory, onWarn: code => log(code) } : undefined,
      runtime: { stop: () => { void close().catch(() => {}); } } } });
    await server.listen(config.socket);
    await chmod(config.socket, 0o600);
    warn("listening");
    if (!modelIssue) harness.resume();
    if (modernStore && !config.faux && !modelIssue && trust) {
      channels = await startChannelRuntime({
        agentDir: config.agentDir,
        harness,
        storage: store,
        runtime,
        worktrees,
        images,
        host,
        trust,
        resolveDirectory: cwd => resources.directory(cwd),
        onWarn: label => log(label),
        adapters: options?.channelAdapters,
        telemetry: routerTelemetry({ cwd: config.cwd }),
      });
    }
    if (!closing && !config.ephemeral && !config.faux && !modelIssue) {
      stopModelRefresh = startOpenRouterRefresh(runtime, log);
    }
    if (config.supervisor && !config.faux && !modelIssue) {
      const { provider } = nativeDefault();
      // A once-per-boot diagnostic must not stop the scheduler. Never print provider data.
      void runtime.checkAuth(provider, { signal: AbortSignal.timeout(5_000) }).then(auth => {
        if (!auth) process.stderr.write("Hush service: provider sign-in needed. Run 'hush auth status' or choose another model.\n");
      }, error => process.stderr.write("Hush service: " + (credentialAdvice(error) ?? "Provider credentials unavailable; run 'hush auth status'.") + "\n"));
    }
    void harness.closed.then(() => { if (!closing) void close().catch(() => {}); });
    check();
    return { harness, root, server, runtime, metrics, channels, readOnlyReason, closed: stopped.promise, close };
  } catch (err) {
    await close().catch(() => {});
    throw err;
  }
}

const errorCode = (error: unknown) => error instanceof ModelOverlayError ? "models_configuration" : error instanceof BackendError ? error.code
  : "startup_failed";

async function main(entryUrl: string) {
  process.umask(0o077);
  const argv = process.argv.slice(2);
  if (argv[0] === "auth") {
    process.exitCode = await runAuthCommand(argv.slice(1));
    return;
  }
  if (argv[0] === "trust") {
    process.exitCode = await runWorkspaceTrustCommand(argv.slice(1));
    return;
  }
  if (argv[0] === "--hush-internal-service-claim") {
    if (argv.length !== 2) throw new BackendError("configuration");
    await claimSupervisor(argv[1]);
    return;
  }
  if (argv[0] === "store") {
    try { await runStoreCommand(argv.slice(1), fileURLToPath(entryUrl)); }
    catch (error) {
      const reason = error instanceof StoreValidationError ? error.message :
        error instanceof BackendError && (error.code === "data_locked" || error.code === "socket_unavailable") ?
          "The backend is not quiescent. Stop it and retry only after the writer exits." :
          "Store operation refused. Inspect the store; preserve its files and recover forward if the state is unknown.";
      process.stderr.write(`hush store: ${reason}\n`);
      process.exitCode = 1;
    }
    return;
  }
  const config = await parseConfig(argv).catch((error: unknown) => {
    throw error instanceof BackendError ? error : new BackendError("configuration");
  });
  let startupFd = config.startupFd;
  if (startupFd !== undefined) {
    try { if (!fstatSync(startupFd).isFIFO()) throw new Error("not a pipe"); }
    catch { throw new BackendError("configuration"); }
  }
  const notify = (record: { ready: true; socket: string } | { error: string }) => {
    if (startupFd === undefined) return;
    const fd = startupFd;
    startupFd = undefined;
    try { writeSync(fd, JSON.stringify(record) + "\n"); }
    catch { /* A detached backend can finish starting after its launcher exits. */ }
    finally { try { closeSync(fd); } catch { /* already closed */ } }
  };
  let app: RunningBackend | undefined;
  const terminate = () => { void app?.close().catch(() => {}); };
  const parentGone = () => {
    // Only the tool-free MemoryStorage host can be bound to this lifetime.
    // Losing the parent is final, including before the first connection and
    // if a provider or credential cleanup doesn't stop promptly.
    if (!app) process.exit(0);
    setTimeout(() => process.exit(0), 1_000).unref();
    terminate();
  };
  if (config.parentStdin) {
    process.stdin.once("end", parentGone);
    process.stdin.once("error", parentGone);
    process.stdin.resume();
  }
  try {
    app = await startBackend(config);
    // Keep the handlers installed while closing. The legacy file-lock
    // library also listens for signals and re-raises an unhandled signal.
    process.on("SIGTERM", terminate);
    process.on("SIGINT", terminate);
    const ready = { ready: true as const, socket: config.socket };
    if (config.startupFd !== undefined) notify(ready);
    else {
      if (app.readOnlyReason) process.stderr.write(`hush-backend: ${app.readOnlyReason} History is read-only.\n`);
      process.stdout.write(JSON.stringify(ready) + "\n");
    }
    await app.closed;
  } catch (error) {
    notify({ error: errorCode(error) });
    throw error;
  } finally {
    process.off("SIGTERM", terminate);
    process.off("SIGINT", terminate);
    if (config.parentStdin) {
      process.stdin.off("end", parentGone);
      process.stdin.off("error", parentGone);
      process.stdin.pause();
    }
  }
}

function invokedDirectly(url: string) {
  try { return process.argv[1] && realpathSync(process.argv[1]) === fileURLToPath(url); }
  catch { return false; }
}

export async function runIfMain(url: string) {
  if (!invokedDirectly(url)) return;
  await main(url).catch(error => {
    const code = errorCode(error);
    const supervised = process.argv.includes("--supervisor");
    const serviceClaim = process.argv[2] === "--hush-internal-service-claim";
    const advice = code === "service_owned" ? "The login supervisor owns this backend. Check 'hush service status' or 'hush service resume'."
      : code === "wasm_pack" ? "Backend .wasm-pack is missing or invalid. Rebuild or reinstall the paired backend files."
      : supervised && code === "store_cutover" ? "The store is fenced. Run 'hush store inspect' before restarting the service."
      : (supervised || serviceClaim) && code === "data_locked" ? "Another backend or store operation owns this profile. Wait until it stops."
      : error instanceof ModelOverlayError ? error.message : credentialAdvice(error);
    process.stderr.write("hush-backend: " + (advice ?? code) + "\n");
    // The launcher maps known startup/hold failures to a non-restarting exit.
    process.exitCode = supervised &&
      ["service_owned", "data_locked", "store_profile", "store_cutover", "configuration", "socket_directory", "socket_unavailable",
        "models_configuration", "wasm_pack"].includes(code) ? 78 : 1;
  });
}
