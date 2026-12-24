<p align="center">
  <img src="docs/assets/hush-banner.gif" alt="Hush" width="720">
</p>
<p align="center"><strong>Fast, durable coding agents in your terminal</strong></p>
<p align="center">
  <a href="https://github.com/javiermolinar/hush/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/javiermolinar/hush/ci.yml?branch=main&amp;label=CI" alt="CI"></a>
  <a href="https://github.com/javiermolinar/hush/actions/workflows/security.yml"><img src="https://img.shields.io/github/actions/workflow/status/javiermolinar/hush/security.yml?branch=main&amp;label=Security" alt="Security"></a>
  <a href="https://github.com/javiermolinar/hush/releases/latest"><img src="https://img.shields.io/github/v/release/javiermolinar/hush" alt="Latest release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/javiermolinar/hush" alt="License"></a>
</p>

Just another harness?

Yes, but this one’s mine.

Pi is minimal and reliable, but it felt too heavy and slow for my taste.
Adding vibe-coded plugins only made it worse.

Hush is a fast and reliable client-server harness for coding agents. The server runs your agents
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

From [GitHub Releases](https://github.com/javiermolinar/hush/releases), download
   `Hush-darwin-arm64.dmg` for Apple Silicon or `Hush-darwin-amd64.dmg` for Intel
   and the matching `.sha256` file.
If macOS blocks the first launch, [verify the download](CONTRIBUTING.md#release-candidates).
If you trust the source, go to **System Settings → Privacy & Security** and click
**Open Anyway** if it’s available.

The server starts on demand. To start it at login instead, see
[Install Background Service](docs/usage.md#menu-bar-app-macos).

### First run

Hush reads your model providers from the env vars. Use `/login` to sign in and `/model` to choose a model. Only trust
workspaces you know: tools run with the server user’s permissions. You can
change your decision with `/trust`.

## Hush is fast

**37 ms to start typing in the first terminal. 29 ms in the eighth.**

![Median time to type in the newest terminal. At eight conversations, Hush took 29 ms, Crush 88 ms, Claude Code 119 ms, Goose 124 ms, Pi 220 ms, Codex 291 ms and OMP 917 ms.](docs/assets/time-to-prompt.png)


## Hush scales

Hush used less memory than Pi and OMP with one to eight conversations open.
From three to eight, it even beat Rust-based harnesses like Codex and Goose.

![Total physical memory across all open clients. From one to eight conversations, Hush grew from 72 to 186 MiB, Goose from 41 to 271 MiB, Codex from 38 to 334 MiB and OMP from 206 to 1,871 MiB.](docs/assets/total-memory.png)

## Hush on Terminal-Bench

**Hush passed all 61 matched runs and averaged 52.92 seconds per task.**

![Pass rate and mean agent time per task: Hush 100% in 52.92 s, Goose 98.36% in 65.29 s, OMP 98.36% in 67.94 s, Pi 95.08% in 86.25 s and Crush 86.89% in 57.07 s.](docs/assets/pass-rate-vs-time.png)

**Hush had the lowest estimated cost per task: $0.02363.** We averaged token
costs over the 60 matched runs with usage data for all five harnesses.

![Mean estimated cost per task: Hush $0.02363, Pi $0.02439, Goose $0.02703, OMP $0.03553 and Crush $0.03784.](docs/assets/pass-rate-vs-cost.png)

## Learn more

- [Using Hush](docs/usage.md) · CLI, panes, services and the macOS menu bar app
- [Threads and subagents](docs/thread-model.md) · history, delegation, worktrees and plans
- [Terminal UI](docs/tui.md) · controls, themes and Git review
- [Agent tools](docs/agent-tools.md) · permissions, skills and MCP
- [Contributing](CONTRIBUTING.md) · build from source and run tests

[MIT license](LICENSE)
