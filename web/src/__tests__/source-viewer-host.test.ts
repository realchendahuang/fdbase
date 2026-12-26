import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { after, before, describe, it } from "node:test";
import { fileURLToPath } from "node:url";

import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import type { ViteDevServer } from "vite";

import { createTestViteServer } from "./helpers/vite-test-server.ts";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const WEB_ROOT = path.resolve(__dirname, "../..");
const HOST_FILE = path.join(WEB_ROOT, "src/shell/SourceViewerHost.tsx");

let vite: ViteDevServer;

before(async () => {
  vite = await createTestViteServer(WEB_ROOT, { logLevel: "error" });
});

after(async () => {
  if (vite) {
    await vite.close();
  }
});

describe("SourceViewerHost — Tone UI v1.3 & HCI v2.0 static compliance", () => {
  const source = fs.readFileSync(HOST_FILE, "utf8");
  const lineCount = source.split("\n").length;

  it("stays <= 500 LOC with zero #hex, zero @radix-ui, zero transition-all, zero < 12px text, and zero inline isZh ?", () => {
    assert.ok(lineCount <= 500, `Expected <= 500 LOC, got ${lineCount}`);
    assert.equal(/#[0-9a-fA-F]{3,8}\b/.test(source), false, "Must not contain raw #hex colors");
    assert.equal(source.includes("@radix-ui"), false, "Must not import @radix-ui");
    assert.equal(source.includes("transition-all"), false, "Must not use transition-all");
    assert.equal(/text-\[(?:[0-9]|10|11)px\]/.test(source), false, "Must not use < 12px text");
    assert.equal(/\bisZh\s*\?/.test(source), false, "Must not add inline isZh ? ternaries");
  });
});

describe("SourceViewerHost — helpers, URL builder, BBox clamping, and store", () => {
  it("builds safe page-image URLs and rejects path traversal", async () => {
    const mod = await vite.ssrLoadModule("/src/shell/SourceViewerHost.tsx");

    assert.equal(
      mod.buildPageImageUrl("finance", "reports/q4.pdf", 3, 200),
      "/api/v1/spaces/finance/files/page-image?path=reports%2Fq4.pdf&page=3&dpi=200",
    );
    assert.equal(
      mod.buildPageImageUrl("eng", "docs/spec.pdf", 0, 999),
      "/api/v1/spaces/eng/files/page-image?path=docs%2Fspec.pdf&page=1&dpi=150",
    );
    assert.equal(mod.buildPageImageUrl("eng", "../secret.pdf", 1, 150), null);
    assert.equal(mod.buildPageImageUrl("../etc", "docs/a.pdf", 1, 150), null);
    assert.equal(mod.buildPageImageUrl("eng", "/etc/passwd", 1, 150), null);
  });

  it("clamps normalized BBox coordinates strictly into [0, 100]% bounds", async () => {
    const mod = await vite.ssrLoadModule("/src/shell/SourceViewerHost.tsx");

    const normal = mod.clampNormalizedBBox({ page: 2, x: 0.1, y: 0.2, w: 0.4, h: 0.15 });
    assert.deepEqual(normal, {
      page: 2,
      leftPct: 10,
      topPct: 20,
      widthPct: 40,
      heightPct: 15,
    });

    const clamped = mod.clampNormalizedBBox({ page: 1, x: 0.95, y: 0.96, w: 0.2, h: 0.2 });
    assert.ok(clamped);
    assert.ok(clamped.leftPct + clamped.widthPct <= 100.001);
    assert.ok(clamped.topPct + clamped.heightPct <= 100.001);

    assert.equal(mod.clampNormalizedBBox({ page: 1, x: 0.1, y: 0.2, w: 0, h: 0.1 }), null);
    assert.equal(mod.clampNormalizedBBox(null), null);
  });

  it("supports global openSourceViewer / closeSourceViewer store lifecycle", async () => {
    const mod = await vite.ssrLoadModule("/src/shell/SourceViewerHost.tsx");
    mod.closeSourceViewer();
    assert.equal(mod.getSourceViewerSnapshot().open, false);

    mod.openSourceViewer({
      spaceSlug: "eng",
      relPath: "docs/architecture.pdf",
      page: 4,
      snippet: "Zero-trust ACL intersection.",
    });
    assert.equal(mod.getSourceViewerSnapshot().open, true);
    assert.equal(mod.getSourceViewerSnapshot().target?.relPath, "docs/architecture.pdf");

    mod.closeSourceViewer();
    assert.equal(mod.getSourceViewerSnapshot().open, false);
    assert.equal(mod.getSourceViewerSnapshot().target, null);
  });
});

describe("SourceViewerHost — SSR rendering", () => {
  it("mounts SourceViewerHost safely under SSR without throwing", async () => {
    const { SourceViewerHost } = await vite.ssrLoadModule("/src/shell/SourceViewerHost.tsx");
    const { I18nProvider } = await vite.ssrLoadModule("/src/lib/i18n.tsx");

    const html = renderToStaticMarkup(
      React.createElement(
        I18nProvider,
        null,
        React.createElement(SourceViewerHost, {
          open: true,
          target: {
            spaceSlug: "finance",
            relPath: "reports/q4.pdf",
            page: 2,
            bbox: { page: 2, x: 0.12, y: 0.25, w: 0.5, h: 0.08 },
            snippet: "Operating margin rose to 24.5% in Q4.",
          },
          onClose: () => {},
        }),
      ),
    );
    assert.equal(typeof html, "string");
  });

  it("renders PDF page image with normalized BBox overlay and gap/fix action buttons", async () => {
    const { SourceViewerContent } = await vite.ssrLoadModule("/src/shell/SourceViewerHost.tsx");
    const { I18nProvider } = await vite.ssrLoadModule("/src/lib/i18n.tsx");

    const html = renderToStaticMarkup(
      React.createElement(
        I18nProvider,
        null,
        React.createElement(SourceViewerContent, {
          target: {
            spaceSlug: "finance",
            relPath: "reports/q4.pdf",
            title: "Q4 Financial Report",
            page: 2,
            totalPages: 12,
            dpi: 150,
            bbox: { page: 2, x: 0.12, y: 0.25, w: 0.5, h: 0.08 },
            snippet: "Operating margin rose to 24.5% in Q4.",
            citationLabel: "[1]",
          },
          onReportKnowledgeGap: () => {},
          onProposeFix: () => {},
          onOpenFullFile: () => {},
          showFooter: true,
        }),
      ),
    );

    assert.ok(
      html.includes(
        "/api/v1/spaces/finance/files/page-image?path=reports%2Fq4.pdf&amp;page=2&amp;dpi=150",
      ),
      "Expected page-image img src in SSR output",
    );
    assert.ok(html.includes("source-viewer-bbox-overlay"), "Expected BBox highlight overlay");
    assert.ok(html.includes("left:12%"), "Expected normalized BBox left percentage");
    assert.ok(html.includes("source-viewer-report-gap"), "Expected Report Knowledge Gap action");
    assert.ok(html.includes("source-viewer-propose-fix"), "Expected Propose Fix action");
  });

  it("gracefully renders text-snippet fallback when page-image returns 404 or source is non-PDF", async () => {
    const { SourceViewerContent } = await vite.ssrLoadModule("/src/shell/SourceViewerHost.tsx");
    const { I18nProvider } = await vite.ssrLoadModule("/src/lib/i18n.tsx");

    const pdf404Html = renderToStaticMarkup(
      React.createElement(
        I18nProvider,
        null,
        React.createElement(SourceViewerContent, {
          target: {
            spaceSlug: "finance",
            relPath: "reports/q4.pdf",
            page: 2,
            snippet: "Fallback snippet when refinery page-image returns 404.",
          },
          forceFallback: true,
          onReportKnowledgeGap: () => {},
          showFooter: true,
        }),
      ),
    );
    assert.ok(pdf404Html.includes("source-viewer-snippet-fallback"), "Expected 404 fallback view");
    assert.ok(
      pdf404Html.includes("Fallback snippet when refinery page-image returns 404."),
      "Expected cited snippet text on 404 fallback",
    );

    const mdHtml = renderToStaticMarkup(
      React.createElement(
        I18nProvider,
        null,
        React.createElement(SourceViewerContent, {
          target: {
            spaceSlug: "eng",
            relPath: "handbook/onboarding.md",
            page: 1,
            snippet: "All engineers complete security orientation during week one.",
          },
          onReportKnowledgeGap: () => {},
          showFooter: true,
        }),
      ),
    );
    assert.ok(mdHtml.includes("source-viewer-snippet-fallback"), "Expected non-PDF fallback view");
    assert.ok(
      mdHtml.includes("All engineers complete security orientation during week one."),
      "Expected cited snippet text",
    );
  });
});
