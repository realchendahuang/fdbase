import assert from "node:assert/strict";
import { describe, it } from "node:test";

import {
  applyThreadGeneratingEvent,
  BoundedMap,
  buildToolPartKey,
  decideSnapshotApplication,
  isFreshThreadEntrySnapshot,
  isGenuineEntryFetch,
  isOptimisticId,
  isTurnCompletionTransition,
  LEDGER_MAX_ENTRIES,
  resolveSendKey,
  sendKey,
  ThreadStateLedger,
  type LedgerMessage,
  type VanishGuardAlert,
} from "../components/ui/thread-state-ledger.ts";
import {
  APPROVAL_OPTIMISTIC_ROLLBACK_MS,
  APPROVAL_TYPING_GUARD_MS,
  CLARIFY_HOTKEY_IDLE_MS,
  HITSTOP_CONFIRM_MS,
  IME_POST_COMPOSITION_GUARD_MS,
  MENTION_DEBOUNCE_MS,
  STOP_MANUAL_COYOTE_MS,
  STOP_NATURAL_COYOTE_MS,
  STOP_PATIENCE_MS,
  SUBMENU_SAFE_TRIANGLE_MS,
  TONE_UX_TIMINGS,
  TURN_SNAP_FOLD_MS,
  VANISH_GUARD_WINDOW_MS,
} from "../lib/tone-ux-timings.ts";

describe("TONE_UX_TIMINGS constants (ADR-0017 PR-04)", () => {
  it("exports frozen canonical timing constants matching HCI v2.0 spec", () => {
    assert.equal(Object.isFrozen(TONE_UX_TIMINGS), true);
    assert.equal(STOP_MANUAL_COYOTE_MS, 500);
    assert.equal(STOP_NATURAL_COYOTE_MS, 350);
    assert.equal(APPROVAL_TYPING_GUARD_MS, 1500);
    assert.equal(CLARIFY_HOTKEY_IDLE_MS, 1500);
    assert.equal(IME_POST_COMPOSITION_GUARD_MS, 16);
    assert.equal(HITSTOP_CONFIRM_MS, 45);
    assert.equal(APPROVAL_OPTIMISTIC_ROLLBACK_MS, 15_000);
    assert.equal(TURN_SNAP_FOLD_MS, 150);
    assert.equal(MENTION_DEBOUNCE_MS, 120);
    assert.equal(SUBMENU_SAFE_TRIANGLE_MS, 160);
    assert.equal(VANISH_GUARD_WINDOW_MS, 600_000);
    assert.equal(STOP_PATIENCE_MS, 10_000);

    assert.equal(TONE_UX_TIMINGS.STOP_SEND_GUARD_MS, 500);
    assert.equal(TONE_UX_TIMINGS.NATURAL_END_GUARD_MS, 350);
    assert.equal(TONE_UX_TIMINGS.COMPOSER_TYPING_IDLE_MS, 1500);
    assert.equal(TONE_UX_TIMINGS.HITSTOP_MS, 45);
    assert.equal(TONE_UX_TIMINGS.APPROVAL_RPC_TIMEOUT_MS, 15_000);
    assert.equal(TONE_UX_TIMINGS.SUBMENU_COYOTE_GRACE_MS, 160);
  });
});

describe("BoundedMap (L-06 hard memory cap)", () => {
  it("enforces FIFO eviction at LEDGER_MAX_ENTRIES (1000) without evicting on in-place update", () => {
    assert.equal(LEDGER_MAX_ENTRIES, 1000);
    const map = new BoundedMap<string, number>();

    for (let i = 0; i < 1005; i += 1) {
      map.set(`k-${i}`, i);
    }

    assert.equal(map.size, 1000);
    assert.equal(map.has("k-0"), false);
    assert.equal(map.has("k-4"), false);
    assert.equal(map.has("k-5"), true);
    assert.equal(map.get("k-1004"), 1004);

    // Updating an existing key must NOT evict the oldest key.
    map.set("k-500", 9999);
    assert.equal(map.size, 1000);
    assert.equal(map.has("k-5"), true);
    assert.equal(map.get("k-500"), 9999);
  });
});

describe("SendKey & ToolPartKey identity helpers", () => {
  it("resolves stable SendKey across clientSendKey, optimisticId, metadata, and fallback id", () => {
    assert.equal(sendKey, resolveSendKey);
    assert.equal(
      resolveSendKey({ id: "srv-1", clientSendKey: "send-1", optimisticId: "opt-1" }),
      "send-1",
    );
    assert.equal(resolveSendKey({ id: "srv-1", optimisticId: "opt-1" }), "opt-1");
    assert.equal(
      resolveSendKey({ id: "srv-1", metadata: { optimisticId: "opt-meta-1" } }),
      "opt-meta-1",
    );
    assert.equal(resolveSendKey({ id: "srv-1" }), "srv-1");
    assert.equal(isOptimisticId("opt-123"), true);
    assert.equal(isOptimisticId("optimistic-abc"), true);
    assert.equal(isOptimisticId("temp-1"), true);
    assert.equal(isOptimisticId("srv-123"), false);
  });

  it("isolates repeated provider toolCallId (call_0) across runs, messages, and part indices", () => {
    const k1 = buildToolPartKey({
      runId: "run-1",
      messageId: "msg-1",
      partIndex: 0,
      toolCallId: "call_0",
    });
    const k2 = buildToolPartKey({
      runId: "run-1",
      messageId: "msg-2",
      partIndex: 0,
      toolCallId: "call_0",
    });
    const k3 = buildToolPartKey({
      runId: "run-2",
      messageId: "msg-1",
      partIndex: 0,
      toolCallId: "call_0",
    });
    const k4 = buildToolPartKey({
      runId: "run-1",
      messageId: "msg-1",
      partIndex: 1,
      toolCallId: "call_0",
    });

    assert.equal(new Set([k1, k2, k3, k4]).size, 4);
    assert.equal(k1, "run-1:msg-1:0:call_0");
  });
});

describe("ThreadStateLedger L-01 ~ L-10 invariants", () => {
  it("L-01 / L-03: covers all 8 rows of decideSnapshotApplication truth table", () => {
    const cases: Array<{
      isGenuineFetch: boolean;
      isNewChatHandshake: boolean;
      hasLiveState: boolean;
      expected: "reconcile" | "block" | "cache-metadata";
    }> = [
      { isGenuineFetch: true, isNewChatHandshake: true, hasLiveState: true, expected: "reconcile" },
      {
        isGenuineFetch: true,
        isNewChatHandshake: true,
        hasLiveState: false,
        expected: "reconcile",
      },
      {
        isGenuineFetch: true,
        isNewChatHandshake: false,
        hasLiveState: true,
        expected: "reconcile",
      },
      {
        isGenuineFetch: true,
        isNewChatHandshake: false,
        hasLiveState: false,
        expected: "reconcile",
      },
      { isGenuineFetch: false, isNewChatHandshake: true, hasLiveState: true, expected: "block" },
      { isGenuineFetch: false, isNewChatHandshake: true, hasLiveState: false, expected: "block" },
      {
        isGenuineFetch: false,
        isNewChatHandshake: false,
        hasLiveState: true,
        expected: "cache-metadata",
      },
      {
        isGenuineFetch: false,
        isNewChatHandshake: false,
        hasLiveState: false,
        expected: "reconcile",
      },
    ];

    for (const c of cases) {
      assert.equal(
        decideSnapshotApplication({
          isGenuineFetch: c.isGenuineFetch,
          isNewChatHandshake: c.isNewChatHandshake,
          hasLiveState: c.hasLiveState,
        }),
        c.expected,
      );
    }
  });

  it("L-01 / L-03: enforces routeEntryFence freshness and new-chat handshake isolation", () => {
    assert.equal(isFreshThreadEntrySnapshot(1000, undefined), true);
    assert.equal(isFreshThreadEntrySnapshot(1000, 1000), false);
    assert.equal(isFreshThreadEntrySnapshot(999, 1000), false);
    assert.equal(isFreshThreadEntrySnapshot(1001, 1000), true);

    assert.equal(isGenuineEntryFetch({ requestedAt: 1050, entryFence: 1000 }), true);
    assert.equal(
      isGenuineEntryFetch({ requestedAt: 1050, entryFence: 1000, fromCache: true }),
      false,
    );
    assert.equal(isGenuineEntryFetch({ requestedAt: 950, entryFence: 1000 }), false);

    const ledger = new ThreadStateLedger();
    ledger.setRouteEntryFence("t-1", 1000);
    ledger.beginNewChatHandshake("t-1", 1010);
    assert.equal(ledger.isActiveNewChatHandshake("t-1"), true);

    // Newer route fence supersedes older handshake.
    ledger.setRouteEntryFence("t-1", 1020);
    assert.equal(ledger.isActiveNewChatHandshake("t-1"), false);

    ledger.beginNewChatHandshake("t-1", 1030);
    assert.equal(ledger.isActiveNewChatHandshake("t-1"), true);
    ledger.endNewChatHandshake("t-1");
    assert.equal(ledger.isActiveNewChatHandshake("t-1"), false);
  });

  it("L-07 / L-09: executes 4-stage mergeMessageIntoThread and blocks pathDropped resurrection", () => {
    const ledger = new ThreadStateLedger();
    let messages: LedgerMessage[] = [];

    // Append optimistic user message
    messages = ledger.mergeMessageIntoThread(
      messages,
      { id: "opt-u1", clientSendKey: "sk-u1", role: "user", content: "hello", depth: 1 },
      { ts: 100, threadId: "t-1" },
    );
    assert.equal(messages.length, 1);

    // Stage 2: server-confirmed message matches by clientSendKey/optimisticId, keeping stable SendKey
    messages = ledger.mergeMessageIntoThread(
      messages,
      { id: "srv-u1", optimisticId: "opt-u1", role: "user", content: "hello", depth: 1 },
      { ts: 110, threadId: "t-1" },
    );
    assert.equal(messages.length, 1);
    assert.equal(messages[0]?.id, "srv-u1");
    assert.equal(resolveSendKey(messages[0]!), "sk-u1");

    // Stage 1: exact ID match updates content in-place
    messages = ledger.mergeMessageIntoThread(
      messages,
      { id: "srv-u1", role: "user", content: "hello (edited)", depth: 1 },
      { ts: 120, threadId: "t-1" },
    );
    assert.equal(messages.length, 1);
    assert.equal(messages[0]?.content, "hello (edited)");
    assert.equal(resolveSendKey(messages[0]!), "sk-u1");

    // Stage 3: legacy (depth, role) match against optimistic placeholder
    messages = ledger.mergeMessageIntoThread(
      messages,
      { id: "opt-a1", role: "assistant", content: "thinking...", depth: 2 },
      { ts: 130, threadId: "t-1" },
    );
    messages = ledger.mergeMessageIntoThread(
      messages,
      { id: "srv-a1", role: "assistant", content: "final answer", depth: 2 },
      { ts: 140, threadId: "t-1" },
    );
    assert.equal(messages.length, 2);
    assert.equal(messages[1]?.id, "srv-a1");
    assert.equal(resolveSendKey(messages[1]!), "opt-a1");

    // Stage 4: slotId replacement marks replaced ID as pathDropped (L-09)
    messages = ledger.mergeMessageIntoThread(
      messages,
      { id: "msg-slot-v1", slotId: "slot-42", role: "assistant", content: "v1" },
      { ts: 150, threadId: "t-1" },
    );
    messages = ledger.mergeMessageIntoThread(
      messages,
      { id: "msg-slot-v2", slotId: "slot-42", role: "assistant", content: "v2" },
      { ts: 160, threadId: "t-1" },
    );
    assert.equal(messages.length, 3);
    assert.equal(messages[2]?.id, "msg-slot-v2");
    assert.equal(ledger.isPathDropped("msg-slot-v1"), true);
    assert.equal(ledger.getPendingReplacement("slot-42"), "msg-slot-v2");

    // Attempting to resurrect the dropped v1 message is ignored
    const afterResurrect = ledger.mergeMessageIntoThread(
      messages,
      { id: "msg-slot-v1", slotId: "slot-42", role: "assistant", content: "stale v1" },
      { ts: 170, threadId: "t-1" },
    );
    assert.deepEqual(
      afterResurrect.map((m) => m.id),
      ["srv-u1", "srv-a1", "msg-slot-v2"],
    );
  });

  it("L-02 / L-04 / L-05: reconcileSnapshot preserves un-tombstoned live messages in-place before subsequent anchor and honors tombstones", () => {
    const ledger = new ThreadStateLedger();
    const prev: LedgerMessage[] = [
      { id: "m1", role: "user", content: "q1" },
      { id: "m2", role: "assistant", content: "live-middle-reply" },
      { id: "m3", role: "user", content: "q2" },
      { id: "m4", role: "assistant", content: "deleted-reply" },
    ];
    ledger.markLiveWrite("m1", 1000, "t-1");
    ledger.markLiveWrite("m2", 1010, "t-1");
    ledger.markLiveWrite("m3", 1020, "t-1");
    ledger.addTombstone("m4", 1030);

    // Server snapshot omits m2 (lagging replica) and still includes tombstoned m4, plus stale text for m3
    const snapshot: LedgerMessage[] = [
      { id: "m1", role: "user", content: "q1" },
      { id: "m3", role: "user", content: "stale-q2" },
      { id: "m4", role: "assistant", content: "deleted-reply" },
    ];

    // requestedAt (1015) <= lastLiveWriteAt (1020) -> stale snapshot
    const result = ledger.reconcileSnapshot(prev, snapshot, 1015, {
      threadId: "t-1",
      nowMs: 1050,
    });

    assert.equal(result.staleSnapshot, true);
    // m2 MUST be re-inserted right before anchor m3 (index 1), NOT appended to tail!
    assert.deepEqual(
      result.messages.map((m) => m.id),
      ["m1", "m2", "m3"],
    );
    // m3 was written at 1020 > requestedAt 1015 -> newer live content preserved
    assert.equal(result.messages[2]?.content, "q2");
    assert.deepEqual(result.recoveredIds, ["m2"]);
    assert.equal(result.droppedTombstonedIds.includes("m4"), true);
  });

  it("L-08: VanishGuard triggers self-healing alert within 10m window and stays silent after 10m", () => {
    const alerts: VanishGuardAlert[] = [];
    const ledger = new ThreadStateLedger({
      onVanishAlert: (a) => alerts.push(a),
    });

    const prev: LedgerMessage[] = [
      { id: "m1", role: "user", content: "hello" },
      { id: "m2", role: "assistant", content: "important response" },
    ];
    ledger.markLiveWrite("m1", 10_000, "t-1");
    ledger.markLiveWrite("m2", 10_000, "t-1");

    // Within 10-minute window (at +5 minutes)
    const within = ledger.reconcileSnapshot(
      prev,
      [{ id: "m1", role: "user", content: "hello" }],
      20_000,
      {
        threadId: "t-1",
        nowMs: 10_000 + 300_000,
      },
    );
    assert.deepEqual(
      within.messages.map((m) => m.id),
      ["m1", "m2"],
    );
    assert.equal(alerts.length, 1);
    assert.deepEqual(alerts[0]?.missingIds, ["m2"]);

    // After 10-minute window (at +10m + 1ms) -> still preserved without tombstone, no VanishGuard alert
    const afterWindow = ledger.reconcileSnapshot(
      prev,
      [{ id: "m1", role: "user", content: "hello" }],
      20_000,
      {
        threadId: "t-1",
        nowMs: 10_000 + VANISH_GUARD_WINDOW_MS + 1,
      },
    );
    assert.deepEqual(
      afterWindow.messages.map((m) => m.id),
      ["m1", "m2"],
    );
    assert.equal(alerts.length, 1);
  });

  it("L-10: reason === 'reset' never fires turn-completion side effects", () => {
    let completions = 0;
    let resets = 0;

    assert.equal(
      isTurnCompletionTransition({ threadId: "t-1", isGenerating: false, reason: "reset" }, true),
      false,
    );
    assert.equal(
      isTurnCompletionTransition(
        { threadId: "t-1", isGenerating: false, reason: "completed" },
        true,
      ),
      true,
    );

    const resetResult = applyThreadGeneratingEvent(
      { threadId: "t-1", isGenerating: false, reason: "reset" },
      true,
      {
        onTurnComplete: () => {
          completions += 1;
        },
        onReset: () => {
          resets += 1;
        },
      },
    );
    assert.deepEqual(resetResult, {
      nextGenerating: false,
      completedTurn: false,
      wasReset: true,
    });
    assert.equal(completions, 0);
    assert.equal(resets, 1);

    const doneResult = applyThreadGeneratingEvent(
      { threadId: "t-1", isGenerating: false, reason: "completed" },
      true,
      {
        onTurnComplete: () => {
          completions += 1;
        },
        onReset: () => {
          resets += 1;
        },
      },
    );
    assert.deepEqual(doneResult, {
      nextGenerating: false,
      completedTurn: true,
      wasReset: false,
    });
    assert.equal(completions, 1);
    assert.equal(resets, 1);
  });
});
