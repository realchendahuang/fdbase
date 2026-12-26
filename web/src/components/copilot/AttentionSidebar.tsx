"use client";

/* @tone-ui-primitive */

import { ToneBadge } from "@/components/ui/badge";
import { TONE_ICON_STROKE } from "@/components/ui/icons";
import { ToneSpinner } from "@/components/ui/spinner";
import { toneCn } from "@/lib/tone-cn";
import { isToneZhLocale, type ToneLocale } from "@/lib/tone-format";
import { useToneLocale } from "@/lib/tone-runtime";
import { AlertCircle, CheckCircle2, Pin } from "lucide-react";
import * as React from "react";

export type AttentionSection = "needs_you" | "working" | "settled";

export const ATTENTION_SECTION_RANK: Readonly<Record<AttentionSection, number>> = Object.freeze({
  needs_you: 2,
  working: 1,
  settled: 0,
});

export interface OpenSectionPin {
  threadId: string;
  pinnedSection: AttentionSection;
}

export interface AttentionThreadItem {
  id: string;
  title: string;
  section: AttentionSection;
  subtitle?: string;
  updatedAt?: string;
  unreadCount?: number;
}

/**
 * Attention-First Open Pinning invariant (ADR-0017 PR-08):
 * - Priority UPGRADES (`Settled -> Working -> Needs you`) take effect immediately.
 * - Priority DEMOTIONS (`Working -> Settled`, `Needs you -> Working/Settled`) stay
 *   pinned in `pin.pinnedSection` while the user is actively viewing that thread so the
 *   sidebar list never collapses or jumps under their pointer.
 */
export function resolveDisplaySection(
  threadId: string,
  naturalSection: AttentionSection,
  pin: OpenSectionPin | null,
): AttentionSection {
  if (!pin || pin.threadId !== threadId) {
    return naturalSection;
  }
  const naturalRank = ATTENTION_SECTION_RANK[naturalSection];
  const pinnedRank = ATTENTION_SECTION_RANK[pin.pinnedSection];
  // Upgrades immediately; demotions stay pinned in place until user switches threads.
  return naturalRank > pinnedRank ? naturalSection : pin.pinnedSection;
}

export interface AttentionSidebarProps {
  threads: ReadonlyArray<AttentionThreadItem>;
  activeThreadId?: string | null;
  onSelectThread?: (threadId: string) => void;
  locale?: ToneLocale;
  className?: string;
}

const SECTION_ORDER: ReadonlyArray<AttentionSection> = ["needs_you", "working", "settled"];

const ATTENTION_COPY = {
  zh: {
    needs_you: "待我处理",
    working: "进行中",
    settled: "已完成",
    navLabel: "会话状态分组",
    pinnedLabel: "当前会话已原地钉住",
  },
  en: {
    needs_you: "Needs you",
    working: "Working",
    settled: "Settled",
    navLabel: "Attention-first thread sidebar",
    pinnedLabel: "Pinned in place",
  },
} as const;

/**
 * Attention-First 3-section Copilot Sidebar (`待我处理` / `进行中` / `已完成`)
 * with Open Pinning preventing active threads from jumping away upon completion.
 */
export function AttentionSidebar({
  threads,
  activeThreadId = null,
  onSelectThread,
  locale: localeProp,
  className = "",
}: AttentionSidebarProps) {
  const activeLocale = useToneLocale(localeProp);
  const copy = ATTENTION_COPY[isToneZhLocale(activeLocale) ? "zh" : "en"];

  const [pin, setPin] = React.useState<OpenSectionPin | null>(() => {
    if (!activeThreadId) return null;
    const found = threads.find((t) => t.id === activeThreadId);
    return found ? { threadId: found.id, pinnedSection: found.section } : null;
  });

  // Synchronize pin during render when activeThreadId changes or active thread upgrades.
  const activeThread = activeThreadId ? threads.find((t) => t.id === activeThreadId) : undefined;
  let effectivePin = pin;
  if (!activeThreadId || !activeThread) {
    if (pin !== null) {
      effectivePin = null;
      setPin(null);
    }
  } else if (!pin || pin.threadId !== activeThreadId) {
    effectivePin = { threadId: activeThreadId, pinnedSection: activeThread.section };
    setPin(effectivePin);
  } else {
    const promoted = resolveDisplaySection(activeThreadId, activeThread.section, pin);
    if (promoted !== pin.pinnedSection) {
      effectivePin = { threadId: activeThreadId, pinnedSection: promoted };
      setPin(effectivePin);
    }
  }

  const grouped = React.useMemo(() => {
    const buckets: Record<AttentionSection, Array<AttentionThreadItem & { isPinned: boolean }>> = {
      needs_you: [],
      working: [],
      settled: [],
    };
    for (const thread of threads) {
      const displaySection = resolveDisplaySection(thread.id, thread.section, effectivePin);
      const isPinned =
        Boolean(effectivePin && effectivePin.threadId === thread.id) &&
        displaySection !== thread.section;
      buckets[displaySection].push({ ...thread, isPinned });
    }
    return buckets;
  }, [threads, effectivePin]);

  const sectionLabel: Record<AttentionSection, string> = {
    needs_you: copy.needs_you,
    working: copy.working,
    settled: copy.settled,
  };

  return (
    <nav
      data-slot="attention-sidebar"
      aria-label={copy.navLabel}
      className={toneCn(
        "flex h-full flex-col gap-3 overflow-y-auto rounded-[var(--tone-radius-xl)] border border-[var(--tone-border)] bg-[var(--tone-bg-sidebar)] p-2.5",
        className,
      )}
    >
      {SECTION_ORDER.map((section) => {
        const list = grouped[section];
        return (
          <section
            key={section}
            data-slot="attention-section"
            data-section={section}
            className="space-y-1"
          >
            <div className="flex items-center justify-between gap-2 px-2 py-1">
              <span className="text-[length:var(--tone-text-xs)] font-semibold text-[var(--tone-ink-muted)]">
                {sectionLabel[section]}
              </span>
              <ToneBadge
                tone={
                  section === "needs_you" ? "warning" : section === "working" ? "info" : "neutral"
                }
              >
                {list.length}
              </ToneBadge>
            </div>

            <div className="space-y-0.5">
              {list.map((thread) => {
                const isActive = thread.id === activeThreadId;
                return (
                  <button
                    key={thread.id}
                    type="button"
                    data-slot="attention-thread-item"
                    data-thread-id={thread.id}
                    data-display-section={section}
                    data-natural-section={thread.section}
                    data-pinned={thread.isPinned ? "true" : "false"}
                    aria-current={isActive ? "page" : undefined}
                    onClick={() => onSelectThread?.(thread.id)}
                    className={toneCn(
                      "tone-focus flex w-full cursor-pointer items-center justify-between gap-2 rounded-[var(--tone-radius-md)] px-2.5 py-2 text-start text-[length:var(--tone-text-sm)] transition-colors duration-[var(--tone-dur-micro)]",
                      isActive
                        ? "tone-nav-item-active"
                        : "text-[var(--tone-ink-secondary)] hover:bg-[var(--tone-bg-hover)] hover:text-[var(--tone-ink)]",
                    )}
                  >
                    <span className="flex min-w-0 items-center gap-2">
                      {thread.section === "needs_you" ? (
                        <AlertCircle
                          size={13}
                          strokeWidth={TONE_ICON_STROKE}
                          className="shrink-0 text-[var(--tone-warning-ink)]"
                        />
                      ) : thread.section === "working" ? (
                        <ToneSpinner size="xs" className="shrink-0 text-[var(--tone-info-ink)]" />
                      ) : (
                        <CheckCircle2
                          size={13}
                          strokeWidth={TONE_ICON_STROKE}
                          className="shrink-0 text-[var(--tone-ink-faint)]"
                        />
                      )}
                      <span className="truncate">{thread.title}</span>
                    </span>

                    <span className="flex shrink-0 items-center gap-1">
                      {thread.isPinned && (
                        <Pin
                          size={11}
                          strokeWidth={TONE_ICON_STROKE}
                          aria-label={copy.pinnedLabel}
                          className="text-[var(--tone-ink-faint)]"
                        />
                      )}
                      {thread.updatedAt && (
                        <span className="tone-tabular text-[length:var(--tone-text-xs)] text-[var(--tone-ink-faint)]">
                          {thread.updatedAt}
                        </span>
                      )}
                    </span>
                  </button>
                );
              })}
            </div>
          </section>
        );
      })}
    </nav>
  );
}
