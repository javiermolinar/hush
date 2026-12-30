# Using Hush

See the [quick start](../README.md#install) for installation and login.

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

In the TUI, use `/threads` (`Ctrl+X S`) to browse the launch workspace and
`/threads-all` to search across workspaces. Use `/close` to hide the current tab
without stopping its run. See [work views](tui.md#work-views) for Git review
and plans, and [workspace paths](tui.md#workspace-paths) for `@` completion.

Use `hush acp` to continue the same thread from an ACP client. See
[ACP setup and limits](acp.md).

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
See [pane and thread view tools](agent-tools.md#pane-and-thread-view-tools) for supported placements and routing.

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
[delegates](agent-tools.md#delegates).

## TUI themes

Use `/theme` to preview a theme and Enter to save it. Esc reverts the preview.
See [theme configuration](tui.md#theme-configuration) for custom files,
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
LaunchAgent or Linux systemd user unit. If a Hush-managed backend is already
running for the default profile (for example one that the menu bar app started
on demand), install adopts it: it asks the backend to stop through the runtime
stop handshake and waits for the old epoch to disappear before claiming the
profile. If active runs do not finish within the bounded wait, install fails
and asks you to let them finish and retry; it never signals a process. A
profile locked by a store operation or cutover is still refused. The service
pins the Hush, Node, bundle, and keyring helper paths. On startup, the
supervised runner captures your login shell's
environment (`PATH` and environment variables) in memory without writing env
files to disk, falling back to `/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin`
on macOS or `/usr/bin:/bin` on Linux if the probe fails. Run
`hush service restart` to pick up shell configuration changes. It does not
enable Linux linger. Unlock the login Keychain or Secret Service before using
OAuth `/login` credentials. Check `hush service status` and
`~/.hush/logs/supervisor.log` for attention; reattach with `hush` or `hush --thread ID`.

Use `hush service restart` for a normal restart, `hush service pause` before a
supported store cutover, and `hush service resume` only after inspecting the
store. While installed or paused, Hush will not start a replacement on demand.
`hush service uninstall` removes the job without removing history or credentials.
Explicit sockets remain attach-only. To verify an install on the same format-1
store, keep its existing `allowLegacyStore` opt-in; service install does not
migrate the database. `hush service status --json` reports the same state for
scripts and status displays.

## Menu bar app (macOS)

The [macOS disk image](../README.md#macos-13-or-later) bundles the CLI, server and
Node.js runtime. Keep `Hush.app` in `/Applications` or `~/Applications`.
The bundled Node.js runs the backend only, not your project's commands.

Hush opens the setup wizard by itself the first time it runs from
`/Applications` or `~/Applications` with a step still missing, and **Set Up
Hush…** in the menu opens it again at any time. Opening the wizard automatically
installs or repairs the command line tool and required background service. It
never edits shell startup files without approval. Each step shows real state:

1. **Applications** — blocks automatic setup until `Hush.app` is in
   `/Applications` or `~/Applications`, not on a mounted image or an App
   Translocation path. **Move to Applications** copies the app there (into
   `~/Applications` when `/Applications` is not writable), replaces an older
   copy after sending it to the Trash, and relaunches Hush from the new location.
2. **Command Line Tool** — automatically creates `~/.local/bin/hush` as a link
   to this app. A link to another Hush.app's CLI or a standalone binary built
   from Hush's own CLI is replaced; any unrelated existing command is preserved
   and requires manual intervention.
3. **PATH** — detects your login shell (`fish`, `zsh` or `bash`) and proposes
   the exact guarded line or block it will add to `~/.config/fish/config.fish`,
   `~/.zshrc` or `~/.bashrc`, only if the directory exists and is not already
   on `PATH`. **Fix PATH** backs the file up first, is idempotent, and never
   touches a file it cannot parse. This edit is never applied automatically.
4. **Background Service** — automatically installs or repairs the LaunchAgent
   and waits for a running backend. Current services are resumed or restarted;
   incomplete services and definitions pinned to another Hush.app are repaired
   without discarding their ownership claim. If HushMenu itself is holding the
   backend, installation asks that backend to stop through the runtime stop
   handshake first, letting active runs finish. On success the wizard offers to
   turn off **Open Menu at Login** so the service is the only thing that starts
   the backend.
5. **Done** — a summary; opens a terminal running `hush auth status` or `hush`.

Each step is re-runnable and reads its state again from
`hush setup status --json` after running it. The same steps are available as
`hush setup status --json`, `hush setup cli`, `hush setup path [--dry-run]`,
`hush setup service` and `hush setup all`; every failure is one JSON object
with a stable `error` code and a readable `message`.

By default, Hush starts the backend on demand. **Open Menu at Login** controls
the menu icon separately. Before removing the app, run `hush service uninstall`
if installed and remove the CLI link if it points to this app.

The menu shows service status, active threads and threads that need attention.
Choose a thread to open it. It also opens Hush, restarts or resumes the backend,
checks for updates, and shows the service log. **Open In** picks Rex, Terminal,
iTerm, Ghostty or the default app for `.command` files. The menu reads state only
when you open it.

## Upgrade Hush

Release builds embed the backend inside `hush` (and on macOS `Hush.app` also
bundles `HushMenu` and Node.js), so upgrading replaces the CLI and server
together.

- Run `hush version` (or `hush --version`, optional `--json`) to see the installed version.
- Run `hush upgrade check` to query GitHub Releases (or `hush upgrade status --json`
  for the cached result without network I/O).
- Run `hush upgrade` (optional `--to vX.Y.Z`, `--json`, or `--no-restart` for
  standalone backends) or choose **Check for Updates…** / **Update to vX.Y.Z…**
  in the macOS menu bar app to download the release asset and `.sha256` sidecar,
  verify the checksum, confirm no agent runs are active, pause the user service
  (or restart a standalone backend), swap in the new installation, and resume
  the server. If resuming fails, the previous installation is rolled back.
  To send a prompt starting with `upgrade` or `version`, use `hush -- upgrade …`.

Interactive release TUI sessions check the local cache (`~/.hush/state/update-check-v1.json`)
once every 24 hours in the background and show a one-line notice in the V2
startup view when a newer stable release is available. Background checks are
disabled automatically when `CI` is set or with `HUSH_NO_UPDATE_CHECK=1`.

### Development builds

`mise run app:macos` builds `dist/macos/Hush.app` for development. Unlike the
DMG, this build needs the checkout’s backend and an external Node.js runtime.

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

## Configuration and local builds

[Codemode](agent-tools.md#codemode) is an optional host setting for batching workspace reads.
Configure [MCP servers](agent-tools.md#mcp-servers) in `~/.hush/mcp.json` on the backend host.

For a [release candidate](../CONTRIBUTING.md#release-candidates), use the GitHub Actions
workflow or run `mise run release` locally with [Mise](https://mise.jdx.dev/) and Python 3.
The local build writes `dist/release/<os>-<arch>/hush`.
