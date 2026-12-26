// Check the archive that will be uploaded against the reviewed byte inputs
// and attribution inventory. Missing or changed inputs fail verification.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { lstatSync, readFileSync, readdirSync } from 'node:fs';
import { join } from 'node:path';
import { gunzipSync } from 'node:zlib';
import { npmContributors, npmPackageName, primaryMetafiles } from '../../backend/npm-inputs.mjs';

const [install, os] = process.argv.slice(2);
assert.ok(install && ['linux', 'darwin'].includes(os));
const root = 'app/redistribution';
const notices = join(install, 'THIRD_PARTY_NOTICES');
const read = path => {
  assert.ok(lstatSync(path).isFile(), `expected regular file: ${path}`);
  return readFileSync(path);
};
const sha = bytes => createHash('sha256').update(bytes).digest('hex');
const table = bytes => bytes.toString('utf8').trimEnd().split('\n').slice(1).map(row => row.split('\t'));
assert.deepEqual(readdirSync(install).sort(), ['LICENSE', 'THIRD_PARTY_NOTICES', 'hush']);
assert.deepEqual(read(join(install, 'LICENSE')), read('LICENSE'));
assert.ok(lstatSync(notices).isDirectory());
assert.deepEqual(readdirSync(notices).sort(), ['INDEX.tsv', 'README.txt', 'texts']);
assert.ok(read(join(notices, 'README.txt')).length > 0);
assert.ok(lstatSync(join(notices, 'texts')).isDirectory());
const index = read(join(notices, 'INDEX.tsv'));
assert.deepEqual(index, read(join(root, 'THIRD_PARTY_NOTICES', 'INDEX.tsv')));
const rows = table(index);
const texts = new Set();
for (const row of rows) {
  assert.equal(row.length, 5, row.join('\t'));
  const m = /^texts\/([a-f0-9]{64})\.txt$/.exec(row[4]);
  assert.ok(m, `invalid notice reference: ${row[4]}`);
  if (!texts.has(m[1])) assert.equal(sha(read(join(notices, row[4]))), m[1], row[4]);
  texts.add(m[1]);
}
assert.deepEqual(readdirSync(join(notices, 'texts')).sort(), [...texts].sort().map(h => `${h}.txt`));
const indexed = new Set(rows.map(([name, version]) => `${name}@${version}`));
const lock = read('package-lock.json');
const lockHash = sha(lock);
assert.equal(lockHash, 'd87bf31a0afdec1f142d91b85fc649c62c4e3878ad7a1318360ec42a2d0e8f7a', 'refresh attribution for a changed npm lock');
const pkgs = JSON.parse(lock).packages;
// pi-mcp is the standalone transport client. Neither the Pi CLI nor the MCP SDK ships with Hush.
const piOnly = /(?:^|\/)node_modules\/(?:@earendil-works\/pi-(?:coding-agent|tui)|@modelcontextprotocol\/sdk)(?:\/|$)/;
assert.ok(!Object.keys(pkgs).some(path => piOnly.test(path)), 'Pi CLI dependencies present in the lockfile');
const input = JSON.parse(read('dist/hush-backend-inputs.json'));
assert.equal(input.npmLockSha256, lockHash, 'bundle metadata is out of sync with package-lock.json');
for (const meta of [...primaryMetafiles(input), input.image, input.codemode]) {
  assert.ok(!Object.keys(meta.inputs).some(path => piOnly.test(path) || path.startsWith('backend/compat/')),
    'Pi compatibility inputs present in the bundle');
}
const contributing = npmContributors(input);
const audited = new Set();
for (const row of table(read(join(root, 'embedded-npm-lock.tsv')))) {
  assert.equal(row.length, 6, row.join('\t'));
  const [name, version, terms, outputs, path, integrity] = row;
  assert.ok(!audited.has(path), `duplicate inventory row: ${path}`);
  assert.equal(name, npmPackageName(path), path);
  assert.equal(pkgs[path]?.integrity, integrity, path);
  assert.equal(pkgs[path].version, version, path);
  assert.equal(pkgs[path].license, terms, path);
  const contributor = contributing.get(path);
  assert.ok(contributor, `not an npm byte contributor: ${path}`);
  assert.equal([...contributor.outputs].sort().join(','), outputs, `npm output labels changed: ${path}`);
  assert.ok(indexed.has(`${name}@${version}`), `missing license: ${name}@${version}`);
  audited.add(path);
}
assert.deepEqual([...contributing.keys()].sort(), [...audited].sort(), 'npm byte contributors changed');

const bundle = read('dist/hush-backend.mjs');
const pack = read('dist/hush-backend.mjs.wasm-pack');
const bytes = read(join(install, 'hush'));
assert.ok(bytes.includes(bundle), 'archive executable does not contain measured backend');
assert.ok(bytes.includes(sha(bundle)), 'archive executable does not contain measured backend digest');
assert.ok(bytes.includes(pack), 'archive executable does not contain measured WASM pack');
const inlineWorkers = Array.from(bundle.toString('utf8').matchAll(/data:text\/javascript;base64,([A-Za-z0-9+/=]{100,})/g));
assert.equal(inlineWorkers.length, 0, 'lazy workers must not be inlined in primary bundle');
const workerSources = [];
const embeddedWasm = new Set();
let packEnd = 0;
const treeSitterAssets = Object.keys(input.treeSitterWasmPaths ?? {});
assert.equal(treeSitterAssets.length, 11, 'expected 11 tree-sitter WASM slices');
for (const name of ['photon', 'quickjs', 'imageWorker', 'codemodeWorker', ...treeSitterAssets]) {
  const { offset, length, sha256 } = input.wasm[name];
  assert.equal(offset, packEnd);
  assert.ok(length > 0 && Number.isSafeInteger(length) && offset + length <= pack.length);
  packEnd += length;
  const payload = pack.subarray(offset, packEnd);
  assert.equal(sha(payload), sha256);
  if (name === 'quickjs') assert.equal(sha(read(input.quickjsWasmPath)), sha256, 'the resolved QuickJS source must match the packed asset');
  assert.ok(bundle.includes(sha256), 'backend identity must bind each packed asset');
  if (name === 'imageWorker' || name === 'codemodeWorker') {
    workerSources.push(payload.toString('utf8'));
  } else if (input.treeSitterWasmPaths?.[name]) {
    const rawWasm = gunzipSync(payload);
    const rawSha = sha(rawWasm);
    assert.equal(sha(read(input.treeSitterWasmPaths[name])), rawSha, `resolved ${name} source must match packed gzipped WASM`);
    embeddedWasm.add(rawSha);
  } else {
    embeddedWasm.add(sha256);
  }
}
assert.equal(workerSources.length, 2);
// Include compressed provider SDKs in the same embedded-WASM audit. Bind
// their build metadata to the code actually present in the executable.
const sdkHashes = new Set(Object.values(input.sdks).map(sdk => sdk.sha256));
const sdkSources = [];
for (const [payload] of bundle.toString('utf8').matchAll(/\bH4sI[A-Za-z0-9+/=]{120,}/g)) {
  const bytes = gunzipSync(Buffer.from(payload, 'base64'));
  if (sdkHashes.delete(sha(bytes))) sdkSources.push(bytes.toString('utf8'));
}
assert.equal(sdkHashes.size, 0, 'missing embedded provider SDK');
for (const src of [bundle.toString('utf8'), ...workerSources, ...sdkSources]) {
  for (const [, payload] of src.matchAll(/\b(AGFzbQE[A-Za-z0-9+/=]{120,})/g)) {
    const digest = sha(Buffer.from(payload, 'base64'));
    assert.ok(!embeddedWasm.has(digest), 'lazy WASM must not be inlined');
    embeddedWasm.add(digest);
  }
}
assert.equal(packEnd, pack.length);
assert.deepEqual([...embeddedWasm].sort(), table(read(join(root, 'wasm.tsv'))).map(row => row[1]).sort(), 'WASM bytes changed');

const go = execFileSync('go', ['version', '-m', join(install, 'hush')], { encoding: 'utf8' });
assert.match(go.split('\n')[0], /: go1\.27\.5$/);
const linked = [...go.matchAll(/^\s*dep\s+(\S+)\s+(v\S+)\s+(h1:\S+)$/gm)].map(([, ...fields]) => fields.join('\t'));
const expected = table(read(join(root, 'go-linked.tsv'))).filter(([name]) =>
  !(name === 'github.com/ebitengine/purego' && os === 'linux') &&
  !(name === 'github.com/godbus/dbus/v5' && os === 'darwin'));
for (const [name, version] of expected) assert.ok(indexed.has(`${name}@${version}`), `missing license: ${name}@${version}`);
assert.deepEqual(linked.sort(), expected.map(fields => fields.join('\t')).sort(), 'linked Go modules changed');
console.log(JSON.stringify({ noticeIndexSha256: sha(index), entries: rows.length, texts: texts.size,
  npmContributors: audited.size, wasmPayloads: embeddedWasm.size, wasmPackSha256: sha(pack), goDependencies: linked.length }));
