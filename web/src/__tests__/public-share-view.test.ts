import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { afterEach, describe, it } from "node:test";
import { fileURLToPath } from "node:url";

import { ApiError, requestJSON } from "../lib/http.ts";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const WEB_ROOT = path.resolve(__dirname, "../..");
const SRC_DIR = path.join(WEB_ROOT, "src");

const ORIGINAL_FETCH = globalThis.fetch;

interface RecordedRequest {
  url: string;
  method: string;
  body?: unknown;
}

function installMockFetch(
  handler: (req: RecordedRequest) => { status?: number; body?: unknown },
): RecordedRequest[] {
  const recorded: RecordedRequest[] = [];
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url =
      typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    const method = (init?.method ?? "GET").toUpperCase();
    const body = typeof init?.body === "string" ? JSON.parse(init.body) : init?.body;
    const rec: RecordedRequest = { url, method, body };
    recorded.push(rec);
    const resp = handler(rec);
    const status = resp.status ?? 200;
    return {
      ok: status >= 200 && status < 300,
      status,
      headers: new Headers({ "content-type": "application/json" }),
      text: async () => (resp.body === undefined ? "" : JSON.stringify(resp.body)),
    } as Response;
  }) as typeof fetch;
  return recorded;
}

afterEach(() => {
  globalThis.fetch = ORIGINAL_FETCH;
});

describe("Public share_links HTTP contract via requestJSON", () => {
  it("fetches public share metadata and verifies password via /api/v1/public/shares/{token}", async () => {
    const recorded = installMockFetch((req) => {
      if (req.method === "GET" && req.url === "/api/v1/public/shares/tok_abc123") {
        return {
          status: 200,
          body: {
            target_type: "file",
            title: "Handbook.md",
            has_password: true,
            unlocked: false,
            allow_download: false,
            watermark: { enabled: true, text: "CONFIDENTIAL" },
            view_count: 1,
          },
        };
      }
      if (req.method === "POST" && req.url === "/api/v1/public/shares/tok_abc123/verify") {
        return {
          status: 200,
          body: { unlocked: true, expires_at: "2026-12-27T00:00:00Z" },
        };
      }
      return { status: 404, body: { code: "SHARE_LINK_NOT_FOUND", detail: "not found" } };
    });

    const meta = await requestJSON<{
      target_type: string;
      has_password: boolean;
      unlocked: boolean;
      allow_download: boolean;
      watermark: { enabled: boolean; text?: string };
    }>("/api/v1/public/shares/tok_abc123");

    assert.equal(meta.target_type, "file");
    assert.equal(meta.has_password, true);
    assert.equal(meta.unlocked, false);
    assert.equal(meta.allow_download, false);
    assert.equal(meta.watermark.enabled, true);
    assert.equal(meta.watermark.text, "CONFIDENTIAL");

    const verified = await requestJSON<{ unlocked: boolean }>(
      "/api/v1/public/shares/tok_abc123/verify",
      {
        method: "POST",
        body: JSON.stringify({ password: "SecretPassword!" }),
      },
    );
    assert.equal(verified.unlocked, true);
    assert.equal(recorded.length, 2);
    assert.deepEqual(recorded[1].body, { password: "SecretPassword!" });
  });

  it("surfaces 410 GONE and 429 RATE_LIMITED as typed ApiError statuses", async () => {
    installMockFetch((req) => {
      if (req.url.includes("gone_tok")) {
        return {
          status: 410,
          body: { code: "SHARE_LINK_GONE", detail: "share link revoked or expired" },
        };
      }
      return {
        status: 429,
        body: { code: "SHARE_LINK_RATE_LIMITED", detail: "too many attempts" },
      };
    });

    await assert.rejects(
      () => requestJSON("/api/v1/public/shares/gone_tok"),
      (err: unknown) => err instanceof ApiError && err.status === 410,
    );

    await assert.rejects(
      () =>
        requestJSON("/api/v1/public/shares/limited_tok/verify", {
          method: "POST",
          body: JSON.stringify({ password: "bad" }),
        }),
      (err: unknown) => err instanceof ApiError && err.status === 429,
    );
  });
});

describe("ShareLinkDialog & PublicShareView Tone UI v1.3 guardrails", () => {
  const dialogPath = path.join(SRC_DIR, "components/spaces/ShareLinkDialog.tsx");
  const viewPath = path.join(SRC_DIR, "components/PublicShareView.tsx");
  const files = [dialogPath, viewPath];

  it("enforces zero @radix-ui, zero #hex, zero transition-all, zero bare fetch(), and zero <12px text", () => {
    const bareFetchPattern = /\bfetch\s*\(/;
    const hexPattern = /#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{4}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})\b/;
    const forbiddenTransition = ["transition", "all"].join("-");
    const transitionAllPattern = new RegExp(`\\b${forbiddenTransition}\\b`);
    const radixPattern = /@radix-ui\//;
    const smallPxPattern = /text-\[(\d+(?:\.\d+)?)px\]/g;

    for (const file of files) {
      const content = fs.readFileSync(file, "utf8");
      const rel = path.relative(WEB_ROOT, file);

      assert.equal(radixPattern.test(content), false, `${rel} must not import @radix-ui`);
      assert.equal(hexPattern.test(content), false, `${rel} must not contain #hex color literals`);
      assert.equal(
        transitionAllPattern.test(content),
        false,
        `${rel} must not use ${forbiddenTransition}`,
      );
      assert.equal(bareFetchPattern.test(content), false, `${rel} must not call bare fetch()`);
      assert.match(content, /requestJSON/, `${rel} must use requestJSON from lib/http`);
      assert.match(content, /formatHumanError/, `${rel} must route errors through lib/human-error`);

      for (const match of content.matchAll(smallPxPattern)) {
        const px = Number.parseFloat(match[1]);
        assert.ok(px >= 12, `${rel} must not use font size < 12px (got ${match[0]})`);
      }
    }
  });

  it("enforces L0 form <= 4 fields in ShareLinkDialog.tsx", () => {
    const dialogSrc = fs.readFileSync(dialogPath, "utf8");
    const l0Fields = [...dialogSrc.matchAll(/data-l0-field="/g)];
    assert.ok(
      l0Fields.length >= 1 && l0Fields.length <= 4,
      `ShareLinkDialog L0 form must have 1..4 fields, got ${l0Fields.length}`,
    );
    assert.match(dialogSrc, /\/api\/v1\/spaces\/\$\{encodeURIComponent\(spaceSlug\)\}\/shares/);
  });

  it("enforces 410 GONE, password gate, watermark, allow_download gating, and zero internal ID leaks in PublicShareView.tsx", () => {
    const viewSrc = fs.readFileSync(viewPath, "utf8");
    assert.match(viewSrc, /err\.status === 410/);
    assert.match(viewSrc, /\/verify/);
    assert.match(viewSrc, /public-share-watermark/);
    assert.match(viewSrc, /allow_download/);
    assert.equal(/\borg_id\b|\bmount_path\b/.test(viewSrc), false);
  });
});
