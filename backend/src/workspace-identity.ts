import { execFile } from "node:child_process";
import { createHash } from "node:crypto";
import { basename, dirname, isAbsolute } from "node:path";
import { promisify } from "node:util";
import { WireError } from "../../server/src/wire.js";
import { threadLabel } from "./thread-presentation.js";
import { existingDirectory } from "./worktrees.js";

const git = promisify(execFile);

export function workspaceName(key: string): string {
  const path = key.slice(4);
  const name = key.startsWith("git:") ? basename(path) === ".git" ? basename(dirname(path)) : basename(path, ".git") : basename(path);
  return threadLabel(name || path, 96) || "Workspace";
}

export function workspaceId(key: string): string {
  return createHash("sha256").update(key).digest("hex");
}

// Resolve launch and indexed directories identically on the backend host.
// Git's common directory groups subdirectories and linked worktrees. A plain
// folder has exact canonical-directory scope. No checkout is read or changed.
export async function workspaceIdentity(path: string, signal: AbortSignal): Promise<string> {
  signal.throwIfAborted();
  const cwd = await existingDirectory(path);
  try {
    const { stdout } = await git("git", ["--no-optional-locks", "rev-parse", "--path-format=absolute", "--git-common-dir"], {
      cwd, signal, timeout: 2_000, maxBuffer: 32 * 1024,
      env: { PATH: process.env.PATH ?? "/usr/bin:/bin", HOME: process.env.HOME ?? "", LC_ALL: "C",
        GIT_CONFIG_NOSYSTEM: "1", GIT_CONFIG_GLOBAL: "/dev/null", GIT_TERMINAL_PROMPT: "0", GIT_NO_LAZY_FETCH: "1" },
    });
    const common = stdout.replace(/\r?\n$/, "");
    if (!isAbsolute(common) || /[\0\r\n]/.test(common)) throw new WireError("invalid_request");
    const canonical = await existingDirectory(common);
    signal.throwIfAborted();
    return "git:" + canonical;
  } catch (error) {
    signal.throwIfAborted();
    const failure = error as NodeJS.ErrnoException & { stderr?: string };
    if (failure.code === "ENOENT" || failure.stderr?.includes("not a git repository")) return "dir:" + cwd;
    throw new WireError("internal");
  }
}
