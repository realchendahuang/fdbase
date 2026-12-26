package kb

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/fdbase/fdbase/server/internal/api/httpx"
	"github.com/fdbase/fdbase/server/internal/core/auth"
	modkb "github.com/fdbase/fdbase/server/internal/modules/kb"
)

const (
	pageImageRoutePattern = "/api/v1/spaces/{slug}/files/page-image"
	pageImageDefaultDPI   = 150
	pageImageMaxPages     = 500
)

var (
	// ErrPageImageRefineryUnavailable maps to HTTP 404 when ext-refinery is disabled or uninstalled.
	ErrPageImageRefineryUnavailable = errors.New("kb: refinery page-image rendering unavailable")
	// ErrPageImageOutOfRange maps to HTTP 400 when page is outside valid bounds.
	ErrPageImageOutOfRange = errors.New("kb: page out of range")
	// ErrPageImageInvalidDPI maps to HTTP 400 when dpi is not in {72, 150, 200}.
	ErrPageImageInvalidDPI = errors.New("kb: invalid dpi")
	// ErrPageImageInvalidPath maps to HTTP 400 when path or slug fails sanitization.
	ErrPageImageInvalidPath = errors.New("kb: invalid path")
	// ErrPageImageUnsupportedFormat maps to HTTP 400 when the file is not a PDF.
	ErrPageImageUnsupportedFormat = errors.New("kb: unsupported format")
	// ErrPageImageForbidden maps to HTTP 403 when SpaceACL ∩ PathACL denies access.
	ErrPageImageForbidden = errors.New("kb: access denied")
)

// PageImageMux is satisfied by both *http.ServeMux (Go 1.22+) and chi.Router.
type PageImageMux interface {
	Handle(pattern string, handler http.Handler)
}

type chiGetRouter interface {
	Get(pattern string, handlerFn http.HandlerFunc)
}

// PageImageProvider abstracts the optional ext-refinery PDF rasterizer without coupling
// Layer 3 api/kb to internal/modules/refinery.
type PageImageProvider interface {
	RenderPageImage(ctx context.Context, spaceSlug, relPath string, page int, dpi int) (pngBytes []byte, contentType string, err error)
}

// PageImageProviderFunc adapts an ordinary function to PageImageProvider.
type PageImageProviderFunc func(ctx context.Context, spaceSlug, relPath string, page int, dpi int) ([]byte, string, error)

func (f PageImageProviderFunc) RenderPageImage(ctx context.Context, spaceSlug, relPath string, page int, dpi int) ([]byte, string, error) {
	return f(ctx, spaceSlug, relPath, page, dpi)
}

// RegisterPageImageRoutes registers GET /api/v1/spaces/{slug}/files/page-image?path=...&page=...&dpi=...
// on either a *http.ServeMux or chi.Router. When provider is nil or reports refinery unavailability,
// the endpoint returns HTTP 404 so the frontend falls back gracefully to text snippets.
func RegisterPageImageRoutes(mux PageImageMux, h *Handler, provider PageImageProvider) {
	if mux == nil {
		return
	}
	handlerFn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlePageImageGet(w, r, h, provider)
	})
	if cr, ok := mux.(chiGetRouter); ok {
		cr.Get(pageImageRoutePattern, handlerFn)
		return
	}
	mux.Handle(http.MethodGet+" "+pageImageRoutePattern, handlerFn)
}

func handlePageImageGet(w http.ResponseWriter, r *http.Request, h *Handler, provider PageImageProvider) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		httpx.WriteJSONStatusError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	slug := strings.TrimSpace(r.PathValue("slug"))
	if slug == "" {
		slug = strings.TrimSpace(chi.URLParam(r, "slug"))
	}
	if !isSafeRouteSlug(slug) {
		httpx.WriteJSONStatusError(w, http.StatusBadRequest, "invalid space slug")
		return
	}

	relPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if !isSafeRouteRelPath(relPath) {
		httpx.WriteJSONStatusError(w, http.StatusBadRequest, "invalid path query parameter")
		return
	}

	page := 1
	if rawPage := strings.TrimSpace(r.URL.Query().Get("page")); rawPage != "" {
		parsed, err := strconv.Atoi(rawPage)
		if err != nil || parsed < 1 || parsed > pageImageMaxPages {
			httpx.WriteJSONStatusError(w, http.StatusBadRequest, "invalid page query parameter (must be between 1 and 500)")
			return
		}
		page = parsed
	}

	dpi := pageImageDefaultDPI
	if rawDPI := strings.TrimSpace(r.URL.Query().Get("dpi")); rawDPI != "" {
		parsed, err := strconv.Atoi(rawDPI)
		if err != nil || !isAllowedRouteDPI(parsed) {
			httpx.WriteJSONStatusError(w, http.StatusBadRequest, "invalid dpi query parameter (allowed: 72, 150, 200)")
			return
		}
		dpi = parsed
	}

	// Enforce caller SpaceACL ∩ PathACL before invoking refinery or returning cached bytes.
	if h != nil && h.Store != nil {
		sp, err := h.Store.GetSpaceBySlug(r.Context(), httpx.CurrentOrgID(r.Context()), slug)
		if err != nil {
			httpx.WriteRawErr(w, err)
			return
		}
		if permErr := httpx.CheckSpacePermission(r.Context(), h.Auth, sp.ID, auth.PermRead); permErr != nil {
			httpx.WriteHumaOrPlainErr(w, permErr)
			return
		}
		if _, aclErr := h.enforcePathACL(r.Context(), sp.ID, relPath, false, auth.PermRead); aclErr != nil {
			httpx.WriteHumaOrPlainErr(w, aclErr)
			return
		}
	}

	// When ext-refinery is disabled or uninstalled, return HTTP 404 for graceful frontend fallback.
	if provider == nil {
		httpx.WriteJSONStatusError(w, http.StatusNotFound, "page image rendering unavailable")
		return
	}

	pngBytes, contentType, err := provider.RenderPageImage(r.Context(), slug, relPath, page, dpi)
	if err != nil {
		status, msg := mapPageImageError(err)
		httpx.WriteJSONStatusError(w, status, msg)
		return
	}
	if len(pngBytes) == 0 {
		httpx.WriteJSONStatusError(w, http.StatusNotFound, "page image not available")
		return
	}
	if strings.TrimSpace(contentType) == "" {
		contentType = "image/png"
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(pngBytes)
}

func isAllowedRouteDPI(dpi int) bool {
	return dpi == 72 || dpi == 150 || dpi == 200
}

func isSafeRouteSlug(slug string) bool {
	if slug == "" || len(slug) > 128 {
		return false
	}
	if strings.ContainsAny(slug, "/\\\x00") || strings.Contains(slug, "..") {
		return false
	}
	return true
}

func isSafeRouteRelPath(raw string) bool {
	if raw == "" || strings.ContainsRune(raw, '\x00') {
		return false
	}
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "\\") {
		return false
	}
	if len(raw) >= 2 && raw[1] == ':' {
		return false
	}
	normalized := strings.ReplaceAll(raw, "\\", "/")
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return false
		}
	}
	return true
}

func mapPageImageError(err error) (int, string) {
	switch {
	case errors.Is(err, ErrPageImageRefineryUnavailable):
		return http.StatusNotFound, "page image rendering unavailable"
	case errors.Is(err, ErrPageImageForbidden), errors.Is(err, modkb.ErrACLForbidden):
		return http.StatusForbidden, "access denied"
	case errors.Is(err, modkb.ErrFileNotFound), errors.Is(err, modkb.ErrSpaceNotFound):
		return http.StatusNotFound, "file not found"
	case errors.Is(err, ErrPageImageOutOfRange),
		errors.Is(err, ErrPageImageInvalidDPI),
		errors.Is(err, ErrPageImageInvalidPath),
		errors.Is(err, ErrPageImageUnsupportedFormat):
		return http.StatusBadRequest, err.Error()
	}

	// Support decoupled ext-refinery sentinel errors without importing internal/modules/refinery.
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "page-image rendering unavailable"):
		return http.StatusNotFound, "page image rendering unavailable"
	case strings.Contains(lower, "access denied"):
		return http.StatusForbidden, "access denied"
	case strings.Contains(lower, "not found"):
		return http.StatusNotFound, "file not found"
	case strings.Contains(lower, "page out of range"),
		strings.Contains(lower, "invalid dpi"),
		strings.Contains(lower, "invalid space slug"),
		strings.Contains(lower, "invalid path"),
		strings.Contains(lower, "only supports pdf"):
		return http.StatusBadRequest, err.Error()
	default:
		return http.StatusInternalServerError, "failed to render page image"
	}
}
