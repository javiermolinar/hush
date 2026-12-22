import { randomUUID } from "node:crypto";
import { watch, type FSWatcher } from "node:fs";
import { lstat } from "node:fs/promises";
import { basename, dirname, join } from "node:path";
import { BACKGROUND_CONTEXT, withAbortSignal, type Context } from "@earendil-works/chord/context";
import { AgentDoc, type ConversationId, type Harness } from "@earendil-works/pi-durable";
import { gitDiffFiles, gitDiffLines, type GitDiffFile, type GitDiffHost, type GitDiffLine, type GitDiffRange,
  type GitDiffRequest, type GitDiffSummary, type GitDiffTarget, type GitDiffUpdate, type GitDiffWatch } from "../../server/src/git-diff.js";
import { WireError } from "../../server/src/wire.js";
import type { CheckpointService } from "./checkpoints.js";
import { checkFilters } from "./rewind-git.js";
import { prospectiveWorkspace } from "./thread-workspace.js";
import { workspaceGit, type DirectoryIdentity, type WorkspaceTrust, type GitWorkspaceIdentity } from "./workspace-trust.js";
import { inspectWorkspaceText } from "./workspace-file.js";
import { ChangePulse, observe, WorkspaceRevisions } from "./workspace-changes.js";

const maxObservations = 128;
const maxWatchThreads = 64;
const pollInterval = 500;
const missedEventInterval = 5_000;
const fallback = 20_000;
const lifetime = 2 * 60_000;
const oid = /^(?:[0-9a-f]{40}|[0-9a-f]{64})$/;
const maxLine = 2048;
const diffFlags = ["--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=dirty", "--submodule=short"];
const git = (cwd: string, signal: AbortSignal, ...args: string[]) =>
  workspaceGit(cwd, signal, "--no-replace-objects", "--literal-pathspecs", ...args);
const regular = (mode: string) => mode === "000000" || mode === "100644" || mode === "100755";
const raw = /^:(\d{6}) (\d{6}) [0-9a-f]+ [0-9a-f]+ ([ADMTU])$/;
const validPath = (path: string) => Buffer.byteLength(path) <= 1024 &&
  path.split("/").every(part => !!part && part !== "." && part !== ".." && part.toLowerCase() !== ".git");

function unavailable(message = "Git review is unavailable for this worktree."): never {
  const error = new WireError("invalid_request");
  error.message = message;
  throw error;
}

function nulList(output: string) {
  if (!output) return [];
  if (!output.endsWith("\0")) unavailable();
  return output.slice(0, -1).split("\0");
}

function parseRows(output: string, staged: Set<string>) {
  const list = nulList(output), rows = new Map<string, GitDiffFile>();
  let i = 0;
  for (; i < list.length && list[i]!.startsWith(":"); i += 2) {
    const match = raw.exec(list[i]!), path = list[i + 1];
    if (!match || path === undefined || !validPath(path) || rows.has(path)) unavailable();
    if (rows.size >= gitDiffFiles) throw new WireError("limit");
    rows.set(path, { path, status: match[3]! as GitDiffFile["status"], staged: staged.has(path),
      text: match[3] !== "U" && regular(match[1]!) && regular(match[2]!) });
  }
  for (; i < list.length; i++) {
    const match = /^([0-9]+|-)\t([0-9]+|-)\t([\s\S]+)$/.exec(list[i]!);
    const file = match && rows.get(match[3]!);
    if (!file || !match) unavailable();
    if (match[1] === "-" || match[2] === "-") file.text = false;
    if (file.text) {
      file.added = Number(match[1]);
      file.removed = Number(match[2]);
      if (!Number.isSafeInteger(file.added) || !Number.isSafeInteger(file.removed)) unavailable();
    }
  }
  return rows;
}

function textLines(text: string) {
  const lines = text.split("\n");
  if (lines.at(-1) === "") lines.pop();
  return lines;
}

function boundedPatch(lines: Iterable<GitDiffLine>) {
  let truncated = false, bytes = 0;
  const out: GitDiffLine[] = [];
  for (const line of lines) {
    if (line.text.length > maxLine) {
      line.text = line.text.slice(0, maxLine - 1).toWellFormed() + "…";
      truncated = true;
    }
    bytes += Buffer.byteLength(line.text) + 80; // allow for the structural fields too
    if (out.length >= gitDiffLines || bytes > 128 * 1024) { truncated = true; break; }
    out.push(line);
  }
  if (!out.length) out.push({ kind: "note", text: "No textual changes (metadata only or worktree changed)." });
  return { lines: out, truncated };
}

function* unifiedPatch(patch: string): IterableIterator<GitDiffLine> {
  let inHunk = false, oldLine = 0, newLine = 0;
  for (const line of textLines(patch)) {
    if (line.startsWith("@@ ")) {
      const match = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/.exec(line);
      if (!match) unavailable();
      oldLine = Number(match[1]); newLine = Number(match[2]); inHunk = true;
      yield { kind: "hunk", text: line };
    } else if (line.startsWith("diff --git ")) inHunk = false;
    else if (inHunk) {
      const text = line.slice(1);
      if (line[0] === " ") yield { kind: "context", oldLine: oldLine++, newLine: newLine++, text };
      else if (line[0] === "+") yield { kind: "add", newLine: newLine++, text };
      else if (line[0] === "-") yield { kind: "remove", oldLine: oldLine++, text };
      else if (line[0] === "\\") yield { kind: "note", text: line };
    }
  }
}

function* addedPatch(content: string): IterableIterator<GitDiffLine> {
  const lines = textLines(content);
  if (!lines.length) return;
  yield { kind: "hunk", text: `@@ -0,0 +1,${lines.length} @@` };
  for (const [i, text] of lines.entries()) yield { kind: "add", newLine: i + 1, text };
  if (!content.endsWith("\n")) yield { kind: "note", text: "\\ No newline at end of file" };
}

async function untrackedText(root: string, path: string, signal: AbortSignal) {
  try { return await inspectWorkspaceText(root, path, signal); }
  catch { signal.throwIfAborted(); return undefined; }
}

type Summary = Omit<GitDiffSummary, "revision">;
type Observation = { target: string; cwd: string; identity: GitWorkspaceIdentity; range: GitDiffRange;
  commit: string; files: GitDiffFile[]; expires: number };
type WorktreeSnapshot = Pick<Summary, "commit" | "files" | "branch"> & { stamp: string; expires: number };
type Worktree = { identity: GitWorkspaceIdentity; version: number; value?: WorktreeSnapshot;
  flight?: Promise<WorktreeSnapshot>; clean?: WorktreeSnapshot; stopProbe?: () => void };
type ThreadSnapshot = { revision: string } & ({ summary: Summary; cwd: string; identity: GitWorkspaceIdentity } |
  { error: { code: string; message: string } });
type WatchedThread = { peers: number; changes: ChangePulse; stop: AbortController; tree?: Worktree;
  read?: Promise<ThreadSnapshot> };

// A launch directory has no thread, so it has no checkpoint and no stored cwd to recheck.
const targetKey = (target: GitDiffTarget) => "threadId" in target ? `thread:${target.threadId}` : `cwd:${target.cwd}`;
const threadOf = (target: GitDiffTarget) => "threadId" in target ? Number(target.threadId) as ConversationId : undefined;

const directoryKey = (dir: DirectoryIdentity) => [dir.path, String(dir.device), String(dir.inode), String(dir.birth)];
const treeKey = (id: GitWorkspaceIdentity) => JSON.stringify([directoryKey(id.root), directoryKey(id.gitDir), directoryKey(id)]);

function metadataPaths({ root, gitDir, path: common }: GitWorkspaceIdentity, branch?: string) {
  // HEAD and index belong to the linked checkout; the current ref and
  // packed-refs may live in the shared repository. Only stat metadata here.
  const paths = [join(root.path, ".git"), join(gitDir.path, "HEAD"), join(gitDir.path, "index"),
    join(gitDir.path, "logs/HEAD"), join(gitDir.path, "config.worktree"), join(common, "packed-refs"),
    join(common, "config"), join(common, "reftable/tables.list")];
  if (branch && validPath(branch)) paths.push(join(common, "refs/heads", branch));
  return paths;
}

async function treeStamp(paths: string[]) {
  return (await Promise.all(paths.map(async path => {
    const s = await lstat(path, { bigint: true }).catch(() => undefined);
    return s ? `${s.dev}:${s.ino}:${s.size}:${s.mtimeNs}:${s.ctimeNs}` : "-";
  }))).join("/");
}

// Git replaces metadata by rename. Watch parent directories, not the old
// inodes, and confirm coalesced hints against the stamp before spawning Git.
function monitorTree(tree: Worktree, value: WorktreeSnapshot, dirty: () => void) {
  const paths = metadataPaths(tree.identity, value.branch);
  const dirs = new Map<string, Set<string>>();
  for (const path of paths) {
    const parent = dirname(path);
    if (!dirs.has(parent)) dirs.set(parent, new Set());
    dirs.get(parent)!.add(basename(path));
  }
  const watchers: FSWatcher[] = [];
  let closed = false, queued = false, pending: NodeJS.Timeout | undefined;
  // Cover the gap between the scan and arming, and bound missed events on
  // filesystems that silently drop notifications. Restore fast polling if
  // the host cannot watch a directory.
  let interval = missedEventInterval;
  const probe = async () => {
    pending = undefined;
    queued = false;
    const stamp = await treeStamp(paths);
    if (closed) return;
    if (stamp !== value.stamp) dirty();
    else pending = setTimeout(probe, queued ? 50 : interval).unref();
  };
  const wake = () => {
    if (closed || queued) return;
    queued = true;
    // During a scan, remember one follow-up rather than starting another.
    if (!pending) return;
    clearTimeout(pending);
    pending = setTimeout(probe, 50).unref();
  };
  for (const [dir, names] of dirs) {
    try {
      const watcher = watch(dir, { persistent: false }, (_, name) => {
        if (!name || names.has(name)) wake();
      });
      watcher.on("error", () => { watcher.close(); interval = pollInterval; wake(); });
      watchers.push(watcher);
    } catch (error) {
      // logs and reftable directories need not exist in a healthy repository.
      if ((error as NodeJS.ErrnoException).code === "ENOENT" &&
          (dir === join(tree.identity.gitDir.path, "logs") || dir === join(tree.identity.path, "reftable"))) continue;
      interval = pollInterval;
    }
  }
  pending = setTimeout(probe, 50).unref();
  return () => {
    closed = true;
    clearTimeout(pending);
    for (const watcher of watchers) watcher.close();
  };
}

export class GitDiffService implements GitDiffHost {
  readonly #seen = new Map<string, Observation>();
  readonly #trees = new Map<string, Worktree>();
  readonly #watching = new Map<string, WatchedThread>();
  readonly #revisions = new WorkspaceRevisions();
  readonly #stop = new AbortController();
  // Bound subprocess fanout on a change affecting many checkouts at once.
  readonly #lanes = Array.from({ length: 4 }, () => Promise.resolve());
  #nextLane = 0;
  #queued = 0;
  #active = 0;
  #fallbackTimer?: NodeJS.Timeout;

  constructor(private readonly h: Harness, private readonly trust: WorkspaceTrust, private readonly checkpoints: CheckpointService) {}

  close() {
    clearInterval(this.#fallbackTimer);
    for (const tree of this.#trees.values()) tree.stopProbe?.();
    this.#stop.abort();
    this.#trees.clear();
    this.#seen.clear();
  }

  invalidate(periodic = false) {
    // Dirty the bounded cache and wake waiters; each watch rechecks its own
    // authority before using the shared worktree scan.
    for (const tree of this.#trees.values()) this.#dirty(tree, periodic);
    for (const thread of this.#watching.values()) {
      if (!thread.tree) thread.changes.emit();
    }
  }

  #dirty(tree: Worktree, periodic = false) {
    tree.clean = periodic && tree.value?.files.length === 0 ? tree.value : undefined;
    tree.stopProbe?.();
    tree.stopProbe = undefined;
    tree.version++;
    tree.value = undefined;
    for (const thread of this.#watching.values()) if (thread.tree === tree) thread.changes.emit();
  }

  #attach(thread: WatchedThread, next?: Worktree) {
    const previous = thread.tree;
    thread.tree = next;
    if (previous?.stopProbe && ![...this.#watching.values()].some(t => t.tree === previous)) {
      previous.stopProbe();
      previous.stopProbe = undefined;
    }
  }

  async wait({ target, after }: GitDiffWatch, peer: AbortSignal): Promise<GitDiffUpdate> {
    const signal = AbortSignal.any([peer, this.#stop.signal]);
    signal.throwIfAborted();
    const key = targetKey(target);
    let thread = this.#watching.get(key);
    if (!thread) {
      if (this.#watching.size >= maxWatchThreads) throw new WireError("limit");
      thread = { peers: 0, changes: new ChangePulse(), stop: new AbortController() };
      this.#watching.set(key, thread);
    }
    // External edits and newly available checkouts need the slow fallback
    // even when there's no Git metadata to probe.
    this.#fallbackTimer ??= setInterval(() => this.invalidate(true), fallback).unref();
    thread.peers++;
    try {
      for (;;) {
        const generation = thread.changes.generation;
        const view = await observe(this.#watchSnapshot(target, thread), signal);
        signal.throwIfAborted();
        if (generation !== thread.changes.generation) continue;
        if (view.revision !== after) {
          if ("error" in view) return view;
          const { revision, summary, cwd, identity } = view;
          return { revision, summary: this.#remember(key, cwd, identity, summary) };
        }
        const tree = thread.tree;
        if (tree?.value) tree.stopProbe ??= monitorTree(tree, tree.value, () => this.#dirty(tree));
        await thread.changes.wait(generation, signal);
      }
    } finally {
      if (--thread.peers === 0) {
        thread.stop.abort();
        this.#watching.delete(key);
        this.#attach(thread);
      }
      if (!this.#watching.size) {
        clearInterval(this.#fallbackTimer);
        this.#fallbackTimer = undefined;
      }
    }
  }

  #watchSnapshot(target: GitDiffTarget, thread: WatchedThread) {
    if (thread.read) return thread.read;
    if (this.#queued >= maxWatchThreads) throw new WireError("limit");
    this.#queued++;
    const lane = this.#nextLane++ % this.#lanes.length;
    const read = this.#lanes[lane]!.then(() => this.#readWatch(target, thread)).finally(() => {
      thread.read = undefined;
      this.#queued--;
    });
    this.#lanes[lane] = read.then(() => {}, () => {});
    return thread.read = read;
  }

  async #readWatch(target: GitDiffTarget, thread: WatchedThread): Promise<ThreadSnapshot> {
    const life = AbortSignal.any([thread.stop.signal, this.#stop.signal]);
    const signal = AbortSignal.any([life, AbortSignal.timeout(4_000)]);
    const ctx = withAbortSignal(signal, BACKGROUND_CONTEXT), id = threadOf(target), key = targetKey(target);
    try {
      const cwd = await this.#cwd(target, ctx, signal);
      // Each thread must still authorize its own exact directory. A shared
      // checkout, or a cached successful observation, is not a grant.
      const batch = this.#watching.size > 1;
      const identity = await this.trust.withGit(cwd, signal, value => value, undefined, batch);
      const tree = this.#worktree(treeKey(identity), identity);
      this.#attach(thread, tree);
      const [{ commit, files, branch }, checkpoint] = await Promise.all([
        this.#headStats(tree, signal), id === undefined ? undefined : this.checkpoints.latestFileSnapshot(id, ctx),
      ]);
      await this.#verify(id, cwd, identity, ctx, signal, batch);
      const summary: Summary = { range: "head", commit, checkpoint: checkpoint !== undefined, files,
        ...(branch && { branch }) };
      return { revision: this.#revisions.of([key, cwd, treeKey(identity), summary]), summary, cwd, identity };
    } catch (failure) {
      life.throwIfAborted();
      this.#attach(thread);
      const e = signal.aborted ? new WireError("limit") : failure instanceof WireError ? failure : new WireError("internal");
      const error = { code: e.code, message: e.message };
      return { revision: this.#revisions.of([key, error]), error };
    }
  }

  #worktree(key: string, identity: GitWorkspaceIdentity) {
    const cached = this.#trees.get(key);
    if (cached) {
      this.#trees.delete(key);
      this.#trees.set(key, cached);
      return cached;
    }
    if (this.#trees.size >= maxObservations) {
      const attached = new Set([...this.#watching.values()].map(t => t.tree));
      for (const [old, tree] of this.#trees) {
        if (tree.flight || attached.has(tree)) continue;
        this.#trees.delete(old);
        break;
      }
      if (this.#trees.size >= maxObservations) throw new WireError("limit");
    }
    const tree: Worktree = { identity, version: 0 };
    this.#trees.set(key, tree);
    return tree;
  }

  async #headStats(tree: Worktree, signal: AbortSignal) {
    for (;;) {
      signal.throwIfAborted();
      if (tree.value && tree.value.expires > Date.now()) return tree.value;
      // A cached scan can predate the first wait and expire before the
      // fallback. Wake any other waiters before replacing its monitor.
      if (tree.value) this.#dirty(tree);
      const version = tree.version;
      // Reuse the flight even if a write dirtied it, then refresh instead of
      // launching overlapping Git processes for the same worktree.
      const flight = tree.flight ??= this.#computeHead(tree.identity, tree.clean).then(result => {
        if (tree.version === version) {
          tree.clean = undefined;
          tree.value = result;
        }
        return result;
      }).finally(() => { tree.flight = undefined; });
      // The peer's wait is already abortable. Keep the worker lane until
      // the shared Git work settles so rapid disconnects can't fan out scans.
      await flight;
      signal.throwIfAborted();
      if (tree.value) return tree.value; // only the current generation publishes
    }
  }

  async #computeHead(identity: GitWorkspaceIdentity, clean?: WorktreeSnapshot): Promise<WorktreeSnapshot> {
    const signal = AbortSignal.any([this.#stop.signal, AbortSignal.timeout(4_000)]);
    const root = identity.root.path;
    await checkFilters(root, signal);
    // A previously clean branch can skip the diff on a periodic refresh. Porcelain
    // v2 reports both HEAD and cleanliness in one process. Any change, unknown
    // record or unsupported option goes through the regular comparison.
    if (clean?.branch && clean.branch !== "(detached)" &&
        await treeStamp(metadataPaths(identity, clean.branch)) === clean.stamp) {
      // Reserve most of the scan deadline for the full comparison on slow trees.
      const quick = AbortSignal.any([signal, AbortSignal.timeout(250)]);
      const status = await git(root, quick, "status", "--porcelain=v2", "--branch", "--no-ahead-behind",
        "--no-renames", "--ignore-submodules=dirty", "--untracked-files=all", "-z").catch(() => "");
      const header = `# branch.oid ${clean.commit}\0# branch.head ${clean.branch}\0`;
      if (status.startsWith(header) && /^(?:# branch\.(?:upstream|ab) [^\0]+\0)*$/.test(status.slice(header.length))) {
        return { ...clean, expires: Date.now() + fallback };
      }
    }
    const branch = await this.#branch(root, signal);
    const stamp = await treeStamp(metadataPaths(identity, branch));
    const commit = await this.#head(root, signal);
    const files = await this.#files(root, commit, commit, signal);
    return { commit, files, branch, stamp, expires: Date.now() + fallback };
  }

  async #cwd(target: GitDiffTarget, ctx: Context, signal: AbortSignal) {
    if ("cwd" in target) return prospectiveWorkspace(target.cwd, signal);
    const id = Number(target.threadId) as ConversationId;
    const cwd = await this.h.commit(async tx => {
      const source = await tx.conversation(id);
      if (!source || source.owner) throw new WireError("not_found");
      return (await tx.doc(AgentDoc, id)).cwd;
    }, ctx);
    if (!cwd) unavailable("This thread has no worktree.");
    return cwd;
  }

  async #verify(id: ConversationId | undefined, cwd: string, identity: GitWorkspaceIdentity, ctx: Context, signal: AbortSignal,
      batchWatch = false) {
    if (id !== undefined && (await this.h.snapshot(AgentDoc, id, ctx))?.cwd !== cwd) throw new WireError("invalid_cursor");
    await this.trust.withGit(cwd, signal, () => {}, identity, batchWatch);
  }

  async #head(root: string, signal: AbortSignal) {
    const out = await git(root, signal, "rev-parse", "--verify", "HEAD^{commit}");
    const head = out.slice(0, -1);
    if (!out.endsWith("\n") || !oid.test(head)) unavailable("Git review needs a committed HEAD.");
    return head;
  }

  async #base(id: ConversationId | undefined, cwd: string, root: string, range: GitDiffRange, ctx: Context, signal: AbortSignal) {
    const snapshot = id === undefined ? undefined : await this.checkpoints.latestFileSnapshot(id, ctx);
    const head = await this.#head(root, signal);
    if (range === "head") return { head, commit: head, checkpoint: snapshot !== undefined };
    if (!snapshot) unavailable(id === undefined ? "A checkpoint comparison needs a thread." : "No file checkpoint on this thread.");
    const commit = await this.checkpoints.comparisonCommit(cwd, snapshot, signal);
    return { head, commit, checkpoint: true };
  }

  async call(q: GitDiffRequest, peer: AbortSignal) {
    if (this.#active >= 4) throw new WireError("limit");
    this.#active++;
    const signal = AbortSignal.any([peer, AbortSignal.timeout(4_000)]);
    const ctx = withAbortSignal(signal, BACKGROUND_CONTEXT), id = threadOf(q.target), key = targetKey(q.target);
    try {
      const input = q.op === "file" ? this.#seen.get(q.revision) : undefined;
      if (q.op === "file" && (input?.target !== key || input.expires < Date.now() || !input.files[q.file]))
        throw new WireError("invalid_cursor");
      const cwd = await this.#cwd(q.target, ctx, signal);
      if (input && cwd !== input.cwd) throw new WireError("invalid_cursor");
      const identity = await this.trust.withGit(cwd, signal, value => value, input?.identity);
      const root = identity.root.path;
      await checkFilters(root, signal);
      const range = input?.range ?? (q.op === "summary" ? q.range : "head");
      const { commit, head, checkpoint } = await this.#base(id, cwd, root, range, ctx, signal);
      if (q.op === "file" && input) {
        if (input.commit !== commit) throw new WireError("invalid_cursor");
        const file = input.files[q.file]!;
        const patch = file.status === "?" ? await this.#untrackedPatch(root, file.path, signal)
          : await this.#trackedPatch(root, commit, file.path, signal);
        const result = { revision: q.revision, file: q.file, ...boundedPatch(patch) };
        await this.#verify(id, cwd, identity, ctx, signal);
        return result;
      }
      const [files, branch] = await Promise.all([this.#files(root, commit, head, signal), this.#branch(root, signal)]);
      await this.#verify(id, cwd, identity, ctx, signal);
      return this.#remember(key, cwd, identity, { range, commit, checkpoint, files, ...(branch && { branch }) });
    } catch (error) {
      peer.throwIfAborted();
      if (signal.aborted) throw new WireError("limit");
      if (error instanceof WireError) throw error;
      unavailable();
    } finally { this.#active--; }
  }

  #remember(target: string, cwd: string, identity: GitWorkspaceIdentity, summary: Summary): GitDiffSummary {
    const revision = randomUUID(), { range, commit, files } = summary;
    while (this.#seen.size >= maxObservations) this.#seen.delete(this.#seen.keys().next().value!);
    this.#seen.set(revision, { target, cwd, identity, range, commit, files, expires: Date.now() + lifetime });
    return { revision, ...summary };
  }

  async #branch(root: string, signal: AbortSignal) {
    const ref = await git(root, signal, "rev-parse", "--symbolic-full-name", "HEAD").catch(() => "");
    // Detached HEAD is not a local branch. Treat unavailable metadata as optional.
    const branch = /^refs\/heads\/([^\x00-\x20\x7f]+)\n$/.exec(ref)?.[1];
    return branch && Buffer.byteLength(branch) <= 1024 ? branch : undefined;
  }

  async #files(root: string, commit: string, head: string, signal: AbortSignal) {
    const [diff, index, others] = await Promise.all([
      git(root, signal, "diff", ...diffFlags, "--raw", "--numstat", "-z", commit, "--"),
      git(root, signal, "diff", ...diffFlags, "--cached", "--name-only", "-z", head, "--"),
      git(root, signal, "ls-files", "--others", "--exclude-standard", "-z", "--"),
    ]);
    const rows = parseRows(diff, new Set(nulList(index)));
    for (const path of nulList(others)) {
      if (rows.has(path)) continue;
      if (rows.size >= gitDiffFiles) throw new WireError("limit");
      if (!validPath(path)) unavailable();
      // Don't read file contents for a badge or list. The file endpoint
      // verifies that this is still an untracked, safe text path on demand.
      rows.set(path, { path, status: "?", staged: false, text: false });
    }
    return [...rows.values()].sort((a, b) => a.path < b.path ? -1 : a.path > b.path ? 1 : 0);
  }

  async #trackedPatch(root: string, commit: string, path: string, signal: AbortSignal): Promise<Iterable<GitDiffLine>> {
    const stats = await git(root, signal, "diff", ...diffFlags, "--raw", "--numstat", "-z", commit, "--", path);
    const rows = parseRows(stats, new Set()), row = rows.get(path);
    if (!row || rows.size !== 1) throw new WireError("invalid_cursor");
    if (!row.text) return [{ kind: "note", text: "Binary, link, submodule, or unresolved change (no text preview)." }];
    const patch = await git(root, signal, "diff", ...diffFlags, "--patch", "--unified=3",
      "--output-indicator-new=+", "--output-indicator-old=-", "--output-indicator-context= ", commit, "--", path);
    // A literal pathspec can still match descendants of a directory. If a
    // reviewed path becomes one, do not return patches for its children.
    if (patch.indexOf("\ndiff --git ") >= 0) throw new WireError("invalid_cursor");
    return unifiedPatch(patch);
  }

  async #untrackedPatch(root: string, path: string, signal: AbortSignal): Promise<Iterable<GitDiffLine>> {
    const others = await git(root, signal, "ls-files", "--others", "--exclude-standard", "-z", "--", path);
    if (!nulList(others).includes(path)) throw new WireError("invalid_cursor");
    const content = await untrackedText(root, path, signal);
    return content === undefined ? [{ kind: "note", text: "Untracked file has no preview (not small, regular UTF-8 text)." }] : addedPatch(content);
  }
}
