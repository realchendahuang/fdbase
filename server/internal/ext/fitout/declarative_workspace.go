package fitout

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/fdbase/fdbase/server/internal/ext/overlay"
	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

// ErrDeclarativeResourceNotFound is returned by L2 declarative SPI adapters when
// a channel, KB document, or resident agent does not yet exist in the target workspace.
var ErrDeclarativeResourceNotFound = errors.New("fitout: declarative resource not found")

// Canonical component availability statuses reported in TransitionPlan and MaterializeReport
// when optional sidecars or SPIs (such as workspace-hub-chat) are present or absent.
const (
	ComponentStatusReady    = "ready"
	ComponentStatusDegraded = "degraded"
	ComponentStatusSkipped  = "skipped"
)

// Allowed enum values for declarative channels, KB documents, and resident agents.
const (
	ChannelVisibilityPublic  = "public"
	ChannelVisibilityPrivate = "private"
	ChannelVisibilityOrg     = "org"
	ChannelVisibilitySpace   = "space"

	KBDocLifecycleDraft      = "draft"
	KBDocLifecycleActive     = "active"
	KBDocLifecyclePublished  = "published"
	KBDocLifecycleArchived   = "archived"
	KBDocLifecycleDeprecated = "deprecated"

	WakeupPolicyOnMention  = "on_mention"
	WakeupPolicyAlways     = "always"
	WakeupPolicyOnSchedule = "on_schedule"
	WakeupPolicyOnEvent    = "on_event"
	WakeupPolicyManual     = "manual"
	WakeupPolicyPassive    = "passive"
)

var (
	declarativeSlugPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,62}$`)
	toolNamePattern        = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$`)
)

// ChannelSpec declares a workspace communication channel bundled in fitout.json.
type ChannelSpec struct {
	Slug            string   `json:"slug"`
	Title           string   `json:"title"`
	Visibility      string   `json:"visibility,omitempty"`        // public | private | org | space (default "public")
	Topic           string   `json:"topic,omitempty"`
	PinnedWelcomeMD string   `json:"pinned_welcome_md,omitempty"`
	DefaultAgents   []string `json:"default_agents,omitempty"`
	SpaceSlug       string   `json:"space_slug,omitempty"`
}

// KBDocSpec declares a structured Knowledge Base document bundled in fitout.json.
// Exactly one of ContentMD or AssetRef must be provided.
type KBDocSpec struct {
	RelPath         string   `json:"rel_path"`
	Title           string   `json:"title"`
	ContentMD       string   `json:"content_md,omitempty"`
	AssetRef        string   `json:"asset_ref,omitempty"`
	LifecycleStatus string   `json:"lifecycle_status,omitempty"` // draft | active | published | archived | deprecated (default "active")
	TaxonomyTags    []string `json:"taxonomy_tags,omitempty"`
	SpaceSlug       string   `json:"space_slug,omitempty"`
}

// ResidentAgentSpec declares a resident workspace agent bundled in fitout.json.
type ResidentAgentSpec struct {
	Slug         string   `json:"slug"`
	DisplayName  string   `json:"display_name"`
	RolePrompt   string   `json:"role_prompt"`
	WakeupPolicy string   `json:"wakeup_policy,omitempty"` // on_mention | always | on_schedule | on_event | manual | passive (default "on_mention")
	AllowedTools []string `json:"allowed_tools,omitempty"`
	SpaceSlug    string   `json:"space_slug,omitempty"`
}

// ComponentPlanStatus reports structured availability or graceful degradation for a
// declarative asset category when an optional sidecar or L2 SPI is missing or offline.
type ComponentPlanStatus struct {
	Component      string `json:"component"`
	RequiredPlugin string `json:"required_plugin,omitempty"`
	Status         string `json:"status"` // ready | degraded | skipped
	Reason         string `json:"reason,omitempty"`
	AffectedAssets int    `json:"affected_assets,omitempty"`
}

// ResourceDiff lists deterministic added, updated, and removed identifiers for one asset type.
type ResourceDiff struct {
	Added   []string `json:"added"`
	Updated []string `json:"updated"`
	Removed []string `json:"removed,omitempty"`
}

// DeclarativeAssetsDiff reports a deterministic Day-2 diff for declarative channels,
// kb_docs, and resident_agents across install, upgrade, and rollback transitions.
type DeclarativeAssetsDiff struct {
	Channels                 ResourceDiff `json:"channels"`
	KBDocs                   ResourceDiff `json:"kb_docs"`
	ResidentAgents           ResourceDiff `json:"resident_agents"`
	PreservedTenantOverrides []string     `json:"preserved_tenant_overrides"`
	SafeNonDestructive       bool         `json:"safe_non_destructive"`
}

// --- L2 SPI Contracts for Declarative Channels, KB Docs, and Resident Agents ---

// ChannelState represents the live materialized state of a workspace channel.
type ChannelState struct {
	ID              string   `json:"id"`
	Slug            string   `json:"slug"`
	SpaceID         string   `json:"space_id,omitempty"`
	SpaceSlug       string   `json:"space_slug,omitempty"`
	Title           string   `json:"title"`
	Visibility      string   `json:"visibility"`
	Topic           string   `json:"topic,omitempty"`
	PinnedWelcomeMD string   `json:"pinned_welcome_md,omitempty"`
	DefaultAgents   []string `json:"default_agents,omitempty"`
	Archived        bool     `json:"archived,omitempty"`
}

// ChannelMaterializerSPI is a narrow Layer 2 SPI implemented by Layer 3 composition wiring
// (or optional sidecar adapters such as workspace-hub-chat) to materialize declarative channels.
type ChannelMaterializerSPI interface {
	Available(ctx context.Context) (bool, string)
	GetChannelBySlug(ctx context.Context, orgID, spaceID, slug string) (*ChannelState, error)
	CreateChannel(ctx context.Context, orgID, spaceID, actor string, spec ChannelSpec) (*ChannelState, error)
	UpdateChannel(ctx context.Context, orgID, channelID, actor string, spec ChannelSpec) (*ChannelState, error)
	ArchiveChannel(ctx context.Context, orgID, channelID, actor string) error
}

// KBDocState represents the live materialized state of a declarative KB document.
type KBDocState struct {
	ID              string   `json:"id"`
	SpaceID         string   `json:"space_id,omitempty"`
	SpaceSlug       string   `json:"space_slug,omitempty"`
	RelPath         string   `json:"rel_path"`
	Title           string   `json:"title"`
	ContentMD       string   `json:"content_md"`
	LifecycleStatus string   `json:"lifecycle_status"`
	TaxonomyTags    []string `json:"taxonomy_tags,omitempty"`
	Archived        bool     `json:"archived,omitempty"`
}

// KBDocMaterializerSPI is a narrow Layer 2 SPI for idempotent materialization and lifecycle
// management of declarative kb_docs with L5 drift protection.
type KBDocMaterializerSPI interface {
	Available(ctx context.Context) (bool, string)
	GetKBDoc(ctx context.Context, orgID, spaceID, spaceSlug, relPath string) (*KBDocState, error)
	UpsertKBDoc(ctx context.Context, orgID, spaceID, spaceSlug, actor string, spec KBDocSpec, resolvedContent string) (*KBDocState, error)
	ArchiveKBDoc(ctx context.Context, orgID, spaceID, spaceSlug, relPath, actor string) error
}

// ResidentAgentState represents the live materialized state of a declarative resident agent.
type ResidentAgentState struct {
	ID           string   `json:"id"`
	Slug         string   `json:"slug"`
	SpaceID      string   `json:"space_id,omitempty"`
	SpaceSlug    string   `json:"space_slug,omitempty"`
	DisplayName  string   `json:"display_name"`
	RolePrompt   string   `json:"role_prompt"`
	WakeupPolicy string   `json:"wakeup_policy"`
	AllowedTools []string `json:"allowed_tools,omitempty"`
	Enabled      bool     `json:"enabled"`
}

// ResidentAgentMaterializerSPI is a narrow Layer 2 SPI for idempotent materialization and
// deactivation of declarative resident agents with L5 drift protection.
type ResidentAgentMaterializerSPI interface {
	Available(ctx context.Context) (bool, string)
	GetResidentAgentBySlug(ctx context.Context, orgID, spaceID, slug string) (*ResidentAgentState, error)
	CreateResidentAgent(ctx context.Context, orgID, spaceID, actor string, spec ResidentAgentSpec) (*ResidentAgentState, error)
	UpdateResidentAgent(ctx context.Context, orgID, agentID, actor string, spec ResidentAgentSpec) (*ResidentAgentState, error)
	DeactivateResidentAgent(ctx context.Context, orgID, agentID, actor string) error
}

// ComponentStatusInspector is an optional interface that an AssetMaterializer may implement
// to surface structured sidecar/SPI availability during side-effect-free dry-run planning.
type ComponentStatusInspector interface {
	InspectComponentStatuses(ctx context.Context, spec Spec) []ComponentPlanStatus
}

// --- Spec Validation ---

func validateDeclarativeWorkspaceSpecs(s *Spec) error {
	if s == nil {
		return nil
	}
	if err := validateChannelSpecs(s.Channels); err != nil {
		return err
	}
	if err := validateKBDocSpecs(s.KBDocs); err != nil {
		return err
	}
	if err := validateResidentAgentSpecs(s.ResidentAgents); err != nil {
		return err
	}
	return nil
}

func validateChannelSpecs(channels []ChannelSpec) error {
	seen := make(map[string]bool, len(channels))
	for i := range channels {
		ch := &channels[i]
		ch.Slug = strings.ToLower(strings.TrimSpace(ch.Slug))
		if !declarativeSlugPattern.MatchString(ch.Slug) {
			return fmt.Errorf("%w: channels[%d].slug %q is invalid", ErrInvalidSpec, i, ch.Slug)
		}
		if seen[ch.Slug] {
			return fmt.Errorf("%w: duplicate channels[%d].slug %q", ErrInvalidSpec, i, ch.Slug)
		}
		seen[ch.Slug] = true

		ch.Title = strings.TrimSpace(ch.Title)
		if ch.Title == "" {
			return fmt.Errorf("%w: channels[%d].title is required", ErrInvalidSpec, i)
		}

		vis := strings.ToLower(strings.TrimSpace(ch.Visibility))
		if vis == "" {
			vis = ChannelVisibilityPublic
		}
		switch vis {
		case ChannelVisibilityPublic, ChannelVisibilityPrivate, ChannelVisibilityOrg, ChannelVisibilitySpace:
			ch.Visibility = vis
		default:
			return fmt.Errorf("%w: channels[%d].visibility %q must be one of public|private|org|space", ErrInvalidSpec, i, ch.Visibility)
		}

		ch.Topic = strings.TrimSpace(ch.Topic)
		ch.SpaceSlug = strings.TrimSpace(ch.SpaceSlug)

		if len(ch.DefaultAgents) > 0 {
			normAgents := make([]string, 0, len(ch.DefaultAgents))
			seenAgents := make(map[string]bool, len(ch.DefaultAgents))
			for j, rawAgent := range ch.DefaultAgents {
				aSlug := strings.ToLower(strings.TrimSpace(rawAgent))
				if !declarativeSlugPattern.MatchString(aSlug) {
					return fmt.Errorf("%w: channels[%d].default_agents[%d] %q is invalid", ErrInvalidSpec, i, j, rawAgent)
				}
				if !seenAgents[aSlug] {
					seenAgents[aSlug] = true
					normAgents = append(normAgents, aSlug)
				}
			}
			ch.DefaultAgents = normAgents
		}
	}
	return nil
}

func validateKBDocSpecs(docs []KBDocSpec) error {
	seen := make(map[string]bool, len(docs))
	for i := range docs {
		d := &docs[i]
		normRel, err := ValidateArchivePath(d.RelPath)
		if err != nil {
			return fmt.Errorf("%w: kb_docs[%d].rel_path: %v", ErrInvalidSpec, i, err)
		}
		d.RelPath = normRel
		d.SpaceSlug = strings.TrimSpace(d.SpaceSlug)

		uniqKey := kbDocKey(*d)
		if seen[uniqKey] {
			return fmt.Errorf("%w: duplicate kb_docs[%d].rel_path %q", ErrInvalidSpec, i, uniqKey)
		}
		seen[uniqKey] = true

		d.Title = strings.TrimSpace(d.Title)
		if d.Title == "" {
			return fmt.Errorf("%w: kb_docs[%d].title is required", ErrInvalidSpec, i)
		}

		hasInline := strings.TrimSpace(d.ContentMD) != ""
		hasRef := strings.TrimSpace(d.AssetRef) != ""
		if !hasInline && !hasRef {
			return fmt.Errorf("%w: kb_docs[%d] must specify content_md or asset_ref", ErrInvalidSpec, i)
		}
		if hasInline && hasRef {
			return fmt.Errorf("%w: kb_docs[%d] must specify either content_md or asset_ref, not both", ErrInvalidSpec, i)
		}
		if hasRef {
			normRef, refErr := ValidateArchivePath(d.AssetRef)
			if refErr != nil {
				return fmt.Errorf("%w: kb_docs[%d].asset_ref: %v", ErrInvalidSpec, i, refErr)
			}
			d.AssetRef = normRef
		}

		status := strings.ToLower(strings.TrimSpace(d.LifecycleStatus))
		if status == "" {
			status = KBDocLifecycleActive
		}
		switch status {
		case KBDocLifecycleDraft, KBDocLifecycleActive, KBDocLifecyclePublished, KBDocLifecycleArchived, KBDocLifecycleDeprecated:
			d.LifecycleStatus = status
		default:
			return fmt.Errorf("%w: kb_docs[%d].lifecycle_status %q must be one of draft|active|published|archived|deprecated", ErrInvalidSpec, i, d.LifecycleStatus)
		}

		if len(d.TaxonomyTags) > 0 {
			d.TaxonomyTags = sortedNonEmptyCopy(d.TaxonomyTags)
		}
	}
	return nil
}

func validateResidentAgentSpecs(agents []ResidentAgentSpec) error {
	seen := make(map[string]bool, len(agents))
	for i := range agents {
		ag := &agents[i]
		ag.Slug = strings.ToLower(strings.TrimSpace(ag.Slug))
		if !declarativeSlugPattern.MatchString(ag.Slug) {
			return fmt.Errorf("%w: resident_agents[%d].slug %q is invalid", ErrInvalidSpec, i, ag.Slug)
		}
		if seen[ag.Slug] {
			return fmt.Errorf("%w: duplicate resident_agents[%d].slug %q", ErrInvalidSpec, i, ag.Slug)
		}
		seen[ag.Slug] = true

		ag.DisplayName = strings.TrimSpace(ag.DisplayName)
		if ag.DisplayName == "" {
			return fmt.Errorf("%w: resident_agents[%d].display_name is required", ErrInvalidSpec, i)
		}

		ag.RolePrompt = strings.TrimSpace(ag.RolePrompt)
		if ag.RolePrompt == "" {
			return fmt.Errorf("%w: resident_agents[%d].role_prompt is required", ErrInvalidSpec, i)
		}

		policy := strings.ToLower(strings.TrimSpace(ag.WakeupPolicy))
		if policy == "" {
			policy = WakeupPolicyOnMention
		}
		switch policy {
		case WakeupPolicyOnMention, WakeupPolicyAlways, WakeupPolicyOnSchedule, WakeupPolicyOnEvent, WakeupPolicyManual, WakeupPolicyPassive:
			ag.WakeupPolicy = policy
		default:
			return fmt.Errorf("%w: resident_agents[%d].wakeup_policy %q must be one of on_mention|always|on_schedule|on_event|manual|passive", ErrInvalidSpec, i, ag.WakeupPolicy)
		}

		ag.SpaceSlug = strings.TrimSpace(ag.SpaceSlug)

		if len(ag.AllowedTools) > 0 {
			normTools := make([]string, 0, len(ag.AllowedTools))
			seenTools := make(map[string]bool, len(ag.AllowedTools))
			for j, rawTool := range ag.AllowedTools {
				tName := strings.TrimSpace(rawTool)
				if !toolNamePattern.MatchString(tName) {
					return fmt.Errorf("%w: resident_agents[%d].allowed_tools[%d] %q is invalid", ErrInvalidSpec, i, j, rawTool)
				}
				if !seenTools[tName] {
					seenTools[tName] = true
					normTools = append(normTools, tName)
				}
			}
			sort.Strings(normTools)
			ag.AllowedTools = normTools
		}
	}
	return nil
}

func kbDocKey(d KBDocSpec) string {
	sp := strings.TrimSpace(d.SpaceSlug)
	rel := strings.TrimSpace(d.RelPath)
	if sp == "" {
		return rel
	}
	return sp + "/" + rel
}

// --- Day-2 Declarative Diff & Rollback Plan Support ---

// PlanDeclarativeAssetsDiff computes a deterministic, side-effect-free Day-2 diff for
// declarative channels, kb_docs, and resident_agents between current and incoming specs,
// reporting any Layer 5 tenant overrides preserved under channels.*, kb_docs.*, or resident_agents.*.
func PlanDeclarativeAssetsDiff(current *Spec, incoming *Spec, tenantOverlay map[string]any) *DeclarativeAssetsDiff {
	hasAny := false
	if current != nil && (len(current.Channels) > 0 || len(current.KBDocs) > 0 || len(current.ResidentAgents) > 0) {
		hasAny = true
	}
	if incoming != nil && (len(incoming.Channels) > 0 || len(incoming.KBDocs) > 0 || len(incoming.ResidentAgents) > 0) {
		hasAny = true
	}
	if !hasAny {
		return nil
	}

	diff := &DeclarativeAssetsDiff{
		Channels:                 diffChannels(current, incoming),
		KBDocs:                   diffKBDocs(current, incoming),
		ResidentAgents:           diffResidentAgents(current, incoming),
		PreservedTenantOverrides: extractDeclarativeTenantOverrides(tenantOverlay),
		SafeNonDestructive:       true,
	}
	return diff
}

// PlanTransitionWithDeclarativeAssets computes a full TransitionPlan including OntologyDiff
// and DeclarativeAssetsDiff for channels, kb_docs, and resident_agents.
func PlanTransitionWithDeclarativeAssets(
	currentBundle *overlay.FitoutBundle,
	incomingVersion string,
	incomingDefaults map[string]any,
	tenantOverlay map[string]any,
	assetsSummary AssetsSummary,
	currentOntology *extsdk.OntologySchema,
	incomingOntology *extsdk.OntologySchema,
	currentSpec *Spec,
	incomingSpec *Spec,
) TransitionPlan {
	plan := PlanTransitionWithOntology(
		currentBundle,
		incomingVersion,
		incomingDefaults,
		tenantOverlay,
		assetsSummary,
		currentOntology,
		incomingOntology,
	)
	plan.DeclarativeDiff = PlanDeclarativeAssetsDiff(currentSpec, incomingSpec, tenantOverlay)
	return plan
}

func diffChannels(cur, inc *Spec) ResourceDiff {
	curMap := make(map[string]ChannelSpec)
	if cur != nil {
		for _, c := range cur.Channels {
			curMap[strings.ToLower(strings.TrimSpace(c.Slug))] = c
		}
	}
	incMap := make(map[string]ChannelSpec)
	if inc != nil {
		for _, c := range inc.Channels {
			incMap[strings.ToLower(strings.TrimSpace(c.Slug))] = c
		}
	}
	return computeResourceDiff(curMap, incMap)
}

func diffKBDocs(cur, inc *Spec) ResourceDiff {
	curMap := make(map[string]KBDocSpec)
	if cur != nil {
		for _, d := range cur.KBDocs {
			curMap[kbDocKey(d)] = d
		}
	}
	incMap := make(map[string]KBDocSpec)
	if inc != nil {
		for _, d := range inc.KBDocs {
			incMap[kbDocKey(d)] = d
		}
	}
	return computeResourceDiff(curMap, incMap)
}

func diffResidentAgents(cur, inc *Spec) ResourceDiff {
	curMap := make(map[string]ResidentAgentSpec)
	if cur != nil {
		for _, a := range cur.ResidentAgents {
			curMap[strings.ToLower(strings.TrimSpace(a.Slug))] = a
		}
	}
	incMap := make(map[string]ResidentAgentSpec)
	if inc != nil {
		for _, a := range inc.ResidentAgents {
			incMap[strings.ToLower(strings.TrimSpace(a.Slug))] = a
		}
	}
	return computeResourceDiff(curMap, incMap)
}

func computeResourceDiff[T any](curMap, incMap map[string]T) ResourceDiff {
	d := ResourceDiff{
		Added:   []string{},
		Updated: []string{},
	}
	for k, incVal := range incMap {
		curVal, exists := curMap[k]
		if !exists {
			d.Added = append(d.Added, k)
			continue
		}
		if !jsonEqual(curVal, incVal) {
			d.Updated = append(d.Updated, k)
		}
	}
	for k := range curMap {
		if _, exists := incMap[k]; !exists {
			d.Removed = append(d.Removed, k)
		}
	}
	sort.Strings(d.Added)
	sort.Strings(d.Updated)
	sort.Strings(d.Removed)
	return d
}

func extractDeclarativeTenantOverrides(tenantOverlay map[string]any) []string {
	if len(tenantOverlay) == 0 {
		return []string{}
	}
	all := overlay.ComputeOverriddenKeys(tenantOverlay)
	out := make([]string, 0)
	for _, k := range all {
		if k == "channels" || strings.HasPrefix(k, "channels.") ||
			k == "kb_docs" || strings.HasPrefix(k, "kb_docs.") ||
			k == "resident_agents" || strings.HasPrefix(k, "resident_agents.") {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
