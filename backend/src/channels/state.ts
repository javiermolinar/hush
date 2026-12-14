import { defineDoc, defineDocFamily, type ConversationId, type Tx } from "@earendil-works/pi-durable";
import type { ChannelPlatform, ChannelThreadLink, PendingReply, ThreadBinding, WorkspaceBinding } from "./types.js";

const MAX_SETTLED_LEDGER = 256;
const MAX_INDEX_KEYS = 4096;

export type ChannelLinkState = {
  binding?: ChannelThreadLink;
  settledAnswers?: number[];
  settledFailures?: number[];
  lastMirroredEntryId?: number;
  mirrorFloorEntryId?: number;
  mirrorFloorSubmissionId?: number;
};

// Conversation-scoped channel binding and settlement ledger.
// `fork: "initial"` guarantees forks, checkpoint rewinds, and
// `thread_start({ history: true })` never inherit a parent's chat thread.
export const ChannelLinkDoc = defineDoc<ChannelLinkState>({
  kind: "hush.channel.link",
  version: 1,
  scope: "conversation",
  history: "latest",
  fork: "initial",
  initial: () => ({}),
  checkpointWhen: () => true,
});

export const WorkspaceBindingDoc = defineDocFamily<{ binding?: WorkspaceBinding }, null>({
  kind: "hush.channel.workspace",
  version: 1,
  family: true,
  scope: "session",
  initial: () => ({}),
  checkpointWhen: () => true,
});

export const ContainerWorkspaceDoc = defineDocFamily<{
  workspaceId?: string;
  workspaceName?: string;
  defaultCwd?: string;
  channelName?: string;
  archived?: boolean;
}, null>({
  kind: "hush.channel.container",
  version: 1,
  family: true,
  scope: "session",
  initial: () => ({}),
  checkpointWhen: () => true,
});

export const ThreadBindingDoc = defineDocFamily<{ binding?: ThreadBinding }, null>({
  kind: "hush.channel.thread",
  version: 1,
  family: true,
  scope: "session",
  initial: () => ({}),
  checkpointWhen: () => true,
});

export const PendingReplyDoc = defineDocFamily<{ pending?: PendingReply }, null>({
  kind: "hush.channel.pending",
  version: 1,
  family: true,
  scope: "session",
  initial: () => ({}),
  checkpointWhen: () => true,
});

// Session-scoped adapter cursor storage (e.g. Telegram getUpdates offset).
export const ChannelCursorDoc = defineDocFamily<{ offset?: number }, null>({
  kind: "hush.channel.cursor",
  version: 1,
  family: true,
  scope: "session",
  initial: () => ({}),
  checkpointWhen: () => true,
});

export async function recordChannelCursor(tx: Tx, key: string, offset: number): Promise<void> {
  const doc = await tx.doc(ChannelCursorDoc, key, null);
  if ((doc.offset ?? 0) < offset) {
    doc.offset = offset;
  }
}

// Bounded key index so startup reconciliation can enumerate pending replies,
// registered workspaces, and bound threads without giant singleton docs.
export const ChannelIndexDoc = defineDoc<{
  pendingKeys: string[];
  workspaceKeys: string[];
  boundThreadIds?: number[];
}>({
  kind: "hush.channel.index",
  version: 1,
  scope: "session",
  initial: () => ({ pendingKeys: [], workspaceKeys: [], boundThreadIds: [] }),
  checkpointWhen: () => true,
});

export const workspaceDocKey = (platform: ChannelPlatform, workspaceId: string) =>
  `${platform}:${workspaceId}`;

export const containerDocKey = (platform: ChannelPlatform, containerId: string) =>
  `${platform}:${containerId}`;

export const threadDocKey = (platform: ChannelPlatform, containerId: string, threadId: string) =>
  `${platform}:${containerId}:${threadId}`;

export const pendingDocKey = (hushThreadId: number, submissionId: number) =>
  `${hushThreadId}:${submissionId}`;

function appendBounded(list: number[] | undefined, value: number): number[] {
  const next = list ? [...list, value] : [value];
  return next.length > MAX_SETTLED_LEDGER ? next.slice(next.length - MAX_SETTLED_LEDGER) : next;
}

export async function recordWorkspaceBinding(tx: Tx, binding: WorkspaceBinding): Promise<void> {
  const wsKey = workspaceDocKey(binding.platform, binding.workspaceId);
  const wsDoc = await tx.doc(WorkspaceBindingDoc, wsKey, null);
  const previousContainerId = wsDoc.binding?.containerId;
  if (previousContainerId && previousContainerId !== binding.containerId) {
    const prevDoc = await tx.doc(ContainerWorkspaceDoc, containerDocKey(binding.platform, previousContainerId), null);
    delete prevDoc.workspaceId;
    delete prevDoc.workspaceName;
    delete prevDoc.defaultCwd;
    delete prevDoc.channelName;
    prevDoc.archived = true;
  }
  wsDoc.binding = binding;

  const ctDoc = await tx.doc(ContainerWorkspaceDoc, containerDocKey(binding.platform, binding.containerId), null);
  ctDoc.workspaceId = binding.workspaceId;
  ctDoc.workspaceName = binding.workspaceName;
  ctDoc.defaultCwd = binding.defaultCwd;
  ctDoc.channelName = binding.channelName;
  if (binding.archived) ctDoc.archived = true;
  else delete ctDoc.archived;

  const index = await tx.doc(ChannelIndexDoc);
  if (!index.workspaceKeys.includes(wsKey)) {
    index.workspaceKeys.push(wsKey);
    if (index.workspaceKeys.length > MAX_INDEX_KEYS) {
      index.workspaceKeys = index.workspaceKeys.slice(index.workspaceKeys.length - MAX_INDEX_KEYS);
    }
  }
}

export async function markWorkspaceArchived(tx: Tx, platform: ChannelPlatform, workspaceId: string): Promise<void> {
  const wsKey = workspaceDocKey(platform, workspaceId);
  const wsDoc = await tx.doc(WorkspaceBindingDoc, wsKey, null);
  if (!wsDoc.binding) return;
  wsDoc.binding = { ...wsDoc.binding, archived: true };
  const ctDoc = await tx.doc(ContainerWorkspaceDoc, containerDocKey(platform, wsDoc.binding.containerId), null);
  ctDoc.archived = true;
}

export type MirrorInit = {
  readonly lastMirroredEntryId?: number;
  readonly mirrorFloorEntryId?: number;
  readonly mirrorFloorSubmissionId?: number;
};

export async function recordThreadBinding(
  tx: Tx,
  binding: ThreadBinding,
  mirrorInit?: MirrorInit,
): Promise<void> {
  const thDoc = await tx.doc(ThreadBindingDoc, threadDocKey(binding.platform, binding.containerId, binding.threadId), null);
  const previousHushThreadId = thDoc.binding?.hushThreadId;
  const index = await tx.doc(ChannelIndexDoc);
  const threads = index.boundThreadIds ?? [];

  // When a single-thread container slot (e.g. DM) switches active Hush threads,
  // detach the previous thread's link if it still points to this exact slot.
  if (previousHushThreadId !== undefined && previousHushThreadId !== binding.hushThreadId) {
    const prevLink = await tx.doc(ChannelLinkDoc, previousHushThreadId as ConversationId);
    if (
      prevLink.binding?.platform === binding.platform &&
      prevLink.binding?.containerId === binding.containerId &&
      prevLink.binding?.threadId === binding.threadId
    ) {
      delete prevLink.binding;
      const prevPos = threads.indexOf(previousHushThreadId);
      if (prevPos !== -1) threads.splice(prevPos, 1);
    }
  }

  thDoc.binding = binding;

  const linkDoc = await tx.doc(ChannelLinkDoc, binding.hushThreadId as ConversationId);
  linkDoc.binding = {
    platform: binding.platform,
    containerId: binding.containerId,
    threadId: binding.threadId,
    ...(binding.channelName ? { channelName: binding.channelName } : {}),
  };
  if (mirrorInit) {
    if (mirrorInit.lastMirroredEntryId !== undefined) linkDoc.lastMirroredEntryId = mirrorInit.lastMirroredEntryId;
    if (mirrorInit.mirrorFloorEntryId !== undefined) linkDoc.mirrorFloorEntryId = mirrorInit.mirrorFloorEntryId;
    if (mirrorInit.mirrorFloorSubmissionId !== undefined) linkDoc.mirrorFloorSubmissionId = mirrorInit.mirrorFloorSubmissionId;
  }

  if (!threads.includes(binding.hushThreadId)) {
    threads.push(binding.hushThreadId);
  }
  index.boundThreadIds = threads.length > MAX_INDEX_KEYS ? threads.slice(threads.length - MAX_INDEX_KEYS) : threads;
}

export async function advanceMirroredEntry(
  tx: Tx,
  threadId: ConversationId,
  entryId: number,
): Promise<void> {
  const linkDoc = await tx.doc(ChannelLinkDoc, threadId);
  if ((linkDoc.lastMirroredEntryId ?? 0) < entryId) {
    linkDoc.lastMirroredEntryId = entryId;
  }
}

export async function addPendingReply(tx: Tx, pending: PendingReply): Promise<void> {
  const pDoc = await tx.doc(PendingReplyDoc, pending.key, null);
  pDoc.pending = pending;

  const index = await tx.doc(ChannelIndexDoc);
  if (!index.pendingKeys.includes(pending.key)) {
    index.pendingKeys.push(pending.key);
    if (index.pendingKeys.length > MAX_INDEX_KEYS) {
      index.pendingKeys = index.pendingKeys.slice(index.pendingKeys.length - MAX_INDEX_KEYS);
    }
  }
}

export async function removePendingReply(tx: Tx, key: string): Promise<void> {
  const pDoc = await tx.doc(PendingReplyDoc, key, null);
  delete pDoc.pending;
  const index = await tx.doc(ChannelIndexDoc);
  const pos = index.pendingKeys.indexOf(key);
  if (pos !== -1) index.pendingKeys.splice(pos, 1);
}

/**
 * Atomically claim delivery for a settled answerEntryId and remove the pending key.
 * Returns true if this caller is the first to claim delivery; false if already delivered.
 */
export async function claimSettledAnswer(
  tx: Tx,
  threadId: ConversationId,
  answerEntryId: number,
  pendingKey?: string,
): Promise<boolean> {
  if (pendingKey) await removePendingReply(tx, pendingKey);
  const doc = await tx.doc(ChannelLinkDoc, threadId);
  if (doc.settledAnswers?.includes(answerEntryId)) return false;
  doc.settledAnswers = appendBounded(doc.settledAnswers, answerEntryId);
  return true;
}

/**
 * Atomically claim delivery for a settled failure key (runFailure.taskId or submissionId)
 * and remove the pending key. Returns true if first to claim; false if already delivered.
 */
export async function claimSettledFailure(
  tx: Tx,
  threadId: ConversationId,
  failureKey: number,
  pendingKey?: string,
): Promise<boolean> {
  if (pendingKey) await removePendingReply(tx, pendingKey);
  const doc = await tx.doc(ChannelLinkDoc, threadId);
  if (doc.settledFailures?.includes(failureKey)) return false;
  doc.settledFailures = appendBounded(doc.settledFailures, failureKey);
  return true;
}
