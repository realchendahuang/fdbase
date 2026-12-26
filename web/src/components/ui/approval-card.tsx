"use client";
/* @tone-ui-primitive */

import {
  ArrowRight,
  Bell,
  Check,
  ChevronDown,
  ChevronRight,
  Copy,
  RotateCcw,
  ShieldAlert,
  ShieldCheck,
  XCircle,
} from "lucide-react";
import { AnimatePresence, m as motion } from "motion/react";
import * as React from "react";
import { ToneAlert } from "@/components/ui/alert";
import { ToneBadge } from "@/components/ui/badge";
import { ToneButton } from "@/components/ui/button";
import { ToneCard } from "@/components/ui/card";
import { ToneCheckbox } from "@/components/ui/checkbox";
import { TONE_ICON_STROKE } from "@/components/ui/icons";
import { ToneInput } from "@/components/ui/input";
import { ToneL2Disclosure } from "@/components/ui/l2-disclosure";
import { ToneCollapse } from "@/components/ui/presence";
import { useImeGuard } from "@/components/ui/use-ime-guard";
import { formatHumanError, isConflictError } from "@/lib/human-error";
import { en } from "@/lib/locales/en";
import { zhCN, type TranslationKey } from "@/lib/locales/zh-CN";
import { toneCn } from "@/lib/tone-cn";
import type { ToneLocale } from "@/lib/tone-format";
import { resolveToneTransition, TONE_DURATIONS, TONE_EASE_OUT } from "@/lib/tone-motion";
import { isImeComposing, useToneLocale, useToneMotionMode } from "@/lib/tone-runtime";
import {
  APPROVAL_OPTIMISTIC_ROLLBACK_MS,
  APPROVAL_TYPING_GUARD_MS,
  HITSTOP_CONFIRM_MS,
} from "@/lib/tone-ux-timings";

export type ToneApprovalRiskLevel = "low" | "medium" | "high" | "critical";

export interface ToneApprovalParameter {
  key: string;
  value: string;
  editable?: boolean;
  description?: string;
}

export interface ToneApprovalImpactFieldDiff {
  objectType?: string;
  objectId?: string;
  kind?: string;
  field: string;
  fieldLabel?: string;
  before?: unknown;
  after?: unknown;
  masked?: boolean;
}

export interface ToneApprovalImpactPreview {
  namespace?: string;
  actionType?: string;
  actionUri?: string;
  summary?: string;
  valid: boolean;
  requiresApproval?: boolean;
  approverRoles?: ReadonlyArray<string>;
  affectedObjects?: number;
  durationMicros?: number;
  validationErrors?: ReadonlyArray<string>;
  diffs?: ReadonlyArray<ToneApprovalImpactFieldDiff>;
  overlayDiff?: unknown;
  unavailable?: boolean;
  error?: string;
}

export interface ToneApprovalApprovePayload {
  selfConfirmAck?: boolean;
}

export type ToneApprovalOrgMode = "enterprise" | "opc";

export interface ToneApprovalResolvedRecord {
  id: string;
  status: "approved" | "rejected" | "cancelled";
  decidedBy?: string;
  decidedAt?: number;
  summary?: string;
}

export interface ApprovalDecisionOverlayState {
  pendingApprovals: ReadonlyArray<string>;
  heldApprovalIds: ReadonlySet<string>;
  resolvedByApprovalId: Readonly<Record<string, ToneApprovalResolvedRecord>>;
}

export interface ApprovalTypingGuardContext {
  composerFocused: boolean;
  lastTypedAt: number;
  nowMs: number;
}

export function createApprovalDecisionOverlayState(): ApprovalDecisionOverlayState {
  return {
    pendingApprovals: [],
    heldApprovalIds: new Set<string>(),
    resolvedByApprovalId: {},
  };
}

export function registerIncomingApproval(
  state: ApprovalDecisionOverlayState,
  approvalId: string,
  ctx: ApprovalTypingGuardContext,
): ApprovalDecisionOverlayState {
  if (Object.prototype.hasOwnProperty.call(state.resolvedByApprovalId, approvalId)) {
    return state;
  }
  const shouldHold = ctx.composerFocused && ctx.nowMs - ctx.lastTypedAt < APPROVAL_TYPING_GUARD_MS;
  const nextPending = state.pendingApprovals.includes(approvalId)
    ? state.pendingApprovals
    : [...state.pendingApprovals, approvalId];
  const nextHeld = new Set(state.heldApprovalIds);
  if (shouldHold) {
    nextHeld.add(approvalId);
  }
  return {
    pendingApprovals: nextPending,
    heldApprovalIds: nextHeld,
    resolvedByApprovalId: state.resolvedByApprovalId,
  };
}

export function canKeyboardActOnApproval(
  state: ApprovalDecisionOverlayState,
  approvalId: string,
  ctx: ApprovalTypingGuardContext,
): boolean {
  if (state.heldApprovalIds.has(approvalId)) {
    return false;
  }
  if (ctx.nowMs - ctx.lastTypedAt < APPROVAL_TYPING_GUARD_MS) {
    return false;
  }
  return true;
}

export function applyCrossClientApprovalDecision(
  state: ApprovalDecisionOverlayState,
  record: ToneApprovalResolvedRecord,
): ApprovalDecisionOverlayState {
  const nextResolved: Record<string, ToneApprovalResolvedRecord> = {
    ...state.resolvedByApprovalId,
    [record.id]: record,
  };
  const nextPending = state.pendingApprovals.filter((id) => id !== record.id);
  const nextHeld = new Set(state.heldApprovalIds);
  nextHeld.delete(record.id);
  return {
    resolvedByApprovalId: nextResolved,
    pendingApprovals: nextPending,
    heldApprovalIds: nextHeld,
  };
}

function createLocalTranslate(isZh: boolean) {
  const primary = (isZh ? zhCN : en) as Record<string, string>;
  const fallback = en as Record<string, string>;
  return (key: TranslationKey, params?: Record<string, string | number>): string => {
    let template = primary[key] ?? fallback[key] ?? String(key);
    if (params) {
      for (const [k, v] of Object.entries(params)) {
        template = template.replaceAll(`{{${k}}}`, String(v));
      }
    }
    return template;
  };
}

function isPromiseLike(value: unknown): value is Promise<unknown> {
  return Boolean(
    value &&
    typeof value === "object" &&
    typeof (value as PromiseLike<unknown>).then === "function",
  );
}

function isAlreadyDecidedConflict(err: unknown): boolean {
  if (isConflictError(err)) return true;
  if (err && typeof err === "object") {
    const rec = err as { status?: unknown; code?: unknown };
    if (rec.status === 409) return true;
    if (rec.code === "APPROVAL_ALREADY_DECIDED") return true;
  }
  return false;
}

function formatDiffValue(value: unknown, isZh: boolean): string {
  if (value === null || value === undefined || value === "") {
    return isZh ? "空" : "Empty";
  }
  if (typeof value === "boolean") {
    return value ? (isZh ? "是" : "Yes") : isZh ? "否" : "No";
  }
  if (typeof value === "number" || typeof value === "string") {
    return String(value);
  }
  try {
    const serialized = JSON.stringify(value);
    return serialized.length > 64 ? `${serialized.slice(0, 61)}…` : serialized;
  } catch {
    return String(value);
  }
}

function safeJsonStringify(value: unknown): string {
  try {
    return JSON.stringify(value, null, 2);
  } catch {
    return String(value);
  }
}

export interface ToneApprovalCardProps {
  title: string;
  subject?: string;
  approvalId?: string;
  runId?: string;
  scope?: ReadonlyArray<string>;
  riskLevel?: ToneApprovalRiskLevel;
  parameters?: ReadonlyArray<ToneApprovalParameter>;
  onParameterChange?: (key: string, value: string) => void;
  status?: "pending" | "approved" | "rejected";
  orgMode?: ToneApprovalOrgMode;
  activeApprovers?: number;
  currentUserRole?: string;
  isInitiator?: boolean;
  sessionGrantAllowed?: boolean;
  impactPreview?: ToneApprovalImpactPreview;
  heldByTypingGuard?: boolean;
  resolvedRecord?: ToneApprovalResolvedRecord;
  onApprove?: (payload?: ToneApprovalApprovePayload) => void | Promise<void>;
  onApproveAlways?: () => void | Promise<void>;
  onReject?: (reason?: string) => void | Promise<void>;
  onRejectWithSteer?: (reason: string) => void | Promise<void>;
  onSteer?: (reason: string) => void | Promise<void>;
  onRemindApprover?: () => void;
  onCopyLink?: () => void;
  onCancelApproval?: () => void;
  onError?: (presented: { title: string; message: string; technicalDetail?: string }) => void;
  allowSessionToggle?: boolean;
  alwaysApproveLabel?: string;
  requireRejectReason?: boolean;
  rejectReasonPlaceholder?: string;
  approveLabel?: string;
  rejectLabel?: string;
  noteValue?: string;
  onNoteChange?: (value: string) => void;
  notePlaceholder?: string;
  submitting?: boolean;
  /** Alias for `submitting` to match button loading prop ergonomics. */
  loading?: boolean;
  decisionSummary?: string;
  now?: () => number;
  hitstopMs?: number;
  rollbackTimeoutMs?: number;
  locale?: ToneLocale;
  className?: string;
}

export function ToneApprovalCard({
  title,
  subject,
  approvalId,
  runId,
  scope = [],
  riskLevel,
  parameters = [],
  onParameterChange,
  status = "pending",
  orgMode,
  activeApprovers,
  currentUserRole,
  isInitiator = false,
  sessionGrantAllowed,
  impactPreview,
  heldByTypingGuard = false,
  resolvedRecord,
  onApprove,
  onApproveAlways,
  onReject,
  onRejectWithSteer,
  onSteer,
  onRemindApprover,
  onCopyLink,
  onCancelApproval,
  onError,
  allowSessionToggle = false,
  alwaysApproveLabel,
  requireRejectReason = false,
  rejectReasonPlaceholder,
  approveLabel,
  rejectLabel,
  noteValue,
  onNoteChange,
  notePlaceholder,
  submitting = false,
  loading = false,
  decisionSummary,
  now,
  hitstopMs = HITSTOP_CONFIRM_MS,
  rollbackTimeoutMs = APPROVAL_OPTIMISTIC_ROLLBACK_MS,
  locale: localeProp,
  className = "",
}: ToneApprovalCardProps) {
  const locale = useToneLocale(localeProp);
  const isZh = locale === "zh" || locale === "zh-tw";
  const motionMode = useToneMotionMode();
  const reduced = motionMode !== "normal";
  const imeGuard = useImeGuard({ now });
  const translate = React.useMemo(() => createLocalTranslate(isZh), [isZh]);

  const [alwaysSession, setAlwaysSession] = React.useState(false);
  const [rejecting, setRejecting] = React.useState(false);
  const [rejectReason, setRejectReason] = React.useState("");
  const [rejectValidationError, setRejectValidationError] = React.useState(false);
  const [opcConfirmOpen, setOpcConfirmOpen] = React.useState(false);
  const [selfConfirmAck, setSelfConfirmAck] = React.useState(false);
  const [showAllDiffs, setShowAllDiffs] = React.useState(false);
  const [inHitstop, setInHitstop] = React.useState(false);
  const [optimisticStatus, setOptimisticStatus] = React.useState<"approved" | "rejected" | null>(
    null,
  );
  const [presentedError, setPresentedError] = React.useState<{
    title: string;
    message: string;
    technicalDetail?: string;
  } | null>(null);

  const rejectInputRef = React.useRef<HTMLInputElement | null>(null);
  const prevStatusRef = React.useRef(status);
  const opIdRef = React.useRef(0);
  const hitstopTimerRef = React.useRef<ReturnType<typeof setTimeout> | null>(null);
  const rollbackTimerRef = React.useRef<ReturnType<typeof setTimeout> | null>(null);

  const clearTimers = React.useCallback(() => {
    if (hitstopTimerRef.current !== null) {
      clearTimeout(hitstopTimerRef.current);
      hitstopTimerRef.current = null;
    }
    if (rollbackTimerRef.current !== null) {
      clearTimeout(rollbackTimerRef.current);
      rollbackTimerRef.current = null;
    }
  }, []);

  React.useEffect(() => {
    return () => {
      clearTimers();
    };
  }, [clearTimers]);

  const effectiveStatus: "pending" | "approved" | "rejected" | "cancelled" = resolvedRecord
    ? resolvedRecord.status
    : (optimisticStatus ?? status);

  const isPending = effectiveStatus === "pending";
  const isSubmitting = submitting || loading || inHitstop;

  React.useEffect(() => {
    const prev = prevStatusRef.current;
    prevStatusRef.current = status;
    if (status === "pending" && prev !== "pending") {
      setAlwaysSession(false);
      setRejecting(false);
      setRejectReason("");
      setRejectValidationError(false);
      setOpcConfirmOpen(false);
      setSelfConfirmAck(false);
      setOptimisticStatus(null);
      setPresentedError(null);
      setInHitstop(false);
      clearTimers();
    }
  }, [status, clearTimers]);

  React.useEffect(() => {
    if (resolvedRecord || status !== "pending") {
      clearTimers();
      setInHitstop(false);
      setOptimisticStatus(null);
      setPresentedError(null);
      setOpcConfirmOpen(false);
      setSelfConfirmAck(false);
    }
  }, [resolvedRecord, status, clearTimers]);

  const hasSteerFlow = Boolean(onRejectWithSteer || onSteer);
  const needsRejectInput = requireRejectReason || hasSteerFlow;

  React.useEffect(() => {
    if (isPending && rejecting && needsRejectInput) {
      const id = window.requestAnimationFrame(() => rejectInputRef.current?.focus());
      return () => window.cancelAnimationFrame(id);
    }
  }, [isPending, rejecting, needsRejectInput]);

  const isHighOrCritical = riskLevel === "high" || riskLevel === "critical";
  const isEnterpriseMode =
    orgMode === "enterprise" || (typeof activeApprovers === "number" && activeApprovers > 1);
  const isEnterpriseSelfBlocked = isEnterpriseMode && isInitiator && isHighOrCritical;
  const isOpcSoleOwnerSelfConfirm =
    orgMode === "opc" &&
    activeApprovers === 1 &&
    currentUserRole === "owner" &&
    isInitiator &&
    isHighOrCritical;
  const isImpactInvalid = Boolean(impactPreview && impactPreview.valid === false);

  const runDecisionAction = React.useCallback(
    (targetStatus: "approved" | "rejected", action: () => void | Promise<void>) => {
      clearTimers();
      setPresentedError(null);

      let result: void | Promise<void>;
      try {
        result = action();
      } catch (err) {
        if (isAlreadyDecidedConflict(err)) {
          setOptimisticStatus(targetStatus);
          return;
        }
        const presented = formatHumanError(err, translate);
        const payload = {
          title: presented.title,
          message: presented.message,
          technicalDetail: presented.technicalDetail,
        };
        setPresentedError(payload);
        onError?.(payload);
        return;
      }

      if (!isPromiseLike(result)) {
        return;
      }

      const currentOpId = ++opIdRef.current;
      let settled = false;
      const delayMs = reduced ? 0 : Math.max(0, hitstopMs);

      if (delayMs > 0) {
        setInHitstop(true);
        hitstopTimerRef.current = setTimeout(() => {
          hitstopTimerRef.current = null;
          if (settled || opIdRef.current !== currentOpId) return;
          setInHitstop(false);
          setOptimisticStatus(targetStatus);
        }, delayMs);
      } else {
        setOptimisticStatus(targetStatus);
      }

      rollbackTimerRef.current = setTimeout(() => {
        rollbackTimerRef.current = null;
        if (settled || opIdRef.current !== currentOpId) return;
        settled = true;
        clearTimers();
        setInHitstop(false);
        setOptimisticStatus(null);
        const presented = formatHumanError(new Error("timeout"), translate);
        const payload = {
          title: presented.title,
          message: presented.message,
          technicalDetail: presented.technicalDetail,
        };
        setPresentedError(payload);
        onError?.(payload);
      }, rollbackTimeoutMs);

      result.then(
        () => {
          if (settled || opIdRef.current !== currentOpId) return;
          settled = true;
          clearTimers();
          setInHitstop(false);
          setOptimisticStatus(targetStatus);
        },
        (err: unknown) => {
          if (settled || opIdRef.current !== currentOpId) return;
          settled = true;
          clearTimers();
          setInHitstop(false);
          if (isAlreadyDecidedConflict(err)) {
            setOptimisticStatus(targetStatus);
            return;
          }
          setOptimisticStatus(null);
          const presented = formatHumanError(err, translate);
          const payload = {
            title: presented.title,
            message: presented.message,
            technicalDetail: presented.technicalDetail,
          };
          setPresentedError(payload);
          onError?.(payload);
        },
      );
    },
    [clearTimers, hitstopMs, onError, reduced, rollbackTimeoutMs, translate],
  );

  const submitRejectReason = () => {
    const trimmed = rejectReason.trim();
    if (needsRejectInput && !trimmed) {
      setRejectValidationError(true);
      rejectInputRef.current?.focus();
      return;
    }
    setRejecting(false);
    setRejectReason("");
    setRejectValidationError(false);

    if (onRejectWithSteer) {
      runDecisionAction("rejected", () => onRejectWithSteer(trimmed));
      return;
    }
    if (onSteer) {
      runDecisionAction("rejected", () => {
        const rejectRes = onReject?.(trimmed);
        const steerRes = onSteer(trimmed);
        if (isPromiseLike(rejectRes) || isPromiseLike(steerRes)) {
          return Promise.all([Promise.resolve(rejectRes), Promise.resolve(steerRes)]).then(
            () => undefined,
          );
        }
        return undefined;
      });
      return;
    }
    runDecisionAction("rejected", () => onReject?.(trimmed || undefined));
  };

  const handlePrimaryApproveClick = () => {
    if (isEnterpriseSelfBlocked || isImpactInvalid || isSubmitting) {
      return;
    }
    if (isOpcSoleOwnerSelfConfirm) {
      setSelfConfirmAck(false);
      setOpcConfirmOpen(true);
      return;
    }
    if (alwaysSession && onApproveAlways) {
      runDecisionAction("approved", () => onApproveAlways());
    } else {
      runDecisionAction("approved", () => onApprove?.());
    }
  };

  const handleOpcConfirmSubmit = () => {
    if (!selfConfirmAck || isSubmitting || isImpactInvalid) return;
    setOpcConfirmOpen(false);
    setSelfConfirmAck(false);
    runDecisionAction("approved", () => onApprove?.({ selfConfirmAck: true }));
  };

  const riskConfig = riskLevel
    ? {
        low: {
          label: isZh ? "低风险" : "Low risk",
          badgeTone: "neutral" as const,
          borderClass: "border-[var(--tone-border-strong)]",
          iconColor: "text-[var(--tone-ink-secondary)]",
          isAlert: false,
        },
        medium: {
          label: isZh ? "中风险" : "Medium risk",
          badgeTone: "warning" as const,
          borderClass: "border-[var(--tone-border-strong)]",
          iconColor: "text-[var(--tone-warning)]",
          isAlert: false,
        },
        high: {
          label: isZh ? "高风险" : "High risk",
          badgeTone: "destructive" as const,
          borderClass: "border-[var(--tone-danger-border)]",
          iconColor: "text-[var(--tone-danger)]",
          isAlert: true,
        },
        critical: {
          label: isZh ? "高危操作" : "Critical",
          badgeTone: "destructive" as const,
          borderClass:
            "border-[var(--tone-danger)] ring-1 ring-[var(--tone-danger-border)] bg-[color-mix(in_srgb,var(--tone-danger-soft)_45%,var(--tone-bg-card))]",
          iconColor: "text-[var(--tone-danger)]",
          isAlert: true,
        },
      }[riskLevel]
    : null;

  // Enterprise high/critical NEVER allows session grant ("allow_always")
  const allowSessionByPolicy =
    orgMode !== undefined
      ? sessionGrantAllowed === true && !(isEnterpriseMode && isHighOrCritical)
      : (allowSessionToggle || Boolean(onApproveAlways)) && !(isEnterpriseMode && isHighOrCritical);

  const showSessionOption = isPending && allowSessionByPolicy;

  const resolvedBorderClass = !isPending
    ? ""
    : riskConfig && riskLevel !== "low"
      ? riskConfig.borderClass
      : "";

  const l0Summary = React.useMemo(() => {
    if (!impactPreview) return null;
    if (impactPreview.summary && impactPreview.summary.trim()) {
      return impactPreview.summary.trim();
    }
    if (impactPreview.unavailable) {
      return isZh
        ? "影响预览暂不可用，请核对下方参数后再决定。"
        : "Impact preview is unavailable. Review the parameters below before deciding.";
    }
    if (typeof impactPreview.affectedObjects === "number") {
      return isZh
        ? `预计影响 ${impactPreview.affectedObjects} 条记录`
        : `Estimated to affect ${impactPreview.affectedObjects} record(s)`;
    }
    return null;
  }, [impactPreview, isZh]);

  const diffs = React.useMemo(() => impactPreview?.diffs ?? [], [impactPreview?.diffs]);
  const visibleDiffs = showAllDiffs ? diffs : diffs.slice(0, 3);
  const hiddenDiffCount = Math.max(0, diffs.length - visibleDiffs.length);

  const hasL2Details = Boolean(
    impactPreview &&
    (impactPreview.actionUri ||
      impactPreview.namespace ||
      impactPreview.actionType ||
      (impactPreview.approverRoles && impactPreview.approverRoles.length > 0) ||
      typeof impactPreview.durationMicros === "number" ||
      diffs.length > 0 ||
      impactPreview.overlayDiff !== undefined ||
      impactPreview.error),
  );

  const l2Payload = React.useMemo(() => {
    if (!impactPreview) return null;
    return {
      approvalId,
      runId,
      actionUri:
        impactPreview.actionUri ??
        (impactPreview.namespace && impactPreview.actionType
          ? `${impactPreview.namespace}/${impactPreview.actionType}`
          : undefined),
      approverRoles: impactPreview.approverRoles,
      durationMicros: impactPreview.durationMicros,
      fieldKeys: diffs.map((d) => d.field),
      overlayDiff: impactPreview.overlayDiff ?? (diffs.length > 0 ? diffs : undefined),
      error: impactPreview.error,
    };
  }, [approvalId, diffs, impactPreview, runId]);

  const effectiveDecisionSummary = resolvedRecord?.summary ?? decisionSummary;

  const statusBadgeMeta = React.useMemo(() => {
    if (effectiveStatus === "approved") {
      return {
        tone: "success" as const,
        label: isZh ? "已批准" : "Approved",
        icon: <Check size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />,
      };
    }
    if (effectiveStatus === "cancelled") {
      return {
        tone: "neutral" as const,
        label: isZh ? "已撤销" : "Cancelled",
        icon: <XCircle size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />,
      };
    }
    return {
      tone: "neutral" as const,
      label: isZh ? "已拒绝" : "Declined",
      icon: <XCircle size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />,
    };
  }, [effectiveStatus, isZh]);

  const isApproveDisabled = isSubmitting || isEnterpriseSelfBlocked || isImpactInvalid;

  return (
    <ToneCard
      data-slot="tone-approval-card"
      data-approval-id={approvalId}
      data-held-typing-guard={heldByTypingGuard ? "true" : undefined}
      className={toneCn(
        "p-[var(--tone-card-p)] transition-colors duration-[var(--tone-dur-control)]",
        resolvedBorderClass,
        className,
      )}
    >
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="flex min-w-0 items-start gap-2">
          {riskConfig?.isAlert ? (
            <ShieldAlert
              size={16}
              strokeWidth={TONE_ICON_STROKE}
              absoluteStrokeWidth
              className={
                effectiveStatus === "rejected" || effectiveStatus === "cancelled"
                  ? "mt-0.5 shrink-0 text-[var(--tone-ink-muted)] transition-colors duration-[var(--tone-dur-control)]"
                  : `mt-0.5 shrink-0 transition-colors duration-[var(--tone-dur-control)] ${riskConfig.iconColor}`
              }
            />
          ) : (
            <ShieldCheck
              size={16}
              strokeWidth={TONE_ICON_STROKE}
              absoluteStrokeWidth
              className={
                effectiveStatus === "rejected" || effectiveStatus === "cancelled"
                  ? "mt-0.5 shrink-0 text-[var(--tone-ink-muted)] transition-colors duration-[var(--tone-dur-control)]"
                  : `mt-0.5 shrink-0 transition-colors duration-[var(--tone-dur-control)] ${riskConfig?.iconColor ?? "text-[var(--tone-ink-secondary)]"}`
              }
            />
          )}
          <div className="min-w-0">
            {subject && (
              <p className="truncate text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]">
                {subject}
              </p>
            )}
            <span className="block truncate text-[length:var(--tone-text-base)] font-semibold text-[var(--tone-ink)]">
              {title}
            </span>
          </div>
        </div>
        <div className="flex shrink-0 items-center gap-2.5">
          {riskConfig && (
            <ToneBadge
              tone={riskConfig.badgeTone}
              icon={
                riskLevel === "low" ? (
                  <ShieldCheck size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                ) : riskLevel === "critical" ? (
                  <ShieldAlert size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                ) : undefined
              }
            >
              {riskConfig.label}
            </ToneBadge>
          )}
          <AnimatePresence mode="wait" initial={false}>
            {!isPending && (
              <motion.span
                key={effectiveStatus}
                initial={reduced ? { opacity: 0 } : { opacity: 0, scale: 0.94, y: 2 }}
                animate={{ opacity: 1, scale: 1, y: 0 }}
                exit={reduced ? { opacity: 0 } : { opacity: 0, scale: 0.94, y: -2 }}
                transition={resolveToneTransition(
                  { duration: TONE_DURATIONS.control, ease: TONE_EASE_OUT },
                  motionMode,
                )}
                className="inline-flex"
              >
                <ToneBadge tone={statusBadgeMeta.tone} icon={statusBadgeMeta.icon}>
                  {statusBadgeMeta.label}
                </ToneBadge>
              </motion.span>
            )}
          </AnimatePresence>
        </div>
      </div>

      {l0Summary && (
        <p className="tn-prose-cjk mt-2.5 text-[length:var(--tone-text-sm)] text-[var(--tone-ink-secondary)]">
          {l0Summary}
        </p>
      )}

      {isImpactInvalid && (
        <div className="mt-3">
          <ToneAlert
            tone="destructive"
            variant="soft"
            role="alert"
            locale={locale}
            title={
              isZh
                ? "执行前校验未通过，暂时无法批准"
                : "Pre-execution validation failed; approval is blocked"
            }
          >
            {impactPreview?.validationErrors && impactPreview.validationErrors.length > 0 ? (
              <ul className="mt-1 space-y-0.5 text-[length:var(--tone-text-xs)]">
                {impactPreview.validationErrors.map((msg, idx) => (
                  <li key={idx}>· {msg}</li>
                ))}
              </ul>
            ) : (
              <p className="text-[length:var(--tone-text-xs)]">
                {isZh
                  ? "请修正参数或暂缓并指导修改后再尝试。"
                  : "Adjust the parameters or hold and steer before retrying."}
              </p>
            )}
          </ToneAlert>
        </div>
      )}

      {diffs.length > 0 && (
        <div
          data-slot="tone-approval-impact-diffs"
          className="mt-3 rounded-[var(--tone-radius-md)] border border-[var(--tone-border-subtle)] bg-[var(--tone-bg-subtle)]"
        >
          <div className="divide-y divide-[var(--tone-border-subtle)]">
            {visibleDiffs.map((diff, idx) => (
              <div
                key={`${diff.objectId ?? idx}-${diff.field}-${idx}`}
                className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 text-[length:var(--tone-text-sm)]"
              >
                <span className="min-w-0 truncate font-medium text-[var(--tone-ink-secondary)]">
                  {diff.fieldLabel ??
                    (diff.objectType ? `${diff.objectType}` : isZh ? "变更字段" : "Changed field")}
                </span>
                {diff.masked ? (
                  <span className="text-[length:var(--tone-text-xs)] font-medium text-[var(--tone-ink-muted)]">
                    {isZh ? "已脱敏保护" : "Masked for privacy"}
                  </span>
                ) : (
                  <span className="inline-flex min-w-0 items-center gap-1.5 text-[length:var(--tone-text-xs)]">
                    <span className="truncate text-[var(--tone-ink-muted)] line-through">
                      {formatDiffValue(diff.before, isZh)}
                    </span>
                    <ArrowRight
                      size={12}
                      strokeWidth={TONE_ICON_STROKE}
                      absoluteStrokeWidth
                      className="shrink-0 text-[var(--tone-ink-faint)]"
                    />
                    <span className="truncate font-medium text-[var(--tone-ink)]">
                      {formatDiffValue(diff.after, isZh)}
                    </span>
                  </span>
                )}
              </div>
            ))}
          </div>
          {diffs.length > 3 && (
            <div className="border-t border-[var(--tone-border-subtle)] px-3 py-1.5">
              <button
                type="button"
                onClick={() => setShowAllDiffs((prev) => !prev)}
                className="inline-flex items-center gap-1 text-[length:var(--tone-text-xs)] font-medium text-[var(--tone-ink-secondary)] transition-colors duration-[var(--tone-dur-micro)] hover:text-[var(--tone-ink)]"
              >
                {showAllDiffs ? (
                  <ChevronDown size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                ) : (
                  <ChevronRight size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                )}
                <span>
                  {showAllDiffs
                    ? isZh
                      ? "收起变更项"
                      : "Show fewer changes"
                    : isZh
                      ? `展开其余 ${hiddenDiffCount} 项变更`
                      : `Show ${hiddenDiffCount} more change(s)`}
                </span>
              </button>
            </div>
          )}
        </div>
      )}

      {scope.length > 0 && (
        <ul
          style={{ fontFamily: "var(--tone-font-mono)" }}
          className="mt-3 space-y-1 text-[length:var(--tone-text-sm)] text-[var(--tone-ink-secondary)]"
        >
          {scope.map((line, i) => (
            <li key={i} className="truncate">
              · {line}
            </li>
          ))}
        </ul>
      )}

      {parameters.length > 0 && (
        <div className="mt-3 divide-y divide-[var(--tone-border-subtle)] overflow-hidden rounded-[var(--tone-radius-md)] bg-[var(--tone-bg-subtle)]">
          {parameters.map((param) => (
            <div
              key={param.key}
              className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 text-[length:var(--tone-text-sm)]"
            >
              <div className="min-w-0">
                <span
                  style={{ fontFamily: "var(--tone-font-mono)" }}
                  className="font-medium text-[var(--tone-ink-secondary)]"
                >
                  {param.key}
                </span>
                {param.description && (
                  <span className="ms-1.5 text-[var(--tone-ink-muted)]">{param.description}</span>
                )}
              </div>
              {param.editable && isPending && onParameterChange ? (
                <ToneInput
                  size="sm"
                  type="text"
                  aria-label={param.key}
                  value={param.value}
                  onChange={(e) => onParameterChange(param.key, e.target.value)}
                  wrapperClassName="min-w-[140px] flex-1 sm:max-w-[240px]"
                  style={{ fontFamily: "var(--tone-font-mono)" }}
                  className="text-end"
                />
              ) : (
                <span
                  style={{ fontFamily: "var(--tone-font-mono)" }}
                  className="tone-tabular truncate font-medium text-[var(--tone-ink)]"
                >
                  {param.value}
                </span>
              )}
            </div>
          ))}
        </div>
      )}

      {hasL2Details && l2Payload && (
        <div className="mt-3">
          <ToneL2Disclosure
            label={isZh ? "技术详情" : "Technical details"}
            count={diffs.length > 0 ? diffs.length : undefined}
            defaultOpen={false}
            copyValue={safeJsonStringify(l2Payload)}
            locale={locale}
          >
            <div
              style={{ fontFamily: "var(--tone-font-mono)" }}
              className="space-y-1.5 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-secondary)]"
            >
              {l2Payload.actionUri && (
                <div>
                  <span className="text-[var(--tone-ink-muted)]">actionUri: </span>
                  <span className="text-[var(--tone-ink)]">{l2Payload.actionUri}</span>
                </div>
              )}
              {l2Payload.approverRoles && l2Payload.approverRoles.length > 0 && (
                <div>
                  <span className="text-[var(--tone-ink-muted)]">approverRoles: </span>
                  <span className="text-[var(--tone-ink)]">
                    {l2Payload.approverRoles.join(", ")}
                  </span>
                </div>
              )}
              {typeof l2Payload.durationMicros === "number" && (
                <div>
                  <span className="text-[var(--tone-ink-muted)]">durationMicros: </span>
                  <span className="tone-tabular text-[var(--tone-ink)]">
                    {l2Payload.durationMicros}
                  </span>
                </div>
              )}
              {diffs.length > 0 && (
                <div>
                  <span className="text-[var(--tone-ink-muted)]">fieldKey: </span>
                  <span className="text-[var(--tone-ink)]">
                    {diffs.map((d) => d.field).join(", ")}
                  </span>
                </div>
              )}
              {l2Payload.overlayDiff !== undefined && (
                <pre className="max-h-48 overflow-auto rounded-[var(--tone-radius-sm)] bg-[var(--tone-bg-recessed)] p-2 text-[length:var(--tone-text-xs)] text-[var(--tone-ink)]">
                  {safeJsonStringify(l2Payload.overlayDiff)}
                </pre>
              )}
            </div>
          </ToneL2Disclosure>
        </div>
      )}

      {isPending && isEnterpriseSelfBlocked && (
        <div className="mt-3">
          <ToneAlert
            tone="warning"
            variant="soft"
            locale={locale}
            title={
              isZh
                ? "需由其他具备审批权限的同事复核确认"
                : "Requires review by another authorized approver"
            }
          >
            <p className="text-[length:var(--tone-text-xs)]">
              {isZh
                ? "团队协作模式下，高风险操作不支持发起人自行批准。"
                : "Self-approval is disabled for high-risk actions in multi-approver workspaces."}
            </p>
          </ToneAlert>
        </div>
      )}

      {presentedError && (
        <div className="mt-3">
          <ToneAlert
            tone="destructive"
            variant="soft"
            role="alert"
            locale={locale}
            title={presentedError.title}
          >
            <p className="text-[length:var(--tone-text-xs)]">{presentedError.message}</p>
          </ToneAlert>
        </div>
      )}

      <ToneCollapse open={showSessionOption} unmountOnExit>
        <div className="pt-3.5">
          <ToneCheckbox
            checked={alwaysSession}
            onCheckedChange={setAlwaysSession}
            label={
              alwaysApproveLabel ??
              (isZh ? "本次会话内始终允许同类操作" : "Always allow for this session")
            }
          />
        </div>
      </ToneCollapse>

      <ToneCollapse open={isPending && opcConfirmOpen && isOpcSoleOwnerSelfConfirm} unmountOnExit>
        <div className="pt-3">
          <div className="space-y-3 rounded-[var(--tone-radius-md)] border border-[var(--tone-warning-border)] bg-[var(--tone-warning-soft)] p-3">
            <ToneCheckbox
              checked={selfConfirmAck}
              onCheckedChange={setSelfConfirmAck}
              label={
                isZh
                  ? "我已核对影响范围，确认以个人工作区唯一负责人身份执行"
                  : "I have reviewed the impact and confirm execution as sole workspace owner"
              }
            />
            <div className="flex flex-wrap items-center justify-end gap-2">
              <ToneButton
                variant="ghost"
                size="sm"
                onClick={() => {
                  setOpcConfirmOpen(false);
                  setSelfConfirmAck(false);
                }}
              >
                {isZh ? "取消" : "Cancel"}
              </ToneButton>
              <ToneButton
                variant={riskLevel === "critical" ? "destructive" : "primary"}
                size="sm"
                disabled={!selfConfirmAck || isSubmitting || isImpactInvalid}
                loading={isSubmitting}
                onClick={handleOpcConfirmSubmit}
              >
                <Check size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                <span>{isZh ? "确认执行" : "Confirm Execution"}</span>
              </ToneButton>
            </div>
          </div>
        </div>
      </ToneCollapse>

      <ToneCollapse open={isPending && rejecting && needsRejectInput} unmountOnExit>
        <div className="pt-3">
          <div className="flex flex-col gap-2 rounded-[var(--tone-radius-md)] bg-[var(--tone-bg-subtle)] p-2.5 sm:flex-row sm:items-center">
            <ToneInput
              ref={rejectInputRef}
              size="sm"
              type="text"
              aria-label={isZh ? "暂缓或拒绝原因" : "Reason for declining"}
              aria-invalid={rejectValidationError || undefined}
              value={rejectReason}
              onCompositionStart={imeGuard.onCompositionStart}
              onCompositionEnd={imeGuard.onCompositionEnd}
              onChange={(e) => {
                setRejectReason(e.target.value);
                if (rejectValidationError && e.target.value.trim()) {
                  setRejectValidationError(false);
                }
              }}
              onKeyDown={(e) => {
                if (isImeComposing(e) || imeGuard.isBlockedByIme(e)) return;
                if (e.key === "Enter") {
                  e.preventDefault();
                  submitRejectReason();
                } else if (e.key === "Escape") {
                  setRejecting(false);
                  setRejectValidationError(false);
                }
              }}
              placeholder={
                rejectReasonPlaceholder ??
                (hasSteerFlow
                  ? isZh
                    ? "说明希望 AI 如何调整执行方案…"
                    : "Describe how you want the assistant to adjust…"
                  : isZh
                    ? "请说明暂缓或修改建议（必填）..."
                    : "Reason or guidance (required)...")
              }
              wrapperClassName="min-w-0 flex-1"
            />
            <div className="flex shrink-0 items-center justify-end gap-1.5">
              <ToneButton
                variant="ghost"
                size="sm"
                onClick={() => {
                  setRejecting(false);
                  setRejectReason("");
                  setRejectValidationError(false);
                }}
              >
                {isZh ? "取消" : "Cancel"}
              </ToneButton>
              <ToneButton
                variant="destructive"
                size="sm"
                disabled={!rejectReason.trim() || isSubmitting}
                onClick={submitRejectReason}
              >
                {hasSteerFlow
                  ? isZh
                    ? "发送指导"
                    : "Send Guidance"
                  : isZh
                    ? "确认暂缓"
                    : "Confirm"}
              </ToneButton>
            </div>
          </div>
          {rejectValidationError && (
            <p
              role="alert"
              className="mt-1.5 text-[length:var(--tone-text-sm)] text-[var(--tone-danger-ink)]"
            >
              {isZh ? "请填写暂缓原因后再提交" : "Please enter a reason before declining."}
            </p>
          )}
        </div>
      </ToneCollapse>

      <ToneCollapse open={isPending && !rejecting && !opcConfirmOpen} unmountOnExit>
        <div className="space-y-3 pt-3.5">
          {onNoteChange && (
            <ToneInput
              size="sm"
              type="text"
              value={noteValue ?? ""}
              disabled={isSubmitting}
              onChange={(e) => onNoteChange(e.target.value)}
              placeholder={
                notePlaceholder ??
                (isZh ? "填写审批意见（可选）…" : "Add a decision note (optional)…")
              }
              aria-label={notePlaceholder ?? (isZh ? "审批意见" : "Decision note")}
            />
          )}
          <div className="flex flex-wrap items-center justify-between gap-2">
            {isEnterpriseSelfBlocked ? (
              <div className="flex flex-wrap items-center gap-1.5">
                {onRemindApprover && (
                  <ToneButton
                    variant="ghost"
                    size="sm"
                    disabled={isSubmitting}
                    onClick={onRemindApprover}
                  >
                    <Bell size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                    <span>{isZh ? "提醒审批人" : "Remind Approver"}</span>
                  </ToneButton>
                )}
                {onCopyLink && (
                  <ToneButton
                    variant="ghost"
                    size="sm"
                    disabled={isSubmitting}
                    onClick={onCopyLink}
                  >
                    <Copy size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                    <span>{isZh ? "复制链接" : "Copy Link"}</span>
                  </ToneButton>
                )}
                {onCancelApproval && (
                  <ToneButton
                    variant="ghost"
                    size="sm"
                    disabled={isSubmitting}
                    onClick={onCancelApproval}
                  >
                    <RotateCcw size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                    <span>{isZh ? "撤销" : "Cancel Request"}</span>
                  </ToneButton>
                )}
              </div>
            ) : (
              <div />
            )}

            <div className="flex flex-wrap items-center justify-end gap-2">
              <ToneButton
                variant="secondary"
                size="sm"
                disabled={isSubmitting}
                onClick={() => {
                  if (needsRejectInput) {
                    setRejecting(true);
                  } else {
                    runDecisionAction("rejected", () => onReject?.(noteValue?.trim() || undefined));
                  }
                }}
              >
                <span>
                  {rejectLabel ??
                    (hasSteerFlow
                      ? isZh
                        ? "暂缓并指导修改"
                        : "Hold & Steer"
                      : isZh
                        ? "暂缓"
                        : "Decline")}
                </span>
              </ToneButton>
              <ToneButton
                variant={riskLevel === "critical" ? "destructive" : "primary"}
                size="sm"
                loading={isSubmitting}
                disabled={isApproveDisabled}
                onClick={handlePrimaryApproveClick}
              >
                <Check size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                <span>{approveLabel ?? (isZh ? "允许执行" : "Approve")}</span>
              </ToneButton>
            </div>
          </div>
        </div>
      </ToneCollapse>

      {effectiveDecisionSummary && !isPending && (
        <p className="tn-prose-cjk pt-2 text-[length:var(--tone-text-sm)] text-[var(--tone-ink-secondary)]">
          {effectiveDecisionSummary}
        </p>
      )}
    </ToneCard>
  );
}
