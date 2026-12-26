package aiwiring

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/internal/modules/ontology"
)

func TestApprovalImpactPreviewer_GracefulFallbacks(t *testing.T) {
	p := NewApprovalImpactPreviewer(func() *ontology.Service { return nil }, nil)

	// Missing namespace/action_type degrades gracefully without error.
	res, err := p.PreviewActionImpact(context.Background(), contracts.ApprovalImpactPreviewRequest{})
	if err != nil {
		t.Fatalf("unexpected error on missing action metadata: %v", err)
	}
	if res == nil || !res.Unavailable {
		t.Fatalf("expected Unavailable=true, got %+v", res)
	}

	// Nil ontology service degrades gracefully without error.
	res2, err := p.PreviewActionImpact(context.Background(), contracts.ApprovalImpactPreviewRequest{
		SpaceID:    "sp-1",
		Namespace:  "crm",
		ActionType: "close_deal",
	})
	if err != nil {
		t.Fatalf("unexpected error on inactive ontology service: %v", err)
	}
	if res2 == nil || !res2.Unavailable {
		t.Fatalf("expected Unavailable=true when ontology inactive, got %+v", res2)
	}
}

func TestExtractOntologyActionPreviewReq(t *testing.T) {
	req := contracts.HITLPermissionRequest{
		SpaceID: "sp-123",
		Payload: json.RawMessage(`{"org_id":"org-1","namespace":"erp","action_type":"approve_po","parameters":{"po_id":"PO-9"}}`),
	}
	parsed, ok := extractOntologyActionPreviewReq(req)
	if !ok {
		t.Fatalf("expected ontology action payload to be extracted")
	}
	if parsed.SpaceID != "sp-123" || parsed.Namespace != "erp" || parsed.ActionType != "approve_po" {
		t.Fatalf("unexpected parsed preview request: %+v", parsed)
	}
	if parsed.Parameters["po_id"] != "PO-9" {
		t.Fatalf("unexpected parameters: %+v", parsed.Parameters)
	}

	if _, ok := extractOntologyActionPreviewReq(contracts.HITLPermissionRequest{
		Payload: json.RawMessage(`{"tool":"kb_read"}`),
	}); ok {
		t.Fatalf("expected non-ontology payload to return ok=false")
	}
}

func TestNewPendingApprovalCanceller_NilSafe(t *testing.T) {
	if c := NewPendingApprovalCanceller(nil); c != nil {
		t.Fatalf("expected nil canceller for nil approvals service, got %T", c)
	}
}
