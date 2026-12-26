"use client";

/* @tone-ui-primitive */

import { ToneButton } from "@/components/ui/button";
import { TONE_ICON_STROKE } from "@/components/ui/icons";
import { ToneL2Disclosure } from "@/components/ui/l2-disclosure";
import { TonePopover } from "@/components/ui/popover";
import { toneCn } from "@/lib/tone-cn";
import { isToneZhLocale, type ToneLocale, triggerToneSound } from "@/lib/tone-format";
import { triggerToneHaptic, useToneLocale } from "@/lib/tone-runtime";
import { Minimize2, SlidersHorizontal } from "lucide-react";
import * as React from "react";

function normalizePct(value: number): number {
  if (!Number.isFinite(value)) return 0;
  const pct = value > 0 && value <= 1 ? value * 100 : value;
  return Math.max(0, Math.min(100, Math.round(pct)));
}

export interface HonestCompactTriggerInput {
  contextWindow: number;
  outputReserve?: number;
  configuredCompactPct?: number;
  agentCompactWindowPct?: number;
  agentCompactWindow?: number;
}

/**
 * Computes the real auto-compact trigger threshold (%) taking output reserve,
 * user-configured threshold, and effective agent compact window into account.
 */
export function computeHonestCompactTriggerPct(input: HonestCompactTriggerInput): number {
  const contextWindow =
    Number.isFinite(input.contextWindow) && input.contextWindow > 0 ? input.contextWindow : 1;
  const outputReserve =
    typeof input.outputReserve === "number" &&
    Number.isFinite(input.outputReserve) &&
    input.outputReserve > 0
      ? input.outputReserve
      : 0;
  const configuredPct =
    typeof input.configuredCompactPct === "number" && Number.isFinite(input.configuredCompactPct)
      ? input.configuredCompactPct
      : 100;
  const reserveLimitedPct = Math.floor(((contextWindow - outputReserve) / contextWindow) * 100);

  let effectiveAgentCompactPct = 100;
  if (
    typeof input.agentCompactWindowPct === "number" &&
    Number.isFinite(input.agentCompactWindowPct)
  ) {
    effectiveAgentCompactPct = Math.min(effectiveAgentCompactPct, input.agentCompactWindowPct);
  }
  if (
    typeof input.agentCompactWindow === "number" &&
    Number.isFinite(input.agentCompactWindow) &&
    input.agentCompactWindow > 0
  ) {
    const windowPct = Math.floor((input.agentCompactWindow / contextWindow) * 100);
    effectiveAgentCompactPct = Math.min(effectiveAgentCompactPct, windowPct);
  }

  const raw = Math.min(configuredPct, reserveLimitedPct, effectiveAgentCompactPct);
  return Math.max(1, Math.min(100, Math.floor(raw)));
}

export interface ContextGaugeStateInput {
  usedTokens: number;
  maxTokens: number;
  outputReserve?: number;
  configuredCompactPct?: number;
  agentCompactWindowPct?: number;
  agentCompactWindow?: number;
}

export interface ContextGaugeState {
  pct: number;
  triggerPct: number;
  hiddenByDefault: boolean;
  thresholdLevel: "normal" | "warning" | "danger";
  colorVar: "--tone-ink-muted" | "--tone-chart-2" | "--tone-warning" | "--tone-danger";
}

/**
 * Resolves the honest context gauge visibility, semantic threshold level, and
 * Tone UI color token based on real usage and effective compact trigger line.
 */
export function resolveContextGaugeState(input: ContextGaugeStateInput): ContextGaugeState {
  const safeMax = Number.isFinite(input.maxTokens) && input.maxTokens > 0 ? input.maxTokens : 1;
  const safeUsed = Number.isFinite(input.usedTokens) && input.usedTokens > 0 ? input.usedTokens : 0;
  const pct = Math.max(0, Math.min(100, Math.round((safeUsed / safeMax) * 100)));
  const triggerPct = computeHonestCompactTriggerPct({
    contextWindow: safeMax,
    outputReserve: input.outputReserve,
    configuredCompactPct: input.configuredCompactPct,
    agentCompactWindowPct: input.agentCompactWindowPct,
    agentCompactWindow: input.agentCompactWindow,
  });
  const hiddenByDefault = pct < 50 && triggerPct - pct > 15;

  let thresholdLevel: "normal" | "warning" | "danger";
  let colorVar: ContextGaugeState["colorVar"];

  if (pct >= 90 || pct >= triggerPct) {
    thresholdLevel = "danger";
    colorVar = "--tone-danger";
  } else if (pct >= 75) {
    thresholdLevel = "warning";
    colorVar = "--tone-warning";
  } else if (pct >= 50) {
    thresholdLevel = "normal";
    colorVar = "--tone-chart-2";
  } else {
    thresholdLevel = "normal";
    colorVar = "--tone-ink-muted";
  }

  return {
    pct,
    triggerPct,
    hiddenByDefault,
    thresholdLevel,
    colorVar,
  };
}

export interface ToneTokenBreakdown {
  system: number;
  history: number;
  files: number;
  output: number;
}

export interface ToneTokenMeterProps {
  usedTokens: number;
  maxTokens: number;
  breakdown?: ToneTokenBreakdown;
  cacheHitRate?: number;
  estimatedCostUsd?: number;
  tokensPerSec?: number;
  model?: string;
  align?: "start" | "center" | "end";
  /** Optional trigger inside the popover to open a full `ToneContextTray` */
  onOpenTray?: () => void;
  outputReserve?: number;
  configuredCompactPct?: number;
  agentCompactWindowPct?: number;
  agentCompactWindow?: number;
  alwaysVisible?: boolean;
  onCompact?: () => void;
  compactLabel?: string;
  locale?: ToneLocale;
  className?: string;
}

const TOKEN_METER_COPY = {
  zh: {
    system: "系统提示",
    history: "对话历史",
    files: "上下文文件",
    output: "模型输出",
    statusDanger: "即将自动整理",
    statusWarning: "记忆较满",
    statusPlenty: "记忆充足",
    compactBtn: "立即整理对话记忆",
    manageMemory: "管理对话记忆",
    techDetails: "技术详情",
    model: "模型",
    outputReserve: "输出预留",
    cache: "缓存命中",
    cost: "预估费用",
    speed: "吞吐",
  },
  en: {
    system: "System",
    history: "History",
    files: "Files",
    output: "Output",
    statusDanger: "Auto-compact soon",
    statusWarning: "Memory filling",
    statusPlenty: "Memory plenty",
    compactBtn: "Compact conversation memory",
    manageMemory: "Manage conversation memory",
    techDetails: "Technical details",
    model: "Model",
    outputReserve: "Output reserve",
    cache: "Cache",
    cost: "Cost",
    speed: "Speed",
  },
} as const;

function formatCompactTokens(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`;
  if (n >= 1_000) return `${(n / 1_000).toFixed(n >= 100_000 ? 0 : 1)}k`;
  return String(n);
}

export function ToneTokenMeter({
  usedTokens,
  maxTokens,
  breakdown,
  cacheHitRate,
  estimatedCostUsd,
  tokensPerSec,
  model,
  align = "end",
  onOpenTray,
  outputReserve,
  configuredCompactPct,
  agentCompactWindowPct,
  agentCompactWindow,
  alwaysVisible = false,
  onCompact,
  compactLabel,
  locale: localeProp,
  className = "",
}: ToneTokenMeterProps) {
  const activeLocale = useToneLocale(localeProp);
  const isZh = isToneZhLocale(activeLocale);
  const copy = TOKEN_METER_COPY[isZh ? "zh" : "en"];

  const gauge = React.useMemo(
    () =>
      resolveContextGaugeState({
        usedTokens,
        maxTokens,
        outputReserve,
        configuredCompactPct,
        agentCompactWindowPct,
        agentCompactWindow,
      }),
    [
      usedTokens,
      maxTokens,
      outputReserve,
      configuredCompactPct,
      agentCompactWindowPct,
      agentCompactWindow,
    ],
  );

  const segs = React.useMemo(() => {
    const b = breakdown ?? {
      system: Math.round(usedTokens * 0.14),
      history: Math.round(usedTokens * 0.32),
      files: Math.round(usedTokens * 0.42),
      output: Math.max(0, usedTokens - Math.round(usedTokens * 0.88)),
    };
    return [
      {
        id: "system",
        label: copy.system,
        tokens: b.system,
        color: "var(--tone-chart-1)",
      },
      {
        id: "history",
        label: copy.history,
        tokens: b.history,
        color: "var(--tone-chart-2)",
      },
      {
        id: "files",
        label: copy.files,
        tokens: b.files,
        color: "var(--tone-chart-4)",
      },
      {
        id: "output",
        label: copy.output,
        tokens: b.output,
        color: "var(--tone-chart-3)",
      },
    ];
  }, [breakdown, usedTokens, copy]);

  if (gauge.hiddenByDefault && !alwaysVisible) {
    return null;
  }

  const ringR = 6.5;
  const ringC = 2 * Math.PI * ringR;
  const ringOffset = ringC * (1 - gauge.pct / 100);
  const toneColor = `var(${gauge.colorVar})`;

  const l0StatusLabel =
    gauge.thresholdLevel === "danger"
      ? copy.statusDanger
      : gauge.thresholdLevel === "warning"
        ? copy.statusWarning
        : copy.statusPlenty;

  const compactStatusCopy = isZh
    ? `将于 ${gauge.triggerPct}% 自动整理对话记忆`
    : `Auto-compacts at ${gauge.triggerPct}%`;

  const resolvedCompactLabel = compactLabel ?? copy.compactBtn;

  return (
    <TonePopover
      align={align}
      className="w-72 p-3.5"
      trigger={
        <button
          type="button"
          data-slot="tone-token-meter"
          data-threshold={gauge.thresholdLevel}
          data-trigger-pct={gauge.triggerPct}
          aria-label={`${l0StatusLabel} ${gauge.pct}%`}
          className={toneCn(
            "tone-focus tone-pressable tone-touch-target tone-tabular inline-flex cursor-pointer items-center gap-2 rounded-[var(--tone-radius-md)] border border-[var(--tone-border)] bg-[var(--tone-bg-surface)] px-2.5 py-1 text-[var(--tone-ink)] transition-colors duration-[var(--tone-dur-micro)] hover:border-[var(--tone-border-hover)]",
            className,
          )}
          style={{ fontSize: "var(--tone-text-sm)" }}
        >
          <svg
            width={16}
            height={16}
            viewBox="0 0 18 18"
            className="shrink-0 -rotate-90"
            aria-hidden="true"
          >
            <circle
              cx={9}
              cy={9}
              r={ringR}
              fill="none"
              stroke="var(--tone-bg-muted)"
              strokeWidth={2.2}
            />
            <circle
              cx={9}
              cy={9}
              r={ringR}
              fill="none"
              stroke={toneColor}
              strokeWidth={2.2}
              strokeDasharray={ringC}
              strokeDashoffset={ringOffset}
              strokeLinecap="round"
              className="transition-[stroke-dashoffset,stroke] duration-[var(--tone-dur-panel)] ease-[var(--tone-ease-out)]"
            />
          </svg>
          <span className="text-[var(--tone-ink-secondary)]">{l0StatusLabel}</span>
          <span className="font-semibold text-[var(--tone-ink)]">{gauge.pct}%</span>
        </button>
      }
    >
      <div className="space-y-3">
        {/* L1 Human Status Copy */}
        <div className="space-y-1">
          <div className="flex items-center justify-between gap-2">
            <span
              style={{ fontSize: "var(--tone-text-caption)" }}
              className="font-semibold text-[var(--tone-ink)]"
            >
              {l0StatusLabel}
            </span>
            <span
              style={{ fontSize: "var(--tone-text-sm)" }}
              className="tone-tabular font-semibold text-[var(--tone-ink)]"
            >
              {gauge.pct}%
            </span>
          </div>
          <p style={{ fontSize: "var(--tone-text-xs)" }} className="text-[var(--tone-ink-muted)]">
            {compactStatusCopy}
          </p>
        </div>

        {/* L1 Segmented Proportion Bar with Honest Auto-Compact Trigger Line Marker */}
        <div className="relative h-2 w-full rounded-[var(--tone-radius-pill)] bg-[var(--tone-bg-muted)]">
          <div className="relative h-full w-full overflow-hidden rounded-[var(--tone-radius-pill)]">
            {(() => {
              let acc = 0;
              const layers = segs.map((s) => {
                acc += Math.max(0, s.tokens / Math.max(1, maxTokens));
                return { id: s.id, color: s.color, ratio: Math.min(1, acc) };
              });
              return layers.reverse().map((layer) => (
                <span
                  key={layer.id}
                  style={{
                    transform: `scaleX(${layer.ratio})`,
                    transformOrigin: "left center",
                    backgroundColor: layer.color,
                  }}
                  className="absolute inset-0 transition-transform duration-[var(--tone-dur-panel)] ease-[var(--tone-ease-out)]"
                />
              ));
            })()}
          </div>
          <span
            data-slot="compact-trigger-marker"
            data-trigger-pct={gauge.triggerPct}
            style={{ left: `${gauge.triggerPct}%` }}
            aria-hidden="true"
            className="pointer-events-none absolute top-[-2px] bottom-[-2px] z-10 w-[2px] -translate-x-1/2 rounded-[var(--tone-radius-pill)] bg-[var(--tone-danger)]"
          />
        </div>

        {/* L1 One-Click Actions */}
        {(onCompact || onOpenTray) && (
          <div className="space-y-1.5">
            {onCompact && (
              <ToneButton
                variant="secondary"
                size="sm"
                onClick={() => {
                  triggerToneHaptic("selection");
                  triggerToneSound("tick");
                  onCompact();
                }}
                className="w-full justify-center"
              >
                <Minimize2 size={12} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                <span>{resolvedCompactLabel}</span>
              </ToneButton>
            )}
            {onOpenTray && (
              <ToneButton
                variant="ghost"
                size="sm"
                onClick={() => {
                  triggerToneHaptic("selection");
                  triggerToneSound("tick");
                  onOpenTray();
                }}
                className="w-full justify-center"
              >
                <SlidersHorizontal size={12} strokeWidth={TONE_ICON_STROKE} absoluteStrokeWidth />
                <span>{copy.manageMemory}</span>
              </ToneButton>
            )}
          </div>
        )}

        {/* L2 Technical Diagnostics (Collapsed by Default) */}
        <div className="border-t border-[var(--tone-border)] pt-2">
          <ToneL2Disclosure defaultOpen={false} locale={activeLocale} label={copy.techDetails}>
            {model && (
              <div className="flex items-center justify-between gap-2">
                <span className="text-[var(--tone-ink-muted)]">{copy.model}</span>
                <span
                  style={{ fontFamily: "var(--tone-font-mono)", fontSize: "var(--tone-text-xs)" }}
                  className="inline-flex items-center rounded-[var(--tone-radius-sm)] bg-[var(--tone-bg-muted)] px-1.5 py-0.5 text-[var(--tone-ink-secondary)]"
                >
                  {model}
                </span>
              </div>
            )}

            <div className="space-y-1.5">
              {segs.map((s) => (
                <div
                  key={s.id}
                  style={{ fontSize: "var(--tone-text-xs)" }}
                  className="tone-tabular flex items-center justify-between text-[var(--tone-ink-secondary)]"
                >
                  <span className="inline-flex items-center gap-2">
                    <span className="h-2 w-2 rounded-full" style={{ backgroundColor: s.color }} />
                    <span>{s.label}</span>
                  </span>
                  <span className="font-medium text-[var(--tone-ink)]">
                    {formatCompactTokens(s.tokens)}
                  </span>
                </div>
              ))}
              {outputReserve !== undefined && outputReserve > 0 && (
                <div
                  style={{ fontSize: "var(--tone-text-xs)" }}
                  className="tone-tabular flex items-center justify-between text-[var(--tone-ink-muted)]"
                >
                  <span>{copy.outputReserve}</span>
                  <span className="font-medium text-[var(--tone-ink)]">
                    {formatCompactTokens(outputReserve)}
                  </span>
                </div>
              )}
            </div>

            {(cacheHitRate !== undefined ||
              estimatedCostUsd !== undefined ||
              tokensPerSec !== undefined) && (
              <div className="grid grid-cols-3 gap-2 border-t border-[var(--tone-border-subtle)] pt-2 text-center">
                {cacheHitRate !== undefined && (
                  <div>
                    <div
                      style={{ fontSize: "var(--tone-text-xs)" }}
                      className="text-[var(--tone-ink-muted)]"
                    >
                      {copy.cache}
                    </div>
                    <div
                      style={{ fontSize: "var(--tone-text-sm)" }}
                      className="tone-tabular font-semibold text-[var(--tone-ink)]"
                    >
                      {normalizePct(cacheHitRate)}%
                    </div>
                  </div>
                )}
                {estimatedCostUsd !== undefined && (
                  <div>
                    <div
                      style={{ fontSize: "var(--tone-text-xs)" }}
                      className="text-[var(--tone-ink-muted)]"
                    >
                      {copy.cost}
                    </div>
                    <div
                      style={{ fontSize: "var(--tone-text-sm)" }}
                      className="tone-tabular font-semibold text-[var(--tone-ink)]"
                    >
                      ${estimatedCostUsd.toFixed(3)}
                    </div>
                  </div>
                )}
                {tokensPerSec !== undefined && (
                  <div>
                    <div
                      style={{ fontSize: "var(--tone-text-xs)" }}
                      className="text-[var(--tone-ink-muted)]"
                    >
                      {copy.speed}
                    </div>
                    <div
                      style={{ fontSize: "var(--tone-text-sm)" }}
                      className="tone-tabular font-semibold text-[var(--tone-ink)]"
                    >
                      {tokensPerSec} t/s
                    </div>
                  </div>
                )}
              </div>
            )}
          </ToneL2Disclosure>
        </div>
      </div>
    </TonePopover>
  );
}
