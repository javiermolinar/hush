export type ChannelPlatform = "slack" | "telegram";

export type ChannelEventOutcome = "admitted" | "permanent" | "retryable";
export type ChannelEventHandler = (event: InboundEvent) => Promise<ChannelEventOutcome | void>;

/** A rejection that will not be fixed by redelivering the same channel event. */
export class PermanentChannelError extends Error {}

export type ChannelCommand =
  | "stop"
  | "status"
  | "compact"
  | "model"
  | "wt"
  | "archive"
  | "threads"
  | "attach"
  | "new";

export interface ChannelAuthor {
  readonly id: string;
  readonly displayName?: string;
  readonly isBot?: boolean;
}

export interface ChannelAttachmentRef {
  readonly id: string;
  readonly name: string;
  readonly mimeType?: string;
  readonly size?: number;
  readonly url?: string;
}

export interface ReplyTarget {
  readonly platform: ChannelPlatform;
  readonly containerId: string;
  readonly threadId: string;
  readonly messageId: string;
}

export interface InboundMessageEvent {
  readonly kind: "message";
  readonly eventId: string;
  readonly requestId: string;
  readonly platform: ChannelPlatform;
  readonly containerId: string;
  readonly threadId?: string;
  readonly messageId: string;
  readonly author: ChannelAuthor;
  readonly text: string;
  readonly attachments: readonly ChannelAttachmentRef[];
  readonly timestampMs: number;
  readonly subtype?: string;
}

export interface InboundCommandEvent {
  readonly kind: "command";
  readonly eventId: string;
  readonly platform: ChannelPlatform;
  readonly containerId: string;
  readonly threadId?: string;
  readonly messageId: string;
  readonly author: ChannelAuthor;
  readonly command: ChannelCommand;
  readonly args: string;
  readonly timestampMs: number;
}

export type InboundEvent = InboundMessageEvent | InboundCommandEvent;

export interface ActivitySnapshot {
  readonly state: "queued" | "running" | "tools" | "subagents";
  readonly detail?: string;
  readonly activeTools?: readonly string[];
  readonly subagents?: number;
}

export interface UsageSummary {
  readonly input: number;
  readonly output: number;
  readonly totalTokens: number;
  readonly costUsd: number;
}

export interface FinalResponse {
  readonly text: string;
  readonly usage?: UsageSummary;
  readonly sender?: "assistant" | "user" | "scheduled";
}

export interface ResponseHandle {
  ack(state: "queued" | "steered" | "started", signal?: AbortSignal): Promise<void>;
  setActivity(status: ActivitySnapshot, signal?: AbortSignal): Promise<void>;
  updatePreview(text: string, signal?: AbortSignal): Promise<void>;
  complete(final: FinalResponse, signal?: AbortSignal): Promise<void>;
  fail(reason: string, recoverable: boolean, signal?: AbortSignal): Promise<void>;
}

export interface EnsureContainerInput {
  readonly workspaceId: string;
  readonly name: string;
  readonly ownerUserId: string;
  readonly isPrivate: boolean;
  readonly purpose?: string;
}

export interface EnsureContainerResult {
  readonly containerId: string;
  readonly name: string;
  readonly created: boolean;
  readonly archived?: boolean;
}

export interface ContainerInspection {
  readonly exists: boolean;
  readonly archived: boolean;
  readonly shared: boolean;
  readonly name?: string;
}

export interface ChannelCapabilities {
  readonly canProvisionContainer: boolean;
  readonly canEditMessages: boolean;
  readonly canReact: boolean;
  readonly maxTextChars: number;
  readonly singleThreadContainer?: boolean;
}

export interface ChannelAdapter {
  readonly platform: ChannelPlatform;
  readonly capabilities: ChannelCapabilities;
  start(onEvent: ChannelEventHandler, signal: AbortSignal): Promise<void>;
  stop(): Promise<void>;
  /** Authorize the current container before any ingress-side mutation. */
  authorizeContainer?(containerId: string, signal?: AbortSignal): Promise<void>;
  openResponse(target: ReplyTarget, signal?: AbortSignal): Promise<ResponseHandle>;
  postRoot(containerId: string, text: string, signal?: AbortSignal): Promise<{ threadId: string; messageId: string }>;
  downloadAttachment?(ref: ChannelAttachmentRef, signal?: AbortSignal): Promise<{ bytes: Uint8Array; mimeType: string; name: string }>;
  ensureContainer?(input: EnsureContainerInput, signal?: AbortSignal): Promise<EnsureContainerResult>;
  inspectContainer?(containerId: string, signal?: AbortSignal): Promise<ContainerInspection>;
}

export type WorkspaceBinding = {
  readonly platform: ChannelPlatform;
  readonly workspaceId: string;
  readonly workspaceName: string;
  readonly defaultCwd: string;
  readonly containerId: string;
  readonly channelName: string;
  readonly archived?: boolean;
  readonly createdAtMs: number;
};

export type ThreadBinding = {
  readonly platform: ChannelPlatform;
  readonly containerId: string;
  readonly threadId: string;
  readonly hushThreadId: number;
  readonly channelName?: string;
  readonly createdAtMs: number;
};

export type PendingReply = {
  readonly key: string;
  readonly requestId: string;
  readonly platform: ChannelPlatform;
  readonly containerId: string;
  readonly threadId: string;
  readonly messageId: string;
  readonly hushThreadId: number;
  readonly submissionId: number;
  readonly createdAtMs: number;
};

export type ChannelThreadLink = {
  readonly platform: ChannelPlatform;
  readonly containerId: string;
  readonly threadId: string;
  readonly channelName?: string;
};
