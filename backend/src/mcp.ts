import type { Models } from "@earendil-works/pi-ai";
import { declarationsEqual } from "@earendil-works/pi-ai/utils/transcript";
import { AgentDoc, defineTool, type AgentState, type Extension, type Registry } from "@earendil-works/pi-durable";
import { McpClient, McpError, McpHttpError, McpSessionExpiredError, toLlmContent } from "@earendil-works/pi-mcp";
import { object } from "../../server/src/wire.js";
import type { McpServer } from "./mcp-config.js";
import { mcpSelection, registrations, searchName, type McpTool } from "./mcp-tools.js";
import type { ToolPolicy } from "./tool-policy.js";

const catalogMaxAgeMs = 60_000;
const failure = (text: string) => ({ isError: true, output: [{ type: "text" as const, text }] });
const deadline = (ms: number, signal?: AbortSignal) => signal
  ? AbortSignal.any([signal, AbortSignal.timeout(ms)]) : AbortSignal.timeout(ms);

type Connection = {
  close(): Promise<void>;
  discover(refresh: boolean, signal?: AbortSignal): Promise<McpTool[]>;
  tools?: McpTool[];
};

// One backend-owned session per configured server. No I/O until a trusted
// model call asks for that server. Durable stores only selected tool names,
// not the client, the transport configuration or the entire catalog.
export function workspaceMcp(servers: McpServer[], registry: Registry, policy: Pick<ToolPolicy, "protect">) {
  const connections = new Map<string, Connection>();
  const draining = new Set<Connection>();
  const available = new Map<string, McpTool>();
  // onClose unpublishes a client before its transport has finished exiting.
  // Also track connect(), which can close the transport itself on failure.
  const pending = new Set<Promise<unknown>>();
  function track<T>(promise: Promise<T>) {
    pending.add(promise);
    const done = () => pending.delete(promise);
    void promise.then(done, done);
    return promise;
  }
  let closed = false;
  const extension = (): Extension => policy.protect({ name: "hush-mcp", tools: [search, ...available.values()] });

  function open(server: McpServer) {
    const transport = server.transport();
    const client = new McpClient({ name: "hush", version: "1", protocol: server.protocol, requestTimeoutMs: server.timeoutMs });
    let closing: Promise<void> | undefined, listing: Promise<McpTool[]> | undefined;
    let waiting = 0, calls = 0, notifications = 0, refreshAt = 0;
    let last: McpTool[] | undefined;
    const retired = new AbortController();
    const close = () => closing ??= track(client.close());
    const connection: Connection = { close, discover };
    connections.set(server.name, connection);
    const current = () => !closed && connections.get(server.name) === connection;
    client.onClose(() => {
      draining.delete(connection);
      if (current()) {
        connections.delete(server.name);
        publish(undefined);
      }
    });
    client.onNotification("notifications/tools/list_changed", () => {
      if (!current()) return;
      notifications++;
      publish(undefined); // Relist lazily on the next authorized search.
    });
    return connection;

    function publish(tools: McpTool[] | undefined) {
      if (connection.tools === tools) return;
      for (const tool of connection.tools ?? []) available.delete(tool.name);
      connection.tools = tools;
      for (const tool of tools ?? []) available.set(tool.name, tool);
      registry.install(extension());
    }

    // Stop admitting new calls immediately, but don't cancel another thread's
    // dispatched write. A subsequent search can establish a fresh session.
    function retire() {
      if (!current()) return;
      connections.delete(server.name);
      retired.abort();
      publish(undefined);
      if (calls) draining.add(connection);
      else void close().catch(() => {});
    }

    function execute(name: string, registered: string): McpTool["execute"] {
      const run: McpTool["execute"] = async (args, _api, ctx) => {
        if (!current() || available.get(registered)?.execute !== run) return failure("MCP catalog unavailable. Use mcp_search to reload.");
        calls++;
        try {
          const result = await client.callTool(name, args as Record<string, unknown>, { signal: deadline(server.timeoutMs, ctx.abortSignal) });
          const text = toLlmContent(result).map(block => block.type === "text" && typeof block.text === "string"
            ? block.text : "[Non-text MCP content omitted]").join("\n");
          return { output: [{ type: "text", text }], isError: result.isError === true };
        } catch (error) {
          ctx.abortSignal?.throwIfAborted();
          // HTTP request errors and JSON-RPC errors don't break the session.
          // Never include server errors, credentials, stderr or response bodies.
          refreshAt = 0;
          if (error instanceof McpError) return failure("MCP server reported an error. Check the effect before retrying.");
          if (!(error instanceof McpHttpError) || error instanceof McpSessionExpiredError) retire();
          return failure("MCP call failed. Its effect is unknown. Check before retrying; use mcp_search to reconnect.");
        } finally {
          calls--;
          if (!calls && draining.has(connection)) await close().catch(() => {});
        }
      };
      return run;
    }

    async function list() {
      const limit = AbortSignal.timeout(server.timeoutMs);
      limit.addEventListener("abort", retire, { once: true });
      // Bound the aggregate catalog, not just each page of tools/list. A
      // concurrent tools/call result isn't part of a refresh's byte budget.
      let bytes = 0;
      const detach = transport.onMessage(message => {
        if (!("result" in message) || !object(message.result) || !Array.isArray(message.result.tools)) return;
        try {
          bytes += Buffer.byteLength(JSON.stringify(message));
          if (bytes > 4 * 1024 * 1024) retire();
        } catch { retire(); }
      });
      try {
        if (client.connectionState === "idle") await client.connect(transport);
        const before = notifications;
        const tools = await client.listTools({ signal: AbortSignal.any([limit, retired.signal]) });
        if (tools.length > 1024 || !current() || before !== notifications) throw new Error("MCP catalog unavailable");
        // Reuse unchanged executors, and the whole array when identical: a
        // concurrent search may still be committing against this snapshot.
        const previous = last;
        const byName = new Map(previous?.map(t => [t.name, t]));
        const next = registrations(server.name, tools, execute).map(tool => {
          const old = byName.get(tool.name);
          return old && declarationsEqual(old, tool) ? old : tool;
        });
        last = previous && next.length === previous.length && next.every((t, i) => t === previous[i]) ? previous : next;
        refreshAt = Date.now() + catalogMaxAgeMs;
        publish(last);
        return last;
      } catch (error) {
        retire();
        await closing?.catch(() => {});
        throw error;
      } finally {
        detach();
        limit.removeEventListener("abort", retire);
        listing = undefined;
      }
    }

    async function discover(refresh: boolean, signal?: AbortSignal) {
      if (!refresh && !listing && connection.tools && Date.now() < refreshAt) return connection.tools;
      listing ??= track(list());
      // Concurrent threads share initialization or refresh, but each can cancel its wait.
      const cancelled = Promise.withResolvers<never>();
      const abort = () => cancelled.reject(signal?.reason);
      waiting++;
      signal?.addEventListener("abort", abort, { once: true });
      try { return await Promise.race([listing, cancelled.promise]); }
      finally {
        signal?.removeEventListener("abort", abort);
        waiting--;
        // Only an abandoned first connection belongs to its waiters. An
        // established session's bounded refresh can finish without them.
        if (!waiting && signal?.aborted && !last) retire();
      }
    }
  }

  // Durable's addTools control only appends, including across rounds. Rotate
  // just our deferred selection, preserving other filters and tools.
  function select(agent: AgentState, models: Models, page: McpTool[], clear = false) {
    const filter = agent.modelTools;
    if (Array.isArray(filter)) throw new Error("Restricted tool selection");
    const added = filter?.add ?? [];
    const previous = clear ? [] : added.flatMap(name => available.get(name) ?? []);
    const { loaded, keep } = mcpSelection(models, agent.model, search, previous, page);
    agent.modelTools = { ...filter, add: [...added.filter(name => !name.startsWith("mcp__")), ...keep] };
    return loaded;
  }

  const descriptions = servers.map(s => s.description ? `${s.name}: ${s.description}` : s.name).join("; ");
  const search = defineTool({
    name: searchName, callers: ["model"], replay: "unsafe", executionMode: "sequential",
    description: "Find and load up to eight tools from one configured MCP server for the next request. " +
      "Search by task or omit query to browse (offset starts at zero). Set refresh to relist tools. " +
      "Keeps up to 16 tools within the model's size budget." +
      (Buffer.byteLength(JSON.stringify(descriptions)) <= 4096 ? ` Servers: ${descriptions}` : ""),
    parameters: { type: "object", additionalProperties: false, required: ["server"], properties: {
      server: { type: "string", enum: servers.map(s => s.name) }, query: { type: "string", maxLength: 256 },
      offset: { type: "integer", minimum: 0, maximum: 1024 }, refresh: { type: "boolean" },
    } } as const,
    async execute(args, api, ctx) {
      const { server, query, offset = 0, refresh = false } = args as { server: string; query?: string; offset?: number; refresh?: boolean };
      try {
        ctx.abortSignal?.throwIfAborted();
        if (closed) throw new Error("closed");
        const connection = connections.get(server) ?? open(servers.find(s => s.name === server)!);
        const tools = await connection.discover(refresh, ctx.abortSignal);
        const catalog = tools.map(t => ({ name: t.name, description: t.description, inputSchema: t.parameters }));
        // Ranking initializes a word segmenter. Browsing and startup don't need it.
        const matches = query?.trim()
          ? (await import("@earendil-works/pi-codemode/discovery")).searchCatalog({ tools: catalog, namespaces: [] }, query, offset + 8)
          : catalog;
        const page = matches.slice(offset, offset + 8);
        if (!page.length) return { output: [{ type: "text", text: "No matching MCP tools found." }] };
        const loaded = await api.commit(async tx => {
          const agent = await tx.doc(AgentDoc, api.conversationId);
          if (connection.tools !== tools) throw new Error("Catalog changed");
          return select(agent, api.models, page.map(t => available.get(t.name)!));
        }, ctx);
        if (!loaded.length) return failure(`Tool exceeds the model's declaration budget. Try offset ${offset + 1}.`);
        const text = `Loaded ${loaded.length} of ${tools.length} MCP tools: ${loaded.join(", ")}` +
          (loaded.length < page.length ? `. Size limit reached. Continue at offset ${offset + loaded.length}.` : "");
        return { output: [{ type: "text", text }] };
      } catch {
        ctx.abortSignal?.throwIfAborted();
        return failure("MCP discovery failed. Check this server and the backend host's mcp.json.");
      }
    },
  });

  return { extension: extension(), select, async close() {
    closed = true;
    for (const connection of [...connections.values(), ...draining]) void connection.close();
    await Promise.allSettled(pending);
  } };
}
