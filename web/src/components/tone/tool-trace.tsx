"use client";

/* @tone-ui-primitive */

import {
  ToneActivityRail,
  type ActivityBreakoutKind,
  type ActivityPhase,
  type ActivityRailItem,
} from "@/components/tone/activity-rail";
import { SUBROW_CULL_THRESHOLD } from "@/components/tone/subrow-viewport-culler";
import { buildToolPartKey } from "@/components/ui/thread-state-ledger";
import {
  ToneToolTrace as BaseToneToolTrace,
  type ToneToolTraceStep as BaseToneToolTraceStep,
} from "@/components/ui/tool-trace";
import type { ToneLocale } from "@/lib/tone-format";
import * as React from "react";

export interface ToneToolTraceStep extends BaseToneToolTraceStep {
  /** Optional run ID for 4-tuple composite keying preventing `call_0` collisions. */
  runId?: string;
  /** Optional message ID for 4-tuple composite keying. */
  messageId?: string;
  /** Optional part index within the message. */
  partIndex?: number;
  /** Optional provider tool call ID. */
  toolCallId?: string;
  /** Optional parent tool call ID when invoked inside a subagent Task. */
  parentToolCallId?: string;
  /** Optional semantic Activity Rail phase override. */
  phase?: ActivityPhase;
  /** Optional high-decision breakout card kind (never buried in folds). */
  breakoutKind?: ActivityBreakoutKind;
  /** Marks a mid-turn compaction boundary. */
  compactionBoundary?: boolean;
  /** Marks a crash/restart recovery chip. */
  isRecoveryInjected?: boolean;
  /** Optional custom breakout card renderer. */
  renderBreakout?: () => React.ReactNode;
}

export interface ToneToolTraceProps {
  steps: ReadonlyArray<ToneToolTraceStep>;
  title?: string;
  defaultOpen?: boolean;
  /** Enables semantic Activity Rail + 6 breakout cards + 60fps SubRowViewportCuller (auto-enabled when steps > 40). */
  useActivityRail?: boolean;
  turnId?: string;
  streaming?: boolean;
  disableCulling?: boolean;
  atEndFreshOpen?: boolean;
  scrollContainerRef?: React.RefObject<HTMLElement | null>;
  locale?: ToneLocale;
  className?: string;
}

/**
 * Enhanced Tone Tool Trace primitive (ADR-0017 PR-08):
 * - Automatically promotes long tool streams (>40 steps) or `useActivityRail` traces
 *   to `ToneActivityRail` with 5-phase folding, 6 breakout cards, 150ms Snap collapse,
 *   4-tuple composite keys (`buildToolPartKey`), and `SubRowViewportCuller`.
 * - Preserves compact `BaseToneToolTrace` rendering for short legacy traces while
 *   still normalizing composite keys to prevent DeepSeek `call_0` collisions.
 */
export function ToneToolTrace({
  steps,
  title,
  defaultOpen = true,
  useActivityRail,
  turnId,
  streaming = false,
  disableCulling = false,
  atEndFreshOpen = false,
  scrollContainerRef,
  locale,
  className = "",
}: ToneToolTraceProps) {
  const shouldUseRail =
    useActivityRail ??
    (steps.length > SUBROW_CULL_THRESHOLD ||
      steps.some(
        (s) =>
          s.breakoutKind !== undefined ||
          s.isRecoveryInjected === true ||
          s.parentToolCallId !== undefined ||
          s.compactionBoundary === true,
      ));

  const railItems = React.useMemo<ActivityRailItem[]>(() => {
    if (!shouldUseRail) return [];
    return steps.map((step, idx) => ({
      id: step.id,
      runId: step.runId,
      messageId: step.messageId,
      partIndex: step.partIndex ?? idx,
      toolCallId: step.toolCallId ?? step.id,
      parentToolCallId: step.parentToolCallId,
      toolName: step.tool,
      label: step.label,
      status: step.status,
      phase: step.phase,
      breakoutKind: step.breakoutKind,
      compactionBoundary: step.compactionBoundary,
      isRecoveryInjected: step.isRecoveryInjected,
      output: typeof step.output === "string" ? step.output : undefined,
      durationMs: step.durationMs,
      renderBreakout: step.renderBreakout,
    }));
  }, [shouldUseRail, steps]);

  const normalizedLegacySteps = React.useMemo<BaseToneToolTraceStep[]>(() => {
    if (shouldUseRail) return [];
    return steps.map((step, idx) => ({
      ...step,
      id: buildToolPartKey({
        runId: step.runId,
        messageId: step.messageId,
        partIndex: step.partIndex ?? idx,
        toolCallId: step.toolCallId ?? step.id,
      }),
    }));
  }, [shouldUseRail, steps]);

  if (shouldUseRail) {
    return (
      <ToneActivityRail
        items={railItems}
        turnId={turnId}
        streaming={streaming}
        defaultFolded={!defaultOpen}
        disableCulling={disableCulling}
        atEndFreshOpen={atEndFreshOpen}
        scrollContainerRef={scrollContainerRef}
        locale={locale}
        className={className}
      />
    );
  }

  return (
    <BaseToneToolTrace
      steps={normalizedLegacySteps}
      title={title}
      defaultOpen={defaultOpen}
      locale={locale}
      className={className}
    />
  );
}
