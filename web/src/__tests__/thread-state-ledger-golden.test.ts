import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";

import {
  applyThreadGeneratingEvent,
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
  type SendKeyLike,
  type SnapshotDecision,
  type ThreadGeneratingEvent,
  type ToolPartKeyInput,
  type VanishGuardAlert,
} from "../components/ui/thread-state-ledger.ts";
import { VANISH_GUARD_WINDOW_MS } from "../lib/tone-ux-timings.ts";

const THIS_DIR = path.dirname(fileURLToPath(import.meta.url));
const GOLDEN_PATH = path.resolve(
  THIS_DIR,
  "../../../docs/contracts/mobile/thread-state-ledger-golden.json",
);

interface GoldenSpec {
  schema_version: string;
  constants: {
    ledger_max_entries: number;
    vanish_guard_window_ms: number;
    pending_replacement_ttl_ms: number;
    tool_part_key_separator: string;
  };
  truth_table_cases: Array<{
    id: string;
    input: { isGenuineFetch: boolean; hasLiveState: boolean; isNewChatHandshake: boolean };
    expected: SnapshotDecision;
  }>;
  entry_fetch_cases: Array<{
    id: string;
    input: { requestedAt: number; entryFence?: number; fromCache?: boolean };
    expectedFresh: boolean;
    expectedGenuine: boolean;
  }>;
  send_key_cases: Array<{
    id: string;
    input?: SendKeyLike;
    beforeClaim?: SendKeyLike;
    afterClaim?: SendKeyLike;
    expected: string;
    expectedOptimisticBefore?: boolean;
    expectedOptimisticAfter?: boolean;
  }>;
  tool_part_key_cases: Array<{
    id: string;
    input: ToolPartKeyInput;
    expected: string;
  }>;
  generating_event_cases: Array<{
    id: string;
    wasGenerating: boolean;
    event: ThreadGeneratingEvent;
    expect: {
      nextGenerating: boolean;
      completedTurn: boolean;
      wasReset: boolean;
      turnFinishedCount: number;
      resetCount: number;
    };
  }>;
  scenarios: Array<{
    id: string;
    invariant: string;
    thread_id: string;
    entry_fence_ms: number;
    steps: Array<Record<string, unknown>>;
    expect: {
      message_ids: string[];
      send_keys?: string[];
      contents_by_id?: Record<string, string>;
      held_message_ids?: string[];
      dropped_tombstoned_ids?: string[];
      path_dropped_ids?: string[];
      stale_snapshot?: boolean;
      vanish_incident?: boolean;
      vanish_missing_ids?: string[];
      is_generating?: boolean;
      turn_finished_count?: number;
      reset_count?: number;
    };
  }>;
}

const golden: GoldenSpec = JSON.parse(readFileSync(GOLDEN_PATH, "utf8"));

describe("ThreadStateLedger cross-platform Golden vectors (docs/contracts/mobile/thread-state-ledger-golden.json)", () => {
  it("matches schema version and canonical ledger constants", () => {
    assert.equal(golden.schema_version, "fdbase.ledger.golden/v1");
    assert.equal(golden.constants.ledger_max_entries, LEDGER_MAX_ENTRIES);
    assert.equal(golden.constants.vanish_guard_window_ms, VANISH_GUARD_WINDOW_MS);
    assert.equal(golden.constants.pending_replacement_ttl_ms, 300_000);
  });

  it("L-01: passes all 8 rows of decideSnapshotApplication truth table", () => {
    assert.equal(golden.truth_table_cases.length, 8);
    for (const tc of golden.truth_table_cases) {
      assert.equal(decideSnapshotApplication(tc.input), tc.expected, tc.id);
    }
  });

  it("L-06: passes all entry-fence freshness & genuine fetch boundary cases", () => {
    for (const tc of golden.entry_fetch_cases) {
      assert.equal(
        isFreshThreadEntrySnapshot(tc.input.requestedAt, tc.input.entryFence),
        tc.expectedFresh,
        `${tc.id} (fresh)`,
      );
      assert.equal(isGenuineEntryFetch(tc.input), tc.expectedGenuine, `${tc.id} (genuine)`);
    }
  });

  it("L-08: preserves SendKey identity across optimistic / local_user / outbox claim", () => {
    assert.equal(sendKey, resolveSendKey);
    for (const tc of golden.send_key_cases) {
      if (tc.input) {
        assert.equal(resolveSendKey(tc.input), tc.expected, tc.id);
      }
      if (tc.beforeClaim && tc.afterClaim) {
        assert.equal(resolveSendKey(tc.beforeClaim), tc.expected, `${tc.id} beforeClaim`);
        assert.equal(resolveSendKey(tc.afterClaim), tc.expected, `${tc.id} afterClaim`);
        if (tc.expectedOptimisticBefore !== undefined) {
          assert.equal(
            isOptimisticId(tc.beforeClaim.id),
            tc.expectedOptimisticBefore,
            `${tc.id} optimisticBefore`,
          );
        }
        if (tc.expectedOptimisticAfter !== undefined) {
          assert.equal(
            isOptimisticId(tc.afterClaim.id),
            tc.expectedOptimisticAfter,
            `${tc.id} optimisticAfter`,
          );
        }
      }
    }
  });

  it("L-12: passes 4-tuple buildToolPartKey cross-turn call_0 isolation vectors", () => {
    for (const tc of golden.tool_part_key_cases) {
      assert.equal(buildToolPartKey(tc.input), tc.expected, tc.id);
    }
  });

  it("L-09: suppresses completion side effects on reason === reset", () => {
    for (const tc of golden.generating_event_cases) {
      let turnFinishedCount = 0;
      let resetCount = 0;
      const res = applyThreadGeneratingEvent(tc.event, tc.wasGenerating, {
        onTurnComplete: () => {
          turnFinishedCount += 1;
        },
        onReset: () => {
          resetCount += 1;
        },
      });
      assert.equal(
        isTurnCompletionTransition(tc.event, tc.wasGenerating),
        tc.expect.completedTurn,
        `${tc.id} isTurnCompletionTransition`,
      );
      assert.equal(res.nextGenerating, tc.expect.nextGenerating, `${tc.id} nextGenerating`);
      assert.equal(res.completedTurn, tc.expect.completedTurn, `${tc.id} completedTurn`);
      assert.equal(res.wasReset, tc.expect.wasReset, `${tc.id} wasReset`);
      assert.equal(turnFinishedCount, tc.expect.turnFinishedCount, `${tc.id} turnFinishedCount`);
      assert.equal(resetCount, tc.expect.resetCount, `${tc.id} resetCount`);
    }
  });

  for (const scenario of golden.scenarios) {
    it(`scenario/${scenario.id}`, () => {
      let nowMs = scenario.entry_fence_ms;
      const alerts: VanishGuardAlert[] = [];
      const ledger = new ThreadStateLedger({
        maxEntries: golden.constants.ledger_max_entries,
        vanishGuardWindowMs: golden.constants.vanish_guard_window_ms,
        now: () => nowMs,
        onVanishAlert: (alert) => {
          alerts.push(alert);
        },
      });
      ledger.setRouteEntryFence(scenario.thread_id, scenario.entry_fence_ms);

      let messages: LedgerMessage[] = [];
      let lastHeldIds: string[] = [];
      let lastDroppedIds: string[] = [];
      let lastStale = false;
      let isGenerating = false;
      let turnFinishedCount = 0;
      let resetCount = 0;

      for (const step of scenario.steps) {
        if (typeof step.at_ms === "number") {
          nowMs = step.at_ms;
        }
        switch (step.op) {
          case "set_entry_fence":
            ledger.setRouteEntryFence(scenario.thread_id, nowMs);
            break;
          case "begin_new_chat_handshake":
            ledger.beginNewChatHandshake(scenario.thread_id, nowMs);
            break;
          case "end_new_chat_handshake":
            ledger.endNewChatHandshake(scenario.thread_id);
            break;
          case "merge_live":
            messages = ledger.mergeMessageIntoThread(messages, step.message as LedgerMessage, {
              ts: nowMs,
              threadId: scenario.thread_id,
            });
            break;
          case "add_tombstone":
            ledger.addTombstone(String(step.message_id), nowMs);
            break;
          case "reconcile_snapshot": {
            alerts.length = 0;
            const res = ledger.reconcileSnapshot(
              messages,
              step.snapshot_messages as LedgerMessage[],
              Number(step.fetch_requested_at_ms),
              { threadId: scenario.thread_id, nowMs },
            );
            messages = res.messages;
            lastHeldIds = res.recoveredIds;
            lastDroppedIds = res.droppedTombstonedIds;
            lastStale = res.staleSnapshot;
            break;
          }
          case "check_entry_snapshot_decision": {
            const fence = ledger.getRouteEntryFence(scenario.thread_id);
            const handshakeActive = ledger.isActiveNewChatHandshake(scenario.thread_id, fence);
            if (typeof step.expected_handshake_active === "boolean") {
              assert.equal(handshakeActive, step.expected_handshake_active);
            }
            const genuine = isGenuineEntryFetch({
              requestedAt: Number(step.fetch_requested_at_ms),
              entryFence: fence,
              fromCache: Boolean(step.from_cache),
            });
            const decision = decideSnapshotApplication({
              isGenuineFetch: genuine,
              isNewChatHandshake: handshakeActive,
              hasLiveState: Boolean(step.has_live_state),
            });
            assert.equal(decision, step.expected_decision);
            break;
          }
          case "generating_event": {
            const res = applyThreadGeneratingEvent(
              step.event as ThreadGeneratingEvent,
              isGenerating,
              {
                onTurnComplete: () => {
                  turnFinishedCount += 1;
                },
                onReset: () => {
                  resetCount += 1;
                },
              },
            );
            isGenerating = res.nextGenerating;
            break;
          }
          case "fill_live_writes": {
            const prefix = String(step.prefix);
            const count = Number(step.count);
            const startMs = Number(step.start_ms);
            for (let i = 0; i < count; i += 1) {
              ledger.markLiveWrite(`${prefix}${i}`, startMs + i, scenario.thread_id);
            }
            break;
          }
          case "assert_live_write_presence": {
            for (const id of step.present as string[]) {
              assert.notEqual(ledger.getLiveWriteAt(id), undefined, `expected ${id} present`);
            }
            for (const id of step.absent as string[]) {
              assert.equal(ledger.getLiveWriteAt(id), undefined, `expected ${id} evicted`);
            }
            break;
          }
          default:
            assert.fail(`unsupported golden scenario op: ${String(step.op)}`);
        }
      }

      assert.deepEqual(
        messages.map((m) => m.id),
        scenario.expect.message_ids,
      );
      if (scenario.expect.send_keys) {
        assert.deepEqual(
          messages.map((m) => resolveSendKey(m)),
          scenario.expect.send_keys,
        );
      }
      if (scenario.expect.contents_by_id) {
        for (const [id, wantContent] of Object.entries(scenario.expect.contents_by_id)) {
          const found = messages.find((m) => m.id === id);
          assert.equal(found?.content, wantContent, `content mismatch for ${id}`);
        }
      }
      if (scenario.expect.held_message_ids) {
        assert.deepEqual(lastHeldIds, scenario.expect.held_message_ids);
      }
      if (scenario.expect.dropped_tombstoned_ids) {
        assert.deepEqual(lastDroppedIds, scenario.expect.dropped_tombstoned_ids);
      }
      if (scenario.expect.path_dropped_ids) {
        for (const id of scenario.expect.path_dropped_ids) {
          assert.equal(ledger.isPathDropped(id), true, `expected ${id} pathDropped`);
        }
      }
      if (scenario.expect.stale_snapshot !== undefined) {
        assert.equal(lastStale, scenario.expect.stale_snapshot);
      }
      if (scenario.expect.vanish_incident !== undefined) {
        assert.equal(alerts.length > 0, scenario.expect.vanish_incident);
      }
      if (scenario.expect.vanish_missing_ids) {
        assert.deepEqual(alerts[0]?.missingIds, scenario.expect.vanish_missing_ids);
      }
      if (scenario.expect.is_generating !== undefined) {
        assert.equal(isGenerating, scenario.expect.is_generating);
      }
      if (scenario.expect.turn_finished_count !== undefined) {
        assert.equal(turnFinishedCount, scenario.expect.turn_finished_count);
      }
      if (scenario.expect.reset_count !== undefined) {
        assert.equal(resetCount, scenario.expect.reset_count);
      }
    });
  }
});
