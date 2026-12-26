package refinery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/internal/platform/drivers"
)

type stubPageImageVFS struct {
	dataDir   string
	files     map[string][]byte
	metas     map[string]*contracts.VFSFileRef
	readCount atomic.Int32
	metaCount atomic.Int32
}

func (v *stubPageImageVFS) DataDir() string { return v.dataDir }

func (v *stubPageImageVFS) ReadVFSFileForRefinery(_ context.Context, spaceSlug, relPath string) ([]byte, *contracts.VFSFileRef, error) {
	v.readCount.Add(1)
	key := spaceSlug + ":" + relPath
	data, ok := v.files[key]
	if !ok {
		return nil, nil, errors.New("file not found")
	}
	return data, v.metas[key], nil
}

func (v *stubPageImageVFS) LookupVFSFileRefineryMeta(_ context.Context, spaceSlug, relPath string) (*contracts.VFSFileRef, error) {
	v.metaCount.Add(1)
	key := spaceSlug + ":" + relPath
	meta, ok := v.metas[key]
	if !ok {
		return nil, errors.New("meta not found")
	}
	return meta, nil
}

func (v *stubPageImageVFS) MarkVFSFileRefineryQueued(context.Context, string, string, string) error {
	return nil
}
func (v *stubPageImageVFS) MarkVFSFileRefineryParsing(context.Context, string, string) error {
	return nil
}
func (v *stubPageImageVFS) UpdateVFSFileRefineryResult(context.Context, string, contracts.VFSRefineryStatusUpdate) error {
	return nil
}
func (v *stubPageImageVFS) MarkVFSFileRefineryFailed(context.Context, string, string) error {
	return nil
}
func (v *stubPageImageVFS) CountVFSRefineryStatuses(context.Context, string) (string, string, contracts.VFSRefineryStatusCounts, error) {
	return "", "", contracts.VFSRefineryStatusCounts{}, nil
}

func sampleMinimalPDF(tag string) []byte {
	return []byte("%PDF-1.4\n% " + tag + "\n%%EOF\n")
}

func sampleValidPNG(tag string) []byte {
	var buf bytes.Buffer
	buf.Write(pngMagicHeader)
	buf.WriteString(tag)
	return buf.Bytes()
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestPageImageService_DisabledReturnsUnavailable(t *testing.T) {
	vfs := &stubPageImageVFS{dataDir: t.TempDir()}
	svc, err := NewPageImageService(PageImageConfig{
		Enabled: false,
		VFS:     vfs,
	})
	if err != nil {
		t.Fatalf("NewPageImageService: %v", err)
	}

	_, err = svc.RenderPageImage(context.Background(), PageImageRequest{
		SpaceSlug: "eng",
		RelPath:   "docs/spec.pdf",
		Page:      1,
		DPI:       150,
	})
	if !errors.Is(err, ErrRefineryUnavailable) {
		t.Fatalf("expected ErrRefineryUnavailable, got %v", err)
	}
	if vfs.readCount.Load() != 0 {
		t.Fatalf("expected 0 VFS reads when disabled, got %d", vfs.readCount.Load())
	}

	// Dynamic toggle off after creation must also return ErrRefineryUnavailable.
	svc.SetEnabled(true)
	svc.SetEnabled(false)
	_, err = svc.RenderPageImage(context.Background(), PageImageRequest{
		SpaceSlug: "eng",
		RelPath:   "docs/spec.pdf",
		Page:      1,
	})
	if !errors.Is(err, ErrRefineryUnavailable) {
		t.Fatalf("expected ErrRefineryUnavailable after SetEnabled(false), got %v", err)
	}
}

func TestPageImageService_StrictBoundsAndDPIAllowlist(t *testing.T) {
	pdf := sampleMinimalPDF("v1")
	vfs := &stubPageImageVFS{
		dataDir: t.TempDir(),
		files:   map[string][]byte{"eng:docs/spec.pdf": pdf},
		metas: map[string]*contracts.VFSFileRef{
			"eng:docs/spec.pdf": {
				SpaceSlug:    "eng",
				RelPath:      "docs/spec.pdf",
				MimeType:     "application/pdf",
				SHA256:       sha256Hex(pdf),
				RefineryMeta: map[string]any{"page_count": 3},
			},
		},
	}

	svc, err := NewPageImageService(PageImageConfig{
		Enabled:  true,
		VFS:      vfs,
		MaxPages: 10,
		RenderFunc: func(_ context.Context, _ []byte, page int, dpi int) ([]byte, error) {
			return sampleValidPNG("ok"), nil
		},
	})
	if err != nil {
		t.Fatalf("NewPageImageService: %v", err)
	}

	// Page bounds: 0, negative, > maxPages, > document page_count.
	for _, badPage := range []int{0, -1, 11, 4} {
		_, err := svc.RenderPageImage(context.Background(), PageImageRequest{
			SpaceSlug: "eng",
			RelPath:   "docs/spec.pdf",
			Page:      badPage,
			DPI:       150,
		})
		if !errors.Is(err, ErrPageOutOfRange) {
			t.Fatalf("page=%d: expected ErrPageOutOfRange, got %v", badPage, err)
		}
	}

	// Disallowed DPIs must be rejected before reading VFS bytes.
	for _, badDPI := range []int{-72, 50, 96, 149, 300, 600} {
		_, err := svc.RenderPageImage(context.Background(), PageImageRequest{
			SpaceSlug: "eng",
			RelPath:   "docs/spec.pdf",
			Page:      1,
			DPI:       badDPI,
		})
		if !errors.Is(err, ErrInvalidDPI) {
			t.Fatalf("dpi=%d: expected ErrInvalidDPI, got %v", badDPI, err)
		}
	}

	// Allowed DPIs (0 -> default 150, 72, 150, 200) succeed.
	for _, tc := range []struct {
		inDPI   int
		wantDPI int
	}{
		{0, 150},
		{72, 72},
		{150, 150},
		{200, 200},
	} {
		res, err := svc.RenderPageImage(context.Background(), PageImageRequest{
			SpaceSlug: "eng",
			RelPath:   "docs/spec.pdf",
			Page:      2,
			DPI:       tc.inDPI,
		})
		if err != nil {
			t.Fatalf("dpi=%d: unexpected error: %v", tc.inDPI, err)
		}
		if res.DPI != tc.wantDPI {
			t.Fatalf("dpi=%d: got DPI %d, want %d", tc.inDPI, res.DPI, tc.wantDPI)
		}
		if res.ContentType != "image/png" {
			t.Fatalf("unexpected content type %q", res.ContentType)
		}
	}
}

func TestPageImageService_PathTraversalAndInjectionRejected(t *testing.T) {
	vfs := &stubPageImageVFS{dataDir: t.TempDir()}
	svc, err := NewPageImageService(PageImageConfig{
		Enabled: true,
		VFS:     vfs,
		RenderFunc: func(_ context.Context, _ []byte, _ int, _ int) ([]byte, error) {
			t.Fatal("renderer must never be called on invalid path")
			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("NewPageImageService: %v", err)
	}

	badRequests := []PageImageRequest{
		{SpaceSlug: "", RelPath: "a.pdf", Page: 1},
		{SpaceSlug: "../etc", RelPath: "a.pdf", Page: 1},
		{SpaceSlug: "eng/sub", RelPath: "a.pdf", Page: 1},
		{SpaceSlug: "eng", RelPath: "", Page: 1},
		{SpaceSlug: "eng", RelPath: "../secret.pdf", Page: 1},
		{SpaceSlug: "eng", RelPath: "docs/../../etc/passwd", Page: 1},
		{SpaceSlug: "eng", RelPath: "/etc/passwd", Page: 1},
		{SpaceSlug: "eng", RelPath: `\\server\share\a.pdf`, Page: 1},
		{SpaceSlug: "eng", RelPath: "C:\\Windows\\a.pdf", Page: 1},
		{SpaceSlug: "eng", RelPath: "docs/a.pdf\x00.png", Page: 1},
	}
	for _, req := range badRequests {
		_, err := svc.RenderPageImage(context.Background(), req)
		if !errors.Is(err, ErrPageImageInvalidPath) {
			t.Fatalf("req=%+v: expected ErrPageImageInvalidPath, got %v", req, err)
		}
	}
	if vfs.readCount.Load() != 0 {
		t.Fatalf("expected 0 VFS reads for invalid paths, got %d", vfs.readCount.Load())
	}
}

func TestPageImageService_ACLCheckedBeforeReadingBytesOrCache(t *testing.T) {
	pdf := sampleMinimalPDF("secret-doc")
	vfs := &stubPageImageVFS{
		dataDir: t.TempDir(),
		files:   map[string][]byte{"eng:private/salary.pdf": pdf},
		metas: map[string]*contracts.VFSFileRef{
			"eng:private/salary.pdf": {
				SpaceSlug: "eng",
				RelPath:   "private/salary.pdf",
				MimeType:  "application/pdf",
				SHA256:    sha256Hex(pdf),
			},
		},
	}

	var allow atomic.Bool
	allow.Store(true)
	var renderCalls atomic.Int32

	svc, err := NewPageImageService(PageImageConfig{
		Enabled: true,
		VFS:     vfs,
		ACLChecker: func(_ context.Context, spaceSlug, relPath string) error {
			if !allow.Load() {
				return errors.New("path acl denied")
			}
			return nil
		},
		RenderFunc: func(_ context.Context, _ []byte, _ int, _ int) ([]byte, error) {
			renderCalls.Add(1)
			return sampleValidPNG("rendered-secret"), nil
		},
	})
	if err != nil {
		t.Fatalf("NewPageImageService: %v", err)
	}

	// Authorized caller populates cache.
	res, err := svc.RenderPageImage(context.Background(), PageImageRequest{
		SpaceSlug: "eng",
		RelPath:   "private/salary.pdf",
		Page:      1,
		DPI:       150,
	})
	if err != nil || res.CacheHit {
		t.Fatalf("expected initial render success (CacheHit=false), got res=%+v err=%v", res, err)
	}
	readsAfterAuthorized := vfs.readCount.Load()

	// Unauthorized caller must be denied BEFORE reading VFS or serving cached PNG.
	allow.Store(false)
	_, err = svc.RenderPageImage(context.Background(), PageImageRequest{
		SpaceSlug: "eng",
		RelPath:   "private/salary.pdf",
		Page:      1,
		DPI:       150,
	})
	if !errors.Is(err, ErrPageImageAccessDenied) {
		t.Fatalf("expected ErrPageImageAccessDenied, got %v", err)
	}
	if vfs.readCount.Load() != readsAfterAuthorized {
		t.Fatalf("VFS read was called despite ACL denial")
	}
	if renderCalls.Load() != 1 {
		t.Fatalf("renderer was called despite ACL denial")
	}
}

func TestPageImageService_ContentHashCacheAndDiskPersistence(t *testing.T) {
	tmpDir := t.TempDir()
	cacheRoot, err := drivers.NewLocalRootStorage(filepath.Join(tmpDir, "cache"))
	if err != nil {
		t.Fatalf("NewLocalRootStorage: %v", err)
	}

	pdfV1 := sampleMinimalPDF("version-1")
	pdfV2 := sampleMinimalPDF("version-2")
	vfs := &stubPageImageVFS{
		dataDir: tmpDir,
		files:   map[string][]byte{"eng:docs/manual.pdf": pdfV1},
		metas: map[string]*contracts.VFSFileRef{
			"eng:docs/manual.pdf": {
				SpaceSlug: "eng",
				RelPath:   "docs/manual.pdf",
				MimeType:  "application/pdf",
				SHA256:    sha256Hex(pdfV1),
			},
		},
	}

	var renderCalls atomic.Int32
	svc, err := NewPageImageService(PageImageConfig{
		Enabled:   true,
		VFS:       vfs,
		CacheRoot: cacheRoot,
		RenderFunc: func(_ context.Context, pdfBytes []byte, page int, dpi int) ([]byte, error) {
			renderCalls.Add(1)
			return sampleValidPNG(sha256Hex(pdfBytes)), nil
		},
	})
	if err != nil {
		t.Fatalf("NewPageImageService: %v", err)
	}

	// 1st render: cache miss -> renders once and caches to memory + disk.
	res1, err := svc.RenderPageImage(context.Background(), PageImageRequest{
		SpaceSlug: "eng",
		RelPath:   "docs/manual.pdf",
		Page:      1,
		DPI:       150,
	})
	if err != nil {
		t.Fatalf("1st render failed: %v", err)
	}
	if res1.CacheHit || renderCalls.Load() != 1 {
		t.Fatalf("expected miss and 1 render call, got CacheHit=%v calls=%d", res1.CacheHit, renderCalls.Load())
	}

	// 2nd render: memory LRU cache hit, zero extra VFS reads and zero extra renders.
	res2, err := svc.RenderPageImage(context.Background(), PageImageRequest{
		SpaceSlug: "eng",
		RelPath:   "docs/manual.pdf",
		Page:      1,
		DPI:       150,
	})
	if err != nil {
		t.Fatalf("2nd render failed: %v", err)
	}
	if !res2.CacheHit || renderCalls.Load() != 1 || vfs.readCount.Load() != 1 {
		t.Fatalf("expected memory cache hit without VFS read, got hit=%v renders=%d reads=%d", res2.CacheHit, renderCalls.Load(), vfs.readCount.Load())
	}

	// New service instance sharing the same disk CacheRoot hits disk cache without re-rendering.
	svc2, err := NewPageImageService(PageImageConfig{
		Enabled:   true,
		VFS:       vfs,
		CacheRoot: cacheRoot,
		RenderFunc: func(_ context.Context, _ []byte, _ int, _ int) ([]byte, error) {
			t.Fatal("disk cache should have satisfied request")
			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("NewPageImageService (svc2): %v", err)
	}
	resDisk, err := svc2.RenderPageImage(context.Background(), PageImageRequest{
		SpaceSlug: "eng",
		RelPath:   "docs/manual.pdf",
		Page:      1,
		DPI:       150,
	})
	if err != nil || !resDisk.CacheHit || !bytes.Equal(resDisk.PNG, res1.PNG) {
		t.Fatalf("expected disk cache hit with identical PNG, got hit=%v err=%v", resDisk.CacheHit, err)
	}

	// Updating the PDF content hash invalidates the old cache key cleanly.
	vfs.files["eng:docs/manual.pdf"] = pdfV2
	vfs.metas["eng:docs/manual.pdf"] = &contracts.VFSFileRef{
		SpaceSlug: "eng",
		RelPath:   "docs/manual.pdf",
		MimeType:  "application/pdf",
		SHA256:    sha256Hex(pdfV2),
	}
	resV2, err := svc.RenderPageImage(context.Background(), PageImageRequest{
		SpaceSlug: "eng",
		RelPath:   "docs/manual.pdf",
		Page:      1,
		DPI:       150,
	})
	if err != nil {
		t.Fatalf("v2 render failed: %v", err)
	}
	if resV2.CacheHit || renderCalls.Load() != 2 || resV2.ContentHash == res1.ContentHash {
		t.Fatalf("expected cache miss on new content hash, got hit=%v renders=%d hash=%s", resV2.CacheHit, renderCalls.Load(), resV2.ContentHash)
	}
}

func TestPageImageService_NonPDFRejected(t *testing.T) {
	vfs := &stubPageImageVFS{
		dataDir: t.TempDir(),
		files:   map[string][]byte{"eng:docs/readme.md": []byte("# Hello")},
		metas: map[string]*contracts.VFSFileRef{
			"eng:docs/readme.md": {
				SpaceSlug: "eng",
				RelPath:   "docs/readme.md",
				MimeType:  "text/markdown",
			},
		},
	}
	svc, err := NewPageImageService(PageImageConfig{
		Enabled: true,
		VFS:     vfs,
	})
	if err != nil {
		t.Fatalf("NewPageImageService: %v", err)
	}
	_, err = svc.RenderPageImage(context.Background(), PageImageRequest{
		SpaceSlug: "eng",
		RelPath:   "docs/readme.md",
		Page:      1,
		DPI:       150,
	})
	if !errors.Is(err, ErrUnsupportedPageImageFormat) {
		t.Fatalf("expected ErrUnsupportedPageImageFormat, got %v", err)
	}
}
