/**
 * Cross-platform Golden Thread State Ledger (ADR-0017 PR-04, L-01 ~ L-10).
 *
 * Pure TypeScript module with zero third-party dependencies so it can be shared
 * across Web, Desktop, and unit test runtimes (Node + Vitest).
 */

import { VANISH_GUARD_WINDOW_MS } from "../../lib/tone-ux-timings.ts";

/** Hard memory ceiling for every internal tracking map in ThreadStateLedger. */
export const LEDGER_MAX_ENTRIES = 1000;

const OPTIMISTIC_ID_PREFIXES = [
  "optimistic-",
  "optimistic_",
  "opt-",
  "opt_",
  "temp-",
  "temp_",
  "tmp-",
  "tmp_",
  "local-",
  "local_",
  "outbox-",
  "outbox_",
  "client-",
] as const;

/**
 * Bounded FIFO Map that never grows past `maxEntries`.
 * Updating an existing key preserves its entry without evicting other keys.
 */
export class BoundedMap<K, V> {
  private readonly store = new Map<K, V>();
  readonly maxEntries: number;

  constructor(maxEntries = LEDGER_MAX_ENTRIES) {
    if (!Number.isInteger(maxEntries) || maxEntries < 1) {
      throw new RangeError(`BoundedMap maxEntries must be a positive integer, got ${maxEntries}`);
    }
    this.maxEntries = maxEntries;
  }

  get size(): number {
    return this.store.size;
  }

  has(key: K): boolean {
    return this.store.has(key);
  }

  get(key: K): V | undefined {
    return this.store.get(key);
  }

  set(key: K, value: V): this {
    if (!this.store.has(key) && this.store.size >= this.maxEntries) {
      const oldest = this.store.keys().next();
      if (!oldest.done) {
        this.store.delete(oldest.value);
      }
    }
    this.store.set(key, value);
    return this;
  }

  delete(key: K): boolean {
    return this.store.delete(key);
  }

  clear(): void {
    this.store.clear();
  }

  keys(): IterableIterator<K> {
    return this.store.keys();
  }

  values(): IterableIterator<V> {
    return this.store.values();
  }

  entries(): IterableIterator<[K, V]> {
    return this.store.entries();
  }

  [Symbol.iterator](): IterableIterator<[K, V]> {
    return this.store[Symbol.iterator]();
  }
}

export interface LedgerMessageMetadata {
  optimisticId?: string;
  clientSendKey?: string;
  [key: string]: unknown;
}

export interface LedgerMessage {
  id: string;
  role: string;
  content?: string;
  createdAt?: string | number;
  updatedAt?: string | number;
  parentId?: string | null;
  depth?: number;
  slotId?: string;
  clientSendKey?: string;
  optimisticId?: string;
  metadata?: LedgerMessageMetadata;
  [key: string]: unknown;
}

export type SendKeyLike = Pick<LedgerMessage, "id" | "clientSendKey" | "optimisticId" | "metadata">;

/** Returns true if an ID looks like a client-side optimistic placeholder. */
export function isOptimisticId(id: string | undefined | null): boolean {
  if (!id) return false;
  const lower = id.toLowerCase();
  return OPTIMISTIC_ID_PREFIXES.some((prefix) => lower.startsWith(prefix));
}

/**
 * Stable React key & deduplication identifier for a message across
 * optimistic -> server-confirmed ID promotion.
 */
export function resolveSendKey(msg: SendKeyLike): string {
  const direct = msg.clientSendKey?.trim();
  if (direct) return direct;
  const opt = msg.optimisticId?.trim();
  if (opt) return opt;
  const metaSendKey = msg.metadata?.clientSendKey?.trim();
  if (metaSendKey) return metaSendKey;
  const metaOpt = msg.metadata?.optimisticId?.trim();
  if (metaOpt) return metaOpt;
  return msg.id;
}

/** Alias matching ADR-0017 SendKey naming. */
export const sendKey = resolveSendKey;

export interface ToolPartKeyInput {
  runId?: string | null;
  messageId?: string | null;
  partIndex?: number | null;
  toolCallId?: string | null;
}

/**
 * Composite key for tool call parts so repeated provider-local IDs (e.g. `call_0`)
 * across different runs, messages, or part positions never collide.
 */
export function buildToolPartKey(input: ToolPartKeyInput): string {
  const run = input.runId?.trim() || "run";
  const msg = input.messageId?.trim() || "msg";
  const idx =
    typeof input.partIndex === "number" && Number.isFinite(input.partIndex)
      ? Math.max(0, Math.trunc(input.partIndex))
      : 0;
  const call = input.toolCallId?.trim() || "part";
  return `${run}:${msg}:${idx}:${call}`;
}

export type SnapshotDecision = "reconcile" | "block" | "cache-metadata";

export interface SnapshotDecisionInput {
  isGenuineFetch: boolean;
  isNewChatHandshake: boolean;
  hasLiveState: boolean;
}

/**
 * L-01 / L-03 8-row truth table deciding how an incoming snapshot should be applied:
 * 1. Genuine fresh network fetch -> always `"reconcile"`
 * 2. Non-genuine fetch during active new-chat handshake -> `"block"`
 * 3. Non-genuine fetch when thread already has live state -> `"cache-metadata"`
 * 4. Cold load with no live state and no handshake -> `"reconcile"`
 */
export function decideSnapshotApplication(input: SnapshotDecisionInput): SnapshotDecision {
  if (input.isGenuineFetch) return "reconcile";
  if (input.isNewChatHandshake) return "block";
  if (input.hasLiveState) return "cache-metadata";
  return "reconcile";
}

/**
 * L-01: A thread-entry snapshot is fresh only if its fetch started strictly after
 * the route entry fence timestamp.
 */
export function isFreshThreadEntrySnapshot(
  fetchedAt: number,
  entryFence: number | undefined,
): boolean {
  if (entryFence === undefined) return true;
  return fetchedAt > entryFence;
}

export interface GenuineEntryFetchInput {
  requestedAt: number;
  entryFence?: number;
  fromCache?: boolean;
}

/**
 * L-01: Returns true only for non-cached network fetches initiated after the route entry fence.
 */
export function isGenuineEntryFetch(input: GenuineEntryFetchInput): boolean {
  if (input.fromCache) return false;
  return isFreshThreadEntrySnapshot(input.requestedAt, input.entryFence);
}

export type ThreadGeneratingReason =
  | "start"
  | "stream"
  | "completed"
  | "stopped"
  | "error"
  | "reset";

export interface ThreadGeneratingEvent {
  threadId: string;
  isGenerating: boolean;
  reason?: ThreadGeneratingReason;
}

export interface ThreadGeneratingHooks {
  onTurnComplete?: (event: ThreadGeneratingEvent) => void;
  onReset?: (event: ThreadGeneratingEvent) => void;
}

export interface ThreadGeneratingResult {
  nextGenerating: boolean;
  completedTurn: boolean;
  wasReset: boolean;
}

/**
 * L-10: Determines whether a generating-state transition represents a genuine
 * turn completion. `reason === "reset"` (e.g. switching threads or clearing state)
 * MUST NEVER trigger turn-completion side effects (sounds, auto-scroll, fold, etc.).
 */
export function isTurnCompletionTransition(
  event: ThreadGeneratingEvent,
  wasGenerating: boolean,
): boolean {
  if (!wasGenerating || event.isGenerating) return false;
  if (event.reason === "reset") return false;
  return true;
}

/**
 * Applies a thread generating event and fires `onTurnComplete` only on real completions.
 */
export function applyThreadGeneratingEvent(
  event: ThreadGeneratingEvent,
  wasGenerating: boolean,
  hooks?: ThreadGeneratingHooks,
): ThreadGeneratingResult {
  if (event.reason === "reset") {
    hooks?.onReset?.(event);
    return { nextGenerating: false, completedTurn: false, wasReset: true };
  }
  const completedTurn = isTurnCompletionTransition(event, wasGenerating);
  if (completedTurn) {
    hooks?.onTurnComplete?.(event);
  }
  return {
    nextGenerating: event.isGenerating,
    completedTurn,
    wasReset: false,
  };
}

export interface VanishGuardAlert {
  threadId?: string;
  missingIds: string[];
  recoveredIds: string[];
  requestedAt: number;
  detectedAt: number;
}

export interface ThreadStateLedgerOptions {
  maxEntries?: number;
  vanishGuardWindowMs?: number;
  now?: () => number;
  onVanishAlert?: (alert: VanishGuardAlert) => void;
}

export interface MergeMessageOptions {
  ts?: number;
  threadId?: string;
}

export interface ReconcileSnapshotOptions {
  threadId?: string;
  nowMs?: number;
}

export interface ReconcileSnapshotResult<T extends LedgerMessage> {
  messages: T[];
  recoveredIds: string[];
  droppedTombstonedIds: string[];
  staleSnapshot: boolean;
}

function preserveStableIdentity<T extends LedgerMessage>(existing: T, incoming: T): T {
  const existingKey =
    existing.clientSendKey ??
    existing.optimisticId ??
    existing.metadata?.clientSendKey ??
    existing.metadata?.optimisticId;
  const incomingKey =
    incoming.clientSendKey ??
    incoming.optimisticId ??
    incoming.metadata?.clientSendKey ??
    incoming.metadata?.optimisticId;
  const stableSendKey =
    existingKey ?? incomingKey ?? (isOptimisticId(existing.id) ? existing.id : undefined);

  if (!stableSendKey) {
    return incoming;
  }

  return {
    ...incoming,
    clientSendKey: incoming.clientSendKey ?? stableSendKey,
    ...(existing.optimisticId && !incoming.optimisticId
      ? { optimisticId: existing.optimisticId }
      : {}),
  };
}

function messagesShareIdentity(a: LedgerMessage, b: LedgerMessage): boolean {
  if (a.id === b.id) return true;
  const keyA = resolveSendKey(a);
  const keyB = resolveSendKey(b);
  if (keyA === keyB) return true;
  if (a.id === keyB || b.id === keyA) return true;
  if (a.slotId && b.slotId && a.slotId === b.slotId) return true;
  return false;
}

/**
 * Stateful ledger enforcing L-01 ~ L-10 invariants for a chat thread or thread registry.
 */
export class ThreadStateLedger {
  readonly maxEntries: number;
  readonly vanishGuardWindowMs: number;
  private readonly nowFn: () => number;
  private readonly onVanishAlert?: (alert: VanishGuardAlert) => void;

  private readonly liveWrites: BoundedMap<string, number>;
  private readonly threadLiveWrites: BoundedMap<string, number>;
  private readonly tombstones: BoundedMap<string, number>;
  private readonly droppedPaths: BoundedMap<string, number>;
  private readonly pendingReplacements: BoundedMap<string, string>;
  private readonly routeEntryFences: BoundedMap<string, number>;
  private readonly newChatHandshakes: BoundedMap<string, number>;
  private lastLiveWriteAt = 0;

  constructor(options: ThreadStateLedgerOptions = {}) {
    this.maxEntries = options.maxEntries ?? LEDGER_MAX_ENTRIES;
    this.vanishGuardWindowMs = options.vanishGuardWindowMs ?? VANISH_GUARD_WINDOW_MS;
    this.nowFn = options.now ?? (() => Date.now());
    this.onVanishAlert = options.onVanishAlert;

    this.liveWrites = new BoundedMap<string, number>(this.maxEntries);
    this.threadLiveWrites = new BoundedMap<string, number>(this.maxEntries);
    this.tombstones = new BoundedMap<string, number>(this.maxEntries);
    this.droppedPaths = new BoundedMap<string, number>(this.maxEntries);
    this.pendingReplacements = new BoundedMap<string, string>(this.maxEntries);
    this.routeEntryFences = new BoundedMap<string, number>(this.maxEntries);
    this.newChatHandshakes = new BoundedMap<string, number>(this.maxEntries);
  }

  markLiveWrite(messageId: string, ts = this.nowFn(), threadId?: string): void {
    const prev = this.liveWrites.get(messageId) ?? 0;
    const nextTs = Math.max(prev, ts);
    this.liveWrites.set(messageId, nextTs);
    if (nextTs > this.lastLiveWriteAt) {
      this.lastLiveWriteAt = nextTs;
    }
    if (threadId) {
      const prevThreadTs = this.threadLiveWrites.get(threadId) ?? 0;
      this.threadLiveWrites.set(threadId, Math.max(prevThreadTs, nextTs));
    }
  }

  getLiveWriteAt(messageId: string): number | undefined {
    return this.liveWrites.get(messageId);
  }

  getLastLiveWriteAt(threadId?: string): number {
    if (threadId) {
      return this.threadLiveWrites.get(threadId) ?? 0;
    }
    return this.lastLiveWriteAt;
  }

  addTombstone(messageId: string, ts = this.nowFn()): void {
    this.tombstones.set(messageId, ts);
  }

  isTombstoned(messageId: string): boolean {
    return this.tombstones.has(messageId);
  }

  markPathDropped(idOrSlot: string, ts = this.nowFn()): void {
    this.droppedPaths.set(idOrSlot, ts);
  }

  isPathDropped(idOrSlot: string): boolean {
    return this.droppedPaths.has(idOrSlot);
  }

  markPendingReplacement(slotId: string, replacementId: string): void {
    this.pendingReplacements.set(slotId, replacementId);
  }

  getPendingReplacement(slotId: string): string | undefined {
    return this.pendingReplacements.get(slotId);
  }

  setRouteEntryFence(threadId: string, ts = this.nowFn()): void {
    this.routeEntryFences.set(threadId, ts);
  }

  getRouteEntryFence(threadId: string): number | undefined {
    return this.routeEntryFences.get(threadId);
  }

  beginNewChatHandshake(threadId: string, ts = this.nowFn()): void {
    this.newChatHandshakes.set(threadId, ts);
  }

  endNewChatHandshake(threadId: string): void {
    this.newChatHandshakes.delete(threadId);
  }

  /**
   * L-03: True while a new-chat handshake is active for `threadId` and not superseded
   * by a newer route entry fence.
   */
  isActiveNewChatHandshake(threadId: string, entryFence?: number): boolean {
    const startedAt = this.newChatHandshakes.get(threadId);
    if (startedAt === undefined) return false;
    const fence = entryFence ?? this.routeEntryFences.get(threadId);
    if (fence !== undefined && startedAt < fence) return false;
    return true;
  }

  /**
   * L-07 / L-09: 4-stage deduplicated message merge into a thread:
   * 1. Exact `id` match
   * 2. `clientSendKey` / `optimisticId` match (preserving stable React key)
   * 3. Legacy `(depth, role)` match against an optimistic placeholder
   * 4. `slotId` replacement (marking replaced message ID as `pathDropped`)
   */
  mergeMessageIntoThread<T extends LedgerMessage>(
    prev: readonly T[],
    incoming: T,
    options: MergeMessageOptions = {},
  ): T[] {
    const ts = options.ts ?? this.nowFn();
    const threadId = options.threadId;

    if (this.isTombstoned(incoming.id) || this.isPathDropped(incoming.id)) {
      return prev.slice();
    }

    const incomingKey = resolveSendKey(incoming);

    // Stage 1: Exact ID match
    const exactIdx = prev.findIndex((m) => m.id === incoming.id);
    if (exactIdx !== -1) {
      const next = prev.slice();
      next[exactIdx] = preserveStableIdentity(prev[exactIdx], incoming);
      this.markLiveWrite(incoming.id, ts, threadId);
      this.markLiveWrite(resolveSendKey(next[exactIdx]), ts, threadId);
      return next;
    }

    // Stage 2: optimisticId / clientSendKey match
    const sendKeyIdx = prev.findIndex((m) => {
      const existingKey = resolveSendKey(m);
      return (
        existingKey === incomingKey ||
        m.id === incomingKey ||
        incoming.id === existingKey ||
        (incoming.optimisticId !== undefined && m.id === incoming.optimisticId) ||
        (incoming.metadata?.optimisticId !== undefined && m.id === incoming.metadata.optimisticId)
      );
    });
    if (sendKeyIdx !== -1) {
      const next = prev.slice();
      next[sendKeyIdx] = preserveStableIdentity(prev[sendKeyIdx], incoming);
      this.markLiveWrite(incoming.id, ts, threadId);
      this.markLiveWrite(resolveSendKey(next[sendKeyIdx]), ts, threadId);
      return next;
    }

    // Stage 3: Legacy (depth, role) match against an optimistic placeholder
    if (typeof incoming.depth === "number") {
      const legacyIdx = prev.findIndex(
        (m) => m.depth === incoming.depth && m.role === incoming.role && isOptimisticId(m.id),
      );
      if (legacyIdx !== -1) {
        const next = prev.slice();
        next[legacyIdx] = preserveStableIdentity(prev[legacyIdx], incoming);
        this.markLiveWrite(incoming.id, ts, threadId);
        this.markLiveWrite(resolveSendKey(next[legacyIdx]), ts, threadId);
        return next;
      }
    }

    // Stage 4: slotId replacement (L-09)
    if (incoming.slotId) {
      const slotIdx = prev.findIndex(
        (m) => m.slotId === incoming.slotId || m.id === incoming.slotId,
      );
      if (slotIdx !== -1) {
        const replaced = prev[slotIdx];
        if (replaced.id !== incoming.id) {
          this.markPathDropped(replaced.id, ts);
          this.markPendingReplacement(incoming.slotId, incoming.id);
        }
        const next = prev.slice();
        next[slotIdx] = preserveStableIdentity(replaced, incoming);
        this.markLiveWrite(incoming.id, ts, threadId);
        this.markLiveWrite(resolveSendKey(next[slotIdx]), ts, threadId);
        return next;
      }
    }

    // New message append
    this.markLiveWrite(incoming.id, ts, threadId);
    this.markLiveWrite(incomingKey, ts, threadId);
    return [...prev, incoming];
  }

  /**
   * L-02 / L-04 / L-05 / L-06 / L-08 / L-09:
   * Reconciles a server snapshot against local live state:
   * - Filters tombstoned & path-dropped messages from the snapshot.
   * - Never deletes live local messages lacking explicit tombstone / pathDropped proof.
   * - Never overwrites a message whose live write timestamp is newer than `requestedAt`.
   * - Re-inserts missing live messages in-place right before their subsequent anchor in `prev`.
   * - Fires `onVanishAlert` when a recently written live message (within 10m VanishGuard window)
   *   disappears from the snapshot and is self-healed.
   */
  reconcileSnapshot<T extends LedgerMessage>(
    prev: readonly T[],
    snapshot: readonly T[],
    requestedAt: number,
    options: ReconcileSnapshotOptions = {},
  ): ReconcileSnapshotResult<T> {
    const nowMs = options.nowMs ?? this.nowFn();
    const threadId = options.threadId;
    const threadWatermark = this.getLastLiveWriteAt(threadId);
    const staleSnapshot = requestedAt <= threadWatermark;

    const droppedTombstonedIds: string[] = [];
    const reconciled: T[] = [];

    for (const snapMsg of snapshot) {
      if (this.isTombstoned(snapMsg.id) || this.isPathDropped(snapMsg.id)) {
        if (!droppedTombstonedIds.includes(snapMsg.id)) {
          droppedTombstonedIds.push(snapMsg.id);
        }
        continue;
      }

      const prevMatch = prev.find((p) => messagesShareIdentity(p, snapMsg));
      if (prevMatch) {
        const prevWriteAt =
          this.liveWrites.get(prevMatch.id) ?? this.liveWrites.get(resolveSendKey(prevMatch)) ?? 0;
        if (prevWriteAt > requestedAt) {
          // Stale snapshot must not regress newer live state, but promote server ID if optimistic.
          const promoted = isOptimisticId(prevMatch.id)
            ? ({
                ...prevMatch,
                id: snapMsg.id,
                clientSendKey: resolveSendKey(prevMatch),
              } as T)
            : prevMatch;
          reconciled.push(promoted);
        } else {
          reconciled.push(preserveStableIdentity(prevMatch, snapMsg));
        }
      } else {
        reconciled.push(snapMsg);
      }
    }

    const recoveredIds: string[] = [];
    const vanishedIds: string[] = [];

    // Inspect local prev messages that were omitted by the snapshot.
    for (let i = 0; i < prev.length; i += 1) {
      const localMsg = prev[i];
      if (this.isTombstoned(localMsg.id) || this.isPathDropped(localMsg.id)) {
        if (!droppedTombstonedIds.includes(localMsg.id)) {
          droppedTombstonedIds.push(localMsg.id);
        }
        continue;
      }

      const alreadyPresent = reconciled.some((r) => messagesShareIdentity(r, localMsg));
      if (alreadyPresent) continue;

      // Without tombstone/pathDropped proof, preserve local message in-place (L-02 / L-04 / L-05).
      let insertAt = -1;

      // Find first subsequent message in `prev` that is present in `reconciled` -> insert immediately before it.
      for (let j = i + 1; j < prev.length; j += 1) {
        const nextAnchor = prev[j];
        const anchorIdx = reconciled.findIndex((r) => messagesShareIdentity(r, nextAnchor));
        if (anchorIdx !== -1) {
          insertAt = anchorIdx;
          break;
        }
      }

      // Fallback: find nearest preceding message in `prev` present in `reconciled` -> insert right after it.
      if (insertAt === -1) {
        for (let j = i - 1; j >= 0; j -= 1) {
          const prevAnchor = prev[j];
          const anchorIdx = reconciled.findIndex((r) => messagesShareIdentity(r, prevAnchor));
          if (anchorIdx !== -1) {
            insertAt = anchorIdx + 1;
            break;
          }
        }
      }

      if (insertAt === -1) {
        reconciled.push(localMsg);
      } else {
        reconciled.splice(insertAt, 0, localMsg);
      }

      recoveredIds.push(localMsg.id);

      const writeAt =
        this.liveWrites.get(localMsg.id) ?? this.liveWrites.get(resolveSendKey(localMsg));
      if (
        writeAt !== undefined &&
        nowMs >= writeAt &&
        nowMs - writeAt <= this.vanishGuardWindowMs
      ) {
        vanishedIds.push(localMsg.id);
      }
    }

    if (vanishedIds.length > 0 && this.onVanishAlert) {
      this.onVanishAlert({
        threadId,
        missingIds: vanishedIds,
        recoveredIds,
        requestedAt,
        detectedAt: nowMs,
      });
    }

    return {
      messages: reconciled,
      recoveredIds,
      droppedTombstonedIds,
      staleSnapshot,
    };
  }
}
