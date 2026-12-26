import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { after, before, describe, it } from "node:test";
import { fileURLToPath } from "node:url";

import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import type { ViteDevServer } from "vite";

import { createTestViteServer } from "./helpers/vite-test-server.ts";
import type * as SynergyCardMod from "../shell/SynergyApprovalCard.tsx";
import type * as ToneIRMod from "../shell/tone-ir.ts";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const WEB_ROOT = path.resolve(__dirname, "../..");

describe("Synergy Loop C ApprovalActionCard & Tone UI guardrails", () => {
  let server: ViteDevServer;
  let cardMod: typeof SynergyCardMod;
  let toneIrMod: typeof ToneIRMod;

  before(async () => {
    server = await createTestViteServer(WEB_ROOT);
    [cardMod, toneIrMod] = (await Promise.all([
      server.ssrLoadModule("/src/shell/SynergyApprovalCard.tsx"),
      server.ssrLoadModule("/src/shell/tone-ir.ts"),
    ])) as [typeof SynergyCardMod, typeof ToneIRMod];
  });

  after(async () => {
    await server?.close();
  });

  const sampleLoopCPayload = {
    schema_version: "tone.blocks/v1",
    title: "Update Northwind Quote Margin",
    description: "Lower margin from 18% to 16% for Q4 renewal.",
    blocks: [
      {
        id: "approval-apr-loopc-1",
        type: "ApprovalActionCard",
        title: "Update Northwind Quote Margin",
        description: "Lower margin from 18% to 16% for Q4 renewal.",
        riskLevel: "high",
        scope: ["tables:quotes", "row:q-101"],
        parameters: [
          { label: "margin_pct", value: "16%" },
          { label: "row_id", value: "q-101" },
        ],
        props: {
          approval_id: "apr-loopc-1",
          status: "pending",
          requested_by: "usr-alice",
          tool_name: "tables.update_row",
          allow_note: true,
          anti_self_approval: true,
          kb_citations: ["fdb://trade/kb/doc/doc-1"],
        },
      },
    ],
  };

  it("validates Loop C tone.blocks/v1 ApprovalActionCard payload and parses card data", () => {
    const validated = toneIrMod.validateToneIRProps(sampleLoopCPayload);
    assert.equal(validated.ok, true, validated.error);
    assert.equal(validated.doc?.nodes.length, 1);

    const parsed = cardMod.parseSynergyApprovalCardNode(validated.doc!.nodes[0]!);
    assert.equal(parsed.approvalId, "apr-loopc-1");
    assert.equal(parsed.riskLevel, "high");
    assert.equal(parsed.status, "pending");
    assert.equal(parsed.requestedBy, "usr-alice");
    assert.equal(parsed.toolName, "tables.update_row");
    assert.deepEqual(parsed.scope, ["tables:quotes", "row:q-101"]);
    assert.equal(parsed.parameters.length, 2);
    assert.deepEqual(parsed.kbCitations, ["fdb://trade/kb/doc/doc-1"]);
    assert.equal(parsed.antiSelfApproval, true);
  });

  it("renders interactive pending approval card for a non-requester reviewer", () => {
    const validated = toneIrMod.validateToneIRProps(sampleLoopCPayload);
    assert.equal(validated.ok, true);

    const html = renderToStaticMarkup(
      React.createElement(cardMod.SynergyApprovalCard, {
        node: validated.doc!.nodes[0]!,
        currentUserId: "usr-manager",
        zhLocale: false,
      }),
    );

    assert.match(html, /data-slot="synergy-approval-card"/);
    assert.match(html, /data-approval-id="apr-loopc-1"/);
    assert.match(html, /data-status="pending"/);
    assert.match(html, /data-anti-self-approval="false"/);
    assert.doesNotMatch(html, /data-slot="anti-self-approval-banner"/);
    assert.match(html, />Approve</);
    assert.match(html, />Reject</);
    assert.match(html, /tables\.update_row/);
    assert.match(html, /fdb:\/\/trade\/kb\/doc\/doc-1/);
  });

  it("enforces anti-self-approval display and disables actions when requester views own card", () => {
    const validated = toneIrMod.validateToneIRProps(sampleLoopCPayload);
    assert.equal(validated.ok, true);

    assert.equal(cardMod.isSelfApprovalBlocked("usr-alice", "usr-alice", true), true);
    assert.equal(cardMod.isSelfApprovalBlocked("usr-manager", "usr-alice", true), false);

    const html = renderToStaticMarkup(
      React.createElement(cardMod.SynergyApprovalCard, {
        node: validated.doc!.nodes[0]!,
        currentUserId: "usr-alice",
        zhLocale: true,
      }),
    );

    assert.match(html, /data-anti-self-approval="true"/);
    assert.match(html, /data-slot="anti-self-approval-banner"/);
    assert.match(html, /反自批保护/);
    assert.match(html, /<button[^>]*disabled=""[^>]*>.*批准执行<\/button>/);
    assert.match(html, /<button[^>]*disabled=""[^>]*>.*拒绝<\/button>/);
  });

  it("renders decided state cleanly without pending action buttons", () => {
    const html = renderToStaticMarkup(
      React.createElement(cardMod.SynergyApprovalCard, {
        data: {
          approvalId: "apr-loopc-2",
          title: "Publish SOP Update",
          description: "Publish Q4 pricing rule",
          riskLevel: "medium",
          status: "approved",
          requestedBy: "usr-alice",
          toolName: "kb.publish_doc",
          scope: ["kb:sop"],
          parameters: [{ label: "version", value: "v2" }],
          kbCitations: [],
          decidedBy: "usr-manager",
          decisionNote: "Verified against finance sheet",
          allowNote: true,
          antiSelfApproval: true,
        },
        currentUserId: "usr-alice",
        zhLocale: false,
      }),
    );

    assert.match(html, /data-status="approved"/);
    assert.match(html, /Approved/);
    assert.match(html, /usr-manager/);
    assert.match(html, /Verified against finance sheet/);
    assert.doesNotMatch(html, /<textarea/);
  });

  it("validates rejection reason when requireReasonOnReject is enabled", () => {
    assert.equal(
      cardMod.validateDecisionReason("reject", "   ", true, false),
      "Please provide a reason when rejecting.",
    );
    assert.equal(
      cardMod.validateDecisionReason("reject", "   ", true, true),
      "拒绝审批时请填写原因说明。",
    );
    assert.equal(cardMod.validateDecisionReason("reject", "Margin too low", true, false), null);
    assert.equal(cardMod.validateDecisionReason("approve", "", true, false), null);
  });

  it("enforces Tone UI v1.3 guardrails (zero #hex, zero @radix-ui, zero transition-all)", () => {
    const srcPath = path.join(WEB_ROOT, "src/shell/SynergyApprovalCard.tsx");
    const source = fs.readFileSync(srcPath, "utf8");

    assert.doesNotMatch(source, /#[0-9a-fA-F]{3,8}\b/, "must not contain hardcoded #hex colors");
    assert.doesNotMatch(source, /@radix-ui\//, "must not import @radix-ui");
    assert.doesNotMatch(source, /\btransition-all\b/, "must not use transition-all");
    assert.match(source, /var\(--tone-/, "must use Tone UI CSS custom properties");
  });
});
