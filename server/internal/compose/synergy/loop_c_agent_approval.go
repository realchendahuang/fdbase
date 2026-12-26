package synergy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

// DefaultApprovalKindAgentWrite is the canonical L1 approval kind emitted by Loop C.
const DefaultApprovalKindAgentWrite = "synergy:agent_write"

// TableQueryInput carries an effective-knowledge table lookup with DECISIONS #20 caller principals.
type TableQueryInput struct {
	OrgID            string   `json:"org_id"`
	SpaceID          string   `json:"space_id"`
	TableSlug        string   `json:"table_slug"`
	Query            string   `json:"query"`
	CallerPrincipals []string `json:"caller_principals"`
	Limit            int      `json:"limit,omitempty"`
}

// TableRowHit represents a single grounded row returned by TableQueryGateway.
type TableRowHit struct {
	TableSlug string         `json:"table_slug"`
	RowID     string         `json:"row_id"`
	Summary   string         `json:"summary"`
	Fields    map[string]any `json:"fields,omitempty"`
}

// TableQueryGateway is the L2 SPI for querying structured tables without cross-brick imports.
type TableQueryGateway interface {
	QueryTable(ctx context.Context, in TableQueryInput) ([]TableRowHit, error)
}

// CreateApprovalInput describes an L1 HITL approval request submitted via ApprovalRequester SPI.
type CreateApprovalInput struct {
	OrgID          string         `json:"org_id"`
	SpaceID        string         `json:"space_id"`
	ConversationID string         `json:"conversation_id,omitempty"`
	RootMessageID  int64          `json:"root_message_id,omitempty"`
	Kind           string         `json:"kind"`
	Title          string         `json:"title"`
	Description    string         `json:"description,omitempty"`
	RiskLevel      string         `json:"risk_level"`
	RequestedBy    string         `json:"requested_by"`
	ToolName       string         `json:"tool_name"`
	Scope          []string       `json:"scope,omitempty"`
	Parameters     map[string]any `json:"parameters,omitempty"`
	ExpiresInSec   int            `json:"expires_in_sec,omitempty"`
}

// ApprovalRef is returned by ApprovalRequester after persisting an L1 approval request.
type ApprovalRef struct {
	ApprovalID  string `json:"approval_id"`
	Status      string `json:"status"`
	Kind        string `json:"kind"`
	RiskLevel   string `json:"risk_level"`
	RequestedBy string `json:"requested_by"`
	ExpiresAt   string `json:"expires_at,omitempty"`
}

// ApprovalRequester is the L2 SPI for creating L1 approval records without importing pgx.
type ApprovalRequester interface {
	CreateApproval(ctx context.Context, in CreateApprovalInput) (*ApprovalRef, error)
}

// ProposedToolAction describes an optional tool call proposed by the inline @Agent.
type ProposedToolAction struct {
	ToolName         string         `json:"tool_name"`
	Title            string         `json:"title,omitempty"`
	Description      string         `json:"description,omitempty"`
	Mode             string         `json:"mode"` // "read" | "write"
	RiskLevel        string         `json:"risk_level,omitempty"` // "low" | "medium" | "high" | "critical"
	RequiresApproval bool           `json:"requires_approval,omitempty"`
	Kind             string         `json:"kind,omitempty"`
	Scope            []string       `json:"scope,omitempty"`
	Parameters       map[string]any `json:"parameters,omitempty"`
}

// InlineAgentRequest triggers Loop C inline Thread @Agent execution.
type InlineAgentRequest struct {
	OrgID           string              `json:"org_id"`
	SpaceID         string              `json:"space_id"`
	SpaceSlug       string              `json:"space_slug,omitempty"`
	ConversationID  string              `json:"conversation_id"`
	RootMessageID   int64               `json:"root_message_id,omitempty"`
	CallerUserID    string              `json:"caller_user_id"`
	AgentSlug       string              `json:"agent_slug,omitempty"`
	Prompt          string              `json:"prompt"`
	CollectionSlugs []string            `json:"collection_slugs,omitempty"`
	TableSlug       string              `json:"table_slug,omitempty"`
	TopK            int                 `json:"top_k,omitempty"`
	ExtraPrincipals []string            `json:"extra_principals,omitempty"`
	ProposedAction  *ProposedToolAction `json:"proposed_action,omitempty"`
	EventDepth      int                 `json:"event_depth,omitempty"`
}

// InlineAgentResponse returns grounded KB/Table hits, computed DECISIONS #20 caller principals,
// and (when a write/high-risk tool call is proposed) the L1 ApprovalRef + tone.blocks/v1 ApprovalActionCard.
type InlineAgentResponse struct {
	ChannelVisibility  string                     `json:"channel_visibility"`
	CallerPrincipals   []string                   `json:"caller_principals"`
	KBHits             []contracts.EffectiveKBHit `json:"kb_hits"`
	TableHits          []TableRowHit              `json:"table_hits,omitempty"`
	RequiresApproval   bool                       `json:"requires_approval"`
	Approval           *ApprovalRef               `json:"approval,omitempty"`
	ApprovalCardToneIR json.RawMessage            `json:"approval_card_tone_ir,omitempty"`
	PostedMessage      *contracts.PostedMessageRef `json:"posted_message,omitempty"`
}

// InlineAgentConfig wires L2 SPI dependencies for Loop C.
type InlineAgentConfig struct {
	ThreadReader       contracts.ThreadContextReader
	KBGateway          contracts.KBDocumentGateway
	TableGateway       TableQueryGateway
	Approvals          ApprovalRequester
	CardPoster         contracts.ChannelCardPoster
	DefaultTopK        int
	DefaultApprovalTTL int
}

// InlineAgentMetrics exposes atomic counters for Loop C observability.
type InlineAgentMetrics struct {
	ExecutionsTotal       int64
	PublicZeroLeakScoped  int64
	ApprovalsCreated      int64
	ApprovalCardsUpdated  int64
	DepthHalted           int64
}

// InlineAgentCoordinator implements Issue #129 Loop C:
// inline Thread @Agent effective-KB/table execution enforcing DECISIONS #20
// ($caller_principals = ['space:<space_id>'] in public channels) and creating L1 approval
// requests for write/high-risk tool calls with tone.blocks/v1 ApprovalActionCard payloads.
type InlineAgentCoordinator struct {
	threads     contracts.ThreadContextReader
	kb          contracts.KBDocumentGateway
	tables      TableQueryGateway
	approvals   ApprovalRequester
	cards       contracts.ChannelCardPoster
	defaultTopK int
	approvalTTL int

	executionsTotal      atomic.Int64
	publicZeroLeakScoped atomic.Int64
	approvalsCreated     atomic.Int64
	approvalCardsUpdated atomic.Int64
	depthHalted          atomic.Int64
}

// NewInlineAgentCoordinator constructs a Loop C coordinator.
func NewInlineAgentCoordinator(cfg InlineAgentConfig) *InlineAgentCoordinator {
	topK := cfg.DefaultTopK
	if topK <= 0 {
		topK = 5
	}
	ttl := cfg.DefaultApprovalTTL
	if ttl <= 0 {
		ttl = 3600
	}
	return &InlineAgentCoordinator{
		threads:     cfg.ThreadReader,
		kb:          cfg.KBGateway,
		tables:      cfg.TableGateway,
		approvals:   cfg.Approvals,
		cards:       cfg.CardPoster,
		defaultTopK: topK,
		approvalTTL: ttl,
	}
}

// RegisterApprovalSync wires an approval.decided listener onto the Synergy Router so
// decided approvals update their inline ApprovalActionCard state in the originating thread.
func (c *InlineAgentCoordinator) RegisterApprovalSync(router *Router, filter ApprovalScopeFilter) (extsdk.Disposer, error) {
	if router == nil {
		return nil, errors.New("synergy: router is required")
	}
	if len(filter.AllowedKinds) == 0 {
		filter.AllowedKinds = []string{DefaultApprovalKindAgentWrite}
	}
	return router.RegisterApprovalHandler("loop-c:approval-card-sync", filter, c.HandleApprovalEvent)
}

// ComputeCallerPrincipals enforces DECISIONS #20 principal intersection:
//   - Public channel (visibility == "space"): STRICTLY ["space:<space_id>"].
//     User-personal and private-group principals are NEVER included.
//   - Private channel (visibility == "private"): ["space:<space_id>", "user:<caller_user_id>"]
//     plus any sanitized extra user principals.
func ComputeCallerPrincipals(spaceID, callerUserID, visibility string, extraUserPrincipals []string) []string {
	spacePrincipal := "space:" + strings.TrimSpace(spaceID)
	if normalizeVisibility(visibility) == "space" {
		return []string{spacePrincipal}
	}
	raw := make([]string, 0, 2+len(extraUserPrincipals))
	raw = append(raw, spacePrincipal)
	if uid := strings.TrimSpace(callerUserID); uid != "" {
		raw = append(raw, "user:"+uid)
	}
	raw = append(raw, extraUserPrincipals...)
	return dedupeStrings(raw)
}

// IsWriteOrHighRisk reports whether a proposed tool action must be gated behind an L1 HITL approval.
func IsWriteOrHighRisk(action *ProposedToolAction) bool {
	if action == nil {
		return false
	}
	if action.RequiresApproval {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(action.Mode), "write") {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(action.RiskLevel)) {
	case "medium", "high", "critical":
		return true
	default:
		return false
	}
}

// ExecuteInlineAgent runs Loop C for an inline Thread @Agent invocation.
func (c *InlineAgentCoordinator) ExecuteInlineAgent(ctx context.Context, req InlineAgentRequest) (*InlineAgentResponse, error) {
	if c == nil || c.threads == nil || c.kb == nil {
		return nil, fmt.Errorf("%w: thread reader and kb gateway are required", contracts.ErrSynergyInvalid)
	}
	if req.EventDepth >= extsdk.MaxEventDepth {
		c.depthHalted.Add(1)
		return nil, fmt.Errorf("%w: event_depth=%d", extsdk.ErrEventDepthExceeded, req.EventDepth)
	}

	orgID := strings.TrimSpace(req.OrgID)
	spaceID := strings.TrimSpace(req.SpaceID)
	convID := strings.TrimSpace(req.ConversationID)
	callerID := strings.TrimSpace(req.CallerUserID)
	prompt := strings.TrimSpace(req.Prompt)
	if orgID == "" || spaceID == "" || convID == "" || callerID == "" || prompt == "" {
		return nil, fmt.Errorf("%w: org_id, space_id, conversation_id, caller_user_id, and prompt are required", contracts.ErrSynergyInvalid)
	}

	audience, err := c.threads.GetChannelAudience(ctx, orgID, spaceID, convID)
	if err != nil {
		return nil, err
	}
	if audience == nil {
		return nil, fmt.Errorf("%w: channel audience not found", contracts.ErrSynergyNotFound)
	}

	visibility := normalizeVisibility(audience.Visibility)
	callerPrincipals := ComputeCallerPrincipals(spaceID, callerID, visibility, req.ExtraPrincipals)
	if visibility == "space" {
		c.publicZeroLeakScoped.Add(1)
	}

	topK := req.TopK
	if topK <= 0 {
		topK = c.defaultTopK
	}

	kbHits, err := c.kb.SearchEffectiveKnowledge(ctx, contracts.EffectiveKBSearchInput{
		OrgID:            orgID,
		SpaceID:          spaceID,
		Query:            prompt,
		CallerPrincipals: callerPrincipals,
		CollectionSlugs:  dedupeStrings(req.CollectionSlugs),
		TopK:             topK,
		EffectiveOnly:    true,
	})
	if err != nil {
		return nil, err
	}
	if kbHits == nil {
		kbHits = []contracts.EffectiveKBHit{}
	}

	var tableHits []TableRowHit
	if tableSlug := strings.TrimSpace(req.TableSlug); tableSlug != "" && c.tables != nil {
		tableHits, err = c.tables.QueryTable(ctx, TableQueryInput{
			OrgID:            orgID,
			SpaceID:          spaceID,
			TableSlug:        tableSlug,
			Query:            prompt,
			CallerPrincipals: callerPrincipals,
			Limit:            topK,
		})
		if err != nil {
			return nil, err
		}
	}

	c.executionsTotal.Add(1)

	resp := &InlineAgentResponse{
		ChannelVisibility: visibility,
		CallerPrincipals:  callerPrincipals,
		KBHits:            kbHits,
		TableHits:         tableHits,
		RequiresApproval:  false,
	}

	if !IsWriteOrHighRisk(req.ProposedAction) {
		return resp, nil
	}

	if c.approvals == nil {
		return nil, fmt.Errorf("%w: approval requester SPI is required for write/high-risk tool calls", contracts.ErrSynergyInvalid)
	}

	action := req.ProposedAction
	toolName := firstNonEmpty(strings.TrimSpace(action.ToolName), "agent_write_tool")
	riskLevel := normalizeRiskLevel(action.RiskLevel, action.Mode)
	kind := firstNonEmpty(strings.TrimSpace(action.Kind), DefaultApprovalKindAgentWrite)
	title := firstNonEmpty(strings.TrimSpace(action.Title), fmt.Sprintf("Approve %s", toolName))
	desc := firstNonEmpty(strings.TrimSpace(action.Description), prompt)

	approvalRef, err := c.approvals.CreateApproval(ctx, CreateApprovalInput{
		OrgID:          orgID,
		SpaceID:        spaceID,
		ConversationID: convID,
		RootMessageID:  req.RootMessageID,
		Kind:           kind,
		Title:          title,
		Description:    desc,
		RiskLevel:      riskLevel,
		RequestedBy:    callerID,
		ToolName:       toolName,
		Scope:          dedupeStrings(action.Scope),
		Parameters:     action.Parameters,
		ExpiresInSec:   c.approvalTTL,
	})
	if err != nil {
		return nil, err
	}
	if approvalRef == nil || strings.TrimSpace(approvalRef.ApprovalID) == "" {
		return nil, fmt.Errorf("%w: approval requester returned empty approval_id", contracts.ErrSynergyInvalid)
	}
	c.approvalsCreated.Add(1)

	cardJSON, err := BuildApprovalActionCardToneIR(ApprovalActionCardInput{
		ApprovalID:     approvalRef.ApprovalID,
		Status:         firstNonEmpty(strings.TrimSpace(approvalRef.Status), "pending"),
		Title:          title,
		Description:    desc,
		RiskLevel:      firstNonEmpty(strings.TrimSpace(approvalRef.RiskLevel), riskLevel),
		RequestedBy:    firstNonEmpty(strings.TrimSpace(approvalRef.RequestedBy), callerID),
		ToolName:       toolName,
		Kind:           firstNonEmpty(strings.TrimSpace(approvalRef.Kind), kind),
		Scope:          dedupeStrings(action.Scope),
		Parameters:     action.Parameters,
		SpaceID:        spaceID,
		ConversationID: convID,
		RootMessageID:  req.RootMessageID,
		ExpiresAt:      approvalRef.ExpiresAt,
		KBCitations:    collectDocURIs(kbHits),
	})
	if err != nil {
		return nil, err
	}

	resp.RequiresApproval = true
	resp.Approval = approvalRef
	resp.ApprovalCardToneIR = cardJSON

	if c.cards != nil {
		nextDepth := req.EventDepth + 1
		if nextDepth < extsdk.MaxEventDepth {
			posted, postErr := c.cards.PostStructuredMessage(ctx, contracts.PostChannelCardInput{
				OrgID:          orgID,
				SpaceID:        spaceID,
				ConversationID: convID,
				RootMessageID:  req.RootMessageID,
				MessageKind:    "approval",
				ContentMD:      fmt.Sprintf("**Approval Required (%s)**: %s (`%s`)", strings.ToUpper(riskLevel), title, approvalRef.ApprovalID),
				ContentJSON:    cardJSON,
				DedupeKey:      fmt.Sprintf("synergy:loop-c:approval:%s:%s", spaceID, approvalRef.ApprovalID),
				EventDepth:     nextDepth,
			})
			if postErr != nil {
				return nil, postErr
			}
			resp.PostedMessage = posted
		}
	}

	return resp, nil
}

// HandleApprovalEvent updates an inline ApprovalActionCard when an approval is decided.
func (c *InlineAgentCoordinator) HandleApprovalEvent(ctx context.Context, ev ScopedApprovalEvent) error {
	if c == nil || c.cards == nil || ev.EventType != extsdk.EventApprovalDecided {
		return nil
	}
	var decidedBy, decisionNote string
	if ev.Decided != nil {
		decidedBy = ev.Decided.DecidedBy
		decisionNote = ev.Decided.DecisionNote
	}
	err := c.cards.UpdateApprovalCardState(ctx, contracts.UpdateApprovalCardInput{
		OrgID:          ev.Scope.OrgID,
		SpaceID:        ev.Scope.SpaceID,
		ConversationID: ev.Scope.ConversationID,
		ApprovalID:     ev.ApprovalID,
		Status:         ev.Status,
		Decision:       ev.Decision,
		DecidedBy:      decidedBy,
		DecisionNote:   decisionNote,
	})
	if err != nil {
		return err
	}
	c.approvalCardsUpdated.Add(1)
	return nil
}

// Metrics returns atomic counters for Loop C.
func (c *InlineAgentCoordinator) Metrics() InlineAgentMetrics {
	return InlineAgentMetrics{
		ExecutionsTotal:      c.executionsTotal.Load(),
		PublicZeroLeakScoped: c.publicZeroLeakScoped.Load(),
		ApprovalsCreated:     c.approvalsCreated.Load(),
		ApprovalCardsUpdated: c.approvalCardsUpdated.Load(),
		DepthHalted:          c.depthHalted.Load(),
	}
}

// ApprovalActionCardInput defines the structured fields serialized into a tone.blocks/v1 ApprovalActionCard.
type ApprovalActionCardInput struct {
	ApprovalID     string
	Status         string
	Title          string
	Description    string
	RiskLevel      string
	RequestedBy    string
	ToolName       string
	Kind           string
	Scope          []string
	Parameters     map[string]any
	SpaceID        string
	ConversationID string
	RootMessageID  int64
	ExpiresAt      string
	KBCitations    []string
}

// BuildApprovalActionCardToneIR builds a canonical tone.blocks/v1 JSON document containing
// an ApprovalActionCard node compatible with web/src/shell/tone-ir.ts and SynergyApprovalCard.tsx.
func BuildApprovalActionCardToneIR(in ApprovalActionCardInput) (json.RawMessage, error) {
	paramsList := make([]map[string]any, 0, len(in.Parameters))
	if len(in.Parameters) > 0 {
		keys := make([]string, 0, len(in.Parameters))
		for k := range in.Parameters {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			paramsList = append(paramsList, map[string]any{
				"label": k,
				"value": fmt.Sprint(in.Parameters[k]),
			})
		}
	}

	props := map[string]any{
		"approval_id":        in.ApprovalID,
		"status":             firstNonEmpty(strings.TrimSpace(in.Status), "pending"),
		"requested_by":       in.RequestedBy,
		"tool_name":          in.ToolName,
		"kind":               in.Kind,
		"allow_note":         true,
		"anti_self_approval": true,
		"space_id":           in.SpaceID,
		"conversation_id":    in.ConversationID,
	}
	if in.RootMessageID > 0 {
		props["root_message_id"] = in.RootMessageID
	}
	if strings.TrimSpace(in.ExpiresAt) != "" {
		props["expires_at"] = strings.TrimSpace(in.ExpiresAt)
	}
	if len(in.KBCitations) > 0 {
		props["kb_citations"] = in.KBCitations
	}

	node := map[string]any{
		"id":          "approval-" + sanitizeURISegment(in.ApprovalID),
		"type":        "ApprovalActionCard",
		"title":       in.Title,
		"description": in.Description,
		"riskLevel":   normalizeRiskLevel(in.RiskLevel, "write"),
		"scope":       in.Scope,
		"parameters":  paramsList,
		"props":       props,
	}

	doc := map[string]any{
		"schema_version": "tone.blocks/v1",
		"title":          in.Title,
		"description":    in.Description,
		"blocks":         []map[string]any{node},
	}

	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

func normalizeRiskLevel(level, mode string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "low", "medium", "high", "critical":
		return strings.ToLower(strings.TrimSpace(level))
	default:
		if strings.EqualFold(strings.TrimSpace(mode), "write") {
			return "high"
		}
		return "low"
	}
}

func collectDocURIs(hits []contracts.EffectiveKBHit) []string {
	if len(hits) == 0 {
		return nil
	}
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		if u := strings.TrimSpace(h.DocURI); u != "" {
			out = append(out, u)
		}
	}
	return dedupeStrings(out)
}
