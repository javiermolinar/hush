import assert from "node:assert/strict";
import { mkdir, mkdtemp, realpath, rm, symlink, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { BACKGROUND_CONTEXT as context } from "@earendil-works/chord/context";
import { LocalEnvironment } from "../../dist/backend/src/resources.js";
import {
  createIndexExtension,
  indexSource,
  indexWorkspaceFile,
  isTreeSitterLoaded,
  loadedTreeSitterLanguages,
} from "../../dist/backend/src/tree-sitter-index.js";

test("lazy loading: registering the index extension loads zero WASM until first language call", async () => {
  const ext = createIndexExtension(undefined);
  assert.equal(ext.tools?.length, 1);
  assert.equal(ext.tools[0].name, "index");
  assert.equal(isTreeSitterLoaded(), false, "runtime must stay unloaded before first call");
  assert.deepEqual(loadedTreeSitterLanguages(), []);

  // Unsupported file also does not load tree-sitter WASM.
  const md = await indexSource("README.md", "# Title\n\nBody\n\n## Section\n");
  assert.match(md, /README\.md \(markdown, 6 lines\)/);
  assert.match(md, /\[1\] # Title/);
  assert.match(md, /\[5\] ## Section/);
  assert.equal(isTreeSitterLoaded(), false, "fallback outline must not load WASM");

  // Indexing one Python file loads only python (not other grammars).
  const py = await indexSource("demo.py", "import os\n\ndef greet(name: str) -> str:\n    return name\n");
  assert.equal(isTreeSitterLoaded(), true);
  assert.deepEqual(loadedTreeSitterLanguages(), ["python"]);
  assert.match(py, /imports \[1\] \(1\)/);
  assert.match(py, /\[3-4\] def greet\(name: str\) -> str/);
});

const samples = [
  {
    name: "typescript",
    file: "service.ts",
    code: [
      'import { readFile } from "node:fs/promises";',
      'import { join } from "node:path";',
      "",
      "export interface User {",
      "  id: string;",
      "  name: string;",
      "}",
      "",
      "export class UserService {",
      "  async find(id: string): Promise<User | undefined> {",
      "    return undefined;",
      "  }",
      "}",
      "",
      "export function formatUser(u: User): string {",
      "  return u.name;",
      "}",
    ].join("\n"),
    expect: [/imports \[1-2\] \(2\)/, /\[4-7\] export interface User/, /\[9-13\] export class UserService/, /\[10-12\] async find/, /\[15-17\] export function formatUser/],
  },
  {
    name: "tsx",
    file: "App.tsx",
    code: 'import React from "react";\n\nexport function App({ title }: { title: string }) {\n  return <h1>{title}</h1>;\n}\n',
    expect: [/imports \[1\] \(1\)/, /\[3-5\] export function App/],
  },
  {
    name: "javascript",
    file: "util.js",
    code: 'import fs from "node:fs";\n\nexport class Store {\n  get(k) {\n    return k;\n  }\n}\n\nexport function run(x) {\n  return x;\n}\n',
    expect: [/imports \[1\] \(1\)/, /\[3-7\] export class Store/, /\[4-6\] get\(k\)/, /\[9-11\] export function run\(x\)/],
  },
  {
    name: "go",
    file: "server.go",
    code: [
      "package server",
      "",
      'import "fmt"',
      "",
      "type Config struct {",
      "    Host string",
      "    Port int",
      "}",
      "",
      "func (c *Config) Addr() string {",
      '    return fmt.Sprintf("%s:%d", c.Host, c.Port)',
      "}",
      "",
      "func New() *Config {",
      "    return &Config{}",
      "}",
    ].join("\n"),
    expect: [/\[1\] package server/, /imports \[3\] \(1\)/, /\[5-8\] type Config struct/, /\[10-12\] func \(c \*Config\) Addr\(\) string/, /\[14-16\] func New\(\) \*Config/],
  },
  {
    name: "python",
    file: "router.py",
    code: [
      "import re",
      "from typing import Optional",
      "",
      "MAX_ROUTES = 100",
      "",
      "class Router:",
      "    def match(self, path: str) -> Optional[str]:",
      "        return path",
      "",
      "def build_router() -> Router:",
      "    return Router()",
    ].join("\n"),
    expect: [/imports \[1-2\] \(2\)/, /\[4\] MAX_ROUTES = 100/, /\[6-8\] class Router/, /\[7-8\] def match\(self, path: str\)/, /\[10-11\] def build_router\(\) -> Router/],
  },
  {
    name: "rust",
    file: "lib.rs",
    code: [
      "use std::collections::HashMap;",
      "",
      "pub struct Cache {",
      "    items: HashMap<String, String>,",
      "}",
      "",
      "impl Cache {",
      "    pub fn get(&self, key: &str) -> Option<&String> {",
      "        self.items.get(key)",
      "    }",
      "}",
      "",
      "pub fn init() -> Cache {",
      "    Cache { items: HashMap::new() }",
      "}",
    ].join("\n"),
    expect: [/imports \[1\] \(1\)/, /\[3-5\] pub struct Cache/, /\[7-11\] impl Cache/, /\[8-10\] pub fn get/, /\[13-15\] pub fn init/],
  },
  {
    name: "c",
    file: "math.c",
    code: "#include <stdio.h>\n\nstruct Vec { int x; int y; };\n\nint add(int a, int b) {\n    return a + b;\n}\n",
    expect: [/imports \[1\] \(1\)/, /\[3\] struct Vec/, /\[5-7\] int add\(int a, int b\)/],
  },
  {
    name: "cpp",
    file: "engine.cpp",
    code: "#include <string>\n\nclass Engine {\npublic:\n    int start(int port) {\n        return port;\n    }\n};\n",
    expect: [/imports \[1\] \(1\)/, /\[3-8\] class Engine/, /\[5-7\] int start\(int port\)/],
  },
  {
    name: "java",
    file: "Main.java",
    code: "import java.util.List;\n\npublic class Main {\n    public static void main(String[] args) {\n        System.out.println(args.length);\n    }\n}\n",
    expect: [/imports \[1\] \(1\)/, /\[3-7\] public class Main/, /\[4-6\] public static void main\(String\[\] args\)/],
  },
  {
    name: "bash",
    file: "deploy.sh",
    code: "#!/usr/bin/env bash\nAPP_ENV=prod\n\ndeploy_all() {\n  echo deploying\n}\n",
    expect: [/\[2\] APP_ENV=prod/, /\[4-6\] deploy_all\(\)/],
  },
];

test("indexes all 10 bundled languages with accurate 1-based line ranges", async () => {
  for (const s of samples) {
    const out = await indexSource(s.file, s.code);
    for (const pattern of s.expect) {
      assert.match(out, pattern, `${s.name}: expected ${pattern} in:\n${out}`);
    }
  }
});

test("achieves >70% size reduction on a realistic multi-function source file", async () => {
  const fns = Array.from({ length: 20 }, (_, i) => [
    `export function computeItem${i}(input: string, factor: number): number {`,
    ...Array.from({ length: 25 }, (_, j) => `  const step_${j} = input.length * factor + ${j};`),
    "  return step_24;",
    "}",
  ].join("\n")).join("\n\n");
  const raw = `import { readFile } from "node:fs/promises";\n\n${fns}\n`;
  const skeleton = await indexSource("big.ts", raw);
  const ratio = skeleton.length / raw.length;
  assert.ok(ratio < 0.2, `expected >80% reduction, got ${(100 * (1 - ratio)).toFixed(1)}%`);
});

test("index tool enforces strict workspace scoping, symlink rejection, and graceful unsupported fallback", async t => {
  const root = await realpath(await mkdtemp("/tmp/hush-index-"));
  t.after(() => rm(root, { recursive: true, force: true }));
  const cwd = join(root, "ws");
  const outside = join(root, "outside");
  await mkdir(cwd);
  await mkdir(outside);
  await writeFile(join(cwd, "a.py"), "def ok():\n    return 1\n");
  await writeFile(join(cwd, "notes.txt"), "just plain text\nline 2\n");
  await writeFile(join(outside, "secret.py"), "def secret():\n    return 42\n");
  await symlink(join(outside, "secret.py"), join(cwd, "link.py"));

  const ext = createIndexExtension(undefined);
  const tool = ext.tools[0];
  const env = new LocalEnvironment(cwd);

  const okRes = await tool.execute({ path: "a.py" }, { env }, context);
  assert.notEqual(okRes.isError, true);
  assert.match(okRes.output[0].text, /\[1-2\] def ok\(\)/);

  // Absolute path inside workspace and ./-prefixed path both work cleanly.
  const absRes = await tool.execute({ path: join(cwd, "a.py") }, { env }, context);
  assert.notEqual(absRes.isError, true);
  assert.match(absRes.output[0].text, /^a\.py \(python, 3 lines\)/);
  assert.match(absRes.output[0].text, /\[1-2\] def ok\(\)/);

  const dotRes = await tool.execute({ path: "./a.py" }, { env }, context);
  assert.notEqual(dotRes.isError, true);
  assert.match(dotRes.output[0].text, /\[1-2\] def ok\(\)/);

  const txtRes = await tool.execute({ path: "notes.txt" }, { env }, context);
  assert.notEqual(txtRes.isError, true);
  assert.match(txtRes.output[0].text, /unsupported language for AST indexing, 3 lines/);

  for (const bad of ["../outside/secret.py", join(outside, "secret.py"), "link.py", "missing.py"]) {
    const res = await tool.execute({ path: bad }, { env }, context);
    assert.equal(res.isError, true, `expected error for ${bad}`);
    assert.doesNotMatch(res.output[0].text, /secret/);
  }

  // Also check indexWorkspaceFile helper directly.
  const direct = await indexWorkspaceFile(cwd, "a.py");
  assert.match(direct, /\[1-2\] def ok\(\)/);
});

test("standalone index tool schema stays compact (~100-140 tokens)", () => {
  const tool = createIndexExtension(undefined).tools[0];
  const json = JSON.stringify({ name: tool.name, description: tool.description, parameters: tool.parameters });
  assert.ok(json.length <= 560, `index tool schema too large: ${json.length} chars`);
});
