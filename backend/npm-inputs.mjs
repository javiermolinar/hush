export const npmLockPath = path => /^((?:.*\/)?node_modules\/(?:@[^/]+\/)?[^/]+)\//.exec(path)?.[1];
export const npmPackageName = path => path.split("node_modules/").at(-1);

// Keep the draft inventory and release verifier on the same definition of
// a contributor: bytes in a JS output, or QuickJS WASM in the asset pack.
export function npmContributors(input) {
  const { main, image, codemode, wasm, quickjsWasmPath } = input;
  const bundled = new Map();
  function contribute(path, bytes, output) {
    const row = bundled.get(path) ?? { bytes: 0, outputs: new Set() };
    row.bytes += bytes;
    row.outputs.add(output);
    bundled.set(path, row);
  }
  for (const [label, meta] of [["primary", main], ["image-worker", image], ["codemode-worker", codemode]]) {
    for (const output of Object.values(meta.outputs)) {
      for (const [path, { bytesInOutput }] of Object.entries(output.inputs)) {
        const name = npmLockPath(path);
        if (name && bytesInOutput) contribute(name, bytesInOutput, label);
      }
    }
  }
  const quickjs = npmLockPath(quickjsWasmPath);
  if (!quickjs || npmPackageName(quickjs) !== "quickjs-wasi" || quickjsWasmPath !== `${quickjs}/quickjs.wasm`) {
    throw new Error("Missing QuickJS npm path; rerun npm run backend:bundle");
  }
  contribute(quickjs, wasm.quickjs.length, "codemode-wasm");
  return bundled;
}
