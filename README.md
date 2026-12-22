<p align="center">
  <img src="docs/assets/hush-banner.gif" alt="Hush" width="720">
</p>
<p align="center"><strong>A quiet TUI for durable agents</strong></p>

Closing a terminal shouldn’t cancel the run. Hush keeps the work in a separate
[Pi Durable](https://github.com/earendil-works/pi/tree/v1.11.0/packages/durable)
backend. Open `/threads` when you come back and pick up the same conversation.

<a name="build-and-verify-the-installable-binary"></a>

## Install

Unpack `hush-<os>-<arch>.tar.gz` for your machine. From the directory containing
`hush`:

```sh
mkdir -p "$HOME/.local/bin" && install -m 755 ./hush "$HOME/.local/bin/hush"
```

Run `~/.local/bin/hush` in your project. The local TUI asks before trusting a new
workspace for tools, `@` file browsing, and Git. You can choose **Not now** and
change your mind with `/trust`.
Type `/login` to choose an [OAuth provider](backend/README.md#host-local-provider-login), then use `/model` to select a model. The binary embeds the backend. You need Node.js 22.19.0 or newer, but not a separate Pi installation.
[Codemode](docs/agent-tools.md#codemode) is an optional host setting for batching workspace reads.
Configure [MCP servers](docs/agent-tools.md#mcp-servers) in `~/.hush/mcp.json` on the backend host.

For a [release candidate](CONTRIBUTING.md#release-candidates), use the GitHub Actions
workflow or run `mise run release` locally with [Mise](https://mise.jdx.dev/) and Python 3.
The local build writes `dist/release/<os>-<arch>/hush`.

## Pick up a thread

Pass a prompt with `hush --print '...'` or
`hush -- '...'`, or pipe it to `hush` on stdin. Unknown commands aren’t sent
as prompts. `--json` formats native command output; Pi's JSON/RPC modes,
profile, and session files are not supported.

To start a durable thread without waiting for the answer, use `hush -p --no-wait
--json 'Review the working-tree changes. Do not edit files.'`. The receipt contains
`threadId`, `submissionId`, and `requestId`. Open that thread with `hush -t ID`
(`--thread ID`) or find it under `/threads`. The run does not depend on a view
being open. Use `hush thread list` to list threads and `hush thread archive -t ID`
or `hush thread unarchive -t ID` to change their archive status.

This is from a run against Hush’s scripted test model. I restarted the backend
between the first prompt and `thread list`.

```console
$ hush trust grant --cwd .
$ hush --print 'Check the release notes'
Faux: Check the release notes
$ hush thread list
7  done  "Check the release notes"
1  idle
$ hush --thread 7 --print 'Now check the install instructions'
Faux: Now check the install instructions
```

In the TUI, use `/threads` (`Ctrl+X S`) to browse the launch workspace and
`/threads-all` to search across workspaces. Use `/close` to hide the current tab
without stopping its run. See [work views](docs/tui.md#work-views) for Git review
and plans, and [workspace paths](docs/tui.md#workspace-paths) for `@` completion.

Use `hush acp` to continue the same thread from an ACP client. See
[ACP setup and limits](docs/acp.md).

## Open terminal panes

In a verified local Rex or cmux terminal, ask in chat. No slash command is required:

- “Open a new side pane” opens an idle terminal on the right.
- “Run `npm test` in a pane below” opens a command pane.
- “Open a fresh Hush thread in a side pane” opens an independent conversation on
  the same running backend. `/new-pane` (or `ctrl+x i e`) is a direct shortcut.

Hush opens panes in the active thread's trusted working directory. A pane opening
does not mean its command started or passed. If placement is unconfirmed, inspect
instead of repeating the request. Threads are not tied to panes. To start work in another thread and open it, ask in
chat, for example: “Review these changes in a fresh thread and open it on the
right.” Hush submits the new thread's prompt first, then opens that thread by ID.
Ask for a tab to open it in the current TUI without switching away. A tab works
in a verified local Hush TUI without a multiplexer; a split requires an adapter.
See [pane and thread view tools](docs/agent-tools.md#pane-and-thread-view-tools) for supported placements and routing.

## Rex activity and notifications

Hush reports its open threads to Rex’s **Program Activity**. A run stays working
while tools or subagents are pending. Only an explicit input or permission prompt
reports as blocked. Rex controls alerts in **Settings → Notifications → Program
Activity**. To get alerts only for blocked, failed, or completed work, keep
system notifications off for **Working**; its tab indicator can stay on.

## Request a code review

Ask in chat, for example: “Have a subagent review my uncommitted changes.” The
model starts a read-only subagent with file reads and, when the repository root
is trusted, read-only Git (`status`, `diff`, `show`, `log`). Its findings return
to the turn that asked; nothing is pinned, approved or verified. See
[delegates](docs/agent-tools.md#delegates).

## TUI themes

Use `/theme` to preview a theme and Enter to save it. Esc reverts the preview.
See [theme configuration](docs/tui.md#theme-configuration) for custom files,
contrast fallbacks and fills.

## Restart the local backend

Run `hush restart` to shut down the local backend and wait for its replacement.
If it isn’t running, this starts it. `hush restart --open` also opens the TUI;
add `--thread ID` to reopen a specific thread. Restart keeps stored threads and
history. Open TUIs retry while the server is down and reconnect after verifying
the same store. Panes pinned to a single backend instance must be reopened.
Explicit sockets (`--socket` or `HUSH_SOCKET`) are attach-only. For an installed
user service, use `hush service restart` instead.

## Keep the backend running after exit

Run `hush service install` as the desktop login user to opt in to a macOS
LaunchAgent or Linux systemd user unit. Stop any manually started backend first
with `hush stop`. The service pins the Hush, Node, bundle, and keyring helper
paths. On startup, the supervised runner captures your login shell's
environment (`PATH` and environment variables) in memory without writing env
files to disk, falling back to `/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin`
on macOS or `/usr/bin:/bin` on Linux if the probe fails. Run
`hush service restart` to pick up shell configuration changes. It does not
enable Linux linger. Unlock the login Keychain or Secret Service before using
OAuth `/login` credentials. Check `hush service status` and
`~/.hush/supervisor.log` for attention; reattach with `hush` or `hush --thread ID`.

Use `hush service restart` for a normal restart, `hush service pause` before a
supported store cutover, and `hush service resume` only after inspecting the
store. While installed or paused, Hush will not start a replacement on demand.
`hush service uninstall` removes the job without removing history or credentials.
Explicit sockets remain attach-only. To verify an install on the same format-1
store, keep its existing `allowLegacyStore` opt-in; service install does not
migrate the database. `hush service status --json` reports the same state for
scripts and status displays.

## Menu bar app (macOS)

`mise run app:macos` builds `dist/macos/Hush.app`, a menu bar app with the `hush`
CLI inside it. Copy it to `/Applications` and open it. The menu shows whether the
service is running, how many threads are active, and which threads need attention;
choose one to open it. It also opens Hush, restarts or resumes the backend, and
shows the service log. **Open In** picks Rex, Terminal, iTerm, Ghostty or the
default app for `.command` files. The menu reads state only when you open it.

To update a development install, let active runs finish, quit Hush from the menu
bar, and run `mise run app:macos:install` from the checkout. It builds the backend
and app, replaces `/Applications/Hush.app`, and restarts the login service if it
was running. This disconnects open clients. The task refuses to replace an app
with a service pinned elsewhere, and leaves an already paused service paused.
Reopen Hush after the update.

To register the login service for a development install, run
`/Applications/Hush.app/Contents/MacOS/hush service install --backend "$PWD/dist/hush-backend.mjs"`
from the checkout. The app is signed ad hoc, so Login Items shows a generic icon;
a Developer ID signature would show the Hush icon.

## What it won’t do

A scheduled run can’t fire while the backend is down. A new thread worktree starts
from committed `HEAD`, not your uncommitted edits. It’s not a sandbox: the agent’s
tools run with the backend user’s permissions.

## Reference guides

- [Thread model](docs/thread-model.md): history, checkouts, delegates and plans.
- [Agent tools](docs/agent-tools.md): execution, grants, prompt context and pane routing.
- [TUI](docs/tui.md): interactions, UI style and rendering.

[MIT license](LICENSE)
