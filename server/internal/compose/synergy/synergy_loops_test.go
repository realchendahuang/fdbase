package synergy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	extruntime "github.com/fdbase/fdbase/server/internal/ext/runtime"
	"github.com/fdbase/fdbase/server/internal/platform/drivers"
	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

// --- Thread-safe test doubles (zero pgx, pure L2 SPI) ---

type fakeThreadReader struct {
	mu          sync.RWMutex
	transcripts map[string]*contracts.ThreadTranscript
	audiences   map[string]*contracts.ChannelAudience
}

func (f *fakeThreadReader) ReadAuthorizedThread(_ context.Context, orgID, spaceID, _ string, convID string, rootMsgID int64, _ int) (*contracts.ThreadTranscript, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	tr, ok := f.transcripts[convID]
	if !ok {
		return nil, contracts.ErrSynergyNotFound
	}
	if tr.OrgID != orgID || tr.SpaceID != spaceID || tr.RootMessageID != rootMsgID {
		return nil, contracts.ErrSynergyForbidden
	}
	return tr, nil
}

func (f *fakeThreadReader) GetChannelAudience(_ context.Context, orgID, spaceID, convIDOrSlug string) (*contracts.ChannelAudience, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	aud, ok := f.audiences[convIDOrSlug]
	if !ok {
		return nil, contracts.ErrSynergyNotFound
	}
	if aud.OrgID != orgID || aud.SpaceID != spaceID {
		return nil, contracts.ErrSynergyForbidden
	}
	return aud, nil
}

type fakeKBGateway struct {
	mu            sync.Mutex
	createdDrafts []contracts.CreateKBDraftInput
	searchInputs  []contracts.EffectiveKBSearchInput
	searchHits    []contracts.EffectiveKBHit
	nextFileID    string
}

func (f *fakeKBGateway) CreateDraftDocument(_ context.Context, in contracts.CreateKBDraftInput) (*contracts.KBDocRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createdDrafts = append(f.createdDrafts, in)
	fid := f.nextFileID
	if fid == "" {
		fid = "doc-100"
	}
	return &contracts.KBDocRef{
		FileID:          fid,
		SpaceID:         in.SpaceID,
		RelPath:         in.RelPath,
		Title:           in.Title,
		URI:             "fdb://trade/kb/doc/" + fid,
		LifecycleStatus: "draft",
		VersionNo:       1,
	}, nil
}

func (f *fakeKBGateway) SearchEffectiveKnowledge(_ context.Context, in contracts.EffectiveKBSearchInput) ([]contracts.EffectiveKBHit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searchInputs = append(f.searchInputs, in)
	out := make([]contracts.EffectiveKBHit, len(f.searchHits))
	copy(out, f.searchHits)
	return out, nil
}

func (f *fakeKBGateway) EnsureDeclarativeKBAsset(context.Context, contracts.EnsureKBAssetInput) (*contracts.KBDocRef, error) {
	return nil, contracts.ErrSynergyNotFound
}

type fakeBacklinkRecorder struct {
	mu      sync.Mutex
	records []BacklinkRecord
}

func (f *fakeBacklinkRecorder) RecordBacklink(_ context.Context, rec BacklinkRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, rec)
	return nil
}

func (f *fakeBacklinkRecorder) Snapshot() []BacklinkRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]BacklinkRecord, len(f.records))
	copy(out, f.records)
	return out
}

type fakeCardPoster struct {
	mu      sync.Mutex
	posted  []contracts.PostChannelCardInput
	updated []contracts.UpdateApprovalCardInput
}

func (f *fakeCardPoster) PostStructuredMessage(_ context.Context, in contracts.PostChannelCardInput) (*contracts.PostedMessageRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posted = append(f.posted, in)
	return &contracts.PostedMessageRef{
		ConversationID: in.ConversationID,
		MessageID:      int64(len(f.posted)),
		Deduplicated:   false,
	}, nil
}

func (f *fakeCardPoster) UpdateApprovalCardState(_ context.Context, in contracts.UpdateApprovalCardInput) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updated = append(f.updated, in)
	return nil
}

func (f *fakeCardPoster) EnsureDeclarativeChannel(context.Context, contracts.EnsureChannelInput) (*contracts.ChannelRef, error) {
	return nil, contracts.ErrSynergyNotFound
}

func (f *fakeCardPoster) PostedSnapshot() []contracts.PostChannelCardInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]contracts.PostChannelCardInput, len(f.posted))
	copy(out, f.posted)
	return out
}

func (f *fakeCardPoster) UpdatedSnapshot() []contracts.UpdateApprovalCardInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]contracts.UpdateApprovalCardInput, len(f.updated))
	copy(out, f.updated)
	return out
}

type fakePathACLChecker struct {
	denyFileIDs map[string]bool
}

func (f *fakePathACLChecker) CheckPathRead(_ context.Context, _, _, _, _, fileID string) error {
	if f.denyFileIDs[fileID] {
		return contracts.ErrSynergyForbidden
	}
	return nil
}

type fakeTableGateway struct {
	mu     sync.Mutex
	inputs []TableQueryInput
	hits   []TableRowHit
}

func (f *fakeTableGateway) QueryTable(_ context.Context, in TableQueryInput) ([]TableRowHit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inputs = append(f.inputs, in)
	out := make([]TableRowHit, len(f.hits))
	copy(out, f.hits)
	return out, nil
}

type fakeApprovalRequester struct {
	mu     sync.Mutex
	inputs []CreateApprovalInput
	nextID string
}

func (f *fakeApprovalRequester) CreateApproval(_ context.Context, in CreateApprovalInput) (*ApprovalRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inputs = append(f.inputs, in)
	id := f.nextID
	if id == "" {
		id = "apr-9001"
	}
	return &ApprovalRef{
		ApprovalID:  id,
		Status:      "pending",
		Kind:        in.Kind,
		RiskLevel:   in.RiskLevel,
		RequestedBy: in.RequestedBy,
		ExpiresAt:   "2026-12-27T00:00:00Z",
	}, nil
}

// --- Loop A Tests ---

func TestLoopA_ThreadToKBAndBidirectionalBacklinks(t *testing.T) {
	threads := &fakeThreadReader{
		transcripts: map[string]*contracts.ThreadTranscript{
			"conv-trade-1": {
				OrgID:          "org-1",
				SpaceID:        "sp-trade",
				SpaceSlug:      "trade",
				ConversationID: "conv-trade-1",
				ChannelSlug:    "trade-ops",
				Visibility:     "space",
				RootMessageID:  42,
				ChannelTitle:   "Q4 Freight Surcharge Policy",
				Messages: []contracts.ThreadMessage{
					{MessageID: 42, SenderID: "usr-alice", SenderLabel: "Alice", ContentMD: "Apply 4% fuel surcharge above $95/bbl."},
					{MessageID: 43, SenderID: "usr-bob", SenderLabel: "Bob", ContentMD: "Confirmed by Ops leadership."},
				},
			},
		},
	}
	kb := &fakeKBGateway{nextFileID: "doc-q4-surcharge"}
	backlinks := &fakeBacklinkRecorder{}
	cards := &fakeCardPoster{}

	orch := NewThreadToKBOrchestrator(ThreadToKBConfig{
		ThreadReader:       threads,
		KBGateway:          kb,
		Backlinks:          backlinks,
		CardPoster:         cards,
		NotifyOriginThread: true,
	})

	router := NewRouter(RouterConfig{})
	disposers, err := orch.Register(router)
	if err != nil {
		t.Fatalf("Register Loop A: %v", err)
	}
	for _, d := range disposers {
		defer d()
	}

	// 1. Trigger via conv.thread.resolved CloudEvent.
	resolvedEvt, err := extsdk.NewDomainEventWithDepth(
		"evt-thread-resolved-1",
		extsdk.EventConvThreadResolved,
		"fdbase/ext-conversations",
		"org-1", "sp-trade", "fdb://trade/conversations/thread/conv-trade-1/42",
		0,
		extsdk.ConvThreadResolvedPayload{
			OrgID:          "org-1",
			SpaceID:        "sp-trade",
			SpaceSlug:      "trade",
			ConversationID: "conv-trade-1",
			RootMessageID:  42,
			Summary:        "Standardize 4% fuel surcharge threshold.",
			ActorID:        "usr-alice",
		},
	)
	if err != nil {
		t.Fatalf("NewDomainEventWithDepth: %v", err)
	}
	if err := router.HandleEvent(context.Background(), resolvedEvt); err != nil {
		t.Fatalf("HandleEvent(conv.thread.resolved): %v", err)
	}

	if len(kb.createdDrafts) != 1 {
		t.Fatalf("expected 1 created KB draft, got %d", len(kb.createdDrafts))
	}
	draft := kb.createdDrafts[0]
	wantSourceURI := "fdb://trade/conversations/thread/conv-trade-1/42"
	if draft.SourceURI != wantSourceURI {
		t.Fatalf("draft.SourceURI = %q, want %q", draft.SourceURI, wantSourceURI)
	}
	if draft.ACLLevel != "space" {
		t.Fatalf("draft.ACLLevel = %q, want space", draft.ACLLevel)
	}

	// 2. Publish the KB doc (HITL approved) -> triggers bidirectional fdb:// backlinks.
	pubEvt, err := extsdk.NewDomainEventWithDepth(
		"evt-kb-pub-1",
		extsdk.EventKBDocPublished,
		"fdbase/ext-vfs",
		"org-1", "sp-trade", "fdb://trade/kb/doc/doc-q4-surcharge",
		0,
		extsdk.KBDocPublishedPayload{
			OrgID:       "org-1",
			SpaceID:     "sp-trade",
			SpaceSlug:   "trade",
			FileID:      "doc-q4-surcharge",
			DocURI:      "fdb://trade/kb/doc/doc-q4-surcharge",
			RelPath:     draft.RelPath,
			Title:       "Q4 Freight Surcharge Policy",
			VersionNo:   1,
			SourceURI:   wantSourceURI,
			ApprovalID:  "apr-kb-1",
			ACLLevel:    "space",
			PublishedBy: "usr-mgr",
		},
	)
	if err != nil {
		t.Fatalf("NewDomainEventWithDepth(pub): %v", err)
	}
	if err := router.HandleEvent(context.Background(), pubEvt); err != nil {
		t.Fatalf("HandleEvent(kb.doc.published): %v", err)
	}
	// Duplicate delivery must be idempotent.
	if err := router.HandleEvent(context.Background(), pubEvt); err != nil {
		t.Fatalf("duplicate HandleEvent(kb.doc.published): %v", err)
	}

	recs := backlinks.Snapshot()
	if len(recs) != 2 {
		t.Fatalf("expected 2 bidirectional backlinks, got %d: %+v", len(recs), recs)
	}
	if recs[0].SourceURI != "fdb://trade/kb/doc/doc-q4-surcharge" || recs[0].TargetURI != wantSourceURI || recs[0].Relation != extsdk.BacklinkRelationDistilledFrom {
		t.Fatalf("unexpected forward backlink: %+v", recs[0])
	}
	if recs[1].SourceURI != wantSourceURI || recs[1].TargetURI != "fdb://trade/kb/doc/doc-q4-surcharge" || recs[1].Relation != extsdk.BacklinkRelationCitedIn {
		t.Fatalf("unexpected reverse backlink: %+v", recs[1])
	}

	posted := cards.PostedSnapshot()
	if len(posted) == 0 || posted[0].EventDepth != 1 || posted[0].RootMessageID != 42 {
		t.Fatalf("expected origin thread notification at depth 1, got %+v", posted)
	}

	m := orch.Metrics()
	if m.DraftsCreated != 1 || m.BacklinksRecorded != 2 {
		t.Fatalf("unexpected Loop A metrics: %+v", m)
	}
}

// --- Loop B Tests ---

func TestLoopB_KBGovernanceCards_DepthGuardAndZeroLeak(t *testing.T) {
	threads := &fakeThreadReader{
		audiences: map[string]*contracts.ChannelAudience{
			"kb-governance": {
				OrgID:          "org-1",
				SpaceID:        "sp-trade",
				SpaceSlug:      "trade",
				ConversationID: "conv-gov-pub",
				ChannelSlug:    "kb-governance",
				Visibility:     "space",
			},
			"conv-private-hr": {
				OrgID:          "org-1",
				SpaceID:        "sp-trade",
				SpaceSlug:      "trade",
				ConversationID: "conv-private-hr",
				ChannelSlug:    "hr-private",
				Visibility:     "private",
			},
		},
	}
	cards := &fakeCardPoster{}
	aclChecker := &fakePathACLChecker{denyFileIDs: map[string]bool{"doc-acl-denied": true}}

	sub := NewKBGovernanceCardSubscriber(KBGovernanceConfig{
		ThreadReader:       threads,
		CardPoster:         cards,
		PathACLChecker:     aclChecker,
		DefaultChannelSlug: "kb-governance",
	})

	router := NewRouter(RouterConfig{})
	disposers, err := sub.Register(router)
	if err != nil {
		t.Fatalf("Register Loop B: %v", err)
	}
	for _, d := range disposers {
		defer d()
	}

	// 1. Public KB doc published at depth 0 -> dispatches Tone IR + Markdown card at depth 1.
	pubOK, _ := extsdk.NewDomainEventWithDepth(
		"evt-b-1",
		extsdk.EventKBDocPublished,
		"fdbase/ext-vfs",
		"org-1", "sp-trade", "fdb://trade/kb/doc/doc-pub-1",
		0,
		extsdk.KBDocPublishedPayload{
			OrgID:       "org-1",
			SpaceID:     "sp-trade",
			SpaceSlug:   "trade",
			FileID:      "doc-pub-1",
			DocURI:      "fdb://trade/kb/doc/doc-pub-1",
			RelPath:     "sop/customs.md",
			Title:       "Customs Clearance SOP",
			VersionNo:   2,
			ACLLevel:    "space",
			PublishedBy: "usr-ops",
			Summary:     "Updated HS code checklist.",
		},
	)
	if err := router.HandleEvent(context.Background(), pubOK); err != nil {
		t.Fatalf("HandleEvent(pubOK): %v", err)
	}

	// 2. DECISIONS #20 Zero-Leak: restricted doc MUST NOT leak into public governance channel.
	pubRestricted, _ := extsdk.NewDomainEventWithDepth(
		"evt-b-2",
		extsdk.EventKBDocPublished,
		"fdbase/ext-vfs",
		"org-1", "sp-trade", "fdb://trade/kb/doc/doc-secret",
		0,
		extsdk.KBDocPublishedPayload{
			OrgID:     "org-1",
			SpaceID:   "sp-trade",
			SpaceSlug: "trade",
			FileID:    "doc-secret",
			Title:     "Executive Compensation Band",
			ACLLevel:  "restricted",
		},
	)
	if err := router.HandleEvent(context.Background(), pubRestricted); err != nil {
		t.Fatalf("HandleEvent(pubRestricted) should suppress cleanly, got: %v", err)
	}

	// 3. DECISIONS #20 Zero-Leak: path ACL denial for space:<space_id> principal also blocks public dispatch.
	pubACLDenied, _ := extsdk.NewDomainEventWithDepth(
		"evt-b-3",
		extsdk.EventKBDocPublished,
		"fdbase/ext-vfs",
		"org-1", "sp-trade", "fdb://trade/kb/doc/doc-acl-denied",
		0,
		extsdk.KBDocPublishedPayload{
			OrgID:     "org-1",
			SpaceID:   "sp-trade",
			SpaceSlug: "trade",
			FileID:    "doc-acl-denied",
			RelPath:   "restricted/pricing.md",
			Title:     "Secret Margin Floor",
			ACLLevel:  "space",
		},
	)
	if err := router.HandleEvent(context.Background(), pubACLDenied); err != nil {
		t.Fatalf("HandleEvent(pubACLDenied) should suppress cleanly, got: %v", err)
	}

	// 4. KB gap detected at depth 1 -> dispatches card at depth 2.
	gapOK, _ := extsdk.NewDomainEventWithDepth(
		"evt-b-4",
		extsdk.EventKBGapDetected,
		"fdbase/ext-vfs",
		"org-1", "sp-trade", "fdb://trade/kb/gap/gap-1",
		1,
		extsdk.KBGapDetectedPayload{
			OrgID:     "org-1",
			SpaceID:   "sp-trade",
			SpaceSlug: "trade",
			GapID:     "gap-1",
			Topic:     "EU CBAM Reporting",
			Query:     "How to file CBAM quarterly report?",
			MissCount: 7,
		},
	)
	if err := router.HandleEvent(context.Background(), gapOK); err != nil {
		t.Fatalf("HandleEvent(gapOK): %v", err)
	}

	// 5. DECISIONS #20 Zero-Leak: gap originating from a private thread MUST NOT leak to public channel.
	gapPrivate, _ := extsdk.NewDomainEventWithDepth(
		"evt-b-5",
		extsdk.EventKBGapDetected,
		"fdbase/ext-vfs",
		"org-1", "sp-trade", "fdb://trade/kb/gap/gap-priv",
		0,
		extsdk.KBGapDetectedPayload{
			OrgID:     "org-1",
			SpaceID:   "sp-trade",
			SpaceSlug: "trade",
			GapID:     "gap-priv",
			Topic:     "Private Severance Formula",
			SourceURI: "fdb://trade/conversations/thread/conv-private-hr/99",
			MissCount: 2,
		},
	)
	if err := router.HandleEvent(context.Background(), gapPrivate); err != nil {
		t.Fatalf("HandleEvent(gapPrivate) should suppress cleanly, got: %v", err)
	}

	// 6. Event-depth loop guard: incoming depth 2 would emit derived depth 3 (> 2) -> MUST halt!
	gapDepth2, _ := extsdk.NewDomainEventWithDepth(
		"evt-b-6",
		extsdk.EventKBGapDetected,
		"fdbase/ext-vfs",
		"org-1", "sp-trade", "fdb://trade/kb/gap/gap-depth2",
		2,
		extsdk.KBGapDetectedPayload{
			OrgID:     "org-1",
			SpaceID:   "sp-trade",
			SpaceSlug: "trade",
			GapID:     "gap-depth2",
			Topic:     "Looping Gap",
		},
	)
	if err := router.HandleEvent(context.Background(), gapDepth2); !errors.Is(err, extsdk.ErrEventDepthExceeded) {
		t.Fatalf("expected ErrEventDepthExceeded for depth 2 -> derived 3, got %v", err)
	}

	posted := cards.PostedSnapshot()
	if len(posted) != 2 {
		t.Fatalf("expected exactly 2 dispatched cards (pubOK + gapOK), got %d", len(posted))
	}
	if posted[0].EventDepth != 1 || !strings.Contains(posted[0].ContentMD, "Customs Clearance SOP") {
		t.Fatalf("unexpected pub card: %+v", posted[0])
	}
	if posted[1].EventDepth != 2 || !strings.Contains(posted[1].ContentMD, "EU CBAM Reporting") {
		t.Fatalf("unexpected gap card: %+v", posted[1])
	}

	// Verify Tone IR JSON schema_version on dispatched cards.
	for i, p := range posted {
		var doc map[string]any
		if err := json.Unmarshal(p.ContentJSON, &doc); err != nil {
			t.Fatalf("card[%d] invalid JSON: %v", i, err)
		}
		if doc["schema_version"] != "tone.blocks/v1" {
			t.Fatalf("card[%d] schema_version = %v, want tone.blocks/v1", i, doc["schema_version"])
		}
	}

	m := sub.Metrics()
	if m.PublishedCardsDispatched != 1 || m.GapCardsDispatched != 1 || m.ZeroLeakBlocked != 3 || m.DepthHalted != 1 {
		t.Fatalf("unexpected Loop B metrics: %+v", m)
	}
}

// --- Loop C Tests ---

func TestLoopC_InlineAgent_Decisions20PrincipalsAndApprovalCard(t *testing.T) {
	driverBus := drivers.NewMemoryEventBus()
	defer driverBus.Close()
	container := extruntime.NewContainer(extruntime.WithDriverEventBus(driverBus))

	threads := &fakeThreadReader{
		audiences: map[string]*contracts.ChannelAudience{
			"conv-public": {
				OrgID:          "org-1",
				SpaceID:        "sp-trade",
				SpaceSlug:      "trade",
				ConversationID: "conv-public",
				ChannelSlug:    "trade-general",
				Visibility:     "space",
			},
			"conv-private": {
				OrgID:          "org-1",
				SpaceID:        "sp-trade",
				SpaceSlug:      "trade",
				ConversationID: "conv-private",
				ChannelSlug:    "trade-exec",
				Visibility:     "private",
			},
		},
	}
	extruntime.Provide(container.RootScope(), CapThreadContextReader, contracts.ThreadContextReader(threads))

	kb := &fakeKBGateway{
		searchHits: []contracts.EffectiveKBHit{
			{
				FileID:  "doc-1",
				DocURI:  "fdb://trade/kb/doc/doc-1",
				RelPath: "sop/pricing.md",
				Title:   "Q4 Pricing Policy",
				Snippet: "Minimum margin floor is 18%.",
				Score:   0.95,
			},
		},
	}
	tables := &fakeTableGateway{
		hits: []TableRowHit{
			{TableSlug: "quotes", RowID: "q-101", Summary: "Northwind quote at 15% margin"},
		},
	}
	approvals := &fakeApprovalRequester{nextID: "apr-loopc-1"}
	cards := &fakeCardPoster{}

	coord := NewInlineAgentCoordinator(InlineAgentConfig{
		ThreadReader: threads,
		KBGateway:    kb,
		TableGateway: tables,
		Approvals:    approvals,
		CardPoster:   cards,
	})

	router, err := MountHostRouter(container)
	if err != nil {
		t.Fatalf("MountHostRouter: %v", err)
	}
	disp, err := coord.RegisterApprovalSync(router, ApprovalScopeFilter{
		AllowedKinds: []string{DefaultApprovalKindAgentWrite},
		OrgID:        "org-1",
		SpaceID:      "sp-trade",
	})
	if err != nil {
		t.Fatalf("RegisterApprovalSync: %v", err)
	}
	defer disp()

	// 1. Public channel execution with write action -> DECISIONS #20 MUST restrict caller_principals to ["space:sp-trade"] ONLY!
	resp, err := coord.ExecuteInlineAgent(context.Background(), InlineAgentRequest{
		OrgID:           "org-1",
		SpaceID:         "sp-trade",
		SpaceSlug:       "trade",
		ConversationID:  "conv-public",
		RootMessageID:   77,
		CallerUserID:    "usr-alice",
		Prompt:          "@Agent update quote q-101 margin to 16%",
		TableSlug:       "quotes",
		ExtraPrincipals: []string{"group:vip-execs", "user:usr-alice"},
		ProposedAction: &ProposedToolAction{
			ToolName:    "tables.update_row",
			Title:       "Update Northwind Quote Margin",
			Description: "Lower margin from 18% to 16% for Q4 renewal.",
			Mode:        "write",
			RiskLevel:   "high",
			Scope:       []string{"tables:quotes", "row:q-101"},
			Parameters: map[string]any{
				"row_id":     "q-101",
				"margin_pct": "16%",
			},
		},
	})
	if err != nil {
		t.Fatalf("ExecuteInlineAgent(public): %v", err)
	}

	if resp.ChannelVisibility != "space" {
		t.Fatalf("ChannelVisibility = %q, want space", resp.ChannelVisibility)
	}
	if len(resp.CallerPrincipals) != 1 || resp.CallerPrincipals[0] != "space:sp-trade" {
		t.Fatalf("DECISIONS #20 violation: public channel CallerPrincipals = %v, want [space:sp-trade]", resp.CallerPrincipals)
	}
	if len(kb.searchInputs) != 1 || len(kb.searchInputs[0].CallerPrincipals) != 1 || kb.searchInputs[0].CallerPrincipals[0] != "space:sp-trade" || !kb.searchInputs[0].EffectiveOnly {
		t.Fatalf("KB search did not enforce EffectiveOnly + space-only principal: %+v", kb.searchInputs)
	}
	if len(tables.inputs) != 1 || len(tables.inputs[0].CallerPrincipals) != 1 || tables.inputs[0].CallerPrincipals[0] != "space:sp-trade" {
		t.Fatalf("Table query did not enforce space-only principal: %+v", tables.inputs)
	}
	if !resp.RequiresApproval || resp.Approval == nil || resp.Approval.ApprovalID != "apr-loopc-1" {
		t.Fatalf("expected L1 approval creation, got %+v", resp)
	}

	// Verify tone.blocks/v1 ApprovalActionCard payload structure.
	var toneDoc struct {
		SchemaVersion string `json:"schema_version"`
		Blocks        []struct {
			Type      string           `json:"type"`
			RiskLevel string           `json:"riskLevel"`
			Scope     []string         `json:"scope"`
			Props     map[string]any   `json:"props"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal(resp.ApprovalCardToneIR, &toneDoc); err != nil {
		t.Fatalf("unmarshal ApprovalCardToneIR: %v", err)
	}
	if toneDoc.SchemaVersion != "tone.blocks/v1" || len(toneDoc.Blocks) != 1 || toneDoc.Blocks[0].Type != "ApprovalActionCard" {
		t.Fatalf("unexpected Tone IR ApprovalActionCard: %+v", toneDoc)
	}
	if toneDoc.Blocks[0].Props["approval_id"] != "apr-loopc-1" || toneDoc.Blocks[0].Props["requested_by"] != "usr-alice" {
		t.Fatalf("unexpected ApprovalActionCard props: %+v", toneDoc.Blocks[0].Props)
	}

	// 2. Private channel read-only execution includes user principal and skips approval.
	privResp, err := coord.ExecuteInlineAgent(context.Background(), InlineAgentRequest{
		OrgID:          "org-1",
		SpaceID:        "sp-trade",
		ConversationID: "conv-private",
		CallerUserID:   "usr-alice",
		Prompt:         "@Agent summarize pricing policy",
	})
	if err != nil {
		t.Fatalf("ExecuteInlineAgent(private): %v", err)
	}
	if privResp.RequiresApproval {
		t.Fatalf("read-only call should not require approval")
	}
	if len(privResp.CallerPrincipals) != 2 || privResp.CallerPrincipals[0] != "space:sp-trade" || privResp.CallerPrincipals[1] != "user:usr-alice" {
		t.Fatalf("private channel CallerPrincipals = %v, want [space:sp-trade user:usr-alice]", privResp.CallerPrincipals)
	}

	// 3. Emit approval.decided -> Router forwards to Loop C -> updates inline approval card state.
	now := time.Now().UTC()
	decidedEvt, err := extsdk.NewDomainEvent(
		"evt-apv-decided-1",
		extsdk.EventApprovalDecided,
		"fdbase/core/approvals",
		"org-1", "sp-trade", "fdb://trade/approvals/request/apr-loopc-1",
		extsdk.ApprovalDecidedPayload{
			ApprovalID:     "apr-loopc-1",
			OrgID:          "org-1",
			SpaceID:        "sp-trade",
			ConversationID: "conv-public",
			Kind:           DefaultApprovalKindAgentWrite,
			Status:         "approved",
			Decision:       "approved",
			DecidedBy:      "usr-mgr",
			DecisionNote:   "Approved for Q4 strategic account.",
			DecidedAt:      &now,
		},
	)
	if err != nil {
		t.Fatalf("NewDomainEvent(decided): %v", err)
	}
	if err := container.RootScope().PublishEvent(context.Background(), decidedEvt); err != nil {
		t.Fatalf("PublishEvent(decided): %v", err)
	}

	updated := cards.UpdatedSnapshot()
	if len(updated) != 1 || updated[0].ApprovalID != "apr-loopc-1" || updated[0].Status != "approved" || updated[0].DecidedBy != "usr-mgr" {
		t.Fatalf("expected approval card update, got %+v", updated)
	}

	// 4. Concurrent race test across Loop C executions.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = coord.ExecuteInlineAgent(context.Background(), InlineAgentRequest{
				OrgID:          "org-1",
				SpaceID:        "sp-trade",
				ConversationID: "conv-public",
				CallerUserID:   "usr-bob",
				Prompt:         "@Agent check policy",
			})
		}()
	}
	wg.Wait()

	m := coord.Metrics()
	if m.ExecutionsTotal != 10 || m.ApprovalsCreated != 1 || m.ApprovalCardsUpdated != 1 || m.PublicZeroLeakScoped != 9 {
		t.Fatalf("unexpected Loop C metrics: %+v", m)
	}
}
