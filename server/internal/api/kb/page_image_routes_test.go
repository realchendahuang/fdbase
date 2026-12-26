package kb_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	apikb "github.com/fdbase/fdbase/server/internal/api/kb"
	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/internal/modules/refinery"
)

type stubRouteVFS struct {
	dataDir string
	files   map[string][]byte
	metas   map[string]*contracts.VFSFileRef
}

func (v *stubRouteVFS) DataDir() string { return v.dataDir }

func (v *stubRouteVFS) ReadVFSFileForRefinery(_ context.Context, spaceSlug, relPath string) ([]byte, *contracts.VFSFileRef, error) {
	key := spaceSlug + ":" + relPath
	data, ok := v.files[key]
	if !ok {
		return nil, nil, errors.New("file not found")
	}
	return data, v.metas[key], nil
}

func (v *stubRouteVFS) LookupVFSFileRefineryMeta(_ context.Context, spaceSlug, relPath string) (*contracts.VFSFileRef, error) {
	key := spaceSlug + ":" + relPath
	meta, ok := v.metas[key]
	if !ok {
		return nil, errors.New("meta not found")
	}
	return meta, nil
}

func (v *stubRouteVFS) MarkVFSFileRefineryQueued(context.Context, string, string, string) error {
	return nil
}
func (v *stubRouteVFS) MarkVFSFileRefineryParsing(context.Context, string, string) error {
	return nil
}
func (v *stubRouteVFS) UpdateVFSFileRefineryResult(context.Context, string, contracts.VFSRefineryStatusUpdate) error {
	return nil
}
func (v *stubRouteVFS) MarkVFSFileRefineryFailed(context.Context, string, string) error {
	return nil
}
func (v *stubRouteVFS) CountVFSRefineryStatuses(context.Context, string) (string, string, contracts.VFSRefineryStatusCounts, error) {
	return "", "", contracts.VFSRefineryStatusCounts{}, nil
}

func testPNGBytes() []byte {
	return []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x01, 0x02}
}

func TestPageImageRoutes_ServeMuxSuccessAndHeaders(t *testing.T) {
	mux := http.NewServeMux()
	wantPNG := testPNGBytes()
	var gotSlug, gotPath string
	var gotPage, gotDPI int

	apikb.RegisterPageImageRoutes(mux, nil, apikb.PageImageProviderFunc(
		func(_ context.Context, spaceSlug, relPath string, page, dpi int) ([]byte, string, error) {
			gotSlug = spaceSlug
			gotPath = relPath
			gotPage = page
			gotDPI = dpi
			return wantPNG, "image/png", nil
		},
	))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/spaces/finance/files/page-image?path=reports/q4.pdf&page=2&dpi=200", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if gotSlug != "finance" || gotPath != "reports/q4.pdf" || gotPage != 2 || gotDPI != 200 {
		t.Fatalf("unexpected args: slug=%q path=%q page=%d dpi=%d", gotSlug, gotPath, gotPage, gotDPI)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("expected Content-Type image/png, got %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "private, max-age=300" {
		t.Fatalf("expected Cache-Control private, max-age=300, got %q", cc)
	}
	if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options nosniff, got %q", nosniff)
	}
	if !bytes.Equal(rec.Body.Bytes(), wantPNG) {
		t.Fatalf("body mismatch")
	}
}

func TestPageImageRoutes_RefineryUnavailableReturns404(t *testing.T) {
	// Case 1: nil provider (ext-refinery uninstalled).
	mux := http.NewServeMux()
	apikb.RegisterPageImageRoutes(mux, nil, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/spaces/eng/files/page-image?path=docs/a.pdf&page=1", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("nil provider: expected 404, got %d", rec.Code)
	}

	// Case 2: real refinery.PageImageService with Enabled=false mounted on chi.Router.
	svc, err := refinery.NewPageImageService(refinery.PageImageConfig{
		Enabled: false,
		VFS:     &stubRouteVFS{dataDir: t.TempDir()},
	})
	if err != nil {
		t.Fatalf("NewPageImageService: %v", err)
	}
	r := chi.NewRouter()
	apikb.RegisterPageImageRoutes(r, nil, apikb.PageImageProviderFunc(
		func(ctx context.Context, spaceSlug, relPath string, page, dpi int) ([]byte, string, error) {
			res, err := svc.RenderPageImage(ctx, refinery.PageImageRequest{
				SpaceSlug: spaceSlug,
				RelPath:   relPath,
				Page:      page,
				DPI:       dpi,
			})
			if err != nil {
				return nil, "", err
			}
			return res.PNG, res.ContentType, nil
		},
	))

	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/spaces/eng/files/page-image?path=docs/a.pdf&page=1&dpi=150", nil)
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("disabled refinery: expected 404, got %d: %s", rec2.Code, rec2.Body.String())
	}
}

func TestPageImageRoutes_ValidationAndACLDenial(t *testing.T) {
	mux := http.NewServeMux()
	apikb.RegisterPageImageRoutes(mux, nil, apikb.PageImageProviderFunc(
		func(_ context.Context, _ string, relPath string, _ int, _ int) ([]byte, string, error) {
			if relPath == "restricted/secret.pdf" {
				return nil, "", apikb.ErrPageImageForbidden
			}
			return testPNGBytes(), "image/png", nil
		},
	))

	cases := []struct {
		name       string
		url        string
		wantStatus int
	}{
		{"missing path", "/api/v1/spaces/eng/files/page-image?page=1", http.StatusBadRequest},
		{"path traversal", "/api/v1/spaces/eng/files/page-image?path=../etc/passwd&page=1", http.StatusBadRequest},
		{"absolute path", "/api/v1/spaces/eng/files/page-image?path=/etc/passwd&page=1", http.StatusBadRequest},
		{"page zero", "/api/v1/spaces/eng/files/page-image?path=a.pdf&page=0", http.StatusBadRequest},
		{"page overflow", "/api/v1/spaces/eng/files/page-image?path=a.pdf&page=501", http.StatusBadRequest},
		{"invalid dpi", "/api/v1/spaces/eng/files/page-image?path=a.pdf&page=1&dpi=300", http.StatusBadRequest},
		{"acl denied", "/api/v1/spaces/eng/files/page-image?path=restricted/secret.pdf&page=1&dpi=72", http.StatusForbidden},
		{"default page and dpi", "/api/v1/spaces/eng/files/page-image?path=docs/ok.pdf", http.StatusOK},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.url, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("%s: expected %d, got %d (%s)", tc.name, tc.wantStatus, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestPageImageRoutes_EndToEndWithRefineryService(t *testing.T) {
	pdf := []byte("%PDF-1.4\n% hello\n%%EOF\n")
	vfs := &stubRouteVFS{
		dataDir: t.TempDir(),
		files:   map[string][]byte{"eng:docs/guide.pdf": pdf},
		metas: map[string]*contracts.VFSFileRef{
			"eng:docs/guide.pdf": {
				SpaceSlug: "eng",
				RelPath:   "docs/guide.pdf",
				MimeType:  "application/pdf",
			},
		},
	}
	svc, err := refinery.NewPageImageService(refinery.PageImageConfig{
		Enabled: true,
		VFS:     vfs,
		RenderFunc: func(_ context.Context, _ []byte, page int, dpi int) ([]byte, error) {
			return testPNGBytes(), nil
		},
	})
	if err != nil {
		t.Fatalf("NewPageImageService: %v", err)
	}

	r := chi.NewRouter()
	apikb.RegisterPageImageRoutes(r, nil, apikb.PageImageProviderFunc(
		func(ctx context.Context, spaceSlug, relPath string, page, dpi int) ([]byte, string, error) {
			res, err := svc.RenderPageImage(ctx, refinery.PageImageRequest{
				SpaceSlug: spaceSlug,
				RelPath:   relPath,
				Page:      page,
				DPI:       dpi,
			})
			if err != nil {
				return nil, "", err
			}
			return res.PNG, res.ContentType, nil
		},
	))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/spaces/eng/files/page-image?path=docs/guide.pdf&page=1&dpi=72", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "private, max-age=300" {
		t.Fatalf("missing Cache-Control header")
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header")
	}
}
