package approvals

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	platformjobs "github.com/fdbase/fdbase/server/internal/platform/jobs"
)

// TestG_P0_03_CancelWithReason_DualModeSelfApproval_And_ZeroAllowAlwaysRatchet enforces ADR-0017
// Phase 0 gate G-P0-03:
//  1. CancelWithReason preserves status='cancelled' (zero DDL CHECK mutation), persists trimmed
//     reason in decision_note and audit_logs.detail.cancel_reason, and enqueues hitl_resume.
//  2. Enterprise self-approval and multi-approver OPC self-approval ALWAYS fail with ErrSelfApprovalForbidden (403);
//     solo OPC owner requires explicit SelfConfirmAck=true.
//  3. Core approvals contracts and source code contain ZERO `allow_always` global-bypass branches.
func TestG_P0_03_CancelWithReason_DualModeSelfApproval_And_ZeroAllowAlwaysRatchet(t *testing.T) {
	t.Run("static_zero_allow_always_ratchet", func(t *testing.T) {
		entries, err := os.ReadDir(".")
		if err != nil {
			t.Fatalf("read approvals dir: %v", err)
		}
		fset := token.NewFileSet()
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(".", name))
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			lower := strings.ToLower(string(raw))
			if strings.Contains(lower, "allow_always") || strings.Contains(lower, "allowalways") {
				t.Fatalf("SECURITY RATCHET (G-P0-03): forbidden allow_always bypass identifier found in %s", name)
			}
			f, err := parser.ParseFile(fset, name, raw, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", name, err)
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					ln := strings.ToLower(id.Name)
					if ln == "allowalways" || ln == "allow_always" {
						t.Fatalf("SECURITY RATCHET (G-P0-03): forbidden AST identifier %q in %s", id.Name, name)
					}
				}
				return true
			})
		}
	})

	fx := openIsolatedHITLPG(t)
	ctx := context.Background()
	svc := NewService(fx.pool, nil)

	t.Run("cancel_with_reason_preserves_check_constraint_and_writes_audit", func(t *testing.T) {
		// Verify L1 table CHECK constraint strictly rejects non-standard status like 'cancelled_by_steer'.
		reqCheck, err := svc.Create(ctx, CreateInput{
			OrgID:          fx.orgID,
			SpaceID:        fx.spacePublicID,
			Kind:           KindToolL3,
			ContextSummary: json.RawMessage(`{"title":"Verify status CHECK constraint"}`),
			RequestedBy:    fx.requesterID,
		})
		if err != nil {
			t.Fatalf("Create reqCheck: %v", err)
		}
		if _, err := fx.pool.Exec(ctx, `UPDATE approval_requests SET status = 'cancelled_by_steer' WHERE id = $1::uuid`, reqCheck.ID); err == nil {
			t.Fatalf("SECURITY: approval_requests.status CHECK constraint failed to reject 'cancelled_by_steer'")
		}

		// CancelWithReason(..., "  superseded_by_steer  ") keeps status='cancelled', writes decision_note & audit_logs.
		cancelled, err := svc.CancelWithReason(ctx, reqCheck.ID, fx.requesterID, "  superseded_by_steer  ")
		if err != nil {
			t.Fatalf("CancelWithReason failed: %v", err)
		}
		if cancelled.Status != StatusCancelled {
			t.Fatalf("Status = %q, want %q", cancelled.Status, StatusCancelled)
		}
		if cancelled.DecisionNote != "superseded_by_steer" {
			t.Fatalf("DecisionNote = %q, want %q", cancelled.DecisionNote, "superseded_by_steer")
		}

		reloaded, err := svc.Get(ctx, reqCheck.ID)
		if err != nil {
			t.Fatalf("Get cancelled approval: %v", err)
		}
		if reloaded.Status != StatusCancelled || reloaded.DecisionNote != "superseded_by_steer" {
			t.Fatalf("persisted row mismatch: status=%q note=%q", reloaded.Status, reloaded.DecisionNote)
		}

		// Verify audit_logs recorded approval.cancelled with detail.cancel_reason = "superseded_by_steer".
		var rawDetail []byte
		if err := fx.pool.QueryRow(ctx, `
			SELECT detail
			FROM audit_logs
			WHERE org_id = $1::uuid AND action = 'approval.cancelled' AND target_id = $2
			ORDER BY id DESC
			LIMIT 1
		`, fx.orgID, reqCheck.ID).Scan(&rawDetail); err != nil {
			t.Fatalf("query approval.cancelled audit_log: %v", err)
		}
		var detail map[string]any
		if err := json.Unmarshal(rawDetail, &detail); err != nil {
			t.Fatalf("unmarshal audit detail: %v", err)
		}
		if got := detail["cancel_reason"]; got != "superseded_by_steer" {
			t.Fatalf("audit detail.cancel_reason = %v, want %q (detail=%s)", got, "superseded_by_steer", string(rawDetail))
		}

		// Verify hitl_resume job was atomically enqueued in the same transaction.
		jobsList, err := platformjobs.ListJobs(ctx, fx.pool, platformjobs.ListFilter{
			Queue: platformjobs.QueueHITLResume,
			Limit: 50,
		})
		if err != nil {
			t.Fatalf("ListJobs: %v", err)
		}
		foundJob := false
		for _, j := range jobsList {
			if j.DedupeKey == "hitl_resume:"+reqCheck.ID {
				foundJob = true
				break
			}
		}
		if !foundJob {
			t.Fatalf("expected hitl_resume job enqueued for %s", reqCheck.ID)
		}

		// Legacy Cancel(ctx, id, actor) stays 100% backwards-compatible (empty decision_note, no cancel_reason).
		reqLegacy, err := svc.Create(ctx, CreateInput{
			OrgID:       fx.orgID,
			SpaceID:     fx.spacePublicID,
			Kind:        KindToolL3,
			RequestedBy: fx.requesterID,
		})
		if err != nil {
			t.Fatalf("Create reqLegacy: %v", err)
		}
		legacyCancelled, err := svc.Cancel(ctx, reqLegacy.ID, fx.requesterID)
		if err != nil {
			t.Fatalf("Cancel legacy failed: %v", err)
		}
		if legacyCancelled.Status != StatusCancelled || legacyCancelled.DecisionNote != "" {
			t.Fatalf("legacy Cancel mismatch: status=%q note=%q", legacyCancelled.Status, legacyCancelled.DecisionNote)
		}
	})

	t.Run("dual_mode_opc_and_enterprise_self_approval_ratchet", func(t *testing.T) {
		seedModeOrg := func(slug, mode string, addSecondAdmin bool) (orgID, ownerID, spaceID, approvalID string) {
			if err := fx.pool.QueryRow(ctx, `
				INSERT INTO organizations (slug, name, mode, base_currency, default_locale, default_timezone)
				VALUES ($1, $2, $3, 'USD', 'en', 'UTC')
				RETURNING id::text
			`, slug, "Ratchet "+slug, mode).Scan(&orgID); err != nil {
				t.Fatalf("seed org %s: %v", slug, err)
			}
			if err := fx.pool.QueryRow(ctx, `
				INSERT INTO users (org_id, username, email, display_name, role, status)
				VALUES ($1::uuid, $2, $3, 'Owner', 'owner', 'active')
				RETURNING id::text
			`, orgID, "ratchet_owner_"+slug, "ratchet_owner_"+slug+"@test.local").Scan(&ownerID); err != nil {
				t.Fatalf("seed owner %s: %v", slug, err)
			}
			if addSecondAdmin {
				if _, err := fx.pool.Exec(ctx, `
					INSERT INTO users (org_id, username, email, display_name, role, status)
					VALUES ($1::uuid, $2, $3, 'Admin2', 'admin', 'active')
				`, orgID, "ratchet_admin2_"+slug, "ratchet_admin2_"+slug+"@test.local"); err != nil {
					t.Fatalf("seed admin2 %s: %v", slug, err)
				}
			}
			if err := fx.pool.QueryRow(ctx, `
				INSERT INTO spaces (org_id, owner_id, kind, slug, name, mount_path)
				VALUES ($1::uuid, $2::uuid, 'team', $3, 'Space', $4)
				RETURNING id::text
			`, orgID, ownerID, "ratchet-sp-"+slug, "/tmp/fdbase-ratchet/"+slug).Scan(&spaceID); err != nil {
				t.Fatalf("seed space %s: %v", slug, err)
			}
			created, err := svc.Create(ctx, CreateInput{
				OrgID:          orgID,
				SpaceID:        spaceID,
				Kind:           KindGitWrite,
				ContextSummary: json.RawMessage(`{"title":"High risk ontology action","risk_level":"high"}`),
				RequestedBy:    ownerID,
			})
			if err != nil {
				t.Fatalf("create approval %s: %v", slug, err)
			}
			return orgID, ownerID, spaceID, created.ID
		}

		// 1. Enterprise solo owner MUST be blocked with ErrSelfApprovalForbidden even if SelfConfirmAck=true.
		_, entOwnerID, _, entApvID := seedModeOrg("ent-1", "enterprise", false)
		if _, err := svc.DecideWithOptions(ctx, entApvID, entOwnerID, DecisionApproved, "self", DecideOptions{SelfConfirmAck: true}); !errors.Is(err, ErrSelfApprovalForbidden) {
			t.Fatalf("enterprise self-approval err = %v, want ErrSelfApprovalForbidden", err)
		}

		// 2. OPC with 2 active approvers MUST be blocked with ErrSelfApprovalForbidden even if SelfConfirmAck=true.
		_, opc2OwnerID, _, opc2ApvID := seedModeOrg("opc-2", "opc", true)
		if _, err := svc.DecideWithOptions(ctx, opc2ApvID, opc2OwnerID, DecisionApproved, "self", DecideOptions{SelfConfirmAck: true}); !errors.Is(err, ErrSelfApprovalForbidden) {
			t.Fatalf("opc 2-approver self-approval err = %v, want ErrSelfApprovalForbidden", err)
		}

		// 3. OPC solo owner without SelfConfirmAck -> ErrSelfApprovalConfirmationRequired; with SelfConfirmAck -> approved.
		_, opc1OwnerID, _, opc1ApvID := seedModeOrg("opc-1", "opc", false)
		if _, err := svc.Decide(ctx, opc1ApvID, opc1OwnerID, DecisionApproved, "no-ack"); !errors.Is(err, ErrSelfApprovalConfirmationRequired) {
			t.Fatalf("opc solo owner without ack err = %v, want ErrSelfApprovalConfirmationRequired", err)
		}
		decided, err := svc.DecideWithOptions(ctx, opc1ApvID, opc1OwnerID, DecisionApproved, "confirmed", DecideOptions{SelfConfirmAck: true})
		if err != nil || decided.Status != StatusApproved {
			t.Fatalf("opc solo owner with SelfConfirmAck failed: status=%q err=%v", decided.Status, err)
		}
	})
}
