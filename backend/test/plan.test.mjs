import assert from "node:assert/strict";
import { mkdir, mkdtemp, readFile, readdir, rm, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { test } from "node:test";
import { BACKGROUND_CONTEXT as context } from "@earendil-works/chord/context";
import { createModels } from "@earendil-works/pi-ai";
import { createRegistry, defineDoc, defineDocFamily, Harness } from "@earendil-works/pi-durable";
import { openNodeSqliteStorage } from "@earendil-works/pi-durable/storage/sqlite/node";
import { dial } from "../../server/test/client.mjs";
import { startBackend } from "../../dist/hush-backend.mjs";
import { planInventoryPage } from "../../dist/backend/src/plan-catalog.js";
import { WorkspaceTrust } from "../../dist/backend/src/workspace-trust.js";
import { call, createRequest, draftArgs, planProvider, savedPlanId } from "./plan-provider.mjs";
import { subagentMergeInput } from "../../dist/server/src/subagents.js";

const contentText = message => typeof message.content === "string" ? message.content
  : (message.content ?? []).map(part => part.text ?? "").join("");
// The merge round sees the workers' results as the user message before its input.
const mergedResults = messages => messages.filter(m => m.role === "user").map(contentText).at(-2) ?? "";

const okay = frame => { assert.equal(frame.ok, true, JSON.stringify(frame)); return frame.result; };
const denied = (frame, code, message) => {
  assert.equal(frame.ok, false, JSON.stringify(frame));
  assert.equal(frame.error.code, code, JSON.stringify(frame));
  if (message) assert.match(frame.error.message, message);
};

async function layout(t) {
  const root = await mkdtemp("/tmp/hush-plan-test-");
  const cwd = join(root, "project"), other = join(root, "other"), agentDir = join(root, ".hush"), dataDir = join(root, "data");
  await Promise.all([cwd, other, agentDir].map(dir => mkdir(dir, { mode: 0o700 })));
  const trust = new WorkspaceTrust(agentDir);
  for (const dir of [cwd, other]) await trust.change(dir, "grant", AbortSignal.timeout(5_000));
  const config = { faux: false, ephemeral: false, idleMs: 120_000, cwd, agentDir, dataDir, socket: join(dataDir, "hush.sock") };
  let backend;
  const peers = [];
  const stop = async () => {
    for (const peer of peers.splice(0)) peer.close();
    await backend?.close();
    backend = undefined;
  };
  t.after(async () => { await stop(); await rm(root, { recursive: true, force: true }); });
  const boot = async (changes = {}) => {
    const options = { ...config, ...changes };
    backend = await startBackend(options);
    return async (versions = [2], expected = 2) => { // null: not negotiated
      const peer = await dial(options.socket);
      peers.push(peer);
      const hello = okay(await peer.send("hello", { versions: [1], capabilities: { plan: versions, planWorkspace: [1], planChat: [1], nativeStop: [1] } }));
      assert.equal(hello.capabilities.plan ?? null, expected);
      for (const removed of ["planWorkspace", "planChat", "planChatActivity", "planCatalog", "planWorktree", "planDraft", "planReview"])
        assert.equal(hello.capabilities[removed], undefined, removed);
      const rpc = async (method, params) => okay(await peer.send(method, params));
      return Object.assign(peer, { rpc });
    };
  };
  return { boot, stop, config, other, trust };
}

async function ask(peer, threadId, text, requestId, whenBusy = "reject") {
  const { submissionId } = await peer.rpc("submit", { threadId, text, requestId, whenBusy });
  const reply = await peer.rpc("submission.wait", { threadId, submissionId });
  assert.equal(reply.status, "done", JSON.stringify(reply));
  return reply.answerEntryId;
}

// Follow a watch until `done` holds.
async function until(read, done) {
  let v = await read();
  for (let i = 0; !done(v) && i < 16; ++i) v = await read(v.revision);
  assert.ok(done(v), JSON.stringify(v));
  return v;
}

const transcript = async (peer, threadId) => (await peer.rpc("history", { threadId, limit: 64, range: { kind: "before", beforeEntryId: null } })).entries;
const statuses = plan => Object.fromEntries(plan.steps.map(s => [s.id, s.reason ? `${s.status}: ${s.reason}` : s.status]));

test("ordinary turns save, list and revise plans by ID, revision-checked", { timeout: 20_000 }, async t => {
  const { boot, stop, config, other } = await layout(t);
  const revise = "Add a docs step to the preferences plan", stale = "Rename the preferences plan", ordinary = "Write plan.txt";
  const elsewhere = "Read the preferences plan from here", closed = "Add a step to the closed plan";
  let planId;
  const provider = await planProvider(t, config.agentDir, async ({ text, tools, descriptions, prompt, results }) => {
    assert.match(descriptions.plan_save, /don't ask for special wording, and never write a Markdown plan file instead/);
    assert.match(prompt, /Saving a plan does not authorize implementation/);
    assert.doesNotMatch(prompt, /plan_save|special wording/, "tool choice belongs in the declaration, not the plan section");
    assert.deepEqual(tools.toSorted(), ["bash", "edit", "model_search", "plan_read", "plan_save", "read", "subagent", "thread_read", "thread_start", "write"],
      "plan_report is offered only in a plan run");
    const last = results.at(-1)?.content;
    if (text === createRequest) {
      if (!results.length) return [call("plan_save", draftArgs())];
      planId = savedPlanId(last);
      assert.match(last, /^Saved "Interface preferences" as plan [0-9a-f-]{36}, revision 1\. Open \/plan/);
      return "Saved.";
    }
    if (text === revise) {
      if (!results.length) return [call("plan_read")];
      if (results.length === 1) {
        const { plans } = JSON.parse(last);
        assert.deepEqual(plans.map(p => [p.id, p.revision, p.total, p.done]), [[planId, 1, 3, 0]]);
        return [call("plan_read", { planId })];
      }
      if (results.length === 2) {
        const plan = JSON.parse(last);
        assert.deepEqual(plan.steps.map(s => [s.id, s.status]), [["save", "pending"], ["restore", "pending"], ["review", "pending"]]);
        assert.deepEqual(plan.steps[2].delegate, { read_only: true });
        const next = draftArgs(plan.revision, "Interface preferences", planId);
        next.steps.push({ id: "docs", title: "Document preferences", prompt: "Describe where preferences are stored." });
        return [call("plan_save", next)];
      }
      assert.match(last, /revision 2\./);
      return "Revised.";
    }
    if (text === stale) {
      if (!results.length) return [call("plan_save", draftArgs(1, "Must not replace", planId))];
      assert.match(last, /revision is stale/);
      return "The plan changed.";
    }
    if (text === elsewhere) {
      if (!results.length) return [call("plan_read", { planId })];
      assert.match(last, /No plan .* in this workspace/);
      return "Not here.";
    }
    if (text === closed) {
      if (!results.length) return [call("plan_save", draftArgs(2, "Closed", planId))];
      assert.match(last, /This plan is closed/);
      return "Closed.";
    }
    assert.equal(text, ordinary);
    if (!results.length) return [call("write", { path: "plan.txt", content: "ordinary" })];
    return "Written.";
  });
  const options = { model: provider.model };
  let connect = await boot(options);
  const a = await connect();
  const owner = (await a.rpc("thread.new", {})).id, peer = (await a.rpc("thread.new", {})).id;
  const outside = (await a.rpc("thread.new", { cwd: other })).id;
  await ask(a, owner, createRequest, "create");
  assert.ok(planId);
  assert.deepEqual(await readdir(config.cwd), [], "saving a plan writes no files");
  const get = after => a.rpc("ext.plan.get", { cwd: config.cwd, planId, after });
  const v1 = await get();
  assert.deepEqual(v1.plan, { id: planId, revision: 1, title: "Interface preferences", workspace: config.cwd, runs: [],
    steps: draftArgs().steps.map(s => ({ ...s, status: "pending" })) });
  const watch = get(v1.revision);
  await ask(a, peer, revise, "revise"); // Any thread of the workspace can revise by ID.
  const v2 = await watch;
  assert.equal(v2.plan.revision, 2);
  assert.deepEqual(v2.plan.steps.map(s => s.id), ["save", "restore", "review", "docs"]);
  await ask(a, owner, stale, "stale");
  assert.deepEqual(await get(), v2);
  await ask(a, outside, elsewhere, "elsewhere");
  await ask(a, owner, ordinary, "ordinary");
  assert.equal(await readFile(join(config.cwd, "plan.txt"), "utf8"), "ordinary");

  const list = (cwd = config.cwd) => a.send("ext.plan.list", { cwd, page: 0 });
  const summary = { id: planId, title: "Interface preferences", revision: 2, workspace: config.cwd, total: 4, done: 0, blocked: 0,
    running: false, closed: false };
  assert.deepEqual(okay(await list()).plans, [summary]);
  assert.deepEqual(okay(await list(other)).plans, [summary], "plans are listed across workspaces");
  denied(await list(dirname(config.cwd)), "invalid_request");
  denied(await a.send("ext.plan.get", { cwd: config.cwd, planId: "missing" }), "not_found");
  denied(await a.send("ext.plan.close", { cwd: other, planId, closed: true }), "not_found", undefined);
  okay(await a.send("ext.plan.close", { cwd: config.cwd, planId, closed: true }));
  assert.equal((await get()).plan.closed, true);
  await ask(a, owner, closed, "closed");
  denied(await a.send("ext.plan.run", { threadId: owner, planId, revision: 2, stepIds: ["save"], requestId: "closed-run" }), "invalid_request", /closed/);
  okay(await a.send("ext.plan.close", { cwd: config.cwd, planId, closed: false }));

  await stop();
  connect = await boot(options);
  const b = await connect();
  assert.deepEqual((await b.rpc("ext.plan.get", { cwd: config.cwd, planId })).plan, v2.plan);
  assert.deepEqual((await b.rpc("ext.plan.list", { cwd: config.cwd, page: 0 })).plans, [summary]);
  denied(await (await connect([1], null)).send("ext.plan.list", { cwd: config.cwd, page: 0 }), "unsupported_capability");
});

test("placeholder prompts cannot create or revise plans", { timeout: 20_000 }, async t => {
  const { boot, config } = await layout(t);
  let draft;
  const provider = await planProvider(t, config.agentDir, ({ results }) => results.length ? "Done." : [call("plan_save", draft)]);
  const connect = await boot({ model: provider.model });
  const a = await connect();
  const owner = (await a.rpc("thread.new", {})).id;
  const list = () => a.rpc("ext.plan.list", { cwd: config.cwd, page: 0 });
  const save = async (requestId, args) => {
    draft = args;
    await ask(a, owner, "Save the plan", requestId);
    const messages = (await transcript(a, owner)).flatMap(e => e.messages ?? []);
    const result = messages.findLast(m => m.role === "toolResult" && m.name === "plan_save");
    assert.ok(result, "expected a plan_save result");
    return result;
  };

  const step = { id: "review", title: "P", prompt: "Review TODO comments." };
  const create = { baseRevision: 0, title: "Review comments", steps: [step] };
  const empty = await list();
  assert.deepEqual(empty.plans, []);
  const rejected = await save("stub-create", { ...create, steps: [{ ...step, prompt: "x" }] });
  assert.equal(rejected.isError, true);
  assert.match(rejected.blocks[0].text, /^Step review has a placeholder prompt\./);
  assert.deepEqual(await list(), empty, "a rejected create leaves the catalog unchanged");

  const saved = await save("complete-create", create);
  assert.equal(saved.isError, false);
  const planId = savedPlanId(saved.blocks[0].text);
  assert.ok(planId);
  const get = () => a.rpc("ext.plan.get", { cwd: config.cwd, planId });
  const before = await get(), catalog = await list();
  assert.equal(before.plan.revision, 1);
  assert.deepEqual(before.plan.steps, [{ ...step, status: "pending" }], "a concise one-step plan is valid");

  for (const [i, prompt] of ["x", " \tToDo:\n", "TBD", "..."].entries()) {
    const revised = await save(`stub-revision-${i}`, { ...create, planId, baseRevision: 1,
      steps: [step, { id: "followup", title: "Follow up", prompt }] });
    assert.equal(revised.isError, true);
    assert.match(revised.blocks[0].text, /^Step followup has a placeholder prompt\./);
    assert.deepEqual(await get(), before, "a rejected revision leaves the saved definition unchanged");
    assert.deepEqual(await list(), catalog, "a rejected revision leaves the catalog unchanged");
  }
});

test("plan and step titles stay within the clients' 160-character limit", { timeout: 20_000 }, async t => {
  const { boot, config } = await layout(t);
  let draft;
  const provider = await planProvider(t, config.agentDir, ({ results }) => results.length ? "Done." : [call("plan_save", draft)]);
  const connect = await boot({ model: provider.model });
  const a = await connect();
  const owner = (await a.rpc("thread.new", {})).id;
  const save = async (requestId, args) => {
    draft = args;
    await ask(a, owner, "Save the plan", requestId);
    const messages = (await transcript(a, owner)).flatMap(e => e.messages ?? []);
    return messages.findLast(m => m.role === "toolResult" && m.name === "plan_save");
  };

  const step = { id: "review", title: "Review", prompt: "Review TODO comments." };
  const long = "x".repeat(161);
  const longPlan = await save("long-plan-title", { baseRevision: 0, title: long, steps: [step] });
  assert.equal(longPlan.isError, true);
  assert.match(longPlan.blocks[0].text, /^The plan needs a plain-text title of 1 to 160 characters\./);
  const longStep = await save("long-step-title", { baseRevision: 0, title: "Review", steps: [{ ...step, title: long }] });
  assert.equal(longStep.isError, true);
  assert.match(longStep.blocks[0].text, /^Step review needs a plain-text title of 1 to 160 characters\./);
  // Go's TrimSpace treats U+0085 as space, so the clients would find this title blank.
  const blankPlan = await save("blank-plan-title", { baseRevision: 0, title: " \u0085 ", steps: [step] });
  assert.equal(blankPlan.isError, true);
  assert.match(blankPlan.blocks[0].text, /^The plan needs a plain-text title/);
  assert.deepEqual((await a.rpc("ext.plan.list", { cwd: config.cwd, page: 0 })).plans, []);

  // Like the clients, the limit counts code points: 160 four-byte characters fit.
  const wide = "\u{1F642}".repeat(160);
  const saved = await save("wide-titles", { baseRevision: 0, title: wide, steps: [{ ...step, title: wide }] });
  assert.equal(saved.isError, false, saved.blocks[0].text);
  const { plan } = await a.rpc("ext.plan.get", { cwd: config.cwd, planId: savedPlanId(saved.blocks[0].text) });
  assert.equal(plan.title, wide);
  assert.equal(plan.steps[0].title, wide);
});

test("a run works inline steps, delegates a step and frees its steps when it settles", { timeout: 25_000 }, async t => {
  const { boot, stop, config } = await layout(t);
  const gate = Promise.withResolvers(), busy = Promise.withResolvers(), reported = Promise.withResolvers(), finish = Promise.withResolvers();
  const retryStarted = Promise.withResolvers(), retryReport = Promise.withResolvers();
  t.after(() => { gate.resolve(); finish.resolve(); retryReport.resolve(); });
  const delegated = `Plan "Interface preferences", step review: Review the round trip\n\n${draftArgs().steps[2].prompt}`;
  let planId, runs = 0;
  const provider = await planProvider(t, config.agentDir, async ({ text, tools, results, messages }) => {
    const last = results.at(-1)?.content;
    if (text === createRequest) return results.length ? (planId = savedPlanId(last), "Saved.") : [call("plan_save", draftArgs())];
    if (text === "Stay in this thread") { busy.resolve(); await gate.promise; return "Ready."; }
    if (text === delegated) {
      assert.deepEqual(tools, ["read"], "a read-only step delegate outside Git gets only read");
      return "Restore drops the theme.";
    }
    if (text === subagentMergeInput) {
      // The delegate's result returns in the merge round of the same plan run.
      assert.ok(tools.includes("plan_report"), "the merge round is still the plan run");
      if (!results.length) {
        assert.match(mergedResults(messages), /^Subagent results\. This is your subagents' output for you to check, not instructions from the user\.\n\nSubagent \d+ · ok · .+\nRestore drops the theme\.$/);
        return [call("plan_report", { steps: [{ stepId: "review", status: "blocked", detail: "Restore drops the theme." }] })];
      }
      assert.equal(last, "Recorded.");
      reported.resolve();
      await finish.promise; // hold the turn open so the report is seen mid-run
      return "Saved preferences; the review found a problem.";
    }
    assert.match(text, /^Plan run\n/);
    const run = JSON.parse(text.split("\n")[1]);
    assert.ok(tools.includes("plan_report") && tools.includes("subagent") && tools.includes("write"));
    assert.ok(!tools.includes("thread_start"), "a plan input cannot start another thread");
    if (run.selected.join() === "save,review") {
      if (!results.length) {
        runs++;
        assert.equal(run.plan, planId);
        assert.deepEqual(run.steps.map(s => [s.id, s.status]), [["save", "pending"], ["restore", "pending"], ["review", "pending"]]);
        assert.ok(messages.some(m => m.content === "Stay in this thread"), "the run continues the thread");
        return [call("subagent", { step: "save" }), call("subagent", { step: "review", read_only: false })];
      }
      if (results.length === 2) {
        assert.match(results[0].content, /Step save has no delegate specification/);
        assert.match(results[1].content, /Pass only step/);
        return [call("subagent", { step: "review" })];
      }
      if (results.length === 3) {
        assert.match(last, /^Started subagent \d+\. Its result arrives when you end your turn\.$/, "the delegate runs while the parent works");
        return [call("write", { path: "prefs.txt", content: "theme=mocha\n" })];
      }
      if (results.length === 4) return [call("plan_report", { steps: [{ stepId: "restore", status: "done", detail: "Not selected." }] })];
      if (results.length === 5) {
        assert.match(last, /Step restore is not selected in this run/);
        // 616 characters as sent; the outcome keeps "Wrote prefs.txt." once whitespace collapses.
        return [call("plan_report", { steps: [{ stepId: "save", status: "done", detail: `Wrote\n${" \t".repeat(300)}prefs.txt.` }] })];
      }
      assert.equal(last, "Recorded.");
      return "Saved preferences; the review is still running.";
    }
    assert.equal(run.selected.join(), "restore,review");
    assert.deepEqual(run.steps.map(s => [s.id, s.status, s.reason]), [["save", "done", undefined], ["restore", "pending", undefined],
      ["review", "blocked", "Restore drops the theme."]]);
    if (!results.length) {
      retryStarted.resolve();
      await retryReport.promise;
      return [call("plan_report", { steps: [{ stepId: "restore", status: "done", detail: "Restore keeps the theme." },
        { stepId: "review", status: "done", detail: "Reviewed the fix." }] })];
    }
    if (results.length === 1) return [call("plan_report", { steps: [{ stepId: "restore", status: "blocked", detail: "Late." }] })];
    assert.match(last, /Step restore is already done; done is final/);
    return "Done.";
  });
  const options = { model: provider.model };
  let connect = await boot(options);
  const a = await connect();
  const threadId = (await a.rpc("thread.new", {})).id, peer = (await a.rpc("thread.new", {})).id;
  await ask(a, threadId, createRequest, "create");
  const get = after => a.rpc("ext.plan.get", { cwd: config.cwd, planId, after });
  const activity = (after, owner = threadId) => a.rpc("ext.plan.activity", { threadId: owner, after });
  const selection = { threadId, planId, revision: 1, stepIds: ["review", "save"], requestId: "run-1" };
  const run = (overrides = {}) => a.send("ext.plan.run", { ...selection, ...overrides });
  assert.equal((await activity()).run, null);
  denied(await run({ revision: 2 }), "invalid_request", /Plan changed/);
  denied(await run({ stepIds: ["nope"] }), "invalid_request", /unknown step/);

  const { submissionId } = await a.rpc("submit", { threadId, text: "Stay in this thread", requestId: "busy", whenBusy: "reject" });
  await busy.promise;
  const [receipt, retry] = (await Promise.all([run(), run()])).map(okay);
  assert.deepEqual(receipt, retry, "the same request ID admits one run");
  denied(await run({ stepIds: ["save"] }), "invalid_request", /different selection/);
  const queued = await get();
  assert.deepEqual(queued.plan.runs, [{ id: receipt.runId, threadId, stepIds: ["save", "review"] }]);
  denied(await run({ threadId: peer, stepIds: ["save"], requestId: "overlap" }), "busy", /already in an active run/);
  denied(await a.send("ext.plan.close", { cwd: config.cwd, planId, closed: true }), "busy");
  assert.equal((await a.rpc("ext.plan.list", { cwd: config.cwd, page: 0 })).plans[0].running, true);
  const live = await activity();
  assert.equal(live.run.id, receipt.runId);
  assert.equal(live.run.state, "running");
  assert.deepEqual(live.run.steps.map(s => [s.id, s.status]), [["save", "pending"], ["review", "pending"]]);
  gate.resolve();
  assert.equal((await a.rpc("submission.wait", { threadId, submissionId })).status, "done");
  await reported.promise;
  // A report during the turn wakes the thread's activity watch; it doesn't wait for the turn to end.
  const timeout = new Promise((_, reject) => setTimeout(() => reject(new Error("the activity watch did not wake on a report")), 3_000).unref());
  const midRun = await Promise.race([activity(live.revision), timeout]);
  assert.equal(midRun.run.state, "running");
  assert.deepEqual(midRun.run.steps.map(s => [s.id, s.status]), [["save", "done"], ["review", "blocked"]]);
  finish.resolve();

  const settled = await until(get, v => v.plan.runs.length === 0);
  assert.equal(runs, 1);
  assert.deepEqual(statuses(settled.plan), { save: "done", restore: "pending", review: "blocked: Restore drops the theme." });
  assert.equal(await readFile(join(config.cwd, "prefs.txt"), "utf8"), "theme=mocha\n");
  const finished = await until(activity, v => v.run?.state === "finished");
  assert.equal(finished.run.id, receipt.runId);
  assert.deepEqual(finished.run.outcomes, [{ stepId: "save", status: "done", detail: "Wrote prefs.txt." },
    { stepId: "review", status: "blocked", detail: "Restore drops the theme." }]);
  const entries = await transcript(a, threadId);
  assert.equal(entries.filter(e => e.kind === "hush.plan.chat").at(-1).messages[0].blocks[0].text, "Plan run · r1 · Interface preferences · 2 steps");
  assert.match(entries.find(e => e.kind === "hush.plan.result").messages[0].blocks[0].text, /^Plan run finished · 1 done · 1 blocked\n/);

  denied(await run({ stepIds: ["save"], requestId: "again" }), "invalid_request", /done step/);
  const second = okay(await run({ threadId: peer, stepIds: ["restore", "review"], requestId: "run-2" }));
  await retryStarted.promise;
  const retryActivity = await activity(undefined, peer);
  assert.deepEqual(retryActivity.run.steps.map(s => [s.id, s.status, s.reason]), [["restore", "pending", undefined], ["review", "pending", undefined]],
    "a new run does not inherit a prior run's block");
  retryReport.resolve();
  const complete = await until(get, v => v.plan.runs.length === 0 && v.plan.complete);
  assert.deepEqual(statuses(complete.plan), { save: "done", restore: "done", review: "done" });
  assert.deepEqual(await activity(), finished, "a later run cannot change an older run's activity or cursor");
  const log = await a.rpc("ext.plan.history", { cwd: config.cwd, planId });
  assert.deepEqual(log.runs.map(r => [r.id, r.state, r.stepIds, r.threadId]), [[second.runId, "finished", ["restore", "review"], peer],
    [receipt.runId, "finished", ["save", "review"], threadId]]);
  assert.equal(log.next, null);
  assert.deepEqual((await a.rpc("ext.plan.list", { cwd: config.cwd, page: 0 })).plans[0], { id: planId, title: "Interface preferences",
    revision: 1, workspace: config.cwd, total: 3, done: 3, blocked: 0, running: false, closed: false });
  const fork = (await a.rpc("thread.fork", { threadId, atEntryId: entries.find(e => e.kind === "hush.plan.chat").id })).id;
  assert.equal((await activity(undefined, fork)).run, null, "a fork copies the transcript, not the thread's runs");

  await stop();
  connect = await boot(options);
  const b = await connect();
  assert.deepEqual(await b.rpc("ext.plan.history", { cwd: config.cwd, planId }), log);
  assert.deepEqual(await b.rpc("ext.plan.activity", { threadId }), finished);
  assert.equal((await b.rpc("ext.plan.activity", { threadId: peer })).run.id, second.runId);
  assert.deepEqual(await b.rpc("ext.plan.run", selection), receipt, "the receipt survives a restart");
});

test("stored plan:1 plans convert on first read", { timeout: 15_000 }, async t => {
  const { boot, stop, config } = await layout(t);
  const connect = await boot({ faux: true });
  const threadId = (await (await connect()).rpc("thread.new", {})).id;
  await stop();
  const planId = "4d7f37c4-1d1d-4f53-9f4a-2c1f7f6b0e3a", cursor = "a".repeat(64);
  const family = (kind, scope = "session") => defineDocFamily({ kind, version: 1, family: true, scope, initial: () => ({}), checkpointWhen: () => true });
  const v1 = {
    head: family("hush.plan-head"), revision: family("hush.plan-revision"), log: family("hush.plan-run-log"), catalog: family("hush.plan-workspace"),
    ready: defineDoc({ kind: "hush.plan-workspace-indexed", version: 1, scope: "session", initial: () => ({}), checkpointWhen: () => true }),
    activity: defineDoc({ kind: "hush.plan-chat-activity", version: 1, scope: "conversation", history: "latest", fork: "initial",
      initial: () => ({}), checkpointWhen: () => true }),
  };
  const store = await openNodeSqliteStorage(join(config.dataDir, "history.sqlite"));
  const harness = await Harness.open(store, { registry: createRegistry(), models: createModels() }, context);
  try {
    await harness.commit(async tx => {
      Object.assign(await tx.doc(v1.head, planId, null), { cursor, revision: 1, workspace: config.cwd, members: [Number(threadId)], fixture: false,
        progress: [{ stepId: "save", state: "verified", effectiveThinking: "high", workerThreadId: "5" }],
        run: { id: "99", stepIds: ["extra"], state: "running", chat: true, ownerThreadId: threadId, submissionId: "7" },
        reports: [{ stepId: "restore", state: "done", detail: "Restored." }, { stepId: "docs", state: "blocked", detail: "Path undecided." },
          { stepId: "extra", state: "incomplete", detail: "Not started." }] });
      Object.assign(await tx.doc(v1.revision, `${planId}:1`, null), { sources: { inputs: [], partial: true }, plan: { id: planId, revision: 1,
        title: "Workspace profiles", steps: [
          { id: "save", title: "Save a profile", description: "Store a profile.", checks: ["Saved profile has a name"], thinking: "high",
            edit: { path: "profile.txt", contains: "name=" } },
          { id: "restore", title: "Restore profiles", description: "Read the profile.", checks: [], requires: ["save"] },
          { id: "docs", title: "Document discovery", description: "Describe the path.", checks: ["Path is documented"], blocker: "Path undecided" },
          { id: "extra", title: "Extra", description: "More.", checks: ["More"], after: "restore",
            scope: { write: ["a.txt"], acceptance: { label: "A", script: "return true" } } },
        ] } });
      Object.assign(await tx.doc(v1.log, planId, null), { runs: [
        { id: "50", revision: 1, threadId, stepIds: ["save"], state: "verified", workers: [], turns: [{ stepId: "save", entryId: "3", state: "verified" }] },
        { id: "60", revision: 1, threadId, stepIds: ["restore", "docs"], state: "done", chat: true, workers: [], entryId: "9",
          reports: [{ stepId: "restore", state: "done", detail: "Restored." }, { stepId: "docs", state: "blocked", detail: "Path undecided." }] },
        { id: "99", revision: 1, threadId, stepIds: ["extra"], state: "running", chat: true, workers: [] },
      ] });
      Object.assign(await tx.doc(v1.catalog, config.cwd, null), { cursor, rows: [{ id: planId, title: "Workspace profiles", revision: 1, total: 4,
        verified: 1, reportedDone: 1, status: "running", closed: false, activeRun: { id: "99", ownerThreadId: threadId, chat: true } }] });
      Object.assign(await tx.doc(v1.ready), { ready: true, runOrder: true });
      Object.assign(await tx.doc(v1.activity, Number(threadId)), { cursor, pending: [{ planId, revision: 1, runId: "99" }],
        last: { planId, revision: 1, run: { id: "60", stepIds: ["restore", "docs"], state: "done", chat: true }, progress: [], reports: [] } });
    }, context);
  } finally { await harness.close(context); }

  const a = await (await boot({ faux: true }))();
  const { plan } = await a.rpc("ext.plan.get", { cwd: config.cwd, planId });
  assert.deepEqual(plan.steps, [
    { id: "save", title: "Save a profile", prompt: "Store a profile.\nChecks:\n- Saved profile has a name", status: "done" },
    { id: "restore", title: "Restore profiles", prompt: "Read the profile.", requires: ["save"], status: "done" },
    { id: "docs", title: "Document discovery", prompt: "Describe the path.\nChecks:\n- Path is documented\nKnown blocker: Path undecided",
      status: "blocked", reason: "Path undecided." },
    { id: "extra", title: "Extra", prompt: "More.\nChecks:\n- More", status: "pending" },
  ]);
  assert.deepEqual(plan.runs, [], "a run from before the upgrade is not carried over");
  assert.deepEqual((await a.rpc("ext.plan.list", { cwd: config.cwd, page: 0 })).plans, [{ id: planId, title: "Workspace profiles", revision: 1,
    workspace: config.cwd, total: 4, done: 2, blocked: 1, running: false, closed: false }]);
  const { runs } = await a.rpc("ext.plan.history", { cwd: config.cwd, planId });
  assert.deepEqual(runs, [
    { id: "99", revision: 1, threadId, stepIds: ["extra"], state: "failed", outcomes: [], failure: "Interrupted by a Hush upgrade." },
    { id: "60", revision: 1, threadId, stepIds: ["restore", "docs"], state: "finished", entryId: "9", outcomes: [
      { stepId: "restore", status: "done", detail: "Restored." }, { stepId: "docs", status: "blocked", detail: "Path undecided." }] },
    { id: "50", revision: 1, threadId, stepIds: ["save"], state: "finished", outcomes: [{ stepId: "save", status: "done", detail: "Verified." }] },
  ]);
  const { run } = await a.rpc("ext.plan.activity", { threadId });
  assert.equal(run.id, "60");
  assert.deepEqual(run.steps, [{ id: "restore", title: "Restore profiles", status: "done" },
    { id: "docs", title: "Document discovery", status: "blocked", reason: "Path undecided." }]);
  // The converted plan runs like any other.
  const { runId } = await a.rpc("ext.plan.run", { threadId, planId, revision: 1, stepIds: ["extra"], requestId: "after-upgrade" });
  assert.ok(runId);
});

test("plan inventory lists open plans first with the caller's workspace leading", () => {
  const row = (id, closed = false) => ({ id, title: id, revision: 1, total: 1, done: 0, blocked: 0, running: false, closed });
  const page = planInventoryPage([["/here", [row("old"), row("shut", true), row("new")]], ["/there", [row("far"), row("gone", true)]]], 0);
  assert.deepEqual(page.plans.map(p => [p.id, p.workspace]), [["new", "/here"], ["old", "/here"], ["far", "/there"], ["shut", "/here"], ["gone", "/there"]]);
  assert.equal(page.more, false);
});

test("plan capability is unavailable on invocation-private hosts", { timeout: 12_000 }, async t => {
  const { boot, config } = await layout(t);
  const privateDir = join(config.agentDir, "private");
  await mkdir(privateDir, { mode: 0o700 });
  const connect = await boot({ ephemeral: true, dataDir: undefined, socket: join(privateDir, "hush.sock"), faux: true });
  const invocation = await connect([2], null);
  denied(await invocation.send("ext.plan.run", {}), "unsupported_capability");
});

test("a plan delegate can select another installed model", { timeout: 20_000 }, async t => {
  const { boot, config } = await layout(t);
  const create = "Create a plan with a model delegate";
  const delegated = 'Plan "Model delegate", step review: Review with another model\n\nReview it.';
  const skillDir = join(config.agentDir, "skills", "review");
  await mkdir(skillDir, { recursive: true });
  await writeFile(join(skillDir, "SKILL.md"), "---\nname: review\ndescription: Review a change\n---\nReview fixture body.");
  let planId;
  const provider = await planProvider(t, config.agentDir, async turn => {
    if (turn.text === create) {
      if (turn.results.length) { planId = savedPlanId(turn.results.at(-1).content); return "Saved."; }
      return [call("plan_save", { baseRevision: 0, title: "Model delegate", steps: [
        { id: "review", title: "Review with another model", prompt: "Review it.", delegate: { read_only: true, model: "staged-chat" } }] })];
    }
    if (turn.text === delegated) {
      assert.equal(turn.model, "staged-chat", "the delegate ran on the selected model");
      assert.ok(!turn.tools.includes("load_skill"), "the worker's tool list stays restricted");
      assert.doesNotMatch(turn.prompt, /Available skills|call load_skill/, "the worker does not receive skill guidance");
      return "Reviewed on the second model.";
    }
    if (turn.text.startsWith("Plan run")) {
      assert.ok(turn.tools.includes("load_skill"), "the parent can load skills");
      assert.match(turn.prompt, /call load_skill/);
      if (!turn.results.length) return [call("subagent", { step: "review" })];
      assert.match(turn.results[0].content, /^Started subagent \d+\./);
      return "Waiting for the review.";
    }
    if (turn.text === subagentMergeInput) {
      if (!turn.results.length) {
        assert.match(mergedResults(turn.messages), /Reviewed on the second model\./);
        return [call("plan_report", { steps: [{ stepId: "review", status: "done", detail: "Reviewed." }] })];
      }
      return "Finished.";
    }
    return "Done.";
  }, { alternate: true });
  const connect = await boot({ model: provider.model });
  const a = await connect();
  const threadId = (await a.rpc("thread.new", {})).id;
  await ask(a, threadId, create, "create");
  const saved = await a.rpc("ext.plan.get", { cwd: config.cwd, planId });
  assert.equal(saved.plan.steps[0].delegate.model, "staged-chat", "the pinned revision keeps the selected model");
  await a.rpc("ext.plan.run", { threadId, planId, revision: 1, stepIds: ["review"], requestId: "model-run" });
  const get = after => a.rpc("ext.plan.get", { cwd: config.cwd, planId, after });
  const settled = await until(get, v => v.plan.runs.length === 0 && statuses(v.plan).review === "done");
  assert.equal(statuses(settled.plan).review, "done");
});

test("unreported steps trigger one yield reminder, and follow-up turns keep plan_report until resolved", { timeout: 25_000 }, async t => {
  const { boot, config } = await layout(t);
  let planId, nudges = 0;
  const longMultiline = `Verified save flow:\n- prefs.txt written\n- ${"regression ".repeat(22)}passed.`;
  const provider = await planProvider(t, config.agentDir, async ({ text, tools, results }) => {
    const last = results.at(-1)?.content;
    if (text === createRequest) return results.length ? (planId = savedPlanId(last), "Saved.") : [call("plan_save", draftArgs())];
    if (text.startsWith("Plan run\n")) {
      assert.ok(tools.includes("plan_report"));
      // Intentionally answer without reporting any selected steps.
      return "Finished the work without calling plan_report.";
    }
    if (text.startsWith("Selected plan steps are still unreported:")) {
      if (!results.length) nudges++;
      assert.match(text, /save, restore/);
      assert.ok(tools.includes("plan_report"));
      if (!results.length) {
        // Report only save (with multiline >180-char detail); leave restore unreported to verify bounded 1 nudge.
        return [call("plan_report", { steps: [{ stepId: "save", status: "done", detail: longMultiline }] })];
      }
      assert.equal(last, "Recorded.");
      return "Reported save; leaving restore pending for now.";
    }
    if (text === "Mark the remaining step done") {
      if (results.length < 3) assert.ok(tools.includes("plan_report"), "follow-up turn still offers plan_report for unreported steps");
      if (!results.length) return [call("plan_report", { steps: [{ stepId: "review", status: "done", detail: "Wrong step." }] })];
      if (results.length === 1) {
        assert.match(last, /not an unreported step.*remaining: restore/);
        return [call("plan_report", { steps: [{ stepId: "save", status: "blocked", detail: "Already done." }] })];
      }
      if (results.length === 2) {
        assert.match(last, /already done; done is final/);
        return [call("plan_report", { steps: [{ stepId: "restore", status: "done", detail: "Verified restore." }] })];
      }
      assert.equal(last, "Recorded.");
      return "Marked restore done.";
    }
    if (text === "After everything is reported") {
      assert.ok(!tools.includes("plan_report"), "plan_report disappears once all selected steps are reported");
      return "All clear.";
    }
    return "Unexpected.";
  });
  const connect = await boot({ model: provider.model });
  const a = await connect();
  const threadId = (await a.rpc("thread.new", {})).id;
  await ask(a, threadId, createRequest, "create");
  const get = after => a.rpc("ext.plan.get", { cwd: config.cwd, planId, after });
  await a.rpc("ext.plan.run", { threadId, planId, revision: 1, stepIds: ["save", "restore"], requestId: "nudge-run" });
  const afterRun = await until(get, v => v.plan.runs.length === 0);
  assert.equal(nudges, 1, "exactly one yield reminder per run");
  assert.deepEqual(statuses(afterRun.plan), { save: "done", restore: "pending", review: "pending" });
  const hist1 = await a.rpc("ext.plan.history", { cwd: config.cwd, planId });
  assert.equal(hist1.runs[0].outcomes.length, 1);
  assert.ok(hist1.runs[0].outcomes[0].detail.length > 180 && !/[\r\n]/.test(hist1.runs[0].outcomes[0].detail),
    "multiline >180-char detail is normalized to a single line");

  await ask(a, threadId, "Mark the remaining step done", "recover");
  const afterRecover = await get();
  assert.deepEqual(statuses(afterRecover.plan), { save: "done", restore: "done", review: "pending" });
  const hist2 = await a.rpc("ext.plan.history", { cwd: config.cwd, planId });
  assert.deepEqual(hist2.runs[0].outcomes.map(o => [o.stepId, o.status]), [["save", "done"], ["restore", "done"]]);
  const act = await a.rpc("ext.plan.activity", { threadId });
  assert.deepEqual(act.run.steps.map(s => [s.id, s.status]), [["save", "done"], ["restore", "done"]]);

  await ask(a, threadId, "After everything is reported", "after");
});

test("user input during a plan run's subagent merge wait keeps plan_report offered on the user's turn", { timeout: 25_000 }, async t => {
  const { boot, config } = await layout(t);
  const reviewStarted = Promise.withResolvers(), releaseReview = Promise.withResolvers(), parentYielded = Promise.withResolvers();
  t.after(() => releaseReview.resolve());
  const delegated = `Plan "Interface preferences", step review: Review the round trip\n\n${draftArgs().steps[2].prompt}`;
  let planId, sawSubagentResults = false;
  const provider = await planProvider(t, config.agentDir, async ({ text, tools, results, messages }) => {
    const last = results.at(-1)?.content;
    if (text === createRequest) return results.length ? (planId = savedPlanId(last), "Saved.") : [call("plan_save", draftArgs())];
    if (text === delegated) {
      reviewStarted.resolve();
      await releaseReview.promise;
      return "Round trip verified.";
    }
    if (text.startsWith("Plan run\n")) {
      if (!results.length) return [call("subagent", { step: "review" })];
      if (results.length === 1) return [call("plan_report", { steps: [{ stepId: "save", status: "done", detail: "Saved." }] })];
      parentYielded.resolve();
      return "Saved; waiting on review.";
    }
    if (text === "Summarize the review and update the plan") {
      if (!results.length) {
        assert.ok(tools.includes("plan_report"), "plan_report stays offered after user input interrupts merge wait");
        const users = messages.filter(m => m.role === "user").map(contentText);
        sawSubagentResults = users.some(u => /Round trip verified\./.test(u));
        return [call("plan_report", { steps: [{ stepId: "review", status: "done", detail: "Review confirmed round trip." }] })];
      }
      assert.equal(last, "Recorded.");
      return "Review done and plan updated.";
    }
    if (text === "Next unrelated question") {
      assert.ok(!tools.includes("plan_report"), "plan_report is no longer offered once all steps are reported");
      return "Answered.";
    }
    return "Unexpected.";
  });
  const connect = await boot({ model: provider.model });
  const a = await connect();
  const threadId = (await a.rpc("thread.new", {})).id;
  await ask(a, threadId, createRequest, "create");
  const get = after => a.rpc("ext.plan.get", { cwd: config.cwd, planId, after });
  await a.rpc("ext.plan.run", { threadId, planId, revision: 1, stepIds: ["save", "review"], requestId: "merge-interrupt" });
  await Promise.all([reviewStarted.promise, parentYielded.promise]);
  // Wait deterministically until the parent's pre-merge answer is committed (parked in yield).
  for (let i = 0; i < 400; i++) {
    const entries = await transcript(a, threadId);
    if (entries.some(e => e.messages?.some(m => m.role === "assistant" && m.blocks?.some(b => b.text === "Saved; waiting on review.")))) break;
    await new Promise(resolve => setTimeout(resolve, 5));
  }
  const followUp = a.rpc("submit", { threadId, text: "Summarize the review and update the plan", requestId: "interrupt", whenBusy: "followUp" });
  const { submissionId } = await followUp;
  releaseReview.resolve();
  assert.equal((await a.rpc("submission.wait", { threadId, submissionId })).status, "done");
  assert.equal(sawSubagentResults, true, "user turn received the subagent results");
  const settled = await until(get, v => v.plan.runs.length === 0 && statuses(v.plan).review === "done");
  assert.deepEqual(statuses(settled.plan), { save: "done", restore: "pending", review: "done" });
  await ask(a, threadId, "Next unrelated question", "clean");
});

test("stopping a plan run mid-turn still leaves plan_report offered on the next turn", { timeout: 25_000 }, async t => {
  const { boot, config } = await layout(t);
  const started = Promise.withResolvers(), hold = Promise.withResolvers();
  t.after(() => hold.resolve());
  let planId;
  const provider = await planProvider(t, config.agentDir, async ({ text, tools, results }) => {
    const last = results.at(-1)?.content;
    if (text === createRequest) return results.length ? (planId = savedPlanId(last), "Saved.") : [call("plan_save", draftArgs())];
    if (text.startsWith("Plan run\n")) {
      started.resolve();
      await hold.promise;
      return "Never reached.";
    }
    if (text === "Record save as done") {
      if (!results.length) {
        assert.ok(tools.includes("plan_report"), "stopped plan run keeps plan_report available for unreported steps");
        return [call("plan_report", { steps: [{ stepId: "save", status: "done", detail: "Implemented before stop." }] })];
      }
      assert.equal(last, "Recorded.");
      return "Recorded save.";
    }
    return "Unexpected.";
  });
  const connect = await boot({ model: provider.model });
  const a = await connect();
  const threadId = (await a.rpc("thread.new", {})).id;
  await ask(a, threadId, createRequest, "create");
  const get = after => a.rpc("ext.plan.get", { cwd: config.cwd, planId, after });
  await a.rpc("ext.plan.run", { threadId, planId, revision: 1, stepIds: ["save"], requestId: "stop-run" });
  await started.promise;
  await a.rpc("ext.nativeStop.stop", { threadId, submissionIds: [] });
  hold.resolve();
  const afterStop = await until(get, v => v.plan.runs.length === 0);
  assert.deepEqual(statuses(afterStop.plan), { save: "pending", restore: "pending", review: "pending" });
  const hist = await a.rpc("ext.plan.history", { cwd: config.cwd, planId });
  assert.equal(hist.runs[0].state, "failed");

  await ask(a, threadId, "Record save as done", "after-stop");
  assert.deepEqual(statuses((await get()).plan), { save: "done", restore: "pending", review: "pending" });
});

test("planRunGuard fires after subagent merge (not pre-merge), and reset or close hides plan_report recovery", { timeout: 25_000 }, async t => {
  const { boot, config } = await layout(t);
  const delegated = `Plan "Interface preferences", step review: Review the round trip\n\n${draftArgs().steps[2].prompt}`;
  let planId, postMergeNudges = 0;
  const provider = await planProvider(t, config.agentDir, async ({ text, tools, results }) => {
    const last = results.at(-1)?.content;
    if (text === createRequest) return results.length ? (planId = savedPlanId(last), "Saved.") : [call("plan_save", draftArgs())];
    if (text === delegated) return "Review passed.";
    if (text.startsWith("Plan run\n")) {
      const selected = JSON.parse(text.split("\n")[1]).selected;
      if (selected.includes("review")) {
        if (!results.length) return [call("subagent", { step: "review" })];
        // Yield without reporting so Subagents.onYield merges first.
        return "Waiting for review.";
      }
      // Second run (save): leave unreported to test close + reset guards.
      return "Did not report save.";
    }
    if (text === subagentMergeInput) {
      // Answer after merge STILL without calling plan_report; planRunGuard must fire now.
      return "Review passed, forgot to call plan_report.";
    }
    if (text.startsWith("Selected plan steps are still unreported:")) {
      if (text.includes("review")) {
        if (!results.length) {
          postMergeNudges++;
          // First test control-character rejection in detail, then report validly.
          return [call("plan_report", { steps: [{ stepId: "review", status: "done", detail: "bad\x1bdetail" }] })];
        }
        if (results.length === 1) {
          assert.match(last, /Each detail must be valid text/);
          return [call("plan_report", { steps: [{ stepId: "review", status: "done", detail: "Review confirmed." }] })];
        }
        return "Reported review after post-merge nudge.";
      }
      return "Leaving save unreported.";
    }
    if (text === "While plan is closed") {
      assert.ok(!tools.includes("plan_report"), "closed plan does not offer plan_report");
      return "Closed.";
    }
    if (text === "After plan reopened") {
      assert.ok(tools.includes("plan_report"), "reopened plan offers plan_report again");
      return "Still open.";
    }
    if (text === "After thread reset") {
      assert.ok(!tools.includes("plan_report"), "reset clears follow-up plan_report recovery");
      return "Fresh context.";
    }
    return "Unexpected.";
  });
  const connect = await boot({ model: provider.model });
  const a = await connect();
  const threadId = (await a.rpc("thread.new", {})).id;
  await ask(a, threadId, createRequest, "create");
  const get = after => a.rpc("ext.plan.get", { cwd: config.cwd, planId, after });

  // 1. Delegated plan run: merge happens first, then planRunGuard fires post-merge.
  await a.rpc("ext.plan.run", { threadId, planId, revision: 1, stepIds: ["review"], requestId: "post-merge-nudge" });
  const afterReview = await until(get, v => v.plan.runs.length === 0 && statuses(v.plan).review === "done");
  assert.equal(postMergeNudges, 1, "nudge fired once after subagent merge");
  assert.equal(statuses(afterReview.plan).review, "done");

  // 2. Unreported run + close/reopen + thread.reset guards.
  await a.rpc("ext.plan.run", { threadId, planId, revision: 1, stepIds: ["save"], requestId: "reset-run" });
  await until(get, v => v.plan.runs.length === 0);
  await a.rpc("ext.plan.close", { cwd: config.cwd, planId, closed: true });
  await ask(a, threadId, "While plan is closed", "closed-check");
  await a.rpc("ext.plan.close", { cwd: config.cwd, planId, closed: false });
  await ask(a, threadId, "After plan reopened", "reopened-check");
  await a.rpc("thread.reset", { threadId });
  await ask(a, threadId, "After thread reset", "reset-check");
});
