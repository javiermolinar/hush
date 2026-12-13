import assert from "node:assert/strict";
import { test } from "node:test";
import { setImmediate } from "node:timers/promises";
import { diffRevisions } from "@earendil-works/chord/delta";
import { diffStreaming, isGenerationOnlyChange, projectView } from "../../dist/server/src/durable.js";
import { cleanJSON, encode, parseRecord, patchShape, stateShape } from "../../dist/server/src/wire.js";
import { projectState } from "../../protocol/v1/native-probe.mjs";
import { readFrames, Replica } from "../../protocol/v1/replay.mjs";

const view = (entries, docs = {}, before) => ({ conversation: { id: 1 }, entries, docs, before });
const entry = (id, content = "fixture") => Object.freeze({
  id, conversationId: 1, kind: "pi.user", model: [{ role: "user", timestamp: 100, content }],
});

// The fixture is a wire transcript, not a Durable observation. Reconstruct
// its valid views, sharing the immutable records through appends and trims.
function fixtureView(state, records) {
  const { agent, tools, run, streaming, window } = state;
  const entries = window.entries.map(e => {
    if (!records.has(e.id)) records.set(e.id, Object.freeze({
      id: Number(e.id), conversationId: Number(e.threadId), kind: e.kind,
      model: e.messages.map(({ timestampMs, blocks, ...rest }) => ({ ...rest, timestamp: timestampMs, content: blocks })),
    }));
    return records.get(e.id);
  });
  return view(entries, {
    "pi.agent": agent,
    "pi.live": {
      tools: tools.map(({ taskId, resultEntryId, ...tool }) => ({ ...tool,
        taskId: taskId && Number(taskId), entry: resultEntryId && Number(resultEntryId),
      })),
      run: run && { taskId: Number(run.taskId), inputs: run.submissionIds.map(Number) },
      generation: streaming && { attempt: streaming.attempt, message: { content: streaming.blocks } },
    },
  }, window.beforeEntryId === null ? undefined : Number(window.beforeEntryId));
}

function patchBytes(frame, before, next) {
  const ops = diffRevisions(before, next);
  const patch = { ...frame, ops };
  return encode(cleanJSON(ops) && patchShape(patch) ? patch : { ...patch, ops: [["r", next]] });
}

test("projection preserves patch bytes across the replication fixture", () => {
  const frames = readFrames(new URL("../../protocol/v1/fixtures/replication.jsonl", import.meta.url));
  const rep = new Replica(), records = new Map();
  let before, refBefore, compared = 0;
  for (const frame of frames) {
    const outcome = rep.accept(frame);
    if (outcome !== "applied" && !(frame.type === "response" && frame.method === "subscribe" && frame.ok)) continue;
    const input = fixtureView(rep.active.state, records);
    const ref = projectState(input), projected = projectView(input);
    assert.deepEqual(ref, rep.active.state);
    assert.ok(cleanJSON(ref) && stateShape(ref));
    assert.equal(encode(projected), encode(ref));
    if (outcome === "applied") {
      assert.equal(patchBytes(frame, before, projected), patchBytes(frame, refBefore, ref));
      compared++;
    }
    before = projected;
    refBefore = ref;
  }
  assert.ok(compared >= 4, "expected streaming, append and trim transitions");
});

test("window projections memoize only identical validated records", () => {
  const record = entry(2);
  const first = projectView(view([record]));
  const warm = projectView(view([record, entry(3)]));
  assert.equal(warm.window.entries[0], first.window.entries[0]);
  const other = projectView(view([entry(2, "different record")])).window.entries[0];
  assert.notEqual(other, first.window.entries[0]);
  assert.equal(other.messages[0].blocks[0].text, "different record");

  const malformed = entry(3, "\ud800");
  const call = arguments_ => entry(3, [{ type: "toolCall", name: "fixture", id: "call", arguments: arguments_ }]);
  let deep = {};
  for (let i = 0; i < 249; i++) deep = { nested: deep };
  for (const input of [view([record, entry(-1)]), view([record, malformed]), view([record, call({ n: Infinity })]),
    view([record, call(deep)]), view(new Array(1)), view(Array.from({ length: 101 }, (_, i) => entry(i + 1))),
    view([record], {}, -1), view([record], { "pi.live": { generation: { attempt: 0 } } }),
    view([record], { "pi.agent": { cwd: "\ud800" } })]) {
    assert.throws(() => projectView(input), { code: "internal" });
  }
});

test("the projection memo does not retain evicted entries", { skip: !global.gc }, async () => {
  function weak() {
    const raw = entry(1);
    const projected = projectView(view([raw])).window.entries[0];
    return [new WeakRef(raw), new WeakRef(projected)];
  }
  const refs = weak();
  for (let i = 0; i < 20; i++) {
    await setImmediate();
    global.gc();
    if (refs.every(ref => ref.deref() === undefined)) return;
  }
  assert.fail("evicted record or memoized projection is still retained");
});

test("streaming fast path matches full projection and diff across all generation transitions", () => {
  const conv = Object.freeze({ id: 1 });
  const records = Object.freeze([entry(1), entry(2)]);
  const agent = Object.freeze({ model: { provider: "faux", modelId: "faux-1" }, thinkingLevel: "off", cwd: "/workspace" });
  const run = Object.freeze({ taskId: 9, inputs: [10] });
  const makeView = (generation, extra = {}) => ({
    conversation: conv, entries: records, before: undefined,
    docs: { "pi.agent": agent, "pi.live": { run, ...(generation === undefined ? {} : { generation }), ...extra } },
  });

  const steps = [
    makeView(undefined),
    makeView({ attempt: 1, message: { content: [{ type: "text", text: "hello" }] } }),
    makeView({ attempt: 1, message: { content: [{ type: "text", text: "hello world" }] } }),
    makeView({ attempt: 1, message: { content: [{ type: "thinking", thinking: "plan" }, { type: "text", text: "hello world" }] } }),
    makeView({ attempt: 1, message: { content: [{ type: "thinking", thinking: "plan!" }, { type: "text", text: "hello world" }] } }),
    makeView({ attempt: 1, message: { content: [{ type: "thinking", thinking: "plan!" }, { type: "text", text: "hello world" }] }, retry: { at: 5000 } }),
    makeView({ attempt: 2, message: { content: [{ type: "text", text: "retry" }] } }),
    makeView(undefined),
  ];

  let prevView = steps[0];
  let prevState = projectView(prevView);
  for (let i = 1; i < steps.length; i++) {
    const nextView = steps[i];
    assert.equal(isGenerationOnlyChange(prevView, nextView), true);
    const fast = projectView(nextView, { view: prevView, state: prevState });
    const full = projectView(nextView);
    assert.equal(encode(fast), encode(full));
    assert.equal(fast.window, prevState.window);

    const fastDiff = diffStreaming(prevState.streaming, fast.streaming);
    const fullOps = diffRevisions(prevState, full);
    assert.deepEqual(fastDiff.ops, fullOps);
    if (fastDiff.validated) {
      const delta = { type: "patch", epoch: "e", subscriptionId: "s", baseRev: i - 1, nextRev: i, ops: fastDiff.ops };
      assert.equal(cleanJSON(fastDiff.ops) && patchShape(delta), true);
    }
    prevView = nextView;
    prevState = fast;
  }

  // Invalid streaming in fast path still throws internal.
  assert.throws(() => projectView(makeView({ attempt: 0, message: { content: [] } }), { view: prevView, state: prevState }), { code: "internal" });
  assert.throws(() => projectView(makeView({ attempt: 1, message: { content: [{ type: "text", text: "\ud800" }] } }), { view: prevView, state: prevState }), { code: "internal" });

  // Non-generation change returns false for isGenerationOnlyChange.
  assert.equal(isGenerationOnlyChange(prevView, makeView(undefined, { tools: [] })), false);
});

test("parseRecord rejects duplicate keys with and without escapes", () => {
  assert.deepEqual(parseRecord(Buffer.from('{"a":1,"b":{"a":2,"c\\u0064":3}}')), { a: 1, b: { a: 2, cd: 3 } });
  assert.throws(() => parseRecord(Buffer.from('{"a":1,"a":2}')), SyntaxError);
  assert.throws(() => parseRecord(Buffer.from('{"id":"x","i\\u0064":"y"}')), SyntaxError);
  assert.throws(() => parseRecord(Buffer.from('{"a" : 1, "a" : 2}')), SyntaxError);
});

test("projectView rejects payloads that would exceed 256 wire-frame depth inside patch frames", () => {
  const nested = depth => {
    let v = "leaf";
    for (let i = 0; i < depth; i++) v = { n: v };
    return v;
  };
  const conv = Object.freeze({ id: 1 });
  const agent = Object.freeze({ model: { provider: "faux", modelId: "faux-1" }, thinkingLevel: "off", cwd: "/workspace" });
  const baseView = { conversation: conv, entries: [], before: undefined, docs: { "pi.agent": agent, "pi.live": {} } };
  const baseState = projectView(baseView);

  // Streaming toolCall arguments nested 251 levels sit at depth 4 (patch+r+streaming) + 3 (blocks+block+arguments) + 251 = 258 > 256.
  const deepStreamView = {
    ...baseView,
    docs: {
      "pi.agent": agent,
      "pi.live": {
        generation: {
          attempt: 1,
          message: { content: [{ type: "toolCall", id: "c1", name: "t", arguments: nested(251) }] },
        },
      },
    },
  };
  assert.throws(() => projectView(deepStreamView, { view: baseView, state: baseState }), { code: "internal" });

  // Window entry toolCall arguments nested 248 levels sit at depth 6 (patch+r+window+entries) + 4 (messages+msg+blocks+block+arguments) + 248 > 256.
  const deepEntry = Object.freeze({
    id: 99, conversationId: 1, kind: "pi.assistant",
    model: [{
      role: "assistant", timestamp: 1, stopReason: "toolUse",
      content: [{ type: "toolCall", id: "c1", name: "t", arguments: nested(248) }],
    }],
  });
  assert.throws(() => projectView({ ...baseView, entries: [deepEntry] }), { code: "internal" });
});
