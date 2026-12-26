"use client";

/* @tone-ui-primitive */

import type { ToneCitationSource } from "@/components/tone/citation-chip";
import { TONE_ICON_STROKE } from "@/components/ui/icons";
import { ToneCollapse } from "@/components/ui/presence";
import { toneCn } from "@/lib/tone-cn";
import { isToneZhLocale, sanitizeToneSafeHref, type ToneLocale } from "@/lib/tone-format";
import { resolveToneTransition, TONE_SPRING_SNAPPY } from "@/lib/tone-motion";
import { useToneLocale, useToneMotionMode } from "@/lib/tone-runtime";
import { ArrowUpRight, BookOpen, ChevronDown, Clock, FileDiff } from "lucide-react";
import { m as motion } from "motion/react";
import * as React from "react";

export type { ToneCitationSource };

export interface ToneModifiedFileStat {
  path: string;
  added: number;
  removed: number;
}

export interface ToneTurnTelemetry {
  /** Total wall-clock turn duration in milliseconds (L2 telemetry shows when >= 1000ms). */
  wallMs: number;
  /** Time to first token in milliseconds. */
  ttftMs?: number;
  /** Active token streaming duration in milliseconds. */
  streamMs?: number;
  /** Total tool execution duration in milliseconds. */
  toolMs?: number;
  /** Prompt cache hit ratio (0..1 or 0..100). */
  cacheHitRate?: number;
  /** Whether the turn invoked at least one tool. */
  hasTool?: boolean;
  /** Whether the turn is still streaming. */
  isStreaming?: boolean;
}

export interface ToneSourcesBarProps {
  sources: ReadonlyArray<ToneCitationSource>;
  /** Optional modified files diffstat (`+X -Y`) rendered at the turn footer. */
  modifiedFiles?: ReadonlyArray<ToneModifiedFileStat>;
  /** Optional L2 worked-for telemetry shown when `hasTool && !isStreaming && wallMs >= 1000`. */
  telemetry?: ToneTurnTelemetry;
  /** Custom summary title override */
  title?: string;
  /** Initially expanded (default `false`) */
  defaultOpen?: boolean;
  /** Backwards-compatible alias for `defaultOpen`. */
  defaultExpanded?: boolean;
  /** Optional highlighted source ID */
  highlightedSourceId?: string;
  onSelectSource?: (source: ToneCitationSource) => void;
  onSelectModifiedFile?: (file: ToneModifiedFileStat) => void;
  locale?: ToneLocale;
  className?: string;
}

function formatMsCompact(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return "0ms";
  if (ms >= 1000) return `${(ms / 1000).toFixed(1)}s`;
  return `${Math.round(ms)}ms`;
}

function formatCacheHitRate(rate: number): string {
  if (!Number.isFinite(rate) || rate < 0) return "0%";
  const pct = rate <= 1 ? rate * 100 : rate;
  return `${Math.round(Math.min(100, pct))}%`;
}

const SOURCES_BAR_COPY = {
  zh: {
    sources: (n: number) => `来源 (${n})`,
    filesChanged: (n: number) => `${n} 个文件变更`,
    workedFor: (s: string) => `用时 ${s}`,
    total: "总耗时",
    ttft: "首字响应",
    streaming: "流式输出",
    tools: "工具执行",
    cache: "缓存命中",
  },
  en: {
    sources: (n: number) => `${n} sources`,
    filesChanged: (n: number) => `${n} files`,
    workedFor: (s: string) => `Worked for ${s}`,
    total: "Total",
    ttft: "TTFT",
    streaming: "Streaming",
    tools: "Tools",
    cache: "Cache",
  },
} as const;

/**
 * Compact AI response footer summarizing:
 * 1. Grounded sources (collapsible grid)
 * 2. Modified files diffstat (`+X -Y`)
 * 3. L2 worked-for telemetry (`hasTool && !isStreaming && wallMs >= 1000`)
 */
export function ToneSourcesBar({
  sources,
  modifiedFiles,
  telemetry,
  title,
  defaultOpen,
  defaultExpanded,
  highlightedSourceId,
  onSelectSource,
  onSelectModifiedFile,
  locale: localeProp,
  className = "",
}: ToneSourcesBarProps) {
  const activeLocale = useToneLocale(localeProp);
  const isZh = isToneZhLocale(activeLocale);
  const copy = SOURCES_BAR_COPY[isZh ? "zh" : "en"];
  const motionMode = useToneMotionMode();
  const [open, setOpen] = React.useState(defaultOpen ?? defaultExpanded ?? false);
  const [telemetryOpen, setTelemetryOpen] = React.useState(false);

  const hasSources = sources.length > 0;
  const hasModifiedFiles = Boolean(modifiedFiles && modifiedFiles.length > 0);
  const showTelemetry = Boolean(
    telemetry && telemetry.hasTool && !telemetry.isStreaming && telemetry.wallMs >= 1000,
  );

  if (!hasSources && !hasModifiedFiles && !showTelemetry) return null;

  const totalAdded = modifiedFiles?.reduce((sum, f) => sum + Math.max(0, f.added), 0) ?? 0;
  const totalRemoved = modifiedFiles?.reduce((sum, f) => sum + Math.max(0, f.removed), 0) ?? 0;

  return (
    <div data-slot="tone-sources-bar" className={toneCn("space-y-2", className)}>
      <div className="flex flex-wrap items-center gap-2">
        {hasSources && (
          <button
            type="button"
            data-slot="sources-bar-trigger"
            aria-expanded={open}
            onClick={() => setOpen((v) => !v)}
            className="tone-focus tone-touch-target inline-flex cursor-pointer items-center gap-2 rounded-[var(--tone-radius-pill)] border border-[var(--tone-border)] bg-[var(--tone-bg-surface)] px-3 py-1.5 text-[var(--tone-ink-secondary)] transition-colors duration-[var(--tone-dur-micro)] hover:border-[var(--tone-border-hover)] hover:bg-[var(--tone-bg-hover)] hover:text-[var(--tone-ink)]"
          >
            <BookOpen
              size={13}
              strokeWidth={TONE_ICON_STROKE}
              absoluteStrokeWidth
              className="shrink-0 text-[var(--tone-ink-muted)]"
            />
            <span style={{ fontSize: "var(--tone-text-caption)" }} className="font-medium">
              {title ?? copy.sources(sources.length)}
            </span>
            <span className="hidden items-center -space-x-1 sm:inline-flex">
              {sources.slice(0, 4).map((src) => (
                <span
                  key={src.id}
                  style={{ fontFamily: "var(--tone-font-mono)", fontSize: "var(--tone-text-xs)" }}
                  className="tone-tabular inline-flex h-4 w-4 items-center justify-center rounded-full border border-[var(--tone-bg-surface)] bg-[var(--tone-bg-subtle)] font-semibold text-[var(--tone-ink-muted)]"
                >
                  {src.index}
                </span>
              ))}
            </span>
            <motion.span
              animate={{ rotate: open ? 180 : 0 }}
              transition={resolveToneTransition(TONE_SPRING_SNAPPY, motionMode)}
              className="text-[var(--tone-ink-faint)]"
            >
              <ChevronDown size={13} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
            </motion.span>
          </button>
        )}

        {hasModifiedFiles && modifiedFiles && (
          <div
            data-slot="sources-bar-diffstat"
            className="inline-flex flex-wrap items-center gap-1.5 rounded-[var(--tone-radius-pill)] border border-[var(--tone-border)] bg-[var(--tone-bg-subtle)] px-2.5 py-1 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-secondary)]"
          >
            <FileDiff
              size={12}
              strokeWidth={TONE_ICON_STROKE}
              absoluteStrokeWidth
              className="shrink-0 text-[var(--tone-ink-muted)]"
            />
            <span>{copy.filesChanged(modifiedFiles.length)}</span>
            <span className="tone-tabular font-mono text-[var(--tone-success-ink)]">
              +{totalAdded}
            </span>
            <span className="tone-tabular font-mono text-[var(--tone-danger-ink)]">
              -{totalRemoved}
            </span>
          </div>
        )}

        {showTelemetry && telemetry && (
          <button
            type="button"
            data-slot="sources-bar-telemetry"
            aria-expanded={telemetryOpen}
            onClick={() => setTelemetryOpen((v) => !v)}
            className="tone-focus inline-flex cursor-pointer items-center gap-1.5 rounded-[var(--tone-radius-pill)] border border-[var(--tone-border-subtle)] bg-[var(--tone-bg-subtle)] px-2.5 py-1 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)] transition-colors duration-[var(--tone-dur-micro)] hover:border-[var(--tone-border)] hover:text-[var(--tone-ink)]"
          >
            <Clock size={12} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
            <span className="tone-tabular">
              {copy.workedFor(formatMsCompact(telemetry.wallMs))}
            </span>
          </button>
        )}
      </div>

      {/* Expandable L2 Worked-For Telemetry Breakdown */}
      {showTelemetry && telemetry && telemetryOpen && (
        <div
          data-slot="sources-bar-telemetry-detail"
          className="flex flex-wrap items-center gap-x-4 gap-y-1 rounded-[var(--tone-radius-md)] border border-[var(--tone-border-subtle)] bg-[var(--tone-bg-subtle)] px-3 py-2 text-[length:var(--tone-text-xs)] text-[var(--tone-ink-muted)]"
        >
          <span className="tone-tabular">
            {copy.total}: {formatMsCompact(telemetry.wallMs)}
          </span>
          {telemetry.ttftMs !== undefined && (
            <span className="tone-tabular">
              {copy.ttft}: {formatMsCompact(telemetry.ttftMs)}
            </span>
          )}
          {telemetry.streamMs !== undefined && (
            <span className="tone-tabular">
              {copy.streaming}: {formatMsCompact(telemetry.streamMs)}
            </span>
          )}
          {telemetry.toolMs !== undefined && (
            <span className="tone-tabular">
              {copy.tools}: {formatMsCompact(telemetry.toolMs)}
            </span>
          )}
          {telemetry.cacheHitRate !== undefined && (
            <span className="tone-tabular">
              {copy.cache}: {formatCacheHitRate(telemetry.cacheHitRate)}
            </span>
          )}
        </div>
      )}

      {/* Modified files compact list */}
      {hasModifiedFiles && modifiedFiles && onSelectModifiedFile && (
        <div className="flex flex-wrap gap-1.5">
          {modifiedFiles.map((file) => (
            <button
              key={file.path}
              type="button"
              onClick={() => onSelectModifiedFile(file)}
              className="tone-focus inline-flex cursor-pointer items-center gap-1.5 rounded-[var(--tone-radius-sm)] border border-[var(--tone-border-subtle)] bg-[var(--tone-bg-surface)] px-2 py-0.5 font-mono text-[length:var(--tone-text-xs)] text-[var(--tone-ink-secondary)] transition-colors duration-[var(--tone-dur-micro)] hover:border-[var(--tone-border-hover)]"
            >
              <span className="max-w-[220px] truncate">{file.path}</span>
              <span className="tone-tabular text-[var(--tone-success-ink)]">+{file.added}</span>
              <span className="tone-tabular text-[var(--tone-danger-ink)]">-{file.removed}</span>
            </button>
          ))}
        </div>
      )}

      {hasSources && (
        <ToneCollapse open={open} unmountOnExit>
          <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
            {sources.map((src) => {
              const safeSrcUrl = sanitizeToneSafeHref(src.url);
              const isHighlighted = highlightedSourceId === src.id;
              const confidencePct =
                src.confidence !== undefined
                  ? Math.round(src.confidence <= 1 ? src.confidence * 100 : src.confidence)
                  : null;
              return (
                <div
                  key={src.id}
                  data-highlighted={isHighlighted ? "true" : undefined}
                  className={toneCn(
                    "group flex flex-col justify-between gap-1.5 rounded-[var(--tone-radius-lg)] border bg-[var(--tone-bg-surface)] p-3 transition-colors duration-[var(--tone-dur-micro)] hover:border-[var(--tone-border-hover)]",
                    isHighlighted ? "border-[var(--tone-accent)]" : "border-[var(--tone-border)]",
                  )}
                >
                  <div className="flex items-start justify-between gap-2">
                    <div className="flex min-w-0 items-center gap-1.5">
                      <span
                        style={{
                          fontFamily: "var(--tone-font-mono)",
                          fontSize: "var(--tone-text-xs)",
                        }}
                        className="tone-tabular inline-flex h-4 w-4 shrink-0 items-center justify-center rounded-full bg-[var(--tone-bg-subtle)] font-semibold text-[var(--tone-ink-muted)]"
                      >
                        {src.index}
                      </span>
                      <span
                        style={{
                          fontFamily: "var(--tone-font-mono)",
                          fontSize: "var(--tone-text-sm)",
                        }}
                        className="truncate text-[var(--tone-ink-muted)]"
                      >
                        {src.domain}
                      </span>
                      {confidencePct !== null && (
                        <span
                          style={{
                            fontFamily: "var(--tone-font-mono)",
                            fontSize: "var(--tone-text-xs)",
                          }}
                          className="tone-tabular shrink-0 rounded-[var(--tone-radius-sm)] bg-[var(--tone-bg-subtle)] px-1.5 py-0.5 text-[var(--tone-ink-muted)]"
                        >
                          {confidencePct}%
                        </span>
                      )}
                    </div>
                    {safeSrcUrl && (
                      <a
                        href={safeSrcUrl}
                        target="_blank"
                        rel="noreferrer noopener"
                        aria-label={src.title}
                        onClick={() => onSelectSource?.(src)}
                        className="tone-focus tone-touch-target inline-flex shrink-0 items-center justify-center rounded-[var(--tone-radius-sm)] p-1 text-[var(--tone-ink-faint)] transition-colors duration-[var(--tone-dur-micro)] hover:bg-[var(--tone-bg-hover)] hover:text-[var(--tone-ink)]"
                      >
                        <ArrowUpRight
                          size={12}
                          strokeWidth={TONE_ICON_STROKE}
                          absoluteStrokeWidth
                        />
                      </a>
                    )}
                  </div>
                  <button
                    type="button"
                    onClick={() => onSelectSource?.(src)}
                    className="tone-focus cursor-pointer text-left"
                  >
                    <div
                      style={{ fontSize: "var(--tone-text-caption)" }}
                      className="line-clamp-1 font-semibold text-[var(--tone-ink)]"
                    >
                      {src.title}
                    </div>
                    <p
                      style={{ fontSize: "var(--tone-text-sm)" }}
                      className="mt-0.5 line-clamp-2 text-[var(--tone-ink-muted)]"
                    >
                      {src.excerpt}
                    </p>
                  </button>
                </div>
              );
            })}
          </div>
        </ToneCollapse>
      )}
    </div>
  );
}
