import { execFileSync } from "node:child_process";
import { copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

process.chdir(fileURLToPath(new URL("../", import.meta.url)));

const usage = "Usage: mise run upgrade <X.Y.Z> (an exact release version; optional v prefix)";
const workspaces = ["backend", "server"];
const docs = ["README.md", "backend/README.md"];
const lock = "package-lock.json";
const read = path => readFileSync(path, "utf8");
// Only these packages track the Pi release number. Others, such as pi-images,
// are independently versioned and should resolve from upstream's dependencies.
const releasePackages = new Set([
  "@earendil-works/chord",
  "@earendil-works/pi-ai",
  "@earendil-works/pi-codemode",
  "@earendil-works/pi-durable",
  "@earendil-works/pi-mcp",
  "@earendil-works/pi-schema",
  "@earendil-works/pi-telemetry",
]);
const durableLink = /(https:\/\/github\.com\/earendil-works\/pi\/(?:blob|tree)\/)v\d+\.\d+\.\d+(?=\/packages\/durable\b)/g;

function upgrade(version) {
  const manifests = workspaces.map(workspace => `${workspace}/package.json`);
  const before = new Map(["package.json", lock, ...manifests, ...docs].map(path => [path, read(path)]));
  const after = new Map();
  const pins = new Map();
  for (const workspace of workspaces) {
    const path = `${workspace}/package.json`;
    const pkg = JSON.parse(before.get(path));
    const names = Object.keys(pkg.dependencies ?? {}).filter(name => releasePackages.has(name));
    if (!names.length) throw new Error(`No Pi dependencies in ${path}`);
    pins.set(workspace, names);
    if (names.some(name => pkg.dependencies[name] !== version)) {
      for (const name of names) pkg.dependencies[name] = version;
      after.set(path, JSON.stringify(pkg, null, 2) + "\n");
    }
  }
  const retag = text => text.replace(durableLink, `$1v${version}`);
  after.set("README.md", retag(before.get("README.md")));
  after.set("backend/README.md", before.get("backend/README.md").split(/(?=^## )/m)
    .map(section => section.startsWith("## Pi Durable references\n") ? retag(section) : section).join(""));

  // Resolve both workspaces together without touching the checkout on npm failure.
  const stage = mkdtempSync(join(tmpdir(), "hush-pi-upgrade-"));
  try {
    for (const workspace of workspaces) mkdirSync(join(stage, workspace));
    for (const path of ["package.json", lock, ...manifests]) {
      writeFileSync(join(stage, path), after.get(path) ?? before.get(path));
    }
    if (existsSync(".npmrc")) copyFileSync(".npmrc", join(stage, ".npmrc"));
    execFileSync("npm", ["install", "--workspaces", "--include-workspace-root", "--package-lock-only",
      "--ignore-scripts", "--no-audit", "--no-fund"], { cwd: stage, stdio: "inherit" });
    const updatedLock = read(join(stage, lock));
    const { packages } = JSON.parse(updatedLock);
    for (const [workspace, names] of pins) {
      for (const name of names) {
        const path = `node_modules/${name}`;
        const resolved = packages[`${workspace}/${path}`] ?? packages[path];
        if (packages[workspace]?.dependencies?.[name] !== version || resolved?.version !== version) {
          throw new Error(`Expected ${workspace} to lock ${name} to ${version}`);
        }
      }
    }
    for (const [path, pkg] of Object.entries(packages)) {
      if (releasePackages.has(path.split("node_modules/").at(-1)) && pkg.version !== version) {
        throw new Error(`${path} resolved to ${pkg.version}, expected Pi ${version}`);
      }
    }
    after.set(lock, updatedLock);
  } finally {
    rmSync(stage, { recursive: true, force: true });
  }

  for (const [path, original] of before) {
    if (read(path) !== original) throw new Error(`${path} changed while npm was resolving; rerun the upgrade`);
  }
  for (const [path, updated] of after) {
    if (updated !== before.get(path)) writeFileSync(path, updated);
  }
  console.log(`Pi ${version} pinned. Review the diff and follow the Pi upgrade checklist in CONTRIBUTING.md.`);
}

const args = process.argv.slice(2);
const version = /^v?((?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*))$/.exec(args[0])?.[1];
if (args.length === 1 && args[0] === "--help") {
  console.log(usage);
} else if (args.length !== 1 || !version) {
  console.error(usage);
  process.exitCode = 2;
} else {
  try {
    upgrade(version);
  } catch (error) {
    console.error(`Pi upgrade failed: ${error.message}`);
    process.exitCode = 1;
  }
}
