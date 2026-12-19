import assert from "node:assert/strict";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { collapseProgressBars, customizeCodingTools, defaultBashTimeoutSec, formatEditDiff, formatHeadTailOutput } from "../../dist/backend/src/coding-tools.js";

test("collapseProgressBars strips carriage-return overwrites while keeping CRLF lines", () => {
  assert.equal(collapseProgressBars("line1\r\nline2\r\n"), "line1\nline2\n");
  assert.equal(collapseProgressBars("Downloading 10%\rDownloading 50%\rDownloading 100%\nDone\n"), "Downloading 100%\nDone\n");
  assert.equal(collapseProgressBars("plain text"), "plain text");
});

test("formatHeadTailOutput combines head from spill file with retained tail", async t => {
  const dir = await mkdtemp("/tmp/hush-headtail-");
  t.after(() => rm(dir, { recursive: true, force: true }));
  const spill = join(dir, "full.log");
  const head = Array.from({ length: 20 }, (_, i) => `HEAD_ERROR_${i + 1}`).join("\n");
  const middle = Array.from({ length: 500 }, (_, i) => `mid_${i}`).join("\n");
  const tail = Array.from({ length: 20 }, (_, i) => `TAIL_SUMMARY_${i + 1}`).join("\n");
  await writeFile(spill, `${head}\n${middle}\n${tail}\n`);

  const combined = await formatHeadTailOutput(tail, spill);
  assert.match(combined, /HEAD_ERROR_1/);
  assert.match(combined, /middle output omitted; full output:/);
  assert.match(combined, /TAIL_SUMMARY_20/);
  assert.ok(Buffer.byteLength(combined) < 48 * 1024);
});

test("customizeCodingTools injects default bash timeout, appends edit diff, and labels read images", async () => {
  let seenBashArgs;
  const fake = customizeCodingTools({
    name: "fake-coding",
    tools: [
      {
        name: "bash",
        description: "bash",
        parameters: {},
        async execute(args) {
          seenBashArgs = args;
          return { structuredOutput: { output: "10%\r100%\n", truncated: false, exitCode: 0 } };
        },
      },
      {
        name: "edit",
        description: "edit",
        parameters: {},
        async execute() {
          return {
            output: [{ type: "text", text: "Successfully replaced 1 block(s) in a.ts." }],
            details: { diff: "-1 old\n+1 new" },
          };
        },
      },
      {
        name: "read",
        description: "read",
        parameters: {},
        async execute() {
          return { output: [{ type: "image", data: "AAAA", mimeType: "image/png" }] };
        },
      },
      { name: "write", description: "write", parameters: {}, async execute() { return { output: [] }; } },
    ],
  });

  const byName = Object.fromEntries(fake.tools.map(t => [t.name, t]));
  assert.match(byName.bash.description, new RegExp(`Default timeout: ${defaultBashTimeoutSec}s`));
  const bashRes = await byName.bash.execute({ command: "echo hi" }, {}, {});
  assert.equal(seenBashArgs.timeout, defaultBashTimeoutSec);
  assert.equal(bashRes.output[0].text, "100%\n");

  await byName.bash.execute({ command: "echo hi", timeout: 45 }, {}, {});
  assert.equal(seenBashArgs.timeout, 45);

  const editRes = await byName.edit.execute({ path: "a.ts" }, {}, {});
  assert.match(editRes.output[0].text, /Successfully replaced 1 block\(s\) in a\.ts\./);
  assert.match(editRes.output[0].text, /-1 old\n\+1 new/);
  assert.equal(editRes.details.diff, "-1 old\n+1 new");

  const readRes = await byName.read.execute({ path: "docs/chart.png" }, {}, {});
  assert.equal(readRes.output[0].type, "text");
  assert.equal(readRes.output[0].text, "Image file: docs/chart.png");
  assert.equal(readRes.output[1].type, "image");

  const bigDiff = Array.from({ length: 200 }, (_, i) => `+${i} line`).join("\n");
  assert.match(formatEditDiff(bigDiff), /\[diff truncated\]$/);
});
