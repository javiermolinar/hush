# Trajectory telemetry contract

Hush emits structured, content-free trace telemetry through `@earendil-works/pi-telemetry`.
There is **no built-in sink or exporter**: by default `startBackend` uses `NOOP_TELEMETRY_CONTEXT`
(composed with Hush's local SQLite `MetricsCollector` when a persistent store is open, with Layer 2
hooks short-circuited when no external observer is attached). Callers and tests can pass an explicit
`TelemetryContext` via `startBackend(config, { telemetry })` (for example `InMemoryTelemetryContext`)
without changing runtime behavior, outgoing provider payloads, or `metrics.sqlite`.

## Two-layer architecture

Telemetry is split into two layers connected exclusively by explicit `Context` propagation
(`ctx.telemetry`, `withTelemetry`, and `traceIn` from `@earendil-works/chord/context`):

### Layer 1: Chord, Pi AI, and Pi Durable (v1.11.0)

Owned by the pinned upstream packages and never duplicated by Hush:

- **Context propagation** (`@earendil-works/chord/context`): `withTelemetry`, `traceIn`.
- **Pi AI** (`AI_TELEMETRY_SCHEMA`): `pi.ai.request`, `pi.ai.poll` (`first_chunk`, `block`, usage, cost) and Layer 1 metrics (`request.duration`, `first_chunk.duration`, `tokens`, `cost`).
- **Pi Durable** (`DURABLE_TELEMETRY_SCHEMA`): `pi.durable.submit`, `pi.durable.phase` (`entry`, `submission`, `report`, `checkpoint`, `replay`) and Layer 1 metrics (`reports`, `phase.duration`, `tasks.active`).

### Layer 2: `HUSH_TELEMETRY_SCHEMA` (`version: 1`)

Defined in `backend/src/telemetry.ts` (trace spans, events, and phase annotations only—no duplicate
Layer 2 metric instruments and no stateful analytics):

#### Layer 2 spans

| Span | Emitter | Purpose |
| --- | --- | --- |
| `hush.ai.title` | `thread-title-model.ts` | Auxiliary thread-title call (parent of `pi.ai.request`). |
| `hush.ai.plan_worktree_name` | `thread-title-model.ts` | Auxiliary plan worktree naming call (parent of `pi.ai.request`). |
| `hush.ai.router` | `telemetry.ts` (`withRouterTelemetry`) | Auxiliary router model call (parent of `pi.ai.request`). |
| `hush.request.rejected` | `telemetry.ts`, `model-catalog.ts`, `index.ts` | Local pre-request rejection (`selection`, `require_model`, `admission`) with validated provider/model and bounded `thinking.level`. |
| `hush.tool.policy` | `tool-policy.ts` | Tool profile and workspace trust decision (`allowed` / bounded denial reason). |
| `hush.tool.bash` | `coding-tools.ts` | Wrapped native `bash`: requested/effective/defaulted timeout, delivered bytes, truncation, spill, exit code, termination source (`exit`, `exit_124`, `harness_timeout`, `aborted`). |
| `hush.shell.exec` | `resources.ts` (`LocalEnvironment.exec`) | Child shell observation: start/first/last output timestamps, longest silence, raw stdout/stderr bytes, chunk count, spill flag, outcome. |
| `hush.tool.edit` / `hush.tool.write` | `coding-tools.ts` | Native file edit/write outcome (`changed`, `no_op`, `error`). |
| `hush.subagent.failure_watch` | `subagents.ts` | Failure-watch sweep cancelling orphaned subagent workers. |
| `hush.channel.event` | `channels/router.ts` | Inbound Slack/Telegram event handling (links to `pi.durable.submit`). |
| `hush.credentials.read` | `models.ts` | Resilient credential lookup and keyring-unavailable ambient fallback category. |
| `hush.resources.prompt_sections` | `resources.ts` | Prompt section assembly counts and presence flags. |
| `hush.loaded_context.get` | `loaded-context.ts` | `LoadedContext.get` outcome, source counts, and workspace trust flag. |
| `hush.metrics.drain` | `metrics-telemetry.ts` | `MetricsCollector` dirty-drain batch (external observer only). |

#### Layer 1 span annotations (hooks & task phases)

- **Requests & responses** (`request-telemetry.ts`): tags `pi.generation` phases with `hush.request.role` (`turn`, `subagent`), `hush.payload.bytes`, stop/retry classification, and `hush.response.permanent_normalized`.
- **Compaction** (`request-telemetry.ts`): tags `pi.compaction` phases with `hush.request.role = "compaction"`, `hush.compaction.reason`, and `hush.compaction.replaced_entries`.
- **Tool execution** (`tool-telemetry.ts`): tags `pi.tool` phases with `hush.tool.nested` / `hush.tool.model_visible` (`call.parent`), `hush.tool.constrained_sampling`, `hush.tool.is_error`, and bounded Harness diagnostic codes (`<unknown>` on `tool_unavailable`).
- **Codemode** (`codemode.ts`): tags outer `codemode` spans with limit-clamping flags, `hush.codemode.nested_calls`, and bounded denial reasons (`script_too_large`, `worker_limit`, `call_not_allowed`, `call_limit`, `args_too_large`).
- **Subagents** (`subagents.ts`): annotates dispatch, rejections, merge completion counts, and parent tail-notice events.

## Composition, fault isolation, and fast paths

- `composeTelemetry(primary, secondary, { onSecondaryError })` fans out spans, links, Layer 1 metrics/exemplars, and propagation carriers while isolating all secondary adapter failures.
- **Zero-overhead default fast path**: `isObservingTelemetry` returns `false` for `NOOP_TELEMETRY_CONTEXT` and standalone `MetricsCollector` contexts/spans, so default production runs without an external telemetry adapter execute zero Layer 2 wrappers or hooks while preserving `metrics.sqlite`.

## Privacy guarantees & explicit Layer 1 gaps

- Layer 2 never emits prompts, reasoning, answers, tool arguments/outputs, file paths, credentials, headers, content hashes, unvalidated client model/thinking strings, or raw thrown `error.message` strings (`startHushSpan` and `traceHushIn` enforce bounded error status centrally).
- **Layer 1 error-status boundary**: upstream `pi.ai.request` and `pi.durable.phase` record raw error text in `status.error.message` on `provider_error` / `task_failed`; any future external exporter must scrub or drop Layer 1 `status.error.message` before export.
- **Explicit Layer 1 gaps (v1.11.0)**: HTTP headers, SSE keepalives, raw inter-delta stream gaps inside `pi-ai`, and server-side strict JSON-schema enforcement are not exposed by Layer 1 and are intentionally left uninstrumented in Hush.
