package kb

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/fdbase/fdbase/server/internal/storage"
)

func TestShareLink_SpacePolicyAndACL(t *testing.T) {
	ctx := context.Background()
	tk, vfs := setupPortalTestVFS(t)

	sp, err := tk.Store.CreateSpace(ctx, storage.CreateSpaceInput{
		OrgID:       tk.Org.ID,
		OwnerID:     tk.Owner.User.ID,
		Slug:        "share-policy-" + uuid.NewString()[:6],
		Name:        "Share Policy Space",
		Description: "Test space",
		Kind:        "department",
	})
	if err != nil {
		t.Fatalf("create space: %v", err)
	}

	if _, err := vfs.WriteFile(ctx, sp.Slug, "docs/handbook.md", []byte("# Handbook v1\n"), "text/markdown", tk.Owner.User.ID); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if _, err := vfs.PublishDocument(ctx, sp.Slug, tk.Owner.User.ID, PublishDocInput{
		Path:          "docs/handbook.md",
		PublishPolicy: PublishPolicyDirect,
	}); err != nil {
		t.Fatalf("publish file: %v", err)
	}

	ownerCaller := CallerIdentity{OrgID: tk.Org.ID, UserID: tk.Owner.User.ID, Role: "owner"}
	memberCaller := CallerIdentity{OrgID: tk.Org.ID, UserID: uuid.NewString(), Role: "member"}

	// 1. Space policy allow_public_shares=false must reject creation.
	if _, err := tk.Pool.Exec(ctx, `UPDATE spaces SET refinery_policy = '{"allow_public_shares": false}'::jsonb WHERE id = $1::uuid`, sp.ID); err != nil {
		t.Fatalf("disable allow_public_shares: %v", err)
	}
	if _, err := vfs.CreateShareLink(ctx, sp.Slug, CreateShareLinkInput{
		TargetType: ShareTargetFile,
		TargetPath: "docs/handbook.md",
	}, ownerCaller, ACLPermAdmin); !errors.Is(err, ErrShareLinkDisabled) {
		t.Fatalf("expected ErrShareLinkDisabled when allow_public_shares=false, got %v", err)
	}

	// Re-enable allow_public_shares.
	if _, err := tk.Pool.Exec(ctx, `UPDATE spaces SET refinery_policy = '{"allow_public_shares": true}'::jsonb WHERE id = $1::uuid`, sp.ID); err != nil {
		t.Fatalf("enable allow_public_shares: %v", err)
	}

	// 2. Read-only SpaceACL caller must be rejected.
	if _, err := vfs.CreateShareLink(ctx, sp.Slug, CreateShareLinkInput{
		TargetType: ShareTargetFile,
		TargetPath: "docs/handbook.md",
	}, memberCaller, ACLPermRead); !errors.Is(err, ErrACLForbidden) {
		t.Fatalf("expected ErrACLForbidden for read-only SpaceACL caller, got %v", err)
	}

	// 3. SpaceACL write caller denied by PathACL restricted policy must be rejected.
	if _, err := vfs.UpsertACLPolicy(ctx, sp.Slug, tk.Owner.User.ID, UpsertACLPolicyInput{
		TargetKind: ACLTargetFolder,
		TargetPath: "docs",
		Mode:       ACLModeRestricted,
		Entries: []ACLEntry{
			{SubjectType: ACLSubjectUser, SubjectID: tk.Owner.User.ID, Effect: ACLEffectAllow, Permission: ACLPermAdmin},
		},
	}); err != nil {
		t.Fatalf("restrict docs folder: %v", err)
	}
	if _, err := vfs.CreateShareLink(ctx, sp.Slug, CreateShareLinkInput{
		TargetType: ShareTargetFile,
		TargetPath: "docs/handbook.md",
	}, memberCaller, ACLPermWrite); !errors.Is(err, ErrACLForbidden) {
		t.Fatalf("expected ErrACLForbidden for caller excluded by PathACL, got %v", err)
	}

	// 4. Owner with SpaceACL ∩ PathACL >= write succeeds.
	created, err := vfs.CreateShareLink(ctx, sp.Slug, CreateShareLinkInput{
		TargetType:    ShareTargetFile,
		TargetPath:    "docs/handbook.md",
		Label:         "External Reviewer",
		WatermarkText: "CONFIDENTIAL - REVIEW ONLY",
	}, ownerCaller, ACLPermAdmin)
	if err != nil {
		t.Fatalf("expected owner create share link to succeed, got %v", err)
	}
	if created.Token == "" || !created.Share.Watermark.Enabled || created.Share.Watermark.Text != "CONFIDENTIAL - REVIEW ONLY" {
		t.Fatalf("unexpected created share link: %+v", created)
	}
}

func TestShareLink_TokenHashAndPasswordRateLimit(t *testing.T) {
	ctx := context.Background()
	tk, vfs := setupPortalTestVFS(t)

	sp, err := tk.Store.CreateSpace(ctx, storage.CreateSpaceInput{
		OrgID:   tk.Org.ID,
		OwnerID: tk.Owner.User.ID,
		Slug:    "share-crypto-" + uuid.NewString()[:6],
		Name:    "Share Crypto Space",
		Kind:    "department",
	})
	if err != nil {
		t.Fatalf("create space: %v", err)
	}
	if _, err := vfs.WriteFile(ctx, sp.Slug, "notes.md", []byte("# Secret Note\n"), "text/markdown", tk.Owner.User.ID); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if _, err := vfs.PublishDocument(ctx, sp.Slug, tk.Owner.User.ID, PublishDocInput{
		Path:          "notes.md",
		PublishPolicy: PublishPolicyDirect,
	}); err != nil {
		t.Fatalf("publish: %v", err)
	}

	ownerCaller := CallerIdentity{OrgID: tk.Org.ID, UserID: tk.Owner.User.ID, Role: "owner"}
	created, err := vfs.CreateShareLink(ctx, sp.Slug, CreateShareLinkInput{
		TargetType: ShareTargetFile,
		TargetPath: "notes.md",
		Password:   "S3cur3Share!",
	}, ownerCaller, ACLPermAdmin)
	if err != nil {
		t.Fatalf("create password share link: %v", err)
	}

	// Verify 32-byte random token (43 chars base64url raw) and SHA-256 hash stored in DB.
	if len(created.Token) < 40 {
		t.Fatalf("expected 32-byte base64url token, got len=%d (%q)", len(created.Token), created.Token)
	}
	var dbTokenHash []byte
	var dbPWHash string
	if err := tk.Pool.QueryRow(ctx, `SELECT token_hash, COALESCE(password_hash, '') FROM share_links WHERE id = $1::uuid`, created.Share.ID).Scan(&dbTokenHash, &dbPWHash); err != nil {
		t.Fatalf("query share_links: %v", err)
	}
	if !bytes.Equal(dbTokenHash, HashShareToken(created.Token)) {
		t.Fatalf("expected DB token_hash to equal SHA-256(token)")
	}
	if dbPWHash == "S3cur3Share!" || !strings.HasPrefix(dbPWHash, "$2") {
		t.Fatalf("expected bcrypt password_hash in DB, got %q", dbPWHash)
	}

	resolved, err := vfs.ResolveShareLinkByToken(ctx, created.Token)
	if err != nil {
		t.Fatalf("resolve share link: %v", err)
	}
	if err := VerifySharePassword(resolved, "wrong-pw"); !errors.Is(err, ErrShareLinkInvalidPassword) {
		t.Fatalf("expected ErrShareLinkInvalidPassword, got %v", err)
	}
	if err := VerifySharePassword(resolved, "S3cur3Share!"); err != nil {
		t.Fatalf("expected valid password to succeed, got %v", err)
	}

	// Verify per-IP+token rate limiter.
	limiter := NewSharePasswordRateLimiter(5*time.Minute, 5*time.Minute, 3, 100)
	base := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	keyA := "203.0.113.10|" + created.Share.ID
	keyB := "203.0.113.11|" + created.Share.ID

	for i := 0; i < 2; i++ {
		if locked, _ := limiter.RecordFailure(keyA, base.Add(time.Duration(i)*time.Second)); locked {
			t.Fatalf("unexpected lockout on attempt %d", i+1)
		}
	}
	if locked, retryAfter := limiter.RecordFailure(keyA, base.Add(2*time.Second)); !locked || retryAfter <= 0 {
		t.Fatalf("expected lockout on 3rd failure, got locked=%v retryAfter=%d", locked, retryAfter)
	}
	if allowed, _ := limiter.Check(keyA, base.Add(10*time.Second)); allowed {
		t.Fatalf("expected keyA to be rate limited during lockout")
	}
	if allowed, _ := limiter.Check(keyB, base.Add(10*time.Second)); !allowed {
		t.Fatalf("expected independent IP keyB to remain allowed")
	}
	limiter.Reset(keyA)
	if allowed, _ := limiter.Check(keyA, base.Add(11*time.Second)); !allowed {
		t.Fatalf("expected keyA to be allowed after reset")
	}
}

func TestShareLink_SingleFilePublishedSnapshot(t *testing.T) {
	ctx := context.Background()
	tk, vfs := setupPortalTestVFS(t)

	sp, err := tk.Store.CreateSpace(ctx, storage.CreateSpaceInput{
		OrgID:   tk.Org.ID,
		OwnerID: tk.Owner.User.ID,
		Slug:    "share-snap-" + uuid.NewString()[:6],
		Name:    "Share Snapshot Space",
		Kind:    "department",
	})
	if err != nil {
		t.Fatalf("create space: %v", err)
	}

	if _, err := vfs.WriteFile(ctx, sp.Slug, "spec.md", []byte("# Spec v1\nPUBLISHED_SNAPSHOT_V1\n"), "text/markdown", tk.Owner.User.ID); err != nil {
		t.Fatalf("write v1: %v", err)
	}
	if _, err := vfs.PublishDocument(ctx, sp.Slug, tk.Owner.User.ID, PublishDocInput{
		Path:          "spec.md",
		PublishPolicy: PublishPolicyDirect,
	}); err != nil {
		t.Fatalf("publish v1: %v", err)
	}
	// Overwrite with unpublished v2 draft.
	if _, err := vfs.WriteFile(ctx, sp.Slug, "spec.md", []byte("# Spec v2\nUNPUBLISHED_DRAFT_V2\n"), "text/markdown", tk.Owner.User.ID); err != nil {
		t.Fatalf("write v2 draft: %v", err)
	}

	ownerCaller := CallerIdentity{OrgID: tk.Org.ID, UserID: tk.Owner.User.ID, Role: "owner"}
	pubOnly := true
	createdPub, err := vfs.CreateShareLink(ctx, sp.Slug, CreateShareLinkInput{
		TargetType:    ShareTargetFile,
		TargetPath:    "spec.md",
		PublishedOnly: &pubOnly,
	}, ownerCaller, ACLPermAdmin)
	if err != nil {
		t.Fatalf("create published_only share: %v", err)
	}

	resolvedPub, err := vfs.ResolveShareLinkByToken(ctx, createdPub.Token)
	if err != nil {
		t.Fatalf("resolve published_only share: %v", err)
	}
	payloadPub, err := vfs.ReadShareFile(ctx, resolvedPub, "")
	if err != nil {
		t.Fatalf("read published_only share: %v", err)
	}
	if !strings.Contains(string(payloadPub.Bytes), "PUBLISHED_SNAPSHOT_V1") || strings.Contains(string(payloadPub.Bytes), "UNPUBLISHED_DRAFT_V2") {
		t.Fatalf("published_only=true must pin to published v1 snapshot, got: %s", string(payloadPub.Bytes))
	}

	// Single-file with published_only=false reads latest active version (v2).
	pubFalse := false
	createdLive, err := vfs.CreateShareLink(ctx, sp.Slug, CreateShareLinkInput{
		TargetType:    ShareTargetFile,
		TargetPath:    "spec.md",
		PublishedOnly: &pubFalse,
	}, ownerCaller, ACLPermAdmin)
	if err != nil {
		t.Fatalf("create live share: %v", err)
	}
	resolvedLive, err := vfs.ResolveShareLinkByToken(ctx, createdLive.Token)
	if err != nil {
		t.Fatalf("resolve live share: %v", err)
	}
	payloadLive, err := vfs.ReadShareFile(ctx, resolvedLive, "")
	if err != nil {
		t.Fatalf("read live share: %v", err)
	}
	if !strings.Contains(string(payloadLive.Bytes), "UNPUBLISHED_DRAFT_V2") {
		t.Fatalf("published_only=false should read latest active bytes, got: %s", string(payloadLive.Bytes))
	}
}

func TestShareLink_FolderHardPrunesACLAndDraftsAndTraversal(t *testing.T) {
	ctx := context.Background()
	tk, vfs := setupPortalTestVFS(t)

	sp, err := tk.Store.CreateSpace(ctx, storage.CreateSpaceInput{
		OrgID:   tk.Org.ID,
		OwnerID: tk.Owner.User.ID,
		Slug:    "share-folder-" + uuid.NewString()[:6],
		Name:    "Share Folder Space",
		Kind:    "department",
	})
	if err != nil {
		t.Fatalf("create space: %v", err)
	}

	_, _ = vfs.CreateFolder(ctx, sp.Slug, "kit")
	_, _ = vfs.CreateFolder(ctx, sp.Slug, "kit/secret")
	_, _ = vfs.CreateFolder(ctx, sp.Slug, "outside")

	// Restrict kit/secret (sets acl_scope_id IS NOT NULL on files under kit/secret).
	if _, err := vfs.UpsertACLPolicy(ctx, sp.Slug, tk.Owner.User.ID, UpsertACLPolicyInput{
		TargetKind: ACLTargetFolder,
		TargetPath: "kit/secret",
		Mode:       ACLModeRestricted,
		Entries: []ACLEntry{
			{SubjectType: ACLSubjectUser, SubjectID: tk.Owner.User.ID, Effect: ACLEffectAllow, Permission: ACLPermAdmin},
		},
	}); err != nil {
		t.Fatalf("restrict kit/secret: %v", err)
	}

	// 1. Published non-restricted file under kit/.
	if _, err := vfs.WriteFile(ctx, sp.Slug, "kit/readme.md", []byte("KIT_PUBLIC_V1"), "text/markdown", tk.Owner.User.ID); err != nil {
		t.Fatalf("write kit/readme.md: %v", err)
	}
	if _, err := vfs.PublishDocument(ctx, sp.Slug, tk.Owner.User.ID, PublishDocInput{
		Path:          "kit/readme.md",
		PublishPolicy: PublishPolicyDirect,
	}); err != nil {
		t.Fatalf("publish kit/readme.md: %v", err)
	}

	// 2. Draft (unpublished) file under kit/.
	if _, err := vfs.WriteFile(ctx, sp.Slug, "kit/draft.md", []byte("KIT_DRAFT_SECRET"), "text/markdown", tk.Owner.User.ID); err != nil {
		t.Fatalf("write kit/draft.md: %v", err)
	}

	// 3. Published file inside ACL-restricted kit/secret/.
	if _, err := vfs.WriteFile(ctx, sp.Slug, "kit/secret/payroll.md", []byte("KIT_ACL_RESTRICTED"), "text/markdown", tk.Owner.User.ID); err != nil {
		t.Fatalf("write kit/secret/payroll.md: %v", err)
	}
	if _, err := vfs.PublishDocument(ctx, sp.Slug, tk.Owner.User.ID, PublishDocInput{
		Path:          "kit/secret/payroll.md",
		PublishPolicy: PublishPolicyDirect,
	}); err != nil {
		t.Fatalf("publish kit/secret/payroll.md: %v", err)
	}

	// 4. Published file outside kit/.
	if _, err := vfs.WriteFile(ctx, sp.Slug, "outside/other.md", []byte("OUTSIDE_SECRET"), "text/markdown", tk.Owner.User.ID); err != nil {
		t.Fatalf("write outside/other.md: %v", err)
	}
	if _, err := vfs.PublishDocument(ctx, sp.Slug, tk.Owner.User.ID, PublishDocInput{
		Path:          "outside/other.md",
		PublishPolicy: PublishPolicyDirect,
	}); err != nil {
		t.Fatalf("publish outside/other.md: %v", err)
	}

	ownerCaller := CallerIdentity{OrgID: tk.Org.ID, UserID: tk.Owner.User.ID, Role: "owner"}
	created, err := vfs.CreateShareLink(ctx, sp.Slug, CreateShareLinkInput{
		TargetType: ShareTargetFolder,
		TargetPath: "kit",
	}, ownerCaller, ACLPermAdmin)
	if err != nil {
		t.Fatalf("create folder share: %v", err)
	}

	resolved, err := vfs.ResolveShareLinkByToken(ctx, created.Token)
	if err != nil {
		t.Fatalf("resolve folder share: %v", err)
	}

	entries, err := vfs.ListShareFolderFiles(ctx, resolved, "")
	if err != nil {
		t.Fatalf("list folder share files: %v", err)
	}
	if len(entries) != 1 || entries[0].RelPath != "readme.md" {
		t.Fatalf("expected only published non-restricted readme.md, got %+v", entries)
	}

	// Reading authorized file succeeds.
	okPayload, err := vfs.ReadShareFile(ctx, resolved, "readme.md")
	if err != nil || string(okPayload.Bytes) != "KIT_PUBLIC_V1" {
		t.Fatalf("expected KIT_PUBLIC_V1, got err=%v payload=%+v", err, okPayload)
	}

	// Reading draft, ACL-restricted, or traversal paths must fail.
	for _, bad := range []string{
		"draft.md",
		"secret/payroll.md",
		"../outside/other.md",
		"/kit/readme.md",
		"sub/../../outside/other.md",
		"readme.md\x00.txt",
	} {
		if _, err := vfs.ReadShareFile(ctx, resolved, bad); !errors.Is(err, ErrShareTargetNotFound) {
			t.Fatalf("expected ErrShareTargetNotFound for %q, got %v", bad, err)
		}
	}
}

func TestShareLink_AtomicViewCounterAndGone(t *testing.T) {
	ctx := context.Background()
	tk, vfs := setupPortalTestVFS(t)

	sp, err := tk.Store.CreateSpace(ctx, storage.CreateSpaceInput{
		OrgID:   tk.Org.ID,
		OwnerID: tk.Owner.User.ID,
		Slug:    "share-views-" + uuid.NewString()[:6],
		Name:    "Share Views Space",
		Kind:    "department",
	})
	if err != nil {
		t.Fatalf("create space: %v", err)
	}
	if _, err := vfs.WriteFile(ctx, sp.Slug, "brief.md", []byte("# Brief\n"), "text/markdown", tk.Owner.User.ID); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if _, err := vfs.PublishDocument(ctx, sp.Slug, tk.Owner.User.ID, PublishDocInput{
		Path:          "brief.md",
		PublishPolicy: PublishPolicyDirect,
	}); err != nil {
		t.Fatalf("publish: %v", err)
	}

	ownerCaller := CallerIdentity{OrgID: tk.Org.ID, UserID: tk.Owner.User.ID, Role: "owner"}
	maxViews := 3
	created, err := vfs.CreateShareLink(ctx, sp.Slug, CreateShareLinkInput{
		TargetType: ShareTargetFile,
		TargetPath: "brief.md",
		MaxViews:   &maxViews,
	}, ownerCaller, ACLPermAdmin)
	if err != nil {
		t.Fatalf("create share link: %v", err)
	}

	// Race 10 concurrent consumers against max_views=3: exactly 3 must succeed, 7 must get ErrShareLinkGone.
	var succeeded, gone atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, cErr := vfs.ConsumeShareLinkView(ctx, created.Share.ID)
			if cErr == nil {
				succeeded.Add(1)
			} else if errors.Is(cErr, ErrShareLinkGone) {
				gone.Add(1)
			} else {
				t.Errorf("unexpected error: %v", cErr)
			}
		}()
	}
	wg.Wait()
	if succeeded.Load() != 3 || gone.Load() != 7 {
		t.Fatalf("expected 3 succeeded and 7 gone under concurrency, got succeeded=%d gone=%d", succeeded.Load(), gone.Load())
	}

	// Resolving exhausted link returns ErrShareLinkGone (410).
	if _, err := vfs.ResolveShareLinkByToken(ctx, created.Token); !errors.Is(err, ErrShareLinkGone) {
		t.Fatalf("expected ErrShareLinkGone after view exhaustion, got %v", err)
	}

	// Test revocation -> 410 GONE.
	created2, err := vfs.CreateShareLink(ctx, sp.Slug, CreateShareLinkInput{
		TargetType: ShareTargetFile,
		TargetPath: "brief.md",
	}, ownerCaller, ACLPermAdmin)
	if err != nil {
		t.Fatalf("create second share link: %v", err)
	}
	if err := vfs.RevokeShareLink(ctx, sp.Slug, created2.Share.ID, ownerCaller, ACLPermAdmin); err != nil {
		t.Fatalf("revoke share link: %v", err)
	}
	if _, err := vfs.ResolveShareLinkByToken(ctx, created2.Token); !errors.Is(err, ErrShareLinkGone) {
		t.Fatalf("expected ErrShareLinkGone after revoke, got %v", err)
	}

	// Test expiry -> 410 GONE.
	created3, err := vfs.CreateShareLink(ctx, sp.Slug, CreateShareLinkInput{
		TargetType: ShareTargetFile,
		TargetPath: "brief.md",
	}, ownerCaller, ACLPermAdmin)
	if err != nil {
		t.Fatalf("create third share link: %v", err)
	}
	if _, err := tk.Pool.Exec(ctx, `UPDATE share_links SET expires_at = now() - interval '1 minute' WHERE id = $1::uuid`, created3.Share.ID); err != nil {
		t.Fatalf("expire share link: %v", err)
	}
	if _, err := vfs.ResolveShareLinkByToken(ctx, created3.Token); !errors.Is(err, ErrShareLinkGone) {
		t.Fatalf("expected ErrShareLinkGone after expiry, got %v", err)
	}
	if _, err := vfs.ConsumeShareLinkView(ctx, created3.Share.ID); !errors.Is(err, ErrShareLinkGone) {
		t.Fatalf("expected ConsumeShareLinkView to return ErrShareLinkGone after expiry, got %v", err)
	}

	// Unknown token -> 404 NotFound (not 410).
	if _, err := vfs.ResolveShareLinkByToken(ctx, "nonexistent-random-token-xyz"); !errors.Is(err, ErrShareLinkNotFound) {
		t.Fatalf("expected ErrShareLinkNotFound for unknown token, got %v", err)
	}
}

func TestShareLink_UnitCryptoPolicyStatusAndAntiTraversal(t *testing.T) {
	// 1. 32-byte random token + SHA-256 hash
	tok1, hash1, err := generateShareToken()
	if err != nil {
		t.Fatalf("generateShareToken: %v", err)
	}
	tok2, hash2, err := generateShareToken()
	if err != nil {
		t.Fatalf("generateShareToken #2: %v", err)
	}
	if tok1 == tok2 || bytes.Equal(hash1, hash2) {
		t.Fatalf("expected unique random tokens and hashes")
	}
	if len(hash1) != 32 || !bytes.Equal(hash1, HashShareToken(tok1)) {
		t.Fatalf("expected 32-byte SHA-256 hash matching HashShareToken")
	}

	// 2. Password validation + bcrypt verification
	if err := validateSharePassword("abc"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected short password error, got %v", err)
	}
	if err := validateSharePassword("ValidPass123!"); err != nil {
		t.Fatalf("expected valid password, got %v", err)
	}

	// 3. Space policy allow_public_shares parser
	if explicit, allowed := parseAllowPublicSharesFlag([]byte(`{"allow_public_shares": false}`)); !explicit || allowed {
		t.Fatalf("expected explicit=true allowed=false, got explicit=%v allowed=%v", explicit, allowed)
	}
	if explicit, allowed := parseAllowPublicSharesFlag([]byte(`{"allow_public_shares": "false"}`)); !explicit || allowed {
		t.Fatalf("expected explicit=true allowed=false for string false, got explicit=%v allowed=%v", explicit, allowed)
	}
	if explicit, allowed := parseAllowPublicSharesFlag([]byte(`{}`)); explicit || !allowed {
		t.Fatalf("expected default allowed=true, got explicit=%v allowed=%v", explicit, allowed)
	}

	// 4. Status computation (active / revoked / expired / exhausted)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Minute)
	future := now.Add(time.Hour)
	max5 := 5
	if s := computeShareStatus(nil, &future, &max5, 2, now); s != ShareStatusActive {
		t.Fatalf("expected active, got %q", s)
	}
	if s := computeShareStatus(&past, &future, &max5, 2, now); s != ShareStatusRevoked {
		t.Fatalf("expected revoked, got %q", s)
	}
	if s := computeShareStatus(nil, &past, &max5, 2, now); s != ShareStatusExpired {
		t.Fatalf("expected expired, got %q", s)
	}
	if s := computeShareStatus(nil, &future, &max5, 5, now); s != ShareStatusExhausted {
		t.Fatalf("expected exhausted, got %q", s)
	}

	// 5. Anti-traversal for folder share subpaths
	combined, sub, err := sanitizeShareSubPath("docs/public", "guide/intro.md")
	if err != nil || combined != "docs/public/guide/intro.md" || sub != "guide/intro.md" {
		t.Fatalf("unexpected sanitizeShareSubPath valid result: combined=%q sub=%q err=%v", combined, sub, err)
	}
	for _, bad := range []string{"../secret.md", "/etc/passwd", "a/../../secret.md", "foo\x00.md", ".trash/a.md"} {
		if _, _, err := sanitizeShareSubPath("docs/public", bad); !errors.Is(err, ErrShareTargetNotFound) {
			t.Fatalf("expected ErrShareTargetNotFound for %q, got %v", bad, err)
		}
	}

	// 6. Concurrent rate limiter under -race
	limiter := NewSharePasswordRateLimiter(time.Minute, time.Minute, 5, 16)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			key := "198.51.100.1|tok"
			limiter.RecordFailure(key, now.Add(time.Duration(idx)*time.Second))
			limiter.Check(key, now.Add(time.Duration(idx)*time.Second))
		}(i)
	}
	wg.Wait()
	if allowed, retryAfter := limiter.Check("198.51.100.1|tok", now.Add(10*time.Second)); allowed || retryAfter <= 0 {
		t.Fatalf("expected locked key after 8 failures, got allowed=%v retryAfter=%d", allowed, retryAfter)
	}
	limiter.Reset("198.51.100.1|tok")
	if allowed, _ := limiter.Check("198.51.100.1|tok", now.Add(11*time.Second)); !allowed {
		t.Fatalf("expected allowed after reset")
	}

	// 7. Unsafe inline MIME / extension check for previewability
	if isShareTextPreviewable("evil.html", "text/html", []byte("<script>alert(1)</script>")) {
		t.Fatalf("html must never be marked text-previewable")
	}
	if isShareTextPreviewable("evil.svg", "image/svg+xml", []byte("<svg></svg>")) {
		t.Fatalf("svg must never be marked text-previewable")
	}
	if !isShareTextPreviewable("notes.md", "text/markdown", []byte("# Safe Markdown")) {
		t.Fatalf("markdown should be text-previewable")
	}
}
