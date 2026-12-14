import assert from 'node:assert/strict';
import { mkdir, mkdtemp, readFile, realpath, rename, rm, symlink, writeFile } from 'node:fs/promises';
import { dirname, join } from 'node:path';
import { test } from 'node:test';
import { BACKGROUND_CONTEXT } from '@earendil-works/chord/context';
import { contentText, fauxAssistantMessage, fauxProvider, fauxToolCall } from '@earendil-works/pi-ai';
import { getCurrentSystemPrompt, getCurrentTools } from '@earendil-works/pi-ai/utils/transcript';
import { dial } from '../../server/test/client.mjs';
import { modelToolOffer } from '../../dist/backend/src/model-tools.js';
import { WorkspaceTrust } from '../../dist/backend/src/workspace-trust.js';
import { startBackend } from '../../dist/hush-backend.mjs';

const ok = frame => { assert.equal(frame.ok, true, JSON.stringify(frame)); return frame.result; };
const denied = (frame, code = 'invalid_request') => { assert.equal(frame.ok, false, JSON.stringify(frame)); assert.equal(frame.error.code, code); };
async function addSkill(root, name, description, body) {
  const dir = join(root, name);
  await mkdir(dir, { recursive: true });
  const path = join(dir, 'SKILL.md');
  await writeFile(path, `---\nname: ${name}\ndescription: ${description}\n---\n${body}`, { mode: 0o600 });
  return path;
}

test('standalone skills isolate workspaces and bind a staged input to the live source and grant', { timeout: 20_000 }, async t => {
  const dir = await realpath(await mkdtemp('/tmp/hs-skill-')), a = join(dir, 'first workspace'), b = join(dir, 'second workspace');
  const agentDir = join(dir, '.hush'), dataDir = join(dir, 'data'), socket = join(dataDir, 'hush.sock');
  for (const path of [a, b, agentDir]) await mkdir(path, { mode: 0o700 });
  const config = { cwd: a, agentDir, dataDir, socket, idleMs: 8000, ephemeral: false, faux: true };
  const host = await startBackend(config);
  let wire;
  t.after(async () => { wire?.close(); await host.close(); await rm(dir, { recursive: true, force: true }); });
  const connect = async () => {
    wire = await dial(socket);
    return ok(await wire.send('hello', { versions: [1], capabilities: { workspaceSkills: [1], intro: [2] } })).capabilities;
  };
  const trust = new WorkspaceTrust(agentDir), grant = (cwd, action = 'grant') => trust.change(cwd, action, AbortSignal.timeout(5000));
  await grant(a);
  await addSkill(join(a, '.pi', 'skills'), 'pi-only', 'Pi skill', 'PI body must not load');
  const first = await addSkill(join(a, '.agents/skills'), 'review', 'Review FIRST', 'FIRST body');
  const second = await addSkill(join(b, '.agents/skills'), 'review', 'Review SECOND', 'SECOND body');
  await addSkill(join(agentDir, 'skills'), 'personal', 'Personal text', 'Personal body');
  await addSkill(join(a, '.agents/skills'), 'extra', 'Workspace choice', 'Another body');
  const api = await connect();
  assert.equal(api.workspaceSkills, 1);
  denied(await wire.send('ext.workspaceSkills.list', { cwd: a })); // v1 accepts existing threads only
  const { id: threadA } = ok(await wire.send('thread.new', { cwd: a }));
  const { id: threadB } = ok(await wire.send('thread.new', { cwd: b }));
  const list = (threadId = threadA) => wire.send('ext.workspaceSkills.list', { threadId });
  const submit = (threadId, requestId, text, token) => {
    const input = { threadId, requestId, text, whenBusy: 'reject' };
    return token ? wire.send('ext.workspaceSkills.submit', { input, token }) : wire.send('submit', input);
  };
  const settle = async (threadId, frame) => {
    const { submissionId } = ok(await frame);
    assert.equal(ok(await wire.send('submission.wait', { threadId, submissionId })).status, 'done');
    return submissionId;
  };
  const aSkills = ok(await list()).skills, aReview = aSkills.find(s => s.name === 'review');
  assert.deepEqual(aSkills.map(({ name, source }) => [name, source]), [['extra', 'workspace'], ['personal', 'personal'], ['review', 'workspace']]);
  assert.equal(aReview.description, 'Review FIRST');
  assert.deepEqual(ok(await list(threadB)).skills.map(s => s.name), ['personal']); // discovery did not grant trust
  denied(await submit(threadB, 'without-work-grant', '/skill:review'));
  await grant(b);
  const bReview = ok(await list(threadB)).skills.find(s => s.name === 'review');
  assert.equal(bReview.description, 'Review SECOND');
  assert.notEqual(aReview.token, bReview.token);
  denied(await submit(threadB, 'wrong-scope', '/skill:review', aReview.token));
  await settle(threadA, submit(threadA, 'typed-first', '/skill:review my instructions'));
  const used = await settle(threadB, submit(threadB, 'staged-second', '/skill:review', bReview.token));
  const history = async (threadId, expected) => {
    const saved = ok(await wire.send('history', { threadId, range: { kind: 'before', beforeEntryId: null }, limit: 20 }));
    assert.match(JSON.stringify(saved), expected);
  };
  await history(threadA, /FIRST body/); await history(threadB, /SECOND body/);
  const previous = second + '.old';
  await rename(second, previous);
  await writeFile(second, await readFile(previous), { mode: 0o600 });
  denied(await submit(threadB, 'stale-replaced', '/skill:review', bReview.token)); // identical bytes, different source
  // A lost, already-admitted reply still returns the original receipt.
  assert.equal(ok(await submit(threadB, 'staged-second', '/skill:review', bReview.token)).submissionId, used);
  const fresh = ok(await list(threadB)).skills.find(s => s.name === 'review');
  await grant(b, 'revoke');
  denied(await submit(threadB, 'revoked', '/skill:review', fresh.token));
  await grant(b);
  denied(await submit(threadB, 'regranted', '/skill:review', fresh.token));
  await rename(first, first + '.old');
  await symlink(second, first);
  denied(await submit(threadA, 'symlink', '/skill:review'));
  denied(await submit(threadA, 'rename', '/skill:review', aReview.token));
  assert.ok(!ok(await list()).skills.some(s => s.name === 'review'));
});

test('fresh prompts discover standard roots without configuration and keep preview pins in scope', { timeout: 15_000 }, async t => {
  const dir = await realpath(await mkdtemp('/tmp/hs-skill-draft-'));
  const home = join(dir, 'home'), agentDir = join(home, '.hush'), dataDir = join(dir, 'run');
  const parent = join(dir, 'outside repo'), repo = join(parent, 'repo');
  const cwd = join(repo, 'docs', 'nested folder'), other = join(dir, 'other workspace');
  for (const path of [home, agentDir, join(repo, '.git'), cwd, other]) await mkdir(path, { recursive: true, mode: 0o700 });
  const socket = join(dataDir, 'hush.sock');
  const host = await startBackend({ cwd, agentDir, dataDir, socket, idleMs: 8000, ephemeral: false, faux: true });
  const wire = await dial(socket);
  t.after(async () => { wire.close(); await host.close(); await rm(dir, { recursive: true, force: true }); });
  assert.equal(ok(await wire.send('hello', { versions: [1], capabilities: { workspaceSkills: [2, 1] } })).capabilities.workspaceSkills, 2);
  const previewFrame = (path = cwd) => wire.send('ext.workspaceSkills.list', { cwd: path });
  const preview = async path => ok(await previewFrame(path)).skills;
  const threadList = async () => ok(await wire.send('thread.list', { limit: 100 }));
  const initial = await threadList();
  assert.deepEqual(await preview(), []);
  denied(await previewFrame('relative/path'));
  denied(await wire.send('ext.workspaceSkills.list', { cwd, threadId: '1' }));
  assert.deepEqual(await threadList(), initial, 'preview must not allocate a thread');

  await addSkill(join(agentDir, 'skills'), 'common', 'Hush personal has priority', 'HUSH');
  await addSkill(join(home, '.agents/skills'), 'common', 'Shared personal duplicate', 'OTHER');
  await addSkill(join(home, '.agents/skills'), 'shared', 'Shared personal text', 'SHARED');
  const linked = await addSkill(join(dir, 'untrusted'), 'linked', 'Not a regular source', 'LINKED');
  await symlink(dirname(linked), join(home, '.agents/skills/linked'));
  await addSkill(join(cwd, '.agents/skills'), 'local', 'Nearest project has priority', 'NEAREST');
  await addSkill(join(repo, '.agents/skills'), 'local', 'Root duplicate', 'DUPLICATE');
  const repoSkill = await addSkill(join(repo, '.agents/skills'), 'at-root', 'Repo root instructions', 'ROOT');
  await addSkill(join(parent, '.agents/skills'), 'outside', 'Beyond the repository', 'OUTSIDE');
  await addSkill(join(repo, '.claude/skills'), 'claude', 'Not auto-discovered', 'CLAUDE');
  await addSkill(join(repo, '.pi/skills'), 'pi', 'Not auto-discovered', 'PI');
  assert.deepEqual((await preview()).map(s => s.name), ['common', 'shared']);
  assert.deepEqual((await preview(join(dir, 'no such checkout'))).map(s => s.name), ['common', 'shared']);
  const trust = new WorkspaceTrust(agentDir);
  const grant = (path, action = 'grant') => trust.change(path, action, AbortSignal.timeout(5000));
  await grant(repo);
  assert.deepEqual((await preview()).map(s => s.name), ['common', 'shared']); // the parent grant is not a grant for this cwd
  await grant(cwd);
  await grant(other);
  const list = await preview();
  assert.deepEqual(list.map(({ name, description }) => [name, description]), [
    ['at-root', 'Repo root instructions'], ['common', 'Hush personal has priority'],
    ['local', 'Nearest project has priority'], ['shared', 'Shared personal text'],
  ]);
  assert.deepEqual(await threadList(), initial);
  const alias = join(dir, 'workspace alias');
  await symlink(cwd, alias);
  assert.deepEqual(await preview(alias), list); // a trusted draft binds the physical checkout
  const pinned = Object.fromEntries(list.map(skill => [skill.name, skill.token]));
  const { id } = ok(await wire.send('thread.new', { cwd }));
  const { id: elsewhere } = ok(await wire.send('thread.new', { cwd: other }));
  const invoke = (threadId, requestId, name) => wire.send('ext.workspaceSkills.submit', {
    input: { threadId, requestId, text: '/skill:' + name, whenBusy: 'reject' }, token: pinned[name],
  });
  denied(await invoke(elsewhere, 'wrong-draft', 'common')); // exists in both scopes; still cannot reuse the token
  const receipt = ok(await invoke(id, 'first-skill', 'at-root'));
  assert.equal(ok(await wire.send('submission.wait', { threadId: id, submissionId: receipt.submissionId })).status, 'done');
  const saved = ok(await wire.send('history', { threadId: id, range: { kind: 'before', beforeEntryId: null }, limit: 10 }));
  const loaded = saved.entries.find(e => e.kind === 'pi.user').messages[0].blocks[0].text;
  assert.ok(loaded.includes('\n\nROOT\n</skill>'));
  const shadow = await addSkill(join(cwd, '.agents/skills'), 'at-root', 'A nearer source', 'SHADOW');
  denied(await invoke(id, 'shadowed-draft', 'at-root'));
  await rm(shadow);
  await rename(repoSkill, repoSkill + '.old');
  denied(await invoke(id, 'stale-draft', 'at-root'));
  await grant(cwd, 'revoke');
  assert.deepEqual((await preview()).map(s => s.name), ['common', 'shared']);

  await addSkill(join(other, 'custom texts'), 'custom', 'Explicit extra path', 'CUSTOM');
  await writeFile(join(agentDir, 'skills.json'), JSON.stringify({ personal: false, projectRoots: [{ workspace: other, directory: 'custom texts' }] }), { mode: 0o600 });
  assert.deepEqual((await preview(other)).map(s => s.name), ['custom']);
  assert.deepEqual(await preview(), []);
});

test('provider requests drop a replayed skill catalog when no loader is declared', async () => {
  const beforeRequest = modelToolOffer(() => assert.fail('No workspace lookup without tools'), {
    prepare: () => assert.fail('No tool policy preparation without tools'),
    confirmWorkspace: () => assert.fail('No grant check without a loader'),
  }).handlers.beforeRequest;
  const first = { role: 'system', content: '', sections: { preamble: 'Keep this', skills: 'Old catalog' }, timestamp: 0 };
  const user = { role: 'user', content: 'Hello', timestamp: 1 };
  for (const skills of ['Catalog with no tools', null]) {
    const patch = { role: 'system', content: '', sections: { skills }, timestamp: 2 };
    const { messages } = await beforeRequest({ messages: [first, user, patch] });
    assert.equal(getCurrentSystemPrompt(messages), 'Keep this');
    assert.deepEqual(messages.map(m => m.sections?.skills), [undefined, undefined, undefined]);
    assert.equal(first.sections.skills, 'Old catalog', 'provider filtering must not rewrite persisted messages');
  }
});

test('plain-language requests can load only the matching skill in the current workspace', { timeout: 15_000 }, async t => {
  const dir = await realpath(await mkdtemp('/tmp/hs-skill-prompt-'));
  const agentDir = join(dir, '.hush'), dataDir = join(dir, 'run'), socket = join(dataDir, 'hush.sock');
  const cwd = join(dir, 'checkout'), other = join(dir, 'other');
  for (const path of [agentDir, cwd, other]) await mkdir(path, { mode: 0o700 });
  await addSkill(join(agentDir, 'skills'), 'review', 'Review an API change', 'PERSONAL-BODY-SENTINEL');
  await addSkill(join(cwd, '.agents/skills'), 'check-docs', 'Compare docs with source', 'WORKSPACE-BODY-SENTINEL');
  await addSkill(join(other, '.agents/skills'), 'other-only', 'Not in this checkout', 'OTHER-BODY-SENTINEL');
  const trust = new WorkspaceTrust(agentDir);
  const grant = (path, action = 'grant') => trust.change(path, action, AbortSignal.timeout(5000));
  for (const path of [cwd, other]) await grant(path);
  const host = await startBackend({ cwd, agentDir, dataDir, socket, idleMs: 8000, ephemeral: false, faux: true });
  let wire;
  t.after(async () => { wire?.close(); await host.close(); await rm(dir, { recursive: true, force: true }); });
  const requests = [], faux = fauxProvider();
  const compare = 'Compare the setup guide against the implementation';
  const revoke = 'Compare the deployment guide against the implementation';
  const renew = 'Compare the release guide against the implementation';
  const missing = 'Use the other-only skill';
  // Script only the provider. Hush still prepares the prompt, dispatches the
  // tool, and sends the result back to the model within the same submission.
  const respond = async ({ messages }) => {
    faux.appendResponses([respond]);
    const last = messages.findLast(m => m.role !== 'system');
    const system = messages.filter(m => m.role === 'system');
    const tools = getCurrentTools(messages).map(t => t.name), prompt = getCurrentSystemPrompt(messages);
    requests.push({ prompt, tools, last, system });
    if (last.role === 'toolResult') return fauxAssistantMessage('Done.');
    const text = contentText(last.content);
    if (text === revoke || text === renew) await grant(cwd, 'revoke');
    if (text === renew) await grant(cwd);
    if (text === compare && (!tools.includes('load_skill') || !prompt.includes('Compare docs with source')))
      return fauxAssistantMessage('No skill was offered.');
    const name = [compare, revoke, renew].includes(text) ? 'check-docs' : text === missing ? 'other-only' : undefined;
    return name ? fauxAssistantMessage(fauxToolCall('load_skill', { name }), { stopReason: 'toolUse' }) : fauxAssistantMessage('Hello.');
  };
  faux.setResponses([respond]);
  host.runtime.setProvider(faux.provider);
  wire = await dial(socket);
  ok(await wire.send('hello', { versions: [1], capabilities: { paneControl: [1] } })); // no client skill capability is needed
  const { route } = ok(await wire.send('ext.paneControl.bind', { capabilities: { left: false, above: false, tabs: false, read: false } }));
  const send = async (threadId, text, paneOnly = false) => {
    const offset = requests.length;
    const input = { threadId, requestId: `capture-${offset}`, text, whenBusy: 'reject' };
    const { submissionId } = ok(await (paneOnly ? wire.send('ext.paneControl.submit', { input, route }) : wire.send('submit', input)));
    assert.equal(ok(await wire.send('submission.wait', { threadId, submissionId })).status, 'done');
    return requests.slice(offset);
  };
  const open = async path => ok(await wire.send('thread.new', { cwd: path })).id;
  const chat = async (path, text) => send(await open(path), text);
  const unrelated = await chat(cwd, 'Hello');
  assert.equal(unrelated.length, 1);
  const { prompt } = unrelated[0];
  assert.match(prompt, /## Available skills/);
  assert.match(prompt, /call load_skill.*do not ask the user to type a slash command/);
  assert.ok(prompt.includes('{"name":"review","description":"Review an API change"}'));
  assert.ok(prompt.includes('{"name":"check-docs","description":"Compare docs with source"}'));
  assert.doesNotMatch(prompt, /other-only|BODY-SENTINEL|SKILL\.md/);

  const matched = await chat(cwd, compare);
  assert.equal(matched.length, 2);
  assert.equal(contentText(matched[0].last.content), compare);
  assert.doesNotMatch(matched[0].prompt, /BODY-SENTINEL/);
  const result = matched[1].last;
  assert.equal(result.toolName, 'load_skill');
  assert.equal(!!result.isError, false);
  assert.match(contentText(result.content), /<skill name="check-docs".*\nReferences are relative to .*\n\nWORKSPACE-BODY-SENTINEL\n<\/skill>/);
  assert.doesNotMatch(contentText(result.content), /PERSONAL-BODY-SENTINEL|OTHER-BODY-SENTINEL/);

  const threadId = await open(cwd);
  await send(threadId, 'Hello');
  const view = await host.harness.conversation(Number(threadId), BACKGROUND_CONTEXT);
  const { items } = await view.entries({}, 30, undefined, BACKGROUND_CONTEXT);
  const stored = JSON.stringify(items.flatMap(entry => entry.model ?? []).filter(m => m.role === 'system').map(m => m.sections));
  assert.match(stored, /Available skills/);
  assert.doesNotMatch(stored, /call load_skill/, 'call guidance is not persisted');
  await view.configure({ modelTools: [{ name: 'load_skill' }] }, BACKGROUND_CONTEXT);
  const [pane] = await send(threadId, '/pane open a side pane', true);
  assert.deepEqual(pane.tools, []);
  assert.doesNotMatch(pane.prompt, /Available skills|call load_skill/);
  assert.doesNotMatch(JSON.stringify(pane.system.map(m => m.sections)), /Available skills|call load_skill/);

  const refused = await chat(cwd, missing);
  assert.equal(refused[1].last.toolName, 'load_skill');
  assert.equal(refused[1].last.isError, true);
  assert.match(contentText(refused[1].last.content), /unavailable/);
  assert.doesNotMatch(contentText(refused[1].last.content), /BODY-SENTINEL|SKILL\.md/);

  await writeFile(join(agentDir, 'skills.json'), '{"personal":false}', { mode: 0o600 });
  const elsewhere = await chat(other, 'Hello');
  assert.match(elsewhere[0].prompt, /"name":"other-only"/);
  assert.doesNotMatch(elsewhere[0].prompt, /"name":"review"|"name":"check-docs"|BODY-SENTINEL/);

  for (const change of [renew, revoke]) {
    const [before, after] = await chat(cwd, change);
    assert.ok(before.tools.includes('load_skill'));
    assert.equal(after.last.toolName, 'load_skill');
    assert.equal(after.last.isError, true);
    assert.doesNotMatch(contentText(after.last.content), /BODY-SENTINEL|SKILL\.md/);
    assert.ok(!after.tools.includes('load_skill'));
    assert.doesNotMatch(after.prompt, /Available skills|call load_skill/);
    assert.doesNotMatch(JSON.stringify(after.system.map(m => m.sections)), /Available skills|call load_skill/);
  }
  await grant(cwd);
  const restored = await chat(cwd, compare);
  assert.ok(restored[0].tools.includes('load_skill'));
  assert.match(restored[0].prompt, /call load_skill/);
  assert.equal(restored[1].last.isError, false);
  assert.match(contentText(restored[1].last.content), /WORKSPACE-BODY-SENTINEL/);
});
