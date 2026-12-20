import type { AssistantMessage } from "@earendil-works/pi-ai";
import { isContextOverflow } from "@earendil-works/pi-ai/utils/overflow";
import { isRetryableAssistantError } from "@earendil-works/pi-ai/utils/retry";
import { GenerationTask, hook } from "@earendil-works/pi-durable";

const permanentHttpStatus = /(?:^|[^\d])(?:400|401|403|404|405|422)(?!\d)/;
const transientHttpStatus = /(?<![a-z0-9])(?:429|500|502|503|504|520|524|525)(?![a-z0-9])/i;
const permanentPolicyOrAuth = /guardrail_violation|blocked by guardrail|zdr violation|content_filter|content.?policy|safety.?policy|invalid_api_key|authentication_error|permission_error|invalid_request_error|model_not_found/i;
const gatewayWrapper = /provider.?returned.?(?:an.?)?error/gi;

// OpenRouter wraps permanent 4xx upstream rejections (e.g. HTTP 403
// `guardrail_violation` or HTTP 404 `ZDR violation`) inside a generic
// `"Provider returned error"` envelope, which pi-ai's retry classifier treats
// as a transient upstream error. Under `maxRetries: Infinity`, those permanent
// rejections would otherwise retry until the caller aborts or times out.
export function isPermanentProviderError(message: AssistantMessage): boolean {
  if (message.stopReason !== "error" || !message.errorMessage) return false;
  // Never interfere with context-overflow auto-compaction.
  if (isContextOverflow(message)) return false;
  const text = message.errorMessage;
  if (permanentPolicyOrAuth.test(text)) return true;
  if (permanentHttpStatus.test(text) && !transientHttpStatus.test(text)) {
    // Only classify bare 4xx as permanent when the sole reason pi-ai considers
    // it retryable is the generic gateway wrapper ("Provider returned error").
    const unwrapped = text.replace(gatewayWrapper, "provider rejected request");
    return unwrapped !== text && !isRetryableAssistantError({ ...message, errorMessage: unwrapped });
  }
  return false;
}

export function normalizePermanentProviderError(message: AssistantMessage): void {
  if (!isPermanentProviderError(message) || !isRetryableAssistantError(message)) return;
  const text = message.errorMessage!;
  const unwrapped = text.replace(gatewayWrapper, "Provider rejected request");
  if (!isRetryableAssistantError({ ...message, errorMessage: unwrapped })) {
    message.errorMessage = unwrapped;
    return;
  }
  // Fallback when raw error text still accidentally contains a retryable
  // substring despite an explicit permanent policy/auth violation.
  const status = text.match(/(?:^|[^\d])(400|401|403|404|405|422)(?!\d)/)?.[1];
  const detail = text.match(permanentPolicyOrAuth)?.[0] ?? "permanent rejection";
  message.errorMessage = status
    ? `HTTP ${status}: Provider rejected request (${detail})`
    : `Provider rejected request (${detail})`;
}

export function permanentErrorGuard() {
  return hook(GenerationTask, {
    afterResponse: message => {
      normalizePermanentProviderError(message);
    },
  });
}
