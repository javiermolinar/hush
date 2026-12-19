import type { Message, Tool } from "@earendil-works/pi-ai";
import { getCurrentTools } from "@earendil-works/pi-ai/utils/transcript";
import { AgentDoc, GenerationTask, hook, type Harness } from "@earendil-works/pi-durable";
import { threadViewPlacements, type PaneCapabilities } from "../../server/src/pane-control.js";
import { subagentToolName } from "../../server/src/subagents.js";
import { isPaneTool, paneToolParameters } from "./pane-contract.js";
import { paneOnlyTurn } from "./pane-intent.js";
import { isMcpTool, mcpFingerprint, mcpOfferMemo, mcpSelection, searchName } from "./mcp-tools.js";
import { modelSearchName } from "./model-search.js";
import type { PaneRouting } from "./pane-routing.js";
import { planAuthorHint, readPlanTool, reportPlanTool, savePlanTool } from "./plan-author.js";
import { canReportPlan, hasThreadPlanRuns } from "./plan.js";
import { canOfferSubagent, subagentHint } from "./subagents.js";
import { canOfferThreadStart, threadMoveHint, threadStartName } from "./thread-start.js";
import { canOfferThreadRead, threadReadName } from "./thread-read.js";
import { allowsTool, type ToolPolicy } from "./tool-policy.js";
import { loadSkillHint, loadSkillName } from "./workspace-skills.js";

const scopedTool = (name: string) => name === modelSearchName || isMcpTool(name);

// This filters the provider request only. Execution rechecks task, grant,
// admission and route authority, including on wake and recovery.
export function modelToolOffer(harness: () => Harness, policy: Pick<ToolPolicy, "prepare" | "confirmWorkspace">, routing?: PaneRouting) {
  return hook(GenerationTask, { async beforeRequest({ messages }, api, ctx) {
    const index = messages.findLastIndex(m => m.role === "system"), system = messages[index];
    if (system?.role !== "system") return;
    const skillSection = messages.findLast(m => m.role === "system" && m.sections?.skills !== undefined);
    const catalog = skillSection?.role === "system" ? skillSection.sections?.skills : undefined;
    const tools = getCurrentTools(messages);
    if (!tools.length) return { messages: filterHistory(messages, false, new Set()) };
    const owner = api.conversationId, generation = api.taskId;
    const profile = await policy.prepare(owner, generation, ctx);
    const offered = new Set(tools.filter(t => allowsTool(profile, t.name, false)).map(t => t.name));
    const mcp = tools.filter(t => isMcpTool(t.name) && offered.has(t.name));
    const hasPanes = tools.some(t => isPaneTool(t.name));
    const hasPlanRuns = profile.kind === "default" && offered.has(reportPlanTool) && await hasThreadPlanRuns(harness(), owner, ctx);
    const turn = profile.kind === "default" ? await harness().commit(async tx => {
      // A pane-only input (including an inputless Continue) denies backend
      // tools even when there are no pane declarations or no live route.
      const paneOnly = await paneOnlyTurn(tx, owner);
      const model = mcp.length ? (await tx.doc(AgentDoc, owner)).model : undefined;
      return {
        paneOnly,
        model: model && { ...model },
        planReport: !paneOnly && hasPlanRuns && await canReportPlan(tx, owner),
        threadStart: !paneOnly && offered.has(threadStartName) && await canOfferThreadStart(tx, owner, generation),
        threadRead: !paneOnly && offered.has(threadReadName) && await canOfferThreadRead(tx, owner, generation),
        subagent: !paneOnly && offered.has(subagentToolName) && await canOfferSubagent(tx, owner, generation),
        binding: hasPanes && profile.workspace !== null ? await routing?.forGeneration(tx, owner, generation) : undefined,
      };
    }, ctx) : undefined;
    if (!turn?.planReport) offered.delete(reportPlanTool);
    if (!turn?.threadStart) offered.delete(threadStartName);
    if (!turn?.threadRead) offered.delete(threadReadName);
    if (!turn?.subagent) {
      offered.delete(subagentToolName);
      offered.delete(modelSearchName);
    }
    // The env built during prompt rendering can use a newer grant than the
    // active turn's pin. Don't advertise a loader that execution would deny.
    const confirmed = (mcp.length > 0 || !!catalog && offered.has(loadSkillName)) && !turn?.paneOnly &&
      profile.kind === "default" && profile.workspace !== null && await policy.confirmWorkspace(profile.workspace, ctx);
    // A resumed request, refreshed schema or model switch can invalidate the
    // budget used at discovery. Limit the actual declarations in the transcript.
    if (mcp.length) {
      const selection = confirmed && mcpSelection(api.models, turn?.model, mcp.find(t => t.name === searchName),
        mcp.filter(t => t.name !== searchName));
      const declarations = mcp.filter(t => selection && (t.name === searchName ? selection.loader : selection.keep.includes(t.name)));
      const hashes = Object.fromEntries(declarations.map(t => [t.name, mcpFingerprint(t)]));
      // A retry of this generation keeps its first durable offer. Never
      // advertise a changed declaration that execution would refuse.
      const pinned = declarations.length ? await api.memo(mcpOfferMemo, hashes, ctx) : {};
      for (const { name } of mcp) {
        if (!hashes[name] || pinned[name] !== hashes[name]) offered.delete(name);
      }
    }
    const offerSkills = confirmed && !!catalog && offered.has(loadSkillName);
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
      ...(offered.has(subagentToolName) && { hushSubagents: subagentHint + (offered.has(modelSearchName)
        ? " For a fresh review or other delegated task on a named model, first call model_search, scoped to any requested provider. " +
          "Pass the best unambiguous available match's {provider, modelId} as subagent.model_ref, and set thinking to the requested supported level " +
          "or choose a supported level when unspecified. Refine the lookup or ask if the match is ambiguous, including when unchecked or truncated " +
          "results could affect the choice. If the requested model or level is unavailable, do not silently substitute."
        : "") }),
      ...(!offered.size && profile.kind === "disabled" && { hushToolPolicy: "This turn has no tool authority. Do not take further actions." }),
    };
    const request = messages.with(index, { ...system, sections,
      toolsAdded: [...system.toolsAdded?.filter(t => !removed.has(t.name)) ?? [], ...live],
      // Remove by name from the full active set, not just this system entry.
      toolsRemoved: [...system.toolsRemoved ?? [], ...Array.from(removed, name => ({ name }))],
    });
    const activeScoped = new Set(tools.filter(t => scopedTool(t.name) && offered.has(t.name)));
    return { messages: filterHistory(request, offerSkills, activeScoped) };
  } });
}

// Positional providers keep earlier declarations even after a removal. Keep
// only the current, authorized scoped declarations (getCurrentTools returns
// the original objects), without rewriting the durable transcript.
function filterHistory(messages: readonly Message[], offerSkills: boolean, activeScoped: Set<Tool>) {
  return messages.map(message => {
    if (message.role !== "system") return message;
    if (!offerSkills && message.sections?.skills !== undefined) {
      const { skills: _, ...sections } = message.sections;
      message = { ...message, sections };
    }
    if (!message.toolsAdded?.some(t => scopedTool(t.name)) && !message.toolsRemoved?.some(t => scopedTool(t.name))) return message;
    return { ...message,
      toolsAdded: message.toolsAdded?.filter(t => !scopedTool(t.name) || activeScoped.has(t)),
      toolsRemoved: message.toolsRemoved?.filter(t => !scopedTool(t.name)),
    };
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
