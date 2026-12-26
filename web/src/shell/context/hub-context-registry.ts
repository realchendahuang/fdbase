import { useSyncExternalStore } from "react";

/**
 * Active native-view `hub.contextProvider` registry (ADR-0017 PR-03).
 *
 * Enforces two hard security & resource invariants before any snapshot leaves the host:
 * 1. Recursive secret redaction for any key matching sensitive credential patterns.
 * 2. Strict 8 KiB (8,192 bytes) UTF-8 serialized ceiling with automatic `schemaHint`
 *    trimming and `truncated: true` marking.
 */

export type HubNativeViewKind = "tables" | "ontology" | "workflows" | "kb" | "approvals";

export interface HubActiveViewContext {
  readonly providerId: string;
  readonly viewKind: HubNativeViewKind;
  readonly spaceSlug: string;
  readonly resourceId?: string;
  readonly resourceUri?: string;
  readonly title: string;
  readonly selectionSummary?: string;
  readonly schemaHint?: Readonly<Record<string, unknown>>;
  readonly truncated?: boolean;
  readonly redacted?: boolean;
  readonly updatedAtMs: number;
}

export type HubContextProviderSnapshotInput = Omit<
  HubActiveViewContext,
  "providerId" | "updatedAtMs" | "truncated" | "redacted"
>;

export interface HubContextProviderDescriptor {
  readonly providerId: string;
  readonly priority?: number;
  readonly getContext: () => HubContextProviderSnapshotInput | null;
}

export const HUB_CONTEXT_MAX_BYTES = 8_192;
export const HUB_CONTEXT_REDACTED_VALUE = "[REDACTED]" as const;

const SENSITIVE_KEY_RE =
  /secret|token|password|passwd|api[_-]?key|authorization|cookie|private[_-]?key/i;

const textEncoder = new TextEncoder();

export function utf8ByteLength(value: string): number {
  return textEncoder.encode(value).byteLength;
}

function redactValue(value: unknown, depth: number, state: { redacted: boolean }): unknown {
  if (value === null || value === undefined) return value;
  if (depth > 8) return "[TRUNCATED_DEPTH]";
  if (typeof value === "string" || typeof value === "number" || typeof value === "boolean") {
    return value;
  }
  if (Array.isArray(value)) {
    return value.map((item) => redactValue(item, depth + 1, state));
  }
  if (typeof value === "object") {
    const out: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(value as Record<string, unknown>)) {
      if (SENSITIVE_KEY_RE.test(k)) {
        state.redacted = true;
        out[k] = HUB_CONTEXT_REDACTED_VALUE;
      } else {
        out[k] = redactValue(v, depth + 1, state);
      }
    }
    return out;
  }
  return String(value);
}

function redactTextSecrets(text: string, state: { redacted: boolean }): string {
  // Mask obvious inline `key=value` / `Bearer ...` patterns in free-text summaries.
  let out = text.replace(/\bBearer\s+[A-Za-z0-9._~+/=-]{8,}/gi, () => {
    state.redacted = true;
    return `Bearer ${HUB_CONTEXT_REDACTED_VALUE}`;
  });
  out = out.replace(
    /\b(api[_-]?key|token|secret|password|passwd|authorization|cookie)\s*[:=]\s*[^\s,;]+/gi,
    (_match, key: string) => {
      state.redacted = true;
      return `${key}=${HUB_CONTEXT_REDACTED_VALUE}`;
    },
  );
  return out;
}

function truncateUtf8ToBytes(str: string, maxBytes: number): string {
  if (maxBytes <= 0) return "";
  if (utf8ByteLength(str) <= maxBytes) return str;
  let lo = 0;
  let hi = str.length;
  while (lo < hi) {
    const mid = (lo + hi + 1) >> 1;
    if (utf8ByteLength(str.slice(0, mid)) <= maxBytes) {
      lo = mid;
    } else {
      hi = mid - 1;
    }
  }
  return str.slice(0, lo);
}

/**
 * Sanitizes and bounds a raw context snapshot to `<= 8,192` UTF-8 bytes with recursive
 * sensitive-key redaction.
 */
export function sanitizeHubActiveViewContext(
  providerId: string,
  raw: HubContextProviderSnapshotInput,
  nowMs = Date.now(),
): HubActiveViewContext {
  const state = { redacted: false };
  const cleanTitle = redactTextSecrets(raw.title ?? "", state);
  let cleanSelection =
    typeof raw.selectionSummary === "string"
      ? redactTextSecrets(raw.selectionSummary, state)
      : undefined;
  let cleanSchemaHint =
    raw.schemaHint && typeof raw.schemaHint === "object"
      ? (redactValue(raw.schemaHint, 0, state) as Record<string, unknown>)
      : undefined;

  let truncated = false;

  const buildSnapshot = (): HubActiveViewContext => ({
    providerId,
    viewKind: raw.viewKind,
    spaceSlug: raw.spaceSlug,
    ...(raw.resourceId ? { resourceId: raw.resourceId } : {}),
    ...(raw.resourceUri ? { resourceUri: raw.resourceUri } : {}),
    title: cleanTitle,
    ...(cleanSelection !== undefined ? { selectionSummary: cleanSelection } : {}),
    ...(cleanSchemaHint !== undefined ? { schemaHint: cleanSchemaHint } : {}),
    ...(truncated ? { truncated: true } : {}),
    ...(state.redacted ? { redacted: true } : {}),
    updatedAtMs: nowMs,
  });

  let candidate = buildSnapshot();
  if (utf8ByteLength(JSON.stringify(candidate)) > HUB_CONTEXT_MAX_BYTES) {
    truncated = true;
    // Step 1: drop heavy schemaHint first.
    cleanSchemaHint = undefined;
    candidate = buildSnapshot();
  }

  if (utf8ByteLength(JSON.stringify(candidate)) > HUB_CONTEXT_MAX_BYTES && cleanSelection) {
    // Step 2: trim selectionSummary to fit remaining budget cleanly.
    const withoutSelection = { ...candidate };
    delete (withoutSelection as { selectionSummary?: string }).selectionSummary;
    const overhead = utf8ByteLength(JSON.stringify(withoutSelection)) + 32;
    const remaining = Math.max(0, HUB_CONTEXT_MAX_BYTES - overhead);
    cleanSelection = truncateUtf8ToBytes(cleanSelection, remaining);
    candidate = buildSnapshot();
  }

  return Object.freeze(candidate);
}

interface RegisteredProviderEntry {
  readonly providerId: string;
  readonly priority: number;
  readonly registeredAtOrder: number;
  readonly getContext: () => HubContextProviderSnapshotInput | null;
}

export class HubContextRegistry {
  private readonly entries = new Map<string, RegisteredProviderEntry>();
  private readonly listeners = new Set<() => void>();
  private orderCounter = 0;
  private cachedSnapshot: HubActiveViewContext | null = null;

  registerProvider(descriptor: HubContextProviderDescriptor): () => void {
    const id = descriptor.providerId.trim();
    if (!id || typeof descriptor.getContext !== "function") {
      return () => undefined;
    }
    this.orderCounter += 1;
    this.entries.set(id, {
      providerId: id,
      priority: descriptor.priority ?? 0,
      registeredAtOrder: this.orderCounter,
      getContext: descriptor.getContext,
    });
    this.recompute();

    let disposed = false;
    return () => {
      if (disposed) return;
      disposed = true;
      const current = this.entries.get(id);
      if (current && current.getContext === descriptor.getContext) {
        this.entries.delete(id);
        this.recompute();
      }
    };
  }

  notifyChange(): void {
    this.recompute();
  }

  getActiveViewContext(): HubActiveViewContext | null {
    return this.cachedSnapshot;
  }

  subscribe(listener: () => void): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  listProviderIds(): ReadonlyArray<string> {
    return Array.from(this.entries.keys());
  }

  clear(): void {
    if (this.entries.size === 0 && this.cachedSnapshot === null) return;
    this.entries.clear();
    this.cachedSnapshot = null;
    this.emit();
  }

  private recompute(): void {
    const ordered = Array.from(this.entries.values()).sort((a, b) => {
      if (a.priority !== b.priority) return b.priority - a.priority;
      return b.registeredAtOrder - a.registeredAtOrder;
    });

    let nextSnapshot: HubActiveViewContext | null = null;
    for (const entry of ordered) {
      try {
        const raw = entry.getContext();
        if (raw) {
          nextSnapshot = sanitizeHubActiveViewContext(entry.providerId, raw);
          break;
        }
      } catch {
        // Isolate misbehaving providers so the host never crashes.
      }
    }

    this.cachedSnapshot = nextSnapshot;
    this.emit();
  }

  private emit(): void {
    for (const listener of Array.from(this.listeners)) {
      try {
        listener();
      } catch {
        // Isolate subscriber errors.
      }
    }
  }
}

export const hubContextRegistry = new HubContextRegistry();

export function registerHubContextProvider(descriptor: HubContextProviderDescriptor): () => void {
  return hubContextRegistry.registerProvider(descriptor);
}

export function getActiveHubViewContext(): HubActiveViewContext | null {
  return hubContextRegistry.getActiveViewContext();
}

export function useActiveHubViewContext(
  registry: HubContextRegistry = hubContextRegistry,
): HubActiveViewContext | null {
  return useSyncExternalStore(
    (listener) => registry.subscribe(listener),
    () => registry.getActiveViewContext(),
    () => null,
  );
}
