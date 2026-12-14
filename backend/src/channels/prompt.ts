import { AgentDoc, GenerationTask, hook, type Harness } from "@earendil-works/pi-durable";
import { ThreadPresentationDoc, threadLabel } from "../thread-presentation.js";
import { ChannelLinkDoc } from "./state.js";
import type { ChannelThreadLink } from "./types.js";

function renderChannelPrompt(link: ChannelThreadLink, managedBranch?: string): string {
  const safeName = link.channelName ? threadLabel(link.channelName, 80).replace(/["`]/g, "") : "";
  const where = link.platform === "slack"
    ? (safeName ? `Slack thread in #${safeName}` : "a Slack thread")
    : link.threadId === "dm"
      ? (safeName ? `Telegram DM (${safeName})` : "a Telegram DM")
      : (safeName ? `Telegram topic "${safeName}"` : "a Telegram chat");
  const checkoutLine = managedBranch
    ? `Checkout: isolated managed worktree (${threadLabel(managedBranch, 80).replace(/["`]/g, "")}).`
    : 'Checkout: shared workspace directory. If you need isolated edits or detect concurrent work in this repository, warn the user or use thread_start({ worktree: "new", ... }) (or suggest !wt) to isolate changes in a managed worktree.';
  return [
    "## Channel",
    `This thread is linked to ${where}.`,
    "Only your final standing answer is posted there (not intermediate reasoning or raw tool output), so make the final answer complete on its own and concise.",
    "Avoid terminal-only formatting assumptions; keep code blocks short and readable.",
    checkoutLine,
  ].join("\n");
}

// Attach to the existing `hush-standalone-prompt` extension (`withWorkspaceChanges`)
// so persisted threads keep their extension selection and prompt caching stays
// stable across both TUI and channel turns on the same bound thread.
export function channelPrompt(getHarness: () => Harness | undefined) {
  return hook(GenerationTask, {
    async beforeRequest({ messages }, api, ctx) {
      let link: ChannelThreadLink | undefined;
      let managedBranch: string | undefined;
      try {
        const harness = getHarness();
        if (harness) {
          const [linkDoc, pres, agent] = await Promise.all([
            harness.snapshot(ChannelLinkDoc, api.conversationId, ctx),
            harness.snapshot(ThreadPresentationDoc, api.conversationId, ctx),
            harness.snapshot(AgentDoc, api.conversationId, ctx),
          ]);
          link = linkDoc?.binding;
          if (link && pres?.checkout?.ready && pres.checkout.cwd === agent?.cwd && pres.checkout.branch) {
            managedBranch = pres.checkout.branch;
          }
        }
      } catch (error) {
        if (ctx.abortSignal?.aborted) throw error;
      }
      if (!link) return;
      const section = { hushChannel: renderChannelPrompt(link, managedBranch) };
      const lastSystem = messages.findLastIndex(message => message.role === "system");
      const existing = messages[lastSystem];
      if (existing?.role !== "system") {
        return { messages: [{ role: "system", content: "", timestamp: api.now(), sections: section }, ...messages] };
      }
      return { messages: messages.with(lastSystem, { ...existing, sections: { ...existing.sections, ...section } }) };
    },
  });
}
