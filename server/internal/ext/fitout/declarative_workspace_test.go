package fitout_test

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/fdbase/fdbase/server/internal/ext/fitout"
	"github.com/fdbase/fdbase/server/internal/ext/overlay"
)

func TestDeclarativeWorkspaceSpec_ParseValidateAndAliases(t *testing.T) {
	raw := []byte(`{
		"schema_version": "fdbase.fitout/v1",
		"slug": "workspace-starter",
		"version": "1.0.0",
		"name": {"en": "Workspace Starter"},
		"channels": [
			{
				"slug": "general-updates",
				"title": "General Updates",
				"topic": "Daily coordination",
				"pinned_welcome_md": "# Welcome\nStart here.",
				"default_agents": ["triage_bot", "triage_bot", "summary-bot"]
			},
			{
				"slug": "ops_private",
				"title": "Ops Private",
				"visibility": "private",
				"space_slug": "ops-hub"
			}
		],
		"kb_docs": [
			{
				"rel_path": "guides/onboarding.md",
				"title": "Onboarding Guide",
				"content_md": "# Onboarding\nStep 1.",
				"taxonomy_tags": ["onboarding", "starter", "onboarding"]
			},
			{
				"rel_path": "guides/runbook.md",
				"title": "Runbook",
				"asset_ref": "assets/kb/runbook.md",
				"lifecycle_status": "published",
				"taxonomy_tags": ["ops"],
				"space_slug": "ops-hub"
			}
		],
		"resident_agents": [
			{
				"slug": "triage_bot",
				"display_name": "Triage Assistant",
				"role_prompt": "Triage incoming workspace requests.",
				"allowed_tools": ["kb.search", "table.query", "kb.search"]
			},
			{
				"slug": "summary-bot",
				"display_name": "Summary Assistant",
				"role_prompt": "Summarize channel discussions.",
				"wakeup_policy": "on_schedule",
				"allowed_tools": ["kb.read"]
			}
		]
	}`)

	spec, err := fitout.ParseSpec(raw)
	if err != nil {
		t.Fatalf("ParseSpec valid declarative spec: %v", err)
	}

	if len(spec.Channels) != 2 {
		t.Fatalf("expected 2 channels, got %d", len(spec.Channels))
	}
	if spec.Channels[0].Visibility != fitout.ChannelVisibilityPublic {
		t.Fatalf("expected default channel visibility=public, got %q", spec.Channels[0].Visibility)
	}
	if !reflect.DeepEqual(spec.Channels[0].DefaultAgents, []string{"triage_bot", "summary-bot"}) {
		t.Fatalf("expected deduplicated default_agents, got %v", spec.Channels[0].DefaultAgents)
	}

	if len(spec.KBDocs) != 2 {
		t.Fatalf("expected 2 kb_docs, got %d", len(spec.KBDocs))
	}
	if spec.KBDocs[0].LifecycleStatus != fitout.KBDocLifecycleActive {
		t.Fatalf("expected default lifecycle_status=active, got %q", spec.KBDocs[0].LifecycleStatus)
	}
	if !reflect.DeepEqual(spec.KBDocs[0].TaxonomyTags, []string{"onboarding", "starter"}) {
		t.Fatalf("expected sorted deduplicated taxonomy_tags, got %v", spec.KBDocs[0].TaxonomyTags)
	}

	if len(spec.ResidentAgents) != 2 {
		t.Fatalf("expected 2 resident_agents, got %d", len(spec.ResidentAgents))
	}
	if spec.ResidentAgents[0].WakeupPolicy != fitout.WakeupPolicyOnMention {
		t.Fatalf("expected default wakeup_policy=on_mention, got %q", spec.ResidentAgents[0].WakeupPolicy)
	}
	if !reflect.DeepEqual(spec.ResidentAgents[0].AllowedTools, []string{"kb.search", "table.query"}) {
		t.Fatalf("expected sorted deduplicated allowed_tools, got %v", spec.ResidentAgents[0].AllowedTools)
	}

	sum := spec.EffectiveAssetsSummary()
	if sum.TotalAssets != 6 || len(sum.Channels) != 2 || len(sum.KBDocs) != 2 || len(sum.ResidentAgents) != 2 {
		t.Fatalf("unexpected EffectiveAssetsSummary: %+v", sum)
	}

	// Verify nested assets.* and camelCase aliases are lifted cleanly.
	aliasRaw := []byte(`{
		"schema_version": "fdbase.fitout/v1",
		"slug": "alias-starter",
		"version": "1.0.0",
		"name": {"en": "Alias Starter"},
		"assets": {
			"channels": [{"slug": "team-room", "title": "Team Room"}],
			"kbDocs": [{"rel_path": "docs/faq.md", "title": "FAQ", "content_md": "# FAQ"}],
			"residentAgents": [{"slug": "helper-bot", "display_name": "Helper", "role_prompt": "Assist users."}]
		}
	}`)
	aliasSpec, err := fitout.ParseSpec(aliasRaw)
	if err != nil {
		t.Fatalf("ParseSpec nested/camelCase alias spec: %v", err)
	}
	if len(aliasSpec.Channels) != 1 || len(aliasSpec.KBDocs) != 1 || len(aliasSpec.ResidentAgents) != 1 {
		t.Fatalf("expected nested aliases lifted into Spec, got ch=%d kb=%d ag=%d",
			len(aliasSpec.Channels), len(aliasSpec.KBDocs), len(aliasSpec.ResidentAgents))
	}
}

func TestDeclarativeWorkspaceSpec_ValidationErrors(t *testing.T) {
	baseSpec := func() fitout.Spec {
		return fitout.Spec{
			SchemaVersion: fitout.SpecSchemaVersion,
			Slug:          "valid-pack",
			Version:       "1.0.0",
			Name:          fitout.LocalizedText{EN: "Valid Pack"},
		}
	}

	cases := []struct {
		name   string
		mutate func(*fitout.Spec)
		want   string
	}{
		{
			name: "channel invalid slug",
			mutate: func(s *fitout.Spec) {
				s.Channels = []fitout.ChannelSpec{{Slug: "BAD SLUG!", Title: "General"}}
			},
			want: "channels[0].slug",
		},
		{
			name: "channel duplicate slug",
			mutate: func(s *fitout.Spec) {
				s.Channels = []fitout.ChannelSpec{
					{Slug: "dup-ch", Title: "One"},
					{Slug: "dup-ch", Title: "Two"},
				}
			},
			want: "duplicate channels[1].slug",
		},
		{
			name: "channel missing title",
			mutate: func(s *fitout.Spec) {
				s.Channels = []fitout.ChannelSpec{{Slug: "no-title"}}
			},
			want: "channels[0].title is required",
		},
		{
			name: "channel invalid visibility",
			mutate: func(s *fitout.Spec) {
				s.Channels = []fitout.ChannelSpec{{Slug: "ch-vis", Title: "Vis", Visibility: "secret"}}
			},
			want: "channels[0].visibility",
		},
		{
			name: "channel invalid default agent slug",
			mutate: func(s *fitout.Spec) {
				s.Channels = []fitout.ChannelSpec{{Slug: "ch-ag", Title: "Ag", DefaultAgents: []string{"bad agent!"}}}
			},
			want: "default_agents",
		},
		{
			name: "kb_doc path traversal rejected",
			mutate: func(s *fitout.Spec) {
				s.KBDocs = []fitout.KBDocSpec{{RelPath: "../escape.md", Title: "Bad", ContentMD: "x"}}
			},
			want: "kb_docs[0].rel_path",
		},
		{
			name: "kb_doc duplicate rel_path",
			mutate: func(s *fitout.Spec) {
				s.KBDocs = []fitout.KBDocSpec{
					{RelPath: "docs/a.md", Title: "A", ContentMD: "a"},
					{RelPath: "docs/a.md", Title: "B", ContentMD: "b"},
				}
			},
			want: "duplicate kb_docs[1].rel_path",
		},
		{
			name: "kb_doc missing content_md and asset_ref",
			mutate: func(s *fitout.Spec) {
				s.KBDocs = []fitout.KBDocSpec{{RelPath: "docs/empty.md", Title: "Empty"}}
			},
			want: "must specify content_md or asset_ref",
		},
		{
			name: "kb_doc both content_md and asset_ref rejected",
			mutate: func(s *fitout.Spec) {
				s.KBDocs = []fitout.KBDocSpec{{RelPath: "docs/both.md", Title: "Both", ContentMD: "x", AssetRef: "assets/x.md"}}
			},
			want: "not both",
		},
		{
			name: "kb_doc invalid lifecycle_status",
			mutate: func(s *fitout.Spec) {
				s.KBDocs = []fitout.KBDocSpec{{RelPath: "docs/a.md", Title: "A", ContentMD: "a", LifecycleStatus: "unknown"}}
			},
			want: "lifecycle_status",
		},
		{
			name: "resident_agent duplicate slug",
			mutate: func(s *fitout.Spec) {
				s.ResidentAgents = []fitout.ResidentAgentSpec{
					{Slug: "agent-a", DisplayName: "A", RolePrompt: "p1"},
					{Slug: "agent-a", DisplayName: "A2", RolePrompt: "p2"},
				}
			},
			want: "duplicate resident_agents[1].slug",
		},
		{
			name: "resident_agent missing role_prompt",
			mutate: func(s *fitout.Spec) {
				s.ResidentAgents = []fitout.ResidentAgentSpec{{Slug: "agent-a", DisplayName: "A"}}
			},
			want: "role_prompt is required",
		},
		{
			name: "resident_agent invalid wakeup_policy",
			mutate: func(s *fitout.Spec) {
				s.ResidentAgents = []fitout.ResidentAgentSpec{{Slug: "agent-a", DisplayName: "A", RolePrompt: "p", WakeupPolicy: "hourly"}}
			},
			want: "wakeup_policy",
		},
		{
			name: "resident_agent invalid allowed_tools",
			mutate: func(s *fitout.Spec) {
				s.ResidentAgents = []fitout.ResidentAgentSpec{{Slug: "agent-a", DisplayName: "A", RolePrompt: "p", AllowedTools: []string{"bad tool!"}}}
			},
			want: "allowed_tools",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := baseSpec()
			tc.mutate(&s)
			err := s.Validate()
			if err == nil {
				t.Fatalf("expected validation error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got: %v", tc.want, err)
			}
		})
	}
}

func TestPlanDeclarativeAssetsDiff_InstallUpgradeAndRollback(t *testing.T) {
	specV1 := &fitout.Spec{
		SchemaVersion: fitout.SpecSchemaVersion,
		Slug:          "collab-kit",
		Version:       "1.0.0",
		Name:          fitout.LocalizedText{EN: "Collab Kit"},
		Channels: []fitout.ChannelSpec{
			{Slug: "announcements", Title: "Announcements", Visibility: "public", Topic: "v1 topic"},
			{Slug: "legacy-room", Title: "Legacy Room", Visibility: "org"},
		},
		KBDocs: []fitout.KBDocSpec{
			{RelPath: "guides/start.md", Title: "Start v1", ContentMD: "v1 body", LifecycleStatus: "active"},
		},
		ResidentAgents: []fitout.ResidentAgentSpec{
			{Slug: "concierge", DisplayName: "Concierge", RolePrompt: "v1 prompt", WakeupPolicy: "on_mention"},
		},
	}
	specV2 := &fitout.Spec{
		SchemaVersion: fitout.SpecSchemaVersion,
		Slug:          "collab-kit",
		Version:       "2.0.0",
		Name:          fitout.LocalizedText{EN: "Collab Kit"},
		Channels: []fitout.ChannelSpec{
			{Slug: "announcements", Title: "Announcements", Visibility: "public", Topic: "v2 topic"},
			{Slug: "triage", Title: "Triage", Visibility: "space"},
		},
		KBDocs: []fitout.KBDocSpec{
			{RelPath: "guides/start.md", Title: "Start v2", ContentMD: "v2 body", LifecycleStatus: "published"},
			{RelPath: "guides/faq.md", Title: "FAQ", ContentMD: "faq body", LifecycleStatus: "active"},
		},
		ResidentAgents: []fitout.ResidentAgentSpec{
			{Slug: "concierge", DisplayName: "Concierge", RolePrompt: "v2 prompt", WakeupPolicy: "always"},
			{Slug: "archivist", DisplayName: "Archivist", RolePrompt: "Archive old notes", WakeupPolicy: "on_schedule"},
		},
	}

	tenantOverlay := map[string]any{
		"channels": map[string]any{
			"announcements": map[string]any{"topic": "Tenant Custom Topic"},
		},
		"resident_agents": map[string]any{
			"concierge": map[string]any{"role_prompt": "Tenant Custom Prompt"},
		},
	}

	// 1. Upgrade v1 -> v2 plan
	curBundle := &overlay.FitoutBundle{
		Slug:         "collab-kit",
		Version:      "1.0.0",
		BundleConfig: map[string]any{"theme": "light"},
	}
	upPlan := fitout.PlanTransitionWithDeclarativeAssets(
		curBundle,
		"2.0.0",
		map[string]any{"theme": "dark"},
		tenantOverlay,
		specV2.EffectiveAssetsSummary(),
		nil,
		nil,
		specV1,
		specV2,
	)
	if upPlan.Action != fitout.ActionUpgrade {
		t.Fatalf("expected upgrade action, got %q", upPlan.Action)
	}
	if upPlan.DeclarativeDiff == nil || !upPlan.DeclarativeDiff.SafeNonDestructive {
		t.Fatalf("expected non-nil SafeNonDestructive DeclarativeDiff, got %+v", upPlan.DeclarativeDiff)
	}
	if !reflect.DeepEqual(upPlan.DeclarativeDiff.Channels.Added, []string{"triage"}) ||
		!reflect.DeepEqual(upPlan.DeclarativeDiff.Channels.Updated, []string{"announcements"}) ||
		!reflect.DeepEqual(upPlan.DeclarativeDiff.Channels.Removed, []string{"legacy-room"}) {
		t.Fatalf("unexpected channel diff on upgrade: %+v", upPlan.DeclarativeDiff.Channels)
	}
	if !reflect.DeepEqual(upPlan.DeclarativeDiff.KBDocs.Added, []string{"guides/faq.md"}) ||
		!reflect.DeepEqual(upPlan.DeclarativeDiff.KBDocs.Updated, []string{"guides/start.md"}) {
		t.Fatalf("unexpected kb_docs diff on upgrade: %+v", upPlan.DeclarativeDiff.KBDocs)
	}
	if !reflect.DeepEqual(upPlan.DeclarativeDiff.ResidentAgents.Added, []string{"archivist"}) ||
		!reflect.DeepEqual(upPlan.DeclarativeDiff.ResidentAgents.Updated, []string{"concierge"}) {
		t.Fatalf("unexpected resident_agents diff on upgrade: %+v", upPlan.DeclarativeDiff.ResidentAgents)
	}
	if len(upPlan.DeclarativeDiff.PreservedTenantOverrides) != 2 {
		t.Fatalf("expected 2 preserved tenant overrides, got %v", upPlan.DeclarativeDiff.PreservedTenantOverrides)
	}

	// 2. Rollback v2 -> v1 diff
	rbDiff := fitout.PlanDeclarativeAssetsDiff(specV2, specV1, tenantOverlay)
	if rbDiff == nil || !rbDiff.SafeNonDestructive {
		t.Fatalf("expected SafeNonDestructive rollback diff, got %+v", rbDiff)
	}
	if !reflect.DeepEqual(rbDiff.Channels.Added, []string{"legacy-room"}) ||
		!reflect.DeepEqual(rbDiff.Channels.Removed, []string{"triage"}) ||
		!reflect.DeepEqual(rbDiff.KBDocs.Removed, []string{"guides/faq.md"}) ||
		!reflect.DeepEqual(rbDiff.ResidentAgents.Removed, []string{"archivist"}) {
		t.Fatalf("unexpected rollback declarative diff: %+v", rbDiff)
	}
}

func TestFitoutPackageBoundary_ZeroModulesImportCompliance(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir fitout package: %v", err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		checked++
		f, err := parser.ParseFile(fset, filepath.Join(".", e.Name()), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", e.Name(), err)
		}
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(p, "internal/modules/") {
				t.Errorf("boundary violation: %s imports forbidden L3 module package %q", e.Name(), p)
			}
		}
	}
	if checked == 0 {
		t.Fatalf("expected production Go files in internal/ext/fitout")
	}
}
