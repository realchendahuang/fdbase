package contracts

import (
	"context"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

// ContextRefItem represents a single normalized @-reference candidate returned by
// GET /api/v1/context/refs/search.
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

// ContextRefSearchRequest is the Layer 2 contract input passed from HTTP adapters to search engines.
type ContextRefSearchRequest struct {
	Query             string
	RawQuery          string
	SpaceSlug         string
	SpaceID           string
	ChannelVisibility string // normalized: "public" or "private"
	Kinds             []string
	Limit             int
	Principal         extsdk.Principal
}

// ContextRefSearchResponse is the JSON payload returned by GET /api/v1/context/refs/search.
type ContextRefSearchResponse struct {
	Query             string           `json:"query"`
	SpaceSlug         string           `json:"space_slug"`
	ChannelVisibility string           `json:"channel_visibility"`
	VisibilityScope   string           `json:"visibility_scope"`
	VisibilityNotice  string           `json:"visibility_notice"`
	CallerPrincipals  []string         `json:"caller_principals"`
	Total             int              `json:"total"`
	Items             []ContextRefItem `json:"items"`
}

// ContextRefSearcher decouples internal/api/context from internal/compose and internal/modules.
type ContextRefSearcher interface {
	SearchRefs(ctx context.Context, req ContextRefSearchRequest) (*ContextRefSearchResponse, error)
}
