import type { Harness } from "@earendil-works/pi-durable";
import { type TelemetryContext } from "@earendil-works/pi-telemetry";
import { loadedContextAgentsVersion, type LoadedContextHost, type LoadedContextVersion } from "../../server/src/loaded-context.js";
import { WireError } from "../../server/src/wire.js";
import type { StandaloneResources } from "./resources.js";
import { isObservingTelemetry, startHushSpan, type HushLoadedContextOutcome } from "./telemetry.js";
import { threadWorkspace } from "./thread-workspace.js";
import type { WorkspaceTrust } from "./workspace-trust.js";

export class LoadedContext implements LoadedContextHost {
  #pending = 0;

  constructor(
    private readonly h: Harness,
    private readonly resources: StandaloneResources,
    private readonly work: WorkspaceTrust,
    private readonly getTelemetry?: () => TelemetryContext | undefined,
  ) {}

  async #run(threadId: string, version: LoadedContextVersion, peer: AbortSignal) {
    if (this.#pending >= 8) throw new WireError("limit");
    this.#pending++;
    try {
      const signal = AbortSignal.any([peer, AbortSignal.timeout(3500)]);
      const cwd = await threadWorkspace(this.h, threadId, signal);
      const binding = await this.work.binding(cwd, signal).catch(() => undefined);
      const sources = await this.resources.instructionSources(binding?.path ?? cwd, !!binding, version === loadedContextAgentsVersion, signal);
      if (await threadWorkspace(this.h, threadId, signal) !== cwd) throw new WireError("not_found");
      if (binding) {
        const current = await this.work.binding(cwd, signal).catch(() => undefined);
        if (!current || current.stamp !== binding.stamp || current.path !== binding.path) throw new WireError("not_found");
      }
      signal.throwIfAborted();
      return { sources, workspaceTrusted: !!binding };
    } finally { this.#pending--; }
  }

  async get(threadId: string, version: LoadedContextVersion, peer: AbortSignal) {
    const telemetry = this.getTelemetry?.();
    if (!isObservingTelemetry(telemetry)) {
      const { sources } = await this.#run(threadId, version, peer);
      return { sources };
    }
    const parsedId = Number(threadId);
    const convId = Number.isInteger(parsedId) && parsedId > 0 ? parsedId : undefined;
    return startHushSpan(
      telemetry,
      "hush.loaded_context.get",
      {
        version,
        ...(convId !== undefined ? { "conversation.id": convId } : {}),
      },
      async (ctx) => {
        try {
          const { sources, workspaceTrusted } = await this.#run(threadId, version, peer);
          let personalCount = 0, workspaceCount = 0;
          for (const source of sources) {
            if (source.kind === "personal") personalCount++;
            else workspaceCount++;
          }
          ctx.telemetry.setAttributes({
            outcome: "ok",
            sources_count: sources.length,
            personal_count: personalCount,
            workspace_count: workspaceCount,
            workspace_trusted: workspaceTrusted,
          });
          return { sources };
        } catch (error) {
          let outcome: HushLoadedContextOutcome = "error";
          let statusName = "Error";
          let statusMessage = "loaded_context_error";
          if (error instanceof WireError) {
            statusName = "WireError";
            if (error.code === "limit") {
              outcome = "limit";
              statusMessage = "limit";
            } else if (error.code === "not_found") {
              outcome = "not_found";
              statusMessage = "not_found";
            }
          } else if (peer.aborted || (error instanceof Error && (error.name === "AbortError" || error.name === "TimeoutError"))) {
            outcome = "aborted";
            statusName = "AbortError";
            statusMessage = "aborted";
          }
          ctx.telemetry.setAttributes({ outcome });
          ctx.telemetry.setStatus({ status: "error", error: { name: statusName, message: statusMessage } });
          throw error;
        }
      },
    );
  }
}
