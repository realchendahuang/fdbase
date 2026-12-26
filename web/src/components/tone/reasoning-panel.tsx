"use client";

/* @tone-ui-primitive */

import { useSharedTickClock, type SharedTickClock } from "@/components/tone/shared-tick-clock";
import { TONE_ICON_STROKE } from "@/components/ui/icons";
import { ToneCollapse } from "@/components/ui/presence";
import { ToneSpinner } from "@/components/ui/spinner";
import { toneCn } from "@/lib/tone-cn";
import { isToneZhLocale, type ToneLocale } from "@/lib/tone-format";
import { resolveToneTransition, TONE_SPRING_SNAPPY } from "@/lib/tone-motion";
import { useToneLocale, useToneMotionMode } from "@/lib/tone-runtime";
import { ChevronDown, Sparkles } from "lucide-react";
import { m as motion } from "motion/react";
import * as React from "react";

export interface ToneReasoningPanelProps {
  /** Reasoning chain text or structured paragraphs */
  children?: React.ReactNode;
  /** Alternative plain-text reasoning string (rendered with preserved line breaks) */
  content?: string;
  /** Optional structured reasoning steps (rendered with `01.` tabular indices) */
  steps?: ReadonlyArray<string>;
  /** Reasoning lifecycle status */
  status?: "thinking" | "done";
  /** Explicit duration in seconds (e.g., `4.2`); when omitted while `thinking`, ticks automatically via SharedTickClock */
  durationSec?: number;
  /** Custom trigger label override */
  label?: string;
  /** Uncontrolled initial open state (defaults to `true` while thinking, `false` once done) */
  defaultOpen?: boolean;
  /** Controlled open state */
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
  /** Automatically collapse the panel once `status` transitions from `"thinking"` to `"done"` (default `true`) */
  autoCollapseOnDone?: boolean;
  locale?: ToneLocale;
  /** Optional SharedTickClock instance override for deterministic testing. */
  tickClock?: SharedTickClock;
  className?: string;
}

function ToneReasoningElapsedLabel({
  status,
  durationSec,
  label,
  isZh,
  tickClock,
}: {
  status: "thinking" | "done";
  durationSec?: number;
  label?: string;
  isZh: boolean;
  tickClock?: SharedTickClock;
}) {
  const activeTicking = status === "thinking" && durationSec === undefined;
  const [startedAt, setStartedAt] = React.useState<number | null>(null);
  const [frozenSec, setFrozenSec] = React.useState<number>(0);

  const nowMs = useSharedTickClock(activeTicking, tickClock);

  if (activeTicking && startedAt === null) {
    setStartedAt(nowMs);
  } else if (!activeTicking && startedAt !== null) {
    setFrozenSec(Math.max(0, (nowMs - startedAt) / 1000));
    setStartedAt(null);
  }

  const liveSec =
    activeTicking && startedAt !== null ? Math.max(0, (nowMs - startedAt) / 1000) : frozenSec;

  const displaySec = durationSec !== undefined ? durationSec : liveSec;
  const formattedSec =
    displaySec >= 10 ? `${Math.round(displaySec)}s` : `${displaySec.toFixed(1)}s`;

  const resolvedLabel =
    label ??
    (status === "thinking"
      ? isZh
        ? `深度推理中 · ${formattedSec}`
        : `Thinking · ${formattedSec}`
      : isZh
        ? `已思考 ${formattedSec}`
        : `Thought for ${formattedSec}`);

  return (
    <span
      style={{ fontSize: "var(--tone-text-caption)" }}
      className={toneCn(
        "tone-tabular font-medium",
        status === "thinking"
          ? "tone-shimmer-text text-[var(--tone-ink-secondary)]"
          : "text-[var(--tone-ink-muted)]",
      )}
    >
      {resolvedLabel}
    </span>
  );
}

/**
 * Collapsible AI chain-of-thought reasoning panel with global SharedTickClock timer
 * (zero per-card `setInterval`), offscreen visibility pausing, and automatic settle-collapse.
 */
export function ToneReasoningPanel({
  children,
  content,
  steps,
  status = "done",
  durationSec,
  label,
  defaultOpen,
  open: controlledOpen,
  onOpenChange,
  autoCollapseOnDone = true,
  locale: localeProp,
  tickClock,
  className = "",
}: ToneReasoningPanelProps) {
  const activeLocale = useToneLocale(localeProp);
  const isZh = isToneZhLocale(activeLocale);
  const motionMode = useToneMotionMode();

  const [internalOpen, setInternalOpen] = React.useState<boolean>(
    defaultOpen ?? status === "thinking",
  );
  const isOpen = controlledOpen ?? internalOpen;
  const prevStatusRef = React.useRef(status);

  const setOpen = React.useCallback(
    (next: boolean) => {
      if (controlledOpen === undefined) setInternalOpen(next);
      onOpenChange?.(next);
    },
    [controlledOpen, onOpenChange],
  );

  React.useEffect(() => {
    if (autoCollapseOnDone && prevStatusRef.current === "thinking" && status === "done") {
      setOpen(false);
    }
    prevStatusRef.current = status;
  }, [status, autoCollapseOnDone, setOpen]);

  const hasSteps = Boolean(steps && steps.length > 0);
  const body = children ?? content;

  return (
    <div
      data-slot="tone-reasoning-panel"
      data-status={status}
      className={toneCn(
        "rounded-[var(--tone-radius-lg)] border border-[var(--tone-border-subtle)] bg-[var(--tone-bg-subtle)]",
        className,
      )}
    >
      <button
        type="button"
        data-slot="reasoning-trigger"
        aria-expanded={isOpen}
        onClick={() => setOpen(!isOpen)}
        className="tone-focus tone-touch-target flex w-full cursor-pointer items-center justify-between gap-2 rounded-[var(--tone-radius-lg)] px-3 py-2 text-left transition-colors duration-[var(--tone-dur-micro)] hover:bg-[var(--tone-bg-hover)]"
      >
        <span className="flex min-w-0 items-center gap-2">
          {status === "thinking" ? (
            <ToneSpinner size="xs" className="shrink-0 text-[var(--tone-ink-muted)]" />
          ) : (
            <Sparkles
              size={13}
              strokeWidth={TONE_ICON_STROKE}
              absoluteStrokeWidth
              className="shrink-0 text-[var(--tone-ink-muted)]"
            />
          )}
          <ToneReasoningElapsedLabel
            status={status}
            durationSec={durationSec}
            label={label}
            isZh={isZh}
            tickClock={tickClock}
          />
        </span>
        <motion.span
          animate={{ rotate: isOpen ? 180 : 0 }}
          transition={resolveToneTransition(TONE_SPRING_SNAPPY, motionMode)}
          className="shrink-0 text-[var(--tone-ink-faint)]"
        >
          <ChevronDown size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
        </motion.span>
      </button>

      <ToneCollapse open={isOpen && Boolean(body || hasSteps)} unmountOnExit>
        <div
          data-slot="reasoning-body"
          style={{
            fontSize: "var(--tone-text-caption)",
            lineHeight: "var(--tone-leading-normal)",
          }}
          className="space-y-2 border-t border-[var(--tone-border-subtle)] px-3.5 py-2.5 whitespace-pre-wrap text-[var(--tone-ink-muted)]"
        >
          {body}
          {hasSteps && steps && (
            <ol className="m-0 list-none space-y-1 p-0">
              {steps.map((step, idx) => (
                <li key={`${idx}-${step}`} className="flex items-baseline gap-2">
                  <span
                    style={{ fontFamily: "var(--tone-font-mono)" }}
                    className="tone-tabular shrink-0 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-faint)]"
                  >
                    {String(idx + 1).padStart(2, "0")}.
                  </span>
                  <span>{step}</span>
                </li>
              ))}
            </ol>
          )}
        </div>
      </ToneCollapse>
    </div>
  );
}
