package synergy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/fdbase/fdbase/server/internal/api/httpx"
	"github.com/fdbase/fdbase/server/internal/core/auth"
	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

const maxSynergyRequestBodyBytes = 1 << 20 // 1 MiB

// ThreadToKBRequest is the HTTP JSON payload for POST /api/v1/synergy/thread-to-kb.
type ThreadToKBRequest struct {
	OrgID          string   `json:"org_id,omitempty"`
	SpaceID        string   `json:"space_id"`
	SpaceSlug      string   `json:"space_slug,omitempty"`
	ConversationID string   `json:"conversation_id"`
	RootMessageID  int64    `json:"root_message_id"`
	CallerUserID   string   `json:"caller_user_id,omitempty"`
	Title          string   `json:"title,omitempty"`
	RelPath        string   `json:"rel_path,omitempty"`
	Summary        string   `json:"summary,omitempty"`
	ReviewerIDs    []string `json:"reviewer_ids,omitempty"`
	Tags           []string `json:"tags,omitempty"`
	MaxMessages    int      `json:"max_messages,omitempty"`
}

// ThreadToKBResponse is the HTTP JSON response for POST /api/v1/synergy/thread-to-kb.
type ThreadToKBResponse struct {
	FileID            string `json:"file_id"`
	DocURI            string `json:"doc_uri"`
	RelPath           string `json:"rel_path"`
	Title             string `json:"title"`
	Status            string `json:"status"`
	SourceURI         string `json:"source_uri"`
	ACLLevel          string `json:"acl_level"`
	VersionNo         int    `json:"version_no"`
	MessageCount      int    `json:"message_count"`
	ChannelVisibility string `json:"channel_visibility"`
}

// ProposedActionPayload describes a write or high-risk tool action proposed by inline @Agent.
type ProposedActionPayload struct {
	ToolName         string         `json:"tool_name"`
	Title            string         `json:"title,omitempty"`
	Description      string         `json:"description,omitempty"`
	Mode             string         `json:"mode"`
	RiskLevel        string         `json:"risk_level,omitempty"`
	RequiresApproval bool           `json:"requires_approval,omitempty"`
	Kind             string         `json:"kind,omitempty"`
	Scope            []string       `json:"scope,omitempty"`
	Parameters       map[string]any `json:"parameters,omitempty"`
}

// AgentExecuteRequest is the HTTP JSON payload for POST /api/v1/synergy/agent-execute.
type AgentExecuteRequest struct {
	OrgID           string                 `json:"org_id,omitempty"`
	SpaceID         string                 `json:"space_id"`
	SpaceSlug       string                 `json:"space_slug,omitempty"`
	ConversationID  string                 `json:"conversation_id"`
	RootMessageID   int64                  `json:"root_message_id,omitempty"`
	CallerUserID    string                 `json:"caller_user_id,omitempty"`
	AgentSlug       string                 `json:"agent_slug,omitempty"`
	Prompt          string                 `json:"prompt"`
	CollectionSlugs []string               `json:"collection_slugs,omitempty"`
	TableSlug       string                 `json:"table_slug,omitempty"`
	TopK            int                    `json:"top_k,omitempty"`
	ExtraPrincipals []string               `json:"extra_principals,omitempty"`
	ProposedAction  *ProposedActionPayload `json:"proposed_action,omitempty"`
}

// ApprovalSummary describes a created L1 HITL approval request.
type ApprovalSummary struct {
	ApprovalID  string `json:"approval_id"`
	Status      string `json:"status"`
	Kind        string `json:"kind"`
	RiskLevel   string `json:"risk_level"`
	RequestedBy string `json:"requested_by"`
	ExpiresAt   string `json:"expires_at,omitempty"`
}

// TableHitSummary mirrors a grounded table row hit in Loop C responses.
type TableHitSummary struct {
	TableSlug string         `json:"table_slug"`
	RowID     string         `json:"row_id"`
	Summary   string         `json:"summary"`
	Fields    map[string]any `json:"fields,omitempty"`
}

// AgentExecuteResponse is the HTTP JSON response for POST /api/v1/synergy/agent-execute.
type AgentExecuteResponse struct {
	ChannelVisibility  string                      `json:"channel_visibility"`
	CallerPrincipals   []string                    `json:"caller_principals"`
	KBHits             []contracts.EffectiveKBHit  `json:"kb_hits"`
	TableHits          []TableHitSummary           `json:"table_hits,omitempty"`
	RequiresApproval   bool                        `json:"requires_approval"`
	Approval           *ApprovalSummary            `json:"approval,omitempty"`
	ApprovalCardToneIR json.RawMessage             `json:"approval_card_tone_ir,omitempty"`
	PostedMessage      *contracts.PostedMessageRef `json:"posted_message,omitempty"`
}

// Service defines the Layer 2 contract implemented by synergy orchestrators/adapters.
// Keeping this interface local to internal/api/synergy avoids importing internal/compose/*
// or internal/modules/* in accordance with Layer 1/2 architecture boundaries.
type Service interface {
	DistillThreadToKB(ctx context.Context, req ThreadToKBRequest) (*ThreadToKBResponse, error)
	ExecuteInlineAgent(ctx context.Context, req AgentExecuteRequest) (*AgentExecuteResponse, error)
}

type routeConfig struct {
	authSvc *auth.Service
}

// RouteOption configures RegisterSynergyRoutes.
type RouteOption func(*routeConfig)

// WithAuthService enforces authenticated space read/write permissions when provided.
func WithAuthService(authSvc *auth.Service) RouteOption {
	return func(cfg *routeConfig) {
		cfg.authSvc = authSvc
	}
}

// RegisterSynergyRoutes mounts the Synergy Loop A and Loop C HTTP endpoints onto mux.
func RegisterSynergyRoutes(mux *http.ServeMux, svc Service, opts ...RouteOption) {
	if mux == nil {
		return
	}
	var cfg routeConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	mux.HandleFunc("/api/v1/synergy/thread-to-kb", func(w http.ResponseWriter, r *http.Request) {
		handleThreadToKB(w, r, svc, cfg.authSvc)
	})
	mux.HandleFunc("/api/v1/synergy/agent-execute", func(w http.ResponseWriter, r *http.Request) {
		handleAgentExecute(w, r, svc, cfg.authSvc)
	})
}

func handleThreadToKB(w http.ResponseWriter, r *http.Request, svc Service, authSvc *auth.Service) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		httpx.WriteCodedStatusError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	if svc == nil {
		httpx.WriteCodedStatusError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "synergy service unavailable")
		return
	}

	var req ThreadToKBRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}

	ctx := r.Context()
	req.OrgID = resolveOrgID(ctx, req.OrgID)
	req.CallerUserID = resolveCallerUserID(ctx, req.CallerUserID, authSvc)

	if strings.TrimSpace(req.SpaceID) == "" || strings.TrimSpace(req.ConversationID) == "" || req.RootMessageID <= 0 {
		httpx.WriteCodedStatusError(w, http.StatusBadRequest, "INVALID_INPUT", "space_id, conversation_id, and root_message_id (>0) are required")
		return
	}
	if authSvc != nil {
		if err := httpx.CheckSpacePermission(ctx, authSvc, req.SpaceID, auth.PermWrite); err != nil {
			httpx.WriteHumaOrPlainErr(w, err)
			return
		}
	}
	if strings.TrimSpace(req.CallerUserID) == "" {
		httpx.WriteCodedStatusError(w, http.StatusUnauthorized, "AUTH_UNAUTHORIZED", "authenticated user required")
		return
	}

	resp, err := svc.DistillThreadToKB(ctx, req)
	if err != nil {
		writeSynergyErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, resp)
}

func handleAgentExecute(w http.ResponseWriter, r *http.Request, svc Service, authSvc *auth.Service) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		httpx.WriteCodedStatusError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	if svc == nil {
		httpx.WriteCodedStatusError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "synergy service unavailable")
		return
	}

	var req AgentExecuteRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}

	ctx := r.Context()
	req.OrgID = resolveOrgID(ctx, req.OrgID)
	req.CallerUserID = resolveCallerUserID(ctx, req.CallerUserID, authSvc)

	if strings.TrimSpace(req.SpaceID) == "" || strings.TrimSpace(req.ConversationID) == "" || strings.TrimSpace(req.Prompt) == "" {
		httpx.WriteCodedStatusError(w, http.StatusBadRequest, "INVALID_INPUT", "space_id, conversation_id, and prompt are required")
		return
	}
	if authSvc != nil {
		if err := httpx.CheckSpacePermission(ctx, authSvc, req.SpaceID, auth.PermRead); err != nil {
			httpx.WriteHumaOrPlainErr(w, err)
			return
		}
	}
	if strings.TrimSpace(req.CallerUserID) == "" {
		httpx.WriteCodedStatusError(w, http.StatusUnauthorized, "AUTH_UNAUTHORIZED", "authenticated user required")
		return
	}

	resp, err := svc.ExecuteInlineAgent(ctx, req)
	if err != nil {
		writeSynergyErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Body == nil {
		httpx.WriteCodedStatusError(w, http.StatusBadRequest, "INVALID_INPUT", "request body is required")
		return false
	}
	defer r.Body.Close()
	limited := io.LimitReader(r.Body, maxSynergyRequestBodyBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		httpx.WriteCodedStatusError(w, http.StatusBadRequest, "INVALID_INPUT", "failed to read request body")
		return false
	}
	if len(raw) > maxSynergyRequestBodyBytes {
		httpx.WriteCodedStatusError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "request body exceeds 1 MiB limit")
		return false
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		httpx.WriteCodedStatusError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid JSON request body")
		return false
	}
	return true
}

func resolveOrgID(ctx context.Context, bodyOrgID string) string {
	if p, ok := auth.PrincipalFromContext(ctx); ok && strings.TrimSpace(p.Org.ID) != "" {
		return p.Org.ID
	}
	if trimmed := strings.TrimSpace(bodyOrgID); trimmed != "" {
		return trimmed
	}
	return httpx.DefaultOrgID
}

func resolveCallerUserID(ctx context.Context, bodyUserID string, authSvc *auth.Service) string {
	if uid := httpx.CurrentUserID(ctx); uid != "" {
		return uid
	}
	if authSvc != nil {
		return ""
	}
	if trimmed := strings.TrimSpace(bodyUserID); trimmed != "" {
		return trimmed
	}
	return httpx.DefaultLocalActorID
}

func writeSynergyErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, contracts.ErrSynergyInvalid):
		httpx.WriteCodedStatusError(w, http.StatusBadRequest, "INVALID_INPUT", err.Error())
	case errors.Is(err, contracts.ErrSynergyForbidden):
		httpx.WriteCodedStatusError(w, http.StatusForbidden, "FORBIDDEN", err.Error())
	case errors.Is(err, contracts.ErrSynergyNotFound):
		httpx.WriteCodedStatusError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
	case errors.Is(err, contracts.ErrSynergyConflict):
		httpx.WriteCodedStatusError(w, http.StatusConflict, "CONFLICT", err.Error())
	case errors.Is(err, extsdk.ErrEventDepthExceeded):
		httpx.WriteCodedStatusError(w, http.StatusTooManyRequests, "EVENT_DEPTH_EXCEEDED", err.Error())
	default:
		httpx.WriteRawErr(w, err)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
