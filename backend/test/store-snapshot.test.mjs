import assert from 'node:assert/strict';
import { lstat, mkdir, mkdtemp, readFile, rm } from 'node:fs/promises';
import { join } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { test } from 'node:test';
import { setTimeout as delay } from 'node:timers/promises';
import { BACKGROUND_CONTEXT as context } from '@earendil-works/chord/context';
import { createModels, fauxAssistantMessage, fauxProvider, fauxToolCall } from '@earendil-works/pi-ai';
import { createRegistry, defineExtension, defineTool, Harness } from '@earendil-works/pi-durable';
import { openNodeSqliteStorage } from '@earendil-works/pi-durable/storage/sqlite/node';
import { initializeStore } from '../../dist/backend/src/profile.js';
import { makeSnapshot, verifyLegacyStore, verifySnapshot } from '../../dist/backend/src/store-snapshot.js';

// A synthetic sleeping read, optionally encoded in the predecessor's SQLite
// layout. This does not claim the pinned predecessor exposed parked tools.
async function parkedRead(t, predecessor = false) {
  const dir = await mkdtemp('/tmp/hush-snapshot-');
  t.after(() => rm(dir, { recursive: true, force: true }));
  const runtime = join(dir, 'runtime'), out = join(dir, 'out');
  await mkdir(runtime, { mode: 0o700 });
  await mkdir(out, { mode: 0o700 });
  await initializeStore(runtime);
  const source = join(runtime, 'history.sqlite');
  const storage = await openNodeSqliteStorage(source);
  const fakeClock = Date.now() - 60_000, wake = fakeClock + 30_000;
  const faux = fauxProvider({ api: 'snapshot-faux', tokenSize: { min: 4, max: 4 } });
  faux.setResponses([fauxAssistantMessage(fauxToolCall('read', { path: 'does-not-exist.txt' }, { id: 'parked-read' }), { stopReason: 'toolUse' })]);
  const models = createModels();
  models.setProvider(faux.provider);
  let calls = 0;
  const registry = createRegistry();
  const coding = defineExtension({ name: 'coding-tools', tools: [defineTool({
    name: 'read', description: 'Synthetic parked read; performs no file access.',
    parameters: { type: 'object', properties: { path: { type: 'string' } }, required: ['path'], additionalProperties: false },
    replay: 'unsafe',
    async execute() { calls++; return { kind: 'sleep', until: wake }; },
  })] });
  registry.install(coding);
  const h = await Harness.open(storage, { models, registry, now: () => fakeClock, settings: { compaction: { enabled: false } } }, context);
  let receipt;
  try {
    const conv = await h.root(context, { agent: { cwd: dir, model: { provider: 'faux', modelId: 'faux-1' }, extensions: [coding] } });
    h.resume();
    const submission = await conv.submit({ type: 'input', requestId: 'parked-read', content: 'park synthetic read' }, context);
    receipt = { conversationId: conv.id, id: submission.id };
    for (let i = 0; i < 200 && h.wake().at !== wake; i++) await delay(10);
    assert.equal(h.wake().at, wake, 'park transition was not observed');
  } finally { await h.close(context); }
  assert.equal(calls, 1);
  if (predecessor) {
    // The test uses no v5-only tool or live-document fields. Restore only
    // the versions and indexed string encodings of the schema-2 fixture.
    const db = new DatabaseSync(source);
    try {
      db.exec(`BEGIN;
        UPDATE tasks SET record=json_set(record, '$.version', 4) WHERE kind='pi.tool';
        UPDATE document_revisions SET version=3 WHERE document_id IN (SELECT id FROM documents WHERE kind='pi.live');
        UPDATE tasks SET kind=json_quote(kind);
        UPDATE submissions SET request_id=json_quote(request_id) WHERE request_id IS NOT NULL;
        UPDATE documents SET kind=json_quote(kind), key_value=json_quote(key_value);
        UPDATE durable_schema SET version=2;
        COMMIT;`);
    } finally { db.close(); }
  }
  return { source, runtime, out, snapshot: join(out, 'snapshot.sqlite'), wake, receipt };
}

const sleeping = db => db.prepare("SELECT record FROM tasks WHERE json_extract(record, '$.kind')='pi.tool' AND status='sleeping'").get();

test('store validation preserves a due predecessor tool without starting a Harness', async t => {
  const f = await parkedRead(t, true);
  const before = await readFile(f.source);
  assert.ok(f.wake < Date.now());
  const digest = await makeSnapshot(f.runtime, f.out, f.snapshot);
  await verifySnapshot(f.snapshot, digest);
  assert.deepEqual(await readFile(f.source), before);
  const src = new DatabaseSync(f.source, { readOnly: true }), dst = new DatabaseSync(f.snapshot, { readOnly: true });
  try {
    assert.ok(sleeping(src));
    assert.deepEqual(sleeping(dst), sleeping(src));
    assert.equal(JSON.parse(sleeping(dst).record).state.until, f.wake);
  } finally { dst.close(); src.close(); }
});

test('legacy compatibility accepts a schema-2 fixture before and after the SQLite migration', async t => {
  const f = await parkedRead(t, true);
  const installed = createRegistry().snapshot();
  await verifyLegacyStore(f.runtime, f.out, installed);
  const storage = await openNodeSqliteStorage(f.source);
  try {
    const receipt = await storage.submissionByRequest(f.receipt.conversationId, 'parked-read', context);
    assert.equal(receipt?.id, f.receipt.id);
  } finally { await storage.close(context); }
  await verifyLegacyStore(f.runtime, f.out, installed);
  await assert.rejects(makeSnapshot(f.runtime, f.out, f.snapshot), /unsupported or damaged Durable SQLite schema/i);
});

test('legacy compatibility checks persisted task versions in the WAL without changing history', async t => {
  const f = await parkedRead(t);
  const installed = createRegistry().snapshot();
  await verifyLegacyStore(f.runtime, f.out, installed);
  const db = new DatabaseSync(f.source);
  try {
    db.exec(`PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0;
      UPDATE tasks SET record=json_set(record, '$.version', 99) WHERE status='sleeping'`);
    const main = await readFile(f.source), wal = await readFile(f.source + '-wal');
    assert.ok(wal.length > 32, 'fixture must have committed WAL frames');
    await assert.rejects(verifyLegacyStore(f.runtime, f.out, installed), /unsupported task definition/i);
    assert.deepEqual(await readFile(f.source), main);
    assert.deepEqual(await readFile(f.source + '-wal'), wal);
  } finally { db.close(); }
});

test('malformed wake or unrecognized task cannot produce a usable cutover snapshot', async t => {
  const f = await parkedRead(t, true);
  const edit = sql => {
    const db = new DatabaseSync(f.source);
    try { db.exec(sql); }
    finally { db.close(); }
  };
  edit(`UPDATE tasks SET record=json_set(record, '$.state.signals', json('[{"key":"fixture","signal":"unknown"}]')) WHERE status='sleeping'`);
  await assert.rejects(makeSnapshot(f.runtime, f.out, f.snapshot), /unsupported sleep\/wake/i);
  await assert.rejects(lstat(f.snapshot), { code: 'ENOENT' });
  edit(`UPDATE tasks SET kind=json_quote('fixture.unknown'),record=json_set(record,'$.kind','fixture.unknown') WHERE status='sleeping'`);
  await assert.rejects(makeSnapshot(f.runtime, f.out, f.snapshot), /unsupported task/i);
  await assert.rejects(lstat(f.snapshot), { code: 'ENOENT' });
});
