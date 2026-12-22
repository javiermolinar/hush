import assert from "node:assert/strict";
import { copyFile, mkdtemp, rm } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { pathToFileURL } from "node:url";
import vm from "node:vm";

test("the standalone bundle compiles only the selected SDK, once, after extraction cleanup", async t => {
  const dir = await mkdtemp("/tmp/hush-sdk-");
  t.after(() => rm(dir, { recursive: true, force: true }));
  const entry = join(dir, "backend.mjs");
  await copyFile(new URL("../../dist/hush-backend.mjs", import.meta.url), entry);
  const compiled = [];
  const compile = vm.compileFunction;
  t.mock.method(vm, "compileFunction", (source, params, options) => {
    if (options?.filename?.startsWith("hush-sdk/")) compiled.push(options.filename);
    return compile(source, params, options);
  });
  const { loadModels } = await import(pathToFileURL(entry));
  const { runtime } = await loadModels({ agentDir: dir, faux: false, ephemeral: true });
  await rm(entry);
  assert.deepEqual(compiled, []);

  const expected = [];
  for (const [id, sdk] of [["openai", "openai"], ["anthropic", "@anthropic-ai/sdk"], ["google", "@google/genai"]]) {
    const provider = runtime.getProvider(id);
    const model = provider.getModels()[0];
    expected.push(`hush-sdk/${sdk}.js`);
    // Pi constructs the SDK client before onPayload. Stop before transport.
    for (let i = 0; i < 2; i++) {
      let prepared = false;
      await provider.stream(model, { messages: [] }, {
        apiKey: "fixture", fetch: async () => { throw new Error("offline"); },
        onPayload() { prepared = true; throw new Error("stop before sending"); },
      }).result();
      assert.ok(prepared, id);
      assert.deepEqual(compiled, expected);
    }
  }
});
