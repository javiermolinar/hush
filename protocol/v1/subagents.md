# Backend subagents (`subagents:1–2`)

The backend's [`subagent` model tool](../../docs/agent-tools.md#delegates)
starts workers for a parent turn or plan run and returns at once; the run
merges their results after the parent answers
([subagents](../../docs/thread-model.md#subagents)). This capability only observes
public logs and usage; there is no socket method to launch, attach to or
mutate the child. The model tool does not need this capability to be negotiated.

## Follow a log

Offer `subagents: [1]` in `hello`, then use `ext.subagents.wait({threadId, submissionId, after?})` for a user
input in that parent. This is a passive wait and doesn't expose the child's native thread ID or allow input to it.
A reply is `{cursor, events, settled}`. `settled` describes the parent submission. The cursor is an opaque,
boot-scoped token; omit it for a baseline. Pass the last cursor to wait for a changed view (or parent settlement).
Each response replaces the previous view, not an append: progress can coalesce, and live text from a retried
provider attempt can disappear. Reconnect with a new baseline. Disconnecting does not stop the worker.

Events are grouped by worker in start order:

- `{type:"started", workerId, cwd, read_only}` identifies an admitted worker and the resolved directory.
- `{type:"text", workerId, text, truncated?}` carries the current public log, if nonempty. It is free text, not a
  model-authored schema: the worker's assistant text and, in call order, one activity line per tool call,
  `→ <tool> <target>` with ` · failed` when the call failed. The target is one bounded line: a path, a shell command
  or a Git subcommand and its arguments. Tool output, file contents, edit text and private reasoning are never
  projected, and the parent's merged copy has the assistant text only. The retained tail is bounded to 16 KiB and a
  bounded window of child entries.
- `{type:"finished", workerId, status, detail?}` confirms a terminal worker; `status` is `ok`, `failed`,
  `cancelled`, or `timed_out` for results saved by older builds. Transport EOF without a terminal event isn't
  evidence of completion.

The merge places the bounded committed public text, not uncommitted provider partials, in the model's copy of one
`hush.subagent.results` entry. Core history projects that entry as display text with one `Subagent <id> · <status>`
line per worker and no log text, not as an answer; the roster serves the logs. The parent submission
settles after the merge. Native print keeps stdout for the final parent answer.

## Thread overview (`subagents:2`)

Version 2 adds `ext.subagents.overview({threadId, after?})` and keeps `wait`. The overview passively returns
`{threadId, cursor, workers, usage}`. It uses the same replacement cursor semantics and keeps following the
parent after a submission settles. `workers` describes the latest turn with subagents. `usage` sums recorded
usage from all the thread's own subagents, including failures and cancellations, not just the latest turn. It
uses the same fields as core `state.usage`, which is still parent-only. Add the two totals for thread spend;
never add the same replacement update again. Neither total measures context window occupancy.

Worker rows are `{id, title, cwd, readOnly, status, model, thinking, usage, text, truncated, detail?}`.
`model` and `thinking` are optional so a newer client can read a roster from a
build that predates delegation to another model; the row then shows no
selection. `id`
identifies the worker record, not a client-addressable thread. `model` is the exact resolved provider/model ID and
`thinking` the resolved level, pinned when the worker started. In addition to terminal statuses, active states
distinguish starting, waiting on the model, reading, running other tools, retrying, responding, and stopping. The
log retains the final committed public partial on Stop, but not abandoned retry attempts or private reasoning. The
bottom-rule badge opens this roster; selecting a worker opens its live log and recorded spend in the same dock.

## Model selection

`subagent` is a model tool, and it takes an optional `model` naming an
installed model by display name or `provider/modelId`. The host resolves it
against the models installed with working credentials: an unknown or ambiguous
name fails with close matches instead of a catalog, an explicit model inherits
the caller's thinking level only when that model supports it, and every
effective model/thinking pair is validated before the worker starts. With no
`model`, the worker keeps the caller's model and level. The resolved pair is
pinned in the worker record, so a later restart or a changed default cannot
switch it; lost credentials fail the start, or that worker run, with a clear
reason.

Choosing another model sends the worker prompt and all of its tool output,
including file, shell and Git content, to that model's provider. The
capability does not expose this: `ext.subagents.wait` and
`ext.subagents.overview` only report the resolved `model` and `thinking`.

## Compatibility

Worker rows gain `model` and `thinking` without a version bump. A strict client
of an earlier build may fail closed on them after successful negotiation;
support matched client and backend builds. A client of an earlier build also
shows a `hush.subagent.results` entry as plain text and the merge input as a
user message; no capability gates core history entries.
