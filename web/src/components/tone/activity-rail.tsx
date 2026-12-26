"use client";

/* @tone-ui-primitive */

import {
  SUBROW_CULL_MARGIN_PX,
  SUBROW_CULL_THRESHOLD,
  useSubRowViewportCuller,
  type SubRowHeightLRU,
} from "@/components/tone/subrow-viewport-culler";
import { ToneBadge } from "@/components/ui/badge";
import { TONE_ICON_STROKE } from "@/components/ui/icons";
import { ToneSpinner } from "@/components/ui/spinner";
import { buildToolPartKey } from "@/components/ui/thread-state-ledger";
import { toneCn } from "@/lib/tone-cn";
import { isToneZhLocale, type ToneLocale } from "@/lib/tone-format";
import { useIsomorphicLayoutEffect, useToneLocale } from "@/lib/tone-runtime";
import { TURN_SNAP_FOLD_MS } from "@/lib/tone-ux-timings";
import {
  AlertTriangle,
  Bot,
  Check,
  ChevronDown,
  FileDiff,
  FileText,
  HelpCircle,
  ListChecks,
  RotateCcw,
  Search,
  Sparkles,
  Terminal,
  Wrench,
  XCircle,
} from "lucide-react";
import * as React from "react";

/** Hard byte ceiling for bash/command output tail retention (64 KiB). */
export const ACTIVITY_OUTPUT_TAIL_MAX_BYTES = 64 * 1024;

export type ActivityPhase = "thinking" | "exploring" | "making" | "running" | "generic";

export type ActivityBreakoutKind =
  | "approval"
  | "clarification"
  | "subagent"
  | "artifact"
  | "inline_review"
  | "plan"
  | "recovery";

export type ActivityItemStatus =
  | "pending"
  | "running"
  | "awaiting_approval"
  | "done"
  | "error"
  | "cancelled";

export interface ActivityRailItem {
  id: string;
  runId?: string;
  messageId?: string;
  partIndex?: number;
  toolCallId?: string;
  parentToolCallId?: string;
  toolName: string;
  label?: string;
  status: ActivityItemStatus;
  phase?: ActivityPhase;
  breakoutKind?: ActivityBreakoutKind;
  /** Marks a mid-turn compaction boundary forcing a new phase group segment. */
  compactionBoundary?: boolean;
  /** Crash/restart recovery marker — merged into a compact recovery chip, never a user bubble. */
  isRecoveryInjected?: boolean;
  metadata?: {
    isRecoveryInjected?: boolean;
    [key: string]: unknown;
  };
  output?: string;
  durationMs?: number;
  summary?: string;
  /** Optional custom renderer for breakout cards (Approval, Clarification, Artifact, etc.). */
  renderBreakout?: () => React.ReactNode;
}

export interface ActivityPhaseGroupEntry {
  kind: "phase-group";
  id: string;
  phase: ActivityPhase;
  items: ActivityRailItem[];
  pinned: boolean;
  running: boolean;
}

export interface ActivityBreakoutEntry {
  kind: "breakout";
  id: string;
  breakoutKind: ActivityBreakoutKind;
  item: ActivityRailItem;
  childItems: ActivityRailItem[];
  mergedCount: number;
}

export type ActivityRailEntry = ActivityPhaseGroupEntry | ActivityBreakoutEntry;

const EXPLORING_PATTERNS =
  /(read|view|list|find|search|grep|glob|inspect|fetch|get_|lookup|browse|query|ls|cat)/i;
const MAKING_PATTERNS =
  /(write|edit|replace|patch|create|update|delete|remove|format|rename|move|save|insert)/i;
const RUNNING_PATTERNS =
  /(bash|shell|exec|run|terminal|cmd|command|test|build|lint|compile|sql|migrate)/i;
const THINKING_PATTERNS = /(think|reason|reflect|analyze|ponder)/i;

/** Classifies a tool invocation into one of the 5 semantic Activity Rail phases. */
export function classifyActivityPhase(
  toolName: string,
  explicitPhase?: ActivityPhase,
): ActivityPhase {
  if (explicitPhase) return explicitPhase;
  if (THINKING_PATTERNS.test(toolName)) return "thinking";
  if (RUNNING_PATTERNS.test(toolName)) return "running";
  if (MAKING_PATTERNS.test(toolName)) return "making";
  if (EXPLORING_PATTERNS.test(toolName)) return "exploring";
  return "generic";
}

/**
 * Determines whether an item must break out as a standalone high-decision card
 * (Approval / Clarification / Subagent / Artifact / InlineReview / Plan / Recovery Chip)
 * and NEVER be buried inside a collapsed phase group.
 */
export function resolveActivityBreakoutKind(item: ActivityRailItem): ActivityBreakoutKind | null {
  if (item.isRecoveryInjected || item.metadata?.isRecoveryInjected === true) {
    return "recovery";
  }
  if (item.breakoutKind) return item.breakoutKind;
  if (item.status === "awaiting_approval") return "approval";

  const norm = item.toolName.toLowerCase();
  if (norm.includes("approval") || norm.includes("confirm_action")) return "approval";
  if (norm.includes("clarif") || norm === "ask_user" || norm === "ask_question") {
    return "clarification";
  }
  if (norm === "task" || norm.includes("subagent") || norm === "spawn_agent") {
    return "subagent";
  }
  if (norm.includes("artifact") || norm.includes("tone_ir") || norm === "show_file") {
    return "artifact";
  }
  if (norm.includes("inline_review") || norm.includes("review_diff")) {
    return "inline_review";
  }
  if (norm === "plan" || norm.includes("agent_plan") || norm.includes("update_plan")) {
    return "plan";
  }
  return null;
}

/**
 * Tail-clamps command/tool output to `64 KiB` UTF-8 bytes so giant stdout dumps
 * never blow up DOM layout or memory while keeping the latest tail lines intact.
 */
export function truncateOutputTail64KiB(
  output: string,
  maxBytes = ACTIVITY_OUTPUT_TAIL_MAX_BYTES,
): { text: string; truncated: boolean; droppedBytes: number } {
  if (!output) return { text: "", truncated: false, droppedBytes: 0 };
  const encoder = typeof TextEncoder !== "undefined" ? new TextEncoder() : null;
  if (!encoder) {
    if (output.length <= maxBytes) {
      return { text: output, truncated: false, droppedBytes: 0 };
    }
    const dropped = output.length - maxBytes;
    return {
      text: `… [已截断前 ${dropped} 字节]\n${output.slice(-maxBytes)}`,
      truncated: true,
      droppedBytes: dropped,
    };
  }

  const encoded = encoder.encode(output);
  if (encoded.byteLength <= maxBytes) {
    return { text: output, truncated: false, droppedBytes: 0 };
  }

  const droppedBytes = encoded.byteLength - maxBytes;
  const tailSlice = encoded.slice(encoded.byteLength - maxBytes);
  const decoder = new TextDecoder("utf-8", { fatal: false });
  const tailText = decoder.decode(tailSlice).replace(/^\uFFFD+/, "");
  return {
    text: `… [已截断前 ${droppedBytes} 字节]\n${tailText}`,
    truncated: true,
    droppedBytes,
  };
}

/**
 * Formats a human-friendly S0 phase summary without engineering jargon.
 */
export function formatActivityPhaseSummary(
  phase: ActivityPhase,
  count: number,
  running: boolean,
  isZh: boolean,
): string {
  if (isZh) {
    switch (phase) {
      case "thinking":
        return running ? `正在梳理思路（${count} 步）` : `已梳理 ${count} 步思路`;
      case "exploring":
        return running ? `正在查阅 ${count} 项内容` : `已查阅 ${count} 项内容`;
      case "making":
        return running ? `正在调整 ${count} 处内容` : `已完成 ${count} 处修改`;
      case "running":
        return running ? `正在运行 ${count} 项检查` : `已运行 ${count} 项检查`;
      default:
        return running ? `正在处理 ${count} 项操作` : `已完成 ${count} 项操作`;
    }
  }
  switch (phase) {
    case "thinking":
      return running ? `Thinking (${count})` : `Thought through ${count} steps`;
    case "exploring":
      return running ? `Exploring ${count} items` : `Explored ${count} items`;
    case "making":
      return running ? `Updating ${count} items` : `Updated ${count} items`;
    case "running":
      return running ? `Running ${count} checks` : `Ran ${count} checks`;
    default:
      return running ? `Working on ${count} steps` : `Completed ${count} steps`;
  }
}

/** Builds a collision-proof 4-tuple React key for any ActivityRailItem. */
export function getActivityItemCompositeKey(item: ActivityRailItem, fallbackIndex: number): string {
  return buildToolPartKey({
    runId: item.runId,
    messageId: item.messageId,
    partIndex: item.partIndex ?? fallbackIndex,
    toolCallId: item.toolCallId ?? item.id,
  });
}

/**
 * Groups linear tool invocations into semantic phase folds while:
 * 1. Keeping all 6 high-decision card types + Recovery chips broken out at top level
 * 2. Merging consecutive `isRecoveryInjected` items into 1 compact recovery chip
 * 3. Attaching child sub-tools (`parentToolCallId`) to their parent `subagent` card
 * 4. Splitting groups on mid-turn `compactionBoundary` markers
 */
export function groupActivityRailItems(
  items: ReadonlyArray<ActivityRailItem>,
): ActivityRailEntry[] {
  const childrenByParent = new Map<string, ActivityRailItem[]>();
  const topLevel: ActivityRailItem[] = [];

  for (const item of items) {
    if (item.parentToolCallId) {
      const list = childrenByParent.get(item.parentToolCallId) ?? [];
      list.push(item);
      childrenByParent.set(item.parentToolCallId, list);
    } else {
      topLevel.push(item);
    }
  }

  const entries: ActivityRailEntry[] = [];
  let currentGroup: ActivityPhaseGroupEntry | null = null;

  const flushGroup = () => {
    if (currentGroup) {
      entries.push(currentGroup);
      currentGroup = null;
    }
  };

  for (let i = 0; i < topLevel.length; i += 1) {
    const item = topLevel[i]!;
    if (item.compactionBoundary) {
      flushGroup();
    }

    const breakoutKind = resolveActivityBreakoutKind(item);
    if (breakoutKind) {
      flushGroup();

      // Merge consecutive recovery markers into a single compact chip
      if (breakoutKind === "recovery") {
        const prev = entries[entries.length - 1];
        if (prev && prev.kind === "breakout" && prev.breakoutKind === "recovery") {
          prev.mergedCount += 1;
          continue;
        }
      }

      const childKey = item.toolCallId ?? item.id;
      const childItems = childrenByParent.get(childKey) ?? [];
      entries.push({
        kind: "breakout",
        id: getActivityItemCompositeKey(item, i),
        breakoutKind,
        item,
        childItems,
        mergedCount: 1,
      });
      continue;
    }

    const phase = classifyActivityPhase(item.toolName, item.phase);
    const isRunning = item.status === "running" || item.status === "pending";

    if (currentGroup && currentGroup.phase === phase) {
      currentGroup.items.push(item);
      if (isRunning) currentGroup.running = true;
    } else {
      flushGroup();
      currentGroup = {
        kind: "phase-group",
        id: `phase-${phase}-${i}-${getActivityItemCompositeKey(item, i)}`,
        phase,
        items: [item],
        pinned: false,
        running: isRunning,
      };
    }
  }

  flushGroup();
  return entries;
}

export interface UseTurnSnapCollapseOptions {
  turnId: string;
  defaultFolded?: boolean;
  scrollContainerRef?: React.RefObject<HTMLElement | null>;
  anchorRef?: React.RefObject<HTMLElement | null>;
  now?: () => number;
}

export interface UseTurnSnapCollapseReturn {
  folded: boolean;
  isSnapping: boolean;
  snapUntil: number;
  toggleFold: () => void;
  setFolded: (next: boolean) => void;
}

/**
 * 150ms Snap Turn Collapse controller (`TURN_SNAP_FOLD_MS = 150`):
 * - Writes `snapUntil = now() + 150` so child collapsible rows switch with `0ms` transition
 *   during the snap window, preventing multi-card layout avalanche.
 * - Captures anchor `getBoundingClientRect().top` before folding and corrects `scrollTop`
 *   in `useLayoutEffect` so the viewport never jumps.
 */
export function useTurnSnapCollapse(
  options: UseTurnSnapCollapseOptions,
): UseTurnSnapCollapseReturn {
  const {
    defaultFolded = false,
    scrollContainerRef,
    anchorRef,
    now = () => (typeof performance !== "undefined" ? performance.now() : Date.now()),
  } = options;

  const [folded, setFoldedState] = React.useState(defaultFolded);
  const [snapUntil, setSnapUntil] = React.useState(0);
  const [isSnapping, setIsSnapping] = React.useState(false);

  const pendingAnchorTopRef = React.useRef<number | null>(null);
  const snapTimerRef = React.useRef<ReturnType<typeof setTimeout> | null>(null);

  const triggerSnap = React.useCallback(
    (nextFolded: boolean) => {
      if (anchorRef?.current && typeof anchorRef.current.getBoundingClientRect === "function") {
        pendingAnchorTopRef.current = anchorRef.current.getBoundingClientRect().top;
      }
      const until = now() + TURN_SNAP_FOLD_MS;
      setSnapUntil(until);
      setIsSnapping(true);
      setFoldedState(nextFolded);

      if (snapTimerRef.current !== null) {
        clearTimeout(snapTimerRef.current);
      }
      snapTimerRef.current = setTimeout(() => {
        snapTimerRef.current = null;
        setIsSnapping(false);
      }, TURN_SNAP_FOLD_MS);
    },
    [anchorRef, now],
  );

  useIsomorphicLayoutEffect(() => {
    if (pendingAnchorTopRef.current === null) return;
    const prevTop = pendingAnchorTopRef.current;
    pendingAnchorTopRef.current = null;

    const anchor = anchorRef?.current;
    const scroller = scrollContainerRef?.current;
    if (!anchor || !scroller || typeof anchor.getBoundingClientRect !== "function") return;

    const nextTop = anchor.getBoundingClientRect().top;
    const delta = nextTop - prevTop;
    if (Math.abs(delta) > 0.5 && typeof scroller.scrollBy === "function") {
      scroller.scrollBy(0, delta);
    }
  }, [folded, anchorRef, scrollContainerRef]);

  React.useEffect(() => {
    return () => {
      if (snapTimerRef.current !== null) {
        clearTimeout(snapTimerRef.current);
      }
    };
  }, []);

  const toggleFold = React.useCallback(() => {
    triggerSnap(!folded);
  }, [folded, triggerSnap]);

  return {
    folded,
    isSnapping,
    snapUntil,
    toggleFold,
    setFolded: triggerSnap,
  };
}

export interface ToneActivityRailProps {
  items: ReadonlyArray<ActivityRailItem>;
  turnId?: string;
  streaming?: boolean;
  defaultFolded?: boolean;
  disableCulling?: boolean;
  atEndFreshOpen?: boolean;
  cullThreshold?: number;
  scrollContainerRef?: React.RefObject<HTMLElement | null>;
  lru?: SubRowHeightLRU;
  locale?: ToneLocale;
  className?: string;
}

function getPhaseIcon(phase: ActivityPhase): React.ReactNode {
  switch (phase) {
    case "thinking":
      return <Sparkles size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />;
    case "exploring":
      return <Search size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />;
    case "making":
      return <FileDiff size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />;
    case "running":
      return <Terminal size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />;
    default:
      return <Wrench size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />;
  }
}

const ACTIVITY_BREAKOUT_COPY = {
  zh: {
    approval: "待确认",
    clarification: "需要补充",
    subagent: "子任务",
    artifact: "产物",
    inline_review: "差异审阅",
    plan: "执行计划",
    recovery: "已自动恢复",
    expandSteps: "展开过程",
    collapseTurn: "一键收起",
    activityStreaming: (n: number) => `执行过程 · ${n} 步`,
    activityDone: (n: number) => `已完成 ${n} 步操作`,
    recoverySingle: "会话已自动恢复",
    recoveryMerged: (n: number) => `会话已自动恢复（合并 ${n} 次中断）`,
  },
  en: {
    approval: "Approval",
    clarification: "Clarification",
    subagent: "Subagent",
    artifact: "Artifact",
    inline_review: "Review",
    plan: "Plan",
    recovery: "Recovered",
    expandSteps: "Expand steps",
    collapseTurn: "Collapse turn",
    activityStreaming: (n: number) => `Activity · ${n} steps`,
    activityDone: (n: number) => `${n} steps completed`,
    recoverySingle: "Session recovered",
    recoveryMerged: (n: number) => `Session recovered (${n} restarts merged)`,
  },
} as const;

function getBreakoutMeta(
  kind: ActivityBreakoutKind,
  lang: "zh" | "en",
): { icon: React.ReactNode; badge: string; tone: "warning" | "info" | "neutral" | "success" } {
  const copy = ACTIVITY_BREAKOUT_COPY[lang];
  switch (kind) {
    case "approval":
      return {
        icon: <AlertTriangle size={14} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />,
        badge: copy.approval,
        tone: "warning",
      };
    case "clarification":
      return {
        icon: <HelpCircle size={14} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />,
        badge: copy.clarification,
        tone: "info",
      };
    case "subagent":
      return {
        icon: <Bot size={14} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />,
        badge: copy.subagent,
        tone: "info",
      };
    case "artifact":
      return {
        icon: <FileText size={14} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />,
        badge: copy.artifact,
        tone: "success",
      };
    case "inline_review":
      return {
        icon: <FileDiff size={14} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />,
        badge: copy.inline_review,
        tone: "warning",
      };
    case "plan":
      return {
        icon: <ListChecks size={14} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />,
        badge: copy.plan,
        tone: "neutral",
      };
    case "recovery":
      return {
        icon: <RotateCcw size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />,
        badge: copy.recovery,
        tone: "neutral",
      };
  }
}

function ActivityStatusIcon({ status }: { status: ActivityItemStatus }) {
  if (status === "running") {
    return <ToneSpinner size="xs" className="shrink-0 text-[var(--tone-ink-muted)]" />;
  }
  if (status === "done") {
    return (
      <Check
        size={12}
        strokeWidth={TONE_ICON_STROKE}
        absoluteStrokeWidth
        className="shrink-0 text-[var(--tone-success-ink)]"
      />
    );
  }
  if (status === "error") {
    return (
      <XCircle
        size={12}
        strokeWidth={TONE_ICON_STROKE}
        absoluteStrokeWidth
        className="shrink-0 text-[var(--tone-danger-ink)]"
      />
    );
  }
  if (status === "awaiting_approval") {
    return (
      <AlertTriangle
        size={12}
        strokeWidth={TONE_ICON_STROKE}
        absoluteStrokeWidth
        className="shrink-0 text-[var(--tone-warning-ink)]"
      />
    );
  }
  return <span className="h-1.5 w-1.5 shrink-0 rounded-full bg-[var(--tone-ink-faint)]" />;
}

/**
 * Semantic Activity Rail with:
 * - 5-phase human-friendly folding (`thinking`/`exploring`/`making`/`running`/`generic`)
 * - 6 high-decision standalone breakout cards + merged Recovery chip (never buried inside folds)
 * - 150ms Snap one-click turn collapse (`data-snap="true"`) with scroll-anchor preservation
 * - 64 KiB output tail clamping & 4-tuple composite keys
 * - Integrated `SubRowViewportCuller` keeping active DOM `<= 200` for 2,000+ tool invocations
 */
export function ToneActivityRail({
  items,
  turnId = "turn",
  streaming = false,
  defaultFolded = false,
  disableCulling = false,
  atEndFreshOpen = false,
  cullThreshold = SUBROW_CULL_THRESHOLD,
  scrollContainerRef,
  lru,
  locale: localeProp,
  className = "",
}: ToneActivityRailProps) {
  const activeLocale = useToneLocale(localeProp);
  const lang: "zh" | "en" = isToneZhLocale(activeLocale) ? "zh" : "en";
  const copy = ACTIVITY_BREAKOUT_COPY[lang];
  const rootRef = React.useRef<HTMLDivElement | null>(null);

  const entries = React.useMemo(() => groupActivityRailItems(items), [items]);
  const [expandedGroups, setExpandedGroups] = React.useState<ReadonlySet<string>>(() => new Set());
  const [foldedTurns, setFoldedTurns] = React.useState<ReadonlySet<string>>(() =>
    defaultFolded ? new Set([turnId]) : new Set(),
  );

  const snap = useTurnSnapCollapse({
    turnId,
    defaultFolded,
    scrollContainerRef,
    anchorRef: rootRef,
  });

  const handleTurnSnapToggle = React.useCallback(() => {
    const nextFolded = !snap.folded;
    snap.toggleFold();
    setFoldedTurns((prev) => {
      const next = new Set(prev);
      if (nextFolded) next.add(turnId);
      else next.delete(turnId);
      return next;
    });
  }, [snap, turnId]);

  const isTurnFolded = snap.folded || foldedTurns.has(turnId);

  const toggleGroup = (id: string) => {
    setExpandedGroups((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  // Flatten phase-group items for sub-row viewport culling when a single message has >40 steps.
  const allCullableItems = React.useMemo(
    () =>
      items.map((item, idx) => ({
        key: getActivityItemCompositeKey(item, idx),
        estimatedHeight: 48,
      })),
    [items],
  );

  const culler = useSubRowViewportCuller({
    items: allCullableItems,
    scrollContainerRef,
    disableCulling,
    atEndFreshOpen,
    marginPx: SUBROW_CULL_MARGIN_PX,
    threshold: cullThreshold,
    tailKeepCount: 24,
    lru,
  });

  const visibleKeySet = React.useMemo(() => {
    if (!culler.windowState.cullingActive) return null;
    const set = new Set<string>();
    for (let i = culler.windowState.startIndex; i <= culler.windowState.endIndex; i += 1) {
      const row = allCullableItems[i];
      if (row) set.add(row.key);
    }
    return set;
  }, [culler.windowState, allCullableItems]);

  if (items.length === 0) return null;

  return (
    <div
      ref={rootRef}
      data-slot="tone-activity-rail"
      data-turn-id={turnId}
      data-snap={snap.isSnapping ? "true" : "false"}
      data-turn-folded={isTurnFolded ? "true" : "false"}
      data-culling-active={culler.windowState.cullingActive ? "true" : "false"}
      data-find-in-page={culler.findInPageOpen ? "true" : "false"}
      className={toneCn("space-y-2 text-[length:var(--tone-text-caption)]", className)}
    >
      {/* Turn-level header with 150ms Snap one-click fold */}
      <div className="flex items-center justify-between gap-2">
        <span className="text-[length:var(--tone-text-xs)] font-medium text-[var(--tone-ink-muted)]">
          {streaming ? copy.activityStreaming(items.length) : copy.activityDone(items.length)}
        </span>
        <button
          type="button"
          data-slot="turn-snap-fold-trigger"
          aria-expanded={!isTurnFolded}
          onClick={handleTurnSnapToggle}
          className="tone-focus inline-flex cursor-pointer items-center gap-1 rounded-[var(--tone-radius-sm)] px-2 py-0.5 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)] transition-colors duration-[var(--tone-dur-micro)] hover:bg-[var(--tone-bg-hover)] hover:text-[var(--tone-ink)]"
        >
          <span>{isTurnFolded ? copy.expandSteps : copy.collapseTurn}</span>
          <ChevronDown
            size={12}
            strokeWidth={TONE_ICON_STROKE}
            absoluteStrokeWidth
            className={toneCn(!isTurnFolded && "rotate-180")}
          />
        </button>
      </div>

      {/* Entries */}
      <div className="space-y-2">
        {entries.map((entry) => {
          if (entry.kind === "breakout") {
            const meta = getBreakoutMeta(entry.breakoutKind, lang);

            if (entry.breakoutKind === "recovery") {
              return (
                <div
                  key={entry.id}
                  data-slot="activity-breakout-card"
                  data-breakout-kind="recovery"
                  className="inline-flex items-center gap-1.5 rounded-[var(--tone-radius-pill)] border border-[var(--tone-border)] bg-[var(--tone-bg-subtle)] px-2.5 py-1 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]"
                >
                  {meta.icon}
                  <span>
                    {entry.mergedCount > 1
                      ? copy.recoveryMerged(entry.mergedCount)
                      : copy.recoverySingle}
                  </span>
                </div>
              );
            }

            return (
              <div
                key={entry.id}
                data-slot="activity-breakout-card"
                data-breakout-kind={entry.breakoutKind}
                className="rounded-[var(--tone-radius-lg)] border border-[var(--tone-border)] bg-[var(--tone-bg-surface)] p-3"
              >
                {entry.item.renderBreakout ? (
                  entry.item.renderBreakout()
                ) : (
                  <div className="space-y-1.5">
                    <div className="flex items-center justify-between gap-2">
                      <span className="flex min-w-0 items-center gap-1.5 font-medium text-[var(--tone-ink)]">
                        <span className="text-[var(--tone-ink-muted)]">{meta.icon}</span>
                        <span className="truncate">
                          {entry.item.label ?? entry.item.summary ?? entry.item.toolName}
                        </span>
                      </span>
                      <ToneBadge tone={meta.tone}>{meta.badge}</ToneBadge>
                    </div>
                    {entry.childItems.length > 0 && (
                      <div className="ms-2 space-y-1 border-s border-[var(--tone-border-subtle)] ps-3">
                        {entry.childItems.map((child, cIdx) => {
                          const childKey = getActivityItemCompositeKey(child, cIdx);
                          return (
                            <div
                              key={childKey}
                              data-slot="activity-subagent-child"
                              className="flex items-center gap-2 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]"
                            >
                              <ActivityStatusIcon status={child.status} />
                              <span className="truncate">{child.label ?? child.toolName}</span>
                            </div>
                          );
                        })}
                      </div>
                    )}
                  </div>
                )}
              </div>
            );
          }

          // Phase group: respects turn snap fold unless pinned
          const groupExpanded =
            entry.pinned || (!isTurnFolded && (expandedGroups.has(entry.id) || entry.running));
          const summary = formatActivityPhaseSummary(
            entry.phase,
            entry.items.length,
            entry.running,
            lang === "zh",
          );

          return (
            <div
              key={entry.id}
              data-slot="activity-phase-group"
              data-phase={entry.phase}
              data-open={groupExpanded ? "true" : "false"}
              data-snap={snap.isSnapping ? "true" : "false"}
              className="rounded-[var(--tone-radius-md)] border border-[var(--tone-border-subtle)] bg-[var(--tone-bg-subtle)]"
            >
              <button
                type="button"
                aria-expanded={groupExpanded}
                onClick={() => toggleGroup(entry.id)}
                className="tone-focus flex w-full cursor-pointer items-center justify-between gap-2 rounded-[var(--tone-radius-md)] px-2.5 py-1.5 text-start transition-colors duration-[var(--tone-dur-micro)] hover:bg-[var(--tone-bg-hover)]"
              >
                <span className="flex min-w-0 items-center gap-2">
                  <span className="shrink-0 text-[var(--tone-ink-muted)]">
                    {entry.running ? <ToneSpinner size="xs" /> : getPhaseIcon(entry.phase)}
                  </span>
                  <span className="truncate text-[length:var(--tone-text-sm)] font-medium text-[var(--tone-ink-secondary)]">
                    {summary}
                  </span>
                </span>
                <ChevronDown
                  size={13}
                  strokeWidth={TONE_ICON_STROKE}
                  absoluteStrokeWidth
                  className={toneCn(
                    "shrink-0 text-[var(--tone-ink-faint)]",
                    groupExpanded && "rotate-180",
                  )}
                />
              </button>

              {groupExpanded && (
                <div
                  data-slot="activity-phase-body"
                  style={snap.isSnapping ? { transitionDuration: "0ms" } : undefined}
                  className="space-y-1 border-t border-[var(--tone-border-subtle)] px-2.5 py-2"
                >
                  {culler.windowState.cullingActive && culler.windowState.topSpacerHeight > 0 && (
                    <div
                      data-slot="subrow-top-spacer"
                      aria-hidden="true"
                      style={{ height: culler.windowState.topSpacerHeight }}
                    />
                  )}
                  {entry.items.map((step, sIdx) => {
                    const partKey = getActivityItemCompositeKey(step, sIdx);
                    if (visibleKeySet && !visibleKeySet.has(partKey)) {
                      return null;
                    }
                    const clampedOutput =
                      step.output !== undefined ? truncateOutputTail64KiB(step.output) : null;
                    return (
                      <div
                        key={partKey}
                        data-slot="activity-subrow"
                        data-part-key={partKey}
                        style={culler.getRowIntrinsicStyle(partKey, 48)}
                        className="space-y-1 rounded-[var(--tone-radius-sm)] px-1.5 py-1"
                      >
                        <div className="flex items-center justify-between gap-2">
                          <span className="flex min-w-0 items-center gap-2">
                            <ActivityStatusIcon status={step.status} />
                            <span className="truncate text-[length:var(--tone-text-sm)] text-[var(--tone-ink)]">
                              {step.label ?? step.toolName}
                            </span>
                          </span>
                          {step.durationMs !== undefined && (
                            <span className="tone-tabular shrink-0 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-faint)]">
                              {step.durationMs >= 1000
                                ? `${(step.durationMs / 1000).toFixed(1)}s`
                                : `${Math.round(step.durationMs)}ms`}
                            </span>
                          )}
                        </div>
                        {clampedOutput && clampedOutput.text && (
                          <pre
                            style={{ fontFamily: "var(--tone-font-mono)" }}
                            className="tone-scrollbar max-h-32 overflow-auto rounded-[var(--tone-radius-sm)] bg-[var(--tone-bg-surface)] p-2 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-secondary)]"
                          >
                            {clampedOutput.text}
                          </pre>
                        )}
                      </div>
                    );
                  })}
                  {culler.windowState.cullingActive &&
                    culler.windowState.bottomSpacerHeight > 0 && (
                      <div
                        data-slot="subrow-bottom-spacer"
                        aria-hidden="true"
                        style={{ height: culler.windowState.bottomSpacerHeight }}
                      />
                    )}
                </div>
              )}
            </div>
          );
        })}
      </div>
    </div>
  );
}
