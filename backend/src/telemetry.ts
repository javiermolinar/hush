import {
  BACKGROUND_CONTEXT,
  traceIn,
  withTelemetry,
  type Context,
} from "@earendil-works/chord/context";
import {
  createTypedSpanStarter,
  defineTelemetrySchema,
  NOOP_TELEMETRY_CONTEXT,
  type ExactTelemetryAttributes,
  type HistogramOptions,
  type InstrumentOptions,
  type SchemaTelemetrySpan,
  type SpanAttributes,
  type SpanLink,
  type SpanOptions,
  type SpanStatus,
  type TelemetryCarrier,
  type TelemetryContext,
  type TelemetryMetrics,
  type TelemetryPropagation,
  type TelemetrySchemaSpanName,
  type TelemetrySchemaSpanStartAttributes,
  type TelemetrySpan,
  type TypedSpanStarter,
} from "@earendil-works/pi-telemetry";

export const HUSH_THINKING_LEVELS = ["off", "minimal", "low", "medium", "high", "xhigh", "max", "invalid"] as const;
export type HushThinkingLevel = (typeof HUSH_THINKING_LEVELS)[number];
const validThinkingLevels: ReadonlySet<string> = new Set(HUSH_THINKING_LEVELS.slice(0, -1));
export const normalizeThinkingLevel = (level: string | undefined): HushThinkingLevel | undefined =>
  !level ? undefined : validThinkingLevels.has(level) ? (level as HushThinkingLevel) : "invalid";

export const HUSH_TOOL_PROFILES = ["default", "read-only", "subagent-write", "worker", "disabled"] as const;
export type HushToolProfile = (typeof HUSH_TOOL_PROFILES)[number];

export const HUSH_TOOL_POLICY_REASONS = [
  "allowed", "profile_denied", "workspace_untrusted", "workspace_changed",
  "writer_busy", "mcp_stale", "path_denied", "post_check_denied",
] as const;
export type HushToolPolicyReason = (typeof HUSH_TOOL_POLICY_REASONS)[number];

export const HUSH_TOOL_DIAGNOSTIC_CODES = [
  "tool_unavailable", "invalid_arguments", "blocked", "interrupted", "restart_limit", "aborted", "abandoned",
] as const;
export type HushToolDiagnosticCode = (typeof HUSH_TOOL_DIAGNOSTIC_CODES)[number];

export const HUSH_CODEMODE_DENIAL_REASONS = [
  "script_too_large", "worker_limit", "call_not_allowed", "call_limit", "args_too_large",
] as const;
export type HushCodemodeDenialReason = (typeof HUSH_CODEMODE_DENIAL_REASONS)[number];

export const HUSH_SHELL_EXEC_OUTCOMES = ["exit", "aborted", "timeout", "shell_unavailable", "spawn_error", "callback_error", "unknown"] as const;
export type HushShellExecOutcome = (typeof HUSH_SHELL_EXEC_OUTCOMES)[number];

export const HUSH_BASH_TERMINATION_SOURCES = ["exit", "exit_124", "harness_timeout", "aborted"] as const;
export type HushBashTerminationSource = (typeof HUSH_BASH_TERMINATION_SOURCES)[number];

export const HUSH_EDIT_OUTCOMES = ["changed", "no_op", "error"] as const;
export type HushEditOutcome = (typeof HUSH_EDIT_OUTCOMES)[number];

export const HUSH_SUBAGENT_REJECTION_REASONS = ["start_limit", "workspace", "model", "invalid_input", "parent_turn"] as const;
export type HushSubagentRejectionReason = (typeof HUSH_SUBAGENT_REJECTION_REASONS)[number];

export const HUSH_SUBAGENT_REJECTION_STAGES = ["tool", "open", "submit"] as const;
export type HushSubagentRejectionStage = (typeof HUSH_SUBAGENT_REJECTION_STAGES)[number];

export const HUSH_CREDENTIAL_READ_OUTCOMES = ["found", "missing", "fallback_ambient", "keyring_unavailable", "error"] as const;
export type HushCredentialReadOutcome = (typeof HUSH_CREDENTIAL_READ_OUTCOMES)[number];

export const HUSH_KEYRING_FALLBACK_CATEGORIES = ["none", "ambient_api_key", "unavailable"] as const;
export type HushKeyringFallbackCategory = (typeof HUSH_KEYRING_FALLBACK_CATEGORIES)[number];

export const HUSH_LOADED_CONTEXT_OUTCOMES = ["ok", "limit", "not_found", "aborted", "error"] as const;
export type HushLoadedContextOutcome = (typeof HUSH_LOADED_CONTEXT_OUTCOMES)[number];

export const HUSH_REQUEST_ROLES = ["turn", "subagent", "compaction", "title", "worktree_name", "router"] as const;
export type HushRequestRole = (typeof HUSH_REQUEST_ROLES)[number];

export const HUSH_REJECTION_REASONS = [
  "unsupported_thinking_level", "missing_model", "missing_credentials",
  "credential_error", "read_only", "admission_blocked",
] as const;
export type HushRejectionReason = (typeof HUSH_REJECTION_REASONS)[number];

export const HUSH_REJECTION_STAGES = ["selection", "require_model", "admission"] as const;
export type HushRejectionStage = (typeof HUSH_REJECTION_STAGES)[number];

export const HUSH_RESPONSE_CLASSIFICATIONS = [
  "tool_use", "answer", "aborted", "deferred", "context_overflow",
  "permanent_error", "retryable_error", "fatal_error",
] as const;
export type HushResponseClassification = (typeof HUSH_RESPONSE_CLASSIFICATIONS)[number];

export type HushAdmissionOperation = "input" | "continue" | "retry" | "compact" | "configure" | "reset";

const str = (description: string, required = false) => ({ type: "string" as const, required, description });
const num = (description: string, required = false, cardinality?: "high") => ({
  type: "number" as const, required, description, ...(cardinality ? { cardinality } : {}),
});
const bool = (description: string, required = false) => ({ type: "boolean" as const, required, description });
const enm = <const V extends readonly string[]>(values: V, description: string, required = false) =>
  ({ type: "string" as const, values, required, description });

const convIdOpt = num("Conversation ID.", false, "high");
const convIdReq = num("Conversation ID.", true, "high");
const auxOutcome = enm(["ok", "empty", "aborted", "error"] as const, "Auxiliary call outcome.");

/**
 * Hush Layer 2 content-free trace schema (no sink, exporter, or duplicate L2 metrics).
 * Never emits prompts, reasoning, tool arguments/outputs, paths, credentials, hashes, or raw errors.
 */
export const HUSH_TELEMETRY_SCHEMA = defineTelemetrySchema({
  version: 1,
  spans: {
    "hush.ai.title": {
      description: "Auxiliary thread-title model call (parent of pi.ai.request).",
      parents: { kind: "any" },
      startAttributes: {
        "hush.request.role": enm(HUSH_REQUEST_ROLES, "Request role.", false),
        provider: str("Provider identifier.", true),
        model: str("Model identifier.", true),
        "conversation.id": convIdOpt,
      },
      endAttributes: { outcome: auxOutcome },
      status: { default: "ok", errorWhen: "Title call threw." },
    },
    "hush.ai.plan_worktree_name": {
      description: "Auxiliary plan worktree naming call (parent of pi.ai.request).",
      parents: { kind: "any" },
      startAttributes: {
        "hush.request.role": enm(HUSH_REQUEST_ROLES, "Request role.", false),
        provider: str("Provider identifier.", true),
        model: str("Model identifier.", true),
        "steps.count": num("Selected step count.", true),
      },
      endAttributes: { outcome: auxOutcome },
      status: { default: "ok", errorWhen: "Worktree naming call threw." },
    },
    "hush.ai.router": {
      description: "Auxiliary router model call (parent of pi.ai.request).",
      parents: { kind: "any" },
      startAttributes: {
        "hush.request.role": enm(HUSH_REQUEST_ROLES, "Request role.", false),
        provider: str("Provider identifier.", false),
        model: str("Model identifier.", false),
        "conversation.id": convIdOpt,
      },
      endAttributes: { outcome: auxOutcome },
      status: { default: "ok", errorWhen: "Router call threw." },
    },
    "hush.request.rejected": {
      description: "Local pre-request selection, credential, or admission rejection.",
      parents: { kind: "any" },
      startAttributes: {
        "hush.request.role": enm(HUSH_REQUEST_ROLES, "Request role.", true),
        "hush.request.rejected": bool("Always true.", true),
        reason: enm(HUSH_REJECTION_REASONS, "Rejection reason.", true),
        stage: enm(HUSH_REJECTION_STAGES, "Rejection stage.", true),
        provider: str("Validated provider identifier.", false),
        model: str("Validated model identifier.", false),
        "thinking.level": enm(HUSH_THINKING_LEVELS, "Bounded thinking level.", false),
        "conversation.id": convIdOpt,
        operation: enm(["input", "continue", "retry", "compact", "configure", "reset"] as const, "Admission operation.", false),
      },
      endAttributes: {},
      events: {
        "hush.request.rejected": {
          description: "Local rejection recorded.",
          attributes: {
            "hush.request.role": enm(HUSH_REQUEST_ROLES, "Request role.", true),
            reason: enm(HUSH_REJECTION_REASONS, "Rejection reason.", true),
            stage: enm(HUSH_REJECTION_STAGES, "Rejection stage.", true),
          },
        },
      },
      status: { default: "ok", errorWhen: "Always error with bounded reason." },
    },
    "hush.tool.policy": {
      description: "ToolPolicy evaluation for a tool call.",
      parents: { kind: "any" },
      startAttributes: {
        "conversation.id": convIdReq,
        "tool.name": str("Tool name.", true),
        nested: bool("Whether call is nested.", true),
      },
      endAttributes: {
        profile: enm(HUSH_TOOL_PROFILES, "Effective tool profile."),
        allowed: bool("Whether tool call was allowed."),
        reason: enm(HUSH_TOOL_POLICY_REASONS, "Bounded policy reason."),
      },
      status: { default: "ok", errorWhen: "Policy check threw." },
    },
    "hush.shell.exec": {
      description: "LocalEnvironment.exec child process observation.",
      parents: { kind: "any" },
      startAttributes: {
        is_argv: bool("Argv vs shell command.", true),
        has_timeout: bool("Timeout supplied.", true),
        timeout_sec: num("Effective timeout seconds.", false),
        has_spill: bool("Spill configured.", true),
        started_at_ms: num("Start epoch ms.", true),
      },
      endAttributes: {
        outcome: enm(HUSH_SHELL_EXEC_OUTCOMES, "Shell execution outcome."),
        exit_code: num("Process exit code."),
        duration_ms: num("Monotonic duration ms."),
        first_output_at_ms: num("First chunk epoch ms."),
        last_output_at_ms: num("Last chunk epoch ms."),
        first_output_ms: num("Elapsed ms to first chunk."),
        last_output_ms: num("Elapsed ms to last chunk."),
        exit_after_last_output_ms: num("Elapsed ms after last chunk."),
        longest_silence_ms: num("Longest inter-chunk silence ms."),
        stdout_bytes: num("Raw stdout bytes."),
        stderr_bytes: num("Raw stderr bytes."),
        output_bytes: num("Total raw output bytes."),
        output_chunks: num("Observed chunk count."),
        spilled: bool("Whether output spilled to file."),
      },
      events: {
        "hush.shell.start": {
          description: "Shell process started.",
          attributes: { started_at_ms: num("Start epoch ms.", true) },
        },
      },
      status: { default: "ok", errorWhen: "Execution returned error or threw." },
    },
    "hush.tool.bash": {
      description: "Wrapped native bash tool execution.",
      parents: { kind: "any" },
      startAttributes: {
        requested_timeout_sec: num("Caller-requested timeout seconds.", false),
        effective_timeout_sec: num("Effective timeout seconds.", true),
        defaulted_timeout: bool("Whether default timeout was injected.", true),
      },
      endAttributes: {
        termination_source: enm(HUSH_BASH_TERMINATION_SOURCES, "Termination source."),
        delivered_bytes: num("Delivered output UTF-8 bytes."),
        truncated: bool("Output truncated."),
        spilled: bool("Full output spilled."),
        exit_code: num("Process exit code."),
        is_error: bool("Tool settled as error."),
      },
      status: { default: "ok", errorWhen: "Bash tool threw or was aborted." },
    },
    "hush.tool.edit": {
      description: "Wrapped native edit tool execution.",
      parents: { kind: "any" },
      startAttributes: {
        "conversation.id": convIdOpt,
        edits_count: num("Replacement entries count.", true),
      },
      endAttributes: { outcome: enm(HUSH_EDIT_OUTCOMES, "Edit outcome.") },
      status: { default: "ok", errorWhen: "Edit threw non-no-op error." },
    },
    "hush.tool.write": {
      description: "Wrapped native write tool execution.",
      parents: { kind: "any" },
      startAttributes: { "conversation.id": convIdOpt },
      endAttributes: { outcome: enm(HUSH_EDIT_OUTCOMES, "Write outcome.") },
      status: { default: "ok", errorWhen: "Write threw." },
    },
    "hush.subagent.failure_watch": {
      description: "Failure-watch sweep cancelling orphaned subagent workers.",
      parents: { kind: "any" },
      startAttributes: {
        "conversation.id": convIdReq,
        orphan_count: num("Orphaned worker count.", true),
      },
      endAttributes: { cancelled_count: num("Cancelled worker count.") },
      events: {
        "hush.subagent.failure_watch_cancelled": {
          description: "Orphaned workers cancelled.",
          attributes: {
            "conversation.id": convIdReq,
            orphan_count: num("Orphaned worker count.", true),
            cancelled_count: num("Cancelled worker count.", true),
          },
        },
      },
      status: { default: "ok", errorWhen: "Sweep threw." },
    },
    "hush.channel.event": {
      description: "Inbound Slack/Telegram event handling in ChannelRouter.",
      parents: { kind: "any" },
      startAttributes: {
        platform: enm(["slack", "telegram", "other"] as const, "Channel platform.", true),
        kind: enm(["message", "command"] as const, "Event kind.", true),
      },
      endAttributes: {
        outcome: enm(["permanent", "retryable"] as const, "Delivery outcome."),
      },
      status: { default: "ok", errorWhen: "Event handler threw." },
    },
    "hush.credentials.read": {
      description: "Resilient credential store lookup and ambient fallback.",
      parents: { kind: "any" },
      startAttributes: { provider: str("Provider identifier.", true) },
      endAttributes: {
        outcome: enm(HUSH_CREDENTIAL_READ_OUTCOMES, "Lookup outcome."),
        keyring_fallback: enm(HUSH_KEYRING_FALLBACK_CATEGORIES, "Fallback category."),
        credential_type: str("Credential kind (e.g. api_key, oauth)."),
      },
      status: { default: "ok", errorWhen: "Lookup threw." },
    },
    "hush.resources.prompt_sections": {
      description: "StandaloneResources.promptSections assembly.",
      parents: { kind: "any" },
      startAttributes: {
        include_workspace: bool("Include workspace context.", true),
        workspace_authorized: bool("Workspace pre-authorized.", true),
        include_skills: bool("Include skill catalog.", true),
      },
      endAttributes: {
        section_count: num("Rendered section count."),
        has_addendum: bool("Personal addendum present."),
        has_project_context: bool("Workspace context present."),
        has_skills: bool("Skills section present."),
      },
      status: { default: "ok", errorWhen: "Prompt assembly threw." },
    },
    "hush.loaded_context.get": {
      description: "LoadedContext.get lookup.",
      parents: { kind: "any" },
      startAttributes: {
        version: num("LoadedContext protocol version.", true),
        "conversation.id": convIdOpt,
      },
      endAttributes: {
        outcome: enm(HUSH_LOADED_CONTEXT_OUTCOMES, "Lookup outcome."),
        sources_count: num("Total sources."),
        personal_count: num("Personal sources."),
        workspace_count: num("Workspace sources."),
        workspace_trusted: bool("Workspace trusted."),
      },
      status: { default: "ok", errorWhen: "Lookup threw." },
    },
    "hush.metrics.drain": {
      description: "MetricsCollector dirty-conversation projection drain batch.",
      parents: { kind: "any" },
      startAttributes: {
        pending_conversations: num("Pending dirty conversations.", true),
        source_updates: num("Pending source updates.", true),
      },
      endAttributes: {
        projected_conversations: num("Projected conversations."),
        forced_full_reprojects: num("Forced full reprojects."),
        aborted: bool("Drain aborted."),
      },
      status: { default: "ok", errorWhen: "Drain threw." },
    },
  },
  metrics: {},
});

export type HushTelemetrySchema = typeof HUSH_TELEMETRY_SCHEMA;
export type HushSpanName = TelemetrySchemaSpanName<HushTelemetrySchema>;
export type HushSpan<Name extends HushSpanName> = SchemaTelemetrySpan<HushTelemetrySchema, Name>;
export type HushSpanContext<Name extends HushSpanName> = Context & { readonly telemetry: HushSpan<Name> };

export function createHushSpanStarter(
  telemetry: TelemetryContext = NOOP_TELEMETRY_CONTEXT,
): TypedSpanStarter<readonly [HushTelemetrySchema]> {
  return createTypedSpanStarter(telemetry, [HUSH_TELEMETRY_SCHEMA]);
}

// Contexts/spans that consume only Layer 1 telemetry (e.g. MetricsCollector
// without an external observer) are marked non-observing for Layer 2 so default
// production runs take the zero-overhead fast path.
const nonObservingContexts = new WeakSet<TelemetryContext>();

export function markNonObservingTelemetry<T extends TelemetryContext>(context: T): T {
  nonObservingContexts.add(context);
  return context;
}

export function isObservingTelemetry(value: TelemetryContext | undefined): value is TelemetryContext {
  return value !== undefined
    && value !== NOOP_TELEMETRY_CONTEXT
    && !nonObservingContexts.has(value);
}

export function isTelemetrySpan(value: TelemetryContext | undefined): value is TelemetrySpan {
  return isObservingTelemetry(value)
    && typeof (value as TelemetrySpan).setAttributes === "function"
    && typeof (value as TelemetrySpan).addEvent === "function";
}

function runWithSanitizedThrowStatus<S extends TelemetrySpan, Result>(
  rawSpan: S,
  fn: (span: S) => Result | Promise<Result>,
): Result | Promise<Result> {
  if (Object.isFrozen(rawSpan)) return fn(rawSpan);
  let statusSet = false;
  const origSetStatus = rawSpan.setStatus;
  rawSpan.setStatus = ((status: SpanStatus) => {
    statusSet = true;
    origSetStatus.call(rawSpan, status);
  }) as S["setStatus"];
  const onError = (error: unknown): never => {
    if (!statusSet) {
      statusSet = true;
      origSetStatus.call(rawSpan, { status: "error", error: { name: "Error", message: "operation_failed" } });
    }
    throw error;
  };
  try {
    const out = fn(rawSpan);
    if (out && typeof (out as PromiseLike<Result>).then === "function") {
      return Promise.resolve(out).catch(onError).finally(() => { rawSpan.setStatus = origSetStatus; });
    }
    rawSpan.setStatus = origSetStatus;
    return out;
  } catch (error) {
    try { return onError(error); } finally { rawSpan.setStatus = origSetStatus; }
  }
}

export function startHushSpan<
  Name extends HushSpanName,
  const Attributes extends TelemetrySchemaSpanStartAttributes<HushTelemetrySchema, Name>,
  Result,
>(
  telemetry: TelemetryContext,
  name: Name,
  attributes: ExactTelemetryAttributes<TelemetrySchemaSpanStartAttributes<HushTelemetrySchema, Name>, Attributes>,
  fn: (ctx: HushSpanContext<Name>) => Result | Promise<Result>,
  baseCtx: Context = BACKGROUND_CONTEXT,
): Promise<Result> {
  const start = createTypedSpanStarter(telemetry, [HUSH_TELEMETRY_SCHEMA]) as (
    spanName: Name,
    spanAttrs: ExactTelemetryAttributes<TelemetrySchemaSpanStartAttributes<HushTelemetrySchema, Name>, Attributes>,
    callback: (span: HushSpan<Name>) => Result | Promise<Result>,
  ) => Promise<Result>;
  return start(name, attributes, (rawSpan) =>
    runWithSanitizedThrowStatus(rawSpan, (span) => fn(withTelemetry(span, baseCtx))),
  );
}

export function traceHushIn<
  Name extends HushSpanName,
  const Attributes extends TelemetrySchemaSpanStartAttributes<HushTelemetrySchema, Name>,
  Result,
>(
  name: Name,
  attributes: ExactTelemetryAttributes<TelemetrySchemaSpanStartAttributes<HushTelemetrySchema, Name>, Attributes>,
  fn: (ctx: HushSpanContext<Name>) => Result | Promise<Result>,
  ctx: Context,
): Promise<Result> {
  return traceIn(
    { name, attributes },
    (childCtx) => runWithSanitizedThrowStatus(childCtx.telemetry as HushSpan<Name>, () => fn(childCtx as HushSpanContext<Name>)),
    ctx,
  );
}

export interface RequestRejectionRecord {
  readonly role: HushRequestRole;
  readonly reason: HushRejectionReason;
  readonly stage: HushRejectionStage;
  readonly provider?: string;
  readonly model?: string;
  readonly "thinking.level"?: HushThinkingLevel;
  readonly "conversation.id"?: number;
  readonly operation?: HushAdmissionOperation;
}

export function recordRequestRejected(
  telemetry: TelemetryContext | undefined,
  record: RequestRejectionRecord,
): Promise<void> {
  if (!isObservingTelemetry(telemetry)) return Promise.resolve();
  return startHushSpan(
    telemetry,
    "hush.request.rejected",
    {
      "hush.request.role": record.role,
      "hush.request.rejected": true,
      reason: record.reason,
      stage: record.stage,
      ...(record.provider !== undefined ? { provider: record.provider } : {}),
      ...(record.model !== undefined ? { model: record.model } : {}),
      ...(record["thinking.level"] !== undefined ? { "thinking.level": record["thinking.level"] } : {}),
      ...(record["conversation.id"] !== undefined ? { "conversation.id": record["conversation.id"] } : {}),
      ...(record.operation !== undefined ? { operation: record.operation } : {}),
    },
    (ctx) => {
      ctx.telemetry.addEvent("hush.request.rejected", {
        "hush.request.role": record.role,
        reason: record.reason,
        stage: record.stage,
      });
      ctx.telemetry.setStatus({ status: "error", error: { name: "WireError", message: record.reason } });
    },
  );
}

export function withRouterTelemetry<T>(
  telemetry: TelemetryContext | undefined,
  attributes: TelemetrySchemaSpanStartAttributes<HushTelemetrySchema, "hush.ai.router">,
  fn: (ctx: HushSpanContext<"hush.ai.router">) => T | Promise<T>,
  baseCtx: Context = BACKGROUND_CONTEXT,
): Promise<T> {
  return startHushSpan(
    telemetry ?? NOOP_TELEMETRY_CONTEXT,
    "hush.ai.router",
    { "hush.request.role": "router", ...attributes },
    async (ctx) => {
      try {
        const result = await fn(ctx);
        ctx.telemetry.setAttributes({ outcome: result === undefined ? "empty" : "ok" });
        return result;
      } catch (error) {
        const outcome = ctx.abortSignal?.aborted ? "aborted" : "error";
        ctx.telemetry.setAttributes({ outcome });
        ctx.telemetry.setStatus({
          status: "error",
          error: { name: outcome === "aborted" ? "AbortError" : "Error", message: outcome },
        });
        throw error;
      }
    },
    baseCtx,
  );
}

export interface ComposeTelemetryOptions {
  readonly onSecondaryError?: (label: string, error: unknown) => void;
}

type ContextPair = { readonly primary: TelemetryContext; readonly secondary: TelemetryContext };
type ComposedShared = {
  readonly metrics?: TelemetryMetrics;
  readonly propagation?: TelemetryPropagation;
  readonly onSecondaryError: (label: string, error: unknown) => void;
};

const composedPairs = new WeakMap<TelemetryContext, ContextPair>();
const PRIMARY_CARRIER_KEY = "__hush_telemetry_p__";
const SECONDARY_CARRIER_KEY = "__hush_telemetry_s__";

function copyAttrs(attributes: SpanAttributes | undefined): SpanAttributes {
  const out: SpanAttributes = {};
  if (!attributes) return out;
  for (const [k, v] of Object.entries(attributes)) {
    if (v !== undefined) out[k] = Array.isArray(v) ? [...v] : v;
  }
  return out;
}

function copyInstOpts(o: InstrumentOptions | undefined): InstrumentOptions | undefined {
  return o ? { ...(o.description !== undefined ? { description: o.description } : {}), ...(o.unit !== undefined ? { unit: o.unit } : {}) } : undefined;
}

function copyHistOpts(o: HistogramOptions | undefined): HistogramOptions | undefined {
  return o ? { ...copyInstOpts(o), ...(o.boundaries !== undefined ? { boundaries: [...o.boundaries] } : {}) } : undefined;
}

function copyStatus(status: SpanStatus): SpanStatus {
  if (status.status === "ok") return { status: "ok" };
  return status.error ? { status: "error", error: { name: status.error.name, message: status.error.message } } : { status: "error" };
}

function reportSecondaryError(onError: (label: string, error: unknown) => void, label: string, error: unknown): void {
  try { onError(label, error); } catch { /* never break primary */ }
}

function safeCall<T>(onError: (label: string, error: unknown) => void, label: string, fn: () => T): T | undefined {
  try { return fn(); } catch (error) { reportSecondaryError(onError, label, error); return undefined; }
}

const unwrapPrimary = (ctx: TelemetryContext): TelemetryContext => composedPairs.get(ctx)?.primary ?? ctx;
const unwrapSecondary = (ctx: TelemetryContext): TelemetryContext => composedPairs.get(ctx)?.secondary ?? ctx;

function unwrapLinks(links: readonly SpanLink[], side: "primary" | "secondary"): SpanLink[] {
  const unwrap = side === "primary" ? unwrapPrimary : unwrapSecondary;
  return links.map((link) => ({
    context: unwrap(link.context),
    ...(link.attributes ? { attributes: copyAttrs(link.attributes) } : {}),
  }));
}

const hasEnvelopeKey = (c: TelemetryCarrier): boolean => Object.hasOwn(c, PRIMARY_CARRIER_KEY) || Object.hasOwn(c, SECONDARY_CARRIER_KEY);

function parseCarrierJson(raw: string | undefined): TelemetryCarrier | undefined {
  if (!raw) return undefined;
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return undefined;
    const out: TelemetryCarrier = {};
    for (const [k, v] of Object.entries(parsed)) if (typeof v === "string") out[k] = v;
    return out;
  } catch { return undefined; }
}

function makeComposedContext(primary: TelemetryContext, secondary: TelemetryContext | undefined, shared: ComposedShared): TelemetryContext {
  const ctx: TelemetryContext = {
    ...(shared.metrics ? { metrics: shared.metrics } : {}),
    ...(shared.propagation ? { propagation: shared.propagation } : {}),
    startSpan: <T>(options: SpanOptions, callback: (span: TelemetrySpan) => T | Promise<T>): Promise<T> =>
      startComposedSpan(primary, secondary, options, callback, shared),
  };
  if (secondary) composedPairs.set(ctx, { primary, secondary });
  return ctx;
}

function makeComposedSpan(primarySpan: TelemetrySpan, secondarySpan: TelemetrySpan | undefined, shared: ComposedShared): TelemetrySpan {
  const { onSecondaryError } = shared;
  const span: TelemetrySpan = {
    ...(shared.metrics ? { metrics: shared.metrics } : {}),
    ...(shared.propagation ? { propagation: shared.propagation } : {}),
    startSpan: <T>(options: SpanOptions, callback: (child: TelemetrySpan) => T | Promise<T>): Promise<T> =>
      startComposedSpan(primarySpan, secondarySpan, options, callback, shared),
    addLink(link: SpanLink): void {
      primarySpan.addLink({
        context: unwrapPrimary(link.context),
        ...(link.attributes ? { attributes: copyAttrs(link.attributes) } : {}),
      });
      if (secondarySpan) {
        safeCall(onSecondaryError, "telemetry_secondary_add_link", () =>
          secondarySpan.addLink({
            context: unwrapSecondary(link.context),
            ...(link.attributes ? { attributes: copyAttrs(link.attributes) } : {}),
          }),
        );
      }
    },
    addEvent(name: string, attributes?: SpanAttributes): void {
      primarySpan.addEvent(name, attributes ? copyAttrs(attributes) : undefined);
      if (secondarySpan) {
        safeCall(onSecondaryError, "telemetry_secondary_add_event", () =>
          secondarySpan.addEvent(name, attributes ? copyAttrs(attributes) : undefined),
        );
      }
    },
    setAttributes(attributes: SpanAttributes): void {
      primarySpan.setAttributes(copyAttrs(attributes));
      if (secondarySpan) {
        safeCall(onSecondaryError, "telemetry_secondary_set_attributes", () => secondarySpan.setAttributes(copyAttrs(attributes)));
      }
    },
    setStatus(status: SpanStatus): void {
      primarySpan.setStatus(copyStatus(status));
      if (secondarySpan) {
        safeCall(onSecondaryError, "telemetry_secondary_set_status", () => secondarySpan.setStatus(copyStatus(status)));
      }
    },
  };
  if (secondarySpan) composedPairs.set(span, { primary: primarySpan, secondary: secondarySpan });
  return span;
}

function startComposedSpan<T>(
  primaryParent: TelemetryContext,
  secondaryParent: TelemetryContext | undefined,
  options: SpanOptions,
  callback: (span: TelemetrySpan) => T | Promise<T>,
  shared: ComposedShared,
): Promise<T> {
  const { onSecondaryError } = shared;
  const primaryOptions: SpanOptions = {
    name: options.name,
    ...(options.attributes ? { attributes: copyAttrs(options.attributes) } : {}),
    ...(options.links ? { links: unwrapLinks(options.links, "primary") } : {}),
  };
  if (!secondaryParent) {
    return primaryParent.startSpan(primaryOptions, (pSpan) => callback(makeComposedSpan(pSpan, undefined, shared)));
  }
  const secondaryOptions: SpanOptions = {
    name: options.name,
    ...(options.attributes ? { attributes: copyAttrs(options.attributes) } : {}),
    ...(options.links ? { links: unwrapLinks(options.links, "secondary") } : {}),
  };

  return primaryParent.startSpan(primaryOptions, (pSpan) => {
    let sSpan: TelemetrySpan | undefined;
    let secondaryInvokedSync = false;
    let settleSecondary!: () => void;
    let failSecondary!: (error: unknown) => void;
    const secondaryDone = new Promise<void>((resolve, reject) => {
      settleSecondary = resolve;
      failSecondary = reject;
    });
    secondaryDone.catch(() => {});

    try {
      const secondaryPromise = secondaryParent.startSpan(secondaryOptions, (span) => {
        if (!secondaryInvokedSync) {
          sSpan = span;
          secondaryInvokedSync = true;
          return secondaryDone;
        }
        return undefined;
      });
      if (secondaryPromise && typeof secondaryPromise.then === "function") {
        secondaryPromise.then(undefined, (err) => {
          if (!secondaryInvokedSync) reportSecondaryError(onSecondaryError, "telemetry_secondary_start_span", err);
        });
      }
    } catch (error) {
      reportSecondaryError(onSecondaryError, "telemetry_secondary_start_span", error);
      sSpan = undefined;
    }

    const composedSpan = makeComposedSpan(pSpan, sSpan, shared);
    let result: T | Promise<T>;
    try {
      result = callback(composedSpan);
    } catch (error) {
      failSecondary(error);
      throw error;
    }
    if (result && typeof (result as PromiseLike<T>).then === "function") {
      return Promise.resolve(result).then(
        (value) => { settleSecondary(); return value; },
        (error) => { failSecondary(error); throw error; },
      );
    }
    settleSecondary();
    return result;
  });
}

/**
 * Fan out TelemetryContext/Span/Metrics/Propagation from `primary` (e.g. MetricsCollector)
 * to `secondary` (optional external adapter), isolating every secondary error.
 */
export function composeTelemetry(
  primary: TelemetryContext,
  secondary: TelemetryContext = NOOP_TELEMETRY_CONTEXT,
  options?: ComposeTelemetryOptions,
): TelemetryContext {
  if (secondary === NOOP_TELEMETRY_CONTEXT || secondary === primary) return primary;
  const onSecondaryError = options?.onSecondaryError ?? (() => {});
  const primaryMetrics = primary === NOOP_TELEMETRY_CONTEXT ? undefined : primary.metrics;
  const secondaryMetrics = safeCall(onSecondaryError, "telemetry_secondary_metrics", () => secondary.metrics);

  const composedMetrics: TelemetryMetrics | undefined = (primaryMetrics || secondaryMetrics) ? {
    counter(name: string, opts?: InstrumentOptions) {
      const p = primaryMetrics?.counter(name, copyInstOpts(opts));
      const s = safeCall(onSecondaryError, "telemetry_secondary_counter", () => secondaryMetrics?.counter(name, copyInstOpts(opts)));
      return {
        add(value: number, attrs?: SpanAttributes) {
          p?.add(value, attrs ? copyAttrs(attrs) : undefined);
          if (s) safeCall(onSecondaryError, "telemetry_secondary_counter_add", () => s.add(value, attrs ? copyAttrs(attrs) : undefined));
        },
      };
    },
    upDownCounter(name: string, opts?: InstrumentOptions) {
      const p = primaryMetrics?.upDownCounter(name, copyInstOpts(opts));
      const s = safeCall(onSecondaryError, "telemetry_secondary_updown", () => secondaryMetrics?.upDownCounter(name, copyInstOpts(opts)));
      return {
        add(value: number, attrs?: SpanAttributes) {
          p?.add(value, attrs ? copyAttrs(attrs) : undefined);
          if (s) safeCall(onSecondaryError, "telemetry_secondary_updown_add", () => s.add(value, attrs ? copyAttrs(attrs) : undefined));
        },
      };
    },
    histogram(name: string, opts?: HistogramOptions) {
      const p = primaryMetrics?.histogram(name, copyHistOpts(opts));
      const s = safeCall(onSecondaryError, "telemetry_secondary_histogram", () => secondaryMetrics?.histogram(name, copyHistOpts(opts)));
      return {
        record(value: number, attrs?: SpanAttributes, exemplar?: TelemetryContext) {
          p?.record(value, attrs ? copyAttrs(attrs) : undefined, exemplar ? unwrapPrimary(exemplar) : undefined);
          if (s) {
            safeCall(onSecondaryError, "telemetry_secondary_histogram_record", () =>
              s.record(value, attrs ? copyAttrs(attrs) : undefined, exemplar ? unwrapSecondary(exemplar) : undefined),
            );
          }
        },
      };
    },
  } : undefined;

  const primaryProp = primary === NOOP_TELEMETRY_CONTEXT ? undefined : primary.propagation;
  const secondaryProp = safeCall(onSecondaryError, "telemetry_secondary_propagation", () => secondary.propagation);

  let shared!: ComposedShared;
  const composedPropagation: TelemetryPropagation | undefined = (primaryProp || secondaryProp) ? {
    inject(context: TelemetryContext): TelemetryCarrier | undefined {
      const p = primaryProp?.inject(unwrapPrimary(context));
      const s = safeCall(onSecondaryError, "telemetry_secondary_inject", () => {
        const raw = secondaryProp?.inject(unwrapSecondary(context));
        if (!raw || typeof raw !== "object") return undefined;
        const copy: TelemetryCarrier = {};
        for (const [k, v] of Object.entries(raw)) if (typeof v === "string") copy[k] = v;
        return Object.keys(copy).length > 0 ? copy : undefined;
      });
      if (!p && !s) return undefined;
      if (p && !s) return hasEnvelopeKey(p) ? { [PRIMARY_CARRIER_KEY]: JSON.stringify(p) } : { ...p };
      if (!p && s) return hasEnvelopeKey(s) ? { [SECONDARY_CARRIER_KEY]: JSON.stringify(s) } : { ...s };
      const collides = hasEnvelopeKey(p!) || hasEnvelopeKey(s!) || Object.keys(p!).some((k) => Object.hasOwn(s!, k));
      if (collides) return { [PRIMARY_CARRIER_KEY]: JSON.stringify(p), [SECONDARY_CARRIER_KEY]: JSON.stringify(s) };
      return { ...s, ...p };
    },
    extract(carrier: TelemetryCarrier | undefined): TelemetryContext {
      let pCarrier: TelemetryCarrier | undefined;
      let sCarrier: TelemetryCarrier | undefined;
      if (carrier !== undefined) {
        if (hasEnvelopeKey(carrier)) {
          pCarrier = parseCarrierJson(carrier[PRIMARY_CARRIER_KEY]);
          sCarrier = parseCarrierJson(carrier[SECONDARY_CARRIER_KEY]);
        } else {
          pCarrier = { ...carrier };
          sCarrier = { ...carrier };
        }
      }
      const pCtx = primaryProp ? primaryProp.extract(pCarrier) : primary;
      const sCtx = safeCall(onSecondaryError, "telemetry_secondary_extract", () =>
        secondaryProp ? secondaryProp.extract(sCarrier) : secondary);
      return makeComposedContext(pCtx, sCtx, shared);
    },
  } : undefined;

  shared = { metrics: composedMetrics, propagation: composedPropagation, onSecondaryError };
  return makeComposedContext(primary, secondary, shared);
}
