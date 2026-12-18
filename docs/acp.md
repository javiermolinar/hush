# Connect Hush to an ACP client

Hush exposes Agent Client Protocol (ACP) v1 from the same persistent backend as
its TUI and CLI. An ACP session is a view of a Hush thread, not a copy of the
transcript or a separate Pi session. Multiple clients can attach to one thread.

## Connect over stdio

Install `hush` and configure your ACP client to launch `hush acp` over stdio.
Use the absolute path to `hush` if it is not on the client's `PATH`. Starting
the local backend requires Node.js 22.19.0 or newer on the client's `PATH`.

`hush acp` relays between the client's stdio and the private Hush Unix socket.
The default managed backend starts as usual. `HUSH_SOCKET` or `--socket` selects
an attach-only local socket; the relay never replaces an unavailable or
incompatible listener. If the backend lacks `acp:1`, fails to respond, or the
socket changes during startup, the relay exits without forwarding client data.

Run the client under the same OS account and Hush home as the TUI or CLI.
Configure the provider and model in Hush with `/login` and `/model`. Hush checks
workspace trust before accepting a prompt, even if it won't need tools. ACP
cannot grant trust. For a workspace you trust, run on the backend host:

```sh
hush trust grant --cwd /path/to/project
```

## Continue a thread

1. List sessions in the ACP client (`session/list`). Hush lists unarchived,
   ownerless threads with committed chat and an existing working directory.
   The client can filter by `cwd`. Empty threads are not listed but can still
   be loaded by their ACP session ID.
2. Open a session (`session/load`) using its ID and working directory. Hush
   replays committed public chat before sending live updates. To start a new
   Hush thread instead, use `session/new`.
3. Send a prompt. If a turn is active, the ACP input joins the same run at its
   next steering boundary. Native Hush can also steer a turn started over ACP.
   Both clients see subsequent committed updates, and each submission keeps its
   own receipt.
4. Return to the thread in Hush with `/threads` or `hush --thread ID` using its
   native thread ID from `hush thread list`. Closing the ACP client or relay
   does not stop admitted work.

After a relay or backend restart, load the same session again. Hush reconciles
ACP's durable request journal by request key and does not automatically resubmit
an admitted prompt.

## Current limits

- An ACP client can withdraw its own queued input or cancel a run containing
  only its own placed input. It cannot selectively cancel a placed input in a
  shared run; Hush leaves the run active.
- There is no separate follow-up-queue mode for ACP prompts. An active turn uses
  steering semantics.
- Updates contain committed public user and assistant text, not speculative
  streaming, private reasoning, raw tool or provider payloads, or internal
  maintenance entries.
- Hush uses its own tools and permissions. It does not connect to or run
  client-supplied MCP servers or log or persist their configurations.
- ACP prompts accept text and bounded resource-link references. The adapter
  does not read those resources on the client's behalf. Other rich content is
  rejected before admission.
- Client filesystem and terminal delegation, client-side permission requests,
  session modes and commands, and remote ACP transport are not implemented.

See [ACP transport discovery](../protocol/v1/acp.md) for the native capability
and connection boundary.
