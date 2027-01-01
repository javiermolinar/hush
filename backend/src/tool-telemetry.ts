import type { Context } from "@earendil-works/chord/context";
import {
  hook,
  ToolTask,
  type HookApi,
  type ToolDiagnostic,
  type ToolHookCall,
} from "@earendil-works/pi-durable";
import {
  HUSH_TOOL_DIAGNOSTIC_CODES,
  isTelemetrySpan,
  type HushToolDiagnosticCode,
} from "./telemetry.js";

const diagnosticCodeSet = new Set<string>(HUSH_TOOL_DIAGNOSTIC_CODES);

/**
 * Extract bounded Harness diagnostic categories from `result.diagnostics[].code`
 * without inspecting free-form diagnostic messages.
 */
export function extractHarnessDiagnosticCodes(
  diagnostics: readonly ToolDiagnostic[] | undefined,
): HushToolDiagnosticCode[] {
  if (!diagnostics?.length) return [];
  const seen = new Set<HushToolDiagnosticCode>();
  const out: HushToolDiagnosticCode[] = [];
  for (const diagnostic of diagnostics) {
    const code = diagnostic.code;
    if (code !== undefined && diagnosticCodeSet.has(code)) {
      const typed = code as HushToolDiagnosticCode;
      if (!seen.has(typed)) {
        seen.add(typed);
        out.push(typed);
      }
    }
  }
  return out;
}

async function requestsConstrainedSampling(
  call: ToolHookCall,
  api: HookApi,
  ctx: Context,
): Promise<boolean> {
  const agent = await api.agent(ctx).catch(() => undefined);
  if (!agent) return false;
  const tool = call.parent !== undefined
    ? agent.callable.find(item => item.name === call.name)
    : (agent.tools.find(item => item.name === call.name)
      ?? agent.deferred.find(item => item.name === call.name));
  return tool?.constrainedSampling !== undefined;
}

/**
 * Hush ToolTask telemetry hook (`beforeTool` / `afterTool`).
 * Annotates Layer 1 `pi.durable.phase` spans for `pi.tool` with:
 * - model-visible vs. nested Codemode distinction via `call.parent`
 * - `constrainedSampling` requested flag
 * - bounded Harness diagnostic categories from `result.diagnostics[].code`
 * Never logs arguments, outputs, paths, or free-form errors, and never alters
 * tool arguments, results, schemas, or control flow.
 */
export function toolTelemetryHook() {
  return hook(ToolTask, {
    async beforeTool(call, api, ctx) {
      if (!isTelemetrySpan(ctx.telemetry)) return;
      const nested = call.parent !== undefined;
      const constrainedSampling = await requestsConstrainedSampling(call, api, ctx);
      ctx.telemetry.setAttributes({
        "conversation.id": api.conversationId,
        "hush.tool.nested": nested,
        "hush.tool.model_visible": !nested,
        "hush.tool.constrained_sampling": constrainedSampling,
        ...(call.parent !== undefined
          ? {
            "hush.tool.parent_task_id": call.parent.taskId,
            "hush.tool.parent_call_id": call.parent.callId,
          }
          : {}),
      });
    },
    async afterTool(call, result, api, ctx) {
      if (!isTelemetrySpan(ctx.telemetry)) return;
      const nested = call.parent !== undefined;
      const constrainedSampling = await requestsConstrainedSampling(call, api, ctx);
      const diagnosticCodes = extractHarnessDiagnosticCodes(result.diagnostics);
      const isError = result.isError === true;
      ctx.telemetry.setAttributes({
        "conversation.id": api.conversationId,
        "hush.tool.nested": nested,
        "hush.tool.model_visible": !nested,
        "hush.tool.constrained_sampling": constrainedSampling,
        "hush.tool.is_error": isError,
        ...(call.parent !== undefined
          ? {
            "hush.tool.parent_task_id": call.parent.taskId,
            "hush.tool.parent_call_id": call.parent.callId,
          }
          : {}),
        ...(diagnosticCodes.length > 0
          ? {
            "hush.tool.diagnostic_code": diagnosticCodes[0]!,
            "hush.tool.diagnostic_codes": diagnosticCodes,
          }
          : {}),
      });
      ctx.telemetry.addEvent("hush.tool.settled", {
        tool: diagnosticCodes.includes("tool_unavailable") ? "<unknown>" : call.name,
        nested,
        model_visible: !nested,
        is_error: isError,
        constrained_sampling: constrainedSampling,
        ...(diagnosticCodes.length > 0 ? { diagnostic_code: diagnosticCodes[0]! } : {}),
      });
    },
  });
}
