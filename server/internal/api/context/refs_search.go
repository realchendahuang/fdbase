package contextapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"

	"github.com/fdbase/fdbase/server/internal/api/httpx"
	"github.com/fdbase/fdbase/server/internal/core/auth"
	"github.com/fdbase/fdbase/server/internal/storage"
	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

const (
	ChannelVisibilityPrivate = "private"
	ChannelVisibilityPublic  = "public"
	ChannelVisibilitySpace   = "space"

	VisibilityScopeSpacePublic    = "space_public"
	VisibilityScopeCallerPrivate  = "caller_private"
	PublicChannelVisibilityNotice = "仅显示本空间全员可见的资料"

	defaultRefSearchLimit = 20
	maxRefSearchLimit     = 50
)

var validRefKinds = map[string]bool{
	"file":          true,
	"kb_doc":        true,
	"table":         true,
	"table_record":  true,
	"ontology_type": true,
	"ontology_obj":  true,
	"skill":         true,
	"command":       true,
	"plugin":        true,
	"agent":         true,
	"mcp":           true,
}

var queryPrefixKinds = []struct {
	prefix string
	kinds  []string
}{
	{prefix: "kb:", kinds: []string{"kb_doc", "file"}},
	{prefix: "table:", kinds: []string{"table", "table_record"}},
	{prefix: "obj:", kinds: []string{"ontology_obj", "ontology_type"}},
	{prefix: "skill:", kinds: []string{"skill"}},
	{prefix: "mcp:", kinds: []string{"mcp"}},
	{prefix: "agent:", kinds: []string{"agent"}},
}

// ContextRefItem represents a single normalized reference candidate returned by GET /api/v1/context/refs/search.
type ContextRefItem struct {
	ID                     string         `json:"id"`
	EntityID               string         `json:"entity_id"`
	Kind                   string         `json:"kind"`
	Label                  string         `json:"label"`
	Title                  string         `json:"title"`
	URI                    string         `json:"uri"`
	SpaceID                string         `json:"space_id,omitempty"`
	SpaceSlug              string         `json:"space_slug,omitempty"`
	Snippet                string         `json:"snippet,omitempty"`
	RestrictedFieldsMasked bool           `json:"restricted_fields_masked,omitempty"`
	Metadata               map[string]any `json:"metadata,omitempty"`
}

// RefSearchRequest is the Layer 2 contract input passed from the HTTP adapter to the compose service.
type RefSearchRequest struct {
	Query             string
	RawQuery          string
	SpaceSlug         string
	SpaceID           string
	ChannelVisibility string // normalized: "public" or "private"
	Kinds             []string
	Limit             int
	Principal         extsdk.Principal
}

// RefSearchResponse is the HTTP JSON response payload for GET /api/v1/context/refs/search.
type RefSearchResponse struct {
	Query             string           `json:"query"`
	SpaceSlug         string           `json:"space_slug"`
	ChannelVisibility string           `json:"channel_visibility"`
	VisibilityScope   string           `json:"visibility_scope"`
	VisibilityNotice  string           `json:"visibility_notice"`
	CallerPrincipals  []string         `json:"caller_principals"`
	Total             int              `json:"total"`
	Items             []ContextRefItem `json:"items"`
}

// RefSearchService decouples internal/api/context from internal/compose and internal/modules.
type RefSearchService interface {
	SearchRefs(ctx context.Context, req RefSearchRequest) (*RefSearchResponse, error)
}

// RefsSearchInput defines the Huma query parameters for GET /api/v1/context/refs/search.
type RefsSearchInput struct {
	Q                 string `query:"q"`
	SpaceSlug         string `query:"space_slug"`
	ChannelVisibility string `query:"channel_visibility" default:"private"`
	Kind              string `query:"kind"`
	Limit             int    `query:"limit" default:"20"`
}

// RefsSearchOutput wraps RefSearchResponse for Huma JSON serialization.
type RefsSearchOutput struct {
	Body RefSearchResponse
}

// Handler adapts RefSearchService to Huma HTTP routes while enforcing DECISIONS #20 downgrade.
type Handler struct {
	Auth    *auth.Service
	Store   storage.Store
	Service RefSearchService
}

var _ httpx.RouteRegistrar = (*Handler)(nil)

func (h *Handler) RegisterRaw(chi.Router, httpx.StreamingMounter) {}

func (h *Handler) RegisterHuma(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "search-context-refs",
		Method:      http.MethodGet,
		Path:        "/api/v1/context/refs/search",
		Summary:     "Search contextual @-reference candidates across KB, tables, ontology, skills, and MCP with DECISIONS #20 public-channel guard",
		Tags:        []string{"Context"},
	}, func(ctx context.Context, in *RefsSearchInput) (*RefsSearchOutput, error) {
		if h == nil || h.Service == nil {
			return nil, httpx.ErrServiceUnavailable("context ref search")
		}

		normVis, isPublic, err := NormalizeChannelVisibility(in.ChannelVisibility)
		if err != nil {
			return nil, httpx.NewCodedError(http.StatusBadRequest, "INVALID_INPUT", err.Error())
		}

		explicitKinds, err := ParseKindsCSV(in.Kind)
		if err != nil {
			return nil, httpx.NewCodedError(http.StatusBadRequest, "INVALID_INPUT", err.Error())
		}

		keyword, kinds := NormalizePrefixedQuery(in.Q, explicitKinds)

		limit := in.Limit
		if limit <= 0 {
			limit = defaultRefSearchLimit
		}
		if limit > maxRefSearchLimit {
			limit = maxRefSearchLimit
		}

		spaceSlug := strings.TrimSpace(in.SpaceSlug)
		authP, hasAuthP := auth.PrincipalFromContext(ctx)
		if h.Auth != nil && !hasAuthP {
			return nil, httpx.MapErrWithContext(ctx, auth.ErrUnauthorized)
		}

		orgID := httpx.DefaultOrgID
		if hasAuthP && strings.TrimSpace(authP.Org.ID) != "" {
			orgID = strings.TrimSpace(authP.Org.ID)
		}

		// Resolve target space and verify caller's read access BEFORE applying public-channel downgrade
		// so unauthorized callers receive 403 and public downgrade binds tightly to sp.ID.
		var resolvedSpaceID string
		if h.Store != nil && spaceSlug != "" {
			sp, spErr := h.Store.GetSpaceBySlug(ctx, orgID, spaceSlug)
			if spErr != nil {
				return nil, httpx.MapErrWithContext(ctx, spErr)
			}
			if h.Auth != nil {
				allowed, permErr := h.Auth.CanAccessSpace(ctx, authP.User, sp.ID, auth.PermRead)
				if permErr != nil {
					return nil, httpx.MapErrWithContext(ctx, permErr)
				}
				if !allowed {
					return nil, httpx.MapErrWithContext(ctx, auth.ErrForbidden)
				}
			}
			resolvedSpaceID = sp.ID
			spaceSlug = sp.Slug
		}

		baseExt := buildExtSDKPrincipal(authP, hasAuthP, h.Auth, spaceSlug)

		callCtx := ctx
		effectiveExt := baseExt
		if isPublic {
			scopeSpaceID := resolvedSpaceID
			if scopeSpaceID == "" {
				scopeSpaceID = spaceSlug
			}
			downgradedAuth := auth.DerivePublicChannelPrincipal(authP, scopeSpaceID, nil)
			callCtx = auth.WithPrincipal(callCtx, downgradedAuth)
			effectiveExt = extsdk.DerivePublicChannelPrincipal(baseExt, scopeSpaceID, nil)
			callCtx = extsdk.WithPrincipal(callCtx, effectiveExt)
		} else {
			callCtx = extsdk.WithPrincipal(callCtx, effectiveExt)
		}

		res, err := h.Service.SearchRefs(callCtx, RefSearchRequest{
			Query:             keyword,
			RawQuery:          strings.TrimSpace(in.Q),
			SpaceSlug:         spaceSlug,
			SpaceID:           resolvedSpaceID,
			ChannelVisibility: normVis,
			Kinds:             kinds,
			Limit:             limit,
			Principal:         effectiveExt,
		})
		if err != nil {
			return nil, httpx.MapErrWithContext(ctx, err)
		}

		body := RefSearchResponse{
			Query:             keyword,
			SpaceSlug:         spaceSlug,
			ChannelVisibility: normVis,
			Items:             []ContextRefItem{},
			CallerPrincipals:  []string{},
		}
		if res != nil {
			if res.Query != "" {
				body.Query = res.Query
			}
			if res.SpaceSlug != "" {
				body.SpaceSlug = res.SpaceSlug
			}
			if res.Items != nil {
				body.Items = res.Items
			}
			if res.CallerPrincipals != nil {
				body.CallerPrincipals = res.CallerPrincipals
			}
		}

		if isPublic {
			body.ChannelVisibility = ChannelVisibilityPublic
			body.VisibilityScope = VisibilityScopeSpacePublic
			body.VisibilityNotice = PublicChannelVisibilityNotice
			if resolvedSpaceID != "" {
				body.CallerPrincipals = ComputeRefCallerPrincipals(resolvedSpaceID, "", ChannelVisibilityPublic, nil)
			} else {
				body.CallerPrincipals = filterSpaceOnlyPrincipals(body.CallerPrincipals)
				if len(body.CallerPrincipals) == 0 && spaceSlug != "" {
					body.CallerPrincipals = ComputeRefCallerPrincipals(spaceSlug, "", ChannelVisibilityPublic, nil)
				}
			}
		} else {
			body.ChannelVisibility = ChannelVisibilityPrivate
			body.VisibilityScope = VisibilityScopeCallerPrivate
			body.VisibilityNotice = ""
			if len(body.CallerPrincipals) == 0 {
				uid := ""
				if hasAuthP {
					uid = authP.User.ID
				}
				body.CallerPrincipals = ComputeRefCallerPrincipals(resolvedSpaceID, uid, ChannelVisibilityPrivate, nil)
			}
		}
		body.Total = len(body.Items)

		return &RefsSearchOutput{Body: body}, nil
	})
}

// ComputeRefCallerPrincipals computes the effective caller principals for context ref searches.
//
// DECISIONS #20 RED LINE:
// When channelVisibility is "public" or "space", this function STRICTLY returns
// []string{"space:" + spaceID} regardless of whether the caller is Org Owner or Admin.
// It NEVER includes user:<id>, admin/owner bypass, or extraPrincipals.
func ComputeRefCallerPrincipals(spaceID, userID, channelVisibility string, extraPrincipals []string) []string {
	sid := strings.TrimSpace(spaceID)
	vis := strings.ToLower(strings.TrimSpace(channelVisibility))
	if vis == ChannelVisibilityPublic || vis == ChannelVisibilitySpace {
		if sid == "" {
			return []string{}
		}
		return []string{"space:" + sid}
	}

	seen := make(map[string]struct{}, 2+len(extraPrincipals))
	out := make([]string, 0, 2+len(extraPrincipals))
	add := func(tok string) {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			return
		}
		if _, exists := seen[tok]; !exists {
			seen[tok] = struct{}{}
			out = append(out, tok)
		}
	}
	if sid != "" {
		add("space:" + sid)
	}
	if uid := strings.TrimSpace(userID); uid != "" {
		add(extsdk.PrincipalPrefixUser + uid)
	}
	for _, ep := range extraPrincipals {
		add(ep)
	}
	return out
}

// NormalizeChannelVisibility validates and normalizes channel_visibility into ("public"|"private", isPublic, err).
func NormalizeChannelVisibility(raw string) (string, bool, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", ChannelVisibilityPrivate:
		return ChannelVisibilityPrivate, false, nil
	case ChannelVisibilityPublic, ChannelVisibilitySpace:
		return ChannelVisibilityPublic, true, nil
	default:
		return "", false, fmt.Errorf("invalid channel_visibility %q: must be one of public, private, space", raw)
	}
}

// ParseKindsCSV parses and validates the optional comma-separated `kind` query parameter.
func ParseKindsCSV(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	parts := strings.Split(trimmed, ",")
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		k := strings.ToLower(strings.TrimSpace(p))
		if k == "" {
			continue
		}
		if !validRefKinds[k] {
			return nil, fmt.Errorf("invalid kind %q", p)
		}
		if _, dup := seen[k]; !dup {
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	return out, nil
}

// NormalizePrefixedQuery extracts supported prefixes (kb:, table:, obj:, skill:, mcp:, agent:)
// from rawQ into kind filters and a stripped keyword.
func NormalizePrefixedQuery(rawQ string, explicitKinds []string) (string, []string) {
	q := strings.TrimSpace(rawQ)
	lower := strings.ToLower(q)

	var prefixKinds []string
	for _, spec := range queryPrefixKinds {
		if strings.HasPrefix(lower, spec.prefix) {
			q = strings.TrimSpace(q[len(spec.prefix):])
			prefixKinds = append([]string(nil), spec.kinds...)
			break
		}
	}

	if len(prefixKinds) == 0 {
		if len(explicitKinds) == 0 {
			return q, nil
		}
		return q, append([]string(nil), explicitKinds...)
	}
	if len(explicitKinds) == 0 {
		return q, prefixKinds
	}

	explicitSet := make(map[string]bool, len(explicitKinds))
	for _, k := range explicitKinds {
		explicitSet[k] = true
	}
	intersected := make([]string, 0, len(prefixKinds))
	for _, k := range prefixKinds {
		if explicitSet[k] {
			intersected = append(intersected, k)
		}
	}
	if len(intersected) > 0 {
		return q, intersected
	}
	return q, prefixKinds
}

func buildExtSDKPrincipal(authP auth.Principal, hasAuthP bool, authSvc *auth.Service, spaceSlug string) extsdk.Principal {
	if hasAuthP {
		return extsdk.Principal{
			UserID:    authP.User.ID,
			OrgID:     authP.Org.ID,
			Role:      authP.User.Role,
			SpaceSlug: spaceSlug,
			Scopes:    append([]string(nil), authP.Scopes...),
			Attrs:     authP.CloneAttrs(),
		}
	}
	if authSvc == nil {
		return extsdk.Principal{
			UserID:    httpx.DefaultLocalActorID,
			OrgID:     httpx.DefaultOrgID,
			Role:      auth.RoleOwner,
			SpaceSlug: spaceSlug,
			Scopes:    []string{"*"},
		}
	}
	return extsdk.Principal{SpaceSlug: spaceSlug}
}

func filterSpaceOnlyPrincipals(principals []string) []string {
	out := make([]string, 0, len(principals))
	seen := make(map[string]struct{}, len(principals))
	for _, p := range principals {
		t := strings.TrimSpace(p)
		if !strings.HasPrefix(t, "space:") || len(t) <= len("space:") {
			continue
		}
		if _, dup := seen[t]; !dup {
			seen[t] = struct{}{}
			out = append(out, t)
		}
	}
	return out
}
