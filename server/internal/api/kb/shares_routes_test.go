package kb

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	modkb "github.com/fdbase/fdbase/server/internal/modules/kb"
)

type fakeShareLinkService struct {
	mu      sync.Mutex
	links   map[string]*modkb.ShareResolvedLink // token -> link
	byID    map[string]*modkb.ShareResolvedLink // id -> link
	files   map[string]*modkb.PublicShareFilePayload
	revoked map[string]bool
	nextSeq int
}

func newFakeShareLinkService() *fakeShareLinkService {
	return &fakeShareLinkService{
		links:   make(map[string]*modkb.ShareResolvedLink),
		byID:    make(map[string]*modkb.ShareResolvedLink),
		files:   make(map[string]*modkb.PublicShareFilePayload),
		revoked: make(map[string]bool),
	}
}

func (f *fakeShareLinkService) CreateShareLink(
	_ context.Context,
	spaceSlug string,
	in modkb.CreateShareLinkInput,
	_ modkb.CallerIdentity,
	_ string,
) (*modkb.CreateShareLinkResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextSeq++
	id := "00000000-0000-0000-0000-00000000000" + string(rune('0'+f.nextSeq))
	token := "tok_random_32b_secret_" + id
	var pwHash string
	if in.Password != "" {
		h, err := bcrypt.GenerateFromPassword([]byte(in.Password), bcrypt.MinCost)
		if err != nil {
			return nil, err
		}
		pwHash = string(h)
	}
	allowDL := true
	if in.AllowDownload != nil {
		allowDL = *in.AllowDownload
	}
	pubOnly := true
	if in.PublishedOnly != nil {
		pubOnly = *in.PublishedOnly
	}
	resolved := &modkb.ShareResolvedLink{
		ID:              id,
		OrgID:           "secret-org-uuid-9999",
		SpaceID:         "secret-space-uuid-8888",
		SpaceSlug:       spaceSlug,
		TargetType:      in.TargetType,
		TargetID:        "secret-target-uuid-7777",
		TargetPath:      in.TargetPath,
		Title:           in.Title,
		Label:           in.Label,
		HasPassword:     pwHash != "",
		PasswordHash:    pwHash,
		PasswordVersion: 1,
		PublishedOnly:   pubOnly,
		AllowDownload:   allowDL,
		WatermarkText:   in.WatermarkText,
		MaxViews:        in.MaxViews,
	}
	f.links[token] = resolved
	f.byID[id] = resolved

	return &modkb.CreateShareLinkResult{
		Token: token,
		Share: modkb.ShareLink{
			ID:            id,
			SpaceSlug:     spaceSlug,
			TargetType:    in.TargetType,
			TargetID:      resolved.TargetID,
			TargetPath:    in.TargetPath,
			Title:         in.Title,
			Label:         in.Label,
			HasPassword:   resolved.HasPassword,
			PublishedOnly: pubOnly,
			AllowDownload: allowDL,
			Watermark: modkb.ShareWatermark{
				Enabled: strings.TrimSpace(in.WatermarkText) != "",
				Text:    strings.TrimSpace(in.WatermarkText),
			},
			MaxViews:  in.MaxViews,
			Status:    modkb.ShareStatusActive,
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC(),
		},
	}, nil
}

func (f *fakeShareLinkService) ListShareLinks(_ context.Context, spaceSlug string) (*modkb.ListShareLinksResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	items := make([]modkb.ShareLink, 0, len(f.byID))
	for _, l := range f.byID {
		if l.SpaceSlug != spaceSlug {
			continue
		}
		status := modkb.ShareStatusActive
		if f.revoked[l.ID] {
			status = modkb.ShareStatusRevoked
		}
		items = append(items, modkb.ShareLink{
			ID:            l.ID,
			SpaceSlug:     l.SpaceSlug,
			TargetType:    l.TargetType,
			TargetID:      l.TargetID,
			TargetPath:    l.TargetPath,
			Title:         l.Title,
			HasPassword:   l.HasPassword,
			AllowDownload: l.AllowDownload,
			Status:        status,
		})
	}
	return &modkb.ListShareLinksResult{Items: items}, nil
}

func (f *fakeShareLinkService) RevokeShareLink(_ context.Context, _ string, linkID string, _ modkb.CallerIdentity, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.byID[linkID]; !ok {
		return modkb.ErrShareLinkNotFound
	}
	f.revoked[linkID] = true
	return nil
}

func (f *fakeShareLinkService) ResolveShareLinkByToken(_ context.Context, rawToken string) (*modkb.ShareResolvedLink, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l, ok := f.links[rawToken]
	if !ok {
		return nil, modkb.ErrShareLinkNotFound
	}
	if f.revoked[l.ID] {
		return nil, modkb.ErrShareLinkGone
	}
	if l.MaxViews != nil && l.ViewCount >= *l.MaxViews {
		return nil, modkb.ErrShareLinkGone
	}
	cp := *l
	return &cp, nil
}

func (f *fakeShareLinkService) ConsumeShareLinkView(_ context.Context, linkID string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l, ok := f.byID[linkID]
	if !ok {
		return 0, modkb.ErrShareLinkNotFound
	}
	if f.revoked[linkID] {
		return 0, modkb.ErrShareLinkGone
	}
	if l.MaxViews != nil && l.ViewCount >= *l.MaxViews {
		return 0, modkb.ErrShareLinkGone
	}
	l.ViewCount++
	return l.ViewCount, nil
}

func (f *fakeShareLinkService) ReadShareFile(_ context.Context, link *modkb.ShareResolvedLink, requestedRelPath string) (*modkb.PublicShareFilePayload, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := link.TargetPath
	if requestedRelPath != "" {
		key = requestedRelPath
	}
	p, ok := f.files[key]
	if !ok {
		return nil, modkb.ErrShareTargetNotFound
	}
	cp := *p
	cp.AllowDownload = link.AllowDownload
	return &cp, nil
}

func (f *fakeShareLinkService) BuildPublicShareMeta(_ context.Context, link *modkb.ShareResolvedLink, unlocked bool) (*modkb.PublicShareMeta, error) {
	meta := &modkb.PublicShareMeta{
		TargetType:    link.TargetType,
		Title:         link.Title,
		Label:         link.Label,
		HasPassword:   link.HasPassword,
		Unlocked:      unlocked,
		AllowDownload: link.AllowDownload,
		Watermark: modkb.ShareWatermark{
			Enabled: strings.TrimSpace(link.WatermarkText) != "",
			Text:    strings.TrimSpace(link.WatermarkText),
		},
		MaxViews:  link.MaxViews,
		ViewCount: link.ViewCount,
	}
	if unlocked {
		if p, ok := f.files[link.TargetPath]; ok {
			meta.FileName = p.FileName
			meta.MimeType = p.MimeType
			meta.SizeBytes = p.SizeBytes
			meta.IsText = p.IsText
			if p.IsText {
				meta.Content = string(p.Bytes)
			}
		}
	}
	return meta, nil
}

func TestShareLinkRoutes_CRUDAndZeroLeak(t *testing.T) {
	svc := newFakeShareLinkService()
	svc.files["docs/handbook.md"] = &modkb.PublicShareFilePayload{
		FileName:  "handbook.md",
		RelPath:   "handbook.md",
		MimeType:  "text/markdown; charset=utf-8",
		SizeBytes: 18,
		Bytes:     []byte("# Public Handbook\n"),
		IsText:    true,
	}

	mux := http.NewServeMux()
	RegisterShareLinkRoutes(mux, ShareLinkRoutesConfig{Service: svc})

	// 1. POST /api/v1/spaces/{slug}/shares
	body := `{"target_type":"file","target_path":"docs/handbook.md","title":"Handbook","watermark_text":"INTERNAL-REVIEW"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/spaces/eng/shares", strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d: %s", rec.Code, rec.Body.String())
	}
	var created modkb.CreateShareLinkResult
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	if created.Token == "" || created.Share.ID == "" {
		t.Fatalf("expected token and share id, got %+v", created)
	}

	// 2. GET /api/v1/spaces/{slug}/shares
	req = httptest.NewRequest(http.MethodGet, "/api/v1/spaces/eng/shares", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec.Code)
	}

	// 3. GET /api/v1/public/shares/{token} — verify zero internal ID/path leak.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/public/shares/"+created.Token, nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on public share, got %d: %s", rec.Code, rec.Body.String())
	}
	rawJSON := rec.Body.String()
	for _, forbidden := range []string{"org_id", "user_id", "mount_path", "secret-org-uuid", "secret-space-uuid", "secret-target-uuid"} {
		if strings.Contains(rawJSON, forbidden) {
			t.Fatalf("ZERO-LEAK VIOLATION: public share response leaked %q: %s", forbidden, rawJSON)
		}
	}
	if !strings.Contains(rawJSON, "INTERNAL-REVIEW") || !strings.Contains(rawJSON, "# Public Handbook") {
		t.Fatalf("expected watermark and preview content in public share response: %s", rawJSON)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options: nosniff")
	}

	// 4. DELETE /api/v1/spaces/{slug}/shares/{id} -> subsequent GET returns 410 GONE.
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/spaces/eng/shares/"+created.Share.ID, nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on delete/revoke, got %d: %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/public/shares/"+created.Token, nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusGone {
		t.Fatalf("expected 410 Gone after revoke, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestShareLinkRoutes_PasswordVerifyAndRateLimit(t *testing.T) {
	svc := newFakeShareLinkService()
	svc.files["secret.md"] = &modkb.PublicShareFilePayload{
		FileName:  "secret.md",
		RelPath:   "secret.md",
		MimeType:  "text/markdown; charset=utf-8",
		SizeBytes: 14,
		Bytes:     []byte("LOCKED_CONTENT"),
		IsText:    true,
	}

	fixedNow := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	mux := http.NewServeMux()
	RegisterShareLinkRoutes(mux, ShareLinkRoutesConfig{
		Service: svc,
		Limiter: modkb.NewSharePasswordRateLimiter(5*time.Minute, 5*time.Minute, 3, 100),
		Now:     func() time.Time { return fixedNow },
	})

	created, err := svc.CreateShareLink(context.Background(), "eng", modkb.CreateShareLinkInput{
		TargetType: modkb.ShareTargetFile,
		TargetPath: "secret.md",
		Title:      "Protected Doc",
		Password:   "OpenSesame!9",
	}, modkb.CallerIdentity{}, modkb.ACLPermAdmin)
	if err != nil {
		t.Fatalf("create share: %v", err)
	}

	// Locked GET returns metadata with unlocked=false and NO content.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/public/shares/"+created.Token, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 metadata for locked share, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "LOCKED_CONTENT") {
		t.Fatalf("locked share leaked content before verification")
	}

	// Locked raw download returns 401.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/public/shares/"+created.Token+"?download=1", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on locked download, got %d", rec.Code)
	}

	// 2 wrong passwords -> 401, 3rd wrong password -> 429 with Retry-After.
	for attempt := 1; attempt <= 3; attempt++ {
		req = httptest.NewRequest(http.MethodPost, "/api/v1/public/shares/"+created.Token+"/verify", strings.NewReader(`{"password":"wrong"}`))
		req.RemoteAddr = "198.51.100.42:12345"
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if attempt < 3 && rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401, got %d", attempt, rec.Code)
		}
		if attempt == 3 {
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
				t.Fatalf("attempt 3: expected 429 + Retry-After, got status=%d retry=%q", rec.Code, rec.Header().Get("Retry-After"))
			}
		}
	}

	// Independent IP verifies successfully and receives HttpOnly Secure cookie.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/public/shares/"+created.Token+"/verify", strings.NewReader(`{"password":"OpenSesame!9"}`))
	req.RemoteAddr = "198.51.100.99:54321"
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid verify, got %d: %s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != ShareUnlockCookieName || !cookies[0].HttpOnly || !cookies[0].Secure {
		t.Fatalf("expected HttpOnly Secure %s cookie, got %+v", ShareUnlockCookieName, cookies)
	}

	// Subsequent GET with cookie unlocks content.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/public/shares/"+created.Token, nil)
	req.AddCookie(cookies[0])
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "LOCKED_CONTENT") {
		t.Fatalf("expected unlocked content with cookie, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestShareLinkRoutes_UnsafeInlineMIMEAndAllowDownloadFalse(t *testing.T) {
	svc := newFakeShareLinkService()
	unsafeCases := []struct {
		filename string
		mimeType string
		body     []byte
	}{
		{"page.html", "text/html; charset=utf-8", []byte("<script>alert(1)</script>")},
		{"page.htm", "text/html", []byte("<html></html>")},
		{"vector.svg", "image/svg+xml", []byte("<svg onload=alert(1)></svg>")},
		{"feed.xml", "application/xml", []byte("<root/>")},
		{"bundle.js", "application/javascript", []byte("alert(1)")},
		{"archive.bin", "application/octet-stream", []byte{0x01, 0x02, 0x03}},
	}

	mux := http.NewServeMux()
	RegisterShareLinkRoutes(mux, ShareLinkRoutesConfig{Service: svc})

	for _, tc := range unsafeCases {
		svc.files[tc.filename] = &modkb.PublicShareFilePayload{
			FileName:  tc.filename,
			RelPath:   tc.filename,
			MimeType:  tc.mimeType,
			SizeBytes: int64(len(tc.body)),
			Bytes:     tc.body,
			IsText:    false,
		}
		allowDL := true
		created, err := svc.CreateShareLink(context.Background(), "eng", modkb.CreateShareLinkInput{
			TargetType:    modkb.ShareTargetFile,
			TargetPath:    tc.filename,
			AllowDownload: &allowDL,
		}, modkb.CallerIdentity{}, modkb.ACLPermAdmin)
		if err != nil {
			t.Fatalf("create share %s: %v", tc.filename, err)
		}

		req := httptest.NewRequest(http.MethodGet, "/api/v1/public/shares/"+created.Token+"?download=1", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d", tc.filename, rec.Code)
		}
		if disp := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(disp, "attachment;") {
			t.Fatalf("%s: expected Content-Disposition: attachment, got %q", tc.filename, disp)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); csp != "default-src 'none'; sandbox" {
			t.Fatalf("%s: expected sandbox CSP, got %q", tc.filename, csp)
		}
		if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
			t.Fatalf("%s: expected nosniff, got %q", tc.filename, nosniff)
		}
		if !bytes.Equal(rec.Body.Bytes(), tc.body) {
			t.Fatalf("%s: body mismatch", tc.filename)
		}
	}

	// When allow_download=false, raw attachment stream MUST be blocked with 403.
	allowFalse := false
	noDL, err := svc.CreateShareLink(context.Background(), "eng", modkb.CreateShareLinkInput{
		TargetType:    modkb.ShareTargetFile,
		TargetPath:    "page.html",
		AllowDownload: &allowFalse,
	}, modkb.CallerIdentity{}, modkb.ACLPermAdmin)
	if err != nil {
		t.Fatalf("create no-download share: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/public/shares/"+noDL.Token+"?download=1", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden when allow_download=false on ?download=1, got %d: %s", rec.Code, rec.Body.String())
	}

	// Max views exhaustion -> 410 GONE.
	max1 := 1
	oneShot, err := svc.CreateShareLink(context.Background(), "eng", modkb.CreateShareLinkInput{
		TargetType: modkb.ShareTargetFile,
		TargetPath: "page.html",
		MaxViews:   &max1,
	}, modkb.CallerIdentity{}, modkb.ACLPermAdmin)
	if err != nil {
		t.Fatalf("create one-shot share: %v", err)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/v1/public/shares/"+oneShot.Token, nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected first view 200 OK, got %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/v1/public/shares/"+oneShot.Token, nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusGone {
		t.Fatalf("expected second view 410 Gone after max_views=1, got %d: %s", rec.Code, rec.Body.String())
	}
}
