import { defineExtension, defineTool } from "@earendil-works/pi-durable";
import { planStepID, planStepLimit, planThinkingLevels, type PlanOutcome, type PlanStepDefinition } from "../../server/src/plan.js";
import { WireError } from "../../server/src/wire.js";
import { planDetailLimit, planPromptBytes, planRevisionLimit, reportSteps, savePlan, workspacePlan, workspacePlans, type PlanDraft } from "./plan.js";

const result = (text: string) => ({ output: [{ type: "text" as const, text }] });
const failed = (text: string) => ({ ...result(text), isError: true });
export const readPlanTool = "plan_read", savePlanTool = "plan_save", reportPlanTool = "plan_report";
export const isPlanTool = (name: string) => name === readPlanTool || name === savePlanTool || name === reportPlanTool;
const workspaceUnavailable = "The workspace is not authorized for plans.";
export const planAuthorHint = "Write each plan step prompt as a self-contained outcome with a check. Set delegate (e.g. { read_only: true }, optional delegate.model) for subagent steps. Done steps stay done; add a new ID to redo work. Saving a plan does not authorize implementation: tell the user to open /plan. Report save conflicts instead of overwriting.";

const stepID = { type: "string" } as const;
const text = () => ({ type: "string" } as const);
const saveParameters = { type: "object", additionalProperties: false, required: ["baseRevision", "title", "steps"], properties: {
  planId: { type: "string" },
  baseRevision: { type: "integer", minimum: 0 }, title: text(),
  steps: { type: "array", minItems: 1, items: {
    type: "object", additionalProperties: false, required: ["id", "title", "prompt"], properties: {
      id: stepID, title: text(), prompt: text(),
      requires: { type: "array", items: stepID },
      delegate: { type: "object", additionalProperties: false, properties: {
        read_only: { type: "boolean" }, worktree: { type: "string" },
        pwd: { type: "string" }, thinking: { type: "string", enum: planThinkingLevels },
        model: { type: "string" },
      } },
    },
  } },
} } as const;

const plainText = (s: string, bytes: number) => s.isWellFormed() && !s.includes("\0") && Buffer.byteLength(s) <= bytes;
// Go's strings.TrimSpace, which the clients use, also trims U+0085.
const blank = (s: string) => /^[\s\u0085]*$/u.test(s);
// Clients reject plan and step titles over 160 code points (sdk/plan.go).
const titleLimit = 160;
const titleText = (s: string) => !blank(s) && plainText(s, 4 * titleLimit) && [...s].length <= titleLimit;
// Match a single character or a bare placeholder, not concise instructions that mention one.
const placeholderPrompt = /^(?:.|\.{3}|(?:TODO|TBD)[.:]?)$/iu;

function checkSteps(steps: readonly PlanStepDefinition[]) {
  if (!steps.length || steps.length > planStepLimit) return `A plan must have 1 to ${planStepLimit} steps.`;
  const prior = new Set<string>();
  for (const step of steps) {
    if (!planStepID(step.id) || prior.has(step.id) || step.requires?.some(dep => !prior.has(dep)) ||
        step.requires && new Set(step.requires).size !== step.requires.length)
      return "Step IDs must be unique; prerequisites must appear earlier.";
    if (!titleText(step.title)) return `Step ${step.id} needs a plain-text title of 1 to ${titleLimit} characters.`;
    if (blank(step.prompt) || !plainText(step.prompt, planPromptBytes)) return `Step ${step.id} has invalid text.`;
    if (placeholderPrompt.test(step.prompt.trim()))
      return `Step ${step.id} has a placeholder prompt. Describe the outcome and how to verify it.`;
    const d = step.delegate;
    if (d && (d.worktree !== undefined && (!d.worktree || !plainText(d.worktree, 255) || /[\s\p{Cc}]/u.test(d.worktree)) ||
        d.pwd !== undefined && (!d.pwd || !plainText(d.pwd, 1024)) ||
        d.model !== undefined && (!d.model || !plainText(d.model, 255) || /[\p{Cc}\p{Zl}\p{Zp}]/u.test(d.model)))) {
      return `Step ${step.id} has an invalid delegate worktree, pwd or model.`;
    }
    prior.add(step.id);
  }
}

export function planAuthor(directory: (cwd?: string) => string) {
  const read = defineTool({
    name: readPlanTool, description: "Read a workspace plan by planId (or list plans if omitted). Read-only.",
    parameters: { type: "object", properties: { planId: { type: "string" } }, additionalProperties: false } as const,
    callers: ["model"], replay: "safe", outputLimits: { maxBytes: 512 * 1024 },
    async execute({ planId }, api, ctx) {
      if (!api.env) return failed(workspaceUnavailable);
      try {
        return await api.commit(async tx => result(JSON.stringify(planId === undefined
          ? { plans: (await workspacePlans(tx, api.conversationId, directory)).slice(0, 48) }
          : await workspacePlan(tx, api.conversationId, directory, planId))), ctx);
      } catch (error) {
        if (error instanceof WireError && error.code === "invalid_request") return failed(error.message);
        throw error;
      }
    },
  });
  const save = defineTool({
    name: savePlanTool, description: `Save a plan to /plan (don't ask for special wording, and never write a Markdown plan file instead). New: omit planId, baseRevision 0. Revise: read with ${readPlanTool}, pass planId and revision.`,
    parameters: saveParameters, callers: ["model"], replay: "unsafe",
    async execute(args, api, ctx) {
      if (!api.env) return failed(workspaceUnavailable);
      const draft = args as PlanDraft;
      if (draft.planId !== undefined && (!draft.planId || draft.planId.length > 64)) return failed("Invalid planId.");
      if (draft.baseRevision > planRevisionLimit) return failed("The plan revision limit was reached.");
      const problem = checkSteps(draft.steps) ??
        (titleText(draft.title) ? undefined : `The plan needs a plain-text title of 1 to ${titleLimit} characters.`);
      if (problem) return failed(problem);
      try {
        return await api.commit(async tx => {
          const { planId, revision } = await savePlan(tx, api.conversationId, directory, draft);
          return result(`Saved "${draft.title}" as plan ${planId}, revision ${revision}. Open /plan to review it.`);
        }, ctx);
      } catch (error) {
        if (!(error instanceof WireError)) throw error;
        if (error.code === "invalid_request") return failed(error.message);
        if (error.code === "limit") return failed("The plan revision limit was reached.");
        throw error;
      }
    },
  });
  const report = defineTool({
    name: reportPlanTool, description: "Record selected steps of this thread's active or unfinished plan run as done, or blocked with the reason. " +
      "Leave a step unreported if you did not get to it. Done is final.",
    callers: ["model"], replay: "safe",
    parameters: { type: "object", required: ["steps"], additionalProperties: false, properties: { steps: {
      type: "array", minItems: 1, items: {
        type: "object", required: ["stepId", "status", "detail"], additionalProperties: false, properties: {
          stepId: stepID, status: { type: "string", enum: ["done", "blocked"] }, detail: text(),
        },
      },
    } } } as const,
    async execute({ steps }: { steps: PlanOutcome[] }, api, ctx) {
      if (!steps.length || steps.length > planStepLimit || steps.some(s => !s.detail.trim() || s.detail.length > planDetailLimit))
        return failed(`Report 1 to ${planStepLimit} steps with nonblank details up to ${planDetailLimit} characters.`);
      const problem = await api.commit(tx => reportSteps(tx, api.conversationId, steps), ctx);
      return problem ? failed(problem) : result("Recorded.");
    },
  });
  return defineExtension({ name: "hush-plan-author", tools: [read, save, report] });
}
