"use client";

/* @tone-ui-primitive */

import {
  ToneInlineReview,
  type ToneInlineReviewProps,
  type ToneInlineReviewSource,
  type ToneInlineReviewStatus,
} from "@/components/tone/inline-review";
import {
  healIncompleteStreamMarkdown,
  splitIncrementalMarkdown,
  ToneStreamMarkdown,
  type ToneStreamCitation,
  type ToneStreamMarkdownArtifactPayload,
  type ToneStreamMarkdownProps,
} from "@/components/tone/stream-markdown";
import { buildToolPartKey, type ToolPartKeyInput } from "@/components/ui/thread-state-ledger";
import * as React from "react";

export {
  buildToolPartKey,
  healIncompleteStreamMarkdown,
  splitIncrementalMarkdown,
  ToneInlineReview,
  ToneStreamMarkdown,
  type ToneInlineReviewProps,
  type ToneInlineReviewSource,
  type ToneInlineReviewStatus,
  type ToneStreamCitation,
  type ToneStreamMarkdownArtifactPayload,
  type ToneStreamMarkdownProps,
  type ToolPartKeyInput,
};

/* ==========================================================================
 * Tone UI v1.3 — Zero-Flicker AI Streaming Store, 3-Tier Offscreen Throttling
 *                & AI SDK Message Bridge (ADR-0017 PR-08)
 * ========================================================================== */

/** Silent throttle interval for foreground non-active background threads (500ms). */
export const BACKGROUND_THREAD_FLUSH_MS = 500;

export type StreamVisibilityTier = "foreground-active" | "foreground-background" | "hidden";

export interface ToneAiSdkMessagePart {
  type: string;
  text?: string;
  url?: string;
  mediaType?: string;
  filename?: string;
  sourceId?: string;
  title?: string;
  toolCallId?: string;
  toolName?: string;
  state?: string;
  input?: unknown;
  output?: unknown;
  errorText?: string;
  [key: string]: unknown;
}

/** Structural equivalent to Vercel AI SDK `UIMessage` without bundling `ai`. */
export interface ToneAiSdkUIMessage {
  id: string;
  role: "user" | "assistant" | "system" | (string & {});
  parts?: ReadonlyArray<ToneAiSdkMessagePart>;
  content?: string;
}

export interface ToneNormalizedAiToolPart {
  /** Composite 4-tuple key (`runId:messageId:partIndex:toolCallId`) preventing DeepSeek `call_0` collisions. */
  partKey: string;
  type: string;
  toolCallId?: string;
  toolName?: string;
  state?: string;
  input?: unknown;
  output?: unknown;
  errorText?: string;
}

export interface ToneNormalizedAiFilePart {
  url?: string;
  mediaType?: string;
  filename?: string;
}

export interface ToneNormalizedAiSourcePart {
  kind: "url" | "document";
  sourceId?: string;
  title?: string;
  url?: string;
  mediaType?: string;
  filename?: string;
}

export interface ToneNormalizedAiMessage {
  id: string;
  role: "user" | "assistant" | "system";
  content: string;
  reasoning?: string;
  toolParts?: ToneNormalizedAiToolPart[];
  files?: ToneNormalizedAiFilePart[];
  sources?: ToneNormalizedAiSourcePart[];
}

/**
 * Extracts concatenated text, reasoning, tool invocations (with 4-tuple composite keys),
 * files, and source citations from a Vercel AI SDK-compatible `UIMessage`.
 */
export function extractAiSdkMessageText(
  message: ToneAiSdkUIMessage,
  runId?: string,
): {
  content: string;
  reasoning?: string;
  toolParts?: ToneNormalizedAiToolPart[];
  files?: ToneNormalizedAiFilePart[];
  sources?: ToneNormalizedAiSourcePart[];
} {
  const textParts: string[] = [];
  const reasoningParts: string[] = [];
  const toolParts: ToneNormalizedAiToolPart[] = [];
  const files: ToneNormalizedAiFilePart[] = [];
  const sources: ToneNormalizedAiSourcePart[] = [];

  const parts = message.parts ?? [];
  for (let partIndex = 0; partIndex < parts.length; partIndex += 1) {
    const raw = parts[partIndex] as Record<string, unknown>;
    const type = typeof raw.type === "string" ? raw.type : "";
    if (type === "text" && typeof raw.text === "string") {
      textParts.push(raw.text);
    } else if (type === "reasoning" && typeof raw.text === "string") {
      reasoningParts.push(raw.text);
    } else if (type === "file") {
      files.push({
        url: typeof raw.url === "string" ? raw.url : undefined,
        mediaType: typeof raw.mediaType === "string" ? raw.mediaType : undefined,
        filename: typeof raw.filename === "string" ? raw.filename : undefined,
      });
    } else if (type === "source-url") {
      sources.push({
        kind: "url",
        sourceId: typeof raw.sourceId === "string" ? raw.sourceId : undefined,
        title: typeof raw.title === "string" ? raw.title : undefined,
        url: typeof raw.url === "string" ? raw.url : undefined,
      });
    } else if (type === "source-document") {
      sources.push({
        kind: "document",
        sourceId: typeof raw.sourceId === "string" ? raw.sourceId : undefined,
        title: typeof raw.title === "string" ? raw.title : undefined,
        mediaType: typeof raw.mediaType === "string" ? raw.mediaType : undefined,
        filename: typeof raw.filename === "string" ? raw.filename : undefined,
      });
    } else if (type.startsWith("tool-") || type === "dynamic-tool") {
      const toolCallId = typeof raw.toolCallId === "string" ? raw.toolCallId : undefined;
      toolParts.push({
        partKey: buildToolPartKey({
          runId: typeof raw.runId === "string" ? raw.runId : runId,
          messageId: message.id,
          partIndex,
          toolCallId,
        }),
        type,
        toolCallId,
        toolName:
          typeof raw.toolName === "string"
            ? raw.toolName
            : type.startsWith("tool-")
              ? type.slice(5)
              : undefined,
        state: typeof raw.state === "string" ? raw.state : undefined,
        input: raw.input,
        output: raw.output,
        errorText: typeof raw.errorText === "string" ? raw.errorText : undefined,
      });
    }
  }

  const content =
    textParts.length > 0
      ? textParts.join("")
      : typeof message.content === "string"
        ? message.content
        : "";

  return {
    content,
    reasoning: reasoningParts.length > 0 ? reasoningParts.join("\n") : undefined,
    toolParts: toolParts.length > 0 ? toolParts : undefined,
    files: files.length > 0 ? files : undefined,
    sources: sources.length > 0 ? sources : undefined,
  };
}

/**
 * Converts an array of Vercel AI SDK-compatible `UIMessage` objects into Tone UI-ready message
 * records suitable for `ToneChatMessage`, `ToneStreamMarkdown`, `ToneToolTrace`, and `ToneSourcesBar`.
 */
export function fromAiSdkMessages(
  messages: ReadonlyArray<ToneAiSdkUIMessage>,
  runId?: string,
): ToneNormalizedAiMessage[] {
  return messages.map((msg) => {
    const { content, reasoning, toolParts, files, sources } = extractAiSdkMessageText(msg, runId);
    const role: ToneNormalizedAiMessage["role"] =
      msg.role === "user" ? "user" : msg.role === "system" ? "system" : "assistant";
    return {
      id: msg.id,
      role,
      content,
      ...(reasoning ? { reasoning } : {}),
      ...(toolParts ? { toolParts } : {}),
      ...(files ? { files } : {}),
      ...(sources ? { sources } : {}),
    };
  });
}

/* ==========================================================================
 * Isolated StreamingTurnStore with 3-Tier Offscreen Throttling
 * ========================================================================== */

export interface StreamingTurnSnapshot {
  threadId: string;
  messageId: string;
  runId?: string;
  content: string;
  reasoning: string;
  status: ToneAiStreamStatus;
  deltaCount: number;
  flushCount: number;
  updatedAt: number;
}

export interface StreamingTurnStoreOptions {
  backgroundThrottleMs?: number;
  getVisibilityState?: () => DocumentVisibilityState;
  now?: () => number;
}

interface InternalTurnEntry {
  threadId: string;
  messageId: string;
  runId?: string;
  content: string;
  reasoning: string;
  status: ToneAiStreamStatus;
  deltaCount: number;
  flushCount: number;
  updatedAt: number;
  dirty: boolean;
  snapshot: StreamingTurnSnapshot;
}

/**
 * Dedicated streaming delta store isolating high-frequency token updates from
 * the frozen historical message array, with 3-tier visibility throttling:
 * 1. Foreground active thread -> 16.6ms RAF coalescing
 * 2. Foreground non-active background thread -> 500ms silent throttle (0 active DOM flushes)
 * 3. Hidden tab (`document.visibilityState === "hidden"`) -> completely paused DOM flush
 */
export class StreamingTurnStore {
  private readonly turns = new Map<string, InternalTurnEntry>();
  private readonly threadListeners = new Map<string, Set<() => void>>();
  private readonly globalListeners = new Set<() => void>();

  private readonly backgroundThrottleMs: number;
  private readonly getVisibilityState: () => DocumentVisibilityState;
  private readonly nowFn: () => number;

  private activeThreadId: string | null = null;
  private rafId: number | null = null;
  private bgTimerId: ReturnType<typeof setTimeout> | null = null;
  private visibilityBound = false;

  constructor(options: StreamingTurnStoreOptions = {}) {
    this.backgroundThrottleMs = Math.max(
      50,
      options.backgroundThrottleMs ?? BACKGROUND_THREAD_FLUSH_MS,
    );
    this.getVisibilityState =
      options.getVisibilityState ??
      (() => (typeof document !== "undefined" ? document.visibilityState : "visible"));
    this.nowFn = options.now ?? (() => Date.now());
  }

  private readonly handleVisibilityChange = (): void => {
    if (this.getVisibilityState() === "hidden") {
      this.cancelPendingTimers();
      return;
    }
    // Returning to foreground: immediately commit all dirty turns in a single sync pass.
    this.flushAllDirty();
  };

  private bindVisibility(): void {
    if (this.visibilityBound || typeof document === "undefined") return;
    document.addEventListener("visibilitychange", this.handleVisibilityChange);
    this.visibilityBound = true;
  }

  private unbindVisibilityIfIdle(): void {
    if (!this.visibilityBound || typeof document === "undefined") return;
    if (this.globalListeners.size === 0 && this.threadListeners.size === 0) {
      document.removeEventListener("visibilitychange", this.handleVisibilityChange);
      this.visibilityBound = false;
    }
  }

  private cancelPendingTimers(): void {
    if (this.rafId !== null && typeof cancelAnimationFrame === "function") {
      cancelAnimationFrame(this.rafId);
      this.rafId = null;
    }
    if (this.bgTimerId !== null) {
      clearTimeout(this.bgTimerId);
      this.bgTimerId = null;
    }
  }

  /** Determines the active throttling tier for a given `threadId`. */
  getVisibilityTier(threadId: string): StreamVisibilityTier {
    if (this.getVisibilityState() === "hidden") {
      return "hidden";
    }
    if (this.activeThreadId === null || this.activeThreadId === threadId) {
      return "foreground-active";
    }
    return "foreground-background";
  }

  setActiveThread(threadId: string | null): void {
    if (this.activeThreadId === threadId) return;
    this.activeThreadId = threadId;
    if (threadId && this.getVisibilityState() !== "hidden") {
      const entry = this.turns.get(threadId);
      if (entry?.dirty) {
        this.commitEntry(entry);
      }
    }
  }

  getActiveThread(): string | null {
    return this.activeThreadId;
  }

  beginTurn(threadId: string, messageId: string, runId?: string): void {
    const now = this.nowFn();
    const snapshot: StreamingTurnSnapshot = {
      threadId,
      messageId,
      runId,
      content: "",
      reasoning: "",
      status: "streaming",
      deltaCount: 0,
      flushCount: 0,
      updatedAt: now,
    };
    this.turns.set(threadId, {
      threadId,
      messageId,
      runId,
      content: "",
      reasoning: "",
      status: "streaming",
      deltaCount: 0,
      flushCount: 0,
      updatedAt: now,
      dirty: false,
      snapshot,
    });
    this.notifyGlobal();
    this.notifyThread(threadId);
  }

  pushDelta(threadId: string, delta: string, channel: "content" | "reasoning" = "content"): void {
    if (!delta) return;
    let entry = this.turns.get(threadId);
    if (!entry) {
      this.beginTurn(threadId, `stream-${threadId}`);
      entry = this.turns.get(threadId)!;
    }
    if (channel === "reasoning") {
      entry.reasoning += delta;
    } else {
      entry.content += delta;
    }
    entry.deltaCount += 1;
    entry.updatedAt = this.nowFn();
    entry.dirty = true;

    const tier = this.getVisibilityTier(threadId);
    if (tier === "hidden") {
      // Pure memory accumulation; 0 DOM flushes while tab is hidden.
      return;
    }
    if (tier === "foreground-active") {
      this.scheduleForegroundFlush();
    } else {
      this.scheduleBackgroundFlush();
    }
  }

  completeTurn(threadId: string, status: "done" | "error" = "done"): void {
    const entry = this.turns.get(threadId);
    if (!entry) return;
    entry.status = status;
    entry.updatedAt = this.nowFn();
    entry.dirty = true;
    if (this.getVisibilityState() === "hidden") {
      return;
    }
    this.commitEntry(entry);
  }

  clearTurn(threadId: string): void {
    if (!this.turns.delete(threadId)) return;
    this.notifyThread(threadId);
    this.notifyGlobal();
  }

  /** Returns the latest committed snapshot for `threadId` (stable reference between flushes). */
  getSnapshot(threadId: string): StreamingTurnSnapshot | null {
    return this.turns.get(threadId)?.snapshot ?? null;
  }

  /** Returns live in-memory buffer length even when tab is hidden / throttled. */
  getBufferedContent(threadId: string): string {
    return this.turns.get(threadId)?.content ?? "";
  }

  /** Number of threads currently in `"streaming"` status (for Sidebar Working counter). */
  getActiveStreamCount(): number {
    let count = 0;
    for (const entry of this.turns.values()) {
      if (entry.status === "streaming") count += 1;
    }
    return count;
  }

  /** Forces an immediate visibility re-check (useful in deterministic tests). */
  syncVisibility(): void {
    this.handleVisibilityChange();
  }

  flushAllDirty(): void {
    this.cancelPendingTimers();
    if (this.getVisibilityState() === "hidden") return;
    for (const entry of this.turns.values()) {
      if (entry.dirty) {
        this.commitEntry(entry);
      }
    }
  }

  subscribe(threadId: string, listener: () => void): () => void {
    let set = this.threadListeners.get(threadId);
    if (!set) {
      set = new Set();
      this.threadListeners.set(threadId, set);
    }
    set.add(listener);
    this.bindVisibility();
    return () => {
      set?.delete(listener);
      if (set && set.size === 0) {
        this.threadListeners.delete(threadId);
      }
      this.unbindVisibilityIfIdle();
    };
  }

  subscribeGlobal(listener: () => void): () => void {
    this.globalListeners.add(listener);
    this.bindVisibility();
    return () => {
      this.globalListeners.delete(listener);
      this.unbindVisibilityIfIdle();
    };
  }

  dispose(): void {
    this.cancelPendingTimers();
    this.turns.clear();
    this.threadListeners.clear();
    this.globalListeners.clear();
    this.unbindVisibilityIfIdle();
  }

  private scheduleForegroundFlush(): void {
    if (this.rafId !== null) return;
    if (typeof requestAnimationFrame === "function") {
      this.rafId = requestAnimationFrame(() => {
        this.rafId = null;
        if (this.getVisibilityState() === "hidden") return;
        for (const entry of this.turns.values()) {
          if (entry.dirty && this.getVisibilityTier(entry.threadId) === "foreground-active") {
            this.commitEntry(entry);
          }
        }
      });
      return;
    }
    // Fallback when RAF is unavailable (e.g. non-DOM worker)
    for (const entry of this.turns.values()) {
      if (entry.dirty && this.getVisibilityTier(entry.threadId) === "foreground-active") {
        this.commitEntry(entry);
      }
    }
  }

  private scheduleBackgroundFlush(): void {
    if (this.bgTimerId !== null) return;
    this.bgTimerId = setTimeout(() => {
      this.bgTimerId = null;
      if (this.getVisibilityState() === "hidden") return;
      for (const entry of this.turns.values()) {
        if (entry.dirty && this.getVisibilityTier(entry.threadId) === "foreground-background") {
          this.commitEntry(entry);
        }
      }
    }, this.backgroundThrottleMs);
  }

  private commitEntry(entry: InternalTurnEntry): void {
    entry.dirty = false;
    entry.flushCount += 1;
    entry.snapshot = {
      threadId: entry.threadId,
      messageId: entry.messageId,
      runId: entry.runId,
      content: entry.content,
      reasoning: entry.reasoning,
      status: entry.status,
      deltaCount: entry.deltaCount,
      flushCount: entry.flushCount,
      updatedAt: entry.updatedAt,
    };
    this.notifyThread(entry.threadId);
    this.notifyGlobal();
  }

  private notifyThread(threadId: string): void {
    const set = this.threadListeners.get(threadId);
    if (!set) return;
    for (const listener of set) {
      listener();
    }
  }

  private notifyGlobal(): void {
    for (const listener of this.globalListeners) {
      listener();
    }
  }
}

/** React hook subscribing to a single thread's isolated streaming turn without re-rendering history. */
export function useStreamingTurnSnapshot(
  store: StreamingTurnStore,
  threadId: string,
): StreamingTurnSnapshot | null {
  return React.useSyncExternalStore(
    React.useCallback((cb) => store.subscribe(threadId, cb), [store, threadId]),
    () => store.getSnapshot(threadId),
    () => store.getSnapshot(threadId),
  );
}

/* --- Zero-Flicker Streaming State Machine (`useAiStream`) --- */

export type ToneAiStreamStatus = "idle" | "streaming" | "done" | "error";

export interface ToneAiStreamState {
  status: ToneAiStreamStatus;
  content: string;
  reasoning: string;
  error: string | null;
  elapsedMs: number;
  tokensPerSec: number;
  isStreaming: boolean;
}

export interface UseAiStreamOptions {
  /** Initial content string (default `""`) */
  initialContent?: string;
  /** Minimum flush interval in ms; defaults to RAF (~16ms) for zero-flicker updates */
  flushIntervalMs?: number;
  onChunk?: (chunk: string, fullContent: string) => void;
  onComplete?: (fullContent: string) => void;
  onError?: (error: Error) => void;
}

export interface UseAiStreamReturn extends ToneAiStreamState {
  start: (initialContent?: string) => AbortSignal;
  push: (delta: string) => void;
  pushReasoning: (delta: string) => void;
  complete: () => void;
  fail: (err: unknown) => void;
  abort: () => void;
  reset: () => void;
  consume: (source: AsyncIterable<string>) => Promise<string>;
}

/**
 * Zero-flicker streaming state machine hook with RAF-coalesced delta flushing,
 * offscreen `document.visibilityState` pause/resume, abort lifecycle, and reasoning channel.
 */
export function useAiStream(options: UseAiStreamOptions = {}): UseAiStreamReturn {
  const { initialContent = "", flushIntervalMs, onChunk, onComplete, onError } = options;

  const [status, setStatus] = React.useState<ToneAiStreamStatus>("idle");
  const [content, setContent] = React.useState<string>(initialContent);
  const [reasoning, setReasoning] = React.useState<string>("");
  const [error, setError] = React.useState<string | null>(null);
  const [elapsedMs, setElapsedMs] = React.useState<number>(0);
  const [tokensPerSec, setTokensPerSec] = React.useState<number>(0);

  const contentRef = React.useRef<string>(initialContent);
  const reasoningRef = React.useRef<string>("");
  const dirtyRef = React.useRef<boolean>(false);
  const startedAtRef = React.useRef<number>(0);
  const frameRef = React.useRef<number | null>(null);
  const timerRef = React.useRef<ReturnType<typeof setTimeout> | null>(null);
  const abortRef = React.useRef<AbortController | null>(null);

  const callbacksRef = React.useRef({ onChunk, onComplete, onError });
  callbacksRef.current = { onChunk, onComplete, onError };

  const cancelScheduledFlush = React.useCallback(() => {
    if (frameRef.current !== null && typeof cancelAnimationFrame === "function") {
      cancelAnimationFrame(frameRef.current);
      frameRef.current = null;
    }
    if (timerRef.current !== null) {
      clearTimeout(timerRef.current);
      timerRef.current = null;
    }
  }, []);

  const flushNow = React.useCallback(() => {
    cancelScheduledFlush();
    dirtyRef.current = false;
    const nextContent = contentRef.current;
    const nextReasoning = reasoningRef.current;
    setContent(nextContent);
    setReasoning(nextReasoning);
    if (startedAtRef.current > 0) {
      const elapsed = Math.max(1, Date.now() - startedAtRef.current);
      setElapsedMs(elapsed);
      const approxTokens = Math.max(1, Math.round((nextContent.length + nextReasoning.length) / 4));
      setTokensPerSec(Math.round((approxTokens / elapsed) * 1000));
    }
  }, [cancelScheduledFlush]);

  const scheduleFlush = React.useCallback(() => {
    dirtyRef.current = true;
    // Pause DOM flushes when tab is hidden; resume immediately on visibilitychange -> visible.
    if (typeof document !== "undefined" && document.visibilityState === "hidden") {
      cancelScheduledFlush();
      return;
    }
    if (flushIntervalMs !== undefined && flushIntervalMs > 0) {
      if (timerRef.current !== null) return;
      timerRef.current = setTimeout(flushNow, flushIntervalMs);
      return;
    }
    if (typeof requestAnimationFrame === "function") {
      if (frameRef.current !== null) return;
      frameRef.current = requestAnimationFrame(flushNow);
      return;
    }
    flushNow();
  }, [flushIntervalMs, flushNow, cancelScheduledFlush]);

  React.useEffect(() => {
    if (typeof document === "undefined") return;
    const onVisibilityChange = () => {
      if (document.visibilityState === "hidden") {
        cancelScheduledFlush();
      } else if (dirtyRef.current) {
        flushNow();
      }
    };
    document.addEventListener("visibilitychange", onVisibilityChange);
    return () => {
      document.removeEventListener("visibilitychange", onVisibilityChange);
    };
  }, [cancelScheduledFlush, flushNow]);

  React.useEffect(() => {
    return () => {
      cancelScheduledFlush();
      abortRef.current?.abort();
    };
  }, [cancelScheduledFlush]);

  const start = React.useCallback(
    (seed = "") => {
      cancelScheduledFlush();
      abortRef.current?.abort();
      const ctrl = new AbortController();
      abortRef.current = ctrl;
      contentRef.current = seed;
      reasoningRef.current = "";
      dirtyRef.current = false;
      startedAtRef.current = Date.now();
      setContent(seed);
      setReasoning("");
      setError(null);
      setElapsedMs(0);
      setTokensPerSec(0);
      setStatus("streaming");
      return ctrl.signal;
    },
    [cancelScheduledFlush],
  );

  const push = React.useCallback(
    (delta: string) => {
      if (!delta) return;
      contentRef.current += delta;
      callbacksRef.current.onChunk?.(delta, contentRef.current);
      scheduleFlush();
    },
    [scheduleFlush],
  );

  const pushReasoning = React.useCallback(
    (delta: string) => {
      if (!delta) return;
      reasoningRef.current += delta;
      scheduleFlush();
    },
    [scheduleFlush],
  );

  const complete = React.useCallback(() => {
    flushNow();
    setStatus("done");
    callbacksRef.current.onComplete?.(contentRef.current);
  }, [flushNow]);

  const fail = React.useCallback(
    (err: unknown) => {
      flushNow();
      const errorObj = err instanceof Error ? err : new Error(String(err));
      setError(errorObj.message);
      setStatus("error");
      callbacksRef.current.onError?.(errorObj);
    },
    [flushNow],
  );

  const abort = React.useCallback(() => {
    abortRef.current?.abort();
    flushNow();
    setStatus((prev) => (prev === "streaming" ? "done" : prev));
  }, [flushNow]);

  const reset = React.useCallback(() => {
    cancelScheduledFlush();
    abortRef.current?.abort();
    contentRef.current = "";
    reasoningRef.current = "";
    dirtyRef.current = false;
    startedAtRef.current = 0;
    setContent("");
    setReasoning("");
    setError(null);
    setElapsedMs(0);
    setTokensPerSec(0);
    setStatus("idle");
  }, [cancelScheduledFlush]);

  const consume = React.useCallback(
    async (source: AsyncIterable<string>) => {
      const signal = start("");
      try {
        for await (const chunk of source) {
          if (signal.aborted) break;
          push(chunk);
        }
        if (!signal.aborted) complete();
        return contentRef.current;
      } catch (err) {
        if (!signal.aborted) fail(err);
        throw err;
      }
    },
    [start, push, complete, fail],
  );

  return {
    status,
    content,
    reasoning,
    error,
    elapsedMs,
    tokensPerSec,
    isStreaming: status === "streaming",
    start,
    push,
    pushReasoning,
    complete,
    fail,
    abort,
    reset,
    consume,
  };
}

/* --- Zero-Dep Tone AI Chat Hook (`useToneAiChat`) --- */

export type ToneAiChatStatus = "ready" | "submitted" | "streaming" | "error";

export interface UseToneAiChatOptions<UI_MESSAGE extends ToneAiSdkUIMessage = ToneAiSdkUIMessage> {
  initialMessages?: ReadonlyArray<UI_MESSAGE>;
  threadId?: string;
  onSend?: (
    text: string,
    helpers: {
      signal: AbortSignal;
      appendDelta: (delta: string) => void;
      appendReasoning: (delta: string) => void;
    },
  ) => Promise<void> | void;
}

/**
 * Lightweight zero-dependency Tone UI chat hook that isolates active streaming deltas
 * in `StreamingTurnStore` so historical message array references remain completely frozen
 * during token streaming, committing to `messages` only on turn completion/stop.
 */
export function useToneAiChat<UI_MESSAGE extends ToneAiSdkUIMessage = ToneAiSdkUIMessage>(
  options: UseToneAiChatOptions<UI_MESSAGE> = {},
) {
  const threadId = options.threadId ?? "default-thread";
  const [messages, setMessages] = React.useState<UI_MESSAGE[]>(() => [
    ...(options.initialMessages ?? []),
  ]);
  const [status, setStatus] = React.useState<ToneAiChatStatus>("ready");
  const [error, setError] = React.useState<Error | null>(null);
  const abortRef = React.useRef<AbortController | null>(null);
  const onSendRef = React.useRef(options.onSend);
  onSendRef.current = options.onSend;

  const streamingStoreRef = React.useRef<StreamingTurnStore | null>(null);
  if (!streamingStoreRef.current) {
    streamingStoreRef.current = new StreamingTurnStore();
  }
  const streamingStore = streamingStoreRef.current;
  const activeStream = useStreamingTurnSnapshot(streamingStore, threadId);

  const toneMessages = React.useMemo(() => fromAiSdkMessages(messages), [messages]);

  const stop = React.useCallback(() => {
    abortRef.current?.abort();
    streamingStore.completeTurn(threadId, "done");
    setStatus("ready");
  }, [streamingStore, threadId]);

  const reset = React.useCallback(() => {
    abortRef.current?.abort();
    streamingStore.clearTurn(threadId);
    setMessages([]);
    setError(null);
    setStatus("ready");
  }, [streamingStore, threadId]);

  const sendMessage = React.useCallback(
    async (text: string) => {
      const trimmed = text.trim();
      if (!trimmed) return;
      abortRef.current?.abort();
      const ctrl = new AbortController();
      abortRef.current = ctrl;

      const userId = `u-${Date.now()}`;
      const assistantId = `a-${Date.now() + 1}`;

      const userMsg = {
        id: userId,
        role: "user",
        parts: [{ type: "text", text: trimmed }],
      } as unknown as UI_MESSAGE;

      setError(null);
      setStatus("submitted");
      setMessages((prev) => [...prev, userMsg]);
      streamingStore.beginTurn(threadId, assistantId);

      const appendPart = (partType: "text" | "reasoning", delta: string) => {
        if (!delta || ctrl.signal.aborted) return;
        setStatus("streaming");
        streamingStore.pushDelta(
          threadId,
          delta,
          partType === "reasoning" ? "reasoning" : "content",
        );
      };

      try {
        await onSendRef.current?.(trimmed, {
          signal: ctrl.signal,
          appendDelta: (delta) => appendPart("text", delta),
          appendReasoning: (delta) => appendPart("reasoning", delta),
        });
        if (!ctrl.signal.aborted) {
          streamingStore.completeTurn(threadId, "done");
          const finalSnap = streamingStore.getSnapshot(threadId);
          const finalContent = finalSnap?.content ?? streamingStore.getBufferedContent(threadId);
          const finalReasoning = finalSnap?.reasoning ?? "";
          const parts: ToneAiSdkMessagePart[] = [];
          if (finalReasoning) parts.push({ type: "reasoning", text: finalReasoning });
          parts.push({ type: "text", text: finalContent });
          const assistantMsg = {
            id: assistantId,
            role: "assistant",
            parts,
          } as unknown as UI_MESSAGE;
          setMessages((prev) => [...prev, assistantMsg]);
          streamingStore.clearTurn(threadId);
          setStatus("ready");
        }
      } catch (err) {
        if (!ctrl.signal.aborted) {
          streamingStore.completeTurn(threadId, "error");
          setError(err instanceof Error ? err : new Error(String(err)));
          setStatus("error");
        }
      }
    },
    [streamingStore, threadId],
  );

  React.useEffect(() => {
    return () => {
      abortRef.current?.abort();
      streamingStore.dispose();
    };
  }, [streamingStore]);

  return {
    messages,
    toneMessages,
    activeStream,
    streamingStore,
    status,
    error,
    isStreaming: status === "streaming" || status === "submitted",
    setMessages,
    sendMessage,
    stop,
    reset,
  };
}
