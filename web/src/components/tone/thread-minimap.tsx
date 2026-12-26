"use client";

/* @tone-ui-primitive */

import { ToneBadge } from "@/components/ui/badge";
import { ToneButton } from "@/components/ui/button";
import { TONE_ICON_STROKE } from "@/components/ui/icons";
import { toneCn } from "@/lib/tone-cn";
import { isToneZhLocale, type ToneLocale } from "@/lib/tone-format";
import { useToneLocale } from "@/lib/tone-runtime";
import { BookMarked, Check, Copy, X } from "lucide-react";
import * as React from "react";

/** Minimap only renders when thread message count strictly exceeds 5. */
export const MINIMAP_MIN_MESSAGES = 5;

/** Maximum rail height in CSS px. */
export const MINIMAP_MAX_HEIGHT_PX = 320;

/** Normal tick spacing in CSS px. */
export const MINIMAP_GAP_NORMAL_PX = 7;

/** Dense tick spacing in CSS px when thread has many turns. */
export const MINIMAP_GAP_DENSE_PX = 4;

/** Hover preview popover width in CSS px. */
export const MINIMAP_PREVIEW_WIDTH_PX = 260;

/** Hover preview close grace delay in ms. */
export const MINIMAP_CLOSE_DELAY_MS = 140;

export interface MinimapTurnNode {
  id: string;
  role: "user" | "assistant" | "system";
  /** Plain/markdown text extracted lazily ONLY when hovered or exported. */
  content?: string;
  timestamp?: string;
  hasTool?: boolean;
  hasError?: boolean;
}

/**
 * ADR-0007 S5 Human-Review Gate Draft:
 * Strictly locked to `reviewGate: "ADR-0007-S5"` and `status: "pending_human_review"`.
 * Minimap MUST NEVER write directly to the canonical Living KB.
 */
export interface LivingKbProposalDraft {
  id: string;
  threadId?: string;
  title: string;
  summary: string;
  sourceMessageIds: string[];
  bundleMarkdown: string;
  reviewGate: "ADR-0007-S5";
  status: "pending_human_review";
  createdAt: string;
}

/**
 * Lazily extracts a compact hover preview snippet on demand (never run on mount).
 */
export function extractLazyTurnSnippet(content: string | undefined, maxChars = 140): string {
  if (!content) return "";
  const cleaned = content
    .replace(/```[\s\S]*?```/g, " [code] ")
    .replace(/[#>*_`~]/g, "")
    .replace(/\s+/g, " ")
    .trim();
  if (cleaned.length <= maxChars) return cleaned;
  return `${cleaned.slice(0, maxChars).trimEnd()}…`;
}

const MINIMAP_COPY = {
  zh: {
    user: "用户",
    assistant: "助手",
    system: "系统",
    asideLabel: "会话时间轴导航",
    selectMsg: (n: number) => `选择第 ${n} 条消息`,
    jumpMsg: (n: number) => `跳转到第 ${n} 条消息`,
    selectedCount: (n: number) => `已选 ${n} 轮`,
    clearSelection: "清空选择",
    bundleQuote: "打包引用",
    proposeKb: "沉淀为 Living KB 提案",
    noPreview: "（无正文摘要）",
    drawerLabel: "Living KB 提案人工审阅",
    pendingReview: "待人工审阅",
    closeDrawer: "关闭审阅抽屉",
    proposalTitleWithSnippet: (s: string) => `知识沉淀提案：${s}`,
    proposalTitleFallback: (n: number) => `会话知识沉淀提案（${n} 轮）`,
    proposalSummary: (n: number) => `来自 ${n} 条会话记录的待审阅提案，需经人工确认后方可入库。`,
  },
  en: {
    user: "User",
    assistant: "Assistant",
    system: "System",
    asideLabel: "Thread timeline minimap",
    selectMsg: (n: number) => `Select message ${n}`,
    jumpMsg: (n: number) => `Jump to message ${n}`,
    selectedCount: (n: number) => `${n} selected`,
    clearSelection: "Clear selection",
    bundleQuote: "Bundle quote",
    proposeKb: "Propose to KB",
    noPreview: "(No preview text)",
    drawerLabel: "Living KB Proposal Review",
    pendingReview: "Pending Human Review",
    closeDrawer: "Close review drawer",
    proposalTitleWithSnippet: (s: string) => `KB Proposal: ${s}`,
    proposalTitleFallback: (n: number) => `Thread KB Proposal (${n} turns)`,
    proposalSummary: (n: number) =>
      `Draft proposal from ${n} turns awaiting human review before publishing.`,
  },
} as const;

/**
 * Packs selected turns in their original chronological thread order into a clean quote bundle.
 */
export function buildMultiSelectQuoteBundle(
  messages: ReadonlyArray<MinimapTurnNode>,
  selectedIds: ReadonlySet<string>,
  zhLocale = true,
): string {
  const ordered = messages.filter((m) => selectedIds.has(m.id));
  if (ordered.length === 0) return "";
  const copy = MINIMAP_COPY[zhLocale ? "zh" : "en"];

  return ordered
    .map((m, idx) => {
      const roleLabel =
        m.role === "user" ? copy.user : m.role === "assistant" ? copy.assistant : copy.system;
      const snippet = extractLazyTurnSnippet(m.content, 240);
      return `> [${idx + 1}] ${roleLabel}: ${snippet}`;
    })
    .join("\n\n");
}

/**
 * Creates a strictly gated `ADR-0007-S5` Living KB proposal draft (`pending_human_review`).
 */
export function createLivingKbProposalDraft(params: {
  threadId?: string;
  messages: ReadonlyArray<MinimapTurnNode>;
  selectedIds: ReadonlySet<string>;
  title?: string;
  zhLocale?: boolean;
}): LivingKbProposalDraft {
  const zhLocale = params.zhLocale ?? true;
  const copy = MINIMAP_COPY[zhLocale ? "zh" : "en"];
  const ordered = params.messages.filter((m) => params.selectedIds.has(m.id));
  const sourceMessageIds = ordered.map((m) => m.id);
  const bundleMarkdown = buildMultiSelectQuoteBundle(params.messages, params.selectedIds, zhLocale);
  const firstSnippet = extractLazyTurnSnippet(ordered[0]?.content, 48);
  const defaultTitle =
    params.title?.trim() ||
    (firstSnippet
      ? copy.proposalTitleWithSnippet(firstSnippet)
      : copy.proposalTitleFallback(sourceMessageIds.length));

  return {
    id: `kb-prop-${Date.now()}-${sourceMessageIds.length}`,
    threadId: params.threadId,
    title: defaultTitle,
    summary: copy.proposalSummary(sourceMessageIds.length),
    sourceMessageIds,
    bundleMarkdown,
    reviewGate: "ADR-0007-S5",
    status: "pending_human_review",
    createdAt: new Date().toISOString(),
  };
}

export interface ToneThreadMinimapProps {
  messages: ReadonlyArray<MinimapTurnNode>;
  threadId?: string;
  activeMessageId?: string;
  onJumpToMessage?: (messageId: string) => void;
  onBundleQuote?: (bundleMarkdown: string, selectedIds: string[]) => void;
  onCreateKbProposal?: (draft: LivingKbProposalDraft) => void;
  locale?: ToneLocale;
  className?: string;
}

/**
 * Zero-first-frame-cost Timeline Minimap:
 * - Hidden when `messages.length <= 5`
 * - Max height `320px`, `7px` / `4px` tick spacing
 * - Lazy hover preview card (`260px` width, `140ms` close grace)
 * - Multi-select bundle quoting in original turn order
 * - Living KB proposal drawer strictly gated to `ADR-0007-S5` `pending_human_review`
 */
export function ToneThreadMinimap({
  messages,
  threadId,
  activeMessageId,
  onJumpToMessage,
  onBundleQuote,
  onCreateKbProposal,
  locale: localeProp,
  className = "",
}: ToneThreadMinimapProps) {
  const activeLocale = useToneLocale(localeProp);
  const langIsZh = isToneZhLocale(activeLocale);
  const copy = MINIMAP_COPY[langIsZh ? "zh" : "en"];

  const [hoveredId, setHoveredId] = React.useState<string | null>(null);
  const [selectedIds, setSelectedIds] = React.useState<ReadonlySet<string>>(() => new Set());
  const [proposalDraft, setProposalDraft] = React.useState<LivingKbProposalDraft | null>(null);
  const closeTimerRef = React.useRef<ReturnType<typeof setTimeout> | null>(null);

  React.useEffect(() => {
    return () => {
      if (closeTimerRef.current !== null) {
        clearTimeout(closeTimerRef.current);
      }
    };
  }, []);

  if (messages.length <= MINIMAP_MIN_MESSAGES) {
    return null;
  }

  const isDense = messages.length > 20;
  const gapPx = isDense ? MINIMAP_GAP_DENSE_PX : MINIMAP_GAP_NORMAL_PX;

  const hoveredMessage = hoveredId ? (messages.find((m) => m.id === hoveredId) ?? null) : null;
  const hoveredSnippet = hoveredMessage ? extractLazyTurnSnippet(hoveredMessage.content, 140) : "";

  const clearCloseTimer = () => {
    if (closeTimerRef.current !== null) {
      clearTimeout(closeTimerRef.current);
      closeTimerRef.current = null;
    }
  };

  const handleMouseEnterTick = (id: string) => {
    clearCloseTimer();
    setHoveredId(id);
  };

  const handleMouseLeaveArea = () => {
    clearCloseTimer();
    closeTimerRef.current = setTimeout(() => {
      closeTimerRef.current = null;
      setHoveredId(null);
    }, MINIMAP_CLOSE_DELAY_MS);
  };

  const toggleSelect = (id: string) => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  const handleBundleQuote = () => {
    if (selectedIds.size === 0) return;
    const orderedIds = messages.filter((m) => selectedIds.has(m.id)).map((m) => m.id);
    const bundle = buildMultiSelectQuoteBundle(messages, selectedIds, langIsZh);
    onBundleQuote?.(bundle, orderedIds);
  };

  const handleCreateProposal = () => {
    if (selectedIds.size === 0) return;
    const draft = createLivingKbProposalDraft({
      threadId,
      messages,
      selectedIds,
      zhLocale: langIsZh,
    });
    setProposalDraft(draft);
    onCreateKbProposal?.(draft);
  };

  return (
    <aside
      data-slot="tone-thread-minimap"
      aria-label={copy.asideLabel}
      onMouseLeave={handleMouseLeaveArea}
      onMouseEnter={clearCloseTimer}
      className={toneCn("relative flex flex-col items-end gap-2", className)}
    >
      {/* Tick rail */}
      <div
        data-slot="minimap-rail"
        style={{
          maxHeight: MINIMAP_MAX_HEIGHT_PX,
          gap: gapPx,
        }}
        className="tone-scrollbar flex flex-col overflow-y-auto rounded-[var(--tone-radius-lg)] border border-[var(--tone-border-subtle)] bg-[var(--tone-bg-surface)] p-1.5"
      >
        {messages.map((msg, idx) => {
          const isSelected = selectedIds.has(msg.id);
          const isActive = activeMessageId === msg.id;
          return (
            <div key={msg.id} className="flex items-center gap-1">
              <button
                type="button"
                data-slot="minimap-select-toggle"
                data-message-id={msg.id}
                aria-pressed={isSelected}
                aria-label={copy.selectMsg(idx + 1)}
                onClick={() => toggleSelect(msg.id)}
                className={toneCn(
                  "tone-focus flex h-3.5 w-3.5 shrink-0 cursor-pointer items-center justify-center rounded-[var(--tone-radius-sm)] border transition-colors duration-[var(--tone-dur-micro)]",
                  isSelected
                    ? "border-[var(--tone-accent)] bg-[var(--tone-accent)] text-[var(--tone-ink-on-accent)]"
                    : "border-[var(--tone-border-strong)] bg-transparent text-transparent hover:border-[var(--tone-border-hover)]",
                )}
              >
                <Check size={10} strokeWidth={2} />
              </button>
              <button
                type="button"
                data-slot="minimap-tick"
                data-message-id={msg.id}
                data-role={msg.role}
                aria-label={copy.jumpMsg(idx + 1)}
                onMouseEnter={() => handleMouseEnterTick(msg.id)}
                onFocus={() => handleMouseEnterTick(msg.id)}
                onClick={() => onJumpToMessage?.(msg.id)}
                className={toneCn(
                  "tone-focus h-2 cursor-pointer rounded-[var(--tone-radius-pill)] transition-colors duration-[var(--tone-dur-micro)]",
                  msg.role === "user" ? "w-5" : "w-7",
                  msg.hasError
                    ? "bg-[var(--tone-danger)]"
                    : isActive
                      ? "bg-[var(--tone-accent)]"
                      : isSelected
                        ? "bg-[var(--tone-ink-secondary)]"
                        : "bg-[var(--tone-border-strong)] hover:bg-[var(--tone-ink-muted)]",
                )}
              />
            </div>
          );
        })}
      </div>

      {/* Multi-select floating action bar */}
      {selectedIds.size > 0 && (
        <div
          data-slot="minimap-selection-actions"
          className="flex flex-col gap-1.5 rounded-[var(--tone-radius-lg)] border border-[var(--tone-border)] bg-[var(--tone-bg-popover)] p-2 shadow-[var(--tone-shadow-popover)]"
        >
          <div className="flex items-center justify-between gap-2 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]">
            <span>{copy.selectedCount(selectedIds.size)}</span>
            <button
              type="button"
              onClick={() => setSelectedIds(new Set())}
              aria-label={copy.clearSelection}
              className="tone-focus cursor-pointer rounded-[var(--tone-radius-sm)] p-0.5 hover:bg-[var(--tone-bg-hover)]"
            >
              <X size={12} strokeWidth={TONE_ICON_STROKE} />
            </button>
          </div>
          <div className="flex items-center gap-1.5">
            <ToneButton
              size="sm"
              variant="secondary"
              data-slot="minimap-bundle-quote-btn"
              onClick={handleBundleQuote}
            >
              <Copy size={12} strokeWidth={TONE_ICON_STROKE} />
              <span>{copy.bundleQuote}</span>
            </ToneButton>
            <ToneButton
              size="sm"
              variant="primary"
              data-slot="minimap-kb-proposal-btn"
              onClick={handleCreateProposal}
            >
              <BookMarked size={12} strokeWidth={TONE_ICON_STROKE} />
              <span>{copy.proposeKb}</span>
            </ToneButton>
          </div>
        </div>
      )}

      {/* Lazy hover preview card (260px, 140ms close) */}
      {hoveredMessage && (
        <div
          data-slot="minimap-hover-preview"
          style={{ width: MINIMAP_PREVIEW_WIDTH_PX }}
          className="rounded-[var(--tone-radius-lg)] border border-[var(--tone-border)] bg-[var(--tone-bg-popover)] p-2.5 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-secondary)] shadow-[var(--tone-shadow-popover)]"
        >
          <div className="mb-1 flex items-center justify-between gap-2">
            <span className="font-medium text-[var(--tone-ink)]">
              {hoveredMessage.role === "user"
                ? copy.user
                : hoveredMessage.role === "assistant"
                  ? copy.assistant
                  : copy.system}
            </span>
            {hoveredMessage.timestamp && (
              <span className="tone-tabular text-[var(--tone-ink-faint)]">
                {hoveredMessage.timestamp}
              </span>
            )}
          </div>
          <p className="m-0 line-clamp-3 leading-relaxed text-[var(--tone-ink-muted)]">
            {hoveredSnippet || copy.noPreview}
          </p>
        </div>
      )}

      {/* ADR-0007 S5 Human-Review Proposal Drawer (NEVER writes directly to KB) */}
      {proposalDraft && (
        <div
          data-slot="minimap-s5-proposal-drawer"
          data-review-gate={proposalDraft.reviewGate}
          data-proposal-status={proposalDraft.status}
          role="dialog"
          aria-label={copy.drawerLabel}
          className="w-80 rounded-[var(--tone-radius-xl)] border border-[var(--tone-border)] bg-[var(--tone-bg-popover)] p-3.5 shadow-[var(--tone-shadow-popover)]"
        >
          <div className="flex items-start justify-between gap-2">
            <div className="space-y-1">
              <div className="text-[length:var(--tone-text-sm)] font-semibold text-[var(--tone-ink)]">
                {proposalDraft.title}
              </div>
              <div className="flex flex-wrap items-center gap-1.5">
                <ToneBadge tone="warning">{copy.pendingReview}</ToneBadge>
                <ToneBadge tone="neutral">{proposalDraft.reviewGate}</ToneBadge>
              </div>
            </div>
            <button
              type="button"
              onClick={() => setProposalDraft(null)}
              aria-label={copy.closeDrawer}
              className="tone-focus cursor-pointer rounded-[var(--tone-radius-sm)] p-1 text-[var(--tone-ink-muted)] hover:bg-[var(--tone-bg-hover)]"
            >
              <X size={14} strokeWidth={TONE_ICON_STROKE} />
            </button>
          </div>
          <p className="mt-2 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]">
            {proposalDraft.summary}
          </p>
          <pre
            style={{ fontFamily: "var(--tone-font-mono)" }}
            className="tone-scrollbar mt-2 max-h-36 overflow-auto rounded-[var(--tone-radius-md)] border border-[var(--tone-border-subtle)] bg-[var(--tone-bg-subtle)] p-2 text-[length:var(--tone-text-xs)] whitespace-pre-wrap text-[var(--tone-ink-secondary)]"
          >
            {proposalDraft.bundleMarkdown}
          </pre>
        </div>
      )}
    </aside>
  );
}
