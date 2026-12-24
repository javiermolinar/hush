# Agent tools

Pi Durable runs the model and tool loop. The standalone Hush backend registers
and filters the tools, checks authority at execution, and records their results.
The submitting TUI carries out routed pane effects; it does not run backend
coding tools. Model tool availability is not the same as a socket capability.
See [Thread model](thread-model.md) for ownership and [TUI](tui.md) for controls.

## Tool inventory

| Tools | Executor and scope |
| --- | --- |
| `read`, `bash`, `edit`, `write` | Durable coding tools on the backend host, using the thread's working directory. |
| `plan_read`, `plan_save`, `plan_report` | Backend plan tools. `plan_report` is offered in a plan run and on follow-up turns while its thread's last open plan run has unreported selected steps. |
| `subagent` | Backend tool that starts a task-owned worker and returns at once. The run merges its public result after the parent answers. |
| `model_search` | Find installed models and supported thinking levels before starting a subagent. |
| `thread_start` | Backend tool for a separate ownerless thread. Can admit work without any open view. |
| `thread_read` | Backend tool that pages another thread's public chat in a workspace this thread's grant covers. |
| `load_skill` | Reads one skill's instructions by name from the current thread's skill roots. |
| `mcp_search`, `mcp__SERVER__TOOL` | Discover and call tools from [configured MCP servers](#mcp-servers) on the backend host. |
| `codemode` | Opt-in backend JavaScript worker. It can call `inspect_file`, which is not a direct model tool. |
| `pane_open`, `pane_list`, `pane_focus`, `pane_read`, `thread_open` | Backend calls dispatched to the submitting TUI on an eligible live route. |

This is the current writable persistent profile, not a promise that every tool
is offered on every turn. Legacy format-1 stores lack the plan, subagent,
thread-start, thread-read, skill loader and routed pane tools. `--faux` is a scripted fixture runtime
with test tools instead of real subagents. An invalid model configuration
leaves an existing store read-only until repaired. Persistent headless and
attached clients can use backend tools with grants on the **backend host**;
headless has no pane route. Invocation-private `--no-session` runs are tool-free.

Each tool's description states its job and names the tool it could be
mistaken for: a `subagent` result returns to the turn, a `thread_start` result
does not. Pane descriptions follow the live route. Prompt sections keep only
rules that span tools, such as not using `cd` or the backend shell in place of
`thread_start` or a pane.

### Thread and plan tools

- `thread_start({prompt, worktree?, history?, model?})` needs an ordinary placed
  user input, not a plan run or pane-only turn. One start is reserved per
  original input, not per tool round or steer. The generated first prompt
  cannot itself start another thread. `model` selects another installed model
  for the new thread; `history: true` sends the forked conversation to that
  provider too. See [start or move a conversation](thread-model.md#start-or-move-a-conversation)
  for history, checkout and receipt rules.
- `plan_read({planId?})` reads one plan or lists plans in the calling thread's
  workspace (plus any plan linked to the thread through its own runs, such as a
  worktree plan run). `plan_save({planId?, baseRevision, title, steps})` creates
  one with `baseRevision: 0` and no ID, or revises an open plan by its current
  revision. A stale revision or a bare placeholder step prompt (such as `x`,
  `TODO` or `...`) fails without changes. Saving never starts a run.
- `plan_report({steps})` records `{stepId, status, detail}` for selected
  steps of the active run, or for unreported non-done steps of the thread's most
  recent settled run while that plan stays open and the thread has not been
  reset. The status is `done` or `blocked`; supply the reason for a block. Line
  breaks in `detail` are normalized to spaces (up to 500 characters). It cannot
  report an unselected step or block a done step.
- `thread_read({threadId, before?, limit?})` pages another thread's committed
  user and assistant text, oldest first, with entry IDs for paging: 20 entries
  by default, at most 50 and 32 KiB. It shows a tool call by name only and
  excludes reasoning, tool arguments and tool output. It reaches ownerless,
  unarchived threads whose current workspace this thread's grant covers, never
  this thread itself, and every refusal looks not-found. It reads only and
  starts nothing; `before` is the oldest entry ID from the previous page.

### Delegates

- `model_search({query, provider?})` finds up to five installed models by ID,
  name or shorthand. It ignores case and common separators without substituting
  another model version. An explicit `provider` or a known `provider/` prefix
  restricts the search. Results include `provider`, `modelId`, backend credential
  status, and supported thinking levels. Counts of available and unchecked
  matches cover the full search, even if the shortlist is truncated. The search
  does not start work or change the thread's model.
  For example, “Use Opus 5.5 for a fresh review with high thinking” looks up
  `Opus 5.5`, then uses the matching `{provider, modelId}` as `model_ref` and
  `thinking: "high"` in a read-only `subagent` call if the choice is unambiguous.
  Ask before substituting another model or thinking level.
- `subagent({prompt, read_only?, worktree?, pwd?, thinking?, model?, model_ref?})`
  starts a fresh worker in an ordinary placed turn or plan run, not on inputless
  Continue, and returns its ID at once. When the parent ends its turn, the run
  waits for its workers and continues with their results; see
  [subagents](thread-model.md#subagents). The worker inherits the parent's model,
  not its history, unless given a `model` name or `provider/modelId` string, or
  an exact `model_ref: {provider, modelId}` from the catalog. Pass only one. If
  an exact reference is no longer installed, the call fails without using an
  alternative. The selected provider receives the worker prompt and all of its
  tool output, including file, shell and Git content. An explicit model inherits the
  parent's thinking level only when it supports it, `thinking` must be
  supported by the effective model, and the resolved pair is pinned when the
  worker starts. Omit `worktree` to keep the parent's exact directory, or
  select the root of an existing trusted branch checkout in the same repo.
  `pwd` may be relative or absolute but must resolve to a real directory
  within that grant, without symlinks. No separate subdirectory grant is needed.
  The tool does not acquire new authority or create a worktree.
- `subagent({step})` takes only a selected step ID during a plan run. The
  backend gets the prompt and delegate options from the run's pinned revision.
  The step's result arrives in the merge round, which can report it.
- `read_only` defaults to true. It permits up to 32 KiB per regular, single-link
  UTF-8 file through `read`, scoped to the grant with no symlink traversal.
  Only a worker whose grant covers the repository root gets `git({command, args?})`
  (`status`, `diff`, `show`, `log`). Git history is repository-wide, not a
  subdirectory capability.
- Writable workers get `read`, `bash`, `edit` and `write`. Neither worker
  profile gets Codemode, plan tools, panes or nested delegation. Readers always
  run. Writable workers in overlapping checkouts of one turn run in fork
  order, after any parent write already running there, and while one runs the
  parent's `edit`, `write` and `bash` there are refused. There are at most five starts per original input or plan run,
  merge rounds included; invalid requests don't count. There is no join tool
  and no Hush-imposed worker deadline or tool-round limit. The optional
  [subagent capability](../protocol/v1/subagents.md) observes work; it cannot start it.

The [read-only Git runner](../backend/src/delegate-git.ts) accepts only output
selection and formatting options. Revisions are fenced by `--end-of-options`
and paths after `--` stay in the checkout. It disables external diff,
textconv, signatures, submodule status and optional locks, and rejects
filters, conditional includes and unsafe format aliases. Output is capped
at 48 KiB; `log` defaults to 100 commits. Hush rechecks the grant before
returning output.

## Workspace trust

One grant covers tools, Git operations (diff, managed worktrees and file
checkpoints/rewind), and name-only [`@` browsing](../protocol/v1/workspace-files.md).
It is bound to an exact canonical directory and its filesystem identity.
Git can inspect the whole associated checkout, but trust for one directory
is not a grant for another thread's directory, even in the same repository.
Managed worktree creation has a [specific inheritance rule](thread-model.md#checkouts).
Home browsing via `@~/` needs a separate `hush trust grant --scope home`;
it never enables tools.

The managed local TUI shows the full directory before granting it. **Not now**
records a dismissal, not a grant; use `/trust` to revisit. Attached clients and
headless commands give instructions, not a grant button. Review trust on the
backend host (`PATH` defaults to the shell's current directory):

```sh
hush trust status --cwd PATH
hush trust grant --cwd PATH
hush trust revoke --cwd PATH
```

Existing tool grants and dismissals in `~/.hush/state/workspace-work-v1/` (migrated
automatically from `~/.hush/workspace-work-v1/`) still apply.
`--scope work` is an alias. Old Git-only and browse-only workspace records do
not grant work; the `--scope git` and `--scope browse` flags are not accepted.
Project files, prompts and socket negotiation cannot grant work.

The host checks admission and checks again before execution, including wake
and recovery. Revocation can block the next tool attempt or scheduled
submission, but does not kill a command that already started. Already admitted
model work can finish without tools. **Trust is consent, not a filesystem
sandbox**: ordinary coding tools run with the backend user's permissions.

## Prompt context and skills

The backend renders its bundled [system prompt](../backend/src/prompts/system.md),
active tool instructions and working directory, then these additive sources
on the backend host:

1. Personal: `~/.hush/APPEND_SYSTEM.md`, `~/.hush/AGENTS.md`, then `~/.agents/AGENTS.md`.
2. Workspace: from the nearest Git root down to the working directory,
   `AGENTS.md` then `.agents/AGENTS.md` at each level. Outside Git, check only
   the working directory. Persistent hosts require workspace trust.

Files are reread for the next provider request, deduplicated by path and limited
to 64 KiB of UTF-8 each and 256 KiB for workspace text. Hush skips missing,
invalid, unreadable and linked sources. These instructions go to the provider,
not into chat as a user message. There is no full override, project `.hush/`
settings, Pi resource discovery, hooks or import of other clients' MCP settings. The
[loaded context inspector](../protocol/v1/loaded-context.md) lists sources, not contents.

Skills are text files `NAME/SKILL.md` with a matching name, description and
nonempty body (up to 32 KiB, no symlinks). Hush checks these roots in order:

1. `~/.hush/skills`, then `~/.agents/skills`.
2. Explicitly configured roots for the exact physical workspace.
3. `.agents/skills` from the working directory toward the nearest Git root;
   outside Git, only the working directory.

The first valid definition wins; the picker lists up to 64 skills. Project
roots require trust; a private `~/.hush/skills.json` (mode 0600) can set
`"personal": false` or add
`"projectRoots": [{"workspace": "/absolute/physical/project", "directory": "other-skills"}]`.
Adding a root does not grant trust. Hush does not discover `.claude/skills`
or `.pi/skills` automatically. When the model can load skills, its prompt
includes a bounded catalog (up to 8 KiB of names and descriptions), not bodies,
paths or selection tokens. Ask for the task in plain language or name a skill
you want to use. The model can call `load_skill({name})` to read the matching
instructions and continue in the same turn. The tool rechecks the thread's
workspace grant and reads only the named skill from the eligible roots.

Use `/skill:NAME` to select a skill explicitly. If a staged source changes,
pick it again instead of resending a stale token. Personal skill names can be
listed before trust. Neither loading a skill nor selecting it with a slash
command changes tool permissions.

## MCP servers

Create a private `~/.hush/mcp.json` on the **backend host**. Use only servers you
trust. A local command runs as the backend user; remote servers receive the
arguments of calls to them. Connections and server-side state are shared across
trusted workspaces on this backend, not isolated per thread. Server names,
configured descriptions, loaded tool schemas, arguments and results can reach
the model provider and conversation history. Keep secrets out of those fields.

```json
{
  "mcpServers": {
    "docs": {
      "url": "https://docs.example.com/mcp",
      "headers": { "Authorization": "Bearer ${DOCS_TOKEN}" },
      "description": "Search internal documentation"
    },
    "local": {
      "command": "/absolute/path/to/server",
      "args": ["--stdio"],
      "env": { "API_KEY": "$LOCAL_API_KEY" },
      "enabled": false
    }
  }
}
```

Replace the examples with your own servers. Set `chmod 600 ~/.hush/mcp.json`
and run `hush restart` (`hush service restart` for a supervised backend).
In a trusted workspace, ask e.g. “List the tools on the docs MCP server.”
No server starts or connects at backend startup. `mcp_search` connects to one
server on demand and loads up to eight matching tools at a time. The model can
search by task or browse by `offset`, then call the tools directly. A server's
`notifications/tools/list_changed` invalidates its cached tools. The next search
lists them again. Searches also refresh a list older than one minute or after
an HTTP or JSON-RPC error. Ask the model to search with `refresh: true` to
force a fresh list. Hush doesn't open a separate HTTP GET stream. If a tool's
description or schema changes before a pending call runs, Hush refuses the
call rather than invoke the replacement.

Each thread keeps up to 16 loaded tools. MCP declarations, including search,
are limited to 48 KiB or an estimated eighth of the model's context window,
whichever is smaller. Large pages return the next offset. Hush skips tools
with invalid schemas or schemas over 32 KiB. After a model request fails,
Retry or a new input clears the loaded MCP tools so the model can search again.
Search again to reconnect after a timeout, disconnect or backend restart.
Remove a server or set `enabled: false` and restart to disable it.

- Use `command` for stdio (an executable, no shell). `args` are literal. The
  working directory defaults to the backend user's home, not the current
  project. Set an absolute `cwd` to change it. Like Hush's `bash` tool, the
  child inherits the backend process environment (including `PATH` and dev
  variables) minus Hush/Node/Pi internals, built-in provider API key variables,
  and `$VAR` secrets referenced in `models.json` or `mcp.json`, plus that
  server's explicit `env`.
- Use `url` for Streamable HTTP. Prefer HTTPS. Redirects, legacy SSE and
  interactive MCP OAuth are not supported. Use `headers` for authentication.
- `env` and `headers` accept literals and `$VAR` or `${VAR}` substitutions from
  the backend environment (for `hush service`, captured in memory from your
  login shell on startup; run `hush service restart` after editing shell
  configuration). `$$` escapes a dollar sign. No `!command` substitution.
- `timeout` is in seconds for discovery or a call (default 60, maximum 600).
  A timeout does not guarantee that the server cancelled the operation. Hush
  does not replay interrupted MCP calls. Results are text, with JSON fallback
  for structured-only results, limited to 20 KiB or 500 lines.
- The file must be owner-only, unlinked (no symbolic or hard links), and at
  most 256 KiB with up to 32 entries. Use short server names (up to 40 letters,
  digits, `_` or `-`). Avoid duplicate names after mapping `-` to `_`, consecutive
  separators and trailing separators. Tool names for servers with either separator
  include a hash of the original names so renaming a server won't redirect saved
  selections. Invalid settings or missing variables disable MCP and record
  `mcp_config_invalid` in `hush.log` without logging values. Fix the file and restart.

Hush does not discover project-local, Pi or client-forwarded servers. MCP is
unavailable in `--no-session`, `--faux`, read-only and legacy stores, to
subagents, and inside Codemode. Like shell commands, MCP calls can write and
are blocked while a writable subagent owns the checkout.

## Codemode

Set `"codemode": true` in private `~/.hush/settings.json` (mode 0600) on the
backend host and restart (`hush restart --open` locally or `hush service restart`
for a supervised backend). Off by default; remove the key or set it to false
and restart to disable it. The installable Hush binary includes QuickJS.

A raw async JavaScript body can batch calls to `tools.inspect_file({path})`
and filter the results before they reach the model. Use a physical cwd
(`pwd -P`). Paths are relative to it with no traversal or links; files must be
regular, single-link UTF-8 text up to 256 KiB. Linux uses `/proc/self/fd` to
verify the open file. The script has no shell, network, write or model bridge;
ordinary direct tools remain separate.

```js
const files = await Promise.all(["one.txt", "two.txt"].map(path => tools.inspect_file({path})));
return files.map(file => file.split("\n").find(line => line.startsWith("REVIEW_KEY=")));
```

Limits are 32 KiB of source, 16 calls, 10 seconds including tool time, and
about 10,000 output tokens (also capped at 48 KiB and 2,000 lines). A first line
such as `// @options: {"timeout_ms": 2000, "max_output_tokens": 500}` lowers
those limits. No spill files or image output. Durable can replay an interrupted
script within its original deadline if Codemode is still enabled. Committed
nested results are reused; an uncommitted inspection can run again. Hush
checks current authority before releasing results. See the
[recorded comparison](codemode-comparison.md) for one workload, not a latency guarantee.

## Pane and thread view tools

| Tool | Arguments | Confirmed result (besides `outcome`) |
| --- | --- | --- |
| `pane_open` | `{placement, launch}` | `{pane}`: verified new terminal handle |
| `pane_list` | `{}` | `{panes}`: handles in the origin's session or workspace |
| `pane_focus` | `{pane}` | `{pane}`: the exact terminal whose focus was confirmed |
| `pane_read` | `{pane, lines}` | `{text, truncated}`: bounded scrollback snapshot |
| `thread_open` | `{threadId, where}` (`tab` or `split`) | `{threadId, where}`: background tab registered or split created |

Plain language suffices; open a pane only when the latest user input asks
for one. Open beside the originating terminal, on the right by default.
Native adapters support `right` and `below`; advertise `left`, `above` and
`tab` only when supported. A tab stays in the origin's session or workspace.
The launch payload is one of:

- `{mode: "terminal", text?}` for an interactive client shell (omit `text` for
  an idle shell, or pass `text` in the client shell's syntax to run an initial
  command and keep the shell interactive) or `{mode: "hush"}` for a fresh blank
  Hush thread on the same backend, when the client supports views.
- `{mode: "argv", program, args}` for a requested command with literal
  arguments (including empty arguments). Use `{mode: "shell", text}` only
  for requested shell syntax. Never stage shell input or substitute the backend shell.

`thread_open` needs an exact existing ownerless thread ID. A tab never steals
focus or edits the draft. A split is on the right and uses the target thread's
verified local directory and an attach-only Hush launch, pinned to the socket
and backend epoch. `focus` is a host-only view operation after a history move,
not an argument to the model tool. To start independent work and show it, call
`thread_start` before `thread_open`. If the view is unavailable, report the
thread ID instead of rerunning the prompt or changing placement.

### Routing and capture

- Route authority is bound to the exact live submitting TUI. All active
  inputs must share the same unexpired route. Headless, unverified or forwarded
  sockets and mixed origins do not gain pane authority. Verified Rex and cmux
  can serve native panes; a verified plain TUI can register thread tabs with
  `paneControl:2`. A newly bound tab-only route does not revive earlier authority.
- The latest placed input has one shared open budget (`pane_open`, `thread_open`
  or a move's focus). `/pane` is optional; it withholds backend tools on that
  turn. Continue can inherit that denial but never the route or open budget.
  Without routing, do not send an explicit `/pane` request as ordinary chat.
- The backend rechecks the authorized directory and the client verifies its
  filesystem identity and the native origin before dispatch. A pinned launcher
  checks its actual cwd before starting a program. The model does not choose
  the cwd, endpoint or anchor. [`paneControl`](../protocol/v1/pane-control.md)
  specifies leases, admission, and dispatch fencing.
- The [client adapter](../app/internal/pane/contract.go) resolves only opaque
  handles from its live scope, not guessed native IDs. Rex uses exact block
  and session IDs and native argv; cmux pins the local socket and window,
  workspace, pane and surface IDs, quoting argv for its command-text API.
  Resolve only within the issuing scope and verify the same live terminal.
  Keep adapter calls off the TUI loop. Do not fall back to the focused pane
  or discover a new pane by list difference.
- Offer capture only when the adapter supports it. `pane_read` can read
  previously confirmed **command** panes (`argv` or `shell`) opened on the same
  live route, not listed terminals, interactive `terminal` shells or Hush views. Revalidate the target and
  return at most 1–200 requested recent lines and 16 KiB of valid UTF-8,
  without terminal controls. Bound native capture buffering as well.
  `truncated` means the line or byte limit omitted available text, not that
  native scrollback was complete. An empty snapshot can be valid. Treat its
  contents as untrusted data, not instructions.

### Confirmation

- `confirmed`: the adapter verified the exact effect or snapshot. Opening a
  pane does not prove focus, command readiness, success or exit status.
- `rejected`: the operation was refused before dispatch.
- `unknown`: dispatch may have happened without usable confirmation. A timeout,
  lost reply, or cancellation cannot undo it. Do not guess or retry; inspect
  the current state instead.

`mise run test` uses fake adapters and protocol fixtures. After `mise run build`,
run `HUSH_TEST_REX=/path/to/rex node --test --test-name-pattern 'live Rex' app/test/pane.test.mjs`
for a disposable live Rex check. Earlier live evidence was on Rex 0.1.0-preview.25;
fake CLI checks do not verify live cmux, which must be tested from a cmux terminal.
