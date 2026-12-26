"use client";

/* @tone-ui-primitive */

/** Minimum interval between Mermaid re-compilations during token streaming. */
export const MERMAID_COMPILE_THROTTLE_MS = 250;

/** Smooth SVG FLIP morph duration for matched `data-id` elements. */
export const MERMAID_MORPH_DURATION_MS = 200;

/** Smooth deceleration curve matching ADR-0017 PR-08 spec. */
export const MERMAID_MORPH_EASING = "cubic-bezier(0.33, 1, 0.68, 1)";

/** Node count threshold above which morphing degrades to atomic swap. */
export const MERMAID_MORPH_MAX_NODES = 120;

export interface MermaidMorphOptions {
  reducedMotion?: boolean;
  maxNodes?: number;
  durationMs?: number;
  easing?: string;
}

export interface MermaidMorphResult {
  morphed: boolean;
  matchedNodes: number;
  totalNodes: number;
  skippedReason?: "empty" | "initial" | "reduced-motion" | "node-limit";
}

/** Extracts stable node identity (`data-id` preferred, falling back to `data-node-id` or `id`). */
export function extractMermaidNodeIdentity(element: Element): string | null {
  const dataId = element.getAttribute("data-id")?.trim();
  if (dataId) return dataId;
  const nodeId = element.getAttribute("data-node-id")?.trim();
  if (nodeId) return nodeId;
  const id = element.getAttribute("id")?.trim();
  return id || null;
}

/** Returns true when SVG morphing must degrade to an instant atomic replacement. */
export function shouldSkipMermaidMorph(
  nodeCount: number,
  reducedMotion: boolean,
  maxNodes = MERMAID_MORPH_MAX_NODES,
): boolean {
  return reducedMotion || nodeCount > maxNodes;
}

function collectIdentifiableNodes(root: ParentNode): Map<string, Element> {
  const map = new Map<string, Element>();
  const nodes = root.querySelectorAll("[data-id], [data-node-id], g.node[id], g.cluster[id]");
  for (const node of nodes) {
    const key = extractMermaidNodeIdentity(node);
    if (key && !map.has(key)) {
      map.set(key, node);
    }
  }
  return map;
}

function sanitizeSvgRoot(svgElement: Element): void {
  const dangerous = svgElement.querySelectorAll("script, foreignObject script");
  for (const el of dangerous) {
    el.remove();
  }
  const all = svgElement.querySelectorAll("*");
  for (const el of all) {
    for (const attr of Array.from(el.attributes)) {
      if (attr.name.toLowerCase().startsWith("on")) {
        el.removeAttribute(attr.name);
      }
    }
  }
}

function parseSvgMarkup(markup: string): SVGElement | null {
  const trimmed = markup.trim();
  if (!trimmed || typeof DOMParser === "undefined") return null;
  const parser = new DOMParser();
  const doc = parser.parseFromString(trimmed, "image/svg+xml");
  const svg = doc.querySelector("svg");
  if (!svg || doc.querySelector("parsererror")) {
    // Fallback to HTML parser for slightly loose inline SVG fragments
    const htmlDoc = parser.parseFromString(trimmed, "text/html");
    const fallbackSvg = htmlDoc.querySelector("svg");
    if (!fallbackSvg) return null;
    sanitizeSvgRoot(fallbackSvg);
    return fallbackSvg as unknown as SVGElement;
  }
  sanitizeSvgRoot(svg);
  return svg as unknown as SVGElement;
}

interface NodeGeometrySnapshot {
  x: number;
  y: number;
  transform: string;
}

function snapshotNodeGeometries(nodes: Map<string, Element>): Map<string, NodeGeometrySnapshot> {
  const snapshots = new Map<string, NodeGeometrySnapshot>();
  for (const [id, el] of nodes) {
    const rect =
      typeof (el as HTMLElement).getBoundingClientRect === "function"
        ? (el as HTMLElement).getBoundingClientRect()
        : { left: 0, top: 0 };
    snapshots.set(id, {
      x: rect.left,
      y: rect.top,
      transform: el.getAttribute("transform") ?? "",
    });
  }
  return snapshots;
}

/**
 * Replaces or smoothly morphs a Mermaid SVG inside `container`.
 * Matches elements by `data-id` and applies a `200ms cubic-bezier(0.33, 1, 0.68, 1)`
 * compositor transition unless `reducedMotion` is active or nodes exceed `MERMAID_MORPH_MAX_NODES` (120).
 */
export function morphMermaidSvg(
  container: HTMLElement,
  nextSvgMarkup: string,
  options: MermaidMorphOptions = {},
): MermaidMorphResult {
  const nextSvg = parseSvgMarkup(nextSvgMarkup);
  if (!nextSvg) {
    return { morphed: false, matchedNodes: 0, totalNodes: 0, skippedReason: "empty" };
  }

  const nextNodes = collectIdentifiableNodes(nextSvg);
  const totalNodes = nextNodes.size;
  const prevSvg = container.querySelector("svg");
  const reducedMotion = Boolean(options.reducedMotion);
  const maxNodes = options.maxNodes ?? MERMAID_MORPH_MAX_NODES;
  const durationMs = options.durationMs ?? MERMAID_MORPH_DURATION_MS;
  const easing = options.easing ?? MERMAID_MORPH_EASING;

  if (!prevSvg) {
    container.replaceChildren(nextSvg);
    return { morphed: false, matchedNodes: 0, totalNodes, skippedReason: "initial" };
  }

  if (shouldSkipMermaidMorph(totalNodes, reducedMotion, maxNodes)) {
    container.replaceChildren(nextSvg);
    return {
      morphed: false,
      matchedNodes: 0,
      totalNodes,
      skippedReason: reducedMotion ? "reduced-motion" : "node-limit",
    };
  }

  const prevNodes = collectIdentifiableNodes(prevSvg);
  const prevSnapshots = snapshotNodeGeometries(prevNodes);

  container.replaceChildren(nextSvg);

  let matchedNodes = 0;
  const animatedEls: SVGElement[] = [];

  for (const [id, nextEl] of nextNodes) {
    const prevGeom = prevSnapshots.get(id);
    if (!prevGeom) continue;
    matchedNodes += 1;

    const svgEl = nextEl as SVGElement;
    const nextRect =
      typeof svgEl.getBoundingClientRect === "function"
        ? svgEl.getBoundingClientRect()
        : { left: prevGeom.x, top: prevGeom.y };

    const dx = prevGeom.x - nextRect.left;
    const dy = prevGeom.y - nextRect.top;

    if (Math.abs(dx) > 0.5 || Math.abs(dy) > 0.5) {
      svgEl.style.transition = "none";
      svgEl.style.transform = `translate3d(${dx.toFixed(1)}px, ${dy.toFixed(1)}px, 0)`;
      animatedEls.push(svgEl);
    } else if (prevGeom.transform !== (svgEl.getAttribute("transform") ?? "")) {
      svgEl.style.transition = `opacity ${durationMs}ms ${easing}`;
      svgEl.style.opacity = "0.92";
      animatedEls.push(svgEl);
    }
  }

  if (animatedEls.length > 0 && typeof window !== "undefined") {
    const schedule =
      typeof window.requestAnimationFrame === "function"
        ? window.requestAnimationFrame.bind(window)
        : (cb: FrameRequestCallback) => window.setTimeout(() => cb(Date.now()), 0);

    schedule(() => {
      for (const el of animatedEls) {
        el.style.transition = `transform ${durationMs}ms ${easing}, opacity ${durationMs}ms ${easing}`;
        el.style.transform = "translate3d(0, 0, 0)";
        el.style.opacity = "1";
      }
      window.setTimeout(() => {
        for (const el of animatedEls) {
          el.style.transition = "";
          el.style.transform = "";
          el.style.opacity = "";
        }
      }, durationMs + 20);
    });
  }

  return {
    morphed: matchedNodes > 0,
    matchedNodes,
    totalNodes,
  };
}

export interface MermaidThrottleScheduler {
  schedule: (source: string) => void;
  flush: () => void;
  cancel: () => void;
}

/**
 * Leading + trailing `250ms` throttle for Mermaid diagram re-compilation during streaming.
 */
export function createMermaidThrottleScheduler(
  compile: (source: string) => void,
  throttleMs = MERMAID_COMPILE_THROTTLE_MS,
  nowFn: () => number = () => Date.now(),
): MermaidThrottleScheduler {
  let lastRunAt = -Infinity;
  let pendingSource: string | null = null;
  let timerId: ReturnType<typeof setTimeout> | null = null;

  const clearTimer = () => {
    if (timerId !== null) {
      clearTimeout(timerId);
      timerId = null;
    }
  };

  const runPending = () => {
    clearTimer();
    if (pendingSource === null) return;
    const src = pendingSource;
    pendingSource = null;
    lastRunAt = nowFn();
    compile(src);
  };

  return {
    schedule(source: string) {
      const elapsed = nowFn() - lastRunAt;
      if (elapsed >= throttleMs && timerId === null) {
        lastRunAt = nowFn();
        pendingSource = null;
        compile(source);
        return;
      }
      pendingSource = source;
      if (timerId === null) {
        const waitMs = Math.max(0, throttleMs - elapsed);
        timerId = setTimeout(runPending, waitMs);
      }
    },
    flush() {
      runPending();
    },
    cancel() {
      clearTimer();
      pendingSource = null;
    },
  };
}
