"use client";

/* @tone-ui-primitive */

import * as React from "react";

/** Vertical overscan margin above and below the scroll viewport (in CSS px). */
export const SUBROW_CULL_MARGIN_PX = 400;

/** Maximum number of measured sub-row height entries retained in the LRU cache. */
export const SUBROW_HEIGHT_LRU_MAX = 20_000;

/** First-frame intrinsic height estimate for unmeasured message/sub-row items (in CSS px). */
export const MSG_ROW_ESTIMATE_PX = 240;

/** Alias for CSS content-visibility row estimate matching ADR-0017 spec naming. */
export const CV_ROW_ESTIMATE_PX = MSG_ROW_ESTIMATE_PX;

/** Minimum sub-row count inside a single message before JS DOM culling activates. */
export const SUBROW_CULL_THRESHOLD = 40;

/** Default number of trailing sub-rows kept mounted on first frame when opening at end. */
export const SUBROW_TAIL_KEEP_COUNT = 24;

export interface MeasuredSubRow {
  width: number;
  height: number;
  lastBottomOffset: number;
  viewportW: number;
  viewportH: number;
}

/**
 * Bounded O(1) LRU cache storing measured sub-row geometry up to `SUBROW_HEIGHT_LRU_MAX` (20,000).
 * Pure TypeScript with zero third-party dependencies.
 */
export class SubRowHeightLRU {
  private readonly store = new Map<string, MeasuredSubRow>();
  readonly maxEntries: number;

  constructor(maxEntries = SUBROW_HEIGHT_LRU_MAX) {
    if (!Number.isInteger(maxEntries) || maxEntries < 1) {
      throw new RangeError(
        `SubRowHeightLRU maxEntries must be a positive integer, got ${maxEntries}`,
      );
    }
    this.maxEntries = maxEntries;
  }

  get size(): number {
    return this.store.size;
  }

  has(key: string): boolean {
    return this.store.has(key);
  }

  get(key: string): MeasuredSubRow | undefined {
    const existing = this.store.get(key);
    if (!existing) return undefined;
    // Promote to most-recently used
    this.store.delete(key);
    this.store.set(key, existing);
    return existing;
  }

  set(key: string, value: MeasuredSubRow): this {
    if (this.store.has(key)) {
      this.store.delete(key);
    } else if (this.store.size >= this.maxEntries) {
      const oldest = this.store.keys().next();
      if (!oldest.done) {
        this.store.delete(oldest.value);
      }
    }
    this.store.set(key, value);
    return this;
  }

  getHeight(key: string, fallback = MSG_ROW_ESTIMATE_PX): number {
    const entry = this.get(key);
    return entry && Number.isFinite(entry.height) && entry.height > 0 ? entry.height : fallback;
  }

  delete(key: string): boolean {
    return this.store.delete(key);
  }

  clear(): void {
    this.store.clear();
  }
}

/** Shared global height LRU across mounted threads so thread switches stay 1-frame warm. */
export const sharedSubRowHeightLRU = new SubRowHeightLRU(SUBROW_HEIGHT_LRU_MAX);

export interface ShouldCullSubRowInput {
  index: number;
  totalCount: number;
  rowTop: number;
  rowBottom: number;
  viewportTop: number;
  viewportBottom: number;
  marginPx?: number;
  threshold?: number;
  disableCulling?: boolean;
  findInPageOpen?: boolean;
  atEndFreshOpen?: boolean;
  tailKeepCount?: number;
}

/**
 * Pure predicate deciding whether a sub-row at `index` should be culled to a fixed-height placeholder.
 * - Immediately returns `false` when `disableCulling` or `findInPageOpen` is true (1-frame full uncull).
 * - Immediately returns `false` when `totalCount <= threshold` (default 40).
 * - On `atEndFreshOpen`, mounts only the trailing `tailKeepCount` rows for <=16ms first-frame open.
 */
export function shouldCullSubRow(input: ShouldCullSubRowInput): boolean {
  if (input.disableCulling || input.findInPageOpen) {
    return false;
  }
  const threshold = input.threshold ?? SUBROW_CULL_THRESHOLD;
  if (input.totalCount <= threshold) {
    return false;
  }
  if (input.atEndFreshOpen) {
    const tailKeep = Math.max(1, input.tailKeepCount ?? SUBROW_TAIL_KEEP_COUNT);
    return input.index < input.totalCount - tailKeep;
  }
  const margin = input.marginPx ?? SUBROW_CULL_MARGIN_PX;
  const minVisible = input.viewportTop - margin;
  const maxVisible = input.viewportBottom + margin;
  return input.rowBottom < minVisible || input.rowTop > maxVisible;
}

export interface SubRowWindowItem {
  key: string;
  estimatedHeight?: number;
}

export interface SubRowWindowResult {
  startIndex: number;
  endIndex: number;
  totalHeight: number;
  topSpacerHeight: number;
  bottomSpacerHeight: number;
  offsets: number[];
  heights: number[];
  cullingActive: boolean;
}

/**
 * Computes the visible sub-row slice and exact spacer heights using cached LRU heights
 * and `MSG_ROW_ESTIMATE_PX` (240px) fallback. Guarantees bounded active DOM nodes.
 */
export function computeSubRowWindow(params: {
  items: ReadonlyArray<SubRowWindowItem>;
  scrollTop: number;
  viewportHeight: number;
  marginPx?: number;
  threshold?: number;
  disableCulling?: boolean;
  findInPageOpen?: boolean;
  atEndFreshOpen?: boolean;
  tailKeepCount?: number;
  lru?: SubRowHeightLRU;
}): SubRowWindowResult {
  const {
    items,
    scrollTop,
    viewportHeight,
    marginPx = SUBROW_CULL_MARGIN_PX,
    threshold = SUBROW_CULL_THRESHOLD,
    disableCulling = false,
    findInPageOpen = false,
    atEndFreshOpen = false,
    tailKeepCount = SUBROW_TAIL_KEEP_COUNT,
    lru = sharedSubRowHeightLRU,
  } = params;

  const totalCount = items.length;
  const offsets: number[] = [];
  const heights: number[] = [];

  let cursor = 0;
  for (let i = 0; i < totalCount; i += 1) {
    const item = items[i]!;
    const h = lru.getHeight(item.key, item.estimatedHeight ?? MSG_ROW_ESTIMATE_PX);
    offsets.push(cursor);
    heights.push(h);
    cursor += h;
  }

  const totalHeight = cursor;
  const cullingActive = !disableCulling && !findInPageOpen && totalCount > threshold;

  if (!cullingActive || totalCount === 0) {
    return {
      startIndex: 0,
      endIndex: Math.max(0, totalCount - 1),
      totalHeight,
      topSpacerHeight: 0,
      bottomSpacerHeight: 0,
      offsets,
      heights,
      cullingActive: false,
    };
  }

  if (atEndFreshOpen) {
    const keep = Math.min(totalCount, Math.max(1, tailKeepCount));
    const startIndex = Math.max(0, totalCount - keep);
    const endIndex = totalCount - 1;
    const topSpacerHeight = offsets[startIndex] ?? 0;
    return {
      startIndex,
      endIndex,
      totalHeight,
      topSpacerHeight,
      bottomSpacerHeight: 0,
      offsets,
      heights,
      cullingActive: true,
    };
  }

  const viewportTop = Math.max(0, scrollTop);
  const viewportBottom = viewportTop + Math.max(1, viewportHeight);

  let startIndex = -1;
  let endIndex = -1;

  for (let i = 0; i < totalCount; i += 1) {
    const rowTop = offsets[i]!;
    const rowBottom = rowTop + heights[i]!;
    const culled = shouldCullSubRow({
      index: i,
      totalCount,
      rowTop,
      rowBottom,
      viewportTop,
      viewportBottom,
      marginPx,
      threshold,
      disableCulling: false,
      findInPageOpen: false,
      atEndFreshOpen: false,
    });
    if (!culled) {
      if (startIndex === -1) startIndex = i;
      endIndex = i;
    } else if (startIndex !== -1 && rowTop > viewportBottom + marginPx) {
      break;
    }
  }

  if (startIndex === -1 || endIndex === -1) {
    // Fallback to nearest row around scrollTop so viewport is never blank
    let nearest = 0;
    for (let i = 0; i < totalCount; i += 1) {
      if (offsets[i]! + heights[i]! >= viewportTop) {
        nearest = i;
        break;
      }
      nearest = i;
    }
    startIndex = Math.max(0, nearest - 2);
    endIndex = Math.min(totalCount - 1, nearest + 6);
  }

  const topSpacerHeight = offsets[startIndex] ?? 0;
  const renderedBottom = (offsets[endIndex] ?? 0) + (heights[endIndex] ?? 0);
  const bottomSpacerHeight = Math.max(0, totalHeight - renderedBottom);

  return {
    startIndex,
    endIndex,
    totalHeight,
    topSpacerHeight,
    bottomSpacerHeight,
    offsets,
    heights,
    cullingActive: true,
  };
}

export interface UseFindInPageUncullOptions {
  disabled?: boolean;
}

export interface UseFindInPageUncullResult {
  findInPageOpen: boolean;
  openFindInPage: () => void;
  closeFindInPage: () => void;
}

/**
 * Listens for native find-in-page triggers (`⌘F` / `Ctrl+F` and `beforematch`)
 * and immediately flips `findInPageOpen = true` so culled sub-rows expand within 1 frame.
 */
export function useFindInPageUncull(
  options: UseFindInPageUncullOptions = {},
): UseFindInPageUncullResult {
  const { disabled = false } = options;
  const [findInPageOpen, setFindInPageOpen] = React.useState(false);

  const openFindInPage = React.useCallback(() => {
    setFindInPageOpen(true);
  }, []);

  const closeFindInPage = React.useCallback(() => {
    setFindInPageOpen(false);
  }, []);

  React.useEffect(() => {
    if (disabled || typeof window === "undefined" || typeof document === "undefined") {
      return;
    }

    const onKeyDown = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && !event.altKey && event.key.toLowerCase() === "f") {
        setFindInPageOpen(true);
        return;
      }
      if (event.key === "Escape") {
        setFindInPageOpen(false);
      }
    };

    const onBeforeMatch = () => {
      setFindInPageOpen(true);
    };

    window.addEventListener("keydown", onKeyDown, true);
    document.addEventListener("beforematch", onBeforeMatch, true);

    return () => {
      window.removeEventListener("keydown", onKeyDown, true);
      document.removeEventListener("beforematch", onBeforeMatch, true);
    };
  }, [disabled]);

  return {
    findInPageOpen: disabled ? false : findInPageOpen,
    openFindInPage,
    closeFindInPage,
  };
}

export interface UseSubRowViewportCullerOptions {
  items: ReadonlyArray<SubRowWindowItem>;
  scrollContainerRef?: React.RefObject<HTMLElement | null>;
  disableCulling?: boolean;
  atEndFreshOpen?: boolean;
  marginPx?: number;
  threshold?: number;
  tailKeepCount?: number;
  viewportHeightFallback?: number;
  initialScrollTop?: number;
  lru?: SubRowHeightLRU;
}

export interface UseSubRowViewportCullerResult {
  windowState: SubRowWindowResult;
  findInPageOpen: boolean;
  openFindInPage: () => void;
  closeFindInPage: () => void;
  measureRow: (key: string, height: number, width?: number, bottomOffset?: number) => void;
  getRowIntrinsicStyle: (key: string, estimatedHeight?: number) => React.CSSProperties;
}

/**
 * React hook powering 60fps sub-row viewport culling inside long assistant turns:
 * - Layer 1: CSS `content-visibility: auto` + `contain-intrinsic-size: auto <height>px`
 * - Layer 2: JS window culling with ±400px margin + 20,000-entry height LRU
 * - Layer 3: 1-frame full uncull on `⌘F` / `beforematch` / `disableCulling`
 */
export function useSubRowViewportCuller(
  options: UseSubRowViewportCullerOptions,
): UseSubRowViewportCullerResult {
  const {
    items,
    scrollContainerRef,
    disableCulling = false,
    atEndFreshOpen = false,
    marginPx = SUBROW_CULL_MARGIN_PX,
    threshold = SUBROW_CULL_THRESHOLD,
    tailKeepCount = SUBROW_TAIL_KEEP_COUNT,
    viewportHeightFallback = 720,
    initialScrollTop = 0,
    lru = sharedSubRowHeightLRU,
  } = options;

  const { findInPageOpen, openFindInPage, closeFindInPage } = useFindInPageUncull({
    disabled: disableCulling,
  });

  const [scrollMetrics, setScrollMetrics] = React.useState<{
    scrollTop: number;
    viewportHeight: number;
    hasScrolled: boolean;
  }>(() => ({
    scrollTop: initialScrollTop,
    viewportHeight: viewportHeightFallback,
    hasScrolled: false,
  }));

  const [measureVersion, setMeasureVersion] = React.useState(0);

  React.useEffect(() => {
    const container = scrollContainerRef?.current;
    if (!container) return;

    const syncMetrics = (markScrolled: boolean) => {
      const nextTop = container.scrollTop;
      const nextHeight =
        container.clientHeight > 0 ? container.clientHeight : viewportHeightFallback;
      setScrollMetrics((prev) => {
        if (
          prev.scrollTop === nextTop &&
          prev.viewportHeight === nextHeight &&
          (!markScrolled || prev.hasScrolled)
        ) {
          return prev;
        }
        return {
          scrollTop: nextTop,
          viewportHeight: nextHeight,
          hasScrolled: prev.hasScrolled || markScrolled,
        };
      });
    };

    syncMetrics(false);
    const onScroll = () => syncMetrics(true);
    container.addEventListener("scroll", onScroll, { passive: true });

    const ro =
      typeof ResizeObserver !== "undefined" ? new ResizeObserver(() => syncMetrics(false)) : null;
    ro?.observe(container);

    return () => {
      container.removeEventListener("scroll", onScroll);
      ro?.disconnect();
    };
  }, [scrollContainerRef, viewportHeightFallback]);

  const measureRow = React.useCallback(
    (key: string, height: number, width = 0, bottomOffset = 0) => {
      if (!Number.isFinite(height) || height <= 0) return;
      const prev = lru.get(key);
      if (prev && Math.abs(prev.height - height) < 1 && Math.abs(prev.width - width) < 1) {
        return;
      }
      lru.set(key, {
        width,
        height: Math.round(height),
        lastBottomOffset: bottomOffset,
        viewportW: typeof window !== "undefined" ? window.innerWidth : 0,
        viewportH: typeof window !== "undefined" ? window.innerHeight : viewportHeightFallback,
      });
      setMeasureVersion((v) => v + 1);
    },
    [lru, viewportHeightFallback],
  );

  const getRowIntrinsicStyle = React.useCallback(
    (key: string, estimatedHeight = MSG_ROW_ESTIMATE_PX): React.CSSProperties => {
      const h = lru.getHeight(key, estimatedHeight);
      return {
        contentVisibility: "auto",
        containIntrinsicSize: `auto ${h}px`,
      };
    },
    [lru],
  );

  const windowState = React.useMemo(() => {
    void measureVersion;
    return computeSubRowWindow({
      items,
      scrollTop: scrollMetrics.scrollTop,
      viewportHeight: scrollMetrics.viewportHeight,
      marginPx,
      threshold,
      disableCulling,
      findInPageOpen,
      atEndFreshOpen: atEndFreshOpen && !scrollMetrics.hasScrolled,
      tailKeepCount,
      lru,
    });
  }, [
    items,
    scrollMetrics.scrollTop,
    scrollMetrics.viewportHeight,
    scrollMetrics.hasScrolled,
    marginPx,
    threshold,
    disableCulling,
    findInPageOpen,
    atEndFreshOpen,
    tailKeepCount,
    lru,
    measureVersion,
  ]);

  return {
    windowState,
    findInPageOpen,
    openFindInPage,
    closeFindInPage,
    measureRow,
    getRowIntrinsicStyle,
  };
}
