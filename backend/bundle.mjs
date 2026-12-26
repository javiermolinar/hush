import { build } from "esbuild";
import standaloneValidators from "ajv/dist/standalone/index.js";
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { createRequire, isBuiltin } from "node:module";
import { dirname, relative } from "node:path";
import { fileURLToPath } from "node:url";
import { gzipSync } from "node:zlib";
import { configureValidators } from "../server/src/validators.ts";

process.chdir(fileURLToPath(new URL("..", import.meta.url)));
if (process.argv.length > 2) throw new Error("usage: node backend/bundle.mjs");
const npmLockSha256 = createHash("sha256").update(readFileSync("package-lock.json")).digest("hex");
const common = {
  bundle: true,
  platform: "node",
  target: "node22.19",
  format: "esm",
  minify: true,
  keepNames: true,
  legalComments: "eof",
  metafile: true,
  plugins: [{
    name: "no-optional-native-addons",
    setup(builder) {
      builder.onResolve({ filter: /^(bufferutil|utf-8-validate|supports-color)$/ }, args =>
        ({ path: args.path, namespace: "optional-disabled" }));
      // All three upstream callers catch module load failure and use the JS/no-color path.
      builder.onLoad({ filter: /.*/, namespace: "optional-disabled" }, () =>
        ({ contents: 'throw new Error("optional dependency disabled in hush");' }));
    },
  }],
  banner: { js: 'import { createRequire as hushCreateRequire } from "node:module"; const require = hushCreateRequire(import.meta.url);' },
};

function check(result) {
  for (const out of Object.values(result.metafile.outputs)) {
    for (const dep of out.imports) {
      if (dep.external && !isBuiltin(dep.path)) throw new Error("bundle requires external dependency " + dep.path);
    }
  }
  return result;
}

// Worker JS is packed into .wasm-pack and loaded on demand through the open
// pack descriptor, keeping worker code out of the eager main-bundle parse path.
async function worker(entry, define, plugins = common.plugins) {
  const result = check(await build({ ...common, entryPoints: [entry], write: false, define, plugins,
    // In a data: URL worker, import.meta.url is not a valid createRequire base.
    banner: { js: 'import { createRequire as hushCreateRequire } from "node:module"; const require = hushCreateRequire(process.execPath);' },
  }));
  return {
    bytes: Buffer.from(result.outputFiles[0].contents),
    meta: result.metafile,
  };
}

// Use the verified source build, including its own wasm-bindgen glue. The
// registry WASM has no build inventory tied to its bytes. See app/wasm/README.md.
const glue = fileURLToPath(new URL("wasm/photon_rs.js", import.meta.url));
function pinned(path, want) {
  const bytes = readFileSync(path);
  if (createHash("sha256").update(bytes).digest("hex") !== want) throw new Error(`unexpected Photon asset: ${path}`);
  return bytes;
}
pinned(glue, "f69b97e56075b43a6f0a73447a405afe3f02f1903d056fb10e732dd1c9f52d46");
const photon = pinned(new URL("wasm/photon_rs_bg.wasm", import.meta.url),
  "65f13dd50eade4c615794aca1f9e689374e08a3bf563902eba57ce570c89ba21");
const photonGlue = { name: "pinned-photon-glue", setup(builder) {
  builder.onResolve({ filter: /^@silvia-odwyer\/photon\/photon_rs\.js$/ }, () => ({ path: glue }));
} };
const codemode = createRequire(import.meta.resolve("@earendil-works/pi-codemode"));
const quickjsSource = codemode.resolve("quickjs-wasi/quickjs.wasm");
const quickjs = readFileSync(quickjsSource);
const rootRequire = createRequire(import.meta.url);
const treeSitterWasmSources = [
  ["treeSitterWasm", rootRequire.resolve("web-tree-sitter/tree-sitter.wasm")],
  ["tsLangTypescript", rootRequire.resolve("tree-sitter-typescript/tree-sitter-typescript.wasm")],
  ["tsLangTsx", rootRequire.resolve("tree-sitter-typescript/tree-sitter-tsx.wasm")],
  ["tsLangJavascript", rootRequire.resolve("tree-sitter-javascript/tree-sitter-javascript.wasm")],
  ["tsLangGo", rootRequire.resolve("tree-sitter-go/tree-sitter-go.wasm")],
  ["tsLangPython", rootRequire.resolve("tree-sitter-python/tree-sitter-python.wasm")],
  ["tsLangRust", rootRequire.resolve("tree-sitter-rust/tree-sitter-rust.wasm")],
  ["tsLangC", rootRequire.resolve("tree-sitter-c/tree-sitter-c.wasm")],
  ["tsLangCpp", rootRequire.resolve("tree-sitter-cpp/tree-sitter-cpp.wasm")],
  ["tsLangJava", rootRequire.resolve("tree-sitter-java/tree-sitter-java.wasm")],
  ["tsLangBash", rootRequire.resolve("tree-sitter-bash/tree-sitter-bash.wasm")],
];
const treeSitterWasmAssets = treeSitterWasmSources.map(([name, path]) => [name, gzipSync(readFileSync(path), { level: 9 })]);
const treeSitterWasmPaths = Object.fromEntries(treeSitterWasmSources.map(([name, path]) => [name, relative(process.cwd(), path)]));
const [imageWorker, codemodeWorker] = await Promise.all([
  worker("backend/src/image-worker.ts", {}, [...common.plugins, photonGlue]),
  worker(fileURLToPath(import.meta.resolve("@earendil-works/pi-codemode/worker"))),
]);
const slice = (bytes, offset) => ({ offset, length: bytes.length, sha256: createHash("sha256").update(bytes).digest("hex") });
const packedAssets = [
  ["photon", photon],
  ["quickjs", quickjs],
  ["imageWorker", imageWorker.bytes],
  ["codemodeWorker", codemodeWorker.bytes],
  ...treeSitterWasmAssets,
];
let packOffset = 0;
const wasmIndex = Object.fromEntries(packedAssets.map(([name, bytes]) => {
  const entrySlice = slice(bytes, packOffset);
  packOffset += bytes.length;
  return [name, entrySlice];
}));
// Keep Pi's model catalogs as data, not a megabyte of object literals for
// V8 to compile and serialize into the first launch's code cache.
const modelData = { name: "model-catalog-json", setup(builder) {
  builder.onLoad({ filter: /[/\\]@earendil-works[/\\]pi-ai[/\\]dist[/\\]providers[/\\]data[/\\].+\.json$/ }, ({ path }) => {
    const json = readFileSync(path, "utf8");
    JSON.parse(json); // Reject invalid catalogs at build time, as the JSON loader would.
    const data = gzipSync(json).toString("base64");
    return { loader: "js", contents: `
      import { gunzipSync } from "node:zlib";
      export default JSON.parse(gunzipSync(Buffer.from("${data}", "base64")).toString("utf8"));
    ` };
  });
} };
// esbuild hoists external ESM imports even out of lazy OAuth and SDK modules.
// Keep these builtins behind their first use. Requiring node:http also avoids
// reading the lazy WebSocket getters (which initialize Undici on Node 26).
const lazyBuiltins = { name: "lazy-builtins", setup(builder) {
  builder.onResolve({ filter: /^node:(https?|readline)$/ }, args =>
    args.kind === "import-statement" ? { path: args.path, namespace: "lazy-builtin" } : undefined);
  builder.onLoad({ filter: /.*/, namespace: "lazy-builtin" }, ({ path }) =>
    ({ contents: `module.exports = require(${JSON.stringify(path)});` }));
} };
// Pi loads each API with import(), but a single-file build still makes V8
// parse all three SDKs at startup. Bundle only the exports Pi uses, and keep
// each SDK as compressed data inside its lazy module. Neither the extracted
// entry nor node_modules will be available when that module runs.
const sdkExports = {
  openai: ["default", "AzureOpenAI"],
  "@anthropic-ai/sdk": ["default"],
  "@google/genai": ["GoogleGenAI", "ResourceScope", "FinishReason", "FunctionCallingConfigMode", "ThinkingLevel"],
};
const sdks = {};
const lazySdks = { name: "lazy-sdks", setup(builder) {
  builder.onResolve({ filter: /^(openai|@anthropic-ai\/sdk|@google\/genai)$/ }, ({ path, resolveDir }) =>
    ({ path, namespace: "provider-sdk", pluginData: resolveDir }));
  builder.onLoad({ filter: /.*/, namespace: "provider-sdk" }, async ({ path, pluginData: resolveDir }) => {
    const names = sdkExports[path];
    // Resolve relative to Pi. Lower import() too: the CommonJS wrapper has
    // only the launcher's require, and check() rejects non-builtin imports.
    const sdk = check(await build({ ...common, write: false, format: "cjs", banner: {},
      supported: { "dynamic-import": false },
      stdin: { contents: `export { ${names.join(", ")} } from "${path}";`, resolveDir },
    }));
    const bytes = sdk.outputFiles[0].contents;
    sdks[path] = { meta: sdk.metafile, sha256: createHash("sha256").update(bytes).digest("hex") };
    const data = gzipSync(bytes).toString("base64");
    return { contents: `
      import { gunzipSync } from "node:zlib";
      const mod = { exports: {} };
      const source = gunzipSync(Buffer.from("${data}", "base64")).toString("utf8");
      require("node:vm").compileFunction(source, ["module", "require"], { filename: "hush-sdk/${path}.js" })(mod, require);
      ${names.map(name => name === "default" ? "export default mod.exports.default;" : `export const ${name} = mod.exports.${name};`).join("\n")}
    ` };
  });
} };
const wire = configureValidators(true);
const validators = standaloneValidators(wire.ajv, wire.exports);
const stem = "dist/hush-backend";
const entry = stem + ".mjs";
// The main bundle uses explicit task and tool names. Skip esbuild's runtime
// name wrappers here, but preserve names in workers and SDKs (e.g. OpenAI's
// User-Agent includes the client constructor name).
const main = check(await build({ ...common, keepNames: false, entryPoints: ["backend/src/entry.ts"], outfile: entry,
  define: {
    HUSH_WASM_INDEX: JSON.stringify(wasmIndex),
    HUSH_SYSTEM_PROMPT: JSON.stringify(readFileSync("backend/src/prompts/system.md", "utf8")),
  },
  plugins: [...common.plugins, modelData, lazyBuiltins, lazySdks, { name: "precompiled-wire-validators", setup(builder) {
    builder.onLoad({ filter: /[/\\]server[/\\]src[/\\]validators\.ts$/ }, ({ path }) =>
      ({ contents: validators, resolveDir: dirname(path), loader: "js" }));
  } }],
}));
writeFileSync(entry + ".wasm-pack", Buffer.concat(packedAssets.map(([, bytes]) => bytes)));
writeFileSync(stem + "-inputs.json", JSON.stringify({
  main: main.metafile, sdks, image: imageWorker.meta, codemode: codemodeWorker.meta, wasm: wasmIndex,
  npmLockSha256, quickjsWasmPath: relative(process.cwd(), quickjsSource), treeSitterWasmPaths,
}));
