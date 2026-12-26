import {
  type LedgerMessage,
  ThreadStateLedger,
  applyThreadGeneratingEvent,
} from "@/components/ui/thread-state-ledger";
import {
  type HostSDKEventStreamFrame,
  type HostSDKEventStreamHandle,
  openHostEventStream,
} from "@/shell/sse-event-stream";

export type CopilotExecutionMode = "plan" | "act";

export interface CopilotToolCallItem {
  readonly id: string;
  readonly name: string;
  readonly status: "pending" | "running" | "success" | "error";
  readonly input?: unknown;
  readonly output?: unknown;
  readonly error?: string;
  readonly durationMs?: number;
}

export interface CopilotClarificationQuestion {
  readonly questionId: string;
  readonly prompt: string;
  readonly options?: ReadonlyArray<{ id: string; label: string }>;
  readonly resolved?: boolean;
}

export interface CopilotArtifactItem {
  readonly id: string;
  readonly title: string;
  readonly language?: string;
  readonly content: string;
}

export interface CopilotTurnMessage extends LedgerMessage {
  readonly role: "user" | "assistant";
  readonly content: string;
  readonly reasoning?: string;
  readonly toolCalls?: ReadonlyArray<CopilotToolCallItem>;
  readonly artifact?: CopilotArtifactItem;
  readonly steeredNotes?: ReadonlyArray<string>;
}

export interface CopilotStartRunInput {
  readonly spaceSlug: string;
  readonly prompt: string;
  readonly contextUris: ReadonlyArray<string>;
  readonly mode?: CopilotExecutionMode;
  readonly clientSendKey?: string;
}

export interface CopilotSteerInput {
  readonly runId: string;
  readonly content: string;
  readonly mode?: "interrupt" | "append";
  readonly clientSendKey?: string;
}

export interface CopilotClarifyInput {
  readonly runId: string;
  readonly questionId: string;
  readonly answers: Record<string, unknown>;
}

export interface CopilotStreamCallbacks {
  readonly onRunStarted?: (runId: string) => void;
  readonly onTextDelta?: (delta: string) => void;
  readonly onThinkingDelta?: (delta: string) => void;
  readonly onToolCall?: (toolCall: CopilotToolCallItem) => void;
  readonly onClarification?: (question: CopilotClarificationQuestion) => void;
  readonly onClarificationResolved?: (questionId: string) => void;
  readonly onSteered?: (instruction: string) => void;
  readonly onArtifact?: (artifact: CopilotArtifactItem) => void;
  readonly onTerminal?: (status: string) => void;
  readonly onError?: (error: Error) => void;
}

function safeJsonParse(raw: string): Record<string, unknown> | null {
  try {
    const parsed = JSON.parse(raw);
    if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
      return parsed as Record<string, unknown>;
    }
    return null;
  } catch {
    return null;
  }
}

function generateClientSendKey(prefix: string): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return `${prefix}-${crypto.randomUUID()}`;
  }
  return `${prefix}-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
}

/**
 * Client bridging `CopilotDrawer` to PR-02 L2 endpoints:
 * - `POST /api/v1/agent/runs` (defaults strictly to read-only `mode: "plan"`)
 * - `GET /api/v1/agent/runs/{run_id}/events` (SSE with `Last-Event-ID` continuation)
 * - `POST /api/v1/agent/runs/{run_id}/steer`
 * - `POST /api/v1/agent/runs/{run_id}/clarify/{question_id}`
 *
 * Reconciles messages through `ThreadStateLedger` (PR-04) so optimistic sends and
 * streamed assistant turns never flicker, duplicate, or lose live state.
 */
export class CopilotStreamClient {
  readonly ledger: ThreadStateLedger;
  private readonly fetchImpl: typeof globalThis.fetch;
  private activeHandle: HostSDKEventStreamHandle | null = null;
  private isGenerating = false;

  constructor(options?: { ledger?: ThreadStateLedger; fetchImpl?: typeof globalThis.fetch }) {
    this.ledger = options?.ledger ?? new ThreadStateLedger();
    this.fetchImpl = options?.fetchImpl ?? globalThis.fetch;
  }

  mergeTurn(
    prev: readonly CopilotTurnMessage[],
    incoming: CopilotTurnMessage,
    threadId = "copilot",
  ): CopilotTurnMessage[] {
    return this.ledger.mergeMessageIntoThread(prev, incoming, { threadId });
  }

  markGenerating(
    nextGenerating: boolean,
    reason: "start" | "stream" | "completed" | "stopped" | "error" | "reset",
    onTurnComplete?: () => void,
  ): boolean {
    const result = applyThreadGeneratingEvent(
      { threadId: "copilot", isGenerating: nextGenerating, reason },
      this.isGenerating,
      {
        onTurnComplete: () => onTurnComplete?.(),
      },
    );
    this.isGenerating = result.nextGenerating;
    return result.completedTurn;
  }

  async startRun(
    input: CopilotStartRunInput,
    callbacks: CopilotStreamCallbacks,
  ): Promise<{ runId: string; clientSendKey: string }> {
    this.stop();
    const clientSendKey = input.clientSendKey?.trim() || generateClientSendKey("copilot");
    const mode: CopilotExecutionMode = input.mode ?? "plan";

    const res = await this.fetchImpl("/api/v1/agent/runs", {
      method: "POST",
      credentials: "same-origin",
      redirect: "manual",
      headers: {
        Accept: "application/json",
        "Content-Type": "application/json",
      },
      body: JSON.stringify({
        space_slug: input.spaceSlug,
        prompt: input.prompt,
        mode,
        context_uris: input.contextUris,
        client_send_key: clientSendKey,
      }),
    });

    if (!res.ok) {
      throw new Error(`Failed to start copilot run (HTTP ${res.status})`);
    }
    const json = (await res.json()) as { id?: string; run?: { id?: string } };
    const runId = (json?.run?.id ?? json?.id ?? "").trim();
    if (!runId) {
      throw new Error("Copilot run response missing run id");
    }

    callbacks.onRunStarted?.(runId);
    this.attachEventStream(runId, callbacks);
    return { runId, clientSendKey };
  }

  attachEventStream(
    runId: string,
    callbacks: CopilotStreamCallbacks,
    lastEventId?: string,
  ): HostSDKEventStreamHandle {
    this.stop();
    const path = `/api/v1/agent/runs/${encodeURIComponent(runId)}/events`;
    const handle = openHostEventStream(path, {
      lastEventId,
      fetchImpl: this.fetchImpl,
      onFrame: (frame) => this.dispatchFrame(frame, callbacks),
      onError: (err, willRetry) => {
        if (!willRetry) {
          callbacks.onError?.(err);
        }
      },
      onClose: (reason) => {
        if (reason === "completed") {
          callbacks.onTerminal?.("completed");
        }
      },
    });
    this.activeHandle = handle;
    return handle;
  }

  async steer(input: CopilotSteerInput): Promise<void> {
    const clientSendKey = input.clientSendKey?.trim() || generateClientSendKey("steer");
    const res = await this.fetchImpl(
      `/api/v1/agent/runs/${encodeURIComponent(input.runId)}/steer`,
      {
        method: "POST",
        credentials: "same-origin",
        redirect: "manual",
        headers: {
          Accept: "application/json",
          "Content-Type": "application/json",
        },
        body: JSON.stringify({
          mode: input.mode ?? "interrupt",
          content: input.content,
          client_send_key: clientSendKey,
        }),
      },
    );
    if (!res.ok) {
      throw new Error(`Failed to steer run (HTTP ${res.status})`);
    }
  }

  async clarify(input: CopilotClarifyInput): Promise<void> {
    const res = await this.fetchImpl(
      `/api/v1/agent/runs/${encodeURIComponent(input.runId)}/clarify/${encodeURIComponent(input.questionId)}`,
      {
        method: "POST",
        credentials: "same-origin",
        redirect: "manual",
        headers: {
          Accept: "application/json",
          "Content-Type": "application/json",
        },
        body: JSON.stringify({
          answers: input.answers,
        }),
      },
    );
    if (!res.ok) {
      throw new Error(`Failed to submit clarify answer (HTTP ${res.status})`);
    }
  }

  async cancelRun(runId: string): Promise<void> {
    this.stop();
    await this.fetchImpl(`/api/v1/agent/runs/${encodeURIComponent(runId)}/cancel`, {
      method: "POST",
      credentials: "same-origin",
      redirect: "manual",
      headers: {
        Accept: "application/json",
        "Content-Type": "application/json",
      },
      body: JSON.stringify({}),
    });
  }

  stop(): void {
    if (this.activeHandle) {
      this.activeHandle.close();
      this.activeHandle = null;
    }
  }

  private dispatchFrame(frame: HostSDKEventStreamFrame, callbacks: CopilotStreamCallbacks): void {
    const payload = safeJsonParse(frame.data);
    const ev = frame.event;

    switch (ev) {
      case "text_delta":
      case "delta":
      case "message.delta": {
        const text =
          (typeof payload?.delta === "string" && payload.delta) ||
          (typeof payload?.text === "string" && payload.text) ||
          (typeof payload?.content === "string" && payload.content) ||
          (payload ? "" : frame.data);
        if (text) callbacks.onTextDelta?.(text);
        break;
      }
      case "thinking_delta":
      case "reasoning_delta":
      case "reasoning.delta": {
        const text =
          (typeof payload?.delta === "string" && payload.delta) ||
          (typeof payload?.thinking === "string" && payload.thinking) ||
          (typeof payload?.content === "string" && payload.content) ||
          "";
        if (text) callbacks.onThinkingDelta?.(text);
        break;
      }
      case "tool_start":
      case "tool_call":
      case "tool.start": {
        if (payload) {
          callbacks.onToolCall?.({
            id: String(payload.tool_call_id ?? payload.id ?? `tool-${Date.now()}`),
            name: String(payload.tool_name ?? payload.name ?? "tool"),
            status: "running",
            input: payload.input ?? payload.arguments,
          });
        }
        break;
      }
      case "tool_end":
      case "tool.end": {
        if (payload) {
          const isErr = Boolean(payload.is_error || payload.error);
          callbacks.onToolCall?.({
            id: String(payload.tool_call_id ?? payload.id ?? `tool-${Date.now()}`),
            name: String(payload.tool_name ?? payload.name ?? "tool"),
            status: isErr ? "error" : "success",
            output: payload.output ?? payload.result,
            error: typeof payload.error === "string" ? payload.error : undefined,
            durationMs: typeof payload.duration_ms === "number" ? payload.duration_ms : undefined,
          });
        }
        break;
      }
      case "clarification.requested":
      case "clarify.requested": {
        if (payload) {
          const qid = String(payload.question_id ?? payload.clarification_id ?? "");
          if (qid) {
            const rawOptions = Array.isArray(payload.options)
              ? payload.options
                  .filter(
                    (o): o is { id?: string; label?: string } =>
                      Boolean(o) && typeof o === "object",
                  )
                  .map((o, idx) => ({
                    id: String(o.id ?? `opt-${idx}`),
                    label: String(o.label ?? o.id ?? `Option ${idx + 1}`),
                  }))
              : undefined;
            callbacks.onClarification?.({
              questionId: qid,
              prompt: String(payload.prompt ?? payload.question ?? ""),
              options: rawOptions,
            });
          }
        }
        break;
      }
      case "clarification.resolved":
      case "clarify.resolved": {
        const qid = String(payload?.question_id ?? payload?.clarification_id ?? "");
        if (qid) callbacks.onClarificationResolved?.(qid);
        break;
      }
      case "run.steered": {
        const instruction = String(payload?.content ?? payload?.instruction ?? "");
        if (instruction) callbacks.onSteered?.(instruction);
        break;
      }
      case "artifact":
      case "artifact.created": {
        if (payload && typeof payload.content === "string") {
          callbacks.onArtifact?.({
            id: String(payload.id ?? `art-${Date.now()}`),
            title: String(payload.title ?? "Artifact"),
            language: typeof payload.language === "string" ? payload.language : undefined,
            content: payload.content,
          });
        }
        break;
      }
      case "run.terminal":
      case "done": {
        callbacks.onTerminal?.(String(payload?.status ?? "completed"));
        break;
      }
      default:
        break;
    }
  }
}
