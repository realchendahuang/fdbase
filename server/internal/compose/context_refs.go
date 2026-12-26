package compose

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/fdbase/fdbase/server/internal/compose/providers"
	"github.com/fdbase/fdbase/server/internal/core/auth"
	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/internal/ext/registry"
	extruntime "github.com/fdbase/fdbase/server/internal/ext/runtime"
	"github.com/fdbase/fdbase/server/internal/modules/devstudio"
	"github.com/fdbase/fdbase/server/internal/modules/kb"
	"github.com/fdbase/fdbase/server/internal/modules/ontology"
	"github.com/fdbase/fdbase/server/internal/modules/tables"
	"github.com/fdbase/fdbase/server/internal/storage"
	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

const (
	contextRefVisibilityPrivate = "private"
	contextRefVisibilityPublic  = "public"
	contextRefVisibilitySpace   = "space"

	contextRefScopeSpacePublic   = "space_public"
	contextRefScopeCallerPrivate = "caller_private"
	contextRefPublicNotice       = "仅显示本空间全员可见的资料"
)

// ContextRefItem is a normalized contextual @-reference candidate assembled across modules.
type ContextRefItem struct {
	ID                     string
	EntityID               string
	Kind                   string
	Label                  string
	Title                  string
	URI                    string
	SpaceID                string
	SpaceSlug              string
	Snippet                string
	RestrictedFieldsMasked bool
	Metadata               map[string]any
}

// ContextRefSearchInput configures ContextRefSearchService.Search.
type ContextRefSearchInput struct {
	Query             string
	RawQuery          string
	SpaceSlug         string
	SpaceID           string
	ChannelVisibility string // "public" | "private" | "space"
	Kinds             []string
	Limit             int
	Principal         extsdk.Principal
}

// ContextRefSearchResult is returned by ContextRefSearchService.Search.
type ContextRefSearchResult struct {
	Query             string
	SpaceSlug         string
	ChannelVisibility string
	VisibilityScope   string
	VisibilityNotice  string
	CallerPrincipals  []string
	Total             int
	Items             []ContextRefItem
}

// ContextRefSearchService orchestrates permission-first @-reference search across KB,
// Tables, Ontology, Skills, Plugins, and MCP tools while strictly enforcing DECISIONS #20
// minimal public-channel visibility downgrade.
type ContextRefSearchService struct {
	Auth           *auth.Service
	Store          storage.Store
	KBSearch       *kb.SearchService
	KBVFS          *kb.VFSService
	Tables         *tables.Store
	Ontology       *ontology.Service
	DevStudio      *devstudio.Service
	ToolRegistry   *extruntime.ToolRegistry
	ExtRegistry    *registry.Registry
	SearchRegistry *extruntime.SearchRegistry
	Container      *extruntime.Container
}

var (
	contextRefCapTablesStore      = extruntime.NewToken[*tables.Store]("mod.svc.tables", "v2")
	contextRefCapDevStudioService = extruntime.NewToken[*devstudio.Service]("mod.svc.devstudio", "v2")
)

// SearchRefs implements contracts.ContextRefSearcher directly so bootstrap wiring stays zero-bloat.
func (s *ContextRefSearchService) SearchRefs(ctx context.Context, req contracts.ContextRefSearchRequest) (*contracts.ContextRefSearchResponse, error) {
	if s == nil {
		return nil, fmt.Errorf("context ref search service unavailable")
	}
	clone := *s
	if c := clone.Container; c != nil {
		if clone.ToolRegistry == nil {
			clone.ToolRegistry = c.Tools()
		}
		if clone.SearchRegistry == nil {
			clone.SearchRegistry = c.Search()
		}
		if clone.KBSearch == nil {
			clone.KBSearch, _ = extruntime.LookupOne(c, kb.CapSearchService)
		}
		if clone.KBVFS == nil {
			clone.KBVFS, _ = extruntime.LookupOne(c, kb.CapVFSService)
		}
		if clone.Ontology == nil {
			clone.Ontology, _ = extruntime.LookupOne(c, ontology.CapService)
		}
		if clone.Tables == nil {
			clone.Tables, _ = extruntime.LookupOne(c, contextRefCapTablesStore)
		}
		if clone.DevStudio == nil {
			clone.DevStudio, _ = extruntime.LookupOne(c, contextRefCapDevStudioService)
		}
	}
	res, err := clone.Search(ctx, ContextRefSearchInput{
		Query:             req.Query,
		RawQuery:          req.RawQuery,
		SpaceSlug:         req.SpaceSlug,
		SpaceID:           req.SpaceID,
		ChannelVisibility: req.ChannelVisibility,
		Kinds:             req.Kinds,
		Limit:             req.Limit,
		Principal:         req.Principal,
	})
	if err != nil {
		return nil, err
	}
	out := &contracts.ContextRefSearchResponse{
		Query:             res.Query,
		SpaceSlug:         res.SpaceSlug,
		ChannelVisibility: res.ChannelVisibility,
		VisibilityScope:   res.VisibilityScope,
		VisibilityNotice:  res.VisibilityNotice,
		CallerPrincipals:  res.CallerPrincipals,
		Total:             res.Total,
		Items:             make([]contracts.ContextRefItem, 0, len(res.Items)),
	}
	for _, it := range res.Items {
		out.Items = append(out.Items, contracts.ContextRefItem{
			ID:                     it.ID,
			EntityID:               it.EntityID,
			Kind:                   it.Kind,
			Label:                  it.Label,
			Title:                  it.Title,
			URI:                    it.URI,
			SpaceID:                it.SpaceID,
			SpaceSlug:              it.SpaceSlug,
			Snippet:                it.Snippet,
			RestrictedFieldsMasked: it.RestrictedFieldsMasked,
			Metadata:               it.Metadata,
		})
	}
	return out, nil
}

// Search executes permission-first context reference search across enabled modules.
func (s *ContextRefSearchService) Search(ctx context.Context, in ContextRefSearchInput) (*ContextRefSearchResult, error) {
	vis := strings.ToLower(strings.TrimSpace(in.ChannelVisibility))
	isPublic := false
	switch vis {
	case "", contextRefVisibilityPrivate:
		vis = contextRefVisibilityPrivate
	case contextRefVisibilityPublic, contextRefVisibilitySpace:
		vis = contextRefVisibilityPublic
		isPublic = true
	default:
		return nil, fmt.Errorf("%w: invalid channel_visibility %q", storage.ErrInvalid, in.ChannelVisibility)
	}

	q := strings.TrimSpace(in.Query)
	limit := in.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}

	spaces, err := s.resolveTargetSpaces(ctx, in.SpaceSlug, in.SpaceID)
	if err != nil {
		return nil, err
	}

	res := &ContextRefSearchResult{
		Query:             q,
		SpaceSlug:         strings.TrimSpace(in.SpaceSlug),
		ChannelVisibility: vis,
		VisibilityScope:   contextRefScopeCallerPrivate,
		VisibilityNotice:  "",
		CallerPrincipals:  []string{},
		Items:             []ContextRefItem{},
	}
	if isPublic {
		res.VisibilityScope = contextRefScopeSpacePublic
		res.VisibilityNotice = contextRefPublicNotice
	}
	if len(spaces) == 0 {
		return res, nil
	}
	if res.SpaceSlug == "" && len(spaces) == 1 {
		res.SpaceSlug = spaces[0].Slug
	}

	primarySpace := spaces[0]
	orgID := currentOrgIDCompose(ctx)
	if strings.TrimSpace(primarySpace.OrgID) != "" {
		orgID = primarySpace.OrgID
	}

	// Derive effective auth.Principal, extsdk.Principal, and callerPrincipals.
	// DECISIONS #20 RED LINE: public channel MUST strictly downgrade both principals and
	// force callerPrincipals to ["space:<space_id>"] with ZERO user/admin/owner bypass.
	execCtx := ctx
	baseExt := in.Principal
	if baseExt.UserID == "" && baseExt.Role == "" {
		baseExt = extsdkPrincipalFromContext(ctx, s.Auth)
	}
	effectiveExt := baseExt

	var callerPrincipals []string
	var kbCaller kb.CallerIdentity
	var isAdmin bool

	if isPublic {
		callerPrincipals = make([]string, 0, len(spaces))
		for _, sp := range spaces {
			if strings.TrimSpace(sp.ID) != "" {
				callerPrincipals = append(callerPrincipals, "space:"+sp.ID)
			}
		}
		if authP, ok := auth.PrincipalFromContext(ctx); ok {
			execCtx = auth.WithPrincipal(execCtx, auth.DerivePublicChannelPrincipal(authP, primarySpace.ID, nil))
		} else {
			execCtx = auth.WithPrincipal(execCtx, auth.DerivePublicChannelPrincipal(auth.Principal{
				Org: auth.Organization{ID: orgID},
			}, primarySpace.ID, nil))
		}
		effectiveExt = extsdk.DerivePublicChannelPrincipal(baseExt, primarySpace.ID, nil)
		execCtx = extsdk.WithPrincipal(execCtx, effectiveExt)

		// Synthetic least-privilege KB caller with zero admin bypass.
		kbCaller = kb.CallerIdentity{
			OrgID:  orgID,
			UserID: "",
			Role:   auth.RoleChannelPublic,
		}
		isAdmin = false
	} else {
		authP, hasAuthP := auth.PrincipalFromContext(ctx)
		if hasAuthP {
			isAdmin = authP.User.Role == auth.RoleOwner || authP.User.Role == auth.RoleAdmin
			kbCaller = kb.CallerIdentity{
				OrgID:  orgID,
				UserID: authP.User.ID,
				Role:   authP.User.Role,
			}
			if authP.User.DepartmentID != nil {
				kbCaller.DepartmentID = strings.TrimSpace(*authP.User.DepartmentID)
			}
		} else if s.Auth == nil {
			isAdmin = true
			kbCaller = kb.CallerIdentity{
				OrgID:  orgID,
				UserID: effectiveExt.UserID,
				Role:   auth.RoleOwner,
			}
		}
		callerPrincipals = buildPrivateCallerPrincipals(spaces, orgID, kbCaller)
		execCtx = extsdk.WithPrincipal(execCtx, effectiveExt)
	}

	res.CallerPrincipals = callerPrincipals

	enabledKinds := buildEnabledKindsSet(in.Kinds)
	perKindLimit := min(limit, 15)
	items := make([]ContextRefItem, 0, limit)

	// 1. KB documents & files
	if (enabledKinds["kb_doc"] || enabledKinds["file"]) && (s.KBSearch != nil || s.KBVFS != nil) {
		kbItems := s.searchKBRefs(execCtx, spaces, q, perKindLimit, isPublic, isAdmin, kbCaller, callerPrincipals)
		items = append(items, kbItems...)
	}

	// 2. Tables & table records
	if (enabledKinds["table"] || enabledKinds["table_record"]) && s.Tables != nil {
		canSensitive := !isPublic && canViewSensitiveCompose(execCtx, s.Auth)
		tableItems := s.searchTableRefs(execCtx, orgID, spaces, q, perKindLimit, enabledKinds["table"], enabledKinds["table_record"], canSensitive)
		items = append(items, tableItems...)
	}

	// 3. Ontology object types & instances (strictly passing downgraded effectiveExt when public)
	if (enabledKinds["ontology_type"] || enabledKinds["ontology_obj"]) && s.Ontology != nil {
		ontItems := s.searchOntologyRefs(execCtx, spaces, effectiveExt, q, perKindLimit, enabledKinds["ontology_type"], enabledKinds["ontology_obj"])
		items = append(items, ontItems...)
	}

	// 4. Skills (devstudio)
	if enabledKinds["skill"] && s.DevStudio != nil {
		skillItems := s.searchSkillRefs(execCtx, orgID, primarySpace, q, perKindLimit)
		items = append(items, skillItems...)
	}

	// 5. MCP tools & servers, plugins, commands, agents
	if enabledKinds["mcp"] || enabledKinds["plugin"] || enabledKinds["command"] || enabledKinds["agent"] {
		extItems := s.searchCapabilityRefs(execCtx, orgID, primarySpace, effectiveExt, q, perKindLimit, enabledKinds)
		items = append(items, extItems...)
	}

	// Deduplicate by URI and enforce total limit.
	deduped := make([]ContextRefItem, 0, min(len(items), limit))
	seenURI := make(map[string]struct{}, len(items))
	for _, it := range items {
		if len(deduped) >= limit {
			break
		}
		key := it.Kind + "|" + it.URI
		if _, dup := seenURI[key]; dup {
			continue
		}
		seenURI[key] = struct{}{}
		deduped = append(deduped, it)
	}

	res.Items = deduped
	res.Total = len(deduped)
	return res, nil
}

func (s *ContextRefSearchService) resolveTargetSpaces(ctx context.Context, spaceSlug, spaceID string) ([]storage.Space, error) {
	slug := strings.TrimSpace(spaceSlug)
	sid := strings.TrimSpace(spaceID)
	authP, hasAuthP := auth.PrincipalFromContext(ctx)
	alreadyPublicPrincipal := hasAuthP && authP.IsPublicChannelPrincipal()

	if slug != "" {
		if s.Store == nil {
			return nil, nil
		}
		sp, err := s.Store.GetSpaceBySlug(ctx, currentOrgIDCompose(ctx), slug)
		if err != nil {
			return nil, err
		}
		if alreadyPublicPrincipal {
			pubSpaceID, _ := authP.Attrs["public_space_id"].(string)
			if pubSpaceID == "" || (pubSpaceID != sp.ID && !strings.EqualFold(pubSpaceID, sp.Slug)) {
				return nil, auth.ErrForbidden
			}
			return []storage.Space{sp}, nil
		}
		if err := checkSpacePermCompose(ctx, s.Auth, sp.ID, auth.PermRead); err != nil {
			return nil, err
		}
		return []storage.Space{sp}, nil
	}

	if alreadyPublicPrincipal {
		pubSpaceID, _ := authP.Attrs["public_space_id"].(string)
		if pubSpaceID == "" {
			pubSpaceID = sid
		}
		if pubSpaceID == "" || s.Store == nil {
			return nil, nil
		}
		if byID, ok := s.Store.(interface {
			GetSpaceByID(context.Context, string) (storage.Space, error)
		}); ok {
			if sp, err := byID.GetSpaceByID(ctx, pubSpaceID); err == nil {
				return []storage.Space{sp}, nil
			}
		}
		if spBySlug, err := s.Store.GetSpaceBySlug(ctx, currentOrgIDCompose(ctx), pubSpaceID); err == nil {
			return []storage.Space{spBySlug}, nil
		}
		if all, err := s.Store.ListSpaces(ctx); err == nil {
			for _, sp := range all {
				if sp.ID == pubSpaceID || strings.EqualFold(sp.Slug, pubSpaceID) {
					return []storage.Space{sp}, nil
				}
			}
		}
		return nil, storage.ErrNotFound
	}

	return listAccessibleSpacesCompose(ctx, s.Auth, s.Store, auth.PermRead)
}

func (s *ContextRefSearchService) searchKBRefs(
	ctx context.Context,
	spaces []storage.Space,
	q string,
	limit int,
	isPublic bool,
	isAdmin bool,
	caller kb.CallerIdentity,
	callerPrincipals []string,
) []ContextRefItem {
	if s.KBSearch == nil || q == "" {
		return nil
	}
	spaceIDs := make([]string, 0, len(spaces))
	spaceByID := make(map[string]storage.Space, len(spaces))
	for _, sp := range spaces {
		spaceIDs = append(spaceIDs, sp.ID)
		spaceByID[sp.ID] = sp
	}

	// DECISIONS #20: strictly scope AllowedPrincipals & CallerPrincipals.
	effectivePrincipals := callerPrincipals
	if isPublic {
		effectivePrincipals = make([]string, 0, len(spaces))
		for _, sp := range spaces {
			effectivePrincipals = append(effectivePrincipals, "space:"+sp.ID)
		}
	}

	rawHits, err := s.KBSearch.Search(ctx, kb.SearchInput{
		AllowedSpaceIDs:   spaceIDs,
		AllowedPrincipals: effectivePrincipals,
		CallerPrincipals:  effectivePrincipals,
		Query:             q,
		TopK:              limit * 2,
	})
	if err != nil || len(rawHits) == 0 {
		return nil
	}

	permBySpace := make(map[string]string, len(spaces))
	items := make([]ContextRefItem, 0, min(len(rawHits), limit))
	seenDoc := make(map[string]struct{}, len(rawHits))

	for _, h := range rawHits {
		if len(items) >= limit {
			break
		}
		if !anchorAllowsPrincipals(h.SourceProvider, h.AnchorMeta, effectivePrincipals) {
			continue
		}
		sp, ok := spaceByID[h.SpaceID]
		if !ok {
			continue
		}

		relPath := ""
		fileID := ""
		if h.AnchorMeta != nil {
			if rp, ok := h.AnchorMeta["rel_path"].(string); ok {
				relPath = strings.TrimSpace(rp)
			}
			if fid, ok := h.AnchorMeta["file_id"].(string); ok {
				fileID = strings.TrimSpace(fid)
			}
		}
		if fileID == "" && strings.TrimSpace(h.SourceURI) != "" {
			if parsed, pErr := extsdk.ParseURI(h.SourceURI); pErr == nil && parsed.ResourceID != "" {
				fileID = parsed.ResourceID
			}
		}

		if s.KBVFS != nil {
			if relPath == "" && fileID != "" {
				if meta, found := s.KBVFS.LookupSpaceFile(ctx, h.SpaceID, fileID); found && meta != nil {
					relPath = strings.TrimSpace(meta.RelPath)
					if meta.ID != "" {
						fileID = meta.ID
					}
				}
			}
			// Fail-closed: drop any VFS document hit whose path cannot be verified against PathACL.
			if relPath == "" {
				continue
			}
			l1Perm, cached := permBySpace[h.SpaceID]
			if !cached {
				if isPublic {
					// ZERO admin bypass in public channels.
					l1Perm = kb.ACLPermRead
				} else {
					perm, pErr := s.KBVFS.ResolveCallerSpacePermByID(ctx, sp.ID, sp.OrgID, caller)
					if pErr == nil && perm != "" {
						l1Perm = perm
					} else if isAdmin && caller.UserID != "" {
						l1Perm = kb.ACLPermAdmin
					}
				}
				permBySpace[h.SpaceID] = l1Perm
			}
			if _, aclErr := s.KBVFS.EnforcePathACL(ctx, h.SpaceID, relPath, false, caller, l1Perm, kb.ACLPermRead); aclErr != nil {
				continue
			}
		}

		entityID := fileID
		if entityID == "" {
			entityID = h.ChunkID
		}
		if _, dup := seenDoc[h.SpaceID+":"+entityID]; dup {
			continue
		}
		seenDoc[h.SpaceID+":"+entityID] = struct{}{}

		title := strings.TrimSpace(h.HeadingPath)
		if relPath != "" {
			if base := filepath.Base(relPath); base != "" && base != "." {
				title = base
			}
		}
		if title == "" {
			title = entityID
		}

		uri := fmt.Sprintf("fdb://%s/kb/doc/%s", sp.Slug, entityID)
		meta := map[string]any{
			"rel_path":        relPath,
			"source_provider": h.SourceProvider,
			"source_kind":     h.SourceKind,
		}
		items = append(items, ContextRefItem{
			ID:        "kb:" + entityID,
			EntityID:  entityID,
			Kind:      "kb_doc",
			Label:     title,
			Title:     title,
			URI:       uri,
			SpaceID:   sp.ID,
			SpaceSlug: sp.Slug,
			Snippet:   providers.TruncateSnippet(h.Snippet, 200),
			Metadata:  meta,
		})
	}
	return items
}

func (s *ContextRefSearchService) searchTableRefs(
	ctx context.Context,
	orgID string,
	spaces []storage.Space,
	q string,
	limit int,
	wantTables bool,
	wantRecords bool,
	canSensitive bool,
) []ContextRefItem {
	spaceIDs := make([]string, 0, len(spaces))
	spaceByID := make(map[string]storage.Space, len(spaces))
	for _, sp := range spaces {
		spaceIDs = append(spaceIDs, sp.ID)
		spaceByID[sp.ID] = sp
	}
	qLower := strings.ToLower(q)
	items := make([]ContextRefItem, 0, limit)

	if wantTables {
		filter := tables.ListTablesFilter{OrgID: orgID}
		if len(spaceIDs) == 1 {
			filter.SpaceID = spaceIDs[0]
		}
		if tbls, err := s.Tables.ListTables(ctx, filter); err == nil {
			added := 0
			for _, t := range tbls {
				if added >= limit {
					break
				}
				sp, allowed := spaceByID[t.SpaceID]
				if !allowed {
					continue
				}
				if qLower != "" && !providers.MatchesAny(qLower, t.Name, t.Slug, t.Description) {
					continue
				}
				uri := fmt.Sprintf("fdb://%s/tables/table/%s", sp.Slug, t.ID)
				items = append(items, ContextRefItem{
					ID:        "table:" + t.ID,
					EntityID:  t.ID,
					Kind:      "table",
					Label:     t.Name,
					Title:     t.Name,
					URI:       uri,
					SpaceID:   sp.ID,
					SpaceSlug: sp.Slug,
					Snippet:   providers.TruncateSnippet(t.Description, 180),
					Metadata: map[string]any{
						"slug": t.Slug,
					},
				})
				added++
			}
		}
	}

	if wantRecords && q != "" {
		// canSensitive is ALWAYS false when channel_visibility is public.
		if recHits, err := s.Tables.SearchRecords(ctx, spaceIDs, q, limit, canSensitive); err == nil {
			for _, h := range recHits {
				sp, allowed := spaceByID[h.SpaceID]
				if !allowed {
					continue
				}
				snippet := providers.SummarizeRecordData(h.Data, 180)
				if !canSensitive && !strings.Contains(strings.ToLower(snippet), qLower) {
					continue
				}
				title := fmt.Sprintf("%s #%d", h.TableName, h.AutoNumber)
				uri := fmt.Sprintf("fdb://%s/tables/record/%s/%s", sp.Slug, h.TableID, h.RecordID)
				items = append(items, ContextRefItem{
					ID:                     "record:" + h.RecordID,
					EntityID:               h.RecordID,
					Kind:                   "table_record",
					Label:                  title,
					Title:                  title,
					URI:                    uri,
					SpaceID:                sp.ID,
					SpaceSlug:              sp.Slug,
					Snippet:                snippet,
					RestrictedFieldsMasked: !canSensitive,
					Metadata: map[string]any{
						"table_id":    h.TableID,
						"table_slug":  h.TableSlug,
						"auto_number": h.AutoNumber,
					},
				})
			}
		}
	}

	return items
}

func (s *ContextRefSearchService) searchOntologyRefs(
	ctx context.Context,
	spaces []storage.Space,
	principal extsdk.Principal,
	q string,
	limit int,
	wantTypes bool,
	wantObjs bool,
) []ContextRefItem {
	qLower := strings.ToLower(q)
	items := make([]ContextRefItem, 0, limit)
	typeAdded := 0
	objAdded := 0

	for _, sp := range spaces {
		schemas, err := s.Ontology.ListSchemas(ctx, sp.ID)
		if err != nil || len(schemas) == 0 {
			continue
		}
		for _, rec := range schemas {
			for _, objDef := range rec.Effective.ObjectTypes {
				if wantTypes && typeAdded < limit {
					displayName := resolveOntologyDisplayName(objDef)
					if qLower == "" || providers.MatchesAny(qLower, objDef.ID, displayName, rec.Namespace) {
						uri := fmt.Sprintf("fdb://%s/ontology/type/%s", sp.Slug, objDef.ID)
						items = append(items, ContextRefItem{
							ID:        "ont_type:" + rec.Namespace + ":" + objDef.ID,
							EntityID:  objDef.ID,
							Kind:      "ontology_type",
							Label:     displayName,
							Title:     displayName,
							URI:       uri,
							SpaceID:   sp.ID,
							SpaceSlug: sp.Slug,
							Snippet:   rec.Namespace + "." + objDef.ID,
							Metadata: map[string]any{
								"namespace":   rec.Namespace,
								"object_type": objDef.ID,
							},
						})
						typeAdded++
					}
				}

				if wantObjs && objAdded < limit {
					qRes, qErr := s.Ontology.QueryObjects(ctx, sp.ID, sp.Slug, principal, ontology.QueryObjectsInput{
						Namespace:  rec.Namespace,
						ObjectType: objDef.ID,
						Limit:      limit,
					})
					if qErr != nil || qRes == nil {
						continue
					}
					for _, inst := range qRes.Items {
						if objAdded >= limit {
							break
						}
						// Match keyword ONLY against post-PSP visible title and unmasked properties.
						if qLower != "" && !matchesOntologyInstance(qLower, inst) {
							continue
						}
						masked := len(inst.MaskedProperties) > 0
						uri := fmt.Sprintf("fdb://%s/ontology/object/%s/%s", sp.Slug, objDef.ID, inst.ID)
						title := strings.TrimSpace(inst.Title)
						if title == "" {
							title = inst.ID
						}
						items = append(items, ContextRefItem{
							ID:                     "ont_obj:" + rec.Namespace + ":" + objDef.ID + ":" + inst.ID,
							EntityID:               inst.ID,
							Kind:                   "ontology_obj",
							Label:                  title,
							Title:                  title,
							URI:                    uri,
							SpaceID:                sp.ID,
							SpaceSlug:              sp.Slug,
							Snippet:                providers.SummarizeRecordData(inst.Properties, 180),
							RestrictedFieldsMasked: masked,
							Metadata: map[string]any{
								"namespace":         rec.Namespace,
								"object_type":       objDef.ID,
								"masked_properties": inst.MaskedProperties,
							},
						})
						objAdded++
					}
				}
			}
		}
	}

	return items
}

func (s *ContextRefSearchService) searchSkillRefs(
	ctx context.Context,
	orgID string,
	primarySpace storage.Space,
	q string,
	limit int,
) []ContextRefItem {
	skills, err := s.DevStudio.ListSkills(ctx, devstudio.ListSkillsFilter{
		OrgID:       orgID,
		SpaceID:     primarySpace.ID,
		EnabledOnly: true,
		Limit:       limit * 2,
	})
	if err != nil || len(skills) == 0 {
		return nil
	}
	qLower := strings.ToLower(q)
	items := make([]ContextRefItem, 0, min(len(skills), limit))
	for _, sk := range skills {
		if len(items) >= limit {
			break
		}
		if qLower != "" && !providers.MatchesAny(qLower, sk.Name, sk.Slug, sk.Description) {
			continue
		}
		uri := fmt.Sprintf("fdb://%s/skills/skill/%s", primarySpace.Slug, sk.Slug)
		title := strings.TrimSpace(sk.Name)
		if title == "" {
			title = sk.Slug
		}
		items = append(items, ContextRefItem{
			ID:        "skill:" + sk.ID,
			EntityID:  sk.Slug,
			Kind:      "skill",
			Label:     title,
			Title:     title,
			URI:       uri,
			SpaceID:   primarySpace.ID,
			SpaceSlug: primarySpace.Slug,
			Snippet:   providers.TruncateSnippet(sk.Description, 180),
			Metadata: map[string]any{
				"slug":    sk.Slug,
				"version": sk.Version,
			},
		})
	}
	return items
}

func (s *ContextRefSearchService) searchCapabilityRefs(
	ctx context.Context,
	orgID string,
	primarySpace storage.Space,
	principal extsdk.Principal,
	q string,
	limit int,
	enabledKinds map[string]bool,
) []ContextRefItem {
	qLower := strings.ToLower(q)
	items := make([]ContextRefItem, 0, limit)

	toolReg := s.ToolRegistry
	if toolReg == nil && s.Container != nil {
		toolReg = s.Container.Tools()
	}

	if enabledKinds["mcp"] && toolReg != nil {
		specs := toolReg.ListVisible(ctx, principal)
		added := 0
		for _, sp := range specs {
			if added >= limit {
				break
			}
			if qLower != "" && !providers.MatchesAny(qLower, sp.Name, sp.Title, sp.Description, sp.PluginSlug) {
				continue
			}
			title := strings.TrimSpace(sp.Title)
			if title == "" {
				title = sp.Name
			}
			uri := fmt.Sprintf("fdb://%s/mcp/tool/%s", primarySpace.Slug, sp.Name)
			items = append(items, ContextRefItem{
				ID:        "mcp:" + sp.Name,
				EntityID:  sp.Name,
				Kind:      "mcp",
				Label:     title,
				Title:     title,
				URI:       uri,
				SpaceID:   primarySpace.ID,
				SpaceSlug: primarySpace.Slug,
				Snippet:   providers.TruncateSnippet(sp.Description, 180),
				Metadata: map[string]any{
					"plugin_slug": sp.PluginSlug,
					"read_only":   sp.ReadOnly,
				},
			})
			added++
		}
	}

	if enabledKinds["mcp"] && s.DevStudio != nil {
		if srvs, err := s.DevStudio.ListMCPServers(ctx, devstudio.ListMCPServersFilter{
			OrgID:       orgID,
			SpaceID:     primarySpace.ID,
			EnabledOnly: true,
			Limit:       limit,
		}); err == nil {
			for _, srv := range srvs {
				if qLower != "" && !providers.MatchesAny(qLower, srv.Name, srv.Slug) {
					continue
				}
				title := strings.TrimSpace(srv.Name)
				if title == "" {
					title = srv.Slug
				}
				uri := fmt.Sprintf("fdb://%s/mcp/tool/%s", primarySpace.Slug, srv.Slug)
				items = append(items, ContextRefItem{
					ID:        "mcp_srv:" + srv.ID,
					EntityID:  srv.Slug,
					Kind:      "mcp",
					Label:     title,
					Title:     title,
					URI:       uri,
					SpaceID:   primarySpace.ID,
					SpaceSlug: primarySpace.Slug,
					Snippet:   srv.Transport,
					Metadata: map[string]any{
						"server_id": srv.ID,
						"transport": srv.Transport,
					},
				})
			}
		}
	}

	if (enabledKinds["plugin"] || enabledKinds["command"] || enabledKinds["agent"]) && s.ExtRegistry != nil {
		entries := s.ExtRegistry.List()
		added := 0
		for _, entry := range entries {
			if added >= limit {
				break
			}
			name := entry.Slug
			desc := ""
			if entry.Manifest != nil {
				if n := entry.Manifest.Name["zh"]; n != "" {
					name = n
				} else if n := entry.Manifest.Name["en"]; n != "" {
					name = n
				}
				if d := entry.Manifest.Description["zh"]; d != "" {
					desc = d
				} else if d := entry.Manifest.Description["en"]; d != "" {
					desc = d
				}
			}
			if qLower != "" && !providers.MatchesAny(qLower, entry.Slug, name, desc) {
				continue
			}
			if enabledKinds["plugin"] {
				uri := fmt.Sprintf("fdb://%s/ext/plugin/%s", primarySpace.Slug, entry.Slug)
				items = append(items, ContextRefItem{
					ID:        "plugin:" + entry.Slug,
					EntityID:  entry.Slug,
					Kind:      "plugin",
					Label:     name,
					Title:     name,
					URI:       uri,
					SpaceID:   primarySpace.ID,
					SpaceSlug: primarySpace.Slug,
					Snippet:   providers.TruncateSnippet(desc, 180),
					Metadata: map[string]any{
						"version": entry.Version,
					},
				})
				added++
			}
		}
	}

	return items
}

func buildEnabledKindsSet(kinds []string) map[string]bool {
	all := map[string]bool{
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
	if len(kinds) == 0 {
		return all
	}
	selected := make(map[string]bool, len(kinds))
	for _, k := range kinds {
		norm := strings.ToLower(strings.TrimSpace(k))
		if all[norm] {
			selected[norm] = true
		}
	}
	if len(selected) == 0 {
		return all
	}
	return selected
}

func buildPrivateCallerPrincipals(spaces []storage.Space, orgID string, caller kb.CallerIdentity) []string {
	seen := make(map[string]struct{}, len(spaces)+4)
	out := make([]string, 0, len(spaces)+4)
	add := func(tok string) {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			return
		}
		if _, dup := seen[tok]; !dup {
			seen[tok] = struct{}{}
			out = append(out, tok)
		}
	}
	for _, sp := range spaces {
		if strings.TrimSpace(sp.ID) != "" {
			add("space:" + sp.ID)
		}
	}
	if uid := strings.TrimSpace(caller.UserID); uid != "" {
		add(extsdk.PrincipalPrefixUser + uid)
		if effOrg := strings.TrimSpace(orgID); effOrg != "" {
			add(extsdk.PrincipalPrefixOrg + effOrg)
		}
	}
	if did := strings.TrimSpace(caller.DepartmentID); did != "" {
		add(extsdk.PrincipalPrefixDept + did)
	}
	if role := strings.TrimSpace(caller.Role); role != "" {
		add("role:" + role)
	}
	return out
}

func anchorAllowsPrincipals(sourceProvider string, anchor map[string]any, callerPrincipals []string) bool {
	prov := strings.ToLower(strings.TrimSpace(sourceProvider))
	isVFS := prov == "" || prov == kb.SourceProviderVFS || prov == "kb"
	if anchor == nil {
		return isVFS
	}
	raw, exists := anchor["allowed_principals"]
	if !exists || raw == nil {
		return isVFS
	}
	set := make(map[string]struct{}, len(callerPrincipals))
	for _, p := range callerPrincipals {
		set[strings.TrimSpace(p)] = struct{}{}
	}
	switch vals := raw.(type) {
	case []string:
		if len(vals) == 0 {
			return false
		}
		for _, v := range vals {
			t := strings.TrimSpace(v)
			if t == "*" {
				return true
			}
			if _, ok := set[t]; ok {
				return true
			}
		}
		return false
	case []any:
		if len(vals) == 0 {
			return false
		}
		for _, item := range vals {
			if s, ok := item.(string); ok {
				t := strings.TrimSpace(s)
				if t == "*" {
					return true
				}
				if _, ok := set[t]; ok {
					return true
				}
			}
		}
		return false
	default:
		return false
	}
}

func resolveOntologyDisplayName(objDef extsdk.ObjectTypeDef) string {
	if objDef.DisplayName != nil {
		if v := strings.TrimSpace(objDef.DisplayName["zh"]); v != "" {
			return v
		}
		if v := strings.TrimSpace(objDef.DisplayName["en"]); v != "" {
			return v
		}
	}
	return objDef.ID
}

func matchesOntologyInstance(qLower string, inst ontology.ObjectInstance) bool {
	if strings.Contains(strings.ToLower(inst.Title), qLower) || strings.Contains(strings.ToLower(inst.ID), qLower) {
		return true
	}
	for _, v := range inst.Properties {
		if v == nil {
			continue
		}
		if strings.Contains(strings.ToLower(fmt.Sprint(v)), qLower) {
			return true
		}
	}
	return false
}
