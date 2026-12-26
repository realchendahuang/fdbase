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
import { formatHumanError, isConflictError, type HumanErrorTranslateFn } from "@/lib/human-error";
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

const APPROVAL_ERROR_COPY: Record<string, readonly [string, string]> = {
  "humanError.title.network": ["网络连接异常", "Connection issue"],
  "humanError.title.auth": ["需要重新登录", "Sign-in required"],
  "humanError.title.permission": ["无审批权限", "Permission required"],
  "humanError.title.notFound": ["审批单已失效", "Approval unavailable"],
  "humanError.title.conflict": ["审批已处理", "Already decided"],
  "humanError.title.validation": ["参数校验未通过", "Validation failed"],
  "humanError.title.rateLimit": ["操作过于频繁", "Too many requests"],
  "humanError.title.server": ["服务暂时不可用", "Service unavailable"],
  "humanError.title.cancelled": ["操作已取消", "Cancelled"],
  "humanError.title.generic": ["操作失败", "Action failed"],
  "humanError.offline": [
    "网络连接已断开，请检查网络后重试。",
    "Network appears offline. Please try again.",
  ],
  "humanError.timeout": [
    "请求超时，审批状态已恢复，请稍后重试。",
    "Request timed out. State restored — please try again.",
  ],
  "humanError.unauthorized": [
    "登录状态已过期，请重新登录后重试。",
    "Session expired. Please sign in and retry.",
  ],
  "humanError.forbidden": [
    "当前账号没有执行该审批的权限。",
    "You do not have permission for this approval.",
  ],
  "humanError.notFound": ["该审批单已结束或不存在。", "This approval is no longer available."],
  "humanError.conflict": ["该审批已被其他成员处理。", "This approval was already decided."],
  "humanError.rateLimited": [
    "操作过于频繁，请稍候重试。",
    "Too many requests. Please wait and try again.",
  ],
  "humanError.serverBusy": [
    "服务暂时繁忙，请稍后重试。",
    "Service is temporarily busy. Please try again.",
  ],
  "humanError.cancelled": ["已取消本次操作。", "Action cancelled."],
  "humanError.validation.generic": ["请检查参数后重试。", "Please check the parameters and retry."],
  "humanError.unknown": [
    "审批提交失败，请稍后重试。",
    "Could not submit decision. Please try again.",
  ],
};

const APPROVAL_UI_PAIRS = {
  empty: ["空", "Empty"],
  yes: ["是", "Yes"],
  no: ["否", "No"],
  riskLow: ["低风险", "Low risk"],
  riskMedium: ["中风险", "Medium risk"],
  riskHigh: ["高风险", "High risk"],
  riskCritical: ["高危操作", "Critical"],
  previewUnavailable: [
    "影响预览暂不可用，请核对下方参数后再决定。",
    "Impact preview is unavailable. Review the parameters below before deciding.",
  ],
  statusApproved: ["已批准", "Approved"],
  statusCancelled: ["已撤销", "Cancelled"],
  statusRejected: ["已拒绝", "Declined"],
  validationFailedTitle: [
    "执行前校验未通过，暂时无法批准",
    "Pre-execution validation failed; approval is blocked",
  ],
  validationFailedBody: [
    "请修正参数或暂缓并指导修改后再尝试。",
    "Adjust the parameters or hold and steer before retrying.",
  ],
  changedField: ["变更字段", "Changed field"],
  maskedPrivacy: ["已脱敏保护", "Masked for privacy"],
  showFewerDiffs: ["收起变更项", "Show fewer changes"],
  techDetails: ["技术详情", "Technical details"],
  peerReviewTitle: [
    "需由其他具备审批权限的同事复核确认",
    "Requires review by another authorized approver",
  ],
  peerReviewBody: [
    "团队协作模式下，高风险操作不支持发起人自行批准。",
    "Self-approval is disabled for high-risk actions in multi-approver workspaces.",
  ],
  alwaysSession: ["本次会话内始终允许同类操作", "Always allow for this session"],
  opcAckLabel: [
    "我已核对影响范围，确认以个人工作区唯一负责人身份执行",
    "I have reviewed the impact and confirm execution as sole workspace owner",
  ],
  cancel: ["取消", "Cancel"],
  confirmExec: ["确认执行", "Confirm Execution"],
  rejectReasonAria: ["暂缓或拒绝原因", "Reason for declining"],
  steerPlaceholder: [
    "说明希望 AI 如何调整执行方案…",
    "Describe how you want the assistant to adjust…",
  ],
  rejectPlaceholder: ["请说明暂缓或修改建议（必填）...", "Reason or guidance (required)..."],
  sendGuidance: ["发送指导", "Send Guidance"],
  confirmReject: ["确认暂缓", "Confirm"],
  rejectRequiredErr: ["请填写暂缓原因后再提交", "Please enter a reason before declining."],
  notePlaceholder: ["填写审批意见（可选）…", "Add a decision note (optional)…"],
  noteAria: ["审批意见", "Decision note"],
  remindApprover: ["提醒审批人", "Remind Approver"],
  copyLink: ["复制链接", "Copy Link"],
  cancelRequest: ["撤销", "Cancel Request"],
  holdAndSteer: ["暂缓并指导修改", "Hold & Steer"],
  decline: ["暂缓", "Decline"],
  approve: ["允许执行", "Approve"],
} as const;

type ApprovalCopy = { [K in keyof typeof APPROVAL_UI_PAIRS]: string };

function getApprovalCopy(langIdx: 0 | 1): ApprovalCopy {
  const out = {} as Record<string, string>;
  for (const [k, pair] of Object.entries(APPROVAL_UI_PAIRS)) {
    out[k] = pair[langIdx];
  }
  return out as ApprovalCopy;
}

function createLocalTranslate(langIdx: 0 | 1): HumanErrorTranslateFn {
  return (key, params) => {
    const entry = APPROVAL_ERROR_COPY[key] ?? APPROVAL_ERROR_COPY["humanError.unknown"];
    let template = entry[langIdx];
    if (params) {
      for (const [k, v] of Object.entries(params)) {
        template = template.replaceAll(`{{${k}}}`, String(v));
      }
    }
    return template;
  };
}

function formatDiffValue(value: unknown, copy: ApprovalCopy): string {
  if (value === null || value === undefined || value === "") return copy.empty;
  if (typeof value === "boolean") return value ? copy.yes : copy.no;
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

function isPromiseLike<T = unknown>(v: unknown): v is PromiseLike<T> {
  return (
    v != null &&
    (typeof v === "object" || typeof v === "function") &&
    typeof (v as PromiseLike<T>).then === "function"
  );
}

function isAlreadyDecidedConflict(err: unknown): boolean {
  if (isConflictError(err)) return true;
  if (!err || typeof err !== "object") return false;
  const rec = err as { status?: unknown; code?: unknown; message?: unknown };
  return (
    rec.status === 409 ||
    rec.code === "APPROVAL_ALREADY_DECIDED" ||
    (typeof rec.message === "string" && rec.message.includes("APPROVAL_ALREADY_DECIDED"))
  );
}

const RISK_STYLE_MAP = {
  low: {
    copyKey: "riskLow" as const,
    badgeTone: "neutral" as const,
    borderClass: "border-[var(--tone-border-strong)]",
    iconColor: "text-[var(--tone-ink-secondary)]",
    isAlert: false,
  },
  medium: {
    copyKey: "riskMedium" as const,
    badgeTone: "warning" as const,
    borderClass: "border-[var(--tone-border-strong)]",
    iconColor: "text-[var(--tone-warning)]",
    isAlert: false,
  },
  high: {
    copyKey: "riskHigh" as const,
    badgeTone: "destructive" as const,
    borderClass: "border-[var(--tone-danger-border)]",
    iconColor: "text-[var(--tone-danger)]",
    isAlert: true,
  },
  critical: {
    copyKey: "riskCritical" as const,
    badgeTone: "destructive" as const,
    borderClass:
      "border-[var(--tone-danger)] ring-1 ring-[var(--tone-danger-border)] bg-[color-mix(in_srgb,var(--tone-danger-soft)_45%,var(--tone-bg-card))]",
    iconColor: "text-[var(--tone-danger)]",
    isAlert: true,
  },
};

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
  const langIdx: 0 | 1 = isZh ? 0 : 1;
  const copy = React.useMemo(() => getApprovalCopy(langIdx), [langIdx]);
  const motionMode = useToneMotionMode();
  const reduced = motionMode !== "normal";
  const imeGuard = useImeGuard({ now });
  const translate = React.useMemo(() => createLocalTranslate(langIdx), [langIdx]);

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
    const reopened = status === "pending" && prev !== "pending";
    if (!reopened && !resolvedRecord && status === "pending") return;
    clearTimers();
    setInHitstop(false);
    setOptimisticStatus(null);
    setPresentedError(null);
    setOpcConfirmOpen(false);
    setSelfConfirmAck(false);
    if (reopened) {
      setAlwaysSession(false);
      setRejecting(false);
      setRejectReason("");
      setRejectValidationError(false);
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

  const reportDecisionError = React.useCallback(
    (err: unknown) => {
      const { title: errTitle, message, technicalDetail } = formatHumanError(err, translate);
      const payload = { title: errTitle, message, technicalDetail };
      setPresentedError(payload);
      onError?.(payload);
    },
    [onError, translate],
  );

  const runDecisionAction = React.useCallback(
    (targetStatus: "approved" | "rejected", action: () => void | Promise<void>) => {
      clearTimers();
      setPresentedError(null);
      let result: void | Promise<void>;
      try {
        result = action();
      } catch (err) {
        if (isAlreadyDecidedConflict(err)) setOptimisticStatus(targetStatus);
        else reportDecisionError(err);
        return;
      }
      if (!isPromiseLike<void>(result)) return;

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
        reportDecisionError(new Error("timeout"));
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
          reportDecisionError(err);
        },
      );
    },
    [clearTimers, hitstopMs, reduced, reportDecisionError, rollbackTimeoutMs],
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
    ? { ...RISK_STYLE_MAP[riskLevel], label: copy[RISK_STYLE_MAP[riskLevel].copyKey] }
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
    if (impactPreview.unavailable) return copy.previewUnavailable;
    if (typeof impactPreview.affectedObjects === "number") {
      return isZh
        ? `预计影响 ${impactPreview.affectedObjects} 条记录`
        : `Estimated to affect ${impactPreview.affectedObjects} record(s)`;
    }
    return null;
  }, [impactPreview, isZh, copy]);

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

  const statusBadgeMeta = {
    tone: (effectiveStatus === "approved" ? "success" : "neutral") as "success" | "neutral",
    label:
      effectiveStatus === "approved"
        ? copy.statusApproved
        : effectiveStatus === "cancelled"
          ? copy.statusCancelled
          : copy.statusRejected,
    icon: React.createElement(effectiveStatus === "approved" ? Check : XCircle, {
      size: 13,
      strokeWidth: TONE_ICON_STROKE,
      absoluteStrokeWidth: true,
    }),
  };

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
          {React.createElement(riskConfig?.isAlert ? ShieldAlert : ShieldCheck, {
            size: 16,
            strokeWidth: TONE_ICON_STROKE,
            absoluteStrokeWidth: true,
            className: toneCn(
              "mt-0.5 shrink-0 transition-colors duration-[var(--tone-dur-control)]",
              effectiveStatus === "rejected" || effectiveStatus === "cancelled"
                ? "text-[var(--tone-ink-muted)]"
                : (riskConfig?.iconColor ?? "text-[var(--tone-ink-secondary)]"),
            ),
          })}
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
            title={copy.validationFailedTitle}
          >
            {impactPreview?.validationErrors && impactPreview.validationErrors.length > 0 ? (
              <ul className="mt-1 space-y-0.5 text-[length:var(--tone-text-xs)]">
                {impactPreview.validationErrors.map((msg, idx) => (
                  <li key={idx}>· {msg}</li>
                ))}
              </ul>
            ) : (
              <p className="text-[length:var(--tone-text-xs)]">{copy.validationFailedBody}</p>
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
                  {diff.fieldLabel ?? (diff.objectType ? `${diff.objectType}` : copy.changedField)}
                </span>
                {diff.masked ? (
                  <span className="text-[length:var(--tone-text-xs)] font-medium text-[var(--tone-ink-muted)]">
                    {copy.maskedPrivacy}
                  </span>
                ) : (
                  <span className="inline-flex min-w-0 items-center gap-1.5 text-[length:var(--tone-text-xs)]">
                    <span className="truncate text-[var(--tone-ink-muted)] line-through">
                      {formatDiffValue(diff.before, copy)}
                    </span>
                    <ArrowRight
                      size={12}
                      strokeWidth={TONE_ICON_STROKE}
                      absoluteStrokeWidth
                      className="shrink-0 text-[var(--tone-ink-faint)]"
                    />
                    <span className="truncate font-medium text-[var(--tone-ink)]">
                      {formatDiffValue(diff.after, copy)}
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
                    ? copy.showFewerDiffs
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
            label={copy.techDetails}
            count={diffs.length > 0 ? diffs.length : undefined}
            defaultOpen={false}
            copyValue={safeJsonStringify(l2Payload)}
            locale={locale}
          >
            <div
              style={{ fontFamily: "var(--tone-font-mono)" }}
              className="space-y-1.5 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-secondary)]"
            >
              {(
                [
                  ["actionUri", l2Payload.actionUri],
                  ["approverRoles", l2Payload.approverRoles?.join(", ")],
                  [
                    "durationMicros",
                    typeof l2Payload.durationMicros === "number"
                      ? String(l2Payload.durationMicros)
                      : undefined,
                  ],
                  ["fieldKey", diffs.length > 0 ? diffs.map((d) => d.field).join(", ") : undefined],
                ] as const
              )
                .filter(([, v]) => Boolean(v))
                .map(([k, v]) => (
                  <div key={k}>
                    <span className="text-[var(--tone-ink-muted)]">{k}: </span>
                    <span className="tone-tabular text-[var(--tone-ink)]">{v}</span>
                  </div>
                ))}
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
          <ToneAlert tone="warning" variant="soft" locale={locale} title={copy.peerReviewTitle}>
            <p className="text-[length:var(--tone-text-xs)]">{copy.peerReviewBody}</p>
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
            label={alwaysApproveLabel ?? copy.alwaysSession}
          />
        </div>
      </ToneCollapse>

      <ToneCollapse open={isPending && opcConfirmOpen && isOpcSoleOwnerSelfConfirm} unmountOnExit>
        <div className="pt-3">
          <div className="space-y-3 rounded-[var(--tone-radius-md)] border border-[var(--tone-warning-border)] bg-[var(--tone-warning-soft)] p-3">
            <ToneCheckbox
              checked={selfConfirmAck}
              onCheckedChange={setSelfConfirmAck}
              label={copy.opcAckLabel}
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
                {copy.cancel}
              </ToneButton>
              <ToneButton
                variant={riskLevel === "critical" ? "destructive" : "primary"}
                size="sm"
                disabled={!selfConfirmAck || isSubmitting || isImpactInvalid}
                loading={isSubmitting}
                onClick={handleOpcConfirmSubmit}
              >
                <Check size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                <span>{copy.confirmExec}</span>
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
              aria-label={copy.rejectReasonAria}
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
                (hasSteerFlow ? copy.steerPlaceholder : copy.rejectPlaceholder)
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
                {copy.cancel}
              </ToneButton>
              <ToneButton
                variant="destructive"
                size="sm"
                disabled={!rejectReason.trim() || isSubmitting}
                onClick={submitRejectReason}
              >
                {hasSteerFlow ? copy.sendGuidance : copy.confirmReject}
              </ToneButton>
            </div>
          </div>
          {rejectValidationError && (
            <p
              role="alert"
              className="mt-1.5 text-[length:var(--tone-text-sm)] text-[var(--tone-danger-ink)]"
            >
              {copy.rejectRequiredErr}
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
              placeholder={notePlaceholder ?? copy.notePlaceholder}
              aria-label={notePlaceholder ?? copy.noteAria}
            />
          )}
          <div className="flex flex-wrap items-center justify-between gap-2">
            {isEnterpriseSelfBlocked ? (
              <div className="flex flex-wrap items-center gap-1.5">
                {(
                  [
                    [onRemindApprover, Bell, copy.remindApprover],
                    [onCopyLink, Copy, copy.copyLink],
                    [onCancelApproval, RotateCcw, copy.cancelRequest],
                  ] as const
                ).map(
                  ([handler, Icon, label]) =>
                    handler && (
                      <ToneButton
                        key={label}
                        variant="ghost"
                        size="sm"
                        disabled={isSubmitting}
                        onClick={handler}
                      >
                        <Icon size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                        <span>{label}</span>
                      </ToneButton>
                    ),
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
                <span>{rejectLabel ?? (hasSteerFlow ? copy.holdAndSteer : copy.decline)}</span>
              </ToneButton>
              <ToneButton
                variant={riskLevel === "critical" ? "destructive" : "primary"}
                size="sm"
                loading={isSubmitting}
                disabled={isApproveDisabled}
                onClick={handlePrimaryApproveClick}
              >
                <Check size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                <span>{approveLabel ?? copy.approve}</span>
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
