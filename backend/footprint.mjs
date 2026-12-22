// Run from the checkout root after a fresh npm install from the lockfile and
// backend bundle. Optional arguments are release archives for the size report,
// or --npm-inventory to print a draft redistribution table instead.
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { readFileSync, statSync } from "node:fs";
import { sep } from "node:path";
import { npmContributors, npmLockPath, npmPackageName, primaryMetafiles } from "./npm-inputs.mjs";

const args = process.argv.slice(2);
const lock = readFileSync("package-lock.json");
const { packages } = JSON.parse(lock);
const input = JSON.parse(readFileSync("dist/hush-backend-inputs.json"));
const bundled = npmContributors(input);

function printInventory() {
  if (args.length !== 1) throw new Error("Usage: node backend/footprint.mjs --npm-inventory");
  if (createHash("sha256").update(lock).digest("hex") !== input.npmLockSha256) {
    throw new Error("Bundle metadata is out of sync with package-lock.json; rerun mise run setup and npm run backend:bundle");
  }
  const lines = [...bundled].map(([path, { outputs }]) => {
    const { version, license, integrity } = packages[path] ?? {};
    if (![version, license, integrity].every(field => typeof field === "string" && field && !/[\t\r\n]/.test(field))) {
      throw new Error(`Missing or invalid npm lock metadata for ${path}`);
    }
    return [npmPackageName(path), version, license, [...outputs].sort().join(","), path, integrity].join("\t");
  });
  console.log(["package\tversion\tdeclared terms\toutput\tlock path\tintegrity", ...lines.sort()].join("\n"));
}

function printFootprint() {
  const rows = Object.entries(packages).filter(([p, meta]) => p.includes("node_modules/") && !meta.link);
  const installed = execFileSync("npm", ["ls", "--omit=dev", "--all", "--parseable"], { encoding: "utf8" }).trim().split("\n");
  const installedRuntime = new Set(installed.filter(path => path.includes(sep + "node_modules" + sep))
    .map(path => path.slice(path.indexOf(sep + "node_modules" + sep) + 1)).filter(path => packages[path] && !packages[path].dev));
  const piEdges = Object.fromEntries(primaryMetafiles(input).flatMap(meta => Object.entries(meta.inputs)).flatMap(([from, input]) => {
    const imports = input.imports.filter(dep => /node_modules\/@earendil-works\/pi-(coding-agent|tui)\//.test(dep.path) && npmLockPath(dep.path) !== npmLockPath(from));
    return imports.length ? [[from, imports.map(dep => dep.original ?? dep.path)]] : [];
  }));
  const byBytes = [...bundled].sort((a, b) => b[1].bytes - a[1].bytes);
  const entry = "dist/hush-backend.mjs";
  console.log(JSON.stringify({ node: process.version, platform: process.platform, arch: process.arch,
    bundleBytes: statSync(entry).size, wasmPackBytes: statSync(entry + ".wasm-pack").size,
    archives: Object.fromEntries(args.map(path => [path, statSync(path).size])),
    npm: { lockEntries: rows.length, lockRuntimeEntries: rows.filter(([, meta]) => !meta.dev).length,
      installedRuntimeEntries: installedRuntime.size, shippedContributors: bundled.size },
    contributors: byBytes.map(([path, { bytes }]) => ({ path, bytes, lockDevelopmentOnly: packages[path]?.dev === true })),
    installedOnly: [...installedRuntime].filter(path => !bundled.has(path)).sort(),
    piEdges,
  }, null, 2));
}

if (args[0] === "--npm-inventory") printInventory();
else printFootprint();
