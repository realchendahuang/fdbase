import assert from "node:assert/strict";
import { describe, it } from "node:test";

import {
  HUB_CONTEXT_MAX_BYTES,
  HubContextRegistry,
} from "../shell/context/hub-context-registry.ts";
import {
  buildNativeViewContextSnapshot,
  buildNativeViewFdbUri,
  resolveNativeViewKind,
} from "../shell/context/native-view-providers.ts";
import {
  createSseParserState,
  openHostEventStream,
  parseSseLines,
  validateSameOriginEventStreamPath,
} from "../shell/sse-event-stream.ts";

describe("HubContextRegistry & native view providers", () => {
  it("resolves all 5 native microkernel view kinds and builds canonical fdb:// URIs", () => {
    assert.equal(resolveNativeViewKind("spaces"), "kb");
    assert.equal(resolveNativeViewKind("tables"), "tables");
    assert.equal(resolveNativeViewKind("ontology"), "ontology");
    assert.equal(resolveNativeViewKind("workflows"), "workflows");
    assert.equal(resolveNativeViewKind("approvals"), "approvals");
    assert.equal(resolveNativeViewKind("unknown"), null);

    assert.equal(
      buildNativeViewFdbUri({ viewKind: "kb", spaceSlug: "ops", resourceId: "doc-1" }),
      "fdb://ops/vfs/file/doc-1",
    );
    assert.equal(
      buildNativeViewFdbUri({ viewKind: "tables", spaceSlug: "ops", resourceId: "tbl-2" }),
      "fdb://ops/tables/table/tbl-2",
    );
    assert.equal(
      buildNativeViewFdbUri({ viewKind: "ontology", spaceSlug: "ops", resourceId: "ent-3" }),
      "fdb://ops/ontology/entity/ent-3",
    );
    assert.equal(
      buildNativeViewFdbUri({ viewKind: "workflows", spaceSlug: "ops", resourceId: "wf-4" }),
      "fdb://ops/workflows/workflow/wf-4",
    );
    assert.equal(
      buildNativeViewFdbUri({ viewKind: "approvals", spaceSlug: "ops", resourceId: "ap-5" }),
      "fdb://ops/approvals/approval/ap-5",
    );
  });

  it("selects highest-priority provider and cleans up on dispose", () => {
    const reg = new HubContextRegistry();
    assert.equal(reg.getActiveViewContext(), null);

    const disposeLow = reg.registerProvider({
      providerId: "native.kb",
      priority: 10,
      getContext: () =>
        buildNativeViewContextSnapshot({
          viewKind: "kb",
          spaceSlug: "default",
          title: "Living KB",
        }),
    });

    const disposeHigh = reg.registerProvider({
      providerId: "native.tables",
      priority: 50,
      getContext: () =>
        buildNativeViewContextSnapshot({
          viewKind: "tables",
          spaceSlug: "default",
          resourceId: "orders",
          title: "Orders Table",
        }),
    });

    assert.equal(reg.getActiveViewContext()?.viewKind, "tables");
    assert.equal(reg.getActiveViewContext()?.resourceUri, "fdb://default/tables/table/orders");

    disposeHigh();
    assert.equal(reg.getActiveViewContext()?.viewKind, "kb");

    disposeLow();
    assert.equal(reg.getActiveViewContext(), null);
  });

  it("redacts sensitive secret keys recursively and truncates payloads over 8 KiB", () => {
    const reg = new HubContextRegistry();

    // 1. Recursive secret key redaction on normal-size snapshot
    const disposeRedaction = reg.registerProvider({
      providerId: "native.secret-test",
      priority: 10,
      getContext: () => ({
        viewKind: "kb",
        spaceSlug: "sec",
        resourceUri: "fdb://sec/vfs/file/notes",
        title: "Security Notes",
        schemaHint: {
          apiKey: "sk-live-secret",
          nested: {
            access_token: "tok-123",
            safeLabel: "ok",
          },
          authorization: "Bearer abc",
          password: "hunter2",
        },
      }),
    });

    const redactedSnap = reg.getActiveViewContext();
    assert.ok(redactedSnap);
    assert.equal(redactedSnap.schemaHint?.apiKey, "[REDACTED]");
    assert.equal(redactedSnap.schemaHint?.authorization, "[REDACTED]");
    assert.equal(redactedSnap.schemaHint?.password, "[REDACTED]");
    const nested = redactedSnap.schemaHint?.nested as Record<string, unknown> | undefined;
    assert.equal(nested?.access_token, "[REDACTED]");
    assert.equal(nested?.safeLabel, "ok");
    disposeRedaction();

    // 2. Payload > 8 KiB truncation
    const hugeSummary = "x".repeat(HUB_CONTEXT_MAX_BYTES + 2048);
    reg.registerProvider({
      providerId: "native.oversize-test",
      priority: 20,
      getContext: () => ({
        viewKind: "kb",
        spaceSlug: "sec",
        resourceUri: "fdb://sec/vfs/file/huge",
        title: "Huge Notes",
        selectionSummary: hugeSummary,
      }),
    });

    const truncatedSnap = reg.getActiveViewContext();
    assert.ok(truncatedSnap);
    assert.equal(truncatedSnap.truncated, true);
    const serializedBytes = new TextEncoder().encode(JSON.stringify(truncatedSnap)).length;
    assert.ok(serializedBytes <= HUB_CONTEXT_MAX_BYTES);
  });
});

describe("Same-origin SSE event stream helper", () => {
  it("validates same-origin /api/v1/ paths and rejects external URLs or traversal", () => {
    assert.equal(
      validateSameOriginEventStreamPath("/api/v1/agent/runs/run-1/events"),
      "/api/v1/agent/runs/run-1/events",
    );
    assert.throws(() => validateSameOriginEventStreamPath("https://evil.example/api/v1/events"));
    assert.throws(() => validateSameOriginEventStreamPath("//evil.example/api/v1/events"));
    assert.throws(() => validateSameOriginEventStreamPath("/api/v1/agent/../secret"));
  });

  it("parses multi-line SSE frames and streams them via openHostEventStream", async () => {
    const parserState = createSseParserState();
    const events = parseSseLines(
      'id: 42\nevent: token\ndata: {"delta":"hello"}\n\nevent: done\ndata: ok\n\n'.split("\n"),
      parserState,
    );
    assert.equal(events.length, 2);
    assert.equal(events[0]?.id, "42");
    assert.equal(events[0]?.event, "token");
    assert.equal(events[0]?.data, '{"delta":"hello"}');
    assert.equal(events[1]?.event, "done");

    const received: Array<{ event: string; data: string }> = [];
    const encoder = new TextEncoder();
    const mockFetch: typeof fetch = async () =>
      new Response(
        new ReadableStream({
          start(controller) {
            controller.enqueue(encoder.encode("event: delta\ndata: hi\n\n"));
            controller.enqueue(encoder.encode("event: done\ndata: {}\n\n"));
            controller.close();
          },
        }),
        { status: 200, headers: { "Content-Type": "text/event-stream" } },
      );

    await new Promise<void>((resolveDone, rejectDone) => {
      openHostEventStream("/api/v1/agent/runs/r1/events", {
        fetchImpl: mockFetch,
        onFrame(ev) {
          received.push({ event: ev.event, data: ev.data });
        },
        onClose() {
          resolveDone();
        },
        onError(err) {
          rejectDone(err);
        },
      });
    });

    assert.deepEqual(received, [
      { event: "delta", data: "hi" },
      { event: "done", data: "{}" },
    ]);
  });
});
