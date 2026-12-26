import { fireEvent, render, screen } from "@testing-library/react";
import * as React from "react";
import { describe, expect, it, vi } from "vitest";

import { ToneChatThread, type ToneChatThreadMessage } from "@/components/tone/chat-thread";
import { TonePromptComposer } from "@/components/ui/prompt-composer";
import {
  useApprovalTypingGuard,
  useStopSendCoyoteGuard,
} from "@/components/ui/use-stop-send-coyote-guard";

describe("TonePromptComposer 4-layer CJK IME & Safari 16ms guard", () => {
  it("blocks Enter during compositionstart, isComposing, keyCode 229, and <=16ms after compositionend (Safari/WebKit)", () => {
    let nowMs = 1000;
    const onSubmit = vi.fn();

    render(
      <TonePromptComposer
        value="你好世界"
        onChange={() => {}}
        onSubmit={onSubmit}
        now={() => nowMs}
        locale="zh"
      />,
    );

    const textarea = screen.getByRole("combobox");

    // Layer 1: compositionstart active (even if synthetic keydown has isComposing=false)
    fireEvent.compositionStart(textarea);
    fireEvent.keyDown(textarea, { key: "Enter", isComposing: false, keyCode: 13 });
    expect(onSubmit).not.toHaveBeenCalled();

    // Layer 4 (Safari/WebKit): compositionend at t=1000, Enter at t=1010 (+10ms <= 16ms) -> blocked
    fireEvent.compositionEnd(textarea);
    nowMs = 1010;
    fireEvent.keyDown(textarea, { key: "Enter", isComposing: false, keyCode: 13 });
    expect(onSubmit).not.toHaveBeenCalled();

    // At t=1020 (+20ms > 16ms) -> allowed
    nowMs = 1020;
    fireEvent.keyDown(textarea, { key: "Enter", isComposing: false, keyCode: 13 });
    expect(onSubmit).toHaveBeenCalledTimes(1);

    // Layer 2: native isComposing=true -> blocked
    nowMs = 2000;
    fireEvent.keyDown(textarea, { key: "Enter", isComposing: true, keyCode: 13 });
    expect(onSubmit).toHaveBeenCalledTimes(1);

    // Layer 3: keyCode === 229 -> blocked
    nowMs = 2100;
    fireEvent.keyDown(textarea, { key: "Enter", isComposing: false, keyCode: 229 });
    expect(onSubmit).toHaveBeenCalledTimes(1);
  });
});

describe("TonePromptComposer dual-layer Stop->Send coyote guard", () => {
  it("blocks pointer Send for 500ms after manual Stop while letting keyboard Enter pass immediately", () => {
    let nowMs = 10_000;
    const onSubmit = vi.fn();
    const onStop = vi.fn();

    const { rerender } = render(
      <TonePromptComposer
        value="继续分析"
        onChange={() => {}}
        onSubmit={onSubmit}
        onStop={onStop}
        streaming={true}
        threadId="thread-a"
        now={() => nowMs}
        locale="zh"
      />,
    );

    // Click Stop at t=10000
    const stopBtn = screen.getByRole("button", { name: "停止" });
    fireEvent.click(stopBtn);
    expect(onStop).toHaveBeenCalledTimes(1);

    // Stream settles at t=10000
    rerender(
      <TonePromptComposer
        value="继续分析"
        onChange={() => {}}
        onSubmit={onSubmit}
        onStop={onStop}
        streaming={false}
        threadId="thread-a"
        now={() => nowMs}
        locale="zh"
      />,
    );

    const sendBtn = screen.getByRole("button", { name: "发送" });
    const textarea = screen.getByRole("combobox");

    // Pointer click at +100ms & +499ms -> blocked by 500ms manual Stop coyote guard
    nowMs = 10_100;
    fireEvent.click(sendBtn);
    nowMs = 10_499;
    fireEvent.click(sendBtn);
    expect(onSubmit).not.toHaveBeenCalled();

    // Keyboard Enter at +499ms -> NEVER blocked by pointer coyote window!
    fireEvent.keyDown(textarea, { key: "Enter", isComposing: false, keyCode: 13 });
    expect(onSubmit).toHaveBeenCalledTimes(1);

    // Pointer click at +500ms -> allowed
    nowMs = 10_500;
    fireEvent.click(sendBtn);
    expect(onSubmit).toHaveBeenCalledTimes(2);
  });

  it("blocks pointer Send for 350ms after natural stream end, resets on thread switch, and tracks 10s stop patience", () => {
    let nowMs = 20_000;
    const onSubmit = vi.fn();

    const { rerender } = render(
      <TonePromptComposer
        value="下一条问题"
        onChange={() => {}}
        onSubmit={onSubmit}
        onStop={() => {}}
        streaming={true}
        threadId="thread-1"
        now={() => nowMs}
        locale="zh"
      />,
    );

    // Natural stream completion (streaming: true -> false without clicking Stop)
    rerender(
      <TonePromptComposer
        value="下一条问题"
        onChange={() => {}}
        onSubmit={onSubmit}
        onStop={() => {}}
        streaming={false}
        threadId="thread-1"
        now={() => nowMs}
        locale="zh"
      />,
    );

    const sendBtn = screen.getByRole("button", { name: "发送" });
    const textarea = screen.getByRole("combobox");

    // +349ms pointer click blocked
    nowMs = 20_349;
    fireEvent.click(sendBtn);
    expect(onSubmit).not.toHaveBeenCalled();

    // Keyboard Enter passes inside natural 350ms window
    fireEvent.keyDown(textarea, { key: "Enter", isComposing: false, keyCode: 13 });
    expect(onSubmit).toHaveBeenCalledTimes(1);

    // +350ms pointer click allowed
    nowMs = 20_350;
    fireEvent.click(sendBtn);
    expect(onSubmit).toHaveBeenCalledTimes(2);

    // Arm another natural end on thread-1, then immediately switch to thread-2 -> guard clears
    rerender(
      <TonePromptComposer
        value="切换线程后发送"
        onChange={() => {}}
        onSubmit={onSubmit}
        onStop={() => {}}
        streaming={true}
        threadId="thread-1"
        now={() => nowMs}
        locale="zh"
      />,
    );
    nowMs = 30_000;
    rerender(
      <TonePromptComposer
        value="切换线程后发送"
        onChange={() => {}}
        onSubmit={onSubmit}
        onStop={() => {}}
        streaming={false}
        threadId="thread-1"
        now={() => nowMs}
        locale="zh"
      />,
    );
    nowMs = 30_010;
    rerender(
      <TonePromptComposer
        value="切换线程后发送"
        onChange={() => {}}
        onSubmit={onSubmit}
        onStop={() => {}}
        streaming={false}
        threadId="thread-2"
        now={() => nowMs}
        locale="zh"
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "发送" }));
    expect(onSubmit).toHaveBeenCalledTimes(3);
  });

  it("reports stop patience exceeded after 10000ms if streaming never stops", () => {
    let nowMs = 50_000;
    let latestGuard: ReturnType<typeof useStopSendCoyoteGuard> | null = null;

    function Harness() {
      latestGuard = useStopSendCoyoteGuard({ streaming: true, now: () => nowMs });
      return null;
    }

    render(<Harness />);
    expect(latestGuard).not.toBeNull();
    latestGuard!.markManualStop();

    nowMs = 59_999;
    expect(latestGuard!.isStopPatienceExceeded()).toBe(false);

    nowMs = 60_000;
    expect(latestGuard!.isStopPatienceExceeded()).toBe(true);
  });
});

describe("1500ms approval typing guard", () => {
  it("prevents accidental keyboard rejection of pop-in approval cards within 1500ms of composer typing", () => {
    let nowMs = 100_000;
    const onReject = vi.fn();

    function ComposerWithApprovalHarness() {
      const [text, setText] = React.useState("");
      const typingGuard = useApprovalTypingGuard({ now: () => nowMs });

      return (
        <div>
          <TonePromptComposer
            value={text}
            onChange={setText}
            onSubmit={() => {}}
            onTypingActivity={typingGuard.recordTypingActivity}
            now={() => nowMs}
            locale="zh"
          />
          <div
            data-testid="approval-card"
            tabIndex={0}
            onKeyDown={(e) => {
              if (e.key === "Escape" && typingGuard.canExecuteApprovalAction("keyboard")) {
                onReject("keyboard");
              }
            }}
          >
            <button
              type="button"
              onClick={() => {
                if (typingGuard.canExecuteApprovalAction("pointer")) {
                  onReject("pointer");
                }
              }}
            >
              拒绝审批
            </button>
          </div>
        </div>
      );
    }

    render(<ComposerWithApprovalHarness />);
    const textarea = screen.getByRole("combobox");
    const card = screen.getByTestId("approval-card");

    // User types in composer at t=100000
    fireEvent.change(textarea, { target: { value: "正在输入中" } });

    // Pop-in approval card receives Escape at +300ms and +1499ms -> blocked!
    nowMs = 100_300;
    fireEvent.keyDown(card, { key: "Escape" });
    nowMs = 101_499;
    fireEvent.keyDown(card, { key: "Escape" });
    expect(onReject).not.toHaveBeenCalled();

    // Explicit pointer click is still intentional and allowed
    fireEvent.click(screen.getByRole("button", { name: "拒绝审批" }));
    expect(onReject).toHaveBeenCalledTimes(1);
    expect(onReject).toHaveBeenLastCalledWith("pointer");

    // At +1500ms, keyboard approval shortcut unlocks cleanly
    nowMs = 101_500;
    fireEvent.keyDown(card, { key: "Escape" });
    expect(onReject).toHaveBeenCalledTimes(2);
    expect(onReject).toHaveBeenLastCalledWith("keyboard");
  });
});

describe("ToneChatThread SendKey DOM stability", () => {
  it("preserves the exact message article DOM node when optimistic ID promotes to server ID with same clientSendKey", () => {
    const initialMessages: ToneChatThreadMessage[] = [
      {
        id: "opt-msg-1",
        clientSendKey: "send-key-1",
        role: "user",
        content: "请帮我总结一下",
      },
    ];

    const { container, rerender } = render(
      <ToneChatThread messages={initialMessages} threadKey="t-1" locale="zh" />,
    );

    const firstArticle = container.querySelector("article");
    expect(firstArticle).not.toBeNull();

    const promotedMessages: ToneChatThreadMessage[] = [
      {
        id: "srv-msg-9001",
        clientSendKey: "send-key-1",
        role: "user",
        content: "请帮我总结一下",
      },
    ];

    rerender(<ToneChatThread messages={promotedMessages} threadKey="t-1" locale="zh" />);

    const secondArticle = container.querySelector("article");
    expect(secondArticle).toBe(firstArticle);
  });
});
