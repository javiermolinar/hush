# Reference backend

The installable `hush` binary [embeds the backend](../README.md#build-and-verify-the-installable-binary).
For development or a manually managed backend, build with `npm ci --ignore-scripts` and
`npm run backend:bundle`. Run the entry with Node.js 22.19.0 or later. Keep the generated
`hush-backend.mjs.wasm-pack` beside the entry; the installable Hush binary embeds both:

```sh
node dist/hush-backend.mjs --data-dir /path/to/private/hush --cwd /path/to/project
```

The resulting Unix socket is `<data-dir>/hush.sock` (mode 0600). The directory must belong to the caller and have mode
0700; a missing directory is created with that mode. The default Hush profile is `~/.hush/` on
the backend host; `--data-dir` defaults to `~/.hush/runtime/`. The profile may hold
`credential-store`, `auth.json` and `models.json`; the files must be private and owned by the user.
Hush uses Pi AI's built-in model catalog and OAuth flows with its own credential files.
It discovers additional OpenRouter chat models as described below. It does not
install Pi, read Pi resources or load project-local `.hush/` settings.
Hush does not read or migrate Pi stores or session files.
A manually started process prints one JSON ready record to stdout. The Go CLI can instead start a detached backend for
its default socket, with an internal startup pipe and no stdout/stderr inheritance. It waits for a compatible `hello`.
Managed Hush launches use a private Node compile cache under `~/.hush/backend-cache/`, separate
from the store. With the cache available, the launcher extracts fresh embedded bytes to a
stable path keyed by the bundle and Node version, then removes the extracted files after startup.
A successful managed start keeps the current cache generation and the two most recently used prior
generations. Older recognized entries are removed in bounded batches; unrelated files are left alone.
Hush falls back to temporary extraction if the cache is unavailable. Set `NODE_DISABLE_COMPILE_CACHE=1`
to disable caching.
Normal storage is `history.sqlite`; the separate kernel-owned SQLite lock prevents simultaneous writers. A competing
launcher waits for the lock holder's socket, and a restart can recover work and remove a verified stale socket under the lock.
The app stays up while clients, runnable work, or deadlines exist. Once all three are absent for `--idle-ms`
(default 600000), it closes the Harness and releases the lock. SIGINT/SIGTERM close it explicitly. The negotiated
[`runtime:1` capability](../protocol/v1/runtime.md) provides the same orderly shutdown through `hush stop`; the next
managed CLI command can start the replacement. `hush restart` does both for the managed local backend and waits for
`hello` from the replacement. Use `hush service restart` if the login supervisor owns the backend. `hush.log` records
fixed lifecycle/error labels, not prompts, provider errors or credential material.

Flags include `--cwd`, `--data-dir`, `--model provider/id`,
`--idle-ms`, and `--faux` (local scripted test model). `--config <file>` reads a JSON
object with the same option names without leading dashes; explicit flags win.
See [Agent tools](../docs/agent-tools.md) for available tools, workspace trust,
[MCP server configuration](../docs/agent-tools.md#mcp-servers), Codemode, prompt sources and skills. See [Thread model](../docs/thread-model.md)
for titles, managed worktrees, schedules and checkpoints.

## Pi Durable references

Use the pinned [spec](https://github.com/earendil-works/pi/blob/v1.10.0/packages/durable/docs/spec.md)
as the authority on Durable behavior. See the [README](https://github.com/earendil-works/pi/blob/v1.10.0/packages/durable/README.md)
for concepts and APIs, and the [changelog](https://github.com/earendil-works/pi/blob/v1.10.0/packages/durable/CHANGELOG.md)
for version changes. `node_modules/@earendil-works/pi-durable/` includes the matching README and changelog
after dependency setup. Follow the [Pi upgrade workflow](../CONTRIBUTING.md#upgrade-pi-dependencies)
when changing the pin.

## Standalone store compatibility and restore

A new standalone runtime initializes a format-2 `store-profile`. Its logical
store ID and generation are lowercase UUIDv4 values. The manifest binds to
`history.sqlite` by device and inode and to `history.identity`, a hard link that
reserves the inode. **Never open the alias in SQLite.** The database header
carries `application_id` `0x48555348` (`HUSH`), separate from Durable's schema.
Hush checks this binding under the writer lock, before SQLite opens history or
Hush removes a stale socket. It does not adopt a Pi database, a bare SQLite
file, or an incomplete bootstrap. Hush does not automatically change the store
profile format. Pi Durable 1.10.0 migrates its own SQLite schema from 2 to 3 on
open. Back up the quiesced runtime before the first start with the new backend;
older backends cannot reopen the migrated database.

To keep using an existing format-1 store with the current backend, add
`"allowLegacyStore": true` to the private backend-host `~/.hush/settings.json`
and restart. This opt-in applies only to the default managed standalone runtime
with no recorded cutover. Before opening history or removing a stale socket,
Hush checks the binding and validates the Durable schema, document versions and
persisted task definitions on a private temporary copy including any WAL. An
incompatible store is still refused. The original format, store ID and generation
stay the same; this is not a cutover or a guarantee that older builds can handle
work written by the current backend. Fresh stores still use format 2.

The operator runbook describes the managed cutover between these pinned builds.
`hush store inspect` reports the exact target bundle SHA-256 and the on-disk
phase; compare that SHA-256 with the release evidence. An upgraded backend is
not a substitute for that target and cannot open a store bound to its gate.

| Source build | Target build | Runtime and scope |
| --- | --- | --- |
| [Pinned standalone candidate](../docs/standalone-release-baseline.md), exact `eec512d5…c21f` Linux arm64 executable; Hush format 1 | Same target bundle for preparation, activation and subsequent managed startup; Hush format 2, registry `hush-standalone-2` | Node 22.19.0 for preparation, private local Linux arm64 default `~/.hush/runtime` only; Pi Durable 1.6.0 SQLite schema 2 on both sides |

Use the [operator runbook](../docs/store-cutover.md) to check the exact pair,
quiesce launchers, recover an interrupted cutover, and attach fresh clients.

The format-1 allowlist includes built-in `pi.generation` v3, `pi.tool` v4,
`pi.compaction` v1, and the pinned standalone coding-tool and document registry.
Unrecognized tasks, wake definitions, profiles, runtime artifacts, and managed
worktrees are not supported sources. Providing the pinned executable verifies
its bytes, not the provenance of an arbitrary database.

The writer interlock stays in place. An incompatible marker fences legacy
launchers; the target additionally requires a matched gate in
`~/.hush/store-cutover/`. The predecessor database snapshot is retained there
with its manifest, not as a runnable clone. It does not copy credential files,
Git worktrees, or other external files; it does not redact transcript contents.
The pinned predecessor has no `hush stop` command. Its writer must exit before
preparation; cutover refuses a live owner. Do not copy a database over the
active file, move the runtime aside, start a backup as another store, or edit the
gate. Before the gate a supported restore changes generation; after the gate
or if the phase is unknown, preserve both stores and recover forward. Normal
restart keeps both identity values; restoring never permits reuse of prior
history anchors or submission keys. This is not protection against a same-user
process rewriting files or a whole-filesystem rollback that also rolls back
the outside gate.

The [store identity wire capability](../protocol/v1/store-identity.md) keeps
these storage identities separate from the backend's fresh `hello` epoch.

## Host-local provider login

In a managed local Hush TUI, use `/login` to choose a provider, then `/model`
to select a model. From a shell on the backend host, use `hush auth login PROVIDER`,
`hush auth status PROVIDER`, or `hush auth logout PROVIDER`. Omitting `PROVIDER`
still targets `openai-codex` for all three commands.

| Provider ID | Sign-in |
| --- | --- |
| `openai-codex` | OpenAI Codex: browser or device code |
| `anthropic` | Anthropic (Claude): browser or copy code |
| `openai` | OpenAI (ChatGPT): browser |
| `github-copilot` | GitHub Copilot on GitHub.com: device code |
| `kimi-coding` | Kimi Code: device code |
| `meta` | Meta: device code |
| `openrouter` | OpenRouter: browser |
| `radius` | Radius public gateway: browser or device code |
| `xai` | xAI (Grok): device code |

These are the OAuth flows Hush exposes from the bundled Pi AI. Configure API keys and other
credentials separately on the backend host. Standalone `models.json` supports
`providers` with a built-in provider ID, or custom chat models using a Pi AI API
and an HTTP(S) endpoint. A provider-level `api` applies only to entries in `models`;
it does not change the API of built-in models. `modelOverrides` adjusts individual entries
without dropping untouched thinking levels, image limits, cache lifetimes, or sampling settings.
Use literal values or `$VAR` / `${VAR}` for configured API keys and headers.

The private UTF-8 file accepts `//` and `/* ... */` comments. Token limits must be positive integers.
Hush does not allow executable `!command` values, Pi extension providers, or custom `oauth` entries
(including `"radius"`); the built-in Radius login is unaffected. If the file is invalid, Hush reports
the field where possible without logging values. An existing store opens read-only: browse history
and receipts, but fix the file and restart to resume work. Hush never sends requests to a fallback
endpoint in that state. On a new profile, startup refuses to create a store until the file is fixed.

The equivalent bundle commands are
`node dist/hush-backend.mjs auth login|status|logout [PROVIDER]`.
There is no socket auth method. Login requires a TTY and writes to the selected
Hush credential store. It shows browser or device instructions only on the login
terminal; manually pasted codes and redirect URLs are not echoed. Cancel before
the provider exchange commits to keep the previous login. Logout removes the
selected Hush credential locally; it does not revoke the provider session or
remove separately configured alternatives. Status does not validate tokens with the provider.

### OpenRouter catalog refresh

For the standard OpenRouter endpoint, a persistent backend with OpenRouter credentials
checks the public Pi model catalog in the background at startup and every four hours.
After a failed check it retries in five minutes. Hush sends the credential only to
OpenRouter to check which models the account can use. New chat models appear when
you reopen or search `/model`.

Discovery adds entries rather than removing installed models. Local `models.json`
overrides apply once their model is known. The private `~/.hush/openrouter-models.json` cache stores
public model metadata, not account-specific prices or limits. If the cache is lost,
Hush retains saved OpenRouter selections and lets you browse history or select
another model. It rejects work with an unavailable selection instead of switching models.

Set `HUSH_MODEL_CATALOG_OFFLINE=1` in the backend environment to disable only the
catalog network requests. A provider-level OpenRouter proxy is not probed and does
not use this cache. `--no-session` may read the cache but never refreshes it.

### Choose the store

The default for compatibility is `file`, which uses private `~/.hush/auth.json`.
To use the OS keyring, finish auth operations and stop the Hush daemon (SIGTERM
the matching backend or wait for idle shutdown). While still on the old store,
run `hush auth logout PROVIDER` for each credential you want to remove. Do not
remove the whole `auth.json` if it contains credentials you need to keep. Existing
backups are not scrubbed. Then select the new store and sign in again:

```sh
(umask 077; mkdir -p "$HOME/.hush"; printf 'keyring\n' > "$HOME/.hush/credential-store")
chmod 600 "$HOME/.hush/credential-store"
hush auth login
```

Use `file` in the same selector to switch back, with the same stop/logout steps.
There is no migration, mixing, or automatic fallback. A running backend
refuses new credential reads if the selection changes; restart it to adopt
the new setting.

Keyring mode keeps one complete OAuth record per provider and Hush profile on
the backend host. Existing Codex records remain readable without migration.
It uses the backend account's default Keychain on macOS and an unlocked Secret
Service in its local Linux D-Bus session. Start Hush from that account/session. Hush does not start, unlock or
prompt for a keyring; when it is inaccessible, unlock or authorize access in
the OS and retry `hush auth status`. A manually started Node backend in
keyring mode needs `HUSH_KEYRING_HELPER` set to the trusted absolute path of
the installed `hush` binary. Managed starts and `hush auth` set this themselves.

A private SQLite lock coordinates credential changes across processes in the same profile.
File-backed writers also take the legacy `auth.json.lock` used by older Hush builds, so an in-flight
refresh can finish before a newer writer reads or changes the record. Neither lock contains credentials.
The keyring avoids plaintext Hush token files and their backups; it is not a sandbox for tools
running as the backend user.

For standalone input admission, the active daemon checks the selected model against current
credentials, after checking for an existing keyed receipt. Missing auth returns a static
`invalid_request` diagnostic without admitting a new input. Continue and Intro retry also
check before admission. The provider runtime independently reads credentials when it starts
an actual request. Logout does not cancel a provider request whose auth was
already resolved. An invocation-private backend can read a current bearer but
does not refresh or write either store.

After `npm run backend:bundle`, run the loopback OAuth/generation and terminal fixture with
Python 3, Go and Node available:

```sh
(cd app && HUSH_TEST_BACKEND="$PWD/../dist/hush-backend.mjs" go test ./internal/headless -run 'Test(ParseLocalAuth|CodexAuthLoopback)$')
```

To exercise the real keyring from an unlocked local session, use the opt-in
fixture. It uses synthetic credentials, a loopback provider, temporary Hush
profiles, and removes the fixture keyring entries. Run it on macOS and Linux
(Secret Service available), with Node.js 22.19.0 and Python 3:

```sh
npm run backend:bundle
go build -o /tmp/hush-keyring-fixture ./app/cmd/hush
HUSH_TEST_KEYRING_BINARY=/tmp/hush-keyring-fixture node --test app/test/keyring.test.mjs
```

## Standalone configuration

In [`/config`](../docs/tui.md#work-views), the Default scope sets the model and
thinking effort for new threads. `display.reasoning: "expanded"` shows supplied
live and historical reasoning without expanding tools; `"folded"` retains the
Ctrl+O behavior. Defaults take effect without a backend restart when saved
through `/config` and live in the backend host's private `~/.hush/settings.json`.

```json
{
  "defaultProvider": "openrouter",
  "defaultModel": "moonshotai/kimi-k3.1-pro",
  "defaultThinkingLevel": "high",
  "display": { "reasoning": "expanded" }
}
```

The file must remain owned by the user and mode `0600`. Existing unrelated keys are preserved.
Reasoning display cannot recover empty or redacted provider reasoning. Other already-connected
clients reload the setting on their next configuration read or restart rather than receiving a push.

## Invocation-private backend

Run with `--no-session --socket /private/one-invocation/hush.sock`, in a fresh caller-owned directory with mode 0700.
Do not supply a data directory or reuse a socket path. It serves a new MemoryStorage and exits after the last client
disconnects. Coding tools are disabled in this mode so there is no tool spool, image cache, or independent
tool process to leave behind. No transcript database, backup, or backend log is opened. A hard kill can leave the
empty socket file; the invoking client owns the private directory. Hush credentials are read without changes to the profile.
A private invocation requires a current OAuth token: it does not rotate and discard single-use
refresh tokens. Use a normal Hush run or sign in again if the token needs refresh. With `--faux`, auth is always in memory.

The Go CLI starts its own bundle with `--parent-stdin`. This internal flag is valid only with `--no-session`.
The child holds the read end of a lifetime pipe; EOF shuts it down even if the CLI died before connecting.
The pipe never carries prompts or replies. The CLI reaps the child and removes the directory on normal exit.

Run `npm run backend:check` under Node 22.19.0. It uses temporary Hush profiles and local provider fixtures.
The backend also boots without node_modules under the official Node 22.19.0 Linux image with the network disabled.
