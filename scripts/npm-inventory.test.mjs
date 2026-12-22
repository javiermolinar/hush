import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const footprint = fileURLToPath(new URL("../backend/footprint.mjs", import.meta.url));
const pi = "node_modules/@earendil-works/pi-codemode";
const quickjs = `${pi}/node_modules/quickjs-wasi`;
const sdk = "node_modules/openai";
const meta = inputs => ({ outputs: { "entry.js": { inputs: Object.fromEntries(
  Object.entries(inputs).map(([path, bytesInOutput]) => [path, { bytesInOutput }])),
} } });

function fixture(t, { stale, missingLicense } = {}) {
  const cwd = mkdtempSync(join(tmpdir(), "hush-npm-inventory-"));
  t.after(() => rmSync(cwd, { force: true, recursive: true }));
  mkdirSync(join(cwd, "dist"));
  const lock = JSON.stringify({ packages: {
    [pi]: { version: "2.3.4", license: "MIT", integrity: "sha512-test-pi" },
    [sdk]: { version: "1.2.3", license: "MIT", integrity: "sha512-test-sdk" },
    [quickjs]: { version: "3.4.5", license: missingLicense ? undefined : "MIT", integrity: "sha512-test-wasm" },
  } });
  writeFileSync(join(cwd, "package-lock.json"), lock);
  writeFileSync(join(cwd, "dist/hush-backend-inputs.json"), JSON.stringify({
    npmLockSha256: createHash("sha256").update(stale ? "old lock" : lock).digest("hex"),
    main: meta({ [`${pi}/dist/index.js`]: 42, "backend/src/entry.ts": 13, "node_modules/shaken/index.js": 0 }),
    sdks: { openai: { meta: meta({ [`${sdk}/index.mjs`]: 32 }) } },
    image: meta({}),
    codemode: meta({ [`${pi}/dist/worker.js`]: 21 }),
    quickjsWasmPath: `${quickjs}/quickjs.wasm`,
    wasm: { quickjs: { length: 10 } },
  }));
  return spawnSync(process.execPath, [footprint, "--npm-inventory"], { cwd, encoding: "utf8" });
}

test("npm inventory joins bundled outputs and the packed WASM to their lock entries", t => {
  const result = fixture(t);
  assert.equal(result.status, 0, result.stderr);
  assert.equal(result.stdout, [
    "package\tversion\tdeclared terms\toutput\tlock path\tintegrity",
    `@earendil-works/pi-codemode\t2.3.4\tMIT\tcodemode-worker,primary\t${pi}\tsha512-test-pi`,
    `openai\t1.2.3\tMIT\tprimary\t${sdk}\tsha512-test-sdk`,
    `quickjs-wasi\t3.4.5\tMIT\tcodemode-wasm\t${quickjs}\tsha512-test-wasm`,
    "",
  ].join("\n"));
});

test("npm inventory fails without printing a draft when the bundle report is stale", t => {
  const result = fixture(t, { stale: true });
  assert.equal(result.status, 1);
  assert.match(result.stderr, /out of sync with package-lock\.json/);
  assert.equal(result.stdout, "");
});

test("npm inventory refuses to guess missing lock metadata", t => {
  const result = fixture(t, { missingLicense: true });
  assert.equal(result.status, 1);
  assert.match(result.stderr, /Missing or invalid npm lock metadata.*quickjs-wasi/);
  assert.equal(result.stdout, "");
});
