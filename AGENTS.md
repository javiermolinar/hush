# AGENTS.md

hush is a Go TUI and headless CLI backed by Pi Durable. Treat Pi and Crush as references, not code sources.

Build and test per [CONTRIBUTING.md](CONTRIBUTING.md). Read the guide relevant to your change:

- [Thread model](docs/thread-model.md): history, delegates, plans and checkouts.
- [Agent tools](docs/agent-tools.md): tool profiles, workspace trust, context, skills and pane routing.
- [TUI](docs/tui.md): existing interactions, [UI style](docs/tui.md#ui-style-and-layout), loop ownership and rendering. Read the style section before changing UI. Keep `Update` nonblocking, never send raw model or tool text to the terminal, and preserve current bindings unless the task changes them.

See also the [Go TUI extension API](docs/tui-extensions.md), [native protocol and headless I/O](protocol/v1/README.md), and [backend operations and pinned Durable references](backend/README.md).
