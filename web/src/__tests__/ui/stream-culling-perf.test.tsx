// @vitest-environment happy-dom

import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  AttentionSidebar,
  resolveDisplaySection,
  type AttentionThreadItem,
} from "@/components/copilot/AttentionSidebar";
import {
  evaluateSelectionForToolbar,
  formatDiffSelectionQuote,
  SelectionFloatingToolbar,
} from "@/components/copilot/SelectionFloatingToolbar";
import {
  buildSideChatDraftKey,
  parseSideChatCommand,
  SideChatPanel,
} from "@/components/copilot/SideChatPanel";
import {
  ACTIVITY_OUTPUT_TAIL_MAX_BYTES,
  classifyActivityPhase,
  groupActivityRailItems,
  ToneActivityRail,
  truncateOutputTail64KiB,
  type ActivityRailItem,
} from "@/components/tone/activity-rail";
import {
  BACKGROUND_THREAD_FLUSH_MS,
  buildToolPartKey,
  StreamingTurnStore,
} from "@/components/tone/ai-stream";
import { ToneChatThread, type ToneChatThreadMessage } from "@/components/tone/chat-thread";
import {
  MERMAID_MORPH_MAX_NODES,
  morphMermaidSvg,
  shouldSkipMermaidMorph,
} from "@/components/tone/mermaid-morph";
import { ToneReasoningPanel } from "@/components/tone/reasoning-panel";
import { SharedTickClock } from "@/components/tone/shared-tick-clock";
import { ToneSourcesBar } from "@/components/tone/sources-bar";
import { splitIncrementalMarkdown, ToneStreamMarkdown } from "@/components/tone/stream-markdown";
import {
  computeSubRowWindow,
  MSG_ROW_ESTIMATE_PX,
  SUBROW_CULL_MARGIN_PX,
  SUBROW_HEIGHT_LRU_MAX,
  SubRowHeightLRU,
} from "@/components/tone/subrow-viewport-culler";
import {
  buildMultiSelectQuoteBundle,
  createLivingKbProposalDraft,
  MINIMAP_MIN_MESSAGES,
  ToneThreadMinimap,
  type MinimapTurnNode,
} from "@/components/tone/thread-minimap";

function setDocumentVisibility(state: DocumentVisibilityState): void {
  Object.defineProperty(document, "visibilityState", {
    configurable: true,
    get: () => state,
  });
  document.dispatchEvent(new Event("visibilitychange"));
}

function buildBulkActivityItems(count: number): ActivityRailItem[] {
  const items: ActivityRailItem[] = [];
  for (let i = 0; i < count; i += 1) {
    items.push({
      id: `item-${i}`,
      runId: "run-2000",
      messageId: "msg-2000",
      partIndex: i,
      toolCallId: `call_${i}`,
      toolName: "read_file",
      label: `Step ${i}`,
      status: i === count - 1 ? "running" : "done",
      output: `Output line for step ${i}`,
    });
  }
  return items;
}

describe("ADR-0017 PR-08 / G-P1-06 60fps Culling, Activity Rail, Minimap & /side chat", () => {
  beforeEach(() => {
    setDocumentVisibility("visible");
  });

  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    vi.restoreAllMocks();
    setDocumentVisibility("visible");
  });

  it("culls 2,000 tool invocations in a single message to <= 200 active DOM sub-rows and unculls 100% on ⌘F / beforematch", () => {
    const items = buildBulkActivityItems(2000);
    const { container } = render(
      <ToneActivityRail items={items} streaming={true} cullThreshold={40} />,
    );

    const culledRows = container.querySelectorAll('[data-slot="activity-subrow"]');
    expect(culledRows.length).toBeGreaterThan(0);
    expect(culledRows.length).toBeLessThanOrEqual(200);

    // ⌘F triggers 1-frame full uncull so native find-in-page hits all 2,000 items
    fireEvent.keyDown(window, { key: "f", metaKey: true });
    const unculledRows = container.querySelectorAll('[data-slot="activity-subrow"]');
    expect(unculledRows.length).toBe(2000);
    expect(container.textContent).toContain("Step 0");
    expect(container.textContent).toContain("Step 1999");

    // Closing find-in-page with Escape restores culling
    fireEvent.keyDown(window, { key: "Escape" });
    const reCulledRows = container.querySelectorAll('[data-slot="activity-subrow"]');
    expect(reCulledRows.length).toBeLessThanOrEqual(200);

    // Native beforematch event also unculls immediately
    act(() => {
      document.dispatchEvent(new Event("beforematch", { bubbles: true }));
    });
    expect(container.querySelectorAll('[data-slot="activity-subrow"]').length).toBe(2000);
  });

  it("enforces SubRowHeightLRU cap at 20,000 and MSG_ROW_ESTIMATE_PX = 240", () => {
    expect(SUBROW_HEIGHT_LRU_MAX).toBe(20_000);
    expect(MSG_ROW_ESTIMATE_PX).toBe(240);
    expect(SUBROW_CULL_MARGIN_PX).toBe(400);

    const lru = new SubRowHeightLRU(3);
    const makeRow = (height: number) => ({
      width: 600,
      height,
      lastBottomOffset: height,
      viewportW: 1280,
      viewportH: 720,
    });
    lru.set("a", makeRow(40));
    lru.set("b", makeRow(50));
    lru.set("c", makeRow(60));
    // Touch 'a' so 'b' becomes least recently used
    expect(lru.get("a")?.height).toBe(40);
    lru.set("d", makeRow(70));
    expect(lru.size).toBe(3);
    expect(lru.get("b")).toBeUndefined();
    expect(lru.get("a")?.height).toBe(40);
    expect(lru.get("d")?.height).toBe(70);

    const win = computeSubRowWindow({
      items: Array.from({ length: 100 }, (_, i) => ({ key: `k-${i}`, estimatedHeight: 48 })),
      lru,
      scrollTop: 0,
      viewportHeight: 600,
      disableCulling: false,
      threshold: 40,
    });
    expect(win.cullingActive).toBe(true);
    expect(win.endIndex - win.startIndex + 1).toBeLessThan(60);
  });

  it("uses SharedTickClock singleton with zero per-card setInterval in ToneReasoningPanel and pauses when tab is hidden", () => {
    vi.useFakeTimers();
    const setIntervalSpy = vi.spyOn(window, "setInterval");

    const clock = new SharedTickClock({ intervalMs: 250 });
    const ticks: number[] = [];
    const unsub1 = clock.subscribe((now) => ticks.push(now));
    const unsub2 = clock.subscribe(() => {});

    expect(clock.getSubscriberCount()).toBe(2);
    expect(clock.isRunning()).toBe(true);

    vi.advanceTimersByTime(500);
    expect(ticks.length).toBe(2);

    // Tab hidden -> auto-pause
    setDocumentVisibility("hidden");
    expect(clock.isRunning()).toBe(false);
    vi.advanceTimersByTime(1000);
    expect(ticks.length).toBe(2);

    // Foreground return -> immediate sync tick + resume
    setDocumentVisibility("visible");
    expect(clock.isRunning()).toBe(true);
    expect(ticks.length).toBe(3);

    unsub1();
    unsub2();
    expect(clock.isRunning()).toBe(false);

    // Mounting multiple ToneReasoningPanel cards creates at most 1 shared interval (never N per-card intervals)
    setIntervalSpy.mockClear();
    render(
      <div>
        <ToneReasoningPanel content="思考 A" status="thinking" />
        <ToneReasoningPanel content="思考 B" status="thinking" />
        <ToneReasoningPanel content="思考 C" status="thinking" />
      </div>,
    );
    expect(setIntervalSpy.mock.calls.length).toBeLessThanOrEqual(1);
  });

  it("throttles StreamingTurnStore across 3 tiers (foreground RAF / 500ms background / hidden tab pause)", () => {
    vi.useFakeTimers();
    let rafCallback: FrameRequestCallback | null = null;
    const rafSpy = vi.spyOn(window, "requestAnimationFrame").mockImplementation((cb) => {
      rafCallback = cb;
      return 1;
    });
    vi.spyOn(window, "cancelAnimationFrame").mockImplementation(() => {});

    const store = new StreamingTurnStore({
      backgroundThrottleMs: BACKGROUND_THREAD_FLUSH_MS,
    });

    const flushed: Record<string, number> = {
      active: 0,
      bg1: 0,
      bg2: 0,
      bg3: 0,
    };

    store.setActiveThread("active");
    for (const id of Object.keys(flushed)) {
      store.beginTurn(id, `msg-${id}`);
      store.subscribe(id, () => {
        flushed[id] += 1;
      });
    }

    // Push deltas to 4 concurrent streams
    store.pushDelta("active", "hello ");
    store.pushDelta("bg1", "chunk1 ");
    store.pushDelta("bg2", "chunk2 ");
    store.pushDelta("bg3", "chunk3 ");

    // Foreground active thread schedules RAF
    expect(rafSpy).toHaveBeenCalledTimes(1);
    expect(flushed.active).toBe(0);
    if (rafCallback) {
      (rafCallback as FrameRequestCallback)(16);
    }
    expect(flushed.active).toBe(1);
    expect(flushed.bg1).toBe(0);

    // Background threads coalesce at 500ms
    vi.advanceTimersByTime(499);
    expect(flushed.bg1).toBe(0);
    vi.advanceTimersByTime(1);
    expect(flushed.bg1).toBe(1);
    expect(flushed.bg2).toBe(1);
    expect(flushed.bg3).toBe(1);

    // Hidden tab -> 0 DOM flush while tokens keep buffering
    setDocumentVisibility("hidden");
    store.pushDelta("active", "world");
    store.pushDelta("bg1", "more");
    vi.advanceTimersByTime(2000);
    expect(flushed.active).toBe(1);
    expect(flushed.bg1).toBe(1);

    // Foreground return -> immediate catch-up flush with complete text
    setDocumentVisibility("visible");
    expect(store.getSnapshot("active")?.content).toBe("hello world");
    expect(store.getSnapshot("bg1")?.content).toBe("chunk1 more");
    expect(flushed.active).toBe(2);
    expect(flushed.bg1).toBe(2);

    store.dispose();
  });

  it("keeps frozen Markdown blocks at 0 re-renders while streaming tokens into activeTailRaw and guards Mermaid morph", () => {
    const initial = "# Title\n\nFirst frozen paragraph.\n\nSecond frozen paragraph.\n\nTail start";
    const split = splitIncrementalMarkdown(initial, true);
    expect(split.frozenBlocks.length).toBeGreaterThanOrEqual(3);
    expect(split.activeTailRaw).toContain("Tail start");

    const renderCounts = new Map<number, number>();
    const onBlockRender = (info: { index: number; frozen: boolean }) => {
      if (info.frozen) {
        renderCounts.set(info.index, (renderCounts.get(info.index) ?? 0) + 1);
      }
    };

    const { rerender } = render(
      <ToneStreamMarkdown content={initial} isAnimating={true} onBlockRender={onBlockRender} />,
    );

    const baselineFrozen0 = renderCounts.get(0) ?? 0;
    const baselineFrozen1 = renderCounts.get(1) ?? 0;
    expect(baselineFrozen0).toBe(1);
    expect(baselineFrozen1).toBe(1);

    // Stream 5 consecutive token deltas into the active tail
    for (let i = 1; i <= 5; i += 1) {
      rerender(
        <ToneStreamMarkdown
          content={`${initial} token-${i}`}
          isAnimating={true}
          onBlockRender={onBlockRender}
        />,
      );
    }

    // Frozen blocks must have 0 additional re-renders
    expect(renderCounts.get(0)).toBe(baselineFrozen0);
    expect(renderCounts.get(1)).toBe(baselineFrozen1);

    // Mermaid morphing skips when reduced-motion is true or nodeCount > 120
    expect(shouldSkipMermaidMorph(10, true)).toBe(true);
    expect(shouldSkipMermaidMorph(MERMAID_MORPH_MAX_NODES + 1, false)).toBe(true);
    expect(shouldSkipMermaidMorph(10, false)).toBe(false);

    const host = document.createElement("div");
    host.innerHTML = '<svg><g data-id="A"></g></svg>';
    const skipRes = morphMermaidSvg(host, '<svg><g data-id="A"></g><g data-id="B"></g></svg>', {
      reducedMotion: true,
    });
    expect(skipRes.morphed).toBe(false);
    expect(skipRes.skippedReason).toBe("reduced-motion");
  });

  it("prevents DeepSeek call_0 cross-turn collisions with 4-tuple buildToolPartKey", () => {
    const turn1 = buildToolPartKey({
      runId: "run-1",
      messageId: "msg-1",
      partIndex: 0,
      toolCallId: "call_0",
    });
    const turn2 = buildToolPartKey({
      runId: "run-2",
      messageId: "msg-2",
      partIndex: 0,
      toolCallId: "call_0",
    });
    expect(turn1).toBe("run-1:msg-1:0:call_0");
    expect(turn2).toBe("run-2:msg-2:0:call_0");
    expect(turn1).not.toBe(turn2);
  });

  it("groups 5 activity phases, keeps 6 breakout cards unburied, clamps output to 64 KiB, snaps on turn fold, and merges consecutive recovery messages", () => {
    expect(classifyActivityPhase("read_file")).toBe("exploring");
    expect(classifyActivityPhase("write_file")).toBe("making");
    expect(classifyActivityPhase("run_command")).toBe("running");

    // 64 KiB tail clamp
    const oversized = "a".repeat(80 * 1024);
    const clamped = truncateOutputTail64KiB(oversized);
    expect(clamped.truncated).toBe(true);
    expect(clamped.droppedBytes).toBe(80 * 1024 - ACTIVITY_OUTPUT_TAIL_MAX_BYTES);

    // 6 breakout kinds stay visible at top level
    const mixedItems: ActivityRailItem[] = [
      { id: "e1", toolName: "read_file", label: "读 A", status: "done" },
      {
        id: "b1",
        toolName: "approval",
        label: "需要审批",
        breakoutKind: "approval",
        status: "awaiting_approval",
      },
      {
        id: "b2",
        toolName: "ask_user",
        label: "澄清问题",
        breakoutKind: "clarification",
        status: "pending",
      },
      {
        id: "b3",
        toolName: "subagent",
        label: "子代理",
        breakoutKind: "subagent",
        status: "running",
      },
      {
        id: "b4",
        toolName: "artifact",
        label: "产出物",
        breakoutKind: "artifact",
        status: "done",
      },
      {
        id: "b5",
        toolName: "inline_review",
        label: "行内评审",
        breakoutKind: "inline_review",
        status: "pending",
      },
      { id: "b6", toolName: "plan", label: "执行计划", breakoutKind: "plan", status: "done" },
    ];
    const entries = groupActivityRailItems(mixedItems);
    const breakouts = entries.filter((e) => e.kind === "breakout");
    expect(breakouts.length).toBe(6);

    // 150ms Snap collapse when clicking one-click turn fold
    const { container } = render(<ToneActivityRail items={mixedItems} streaming={false} />);
    const snapTrigger = container.querySelector('[data-slot="turn-snap-fold-trigger"]');
    expect(snapTrigger).not.toBeNull();
    fireEvent.click(snapTrigger!);
    const railEl = container.querySelector('[data-slot="tone-activity-rail"]');
    expect(railEl?.getAttribute("data-snap")).toBe("true");
    expect(railEl?.getAttribute("data-turn-folded")).toBe("true");

    // Consecutive isRecoveryInjected messages merge into a single recovery chip, never user bubbles
    const threadMessages: ToneChatThreadMessage[] = [
      { id: "u1", role: "user", content: "执行修复" },
      {
        id: "r1",
        role: "user",
        content: "自动重试 1",
        metadata: { isRecoveryInjected: true },
      },
      {
        id: "r2",
        role: "user",
        content: "自动重试 2",
        metadata: { isRecoveryInjected: true },
      },
      { id: "a1", role: "assistant", content: "修复完成" },
    ];
    const { container: threadContainer } = render(
      <ToneChatThread messages={threadMessages} locale="zh" />,
    );
    const recoveryChips = threadContainer.querySelectorAll('[data-slot="thread-recovery-chip"]');
    expect(recoveryChips.length).toBe(1);
    expect(threadContainer.textContent).not.toContain("自动重试 1");
  });

  it("renders ToneSourcesBar modifiedFiles diffstat and L2 worked-for telemetry", () => {
    render(
      <ToneSourcesBar
        locale="zh"
        sources={[
          { id: "s1", index: 1, title: "Spec", domain: "github.com", excerpt: "PR-08 spec" },
        ]}
        modifiedFiles={[
          { path: "web/src/a.ts", added: 42, removed: 7 },
          { path: "web/src/b.ts", added: 10, removed: 3 },
        ]}
        telemetry={{ hasTool: true, isStreaming: false, wallMs: 3200, ttftMs: 420 }}
      />,
    );
    expect(screen.getByText(/2 个文件变更/)).toBeTruthy();
    expect(screen.getByText("+52")).toBeTruthy();
    expect(screen.getByText("-10")).toBeTruthy();
    expect(screen.getByText(/用时 3\.2s/)).toBeTruthy();
  });

  it("enforces ToneThreadMinimap <= 5 hidden rule, multi-select bundle quote, and ADR-0007-S5 pending_human_review lock", () => {
    const shortTurns: MinimapTurnNode[] = Array.from({ length: MINIMAP_MIN_MESSAGES }, (_, i) => ({
      id: `m-${i}`,
      role: i % 2 === 0 ? "user" : "assistant",
      content: `Turn ${i}`,
    }));
    const { container: hiddenContainer } = render(<ToneThreadMinimap messages={shortTurns} />);
    expect(hiddenContainer.querySelector('[data-slot="tone-thread-minimap"]')).toBeNull();

    const longTurns: MinimapTurnNode[] = Array.from({ length: 8 }, (_, i) => ({
      id: `m-${i}`,
      role: i % 2 === 0 ? "user" : "assistant",
      content: `这是第 ${i + 1} 轮对话内容`,
    }));
    const onPropose = vi.fn();
    const { container } = render(
      <ToneThreadMinimap messages={longTurns} onCreateKbProposal={onPropose} />,
    );
    expect(container.querySelector('[data-slot="tone-thread-minimap"]')).not.toBeNull();

    const bundle = buildMultiSelectQuoteBundle(longTurns, new Set(["m-5", "m-1"]));
    expect(bundle.indexOf("第 2 轮")).toBeLessThan(bundle.indexOf("第 6 轮"));

    const draft = createLivingKbProposalDraft({
      messages: longTurns,
      selectedIds: new Set(["m-1", "m-3"]),
      threadId: "thread-42",
    });
    expect(draft.reviewGate).toBe("ADR-0007-S5");
    expect(draft.status).toBe("pending_human_review");
    expect(draft.sourceMessageIds).toEqual(["m-1", "m-3"]);
  });

  it("supports /side lazy draft (__side__:<parentId>) with 0 backend calls on open, locked plan mode, Bring back capsule, and SelectionFloatingToolbar guards", async () => {
    expect(parseSideChatCommand("/side 帮我解释一下")).toEqual({
      matched: true,
      prompt: "帮我解释一下",
    });
    expect(parseSideChatCommand("/btw quick check")).toEqual({
      matched: true,
      prompt: "quick check",
    });
    expect(buildSideChatDraftKey("thread-99")).toBe("__side__:thread-99");

    const onCreateBranch = vi.fn().mockResolvedValue({
      branchId: "branch-99",
      reply: "侧聊只读结论",
    });
    const onBringBack = vi.fn();
    const { container } = render(
      <SideChatPanel
        locale="zh"
        parentThreadId="thread-99"
        onCreateBranch={onCreateBranch}
        onBringBack={onBringBack}
      />,
    );

    // 0 backend calls on open
    expect(onCreateBranch).not.toHaveBeenCalled();
    expect(container.querySelector('[data-side-chat="true"]')).not.toBeNull();
    expect(screen.getByText("只读模式")).toBeTruthy();

    // First send triggers lazy branch creation with skipBase: true & mode: "plan"
    const input = screen.getByLabelText("旁聊输入框");
    fireEvent.change(input, { target: { value: "只读确认这个问题" } });
    const form = container.querySelector("form");
    expect(form).not.toBeNull();
    await act(async () => {
      fireEvent.submit(form!);
    });

    expect(onCreateBranch).toHaveBeenCalledTimes(1);
    expect(onCreateBranch).toHaveBeenCalledWith(
      expect.objectContaining({
        draftKey: "__side__:thread-99",
        parentThreadId: "thread-99",
        skipBase: true,
        mode: "plan",
      }),
    );

    // Bring back capsule sends snippet back to parent thread
    fireEvent.click(screen.getByText("带回主线"));
    expect(onBringBack).toHaveBeenCalledWith(
      expect.objectContaining({
        parentThreadId: "thread-99",
        branchId: "branch-99",
      }),
    );

    // SelectionFloatingToolbar: CJK minChars = 1, Latin minChars = 2, nested side-chat disabled
    expect(evaluateSelectionForToolbar({ text: "中" }).valid).toBe(true);
    expect(evaluateSelectionForToolbar({ text: "a" }).valid).toBe(false);
    expect(evaluateSelectionForToolbar({ text: "ab" }).valid).toBe(true);
    expect(evaluateSelectionForToolbar({ text: "中文", insideSideChat: true }).allowSideChat).toBe(
      false,
    );

    // Diff-aware quote: del -> unified diff; add only -> path:L12-L18
    const delQuote = formatDiffSelectionQuote("src/app.ts", [
      { kind: "del", lineNumber: 10, text: "oldCode()" },
      { kind: "add", lineNumber: 10, text: "newCode()" },
    ]);
    expect(delQuote).toContain("```diff");
    expect(delQuote).toContain("-oldCode()");

    const addOnlyQuote = formatDiffSelectionQuote("src/app.ts", [
      { kind: "add", lineNumber: 12, text: "const a = 1;" },
      { kind: "add", lineNumber: 18, text: "const b = 2;" },
    ]);
    expect(addOnlyQuote).toContain("src/app.ts:L12-L18");

    // Rendering toolbar inside side-chat hides the side-chat button
    const { container: toolbarContainer } = render(
      <SelectionFloatingToolbar
        locale="zh"
        selectedText="测试选区"
        insideSideChat={true}
        anchorRect={{ top: 100, left: 100, bottom: 120, width: 80 }}
        onQuote={() => {}}
        onAskSideChat={() => {}}
      />,
    );
    expect(toolbarContainer.querySelector('[data-slot="selection-sidechat-btn"]')).toBeNull();
    expect(toolbarContainer.textContent).not.toContain("旁聊追问");
  });

  it("implements AttentionSidebar 3 sections and Open Pinning (upgrade immediate, demotion stays pinned until thread switch)", () => {
    // Upgrade: working -> needs_you moves immediately
    expect(
      resolveDisplaySection("t1", "needs_you", { threadId: "t1", pinnedSection: "working" }),
    ).toBe("needs_you");

    // Demotion: needs_you -> settled stays pinned in needs_you while still open
    expect(
      resolveDisplaySection("t1", "settled", { threadId: "t1", pinnedSection: "needs_you" }),
    ).toBe("needs_you");

    // Switching to another thread releases the pin
    expect(
      resolveDisplaySection("t1", "settled", { threadId: "t2", pinnedSection: "working" }),
    ).toBe("settled");

    const threadsInitial: AttentionThreadItem[] = [
      { id: "t1", title: "审批线程", section: "needs_you" },
      { id: "t2", title: "运行中线程", section: "working" },
      { id: "t3", title: "已完成线程", section: "settled" },
    ];

    const { container, rerender } = render(
      <AttentionSidebar threads={threadsInitial} activeThreadId="t1" />,
    );

    // Demote active thread t1 from needs_you -> settled: stays pinned in needs_you
    rerender(
      <AttentionSidebar
        threads={[
          { id: "t1", title: "审批线程", section: "settled" },
          { id: "t2", title: "运行中线程", section: "working" },
          { id: "t3", title: "已完成线程", section: "settled" },
        ]}
        activeThreadId="t1"
      />,
    );
    const needsYouSection = container.querySelector('[data-section="needs_you"]');
    expect(needsYouSection?.textContent).toContain("审批线程");

    // Switch active thread to t2: t1 moves to settled
    rerender(
      <AttentionSidebar
        threads={[
          { id: "t1", title: "审批线程", section: "settled" },
          { id: "t2", title: "运行中线程", section: "working" },
          { id: "t3", title: "已完成线程", section: "settled" },
        ]}
        activeThreadId="t2"
      />,
    );
    const settledSection = container.querySelector('[data-section="settled"]');
    expect(settledSection?.textContent).toContain("审批线程");
  });
});
