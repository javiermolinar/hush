import { createHash } from "node:crypto";
import { constants } from "node:fs";
import { open, type FileHandle } from "node:fs/promises";
import { BackendError } from "./config.js";

export type TreeSitterGrammarAsset =
  | "tsLangTypescript"
  | "tsLangTsx"
  | "tsLangJavascript"
  | "tsLangGo"
  | "tsLangPython"
  | "tsLangRust"
  | "tsLangC"
  | "tsLangCpp"
  | "tsLangJava"
  | "tsLangBash";

export type WasmAsset = "photon" | "quickjs" | "imageWorker" | "codemodeWorker" | "treeSitterWasm" | TreeSitterGrammarAsset;
export type WorkerAsset = "imageWorker" | "codemodeWorker";
type Slice = { offset: number; length: number; sha256: string };
declare const HUSH_WASM_INDEX: Record<WasmAsset, Slice> | undefined;

// The launcher unlinks its extraction directory after ready. Keep the inode
// open, but don't read, decode, hash or compile any WASM or worker JS until a tool needs it.
export class WasmAssets {
  readonly #workerUrls = new Map<WorkerAsset, Promise<URL>>();

  private constructor(private readonly file: FileHandle, private readonly index: Record<WasmAsset, Slice>) {}

  static async open(entry: string): Promise<WasmAssets | undefined> {
    if (typeof HUSH_WASM_INDEX === "undefined") return;
    let file: FileHandle | undefined;
    try {
      file = await open(new URL(entry + ".wasm-pack"), constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
      const st = await file.stat();
      let size = 0;
      for (const slice of Object.values(HUSH_WASM_INDEX)) {
        size = Math.max(size, slice.offset + slice.length);
      }
      if (!st.isFile() || st.size !== size) throw new BackendError("wasm_pack");
      return new WasmAssets(file, HUSH_WASM_INDEX);
    } catch {
      await file?.close().catch(() => {});
      throw new BackendError("wasm_pack");
    }
  }

  async read(asset: WasmAsset): Promise<Buffer<ArrayBuffer>> {
    const { offset, length, sha256 } = this.index[asset];
    const bytes = Buffer.alloc(length);
    for (let n = 0; n < length;) {
      const { bytesRead } = await this.file.read(bytes, n, length - n, offset + n);
      if (!bytesRead) throw new Error("truncated backend WASM pack");
      n += bytesRead;
    }
    // The hash is in the entry that the store gate and release checks bind.
    if (createHash("sha256").update(bytes).digest("hex") !== sha256) throw new Error("bad backend WASM asset");
    return bytes;
  }

  readWorkerUrl(asset: WorkerAsset): Promise<URL> {
    let pending = this.#workerUrls.get(asset);
    if (!pending) {
      pending = this.read(asset).then(
        bytes => new URL("data:text/javascript;base64," + bytes.toString("base64")),
        err => {
          this.#workerUrls.delete(asset);
          throw err;
        },
      );
      this.#workerUrls.set(asset, pending);
    }
    return pending;
  }

  close() { return this.file.close(); }
}
