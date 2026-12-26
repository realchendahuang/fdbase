package synergy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

// GovernanceChannelResolver resolves the target channel slug or conversation ID
// where KB governance cards should be dispatched for a given space.
type GovernanceChannelResolver interface {
	ResolveGovernanceChannel(ctx context.Context, orgID, spaceID, spaceSlug string) (string, error)
}

// KBGovernanceConfig wires L2 SPI dependencies for Loop B.
type KBGovernanceConfig struct {
	ThreadReader       contracts.ThreadContextReader
	CardPoster         contracts.ChannelCardPoster
	PathACLChecker     contracts.KBPathACLChecker
	ChannelResolver    GovernanceChannelResolver
	DefaultChannelSlug string
}

// KBGovernanceMetrics exposes atomic counters for Loop B observability.
type KBGovernanceMetrics struct {
	PublishedCardsDispatched int64
	GapCardsDispatched       int64
	DepthHalted              int64
	ZeroLeakBlocked          int64
}

// KBGovernanceCardSubscriber implements Issue #128 Loop B:
// subscribes to kb.doc.published and kb.gap.detected, formats compact Tone IR + Markdown
// governance cards, enforces event_depth <= 2 loop guard, and enforces DECISIONS #20
// public-channel zero-leak principal intersection.
type KBGovernanceCardSubscriber struct {
	threads            contracts.ThreadContextReader
	cards              contracts.ChannelCardPoster
	aclChecker         contracts.KBPathACLChecker
	channelResolver    GovernanceChannelResolver
	defaultChannelSlug string

	publishedDispatched atomic.Int64
	gapDispatched       atomic.Int64
	depthHalted         atomic.Int64
	zeroLeakBlocked     atomic.Int64
}

// NewKBGovernanceCardSubscriber constructs a Loop B governance subscriber.
func NewKBGovernanceCardSubscriber(cfg KBGovernanceConfig) *KBGovernanceCardSubscriber {
	ch := strings.TrimSpace(cfg.DefaultChannelSlug)
	if ch == "" {
		ch = "kb-governance"
	}
	return &KBGovernanceCardSubscriber{
		threads:            cfg.ThreadReader,
		cards:              cfg.CardPoster,
		aclChecker:         cfg.PathACLChecker,
		channelResolver:    cfg.ChannelResolver,
		defaultChannelSlug: ch,
	}
}

// Register attaches Loop B handlers (kb.doc.published & kb.gap.detected) onto the Synergy Router.
func (s *KBGovernanceCardSubscriber) Register(router *Router) ([]extsdk.Disposer, error) {
	if router == nil {
		return nil, errors.New("synergy: router is required")
	}
	d1, err := router.RegisterRoute("loop-b:kb-doc-published", extsdk.EventKBDocPublished, s.HandleKBDocPublished)
	if err != nil {
		return nil, err
	}
	d2, err := router.RegisterRoute("loop-b:kb-gap-detected", extsdk.EventKBGapDetected, s.HandleKBGapDetected)
	if err != nil {
		d1()
		return nil, err
	}
	return []extsdk.Disposer{d1, d2}, nil
}

// HandleKBDocPublished dispatches a governance card when a KB document is published.
func (s *KBGovernanceCardSubscriber) HandleKBDocPublished(ctx context.Context, evt *extsdk.DomainEvent) error {
	if s == nil || s.cards == nil || evt == nil {
		return nil
	}

	nextDepth, err := s.guardDerivedDepth(evt)
	if err != nil {
		return err
	}

	payload, err := extsdk.DecodeEventData[extsdk.KBDocPublishedPayload](evt)
	if err != nil {
		return err
	}

	orgID := firstNonEmpty(strings.TrimSpace(payload.OrgID), strings.TrimSpace(evt.OrgID))
	spaceID := firstNonEmpty(strings.TrimSpace(payload.SpaceID), strings.TrimSpace(evt.SpaceID))
	spaceSlug := firstNonEmpty(strings.TrimSpace(payload.SpaceSlug), sanitizeURISegment(spaceID))
	if orgID == "" || spaceID == "" {
		return fmt.Errorf("%w: org_id and space_id are required", contracts.ErrSynergyInvalid)
	}

	targetChannel, err := s.resolveChannel(ctx, orgID, spaceID, spaceSlug)
	if err != nil {
		return err
	}

	audience, err := s.lookupAudience(ctx, orgID, spaceID, targetChannel)
	if err != nil {
		return err
	}

	// DECISIONS #20: Public-channel zero-leak principal intersection.
	// When dispatching to a public ("space") channel, effective audience principal is strictly
	// ["space:<space_id>"]. Restricted documents MUST NEVER leak into a public channel.
	if isPublicAudience(audience) {
		if isRestrictedACL(payload.ACLLevel) {
			s.zeroLeakBlocked.Add(1)
			return nil
		}
		if s.aclChecker != nil {
			spacePrincipal := "space:" + spaceID
			if aclErr := s.aclChecker.CheckPathRead(ctx, spaceID, spacePrincipal, "member", payload.RelPath, payload.FileID); aclErr != nil {
				s.zeroLeakBlocked.Add(1)
				return nil
			}
		}
	}

	docURI := strings.TrimSpace(payload.DocURI)
	if docURI == "" && strings.TrimSpace(payload.FileID) != "" {
		docURI = BuildKBDocURI(spaceSlug, payload.FileID)
	}
	title := firstNonEmpty(strings.TrimSpace(payload.Title), strings.TrimSpace(payload.RelPath), docURI)

	// If source_uri references a private thread and destination is public, omit source_uri to avoid leaking private thread metadata.
	safeSourceURI := strings.TrimSpace(payload.SourceURI)
	if safeSourceURI != "" && isPublicAudience(audience) && s.isPrivateSourceURI(ctx, orgID, spaceID, safeSourceURI) {
		safeSourceURI = ""
	}

	md := buildKBPublishedCardMarkdown(title, docURI, safeSourceURI, payload)
	toneJSON, err := buildKBPublishedToneIR(title, docURI, safeSourceURI, payload)
	if err != nil {
		return err
	}

	_, err = s.cards.PostStructuredMessage(ctx, contracts.PostChannelCardInput{
		OrgID:          orgID,
		SpaceID:        spaceID,
		ConversationID: firstNonEmpty(audience.ConversationID, targetChannel),
		MessageKind:    "artifact",
		ContentMD:      md,
		ContentJSON:    toneJSON,
		DedupeKey:      fmt.Sprintf("synergy:loop-b:kb-pub:%s:%s:v%d", spaceID, payload.FileID, payload.VersionNo),
		EventDepth:     nextDepth,
	})
	if err != nil {
		return err
	}
	s.publishedDispatched.Add(1)
	return nil
}

// HandleKBGapDetected dispatches a governance card when a knowledge gap is detected.
func (s *KBGovernanceCardSubscriber) HandleKBGapDetected(ctx context.Context, evt *extsdk.DomainEvent) error {
	if s == nil || s.cards == nil || evt == nil {
		return nil
	}

	nextDepth, err := s.guardDerivedDepth(evt)
	if err != nil {
		return err
	}

	payload, err := extsdk.DecodeEventData[extsdk.KBGapDetectedPayload](evt)
	if err != nil {
		return err
	}

	orgID := firstNonEmpty(strings.TrimSpace(payload.OrgID), strings.TrimSpace(evt.OrgID))
	spaceID := firstNonEmpty(strings.TrimSpace(payload.SpaceID), strings.TrimSpace(evt.SpaceID))
	spaceSlug := firstNonEmpty(strings.TrimSpace(payload.SpaceSlug), sanitizeURISegment(spaceID))
	if orgID == "" || spaceID == "" {
		return fmt.Errorf("%w: org_id and space_id are required", contracts.ErrSynergyInvalid)
	}

	targetChannel, err := s.resolveChannel(ctx, orgID, spaceID, spaceSlug)
	if err != nil {
		return err
	}

	audience, err := s.lookupAudience(ctx, orgID, spaceID, targetChannel)
	if err != nil {
		return err
	}

	// DECISIONS #20: If a gap originated from a private thread, do not leak its query/source into a public channel.
	if isPublicAudience(audience) && s.isPrivateSourceURI(ctx, orgID, spaceID, payload.SourceURI) {
		s.zeroLeakBlocked.Add(1)
		return nil
	}

	gapURI := strings.TrimSpace(payload.GapURI)
	if gapURI == "" && strings.TrimSpace(payload.GapID) != "" {
		gapURI = fmt.Sprintf("fdb://%s/kb/gap/%s", sanitizeURISegment(spaceSlug), sanitizeURISegment(payload.GapID))
	}
	topic := firstNonEmpty(strings.TrimSpace(payload.Topic), strings.TrimSpace(payload.Query), "Knowledge Gap")

	md := buildKBGapCardMarkdown(topic, gapURI, payload)
	toneJSON, err := buildKBGapToneIR(topic, gapURI, payload)
	if err != nil {
		return err
	}

	_, err = s.cards.PostStructuredMessage(ctx, contracts.PostChannelCardInput{
		OrgID:          orgID,
		SpaceID:        spaceID,
		ConversationID: firstNonEmpty(audience.ConversationID, targetChannel),
		MessageKind:    "artifact",
		ContentMD:      md,
		ContentJSON:    toneJSON,
		DedupeKey:      fmt.Sprintf("synergy:loop-b:kb-gap:%s:%s", spaceID, payload.GapID),
		EventDepth:     nextDepth,
	})
	if err != nil {
		return err
	}
	s.gapDispatched.Add(1)
	return nil
}

// Metrics returns atomic counters for Loop B.
func (s *KBGovernanceCardSubscriber) Metrics() KBGovernanceMetrics {
	return KBGovernanceMetrics{
		PublishedCardsDispatched: s.publishedDispatched.Load(),
		GapCardsDispatched:       s.gapDispatched.Load(),
		DepthHalted:              s.depthHalted.Load(),
		ZeroLeakBlocked:          s.zeroLeakBlocked.Load(),
	}
}

// guardDerivedDepth enforces event_depth <= 2 for all derived Loop B channel card dispatches.
// Incoming depth 0 -> derived depth 1; depth 1 -> derived depth 2; depth >= 2 -> halted.
func (s *KBGovernanceCardSubscriber) guardDerivedDepth(evt *extsdk.DomainEvent) (int, error) {
	depth := extsdk.ExtractEventDepth(evt)
	next := depth + 1
	if depth >= extsdk.MaxEventDepth || next >= extsdk.MaxEventDepth {
		s.depthHalted.Add(1)
		return 0, fmt.Errorf("%w: incoming event_depth=%d would produce derived depth=%d (max allowed <= 2)", extsdk.ErrEventDepthExceeded, depth, next)
	}
	return next, nil
}

func (s *KBGovernanceCardSubscriber) resolveChannel(ctx context.Context, orgID, spaceID, spaceSlug string) (string, error) {
	if s.channelResolver != nil {
		ch, err := s.channelResolver.ResolveGovernanceChannel(ctx, orgID, spaceID, spaceSlug)
		if err != nil {
			return "", err
		}
		if trimmed := strings.TrimSpace(ch); trimmed != "" {
			return trimmed, nil
		}
	}
	return s.defaultChannelSlug, nil
}

func (s *KBGovernanceCardSubscriber) lookupAudience(ctx context.Context, orgID, spaceID, targetChannel string) (*contracts.ChannelAudience, error) {
	if s.threads == nil {
		// Fail closed as public ("space") so zero-leak protection stays active even without a reader.
		return &contracts.ChannelAudience{
			OrgID:       orgID,
			SpaceID:     spaceID,
			ChannelSlug: targetChannel,
			Visibility:  "space",
		}, nil
	}
	aud, err := s.threads.GetChannelAudience(ctx, orgID, spaceID, targetChannel)
	if err != nil {
		return nil, err
	}
	return aud, nil
}

func (s *KBGovernanceCardSubscriber) isPrivateSourceURI(ctx context.Context, orgID, spaceID, rawURI string) bool {
	rawURI = strings.TrimSpace(rawURI)
	if rawURI == "" || s.threads == nil {
		return false
	}
	parsed, err := extsdk.ParseURI(rawURI)
	if err != nil || parsed.Provider != extsdk.URIProviderConversations || parsed.Kind != "thread" {
		return false
	}
	parts := strings.SplitN(parsed.ResourceID, "/", 2)
	if len(parts) < 1 || strings.TrimSpace(parts[0]) == "" {
		return false
	}
	aud, err := s.threads.GetChannelAudience(ctx, orgID, spaceID, parts[0])
	if err != nil || aud == nil {
		// Fail closed if we cannot verify the source thread is public.
		return true
	}
	return normalizeVisibility(aud.Visibility) == "private"
}

func isPublicAudience(aud *contracts.ChannelAudience) bool {
	if aud == nil {
		return true
	}
	return normalizeVisibility(aud.Visibility) == "space"
}

func isRestrictedACL(aclLevel string) bool {
	v := strings.ToLower(strings.TrimSpace(aclLevel))
	return v == "restricted" || v == "private"
}

func buildKBPublishedCardMarkdown(title, docURI, sourceURI string, p extsdk.KBDocPublishedPayload) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**KB Published**: %s (v%d)\n", title, maxInt(p.VersionNo, 1))
	fmt.Fprintf(&b, "- Document: `%s`\n", docURI)
	if p.RelPath != "" {
		fmt.Fprintf(&b, "- Path: `%s`\n", p.RelPath)
	}
	if sourceURI != "" {
		fmt.Fprintf(&b, "- Distilled From: `%s`\n", sourceURI)
	}
	if s := strings.TrimSpace(p.Summary); s != "" {
		fmt.Fprintf(&b, "\n%s\n", s)
	}
	return b.String()
}

func buildKBPublishedToneIR(title, docURI, sourceURI string, p extsdk.KBDocPublishedPayload) (json.RawMessage, error) {
	items := []map[string]any{
		{"label": "Version", "value": fmt.Sprintf("v%d", maxInt(p.VersionNo, 1))},
		{"label": "ACL", "value": firstNonEmpty(strings.TrimSpace(p.ACLLevel), "space")},
	}
	if p.PublishedBy != "" {
		items = append(items, map[string]any{"label": "Published By", "value": p.PublishedBy})
	}
	doc := map[string]any{
		"schema_version": "tone.blocks/v1",
		"title":          "KB Document Published",
		"description":    title,
		"blocks": []map[string]any{
			{
				"id":          "kb-pub-metrics",
				"type":        "MetricStrip",
				"title":       title,
				"description": strings.TrimSpace(p.Summary),
				"items":       items,
				"props": map[string]any{
					"event_type": extsdk.EventKBDocPublished,
					"doc_uri":    docURI,
					"source_uri": sourceURI,
					"file_id":    p.FileID,
					"rel_path":   p.RelPath,
				},
			},
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

func buildKBGapCardMarkdown(topic, gapURI string, p extsdk.KBGapDetectedPayload) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**KB Gap Detected**: %s\n", topic)
	fmt.Fprintf(&b, "- Gap: `%s`\n", gapURI)
	if p.MissCount > 0 {
		fmt.Fprintf(&b, "- Miss Count: %d\n", p.MissCount)
	}
	if q := strings.TrimSpace(p.Query); q != "" && q != topic {
		fmt.Fprintf(&b, "- Query: %s\n", q)
	}
	return b.String()
}

func buildKBGapToneIR(topic, gapURI string, p extsdk.KBGapDetectedPayload) (json.RawMessage, error) {
	items := []map[string]any{
		{"label": "Miss Count", "value": fmt.Sprintf("%d", maxInt(p.MissCount, 1))},
	}
	if p.OwnerID != "" {
		items = append(items, map[string]any{"label": "Owner", "value": p.OwnerID})
	}
	doc := map[string]any{
		"schema_version": "tone.blocks/v1",
		"title":          "KB Knowledge Gap Detected",
		"description":    topic,
		"blocks": []map[string]any{
			{
				"id":          "kb-gap-metrics",
				"type":        "MetricStrip",
				"title":       topic,
				"description": strings.TrimSpace(p.Query),
				"items":       items,
				"props": map[string]any{
					"event_type": extsdk.EventKBGapDetected,
					"gap_uri":    gapURI,
					"gap_id":     p.GapID,
					"miss_count": p.MissCount,
				},
			},
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
