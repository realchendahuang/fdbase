package fitoutwire

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/fdbase/fdbase/server/internal/ext/fitout"
	"github.com/fdbase/fdbase/server/internal/modules/kb"
	"github.com/fdbase/fdbase/server/internal/storage"
)

const (
	optionalPluginWorkspaceHubChat = "workspace-hub-chat"
	optionalPluginKB               = "ext-kb"
)

// InspectComponentStatuses reports structured availability or graceful degradation
// for declared channels, kb_docs, and resident_agents without mutating any state.
func (m *Materializer) InspectComponentStatuses(ctx context.Context, spec fitout.Spec) []fitout.ComponentPlanStatus {
	if m == nil {
		return nil
	}
	var out []fitout.ComponentPlanStatus
	if len(spec.Channels) > 0 {
		if _, ok, reason := m.resolveChannelSPI(ctx); ok {
			out = append(out, fitout.ComponentPlanStatus{
				Component:      "channels",
				RequiredPlugin: optionalPluginWorkspaceHubChat,
				Status:         fitout.ComponentStatusReady,
				AffectedAssets: len(spec.Channels),
			})
		} else {
			out = append(out, fitout.ComponentPlanStatus{
				Component:      "channels",
				RequiredPlugin: optionalPluginWorkspaceHubChat,
				Status:         fitout.ComponentStatusDegraded,
				Reason:         reason,
				AffectedAssets: len(spec.Channels),
			})
		}
	}
	if len(spec.KBDocs) > 0 {
		if _, ok, reason := m.resolveKBDocSPI(ctx); ok {
			out = append(out, fitout.ComponentPlanStatus{
				Component:      "kb_docs",
				RequiredPlugin: optionalPluginKB,
				Status:         fitout.ComponentStatusReady,
				AffectedAssets: len(spec.KBDocs),
			})
		} else {
			out = append(out, fitout.ComponentPlanStatus{
				Component:      "kb_docs",
				RequiredPlugin: optionalPluginKB,
				Status:         fitout.ComponentStatusDegraded,
				Reason:         reason,
				AffectedAssets: len(spec.KBDocs),
			})
		}
	}
	if len(spec.ResidentAgents) > 0 {
		if _, ok, reason := m.resolveResidentAgentSPI(ctx); ok {
			out = append(out, fitout.ComponentPlanStatus{
				Component:      "resident_agents",
				RequiredPlugin: optionalPluginWorkspaceHubChat,
				Status:         fitout.ComponentStatusReady,
				AffectedAssets: len(spec.ResidentAgents),
			})
		} else {
			out = append(out, fitout.ComponentPlanStatus{
				Component:      "resident_agents",
				RequiredPlugin: optionalPluginWorkspaceHubChat,
				Status:         fitout.ComponentStatusDegraded,
				Reason:         reason,
				AffectedAssets: len(spec.ResidentAgents),
			})
		}
	}
	return out
}

func (m *Materializer) resolveChannelSPI(ctx context.Context) (fitout.ChannelMaterializerSPI, bool, string) {
	if m == nil || m.deps.ChannelSPI == nil {
		return nil, false, "optional sidecar workspace-hub-chat is not installed or channel SPI is not wired; declarative channels skipped"
	}
	ok, reason := m.deps.ChannelSPI.Available(ctx)
	if !ok {
		return nil, false, firstNonEmpty(reason, "optional sidecar workspace-hub-chat is unavailable; declarative channels skipped")
	}
	return m.deps.ChannelSPI, true, ""
}

func (m *Materializer) resolveKBDocSPI(ctx context.Context) (fitout.KBDocMaterializerSPI, bool, string) {
	if m == nil {
		return nil, false, "kb_docs SPI is not configured"
	}
	if m.deps.KBDocSPI != nil {
		ok, reason := m.deps.KBDocSPI.Available(ctx)
		if !ok {
			return nil, false, firstNonEmpty(reason, "kb_docs SPI is unavailable; declarative kb_docs skipped")
		}
		return m.deps.KBDocSPI, true, ""
	}
	if vfs := m.resolveKBVFS(); vfs != nil {
		return &vfsKBDocAdapter{vfs: vfs}, true, ""
	}
	return nil, false, "optional KB VFS service is not active; declarative kb_docs skipped"
}

func (m *Materializer) resolveResidentAgentSPI(ctx context.Context) (fitout.ResidentAgentMaterializerSPI, bool, string) {
	if m == nil || m.deps.ResidentAgentSPI == nil {
		return nil, false, "optional sidecar workspace-hub-chat is not installed or resident_agent SPI is not wired; declarative resident_agents skipped"
	}
	ok, reason := m.deps.ResidentAgentSPI.Available(ctx)
	if !ok {
		return nil, false, firstNonEmpty(reason, "optional sidecar workspace-hub-chat is unavailable; declarative resident_agents skipped")
	}
	return m.deps.ResidentAgentSPI, true, ""
}

// --- Canonical Hashing for Declarative Channels, KB Docs, and Resident Agents ---

func hashChannelCanonical(title, visibility, topic, pinnedWelcomeMD string, defaultAgents []string) string {
	vis := strings.ToLower(strings.TrimSpace(visibility))
	if vis == "" {
		vis = fitout.ChannelVisibilityPublic
	}
	agents := normalizedSortedStrings(defaultAgents)
	return hashCanonicalJSON(map[string]any{
		"title":             strings.TrimSpace(title),
		"visibility":        vis,
		"topic":             strings.TrimSpace(topic),
		"pinned_welcome_md": strings.TrimSpace(pinnedWelcomeMD),
		"default_agents":    agents,
	})
}

func hashChannelSpec(spec fitout.ChannelSpec) string {
	return hashChannelCanonical(spec.Title, spec.Visibility, spec.Topic, spec.PinnedWelcomeMD, spec.DefaultAgents)
}

func hashChannelState(st fitout.ChannelState) string {
	return hashChannelCanonical(st.Title, st.Visibility, st.Topic, st.PinnedWelcomeMD, st.DefaultAgents)
}

func hashKBDocCanonical(title, contentMD, lifecycleStatus string, taxonomyTags []string) string {
	status := strings.ToLower(strings.TrimSpace(lifecycleStatus))
	if status == "" {
		status = fitout.KBDocLifecycleActive
	}
	tags := normalizedSortedStrings(taxonomyTags)
	return hashCanonicalJSON(map[string]any{
		"title":            strings.TrimSpace(title),
		"content_md":       strings.TrimSpace(contentMD),
		"lifecycle_status": status,
		"taxonomy_tags":    tags,
	})
}

func hashKBDocSpec(spec fitout.KBDocSpec, resolvedContent string) string {
	return hashKBDocCanonical(spec.Title, resolvedContent, spec.LifecycleStatus, spec.TaxonomyTags)
}

func hashKBDocState(st fitout.KBDocState) string {
	return hashKBDocCanonical(st.Title, st.ContentMD, st.LifecycleStatus, st.TaxonomyTags)
}

func hashResidentAgentCanonical(displayName, rolePrompt, wakeupPolicy string, allowedTools []string) string {
	policy := strings.ToLower(strings.TrimSpace(wakeupPolicy))
	if policy == "" {
		policy = fitout.WakeupPolicyOnMention
	}
	tools := normalizedSortedStrings(allowedTools)
	return hashCanonicalJSON(map[string]any{
		"display_name":  strings.TrimSpace(displayName),
		"role_prompt":   strings.TrimSpace(rolePrompt),
		"wakeup_policy": policy,
		"allowed_tools": tools,
	})
}

func hashResidentAgentSpec(spec fitout.ResidentAgentSpec) string {
	return hashResidentAgentCanonical(spec.DisplayName, spec.RolePrompt, spec.WakeupPolicy, spec.AllowedTools)
}

func hashResidentAgentState(st fitout.ResidentAgentState) string {
	return hashResidentAgentCanonical(st.DisplayName, st.RolePrompt, st.WakeupPolicy, st.AllowedTools)
}

func normalizedSortedStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		t := strings.TrimSpace(s)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// --- Materialization: Declarative Channels ---

func (m *Materializer) materializeChannelsStaged(
	ctx context.Context,
	req fitout.MaterializeRequest,
	defaultSpace storage.Space,
	spaceMap map[string]storage.Space,
	summary *fitout.MaterializedResourceSummary,
	drifts *[]fitout.AssetDriftItem,
	statuses *[]fitout.ComponentPlanStatus,
	ledger *[]fitout.AssetLedgerEntry,
	journal *rollbackJournal,
) error {
	if len(req.Spec.Channels) == 0 {
		return nil
	}
	spi, ok, reason := m.resolveChannelSPI(ctx)
	if !ok {
		*statuses = append(*statuses, fitout.ComponentPlanStatus{
			Component:      "channels",
			RequiredPlugin: optionalPluginWorkspaceHubChat,
			Status:         fitout.ComponentStatusDegraded,
			Reason:         reason,
			AffectedAssets: len(req.Spec.Channels),
		})
		return nil
	}
	*statuses = append(*statuses, fitout.ComponentPlanStatus{
		Component:      "channels",
		RequiredPlugin: optionalPluginWorkspaceHubChat,
		Status:         fitout.ComponentStatusReady,
		AffectedAssets: len(req.Spec.Channels),
	})

	for _, ch := range req.Spec.Channels {
		targetSpace, err := m.resolveAssetSpace(ctx, req.OrgID, ch.SpaceSlug, spaceMap, defaultSpace)
		if err != nil {
			return fmt.Errorf("channel %q: %w", ch.Slug, err)
		}
		ledgerSlug := qualifySpaceAssetSlug(ch.SpaceSlug, ch.Slug)
		wantHash := hashChannelSpec(ch)

		existing, err := spi.GetChannelBySlug(ctx, req.OrgID, targetSpace.ID, ch.Slug)
		if err != nil && !errors.Is(err, fitout.ErrDeclarativeResourceNotFound) {
			return fmt.Errorf("lookup channel %q: %w", ch.Slug, err)
		}

		if existing == nil || errors.Is(err, fitout.ErrDeclarativeResourceNotFound) {
			created, cErr := spi.CreateChannel(ctx, req.OrgID, targetSpace.ID, req.Actor, ch)
			if cErr != nil {
				return fmt.Errorf("create channel %q: %w", ch.Slug, cErr)
			}
			chID := created.ID
			orgID, actor := req.OrgID, req.Actor
			journal.push(func(rCtx context.Context) error {
				return spi.ArchiveChannel(rCtx, orgID, chID, actor)
			})
			summary.Created++
			summary.IDs = append(summary.IDs, created.ID)
			*ledger = append(*ledger, fitout.AssetLedgerEntry{
				OrgID:              req.OrgID,
				FitoutSlug:         req.Slug,
				AssetKind:          fitout.AssetKindChannel,
				AssetSlug:          ledgerSlug,
				SpaceID:            targetSpace.ID,
				SpaceSlug:          targetSpace.Slug,
				ResourceID:         created.ID,
				BaseHash:           wantHash,
				LastAppliedVersion: req.Version,
				Metadata: map[string]any{
					"slug":       ch.Slug,
					"visibility": ch.Visibility,
				},
			})
			continue
		}

		curHash := hashChannelState(*existing)
		prior, hadPrior := lookupPriorLedger(req.PriorLedger, fitout.AssetKindChannel, ledgerSlug, ch.Slug)
		drifted := hadPrior && prior.BaseHash != "" && curHash != prior.BaseHash

		if drifted && !req.ForceOverwriteDrift {
			*drifts = append(*drifts, fitout.AssetDriftItem{
				AssetKind:   fitout.AssetKindChannel,
				AssetSlug:   ledgerSlug,
				SpaceSlug:   targetSpace.Slug,
				ResourceID:  existing.ID,
				BaseHash:    prior.BaseHash,
				CurrentHash: curHash,
				Resolution:  fitout.DriftResolutionPreserved,
				Detail:      "channel customized in L5; preserved",
			})
			*ledger = append(*ledger, fitout.AssetLedgerEntry{
				OrgID:              req.OrgID,
				FitoutSlug:         req.Slug,
				AssetKind:          fitout.AssetKindChannel,
				AssetSlug:          ledgerSlug,
				SpaceID:            targetSpace.ID,
				SpaceSlug:          targetSpace.Slug,
				ResourceID:         existing.ID,
				BaseHash:           prior.BaseHash,
				LastAppliedVersion: req.Version,
				PreservedDrift:     true,
				Metadata: map[string]any{
					"slug": ch.Slug,
				},
			})
			summary.Preserved++
			summary.Reused++
			summary.IDs = append(summary.IDs, existing.ID)
			continue
		}
		if drifted && req.ForceOverwriteDrift {
			*drifts = append(*drifts, fitout.AssetDriftItem{
				AssetKind:   fitout.AssetKindChannel,
				AssetSlug:   ledgerSlug,
				SpaceSlug:   targetSpace.Slug,
				ResourceID:  existing.ID,
				BaseHash:    prior.BaseHash,
				CurrentHash: curHash,
				Resolution:  fitout.DriftResolutionOverwritten,
				Detail:      "channel overwritten due to force_overwrite_drift=true",
			})
		}

		if curHash == wantHash && !existing.Archived {
			summary.Reused++
			summary.IDs = append(summary.IDs, existing.ID)
			*ledger = append(*ledger, fitout.AssetLedgerEntry{
				OrgID:              req.OrgID,
				FitoutSlug:         req.Slug,
				AssetKind:          fitout.AssetKindChannel,
				AssetSlug:          ledgerSlug,
				SpaceID:            targetSpace.ID,
				SpaceSlug:          targetSpace.Slug,
				ResourceID:         existing.ID,
				BaseHash:           wantHash,
				LastAppliedVersion: req.Version,
				Metadata: map[string]any{
					"slug":       ch.Slug,
					"visibility": ch.Visibility,
				},
			})
			continue
		}

		prevSpec := fitout.ChannelSpec{
			Slug:            existing.Slug,
			Title:           existing.Title,
			Visibility:      existing.Visibility,
			Topic:           existing.Topic,
			PinnedWelcomeMD: existing.PinnedWelcomeMD,
			DefaultAgents:   append([]string(nil), existing.DefaultAgents...),
			SpaceSlug:       existing.SpaceSlug,
		}
		updated, uErr := spi.UpdateChannel(ctx, req.OrgID, existing.ID, req.Actor, ch)
		if uErr != nil {
			return fmt.Errorf("update channel %q: %w", ch.Slug, uErr)
		}
		chID := updated.ID
		orgID, actor := req.OrgID, req.Actor
		journal.push(func(rCtx context.Context) error {
			_, rErr := spi.UpdateChannel(rCtx, orgID, chID, actor, prevSpec)
			return rErr
		})
		summary.Updated++
		summary.IDs = append(summary.IDs, updated.ID)
		*ledger = append(*ledger, fitout.AssetLedgerEntry{
			OrgID:              req.OrgID,
			FitoutSlug:         req.Slug,
			AssetKind:          fitout.AssetKindChannel,
			AssetSlug:          ledgerSlug,
			SpaceID:            targetSpace.ID,
			SpaceSlug:          targetSpace.Slug,
			ResourceID:         updated.ID,
			BaseHash:           wantHash,
			LastAppliedVersion: req.Version,
			Metadata: map[string]any{
				"slug":       ch.Slug,
				"visibility": ch.Visibility,
			},
		})
	}
	return nil
}

// --- Materialization: Declarative KB Docs ---

func (m *Materializer) materializeKBDocsStaged(
	ctx context.Context,
	req fitout.MaterializeRequest,
	defaultSpace storage.Space,
	spaceMap map[string]storage.Space,
	files map[string][]byte,
	summary *fitout.MaterializedResourceSummary,
	drifts *[]fitout.AssetDriftItem,
	statuses *[]fitout.ComponentPlanStatus,
	ledger *[]fitout.AssetLedgerEntry,
	journal *rollbackJournal,
) error {
	if len(req.Spec.KBDocs) == 0 {
		return nil
	}
	spi, ok, reason := m.resolveKBDocSPI(ctx)
	if !ok {
		*statuses = append(*statuses, fitout.ComponentPlanStatus{
			Component:      "kb_docs",
			RequiredPlugin: optionalPluginKB,
			Status:         fitout.ComponentStatusDegraded,
			Reason:         reason,
			AffectedAssets: len(req.Spec.KBDocs),
		})
		return nil
	}
	*statuses = append(*statuses, fitout.ComponentPlanStatus{
		Component:      "kb_docs",
		RequiredPlugin: optionalPluginKB,
		Status:         fitout.ComponentStatusReady,
		AffectedAssets: len(req.Spec.KBDocs),
	})

	kbFallbackSpace := pickPreferredKBSpace(spaceMap, defaultSpace)
	for _, doc := range req.Spec.KBDocs {
		content := doc.ContentMD
		if ref := cleanAssetRef(doc.AssetRef); ref != "" {
			raw, exists := files[ref]
			if !exists {
				return fmt.Errorf("declared kb_docs asset_ref %q not found in archive", ref)
			}
			content = string(raw)
		}

		targetSpace, err := m.resolveAssetSpace(ctx, req.OrgID, doc.SpaceSlug, spaceMap, kbFallbackSpace)
		if err != nil {
			return fmt.Errorf("kb_doc %q: %w", doc.RelPath, err)
		}
		ledgerSlug := qualifySpaceAssetSlug(firstNonEmpty(doc.SpaceSlug, targetSpace.Slug), doc.RelPath)
		wantHash := hashKBDocSpec(doc, content)

		existing, err := spi.GetKBDoc(ctx, req.OrgID, targetSpace.ID, targetSpace.Slug, doc.RelPath)
		if err != nil && !errors.Is(err, fitout.ErrDeclarativeResourceNotFound) {
			return fmt.Errorf("lookup kb_doc %q: %w", doc.RelPath, err)
		}

		if existing == nil || errors.Is(err, fitout.ErrDeclarativeResourceNotFound) {
			created, cErr := spi.UpsertKBDoc(ctx, req.OrgID, targetSpace.ID, targetSpace.Slug, req.Actor, doc, content)
			if cErr != nil {
				return fmt.Errorf("create kb_doc %q: %w", doc.RelPath, cErr)
			}
			orgID, spID, spSlug, relPath, actor := req.OrgID, targetSpace.ID, targetSpace.Slug, doc.RelPath, req.Actor
			journal.push(func(rCtx context.Context) error {
				return spi.ArchiveKBDoc(rCtx, orgID, spID, spSlug, relPath, actor)
			})
			summary.Created++
			summary.IDs = append(summary.IDs, created.ID)
			*ledger = append(*ledger, fitout.AssetLedgerEntry{
				OrgID:              req.OrgID,
				FitoutSlug:         req.Slug,
				AssetKind:          fitout.AssetKindKBDoc,
				AssetSlug:          ledgerSlug,
				SpaceID:            targetSpace.ID,
				SpaceSlug:          targetSpace.Slug,
				ResourceID:         created.ID,
				BaseHash:           wantHash,
				LastAppliedVersion: req.Version,
				Metadata: map[string]any{
					"rel_path":         doc.RelPath,
					"lifecycle_status": doc.LifecycleStatus,
				},
			})
			continue
		}

		curHash := hashKBDocState(*existing)
		prior, hadPrior := lookupPriorLedger(req.PriorLedger, fitout.AssetKindKBDoc, ledgerSlug, doc.RelPath)
		drifted := hadPrior && prior.BaseHash != "" && curHash != prior.BaseHash

		if drifted && !req.ForceOverwriteDrift {
			*drifts = append(*drifts, fitout.AssetDriftItem{
				AssetKind:   fitout.AssetKindKBDoc,
				AssetSlug:   ledgerSlug,
				SpaceSlug:   targetSpace.Slug,
				ResourceID:  existing.ID,
				BaseHash:    prior.BaseHash,
				CurrentHash: curHash,
				Resolution:  fitout.DriftResolutionPreserved,
				Detail:      "kb_doc customized in L5; preserved",
			})
			*ledger = append(*ledger, fitout.AssetLedgerEntry{
				OrgID:              req.OrgID,
				FitoutSlug:         req.Slug,
				AssetKind:          fitout.AssetKindKBDoc,
				AssetSlug:          ledgerSlug,
				SpaceID:            targetSpace.ID,
				SpaceSlug:          targetSpace.Slug,
				ResourceID:         existing.ID,
				BaseHash:           prior.BaseHash,
				LastAppliedVersion: req.Version,
				PreservedDrift:     true,
				Metadata: map[string]any{
					"rel_path": doc.RelPath,
				},
			})
			summary.Preserved++
			summary.Reused++
			summary.IDs = append(summary.IDs, existing.ID)
			continue
		}
		if drifted && req.ForceOverwriteDrift {
			*drifts = append(*drifts, fitout.AssetDriftItem{
				AssetKind:   fitout.AssetKindKBDoc,
				AssetSlug:   ledgerSlug,
				SpaceSlug:   targetSpace.Slug,
				ResourceID:  existing.ID,
				BaseHash:    prior.BaseHash,
				CurrentHash: curHash,
				Resolution:  fitout.DriftResolutionOverwritten,
				Detail:      "kb_doc overwritten due to force_overwrite_drift=true",
			})
		}

		if curHash == wantHash && !existing.Archived {
			summary.Reused++
			summary.IDs = append(summary.IDs, existing.ID)
			*ledger = append(*ledger, fitout.AssetLedgerEntry{
				OrgID:              req.OrgID,
				FitoutSlug:         req.Slug,
				AssetKind:          fitout.AssetKindKBDoc,
				AssetSlug:          ledgerSlug,
				SpaceID:            targetSpace.ID,
				SpaceSlug:          targetSpace.Slug,
				ResourceID:         existing.ID,
				BaseHash:           wantHash,
				LastAppliedVersion: req.Version,
				Metadata: map[string]any{
					"rel_path":         doc.RelPath,
					"lifecycle_status": doc.LifecycleStatus,
				},
			})
			continue
		}

		prevSpec := fitout.KBDocSpec{
			RelPath:         existing.RelPath,
			Title:           existing.Title,
			LifecycleStatus: existing.LifecycleStatus,
			TaxonomyTags:    append([]string(nil), existing.TaxonomyTags...),
			SpaceSlug:       existing.SpaceSlug,
		}
		prevContent := existing.ContentMD
		updated, uErr := spi.UpsertKBDoc(ctx, req.OrgID, targetSpace.ID, targetSpace.Slug, req.Actor, doc, content)
		if uErr != nil {
			return fmt.Errorf("update kb_doc %q: %w", doc.RelPath, uErr)
		}
		orgID, spID, spSlug, actor := req.OrgID, targetSpace.ID, targetSpace.Slug, req.Actor
		journal.push(func(rCtx context.Context) error {
			_, rErr := spi.UpsertKBDoc(rCtx, orgID, spID, spSlug, actor, prevSpec, prevContent)
			return rErr
		})
		summary.Updated++
		summary.IDs = append(summary.IDs, updated.ID)
		*ledger = append(*ledger, fitout.AssetLedgerEntry{
			OrgID:              req.OrgID,
			FitoutSlug:         req.Slug,
			AssetKind:          fitout.AssetKindKBDoc,
			AssetSlug:          ledgerSlug,
			SpaceID:            targetSpace.ID,
			SpaceSlug:          targetSpace.Slug,
			ResourceID:         updated.ID,
			BaseHash:           wantHash,
			LastAppliedVersion: req.Version,
			Metadata: map[string]any{
				"rel_path":         doc.RelPath,
				"lifecycle_status": doc.LifecycleStatus,
			},
		})
	}
	return nil
}

// --- Materialization: Declarative Resident Agents ---

func (m *Materializer) materializeResidentAgentsStaged(
	ctx context.Context,
	req fitout.MaterializeRequest,
	defaultSpace storage.Space,
	spaceMap map[string]storage.Space,
	summary *fitout.MaterializedResourceSummary,
	drifts *[]fitout.AssetDriftItem,
	statuses *[]fitout.ComponentPlanStatus,
	ledger *[]fitout.AssetLedgerEntry,
	journal *rollbackJournal,
) error {
	if len(req.Spec.ResidentAgents) == 0 {
		return nil
	}
	spi, ok, reason := m.resolveResidentAgentSPI(ctx)
	if !ok {
		*statuses = append(*statuses, fitout.ComponentPlanStatus{
			Component:      "resident_agents",
			RequiredPlugin: optionalPluginWorkspaceHubChat,
			Status:         fitout.ComponentStatusDegraded,
			Reason:         reason,
			AffectedAssets: len(req.Spec.ResidentAgents),
		})
		return nil
	}
	*statuses = append(*statuses, fitout.ComponentPlanStatus{
		Component:      "resident_agents",
		RequiredPlugin: optionalPluginWorkspaceHubChat,
		Status:         fitout.ComponentStatusReady,
		AffectedAssets: len(req.Spec.ResidentAgents),
	})

	for _, ag := range req.Spec.ResidentAgents {
		targetSpace, err := m.resolveAssetSpace(ctx, req.OrgID, ag.SpaceSlug, spaceMap, defaultSpace)
		if err != nil {
			return fmt.Errorf("resident_agent %q: %w", ag.Slug, err)
		}
		ledgerSlug := qualifySpaceAssetSlug(ag.SpaceSlug, ag.Slug)
		wantHash := hashResidentAgentSpec(ag)

		existing, err := spi.GetResidentAgentBySlug(ctx, req.OrgID, targetSpace.ID, ag.Slug)
		if err != nil && !errors.Is(err, fitout.ErrDeclarativeResourceNotFound) {
			return fmt.Errorf("lookup resident_agent %q: %w", ag.Slug, err)
		}

		if existing == nil || errors.Is(err, fitout.ErrDeclarativeResourceNotFound) {
			created, cErr := spi.CreateResidentAgent(ctx, req.OrgID, targetSpace.ID, req.Actor, ag)
			if cErr != nil {
				return fmt.Errorf("create resident_agent %q: %w", ag.Slug, cErr)
			}
			agID := created.ID
			orgID, actor := req.OrgID, req.Actor
			journal.push(func(rCtx context.Context) error {
				return spi.DeactivateResidentAgent(rCtx, orgID, agID, actor)
			})
			summary.Created++
			summary.IDs = append(summary.IDs, created.ID)
			*ledger = append(*ledger, fitout.AssetLedgerEntry{
				OrgID:              req.OrgID,
				FitoutSlug:         req.Slug,
				AssetKind:          fitout.AssetKindResidentAgent,
				AssetSlug:          ledgerSlug,
				SpaceID:            targetSpace.ID,
				SpaceSlug:          targetSpace.Slug,
				ResourceID:         created.ID,
				BaseHash:           wantHash,
				LastAppliedVersion: req.Version,
				Metadata: map[string]any{
					"slug":          ag.Slug,
					"wakeup_policy": ag.WakeupPolicy,
				},
			})
			continue
		}

		curHash := hashResidentAgentState(*existing)
		prior, hadPrior := lookupPriorLedger(req.PriorLedger, fitout.AssetKindResidentAgent, ledgerSlug, ag.Slug)
		drifted := hadPrior && prior.BaseHash != "" && curHash != prior.BaseHash

		if drifted && !req.ForceOverwriteDrift {
			*drifts = append(*drifts, fitout.AssetDriftItem{
				AssetKind:   fitout.AssetKindResidentAgent,
				AssetSlug:   ledgerSlug,
				SpaceSlug:   targetSpace.Slug,
				ResourceID:  existing.ID,
				BaseHash:    prior.BaseHash,
				CurrentHash: curHash,
				Resolution:  fitout.DriftResolutionPreserved,
				Detail:      "resident_agent customized in L5; preserved",
			})
			*ledger = append(*ledger, fitout.AssetLedgerEntry{
				OrgID:              req.OrgID,
				FitoutSlug:         req.Slug,
				AssetKind:          fitout.AssetKindResidentAgent,
				AssetSlug:          ledgerSlug,
				SpaceID:            targetSpace.ID,
				SpaceSlug:          targetSpace.Slug,
				ResourceID:         existing.ID,
				BaseHash:           prior.BaseHash,
				LastAppliedVersion: req.Version,
				PreservedDrift:     true,
				Metadata: map[string]any{
					"slug": ag.Slug,
				},
			})
			summary.Preserved++
			summary.Reused++
			summary.IDs = append(summary.IDs, existing.ID)
			continue
		}
		if drifted && req.ForceOverwriteDrift {
			*drifts = append(*drifts, fitout.AssetDriftItem{
				AssetKind:   fitout.AssetKindResidentAgent,
				AssetSlug:   ledgerSlug,
				SpaceSlug:   targetSpace.Slug,
				ResourceID:  existing.ID,
				BaseHash:    prior.BaseHash,
				CurrentHash: curHash,
				Resolution:  fitout.DriftResolutionOverwritten,
				Detail:      "resident_agent overwritten due to force_overwrite_drift=true",
			})
		}

		if curHash == wantHash && existing.Enabled {
			summary.Reused++
			summary.IDs = append(summary.IDs, existing.ID)
			*ledger = append(*ledger, fitout.AssetLedgerEntry{
				OrgID:              req.OrgID,
				FitoutSlug:         req.Slug,
				AssetKind:          fitout.AssetKindResidentAgent,
				AssetSlug:          ledgerSlug,
				SpaceID:            targetSpace.ID,
				SpaceSlug:          targetSpace.Slug,
				ResourceID:         existing.ID,
				BaseHash:           wantHash,
				LastAppliedVersion: req.Version,
				Metadata: map[string]any{
					"slug":          ag.Slug,
					"wakeup_policy": ag.WakeupPolicy,
				},
			})
			continue
		}

		prevSpec := fitout.ResidentAgentSpec{
			Slug:         existing.Slug,
			DisplayName:  existing.DisplayName,
			RolePrompt:   existing.RolePrompt,
			WakeupPolicy: existing.WakeupPolicy,
			AllowedTools: append([]string(nil), existing.AllowedTools...),
			SpaceSlug:    existing.SpaceSlug,
		}
		updated, uErr := spi.UpdateResidentAgent(ctx, req.OrgID, existing.ID, req.Actor, ag)
		if uErr != nil {
			return fmt.Errorf("update resident_agent %q: %w", ag.Slug, uErr)
		}
		agID := updated.ID
		orgID, actor := req.OrgID, req.Actor
		journal.push(func(rCtx context.Context) error {
			_, rErr := spi.UpdateResidentAgent(rCtx, orgID, agID, actor, prevSpec)
			return rErr
		})
		summary.Updated++
		summary.IDs = append(summary.IDs, updated.ID)
		*ledger = append(*ledger, fitout.AssetLedgerEntry{
			OrgID:              req.OrgID,
			FitoutSlug:         req.Slug,
			AssetKind:          fitout.AssetKindResidentAgent,
			AssetSlug:          ledgerSlug,
			SpaceID:            targetSpace.ID,
			SpaceSlug:          targetSpace.Slug,
			ResourceID:         updated.ID,
			BaseHash:           wantHash,
			LastAppliedVersion: req.Version,
			Metadata: map[string]any{
				"slug":          ag.Slug,
				"wakeup_policy": ag.WakeupPolicy,
			},
		})
	}
	return nil
}

// --- Drift Inspection & Drift-Aware Deactivation Helpers ---

func (m *Materializer) inspectDeclarativeEntryDrift(
	ctx context.Context,
	req fitout.DriftCheckRequest,
	defaultSpace storage.Space,
	entry fitout.AssetLedgerEntry,
	resolution string,
) *fitout.AssetDriftItem {
	switch entry.AssetKind {
	case fitout.AssetKindChannel:
		spi, ok, _ := m.resolveChannelSPI(ctx)
		if !ok {
			return nil
		}
		slug := metadataStringOrTail(entry.Metadata, "slug", entry.AssetSlug)
		st, err := spi.GetChannelBySlug(ctx, req.OrgID, firstNonEmpty(entry.SpaceID, defaultSpace.ID), slug)
		if err != nil || st == nil {
			return nil
		}
		curHash := hashChannelState(*st)
		if curHash != entry.BaseHash {
			return &fitout.AssetDriftItem{
				AssetKind:   entry.AssetKind,
				AssetSlug:   entry.AssetSlug,
				SpaceSlug:   entry.SpaceSlug,
				ResourceID:  st.ID,
				BaseHash:    entry.BaseHash,
				CurrentHash: curHash,
				Resolution:  resolution,
				Detail:      "channel customized in L5",
			}
		}
	case fitout.AssetKindKBDoc:
		spi, ok, _ := m.resolveKBDocSPI(ctx)
		if !ok {
			return nil
		}
		relPath := metadataStringOrStripSpace(entry.Metadata, "rel_path", entry.SpaceSlug, entry.AssetSlug)
		st, err := spi.GetKBDoc(ctx, req.OrgID, firstNonEmpty(entry.SpaceID, defaultSpace.ID), firstNonEmpty(entry.SpaceSlug, defaultSpace.Slug), relPath)
		if err != nil || st == nil {
			return nil
		}
		curHash := hashKBDocState(*st)
		if curHash != entry.BaseHash {
			return &fitout.AssetDriftItem{
				AssetKind:   entry.AssetKind,
				AssetSlug:   entry.AssetSlug,
				SpaceSlug:   entry.SpaceSlug,
				ResourceID:  st.ID,
				BaseHash:    entry.BaseHash,
				CurrentHash: curHash,
				Resolution:  resolution,
				Detail:      "kb_doc customized in L5",
			}
		}
	case fitout.AssetKindResidentAgent:
		spi, ok, _ := m.resolveResidentAgentSPI(ctx)
		if !ok {
			return nil
		}
		slug := metadataStringOrTail(entry.Metadata, "slug", entry.AssetSlug)
		st, err := spi.GetResidentAgentBySlug(ctx, req.OrgID, firstNonEmpty(entry.SpaceID, defaultSpace.ID), slug)
		if err != nil || st == nil {
			return nil
		}
		curHash := hashResidentAgentState(*st)
		if curHash != entry.BaseHash {
			return &fitout.AssetDriftItem{
				AssetKind:   entry.AssetKind,
				AssetSlug:   entry.AssetSlug,
				SpaceSlug:   entry.SpaceSlug,
				ResourceID:  st.ID,
				BaseHash:    entry.BaseHash,
				CurrentHash: curHash,
				Resolution:  resolution,
				Detail:      "resident_agent customized in L5",
			}
		}
	}
	return nil
}

// deactivateDeclarativeEntry safely archives/deactivates a declarative channel, kb_doc,
// or resident_agent during Day-2 rollback or uninstall ONLY if it has NOT drifted in L5.
// Missing optional sidecars degrade gracefully without error.
func (m *Materializer) deactivateDeclarativeEntry(ctx context.Context, orgID string, e fitout.AssetLedgerEntry) error {
	switch e.AssetKind {
	case fitout.AssetKindChannel:
		spi, ok, _ := m.resolveChannelSPI(ctx)
		if !ok {
			return nil
		}
		slug := metadataStringOrTail(e.Metadata, "slug", e.AssetSlug)
		st, err := spi.GetChannelBySlug(ctx, orgID, e.SpaceID, slug)
		if err != nil {
			if errors.Is(err, fitout.ErrDeclarativeResourceNotFound) {
				return nil
			}
			return err
		}
		if st == nil {
			return nil
		}
		if e.BaseHash != "" && hashChannelState(*st) != e.BaseHash {
			// Respect L5 user drift protection: do not archive user-customized channel.
			return nil
		}
		return spi.ArchiveChannel(ctx, orgID, firstNonEmpty(st.ID, e.ResourceID), "")

	case fitout.AssetKindKBDoc:
		spi, ok, _ := m.resolveKBDocSPI(ctx)
		if !ok {
			return nil
		}
		relPath := metadataStringOrStripSpace(e.Metadata, "rel_path", e.SpaceSlug, e.AssetSlug)
		st, err := spi.GetKBDoc(ctx, orgID, e.SpaceID, e.SpaceSlug, relPath)
		if err != nil {
			if errors.Is(err, fitout.ErrDeclarativeResourceNotFound) {
				return nil
			}
			return err
		}
		if st == nil {
			return nil
		}
		if e.BaseHash != "" && hashKBDocState(*st) != e.BaseHash {
			// Respect L5 user drift protection: do not archive user-customized KB document.
			return nil
		}
		return spi.ArchiveKBDoc(ctx, orgID, e.SpaceID, e.SpaceSlug, relPath, "")

	case fitout.AssetKindResidentAgent:
		spi, ok, _ := m.resolveResidentAgentSPI(ctx)
		if !ok {
			return nil
		}
		slug := metadataStringOrTail(e.Metadata, "slug", e.AssetSlug)
		st, err := spi.GetResidentAgentBySlug(ctx, orgID, e.SpaceID, slug)
		if err != nil {
			if errors.Is(err, fitout.ErrDeclarativeResourceNotFound) {
				return nil
			}
			return err
		}
		if st == nil {
			return nil
		}
		if e.BaseHash != "" && hashResidentAgentState(*st) != e.BaseHash {
			// Respect L5 user drift protection: do not deactivate user-customized resident agent.
			return nil
		}
		return spi.DeactivateResidentAgent(ctx, orgID, firstNonEmpty(st.ID, e.ResourceID), "")
	}
	return nil
}

func metadataStringOrTail(meta map[string]any, key, fallbackSlug string) string {
	if len(meta) > 0 {
		if v, ok := meta[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	if idx := strings.LastIndex(fallbackSlug, "/"); idx >= 0 {
		return strings.TrimSpace(fallbackSlug[idx+1:])
	}
	return strings.TrimSpace(fallbackSlug)
}

func metadataStringOrStripSpace(meta map[string]any, key, spaceSlug, fallbackSlug string) string {
	if len(meta) > 0 {
		if v, ok := meta[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	if spaceSlug != "" {
		return strings.TrimPrefix(fallbackSlug, spaceSlug+"/")
	}
	return strings.TrimSpace(fallbackSlug)
}

// --- Built-in Optional VFS Adapter for KBDocMaterializerSPI ---

type vfsKBDocAdapter struct {
	vfs *kb.VFSService
}

func (a *vfsKBDocAdapter) Available(_ context.Context) (bool, string) {
	if a == nil || a.vfs == nil {
		return false, "KB VFS service is not active"
	}
	return true, ""
}

func (a *vfsKBDocAdapter) GetKBDoc(ctx context.Context, _, spaceID, spaceSlug, relPath string) (*fitout.KBDocState, error) {
	if a == nil || a.vfs == nil || strings.TrimSpace(spaceSlug) == "" {
		return nil, fitout.ErrDeclarativeResourceNotFound
	}
	data, meta, err := a.vfs.ReadFile(ctx, spaceSlug, relPath)
	if err != nil || meta == nil {
		return nil, fitout.ErrDeclarativeResourceNotFound
	}
	title, status, tags, body := decodeKBDocFrontmatter(string(data))
	return &fitout.KBDocState{
		ID:              meta.ID,
		SpaceID:         spaceID,
		SpaceSlug:       spaceSlug,
		RelPath:         relPath,
		Title:           title,
		ContentMD:       body,
		LifecycleStatus: status,
		TaxonomyTags:    tags,
	}, nil
}

func (a *vfsKBDocAdapter) UpsertKBDoc(ctx context.Context, _, spaceID, spaceSlug, actor string, spec fitout.KBDocSpec, resolvedContent string) (*fitout.KBDocState, error) {
	if a == nil || a.vfs == nil {
		return nil, errors.New("KB VFS service is not active")
	}
	if strings.TrimSpace(spaceSlug) == "" {
		return nil, errors.New("target space slug is empty for declarative kb_doc")
	}
	encoded := encodeKBDocFrontmatter(spec.Title, spec.LifecycleStatus, spec.TaxonomyTags, resolvedContent)
	written, err := a.vfs.WriteFile(ctx, spaceSlug, spec.RelPath, []byte(encoded), "text/markdown", validUUIDOrEmpty(actor))
	if err != nil {
		return nil, err
	}
	return &fitout.KBDocState{
		ID:              written.ID,
		SpaceID:         spaceID,
		SpaceSlug:       spaceSlug,
		RelPath:         spec.RelPath,
		Title:           spec.Title,
		ContentMD:       resolvedContent,
		LifecycleStatus: spec.LifecycleStatus,
		TaxonomyTags:    append([]string(nil), spec.TaxonomyTags...),
	}, nil
}

func (a *vfsKBDocAdapter) ArchiveKBDoc(ctx context.Context, _, _, spaceSlug, relPath, actor string) error {
	if a == nil || a.vfs == nil || strings.TrimSpace(spaceSlug) == "" {
		return nil
	}
	_, err := a.vfs.SoftDeleteFile(ctx, spaceSlug, relPath, validUUIDOrEmpty(actor))
	return err
}

func encodeKBDocFrontmatter(title, lifecycleStatus string, tags []string, body string) string {
	status := strings.ToLower(strings.TrimSpace(lifecycleStatus))
	if status == "" {
		status = fitout.KBDocLifecycleActive
	}
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("title: ")
	b.WriteString(strings.TrimSpace(title))
	b.WriteByte('\n')
	b.WriteString("lifecycle_status: ")
	b.WriteString(status)
	b.WriteByte('\n')
	if normTags := normalizedSortedStrings(tags); len(normTags) > 0 {
		b.WriteString("taxonomy_tags: ")
		b.WriteString(strings.Join(normTags, ", "))
		b.WriteByte('\n')
	}
	b.WriteString("---\n")
	b.WriteString(body)
	return b.String()
}

func decodeKBDocFrontmatter(raw string) (title, status string, tags []string, body string) {
	status = fitout.KBDocLifecycleActive
	if !strings.HasPrefix(raw, "---\n") {
		return "", status, nil, raw
	}
	rest := raw[len("---\n"):]
	idx := strings.Index(rest, "\n---\n")
	if idx < 0 {
		return "", status, nil, raw
	}
	header := rest[:idx]
	body = rest[idx+len("\n---\n"):]
	for _, line := range strings.Split(header, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		switch k {
		case "title":
			title = v
		case "lifecycle_status":
			if v != "" {
				status = strings.ToLower(v)
			}
		case "taxonomy_tags":
			if v != "" {
				parts := strings.Split(v, ",")
				tags = normalizedSortedStrings(parts)
			}
		}
	}
	return title, status, tags, body
}
