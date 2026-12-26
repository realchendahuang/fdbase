package aiwiring

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/fdbase/fdbase/server/internal/core/approvals"
	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/internal/modules/ontology"
	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

const defaultWhatIfPreviewTimeout = 500 * time.Millisecond

type ontologyImpactPreviewer struct {
	resolveOntology  func() *ontology.Service
	resolveSpaceSlug func(ctx context.Context, spaceID string) string
}

// NewApprovalImpactPreviewer builds a Layer 4 compose adapter implementing Layer 2
// contracts.ApprovalImpactPreviewer on top of ontology.Service.SimulateScenario
// (read-only in-memory ScenarioOverlay, zero DB mutations).
func NewApprovalImpactPreviewer(
	resolveOntology func() *ontology.Service,
	resolveSpaceSlug func(ctx context.Context, spaceID string) string,
) contracts.ApprovalImpactPreviewer {
	return &ontologyImpactPreviewer{
		resolveOntology:  resolveOntology,
		resolveSpaceSlug: resolveSpaceSlug,
	}
}

func (d *Deps) impactPreviewer() contracts.ApprovalImpactPreviewer {
	if d == nil || d.ResolveOntology == nil {
		return nil
	}
	return NewApprovalImpactPreviewer(d.ResolveOntology, d.ResolveSpaceSlug)
}

func (p *ontologyImpactPreviewer) PreviewActionImpact(ctx context.Context, req contracts.ApprovalImpactPreviewRequest) (*contracts.ActionImpactPreview, error) {
	ns := strings.TrimSpace(req.Namespace)
	actType := strings.TrimSpace(req.ActionType)
	if ns == "" || actType == "" {
		return &contracts.ActionImpactPreview{
			Namespace:   ns,
			ActionType:  actType,
			Unavailable: true,
			Error:       "namespace and action_type are required for what-if preview",
		}, nil
	}
	if p == nil || p.resolveOntology == nil {
		return &contracts.ActionImpactPreview{
			Namespace:   ns,
			ActionType:  actType,
			Unavailable: true,
			Error:       "ontology service unavailable",
		}, nil
	}
	ont := p.resolveOntology()
	if ont == nil {
		return &contracts.ActionImpactPreview{
			Namespace:   ns,
			ActionType:  actType,
			Unavailable: true,
			Error:       "ontology service not active",
		}, nil
	}

	spaceSlug := strings.TrimSpace(req.SpaceSlug)
	if spaceSlug == "" && p.resolveSpaceSlug != nil && strings.TrimSpace(req.SpaceID) != "" {
		spaceSlug = strings.TrimSpace(p.resolveSpaceSlug(ctx, req.SpaceID))
	}

	simCtx, cancel := context.WithTimeout(ctx, defaultWhatIfPreviewTimeout)
	defer cancel()

	principal := extsdk.Principal{
		UserID:    strings.TrimSpace(req.UserID),
		OrgID:     strings.TrimSpace(req.OrgID),
		Role:      strings.TrimSpace(req.UserRole),
		SpaceSlug: spaceSlug,
	}

	res, err := ont.SimulateScenario(simCtx, strings.TrimSpace(req.SpaceID), spaceSlug, principal, ontology.ScenarioSimulateInput{
		Namespace: ns,
		Steps: []ontology.ScenarioActionStep{
			{
				ActionType: actType,
				Parameters: req.Parameters,
			},
		},
	})
	if err != nil {
		return &contracts.ActionImpactPreview{
			Namespace:   ns,
			ActionType:  actType,
			Valid:       false,
			Unavailable: true,
			Error:       err.Error(),
		}, err
	}

	preview := &contracts.ActionImpactPreview{
		Namespace:        res.Namespace,
		ActionType:       actType,
		Valid:            res.Valid,
		RequiresApproval: res.RequiresApproval,
		ApproverRoles:    append([]string(nil), res.ApproverRoles...),
		AffectedObjects:  len(res.OverlayDiff),
		DurationMicros:   res.DurationMicros,
	}
	for _, step := range res.Steps {
		for _, vf := range step.ValidationErrors {
			if msg := strings.TrimSpace(vf.Message); msg != "" {
				preview.ValidationErrors = append(preview.ValidationErrors, msg)
			}
		}
	}
	for _, item := range res.OverlayDiff {
		if len(item.Before) == 0 && len(item.After) == 0 {
			preview.Diffs = append(preview.Diffs, contracts.FieldDiffPreview{
				ObjectType: item.ObjectType,
				ObjectID:   item.ObjectID,
				Kind:       string(item.Kind),
			})
			continue
		}
		fieldSet := make(map[string]struct{}, len(item.Before)+len(item.After))
		for k := range item.Before {
			fieldSet[k] = struct{}{}
		}
		for k := range item.After {
			fieldSet[k] = struct{}{}
		}
		fields := make([]string, 0, len(fieldSet))
		for k := range fieldSet {
			fields = append(fields, k)
		}
		sort.Strings(fields)
		for _, field := range fields {
			preview.Diffs = append(preview.Diffs, contracts.FieldDiffPreview{
				ObjectType: item.ObjectType,
				ObjectID:   item.ObjectID,
				Kind:       string(item.Kind),
				Field:      field,
				Before:     item.Before[field],
				After:      item.After[field],
			})
		}
	}
	return preview, nil
}

type approvalsPendingCanceller struct {
	svc *approvals.Service
}

// NewPendingApprovalCanceller adapts core approvals.Service.CancelWithReason into the Layer 2
// contracts.PendingApprovalCanceller SPI used by runtime/agent Phase C Steer.
func NewPendingApprovalCanceller(svc *approvals.Service) contracts.PendingApprovalCanceller {
	if svc == nil {
		return nil
	}
	return &approvalsPendingCanceller{svc: svc}
}

func (c *approvalsPendingCanceller) CancelPendingApproval(ctx context.Context, approvalID, actor, reason string) error {
	if c == nil || c.svc == nil {
		return nil
	}
	_, err := c.svc.CancelWithReason(ctx, strings.TrimSpace(approvalID), strings.TrimSpace(actor), strings.TrimSpace(reason))
	return err
}

// extractOntologyActionPreviewReq parses optional ontology action metadata embedded inside a
// HITL approval request payload so BuildTierAHITLApproverWithPreview can attach a What-If diff.
func extractOntologyActionPreviewReq(req contracts.HITLPermissionRequest) (contracts.ApprovalImpactPreviewRequest, bool) {
	if len(req.Payload) == 0 {
		return contracts.ApprovalImpactPreviewRequest{}, false
	}
	var p struct {
		OrgID        string         `json:"org_id"`
		SpaceSlug    string         `json:"space_slug"`
		UserID       string         `json:"user_id"`
		UserRole     string         `json:"user_role"`
		DepartmentID string         `json:"department_id"`
		Namespace    string         `json:"namespace"`
		ActionType   string         `json:"action_type"`
		Parameters   map[string]any `json:"parameters"`
	}
	if err := json.Unmarshal(req.Payload, &p); err != nil {
		return contracts.ApprovalImpactPreviewRequest{}, false
	}
	ns := strings.TrimSpace(p.Namespace)
	actType := strings.TrimSpace(p.ActionType)
	if ns == "" || actType == "" {
		return contracts.ApprovalImpactPreviewRequest{}, false
	}
	return contracts.ApprovalImpactPreviewRequest{
		OrgID:        strings.TrimSpace(p.OrgID),
		SpaceID:      strings.TrimSpace(req.SpaceID),
		SpaceSlug:    strings.TrimSpace(p.SpaceSlug),
		UserID:       strings.TrimSpace(p.UserID),
		UserRole:     strings.TrimSpace(p.UserRole),
		DepartmentID: strings.TrimSpace(p.DepartmentID),
		Namespace:    ns,
		ActionType:   actType,
		Parameters:   p.Parameters,
	}, true
}
