"use client";
/* @tone-ui-primitive */

import { ArrowUpRight, ShieldAlert, ShieldCheck, X } from "lucide-react";
import { AnimatePresence, m as motion } from "motion/react";
import * as React from "react";
import type { ToneApprovalRiskLevel } from "@/components/ui/approval-card";
import { ToneBadge } from "@/components/ui/badge";
import { ToneButton } from "@/components/ui/button";
import { TONE_ICON_STROKE } from "@/components/ui/icons";
import { toneCn } from "@/lib/tone-cn";
import { isToneZhLocale, type ToneLocale } from "@/lib/tone-format";
import { resolveToneTransition, TONE_DURATIONS, TONE_EASE_OUT } from "@/lib/tone-motion";
import { useToneLocale, useToneMotionMode } from "@/lib/tone-runtime";

export interface ApprovalStickyItem {
  id: string;
  runId?: string;
  threadId: string;
  title: string;
  riskLevel?: ToneApprovalRiskLevel;
  impactSummary?: string;
  receivedVia: "live_sse" | "history_sync";
  createdAt?: number;
}

export interface ApprovalStickyVisibilityContext {
  activeThreadId?: string;
  documentVisible?: boolean;
  resolvedByApprovalId?: Readonly<Record<string, unknown>>;
}

const STICKY_TOAST_COPY = {
  zh: {
    low: "低风险",
    medium: "中风险",
    high: "高风险",
    critical: "高危操作",
    dismissAria: "关闭提醒",
    dismiss: "稍后处理",
    inspect: "前往审批",
  },
  en: {
    low: "Low risk",
    medium: "Medium risk",
    high: "High risk",
    critical: "Critical",
    dismissAria: "Dismiss notification",
    dismiss: "Dismiss",
    inspect: "Inspect",
  },
} as const;

export function shouldShowApprovalStickyToast(
  item: ApprovalStickyItem,
  ctx: ApprovalStickyVisibilityContext,
): boolean {
  if (item.receivedVia !== "live_sse") {
    return false;
  }
  if (
    ctx.resolvedByApprovalId &&
    Object.prototype.hasOwnProperty.call(ctx.resolvedByApprovalId, item.id)
  ) {
    return false;
  }
  const isViewingSameThread =
    ctx.documentVisible !== false &&
    Boolean(ctx.activeThreadId) &&
    ctx.activeThreadId === item.threadId;
  if (isViewingSameThread) {
    return false;
  }
  return true;
}

export interface ToneApprovalStickyToastProps {
  items: ReadonlyArray<ApprovalStickyItem>;
  activeThreadId?: string;
  documentVisible?: boolean;
  resolvedByApprovalId?: Readonly<Record<string, unknown>>;
  onInspect?: (item: ApprovalStickyItem) => void;
  onDismiss?: (id: string) => void;
  inspectLabel?: string;
  dismissLabel?: string;
  locale?: ToneLocale;
  className?: string;
}

export function ToneApprovalStickyToast({
  items,
  activeThreadId,
  documentVisible,
  resolvedByApprovalId,
  onInspect,
  onDismiss,
  inspectLabel,
  dismissLabel,
  locale: localeProp,
  className = "",
}: ToneApprovalStickyToastProps) {
  const locale = useToneLocale(localeProp);
  const copy = STICKY_TOAST_COPY[isToneZhLocale(locale) ? "zh" : "en"];
  const motionMode = useToneMotionMode();
  const reduced = motionMode !== "normal";
  const [dismissedIds, setDismissedIds] = React.useState<ReadonlySet<string>>(() => new Set());

  const visibleItems = React.useMemo(
    () =>
      items.filter(
        (item) =>
          !dismissedIds.has(item.id) &&
          shouldShowApprovalStickyToast(item, {
            activeThreadId,
            documentVisible,
            resolvedByApprovalId,
          }),
      ),
    [items, dismissedIds, activeThreadId, documentVisible, resolvedByApprovalId],
  );

  const handleDismiss = React.useCallback(
    (id: string) => {
      setDismissedIds((prev) => {
        const next = new Set(prev);
        next.add(id);
        return next;
      });
      onDismiss?.(id);
    },
    [onDismiss],
  );

  if (visibleItems.length === 0) {
    return null;
  }

  const getRiskMeta = (riskLevel?: ToneApprovalRiskLevel) => {
    if (!riskLevel) return null;
    switch (riskLevel) {
      case "low":
        return { label: copy.low, tone: "neutral" as const, isAlert: false };
      case "medium":
        return { label: copy.medium, tone: "warning" as const, isAlert: false };
      case "high":
        return { label: copy.high, tone: "destructive" as const, isAlert: true };
      case "critical":
        return { label: copy.critical, tone: "destructive" as const, isAlert: true };
    }
  };

  return (
    <div
      data-slot="tone-approval-sticky-toast"
      className={toneCn(
        "pointer-events-none fixed top-4 right-4 z-[var(--tone-z-toast)] flex w-full max-w-[360px] flex-col gap-2.5",
        className,
      )}
    >
      <AnimatePresence initial={false}>
        {visibleItems.map((item) => {
          const riskMeta = getRiskMeta(item.riskLevel);
          return (
            <motion.div
              key={item.id}
              data-slot="tone-approval-sticky-toast-item"
              data-approval-id={item.id}
              role={riskMeta?.isAlert ? "alert" : "status"}
              initial={reduced ? { opacity: 0 } : { opacity: 0, y: -8, scale: 0.98 }}
              animate={{ opacity: 1, y: 0, scale: 1 }}
              exit={reduced ? { opacity: 0 } : { opacity: 0, y: -6, scale: 0.98 }}
              transition={resolveToneTransition(
                { duration: TONE_DURATIONS.control, ease: TONE_EASE_OUT },
                motionMode,
              )}
              className="pointer-events-auto rounded-[var(--tone-radius-lg)] border border-[var(--tone-border-strong)] bg-[var(--tone-bg-surface)] p-3.5 shadow-[var(--tone-shadow-popover)]"
            >
              <div className="flex items-start justify-between gap-2">
                <div className="flex min-w-0 items-start gap-2">
                  {riskMeta?.isAlert ? (
                    <ShieldAlert
                      size={16}
                      strokeWidth={TONE_ICON_STROKE}
                      absoluteStrokeWidth
                      className="mt-0.5 shrink-0 text-[var(--tone-danger)]"
                    />
                  ) : (
                    <ShieldCheck
                      size={16}
                      strokeWidth={TONE_ICON_STROKE}
                      absoluteStrokeWidth
                      className="mt-0.5 shrink-0 text-[var(--tone-ink-secondary)]"
                    />
                  )}
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="truncate text-[length:var(--tone-text-sm)] font-semibold text-[var(--tone-ink)]">
                        {item.title}
                      </span>
                      {riskMeta && <ToneBadge tone={riskMeta.tone}>{riskMeta.label}</ToneBadge>}
                    </div>
                    {item.impactSummary && (
                      <p className="mt-1 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-secondary)]">
                        {item.impactSummary}
                      </p>
                    )}
                  </div>
                </div>
                <ToneButton
                  variant="ghost"
                  size="sm"
                  aria-label={dismissLabel ?? copy.dismissAria}
                  onClick={() => handleDismiss(item.id)}
                  className="shrink-0"
                >
                  <X size={14} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                </ToneButton>
              </div>
              <div className="mt-3 flex items-center justify-end gap-2">
                <ToneButton variant="ghost" size="sm" onClick={() => handleDismiss(item.id)}>
                  {dismissLabel ?? copy.dismiss}
                </ToneButton>
                {onInspect && (
                  <ToneButton
                    variant={item.riskLevel === "critical" ? "destructive" : "primary"}
                    size="sm"
                    onClick={() => onInspect(item)}
                  >
                    <span>{inspectLabel ?? copy.inspect}</span>
                    <ArrowUpRight size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                  </ToneButton>
                )}
              </div>
            </motion.div>
          );
        })}
      </AnimatePresence>
    </div>
  );
}
