# TUI

The Go TUI is a view of durable work, not its owner. See [Thread model](thread-model.md)
for work and history, [Agent tools](agent-tools.md) for execution and trust, and
[the Go extension API](tui-extensions.md) for linked builds. Menus depend on
client options and negotiated capabilities. Preserve existing keys and workflows
unless the change explicitly replaces them.

## Current interactions

- `Ctrl+X` opens the leader immediately. `?` at an empty prompt opens the
  action palette. Add new actions to the shared registry with a leader path;
  show that path when a terminal intercepts a direct chord. Avoid bindings
  intercepted by Rex or Zellij (in particular `Ctrl+K`, `Ctrl+Z`, `Alt+[` and
  the default pane-navigation chords). Keep `Ctrl+O` for expanding details
  and show `Ctrl+X [` rather than `Ctrl+[` without keyboard disambiguation.
- Suggestions in the prompt take priority. `/` fuzzy-searches commands and
  skills; `/skill:` narrows to skills. `@` finds or browses workspace paths.
  Selecting a path or skill inserts it, not a submission. `/skills` browses
  trusted skill names, and **Show loaded context** lists instruction sources,
  not their contents. `/trust` reviews the exact directory; `/login` (`Ctrl+X i l`,
  in both v1 and v2) is a managed-local frontend operation that opens the OAuth
  provider picker and stores credentials in the OS keyring.
- `↑` and `↓` move between prompt rows, including wrapped rows, and recall
  earlier or later drafts at the edges. `Tab` completes first. Otherwise it
  cycles tabs, including those behind `+N`; `Ctrl+X ←` and `Ctrl+X →` move
  without completing. With no other open tab and an empty prompt, `Tab` can
  toggle the latest visible thought. `Shift+Tab` opens the thinking picker.
- Pasted text over 10 lines or 1,000 Unicode code points is represented by
  `[paste #N +L lines]` or `[paste #N C chars]` (line count wins). The marker
  is atomic for cursor movement, selection and deletion, and survives draft
  and history recall with its payload. Typed lookalikes are plain text.
  Submission, copy and external edit use the expanded, sanitized text.
  Reject paste or editor output above the 32 KiB expanded limit without
  changing the draft. A changed edit uses the same folding rules and can
  retain a marker for a shortened folded draft that still contains tabs.
- At the prompt, a second Esc within 2 seconds confirms Stop. Restore only
  local inputs confirmed withdrawn that fit, not inputs of unknown outcome.
  When connected and idle with an empty prompt, double Esc within 450 ms
  can open the fork picker. Dismissing a suggestion or panel does not arm Stop.
- With mouse capture, click to switch tabs, open `+N` and links, expand
  activity, copy code from its rule, or click `run` beside `copy` on shell code
  blocks to open a new pane and execute the command directly when a local
  multiplexer adapter is available. A `thread_read` call is summarized as
  `Read thread #N`, not a bare tool name. Middle-click closes a closable tab;
  drag selects and copies via OSC 52, and the wheel scrolls. Show `✓ copied`
  on the code rule, with a brief sweep when motion is enabled.

V2 is the default interactive UI; `--mode v1` selects the legacy shell. In V2,
`Ctrl+↑` and `Ctrl+↓` at an empty prompt move between user
turns. When no overlay is open, press `Ctrl+X` to open the bottom leader strip
and `Ctrl+X B` (even mid-draft) or `Tab` on an empty prompt to focus the
sidebar; press `r` on any thread row to rename it inline (`Enter` saves via
`intro` v2, `Esc` cancels), and `Esc` or `Tab` to return to the composer.
Spawned subagents render as cards in the conversation; click a spawned
card or press `Alt+F` at an empty prompt to open its live log. Click a merged
worker card to fold or expand the preview, or click **full report** to open it.
Click any tool burst, individual tool row, or live `codemode`/`bash` row
(`writing` or `running`) to expand or fold its code, command, and output inline.
Use `/detailed` (`Ctrl+X I V`, or **Tool details** in `/config`) to keep tool
calls and live output always expanded across sessions; `Ctrl+O` (`/details`)
still toggles both reasoning and tool details for the session.

### Work views

| Surface | Behavior |
| --- | --- |
| `/threads` (`Ctrl+X S`), `/threads-all` | Browse workspace groups by name, title or committed message text. Preview the focused row's latest committed prompt and reply (possibly unanswered) without opening it. Click **Copy ID** or press `Ctrl+Y` (`Ctrl+X I I` if intercepted) to copy the focused thread's ID without switching to it. `/close` hides a tab without stopping work. |
| `/archive` (`Ctrl+X V`) | Confirm hiding the current thread from the directory without deleting history or files. The thread stays open. Run `/archive` again while viewing it to unarchive it; reopen by ID if you’ve switched away. Active runs and compactions cannot be archived. |
| `/diff` (`Ctrl+X I D`) | Read-only comparison in the active thread's checkout, or against `HEAD` in a trusted local launch directory before the first thread. Enter opens a file; Tab in the list switches range when a file checkpoint is available. |
| `/worktree`, `/checkpoint`, `/rewind` | Create a separate checkout, mark a point in history or review a rewind. A rewind preview shows scope before confirmation. Closing a tab keeps its checkout. |
| `/plan` (`Ctrl+X I N`) | Browse this workspace, other workspaces and closed plans without creating a thread. Enter opens a plan; Space selects steps, or the focused step is the default. Enter runs here, `w` runs in a new managed worktree and switches to its thread. `Tab` switches step details; `h` opens history, where Enter opens a run's thread. `c` closes or reopens a plan of this workspace when allowed. |
| Plan activity strip (`Ctrl+X I K`) | Shows the oldest active run or latest retained run above the rule. It uses a glyph per step only if all fit and there are at most 20; otherwise use counts. On an empty prompt, `↑` peeks when offered and Enter opens the plan from peek or a stopped run. Esc backs out; typing dismisses peek and goes to the prompt. |
| Subagents badge (`Ctrl+X I G`) | Opens the latest worker roster, with each worker's resolved model and thinking level in its details. Enter or click a row to follow its public log: the worker's text and one `→ tool target` line per tool call, marked `· failed` when it failed. Esc returns to the roster. While the parent waits to merge, the live row says `Waiting for N subagents` and the prompt reads `queue ›`: Enter queues a new message behind the merge instead of steering, and the next run sees the results first. Merged results show one quiet line per worker with an `open log` link, which finds the log while the worker is in the roster, and the merge input shows as `Merging subagent results`. Spend adds recorded parent and subagent usage; `ctx` shows only the parent's context occupancy. |
| `/new-pane` (`Ctrl+X I E`) | Verified native adapters open a fresh attach-only Hush thread beside this one. Nothing is copied. A thread opened by ID as a tab from chat stays in the background; a conversation move can focus it. |
| `/pane` (`Ctrl+X I Y`) | Prefixes the draft for a pane-only request; it does not submit. Plain-language requests work without the prefix. |
| `/config`, `/model`, `/theme` | Settings can switch between thread and default scope with Tab; use `←`/`→` to cycle supported values and `u` to undo. `/model` changes this thread. Themes preview until accepted. |

Local sessions start in the launch workspace; use **Browse all workspaces**
or `/threads-all` for the store-wide view. Committed message search starts at
three characters. To start in a known workspace, use **+ New thread here**
or `Ctrl+X N` on one of its threads and choose a directory if needed. `/new`
at the prompt still uses the launch directory.

A plan from another workspace can be browsed but not selected, run or closed.
Done or already-running steps cannot be selected. Run and retry require the
consequence line to be visible; a new worktree run also requires the `w` hint.
Run here can create a thread at a fresh local prompt without changing the draft.
Retry an unconfirmed start with the same request. The activity strip shows
what that run reported, not the plan's current step statuses.

When Rex **Program Activity** is active, Hush suppresses its own terminal
progress and desktop notification escapes. See
[Rex activity and notifications](usage.md#rex-activity-and-notifications).

### Workspace paths

Type `@name` to fuzzy-search the active thread’s trusted workspace, including nested
files and the top-level `.github` directory. Other hidden names are excluded.
Use ↑/↓ to scroll through matches, or add a parent path term inside quotes
(e.g. `@"tempo.fork generator.go"`). Type `@` or `@dir/` to browse one directory at
a time. Tab or Enter completes the path without submitting. In a new local
session this works before your first message, without creating a thread. `@~/` browses the
backend’s home only after a separate `hush trust grant --scope home`, which does not
permit tool execution.

You can also type `~` or `~/` without `@` to browse the granted backend home.
Type `/` after other text (for example, `Read /`) to choose a granted location.
At the start of the prompt, `/` still opens the command menu; choose **Browse paths…**
to see the same locations. An absolute path inside the recorded workspace can
be completed directly. The `/` shortcut shows granted locations, not the
filesystem root, and browsing stays within those grants.

Git review and workspace path browsing use the [workspace grant](agent-tools.md#workspace-trust).

### Startup and recovery

The startup report is local scrollback, not a transcript entry or a modal.
The interactive CLI and linked attach example enable `tui.IntroOptions`.
Connection starts without blocking the prompt. A managed client can start a
missing backend; an explicit socket is attach-only. Show bounded connection
diagnostics while retrying. Observations update the report until first submit;
then it freezes, loses recovery controls, and scrolls with the transcript. A
thread created on first submit inherits the frozen report. The footer continues
to follow the active thread.

The optional [intro report](../protocol/v1/intro.md) supplies uptime, session
activity, skill counts and context sizing from the backend, without a watch per
conversation. Fallback counts are **listed**, not **open**. The context meter
uses the last measured same-model context, including while tool results or
user inputs are appended. With no applicable measurement, it estimates one
token per four UTF-8 bytes of prompt and tool declarations. Mark the estimate
`~` and omit the meter when the model window is unknown. Cumulative spend is
not context occupancy.

Show actionable failures separately from parked work; omit aborts, resets and
nothing-to-answer continues. Use the current report's retry, switch model and
dismiss controls, or `/retry` (`Ctrl+X B`), `/model` (`Ctrl+X M`) and `/dismiss` (`Ctrl+X X`)
for the active thread. Retry continues the exact failed run, not a
resubmission of its text. Switching
models does not retry; dismissal only hides the issue. Never surface raw
provider bodies. `/name` (`Ctrl+R` or `Ctrl+X R`) changes the Hush display title.

### Terminal links

Render validated URLs, `@` references, workspace paths in tool calls and file
names in inline code as OSC 8 links. Link `#PR` references only when the
embedder supplies `Options.RepositoryURL`. Exclude trailing punctuation; `@`
and `#` start a reference at a word boundary. Allow `http`, `https`, `mailto`
and validated workspace paths in Markdown links, not arbitrary schemes. Use
dotted underlines for file links and solid for web links. Under mouse capture,
open URLs in the browser and local files in `$VISUAL`, `$EDITOR` or the system
default, at the line when supported. Copy a remote file path instead of
opening it in a local editor.

## UI style and layout

- Use one left edge, normally two cells in. Give the user's message an
  accent bar and the agent plain prose. Separate speakers and tool bursts
  with a blank row. Fold tool bursts to one quiet row with committed counts,
  only the failure count in the error role, and the timestamp at the right.
  Wrap prose and detailed output; ellipsize one-line summaries and chrome.
- Keep live state, model and thinking effort, and changes on the rule above
  the prompt even when scrolled back. Drop optional hints whole before
  clipping input. The prompt wraps up to about a quarter of the screen, then
  scrolls. Below it show workspace, context and spend, then thread tabs with
  branch names when available, including a lone active tab. This workspace
  row is not an independent repo switcher.
- Dock panels and completions above the input rule. Grow upwards to about
  70% of terminal height, then scroll internally. `f` expands the dock where
  it is not filter input; never cover the composer. Draw only the focused
  layer. Overlays stack; accepting a sheet can replace it. Esc backs out one
  level, without sending input or acting on the layer beneath it.

### Shared menu shell

Use the shared component; do not add a floating or centered modal.

1. **Header:** title and scope or revision on the left, count or progress on the right.
2. **Body:** one line per list row, with a `›` cursor, a separate selection
   mark only for multi-select, a status glyph and short label. Use readable
   titles, not opaque IDs. Put the focused item's description, long reasons,
   prerequisites and evidence in details beside the list or below it when
   narrow. Forms and documents use a body; settings use a focused description
   instead of a detail pane.
3. **Consequence:** name what Enter will do now and what it affects (for
   example, `↵ Run 2 @ r1`). If unavailable, say why and take no action. An
   operation that requires reviewing scope must not be admitted when that
   scope is hidden.
4. **Keys:** show only applicable controls, including `esc back`. Preserve
   generic type-to-filter and Enter/Tab acceptance; Tab changes details,
   diff range or settings scope only where that workflow already uses it.

Keep body content before optional chrome at minimum height. Drop blank rows
before content on short displays. Cursor, selection and status must remain
independent. For new or migrated rows, use `✓` done, `◐` running, `○` pending,
`⏸` parked or blocked, and `✗` failed or stopped. Use the warning role for
attention and error for failure; distinguish a recorded success from a quiet
finished worker. A cancelled worker uses quiet `✗`. Preserve existing tab and
picker semantics unless migrating them explicitly.

### Typography and themes

| Level | Treatment | Use |
| --- | --- | --- |
| Strong | Bold, full brightness | Focused titles, primary actions, Markdown emphasis |
| Normal | Regular, full brightness | Agent answers and user messages |
| Quiet | Regular, lower contrast where readable | Reasoning, tool summaries, comments, timestamps, hints, rules |
| Live | Italic, accent | The pinned live activity line |

Do not bold whole rows, rely on bold alone for state, or underline nonlinks.
Reserve cursor shading or reverse video for focus; keep reasoning quiet and
folded by default. Use sentence case and short labels without trailing periods.
An error says what happened and what to do next.

Use semantic roles, not raw component colors or attributes. Derive Quiet and
roles with at least 4.5:1 contrast where measurable; fall back to regular
foreground rather than SGR faint. Omit fills without a reliable background,
truecolor or sufficient contrast. Keep the cursor mark visible without fills.
Intro gradients and terminal image pixels belong in their renderers, not
component chrome. Custom extension dialogs keep only sanitized foreground
and emphasis inside the shared shell.

### Theme configuration

Hush uses the terminal palette by default. Open `/theme` (or `?` → **Themes**) and use ↑/↓ or
click a row to preview it. The sample shows the active accent, link, status, and syntax colors.
Press Enter or click the row again to apply and save locally, or Esc to restore the previous theme
without saving.

Built-in choices are `aurora` (the main Hush theme: jade focus, campfire amber activity, mountain
blue subagents, pale sage `#EDF4EF` / ink navy `#10232E` sidebar), `panther`, `gruvbox`, `keanu`,
`kitt`, `rose-pine`, and `rose-pine-moon`. Each preset defines dark and light sets for the six
semantic accents, and Hush derives three progressive opaque sidebar fills (sidebar base, active
`open` workspace group, and selected row) from `accent` while keeping the main transcript
transparent to the terminal background. On a light terminal both Rosé Pine presets use Dawn.
Gruvbox and Rosé Pine use foreground adaptations of the MIT-licensed
[Gruvbox palette](https://github.com/ellisonleao/gruvbox.nvim) and
[Rosé Pine palette](https://github.com/rose-pine/rose-pine-palette)
([notices](../app/redistribution/THIRD_PARTY_NOTICES/INDEX.tsv)). Panther, Keanu, and KITT are Hush
interpretations of the palettes previewed in Crush.

Custom themes live in `~/.hush/themes/<name>.json`. Version 2 declares up to six semantic
accent colors, a surface, and a base. For example:

```json
{"version":2,"base":"auto","surface":"tinted","colors":{"accent":"#8b9df5","running":"#f59e42","warn":"#f9e2af","ok":"#a6e3a1","subagent":"#c69af7","err":"#f38ba8"}}
```

Built-in presets use the same six semantic accents (`accent`, `running`, `warn`, `ok`, `subagent`,
`err`) per polarity; link, cursor, live, and syntax roles derive from them and the terminal text
hierarchy automatically. Choose `transparent`, `tinted`, or `solid` for `surface`, and `auto`,
`dark`, or `light` for `base`. Auto uses the OSC 11 terminal background report. Solid panels use
that background color; Hush never changes the terminal background itself. In v2, DEC mode 2031
dark/light notifications trigger a fresh OSC 11 query, and focusing the pane queries again for
terminals without those notifications. Omit a color to use the default token.
The client raises measurable low-contrast roles to about 4.5:1 when it can emit RGB.

Use a lowercase name with letters, digits, hyphens or underscores (starting with a letter or
digit). Existing version 1 files with `base: "terminal"` and individual foreground roles still
load; **Copy starter JSON** copies the version 2 template.

Reopen `/theme` to load the file. A local JSON file takes precedence over a built-in theme
of the same name; `terminal` is reserved. `hush --theme NAME` overrides the saved choice for
that launch; `hush --theme terminal` always uses the terminal palette. If the
override is invalid, Hush reports the error and keeps the saved choice if it is valid.
Custom RGB needs truecolor and a reported background. If colors fall back to the terminal palette,
the picker title and the save notice say why. `NO_COLOR` suppresses custom colors and fills.

Fills can tint the tab band, focused rows, tool cards, inline code, and menu surfaces. In `/theme`, use ←/→ (or
click the **fills** row) to choose `auto` (on, except in Rex), `on`, or `off`. Enter saves the choice
with the theme in `~/.hush/state/ui.json`; `hush --fills MODE` overrides it for one launch. With fills off,
backgrounds stay unpainted.

## Model and effects

Use one top-level Bubble Tea v2 model. The update loop owns state; no I/O or
sleeps in `Update`. Commands and goroutines return messages, not model mutations.
Pass detached snapshots to callbacks, keep callbacks bounded, and route replies
to their original owner. `View` reads state apart from render caches and the
last frame used for hit-testing. Animate with `tea.Tick`: live effects tick at
20 fps only while visible; reduced motion still refreshes elapsed labels once
per second. Intro cooldown I/O stays off the loop, and intro ticks reuse the
composed frame outside the intro block. Native color capability controls
intro gradients; use stepped tones for ANSI256 or translucency and
monochrome for `NO_COLOR` or low color. The wave is omitted below 70 columns.
An embedder with its own output or renderer gets the static report when the
shell cannot verify the terminal and its starting size.

## Rendering and verification

- Render exactly one line per row, at most the terminal width. Below 40
  columns use one-cell margins and a short prompt label. Below 12 rows omit
  optional rule hints, status and tabs. Preserve the rule and prompt; docks
  can use the remaining transcript row at minimum size. Below 12 columns or
  three rows display a size warning instead.
- Visualize untrusted control characters (including ESC as `␛`) before
  generating terminal escapes. Measure, wrap, truncate and cut styled strings
  by cell with `x/ansi`, not byte or rune counts. Style segments independently
  across resets; use SGR and OSC helpers in hot paths rather than allocating
  a Lip Gloss style per segment. Hit-test the actual rendered tabs, spans and
  OSC 8 links; do not duplicate layout math in input handlers.
- Render only the visible transcript, lazily from the newest block back.
  Cache blocks by their render inputs (width, theme, expansion, images,
  speaker breaks and extension context as applicable). Invalidate folded
  bursts when results arrive. Composite overlays only over their rows and
  drop no-op mouse motion by effect, not by time.
- Goldmark parses Markdown; Hush lays it out and highlights code. During
  streaming, reuse the prefix to the last safe cut or lay out only the open
  code block's current line. A late reference definition can reinterpret
  earlier text: rerender the accumulated prefix in that case.

`View` runs after each message even with drawing capped at 120 fps.
`TestFrameBudget` covers p99 `Update` + `View` at 2.08 ms generally and 1 ms
for 1, 4 and 16 KiB typing, image-thread typing and replica streaming.
Linked streaming with 4, 16 and 64 KiB of inline links budgets 0.5 ms for
`View` alone. Late references are tested for full-render equivalence, not
that timing bound. Hosted CI reports timing misses; profile and add hot
paths to `perf_test.go` rather than relaxing budgets. See
[Contributing](../CONTRIBUTING.md#measure-the-fast-path).

For a UI change, cover new states in `TestFrameGeometry` and add an 80×24
snapshot. Check the anchored prompt, menu sections and independent cursor,
selection and status; verify transparent, tinted and solid surfaces in light
and dark palettes. See [visual checks](../CONTRIBUTING.md#visual-changes).
