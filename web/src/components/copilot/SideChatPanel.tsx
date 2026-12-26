"use client";

/* @tone-ui-primitive */

import { ToneBadge } from "@/components/ui/badge";
import { ToneButton } from "@/components/ui/button";
import { TONE_ICON_STROKE } from "@/components/ui/icons";
import { toneCn } from "@/lib/tone-cn";
import { isToneZhLocale, type ToneLocale } from "@/lib/tone-format";
import { useToneLocale } from "@/lib/tone-runtime";
import { ArrowUpLeft, Lock, Send, Unlock, X } from "lucide-react";
import * as React from "react";

/** Virtual draft key prefix for lazy side-chat branches (0 backend requests before first send). */
export const SIDE_CHAT_DRAFT_PREFIX = "__side__:";

export type SideChatMode = "plan" | "act";

/** Builds the deterministic virtual draft key `__side__:<parentThreadId>`. */
export function buildSideChatDraftKey(parentThreadId: string): string {
  return `${SIDE_CHAT_DRAFT_PREFIX}${parentThreadId.trim() || "root"}`;
}

/** Detects `/side` or `/btw` entry commands and extracts any trailing prompt text. */
export function parseSideChatCommand(input: string): { matched: boolean; prompt: string } {
  const trimmed = input.trim();
  const match = trimmed.match(/^\/(side|btw)(?:\s+([\s\S]*))?$/i);
  if (!match) return { matched: false, prompt: "" };
  return { matched: true, prompt: (match[2] ?? "").trim() };
}

/** Matches `⌘⌥S` (macOS) or `Ctrl+Alt+S` shortcut for opening side chat. */
export function isSideChatShortcut(
  event: Pick<KeyboardEvent, "metaKey" | "ctrlKey" | "altKey" | "key">,
): boolean {
  return (event.metaKey || event.ctrlKey) && event.altKey && event.key.toLowerCase() === "s";
}

export interface SideChatMessage {
  id: string;
  role: "user" | "assistant";
  content: string;
}

export interface SideChatBranchCreatePayload {
  draftKey: string;
  parentThreadId: string;
  baseMessageId?: string;
  /** Default `true`: hides pre-fork main thread history in side chat view. */
  skipBase: boolean;
  /** Default locked `"plan"` (read-only); `"act"` only if user explicitly toggles unlock. */
  mode: SideChatMode;
  firstMessage: string;
  excerpt?: string;
}

export interface SideChatBringBackSnippet {
  parentThreadId: string;
  branchId: string;
  sourceMessageId: string;
  excerpt?: string;
  markdownCapsule: string;
}

export interface SideChatPanelProps {
  parentThreadId: string;
  baseMessageId?: string;
  /** Optional excerpt capsule captured from SelectionFloatingToolbar. */
  initialExcerpt?: string;
  /** Optional initial prompt prefilled from `/side <prompt>` or `/btw <prompt>`. */
  initialPrompt?: string;
  /** Hide pre-fork parent history by default (`skipBase = true`). */
  skipBase?: boolean;
  /** Called lazily ONLY on the first user submit (0 backend calls on mount). */
  onCreateBranch?: (
    payload: SideChatBranchCreatePayload,
  ) =>
    | Promise<{ branchId: string; reply?: string } | void>
    | { branchId: string; reply?: string }
    | void;
  /** Called for subsequent sends after the branch is materialized. */
  onSendMessage?: (params: {
    branchId: string;
    text: string;
    mode: SideChatMode;
  }) => Promise<string | void> | string | void;
  /** Packages a side-chat answer as a compact Snippet capsule back into the main thread composer. */
  onBringBack?: (snippet: SideChatBringBackSnippet) => void;
  onClose?: () => void;
  locale?: ToneLocale;
  className?: string;
}

const SIDE_CHAT_COPY = {
  zh: {
    broughtBackHeader: "> **旁聊结论带回**",
    panelLabel: "旁聊窗口",
    title: "旁聊追问",
    readOnly: "只读模式",
    writeEnabled: "已解锁修改",
    allowEdits: "解锁写入",
    lockReadOnly: "切回只读",
    closeLabel: "关闭旁聊",
    excerptPrefix: "摘录：",
    emptyHint: "在旁聊中自由追问，不会污染主对话上下文；发送首条消息时才会创建分支。",
    bringBack: "带回主线",
    placeholder: "输入旁聊问题…",
    inputLabel: "旁聊输入框",
    send: "发送",
  },
  en: {
    broughtBackHeader: "> **Brought back from side chat**",
    panelLabel: "Side chat",
    title: "Side chat",
    readOnly: "Read-only",
    writeEnabled: "Write enabled",
    allowEdits: "Allow edits",
    lockReadOnly: "Lock read-only",
    closeLabel: "Close side chat",
    excerptPrefix: "Excerpt: ",
    emptyHint:
      "Ask follow-ups here without cluttering the main thread. A branch is created lazily on your first message.",
    bringBack: "Bring back",
    placeholder: "Ask a side question…",
    inputLabel: "Side chat input",
    send: "Send",
  },
} as const;

/**
 * `/side` & `/btw` Lazy-Branch Read-Only Side Chat Panel (ADR-0017 PR-08):
 * - Opens immediately with virtual draft key `__side__:<parentThreadId>` (0 backend requests on open)
 * - Materializes backend branch atomically on first send with `baseMessageId` and `skipBase: true`
 * - Strictly defaults to read-only `mode: "plan"` (blocks write tools unless user manually unlocks)
 * - Supports one-click `Bring back` to package answers into the main thread composer
 * - Marks root `data-side-chat="true"` to prevent nested side-chat spawning
 */
export function SideChatPanel({
  parentThreadId,
  baseMessageId,
  initialExcerpt,
  initialPrompt = "",
  skipBase = true,
  onCreateBranch,
  onSendMessage,
  onBringBack,
  onClose,
  locale: localeProp,
  className = "",
}: SideChatPanelProps) {
  const activeLocale = useToneLocale(localeProp);
  const copy = SIDE_CHAT_COPY[isToneZhLocale(activeLocale) ? "zh" : "en"];

  const draftKey = React.useMemo(() => buildSideChatDraftKey(parentThreadId), [parentThreadId]);
  const [branchId, setBranchId] = React.useState<string | null>(null);
  const [mode, setMode] = React.useState<SideChatMode>("plan");
  const [input, setInput] = React.useState(initialPrompt);
  const [messages, setMessages] = React.useState<SideChatMessage[]>([]);
  const [sending, setSending] = React.useState(false);

  const handleToggleMode = () => {
    setMode((prev) => (prev === "plan" ? "act" : "plan"));
  };

  const handleSubmit = async (e?: React.FormEvent) => {
    e?.preventDefault();
    const trimmed = input.trim();
    if (!trimmed || sending) return;

    const userMsg: SideChatMessage = {
      id: `side-u-${Date.now()}`,
      role: "user",
      content: trimmed,
    };
    setMessages((prev) => [...prev, userMsg]);
    setInput("");
    setSending(true);

    try {
      let activeBranchId = branchId;
      let replyText: string | undefined;

      if (!activeBranchId) {
        const created = await onCreateBranch?.({
          draftKey,
          parentThreadId,
          baseMessageId,
          skipBase,
          mode,
          firstMessage: trimmed,
          excerpt: initialExcerpt,
        });
        activeBranchId = created?.branchId ?? `branch-${parentThreadId}-${Date.now()}`;
        setBranchId(activeBranchId);
        replyText = created?.reply;
      } else {
        const res = await onSendMessage?.({
          branchId: activeBranchId,
          text: trimmed,
          mode,
        });
        if (typeof res === "string") {
          replyText = res;
        }
      }

      if (replyText) {
        setMessages((prev) => [
          ...prev,
          {
            id: `side-a-${Date.now()}`,
            role: "assistant",
            content: replyText,
          },
        ]);
      }
    } finally {
      setSending(false);
    }
  };

  const handleBringBack = (msg: SideChatMessage) => {
    const capsuleLines = [
      copy.broughtBackHeader,
      ...msg.content.split("\n").map((line) => `> ${line}`),
    ];
    onBringBack?.({
      parentThreadId,
      branchId: branchId ?? draftKey,
      sourceMessageId: msg.id,
      excerpt: initialExcerpt,
      markdownCapsule: capsuleLines.join("\n"),
    });
  };

  return (
    <section
      data-slot="side-chat-panel"
      data-side-chat="true"
      data-draft-key={draftKey}
      data-branch-id={branchId ?? ""}
      data-mode={mode}
      data-skip-base={skipBase ? "true" : "false"}
      aria-label={copy.panelLabel}
      className={toneCn(
        "flex h-full flex-col overflow-hidden rounded-[var(--tone-radius-xl)] border border-[var(--tone-border)] bg-[var(--tone-bg-surface)]",
        className,
      )}
    >
      {/* Header */}
      <div className="flex items-center justify-between gap-2 border-b border-[var(--tone-border-subtle)] bg-[var(--tone-bg-subtle)] px-3.5 py-2.5">
        <div className="flex min-w-0 items-center gap-2">
          <span className="truncate text-[length:var(--tone-text-sm)] font-semibold text-[var(--tone-ink)]">
            {copy.title}
          </span>
          <ToneBadge tone={mode === "plan" ? "neutral" : "warning"}>
            {mode === "plan" ? copy.readOnly : copy.writeEnabled}
          </ToneBadge>
        </div>

        <div className="flex shrink-0 items-center gap-1.5">
          <button
            type="button"
            data-slot="side-chat-mode-toggle"
            aria-pressed={mode === "act"}
            onClick={handleToggleMode}
            className="tone-focus inline-flex cursor-pointer items-center gap-1 rounded-[var(--tone-radius-sm)] border border-[var(--tone-border)] bg-[var(--tone-bg-surface)] px-2 py-1 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-secondary)] transition-colors duration-[var(--tone-dur-micro)] hover:border-[var(--tone-border-hover)] hover:text-[var(--tone-ink)]"
          >
            {mode === "plan" ? (
              <Lock size={12} strokeWidth={TONE_ICON_STROKE} />
            ) : (
              <Unlock size={12} strokeWidth={TONE_ICON_STROKE} />
            )}
            <span>{mode === "plan" ? copy.allowEdits : copy.lockReadOnly}</span>
          </button>

          {onClose && (
            <button
              type="button"
              onClick={onClose}
              aria-label={copy.closeLabel}
              className="tone-focus cursor-pointer rounded-[var(--tone-radius-sm)] p-1 text-[var(--tone-ink-muted)] hover:bg-[var(--tone-bg-hover)] hover:text-[var(--tone-ink)]"
            >
              <X size={14} strokeWidth={TONE_ICON_STROKE} />
            </button>
          )}
        </div>
      </div>

      {/* Compact Excerpt Capsule */}
      {initialExcerpt && (
        <div
          data-slot="side-chat-excerpt"
          className="border-b border-[var(--tone-border-subtle)] bg-[var(--tone-bg-recessed)] px-3.5 py-2 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-secondary)]"
        >
          <span className="font-medium text-[var(--tone-ink-muted)]">{copy.excerptPrefix}</span>
          <span className="line-clamp-2">{initialExcerpt}</span>
        </div>
      )}

      {/* Message List */}
      <div className="tone-scrollbar flex-1 space-y-3 overflow-y-auto px-3.5 py-3">
        {messages.length === 0 ? (
          <p className="text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]">
            {copy.emptyHint}
          </p>
        ) : (
          messages.map((msg) => (
            <div
              key={msg.id}
              data-role={msg.role}
              className={toneCn(
                "space-y-1.5 rounded-[var(--tone-radius-lg)] px-3 py-2 text-[length:var(--tone-text-sm)]",
                msg.role === "user"
                  ? "ms-6 border border-[var(--tone-border)] bg-[var(--tone-bg-subtle)] text-[var(--tone-ink)]"
                  : "bg-[var(--tone-bg-recessed)] text-[var(--tone-ink)]",
              )}
            >
              <div className="whitespace-pre-wrap">{msg.content}</div>
              {msg.role === "assistant" && onBringBack && (
                <div className="flex justify-end pt-1">
                  <ToneButton
                    size="sm"
                    variant="secondary"
                    data-slot="side-chat-bring-back"
                    onClick={() => handleBringBack(msg)}
                  >
                    <ArrowUpLeft size={12} strokeWidth={TONE_ICON_STROKE} />
                    <span>{copy.bringBack}</span>
                  </ToneButton>
                </div>
              )}
            </div>
          ))
        )}
      </div>

      {/* Composer */}
      <form
        onSubmit={(e) => {
          void handleSubmit(e);
        }}
        className="flex items-center gap-2 border-t border-[var(--tone-border-subtle)] bg-[var(--tone-bg-subtle)] p-2.5"
      >
        <input
          type="text"
          value={input}
          onChange={(e) => setInput(e.target.value)}
          placeholder={copy.placeholder}
          aria-label={copy.inputLabel}
          className="tone-field-surface flex-1 px-3 py-1.5 text-[length:var(--tone-text-sm)]"
        />
        <ToneButton
          type="submit"
          size="sm"
          variant="primary"
          disabled={sending || !input.trim()}
          data-slot="side-chat-send"
        >
          <Send size={12} strokeWidth={TONE_ICON_STROKE} />
          <span>{copy.send}</span>
        </ToneButton>
      </form>
    </section>
  );
}
