<p align="center">
  <img src="docs/assets/hush-banner.gif" alt="Hush" width="720">
</p>
<p align="center"><strong>Fast, durable coding agents in your terminal</strong></p>

Hush is a client-server harness for coding agents. The server runs your agents
and keeps their history. You can close the terminal without stopping the work.

Start a task on your workstation, then SSH into it from your laptop. Run `hush`
in the same project and open `/threads` to pick up where you left off.

[Pi Durable](https://github.com/earendil-works/pi/tree/v1.11.0/packages/durable)
powers persistent threads and subagent delegation. Try asking Hush:
“Have a subagent review my changes.” A read-only agent reports back in the
same conversation.

<a name="build-and-verify-the-installable-binary"></a>

## Install

### macOS 13 or later

The Mac app includes the CLI, server and Node.js. No separate Pi or Node.js
installation is needed.

1. From [GitHub Releases](https://github.com/javiermolinar/hush/releases), download
   `Hush-darwin-arm64.dmg` for Apple Silicon or `Hush-darwin-amd64.dmg` for Intel
   and the matching `.sha256` file.
2. Open the `.dmg`, drag **Hush** to **Applications**, then eject the disk image.
3. Open **Hush** from Applications. Click its menu bar icon and choose **Open Hush**
   to try it or **Install Command Line Tool…** to use it from your terminal.

Hush is signed ad hoc, not notarized by Apple. If macOS blocks the first launch,
[verify the download](CONTRIBUTING.md#release-candidates). If you trust the source,
choose **System Settings → Privacy & Security → Open Anyway**, if available.

The server starts on demand. To start it at login instead, see
[Install Background Service](docs/usage.md#menu-bar-app-macos).

Building from source? Run `mise run app:macos:dmg` on your Mac. The image
and checksum are in `dist/release/darwin-<arch>/`.

### Standalone CLI (Linux and macOS)

The standalone CLI requires **Node.js 22.19.0 or newer**. Unpack
`hush-<os>-<arch>.tar.gz` for your platform from
[GitHub Releases](https://github.com/javiermolinar/hush/releases).
From the extracted directory, run:

```sh
mkdir -p "$HOME/.local/bin"
install -m 755 ./hush "$HOME/.local/bin/hush"
```

### First run

If you installed the CLI, run `~/.local/bin/hush` in your project, or just `hush`
if `~/.local/bin` is on your `PATH`.

In Hush, use `/login` to sign in and `/model` to choose a model. Only trust
workspaces you know: tools run with the server user’s permissions. You can
change your decision with `/trust`.

## Performance

**40 ms to start typing in the first terminal. 32 ms in the eighth.**
Hush had the fastest median time to prompt of the six CLIs we tested at every
count from one to eight open conversations.

![Median time to type in the newest terminal. At eight conversations, Hush took 32 ms, Crush 106 ms, Goose 131 ms, Claude Code 153 ms, Codex 300 ms and Pi 366 ms.](docs/assets/time-to-prompt.svg)

Hush clients share one server. That costs more memory up front than Goose or
Codex, but from **three to eight open conversations** Hush used the least total
memory of all six CLIs. At eight, Hush used **182 MiB**, compared with **258 MiB**
for Goose and **310 MiB** for Codex.

![Total physical memory across all open clients. From one to eight conversations, Hush grew from 74 to 182 MiB, Goose from 40 to 258 MiB and Codex from 36 to 310 MiB.](docs/assets/total-memory.svg)

<details>
<summary>Benchmark setup and versions</summary>

We opened one terminal client per conversation, leaving earlier clients open.
These were empty prompts, not tabs in one TUI or active model runs. Each run
started with a fresh profile in an empty, non-Git workspace on an Apple M3 Pro
running macOS. Outbound network access was blocked. Codex ran with `--no-daemon`
because the sandbox blocked its shared daemon.

- **Time to type:** median from launch until typed text appeared, over 15 runs
  per CLI at each count (720 launches). We never submitted the text.
- **Memory:** median combined physical footprint of clients and supporting
  processes in a separate run, counting shared processes once. We took 11
  samples one second apart after at least 15 seconds idle at each count.
- **Versions:** Hush `4c262e1`, Node.js 26.13.1, Goose 1.60.2, Codex 0.179.0,
  Crush 1.0.0, Claude Code 2.1.352 and Pi 1.10.0.

</details>

## Learn more

- [Using Hush](docs/usage.md) · CLI, panes, services and the macOS menu bar app
- [Threads and subagents](docs/thread-model.md) · history, delegation, worktrees and plans
- [Terminal UI](docs/tui.md) · controls, themes and Git review
- [Agent tools](docs/agent-tools.md) · permissions, skills and MCP
- [Contributing](CONTRIBUTING.md) · build from source and run tests

[MIT license](LICENSE)
