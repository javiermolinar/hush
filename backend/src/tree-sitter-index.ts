import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { extname } from "node:path";
import { gunzipSync } from "node:zlib";
import { defineExtension, defineTool, type Extension } from "@earendil-works/pi-durable";
import { LocalEnvironment } from "./resources.js";
import type { TreeSitterGrammarAsset, WasmAssets } from "./wasm-assets.js";
import { readScopedText, workspaceFileErrorFor } from "./workspace-file.js";

export const indexToolName = "index";
export const indexToolHint = "On unfamiliar or large source files (>100 lines), call index first to get the symbol skeleton with line ranges, then read only the needed offset/limit sections.";
export const maxIndexFileBytes = 256 * 1024;
const indexFileError = workspaceFileErrorFor(maxIndexFileBytes);
const maxSigChars = 140;
const maxSkeletonLines = 400;

export type SupportedLanguage =
  | "typescript"
  | "tsx"
  | "javascript"
  | "go"
  | "python"
  | "rust"
  | "c"
  | "cpp"
  | "java"
  | "bash";

interface GrammarSpec {
  readonly asset: TreeSitterGrammarAsset;
  readonly pkgPath: string;
}

const grammarSpecs: Record<SupportedLanguage, GrammarSpec> = {
  typescript: { asset: "tsLangTypescript", pkgPath: "tree-sitter-typescript/tree-sitter-typescript.wasm" },
  tsx: { asset: "tsLangTsx", pkgPath: "tree-sitter-typescript/tree-sitter-tsx.wasm" },
  javascript: { asset: "tsLangJavascript", pkgPath: "tree-sitter-javascript/tree-sitter-javascript.wasm" },
  go: { asset: "tsLangGo", pkgPath: "tree-sitter-go/tree-sitter-go.wasm" },
  python: { asset: "tsLangPython", pkgPath: "tree-sitter-python/tree-sitter-python.wasm" },
  rust: { asset: "tsLangRust", pkgPath: "tree-sitter-rust/tree-sitter-rust.wasm" },
  c: { asset: "tsLangC", pkgPath: "tree-sitter-c/tree-sitter-c.wasm" },
  cpp: { asset: "tsLangCpp", pkgPath: "tree-sitter-cpp/tree-sitter-cpp.wasm" },
  java: { asset: "tsLangJava", pkgPath: "tree-sitter-java/tree-sitter-java.wasm" },
  bash: { asset: "tsLangBash", pkgPath: "tree-sitter-bash/tree-sitter-bash.wasm" },
};

const extToLanguage: Record<string, SupportedLanguage> = {
  ".ts": "typescript",
  ".mts": "typescript",
  ".cts": "typescript",
  ".tsx": "tsx",
  ".js": "javascript",
  ".mjs": "javascript",
  ".cjs": "javascript",
  ".jsx": "javascript",
  ".go": "go",
  ".py": "python",
  ".pyi": "python",
  ".rs": "rust",
  ".c": "c",
  ".h": "c",
  ".cc": "cpp",
  ".cpp": "cpp",
  ".cxx": "cpp",
  ".hpp": "cpp",
  ".hh": "cpp",
  ".hxx": "cpp",
  ".java": "java",
  ".sh": "bash",
  ".bash": "bash",
  ".zsh": "bash",
};

export function languageForPath(path: string): SupportedLanguage | undefined {
  return extToLanguage[extname(path).toLowerCase()];
}

type WebTreeSitterModule = typeof import("web-tree-sitter");
type TSNode = import("web-tree-sitter").Node;
type TSLanguage = import("web-tree-sitter").Language;

let runtimePromise: Promise<WebTreeSitterModule> | undefined;
let runtimeLoaded = false;
const loadedLangs = new Map<SupportedLanguage, Promise<TSLanguage>>();
const resolvedLangNames = new Set<SupportedLanguage>();

export function isTreeSitterLoaded(): boolean {
  return runtimeLoaded;
}

export function loadedTreeSitterLanguages(): SupportedLanguage[] {
  return [...resolvedLangNames].sort();
}

function devRequire() {
  return createRequire(import.meta.url);
}

async function readWasmSlice(wasm: WasmAssets | undefined, asset: "treeSitterWasm" | TreeSitterGrammarAsset, pkgPath: string): Promise<Uint8Array> {
  if (wasm) {
    const gz = await wasm.read(asset);
    return gunzipSync(gz);
  }
  const resolved = devRequire().resolve(pkgPath);
  return readFile(resolved);
}

async function loadRuntime(wasm: WasmAssets | undefined): Promise<WebTreeSitterModule> {
  runtimePromise ??= (async () => {
    const mod = await import("web-tree-sitter");
    const wasmBinary = await readWasmSlice(wasm, "treeSitterWasm", "web-tree-sitter/tree-sitter.wasm");
    await mod.Parser.init({ wasmBinary });
    runtimeLoaded = true;
    return mod;
  })().catch(err => {
    runtimePromise = undefined;
    throw err;
  });
  return runtimePromise;
}

async function loadLanguage(lang: SupportedLanguage, wasm: WasmAssets | undefined): Promise<{ mod: WebTreeSitterModule; language: TSLanguage }> {
  const mod = await loadRuntime(wasm);
  let pending = loadedLangs.get(lang);
  if (!pending) {
    const spec = grammarSpecs[lang];
    pending = (async () => {
      const bytes = await readWasmSlice(wasm, spec.asset, spec.pkgPath);
      const loaded = await mod.Language.load(bytes);
      resolvedLangNames.add(lang);
      return loaded;
    })().catch(err => {
      loadedLangs.delete(lang);
      throw err;
    });
    loadedLangs.set(lang, pending);
  }
  return { mod, language: await pending };
}

function endRowOf(node: TSNode): number {
  const start = node.startPosition.row;
  let end = node.endPosition.row;
  if (node.endPosition.column === 0 && end > start) end--;
  return end + 1;
}

function lineRange(node: TSNode): string {
  const start = node.startPosition.row + 1;
  const end = endRowOf(node);
  return start === end ? `[${start}]` : `[${start}-${end}]`;
}

function compactText(text: string, maxLen = maxSigChars): string {
  const oneLine = text.replace(/\s+/g, " ").trim();
  return oneLine.length <= maxLen ? oneLine : `${oneLine.slice(0, maxLen - 1)}…`;
}

function signatureOf(source: string, node: TSNode, bodyTypes: ReadonlySet<string>): string {
  let end = node.endIndex;
  for (let i = 0; i < node.childCount; i++) {
    const child = node.child(i);
    if (!child) continue;
    if (bodyTypes.has(child.type)) {
      end = child.startIndex;
      break;
    }
  }
  let sig = source.slice(node.startIndex, end).replace(/[{:;]\s*$/, "").trim();
  if (!sig) sig = source.slice(node.startIndex, Math.min(node.endIndex, node.startIndex + maxSigChars));
  return compactText(sig);
}

const importNodeTypes = new Set([
  "import_statement",
  "import_from_statement",
  "import_declaration",
  "use_declaration",
  "preproc_include",
  "using_declaration",
]);

const bodyNodeTypes = new Set([
  "statement_block",
  "block",
  "class_body",
  "interface_body",
  "object_type",
  "enum_body",
  "declaration_list",
  "field_declaration_list",
  "compound_statement",
  "enumerator_list",
  "suite",
]);

const containerNodeTypes = new Set([
  "class_declaration",
  "abstract_class_declaration",
  "class_definition",
  "interface_declaration",
  "enum_declaration",
  "impl_item",
  "trait_item",
  "struct_item",
  "enum_item",
  "mod_item",
  "class_specifier",
  "struct_specifier",
  "namespace_definition",
  "record_declaration",
]);

const memberNodeTypes = new Set([
  "method_definition",
  "method_signature",
  "public_field_definition",
  "property_signature",
  "abstract_method_signature",
  "function_definition",
  "decorated_definition",
  "function_item",
  "function_signature_item",
  "method_declaration",
  "constructor_declaration",
  "field_declaration",
  "type_item",
  "const_item",
  "associated_type",
]);

const topLevelDeclTypes = new Set([
  "function_declaration",
  "generator_function_declaration",
  "function_definition",
  "decorated_definition",
  "function_item",
  "method_declaration",
  "type_alias_declaration",
  "type_declaration",
  "type_item",
  "const_declaration",
  "var_declaration",
  "const_item",
  "static_item",
  "macro_definition",
  "declaration",
  "type_definition",
  "preproc_def",
  "preproc_function_def",
  "template_declaration",
  "package_clause",
  "package_declaration",
]);

function unwrapNode(node: TSNode): TSNode {
  if (node.type === "export_statement") {
    const decl = node.childForFieldName("declaration");
    if (decl) return decl;
  }
  if (node.type === "decorated_definition") {
    const def = node.childForFieldName("definition");
    if (def) return def;
  }
  if (node.type === "template_declaration") {
    for (let i = 0; i < node.namedChildCount; i++) {
      const child = node.namedChild(i);
      if (child && child.type !== "template_parameter_list") return child;
    }
  }
  return node;
}

function findBody(node: TSNode): TSNode | undefined {
  const byField = node.childForFieldName("body");
  if (byField) return byField;
  for (let i = 0; i < node.namedChildCount; i++) {
    const child = node.namedChild(i);
    if (child && bodyNodeTypes.has(child.type)) return child;
  }
  return undefined;
}

function isInterestingLexicalVar(node: TSNode, source: string): boolean {
  if (node.type !== "lexical_declaration" && node.type !== "variable_declaration") return false;
  // Keep exported declarations, arrow functions, or multi-line constants/objects.
  if (node.parent?.type === "export_statement") return true;
  if (node.endPosition.row > node.startPosition.row) return true;
  const text = source.slice(node.startIndex, Math.min(node.endIndex, node.startIndex + 240));
  return /=>|function\s*\(|new\s+[A-Z]/.test(text);
}

function isTopLevelPythonAssign(node: TSNode): boolean {
  if (node.type !== "expression_statement") return false;
  const first = node.namedChild(0);
  if (!first || first.type !== "assignment") return false;
  const left = first.childForFieldName("left");
  return !!left && /^[A-Z_][A-Z0-9_]*$/.test(left.text);
}

function extractEntries(root: TSNode, source: string, lang: SupportedLanguage): string[] {
  const out: string[] = [];
  let importStart: number | undefined;
  let importEnd: number | undefined;
  let importCount = 0;

  const flushImports = () => {
    if (importCount > 0 && importStart !== undefined && importEnd !== undefined) {
      const range = importStart === importEnd ? `[${importStart}]` : `[${importStart}-${importEnd}]`;
      out.push(`imports ${range} (${importCount})`);
    }
    importStart = undefined;
    importEnd = undefined;
    importCount = 0;
  };

  for (let i = 0; i < root.namedChildCount; i++) {
    const raw = root.namedChild(i);
    if (!raw) continue;
    if (raw.type === "comment" || raw.type === "line_comment" || raw.type === "block_comment") continue;

    if (importNodeTypes.has(raw.type)) {
      const s = raw.startPosition.row + 1;
      const e = endRowOf(raw);
      if (importStart === undefined) importStart = s;
      importEnd = e;
      importCount++;
      continue;
    }
    flushImports();

    const inner = unwrapNode(raw);
    const exportPrefix = raw.type === "export_statement" && !inner.text.startsWith("export ") ? "export " : "";

    if (lang === "go" && raw.type === "type_declaration") {
      for (let j = 0; j < raw.namedChildCount; j++) {
        const spec = raw.namedChild(j);
        if (!spec) continue;
        out.push(`${lineRange(spec)} type ${signatureOf(source, spec, bodyNodeTypes)}`);
        const typeNode = spec.childForFieldName("type");
        if (typeNode && (typeNode.type === "struct_type" || typeNode.type === "interface_type")) {
          const list = typeNode.namedChild(0);
          if (list) {
            for (let k = 0; k < list.namedChildCount; k++) {
              const field = list.namedChild(k);
              if (field && field.type !== "comment") {
                out.push(`  ${lineRange(field)} ${compactText(field.text, 100)}`);
              }
            }
          }
        }
      }
      continue;
    }

    if (containerNodeTypes.has(inner.type)) {
      out.push(`${lineRange(raw)} ${exportPrefix}${signatureOf(source, inner, bodyNodeTypes)}`);
      const body = findBody(inner);
      if (body) {
        for (let j = 0; j < body.namedChildCount; j++) {
          const member = body.namedChild(j);
          if (!member || member.type === "comment" || member.type === "line_comment" || member.type === "block_comment") continue;
          const unwrapped = unwrapNode(member);
          if (memberNodeTypes.has(member.type) || memberNodeTypes.has(unwrapped.type) || containerNodeTypes.has(unwrapped.type)) {
            out.push(`  ${lineRange(member)} ${signatureOf(source, unwrapped, bodyNodeTypes)}`);
          }
        }
      }
      continue;
    }

    if (topLevelDeclTypes.has(inner.type) || isInterestingLexicalVar(inner, source)) {
      // For variable/const declarations, avoid dumping large object/array bodies.
      let sig = signatureOf(source, inner, bodyNodeTypes);
      if (inner.type === "lexical_declaration" || inner.type === "variable_declaration" || inner.type === "const_declaration" || inner.type === "var_declaration") {
        const firstLine = source.slice(inner.startIndex, inner.endIndex).split("\n")[0] ?? "";
        sig = compactText(firstLine.replace(/[{;]\s*$/, ""));
      }
      out.push(`${lineRange(raw)} ${exportPrefix}${sig}`);
      continue;
    }

    if (lang === "python" && isTopLevelPythonAssign(raw)) {
      out.push(`${lineRange(raw)} ${compactText(raw.text.split("\n")[0] ?? "")}`);
      continue;
    }

    if (lang === "bash" && raw.type === "variable_assignment") {
      const name = raw.childForFieldName("name")?.text;
      if (name && /^[A-Z_][A-Z0-9_]*$/.test(name)) {
        out.push(`${lineRange(raw)} ${compactText(raw.text.split("\n")[0] ?? "")}`);
      }
    }
  }
  flushImports();
  return out;
}

function fallbackOutline(path: string, source: string, totalLines: number): string {
  const ext = extname(path).toLowerCase();
  const lines = source.split("\n");
  const out: string[] = [];
  if (ext === ".md" || ext === ".mdx") {
    for (let i = 0; i < lines.length; i++) {
      const m = /^(#{1,4})\s+(.+)$/.exec(lines[i]!);
      if (m) out.push(`[${i + 1}] ${m[1]} ${compactText(m[2]!, 100)}`);
    }
    if (out.length) return `${path} (markdown, ${totalLines} lines)\n${out.slice(0, maxSkeletonLines).join("\n")}`;
  } else if (ext === ".toml") {
    for (let i = 0; i < lines.length; i++) {
      const trimmed = lines[i]!.trim();
      if (/^\[{1,2}[^\]]+\]{1,2}$/.test(trimmed)) out.push(`[${i + 1}] ${compactText(trimmed, 100)}`);
    }
    if (out.length) return `${path} (toml, ${totalLines} lines)\n${out.slice(0, maxSkeletonLines).join("\n")}`;
  } else if (ext === ".json") {
    for (let i = 0; i < lines.length; i++) {
      const m = /^  "([^"]+)"\s*:/.exec(lines[i]!);
      if (m) out.push(`[${i + 1}] "${m[1]}"`);
    }
    if (out.length) return `${path} (json, ${totalLines} lines)\n${out.slice(0, maxSkeletonLines).join("\n")}`;
  }
  return `${path} (unsupported language for AST indexing, ${totalLines} lines — use read)`;
}

export async function indexSource(
  path: string,
  source: string,
  wasm?: WasmAssets,
): Promise<string> {
  const totalLines = source === "" ? 0 : source.split("\n").length;
  const lang = languageForPath(path);
  if (!lang) return fallbackOutline(path, source, totalLines);
  const { mod, language } = await loadLanguage(lang, wasm);
  const parser = new mod.Parser();
  try {
    parser.setLanguage(language);
    const tree = parser.parse(source);
    if (!tree) return `${path} (${lang}, ${totalLines} lines)\n(parse failed — use read)`;
    try {
      const entries = extractEntries(tree.rootNode, source, lang);
      if (!entries.length) return `${path} (${lang}, ${totalLines} lines)\n(no top-level symbols found — use read)`;
      const truncated = entries.length > maxSkeletonLines;
      const shown = truncated ? entries.slice(0, maxSkeletonLines) : entries;
      const suffix = truncated ? `\n... (${entries.length - maxSkeletonLines} more entries omitted)` : "";
      return `${path} (${lang}, ${totalLines} lines)\n${shown.join("\n")}${suffix}`;
    } finally {
      tree.delete();
    }
  } finally {
    parser.delete();
  }
}

function normalizeWorkspacePath(cwd: string, path: string): string {
  const prefix = cwd.endsWith("/") ? cwd : `${cwd}/`;
  let rel = path.startsWith(prefix) ? path.slice(prefix.length) : path;
  while (rel.startsWith("./")) rel = rel.slice(2);
  return rel;
}

export async function indexWorkspaceFile(
  cwd: string,
  path: string,
  wasm?: WasmAssets,
  signal?: AbortSignal,
): Promise<string> {
  const rel = normalizeWorkspacePath(cwd, path);
  const { text } = await readScopedText(cwd, rel, maxIndexFileBytes, signal);
  return indexSource(rel, text, wasm);
}

export function createIndexExtension(wasm?: WasmAssets): Extension {
  const tool = defineTool({
    name: indexToolName,
    description: "Return a compact AST skeleton of a source file (imports, types, classes, function signatures with 1-based [start-end] line ranges) — ~70-90% smaller than read. Call index FIRST on large source files to find the exact line ranges, then call read with offset/limit.",
    parameters: {
      type: "object",
      properties: {
        path: { type: "string", maxLength: 1024, description: "File path (relative to workspace or absolute inside workspace)" },
      },
      required: ["path"],
      additionalProperties: false,
    },
    constrainedSampling: { type: "json_schema", strict: "prefer" },
    replay: "safe",
    async execute(args, api, ctx) {
      try {
        const { path } = args as { path: string };
        const env = api.env;
        if (!(env instanceof LocalEnvironment) || env.requestedCwd !== env.cwd) throw new Error(indexFileError);
        const skeleton = await indexWorkspaceFile(env.cwd, path, wasm, ctx.abortSignal);
        return { output: [{ type: "text", text: skeleton }] };
      } catch {
        ctx.abortSignal?.throwIfAborted();
        return { output: [{ type: "text", text: indexFileError }], isError: true };
      }
    },
  });
  return defineExtension({ name: "hush-index", tools: [tool] });
}
