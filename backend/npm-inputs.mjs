export const npmLockPath = path => /^((?:.*\/)?node_modules\/(?:@[^/]+\/)?[^/]+)\//.exec(path)?.[1];
export const npmPackageName = path => path.split("node_modules/").at(-1);

// SDKs are separate builds but ship compressed inside the primary JS file.
export function primaryMetafiles(input) {
  return [input.main, ...Object.values(input.sdks).map(sdk => sdk.meta)];
}

// Keep the draft inventory and release verifier on the same definition of
// a contributor: bytes in a JS output, or QuickJS WASM in the asset pack.
export function npmContributors(input) {
  const { image, codemode, wasm, quickjsWasmPath, treeSitterWasmPaths } = input;
  const bundled = new Map();
  function contribute(path, bytes, output) {
    const row = bundled.get(path) ?? { bytes: 0, outputs: new Set() };
    row.bytes += bytes;
    row.outputs.add(output);
    bundled.set(path, row);
  }
  function collect(label, meta) {
    for (const output of Object.values(meta.outputs)) {
      for (const [path, { bytesInOutput }] of Object.entries(output.inputs)) {
        const name = npmLockPath(path);
        if (name && bytesInOutput) contribute(name, bytesInOutput, label);
      }
    }
  }
  for (const meta of primaryMetafiles(input)) collect("primary", meta);
  collect("image-worker", image);
  collect("codemode-worker", codemode);
  const quickjs = npmLockPath(quickjsWasmPath);
  if (!quickjs || npmPackageName(quickjs) !== "quickjs-wasi" || quickjsWasmPath !== `${quickjs}/quickjs.wasm`) {
    throw new Error("Missing QuickJS npm path; rerun npm run backend:bundle");
  }
  contribute(quickjs, wasm.quickjs.length, "codemode-wasm");
  for (const [asset, relPath] of Object.entries(treeSitterWasmPaths ?? {})) {
    const pkg = npmLockPath(relPath);
    if (!pkg || !wasm[asset]) throw new Error(`Missing tree-sitter npm path for ${asset}; rerun npm run backend:bundle`);
    contribute(pkg, wasm[asset].length, "tree-sitter-wasm");
  }
  return bundled;
}
