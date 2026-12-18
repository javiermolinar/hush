import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { test } from "node:test";

const old = "1.0.0";
const target = "2.3.4";
const ai = "@earendil-works/pi-ai";
const chord = "@earendil-works/chord";
const durable = "@earendil-works/pi-durable";
const mcp = "@earendil-works/pi-mcp";
const images = "@earendil-works/pi-images";
const imagesVersion = "0.1.1";
const telemetry = "@earendil-works/pi-telemetry";
const workspaces = ["backend", "server"];
const paths = ["package.json", "package-lock.json", ...workspaces.map(ws => `${ws}/package.json`), "README.md", "backend/README.md"];

function fixture(t, telemetryVersion = target) {
  const root = mkdtempSync(join(tmpdir(), "hush-test-pi-upgrade-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const path = file => join(root, file);
  const read = file => readFileSync(path(file), "utf8");
  const write = (file, text) => {
    mkdirSync(dirname(path(file)), { recursive: true });
    writeFileSync(path(file), text);
  };
  const json = (file, data) => write(file, JSON.stringify(data, null, 2) + "\n");
  const project = { name: "hush-test", version: "0.0.0", workspaces };
  const packages = { "": project };
  json("package.json", { ...project, scripts: { "pi:upgrade": "node scripts/upgrade-pi.mjs" } });
  for (const workspace of workspaces) {
    const name = `@hush/${workspace}`;
    const pkg = { name, version: "0.0.0", dependencies: {
      ...(workspace === "backend" ? { [chord]: old, [ai]: old, [mcp]: old, yaml: "2.9.0" } : {}), [durable]: old,
    } };
    json(`${workspace}/package.json`, pkg);
    packages[workspace] = pkg;
    packages[`node_modules/${name}`] = { resolved: workspace, link: true };
  }
  // Seed the target records to exercise npm's workspace resolution offline.
  for (const [name, version] of [[ai, target], [chord, target], [durable, target], [mcp, target], [telemetry, telemetryVersion],
    [images, imagesVersion], ["yaml", "2.9.0"]]) {
    packages[`node_modules/${name}`] = { version,
      resolved: `https://registry.npmjs.org/${name}/-/${name.split("/").at(-1)}-${version}.tgz` };
  }
  packages[`node_modules/${durable}`].dependencies = { [images]: imagesVersion, [telemetry]: telemetryVersion };
  json("package-lock.json", { name: project.name, version: project.version, lockfileVersion: 3, packages });
  write("README.md", `https://github.com/earendil-works/pi/tree/v${old}/packages/durable\n`);
  write("backend/README.md", `## Pi Durable references\nhttps://github.com/earendil-works/pi/blob/v${old}/packages/durable/docs/spec.md\n\n` +
    `## Store cutover\nPredecessor: https://github.com/earendil-works/pi/tree/v${old}/packages/durable\n`);
  mkdirSync(path("scripts"));
  copyFileSync(new URL("./upgrade-pi.mjs", import.meta.url), path("scripts/upgrade-pi.mjs"));
  const run = (...args) => {
    const child = spawnSync("npm", ["run", "pi:upgrade", "--", ...args], {
      cwd: root, encoding: "utf8", timeout: 30_000,
      env: { ...process.env, npm_config_offline: "true", npm_config_cache: path("npm-cache"),
        npm_config_userconfig: path("user-npmrc"), npm_config_globalconfig: path("global-npmrc") },
    });
    assert.ifError(child.error);
    return child;
  };
  return { read, run, path, snapshot: () => paths.map(read) };
}

test("pi:upgrade aligns both workspaces, locks the target, and refreshes the Durable links", t => {
  const { read, run, path, snapshot } = fixture(t);
  const result = run(`v${target}`);
  assert.equal(result.status, 0, result.stderr);
  const { packages } = JSON.parse(read("package-lock.json"));
  const backend = { [chord]: target, [ai]: target, [mcp]: target, [durable]: target, yaml: "2.9.0" };
  const server = { [durable]: target };
  assert.deepEqual(JSON.parse(read("backend/package.json")).dependencies, backend);
  assert.deepEqual(JSON.parse(read("server/package.json")).dependencies, server);
  assert.deepEqual(packages.backend.dependencies, backend);
  assert.deepEqual(packages.server.dependencies, server);
  assert.equal(packages[`node_modules/${telemetry}`].version, target);
  assert.equal(packages[`node_modules/${images}`].version, imagesVersion);
  assert.equal(read("README.md"), `https://github.com/earendil-works/pi/tree/v${target}/packages/durable\n`);
  assert.equal(read("backend/README.md"), `## Pi Durable references\nhttps://github.com/earendil-works/pi/blob/v${target}/packages/durable/docs/spec.md\n\n` +
    `## Store cutover\nPredecessor: https://github.com/earendil-works/pi/tree/v${old}/packages/durable\n`);
  assert.equal(existsSync(path("node_modules")), false);
  const after = snapshot();
  const repeated = run(target);
  assert.equal(repeated.status, 0, repeated.stderr);
  assert.deepEqual(snapshot(), after);
});

test("pi:upgrade leaves the checkout unchanged if npm cannot resolve the target", t => {
  const { run, snapshot } = fixture(t);
  const before = snapshot();
  const result = run("99.0.0");
  assert.equal(result.status, 1, result.stderr);
  assert.match(result.stderr, /ENOTCACHED/);
  assert.deepEqual(snapshot(), before);
});

test("pi:upgrade rejects mixed Pi versions in the resolved lock", t => {
  const { run, snapshot } = fixture(t, old);
  const before = snapshot();
  const result = run(target);
  assert.equal(result.status, 1, result.stderr);
  assert.match(result.stderr, /pi-telemetry resolved to/);
  assert.deepEqual(snapshot(), before);
});

test("pi:upgrade requires an exact version", t => {
  const { run, snapshot } = fixture(t);
  const before = snapshot();
  for (const args of [[], ["latest"], ["^2.3.4"]]) {
    const result = run(...args);
    assert.equal(result.status, 2, result.stderr);
    assert.match(result.stderr, /Usage: mise run upgrade/);
  }
  assert.deepEqual(snapshot(), before);
});
