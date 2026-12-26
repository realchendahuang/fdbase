package refinery

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/internal/platform/drivers"
)

const (
	// DefaultPageImageDPI is used when callers omit the dpi query parameter.
	DefaultPageImageDPI = 150
	// DefaultMaxPDFPages caps the maximum renderable 1-indexed PDF page number.
	DefaultMaxPDFPages = 500
	// DefaultPageImageCacheMaxEntries bounds the in-memory LRU PNG cache.
	DefaultPageImageCacheMaxEntries = 128
	// DefaultPageImageRenderTimeout bounds subprocess execution time per page render.
	DefaultPageImageRenderTimeout = 15 * time.Second
)

var (
	// ErrRefineryUnavailable signals that ext-refinery page-image rendering is disabled or uninstalled.
	// HTTP adapters map this sentinel to 404 so the frontend falls back gracefully to text snippets.
	ErrRefineryUnavailable = errors.New("refinery: page-image rendering unavailable")
	// ErrPageOutOfRange signals that page < 1 or page > maxPages (or exceeds known document page_count).
	ErrPageOutOfRange = errors.New("refinery: page out of range")
	// ErrInvalidDPI signals that dpi is not in the strict allowlist (72, 150, 200).
	ErrInvalidDPI = errors.New("refinery: invalid dpi (allowed: 72, 150, 200)")
	// ErrUnsupportedPageImageFormat signals that the target file is not a PDF document.
	ErrUnsupportedPageImageFormat = errors.New("refinery: page-image rendering only supports PDF files")
	// ErrPageImageInvalidPath signals an empty, absolute, null-byte, or path-traversal path/slug.
	ErrPageImageInvalidPath = errors.New("refinery: invalid space slug or relative path")
	// ErrPageImageAccessDenied signals that caller SpaceACL ∩ PathACL denied read access.
	ErrPageImageAccessDenied = errors.New("refinery: access denied")
	// ErrPageImageRenderFailed signals that the PDF rasterizer failed to produce a valid PNG.
	ErrPageImageRenderFailed = errors.New("refinery: failed to render PDF page image")
)

var (
	pngMagicHeader = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}
	pdfMagicHeader = []byte("%PDF-")
)

// AllowedPageImageDPIs lists the strict allowlist of permitted rasterization DPI values.
var AllowedPageImageDPIs = []int{72, 150, 200}

// IsAllowedPageImageDPI reports whether dpi is in the strict allowlist (72 / 150 / 200).
func IsAllowedPageImageDPI(dpi int) bool {
	switch dpi {
	case 72, 150, 200:
		return true
	default:
		return false
	}
}

// PageImageACLChecker enforces caller SpaceACL ∩ PathACL before any file bytes or cached PNGs are read.
type PageImageACLChecker func(ctx context.Context, spaceSlug, relPath string) error

// PageImageRenderFunc rasterizes a single 1-indexed PDF page at the validated DPI into PNG bytes.
type PageImageRenderFunc func(ctx context.Context, pdfBytes []byte, page int, dpi int) ([]byte, error)

// PageImageRequest identifies a single PDF page image to render.
type PageImageRequest struct {
	SpaceSlug string
	RelPath   string
	Page      int
	DPI       int
}

// PageImageResult carries the rendered PNG bytes and cache provenance metadata.
type PageImageResult struct {
	PNG         []byte
	ContentType string
	ContentHash string
	CacheKey    string
	Page        int
	DPI         int
	CacheHit    bool
}

// PageImageConfig configures an optional ext-refinery PageImageService.
type PageImageConfig struct {
	Enabled         bool
	VFS             contracts.VFSRefineryBridge
	CacheRoot       *drivers.LocalRootStorage
	ACLChecker      PageImageACLChecker
	MaxPages        int
	MaxCacheEntries int
	RenderTimeout   time.Duration
	RenderFunc      PageImageRenderFunc
}

type pageImageLRUEntry struct {
	key string
	png []byte
}

// PageImageService renders and caches single-page PNG previews of PDF documents.
// It belongs strictly to ext-refinery: when disabled or unmounted, callers receive
// ErrRefineryUnavailable so upstream HTTP routes return 404 and the UI falls back to text snippets.
type PageImageService struct {
	mu              sync.RWMutex
	enabled         bool
	vfs             contracts.VFSRefineryBridge
	cacheRoot       *drivers.LocalRootStorage
	aclChecker      PageImageACLChecker
	maxPages        int
	maxCacheEntries int
	renderTimeout   time.Duration
	renderFn        PageImageRenderFunc

	cacheMu sync.Mutex
	lruList *list.List
	lruMap  map[string]*list.Element
}

// NewPageImageService constructs a PageImageService with strict bounds and safe content-hash caching.
func NewPageImageService(cfg PageImageConfig) (*PageImageService, error) {
	maxPages := cfg.MaxPages
	if maxPages <= 0 {
		maxPages = DefaultMaxPDFPages
	}
	maxEntries := cfg.MaxCacheEntries
	if maxEntries <= 0 {
		maxEntries = DefaultPageImageCacheMaxEntries
	}
	renderTimeout := cfg.RenderTimeout
	if renderTimeout <= 0 {
		renderTimeout = DefaultPageImageRenderTimeout
	}
	renderFn := cfg.RenderFunc
	if renderFn == nil {
		renderFn = renderPDFPageWithPoppler
	}

	cacheRoot := cfg.CacheRoot
	if cacheRoot == nil && cfg.VFS != nil {
		if dataDir := strings.TrimSpace(cfg.VFS.DataDir()); dataDir != "" {
			root, err := drivers.NewLocalRootStorage(filepath.Join(dataDir, "refinery", "page_image_cache"))
			if err != nil {
				return nil, fmt.Errorf("refinery: init page image cache root: %w", err)
			}
			cacheRoot = root
		}
	}

	return &PageImageService{
		enabled:         cfg.Enabled,
		vfs:             cfg.VFS,
		cacheRoot:       cacheRoot,
		aclChecker:      cfg.ACLChecker,
		maxPages:        maxPages,
		maxCacheEntries: maxEntries,
		renderTimeout:   renderTimeout,
		renderFn:        renderFn,
		lruList:         list.New(),
		lruMap:          make(map[string]*list.Element, maxEntries),
	}, nil
}

// NewPageImageServiceFromRefinery builds a PageImageService wired to an existing RefineryService.
func NewPageImageServiceFromRefinery(r *RefineryService, enabled bool, aclChecker PageImageACLChecker) (*PageImageService, error) {
	var vfs contracts.VFSRefineryBridge
	if r != nil {
		vfs = r.vfs
	}
	return NewPageImageService(PageImageConfig{
		Enabled:    enabled && r != nil,
		VFS:        vfs,
		ACLChecker: aclChecker,
	})
}

// Enabled reports whether ext-refinery page-image rendering is currently active.
func (s *PageImageService) Enabled() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.enabled
}

// SetEnabled toggles ext-refinery page-image availability dynamically (e.g. plugin mount/unmount).
func (s *PageImageService) SetEnabled(enabled bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.enabled = enabled
	s.mu.Unlock()
}

// MaxPages returns the configured upper page bound.
func (s *PageImageService) MaxPages() int {
	if s == nil {
		return DefaultMaxPDFPages
	}
	return s.maxPages
}

// RenderPageImage validates bounds/DPI/path, enforces caller SpaceACL ∩ PathACL BEFORE reading
// any bytes, serves cached PNGs by content hash, or rasterizes and caches the requested PDF page.
func (s *PageImageService) RenderPageImage(ctx context.Context, req PageImageRequest) (*PageImageResult, error) {
	if s == nil || !s.Enabled() {
		return nil, ErrRefineryUnavailable
	}

	spaceSlug, err := sanitizeSpaceSlug(req.SpaceSlug)
	if err != nil {
		return nil, err
	}
	relPath, err := sanitizePageImageRelPath(req.RelPath)
	if err != nil {
		return nil, err
	}

	if req.Page < 1 || req.Page > s.maxPages {
		return nil, fmt.Errorf("%w: page must be between 1 and %d", ErrPageOutOfRange, s.maxPages)
	}

	dpi := req.DPI
	if dpi == 0 {
		dpi = DefaultPageImageDPI
	}
	if !IsAllowedPageImageDPI(dpi) {
		return nil, fmt.Errorf("%w: got %d", ErrInvalidDPI, dpi)
	}

	// Security invariant: enforce caller SpaceACL ∩ PathACL BEFORE touching VFS bytes or cache.
	if s.aclChecker != nil {
		if err := s.aclChecker(ctx, spaceSlug, relPath); err != nil {
			if errors.Is(err, ErrPageImageAccessDenied) {
				return nil, err
			}
			return nil, fmt.Errorf("%w: %v", ErrPageImageAccessDenied, err)
		}
	}

	if s.vfs == nil {
		return nil, ErrRefineryUnavailable
	}

	// Fast metadata lookup: check known page_count, PDF type, and content-hash cache before reading file bytes.
	if meta, metaErr := s.vfs.LookupVFSFileRefineryMeta(ctx, spaceSlug, relPath); metaErr == nil && meta != nil {
		if meta.MimeType != "" && !isPDFFile(relPath, meta.MimeType, nil) {
			return nil, ErrUnsupportedPageImageFormat
		}
		if pageCount := extractPageCount(meta.RefineryMeta); pageCount > 0 && req.Page > pageCount {
			return nil, fmt.Errorf("%w: page %d exceeds document page count %d", ErrPageOutOfRange, req.Page, pageCount)
		}
		if contentHash := normalizeSHA256Hex(meta.SHA256); contentHash != "" {
			cacheKey := buildPageImageCacheKey(contentHash, req.Page, dpi)
			if cachedPNG, ok := s.getCachedPNG(ctx, cacheKey); ok {
				return &PageImageResult{
					PNG:         cachedPNG,
					ContentType: "image/png",
					ContentHash: contentHash,
					CacheKey:    cacheKey,
					Page:        req.Page,
					DPI:         dpi,
					CacheHit:    true,
				}, nil
			}
		}
	}

	pdfBytes, fileRef, err := s.vfs.ReadVFSFileForRefinery(ctx, spaceSlug, relPath)
	if err != nil {
		return nil, err
	}

	mimeType := ""
	metaHash := ""
	if fileRef != nil {
		mimeType = fileRef.MimeType
		metaHash = fileRef.SHA256
		if pageCount := extractPageCount(fileRef.RefineryMeta); pageCount > 0 && req.Page > pageCount {
			return nil, fmt.Errorf("%w: page %d exceeds document page count %d", ErrPageOutOfRange, req.Page, pageCount)
		}
	}
	if !isPDFFile(relPath, mimeType, pdfBytes) {
		return nil, ErrUnsupportedPageImageFormat
	}

	contentHash := normalizeSHA256Hex(metaHash)
	if contentHash == "" {
		sum := sha256.Sum256(pdfBytes)
		contentHash = hex.EncodeToString(sum[:])
	}
	cacheKey := buildPageImageCacheKey(contentHash, req.Page, dpi)

	if cachedPNG, ok := s.getCachedPNG(ctx, cacheKey); ok {
		return &PageImageResult{
			PNG:         cachedPNG,
			ContentType: "image/png",
			ContentHash: contentHash,
			CacheKey:    cacheKey,
			Page:        req.Page,
			DPI:         dpi,
			CacheHit:    true,
		}, nil
	}

	renderCtx, cancel := context.WithTimeout(ctx, s.renderTimeout)
	defer cancel()

	pngBytes, err := s.renderFn(renderCtx, pdfBytes, req.Page, dpi)
	if err != nil {
		if errors.Is(err, ErrRefineryUnavailable) || errors.Is(err, ErrPageOutOfRange) || errors.Is(err, ErrInvalidDPI) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %v", ErrPageImageRenderFailed, err)
	}
	if !isPNGBytes(pngBytes) {
		return nil, fmt.Errorf("%w: renderer output is not a valid PNG", ErrPageImageRenderFailed)
	}

	s.putCachedPNG(ctx, cacheKey, pngBytes)

	out := make([]byte, len(pngBytes))
	copy(out, pngBytes)
	return &PageImageResult{
		PNG:         out,
		ContentType: "image/png",
		ContentHash: contentHash,
		CacheKey:    cacheKey,
		Page:        req.Page,
		DPI:         dpi,
		CacheHit:    false,
	}, nil
}

func (s *PageImageService) getCachedPNG(ctx context.Context, cacheKey string) ([]byte, bool) {
	if !isSafeCacheKey(cacheKey) {
		return nil, false
	}
	s.cacheMu.Lock()
	if elem, ok := s.lruMap[cacheKey]; ok {
		s.lruList.MoveToFront(elem)
		entry := elem.Value.(*pageImageLRUEntry)
		out := make([]byte, len(entry.png))
		copy(out, entry.png)
		s.cacheMu.Unlock()
		return out, true
	}
	s.cacheMu.Unlock()

	if s.cacheRoot != nil {
		diskBytes, err := s.cacheRoot.Read(ctx, cacheKey)
		if err == nil && isPNGBytes(diskBytes) {
			s.putMemoryLRU(cacheKey, diskBytes)
			out := make([]byte, len(diskBytes))
			copy(out, diskBytes)
			return out, true
		}
	}
	return nil, false
}

func (s *PageImageService) putCachedPNG(ctx context.Context, cacheKey string, pngBytes []byte) {
	if !isSafeCacheKey(cacheKey) || !isPNGBytes(pngBytes) {
		return
	}
	s.putMemoryLRU(cacheKey, pngBytes)
	if s.cacheRoot != nil {
		_ = s.cacheRoot.WriteAtomic(ctx, cacheKey, pngBytes, 0o600)
	}
}

func (s *PageImageService) putMemoryLRU(cacheKey string, pngBytes []byte) {
	buf := make([]byte, len(pngBytes))
	copy(buf, pngBytes)

	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()

	if elem, ok := s.lruMap[cacheKey]; ok {
		s.lruList.MoveToFront(elem)
		elem.Value.(*pageImageLRUEntry).png = buf
		return
	}
	elem := s.lruList.PushFront(&pageImageLRUEntry{key: cacheKey, png: buf})
	s.lruMap[cacheKey] = elem
	for s.lruList.Len() > s.maxCacheEntries {
		back := s.lruList.Back()
		if back == nil {
			break
		}
		s.lruList.Remove(back)
		delete(s.lruMap, back.Value.(*pageImageLRUEntry).key)
	}
}

// buildPageImageCacheKey produces a strictly safe flat filename containing only hex, digits, underscores, and ".png".
func buildPageImageCacheKey(contentHash string, page int, dpi int) string {
	return fmt.Sprintf("%s_p%d_d%d.png", contentHash, page, dpi)
}

func isSafeCacheKey(key string) bool {
	if key == "" || strings.ContainsAny(key, "/\\:\x00") || strings.Contains(key, "..") {
		return false
	}
	return strings.HasSuffix(key, ".png")
}

func sanitizeSpaceSlug(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 128 {
		return "", fmt.Errorf("%w: empty or oversized space slug", ErrPageImageInvalidPath)
	}
	if strings.ContainsAny(s, "/\\\x00") || strings.Contains(s, "..") {
		return "", fmt.Errorf("%w: illegal characters in space slug", ErrPageImageInvalidPath)
	}
	return s, nil
}

func sanitizePageImageRelPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: empty path", ErrPageImageInvalidPath)
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return "", fmt.Errorf("%w: null byte in path", ErrPageImageInvalidPath)
	}
	// Reject Windows drive prefixes or raw leading absolute/traversal markers before normalization.
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "\\") {
		return "", fmt.Errorf("%w: absolute path not allowed", ErrPageImageInvalidPath)
	}
	if len(trimmed) >= 2 && trimmed[1] == ':' {
		return "", fmt.Errorf("%w: drive-prefixed path not allowed", ErrPageImageInvalidPath)
	}
	clean, err := sanitizeRelPath(trimmed)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrPageImageInvalidPath, err)
	}
	return clean, nil
}

func normalizeSHA256Hex(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if len(s) != 64 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return ""
		}
	}
	return s
}

func isPDFFile(relPath, mimeType string, content []byte) bool {
	if strings.EqualFold(filepath.Ext(relPath), ".pdf") {
		if len(content) == 0 || bytes.HasPrefix(bytes.TrimSpace(content), pdfMagicHeader) {
			return true
		}
	}
	lowerMime := strings.ToLower(strings.TrimSpace(mimeType))
	if strings.HasPrefix(lowerMime, "application/pdf") {
		if len(content) == 0 || bytes.HasPrefix(bytes.TrimSpace(content), pdfMagicHeader) {
			return true
		}
	}
	return len(content) >= len(pdfMagicHeader) && bytes.HasPrefix(bytes.TrimSpace(content), pdfMagicHeader)
}

func isPNGBytes(b []byte) bool {
	return len(b) >= len(pngMagicHeader) && bytes.HasPrefix(b, pngMagicHeader)
}

func extractPageCount(meta map[string]any) int {
	if meta == nil {
		return 0
	}
	for _, key := range []string{"page_count", "pages"} {
		v, ok := meta[key]
		if !ok || v == nil {
			continue
		}
		switch n := v.(type) {
		case int:
			if n > 0 {
				return n
			}
		case int64:
			if n > 0 {
				return int(n)
			}
		case float64:
			if n > 0 {
				return int(n)
			}
		}
	}
	return 0
}

// renderPDFPageWithPoppler safely invokes pdftoppm with fixed argv, no shell, and isolated temp paths.
// Zero user-controlled strings (spaceSlug / relPath) ever reach the command line.
func renderPDFPageWithPoppler(ctx context.Context, pdfBytes []byte, page int, dpi int) ([]byte, error) {
	if page < 1 {
		return nil, ErrPageOutOfRange
	}
	if !IsAllowedPageImageDPI(dpi) {
		return nil, ErrInvalidDPI
	}
	if !bytes.HasPrefix(bytes.TrimSpace(pdfBytes), pdfMagicHeader) {
		return nil, ErrUnsupportedPageImageFormat
	}

	binPath, err := exec.LookPath("pdftoppm")
	if err != nil {
		return nil, fmt.Errorf("%w: pdftoppm binary not found", ErrRefineryUnavailable)
	}

	tmpDir, err := os.MkdirTemp("", "fdbase-pageimg-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	inPath := filepath.Join(tmpDir, "input.pdf")
	outPrefix := filepath.Join(tmpDir, "page")
	if err := os.WriteFile(inPath, pdfBytes, 0o600); err != nil {
		return nil, fmt.Errorf("write temp pdf: %w", err)
	}

	pageArg := strconv.Itoa(page)
	dpiArg := strconv.Itoa(dpi)
	cmd := exec.CommandContext(
		ctx,
		binPath,
		"-png",
		"-singlefile",
		"-r", dpiArg,
		"-f", pageArg,
		"-l", pageArg,
		"--",
		inPath,
		outPrefix,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("pdftoppm failed: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}

	outPath := outPrefix + ".png"
	pngBytes, err := os.ReadFile(outPath)
	if err != nil {
		return nil, fmt.Errorf("read rendered png: %w", err)
	}
	if !isPNGBytes(pngBytes) {
		return nil, fmt.Errorf("invalid png output from pdftoppm")
	}
	return pngBytes, nil
}
