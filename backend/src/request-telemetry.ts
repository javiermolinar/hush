import type { AssistantMessage } from "@earendil-works/pi-ai";
import { isContextOverflow } from "@earendil-works/pi-ai/utils/overflow";
import { isRetryableAssistantError } from "@earendil-works/pi-ai/utils/retry";
import {
  CompactionTask,
  GenerationTask,
  hook,
  type ConversationId,
  type Harness,
} from "@earendil-works/pi-durable";
import { isPermanentProviderError } from "./retry-guard.js";
import {
  isTelemetrySpan,
  type HushRequestRole,
  type HushResponseClassification,
} from "./telemetry.js";

export interface AssistantResponseClassification {
  readonly stopReason: AssistantMessage["stopReason"];
  readonly classification: HushResponseClassification;
  readonly retryable: boolean;
  readonly permanentError: boolean;
  readonly permanentNormalized: boolean;
}

/**
 * Classify a terminal provider AssistantMessage BEFORE `permanentErrorGuard()`
 * mutates `errorMessage`. Records whether the message matches Hush's permanent
 * provider error guard and whether it will be normalized to non-retryable.
 */
export function classifyAssistantResponse(message: AssistantMessage): AssistantResponseClassification {
  const stopReason = message.stopReason;
  const hasToolCalls = message.content.some(block => block.type === "toolCall");
  if (stopReason === "toolUse" && hasToolCalls) {
    return {
      stopReason,
      classification: "tool_use",
      retryable: false,
      permanentError: false,
      permanentNormalized: false,
    };
  }
  if (stopReason === "stop" || stopReason === "length" || stopReason === "toolUse") {
    return {
      stopReason,
      classification: "answer",
      retryable: false,
      permanentError: false,
      permanentNormalized: false,
    };
  }
  if (stopReason === "aborted") {
    return {
      stopReason,
      classification: "aborted",
      retryable: false,
      permanentError: false,
      permanentNormalized: false,
    };
  }
  if (stopReason === "deferred") {
    return {
      stopReason,
      classification: "deferred",
      retryable: false,
      permanentError: false,
      permanentNormalized: false,
    };
  }
  // stopReason === "error"
  const overflow = isContextOverflow(message);
  if (overflow) {
    return {
      stopReason,
      classification: "context_overflow",
      retryable: false,
      permanentError: false,
      permanentNormalized: false,
    };
  }
  const permanentError = isPermanentProviderError(message);
  const retryableBefore = isRetryableAssistantError(message);
  if (permanentError) {
    return {
      stopReason,
      classification: "permanent_error",
      retryable: false,
      permanentError: true,
      permanentNormalized: retryableBefore,
    };
  }
  if (retryableBefore) {
    return {
      stopReason,
      classification: "retryable_error",
      retryable: true,
      permanentError: false,
      permanentNormalized: false,
    };
  }
  return {
    stopReason,
    classification: "fatal_error",
    retryable: false,
    permanentError: false,
    permanentNormalized: false,
  };
}

/**
 * Hush GenerationTask telemetry hook (registered immediately before
 * `permanentErrorGuard()`). Annotates Layer 1 `pi.durable.phase` spans with
 * Hush call role (`turn` vs `subagent`), permanent-error normalization, and
 * stop/retry classification without duplicating Layer 1 spans or mutating
 * outgoing payloads or assistant messages.
 */
export function requestTelemetryHook(getHarness?: () => Harness | undefined) {
  const roleCache = new Map<ConversationId, Extract<HushRequestRole, "turn" | "subagent">>();

  async function resolveRole(
    conversationId: ConversationId,
    ctx: Parameters<NonNullable<Parameters<typeof hook<typeof GenerationTask>>[1]["beforeRequest"]>>[2],
  ): Promise<Extract<HushRequestRole, "turn" | "subagent">> {
    const cached = roleCache.get(conversationId);
    if (cached !== undefined) return cached;
    const harness = getHarness?.();
    if (!harness) return "turn";
    try {
      const conv = await harness.commit(tx => tx.conversation(conversationId), ctx);
      const role: Extract<HushRequestRole, "turn" | "subagent"> = conv?.owner ? "subagent" : "turn";
      if (roleCache.size >= 4096) roleCache.clear();
      roleCache.set(conversationId, role);
      return role;
    } catch {
      return "turn";
    }
  }

  return hook(GenerationTask, {
    async beforeRequest(_request, api, ctx) {
      if (!isTelemetrySpan(ctx.telemetry)) return;
      const role = await resolveRole(api.conversationId, ctx);
      ctx.telemetry.setAttributes({
        "hush.request.role": role,
        "conversation.id": api.conversationId,
      });
    },
    beforeProviderRequest(request, _api, ctx) {
      if (!isTelemetrySpan(ctx.telemetry)) return;
      const bytes = Buffer.byteLength(JSON.stringify(request.payload) ?? "", "utf8");
      ctx.telemetry.setAttributes({ "hush.payload.bytes": bytes });
    },
    async afterResponse(message, api, ctx) {
      if (!isTelemetrySpan(ctx.telemetry)) return;
      const role = await resolveRole(api.conversationId, ctx);
      const info = classifyAssistantResponse(message);
      ctx.telemetry.setAttributes({
        "hush.request.role": role,
        "conversation.id": api.conversationId,
        "hush.response.stop_reason": info.stopReason,
        "hush.response.classification": info.classification,
        "hush.response.retryable": info.retryable,
        "hush.response.permanent_error": info.permanentError,
        "hush.response.permanent_normalized": info.permanentNormalized,
      });
      ctx.telemetry.addEvent("hush.request.classified", {
        "hush.request.role": role,
        stop_reason: info.stopReason,
        classification: info.classification,
        retryable: info.retryable,
        permanent_error: info.permanentError,
        permanent_normalized: info.permanentNormalized,
      });
    },
  });
}

/**
 * Hush CompactionTask telemetry hook. Tags `pi.compaction` phases with
 * `hush.request.role = "compaction"`, compaction trigger reason
 * (`manual`, `threshold`, `overflow`), and replaced entry count without
 * altering compaction behavior.
 */
export function compactionTelemetryHook() {
  return hook(CompactionTask, {
    beforeCompact(compaction, api, ctx) {
      if (!isTelemetrySpan(ctx.telemetry)) return;
      const reason = compaction.reason;
      const replacedEntries = compaction.entries.length;
      ctx.telemetry.setAttributes({
        "hush.request.role": "compaction",
        "conversation.id": api.conversationId,
        "hush.compaction.reason": reason,
        "hush.compaction.replaced_entries": replacedEntries,
      });
      ctx.telemetry.addEvent("hush.compaction.before", {
        reason,
        replaced_entries: replacedEntries,
      });
    },
  });
}
