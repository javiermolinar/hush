import type { Context } from "@earendil-works/chord/context";
import { LiveDoc, ToolTask, type ConversationId, type TaskId, type ToolExecutionApi, type Tx } from "@earendil-works/pi-durable";
import { environmentInputKind } from "../../server/src/client-environment.js";
import { storedPaneAdmission, type PaneReply, type PaneRequest, type PaneRoute, type PaneRoutes } from "../../server/src/pane-control.js";

type Caller = { generation: TaskId } | { tool: TaskId; name: string };

export class PaneRouting {
  constructor(readonly routes: PaneRoutes) {}

  async #forRun(tx: Tx, owner: ConversationId, caller: Caller) {
    const { run, tools } = await tx.doc(LiveDoc, owner);
    if (!run || run.inputs.length === 0 || run.inputs.length > 64 || run.afterRun) return;
    const conversation = await tx.conversation(owner);
    if (!conversation || conversation.owner) return;
    if ("generation" in caller) {
      if (caller.generation !== run.taskId) return;
    } else {
      const tool = await tx.task(caller.tool);
      if (!tool || tool.kind !== ToolTask.definition.name || tool.conversationId !== owner || tool.owner !== run.taskId ||
          tool.abortRequested || tool.state.status === "terminal" ||
          !tools?.some(t => t.taskId === caller.tool && t.name === caller.name && !t.unoffered && t.status !== "done")) return;
    }
    const generation = await tx.task(run.taskId);
    if (!generation || generation.abortRequested || generation.state.status === "terminal") return;
    let route: PaneRoute | undefined, until = Infinity, launchInput: string | undefined;
    for (const id of run.inputs) {
      const input = await tx.submission(id);
      if (input?.type !== "input" || input.status !== "placed" || input.conversationId !== owner) return;
      const entry = await tx.entry(input.entry);
      if (entry?.kind !== environmentInputKind || entry.conversationId !== owner) return;
      const admission = storedPaneAdmission(entry.data);
      if (!admission) return;
      const next = this.routes.get(admission);
      if (!next || (route && next !== route)) return;
      route = next;
      until = Math.min(until, admission.until);
      // The latest placed input owns the one-open budget. It does not carry
      // forward to an inputless continuation or a different client.
      launchInput = String(id);
    }
    if (route?.live && until > Date.now()) return { route, until, launchInput };
  }

  forGeneration(tx: Tx, owner: ConversationId, generation: TaskId) {
    return this.#forRun(tx, owner, { generation });
  }

  // The caller must have already applied the tool/workspace policy and
  // resolved any authoritative local cwd. Verify the active run again here.
  // `caller` names the dispatching tool when it is not the pane tool itself.
  async dispatch(request: PaneRequest, api: ToolExecutionApi, ctx: Context, permitted?: (tx: Tx) => Promise<boolean>,
      caller?: string): Promise<PaneReply> {
    return await this.dispatchRouted(request, api, ctx, permitted, caller) ?? { outcome: "rejected" };
  }

  // Undefined when the turn has no live route or is not permitted, so a
  // caller can tell "nothing to ask" from a client that declined.
  async dispatchRouted(request: PaneRequest, api: ToolExecutionApi, ctx: Context, permitted?: (tx: Tx) => Promise<boolean>,
      caller?: string): Promise<PaneReply | undefined> {
    const name = caller ?? (request.op === "thread_open" ? request.op : `pane_${request.op}`);
    const current = await api.commit(async tx => {
      if (permitted && !await permitted(tx)) return;
      return this.#forRun(tx, api.conversationId, { tool: api.taskId, name });
    }, ctx);
    return current?.route.dispatch(String(api.taskId), current.until, request, ctx.abortSignal, current.launchInput);
  }
}
