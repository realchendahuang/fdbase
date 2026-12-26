"use client";
/* @tone-ui-primitive */

import { ToneBadge } from "@/components/ui/badge";
import { ToneButton } from "@/components/ui/button";
import { ToneCard } from "@/components/ui/card";
import { TONE_ICON_STROKE } from "@/components/ui/icons";
import { ToneInput } from "@/components/ui/input";
import { ToneKbd } from "@/components/ui/kbd";
import { useImeGuard } from "@/components/ui/use-ime-guard";
import { formatHumanError, type HumanErrorTranslateFn } from "@/lib/human-error";
import { toneCn } from "@/lib/tone-cn";
import { isToneZhLocale, type ToneLocale, triggerToneSound } from "@/lib/tone-format";
import {
  isImeComposing,
  triggerToneHaptic,
  useToneLocale,
  useToneMotionMode,
} from "@/lib/tone-runtime";
import { CLARIFY_HOTKEY_IDLE_MS, HITSTOP_CONFIRM_MS } from "@/lib/tone-ux-timings";
import { Check, ChevronLeft, ChevronRight, HelpCircle, MessageSquare } from "lucide-react";
import * as React from "react";

export const RECOMMENDED_SUFFIXES = [
  "(Recommended)",
  "(recommended)",
  "（推荐）",
  "(推荐)",
  "（推薦）",
  "（おすすめ）",
  "(おすすめ)",
] as const;

const RECOMMENDED_SUFFIX_FALLBACK_RE =
  /\s*(?:\(\s*(?:recommended|推荐|推薦|おすすめ)\s*\)|（\s*(?:recommended|推荐|推薦|おすすめ)\s*）)\s*$/i;

export interface StrippedRecommendedLabel {
  displayLabel: string;
  isRecommended: boolean;
  rawLabel: string;
}

/**
 * Strips a trailing recommended marker (case/whitespace tolerant) for clean display
 * while preserving `rawLabel` verbatim for backend answer submission.
 */
export function stripRecommendedSuffix(label: string): StrippedRecommendedLabel {
  const trimmedEnd = label.trimEnd();
  const lower = trimmedEnd.toLowerCase();

  for (const suffix of RECOMMENDED_SUFFIXES) {
    const lowerSuffix = suffix.toLowerCase();
    if (lower.endsWith(lowerSuffix)) {
      const stripped = trimmedEnd.slice(0, trimmedEnd.length - suffix.length).trimEnd();
      return {
        displayLabel: stripped || trimmedEnd,
        isRecommended: true,
        rawLabel: label,
      };
    }
  }

  const fallbackMatch = label.match(RECOMMENDED_SUFFIX_FALLBACK_RE);
  if (fallbackMatch) {
    const stripped = label.slice(0, fallbackMatch.index ?? label.length).trimEnd();
    return {
      displayLabel: stripped || trimmedEnd,
      isRecommended: true,
      rawLabel: label,
    };
  }

  return {
    displayLabel: label,
    isRecommended: false,
    rawLabel: label,
  };
}

/**
 * Appends a returned clarification draft onto an existing composer draft without
 * ever overwriting what the user already typed in the composer.
 */
export function mergeReturnedClarifyDraft(
  existingComposerDraft: string,
  returnedDraft: string,
): string {
  const cleanReturned = returnedDraft.trim();
  if (!cleanReturned) return existingComposerDraft;
  if (!existingComposerDraft.trim()) return cleanReturned;
  return `${existingComposerDraft.trimEnd()}\n\n${cleanReturned}`;
}

export interface ToneClarificationOption {
  id?: string;
  label: string;
  description?: string;
}

export interface ToneClarificationQuestion {
  id: string;
  prompt: string;
  header?: string;
  multiSelect?: boolean;
  allowOther?: boolean;
  options: ReadonlyArray<ToneClarificationOption>;
}

export interface ToneClarificationCardProps {
  questionId?: string;
  questions: ReadonlyArray<ToneClarificationQuestion>;
  onSubmit: (answers: Record<string, string | string[]>) => void | Promise<void>;
  onReturnDraftToComposer?: (mergedDraft: string, notice: string) => void;
  onCollapseChange?: (collapsed: boolean) => void;
  composerEmpty?: boolean;
  lastComposerTypedAt?: number;
  submitting?: boolean;
  now?: () => number;
  hitstopMs?: number;
  locale?: ToneLocale;
  className?: string;
}

const CLARIFY_ERROR_COPY: Record<string, { zh: string; en: string }> = {
  "humanError.title.network": { zh: "网络连接异常", en: "Connection issue" },
  "humanError.title.auth": { zh: "需要重新登录", en: "Sign-in required" },
  "humanError.title.permission": { zh: "无操作权限", en: "Permission required" },
  "humanError.title.notFound": { zh: "提问已失效", en: "Question unavailable" },
  "humanError.title.conflict": { zh: "状态已更新", en: "Already updated" },
  "humanError.title.validation": { zh: "请检查回答内容", en: "Please check your answer" },
  "humanError.title.rateLimit": { zh: "操作过于频繁", en: "Too many requests" },
  "humanError.title.server": { zh: "服务暂时不可用", en: "Service temporarily unavailable" },
  "humanError.title.cancelled": { zh: "已取消提交", en: "Submission cancelled" },
  "humanError.title.generic": { zh: "提交失败", en: "Could not submit" },
  "humanError.offline": {
    zh: "网络连接已断开，请检查网络后重试。",
    en: "Network appears offline. Please check your connection and try again.",
  },
  "humanError.timeout": {
    zh: "提交超时，请稍后再试。",
    en: "The request timed out. Please try again.",
  },
  "humanError.unauthorized": {
    zh: "登录状态已过期，请重新登录后再提交。",
    en: "Your session has expired. Please sign in and try again.",
  },
  "humanError.forbidden": {
    zh: "当前账号没有提交此回答的权限。",
    en: "You do not have permission to submit this answer.",
  },
  "humanError.notFound": {
    zh: "该提问已结束或不存在。",
    en: "This question has ended or is no longer available.",
  },
  "humanError.conflict": {
    zh: "该提问已被处理，请刷新后查看最新进度。",
    en: "This question was already answered. Refresh to see the latest state.",
  },
  "humanError.rateLimited": {
    zh: "操作过于频繁，请稍候片刻再试。",
    en: "Too many requests. Please wait a moment and try again.",
  },
  "humanError.serverBusy": {
    zh: "服务暂时繁忙，请稍后重试。",
    en: "The service is temporarily busy. Please try again shortly.",
  },
  "humanError.cancelled": {
    zh: "已取消本次提交。",
    en: "Submission was cancelled.",
  },
  "humanError.validation.generic": {
    zh: "回答内容格式不符合要求，请调整后重试。",
    en: "Please check your answer and try again.",
  },
  "humanError.unknown": {
    zh: "提交回答失败，请稍后重试。",
    en: "Could not submit your answer. Please try again.",
  },
};

const CLARIFY_UI_COPY = {
  zh: {
    returnedNotice: "提问已结束，已为你保留刚才输入的内容",
    answerLater: "稍后回答",
    recommended: "推荐",
    otherPlaceholder: "其他补充…",
    otherAria: "其他补充",
    prev: "上一题",
    submit: "确认提交",
    next: "下一题",
  },
  en: {
    returnedNotice: "Question ended — your typed draft was preserved in the composer",
    answerLater: "Answer later",
    recommended: "Recommended",
    otherPlaceholder: "Other…",
    otherAria: "Other answer",
    prev: "Previous",
    submit: "Submit",
    next: "Next",
  },
} as const;

function createLocalHumanErrorTranslator(lang: "zh" | "en"): HumanErrorTranslateFn {
  return (key, vars) => {
    const entry = CLARIFY_ERROR_COPY[key] ?? CLARIFY_ERROR_COPY["humanError.unknown"];
    const template = entry[lang];
    if (!vars) return template;
    return template.replace(/\{\{(\w+)\}\}/g, (_, name: string) => {
      const value = vars[name];
      return value === undefined ? "" : String(value);
    });
  };
}

function isEditableElement(el: Element | null): boolean {
  if (!(el instanceof HTMLElement)) return false;
  if (el.tagName === "INPUT" || el.tagName === "TEXTAREA") return true;
  if (el.isContentEditable) return true;
  return false;
}

export function ToneClarificationCard({
  questionId,
  questions,
  onSubmit,
  onReturnDraftToComposer,
  onCollapseChange,
  composerEmpty = true,
  lastComposerTypedAt = Number.NEGATIVE_INFINITY,
  submitting = false,
  now = () => Date.now(),
  hitstopMs = HITSTOP_CONFIRM_MS,
  locale: localeProp,
  className = "",
}: ToneClarificationCardProps) {
  const locale = useToneLocale(localeProp);
  const lang: "zh" | "en" = isToneZhLocale(locale) ? "zh" : "en";
  const copy = CLARIFY_UI_COPY[lang];
  const motionMode = useToneMotionMode();
  const reduced = motionMode !== "normal";
  const effectiveHitstopMs = reduced ? 0 : Math.max(0, hitstopMs);
  const imeGuard = useImeGuard({ now });

  const [activeIndex, setActiveIndex] = React.useState(0);
  const [selectedMap, setSelectedMap] = React.useState<Record<string, string[]>>({});
  const [otherDrafts, setOtherDrafts] = React.useState<Record<string, string>>({});
  const [collapsedLater, setCollapsedLater] = React.useState(false);
  const [internalSubmitting, setInternalSubmitting] = React.useState(false);
  const [hitstopPending, setHitstopPending] = React.useState(false);
  const [submitError, setSubmitError] = React.useState<string | null>(null);

  const otherInputRef = React.useRef<HTMLInputElement | null>(null);
  const hitstopTimerRef = React.useRef<number | null>(null);
  const submittedRef = React.useRef(false);
  const otherDraftsRef = React.useRef<Record<string, string>>({});
  const questionsRef = React.useRef(questions);
  const onReturnDraftRef = React.useRef(onReturnDraftToComposer);
  const langRef = React.useRef<"zh" | "en">(lang);
  const nowRef = React.useRef(now);
  const prevQuestionIdRef = React.useRef(questionId);

  otherDraftsRef.current = otherDrafts;
  questionsRef.current = questions;
  onReturnDraftRef.current = onReturnDraftToComposer;
  langRef.current = lang;
  nowRef.current = now;

  // Reset card state when a new clarification round arrives.
  React.useEffect(() => {
    if (prevQuestionIdRef.current !== questionId) {
      prevQuestionIdRef.current = questionId;
      submittedRef.current = false;
      setActiveIndex(0);
      setSelectedMap({});
      setOtherDrafts({});
      setCollapsedLater(false);
      setInternalSubmitting(false);
      setHitstopPending(false);
      setSubmitError(null);
      if (hitstopTimerRef.current !== null) {
        window.clearTimeout(hitstopTimerRef.current);
        hitstopTimerRef.current = null;
      }
    }
  }, [questionId]);

  // Preserve unsubmitted custom drafts back to composer on unmount.
  React.useEffect(() => {
    return () => {
      if (hitstopTimerRef.current !== null) {
        window.clearTimeout(hitstopTimerRef.current);
        hitstopTimerRef.current = null;
      }
      if (submittedRef.current) return;
      const drafts = otherDraftsRef.current;
      const orderedIds = questionsRef.current.map((q) => q.id);
      const seen = new Set<string>();
      const collected: string[] = [];
      for (const id of orderedIds) {
        seen.add(id);
        const text = drafts[id]?.trim();
        if (text) collected.push(text);
      }
      for (const [id, raw] of Object.entries(drafts)) {
        if (seen.has(id)) continue;
        const text = raw.trim();
        if (text) collected.push(text);
      }
      if (collected.length > 0) {
        const joined = collected.join("\n\n");
        const notice = CLARIFY_UI_COPY[langRef.current].returnedNotice;
        onReturnDraftRef.current?.(joined, notice);
      }
    };
  }, []);

  const totalQuestions = questions.length;
  const safeIndex = totalQuestions > 0 ? Math.min(activeIndex, totalQuestions - 1) : 0;
  const currentQuestion = questions[safeIndex];
  const isSubmitting = submitting || internalSubmitting || hitstopPending;

  const setCollapsed = React.useCallback(
    (next: boolean) => {
      setCollapsedLater(next);
      onCollapseChange?.(next);
    },
    [onCollapseChange],
  );

  const hasSelectionForQuestion = React.useCallback(
    (q: ToneClarificationQuestion | undefined): boolean => {
      if (!q) return false;
      const picked = selectedMap[q.id] ?? [];
      if (picked.length > 0) return true;
      return Boolean(otherDrafts[q.id]?.trim());
    },
    [selectedMap, otherDrafts],
  );

  const buildAnswersPayload = React.useCallback((): Record<string, string | string[]> => {
    const payload: Record<string, string | string[]> = {};
    for (const q of questions) {
      const picked = selectedMap[q.id] ?? [];
      const custom = otherDrafts[q.id]?.trim() ?? "";
      if (q.multiSelect) {
        const merged = custom ? [...picked, custom] : [...picked];
        const unique = Array.from(new Set(merged));
        if (unique.length > 0) {
          payload[q.id] = unique;
        }
      } else if (picked[0] !== undefined) {
        payload[q.id] = picked[0];
      } else if (custom) {
        payload[q.id] = custom;
      }
    }
    return payload;
  }, [questions, selectedMap, otherDrafts]);

  const executeSubmit = React.useCallback(async () => {
    const payload = buildAnswersPayload();
    if (Object.keys(payload).length === 0) {
      setHitstopPending(false);
      return;
    }
    setSubmitError(null);
    setInternalSubmitting(true);
    submittedRef.current = true;
    try {
      await onSubmit(payload);
    } catch (err) {
      submittedRef.current = false;
      const presented = formatHumanError(err, createLocalHumanErrorTranslator(lang));
      setSubmitError(presented.message);
    } finally {
      setInternalSubmitting(false);
      setHitstopPending(false);
    }
  }, [buildAnswersPayload, lang, onSubmit]);

  const triggerSubmitWithHitstop = React.useCallback(() => {
    if (isSubmitting) return;
    if (!hasSelectionForQuestion(currentQuestion)) return;
    triggerToneHaptic("selection");
    triggerToneSound("tick");

    if (effectiveHitstopMs <= 0) {
      void executeSubmit();
      return;
    }

    setHitstopPending(true);
    if (hitstopTimerRef.current !== null) {
      window.clearTimeout(hitstopTimerRef.current);
    }
    hitstopTimerRef.current = window.setTimeout(() => {
      hitstopTimerRef.current = null;
      void executeSubmit();
    }, effectiveHitstopMs);
  }, [currentQuestion, effectiveHitstopMs, executeSubmit, hasSelectionForQuestion, isSubmitting]);

  const handleToggleOption = React.useCallback(
    (q: ToneClarificationQuestion, rawLabel: string) => {
      if (isSubmitting) return;
      triggerToneHaptic("selection");
      triggerToneSound("tick");
      setSubmitError(null);

      setSelectedMap((prev) => {
        const current = prev[q.id] ?? [];
        if (q.multiSelect) {
          const exists = current.includes(rawLabel);
          const next = exists
            ? current.filter((item) => item !== rawLabel)
            : [...current, rawLabel];
          return { ...prev, [q.id]: next };
        }
        return { ...prev, [q.id]: [rawLabel] };
      });
    },
    [isSubmitting],
  );

  const handleOtherDraftChange = React.useCallback(
    (q: ToneClarificationQuestion, value: string) => {
      setSubmitError(null);
      setOtherDrafts((prev) => ({ ...prev, [q.id]: value }));
      if (!q.multiSelect && value.trim().length > 0) {
        setSelectedMap((prev) => ((prev[q.id]?.length ?? 0) > 0 ? { ...prev, [q.id]: [] } : prev));
      }
    },
    [],
  );

  const handleAdvanceOrSubmit = React.useCallback(() => {
    if (isSubmitting || !currentQuestion) return;
    if (!hasSelectionForQuestion(currentQuestion)) return;
    if (safeIndex < totalQuestions - 1) {
      triggerToneHaptic("selection");
      setActiveIndex(safeIndex + 1);
      return;
    }
    triggerSubmitWithHitstop();
  }, [
    currentQuestion,
    hasSelectionForQuestion,
    isSubmitting,
    safeIndex,
    totalQuestions,
    triggerSubmitWithHitstop,
  ]);

  // Global 1-9 direct answer, Enter advance/submit, and Escape collapse shortcuts.
  React.useEffect(() => {
    if (typeof window === "undefined" || !currentQuestion) return;

    const handleWindowKeyDown = (e: KeyboardEvent) => {
      if (isImeComposing(e) || imeGuard.isBlockedByIme(e)) return;

      if (e.key === "Escape") {
        if (otherInputRef.current && document.activeElement === otherInputRef.current) {
          e.preventDefault();
          otherInputRef.current.blur();
          return;
        }
        if (!isEditableElement(document.activeElement) && !collapsedLater && !isSubmitting) {
          e.preventDefault();
          setCollapsed(true);
        }
        return;
      }

      if (
        !composerEmpty ||
        e.metaKey ||
        e.ctrlKey ||
        e.altKey ||
        isSubmitting ||
        collapsedLater ||
        nowRef.current() - lastComposerTypedAt < CLARIFY_HOTKEY_IDLE_MS
      ) {
        return;
      }

      if (isEditableElement(document.activeElement)) {
        return;
      }

      if (e.key >= "1" && e.key <= "9") {
        const digit = Number.parseInt(e.key, 10);
        const optionsCount = currentQuestion.options.length;
        if (digit >= 1 && digit <= optionsCount) {
          const targetOption = currentQuestion.options[digit - 1];
          if (targetOption) {
            e.preventDefault();
            handleToggleOption(currentQuestion, targetOption.label);
          }
          return;
        }
        if (currentQuestion.allowOther !== false && digit === optionsCount + 1) {
          e.preventDefault();
          otherInputRef.current?.focus();
        }
        return;
      }

      if (e.key === "Enter") {
        if (!hasSelectionForQuestion(currentQuestion)) {
          return;
        }
        e.preventDefault();
        handleAdvanceOrSubmit();
      }
    };

    window.addEventListener("keydown", handleWindowKeyDown);
    return () => window.removeEventListener("keydown", handleWindowKeyDown);
  }, [
    collapsedLater,
    composerEmpty,
    currentQuestion,
    handleAdvanceOrSubmit,
    handleToggleOption,
    hasSelectionForQuestion,
    imeGuard,
    isSubmitting,
    lastComposerTypedAt,
    setCollapsed,
  ]);

  if (!currentQuestion) {
    return null;
  }

  if (collapsedLater) {
    return (
      <div
        data-slot="tone-clarification-card"
        data-collapsed="true"
        className={toneCn("inline-flex max-w-full", className)}
      >
        <button
          type="button"
          onClick={() => setCollapsed(false)}
          className="tone-focus tone-pressable tone-touch-target inline-flex max-w-full cursor-pointer items-center gap-2 rounded-[var(--tone-radius-pill)] border border-[var(--tone-border)] bg-[var(--tone-bg-surface)] px-3 py-1.5 text-[length:var(--tone-text-sm)] font-medium text-[var(--tone-ink)] transition-colors duration-[var(--tone-dur-micro)] hover:border-[var(--tone-border-hover)]"
        >
          <HelpCircle
            size={14}
            strokeWidth={TONE_ICON_STROKE}
            absoluteStrokeWidth
            className="shrink-0 text-[var(--tone-ink-muted)]"
            aria-hidden="true"
          />
          <span className="truncate">{copy.answerLater}</span>
          <span className="tone-tabular shrink-0 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]">
            {safeIndex + 1} / {totalQuestions}
          </span>
        </button>
      </div>
    );
  }

  const currentSelected = selectedMap[currentQuestion.id] ?? [];
  const currentOtherDraft = otherDrafts[currentQuestion.id] ?? "";
  const hasCurrentSelection = hasSelectionForQuestion(currentQuestion);
  const allowOther = currentQuestion.allowOther !== false;
  const otherHotkeyNumber = currentQuestion.options.length + 1;
  const isFinalQuestion = safeIndex === totalQuestions - 1;

  return (
    <ToneCard
      data-slot="tone-clarification-card"
      data-collapsed="false"
      data-question-id={questionId ?? currentQuestion.id}
      className={toneCn("p-[var(--tone-card-p)]", className)}
    >
      {/* Header & Pagination */}
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0 flex-1 space-y-1">
          {currentQuestion.header && (
            <div className="text-[length:var(--tone-text-xs)] font-medium text-[var(--tone-ink-muted)]">
              {currentQuestion.header}
            </div>
          )}
          <div className="text-[length:var(--tone-text-base)] leading-snug font-semibold text-[var(--tone-ink)]">
            {currentQuestion.prompt}
          </div>
        </div>
        <div className="flex shrink-0 items-center gap-2">
          <span
            data-slot="clarification-pagination"
            className="tone-tabular text-[length:var(--tone-text-xs)] font-medium text-[var(--tone-ink-muted)]"
          >
            {safeIndex + 1} / {totalQuestions}
          </span>
          <ToneButton
            variant="ghost"
            size="xs"
            disabled={isSubmitting}
            onClick={() => setCollapsed(true)}
          >
            {copy.answerLater}
          </ToneButton>
        </div>
      </div>

      {/* Scrollable Options List */}
      <div
        data-slot="clarification-options-scroll"
        role={currentQuestion.multiSelect ? "group" : "radiogroup"}
        aria-label={currentQuestion.prompt}
        style={{ maxHeight: "clamp(132px, min(calc(100vh - 430px), 36vh), 320px)" }}
        className="tone-scrollbar mt-3 space-y-1.5 overflow-y-auto overscroll-contain pe-0.5"
      >
        {currentQuestion.options.map((opt, idx) => {
          const { displayLabel, isRecommended, rawLabel } = stripRecommendedSuffix(opt.label);
          const isSelected = currentSelected.includes(rawLabel);
          const hotkeyIndex = idx < 9 ? idx + 1 : null;

          return (
            <button
              key={opt.id ?? `${currentQuestion.id}-${idx}`}
              type="button"
              role={currentQuestion.multiSelect ? "checkbox" : "radio"}
              aria-checked={isSelected}
              data-slot="clarification-option"
              data-selected={isSelected ? "true" : "false"}
              disabled={isSubmitting}
              onClick={() => handleToggleOption(currentQuestion, rawLabel)}
              className={toneCn(
                "tone-focus tone-pressable flex w-full cursor-pointer items-start justify-between gap-2.5 rounded-[var(--tone-radius-md)] border px-3 py-2 text-start transition-colors duration-[var(--tone-dur-micro)]",
                isSelected
                  ? "border-[var(--tone-accent)] bg-[var(--tone-bg-selected)] text-[var(--tone-ink)]"
                  : "border-[var(--tone-border)] bg-[var(--tone-bg-surface)] text-[var(--tone-ink)] hover:border-[var(--tone-border-hover)] hover:bg-[var(--tone-bg-hover)]",
              )}
            >
              <div className="flex min-w-0 flex-1 items-start gap-2.5">
                {hotkeyIndex !== null && (
                  <ToneKbd
                    size="xs"
                    variant={isSelected ? "outline" : "ghost"}
                    className="mt-0.5 shrink-0"
                  >
                    {hotkeyIndex}
                  </ToneKbd>
                )}
                <div className="min-w-0 flex-1">
                  <div className="text-[length:var(--tone-text-sm)] leading-snug font-medium text-[var(--tone-ink)]">
                    {displayLabel}
                  </div>
                  {opt.description && (
                    <div className="mt-0.5 text-[length:var(--tone-text-xs)] leading-normal text-[var(--tone-ink-muted)]">
                      {opt.description}
                    </div>
                  )}
                </div>
              </div>
              <div className="flex shrink-0 items-center gap-2 pt-0.5">
                {isRecommended && (
                  <ToneBadge tone="neutral" icon={null} size="sm">
                    {copy.recommended}
                  </ToneBadge>
                )}
                <span
                  aria-hidden="true"
                  className={toneCn(
                    "inline-flex h-4 w-4 items-center justify-center rounded-full border transition-colors duration-[var(--tone-dur-micro)]",
                    isSelected
                      ? "border-[var(--tone-accent)] bg-[var(--tone-accent)] text-[var(--tone-ink-on-accent)]"
                      : "border-[var(--tone-border-control)] bg-transparent text-transparent",
                  )}
                >
                  <Check size={11} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                </span>
              </div>
            </button>
          );
        })}

        {allowOther && (
          <div className="flex items-center gap-2 pt-1">
            {otherHotkeyNumber <= 9 && (
              <ToneKbd size="xs" variant="ghost" className="shrink-0">
                {otherHotkeyNumber}
              </ToneKbd>
            )}
            <ToneInput
              ref={otherInputRef}
              size="sm"
              type="text"
              disabled={isSubmitting}
              value={currentOtherDraft}
              onChange={(e) => handleOtherDraftChange(currentQuestion, e.target.value)}
              onCompositionStart={imeGuard.onCompositionStart}
              onCompositionEnd={imeGuard.onCompositionEnd}
              onKeyDown={(e) => {
                if (isImeComposing(e) || imeGuard.isBlockedByIme(e)) return;
                if (e.key === "Escape") {
                  e.preventDefault();
                  e.stopPropagation();
                  otherInputRef.current?.blur();
                  return;
                }
                if (e.key === "Enter") {
                  if (!hasSelectionForQuestion(currentQuestion)) return;
                  e.preventDefault();
                  e.stopPropagation();
                  handleAdvanceOrSubmit();
                }
              }}
              placeholder={copy.otherPlaceholder}
              aria-label={copy.otherAria}
              leadingIcon={
                <MessageSquare
                  size={13}
                  strokeWidth={TONE_ICON_STROKE}
                  absoluteStrokeWidth
                  aria-hidden="true"
                />
              }
              wrapperClassName="min-w-0 flex-1"
            />
          </div>
        )}
      </div>

      {submitError && (
        <p
          role="alert"
          className="mt-2.5 text-[length:var(--tone-text-xs)] text-[var(--tone-danger-ink)]"
        >
          {submitError}
        </p>
      )}

      {/* Footer Controls */}
      <div className="mt-3.5 flex flex-wrap items-center justify-between gap-2 border-t border-[var(--tone-border-subtle)] pt-3">
        <div className="flex items-center gap-1.5">
          {totalQuestions > 1 && (
            <ToneButton
              variant="secondary"
              size="sm"
              disabled={isSubmitting || safeIndex === 0}
              onClick={() => setActiveIndex((prev) => Math.max(0, prev - 1))}
            >
              <ChevronLeft size={14} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
              <span>{copy.prev}</span>
            </ToneButton>
          )}
        </div>

        <div className="flex items-center gap-2">
          {isFinalQuestion ? (
            <ToneButton
              variant="primary"
              size="sm"
              loading={isSubmitting}
              disabled={isSubmitting || !hasCurrentSelection}
              onClick={triggerSubmitWithHitstop}
            >
              <Check size={14} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
              <span>{copy.submit}</span>
            </ToneButton>
          ) : (
            <ToneButton
              variant="primary"
              size="sm"
              disabled={isSubmitting || !hasCurrentSelection}
              onClick={handleAdvanceOrSubmit}
            >
              <span>{copy.next}</span>
              <ChevronRight size={14} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
            </ToneButton>
          )}
        </div>
      </div>
    </ToneCard>
  );
}

ToneClarificationCard.displayName = "ToneClarificationCard";
