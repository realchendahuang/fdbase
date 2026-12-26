package synergy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

// BacklinkRecord describes a directed fdb:// resource link persisted via an L2 SPI.
type BacklinkRecord struct {
	OrgID      string `json:"org_id"`
	SpaceID    string `json:"space_id"`
	SourceURI  string `json:"source_uri"`
	TargetURI  string `json:"target_uri"`
	Relation   string `json:"relation"`
	ActorID    string `json:"actor_id,omitempty"`
	ApprovalID string `json:"approval_id,omitempty"`
}

// BacklinkRecorder is the L2 SPI for persisting bidirectional fdb:// backlinks
// without importing pgx or any Layer 3 brick.
type BacklinkRecorder interface {
	RecordBacklink(ctx context.Context, rec BacklinkRecord) error
}

// ThreadToKBInput triggers Loop A (Thread -> KB Draft) either from HTTP or conv.thread.resolved.
type ThreadToKBInput struct {
	OrgID          string   `json:"org_id"`
	SpaceID        string   `json:"space_id"`
	SpaceSlug      string   `json:"space_slug,omitempty"`
	ConversationID string   `json:"conversation_id"`
	RootMessageID  int64    `json:"root_message_id"`
	CallerUserID   string   `json:"caller_user_id"`
	Title          string   `json:"title,omitempty"`
	RelPath        string   `json:"rel_path,omitempty"`
	Summary        string   `json:"summary,omitempty"`
	ReviewerIDs    []string `json:"reviewer_ids,omitempty"`
	Tags           []string `json:"tags,omitempty"`
	MaxMessages    int      `json:"max_messages,omitempty"`
	EventDepth     int      `json:"event_depth,omitempty"`
}

// ThreadToKBResult is returned after Loop A creates the KB draft proposal.
type ThreadToKBResult struct {
	FileID           string `json:"file_id"`
	DocURI           string `json:"doc_uri"`
	RelPath          string `json:"rel_path"`
	Title            string `json:"title"`
	Status           string `json:"status"`
	SourceURI        string `json:"source_uri"`
	ACLLevel         string `json:"acl_level"`
	VersionNo        int    `json:"version_no"`
	MessageCount     int    `json:"message_count"`
	ChannelVisibility string `json:"channel_visibility"`
}

// ThreadToKBConfig wires L2 SPI dependencies for Loop A.
type ThreadToKBConfig struct {
	ThreadReader       contracts.ThreadContextReader
	KBGateway          contracts.KBDocumentGateway
	Backlinks          BacklinkRecorder
	CardPoster         contracts.ChannelCardPoster
	NotifyOriginThread bool
	DefaultMaxMessages int
}

type pendingThreadLink struct {
	OrgID          string
	SpaceID        string
	SpaceSlug      string
	ConversationID string
	RootMessageID  int64
	SourceURI      string
}

// ThreadToKBMetrics exposes atomic counters for Loop A observability.
type ThreadToKBMetrics struct {
	DraftsCreated     int64
	BacklinksRecorded int64
	DepthHalted       int64
}

// ThreadToKBOrchestrator implements Issue #128 Loop A:
// Thread -> KB Draft/Proposal (with source_uri fdb://<space>/conversations/thread/<conv_id>/<root_id>)
// and bidirectional fdb:// backlink recording upon kb.doc.published.
type ThreadToKBOrchestrator struct {
	threads            contracts.ThreadContextReader
	kb                 contracts.KBDocumentGateway
	backlinks          BacklinkRecorder
	cards              contracts.ChannelCardPoster
	notifyOriginThread bool
	defaultMaxMessages int

	mu             sync.RWMutex
	pendingByFile  map[string]pendingThreadLink
	pendingByURI   map[string]pendingThreadLink
	recordedSet    map[string]struct{}
	recordedLedger []BacklinkRecord

	draftsCreated     atomic.Int64
	backlinksRecorded atomic.Int64
	depthHalted       atomic.Int64
}

// NewThreadToKBOrchestrator constructs a Loop A orchestrator.
func NewThreadToKBOrchestrator(cfg ThreadToKBConfig) *ThreadToKBOrchestrator {
	maxMsgs := cfg.DefaultMaxMessages
	if maxMsgs <= 0 {
		maxMsgs = 50
	}
	return &ThreadToKBOrchestrator{
		threads:            cfg.ThreadReader,
		kb:                 cfg.KBGateway,
		backlinks:          cfg.Backlinks,
		cards:              cfg.CardPoster,
		notifyOriginThread: cfg.NotifyOriginThread,
		defaultMaxMessages: maxMsgs,
		pendingByFile:      make(map[string]pendingThreadLink),
		pendingByURI:       make(map[string]pendingThreadLink),
		recordedSet:        make(map[string]struct{}),
	}
}

// Register attaches Loop A handlers (conv.thread.resolved & kb.doc.published) onto the Synergy Router.
func (o *ThreadToKBOrchestrator) Register(router *Router) ([]extsdk.Disposer, error) {
	if router == nil {
		return nil, errors.New("synergy: router is required")
	}
	d1, err := router.RegisterRoute("loop-a:thread-resolved", extsdk.EventConvThreadResolved, o.HandleThreadResolved)
	if err != nil {
		return nil, err
	}
	d2, err := router.RegisterRoute("loop-a:kb-doc-published", extsdk.EventKBDocPublished, o.HandleKBDocPublished)
	if err != nil {
		d1()
		return nil, err
	}
	return []extsdk.Disposer{d1, d2}, nil
}

// DistillThreadToKB reads an authorized thread transcript and creates a KB draft proposal
// carrying canonical source_uri: fdb://<space>/conversations/thread/<conv_id>/<root_id>.
func (o *ThreadToKBOrchestrator) DistillThreadToKB(ctx context.Context, in ThreadToKBInput) (*ThreadToKBResult, error) {
	if o == nil || o.threads == nil || o.kb == nil {
		return nil, fmt.Errorf("%w: thread reader and kb gateway are required", contracts.ErrSynergyInvalid)
	}
	if in.EventDepth >= extsdk.MaxEventDepth {
		o.depthHalted.Add(1)
		return nil, fmt.Errorf("%w: event_depth=%d", extsdk.ErrEventDepthExceeded, in.EventDepth)
	}

	orgID := strings.TrimSpace(in.OrgID)
	spaceID := strings.TrimSpace(in.SpaceID)
	convID := strings.TrimSpace(in.ConversationID)
	callerID := strings.TrimSpace(in.CallerUserID)
	if orgID == "" || spaceID == "" || convID == "" || in.RootMessageID <= 0 {
		return nil, fmt.Errorf("%w: org_id, space_id, conversation_id, and root_message_id (>0) are required", contracts.ErrSynergyInvalid)
	}
	if callerID == "" {
		return nil, fmt.Errorf("%w: caller_user_id is required", contracts.ErrSynergyInvalid)
	}

	maxMsgs := in.MaxMessages
	if maxMsgs <= 0 {
		maxMsgs = o.defaultMaxMessages
	}

	transcript, err := o.threads.ReadAuthorizedThread(ctx, orgID, spaceID, callerID, convID, in.RootMessageID, maxMsgs)
	if err != nil {
		return nil, err
	}
	if transcript == nil {
		return nil, fmt.Errorf("%w: thread transcript not found", contracts.ErrSynergyNotFound)
	}

	spaceSlug := firstNonEmpty(strings.TrimSpace(transcript.SpaceSlug), strings.TrimSpace(in.SpaceSlug), sanitizeURISegment(spaceID))
	sourceURI := BuildThreadURI(spaceSlug, convID, in.RootMessageID)
	if _, err := extsdk.ParseURI(sourceURI); err != nil {
		return nil, fmt.Errorf("%w: invalid source_uri %q: %v", contracts.ErrSynergyInvalid, sourceURI, err)
	}

	visibility := normalizeVisibility(transcript.Visibility)
	aclLevel := "space"
	var allowedPrincipals []string
	if visibility == "private" {
		aclLevel = "restricted"
		allowedPrincipals = []string{"user:" + callerID}
	}

	title := firstNonEmpty(strings.TrimSpace(in.Title), strings.TrimSpace(transcript.ChannelTitle), fmt.Sprintf("Thread Resolution #%d", in.RootMessageID))
	relPath := strings.TrimSpace(in.RelPath)
	if relPath == "" {
		relPath = fmt.Sprintf("threads/%s-%d.md", sanitizePathSegment(convID), in.RootMessageID)
	}

	contentMD := formatThreadDraftMarkdown(title, sourceURI, strings.TrimSpace(in.Summary), transcript)
	tags := dedupeStrings(append([]string{"thread-distilled"}, in.Tags...))

	docRef, err := o.kb.CreateDraftDocument(ctx, contracts.CreateKBDraftInput{
		OrgID:             orgID,
		SpaceID:           spaceID,
		RelPath:           relPath,
		Title:             title,
		ContentMD:         contentMD,
		SourceURI:         sourceURI,
		OwnerID:           callerID,
		ReviewerIDs:       dedupeStrings(in.ReviewerIDs),
		ACLLevel:          aclLevel,
		AllowedPrincipals: allowedPrincipals,
		Tags:              tags,
		ActorID:           callerID,
	})
	if err != nil {
		return nil, err
	}
	if docRef == nil {
		return nil, fmt.Errorf("%w: kb gateway returned empty doc ref", contracts.ErrSynergyInvalid)
	}

	docURI := strings.TrimSpace(docRef.URI)
	if docURI == "" && strings.TrimSpace(docRef.FileID) != "" {
		docURI = BuildKBDocURI(spaceSlug, docRef.FileID)
	}

	link := pendingThreadLink{
		OrgID:          orgID,
		SpaceID:        spaceID,
		SpaceSlug:      spaceSlug,
		ConversationID: convID,
		RootMessageID:  in.RootMessageID,
		SourceURI:      sourceURI,
	}
	o.mu.Lock()
	if docRef.FileID != "" {
		o.pendingByFile[docRef.FileID] = link
	}
	if docURI != "" {
		o.pendingByURI[docURI] = link
	}
	o.mu.Unlock()

	o.draftsCreated.Add(1)

	status := firstNonEmpty(strings.TrimSpace(docRef.LifecycleStatus), "draft")
	return &ThreadToKBResult{
		FileID:            docRef.FileID,
		DocURI:            docURI,
		RelPath:           firstNonEmpty(strings.TrimSpace(docRef.RelPath), relPath),
		Title:             firstNonEmpty(strings.TrimSpace(docRef.Title), title),
		Status:            status,
		SourceURI:         sourceURI,
		ACLLevel:          aclLevel,
		VersionNo:         docRef.VersionNo,
		MessageCount:      len(transcript.Messages),
		ChannelVisibility: visibility,
	}, nil
}

// HandleThreadResolved consumes conv.thread.resolved and triggers Loop A draft distillation.
func (o *ThreadToKBOrchestrator) HandleThreadResolved(ctx context.Context, evt *extsdk.DomainEvent) error {
	if evt == nil {
		return nil
	}
	depth := extsdk.ExtractEventDepth(evt)
	if depth >= extsdk.MaxEventDepth {
		o.depthHalted.Add(1)
		return fmt.Errorf("%w: event_depth=%d", extsdk.ErrEventDepthExceeded, depth)
	}
	payload, err := extsdk.DecodeEventData[extsdk.ConvThreadResolvedPayload](evt)
	if err != nil {
		return err
	}
	_, err = o.DistillThreadToKB(ctx, ThreadToKBInput{
		OrgID:          firstNonEmpty(payload.OrgID, evt.OrgID),
		SpaceID:        firstNonEmpty(payload.SpaceID, evt.SpaceID),
		SpaceSlug:      payload.SpaceSlug,
		ConversationID: payload.ConversationID,
		RootMessageID:  payload.RootMessageID,
		CallerUserID:   payload.ActorID,
		Summary:        payload.Summary,
		EventDepth:     depth,
	})
	return err
}

// HandleKBDocPublished consumes kb.doc.published and records bidirectional fdb:// backlinks
// between the published KB doc and its originating conversation thread.
func (o *ThreadToKBOrchestrator) HandleKBDocPublished(ctx context.Context, evt *extsdk.DomainEvent) error {
	if evt == nil {
		return nil
	}
	depth := extsdk.ExtractEventDepth(evt)
	if depth >= extsdk.MaxEventDepth {
		o.depthHalted.Add(1)
		return fmt.Errorf("%w: event_depth=%d", extsdk.ErrEventDepthExceeded, depth)
	}
	payload, err := extsdk.DecodeEventData[extsdk.KBDocPublishedPayload](evt)
	if err != nil {
		return err
	}

	orgID := firstNonEmpty(strings.TrimSpace(payload.OrgID), strings.TrimSpace(evt.OrgID))
	spaceID := firstNonEmpty(strings.TrimSpace(payload.SpaceID), strings.TrimSpace(evt.SpaceID))
	spaceSlug := firstNonEmpty(strings.TrimSpace(payload.SpaceSlug), sanitizeURISegment(spaceID))

	docURI := strings.TrimSpace(payload.DocURI)
	if docURI == "" && strings.TrimSpace(payload.FileID) != "" {
		docURI = BuildKBDocURI(spaceSlug, payload.FileID)
	}
	if docURI == "" {
		return nil
	}
	if _, err := extsdk.ParseURI(docURI); err != nil {
		return nil
	}

	sourceURI := strings.TrimSpace(payload.SourceURI)
	var pending pendingThreadLink
	var hasPending bool
	o.mu.RLock()
	if payload.FileID != "" {
		pending, hasPending = o.pendingByFile[payload.FileID]
	}
	if !hasPending && docURI != "" {
		pending, hasPending = o.pendingByURI[docURI]
	}
	o.mu.RUnlock()

	if sourceURI == "" && hasPending {
		sourceURI = pending.SourceURI
	}
	if sourceURI == "" {
		return nil
	}

	parsedSource, err := extsdk.ParseURI(sourceURI)
	if err != nil || parsedSource.Provider != extsdk.URIProviderConversations || parsedSource.Kind != "thread" {
		return nil
	}

	actorID := firstNonEmpty(strings.TrimSpace(payload.PublishedBy), strings.TrimSpace(payload.OwnerID))

	// Bidirectional fdb:// backlinks:
	// 1. KB Doc -> Thread (distilled_from)
	// 2. Thread -> KB Doc (cited_in)
	records := []BacklinkRecord{
		{
			OrgID:      orgID,
			SpaceID:    spaceID,
			SourceURI:  docURI,
			TargetURI:  sourceURI,
			Relation:   extsdk.BacklinkRelationDistilledFrom,
			ActorID:    actorID,
			ApprovalID: strings.TrimSpace(payload.ApprovalID),
		},
		{
			OrgID:      orgID,
			SpaceID:    spaceID,
			SourceURI:  sourceURI,
			TargetURI:  docURI,
			Relation:   extsdk.BacklinkRelationCitedIn,
			ActorID:    actorID,
			ApprovalID: strings.TrimSpace(payload.ApprovalID),
		},
	}

	for _, rec := range records {
		key := rec.SourceURI + "|" + rec.Relation + "|" + rec.TargetURI
		o.mu.Lock()
		_, exists := o.recordedSet[key]
		o.mu.Unlock()
		if exists {
			continue
		}
		if o.backlinks != nil {
			if err := o.backlinks.RecordBacklink(ctx, rec); err != nil {
				return err
			}
		}
		o.mu.Lock()
		if _, dup := o.recordedSet[key]; !dup {
			o.recordedSet[key] = struct{}{}
			o.recordedLedger = append(o.recordedLedger, rec)
			o.backlinksRecorded.Add(1)
		}
		o.mu.Unlock()
	}

	// Optional confirmation note back into the originating thread (respecting event_depth <= 2).
	if o.notifyOriginThread && o.cards != nil {
		nextDepth := depth + 1
		if nextDepth < extsdk.MaxEventDepth {
			convID, rootMsgID := parseThreadRefFromURI(parsedSource, pending)
			if convID != "" && rootMsgID > 0 {
				title := firstNonEmpty(strings.TrimSpace(payload.Title), payload.RelPath, docURI)
				_, _ = o.cards.PostStructuredMessage(ctx, contracts.PostChannelCardInput{
					OrgID:          orgID,
					SpaceID:        spaceID,
					ConversationID: convID,
					RootMessageID:  rootMsgID,
					MessageKind:    "summary",
					ContentMD:      fmt.Sprintf("Published to KB: **%s** (`%s`)", title, docURI),
					DedupeKey:      fmt.Sprintf("synergy:loop-a:backlink:%s:%s:v%d", spaceID, payload.FileID, payload.VersionNo),
					EventDepth:     nextDepth,
				})
			}
		}
	}

	return nil
}

// RecordedBacklinks returns a snapshot of all bidirectional backlinks recorded by this orchestrator.
func (o *ThreadToKBOrchestrator) RecordedBacklinks() []BacklinkRecord {
	o.mu.RLock()
	defer o.mu.RUnlock()
	out := make([]BacklinkRecord, len(o.recordedLedger))
	copy(out, o.recordedLedger)
	return out
}

// Metrics returns atomic counters for Loop A.
func (o *ThreadToKBOrchestrator) Metrics() ThreadToKBMetrics {
	return ThreadToKBMetrics{
		DraftsCreated:     o.draftsCreated.Load(),
		BacklinksRecorded: o.backlinksRecorded.Load(),
		DepthHalted:       o.depthHalted.Load(),
	}
}

// BuildThreadURI constructs a canonical fdb://<space>/conversations/thread/<conv_id>/<root_id> URI.
func BuildThreadURI(spaceSlug, convID string, rootMsgID int64) string {
	return fmt.Sprintf("fdb://%s/conversations/thread/%s/%d",
		sanitizeURISegment(spaceSlug),
		sanitizeURISegment(convID),
		rootMsgID,
	)
}

// BuildKBDocURI constructs a canonical fdb://<space>/kb/doc/<file_id> URI.
func BuildKBDocURI(spaceSlug, fileID string) string {
	return fmt.Sprintf("fdb://%s/kb/doc/%s",
		sanitizeURISegment(spaceSlug),
		sanitizeURISegment(fileID),
	)
}

func formatThreadDraftMarkdown(title, sourceURI, summary string, tr *contracts.ThreadTranscript) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", title)
	fmt.Fprintf(&b, "- **Source Thread**: `%s`\n", sourceURI)
	if tr.ChannelSlug != "" {
		fmt.Fprintf(&b, "- **Channel**: `#%s` (%s)\n", tr.ChannelSlug, normalizeVisibility(tr.Visibility))
	}
	if summary != "" {
		fmt.Fprintf(&b, "\n## Resolution Summary\n\n%s\n", summary)
	}
	if len(tr.Messages) > 0 {
		b.WriteString("\n## Thread Context\n\n")
		for _, msg := range tr.Messages {
			author := firstNonEmpty(strings.TrimSpace(msg.SenderLabel), strings.TrimSpace(msg.SenderID), "participant")
			content := strings.TrimSpace(msg.ContentMD)
			if content == "" {
				continue
			}
			fmt.Fprintf(&b, "- **%s**: %s\n", author, content)
		}
	}
	return b.String()
}

func parseThreadRefFromURI(parsed extsdk.ResourceURI, fallback pendingThreadLink) (string, int64) {
	if fallback.ConversationID != "" && fallback.RootMessageID > 0 {
		return fallback.ConversationID, fallback.RootMessageID
	}
	parts := strings.SplitN(parsed.ResourceID, "/", 2)
	if len(parts) < 2 {
		return "", 0
	}
	var rootID int64
	_, _ = fmt.Sscanf(parts[1], "%d", &rootID)
	return parts[0], rootID
}

func normalizeVisibility(v string) string {
	if strings.EqualFold(strings.TrimSpace(v), "private") {
		return "private"
	}
	return "space"
}

func sanitizeURISegment(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "default"
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			b.WriteByte(c)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "default"
	}
	return out
}

func sanitizePathSegment(s string) string {
	return strings.ToLower(sanitizeURISegment(s))
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func dedupeStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}
