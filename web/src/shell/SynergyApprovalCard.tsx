import { useState } from "react";
import { AlertTriangle, Check, ShieldAlert, ShieldCheck, X } from "lucide-react";

import {
  TONE_STYLES,
  asRecordList,
  asStringList,
  asText,
  humanizeToneBlockError,
} from "@/shell/tone-blocks-shared";
import type { ToneIRNode } from "@/shell/tone-ir";

export type SynergyApprovalStatus = "pending" | "approved" | "rejected" | "expired" | "cancelled";
export type SynergyApprovalRiskLevel = "low" | "medium" | "high" | "critical";
export type SynergyApprovalDecision = "approve" | "reject";

export interface SynergyApprovalParameter {
  readonly label: string;
  readonly value: string;
}

export interface SynergyApprovalCardData {
  readonly approvalId: string;
  readonly title: string;
  readonly description: string;
  readonly riskLevel: SynergyApprovalRiskLevel;
  readonly status: SynergyApprovalStatus;
  readonly requestedBy: string;
  readonly toolName: string;
  readonly scope: ReadonlyArray<string>;
  readonly parameters: ReadonlyArray<SynergyApprovalParameter>;
  readonly kbCitations: ReadonlyArray<string>;
  readonly decidedBy?: string;
  readonly decisionNote?: string;
  readonly expiresAt?: string;
  readonly allowNote: boolean;
  readonly antiSelfApproval: boolean;
}

export interface SynergyApprovalCardProps {
  readonly node?: ToneIRNode;
  readonly data?: SynergyApprovalCardData;
  readonly currentUserId?: string;
  readonly zhLocale?: boolean;
  readonly requireReasonOnReject?: boolean;
  readonly onDecide?: (
    decision: SynergyApprovalDecision,
    payload: { readonly approvalId: string; readonly note: string },
  ) => void | Promise<void>;
}

const VALID_STATUSES: ReadonlySet<string> = new Set([
  "pending",
  "approved",
  "rejected",
  "expired",
  "cancelled",
]);

const VALID_RISKS: ReadonlySet<string> = new Set(["low", "medium", "high", "critical"]);

export function normalizeApprovalStatus(raw: unknown): SynergyApprovalStatus {
  const s = asText(raw).trim().toLowerCase();
  return VALID_STATUSES.has(s) ? (s as SynergyApprovalStatus) : "pending";
}

export function normalizeApprovalRiskLevel(raw: unknown): SynergyApprovalRiskLevel {
  const s = asText(raw).trim().toLowerCase();
  return VALID_RISKS.has(s) ? (s as SynergyApprovalRiskLevel) : "high";
}

export function isSelfApprovalBlocked(
  currentUserId: string | undefined,
  requestedBy: string | undefined,
  antiSelfApproval: boolean,
): boolean {
  if (!antiSelfApproval) return false;
  const cur = (currentUserId ?? "").trim().toLowerCase();
  const req = (requestedBy ?? "").trim().toLowerCase();
  return cur.length > 0 && req.length > 0 && cur === req;
}

const APPROVAL_COPY = {
  zh: {
    rejectReasonRequired: "拒绝审批时请填写原因说明。",
    status: {
      approved: "已批准",
      rejected: "已拒绝",
      expired: "已过期",
      cancelled: "已取消",
      pending: "待审批",
    },
    tool: "工具：",
    requestedBy: "发起人：",
    expires: "有效期至：",
    citations: "依据：",
    antiSelfApproval: "反自批保护：审批发起人不能审批自己的请求，请由其他有权限的成员处理。",
    notePlaceholder: "填写审批说明或拒绝原因（可选）",
    approving: "提交中...",
    approve: "批准执行",
    rejecting: "提交中...",
    reject: "拒绝",
  },
  en: {
    rejectReasonRequired: "Please provide a reason when rejecting.",
    status: {
      approved: "Approved",
      rejected: "Rejected",
      expired: "Expired",
      cancelled: "Cancelled",
      pending: "Pending",
    },
    tool: "Tool: ",
    requestedBy: "Requested by: ",
    expires: "Expires: ",
    citations: "Citations:",
    antiSelfApproval:
      "Anti-self-approval guard: the requester cannot approve or reject their own request. Another authorized reviewer must decide.",
    notePlaceholder: "Add approval note or rejection reason (optional)",
    approving: "Approving...",
    approve: "Approve",
    rejecting: "Rejecting...",
    reject: "Reject",
  },
} as const;

export function validateDecisionReason(
  decision: SynergyApprovalDecision,
  note: string,
  requireReasonOnReject: boolean,
  zhLocale: boolean,
): string | null {
  if (decision === "reject" && requireReasonOnReject && note.trim().length === 0) {
    return APPROVAL_COPY[zhLocale ? "zh" : "en"].rejectReasonRequired;
  }
  return null;
}

export function parseSynergyApprovalCardNode(node: ToneIRNode): SynergyApprovalCardData {
  const props = node.props ?? {};
  const approvalId = asText(props.approval_id ?? props.approvalId ?? node.id) || "approval-pending";
  const title = asText(node.title ?? node.label ?? props.title) || "Approval Required";
  const description = asText(node.description ?? props.description);
  const riskLevel = normalizeApprovalRiskLevel(
    node.riskLevel ?? props.risk_level ?? props.riskLevel,
  );
  const status = normalizeApprovalStatus(props.status);
  const requestedBy = asText(props.requested_by ?? props.requestedBy);
  const toolName = asText(props.tool_name ?? props.toolName);
  const decidedBy = asText(props.decided_by ?? props.decidedBy) || undefined;
  const decisionNote = asText(props.decision_note ?? props.decisionNote) || undefined;
  const expiresAt = asText(props.expires_at ?? props.expiresAt) || undefined;
  const scope = asStringList(node.scope ?? props.scope);
  const kbCitations = asStringList(props.kb_citations ?? props.kbCitations);

  const rawParams = asRecordList(node.parameters ?? props.parameters);
  const parameters: SynergyApprovalParameter[] = rawParams
    .map((entry) => ({
      label: asText(entry.label ?? entry.key),
      value: asText(entry.value),
    }))
    .filter((entry) => entry.label.length > 0 || entry.value.length > 0);

  const allowNote = props.allow_note !== false && props.allowNote !== false;
  const antiSelfApproval = props.anti_self_approval !== false && props.antiSelfApproval !== false;

  return {
    approvalId,
    title,
    description,
    riskLevel,
    status,
    requestedBy,
    toolName,
    scope,
    parameters,
    kbCitations,
    decidedBy,
    decisionNote,
    expiresAt,
    allowNote,
    antiSelfApproval,
  };
}

function riskBadgeClass(riskLevel: SynergyApprovalRiskLevel): string {
  switch (riskLevel) {
    case "critical":
    case "high":
      return "border-[var(--tone-danger-border)] bg-[var(--tone-danger-soft)] text-[var(--tone-danger-ink)]";
    case "medium":
      return "border-[var(--tone-warning-border)] bg-[var(--tone-warning-soft)] text-[var(--tone-warning-ink)]";
    default:
      return "border-[var(--tone-border)] bg-[var(--tone-bg-surface)] text-[var(--tone-ink-secondary)]";
  }
}

function statusBadgeClass(status: SynergyApprovalStatus): string {
  switch (status) {
    case "approved":
      return "border-[var(--tone-success-border)] bg-[var(--tone-success-soft)] text-[var(--tone-success-ink)]";
    case "rejected":
      return "border-[var(--tone-danger-border)] bg-[var(--tone-danger-soft)] text-[var(--tone-danger-ink)]";
    case "expired":
    case "cancelled":
      return "border-[var(--tone-border)] bg-[var(--tone-bg-surface)] text-[var(--tone-ink-muted)]";
    default:
      return "border-[var(--tone-warning-border)] bg-[var(--tone-warning-soft)] text-[var(--tone-warning-ink)]";
  }
}

function statusLabel(status: SynergyApprovalStatus, zhLocale: boolean): string {
  return APPROVAL_COPY[zhLocale ? "zh" : "en"].status[status];
}

export function SynergyApprovalCard({
  node,
  data,
  currentUserId,
  zhLocale = false,
  requireReasonOnReject = false,
  onDecide,
}: SynergyApprovalCardProps) {
  const copy = APPROVAL_COPY[zhLocale ? "zh" : "en"];
  const card = data ?? (node ? parseSynergyApprovalCardNode(node) : null);
  const [note, setNote] = useState("");
  const [submitting, setSubmitting] = useState<SynergyApprovalDecision | null>(null);
  const [localStatus, setLocalStatus] = useState<SynergyApprovalStatus | null>(null);
  const [errorMessage, setErrorMessage] = useState<string | null>(null);

  if (!card) return null;

  const effectiveStatus = localStatus ?? card.status;
  const isPending = effectiveStatus === "pending";
  const selfApprovalBlocked =
    isPending && isSelfApprovalBlocked(currentUserId, card.requestedBy, card.antiSelfApproval);
  const canSubmit = isPending && !selfApprovalBlocked && submitting === null;

  const handleDecision = async (decision: SynergyApprovalDecision) => {
    if (!canSubmit) return;
    const validationErr = validateDecisionReason(decision, note, requireReasonOnReject, zhLocale);
    if (validationErr) {
      setErrorMessage(validationErr);
      return;
    }
    setSubmitting(decision);
    setErrorMessage(null);
    try {
      await onDecide?.(decision, {
        approvalId: card.approvalId,
        note: note.trim(),
      });
      setLocalStatus(decision === "approve" ? "approved" : "rejected");
    } catch (err) {
      setErrorMessage(humanizeToneBlockError(err, zhLocale));
    } finally {
      setSubmitting(null);
    }
  };

  return (
    <section
      data-slot="synergy-approval-card"
      data-approval-id={card.approvalId}
      data-status={effectiveStatus}
      data-risk-level={card.riskLevel}
      data-anti-self-approval={selfApprovalBlocked ? "true" : "false"}
      className="space-y-3 rounded-[var(--tone-radius-md)] border border-[var(--tone-border)] bg-[var(--tone-bg-elevated)] p-4"
    >
      <div className={TONE_STYLES.rowHeader}>
        <div className="flex min-w-0 items-center gap-2">
          <ShieldAlert
            className="h-4 w-4 shrink-0 text-[var(--tone-warning-ink)]"
            aria-hidden="true"
          />
          <h4 className="truncate text-sm font-medium text-[var(--tone-ink)]">{card.title}</h4>
        </div>
        <div className="flex flex-wrap items-center gap-1.5">
          <span
            className={`rounded-[var(--tone-radius-sm)] border px-2 py-0.5 text-xs font-medium uppercase ${riskBadgeClass(card.riskLevel)}`}
          >
            {card.riskLevel}
          </span>
          <span
            className={`rounded-[var(--tone-radius-sm)] border px-2 py-0.5 text-xs font-medium ${statusBadgeClass(effectiveStatus)}`}
          >
            {statusLabel(effectiveStatus, zhLocale)}
          </span>
        </div>
      </div>

      {card.description ? (
        <p className="text-xs leading-relaxed text-[var(--tone-ink-secondary)]">
          {card.description}
        </p>
      ) : null}

      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-[var(--tone-ink-muted)]">
        {card.toolName ? (
          <span>
            {copy.tool}
            <code className="font-mono text-[var(--tone-ink-secondary)]">{card.toolName}</code>
          </span>
        ) : null}
        {card.requestedBy ? (
          <span>
            {copy.requestedBy}
            <span className="text-[var(--tone-ink-secondary)]">{card.requestedBy}</span>
          </span>
        ) : null}
        {card.expiresAt ? (
          <span>
            {copy.expires}
            <span className="text-[var(--tone-ink-secondary)]">{card.expiresAt}</span>
          </span>
        ) : null}
      </div>

      {card.scope.length > 0 ? (
        <div className={TONE_STYLES.chipRow}>
          {card.scope.map((entry) => (
            <span key={entry} className={TONE_STYLES.surfacePill}>
              {entry}
            </span>
          ))}
        </div>
      ) : null}

      {card.parameters.length > 0 ? (
        <dl className="grid grid-cols-1 gap-1.5 rounded-[var(--tone-radius-sm)] border border-[var(--tone-border)] bg-[var(--tone-bg-surface)] p-2.5 text-xs sm:grid-cols-2">
          {card.parameters.map((param) => (
            <div key={param.label} className="min-w-0">
              <dt className="text-xs text-[var(--tone-ink-muted)]">{param.label}</dt>
              <dd className="truncate font-mono text-[var(--tone-ink)]">{param.value}</dd>
            </div>
          ))}
        </dl>
      ) : null}

      {card.kbCitations.length > 0 ? (
        <div className="flex flex-wrap items-center gap-1.5 text-xs text-[var(--tone-ink-muted)]">
          <span>{copy.citations}</span>
          {card.kbCitations.map((uri) => (
            <code
              key={uri}
              className="rounded-[var(--tone-radius-sm)] bg-[var(--tone-bg-surface)] px-1.5 py-0.5 font-mono text-xs text-[var(--tone-ink-secondary)]"
            >
              {uri}
            </code>
          ))}
        </div>
      ) : null}

      {selfApprovalBlocked ? (
        <div
          role="status"
          data-slot="anti-self-approval-banner"
          className="flex items-start gap-2 rounded-[var(--tone-radius-sm)] border border-[var(--tone-warning-border)] bg-[var(--tone-warning-soft)] px-3 py-2 text-xs text-[var(--tone-warning-ink)]"
        >
          <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden="true" />
          <span>{copy.antiSelfApproval}</span>
        </div>
      ) : null}

      {isPending ? (
        <div className="space-y-2">
          {card.allowNote ? (
            <textarea
              rows={2}
              value={note}
              disabled={!canSubmit}
              onChange={(e) => {
                setNote(e.target.value);
                if (errorMessage) setErrorMessage(null);
              }}
              placeholder={copy.notePlaceholder}
              className={TONE_STYLES.input}
            />
          ) : null}

          {errorMessage ? (
            <p role="alert" className="text-xs text-[var(--tone-danger-ink)]">
              {errorMessage}
            </p>
          ) : null}

          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              disabled={!canSubmit}
              onClick={() => void handleDecision("approve")}
              className={TONE_STYLES.primaryButton}
            >
              <Check className="h-3.5 w-3.5" aria-hidden="true" />
              {submitting === "approve" ? copy.approving : copy.approve}
            </button>
            <button
              type="button"
              disabled={!canSubmit}
              onClick={() => void handleDecision("reject")}
              className={TONE_STYLES.dangerButton}
            >
              <X className="h-3.5 w-3.5" aria-hidden="true" />
              {submitting === "reject" ? copy.rejecting : copy.reject}
            </button>
          </div>
        </div>
      ) : (
        <div className="flex items-center gap-2 rounded-[var(--tone-radius-sm)] border border-[var(--tone-border)] bg-[var(--tone-bg-surface)] px-3 py-2 text-xs text-[var(--tone-ink-secondary)]">
          <ShieldCheck
            className="h-3.5 w-3.5 shrink-0 text-[var(--tone-ink-muted)]"
            aria-hidden="true"
          />
          <span>
            {statusLabel(effectiveStatus, zhLocale)}
            {card.decidedBy ? ` · ${card.decidedBy}` : ""}
            {card.decisionNote ? ` — ${card.decisionNote}` : ""}
          </span>
        </div>
      )}
    </section>
  );
}
