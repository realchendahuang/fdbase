/**
 * Controlled same-origin SSE client (`fetch` + `ReadableStream` line parser)
 * shared by Host SDK v1.2.0 (`api.openEventStream`) and `CopilotStreamClient`.
 *
 * Security invariants:
 * - Same-origin `/api/v1/...` paths only (no `..`, no `%2e/%2f`, no external origin).
 * - `credentials: "same-origin"` and `redirect: "manual"` (3xx immediately fails closed).
 * - Automatic `Last-Event-ID` resume + bounded exponential backoff (250ms..5000ms).
 * - Immediate terminal close on `auth_revoked` / `session_revoked` / `kill_switch`.
 */

export interface HostSDKEventStreamFrame {
  readonly id?: string;
  readonly event: string;
  readonly data: string;
}

export interface HostSDKOpenEventStreamOptions {
  readonly lastEventId?: string;
  readonly signal?: AbortSignal;
  readonly maxReconnectAttempts?: number;
  readonly initialRetryDelayMs?: number;
  readonly maxRetryDelayMs?: number;
  readonly fetchImpl?: typeof globalThis.fetch;
  readonly onFrame: (frame: HostSDKEventStreamFrame) => void;
  readonly onGap?: (frame: HostSDKEventStreamFrame) => void;
  readonly onError?: (error: Error, willRetry: boolean) => void;
  readonly onClose?: (reason: "aborted" | "completed" | "revoked" | "error") => void;
}

export interface HostSDKEventStreamHandle {
  readonly close: () => void;
}

const ENCODED_PATH_FORBIDDEN_RE = /%(?:2e|2f|5c|00|0a|0d)/i;
const TERMINAL_REVOCATION_EVENTS = new Set(["auth_revoked", "session_revoked", "kill_switch"]);
const TERMINAL_COMPLETION_EVENTS = new Set(["run.terminal", "done"]);
const GAP_EVENTS = new Set(["stream.gap", "ledger.gap"]);

export const DEFAULT_SSE_MAX_RECONNECT_ATTEMPTS = 5;
export const DEFAULT_SSE_INITIAL_RETRY_MS = 250;
export const DEFAULT_SSE_MAX_RETRY_MS = 5000;

export function validateSameOriginEventStreamPath(rawPath: string): string {
  if (typeof rawPath !== "string") {
    throw new Error("[FDBase SSE] API path must be a string.");
  }
  const trimmed = rawPath.trim();
  if (
    !trimmed.startsWith("/api/v1/") ||
    trimmed.startsWith("//") ||
    trimmed.includes("\\") ||
    trimmed.includes("..") ||
    ENCODED_PATH_FORBIDDEN_RE.test(trimmed)
  ) {
    throw new Error("[FDBase SSE] Only same-origin /api/v1/... paths are permitted.");
  }
  for (let i = 0; i < trimmed.length; i += 1) {
    const code = trimmed.charCodeAt(i);
    if (code <= 0x20 || code === 0x7f) {
      throw new Error("[FDBase SSE] API path contains invalid control characters.");
    }
  }
  return trimmed;
}

export interface SseFrameParserState {
  eventType: string;
  dataLines: string[];
  lastEventId: string | undefined;
  frameId: string | undefined;
  retryMs: number | undefined;
}

export function createSseParserState(initialLastEventId?: string): SseFrameParserState {
  return {
    eventType: "",
    dataLines: [],
    lastEventId: initialLastEventId?.trim() || undefined,
    frameId: undefined,
    retryMs: undefined,
  };
}

/**
 * Feeds raw SSE text lines (without trailing `\r` / `\n`) into the stateful parser
 * and returns any complete frames emitted on blank-line boundaries.
 */
export function parseSseLines(
  lines: ReadonlyArray<string>,
  state: SseFrameParserState,
): HostSDKEventStreamFrame[] {
  const frames: HostSDKEventStreamFrame[] = [];

  for (const rawLine of lines) {
    const line = rawLine.endsWith("\r") ? rawLine.slice(0, -1) : rawLine;

    if (line === "") {
      if (state.dataLines.length > 0 || state.eventType !== "") {
        const frame: HostSDKEventStreamFrame = {
          ...(state.frameId !== undefined ? { id: state.frameId } : {}),
          event: state.eventType || "message",
          data: state.dataLines.join("\n"),
        };
        frames.push(frame);
      }
      state.eventType = "";
      state.dataLines = [];
      state.frameId = undefined;
      continue;
    }

    // Comment / keepalive line (`: ping`)
    if (line.startsWith(":")) {
      continue;
    }

    const colonIdx = line.indexOf(":");
    const field = colonIdx === -1 ? line : line.slice(0, colonIdx);
    let value = colonIdx === -1 ? "" : line.slice(colonIdx + 1);
    if (value.startsWith(" ")) {
      value = value.slice(1);
    }

    switch (field) {
      case "event":
        state.eventType = value;
        break;
      case "data":
        state.dataLines.push(value);
        break;
      case "id":
        if (!value.includes("\0")) {
          state.frameId = value;
          state.lastEventId = value;
        }
        break;
      case "retry": {
        const parsed = Number.parseInt(value, 10);
        if (Number.isFinite(parsed) && parsed >= 0) {
          state.retryMs = parsed;
        }
        break;
      }
      default:
        break;
    }
  }

  return frames;
}

function waitWithAbort(ms: number, signal: AbortSignal): Promise<boolean> {
  if (signal.aborted) return Promise.resolve(false);
  return new Promise<boolean>((resolve) => {
    const timer = setTimeout(() => {
      signal.removeEventListener("abort", onAbort);
      resolve(true);
    }, ms);
    const onAbort = () => {
      clearTimeout(timer);
      resolve(false);
    };
    signal.addEventListener("abort", onAbort, { once: true });
  });
}

function isNonRetryableStatus(status: number): boolean {
  return status === 400 || status === 401 || status === 403 || status === 404 || status === 410;
}

/**
 * Opens a controlled same-origin SSE stream using `fetch` + `ReadableStream`.
 * Supports `Last-Event-ID` continuation, exponential backoff reconnect, and `AbortSignal`.
 */
export function openHostEventStream(
  sameOriginApiPath: string,
  options: HostSDKOpenEventStreamOptions,
): HostSDKEventStreamHandle {
  const safePath = validateSameOriginEventStreamPath(sameOriginApiPath);
  const maxReconnects = Math.max(
    0,
    options.maxReconnectAttempts ?? DEFAULT_SSE_MAX_RECONNECT_ATTEMPTS,
  );
  const initialDelayMs = Math.max(50, options.initialRetryDelayMs ?? DEFAULT_SSE_INITIAL_RETRY_MS);
  const maxDelayMs = Math.max(initialDelayMs, options.maxRetryDelayMs ?? DEFAULT_SSE_MAX_RETRY_MS);
  const fetchFn = options.fetchImpl ?? globalThis.fetch;

  const controller = new AbortController();
  let closed = false;

  const close = () => {
    if (closed) return;
    closed = true;
    controller.abort();
  };

  if (options.signal) {
    if (options.signal.aborted) {
      close();
      options.onClose?.("aborted");
      return Object.freeze({ close });
    }
    options.signal.addEventListener("abort", close, { once: true });
  }

  const parserState = createSseParserState(options.lastEventId);

  void (async () => {
    let attempt = 0;

    while (!closed && !controller.signal.aborted) {
      try {
        const headers: Record<string, string> = {
          Accept: "text/event-stream",
          "Cache-Control": "no-cache",
        };
        if (parserState.lastEventId) {
          headers["Last-Event-ID"] = parserState.lastEventId;
        }

        const response = await fetchFn(safePath, {
          method: "GET",
          headers,
          credentials: "same-origin",
          redirect: "manual",
          signal: controller.signal,
        });

        if (
          response.type === "opaqueredirect" ||
          (response.status >= 300 && response.status < 400)
        ) {
          const err = new Error("[FDBase SSE] Redirect responses are forbidden.");
          options.onError?.(err, false);
          close();
          options.onClose?.("error");
          return;
        }

        if (!response.ok) {
          const err = new Error(`[FDBase SSE] HTTP ${response.status}`);
          if (isNonRetryableStatus(response.status) || attempt >= maxReconnects) {
            options.onError?.(err, false);
            close();
            options.onClose?.("error");
            return;
          }
          options.onError?.(err, true);
          const delay = Math.min(maxDelayMs, initialDelayMs * 2 ** attempt);
          attempt += 1;
          const shouldContinue = await waitWithAbort(delay, controller.signal);
          if (!shouldContinue) {
            options.onClose?.("aborted");
            return;
          }
          continue;
        }

        if (!response.body) {
          const err = new Error("[FDBase SSE] Empty response stream.");
          options.onError?.(err, false);
          close();
          options.onClose?.("error");
          return;
        }

        // Successful stream connection resets reconnect backoff counter.
        attempt = 0;
        const reader = response.body.getReader();
        const decoder = new TextDecoder("utf-8");
        let buffer = "";

        while (!closed && !controller.signal.aborted) {
          const { done, value } = await reader.read();
          if (done) break;
          buffer += decoder.decode(value, { stream: true });
          const parts = buffer.split("\n");
          buffer = parts.pop() ?? "";
          const frames = parseSseLines(parts, parserState);

          for (const frame of frames) {
            if (TERMINAL_REVOCATION_EVENTS.has(frame.event)) {
              options.onFrame(frame);
              close();
              options.onClose?.("revoked");
              return;
            }
            if (GAP_EVENTS.has(frame.event)) {
              options.onGap?.(frame);
            }
            options.onFrame(frame);
            if (TERMINAL_COMPLETION_EVENTS.has(frame.event)) {
              close();
              options.onClose?.("completed");
              return;
            }
          }
        }

        // Flush any trailing line at EOF.
        buffer += decoder.decode();
        if (buffer.length > 0) {
          const trailing = parseSseLines([...buffer.split("\n"), ""], parserState);
          for (const frame of trailing) {
            if (TERMINAL_REVOCATION_EVENTS.has(frame.event)) {
              options.onFrame(frame);
              close();
              options.onClose?.("revoked");
              return;
            }
            if (GAP_EVENTS.has(frame.event)) {
              options.onGap?.(frame);
            }
            options.onFrame(frame);
            if (TERMINAL_COMPLETION_EVENTS.has(frame.event)) {
              close();
              options.onClose?.("completed");
              return;
            }
          }
        }

        if (closed || controller.signal.aborted) {
          options.onClose?.("aborted");
          return;
        }

        // Stream closed cleanly without terminal event -> attempt bounded reconnect.
        if (attempt >= maxReconnects) {
          options.onClose?.("completed");
          return;
        }
        const retryDelay = Math.min(
          maxDelayMs,
          parserState.retryMs ?? initialDelayMs * 2 ** attempt,
        );
        attempt += 1;
        const shouldContinue = await waitWithAbort(retryDelay, controller.signal);
        if (!shouldContinue) {
          options.onClose?.("aborted");
          return;
        }
      } catch (err) {
        if (closed || controller.signal.aborted) {
          options.onClose?.("aborted");
          return;
        }
        const error = err instanceof Error ? err : new Error(String(err));
        const willRetry = attempt < maxReconnects;
        options.onError?.(error, willRetry);
        if (!willRetry) {
          close();
          options.onClose?.("error");
          return;
        }
        const delay = Math.min(maxDelayMs, initialDelayMs * 2 ** attempt);
        attempt += 1;
        const shouldContinue = await waitWithAbort(delay, controller.signal);
        if (!shouldContinue) {
          options.onClose?.("aborted");
          return;
        }
      }
    }
  })();

  return Object.freeze({ close });
}
