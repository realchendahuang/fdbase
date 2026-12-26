"use client";

/* @tone-ui-primitive */

import { TONE_ICON_STROKE } from "@/components/ui/icons";
import { toneCn } from "@/lib/tone-cn";
import { isToneZhLocale, type ToneLocale } from "@/lib/tone-format";
import { useToneLocale } from "@/lib/tone-runtime";
import { BookMarked, Languages, MessageSquarePlus, Quote } from "lucide-react";
import * as React from "react";

/** Hard character ceiling for floating selection actions. */
export const SELECTION_MAX_CHARS = 20_000;

/** Minimum characters required for CJK text selections (1 character). */
export const SELECTION_CJK_MIN_CHARS = 1;

/** Minimum characters required for non-CJK Latin text selections. */
export const SELECTION_LATIN_MIN_CHARS = 2;

const CJK_CHAR_RE = /[\u3040-\u30ff\u3400-\u4dbf\u4e00-\u9fff\uf900-\ufaff\uac00-\ud7af]/;

export interface DiffSelectionLine {
  kind: "add" | "del" | "ctx";
  lineNumber?: number;
  text: string;
}

export interface SelectionEvaluationInput {
  text: string;
  insideSideChat?: boolean;
  diffPath?: string;
  diffLines?: ReadonlyArray<DiffSelectionLine>;
}

export interface SelectionEvaluationResult {
  valid: boolean;
  isCjk: boolean;
  trimmedText: string;
  formattedQuote: string;
  allowSideChat: boolean;
}

/**
 * Formats Diff-aware selection quotes:
 * - If selection contains any deleted lines (`del`), emits a unified diff snippet.
 * - If selection contains only added lines (`add`) with line numbers, emits `path:L12-L18`.
 */
export function formatDiffSelectionQuote(
  path: string,
  diffLines: ReadonlyArray<DiffSelectionLine>,
): string {
  const hasDel = diffLines.some((l) => l.kind === "del");
  if (hasDel) {
    const body = diffLines
      .map((l) => `${l.kind === "add" ? "+" : l.kind === "del" ? "-" : " "}${l.text}`)
      .join("\n");
    return `\`\`\`diff\n--- ${path}\n+++ ${path}\n${body}\n\`\`\``;
  }

  const lineNumbers = diffLines
    .map((l) => l.lineNumber)
    .filter((n): n is number => typeof n === "number" && Number.isFinite(n));
  if (lineNumbers.length > 0) {
    const minLine = Math.min(...lineNumbers);
    const maxLine = Math.max(...lineNumbers);
    return minLine === maxLine ? `${path}:L${minLine}` : `${path}:L${minLine}-L${maxLine}`;
  }

  return `${path}\n${diffLines.map((l) => l.text).join("\n")}`;
}

/**
 * Pure selection validator & formatter for `SelectionFloatingToolbar`:
 * - CJK text triggers at `minChars = 1`; non-CJK triggers at `minChars = 2`.
 * - Enforces upper bound `SELECTION_MAX_CHARS = 20_000`.
 * - Disables side-chat action when inside an existing `[data-side-chat="true"]` panel.
 */
export function evaluateSelectionForToolbar(
  input: SelectionEvaluationInput,
): SelectionEvaluationResult {
  const trimmedText = input.text.trim();
  const isCjk = CJK_CHAR_RE.test(trimmedText);
  const minChars = isCjk ? SELECTION_CJK_MIN_CHARS : SELECTION_LATIN_MIN_CHARS;

  const valid = trimmedText.length >= minChars && trimmedText.length <= SELECTION_MAX_CHARS;

  const formattedQuote =
    input.diffPath && input.diffLines && input.diffLines.length > 0
      ? formatDiffSelectionQuote(input.diffPath, input.diffLines)
      : trimmedText;

  return {
    valid,
    isCjk,
    trimmedText,
    formattedQuote,
    allowSideChat: !input.insideSideChat,
  };
}

export interface SelectionToolbarRect {
  top: number;
  left: number;
  bottom: number;
  width: number;
}

export interface SelectionFloatingToolbarProps {
  /** Controlled text selection (if omitted, listens to live `selectionchange` inside `containerRef`). */
  selectedText?: string;
  /** Controlled anchor rect in viewport coordinates. */
  anchorRect?: SelectionToolbarRect | null;
  /** Optional scroll container ref; toolbar auto-hides when anchor scrolls out of view. */
  containerRef?: React.RefObject<HTMLElement | null>;
  /** True when mounted inside a side chat panel (disables nested side chat). */
  insideSideChat?: boolean;
  /** Optional diff metadata for Diff-aware quoting. */
  diffPath?: string;
  diffLines?: ReadonlyArray<DiffSelectionLine>;
  onQuote?: (quote: string) => void;
  onAskSideChat?: (excerpt: string) => void;
  onTranslate?: (text: string) => void;
  onPropose?: (text: string) => void;
  locale?: ToneLocale;
  className?: string;
}

const SELECTION_TOOLBAR_COPY = {
  zh: {
    toolbarLabel: "划词快捷操作",
    quote: "引用",
    sideChat: "旁聊追问",
    translate: "翻译",
    propose: "发起提案",
  },
  en: {
    toolbarLabel: "Selection actions",
    quote: "Quote",
    sideChat: "Side chat",
    translate: "Translate",
    propose: "Propose",
  },
} as const;

/**
 * Scroll-following floating text-selection toolbar (ADR-0017 PR-08):
 * - CJK `minChars = 1`, ceiling `20,000` chars
 * - Auto-hides when scrolled outside container viewport
 * - Actions: Quote / Ask in Side Chat (blocked inside side chat) / Translate / Propose
 */
export function SelectionFloatingToolbar({
  selectedText: controlledText,
  anchorRect: controlledRect,
  containerRef,
  insideSideChat: insideSideChatProp,
  diffPath,
  diffLines,
  onQuote,
  onAskSideChat,
  onTranslate,
  onPropose,
  locale: localeProp,
  className = "",
}: SelectionFloatingToolbarProps) {
  const activeLocale = useToneLocale(localeProp);
  const copy = SELECTION_TOOLBAR_COPY[isToneZhLocale(activeLocale) ? "zh" : "en"];

  const [liveState, setLiveState] = React.useState<{
    text: string;
    rect: SelectionToolbarRect | null;
    inSideChat: boolean;
  }>({ text: "", rect: null, inSideChat: false });

  React.useEffect(() => {
    if (controlledText !== undefined || typeof document === "undefined") return;

    const syncSelection = () => {
      const sel = window.getSelection?.();
      if (!sel || sel.isCollapsed || sel.rangeCount === 0) {
        setLiveState({ text: "", rect: null, inSideChat: false });
        return;
      }
      const text = sel.toString();
      const range = sel.getRangeAt(0);
      const container = containerRef?.current;
      if (container && !container.contains(range.commonAncestorContainer)) {
        setLiveState({ text: "", rect: null, inSideChat: false });
        return;
      }
      const rect = range.getBoundingClientRect();
      if (container) {
        const bounds = container.getBoundingClientRect();
        if (rect.bottom < bounds.top || rect.top > bounds.bottom) {
          setLiveState({ text: "", rect: null, inSideChat: false });
          return;
        }
      }
      const anchorEl =
        range.commonAncestorContainer.nodeType === 1
          ? (range.commonAncestorContainer as Element)
          : range.commonAncestorContainer.parentElement;
      const inSideChat = Boolean(anchorEl?.closest?.('[data-side-chat="true"]'));

      setLiveState({
        text,
        rect: { top: rect.top, left: rect.left, bottom: rect.bottom, width: rect.width },
        inSideChat,
      });
    };

    document.addEventListener("selectionchange", syncSelection);
    const scroller = containerRef?.current;
    scroller?.addEventListener("scroll", syncSelection, { passive: true });
    return () => {
      document.removeEventListener("selectionchange", syncSelection);
      scroller?.removeEventListener("scroll", syncSelection);
    };
  }, [controlledText, containerRef]);

  const effectiveText = controlledText ?? liveState.text;
  const effectiveRect = controlledRect !== undefined ? controlledRect : liveState.rect;
  const effectiveInsideSideChat = insideSideChatProp ?? liveState.inSideChat;

  const evaluated = React.useMemo(
    () =>
      evaluateSelectionForToolbar({
        text: effectiveText,
        insideSideChat: effectiveInsideSideChat,
        diffPath,
        diffLines,
      }),
    [effectiveText, effectiveInsideSideChat, diffPath, diffLines],
  );

  if (!evaluated.valid) return null;

  const style: React.CSSProperties | undefined = effectiveRect
    ? {
        position: "fixed",
        top: Math.max(8, effectiveRect.top - 44),
        left: Math.max(8, effectiveRect.left + effectiveRect.width / 2),
        transform: "translateX(-50%)",
        zIndex: "var(--tone-z-popover)",
      }
    : undefined;

  return (
    <div
      data-slot="selection-floating-toolbar"
      data-cjk={evaluated.isCjk ? "true" : "false"}
      data-allow-side-chat={evaluated.allowSideChat ? "true" : "false"}
      role="toolbar"
      aria-label={copy.toolbarLabel}
      style={style}
      className={toneCn(
        "tone-glass-floating inline-flex items-center gap-1 rounded-[var(--tone-radius-pill)] border border-[var(--tone-border)] bg-[var(--tone-bg-popover)] p-1 text-[length:var(--tone-text-xs)] text-[var(--tone-ink)] shadow-[var(--tone-shadow-popover)]",
        className,
      )}
    >
      {onQuote && (
        <button
          type="button"
          data-slot="selection-action-quote"
          onClick={() => onQuote(evaluated.formattedQuote)}
          className="tone-focus inline-flex cursor-pointer items-center gap-1 rounded-[var(--tone-radius-pill)] px-2.5 py-1 transition-colors duration-[var(--tone-dur-micro)] hover:bg-[var(--tone-bg-hover)]"
        >
          <Quote size={12} strokeWidth={TONE_ICON_STROKE} />
          <span>{copy.quote}</span>
        </button>
      )}

      {evaluated.allowSideChat && onAskSideChat && (
        <button
          type="button"
          data-slot="selection-action-sidechat"
          onClick={() => onAskSideChat(evaluated.formattedQuote)}
          className="tone-focus inline-flex cursor-pointer items-center gap-1 rounded-[var(--tone-radius-pill)] px-2.5 py-1 transition-colors duration-[var(--tone-dur-micro)] hover:bg-[var(--tone-bg-hover)]"
        >
          <MessageSquarePlus size={12} strokeWidth={TONE_ICON_STROKE} />
          <span>{copy.sideChat}</span>
        </button>
      )}

      {onTranslate && (
        <button
          type="button"
          data-slot="selection-action-translate"
          onClick={() => onTranslate(evaluated.trimmedText)}
          className="tone-focus inline-flex cursor-pointer items-center gap-1 rounded-[var(--tone-radius-pill)] px-2.5 py-1 transition-colors duration-[var(--tone-dur-micro)] hover:bg-[var(--tone-bg-hover)]"
        >
          <Languages size={12} strokeWidth={TONE_ICON_STROKE} />
          <span>{copy.translate}</span>
        </button>
      )}

      {onPropose && (
        <button
          type="button"
          data-slot="selection-action-propose"
          onClick={() => onPropose(evaluated.formattedQuote)}
          className="tone-focus inline-flex cursor-pointer items-center gap-1 rounded-[var(--tone-radius-pill)] px-2.5 py-1 transition-colors duration-[var(--tone-dur-micro)] hover:bg-[var(--tone-bg-hover)]"
        >
          <BookMarked size={12} strokeWidth={TONE_ICON_STROKE} />
          <span>{copy.propose}</span>
        </button>
      )}
    </div>
  );
}
