import assert from "node:assert/strict";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { CodingTools } from "@earendil-works/pi-durable/tools";
import { collapseProgressBars, customizeCodingTools, defaultBashTimeoutSec, formatEditDiff, formatHeadTailOutput } from "../../dist/backend/src/coding-tools.js";

// Spill an output and return what the harness retains: its last 2000 lines, within 50 KB.
async function spillOutput(t, text) {
  const dir = await mkdtemp("/tmp/hush-headtail-");
  t.after(() => rm(dir, { recursive: true, force: true }));
  const path = join(dir, "full.log");
  await writeFile(path, text);
  const lines = Buffer.from(text.split("\n").slice(-2000).join("\n"));
  return { path, retained: lines.subarray(Math.max(0, lines.length - 50 * 1024)).toString() };
}

const repeated = text => {
  const lines = text.split("\n");
  return lines.filter((line, i) => line && lines.indexOf(line) !== i);
};

test("collapseProgressBars strips carriage-return overwrites while keeping CRLF lines", () => {
  assert.equal(collapseProgressBars("line1\r\nline2\r\n"), "line1\nline2\n");
  assert.equal(collapseProgressBars("Downloading 10%\rDownloading 50%\rDownloading 100%\nDone\n"), "Downloading 100%\nDone\n");
  assert.equal(collapseProgressBars("plain text"), "plain text");
});

test("formatHeadTailOutput adds the spilled head without repeating tail lines", async t => {
  // Small enough to read whole: over 2000 lines, about 25 KB.
  const lines = [...Array.from({ length: 20 }, (_, i) => `HEAD_ERROR_${i + 1}`), ...Array.from({ length: 3000 }, (_, i) => `mid_${i}`),
    ...Array.from({ length: 20 }, (_, i) => `TAIL_SUMMARY_${i + 1}`)];
  const small = await spillOutput(t, `${lines.join("\n")}\n`);
  const combined = await formatHeadTailOutput(small.retained, small.path);
  assert.match(combined, /^HEAD_ERROR_1\n/);
  assert.match(combined, /\n\n\[\.\.\. middle output omitted; full output: .+ \.\.\.\]\n\n/);
  assert.match(combined, /TAIL_SUMMARY_20\n$/);
  assert.deepEqual(repeated(combined), []);
  assert.ok(Buffer.byteLength(combined) < 48 * 1024);

  // Too large to read whole: about 250 KB.
  const large = await spillOutput(t, Array.from({ length: 6000 }, (_, i) => `line ${i} ${"x".repeat(30)}`).join("\n"));
  const ends = await formatHeadTailOutput(large.retained, large.path);
  const numbers = ends.split("\n").flatMap(line => /^line (\d+) /.exec(line)?.[1] ?? []).map(Number);
  assert.equal(numbers[0], 0);
  assert.equal(numbers.at(-1), 5999);
  assert.ok(numbers.every((n, i) => !i || n > numbers[i - 1]), "no line repeats and the order holds");
  assert.match(ends, /middle output omitted/);
});

test("formatHeadTailOutput returns a progress-bar output whole when it fits after collapsing", async t => {
  // 55 KB raw, so the retained 50 KB tail and a head read used to overlap.
  const bars = Array.from({ length: 400 }, (_, i) => Array.from({ length: 10 }, (_, p) => `step ${i}: ${(p + 1) * 10}%`).join("\r"));
  const { path, retained } = await spillOutput(t, `${bars.join("\n")}\n`);
  assert.ok(retained.length < bars.join("\n").length, "the fixture is truncated");
  assert.equal(await formatHeadTailOutput(retained, path), `${Array.from({ length: 400 }, (_, i) => `step ${i}: 100%`).join("\n")}\n`);
});

test("truncated bash results without a distinct head keep the harness's tail and warning", async () => {
  assert.equal(await formatHeadTailOutput("tail", "/nonexistent/hush-spill.log"), undefined);
  const results = [
    { structuredOutput: { output: "late\nlines", truncated: true, fullOutputPath: "/nonexistent/hush-spill.log", exitCode: 0 } },
    { structuredOutput: { output: "10%\r100%\n", truncated: true, exitCode: 0 } },
  ];
  for (const inner of results) {
    const [bash] = customizeCodingTools({ name: "fake", tools: [{ name: "bash", description: "bash", parameters: {}, async execute() { return inner; } }] }).tools;
    assert.equal(await bash.execute({ command: "make" }, {}, {}), inner);
  }
});

test("the bash timeout parameter states the injected default", () => {
  const original = CodingTools.tools.find(tool => tool.name === "bash");
  const bash = customizeCodingTools(CodingTools).tools.find(tool => tool.name === "bash");
  assert.equal(bash.parameters.properties.timeout.description, `Timeout in seconds (default ${defaultBashTimeoutSec})`);
  assert.deepEqual(bash.parameters.properties.command, original.parameters.properties.command);
  assert.match(original.parameters.properties.timeout.description, /no default/, "pi's own schema is unchanged");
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
