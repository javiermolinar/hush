import { lstat, readdir } from "node:fs/promises";
import { isAbsolute, join, posix } from "node:path";
import { readScopedText } from "./workspace-file.js";

const maxDirLen = 512;
const maxGlobLen = 256;
const maxPatternLen = 256;
const maxWalkDirs = 2000;
const maxWalkFiles = 10_000;
const maxGrepFileBytes = 256 * 1024;
const maxLineExcerptChars = 200;
const defaultSkippedDirs = new Set([".git", "node_modules", ".hg", ".svn"]);

export const workspaceSearchError = "Invalid workspace search arguments or unsafe path (relative paths only, no symlinks).";

function normalizeRelDir(dir: string | undefined): string {
  if (!dir || dir === ".") return "";
  if (Buffer.byteLength(dir) > maxDirLen || isAbsolute(dir) || dir.includes("\0") || dir.includes("\\")) {
    throw new Error(workspaceSearchError);
  }
  const clean = dir.replace(/^\.\//, "").replace(/\/+$/, "");
  if (!clean) return "";
  if (clean.split("/").some(seg => !seg || seg === "." || seg === "..")) {
    throw new Error(workspaceSearchError);
  }
  return clean;
}

export function compileGlob(glob: string): RegExp {
  if (!glob || Buffer.byteLength(glob) > maxGlobLen || glob.includes("\0")) {
    throw new Error(workspaceSearchError);
  }
  const normalized = glob.replace(/^\.\//, "");
  let re = "^";
  for (let i = 0; i < normalized.length; i++) {
    const ch = normalized[i]!;
    if (ch === "*") {
      if (normalized[i + 1] === "*") {
        i++;
        if (normalized[i + 1] === "/") {
          i++;
          re += "(?:.*/)?";
        } else {
          re += ".*";
        }
      } else {
        re += "[^/]*";
      }
    } else if (ch === "?") {
      re += "[^/]";
    } else if (/[.+^${}()|[\]\\]/.test(ch)) {
      re += `\\${ch}`;
    } else {
      re += ch;
    }
  }
  re += "$";
  return new RegExp(re);
}

async function assertSafeSubdirChain(cwd: string, relDir: string, signal?: AbortSignal): Promise<string> {
  if (!isAbsolute(cwd)) throw new Error(workspaceSearchError);
  signal?.throwIfAborted();
  const rootInfo = await lstat(cwd);
  if (!rootInfo.isDirectory() || rootInfo.isSymbolicLink()) throw new Error(workspaceSearchError);
  if (!relDir) return cwd;
  let current = cwd;
  for (const part of relDir.split("/")) {
    signal?.throwIfAborted();
    current = join(current, part);
    const info = await lstat(current);
    if (!info.isDirectory() || info.isSymbolicLink()) throw new Error(workspaceSearchError);
  }
  return current;
}

async function walkFiles(
  cwd: string,
  relDir: string,
  globRe: RegExp | undefined,
  maxResults: number,
  signal?: AbortSignal,
): Promise<{ files: string[]; truncated: boolean }> {
  const startAbs = await assertSafeSubdirChain(cwd, relDir, signal);
  const files: string[] = [];
  let truncated = false;
  let dirsVisited = 0;
  let filesScanned = 0;

  const queue: Array<{ abs: string; rel: string }> = [{ abs: startAbs, rel: relDir }];
  while (queue.length > 0) {
    signal?.throwIfAborted();
    if (++dirsVisited > maxWalkDirs) {
      truncated = true;
      break;
    }
    const { abs, rel } = queue.shift()!;
    let entries;
    try {
      entries = await readdir(abs, { withFileTypes: true });
    } catch {
      continue;
    }
    entries.sort((a, b) => a.name.localeCompare(b.name));
    for (const entry of entries) {
      signal?.throwIfAborted();
      if (entry.isSymbolicLink()) continue;
      const childRel = rel ? posix.join(rel, entry.name) : entry.name;
      const childAbs = join(abs, entry.name);
      if (entry.isDirectory()) {
        if (defaultSkippedDirs.has(entry.name)) continue;
        // Double-check with lstat to reject swapped symlinks.
        try {
          const st = await lstat(childAbs);
          if (st.isDirectory() && !st.isSymbolicLink()) queue.push({ abs: childAbs, rel: childRel });
        } catch { /* skip disappearing dirs */ }
        continue;
      }
      if (!entry.isFile()) continue;
      if (++filesScanned > maxWalkFiles) {
        truncated = true;
        break;
      }
      if (globRe && !globRe.test(childRel)) continue;
      files.push(childRel);
      if (files.length >= maxResults) {
        truncated = true;
        break;
      }
    }
    if (truncated) break;
  }
  return { files, truncated };
}

export async function listWorkspaceFiles(
  cwd: string,
  options: { dir?: string; glob?: string; limit?: number },
  signal?: AbortSignal,
): Promise<string> {
  const relDir = normalizeRelDir(options.dir);
  const globRe = options.glob ? compileGlob(options.glob) : undefined;
  const limit = Math.min(Math.max(1, Math.floor(options.limit ?? 200)), 500);
  const { files, truncated } = await walkFiles(cwd, relDir, globRe, limit, signal);
  if (!files.length) return "(no matching files)";
  return truncated ? `${files.join("\n")}\n... (truncated at ${files.length} files)` : files.join("\n");
}

export async function grepWorkspaceFiles(
  cwd: string,
  options: { pattern: string; dir?: string; glob?: string; literal?: boolean; ignore_case?: boolean; limit?: number },
  signal?: AbortSignal,
): Promise<string> {
  const pattern = options.pattern;
  if (!pattern || Buffer.byteLength(pattern) > maxPatternLen || pattern.includes("\0")) {
    throw new Error(workspaceSearchError);
  }
  const relDir = normalizeRelDir(options.dir);
  const globRe = options.glob ? compileGlob(options.glob) : undefined;
  const limit = Math.min(Math.max(1, Math.floor(options.limit ?? 50)), 200);

  let matcher: (line: string) => boolean;
  if (options.literal) {
    const needle = options.ignore_case ? pattern.toLowerCase() : pattern;
    matcher = options.ignore_case ? (line => line.toLowerCase().includes(needle)) : (line => line.includes(needle));
  } else {
    let re: RegExp;
    try {
      re = new RegExp(pattern, options.ignore_case ? "i" : "");
    } catch {
      throw new Error("Invalid regular expression pattern.");
    }
    matcher = line => re.test(line);
  }

  const { files } = await walkFiles(cwd, relDir, globRe, maxWalkFiles, signal);
  const matches: string[] = [];
  let truncated = false;

  for (const relPath of files) {
    signal?.throwIfAborted();
    let text: string;
    try {
      ({ text } = await readScopedText(cwd, relPath, maxGrepFileBytes, signal));
    } catch {
      continue;
    }
    const lines = text.split("\n");
    for (let i = 0; i < lines.length; i++) {
      const line = lines[i]!;
      if (!matcher(line)) continue;
      const excerpt = line.length <= maxLineExcerptChars ? line : `${line.slice(0, maxLineExcerptChars - 1)}…`;
      matches.push(`${relPath}:${i + 1}: ${excerpt}`);
      if (matches.length >= limit) {
        truncated = true;
        break;
      }
    }
    if (truncated) break;
  }

  if (!matches.length) return "(no matches)";
  return truncated ? `${matches.join("\n")}\n... (truncated at ${limit} matches)` : matches.join("\n");
}
