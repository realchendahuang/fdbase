import { act, fireEvent, render, screen } from "@testing-library/react";
import * as React from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import * as aiBarrel from "@/components/tone/ai";
import {
  computeHonestCompactTriggerPct,
  resolveContextGaugeState,
  ToneTokenMeter,
} from "@/components/tone/token-meter";
import {
  applyCrossClientApprovalDecision,
  canKeyboardActOnApproval,
  createApprovalDecisionOverlayState,
  registerIncomingApproval,
  ToneApprovalCard,
  type ToneApprovalImpactPreview,
} from "@/components/ui/approval-card";
import {
  shouldShowApprovalStickyToast,
  ToneApprovalStickyToast,
  type ApprovalStickyItem,
} from "@/components/ui/approval-sticky-toast";
import {
  mergeReturnedClarifyDraft,
  RECOMMENDED_SUFFIXES,
  stripRecommendedSuffix,
  ToneClarificationCard,
  type ToneClarificationQuestion,
} from "@/components/ui/clarification-card";
import {
  allocateDraftRefAlias,
  ATTACHMENT_UNDO_MAX_DEPTH,
  COMPOSER_STASH_MAX_ITEMS,
  COMPOSER_STASH_STORAGE_KEY,
  findComposerTokenSegments,
  loadComposerStash,
  materializeComposerDraft,
  MENTION_TRIGGER_RE,
  popRemovedAttachmentUndo,
  pushComposerStash,
  pushRemovedAttachmentUndo,
  resolveAtomicDeleteRange,
  scanComposerTriggerAtCaret,
  SLASH_SOURCE_PRIORITY,
  SLASH_TRIGGER_RE,
  sortSlashCommandsBySource,
  unmaterializeDraftForComposer,
  type DraftRefToken,
  type ToneMentionKind,
} from "@/components/ui/composer-tokens";
import {
  TonePromptComposer,
  type ToneMentionChip,
  type TonePromptAttachment,
  type ToneSlashCommand,
} from "@/components/ui/prompt-composer";

beforeEach(() => {
  window.localStorage.clear();
  document.documentElement.removeAttribute("data-tone-motion");
});

afterEach(() => {
  vi.useRealTimers();
  window.localStorage.clear();
  document.documentElement.removeAttribute("data-tone-motion");
});

// ============================================================================
// 0. Barrel Re-exports Sanity Check (`tone/ai.tsx`)
// ============================================================================
describe("tone/ai.tsx PR-07 barrel exports", () => {
  it("re-exports all PR-07 components and pure helpers while keeping TONE_AI_OFFICIAL_SLUGS at 22", () => {
    expect(aiBarrel.TONE_AI_OFFICIAL_SLUGS).toHaveLength(22);
    expect(aiBarrel.ToneClarificationCard).toBe(ToneClarificationCard);
    expect(aiBarrel.RECOMMENDED_SUFFIXES).toBe(RECOMMENDED_SUFFIXES);
    expect(aiBarrel.stripRecommendedSuffix).toBe(stripRecommendedSuffix);
    expect(aiBarrel.mergeReturnedClarifyDraft).toBe(mergeReturnedClarifyDraft);
    expect(aiBarrel.ToneApprovalStickyToast).toBe(ToneApprovalStickyToast);
    expect(aiBarrel.shouldShowApprovalStickyToast).toBe(shouldShowApprovalStickyToast);
    expect(aiBarrel.createApprovalDecisionOverlayState).toBe(createApprovalDecisionOverlayState);
    expect(aiBarrel.registerIncomingApproval).toBe(registerIncomingApproval);
    expect(aiBarrel.canKeyboardActOnApproval).toBe(canKeyboardActOnApproval);
    expect(aiBarrel.applyCrossClientApprovalDecision).toBe(applyCrossClientApprovalDecision);
    expect(aiBarrel.SLASH_TRIGGER_RE).toBe(SLASH_TRIGGER_RE);
    expect(aiBarrel.MENTION_TRIGGER_RE).toBe(MENTION_TRIGGER_RE);
    expect(aiBarrel.SLASH_SOURCE_PRIORITY).toBe(SLASH_SOURCE_PRIORITY);
    expect(aiBarrel.scanComposerTriggerAtCaret).toBe(scanComposerTriggerAtCaret);
    expect(aiBarrel.allocateDraftRefAlias).toBe(allocateDraftRefAlias);
    expect(aiBarrel.findComposerTokenSegments).toBe(findComposerTokenSegments);
    expect(aiBarrel.resolveAtomicDeleteRange).toBe(resolveAtomicDeleteRange);
    expect(aiBarrel.materializeComposerDraft).toBe(materializeComposerDraft);
    expect(aiBarrel.unmaterializeDraftForComposer).toBe(unmaterializeDraftForComposer);
    expect(aiBarrel.sortSlashCommandsBySource).toBe(sortSlashCommandsBySource);
    expect(aiBarrel.computeHonestCompactTriggerPct).toBe(computeHonestCompactTriggerPct);
    expect(aiBarrel.resolveContextGaugeState).toBe(resolveContextGaugeState);
  });
});

// ============================================================================
// 1. Composer Atomic `@` Tokens & `composer-tokens.ts`
// ============================================================================
describe("Composer atomic @ tokens & composer-tokens.ts", () => {
  it("supports all 10 ToneMentionKind values cleanly in DraftRefToken & materialization", () => {
    const allKinds: ToneMentionKind[] = [
      "file",
      "kb_doc",
      "table",
      "table_record",
      "ontology_type",
      "ontology_obj",
      "skill",
      "command",
      "plugin",
      "agent",
    ];
    expect(allKinds).toHaveLength(10);

    const tokens: DraftRefToken[] = allKinds.map((kind, idx) => ({
      alias: `item_${kind}`,
      kind,
      uri: `fdb://${kind}/id-${idx + 1}`,
      entityId: `id-${idx + 1}`,
      origin: "mention",
    }));

    const draft = tokens.map((t) => `@${t.alias}`).join(" ");
    const segments = findComposerTokenSegments(draft, tokens);
    expect(segments).toHaveLength(10);
    expect(segments.find((s) => s.token.kind === "skill")?.type).toBe("skill");
    expect(segments.find((s) => s.token.kind === "table")?.type).toBe("ref");

    const { materializedText, contextRefs } = materializeComposerDraft(draft, tokens);
    expect(contextRefs).toHaveLength(10);
    for (const tok of tokens) {
      expect(materializedText).toContain(`@[${tok.alias}](${tok.uri})`);
    }
  });

  it("disambiguates duplicate labels (订单表 -> 订单表 2 -> 订单表 3), reuses same uri, and never leaks fdb://", () => {
    const existing: DraftRefToken[] = [];

    const first = allocateDraftRefAlias("订单表", "fdb://table/tbl_1", existing);
    expect(first).toEqual({ alias: "订单表", reused: false });
    existing.push({
      alias: first.alias,
      kind: "table",
      uri: "fdb://table/tbl_1",
      entityId: "tbl_1",
      origin: "mention",
    });

    const reused = allocateDraftRefAlias("订单表（别名）", "fdb://table/tbl_1", existing);
    expect(reused).toEqual({ alias: "订单表", reused: true });

    const second = allocateDraftRefAlias("订单表", "fdb://table/tbl_2", existing);
    expect(second).toEqual({ alias: "订单表 2", reused: false });
    existing.push({
      alias: second.alias,
      kind: "table",
      uri: "fdb://table/tbl_2",
      entityId: "tbl_2",
      origin: "mention",
    });

    const third = allocateDraftRefAlias("订单表", "fdb://table/tbl_3", existing);
    expect(third).toEqual({ alias: "订单表 3", reused: false });

    const sanitized = allocateDraftRefAlias(
      "客户档案 fdb://kb/secret-id",
      "fdb://kb/secret-id",
      existing,
    );
    expect(sanitized.alias).toBe("客户档案");
    expect(sanitized.alias).not.toContain("fdb://");
  });

  it("detects CJK full-width space \\u3000 triggers in O(tail) on long text and extracts @kb:/@table:/@obj:/@skill: prefixes", () => {
    const longPrefix = "测试文本".repeat(12_000);

    const kbText = `${longPrefix}\u3000@kb:架构规范`;
    const kbScan = scanComposerTriggerAtCaret(kbText, kbText.length);
    expect(kbScan).toMatchObject({
      kind: "mention",
      triggerChar: "@",
      prefixKind: "kb_doc",
      prefixRaw: "kb",
      query: "架构规范",
    });

    const tableText = `${longPrefix}\u3000@table:orders`;
    expect(scanComposerTriggerAtCaret(tableText, tableText.length)).toMatchObject({
      kind: "mention",
      prefixKind: "table",
      query: "orders",
    });

    const objText = `参考\u3000@obj:Customer_42`;
    expect(scanComposerTriggerAtCaret(objText, objText.length)).toMatchObject({
      kind: "mention",
      prefixKind: "ontology_obj",
      query: "Customer_42",
    });

    const skillText = `调用\u3000@skill:sql-audit`;
    expect(scanComposerTriggerAtCaret(skillText, skillText.length)).toMatchObject({
      kind: "mention",
      prefixKind: "skill",
      query: "sql-audit",
    });

    const slashText = `${longPrefix}\u3000/review`;
    expect(scanComposerTriggerAtCaret(slashText, slashText.length)).toMatchObject({
      kind: "slash",
      triggerChar: "/",
      query: "review",
    });
  });

  it("round-trips materializeComposerDraft -> @[alias](fdb://...) and unmaterializeDraftForComposer losslessly", () => {
    const tokens: DraftRefToken[] = [
      {
        alias: "订单表",
        kind: "table",
        uri: "fdb://table/orders",
        entityId: "orders",
        origin: "mention",
      },
      {
        alias: "风控技能",
        kind: "skill",
        uri: "fdb://skill/risk-check",
        entityId: "risk-check",
        origin: "mention",
      },
    ];
    const original = "请用 @风控技能 检查 @订单表 并对比 @订单表 的昨日异常";
    const { materializedText, contextRefs } = materializeComposerDraft(original, tokens);

    expect(materializedText).toBe(
      "请用 @[风控技能](fdb://skill/risk-check) 检查 @[订单表](fdb://table/orders) 并对比 @[订单表](fdb://table/orders) 的昨日异常",
    );
    expect(contextRefs).toHaveLength(2);
    expect(contextRefs.map((r) => r.uri)).toEqual(["fdb://skill/risk-check", "fdb://table/orders"]);

    const restored = unmaterializeDraftForComposer(materializedText, contextRefs);
    expect(restored.draftText).toBe(original);
    expect(restored.draftText).not.toContain("fdb://");
    expect(restored.tokens).toHaveLength(2);
    expect(restored.tokens.every((t) => t.origin === "unmaterialize")).toBe(true);
    expect(restored.tokens.map((t) => t.kind)).toEqual(["skill", "table"]);
  });

  it("renders mirror capsule overlay and performs atomic Backspace/Delete while blocking during IME", () => {
    const initialTokens: DraftRefToken[] = [
      {
        alias: "订单表",
        kind: "table",
        uri: "fdb://table/orders",
        entityId: "orders",
        origin: "mention",
      },
    ];

    function Harness() {
      const [val, setVal] = React.useState("查看 @订单表 数据");
      const [tokens, setTokens] = React.useState<DraftRefToken[]>(initialTokens);
      return (
        <div>
          <TonePromptComposer
            value={val}
            onChange={setVal}
            refTokens={tokens}
            onRefTokensChange={setTokens}
            onSubmit={() => {}}
            locale="zh"
          />
          <output data-testid="token-count">{tokens.length}</output>
        </div>
      );
    }

    const { container } = render(<Harness />);
    const mirror = container.querySelector('[data-slot="composer-token-mirror"]');
    expect(mirror).not.toBeNull();
    const pills = container.querySelectorAll('[data-slot="composer-token-pill"]');
    expect(pills).toHaveLength(1);
    expect(pills[0]?.textContent).toBe("@订单表");

    const textarea = screen.getByRole("combobox") as HTMLTextAreaElement;
    // Caret right after "@订单表 " (index 8: "查看 "(3) + "@订单表"(4) + " "(1))
    textarea.setSelectionRange(8, 8);

    // Blocked during IME composition!
    fireEvent.compositionStart(textarea);
    fireEvent.keyDown(textarea, { key: "Backspace", isComposing: false, keyCode: 8 });
    expect(textarea.value).toBe("查看 @订单表 数据");
    expect(screen.getByTestId("token-count").textContent).toBe("1");

    // Also verify pure helper for Delete at token start
    const segs = findComposerTokenSegments("查看 @订单表 数据", initialTokens);
    const delRange = resolveAtomicDeleteRange("查看 @订单表 数据", 3, "Delete", segs);
    expect(delRange).toMatchObject({ start: 3, end: 8 });

    // End IME and wait past 16ms guard, then Backspace removes entire chip + trailing space & prunes token
    fireEvent.compositionEnd(textarea);
    vi.useFakeTimers();
    vi.advanceTimersByTime(25);
    textarea.setSelectionRange(8, 8);
    fireEvent.keyDown(textarea, { key: "Backspace", isComposing: false, keyCode: 8 });
    expect(textarea.value).toBe("查看 数据");
    expect(screen.getByTestId("token-count").textContent).toBe("0");
    vi.useRealTimers();

    // Verify atomic Delete via UI too
    function DeleteHarness() {
      const [val, setVal] = React.useState("@订单表 汇总");
      const [tokens, setTokens] = React.useState<DraftRefToken[]>(initialTokens);
      return (
        <div>
          <TonePromptComposer
            value={val}
            onChange={setVal}
            refTokens={tokens}
            onRefTokensChange={setTokens}
            onSubmit={() => {}}
            locale="zh"
          />
          <output data-testid="del-token-count">{tokens.length}</output>
        </div>
      );
    }
    const { container: delContainer } = render(<DeleteHarness />);
    const delTextarea = delContainer.querySelector("textarea") as HTMLTextAreaElement;
    delTextarea.setSelectionRange(0, 0);
    fireEvent.keyDown(delTextarea, { key: "Delete", isComposing: false, keyCode: 46 });
    expect(delTextarea.value).toBe("汇总");
    expect(screen.getByTestId("del-token-count").textContent).toBe("0");
  });

  it("debounces remote @ search by 120ms, aborts stale requests, pauses during IME, and shows public-channel banner", async () => {
    vi.useFakeTimers();
    const signals: AbortSignal[] = [];
    const onSearchMentions = vi.fn(
      (
        query: string,
        opts: {
          kind?: ToneMentionKind;
          signal: AbortSignal;
          channelVisibility?: "public" | "private";
        },
      ) => {
        signals.push(opts.signal);
        return Promise.resolve({
          items: [
            {
              id: `res-${query}`,
              label: `文档_${query}`,
              kind: (opts.kind ?? "kb_doc") as ToneMentionKind,
              uri: `fdb://kb/res-${query}`,
            },
          ],
          visibilityScope: "space_public" as const,
        });
      },
    );

    function Harness() {
      const [val, setVal] = React.useState("");
      return (
        <TonePromptComposer
          value={val}
          onChange={setVal}
          onSubmit={() => {}}
          onSearchMentions={onSearchMentions}
          channelVisibility="public"
          locale="zh"
        />
      );
    }

    render(<Harness />);
    const textarea = screen.getByRole("combobox") as HTMLTextAreaElement;

    // Type "@kb:a" -> not fired before 120ms
    fireEvent.change(textarea, { target: { value: "@kb:a", selectionStart: 5 } });
    await act(async () => {
      vi.advanceTimersByTime(119);
    });
    expect(onSearchMentions).not.toHaveBeenCalled();

    // At 120ms -> fires first request
    await act(async () => {
      vi.advanceTimersByTime(1);
    });
    expect(onSearchMentions).toHaveBeenCalledTimes(1);
    expect(onSearchMentions).toHaveBeenLastCalledWith(
      "a",
      expect.objectContaining({ kind: "kb_doc", channelVisibility: "public" }),
    );
    expect(signals[0]?.aborted).toBe(false);

    // Public-channel banner is displayed
    expect(screen.getByText("仅显示本空间全员可见的资料")).toBeTruthy();

    // Type next char -> stale request signal is aborted, new request fires after 120ms
    fireEvent.change(textarea, { target: { value: "@kb:ab", selectionStart: 6 } });
    expect(signals[0]?.aborted).toBe(true);
    await act(async () => {
      vi.advanceTimersByTime(120);
    });
    expect(onSearchMentions).toHaveBeenCalledTimes(2);
    expect(onSearchMentions).toHaveBeenLastCalledWith(
      "ab",
      expect.objectContaining({ kind: "kb_doc" }),
    );

    // IME composition pauses remote search until compositionend
    fireEvent.compositionStart(textarea);
    fireEvent.change(textarea, { target: { value: "@kb:abc", selectionStart: 7 } });
    await act(async () => {
      vi.advanceTimersByTime(250);
    });
    expect(onSearchMentions).toHaveBeenCalledTimes(2);

    fireEvent.compositionEnd(textarea);
    await act(async () => {
      vi.advanceTimersByTime(120);
    });
    expect(onSearchMentions).toHaveBeenCalledTimes(3);
    expect(onSearchMentions).toHaveBeenLastCalledWith(
      "abc",
      expect.objectContaining({ kind: "kb_doc" }),
    );
  });
});

// ============================================================================
// 2. 5-Source `/` Slash Menu & Micro-Interactions
// ============================================================================
describe("5-source / slash menu & composer micro-interactions", () => {
  it("sorts slash commands strictly by builtin -> skill -> prompt -> agent -> plugin and supports full keyboard navigation", () => {
    const unsorted: ToneSlashCommand[] = [
      { id: "p1", command: "jira", label: "Jira Sync", source: "plugin" },
      { id: "a1", command: "analyst", label: "Data Analyst", source: "agent" },
      { id: "pr1", command: "weekly", label: "Weekly Report", source: "prompt" },
      { id: "s1", command: "sql", label: "SQL Audit", source: "skill" },
      { id: "b1", command: "clear", label: "Clear Thread", source: "builtin" },
    ];

    expect(sortSlashCommandsBySource(unsorted).map((c) => c.source)).toEqual([
      "builtin",
      "skill",
      "prompt",
      "agent",
      "plugin",
    ]);

    const onSelectSlashCommand = vi.fn();

    function Harness() {
      const [val, setVal] = React.useState("/");
      return (
        <TonePromptComposer
          value={val}
          onChange={setVal}
          onSubmit={() => {}}
          slashCommands={unsorted}
          onSelectSlashCommand={onSelectSlashCommand}
          locale="zh"
        />
      );
    }

    render(<Harness />);
    const textarea = screen.getByRole("combobox");
    const options = screen.getAllByRole("option");
    expect(options.map((o) => o.getAttribute("data-source"))).toEqual([
      "builtin",
      "skill",
      "prompt",
      "agent",
      "plugin",
    ]);

    // Index 0 -> ArrowDown (1) -> Ctrl+N (2) -> Tab (3) -> Shift+Tab (2) -> Ctrl+P (1) -> ArrowUp (0) -> ArrowDown (1) -> Enter
    fireEvent.keyDown(textarea, { key: "ArrowDown" });
    expect(options[1]?.getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(textarea, { key: "n", ctrlKey: true });
    expect(options[2]?.getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(textarea, { key: "Tab" });
    expect(options[3]?.getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(textarea, { key: "Tab", shiftKey: true });
    expect(options[2]?.getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(textarea, { key: "p", ctrlKey: true });
    expect(options[1]?.getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(textarea, { key: "ArrowUp" });
    expect(options[0]?.getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(textarea, { key: "ArrowDown" });
    fireEvent.keyDown(textarea, { key: "Enter" });
    expect(onSelectSlashCommand).toHaveBeenCalledWith(expect.objectContaining({ command: "sql" }));

    // Reopen and verify Escape dismisses menu
    fireEvent.change(textarea, { target: { value: "/", selectionStart: 1 } });
    expect(screen.getByRole("listbox")).toBeTruthy();
    fireEvent.keyDown(textarea, { key: "Escape" });
    expect(screen.queryByRole("listbox")).toBeNull();
  });

  it("supports Type-to-Focus and global paste while yielding to other inputs, dialogs, and text selections", () => {
    const onPasteFiles = vi.fn();

    function Harness({ showDialog }: { showDialog: boolean }) {
      const [val, setVal] = React.useState("");
      return (
        <div>
          <input data-testid="other-input" />
          {showDialog && (
            <div role="dialog" aria-modal="true">
              Modal
            </div>
          )}
          <TonePromptComposer
            value={val}
            onChange={setVal}
            onSubmit={() => {}}
            onPasteFiles={onPasteFiles}
            enableTypeToFocus={true}
            locale="zh"
          />
        </div>
      );
    }

    const { rerender } = render(<Harness showDialog={false} />);
    const textarea = screen.getByRole("combobox") as HTMLTextAreaElement;
    const otherInput = screen.getByTestId("other-input") as HTMLInputElement;

    // 1. Yields when another input is focused
    otherInput.focus();
    fireEvent.keyDown(window, { key: "a" });
    expect(document.activeElement).toBe(otherInput);

    // 2. Yields when an external modal dialog is open
    otherInput.blur();
    rerender(<Harness showDialog={true} />);
    fireEvent.keyDown(window, { key: "a" });
    expect(document.activeElement).not.toBe(textarea);

    // 3. Yields when user has a non-empty text selection
    rerender(<Harness showDialog={false} />);
    const getSelSpy = vi
      .spyOn(window, "getSelection")
      .mockReturnValue({ toString: () => "selected text" } as Selection);
    fireEvent.keyDown(window, { key: "a" });
    expect(document.activeElement).not.toBe(textarea);
    getSelSpy.mockRestore();

    // 4. Focuses composer when idle & bare printable key is pressed
    fireEvent.keyDown(window, { key: "x" });
    expect(document.activeElement).toBe(textarea);

    // 5. Global paste focuses composer and appends pasted text when unfocused
    textarea.blur();
    const pasteEvent = new Event("paste", { bubbles: true, cancelable: true }) as ClipboardEvent;
    Object.defineProperty(pasteEvent, "clipboardData", {
      value: {
        files: [],
        getData: (type: string) => (type === "text/plain" ? "粘贴内容" : ""),
      },
    });
    act(() => {
      window.dispatchEvent(pasteEvent);
    });
    expect(document.activeElement).toBe(textarea);
    expect(textarea.value).toBe("粘贴内容");
  });

  it("supports 20-level Cmd/Ctrl+Z attachment undo ONLY when draft text matches snapshot", () => {
    // Pure stack depth cap = 20
    let stack = pushRemovedAttachmentUndo<TonePromptAttachment>([], {
      attachment: { id: "a-0", name: "f0.txt" },
      index: 0,
      draftTextSnapshot: "same",
      removedAt: 0,
    });
    for (let i = 1; i <= 24; i += 1) {
      stack = pushRemovedAttachmentUndo(stack, {
        attachment: { id: `a-${i}`, name: `f${i}.txt` },
        index: i,
        draftTextSnapshot: "same",
        removedAt: i,
      });
    }
    expect(stack).toHaveLength(ATTACHMENT_UNDO_MAX_DEPTH);
    expect(stack[0]?.attachment.id).toBe("a-5");
    expect(popRemovedAttachmentUndo(stack, "edited")).toBeNull();
    expect(popRemovedAttachmentUndo(stack, "same")?.restored.attachment.id).toBe("a-24");

    // Interactive composer test
    function Harness() {
      const [val, setVal] = React.useState("初始草稿");
      const [atts, setAtts] = React.useState<TonePromptAttachment[]>([
        { id: "att-1", name: "report.pdf", kind: "file" },
        { id: "att-2", name: "chart.png", kind: "image" },
      ]);
      return (
        <TonePromptComposer
          value={val}
          onChange={setVal}
          onSubmit={() => {}}
          attachments={atts}
          onRemoveAttachment={(id) => setAtts((prev) => prev.filter((a) => a.id !== id))}
          onRestoreAttachment={(att, index) =>
            setAtts((prev) => {
              const next = [...prev];
              next.splice(index, 0, att);
              return next;
            })
          }
          locale="zh"
        />
      );
    }

    render(<Harness />);
    const textarea = screen.getByRole("combobox");

    // Remove report.pdf while draft === "初始草稿"
    fireEvent.click(screen.getByRole("button", { name: "移除附件 report.pdf" }));
    expect(screen.queryByText("report.pdf")).toBeNull();

    // Cmd+Z restores report.pdf because draft text did not change
    fireEvent.keyDown(textarea, { key: "z", metaKey: true });
    expect(screen.getByText("report.pdf")).toBeTruthy();

    // Remove chart.png, then edit text -> Cmd+Z MUST NOT hijack undo to restore attachment
    fireEvent.click(screen.getByRole("button", { name: "移除附件 chart.png" }));
    expect(screen.queryByText("chart.png")).toBeNull();
    fireEvent.change(textarea, { target: { value: "初始草稿 + 新内容", selectionStart: 10 } });
    fireEvent.keyDown(textarea, { key: "z", ctrlKey: true });
    expect(screen.queryByText("chart.png")).toBeNull();
  });

  it("handles Draft Stash (focused Cmd/Ctrl+S, Alt+Shift+S, 20-item localStorage cap, 1-item instant pop vs multi-item picker)", () => {
    // 20-item cap in localStorage under fdbase:composer-stash:v1
    for (let i = 1; i <= 25; i += 1) {
      pushComposerStash({ text: `草稿 ${i}`, refTokens: [], createdAt: i }, "cap-scope");
    }
    expect(window.localStorage.getItem(COMPOSER_STASH_STORAGE_KEY)).not.toBeNull();
    const capped = loadComposerStash("cap-scope");
    expect(capped).toHaveLength(COMPOSER_STASH_MAX_ITEMS);
    expect(capped[0]?.text).toBe("草稿 25");

    function Harness() {
      const [val, setVal] = React.useState("第一条暂存内容");
      return (
        <TonePromptComposer
          value={val}
          onChange={setVal}
          onSubmit={() => {}}
          stashScopeKey="thread-stash-test"
          locale="zh"
        />
      );
    }

    render(<Harness />);
    const textarea = screen.getByRole("combobox") as HTMLTextAreaElement;

    // Unfocused Cmd+S is NOT intercepted
    const unfocusedEvent = new KeyboardEvent("keydown", {
      key: "s",
      metaKey: true,
      bubbles: true,
      cancelable: true,
    });
    window.dispatchEvent(unfocusedEvent);
    expect(unfocusedEvent.defaultPrevented).toBe(false);
    expect(textarea.value).toBe("第一条暂存内容");

    // Focused Cmd+S stashes draft and clears textarea
    textarea.focus();
    fireEvent.keyDown(textarea, { key: "s", metaKey: true });
    expect(textarea.value).toBe("");
    expect(loadComposerStash("thread-stash-test")).toHaveLength(1);

    // 1-item instant pop on Alt+Shift+S
    fireEvent.keyDown(textarea, { key: "s", altKey: true, shiftKey: true });
    expect(textarea.value).toBe("第一条暂存内容");
    expect(loadComposerStash("thread-stash-test")).toHaveLength(0);

    // Stash two items -> pressing Cmd+S on empty composer opens multi-item picker
    fireEvent.keyDown(textarea, { key: "s", ctrlKey: true });
    fireEvent.change(textarea, { target: { value: "第二条暂存内容", selectionStart: 7 } });
    fireEvent.keyDown(textarea, { key: "s", ctrlKey: true });
    expect(textarea.value).toBe("");
    expect(loadComposerStash("thread-stash-test")).toHaveLength(2);

    fireEvent.keyDown(textarea, { key: "s", ctrlKey: true });
    expect(screen.getByRole("listbox", { name: "暂存草稿" })).toBeTruthy();
    fireEvent.keyDown(textarea, { key: "ArrowDown" });
    fireEvent.keyDown(textarea, { key: "Enter" });
    expect(textarea.value).toBe("第一条暂存内容");
  });

  it("renders ghost follow-up Tab ⇥ only when completely idle and fills on Tab", () => {
    const suggestion = "继续对比上月转化率";

    function Harness({
      streaming = false,
      attachments = [] as TonePromptAttachment[],
      mentions = [] as ToneMentionChip[],
      refTokens = [] as DraftRefToken[],
      isEditing = false,
    }) {
      const [val, setVal] = React.useState("");
      return (
        <TonePromptComposer
          value={val}
          onChange={setVal}
          onSubmit={() => {}}
          streaming={streaming}
          attachments={attachments}
          mentions={mentions}
          refTokens={refTokens}
          isEditing={isEditing}
          ghostSuggestion={suggestion}
          locale="zh"
        />
      );
    }

    const { rerender } = render(<Harness streaming={true} />);
    expect(screen.getByRole("combobox").getAttribute("placeholder")).not.toContain("Tab ⇥");

    rerender(<Harness attachments={[{ id: "a1", name: "a.csv" }]} />);
    expect(screen.getByRole("combobox").getAttribute("placeholder")).not.toContain("Tab ⇥");

    rerender(<Harness mentions={[{ id: "m1", label: "订单表", kind: "table" }]} />);
    expect(screen.getByRole("combobox").getAttribute("placeholder")).not.toContain("Tab ⇥");

    rerender(
      <Harness
        refTokens={[
          {
            alias: "订单表",
            kind: "table",
            uri: "fdb://table/1",
            entityId: "1",
            origin: "mention",
          },
        ]}
      />,
    );
    expect(screen.getByRole("combobox").getAttribute("placeholder")).not.toContain("Tab ⇥");

    rerender(<Harness isEditing={true} />);
    expect(screen.getByRole("combobox").getAttribute("placeholder")).not.toContain("Tab ⇥");

    // Completely idle -> renders ghost placeholder with Tab ⇥ and fills on Tab
    rerender(<Harness />);
    const textarea = screen.getByRole("combobox") as HTMLTextAreaElement;
    expect(textarea.getAttribute("placeholder")).toBe(`${suggestion}   Tab ⇥`);

    fireEvent.keyDown(textarea, { key: "Tab" });
    expect(textarea.value).toBe(suggestion);
  });
});

// ============================================================================
// 3. Dual-Mode What-If HITL `ToneApprovalCard` & `ToneApprovalStickyToast`
// ============================================================================
describe("Dual-mode What-If HITL ToneApprovalCard & ToneApprovalStickyToast", () => {
  it("enforces enterprise initiator high/critical self-approval block, hides allow_always, and wires remind/copy/cancel/Deny With Reason", () => {
    const onApprove = vi.fn();
    const onRemindApprover = vi.fn();
    const onCopyLink = vi.fn();
    const onCancelApproval = vi.fn();
    const onRejectWithSteer = vi.fn();

    render(
      <ToneApprovalCard
        title="批量更新客户授信额度"
        riskLevel="high"
        orgMode="enterprise"
        activeApprovers={3}
        isInitiator={true}
        sessionGrantAllowed={true}
        allowSessionToggle={true}
        onApprove={onApprove}
        onRemindApprover={onRemindApprover}
        onCopyLink={onCopyLink}
        onCancelApproval={onCancelApproval}
        onRejectWithSteer={onRejectWithSteer}
        locale="zh"
      />,
    );

    // Approve button is disabled & allow_always checkbox is NOT rendered
    const approveBtn = screen.getByRole("button", { name: "允许执行" }) as HTMLButtonElement;
    expect(approveBtn.disabled).toBe(true);
    expect(screen.queryByRole("checkbox")).toBeNull();
    expect(screen.getByText("需由其他具备审批权限的同事复核确认")).toBeTruthy();

    fireEvent.click(approveBtn);
    expect(onApprove).not.toHaveBeenCalled();

    // Remind / Copy / Cancel buttons work
    fireEvent.click(screen.getByRole("button", { name: "提醒审批人" }));
    fireEvent.click(screen.getByRole("button", { name: "复制链接" }));
    fireEvent.click(screen.getByRole("button", { name: "撤销" }));
    expect(onRemindApprover).toHaveBeenCalledTimes(1);
    expect(onCopyLink).toHaveBeenCalledTimes(1);
    expect(onCancelApproval).toHaveBeenCalledTimes(1);

    // Deny With Reason -> /steer works
    fireEvent.click(screen.getByRole("button", { name: "暂缓并指导修改" }));
    const reasonInput = screen.getByRole("textbox", { name: "暂缓或拒绝原因" });
    fireEvent.change(reasonInput, { target: { value: "请先限定在华东区试点" } });
    fireEvent.click(screen.getByRole("button", { name: "发送指导" }));
    expect(onRejectWithSteer).toHaveBeenCalledWith("请先限定在华东区试点");
  });

  it("requires unchecked secondary self-confirm checkbox for OPC sole owner high/critical and passes { selfConfirmAck: true }", () => {
    const onApprove = vi.fn();

    render(
      <ToneApprovalCard
        title="清空归档分表"
        riskLevel="critical"
        orgMode="opc"
        activeApprovers={1}
        currentUserRole="owner"
        isInitiator={true}
        onApprove={onApprove}
        locale="zh"
      />,
    );

    // Clicking Approve opens secondary confirmation panel with UNCHECKED checkbox
    fireEvent.click(screen.getByRole("button", { name: "允许执行" }));
    expect(onApprove).not.toHaveBeenCalled();

    const checkbox = screen.getByRole("checkbox");
    expect(checkbox.getAttribute("aria-checked")).toBe("false");

    const confirmBtn = screen.getByRole("button", { name: "确认执行" }) as HTMLButtonElement;
    expect(confirmBtn.disabled).toBe(true);

    // Checking unlocks confirm button and submits { selfConfirmAck: true }
    fireEvent.click(screen.getByText(/我已核对影响范围/));
    expect(checkbox.getAttribute("aria-checked")).toBe("true");
    expect(confirmBtn.disabled).toBe(false);
    fireEvent.click(confirmBtn);
    expect(onApprove).toHaveBeenCalledWith({ selfConfirmAck: true });
  });

  it("renders What-If L0/L1/L2 preview: clean L0, invalid alert disabling Approve, first 3 diffs + masked privacy label, and L2 disclosure", () => {
    const preview: ToneApprovalImpactPreview = {
      namespace: "crm",
      actionType: "update_tier",
      summary: "预计调整 2 位客户的等级并更新联系信息",
      valid: false,
      validationErrors: ["客户 VIP 额度超过单日上限"],
      durationMicros: 14820,
      diffs: [
        { field: "tier", fieldLabel: "客户等级", before: "标准", after: "企业版" },
        {
          field: "phone",
          fieldLabel: "联系电话",
          before: "13800001111",
          after: "13900002222",
          masked: true,
        },
        { field: "owner", fieldLabel: "负责人", before: "王五", after: "赵六" },
        { field: "region", fieldLabel: "区域", before: "华北", after: "华东" },
      ],
      overlayDiff: { patchedCount: 2 },
    };

    const { container } = render(
      <ToneApprovalCard
        title="更新客户主数据"
        riskLevel="medium"
        impactPreview={preview}
        onApprove={() => {}}
        locale="zh"
      />,
    );

    // L0 human summary without raw durationMicros visible before L2 opens
    expect(screen.getByText("预计调整 2 位客户的等级并更新联系信息")).toBeTruthy();
    expect(screen.queryByText("14820")).toBeNull();

    // valid === false shows alert & disables Approve
    expect(screen.getByRole("alert")).toBeTruthy();
    expect(screen.getByText(/客户 VIP 额度超过单日上限/)).toBeTruthy();
    expect((screen.getByRole("button", { name: "允许执行" }) as HTMLButtonElement).disabled).toBe(
      true,
    );

    // L1 shows first 3 diffs + masked privacy label, hides 4th until expanded
    expect(screen.getByText("客户等级")).toBeTruthy();
    expect(screen.getByText("已脱敏保护")).toBeTruthy();
    expect(screen.queryByText("13800001111")).toBeNull();
    expect(screen.getByText("负责人")).toBeTruthy();
    expect(screen.queryByText("区域")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: /展开其余 1 项变更/ }));
    expect(screen.getByText("区域")).toBeTruthy();

    // L2 ToneL2Disclosure holds overlayDiff & durationMicros
    const l2Button = container.querySelector(
      '[data-slot="tone-l2-disclosure"] button',
    ) as HTMLButtonElement;
    expect(l2Button).not.toBeNull();
    fireEvent.click(l2Button);
    expect(screen.getByText("14820")).toBeTruthy();
    expect(screen.getByText(/patchedCount/)).toBeTruthy();
  });

  it("guards Deny With Reason inline input against IME and invokes both onReject and onSteer", () => {
    let nowMs = 5000;
    const onReject = vi.fn();
    const onSteer = vi.fn();

    render(
      <ToneApprovalCard
        title="导出月度报表"
        riskLevel="medium"
        onReject={onReject}
        onSteer={onSteer}
        now={() => nowMs}
        locale="zh"
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: "暂缓并指导修改" }));
    const input = screen.getByRole("textbox", { name: "暂缓或拒绝原因" });
    fireEvent.change(input, { target: { value: "只需要最近 7 天数据" } });

    // IME composition blocks Enter submit
    fireEvent.compositionStart(input);
    fireEvent.keyDown(input, { key: "Enter", isComposing: false, keyCode: 13 });
    expect(onReject).not.toHaveBeenCalled();
    expect(onSteer).not.toHaveBeenCalled();

    // Within 16ms Safari guard after compositionend -> still blocked
    fireEvent.compositionEnd(input);
    nowMs = 5010;
    fireEvent.keyDown(input, { key: "Enter", isComposing: false, keyCode: 13 });
    expect(onReject).not.toHaveBeenCalled();

    // Past 16ms guard -> submits both reject and steer
    nowMs = 5025;
    fireEvent.keyDown(input, { key: "Enter", isComposing: false, keyCode: 13 });
    expect(onReject).toHaveBeenCalledWith("只需要最近 7 天数据");
    expect(onSteer).toHaveBeenCalledWith("只需要最近 7 天数据");
  });

  it("applies 45ms Hitstop (0ms under reduced motion), rolls back on 15s timeout or error, and silently converges on 409/APPROVAL_ALREADY_DECIDED", async () => {
    vi.useFakeTimers();

    // 1. 45ms Hitstop + 15,000ms optimistic rollback on never-settling promise
    const onError = vi.fn();
    const pendingPromise = new Promise<void>(() => {});
    const { unmount: unmount1 } = render(
      <ToneApprovalCard
        title="发送通知邮件"
        riskLevel="low"
        onApprove={() => pendingPromise}
        onError={onError}
        locale="zh"
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: "允许执行" }));
    // Before 45ms hitstop -> not yet showing Approved badge
    await act(async () => {
      vi.advanceTimersByTime(44);
    });
    expect(screen.queryByText("已批准")).toBeNull();

    // At 45ms -> optimistic Approved state appears
    await act(async () => {
      vi.advanceTimersByTime(1);
    });
    expect(screen.getByText("已批准")).toBeTruthy();

    // At 15,000ms timeout -> rolls back to pending with human error
    await act(async () => {
      vi.advanceTimersByTime(15_000);
    });
    expect(screen.queryByText("已批准")).toBeNull();
    expect(screen.getByRole("alert")).toBeTruthy();
    expect(onError).toHaveBeenCalledTimes(1);
    unmount1();

    // 2. Reduced motion -> 0ms Hitstop (immediate optimistic transition)
    document.documentElement.setAttribute("data-tone-motion", "instant");
    const { unmount: unmount2 } = render(
      <ToneApprovalCard
        title="极速审批测试"
        riskLevel="low"
        onApprove={() => new Promise<void>(() => {})}
        locale="zh"
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "允许执行" }));
    expect(screen.getByText("已批准")).toBeTruthy();
    unmount2();
    document.documentElement.removeAttribute("data-tone-motion");

    // 3. Rejection error rolls back to pending with human error
    const onErr3 = vi.fn();
    const { unmount: unmount3 } = render(
      <ToneApprovalCard
        title="普通失败回滚"
        riskLevel="low"
        onApprove={() => Promise.reject(new Error("500 internal error"))}
        onError={onErr3}
        locale="zh"
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "允许执行" }));
    await act(async () => {
      await Promise.resolve();
    });
    expect(screen.queryByText("已批准")).toBeNull();
    expect(screen.getByRole("alert")).toBeTruthy();
    expect(onErr3).toHaveBeenCalledTimes(1);
    unmount3();

    // 4. 409 / APPROVAL_ALREADY_DECIDED converges silently without rollback or error alert
    const onErr4 = vi.fn();
    render(
      <ToneApprovalCard
        title="并发冲突静默收敛"
        riskLevel="low"
        onApprove={() =>
          Promise.reject(
            Object.assign(new Error("already decided"), {
              status: 409,
              code: "APPROVAL_ALREADY_DECIDED",
            }),
          )
        }
        onError={onErr4}
        locale="zh"
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "允许执行" }));
    await act(async () => {
      await Promise.resolve();
    });
    expect(screen.getByText("已批准")).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(onErr4).not.toHaveBeenCalled();
  });

  it("enforces 1500ms typing guard (heldApprovalIds), live_sse-only sticky toast, and zero-flicker cross-client convergence", () => {
    let overlay = createApprovalDecisionOverlayState();

    // Pop-in approval while user typed 200ms ago -> held in heldApprovalIds, 0 keyboard misfires
    overlay = registerIncomingApproval(overlay, "apr-1", {
      composerFocused: true,
      lastTypedAt: 10_000,
      nowMs: 10_200,
    });
    expect(overlay.pendingApprovals).toEqual(["apr-1"]);
    expect(overlay.heldApprovalIds.has("apr-1")).toBe(true);
    expect(
      canKeyboardActOnApproval(overlay, "apr-1", {
        composerFocused: true,
        lastTypedAt: 10_000,
        nowMs: 10_500,
      }),
    ).toBe(false);

    // New approval after 1500ms idle -> NOT held, keyboard action allowed
    overlay = registerIncomingApproval(overlay, "apr-2", {
      composerFocused: true,
      lastTypedAt: 10_000,
      nowMs: 11_500,
    });
    expect(overlay.heldApprovalIds.has("apr-2")).toBe(false);
    expect(
      canKeyboardActOnApproval(overlay, "apr-2", {
        composerFocused: true,
        lastTypedAt: 10_000,
        nowMs: 11_500,
      }),
    ).toBe(true);

    // Sticky toast rules: live_sse only, silent on same visible thread
    const liveItem: ApprovalStickyItem = {
      id: "apr-1",
      threadId: "thread-B",
      title: "修改生产配置",
      riskLevel: "high",
      impactSummary: "将更新 3 项服务参数",
      receivedVia: "live_sse",
    };
    const historyItem: ApprovalStickyItem = {
      id: "apr-hist",
      threadId: "thread-C",
      title: "历史同步审批",
      riskLevel: "medium",
      receivedVia: "history_sync",
    };

    expect(
      shouldShowApprovalStickyToast(historyItem, {
        activeThreadId: "thread-A",
        documentVisible: true,
      }),
    ).toBe(false);
    expect(
      shouldShowApprovalStickyToast(liveItem, {
        activeThreadId: "thread-B",
        documentVisible: true,
      }),
    ).toBe(false);
    expect(
      shouldShowApprovalStickyToast(liveItem, {
        activeThreadId: "thread-A",
        documentVisible: true,
      }),
    ).toBe(true);

    const onInspect = vi.fn();
    const { rerender } = render(
      <ToneApprovalStickyToast
        items={[liveItem, historyItem]}
        activeThreadId="thread-A"
        documentVisible={true}
        resolvedByApprovalId={overlay.resolvedByApprovalId}
        onInspect={onInspect}
        locale="zh"
      />,
    );

    expect(screen.getByText("修改生产配置")).toBeTruthy();
    expect(screen.queryByText("历史同步审批")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "前往审批" }));
    expect(onInspect).toHaveBeenCalledWith(liveItem);

    // Cross-client decision writes resolvedByApprovalId AND removes from pendingApprovals -> toast disappears with zero flicker
    overlay = applyCrossClientApprovalDecision(overlay, {
      id: "apr-1",
      status: "approved",
      decidedBy: "admin",
      decidedAt: 12_000,
    });
    expect(overlay.resolvedByApprovalId["apr-1"]?.status).toBe("approved");
    expect(overlay.pendingApprovals).not.toContain("apr-1");
    expect(overlay.heldApprovalIds.has("apr-1")).toBe(false);

    rerender(
      <ToneApprovalStickyToast
        items={[liveItem]}
        activeThreadId="thread-A"
        documentVisible={true}
        resolvedByApprovalId={overlay.resolvedByApprovalId}
        locale="zh"
      />,
    );
    expect(screen.queryByText("修改生产配置")).toBeNull();
  });
});

// ============================================================================
// 4. `ToneClarificationCard`
// ============================================================================
describe("ToneClarificationCard", () => {
  it("strips multi-locale recommended suffixes for ToneBadge display while submitting 100% verbatim raw label", async () => {
    vi.useFakeTimers();
    const samples = [
      { raw: "Use PostgreSQL (Recommended)", expectedDisplay: "Use PostgreSQL" },
      { raw: "优先按季度汇总（推荐）", expectedDisplay: "优先按季度汇总" },
      { raw: "優先按季度匯總（推薦）", expectedDisplay: "優先按季度匯總" },
      { raw: "四半期ごとに集計（おすすめ）", expectedDisplay: "四半期ごとに集計" },
    ];

    for (const s of samples) {
      const stripped = stripRecommendedSuffix(s.raw);
      expect(stripped.isRecommended).toBe(true);
      expect(stripped.displayLabel).toBe(s.expectedDisplay);
      expect(stripped.rawLabel).toBe(s.raw);
    }

    const onSubmit = vi.fn();
    const questions: ToneClarificationQuestion[] = [
      {
        id: "q-locale",
        prompt: "请选择输出格式",
        options: [
          { id: "o1", label: "优先按季度汇总（推荐）", description: "更适合管理层审阅" },
          { id: "o2", label: "按月度明细展开" },
        ],
      },
    ];

    render(<ToneClarificationCard questions={questions} onSubmit={onSubmit} locale="zh" />);

    expect(screen.getByText("优先按季度汇总")).toBeTruthy();
    expect(screen.getByText("推荐")).toBeTruthy();
    expect(screen.queryByText("优先按季度汇总（推荐）")).toBeNull();

    fireEvent.click(screen.getByRole("radio", { name: /优先按季度汇总/ }));
    fireEvent.click(screen.getByRole("button", { name: "确认提交" }));

    await act(async () => {
      vi.advanceTimersByTime(50);
    });
    expect(onSubmit).toHaveBeenCalledWith({ "q-locale": "优先按季度汇总（推荐）" });
  });

  it("prevents 1-9 hotkey misfires when composer non-empty, within 1500ms typing, during IME, or custom input focused; works when idle+empty", () => {
    let nowMs = 20_000;
    const questions: ToneClarificationQuestion[] = [
      {
        id: "q1",
        prompt: "请选择分析维度",
        options: [
          { id: "a", label: "按地区" },
          { id: "b", label: "按渠道" },
        ],
      },
    ];

    // 1. composerEmpty=false -> 0 misfires
    const { rerender } = render(
      <ToneClarificationCard
        questions={questions}
        onSubmit={() => {}}
        composerEmpty={false}
        lastComposerTypedAt={0}
        now={() => nowMs}
        locale="zh"
      />,
    );
    fireEvent.keyDown(window, { key: "1" });
    expect(screen.getByRole("radio", { name: /按地区/ }).getAttribute("aria-checked")).toBe(
      "false",
    );

    // 2. Within 1500ms of typing -> 0 misfires
    rerender(
      <ToneClarificationCard
        questions={questions}
        onSubmit={() => {}}
        composerEmpty={true}
        lastComposerTypedAt={19_000}
        now={() => nowMs}
        locale="zh"
      />,
    );
    fireEvent.keyDown(window, { key: "1" });
    expect(screen.getByRole("radio", { name: /按地区/ }).getAttribute("aria-checked")).toBe(
      "false",
    );

    // 3. Past 1500ms, but IME isComposing -> 0 misfires
    nowMs = 22_000;
    fireEvent.keyDown(window, { key: "1", isComposing: true });
    expect(screen.getByRole("radio", { name: /按地区/ }).getAttribute("aria-checked")).toBe(
      "false",
    );

    // 4. Custom input focused -> 0 misfires
    const otherInput = screen.getByRole("textbox", { name: "其他补充" });
    otherInput.focus();
    fireEvent.keyDown(window, { key: "1" });
    expect(screen.getByRole("radio", { name: /按地区/ }).getAttribute("aria-checked")).toBe(
      "false",
    );

    // 5. Idle + empty + no input focused -> 1 selects option 1 cleanly!
    otherInput.blur();
    fireEvent.keyDown(window, { key: "1" });
    expect(screen.getByRole("radio", { name: /按地区/ }).getAttribute("aria-checked")).toBe("true");
  });

  it("blocks bare Enter without selection, paginates 1/N with 45ms hitstop, collapses on Esc, and enforces clamp() scroll height", async () => {
    vi.useFakeTimers();
    const onSubmit = vi.fn();
    const onCollapseChange = vi.fn();
    const questions: ToneClarificationQuestion[] = [
      {
        id: "q1",
        prompt: "第一题：选择范围",
        options: [{ label: "全部空间" }, { label: "仅当前空间" }],
      },
      {
        id: "q2",
        prompt: "第二题：选择粒度",
        options: [{ label: "汇总" }, { label: "逐条明细" }],
      },
    ];

    const { container } = render(
      <ToneClarificationCard
        questions={questions}
        onSubmit={onSubmit}
        onCollapseChange={onCollapseChange}
        composerEmpty={true}
        lastComposerTypedAt={0}
        now={() => 50_000}
        locale="zh"
      />,
    );

    // Scroll container maxHeight uses exact clamp formula
    const scrollEl = container.querySelector(
      '[data-slot="clarification-options-scroll"]',
    ) as HTMLElement;
    expect(scrollEl.style.maxHeight).toBe("clamp(132px, min(calc(100vh - 430px), 36vh), 320px)");

    // Pagination starts at 1 / 2
    expect(screen.getByText("1 / 2")).toBeTruthy();

    // Bare Enter with no selection MUST NOT advance or submit
    fireEvent.keyDown(window, { key: "Enter" });
    expect(screen.getByText("1 / 2")).toBeTruthy();
    expect(onSubmit).not.toHaveBeenCalled();

    // Esc collapses to 稍后回答 pill, clicking expands back
    fireEvent.keyDown(window, { key: "Escape" });
    expect(onCollapseChange).toHaveBeenCalledWith(true);
    expect(screen.getByText("稍后回答")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: /稍后回答/ }));
    expect(onCollapseChange).toHaveBeenCalledWith(false);

    // Select option 1 -> Enter advances to 2 / 2
    fireEvent.keyDown(window, { key: "1" });
    fireEvent.keyDown(window, { key: "Enter" });
    expect(screen.getByText("2 / 2")).toBeTruthy();

    // Select option 2 on final question -> Enter triggers 45ms Hitstop before onSubmit
    fireEvent.keyDown(window, { key: "2" });
    fireEvent.keyDown(window, { key: "Enter" });
    await act(async () => {
      vi.advanceTimersByTime(44);
    });
    expect(onSubmit).not.toHaveBeenCalled();

    await act(async () => {
      vi.advanceTimersByTime(1);
    });
    expect(onSubmit).toHaveBeenCalledWith({ q1: "全部空间", q2: "逐条明细" });
  });

  it("returns unsubmitted custom drafts joined with \\n\\n on unmount and merges without overwriting existing composer draft", () => {
    expect(mergeReturnedClarifyDraft("已有草稿", "补充内容")).toBe("已有草稿\n\n补充内容");
    expect(mergeReturnedClarifyDraft("   ", "补充内容")).toBe("补充内容");
    expect(mergeReturnedClarifyDraft("已有草稿", "   ")).toBe("已有草稿");

    const onReturnDraftToComposer = vi.fn();
    const questions: ToneClarificationQuestion[] = [
      { id: "q1", prompt: "问题一", options: [{ label: "A" }] },
      { id: "q2", prompt: "问题二", options: [{ label: "B" }] },
    ];

    const { unmount } = render(
      <ToneClarificationCard
        questions={questions}
        onSubmit={() => {}}
        onReturnDraftToComposer={onReturnDraftToComposer}
        locale="zh"
      />,
    );

    const input1 = screen.getByRole("textbox", { name: "其他补充" });
    fireEvent.change(input1, { target: { value: "第一题自定义说明" } });
    fireEvent.click(screen.getByRole("button", { name: "下一题" }));

    const input2 = screen.getByRole("textbox", { name: "其他补充" });
    fireEvent.change(input2, { target: { value: "第二题自定义说明" } });

    unmount();
    expect(onReturnDraftToComposer).toHaveBeenCalledTimes(1);
    expect(onReturnDraftToComposer).toHaveBeenCalledWith(
      "第一题自定义说明\n\n第二题自定义说明",
      expect.any(String),
    );
  });
});

// ============================================================================
// 5. Honest `ToneTokenMeter`
// ============================================================================
describe("Honest ToneTokenMeter", () => {
  it("computes honest compact trigger % with outputReserve, configuredCompactPct, and agentCompactWindowPct", () => {
    // 200k window, 32k outputReserve -> reserveLimited = floor((168/200)*100) = 84%
    expect(
      computeHonestCompactTriggerPct({
        contextWindow: 200_000,
        outputReserve: 32_000,
        configuredCompactPct: 90,
        agentCompactWindowPct: 95,
      }),
    ).toBe(84);

    // configuredCompactPct wins when lowest
    expect(
      computeHonestCompactTriggerPct({
        contextWindow: 200_000,
        outputReserve: 20_000,
        configuredCompactPct: 72,
        agentCompactWindowPct: 85,
      }),
    ).toBe(72);

    // agentCompactWindowPct wins when lowest
    expect(
      computeHonestCompactTriggerPct({
        contextWindow: 200_000,
        outputReserve: 10_000,
        configuredCompactPct: 90,
        agentCompactWindowPct: 68,
      }),
    ).toBe(68);
  });

  it("resolves all 4 semantic color tiers and hides silently when < 50% and triggerPct - pct > 15", () => {
    const low = resolveContextGaugeState({ usedTokens: 30_000, maxTokens: 100_000 });
    expect(low).toMatchObject({
      pct: 30,
      hiddenByDefault: true,
      thresholdLevel: "normal",
      colorVar: "--tone-ink-muted",
    });

    // Near trigger (triggerPct = 55%, pct = 42% -> 55 - 42 = 13 <= 15) -> visible even though < 50%!
    const nearTrigger = resolveContextGaugeState({
      usedTokens: 42_000,
      maxTokens: 100_000,
      configuredCompactPct: 55,
    });
    expect(nearTrigger.hiddenByDefault).toBe(false);

    const mid = resolveContextGaugeState({ usedTokens: 60_000, maxTokens: 100_000 });
    expect(mid).toMatchObject({
      hiddenByDefault: false,
      thresholdLevel: "normal",
      colorVar: "--tone-chart-2",
    });

    const warn = resolveContextGaugeState({ usedTokens: 80_000, maxTokens: 100_000 });
    expect(warn).toMatchObject({
      hiddenByDefault: false,
      thresholdLevel: "warning",
      colorVar: "--tone-warning",
    });

    const danger = resolveContextGaugeState({
      usedTokens: 86_000,
      maxTokens: 100_000,
      configuredCompactPct: 85,
    });
    expect(danger).toMatchObject({
      hiddenByDefault: false,
      thresholdLevel: "danger",
      colorVar: "--tone-danger",
    });
  });

  it("hides silently by default at < 50%, renders zero jargon in L0, shows trigger marker & onCompact in L1, and detailed metrics in L2", () => {
    const { container: hiddenContainer } = render(
      <ToneTokenMeter
        usedTokens={40_000}
        maxTokens={128_000}
        estimatedCostUsd={0.045}
        tokensPerSec={78}
        locale="zh"
      />,
    );
    expect(hiddenContainer.innerHTML).toBe("");

    const onCompact = vi.fn();
    render(
      <ToneTokenMeter
        usedTokens={96_000}
        maxTokens={128_000}
        outputReserve={16_000}
        configuredCompactPct={82}
        model="claude-sonnet-4"
        cacheHitRate={0.83}
        estimatedCostUsd={0.123}
        tokensPerSec={64}
        onCompact={onCompact}
        locale="zh"
      />,
    );

    const triggerBtn = screen.getByRole("button", { name: /75%/ });
    expect(triggerBtn.getAttribute("data-slot")).toBe("tone-token-meter");
    expect(triggerBtn.getAttribute("data-threshold")).toBe("warning");
    expect(triggerBtn.getAttribute("data-trigger-pct")).toBe("82");

    // L0 renders ZERO k / t/s / $ jargon
    const l0Text = triggerBtn.textContent ?? "";
    expect(l0Text).not.toMatch(/\b\d+(?:\.\d+)?k\b|t\/s|\$/i);

    // Open L1 popover -> trigger marker + onCompact button
    fireEvent.click(triggerBtn);
    const marker = document.querySelector('[data-slot="compact-trigger-marker"]') as HTMLElement;
    expect(marker).not.toBeNull();
    expect(marker.getAttribute("data-trigger-pct")).toBe("82");
    expect(marker.style.left).toBe("82%");

    fireEvent.click(screen.getByRole("button", { name: "立即整理对话记忆" }));
    expect(onCompact).toHaveBeenCalledTimes(1);

    // Open L2 disclosure -> model, cost, throughput, cache hit rate
    const l2Btn = document.querySelector(
      '[data-slot="tone-l2-disclosure"] button',
    ) as HTMLButtonElement;
    expect(l2Btn).not.toBeNull();
    fireEvent.click(l2Btn);
    expect(screen.getByText("claude-sonnet-4")).toBeTruthy();
    expect(screen.getByText("$0.123")).toBeTruthy();
    expect(screen.getByText("64 t/s")).toBeTruthy();
    expect(screen.getByText("83%")).toBeTruthy();
  });
});
