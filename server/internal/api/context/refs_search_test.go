package contextapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"

	"github.com/fdbase/fdbase/server/internal/core/auth"
	"github.com/fdbase/fdbase/server/internal/storage"
	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

type stubSpaceStore struct {
	storage.Store
	spaces map[string]storage.Space
}

func (s *stubSpaceStore) GetSpaceBySlug(_ context.Context, _ string, slug string) (storage.Space, error) {
	if sp, ok := s.spaces[slug]; ok {
		return sp, nil
	}
	return storage.Space{}, storage.ErrNotFound
}

type recordedSearchCall struct {
	req       RefSearchRequest
	authP     auth.Principal
	hasAuthP  bool
	extP      extsdk.Principal
	hasExtP   bool
}

type stubRefSearchService struct {
	calls []recordedSearchCall
}

func (s *stubRefSearchService) SearchRefs(ctx context.Context, req RefSearchRequest) (*RefSearchResponse, error) {
	authP, hasAuthP := auth.PrincipalFromContext(ctx)
	extP, hasExtP := extsdk.PrincipalFromContext(ctx)
	s.calls = append(s.calls, recordedSearchCall{
		req:      req,
		authP:    authP,
		hasAuthP: hasAuthP,
		extP:     extP,
		hasExtP:  hasExtP,
	})

	isPublic := req.ChannelVisibility == ChannelVisibilityPublic || extP.IsPublicChannelPrincipal() || (hasAuthP && authP.IsPublicChannelPrincipal())
	items := []ContextRefItem{
		{
			ID:        "kb:pub-doc-1",
			EntityID:  "pub-doc-1",
			Kind:      "kb_doc",
			Label:     "Engineering Handbook (secret-safe summary)",
			Title:     "Engineering Handbook (secret-safe summary)",
			URI:       "fdb://eng/kb/doc/pub-doc-1",
			SpaceID:   req.SpaceID,
			SpaceSlug: req.SpaceSlug,
			Snippet:   "Public space handbook visible to all space members",
		},
		{
			ID:                     "ont_obj:crm:customer:cust-public-1",
			EntityID:               "cust-public-1",
			Kind:                   "ontology_obj",
			Label:                  "Acme Corp",
			Title:                  "Acme Corp",
			URI:                    "fdb://eng/ontology/object/customer/cust-public-1",
			SpaceID:                req.SpaceID,
			SpaceSlug:              req.SpaceSlug,
			Snippet:                "tier=enterprise",
			RestrictedFieldsMasked: isPublic,
			Metadata: map[string]any{
				"namespace":   "crm",
				"object_type": "customer",
			},
		},
	}

	if !isPublic {
		items = append(items,
			ContextRefItem{
				ID:        "kb:priv-doc-1",
				EntityID:  "priv-doc-1",
				Kind:      "kb_doc",
				Label:     "Executive Secret Compensation Plan",
				Title:     "Executive Secret Compensation Plan",
				URI:       "fdb://eng/kb/doc/priv-doc-1",
				SpaceID:   req.SpaceID,
				SpaceSlug: req.SpaceSlug,
				Snippet:   "Confidential secret comp band for owner-1 only",
			},
			ContextRefItem{
				ID:                     "ont_obj:hr:salary:sal-priv-1",
				EntityID:               "sal-priv-1",
				Kind:                   "ontology_obj",
				Label:                  "CEO Secret Salary Record",
				Title:                  "CEO Secret Salary Record",
				URI:                    "fdb://eng/ontology/object/salary/sal-priv-1",
				SpaceID:                req.SpaceID,
				SpaceSlug:              req.SpaceSlug,
				Snippet:                "secret_salary=500000",
				RestrictedFieldsMasked: false,
			},
		)
	}

	var principals []string
	if isPublic {
		principals = ComputeRefCallerPrincipals(req.SpaceID, extP.UserID, ChannelVisibilityPublic, []string{"user:should-never-leak"})
	} else {
		principals = ComputeRefCallerPrincipals(req.SpaceID, extP.UserID, ChannelVisibilityPrivate, nil)
	}

	return &RefSearchResponse{
		Query:            req.Query,
		SpaceSlug:        req.SpaceSlug,
		CallerPrincipals: principals,
		Items:            items,
		Total:            len(items),
	}, nil
}

func newTestRouter(h *Handler, injectPrincipal *auth.Principal) http.Handler {
	r := chi.NewRouter()
	if injectPrincipal != nil {
		p := *injectPrincipal
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				next.ServeHTTP(w, req.WithContext(auth.WithPrincipal(req.Context(), p)))
			})
		})
	}
	api := humachi.New(r, huma.DefaultConfig("test", "1.0.0"))
	h.RegisterHuma(api)
	return r
}

func TestComputeRefCallerPrincipals_Decisions20Guard(t *testing.T) {
	extras := []string{"user:owner-1", "dept:exec", "role:owner", "group:board"}

	for _, vis := range []string{"public", "PUBLIC", "space", " SPACE "} {
		got := ComputeRefCallerPrincipals("sp-eng", "owner-1", vis, extras)
		want := []string{"space:sp-eng"}
		if !slices.Equal(got, want) {
			t.Fatalf("visibility=%q: got %v, want strictly %v", vis, got, want)
		}
	}

	if got := ComputeRefCallerPrincipals("", "owner-1", "public", extras); len(got) != 0 {
		t.Fatalf("empty spaceID with public visibility must fail closed, got %v", got)
	}

	priv := ComputeRefCallerPrincipals("sp-eng", "owner-1", "private", []string{"dept:exec", "user:owner-1"})
	wantPriv := []string{"space:sp-eng", "user:owner-1", "dept:exec"}
	if !slices.Equal(priv, wantPriv) {
		t.Fatalf("private visibility: got %v, want %v", priv, wantPriv)
	}
}

func TestNormalizeChannelVisibility(t *testing.T) {
	cases := []struct {
		raw      string
		wantNorm string
		wantPub  bool
		wantErr  bool
	}{
		{"", "private", false, false},
		{"private", "private", false, false},
		{"public", "public", true, false},
		{"space", "public", true, false},
		{"SPACE", "public", true, false},
		{"org", "", false, true},
		{"secret", "", false, true},
	}
	for _, tc := range cases {
		norm, pub, err := NormalizeChannelVisibility(tc.raw)
		if tc.wantErr {
			if err == nil {
				t.Errorf("raw=%q: expected error, got nil", tc.raw)
			}
			continue
		}
		if err != nil {
			t.Errorf("raw=%q: unexpected error: %v", tc.raw, err)
			continue
		}
		if norm != tc.wantNorm || pub != tc.wantPub {
			t.Errorf("raw=%q: got (%q, %v), want (%q, %v)", tc.raw, norm, pub, tc.wantNorm, tc.wantPub)
		}
	}
}

func TestNormalizePrefixedQuery_AndParseKindsCSV(t *testing.T) {
	tests := []struct {
		rawQ      string
		explicit  string
		wantQ     string
		wantKinds []string
	}{
		{"kb:roadmap", "", "roadmap", []string{"kb_doc", "file"}},
		{"table:orders", "", "orders", []string{"table", "table_record"}},
		{"obj:customer", "", "customer", []string{"ontology_obj", "ontology_type"}},
		{"skill:summarize", "", "summarize", []string{"skill"}},
		{"mcp:query", "", "query", []string{"mcp"}},
		{"agent:planner", "", "planner", []string{"agent"}},
		{"kb:roadmap", "kb_doc,table", "roadmap", []string{"kb_doc"}},
		{"plain query", "kb_doc,skill", "plain query", []string{"kb_doc", "skill"}},
	}
	for _, tc := range tests {
		explicit, err := ParseKindsCSV(tc.explicit)
		if err != nil {
			t.Fatalf("ParseKindsCSV(%q) unexpected err: %v", tc.explicit, err)
		}
		q, kinds := NormalizePrefixedQuery(tc.rawQ, explicit)
		if q != tc.wantQ || !slices.Equal(kinds, tc.wantKinds) {
			t.Errorf("rawQ=%q explicit=%q: got (%q, %v), want (%q, %v)", tc.rawQ, tc.explicit, q, kinds, tc.wantQ, tc.wantKinds)
		}
	}

	if _, err := ParseKindsCSV("kb_doc,unknown_kind"); err == nil {
		t.Fatalf("expected error for invalid kind")
	}
}

func TestRefsSearchHandler_PublicChannel_Decisions20HardGate(t *testing.T) {
	store := &stubSpaceStore{
		spaces: map[string]storage.Space{
			"eng": {ID: "sp-eng", OrgID: "org-1", Slug: "eng", Name: "Engineering"},
		},
	}

	for _, role := range []string{auth.RoleOwner, auth.RoleAdmin} {
		for _, visParam := range []string{"public", "space"} {
			t.Run(role+"_"+visParam, func(t *testing.T) {
				svc := &stubRefSearchService{}
				ownerPrincipal := auth.Principal{
					Org:  auth.Organization{ID: "org-1", Name: "Acme"},
					User: auth.User{ID: "user-boss-1", Role: role, Email: "boss@acme.test"},
					Scopes: []string{"*"},
					Attrs: map[string]any{
						"clearance": "top_secret",
					},
				}
				h := &Handler{
					Store:   store,
					Service: svc,
				}
				router := newTestRouter(h, &ownerPrincipal)

				req := httptest.NewRequest(http.MethodGet, "/api/v1/context/refs/search?q=secret&space_slug=eng&channel_visibility="+visParam, nil)
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)

				if rec.Code != http.StatusOK {
					t.Fatalf("status=%d, body=%s", rec.Code, rec.Body.String())
				}

				var resp RefSearchResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
					t.Fatalf("unmarshal response: %v", err)
				}

				if resp.ChannelVisibility != ChannelVisibilityPublic {
					t.Errorf("channel_visibility=%q, want %q", resp.ChannelVisibility, ChannelVisibilityPublic)
				}
				if resp.VisibilityScope != VisibilityScopeSpacePublic {
					t.Errorf("visibility_scope=%q, want %q", resp.VisibilityScope, VisibilityScopeSpacePublic)
				}
				if resp.VisibilityNotice != PublicChannelVisibilityNotice {
					t.Errorf("visibility_notice=%q, want %q", resp.VisibilityNotice, PublicChannelVisibilityNotice)
				}
				if !slices.Equal(resp.CallerPrincipals, []string{"space:sp-eng"}) {
					t.Errorf("caller_principals=%v, want strictly [space:sp-eng]", resp.CallerPrincipals)
				}
				if resp.Total != len(resp.Items) {
					t.Errorf("total=%d != len(items)=%d", resp.Total, len(resp.Items))
				}

				// Verify zero private KB docs, zero private ontology objects, and zero sensitive private fields.
				for _, item := range resp.Items {
					if strings.Contains(item.ID, "priv-") {
						t.Errorf("DECISIONS #20 VIOLATION: private item leaked in public channel: %+v", item)
					}
					if strings.Contains(item.Snippet, "500000") || strings.Contains(strings.ToLower(item.Snippet), "owner-1 only") {
						t.Errorf("DECISIONS #20 VIOLATION: private sensitive field leaked: %+v", item)
					}
					if item.Kind == "ontology_obj" && !item.RestrictedFieldsMasked {
						t.Errorf("expected restricted_fields_masked=true for public channel ontology object: %+v", item)
					}
				}

				// Verify downstream service received strictly downgraded auth.Principal and extsdk.Principal.
				if len(svc.calls) != 1 {
					t.Fatalf("expected 1 service call, got %d", len(svc.calls))
				}
				call := svc.calls[0]
				if !call.hasAuthP || !call.authP.IsPublicChannelPrincipal() {
					t.Errorf("downstream auth.Principal not downgraded to channel_public: %+v", call.authP)
				}
				if call.authP.User.ID != "space:sp-eng" || call.authP.User.Role != auth.RoleChannelPublic {
					t.Errorf("downstream auth.Principal identity=%q role=%q, want space:sp-eng / channel_public", call.authP.User.ID, call.authP.User.Role)
				}
				if _, leaked := call.authP.Attrs["clearance"]; leaked {
					t.Errorf("private caller Attrs leaked into downgraded auth.Principal: %+v", call.authP.Attrs)
				}
				if !call.hasExtP || !call.extP.IsPublicChannelPrincipal() {
					t.Errorf("downstream extsdk.Principal not downgraded to channel_public: %+v", call.extP)
				}
				if call.extP.UserID != "space:sp-eng" || call.extP.Role != extsdk.RoleChannelPublic {
					t.Errorf("downstream extsdk.Principal identity=%q role=%q, want space:sp-eng / channel_public", call.extP.UserID, call.extP.Role)
				}
				if !slices.Equal(call.extP.Scopes, []string{"read"}) {
					t.Errorf("downstream extsdk.Principal scopes=%v, want [read]", call.extP.Scopes)
				}
			})
		}
	}
}

func TestRefsSearchHandler_PrivateChannel_AllowsOwnerPrivateRefs(t *testing.T) {
	store := &stubSpaceStore{
		spaces: map[string]storage.Space{
			"eng": {ID: "sp-eng", OrgID: "org-1", Slug: "eng", Name: "Engineering"},
		},
	}
	svc := &stubRefSearchService{}
	ownerPrincipal := auth.Principal{
		Org:    auth.Organization{ID: "org-1"},
		User:   auth.User{ID: "owner-1", Role: auth.RoleOwner},
		Scopes: []string{"*"},
	}
	router := newTestRouter(&Handler{Store: store, Service: svc}, &ownerPrincipal)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/context/refs/search?q=secret&space_slug=eng&channel_visibility=private", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d, body=%s", rec.Code, rec.Body.String())
	}

	var resp RefSearchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.ChannelVisibility != ChannelVisibilityPrivate {
		t.Errorf("channel_visibility=%q, want private", resp.ChannelVisibility)
	}
	if resp.VisibilityScope != VisibilityScopeCallerPrivate {
		t.Errorf("visibility_scope=%q, want caller_private", resp.VisibilityScope)
	}
	if resp.VisibilityNotice != "" {
		t.Errorf("visibility_notice=%q, want empty", resp.VisibilityNotice)
	}
	if !slices.Contains(resp.CallerPrincipals, "user:owner-1") {
		t.Errorf("expected user:owner-1 in private caller_principals, got %v", resp.CallerPrincipals)
	}

	foundPrivKB := false
	foundPrivOnt := false
	for _, it := range resp.Items {
		if it.ID == "kb:priv-doc-1" {
			foundPrivKB = true
		}
		if it.ID == "ont_obj:hr:salary:sal-priv-1" && !it.RestrictedFieldsMasked {
			foundPrivOnt = true
		}
	}
	if !foundPrivKB || !foundPrivOnt {
		t.Errorf("expected private KB doc and unmasked private ontology object in private channel; foundPrivKB=%v foundPrivOnt=%v", foundPrivKB, foundPrivOnt)
	}
}

func TestRefsSearchHandler_InvalidVisibility_AndLimitClamp(t *testing.T) {
	store := &stubSpaceStore{
		spaces: map[string]storage.Space{
			"eng": {ID: "sp-eng", OrgID: "org-1", Slug: "eng"},
		},
	}
	svc := &stubRefSearchService{}
	router := newTestRouter(&Handler{Store: store, Service: svc}, nil)

	// Invalid channel_visibility -> 400 INVALID_INPUT
	badReq := httptest.NewRequest(http.MethodGet, "/api/v1/context/refs/search?q=test&space_slug=eng&channel_visibility=bogus", nil)
	badRec := httptest.NewRecorder()
	router.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid visibility: status=%d, want 400, body=%s", badRec.Code, badRec.Body.String())
	}
	if !strings.Contains(badRec.Body.String(), "INVALID_INPUT") {
		t.Errorf("expected INVALID_INPUT error code, got %s", badRec.Body.String())
	}

	// Limit clamping to 50 + prefix parsing
	okReq := httptest.NewRequest(http.MethodGet, "/api/v1/context/refs/search?q=kb:roadmap&space_slug=eng&limit=999", nil)
	okRec := httptest.NewRecorder()
	router.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("prefix request failed: status=%d, body=%s", okRec.Code, okRec.Body.String())
	}
	if len(svc.calls) != 1 {
		t.Fatalf("expected 1 call, got %d", len(svc.calls))
	}
	if svc.calls[0].req.Limit != maxRefSearchLimit {
		t.Errorf("limit=%d, want clamped %d", svc.calls[0].req.Limit, maxRefSearchLimit)
	}
	if svc.calls[0].req.Query != "roadmap" || !slices.Equal(svc.calls[0].req.Kinds, []string{"kb_doc", "file"}) {
		t.Errorf("prefix parsing mismatch: query=%q kinds=%v", svc.calls[0].req.Query, svc.calls[0].req.Kinds)
	}
}

func TestRefsSearchHandler_AuthAndSpaceErrors(t *testing.T) {
	store := &stubSpaceStore{
		spaces: map[string]storage.Space{},
	}
	svc := &stubRefSearchService{}

	// Unauthenticated when Auth != nil -> 401
	authRouter := newTestRouter(&Handler{Auth: &auth.Service{}, Store: store, Service: svc}, nil)
	unauthReq := httptest.NewRequest(http.MethodGet, "/api/v1/context/refs/search?q=test&space_slug=eng", nil)
	unauthRec := httptest.NewRecorder()
	authRouter.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: status=%d, want 401, body=%s", unauthRec.Code, unauthRec.Body.String())
	}

	// Missing space -> 404
	noAuthRouter := newTestRouter(&Handler{Store: store, Service: svc}, nil)
	notFoundReq := httptest.NewRequest(http.MethodGet, "/api/v1/context/refs/search?q=test&space_slug=missing", nil)
	notFoundRec := httptest.NewRecorder()
	noAuthRouter.ServeHTTP(notFoundRec, notFoundReq)
	if notFoundRec.Code != http.StatusNotFound {
		t.Fatalf("missing space: status=%d, want 404, body=%s", notFoundRec.Code, notFoundRec.Body.String())
	}
}
