# Metrics capability, version 1

Offer `"metrics":[1]` in `hello`. The persistent standalone Hush host selects
`"metrics":1` when sidecar metrics storage (`metrics.sqlite`) is enabled.
Invocation-private (`--no-session`), bare, and unoffered hosts do not advertise
it; calls without negotiation return `unsupported_capability`.

All operations are read-only and never expose raw prompts, tool output, or
transcript content.

## Operations

| Request | Additional params | Result |
| --- | --- | --- |
| `ext.metrics.summary` | common filters | summary totals, cache rates, throughput, and outcome rates |
| `ext.metrics.breakdown` | common filters, `by` | `{by, rows}` sorted by spend, tokens, runs, calls, key |
| `ext.metrics.series` | common filters, optional `bucket`, optional `groupBy` | `{bucket, groupBy, points}` sorted ascending by `bucketStartMs` |
| `ext.metrics.outliers` | common filters, optional `limit` | `{items}` bounded list of recent notable runs, newest first |

## Common filter parameters

All four methods accept optional filter fields:

- `sinceMs`: nonnegative integer Unix epoch milliseconds (inclusive lower bound, `<= 253402300799999`).
- `untilMs`: nonnegative integer Unix epoch milliseconds (inclusive upper bound, `<= 253402300799999`). When both bounds are present, `sinceMs <= untilMs`.
- `workspace`: non-empty string (`<= 4096` UTF-8 characters, no NUL). Accepts:
  - a 64-character lowercase hex `workspaceId`,
  - a `git:<common-dir>` or `dir:<cwd>` workspace key, or
  - a local directory or linked Git worktree path resolved on the backend host via `workspaceIdentity` (relative paths resolve against the backend's default working directory). An unknown `workspaceId` returns an empty result; a nonexistent local path returns `invalid_request`.
- `callKind`: optional selector:
  - omitted (default): user-facing calls (`generation` + `subagent`).
  - `"all"`: all call kinds (`generation`, `subagent`, `compaction`, `title`, `router`).
  - `"generation"` | `"subagent"` | `"compaction"` | `"title"` | `"router"`: only that call kind.
- `turnScope`: optional turn selector (`"all"` | `"first"` | `"followup"` | `"switched"`, default `"all"`):
  - `"first"`: first turn of a thread (`turn_index = 1`).
  - `"followup"`: subsequent turns (`turn_index > 1`).
  - `"switched"`: turns whose model or thinking level changed from the preceding turn in the same thread.

When `turnScope` is `"first"`, `"followup"`, or `"switched"`, generation-level
measurements (TTFT, `outputTokPerSec`, overhead calls) are scoped to runs
matching that turn scope.

## Metrics definitions

- `tokens`: `{input, output, cacheRead, cacheWrite, cacheWrite1h, reasoning, total}` (nonnegative integers).
- `cacheHitRate`: `cacheRead / (input + cacheRead + cacheWrite)` as a `0..1` fraction, or `null` when the denominator is `0`.
- `outputTokPerSec`: `output / ((durationMs - ttftMs) / 1000)` per generation when `output > 0`, `ttftMs >= 0`, and `durationMs > ttftMs`, summarized as `p50` and `p95` (`null` when no valid sample exists).
- Costs (`costInputUsd`, `costOutputUsd`, `costCacheReadUsd`, `costCacheWriteUsd`, `costUsd`, `billedCostUsd`, `estimatedCostUsd`): USD totals. `billedCostUsd` sums provider-billed rows (`cost_is_billed = 1`); `estimatedCostUsd` sums catalog-estimated rows (`cost_is_billed = 0`).
- Rates (`executionSuccessRate`, `toolErrorRate`, `switchedRate`, `escalatedRate`, `abortedRate`, `rewoundRate`, `costIsBilledRatio`, `share`): `0..1` fractions (`null` when the denominator is `0`, except `share` which is `0` on empty totals).
- `escalated` is derived at query time from raw next-turn transitions (thinking-level increase on the same model, or tier upgrade when tiers are configured). Raw `switchedNextTurn` is always preserved separately.
- Subagent runs are attributed to their owning root thread's workspace and never double-counted with parent runs.

## `ext.metrics.summary`

Returns:
- `runs`, `calls`, `settledRuns`, `doneRuns`, `executionSuccessRate`
- `tokens`
- `costInputUsd`, `costOutputUsd`, `costCacheReadUsd`, `costCacheWriteUsd`, `costUsd`, `billedCostUsd`, `estimatedCostUsd`
- `cacheHitRate`, `firstTurnCacheHitRate`, `followupCacheHitRate`
- `outputTokPerSecP50`, `outputTokPerSecP95`
- `rateLimitRetries`
- `switchedRuns`, `escalatedRuns`, `abortedRuns`, `rewoundRuns`
- `switchedRate`, `escalatedRate`, `abortedRate`, `rewoundRate`

## `ext.metrics.breakdown`

Requires `by`: `"model"` | `"workspace"` | `"tier"` | `"callKind"` | `"runSource"`.

Returns `{by, rows}`. Each row contains:
- `key`, `label`, optional `workspaceId` (when `by === "workspace"`), optional `provider` and `modelId` (when `by === "model"`)
- `runs`, `calls`, `share`
- `tokens`, `cacheHitRate`
- `costInputUsd`, `costOutputUsd`, `costCacheReadUsd`, `costCacheWriteUsd`, `costUsd`, `billedCostUsd`, `estimatedCostUsd`, `costIsBilledRatio`
- `avgTokens`, `p95Tokens`, `avgCostUsd`, `p95CostUsd`
- `ttftMsP50`, `ttftMsP95`, `durationMsP50`, `durationMsP95`, `outputTokPerSecP50`, `outputTokPerSecP95`
- `rateLimitRetries`, `toolCalls`, `toolErrors`, `toolErrorRate`
- `switchedRuns`, `escalatedRuns`, `abortedRuns`, `rewoundRuns`
- `switchedRate`, `escalatedRate`, `abortedRate`, `rewoundRate`

## `ext.metrics.series`

Accepts optional `bucket` (`"hour"` | `"day"`, default `"day"`) and optional
`groupBy` (`"none"` | `"model"` | `"workspace"`, default `"none"`).

Returns `{bucket, groupBy, points}`. Each point contains:
- `bucketStartMs` (UTC start of hour or day in Unix epoch milliseconds)
- optional `groupKey`, `groupLabel` (present when `groupBy !== "none"`)
- `runs`, `calls`, `tokens`, `cacheHitRate`
- `costInputUsd`, `costOutputUsd`, `costCacheReadUsd`, `costCacheWriteUsd`, `costUsd`, `billedCostUsd`, `estimatedCostUsd`
- `rateLimitRetries`, `switchedRuns`, `escalatedRuns`, `abortedRuns`, `rewoundRuns`

## `ext.metrics.outliers`

Accepts optional `limit` (integer `1..200`, default `25`).

Returns `{items}`, newest first, containing recent runs matching at least one
outlier condition: failed (`settlement === "unanswered"`), `turn_limit`,
`aborted`, `rewound`, `rate_limited` (`rateLimitRetries > 0`), `escalated`, or
`switched` (`switchedNextTurn`). Each item contains:
- `runId`, `threadId` (owning visible thread ID for subagent runs), optional `subagentThreadId`
- `threadTitle` (bounded display title from thread presentation metadata, never raw prompt or transcript text)
- optional `workspaceId`, `workspaceName`, `runSource`, `turnIndex`, `startedAt`, `durationMs`
- `provider`, `modelId`, `model`, `thinkingLevel`
- optional `nextProvider`, `nextModelId`, `nextModel`, `nextThinkingLevel`
- `tokens`, `cacheHitRate`, `costUsd`, `costIsBilled`
- `rateLimitRetries`, `toolErrors`, `aborted`, `rewound`, `switchedNextTurn`, `escalated`
- `reason` (primary reason) and `reasons` (all matching outlier reasons)
