<p align="center">
  <img src="docs/assets/hush-banner.gif" alt="Hush" width="720">
</p>
<p align="center"><strong>Fast, durable coding agents in your terminal</strong></p>

Just another harness?

Yes, but this one’s mine.

Pi is minimal and reliable, but it felt too heavy and slow for my taste.
Adding vibe-coded plugins only made it worse.

Hush is a client-server harness for coding agents. The server runs your agents
and keeps their history. You can close the terminal without stopping the work.

Start a task on your workstation, then SSH into it from your laptop. Run `hush`
in the same project and open `/threads` to pick up where you left off.

[Pi Durable](https://github.com/earendil-works/pi/tree/v1.11.0/packages/durable)
powers persistent threads and subagent delegation.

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

If macOS blocks the first launch, [verify the download](CONTRIBUTING.md#release-candidates).
If you trust the source, go to **System Settings → Privacy & Security** and click
**Open Anyway** if it’s available.

The server starts on demand. To start it at login instead, see
[Install Background Service](docs/usage.md#menu-bar-app-macos).

### First run

In Hush, use `/login` to sign in and `/model` to choose a model. Only trust
workspaces you know: tools run with the server user’s permissions. You can
change your decision with `/trust`.

## Hush is fast

**40 ms to start typing in the first terminal. 32 ms in the eighth.**

![Median time to type in the newest terminal. At eight conversations, Hush took 32 ms, Crush 106 ms, Goose 131 ms, Claude Code 153 ms, Codex 300 ms and Pi 366 ms.](docs/assets/time-to-prompt.svg)

Hush used less memory than Pi with one to eight conversations open.
From three to eight, it even beat Rust-based harnesses like Codex and Goose.

![Total physical memory across all open clients. From one to eight conversations, Hush grew from 74 to 182 MiB, Goose from 40 to 258 MiB and Codex from 36 to 310 MiB.](docs/assets/total-memory.svg)

## Learn more

- [Using Hush](docs/usage.md) · CLI, panes, services and the macOS menu bar app
- [Threads and subagents](docs/thread-model.md) · history, delegation, worktrees and plans
- [Terminal UI](docs/tui.md) · controls, themes and Git review
- [Agent tools](docs/agent-tools.md) · permissions, skills and MCP
- [Contributing](CONTRIBUTING.md) · build from source and run tests

[MIT license](LICENSE)
