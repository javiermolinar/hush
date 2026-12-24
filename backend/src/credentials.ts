import { spawn } from "node:child_process";
import { createHash } from "node:crypto";
import { open, realpath } from "node:fs/promises";
import { basename, dirname, isAbsolute, join } from "node:path";
import { DatabaseSync } from "node:sqlite";
import { setTimeout as delay } from "node:timers/promises";
import type { AuthOperationOptions, Credential, CredentialStore, OAuthCredential } from "@earendil-works/pi-ai";
import { authProvider, authProviders, defaultAuthProvider } from "./auth-providers.js";
import { privateDirectory, privateFile, type ProfileWrites } from "./profile.js";

const maxCredentialBytes = 64 * 1024; // private pipe and platform helper bound
const advice = {
  locked: "Hush keyring is locked or unavailable. Unlock the login Keychain or the session's Secret Service on the backend host, then retry 'hush auth status'.",
  helper: "Hush keyring helper is unavailable. Start the backend with the installed hush binary (or set HUSH_KEYRING_HELPER to its trusted absolute path).",
  busy: "Hush keyring is busy with another sign-in, refresh, or logout. Wait for it to finish, then retry.",
  record: "The Hush keyring credential is invalid. Remove it with 'hush auth logout PROVIDER' and sign in again.",
} as const;

class CredentialError extends Error {
  constructor(readonly kind: keyof typeof advice) { super(advice[kind]); }
}

export function credentialAdvice(error: unknown) {
  for (let i = 0; i < 8 && error instanceof Error; i++, error = error.cause) {
    if (error instanceof CredentialError) return advice[error.kind];
  }
}

export function keyringUnavailable(error: unknown) {
  for (let i = 0; i < 8 && error instanceof Error; i++, error = error.cause) {
    if (error instanceof CredentialError) return error.kind === "helper" || error.kind === "locked";
  }
  return false;
}

export async function acquireCredentialLock(dir: string, signal?: AbortSignal) {
  const stateDir = join(dir, "state");
  const path = join(stateDir, "keyring-lock.sqlite");
  let db: DatabaseSync;
  try {
    signal?.throwIfAborted();
    await privateDirectory(stateDir, true);
    const file = await open(path, "wx", 0o600).catch((error: NodeJS.ErrnoException) => {
      if (error.code !== "EEXIST") throw error;
    });
    await file?.close();
    if (!await privateFile(path)) throw new Error("missing lock");
    for (const suffix of ["-wal", "-shm", "-journal"]) await privateFile(path + suffix);
    db = new DatabaseSync(path);
  } catch (error) {
    signal?.throwIfAborted();
    throw new CredentialError("locked");
  }
  try {
    db.exec("PRAGMA busy_timeout = 0");
    const deadline = performance.now() + 20_000;
    for (;;) {
      signal?.throwIfAborted();
      try {
        // A kernel-owned lock, also released if this process dies. Nothing
        // (especially no credential data) is written to this database.
        db.exec("BEGIN EXCLUSIVE");
        return () => db.close();
      } catch (error) {
        const errcode = (error as { errcode?: number }).errcode ?? 0;
        if ((errcode & 0xff) !== 5 && (errcode & 0xff) !== 6) throw new CredentialError("locked");
        if (performance.now() >= deadline) throw new CredentialError("busy");
        await delay(50, undefined, { signal });
      }
    }
  } catch (error) {
    db.close();
    throw error;
  }
}

function canonicalRecord(id: string, value: unknown): OAuthCredential {
  if (!value || typeof value !== "object" || Array.isArray(value)) throw new CredentialError("record");
  const fields = value as Record<string, unknown>;
  const { type, access, refresh, expires, accountId } = fields;
  if (type !== "oauth" || typeof access !== "string" || !access || typeof refresh !== "string" ||
      (!refresh && id !== "openrouter") || typeof expires !== "number" || !Number.isFinite(expires) || expires <= 0 ||
      (id === defaultAuthProvider && (typeof accountId !== "string" || !accountId))) {
    throw new CredentialError("record");
  }
  // Pi uses extra fields during refresh and model selection (e.g. ChatGPT's
  // issued client ID and Copilot's available model IDs). Keep them intact.
  return { ...fields, type, access, refresh, expires };
}

// One outstanding get per pipe. Simultaneous calls, mutations and older
// helpers keep the original one-shot path. No result survives a request.
function readPipe(path: string, env: NodeJS.ProcessEnv) {
  const child = spawn(path, ["--hush-internal-keyring-reads"], { env, stdio: ["pipe", "pipe", "ignore"] });
  child.unref();
  (child.stdin as import("node:net").Socket).unref();
  (child.stdout as import("node:net").Socket).unref();
  let count = 0, dead = false, idle: NodeJS.Timeout | undefined;
  let pending: ((part?: Buffer) => void) | undefined;
  function stop() {
    if (dead) return;
    dead = true;
    clearTimeout(idle);
    child.kill("SIGKILL");
    pending?.();
  }
  child.on("error", stop).on("close", stop);
  child.stdin.on("error", stop);
  child.stdout.on("error", stop).on("data", (part: Buffer) => {
    try { if (pending) pending(part); else stop(); } finally { part.fill(0); }
  });
  return {
    get dead() { return dead; },
    get busy() { return !!pending; },
    request(input: string, signal?: AbortSignal) {
      clearTimeout(idle);
      return new Promise<string | undefined>((resolve, reject) => {
        const header = Buffer.alloc(5);
        let used = 0, data: Buffer | undefined;
        const timer = setTimeout(() => finish(new CredentialError("locked")), 4000);
        const abort = () => finish(signal!.reason);
        function finish(error?: unknown, retry = false) {
          pending = undefined;
          clearTimeout(timer);
          signal?.removeEventListener("abort", abort);
          // A late body must never be parsed as the next request's header.
          if (retry || signal?.aborted || !data || used !== header.length + data.length || ++count >= 128) stop();
          else idle = setTimeout(stop, 30000).unref();
          if (signal?.aborted || error) reject(signal?.aborted ? signal.reason : error);
          else resolve(retry ? undefined : data!.toString("utf8"));
          data?.fill(0);
        }
        pending = part => {
          if (!part) return finish(undefined, true);
          let offset = 0;
          if (used < 5) {
            offset = part.copy(header, used);
            used += offset;
            if (used < 5) return;
            const n = header.readUInt32BE(1);
            if (n > maxCredentialBytes || ![0, 2, 3].includes(header[0]) || (header[0] && n))
              return finish(new CredentialError("record"));
            data = Buffer.alloc(n);
          }
          if (used - 5 + part.length - offset > data!.length) {
            stop(); return;
          }
          used += part.copy(data!, used - 5, offset);
          if (used === data!.length + 5) finish(header[0] ? new CredentialError(header[0] === 2 ? "record" : "locked") : undefined);
        };
        signal?.addEventListener("abort", abort, { once: true });
        child.stdin.write(input + "\n");
      });
    },
  };
}

class ProfileKeyring implements CredentialStore {
  #pipe?: ReturnType<typeof readPipe>;
  readonly #helper = process.env.HUSH_KEYRING_HELPER;
  // The keychain belongs to the OS account, not a possibly overridden
  // application HOME. Linux additionally needs the logged-in session bus.
  readonly #env = { PATH: "/usr/bin:/bin",
    DBUS_SESSION_BUS_ADDRESS: process.platform === "linux" ? process.env.DBUS_SESSION_BUS_ADDRESS : undefined };

  constructor(private readonly dir: string, private readonly scope: string) {}

  async #call(operation: "get" | "set" | "delete", id: string, record?: OAuthCredential, signal?: AbortSignal) {
    signal?.throwIfAborted();
    if (!this.#helper || !isAbsolute(this.#helper)) throw new CredentialError("helper");
    if (record && Buffer.byteLength(JSON.stringify(record)) > maxCredentialBytes) throw new CredentialError("record");
    const input = JSON.stringify({ operation, scope: this.scope,
      provider: id === defaultAuthProvider ? undefined : id, record });
    if (operation === "get" && basename(this.#helper) === "hush") {
      if (!this.#pipe || this.#pipe.dead) this.#pipe = readPipe(this.#helper, this.#env);
      if (!this.#pipe.busy) {
        const response = await this.#pipe.request(input, signal);
        if (response !== undefined) return response;
        signal?.throwIfAborted();
      }
    }
    return new Promise<string>((resolve, reject) => {
      const child = spawn(this.#helper!, ["--hush-internal-keyring"], {
        env: this.#env, stdio: ["pipe", "pipe", "ignore"], signal, timeout: 4_000, killSignal: "SIGKILL",
      });
      const chunks: Buffer[] = [];
      let size = 0, failed = false, launchFailed = false;
      child.on("error", () => { failed = true; launchFailed = child.pid === undefined; });
      child.stdin.on("error", () => { failed = true; });
      child.stdout.on("data", (chunk: Buffer) => {
        size += chunk.length;
        if (size > maxCredentialBytes) { failed = true; child.kill("SIGKILL"); }
        else chunks.push(chunk);
      });
      // Wait for close, not the abort notification, before releasing a mutation lock.
      child.on("close", code => {
        try {
          signal?.throwIfAborted();
          if (launchFailed) throw new CredentialError("helper");
          if (failed || code !== 0) throw new CredentialError(code === 2 ? "record" : "locked");
          if (operation !== "get" && size !== 0) throw new CredentialError("record");
          resolve(Buffer.concat(chunks, size).toString("utf8"));
        } catch (error) { reject(error); }
        finally { for (const chunk of chunks) chunk.fill(0); }
      });
      child.stdin.end(input);
    });
  }

  async read(id: string, options?: AuthOperationOptions) {
    if (!authProvider(id)) return;
    const data = await this.#call("get", id, undefined, options?.signal);
    if (!data) return;
    try { return canonicalRecord(id, JSON.parse(data)); }
    catch { throw new CredentialError("record"); }
  }

  async list(options?: AuthOperationOptions) {
    const entries = await Promise.all(authProviders.map(async ({ id }) => {
      const saved = await this.read(id, options);
      return saved ? { providerId: id, type: saved.type } : undefined;
    }));
    return entries.filter(entry => entry !== undefined);
  }

  modify(id: string, edit: (current: Credential | undefined) => Promise<Credential | undefined>, options?: AuthOperationOptions) {
    return this.exclusive(store => store.modify(id, edit, options), options?.signal);
  }

  delete(id: string, options?: AuthOperationOptions) {
    return this.exclusive(store => store.delete(id, options), options?.signal);
  }

  // A locked view prevents reacquiring the same lock when ModelRuntime writes
  // at the end of interactive login. Logout cannot interleave with that login.
  async exclusive<T>(job: (store: CredentialStore) => Promise<T>, signal?: AbortSignal): Promise<T> {
    const unlock = await acquireCredentialLock(this.dir, signal);
    let active = true;
    try {
      signal?.throwIfAborted();
      return await job({
        read: this.read.bind(this), list: this.list.bind(this),
        modify: async (id, edit, options) => {
          if (!active || !authProvider(id)) throw new CredentialError("record");
          const current = await this.read(id, options);
          options?.signal?.throwIfAborted();
          const next = await edit(current);
          options?.signal?.throwIfAborted();
          if (next === undefined) return current;
          const record = canonicalRecord(id, next);
          await this.#call("set", id, record);
          return record;
        },
        delete: async (id, options) => {
          if (!active || !authProvider(id)) throw new CredentialError("record");
          options?.signal?.throwIfAborted();
          await this.#call("delete", id);
        },
      });
    } finally { active = false; unlock(); }
  }
}

function trackedStore(store: CredentialStore, writes: ProfileWrites): CredentialStore {
  return {
    read: store.read.bind(store), list: store.list.bind(store),
    modify: (...args) => writes.track(store.modify(...args)),
    delete: (...args) => writes.track(store.delete(...args)),
  };
}

function readOnly(read: CredentialStore["read"]): CredentialStore {
  const immutable = async () => { throw new Error("Private credential store cannot write"); };
  return {
    async read(id, options) {
      options?.signal?.throwIfAborted();
      const saved = await read(id, options);
      if (saved?.type === "oauth" && saved.expires <= Date.now() + 5 * 60_000) return;
      return saved;
    },
    list: async () => [], modify: immutable, delete: immutable,
  };
}

async function profileScope(dir: string) {
  const real = await realpath(dir).catch(async () => join(await realpath(dirname(dir)).catch(() => dirname(dir)), basename(dir)));
  return createHash("sha256").update(real).digest("hex");
}

export async function hushCredentialStore(dir: string, options: { readOnly?: boolean; writes?: ProfileWrites } = {}):
    Promise<{ credentials: CredentialStore; keyring: ProfileKeyring }> {
  const scope = await profileScope(dir);
  const keyring = new ProfileKeyring(dir, scope);
  if (options.readOnly) return { credentials: readOnly(keyring.read.bind(keyring)), keyring };
  const credentials = options.writes ? trackedStore(keyring, options.writes) : keyring;
  return { credentials, keyring };
}
