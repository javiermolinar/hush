import assert from "node:assert/strict";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { BACKGROUND_CONTEXT as context } from "@earendil-works/chord/context";
import { CodingTools } from "@earendil-works/pi-durable/tools";
import { collapseProgressBars, customizeCodingTools, defaultBashTimeoutSec, fileToolNote, formatEditDiff, formatHeadTailOutput } from "../../dist/backend/src/coding-tools.js";
import { buildToolEnv, LocalEnvironment } from "../../dist/backend/src/resources.js";

test("customizeCodingTools prefers strict JSON schemas only for the four coding tools", () => {
  const extra = { name: "codemode" };
  const tools = [...CodingTools.tools, extra];
  const customized = customizeCodingTools({ ...CodingTools, tools }).tools;
  for (const name of ["read", "bash", "edit", "write"]) {
    const tool = customized.find(t => t.name === name);
    assert.deepEqual(tool.constrainedSampling, { type: "json_schema", strict: "prefer" }, name);
  }
  assert.equal(customized.find(t => t.name === extra.name), extra);
  assert.equal(extra.constrainedSampling, undefined);
});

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

test("formatHeadTailOutput byte-cuts a line too long for either budget", async t => {
  const line = Array.from({ length: 100 * 1024 }, (_, i) => String.fromCharCode(97 + (i % 26))).join("");
  const ascii = await spillOutput(t, line);
  assert.equal(await formatHeadTailOutput(ascii.retained, ascii.path),
    `${line.slice(0, 15 * 1024)}\n\n[... middle output omitted; full output: ${ascii.path} ...]\n\n${line.slice(-30 * 1024)}`);

  // Both cuts split a four-byte character, which decodes to U+FFFD rather than a lone surrogate.
  const wide = await spillOutput(t, `x${"\u{1F642}".repeat(25 * 1024)}y`);
  const cut = await formatHeadTailOutput(wide.retained, wide.path);
  assert.ok(cut.isWellFormed());
  assert.match(cut, /^x\u{1F642}+\uFFFD+\n\n\[\.\.\. middle output omitted; full output: .+ \.\.\.\]\n\n\uFFFD+\u{1F642}+y$/u);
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

test("customizeCodingTools injects default bash timeout, appends edit diff, and passes read results through", async () => {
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
  assert.deepEqual(readRes, { output: [{ type: "image", data: "AAAA", mimeType: "image/png" }] });

  const bigDiff = Array.from({ length: 200 }, (_, i) => `+${i} line`).join("\n");
  assert.equal(formatEditDiff(bigDiff, []), bigDiff, "without the call's edits a diff stays whole");
});

// Run the wrapped edit tool on a.ts. Returns the diff it shows and pi's full diff.
async function editFile(t, content, edits) {
  const dir = await mkdtemp("/tmp/hush-edit-");
  t.after(() => rm(dir, { recursive: true, force: true }));
  await writeFile(join(dir, "a.ts"), content);
  const edit = customizeCodingTools(CodingTools).tools.find(tool => tool.name === "edit");
  const res = await edit.execute({ path: "a.ts", edits }, { env: new LocalEnvironment(dir) }, context);
  assert.notEqual(res.isError, true);
  const text = res.output[0].text;
  assert.match(text, /^Successfully replaced \d+ block\(s\) in a\.ts\.\n\n/);
  return { shown: text.slice(text.indexOf("\n\n") + 2), full: res.details.diff };
}

const numbered = Array.from({ length: 400 }, (_, i) => `    const value${i + 1} = compute(${i + 1});`);
const file = `${numbered.join("\n")}\n`;
// From line 101's "value101" through line 250's "value250": it starts and ends mid-line.
const longOld = file.slice(file.indexOf("value101 ="), file.indexOf("value250") + "value250".length);
const longEdit = { oldText: longOld, newText: longOld.replaceAll("value", "result") };

test("edit diffs elide long runs the call sent and keep line numbers and context", async t => {
  const { shown, full } = await editFile(t, file, [longEdit]);
  assert.ok(Buffer.byteLength(shown) <= 1024, `${Buffer.byteLength(shown)} bytes shown, ${Buffer.byteLength(full)} uncut`);
  const lines = shown.split("\n");
  assert.deepEqual(lines.map(line => line.slice(0, 5)), ["     ", "  97 ", "  98 ", "  99 ", " 100 ",
    "-101 ", "-102 ", "-    ", "-249 ", "-250 ", "+101 ", "+102 ", "+    ", "+249 ", "+250 ", " 251 ", " 252 ", " 253 ", " 254 ", "     "]);
  assert.equal(lines[7], "-    … 146 lines as sent …");
  assert.equal(lines[12], "+    … 146 lines as sent …");
  const fullLines = new Set(full.split("\n"));
  assert.ok(lines.every((line, i) => i === 7 || i === 12 || fullLines.has(line)), "other lines are pi's own");

  // pi diffs a CRLF file and CRLF edit texts with LF line endings, so they shorten the same way.
  const crlf = text => text.replaceAll("\n", "\r\n");
  const windows = await editFile(t, crlf(file), [{ oldText: crlf(longEdit.oldText), newText: crlf(longEdit.newText) }]);
  assert.equal(windows.shown, shown);
});

test("edit diffs keep every hunk of a multi-edit call", async t => {
  const short = { oldText: "value380 = compute(380)", newText: "value380 = computeFast(380)" };
  const { shown } = await editFile(t, file, [longEdit, short]);
  const lines = shown.split("\n");
  assert.equal(lines.filter(line => line.endsWith("… 146 lines as sent …")).length, 2);
  for (const line of ["-380     const value380 = compute(380);", "+380     const value380 = computeFast(380);", " 376     const value376 = compute(376);",
    " 384     const value384 = compute(384);"]) assert.ok(lines.includes(line), line);
});

test("edit diffs keep a loosely matched run whole and leave short runs alone", async t => {
  // The file has a curly apostrophe on line 115, oldText a straight one: pi matches loosely, and its
  // `-` lines show the file's real text, which the call never sent.
  const curly = file.replace('    const value115 = compute(115);', '    say("it’s line 115");');
  const oldText = numbered.slice(100, 130).join("\n").replace('    const value115 = compute(115);', '    say("it\'s line 115");');
  const newText = oldText.replaceAll("value", "result").replace("it's", "it is");
  const loose = await editFile(t, curly, [{ oldText, newText }]);
  const removed = loose.shown.split("\n").filter(line => /^- *\d/.test(line));
  assert.equal(removed.length, 30);
  assert.ok(removed.includes('-115     say("it’s line 115");'));
  assert.match(loose.shown, /^\+    … 26 lines as sent …$/m, "the added lines came from newText");

  // oldText has trailing spaces on line 108, the last omitted line; the file doesn't. The file's
  // line is a prefix of a sent line, not a sent line, so the run stays whole.
  const spaced = numbered.slice(100, 110).join("\n").replace("compute(108);", "compute(108);   ");
  const trailing = await editFile(t, file, [{ oldText: spaced, newText: spaced.replaceAll("value", "result") }]);
  const trailingRemoved = trailing.shown.split("\n").filter(line => /^- *\d/.test(line));
  assert.equal(trailingRemoved.length, 10);
  assert.ok(trailingRemoved.includes("-108     const value108 = compute(108);"));
  assert.match(trailing.shown, /^\+    … 6 lines as sent …$/m, "newText's own trailing spaces still match");

  const single = await editFile(t, file, [{ oldText: "compute(7)", newText: "compute(70)" }]);
  assert.equal(single.shown, single.full);

  // Five lines stay; six keep two at each end.
  const run = n => Array.from({ length: n }, (_, i) => `+${String(i + 1).padStart(2)} line ${i + 1}`).join("\n");
  const sent = [{ oldText: "x", newText: Array.from({ length: 6 }, (_, i) => `line ${i + 1}`).join("\n") }];
  assert.equal(formatEditDiff(run(5), sent), run(5));
  assert.equal(formatEditDiff(run(6), sent), ["+ 1 line 1", "+ 2 line 2", "+   … 2 lines as sent …", "+ 5 line 5", "+ 6 line 6"].join("\n"));
});

test("LocalEnvironment inherits process.env for bash while stripping internals, provider keys, and config secrets", async t => {
  const dir = await mkdtemp("/tmp/hush-env-");
  t.after(() => rm(dir, { recursive: true, force: true }));
  const vars = {
    GOPATH: "/work/go",
    XDG_CONFIG_HOME: "/work/xdg",
    GH_TOKEN: "gh-dev-token",
    AWS_PROFILE: "dev-profile",
    CUSTOM_DEV_VAR: "custom-ok",
    OPENAI_API_KEY: "openai-secret",
    ANTHROPIC_API_KEY: "anthropic-secret",
    AWS_ACCESS_KEY_ID: "AKIA-TEST-KEY",
    AWS_SECRET_ACCESS_KEY: "aws-secret-value",
    AWS_SESSION_TOKEN: "aws-session-value",
    HUSH_KEYRING_HELPER: "/usr/local/bin/hush",
    DBUS_SESSION_BUS_ADDRESS: "unix:path=/run/user/1000/bus",
    NODE_OPTIONS: "--max-old-space-size=4096",
    PI_TEST_INTERNAL: "pi-internal",
    CUSTOM_MODEL_SECRET: "model-overlay-secret",
    CUSTOM_MCP_SECRET: "mcp-secret",
  };
  const saved = Object.fromEntries(Object.keys(vars).map(k => [k, process.env[k]]));
  Object.assign(process.env, vars);
  t.after(() => {
    for (const [k, v] of Object.entries(saved)) {
      if (v === undefined) delete process.env[k];
      else process.env[k] = v;
    }
  });

  const denied = new Set(["CUSTOM_MODEL_SECRET", "CUSTOM_MCP_SECRET"]);
  const built = buildToolEnv(denied);
  assert.equal(built.GOPATH, "/work/go");
  assert.equal(built.XDG_CONFIG_HOME, "/work/xdg");
  assert.equal(built.GH_TOKEN, "gh-dev-token");
  assert.equal(built.AWS_PROFILE, "dev-profile");
  assert.equal(built.CUSTOM_DEV_VAR, "custom-ok");
  for (const secret of ["OPENAI_API_KEY", "ANTHROPIC_API_KEY", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
    "HUSH_KEYRING_HELPER", "DBUS_SESSION_BUS_ADDRESS", "NODE_OPTIONS", "PI_TEST_INTERNAL", "CUSTOM_MODEL_SECRET", "CUSTOM_MCP_SECRET"]) {
    assert.equal(Object.hasOwn(built, secret), false, `${secret} should be stripped`);
  }

  const env = new LocalEnvironment(dir, dir, denied);
  let stdout = "";
  const res = await env.exec(
    'printf "%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s" "$GOPATH" "$XDG_CONFIG_HOME" "$GH_TOKEN" "$AWS_PROFILE" "$CUSTOM_DEV_VAR" ' +
    '"$OPENAI_API_KEY" "$ANTHROPIC_API_KEY" "$AWS_ACCESS_KEY_ID" "$AWS_SECRET_ACCESS_KEY" "$AWS_SESSION_TOKEN" ' +
    '"$HUSH_KEYRING_HELPER" "$DBUS_SESSION_BUS_ADDRESS" "$NODE_OPTIONS" "$CUSTOM_MODEL_SECRET" "$CUSTOM_MCP_SECRET"',
    { onOutput: text => { stdout += text; } },
    context,
  );
  assert.equal(res.ok, true);
  assert.equal(res.value.exitCode, 0);
  assert.equal(stdout, "/work/go|/work/xdg|gh-dev-token|dev-profile|custom-ok||||||||||");
});

function makeBashApi(env) {
  let retained = "";
  let truncated = false;
  const diagnostics = [];
  return {
    env,
    diagnostics,
    output(chunk, skipped = 0) {
      retained += chunk;
      if (skipped > 0) truncated = true;
    },
    retainedOutput() {
      return { text: retained, truncated };
    },
    diagnostic(d) {
      diagnostics.push(d);
    },
  };
}

test("bash harness timeout preserves collapsed partial output and distinguishes itself from child exit 124", async t => {
  const dir = await mkdtemp("/tmp/hush-bash-timeout-");
  t.after(() => rm(dir, { recursive: true, force: true }));
  const bash = customizeCodingTools(CodingTools).tools.find(tool => tool.name === "bash");
  const env = new LocalEnvironment(dir);

  // (a) Real harness timeout with streamed partial output including progress bars.
  const timeoutApi = makeBashApi(env);
  const timedOut = await bash.execute(
    { command: 'printf "step 10%%\\rstep 50%%\\npartial line\\n"; sleep 5', timeout: 0.2 },
    timeoutApi,
    context,
  );
  assert.equal(timedOut.isError, true);
  assert.equal(timedOut.output?.[0]?.text, "step 50%\npartial line\n");
  assert.equal(timedOut.diagnostics?.[0]?.code, "timeout");
  assert.match(timedOut.diagnostics[0].message, /timed out after 0\.2s \(harness timeout; process terminated\)/);
  assert.match(timedOut.diagnostics[0].message, /Partial output captured before termination/);

  // (b) Child process exits 124 on its own before the harness deadline.
  const exit124Api = makeBashApi(env);
  const child124 = await bash.execute(
    { command: 'printf "inner timeout output\\n"; exit 124', timeout: 10 },
    exit124Api,
    context,
  );
  assert.equal(child124.isError, true);
  assert.equal(child124.structuredOutput.exitCode, 124);
  assert.equal(child124.structuredOutput.output, "inner timeout output\n");
  assert.equal(child124.diagnostics?.[0]?.code, "exit_code");
  assert.match(child124.diagnostics[0].message, /code 124 \(child process exited before the 10s harness timeout\)/);
});

test("bash timeout formats spilled partial output as head+tail and keeps fallback when spill is unreadable", async t => {
  const lines = [
    ...Array.from({ length: 15 }, (_, i) => `TIMEOUT_HEAD_${i + 1}`),
    ...Array.from({ length: 3000 }, (_, i) => `mid_${i}`),
    ...Array.from({ length: 15 }, (_, i) => `TIMEOUT_TAIL_${i + 1}`),
  ];
  const { path, retained } = await spillOutput(t, `${lines.join("\n")}\n`);

  const fake = customizeCodingTools({
    name: "fake-timeout",
    tools: [{
      name: "bash",
      description: "bash",
      parameters: {},
      async execute(_args, api) {
        api.diagnostic({ severity: "info", code: "full_output", message: `Full output: ${path}` });
        throw new Error("Command timed out after 5 seconds");
      },
    }],
  }).tools[0];

  const seenDiags = [];
  const res = await fake.execute(
    { command: "noisy", timeout: 5 },
    {
      diagnostic: d => seenDiags.push(d),
      retainedOutput: () => ({ text: retained, truncated: true }),
    },
    context,
  );
  assert.equal(seenDiags.length, 1);
  assert.equal(res.isError, true);
  assert.match(res.output[0].text, /^TIMEOUT_HEAD_1\n/);
  assert.match(res.output[0].text, /middle output omitted/);
  assert.match(res.output[0].text, /TIMEOUT_TAIL_15\n$/);
  assert.equal(res.diagnostics[0].code, "timeout");

  // Unreadable spill keeps output undefined so harness attaches its retained tail + truncation notice.
  const unreadable = customizeCodingTools({
    name: "fake-timeout-unreadable",
    tools: [{
      name: "bash",
      description: "bash",
      parameters: {},
      async execute(_args, api) {
        api.diagnostic({ severity: "info", code: "full_output", message: "Full output: /nonexistent/spill.log" });
        throw new Error("Command timed out after 5 seconds");
      },
    }],
  }).tools[0];
  const fallback = await unreadable.execute(
    { command: "noisy", timeout: 5 },
    {
      diagnostic: () => {},
      retainedOutput: () => ({ text: "tail only", truncated: true }),
    },
    context,
  );
  assert.equal(fallback.isError, true);
  assert.equal(fallback.output, undefined);
  assert.equal(fallback.diagnostics[0].code, "timeout");
});

test("bash non-runtime abort preserves partial output while runtime abort signal rethrows", async () => {
  const fake = customizeCodingTools({
    name: "fake-abort",
    tools: [{
      name: "bash",
      description: "bash",
      parameters: {},
      async execute() {
        throw new Error("Command aborted");
      },
    }],
  }).tools[0];

  const partial = await fake.execute(
    { command: "work" },
    { retainedOutput: () => ({ text: "10%\r80%\n", truncated: false }), diagnostic: () => {} },
    context,
  );
  assert.equal(partial.isError, true);
  assert.equal(partial.output[0].text, "80%\n");
  assert.equal(partial.diagnostics[0].code, "aborted");

  const controller = new AbortController();
  controller.abort();
  await assert.rejects(
    fake.execute(
      { command: "work" },
      { retainedOutput: () => ({ text: "ignored", truncated: false }), diagnostic: () => {} },
      { ...context, abortSignal: controller.signal },
    ),
    /Command aborted/,
  );
});

test("fileToolNote matches plain file reads/searches and skips pipes, redirects, heredocs, and complex flags", async () => {
  // Positive read matches
  for (const cmd of [
    "cat src/index.ts",
    "cat -n 'src/my file.ts'",
    "head -n 40 README.md",
    "head -20 README.md",
    "tail --lines=50 app.log",
    "nl -ba foo.py",
  ]) {
    const note = fileToolNote(cmd);
    assert.ok(note && note.includes("prefer read, index, or codemode"), `expected read note for: ${cmd}`);
  }
  // Positive search matches
  for (const cmd of [
    "rg foo src/",
    "rg -n --smart-case -g '*.ts' pattern src",
    "grep -rn 'hello world' backend/",
    "grep -i -C 3 -e foo bar.txt",
  ]) {
    const note = fileToolNote(cmd);
    assert.ok(note && note.includes("prefer codemode (grep_files)"), `expected search note for: ${cmd}`);
  }
  // Negative cases: pipes, redirects, chaining, substitutions, heredocs, multi-file cat, unsupported flags
  for (const cmd of [
    "cat a.txt | head -n 5",
    "cat a.txt > out.txt",
    "cat <<'EOF'\nhi\nEOF",
    "cat a.txt && echo done",
    "cat a.txt b.txt",
    "cat -A a.txt",
    "tail -f app.log",
    "head -c 100 a.bin",
    "rg -v pattern src/",
    "rg -P 'foo(?=bar)' src/",
    "rg -c foo src/",
    "rg foo $(pwd)",
    "pytest -q",
  ]) {
    assert.equal(fileToolNote(cmd), undefined, `unexpected note for: ${cmd}`);
  }

  // Env-flag gate: off by default, appends note only when HUSH_FILE_TOOL_NOTE=1
  const fake = customizeCodingTools({
    name: "fake-note",
    tools: [{
      name: "bash",
      description: "bash",
      parameters: {},
      async execute() {
        return { structuredOutput: { output: "file contents\n", truncated: false, exitCode: 0 } };
      },
    }],
  }).tools[0];
  const saved = process.env.HUSH_FILE_TOOL_NOTE;
  try {
    delete process.env.HUSH_FILE_TOOL_NOTE;
    const off = await fake.execute({ command: "cat a.txt" }, {}, context);
    assert.equal(off.structuredOutput.output, "file contents\n");

    process.env.HUSH_FILE_TOOL_NOTE = "1";
    const on = await fake.execute({ command: "cat a.txt" }, {}, context);
    assert.match(on.output[0].text, /^file contents\n\n\[Use dedicated file tools instead of bash: prefer read, index, or codemode over cat\. The command still ran\.\]$/);
    const piped = await fake.execute({ command: "cat a.txt | wc -l" }, {}, context);
    assert.equal(piped.structuredOutput.output, "file contents\n");
  } finally {
    if (saved === undefined) delete process.env.HUSH_FILE_TOOL_NOTE;
    else process.env.HUSH_FILE_TOOL_NOTE = saved;
  }
});
