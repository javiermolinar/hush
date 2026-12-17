import { open } from "node:fs/promises";
import { join } from "node:path";
import { DatabaseSync } from "node:sqlite";
import { setTimeout as delay } from "node:timers/promises";
import { BackendError } from "./config.js";
import { privateFile } from "./profile.js";

// The runtime lock also interlocks with the format-1 executable.
export const dataLock = (dir: string) => lockFile(join(dir, "owner.sqlite"));

// Never replace this inode while another process can be using it.
export async function lockFile(path: string, { attempts = 3, signal }: { attempts?: number; signal?: AbortSignal } = {}) {
  signal?.throwIfAborted();
  const file = await open(path, "wx", 0o600).catch((err: NodeJS.ErrnoException) => {
    if (err.code !== "EEXIST") throw err;
  });
  await file?.close();
  if (!await privateFile(path)) throw new BackendError("data_locked");
  for (const suffix of ["-wal", "-shm", "-journal"]) await privateFile(path + suffix);
  // On an empty lock database, simultaneous journal_mode reads can all
  // briefly hold a shared lock, then all lose their exclusive upgrade. Give
  // that transient contention a bounded retry; a live owner still wins.
  for (let attempt = 0; attempt < attempts; attempt++) {
    signal?.throwIfAborted();
    const db = new DatabaseSync(path);
    try {
      // Check the mode before taking the lock; WAL cannot exclude readers.
      const mode = db.prepare("PRAGMA journal_mode").get()?.journal_mode;
      if (mode !== "delete") throw new BackendError("data_locked");
      db.exec("PRAGMA busy_timeout = 0; BEGIN EXCLUSIVE");
      return () => db.close();
    } catch (error) {
      db.close();
      const code = (error as { errcode?: number }).errcode ?? 0;
      if (attempt + 1 === attempts || (code & 0xff) !== 5 && (code & 0xff) !== 6) break;
      await delay(5 + (process.pid + 7 * attempt) % 23, undefined, { signal });
    }
  }
  throw new BackendError("data_locked");
}
