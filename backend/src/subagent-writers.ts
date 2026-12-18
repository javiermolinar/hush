import type { ConversationId, TaskId, Tx } from "@earendil-works/pi-durable";
import { withinDirectory } from "./execution-workspace.js";
import { isMcpTool } from "./mcp-tools.js";

export const subagentWorkerKind = "hush.subagent";
// The parent's tools that can change its checkout.
export const isParentWriter = (name: string) => name === "bash" || name === "edit" || name === "write" || isMcpTool(name);

// Two checkouts conflict when one contains the other: a worker in a granted
// subdirectory and one at the repository root edit the same files.
export const overlapping = (a: string, b: string) => withinDirectory(a, b) || withinDirectory(b, a);

type Pin = { read_only?: unknown; workspace?: { root?: unknown } };

// The live writable worker of this thread whose checkout overlaps `root`, if
// any. A run merges or aborts its workers before it ends and starts at most
// five, so only the newest few can be live, even while a stopped run's
// workers drain.
export async function liveWriter(tx: Tx, owner: ConversationId, root: string): Promise<TaskId | undefined> {
  const { items } = await tx.scanTasks({ conversationId: owner, kind: subagentWorkerKind, order: "descending" }, 16);
  for (const task of items) {
    const pin = task.input as Pin | undefined;
    if (task.state.status !== "terminal" && pin?.read_only === false && typeof pin.workspace?.root === "string" &&
        overlapping(root, pin.workspace.root)) return task.id;
  }
}

export const writerBusy = (worker: TaskId) => `Subagent ${worker} is writing in this checkout. ` +
  "End your turn to wait for it, or give writable subagents their own worktree.";
