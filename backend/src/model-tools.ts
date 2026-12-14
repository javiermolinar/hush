import type { Message, Tool } from "@earendil-works/pi-ai";
import { getCurrentTools } from "@earendil-works/pi-ai/utils/transcript";
import { GenerationTask, hook, type Harness } from "@earendil-works/pi-durable";
import { threadViewPlacements, type PaneCapabilities } from "../../server/src/pane-control.js";
import { subagentToolName } from "../../server/src/subagents.js";
import { isPaneTool, paneToolParameters } from "./pane-contract.js";
import { paneOnlyTurn } from "./pane-intent.js";
import type { PaneRouting } from "./pane-routing.js";
import { planAuthorHint, readPlanTool, reportPlanTool, savePlanTool } from "./plan-author.js";
import { inPlanRun } from "./plan.js";
import { canOfferSubagent, subagentHint } from "./subagents.js";
import { canOfferThreadStart, threadMoveHint, threadStartName } from "./thread-start.js";
import { canOfferThreadRead, threadReadName } from "./thread-read.js";
import { allowsTool, type ToolPolicy } from "./tool-policy.js";
import { loadSkillHint, loadSkillName } from "./workspace-skills.js";

// This filters the provider request only. Execution rechecks task, grant,
// admission and route authority, including on wake and recovery.
export function modelToolOffer(harness: () => Harness, policy: Pick<ToolPolicy, "prepare" | "confirmWorkspace">, routing?: PaneRouting) {
  return hook(GenerationTask, { async beforeRequest({ messages }, api, ctx) {
    const index = messages.findLastIndex(m => m.role === "system"), system = messages[index];
    if (system?.role !== "system") return;
    const skillSection = messages.findLast(m => m.role === "system" && m.sections?.skills !== undefined);
    const catalog = skillSection?.role === "system" ? skillSection.sections?.skills : undefined;
    const tools = getCurrentTools(messages);
    if (!tools.length) return skillSection ? { messages: withoutSkillCatalog(messages) } : undefined;
    const owner = api.conversationId, generation = api.taskId;
    const profile = await policy.prepare(owner, generation, ctx);
    const offered = new Set(tools.filter(t => allowsTool(profile, t.name, false)).map(t => t.name));
    const hasPanes = tools.some(t => isPaneTool(t.name));
    const turn = profile.kind === "default" ? await harness().commit(async tx => {
      // A pane-only input (including an inputless Continue) denies backend
      // tools even when there are no pane declarations or no live route.
      const paneOnly = await paneOnlyTurn(tx, owner);
      return {
        paneOnly,
        planReport: !paneOnly && offered.has(reportPlanTool) && await inPlanRun(tx, owner),
        threadStart: !paneOnly && offered.has(threadStartName) && await canOfferThreadStart(tx, owner, generation),
        threadRead: !paneOnly && offered.has(threadReadName) && await canOfferThreadRead(tx, owner, generation),
        subagent: !paneOnly && offered.has(subagentToolName) && await canOfferSubagent(tx, owner, generation),
        binding: hasPanes && profile.workspace !== null ? await routing?.forGeneration(tx, owner, generation) : undefined,
      };
    }, ctx) : undefined;
    if (!turn?.planReport) offered.delete(reportPlanTool);
    if (!turn?.threadStart) offered.delete(threadStartName);
    if (!turn?.threadRead) offered.delete(threadReadName);
    if (!turn?.subagent) offered.delete(subagentToolName);
    // The env built during prompt rendering can use a newer grant than the
    // active turn's pin. Don't advertise a loader that execution would deny.
    const offerSkills = !!catalog && offered.has(loadSkillName) && !turn?.paneOnly &&
      profile.kind === "default" && profile.workspace !== null && await policy.confirmWorkspace(profile.workspace, ctx);
    if (!offerSkills) offered.delete(loadSkillName);

    const current = turn?.binding;
    const caps = current?.route.live && current.until > Date.now() ? current.route.capabilities : undefined;
    const parameters = caps && paneToolParameters(caps);
    const open = parameters && current?.route.canLaunch(current.launchInput);
    const removed = new Set<string>();
    const panes: Tool[] = [];
    for (const tool of tools) {
      const { name } = tool;
      if (isPaneTool(name)) {
        // Replace superset declarations with the live client's exact schemas.
        removed.add(name);
        const schema = offered.has(name) && (name !== "pane_open" && name !== "thread_open" || open) && parameters?.[name];
        if (schema) panes.push({ ...tool, parameters: schema });
        else offered.delete(name);
      } else if (turn?.paneOnly || !offered.has(name)) {
        removed.add(name);
        offered.delete(name);
      }
    }
    const live = caps ? panes.map(tool => ({ ...tool, description: paneDescription(tool, caps, offered) })) : panes;
    const sections = { ...system.sections,
      ...(offerSkills && { hushSkillUse: loadSkillHint }),
      ...(offered.has(savePlanTool) && offered.has(readPlanTool) && { hushPlan: planAuthorHint }),
      ...(hasPanes || turn?.paneOnly ? { hushPaneControl: paneHint(live.length > 0) } : {}),
      ...(offered.has(threadStartName) && { hushThreadStart: threadMoveHint + (offered.has("thread_open")
        ? " If the user asks to start work in a fresh thread and open it without moving this conversation, first call thread_start, then pass the returned threadId to thread_open." : "") }),
      ...(offered.has(subagentToolName) && { hushSubagents: subagentHint }),
      ...(!offered.size && profile.kind === "disabled" && { hushToolPolicy: "This turn has no tool authority. Do not take further actions." }),
    };
    const request = messages.with(index, { ...system, sections,
      toolsAdded: [...system.toolsAdded?.filter(t => !removed.has(t.name)) ?? [], ...live],
      // Remove by name from the full active set, not just this system entry.
      toolsRemoved: [...system.toolsRemoved ?? [], ...Array.from(removed, name => ({ name }))],
    });
    return { messages: !offerSkills && skillSection ? withoutSkillCatalog(request) : request };
  } });
}

function withoutSkillCatalog(messages: readonly Message[]) {
  // Some providers receive positional system messages rather than just the
  // replayed prompt. A final null doesn't hide the earlier catalog from them.
  return messages.map(message => {
    if (message.role !== "system" || message.sections?.skills === undefined) return message;
    const { skills: _, ...sections } = message.sections;
    return { ...message, sections };
  });
}

// Tool choice lives in the declarations; this section keeps only the rule
// that spans the backend shell and the pane tools.
function paneHint(available: boolean) {
  return "Never substitute the backend shell for a user request to open a pane or run something in one." +
    (available ? "" : " Pane control is unavailable for this turn.");
}

// The live route decides where pane_open and thread_open end and their
// neighbours begin, so that guidance rides on the declaration.
function paneDescription({ name, description }: Tool, caps: Readonly<PaneCapabilities>, offered: ReadonlySet<string>) {
  if (name === "pane_open") {
    if (!caps.views) return description + " This client opens command panes only; do not invent a command to open an idle pane.";
    const others = [offered.has(threadStartName) && "thread_start to start work with a prompt",
      offered.has("thread_open") && "thread_open to show an existing thread"].filter(Boolean);
    return description + ' Launch mode terminal opens an idle shell, including for "open a new side pane" without a command; mode hush opens a blank Hush thread only.' +
      (others.length ? ` Use ${others.join(" and ")}.` : "");
  }
  if (name === "thread_open" && !threadViewPlacements(caps).includes("split")) return description + " On this client a side split is unavailable.";
  return description;
}
