# Thread model

A thread is the unit of durable work. Pi Durable stores conversations, inputs,
transcript entries and tasks. Hush gives ownerless conversations a directory,
views and a tool policy. See [Agent tools](agent-tools.md) for what the model
can do, [TUI](tui.md) for controls, and [protocol v1](../protocol/v1/README.md)
for the wire contract.

| Concept | Meaning |
| --- | --- |
| Thread | An ownerless conversation with a fixed backend working directory. It can be opened, forked or archived. |
| Turn | A run in a thread. It can take more than one placed input, as when a user steers it. |
| Delegate | A fresh conversation owned by a worker task under the calling tool. Its result returns to the parent turn. A code review uses a read-only delegate. |
| Plan | A store-wide document with numbered revisions and a workspace. A thread can run its steps; a plan never owns a thread. |
| View | A TUI tab, split or other client attached to a thread. A view is not a thread owner or a run. |

## History, views and discovery

- A submit receipt means the input was admitted, possibly queued. It does not
  mean the model answered. Track the exact submission to learn its outcome;
  an idle thread or lost connection is not settlement.
- Committed history and live state are separate. Core forks inherit an
  inclusive prefix of history; later entries are independent. Forking a
  transcript does not snapshot or restore files.
- Opening or closing a view never submits, stops or deletes work. Archive
  changes directory visibility only. An archived thread remains attachable
  by ID; Hush refuses to archive an active run or compaction.
- The [thread directory](../protocol/v1/thread-directory.md) indexes recent
  committed chat, not tool output or reasoning. It can group and search
  linked worktrees and Git subdirectories together using the Git common
  directory. That group is a browse scope, not a trust grant or a plan workspace.
- An explicit title wins. By default Hush derives a provisional label from
  the first prompt and a settled topic from the first completed exchange,
  without a model call. `--thread-title-model provider/model` (or the same key
  in backend config) opts into a best-effort title request with bounded prompt
  and answer excerpts, no tools, instructions or image bytes. A claimed
  attempt is not replayed after restart.
- Delegates are not threads the user can attach to or fork. The observer
  exposes a bounded public log and separate usage, not the child's private
  reasoning, tool arguments or raw tool output. To continue from findings,
  use an ownerless thread, not the worker's conversation. Ordinary client
  disconnection does not cancel work; stopping the parent stops its workers.
  Interrupted workers are not replayed after a backend restart.

## Checkouts

The thread's working directory stays fixed. A `cd` inside a shell command
changes neither the thread nor its policy. Working in another checkout means
using another thread.

- Git review uses the thread's checkout. With `gitDiff:2`, a verified local
  launch directory can be reviewed against `HEAD` before the first thread
  exists. The backend requires the [workspace grant](agent-tools.md#workspace-trust).
- `/worktree`, `hush thread new --worktree`, plan `w` and
  `thread_start({worktree: "new", …})` allocate a thread before Git writes.
  Hush creates a managed worktree under the private data directory on a new
  `hush/…` branch from committed `HEAD`; it copies no uncommitted changes and
  does not switch or merge the original checkout. The data directory must be
  outside the source checkout and its Git directory. The source's subdirectory
  must exist in `HEAD`. After verifying the new checkout, Hush grants its
  corresponding directory at the same scope as the source. A failed allocation
  can leave a thread or checkout to inspect; Hush does not delete it or assume
  it is safe to reuse. Closing and archiving do not clean it up.
- A branch name selects an existing checkout of the same repository. Its
  root needs a separate live grant, and its working files, including
  uncommitted edits, are already there. Selecting it neither creates nor
  resets it. `new` is reserved in `thread_start`.

### Start or move a conversation

[`thread_start`](agent-tools.md#thread-and-plan-tools) submits a self-contained
first prompt to a separate ownerless thread and returns its IDs after
admission. Omit `worktree` to use the current directory. An ordinary start
uses host defaults and an empty transcript. `history: true` keeps the current
model and thinking effort and forks at the entry immediately before the
triggering input, across fork ancestry. It never includes that input. If
there is no predecessor, it starts with an empty transcript and the receipt
omits `history`.

A model can read another thread's public chat with `thread_read`, not its own.
It pages committed user and assistant text, shows a tool call by name only and
never reasoning, tool arguments or tool output. Only an ownerless, unarchived
thread whose current directory the caller's workspace grant covers is
readable, and every refusal looks not-found. The page is rechecked against the
grant and the directory's identity before release, so a replaced checkout or a
revoked grant yields nothing. See [agent tools](agent-tools.md#thread-and-plan-tools).

The source transcript records allocation and admission separately. If the new
thread is used before admission or the selected branch is no longer checked
out, Hush does not submit the first prompt. Inspect the reported thread before
trying again. A move attempts to focus the new thread through the submitting
TUI after admission. Its receipt omits `opened` without an eligible route,
reports `false` for a declined open and `"unknown"` if it cannot confirm the
effect. [Opening a view](agent-tools.md#pane-and-thread-view-tools) never retries
an unknown outcome or resubmits the prompt.

## Checkpoints and schedules

Bookmarks identify a transcript entry. A file checkpoint also pins committed
Git `HEAD`, not uncommitted files. Preview is read-only. Confirmation can fork
the transcript only or restore files into a **new** checkout; it never resets
the original. The file rewind path does not inherit a working-directory grant.
Use the [rewind receipt](../protocol/v1/checkpoints.md) after an interruption;
a changed or incomplete checkout is left for inspection.

[Scheduled occurrences](../protocol/v1/scheduling.md) are explicit background
inputs to a fixed thread. They follow up rather than steer a busy thread. The
backend must be running to dispatch; a late or unavailable occurrence may
need a decision. The default late grace is 15 minutes (`--schedule-late-ms N`
or `"schedule-late-ms"` in backend config). This is not a timer for provider
retries or tools and does not install an OS service.

## Plans

- Save or revise a plan from chat; saving does not authorize implementation.
  Revisions are immutable and a save must match the current revision. Each
  step has a self-contained prompt, optional earlier prerequisites and an
  optional delegate specification, whose `model` names another installed model
  for that step's worker. Prerequisites give context, not an execution gate. A
  step without a delegate runs inline.
- The plan workspace is the **effective backend working directory** used at
  save time. The catalog can show plans across the store, but Run here needs
  a thread in that exact workspace. A plan in another workspace is read-only
  there. Run in a new worktree takes a source in the plan workspace and starts
  an independent thread; it copies neither the transcript nor working edits.
  Before setup, Hush tries a separate model request with the plan and selected
  step titles to name the new thread and branch. The plan title is the fallback.
- One selection submits one turn pinned to a revision. A step can be in only
  one active selection; running is not a step status. A selection can include
  at most five delegated steps. Inline delegates and retries share that budget.
- Step statuses are `pending`, `done` and `blocked` (with a reason). They
  follow step IDs across revisions; removed steps drop their status. Done is
  final for a retained ID. Use a new ID to redo it. A plan is complete when
  every step is done. A blocked step can be selected again.
- The model reports outcomes for selected steps. A delegate's conclusion is
  input to the report, not the status itself. An unreported step has no
  outcome for that run and retains its prior plan status. The run record
  keeps its own outcomes, revision, thread and submission, even if the plan
  changes later. Retry an uncertain admission with the same request key and
  selection. To retry a settled run's unfinished work, reselect the steps;
  Continue does not replay it.

The [plan protocol](../protocol/v1/plan.md) covers the wire and legacy data
conversion. There is no current plan-draft mode, thread binding, scoped run
or separate review workflow. Old plan and review notices remain readable as
text; retired task definitions let stored work drain without re-executing it.
