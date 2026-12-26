import {
  ChevronLeft,
  ChevronRight,
  ExternalLink,
  FilePenLine,
  FileText,
  Flag,
  LocateFixed,
  RefreshCw,
} from "lucide-react";
import { useMemo, useState, useSyncExternalStore } from "react";

import { ToneBadge } from "@/components/ui/badge";
import { ToneButton } from "@/components/ui/button";
import { ToneCallout } from "@/components/ui/callout";
import { ToneCard, ToneCardContent } from "@/components/ui/card";
import { ToneCopyButton } from "@/components/ui/copy-button";
import { TONE_ICON_STROKE } from "@/components/ui/icons";
import { ToneSheet } from "@/components/ui/sheet";
import { useI18n } from "@/lib/i18n";
import { toneCn } from "@/lib/tone-cn";

export type SourceViewerDPI = 72 | 150 | 200;
export const ALLOWED_SOURCE_VIEWER_DPIS: readonly SourceViewerDPI[] = [72, 150, 200] as const;

export interface SourceViewerBBox {
  page: number;
  x: number;
  y: number;
  w: number;
  h: number;
}

export interface ClampedBBoxStyle {
  page: number;
  leftPct: number;
  topPct: number;
  widthPct: number;
  heightPct: number;
}

export interface SourceViewerTarget {
  spaceSlug: string;
  relPath: string;
  title?: string;
  page?: number;
  totalPages?: number;
  dpi?: SourceViewerDPI;
  bbox?: SourceViewerBBox | null;
  snippet?: string;
  excerpt?: string;
  citationLabel?: string;
  sourceUri?: string;
  query?: string;
}

export interface SourceViewerActionPayload {
  target: SourceViewerTarget;
  activePage: number;
  snippet: string;
  mode: "gap" | "propose_fix";
}

export interface SourceViewerHostProps {
  open?: boolean;
  target?: SourceViewerTarget | null;
  defaultDPI?: SourceViewerDPI;
  forceFallback?: boolean;
  onClose?: () => void;
  onReportKnowledgeGap?: (payload: SourceViewerActionPayload) => void;
  onProposeFix?: (payload: SourceViewerActionPayload) => void;
  onOpenFullFile?: (spaceSlug: string, relPath: string) => void;
}

export interface SourceViewerContentProps extends Omit<SourceViewerHostProps, "open" | "target"> {
  target: SourceViewerTarget;
  showFooter?: boolean;
}

interface SourceViewerStoreState {
  open: boolean;
  target: SourceViewerTarget | null;
}

const listeners = new Set<() => void>();
let storeState: SourceViewerStoreState = { open: false, target: null };
const emitStoreChange = () => listeners.forEach((fn) => fn());

export function openSourceViewer(target: SourceViewerTarget): void {
  storeState = { open: true, target };
  emitStoreChange();
}

export function closeSourceViewer(): void {
  if (!storeState.open && storeState.target === null) return;
  storeState = { open: false, target: null };
  emitStoreChange();
}

export const getSourceViewerSnapshot = (): SourceViewerStoreState => storeState;

export function subscribeSourceViewer(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export const sanitizeSourceViewerDPI = (dpi?: number): SourceViewerDPI =>
  dpi === 72 || dpi === 150 || dpi === 200 ? dpi : 150;

export const isPdfSourcePath = (relPath: string | null | undefined): boolean =>
  Boolean(relPath && relPath.trim().toLowerCase().endsWith(".pdf"));

export function buildPageImageUrl(
  spaceSlug: string,
  relPath: string,
  page: number,
  dpi: SourceViewerDPI = 150,
): string | null {
  const cleanSlug = spaceSlug.trim();
  const cleanPath = relPath.trim();
  if (!cleanSlug || !cleanPath || /[/\\]|\.\./.test(cleanSlug)) return null;
  if (cleanPath.startsWith("/") || cleanPath.startsWith("\\") || cleanPath.includes("..")) {
    return null;
  }
  const safePage = Math.max(1, Math.min(500, Math.trunc(Number.isFinite(page) ? page : 1)));
  const qs = new URLSearchParams({
    path: cleanPath,
    page: String(safePage),
    dpi: String(sanitizeSourceViewerDPI(dpi)),
  });
  return `/api/v1/spaces/${encodeURIComponent(cleanSlug)}/files/page-image?${qs.toString()}`;
}

export function clampNormalizedBBox(
  bbox: SourceViewerBBox | null | undefined,
): ClampedBBoxStyle | null {
  if (!bbox) return null;
  const { page, x, y, w, h } = bbox;
  if (![page, x, y, w, h].every(Number.isFinite) || w <= 0 || h <= 0) return null;
  const clamp01 = (v: number) => Math.max(0, Math.min(1, v));
  const normW = Math.max(0.02, clamp01(w));
  const normH = Math.max(0.02, clamp01(h));
  return {
    page: Math.max(1, Math.trunc(page)),
    leftPct: Number(Math.min(clamp01(x) * 100, 100 - normW * 100).toFixed(3)),
    topPct: Number(Math.min(clamp01(y) * 100, 100 - normH * 100).toFixed(3)),
    widthPct: Number(Math.min(100, normW * 100).toFixed(3)),
    heightPct: Number(Math.min(100, normH * 100).toFixed(3)),
  };
}

const VIEWER_COPY = {
  zh: {
    sheetTitle: "引用溯源预览",
    citedSnippet: "引用原文片段",
    noSnippet: "该引用未附带文本摘录，可打开完整文档查看上下文。",
    fallbackNotice: "当前未启用页面图像渲染，已自动展示引用文本片段。",
    retryPreview: "重试页面图像",
    prevPage: "上一页",
    nextPage: "下一页",
    jumpCitedPage: "回到引用页",
    resolutionLabel: "清晰度",
    reportGap: "反馈知识缺口",
    proposeFix: "提交修订建议",
    openFullFile: "打开完整文档",
    pagePreviewAlt: "文档页面预览",
    highlightBadge: "引用定位",
  },
  en: {
    sheetTitle: "Source Viewer",
    citedSnippet: "Cited excerpt",
    noSnippet: "No text excerpt was attached to this citation. Open the full file for context.",
    fallbackNotice: "Page image preview is unavailable right now — showing the cited text excerpt.",
    retryPreview: "Retry page preview",
    prevPage: "Previous page",
    nextPage: "Next page",
    jumpCitedPage: "Jump to cited page",
    resolutionLabel: "Resolution",
    reportGap: "Report Knowledge Gap",
    proposeFix: "Propose Fix",
    openFullFile: "Open full file",
    pagePreviewAlt: "Document page preview",
    highlightBadge: "Cited region",
  },
} as const;

const ICON_PROPS = { strokeWidth: TONE_ICON_STROKE, absoluteStrokeWidth: true } as const;

export function SourceViewerContent({
  target,
  defaultDPI = 150,
  forceFallback = false,
  onReportKnowledgeGap,
  onProposeFix,
  onOpenFullFile,
  onClose,
  showFooter = false,
}: SourceViewerContentProps) {
  const { locale, toneLocale } = useI18n();
  const copy = VIEWER_COPY[locale.toLowerCase().startsWith("zh") ? "zh" : "en"];
  const anchorPage = Math.max(1, Math.trunc(target.bbox?.page ?? target.page ?? 1));
  const totalPages =
    typeof target.totalPages === "number" && target.totalPages >= anchorPage
      ? Math.trunc(target.totalPages)
      : null;
  const targetKey = `${target.spaceSlug}:${target.relPath}:${anchorPage}`;

  const [pageState, setPageState] = useState({ key: targetKey, page: anchorPage });
  const [dpiState, setDpiState] = useState<{ key: string; dpi: SourceViewerDPI }>({
    key: targetKey,
    dpi: sanitizeSourceViewerDPI(target.dpi ?? defaultDPI),
  });
  const [failedImageKey, setFailedImageKey] = useState<string | null>(null);
  const [retryTick, setRetryTick] = useState(0);

  const activePage = pageState.key === targetKey ? pageState.page : anchorPage;
  const activeDPI =
    dpiState.key === targetKey ? dpiState.dpi : sanitizeSourceViewerDPI(target.dpi ?? defaultDPI);
  const clampedBBox = useMemo(() => clampNormalizedBBox(target.bbox), [target.bbox]);
  const snippet = (target.snippet || target.excerpt || "").trim();
  const docTitle = target.title?.trim() || target.relPath.split("/").pop() || target.relPath;
  const isPdf = isPdfSourcePath(target.relPath);
  const pageImageUrl = useMemo(
    () =>
      isPdf ? buildPageImageUrl(target.spaceSlug, target.relPath, activePage, activeDPI) : null,
    [activeDPI, activePage, isPdf, target.relPath, target.spaceSlug],
  );

  const currentImageKey = `${targetKey}:p${activePage}:d${activeDPI}:r${retryTick}`;
  const imageUnavailable = forceFallback || !pageImageUrl || failedImageKey === currentImageKey;
  const showBBoxOverlay = Boolean(clampedBBox && clampedBBox.page === activePage);
  const updatePage = (next: number) =>
    setPageState({
      key: targetKey,
      page: totalPages ? Math.min(totalPages, Math.max(1, next)) : Math.max(1, next),
    });
  const triggerAction = (mode: "gap" | "propose_fix") => {
    const payload: SourceViewerActionPayload = { target, activePage, snippet, mode };
    if (mode === "gap") onReportKnowledgeGap?.(payload);
    else onProposeFix?.(payload);
  };

  return (
    <div className="min-w-0 space-y-4">
      <div className="flex flex-wrap items-center gap-2">
        <ToneBadge tone="info" className="tone-tabular">
          {totalPages ? `p.${activePage} / ${totalPages}` : `p.${activePage}`}
        </ToneBadge>
        {target.citationLabel && <ToneBadge tone="neutral">{target.citationLabel}</ToneBadge>}
      </div>

      {isPdf && (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-[var(--tone-radius-md)] border border-[var(--tone-border)] bg-[var(--tone-bg-subtle)] px-3 py-2">
          <div className="flex items-center gap-1.5">
            <ToneButton
              variant="ghost"
              size="icon-sm"
              disabled={activePage <= 1}
              aria-label={copy.prevPage}
              onClick={() => updatePage(activePage - 1)}
            >
              <ChevronLeft className="h-4 w-4" {...ICON_PROPS} />
            </ToneButton>
            <span className="tone-tabular px-1 text-[length:var(--tone-text-xs)] font-medium text-[var(--tone-ink-secondary)]">
              {totalPages ? `${activePage} / ${totalPages}` : `p.${activePage}`}
            </span>
            <ToneButton
              variant="ghost"
              size="icon-sm"
              disabled={totalPages !== null && activePage >= totalPages}
              aria-label={copy.nextPage}
              onClick={() => updatePage(activePage + 1)}
            >
              <ChevronRight className="h-4 w-4" {...ICON_PROPS} />
            </ToneButton>
            {activePage !== anchorPage && (
              <ToneButton variant="ghost" size="sm" onClick={() => updatePage(anchorPage)}>
                <LocateFixed className="h-3.5 w-3.5" {...ICON_PROPS} />
                {copy.jumpCitedPage}
              </ToneButton>
            )}
          </div>
          <div className="flex items-center gap-1" role="group" aria-label={copy.resolutionLabel}>
            {ALLOWED_SOURCE_VIEWER_DPIS.map((dpiOption) => (
              <button
                key={dpiOption}
                type="button"
                onClick={() => setDpiState({ key: targetKey, dpi: dpiOption })}
                className={toneCn(
                  "tone-tabular rounded-[var(--tone-radius-sm)] px-2 py-1 text-[length:var(--tone-text-xs)] font-medium transition-colors duration-[var(--tone-dur-control)] ease-[var(--tone-ease-out)]",
                  activeDPI === dpiOption
                    ? "bg-[var(--tone-bg-surface)] text-[var(--tone-ink)] shadow-[var(--tone-shadow-xs)]"
                    : "text-[var(--tone-ink-muted)] hover:text-[var(--tone-ink)]",
                )}
              >
                {dpiOption}
              </button>
            ))}
          </div>
        </div>
      )}

      {isPdf && !imageUnavailable && pageImageUrl ? (
        <div
          data-testid="source-viewer-page-canvas"
          className="tone-scrollbar max-h-[60dvh] overflow-auto rounded-[var(--tone-radius-md)] border border-[var(--tone-border)] bg-[var(--tone-bg-subtle)]"
        >
          <div className="relative mx-auto w-full">
            <img
              key={currentImageKey}
              src={pageImageUrl}
              alt={docTitle || copy.pagePreviewAlt}
              onError={() => setFailedImageKey(currentImageKey)}
              className="block h-auto w-full object-contain"
            />
            {showBBoxOverlay && clampedBBox && (
              <div
                data-testid="source-viewer-bbox-overlay"
                style={{
                  left: `${clampedBBox.leftPct}%`,
                  top: `${clampedBBox.topPct}%`,
                  width: `${clampedBBox.widthPct}%`,
                  height: `${clampedBBox.heightPct}%`,
                }}
                className="pointer-events-none absolute rounded-[var(--tone-radius-sm)] bg-[var(--tone-warning-solid)]/25 shadow-[inset_0_0_0_2px_var(--tone-warning)] transition-opacity duration-[var(--tone-dur-control)] ease-[var(--tone-ease-out)]"
              >
                <span
                  className={toneCn(
                    "absolute rounded-[var(--tone-radius-sm)] bg-[var(--tone-warning-solid)] px-1.5 py-0.5 text-[length:var(--tone-text-xs)] font-semibold text-[var(--tone-ink-on-warning)]",
                    clampedBBox.topPct < 8 ? "top-1" : "-top-6",
                    clampedBBox.leftPct > 60 ? "right-0" : "left-0",
                  )}
                >
                  {target.citationLabel || copy.highlightBadge}
                </span>
              </div>
            )}
          </div>
        </div>
      ) : (
        <div data-testid="source-viewer-snippet-fallback" className="space-y-3">
          {isPdf && (
            <ToneCallout
              tone="neutral"
              title={null}
              locale={toneLocale}
              action={
                <ToneButton
                  variant="ghost"
                  size="sm"
                  onClick={() => {
                    setFailedImageKey(null);
                    setRetryTick((tick) => tick + 1);
                  }}
                >
                  <RefreshCw className="h-3.5 w-3.5" {...ICON_PROPS} />
                  {copy.retryPreview}
                </ToneButton>
              }
            >
              {copy.fallbackNotice}
            </ToneCallout>
          )}
          <ToneCard variant="subtle" radius="md">
            <ToneCardContent className="space-y-2 p-4">
              <div className="flex items-center justify-between gap-2">
                <span className="inline-flex items-center gap-1.5 text-[length:var(--tone-text-xs)] font-medium text-[var(--tone-ink-secondary)]">
                  <FileText className="h-3.5 w-3.5" {...ICON_PROPS} />
                  {copy.citedSnippet}
                </span>
                {snippet && (
                  <ToneCopyButton
                    value={snippet}
                    variant="ghost"
                    size="icon-sm"
                    locale={toneLocale}
                  />
                )}
              </div>
              <p className="whitespace-pre-wrap break-words text-[length:var(--tone-text-sm)] leading-relaxed text-[var(--tone-ink)]">
                {snippet || copy.noSnippet}
              </p>
            </ToneCardContent>
          </ToneCard>
        </div>
      )}

      {isPdf && !imageUnavailable && snippet && (
        <ToneCallout
          tone="neutral"
          title={copy.citedSnippet}
          locale={toneLocale}
          action={
            <ToneCopyButton value={snippet} variant="ghost" size="icon-sm" locale={toneLocale} />
          }
        >
          {snippet}
        </ToneCallout>
      )}

      {showFooter && (
        <div className="flex w-full flex-wrap items-center justify-between gap-2 pt-2">
          <div className="flex flex-wrap items-center gap-2">
            {onReportKnowledgeGap && (
              <ToneButton
                variant="secondary"
                size="sm"
                data-testid="source-viewer-report-gap"
                onClick={() => triggerAction("gap")}
              >
                <Flag className="h-3.5 w-3.5" {...ICON_PROPS} />
                {copy.reportGap}
              </ToneButton>
            )}
            {onProposeFix && (
              <ToneButton
                variant="secondary"
                size="sm"
                data-testid="source-viewer-propose-fix"
                onClick={() => triggerAction("propose_fix")}
              >
                <FilePenLine className="h-3.5 w-3.5" {...ICON_PROPS} />
                {copy.proposeFix}
              </ToneButton>
            )}
          </div>
          {onOpenFullFile && (
            <ToneButton
              variant="primary"
              size="sm"
              onClick={() => {
                onClose?.();
                onOpenFullFile(target.spaceSlug, target.relPath);
              }}
            >
              <ExternalLink className="h-3.5 w-3.5" {...ICON_PROPS} />
              {copy.openFullFile}
            </ToneButton>
          )}
        </div>
      )}
    </div>
  );
}

export function SourceViewerHost({
  open: controlledOpen,
  target: controlledTarget,
  defaultDPI = 150,
  forceFallback = false,
  onClose,
  onReportKnowledgeGap,
  onProposeFix,
  onOpenFullFile,
}: SourceViewerHostProps) {
  const { locale, toneLocale } = useI18n();
  const copy = VIEWER_COPY[locale.toLowerCase().startsWith("zh") ? "zh" : "en"];
  const store = useSyncExternalStore(
    subscribeSourceViewer,
    getSourceViewerSnapshot,
    getSourceViewerSnapshot,
  );
  const isControlled = controlledOpen !== undefined || controlledTarget !== undefined;
  const activeTarget = isControlled ? (controlledTarget ?? null) : store.target;
  const isOpen = (isControlled ? Boolean(controlledOpen) : store.open) && Boolean(activeTarget);
  const docTitle = activeTarget
    ? activeTarget.title?.trim() || activeTarget.relPath.split("/").pop() || activeTarget.relPath
    : copy.sheetTitle;
  const handleClose = () => (onClose ? onClose() : closeSourceViewer());

  return (
    <ToneSheet
      open={isOpen}
      onClose={handleClose}
      side="right"
      size="lg"
      title={docTitle}
      subtitle={activeTarget?.relPath}
      locale={toneLocale}
    >
      {activeTarget && (
        <SourceViewerContent
          target={activeTarget}
          defaultDPI={defaultDPI}
          forceFallback={forceFallback}
          onClose={handleClose}
          onReportKnowledgeGap={onReportKnowledgeGap}
          onProposeFix={onProposeFix}
          onOpenFullFile={onOpenFullFile}
          showFooter
        />
      )}
    </ToneSheet>
  );
}
