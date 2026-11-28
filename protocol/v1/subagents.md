# Backend subagents (`subagents:1–2`)

The backend's [`subagent` model tool](../../docs/agent-tools.md#delegates)
starts workers for a parent turn or plan run. This capability only observes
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
  model-authored schema. Only assistant text is projected, not raw tool output, call arguments, or private
  reasoning. The retained tail is bounded to 16 KiB and a bounded window of child entries.
- `{type:"finished", workerId, status, detail?}` confirms a terminal worker; `status` is `ok`, `failed`,
  `cancelled`, or `timed_out` for results saved by older builds. Transport EOF without a terminal event isn't
  evidence of completion.

The parent's tool result uses the bounded committed public text, not uncommitted provider partials, and indicates
failure separately. Native print keeps stdout for the final parent answer.

## Thread overview (`subagents:2`)

Version 2 adds `ext.subagents.overview({threadId, after?})` and keeps `wait`. The overview passively returns
`{threadId, cursor, workers, usage}`. It uses the same replacement cursor semantics and keeps following the
parent after a submission settles. `workers` describes the latest turn with subagents. `usage` sums recorded
usage from all the thread's own subagents, including failures and cancellations, not just the latest turn. It
uses the same fields as core `state.usage`, which is still parent-only. Add the two totals for thread spend;
never add the same replacement update again. Neither total measures context window occupancy.

Worker rows are `{id, title, cwd, readOnly, status, usage, text, truncated, detail?}`. `id` identifies the worker
record, not a client-addressable thread. In addition to terminal statuses, active states distinguish starting,
waiting on the model, reading, running other tools, retrying, responding, and stopping. The log retains the
final committed public partial on Stop, but not abandoned retry attempts or private reasoning. The bottom-rule
badge opens this roster; selecting a worker opens its live log and recorded spend in the same dock.
