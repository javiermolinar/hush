# TUI V1/V2 consolidation contract

## Status and goal

This is the initial parity and migration contract, not a completion report or
approval to change the default. In the current checkout, an empty `--mode`
selects V1 unless `HUSH_TUI=v2` is set; `--mode v1` and `--mode v2` are explicit
overrides. The application constructs separate shells and option sets in
[`app/cmd/hush/interactive.go`](../app/cmd/hush/interactive.go), with mode parsing in
[`app/internal/headless/options.go`](../app/internal/headless/options.go).

The approved destination is **V2 as the default only after every gate below has
evidence on the exact candidate**. Until then V1 remains the default. No gate is
marked complete by this document.

## Target architecture

- **Share UI-neutral workflow controllers.** A controller owns durable-workflow
  state and deterministic transitions: intent admission, request identity,
  originating thread/workspace, correlation generation, result application, and
  retry rules. It uses SDK value types and emits typed intents/results/effects;
  it does not emit terminal bytes, import a renderer, or own Bubble Tea focus.
  I/O stays off the update loop, as required by [the TUI guide](tui.md#model-and-effects).
- **Keep V1 and V2 rendering and interaction shells separate.** Each shell
  translates its keys, clicks, focus, and overlays into controller intents and
  renders the resulting snapshots. Existing Markdown, text, image, and theme
  primitives can remain shared; pixels, layout, navigation, and animation need
  not converge.
- **Use one action catalog, not duplicate handlers.** Stable action IDs carry
  title, slash aliases, direct/leader bindings, capability/availability rules,
  and dispatch target. Palette, slash, leader, and clickable surfaces invoke the
  same action and recheck availability. Built-ins and linked extensions follow
  the registry rules in [the extension contract](tui-extensions.md#registry-and-lifecycle).
- **Use narrow operation ports at workflow boundaries.** The existing SDK client
  can implement them. Controllers must not require a new wire protocol, a
  server/backend rewrite, or one interface containing every TUI feature. Not
  every workflow needs a shared implementation: plan-run request state remains
  shell-local, with matching behavior-vector regressions in both packages.
- **Supervise resources by owner and generation.** Watch/request leases have
  explicit cancellation, reconnect, stale-result, owner-removal, and shutdown
  behavior. A reply never rebinds to whichever tab is active when it arrives.
- **Compose the app once.** Interactive startup supplies negotiated capabilities,
  local login/trust, extensions, panes, theme, and tab routing to the selected
  shell. [Headless dispatch](../app/internal/headless/run.go) remains independent
  of either TUI and does not initialize terminal UI state.

### Non-goals

- Shared pixels, a lowest-common-denominator layout, or rewriting V1 to look like V2.
- A giant combined root `Model`, or merging V1/V2 view and focus state.
- A giant backend facade, new backend abstraction layer, generic plan-run state
  machine, TypeScript/protocol change, or hidden change to durable workflow semantics.
- Treating an undocumented V2 omission as feature removal, or flipping the default
  before the conformance and release gates pass.

## Current parity inventory

**Present** means the workflow exists, not that its behavior already conforms.
**Partial** means a material subset or a different interaction contract. **Absent**
means no corresponding V2 UI path was found in the cited production source.
Capability-gated rows describe support when the host offers the capability.

| Interaction / workflow | V1 now | V2 now | Evidence and disposition |
| --- | --- | --- | --- |
| Prompt submission and Stop | **Present:** first-submit thread creation, steer/follow-up, folded paste/images, double-Esc Stop, and restoration of confirmed withdrawn inputs. Idle double-Esc can open fork. | **Present, separate implementation:** first-submit creation, steer/follow-up, folded paste/images, keyed admission, double-Esc native Stop with legacy fallback and withdrawal ledger. No idle fork or queued-message recall was found. | [V1 input/Stop](../tui/input.go), [V2 admission](../tui/v2/admission.go), [V2 composer](../tui/v2/thread_view.go). First shared slice; behavior is not yet certified equivalent. |
| Thread create / switch / close / archive | **Present:** `/new`, `/threads`, `/threads-all`, `/close`, `/archive`; `/new` uses the launch directory. | **Partial:** create/switch, `Ctrl+W` or rail `x` to dismiss from the open working set, and `/archive` exist. `/new` uses the focused workspace; `/close` and `/threads-all` are not cataloged. | [V1 actions](../tui/menus.go), [V2 actions](../tui/v2/model.go), [archive](../tui/v2/archive.go), [open-set semantics](../tui/v2/store.go). Scope/navigation decision D2. |
| Directory, search, and previews | **Present:** workspace grouping, title and committed-message search, focused latest-turn preview, and Copy ID. | **Partial:** workspace tree and local title/workspace/ID filtering exist; no committed-message search, focused turn preview, or Copy ID action was found. | [V1 picker](../tui/thread_picker.go), [turn preview](../tui/thread_turn.go), [V2 switcher](../tui/v2/overlays.go). Search/preview parity is open. |
| Plans | **Present:** cross-workspace/closed browsing, selection, run here/worktree, history, close/reopen, activity strip and peek. | **Present with different UI:** store-wide browser, detail/selection, run here/worktree, history, close/reopen, rail/strip activity and worker tails. | [V1 plan](../tui/plan.go), [strip](../tui/plan_strip.go), [V2 plan/list](../tui/v2/plan_view.go). Admission must be shared; presentation is decision D1. |
| Diff | **Present:** thread checkout or trusted launch-directory review, file patches, and checkpoint/HEAD range switching when available. | **Present:** summary/patch viewer, refresh, next/previous file, and checkpoint/HEAD switching when available. | [V1 diff](../tui/git_diff.go), [V2 diff/watch](../tui/v2/model.go), [viewer](../tui/v2/overlays.go). Rendering may differ; scope and revision rules may not. |
| Worktree / checkpoint / rewind | **Present:** standalone `/worktree`, `/checkpoint`, and preview/confirm `/rewind`. | **Partial:** plan `w` creates a worktree run and diff can select a checkpoint baseline. No standalone `/worktree`, checkpoint management, or rewind UI was found. | [V1 actions](../tui/menus.go), [checkpoints](../tui/checkpoints.go), [V2 plan run](../tui/v2/plan_view.go). Default blocker unless an explicit decision says otherwise. |
| Models / settings / theme / login | **Present:** model and thinking pickers, scoped settings, theme preview/save, and managed-local `/login`. | **Partial:** model/draft model, thinking, settings, and theme/fill preview/save exist. The V2 app options have no provider-login hook. | [V1 settings](../tui/settings.go), [login](../tui/login.go), [V2 overlays](../tui/v2/overlays.go), [app composition](../app/cmd/hush/interactive.go). Login UX decision D4. |
| Skills / files / loaded context | **Present:** command and trusted-skill discovery/insertion, native staged-skill submission, workspace path browse/search, `/skills`, and instruction-source inspector. | **Partial:** workspace path browse/search exists. `/skill:` text can be submitted and intro shows a count, but no trusted skill browser/staging or loaded-context inspector was found. | [V1 skills](../tui/skills_menu.go), [context](../tui/loaded_context.go), [V2 files](../tui/v2/file_picker.go), [intro](../tui/v2/intro_view.go). Files must retain grant and prospective-thread scope. |
| Retry / dismiss / recovery | **Present:** exact failed-run retry, switch model, dismiss, and startup-report recovery controls. | **Absent for run recovery:** startup attention can open a thread and connection/directory retries exist, but the V2 backend surface has no `RetryFailure`/`DismissFailure` actions. Submission retry is not failed-run recovery. | [V1 recovery](../tui/recovery.go), [V2 backend](../tui/v2/backend.go), [V2 intro](../tui/v2/intro_view.go). Must preserve failure/task identity and no-answer rules. |
| Subagents | **Present:** roster/details with model and thinking, public logs, merge results, usage, and explicit queue-during-merge UI. | **Partial:** rail agents, foldable result cards, main-pane public report, plan workers, and combined spend exist. The dedicated roster and V1 `queue ›` merge interaction were not found. | [V1 roster](../tui/subagents.go), [merge activity](../tui/activity.go), [V2 cards](../tui/v2/subagent_card.go), [agent log](../tui/v2/plan_view.go). Interaction decision D3; public-output and merge semantics remain mandatory. |
| Panes / tabs | **Present:** bottom tabs, close and direct/leader navigation, `/new-pane`, `/pane` draft prefix, and external `ThreadTabs` open/focus routing. | **Partial:** rail open working set, direct navigation, external `ThreadTabs`, and manually entered `/pane …` submission exist. No `/new-pane` action or equivalent draft-prefix action was found. | [V1 tabs](../tui/footer.go), [panes](../tui/terminal_panes.go), [V2 keys](../tui/v2/keys.go), [tabs](../tui/v2/thread_tabs.go), [app wiring](../app/cmd/hush/interactive.go). Decisions D2/D5. |
| Transcript focus / find / output | **Present except find:** scroll/follow/top, independent reasoning/tool/activity expansion, and a retained full-tool-output viewer. No transcript text-find workflow was found. | **Partial:** scroll/top/bottom and empty-composer user-turn jumps exist; one details toggle covers reasoning/tools. No transcript find or retained full-tool-output viewer was found. | [V1 transcript](../tui/transcript.go), [output](../tui/output.go), [V2 transcript](../tui/v2/thread_view.go), [viewport](../tui/v2/transcript_vp.go). Find is not a new consolidation commitment; output access is decision D3. |
| Extensions | **Present:** linked actions, dialogs, status/widgets, renderers, lifecycle and owner-scoped continuations; the app registers the inbox example. | **Absent:** V2 options have no registration host and app startup passes no extensions to V2. | [V1 registry](../tui/registry.go), [extension guide](tui-extensions.md), [app startup](../app/cmd/hush/interactive.go). Compatibility gate, not an optional visual difference. |
| Headless compatibility | **Shared, outside V1/V2 rendering:** native print/text/protocol and other headless commands bypass the TUI. | **Same shared path:** V2 selection affects interactive construction only. | [Headless dispatch](../app/internal/headless/run.go), [native protocol](../protocol/v1/README.md), [headless tests](../app/test/headless.test.mjs). Preserve command output, exit codes, admission/recovery, and no-terminal side effects. |

The matrix is deliberately major-workflow scoped, not an action-catalog audit.
V1 also registers capability/host-dependent `/fork`, `/name`, `/compact`,
`/reset`, `/schedule`, `/mode`, and `/new-pane` actions that are absent from
V2's static palette/slash dispatch. Phase 4 must inventory every built-in and
extension action before anyone claims full conformance; this document does not
approve their removal.

## Product decisions still required

These are open choices, not behavior silently accepted by the matrix:

- **D1 — Shell presentation:** V1 uses the documented docked shared menu shell;
  V2 uses rail/main-pane workflows and framed, sometimes centered overlays.
  Decide which V2 surfaces are intentional exceptions to [the shared menu
  contract](tui.md#shared-menu-shell), while preserving consequence lines and
  focus/escape behavior.
- **D2 — Workspace, navigation, and creation scope:** choose between preserving
  V1 tabs/leader navigation and launch-directory `/new`, or approving V2's rail
  open working set and focused-workspace `/new`. Specify migration aliases and
  thread-close behavior; do not change checkout/workspace scope accidentally.
- **D3 — Detail, output, and worker interaction:** decide whether V2's combined
  details toggle, worker cards, and main-pane reports replace V1's independent
  expansion, output viewer, and roster. Full retained tool output and correct
  merge-queue behavior need either parity or an explicit approved alternative.
- **D4 — V1-only feature disposition:** for general worktree/checkpoint/rewind,
  run recovery, skills/context, `/login`, panes, and the additional actions noted
  above, choose port versus documented retirement. Extension compatibility and
  safe admission/Stop are gates, not optional removals.
- **D5 — Keymap and escape hatch:** audit V2 direct bindings against existing
  leader paths and terminal reservations (the current guide specifically avoids
  `Ctrl+K`, while V2 uses it). Keep `--mode v1` for the escape-hatch release;
  decide whether a persisted/environment V1 override is also supported.

## Migration phases

### Phase 1 — first vertical slice: shared admission/Stop only

Extract one UI-neutral admission/Stop state machine and drive both shells through
thin adapters. Do not change layouts, migrate plans/watches/actions, or change
the default in this slice.

Its contract is:

1. Snapshot the exact origin, draft (including folded-paste payloads), images,
   staged skill, busy mode, model/thinking draft, and new-thread selection before
   starting I/O. Allocate one request key per logical submission; an identical
   retry reuses it, conflicting reuse is rejected, and uncertain creation is
   never replayed as an unkeyed create.
2. Model first-thread creation separately from input submission. A definite
   rejection restores only the confirmed unsent input without overwriting newer
   edits. An indeterminate create/submit neither restores nor automatically
   replays input; its notice exposes the request identity and inspection path.
3. Record admitted submission receipts per originating thread, independently of
   the selected view. Preserve bounded receipt history and route late results by
   owner/generation, dropping stale or removed-owner results.
4. Arm Stop only for eligible running work and require the existing second-Esc
   confirmation. Use native Stop with the exact receipt IDs; fall back to legacy
   Abort only when `nativeStop` is unsupported. Restore only candidates reported
   **Withdrawn**, never failed, unknown, not-withdrawn, or legacy-unverified input.
5. Preserve steer versus follow-up admission and queue-during-merge behavior.
   Stop/result failure retains enough receipt evidence for a later attempt; no
   failure path guesses settlement from an idle transcript.
6. Run one table-driven conformance suite against the controller and both shell
   adapters: definite/indeterminate create and submit, identical/different retry,
   busy modes, owner switch during reply, native/legacy Stop, partial withdrawal,
   oversized restore, late/duplicate results, close/shutdown, and capability loss.
   Both shells must pass the same semantic vectors before this slice is done.

### Plan behavior vectors replace a shared plan implementation

The following behaviors have local adapter regressions rather than a shared
plan-run controller: indeterminate fresh Run Here retries reuse the same key and
allocated thread ([V1](../tui/plan_test.go), [V2](../tui/v2/admission_test.go));
a definite fresh failure opens the allocated thread with the draft and permits
a fresh selection/key ([same files](../tui/plan_test.go)); and canonical plan
workspace, not a display label or newly focused workspace, scopes detail,
history, close, and run RPCs ([V2](../tui/v2/admission_test.go)). Additional
worktree/source and stale-reply cases remain local test requirements, not a
reason to introduce another generic state machine.

### Later phases (order only; not part of the first slice)

1. **Plans:** keep plan request state and adapters shell-local. Use matching
   behavior vectors for selection, revision/worktree scope, run admission/retry,
   history, and activity semantics rather than a shared plan ledger. Preserve
   canonical workspace identity in every plan RPC.
2. **Watch supervision:** unify lease cancellation, reconnect, stale-event,
   downgrade, and teardown rules for directory/thread/plan/subagent/file/diff feeds.
3. **Action catalog and remaining workflows:** inventory all built-ins/extensions,
   close the parity gaps or record approved decisions, and remove duplicate dispatch.
4. **App composition:** supply capabilities and host services consistently to both
   shells, including login, extensions, panes, and tab routing; leave headless alone.
5. **Default candidate, escape-hatch release, then retirement:** change defaults
   only after the gates below, keep V1 for one full release, and rerun all gates
   before removing it.

## Measurable default and retirement gates

Every box needs linked CI/test output, reviewed captures/logs, and the candidate
commit/artifact identity. Existing tests or golden files alone do not claim these
gates are satisfied.

- [ ] **Full conformance:** every V1 workflow/action is implemented in V2 or has
  an explicit linked product decision; no unexplained Partial/Absent inventory
  cells remain. Shared semantic vectors pass against V1 and V2, including
  capability-off, stale/late reply, owner switch, reconnect, and failure cases.
  V2-only interaction decisions have their own regression tests.
- [ ] **Source, geometry, performance, and race:** `mise run test` and
  `mise run test:race` pass on Linux amd64 and macOS arm64 with V2 covered.
  Admission/Stop/watch stress reports zero races and zero watches/goroutines left
  after close. V2 meets the existing frame geometry and performance budgets in
  [the TUI guide](tui.md#rendering-and-verification), rather than relaxing them.
- [ ] **Release and PTY:** the release-candidate matrix passes for the exact
  V2-default artifacts on all four OS/architecture targets. The follow-up
  [Release PTY workflow](../.github/workflows/release-pty.yml) passes against the
  verified archive and covers login/model, first-submit/Stop, thread and plan
  flows, attach/recovery, and the `--mode v1` escape hatch. Transcripts are
  reviewed for clean teardown, no raw provider bodies, and no unfiltered terminal escapes.
- [ ] **Visual review:** reviewed V2 captures cover Catppuccin Latte and Mocha,
  transparent/tinted/solid surfaces, wide and 80×24 frames, sub-40-column narrow
  layouts, and minimum-size fallback. Include composer/Stop, directory, plans,
  diff, settings/theme, workers, recovery, and extension dialogs. Every golden
  diff is intentional; focus, consequence, composer, and readable contrast survive.
- [ ] **Extension compatibility:** the current Go extension suite, linked attach
  example, app-registered inbox, and a clean external-module fixture pass on V2.
  Verify registration validation, all contribution families, action availability,
  owner-bound continuations, dialog focus, sanitization, and shutdown; no linked
  registration is silently ignored.
- [ ] **Headless/protocol compatibility:** native protocol goldens and the CLI,
  headless, resume/recovery, ACP, and artifact tests pass unchanged. Headless
  commands initialize no TUI, preserve output and exit codes, and require no new
  backend/protocol compatibility shim.
- [ ] **One-release V1 escape hatch:** only after all gates above, make V2 the
  default in a release with `--mode v1` documented and tested for that entire
  release. Release notes link the approved interaction decisions and recovery
  path. There is no date or imminence claim in this contract.
- [ ] **Retirement:** after that full escape-hatch release, rerun every gate on
  the retirement candidate and resolve all default-blocking parity, recovery,
  race, extension, and release defects. Remove V1 only in the following explicit
  change; retirement is not implied by the default flip.

Build and evidence commands follow [CONTRIBUTING.md](../CONTRIBUTING.md), including
its distinction between report-only hosted timing and enforced native-host budgets.
