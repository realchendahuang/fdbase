package fitoutwire_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/fdbase/fdbase/server/internal/compose/fitoutwire"
	"github.com/fdbase/fdbase/server/internal/ext/fitout"
)

// --- In-Memory L2 SPI Fakes for Pure Unit Testing (Zero DB Required) ---

type fakeChannelSPI struct {
	mu           sync.Mutex
	available    bool
	unavailMsg   string
	bySlug       map[string]*fitout.ChannelState
	byID         map[string]*fitout.ChannelState
	nextID       int
	createCalls  int
	updateCalls  int
	archiveCalls int
}

func newFakeChannelSPI(available bool, unavailMsg string) *fakeChannelSPI {
	return &fakeChannelSPI{
		available:  available,
		unavailMsg: unavailMsg,
		bySlug:     make(map[string]*fitout.ChannelState),
		byID:       make(map[string]*fitout.ChannelState),
	}
}

func (f *fakeChannelSPI) Available(_ context.Context) (bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.available, f.unavailMsg
}

func (f *fakeChannelSPI) GetChannelBySlug(_ context.Context, _, _, slug string) (*fitout.ChannelState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.bySlug[slug]
	if !ok {
		return nil, fitout.ErrDeclarativeResourceNotFound
	}
	cp := *st
	cp.DefaultAgents = append([]string(nil), st.DefaultAgents...)
	return &cp, nil
}

func (f *fakeChannelSPI) CreateChannel(_ context.Context, _, spaceID, _ string, spec fitout.ChannelSpec) (*fitout.ChannelState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createCalls++
	f.nextID++
	id := fmt.Sprintf("ch-%d", f.nextID)
	st := &fitout.ChannelState{
		ID:              id,
		Slug:            spec.Slug,
		SpaceID:         spaceID,
		SpaceSlug:       spec.SpaceSlug,
		Title:           spec.Title,
		Visibility:      spec.Visibility,
		Topic:           spec.Topic,
		PinnedWelcomeMD: spec.PinnedWelcomeMD,
		DefaultAgents:   append([]string(nil), spec.DefaultAgents...),
	}
	f.bySlug[spec.Slug] = st
	f.byID[id] = st
	cp := *st
	return &cp, nil
}

func (f *fakeChannelSPI) UpdateChannel(_ context.Context, _, channelID, _ string, spec fitout.ChannelSpec) (*fitout.ChannelState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updateCalls++
	st, ok := f.byID[channelID]
	if !ok {
		return nil, fitout.ErrDeclarativeResourceNotFound
	}
	st.Title = spec.Title
	st.Visibility = spec.Visibility
	st.Topic = spec.Topic
	st.PinnedWelcomeMD = spec.PinnedWelcomeMD
	st.DefaultAgents = append([]string(nil), spec.DefaultAgents...)
	st.Archived = false
	cp := *st
	return &cp, nil
}

func (f *fakeChannelSPI) ArchiveChannel(_ context.Context, _, channelID, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.archiveCalls++
	if st, ok := f.byID[channelID]; ok {
		st.Archived = true
	}
	return nil
}

type fakeKBDocSPI struct {
	mu           sync.Mutex
	available    bool
	unavailMsg   string
	docs         map[string]*fitout.KBDocState
	nextID       int
	upsertCalls  int
	archiveCalls int
}

func newFakeKBDocSPI(available bool, unavailMsg string) *fakeKBDocSPI {
	return &fakeKBDocSPI{
		available:  available,
		unavailMsg: unavailMsg,
		docs:       make(map[string]*fitout.KBDocState),
	}
}

func (f *fakeKBDocSPI) Available(_ context.Context) (bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.available, f.unavailMsg
}

func (f *fakeKBDocSPI) key(spaceSlug, relPath string) string {
	return strings.TrimSpace(spaceSlug) + ":" + strings.TrimSpace(relPath)
}

func (f *fakeKBDocSPI) GetKBDoc(_ context.Context, _, _, spaceSlug, relPath string) (*fitout.KBDocState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.docs[f.key(spaceSlug, relPath)]
	if !ok {
		return nil, fitout.ErrDeclarativeResourceNotFound
	}
	cp := *st
	cp.TaxonomyTags = append([]string(nil), st.TaxonomyTags...)
	return &cp, nil
}

func (f *fakeKBDocSPI) UpsertKBDoc(_ context.Context, _, spaceID, spaceSlug, _ string, spec fitout.KBDocSpec, resolvedContent string) (*fitout.KBDocState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.upsertCalls++
	k := f.key(spaceSlug, spec.RelPath)
	st, ok := f.docs[k]
	if !ok {
		f.nextID++
		st = &fitout.KBDocState{
			ID:        fmt.Sprintf("kbdoc-%d", f.nextID),
			SpaceID:   spaceID,
			SpaceSlug: spaceSlug,
			RelPath:   spec.RelPath,
		}
		f.docs[k] = st
	}
	st.Title = spec.Title
	st.ContentMD = resolvedContent
	st.LifecycleStatus = spec.LifecycleStatus
	st.TaxonomyTags = append([]string(nil), spec.TaxonomyTags...)
	st.Archived = false
	cp := *st
	return &cp, nil
}

func (f *fakeKBDocSPI) ArchiveKBDoc(_ context.Context, _, _, spaceSlug, relPath, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.archiveCalls++
	if st, ok := f.docs[f.key(spaceSlug, relPath)]; ok {
		st.Archived = true
	}
	return nil
}

type fakeResidentAgentSPI struct {
	mu              sync.Mutex
	available       bool
	unavailMsg      string
	bySlug          map[string]*fitout.ResidentAgentState
	byID            map[string]*fitout.ResidentAgentState
	nextID          int
	createCalls     int
	updateCalls     int
	deactivateCalls int
}

func newFakeResidentAgentSPI(available bool, unavailMsg string) *fakeResidentAgentSPI {
	return &fakeResidentAgentSPI{
		available:  available,
		unavailMsg: unavailMsg,
		bySlug:     make(map[string]*fitout.ResidentAgentState),
		byID:       make(map[string]*fitout.ResidentAgentState),
	}
}

func (f *fakeResidentAgentSPI) Available(_ context.Context) (bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.available, f.unavailMsg
}

func (f *fakeResidentAgentSPI) GetResidentAgentBySlug(_ context.Context, _, _, slug string) (*fitout.ResidentAgentState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.bySlug[slug]
	if !ok {
		return nil, fitout.ErrDeclarativeResourceNotFound
	}
	cp := *st
	cp.AllowedTools = append([]string(nil), st.AllowedTools...)
	return &cp, nil
}

func (f *fakeResidentAgentSPI) CreateResidentAgent(_ context.Context, _, spaceID, _ string, spec fitout.ResidentAgentSpec) (*fitout.ResidentAgentState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createCalls++
	f.nextID++
	id := fmt.Sprintf("agent-%d", f.nextID)
	st := &fitout.ResidentAgentState{
		ID:           id,
		Slug:         spec.Slug,
		SpaceID:      spaceID,
		SpaceSlug:    spec.SpaceSlug,
		DisplayName:  spec.DisplayName,
		RolePrompt:   spec.RolePrompt,
		WakeupPolicy: spec.WakeupPolicy,
		AllowedTools: append([]string(nil), spec.AllowedTools...),
		Enabled:      true,
	}
	f.bySlug[spec.Slug] = st
	f.byID[id] = st
	cp := *st
	return &cp, nil
}

func (f *fakeResidentAgentSPI) UpdateResidentAgent(_ context.Context, _, agentID, _ string, spec fitout.ResidentAgentSpec) (*fitout.ResidentAgentState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updateCalls++
	st, ok := f.byID[agentID]
	if !ok {
		return nil, fitout.ErrDeclarativeResourceNotFound
	}
	st.DisplayName = spec.DisplayName
	st.RolePrompt = spec.RolePrompt
	st.WakeupPolicy = spec.WakeupPolicy
	st.AllowedTools = append([]string(nil), spec.AllowedTools...)
	st.Enabled = true
	cp := *st
	return &cp, nil
}

func (f *fakeResidentAgentSPI) DeactivateResidentAgent(_ context.Context, _, agentID, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deactivateCalls++
	if st, ok := f.byID[agentID]; ok {
		st.Enabled = false
	}
	return nil
}

func ledgerToMap(entries []fitout.AssetLedgerEntry) map[string]fitout.AssetLedgerEntry {
	out := make(map[string]fitout.AssetLedgerEntry, len(entries))
	for _, e := range entries {
		out[e.LedgerKey()] = e
	}
	return out
}

func TestMaterializerDeclarative_IdempotentApplyAndAtomicRollbackOnError(t *testing.T) {
	ctx := context.Background()
	chSPI := newFakeChannelSPI(true, "")
	kbSPI := newFakeKBDocSPI(true, "")
	agSPI := newFakeResidentAgentSPI(true, "")

	mat := fitoutwire.NewMaterializer(fitoutwire.Deps{
		ChannelSPI:       chSPI,
		KBDocSPI:         kbSPI,
		ResidentAgentSPI: agSPI,
	})

	spec := fitout.Spec{
		SchemaVersion: fitout.SpecSchemaVersion,
		Slug:          "team-collab",
		Version:       "1.0.0",
		Name:          fitout.LocalizedText{EN: "Team Collab"},
		Channels: []fitout.ChannelSpec{
			{
				Slug:            "general",
				Title:           "General",
				Visibility:      "public",
				Topic:           "General updates",
				PinnedWelcomeMD: "Welcome to General",
				DefaultAgents:   []string{"helper-bot"},
			},
			{
				Slug:       "ops",
				Title:      "Ops",
				Visibility: "private",
			},
		},
		KBDocs: []fitout.KBDocSpec{
			{
				RelPath:         "docs/welcome.md",
				Title:           "Welcome Doc",
				ContentMD:       "# Welcome\nInline markdown content.",
				LifecycleStatus: "active",
				TaxonomyTags:    []string{"starter"},
			},
			{
				RelPath:         "docs/handbook.md",
				Title:           "Handbook",
				AssetRef:        "assets/kb/handbook.md",
				LifecycleStatus: "published",
				TaxonomyTags:    []string{"guide"},
			},
		},
		ResidentAgents: []fitout.ResidentAgentSpec{
			{
				Slug:         "helper-bot",
				DisplayName:  "Helper Bot",
				RolePrompt:   "Assist team members.",
				WakeupPolicy: "on_mention",
				AllowedTools: []string{"kb.search"},
			},
		},
	}
	files := map[string][]byte{
		"assets/kb/handbook.md": []byte("# Handbook v1\nLoaded from archive asset_ref."),
	}

	// 1. First apply creates all declarative resources.
	st1, err := mat.MaterializeStaged(ctx, fitout.MaterializeRequest{
		OrgID:   "org-1",
		SpaceID: "sp-1",
		Slug:    spec.Slug,
		Version: spec.Version,
		Actor:   "user-1",
		Spec:    spec,
		Files:   files,
	})
	if err != nil {
		t.Fatalf("first MaterializeStaged: %v", err)
	}
	if st1.Report.Channels.Created != 2 || st1.Report.KBDocs.Created != 2 || st1.Report.ResidentAgents.Created != 1 {
		t.Fatalf("unexpected first-apply report: ch=%+v kb=%+v ag=%+v", st1.Report.Channels, st1.Report.KBDocs, st1.Report.ResidentAgents)
	}
	if len(st1.Report.ComponentStatuses) != 3 {
		t.Fatalf("expected 3 ready component statuses, got %+v", st1.Report.ComponentStatuses)
	}
	for _, cs := range st1.Report.ComponentStatuses {
		if cs.Status != fitout.ComponentStatusReady {
			t.Fatalf("expected ready component status, got %+v", cs)
		}
	}

	// 2. Re-running identical apply is 100% idempotent (0 creates, 0 updates, all reused).
	st2, err := mat.MaterializeStaged(ctx, fitout.MaterializeRequest{
		OrgID:       "org-1",
		SpaceID:     "sp-1",
		Slug:        spec.Slug,
		Version:     spec.Version,
		Actor:       "user-1",
		Spec:        spec,
		Files:       files,
		PriorLedger: ledgerToMap(st1.LedgerEntries),
	})
	if err != nil {
		t.Fatalf("second idempotent MaterializeStaged: %v", err)
	}
	if st2.Report.Channels.Created != 0 || st2.Report.Channels.Updated != 0 || st2.Report.Channels.Reused != 2 {
		t.Fatalf("expected channels idempotently reused, got %+v", st2.Report.Channels)
	}
	if st2.Report.KBDocs.Created != 0 || st2.Report.KBDocs.Updated != 0 || st2.Report.KBDocs.Reused != 2 {
		t.Fatalf("expected kb_docs idempotently reused, got %+v", st2.Report.KBDocs)
	}
	if st2.Report.ResidentAgents.Created != 0 || st2.Report.ResidentAgents.Updated != 0 || st2.Report.ResidentAgents.Reused != 1 {
		t.Fatalf("expected resident_agents idempotently reused, got %+v", st2.Report.ResidentAgents)
	}
	if chSPI.createCalls != 2 || chSPI.updateCalls != 0 || kbSPI.upsertCalls != 2 || agSPI.createCalls != 1 || agSPI.updateCalls != 0 {
		t.Fatalf("expected zero extra write calls on idempotent reapply, got ch=(%d,%d) kb=%d ag=(%d,%d)",
			chSPI.createCalls, chSPI.updateCalls, kbSPI.upsertCalls, agSPI.createCalls, agSPI.updateCalls)
	}

	// 3. Failure mid-materialization (missing kb_docs asset_ref) runs LIFO rollback on newly created channel & agent!
	chFailSPI := newFakeChannelSPI(true, "")
	kbFailSPI := newFakeKBDocSPI(true, "")
	agFailSPI := newFakeResidentAgentSPI(true, "")
	matFail := fitoutwire.NewMaterializer(fitoutwire.Deps{
		ChannelSPI:       chFailSPI,
		KBDocSPI:         kbFailSPI,
		ResidentAgentSPI: agFailSPI,
	})
	_, err = matFail.MaterializeStaged(ctx, fitout.MaterializeRequest{
		OrgID:   "org-1",
		SpaceID: "sp-1",
		Slug:    spec.Slug,
		Version: spec.Version,
		Actor:   "user-1",
		Spec:    spec,
		Files:   map[string][]byte{}, // missing assets/kb/handbook.md!
	})
	if err == nil || !strings.Contains(err.Error(), "assets/kb/handbook.md") {
		t.Fatalf("expected missing asset_ref error, got %v", err)
	}
	if chFailSPI.archiveCalls != 2 || agFailSPI.deactivateCalls != 1 {
		t.Fatalf("expected LIFO rollback to archive 2 created channels & deactivate 1 agent, got chArch=%d agDeact=%d",
			chFailSPI.archiveCalls, agFailSPI.deactivateCalls)
	}
}

func TestMaterializerDeclarative_Day2UpgradeRollbackAndUninstallWithL5DriftProtection(t *testing.T) {
	ctx := context.Background()
	chSPI := newFakeChannelSPI(true, "")
	kbSPI := newFakeKBDocSPI(true, "")
	agSPI := newFakeResidentAgentSPI(true, "")

	mat := fitoutwire.NewMaterializer(fitoutwire.Deps{
		ChannelSPI:       chSPI,
		KBDocSPI:         kbSPI,
		ResidentAgentSPI: agSPI,
	})

	specV1 := fitout.Spec{
		SchemaVersion: fitout.SpecSchemaVersion,
		Slug:          "day2-suite",
		Version:       "1.0.0",
		Name:          fitout.LocalizedText{EN: "Day-2 Suite"},
		Channels: []fitout.ChannelSpec{
			{Slug: "custom-ch", Title: "Custom Ch v1", Visibility: "public", Topic: "v1"},
			{Slug: "stock-ch", Title: "Stock Ch v1", Visibility: "public", Topic: "v1"},
		},
		KBDocs: []fitout.KBDocSpec{
			{RelPath: "docs/custom.md", Title: "Custom Doc v1", ContentMD: "v1 body", LifecycleStatus: "active"},
			{RelPath: "docs/stock.md", Title: "Stock Doc v1", ContentMD: "v1 body", LifecycleStatus: "active"},
		},
		ResidentAgents: []fitout.ResidentAgentSpec{
			{Slug: "custom-bot", DisplayName: "Custom Bot v1", RolePrompt: "v1 prompt", WakeupPolicy: "on_mention"},
			{Slug: "stock-bot", DisplayName: "Stock Bot v1", RolePrompt: "v1 prompt", WakeupPolicy: "on_mention"},
		},
	}

	// 1. Install v1.0.0
	stV1, err := mat.MaterializeStaged(ctx, fitout.MaterializeRequest{
		OrgID:   "org-1",
		SpaceID: "sp-1",
		Slug:    specV1.Slug,
		Version: specV1.Version,
		Spec:    specV1,
	})
	if err != nil {
		t.Fatalf("install v1.0.0: %v", err)
	}
	ledgerV1 := ledgerToMap(stV1.LedgerEntries)

	// 2. Customer customizes custom-ch, docs/custom.md, and custom-bot in L5!
	chSPI.bySlug["custom-ch"].Topic = "Customer L5 Topic"
	kbSPI.docs[kbSPI.key("", "docs/custom.md")].ContentMD = "Customer L5 Handbook"
	agSPI.bySlug["custom-bot"].RolePrompt = "Customer L5 Prompt"

	// 3. Dry-run InspectDrift detects all 3 L5 customizations cleanly.
	drifts, _, err := mat.InspectDrift(ctx, fitout.DriftCheckRequest{
		OrgID:       "org-1",
		SpaceID:     "sp-1",
		Slug:        specV1.Slug,
		Spec:        specV1,
		PriorLedger: ledgerV1,
	})
	if err != nil {
		t.Fatalf("InspectDrift: %v", err)
	}
	if len(drifts) != 3 {
		t.Fatalf("expected exactly 3 L5 drifts (channel, kb_doc, resident_agent), got %d: %+v", len(drifts), drifts)
	}

	// 4. Day-2 Upgrade to v1.1.0 (ForceOverwriteDrift=false):
	//    - Preserves all 3 L5 customized resources;
	//    - Updates all 3 unmodified stock resources;
	//    - Creates 1 new v1.1.0-only channel `v11-only-ch`.
	specV11 := fitout.Spec{
		SchemaVersion: fitout.SpecSchemaVersion,
		Slug:          "day2-suite",
		Version:       "1.1.0",
		Name:          fitout.LocalizedText{EN: "Day-2 Suite"},
		Channels: []fitout.ChannelSpec{
			{Slug: "custom-ch", Title: "Custom Ch v1.1", Visibility: "public", Topic: "v1.1"},
			{Slug: "stock-ch", Title: "Stock Ch v1.1", Visibility: "public", Topic: "v1.1"},
			{Slug: "v11-only-ch", Title: "v1.1 Only", Visibility: "org", Topic: "new"},
		},
		KBDocs: []fitout.KBDocSpec{
			{RelPath: "docs/custom.md", Title: "Custom Doc v1.1", ContentMD: "v1.1 body", LifecycleStatus: "published"},
			{RelPath: "docs/stock.md", Title: "Stock Doc v1.1", ContentMD: "v1.1 body", LifecycleStatus: "published"},
		},
		ResidentAgents: []fitout.ResidentAgentSpec{
			{Slug: "custom-bot", DisplayName: "Custom Bot v1.1", RolePrompt: "v1.1 prompt", WakeupPolicy: "always"},
			{Slug: "stock-bot", DisplayName: "Stock Bot v1.1", RolePrompt: "v1.1 prompt", WakeupPolicy: "always"},
		},
	}

	stV11, err := mat.MaterializeStaged(ctx, fitout.MaterializeRequest{
		OrgID:               "org-1",
		SpaceID:             "sp-1",
		Slug:                specV11.Slug,
		Version:             specV11.Version,
		Spec:                specV11,
		PriorLedger:         ledgerV1,
		ForceOverwriteDrift: false,
	})
	if err != nil {
		t.Fatalf("upgrade v1.1.0: %v", err)
	}
	if stV11.Report.Channels.Preserved != 1 || stV11.Report.Channels.Updated != 1 || stV11.Report.Channels.Created != 1 {
		t.Fatalf("unexpected v1.1.0 channel report: %+v", stV11.Report.Channels)
	}
	if stV11.Report.KBDocs.Preserved != 1 || stV11.Report.KBDocs.Updated != 1 {
		t.Fatalf("unexpected v1.1.0 kb_docs report: %+v", stV11.Report.KBDocs)
	}
	if stV11.Report.ResidentAgents.Preserved != 1 || stV11.Report.ResidentAgents.Updated != 1 {
		t.Fatalf("unexpected v1.1.0 resident_agents report: %+v", stV11.Report.ResidentAgents)
	}
	if chSPI.bySlug["custom-ch"].Topic != "Customer L5 Topic" || chSPI.bySlug["stock-ch"].Topic != "v1.1" {
		t.Fatalf("L5 channel drift preservation failed: custom=%q stock=%q", chSPI.bySlug["custom-ch"].Topic, chSPI.bySlug["stock-ch"].Topic)
	}
	if kbSPI.docs[kbSPI.key("", "docs/custom.md")].ContentMD != "Customer L5 Handbook" || kbSPI.docs[kbSPI.key("", "docs/stock.md")].ContentMD != "v1.1 body" {
		t.Fatalf("L5 kb_doc drift preservation failed")
	}
	if agSPI.bySlug["custom-bot"].RolePrompt != "Customer L5 Prompt" || agSPI.bySlug["stock-bot"].RolePrompt != "v1.1 prompt" {
		t.Fatalf("L5 resident_agent drift preservation failed")
	}

	// 5. Day-2 Rollback to v1.0.0 with L5 drift preservation:
	//    - Preserves all 3 L5 customized resources;
	//    - Restores unmodified stock resources back to v1.0.0;
	//    - Deactivates unmodified v1.1.0-only channel `v11-only-ch`.
	ledgerV11 := ledgerToMap(stV11.LedgerEntries)
	stRB, err := mat.MaterializeStaged(ctx, fitout.MaterializeRequest{
		OrgID:               "org-1",
		SpaceID:             "sp-1",
		Slug:                specV1.Slug,
		Version:             specV1.Version,
		Spec:                specV1,
		PriorLedger:         ledgerV11,
		ForceOverwriteDrift: false,
		IsRollback:          true,
	})
	if err != nil {
		t.Fatalf("rollback v1.0.0: %v", err)
	}
	if chSPI.bySlug["custom-ch"].Topic != "Customer L5 Topic" || chSPI.bySlug["stock-ch"].Topic != "v1" {
		t.Fatalf("rollback L5 channel check failed: custom=%q stock=%q", chSPI.bySlug["custom-ch"].Topic, chSPI.bySlug["stock-ch"].Topic)
	}
	if kbSPI.docs[kbSPI.key("", "docs/custom.md")].ContentMD != "Customer L5 Handbook" || kbSPI.docs[kbSPI.key("", "docs/stock.md")].ContentMD != "v1 body" {
		t.Fatalf("rollback L5 kb_doc check failed")
	}
	if agSPI.bySlug["custom-bot"].RolePrompt != "Customer L5 Prompt" || agSPI.bySlug["stock-bot"].RolePrompt != "v1 prompt" {
		t.Fatalf("rollback L5 resident_agent check failed")
	}

	// Deactivate v1.1.0-only removed entries (and simulate Uninstall across all ledger entries):
	// Unmodified fitout-owned resources MUST be archived/deactivated; L5-drifted resources MUST be preserved!
	if err := mat.DeactivateBundleAssets(ctx, "org-1", specV1.Slug, stV11.LedgerEntries); err != nil {
		t.Fatalf("DeactivateBundleAssets on uninstall: %v", err)
	}
	if !chSPI.bySlug["v11-only-ch"].Archived {
		t.Fatalf("expected unmodified v11-only-ch to be archived on rollback/uninstall")
	}
	if chSPI.bySlug["custom-ch"].Archived {
		t.Fatalf("expected L5-drifted custom-ch to remain unarchived (protected)")
	}
	if kbSPI.docs[kbSPI.key("", "docs/custom.md")].Archived {
		t.Fatalf("expected L5-drifted docs/custom.md to remain unarchived (protected)")
	}
	if !agSPI.bySlug["custom-bot"].Enabled {
		t.Fatalf("expected L5-drifted custom-bot to remain enabled (protected)")
	}

	// Also verify unmodified v1.0.0 stock resources archive cleanly when their matching ledger is passed.
	if err := mat.DeactivateBundleAssets(ctx, "org-1", specV1.Slug, stRB.LedgerEntries); err != nil {
		t.Fatalf("DeactivateBundleAssets on v1.0.0 ledger: %v", err)
	}
	if !chSPI.bySlug["stock-ch"].Archived || !kbSPI.docs[kbSPI.key("", "docs/stock.md")].Archived || agSPI.bySlug["stock-bot"].Enabled {
		t.Fatalf("expected unmodified stock resources deactivated on uninstall: ch=%v kb=%v agEnabled=%v",
			chSPI.bySlug["stock-ch"].Archived, kbSPI.docs[kbSPI.key("", "docs/stock.md")].Archived, agSPI.bySlug["stock-bot"].Enabled)
	}
	if chSPI.bySlug["custom-ch"].Archived || kbSPI.docs[kbSPI.key("", "docs/custom.md")].Archived || !agSPI.bySlug["custom-bot"].Enabled {
		t.Fatalf("L5-drifted resources MUST survive uninstall untouched")
	}
}

func TestMaterializerDeclarative_GracefulDegradationWhenOptionalSidecarMissing(t *testing.T) {
	ctx := context.Background()

	spec := fitout.Spec{
		SchemaVersion: fitout.SpecSchemaVersion,
		Slug:          "optional-sidecar-pack",
		Version:       "1.0.0",
		Name:          fitout.LocalizedText{EN: "Optional Sidecar Pack"},
		Channels: []fitout.ChannelSpec{
			{Slug: "team-chat", Title: "Team Chat", Visibility: "public"},
		},
		KBDocs: []fitout.KBDocSpec{
			{RelPath: "guides/intro.md", Title: "Intro", ContentMD: "# Intro"},
		},
		ResidentAgents: []fitout.ResidentAgentSpec{
			{Slug: "assistant", DisplayName: "Assistant", RolePrompt: "Help users."},
		},
	}

	t.Run("unwired nil SPIs degrade gracefully with structured status", func(t *testing.T) {
		mat := fitoutwire.NewMaterializer(fitoutwire.Deps{})

		statuses := mat.InspectComponentStatuses(ctx, spec)
		if len(statuses) != 3 {
			t.Fatalf("expected 3 degraded component statuses, got %+v", statuses)
		}
		for _, s := range statuses {
			if s.Status != fitout.ComponentStatusDegraded || s.Reason == "" || s.AffectedAssets != 1 {
				t.Fatalf("expected degraded status with reason and affected_assets=1, got %+v", s)
			}
		}

		staged, err := mat.MaterializeStaged(ctx, fitout.MaterializeRequest{
			OrgID:   "org-1",
			SpaceID: "sp-1",
			Slug:    spec.Slug,
			Version: spec.Version,
			Spec:    spec,
		})
		if err != nil {
			t.Fatalf("expected graceful degradation without error when optional sidecars are missing, got: %v", err)
		}
		if len(staged.Report.ComponentStatuses) != 3 {
			t.Fatalf("expected 3 component statuses in report, got %+v", staged.Report.ComponentStatuses)
		}
		for _, s := range staged.Report.ComponentStatuses {
			if s.Status != fitout.ComponentStatusDegraded {
				t.Fatalf("expected degraded status in report, got %+v", s)
			}
		}
		if staged.Report.TotalCreated() != 0 {
			t.Fatalf("expected 0 created resources when all optional SPIs absent, got %d", staged.Report.TotalCreated())
		}

		// InspectDrift and DeactivateBundleAssets must also never crash when optional SPIs are absent.
		if _, _, err := mat.InspectDrift(ctx, fitout.DriftCheckRequest{
			OrgID: "org-1",
			Slug:  spec.Slug,
			Spec:  spec,
			PriorLedger: map[string]fitout.AssetLedgerEntry{
				fitout.LedgerKey(fitout.AssetKindChannel, "team-chat"): {
					AssetKind: fitout.AssetKindChannel,
					AssetSlug: "team-chat",
					BaseHash:  "abc",
				},
			},
		}); err != nil {
			t.Fatalf("InspectDrift with nil SPIs should not fail: %v", err)
		}
		if err := mat.DeactivateBundleAssets(ctx, "org-1", spec.Slug, []fitout.AssetLedgerEntry{
			{AssetKind: fitout.AssetKindChannel, AssetSlug: "team-chat", ResourceID: "ch-1"},
			{AssetKind: fitout.AssetKindKBDoc, AssetSlug: "guides/intro.md", ResourceID: "kb-1"},
			{AssetKind: fitout.AssetKindResidentAgent, AssetSlug: "assistant", ResourceID: "ag-1"},
		}); err != nil {
			t.Fatalf("DeactivateBundleAssets with nil SPIs should not fail: %v", err)
		}
	})

	t.Run("partial availability (workspace-hub-chat offline, KB online)", func(t *testing.T) {
		chOffline := newFakeChannelSPI(false, "workspace-hub-chat sidecar not installed")
		agOffline := newFakeResidentAgentSPI(false, "workspace-hub-chat sidecar not installed")
		kbOnline := newFakeKBDocSPI(true, "")

		mat := fitoutwire.NewMaterializer(fitoutwire.Deps{
			ChannelSPI:       chOffline,
			KBDocSPI:         kbOnline,
			ResidentAgentSPI: agOffline,
		})

		staged, err := mat.MaterializeStaged(ctx, fitout.MaterializeRequest{
			OrgID:   "org-1",
			SpaceID: "sp-1",
			Slug:    spec.Slug,
			Version: spec.Version,
			Spec:    spec,
		})
		if err != nil {
			t.Fatalf("expected partial materialization to succeed gracefully, got: %v", err)
		}
		if staged.Report.KBDocs.Created != 1 || staged.Report.Channels.Created != 0 || staged.Report.ResidentAgents.Created != 0 {
			t.Fatalf("expected KB doc materialized and chat sidecar assets degraded, got ch=%+v kb=%+v ag=%+v",
				staged.Report.Channels, staged.Report.KBDocs, staged.Report.ResidentAgents)
		}

		statusByComp := make(map[string]fitout.ComponentPlanStatus, len(staged.Report.ComponentStatuses))
		for _, cs := range staged.Report.ComponentStatuses {
			statusByComp[cs.Component] = cs
		}
		if statusByComp["kb_docs"].Status != fitout.ComponentStatusReady {
			t.Fatalf("expected kb_docs status=ready, got %+v", statusByComp["kb_docs"])
		}
		if statusByComp["channels"].Status != fitout.ComponentStatusDegraded ||
			statusByComp["channels"].RequiredPlugin != "workspace-hub-chat" ||
			!strings.Contains(statusByComp["channels"].Reason, "workspace-hub-chat") {
			t.Fatalf("expected channels degraded status mentioning workspace-hub-chat, got %+v", statusByComp["channels"])
		}
		if statusByComp["resident_agents"].Status != fitout.ComponentStatusDegraded ||
			statusByComp["resident_agents"].RequiredPlugin != "workspace-hub-chat" {
			t.Fatalf("expected resident_agents degraded status for workspace-hub-chat, got %+v", statusByComp["resident_agents"])
		}
	})
}
