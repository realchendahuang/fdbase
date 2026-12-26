package kb

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/fdbase/fdbase/server/internal/platform/drivers"
)

const (
	ShareTargetFile   = "file"
	ShareTargetFolder = "folder"

	ShareStatusActive    = "active"
	ShareStatusRevoked   = "revoked"
	ShareStatusExpired   = "expired"
	ShareStatusExhausted = "exhausted"

	EventKBShareLinkCreated  = "kb.share_link.created"
	EventKBShareLinkRevoked  = "kb.share_link.revoked"
	EventKBShareLinkAccessed = "kb.share_link.accessed"

	shareTokenBytes         = 32
	shareMaxPasswordBytes   = 72 // bcrypt maximum effective length
	shareMinPasswordBytes   = 4
	shareMaxLabelRunes      = 120
	shareMaxTitleRunes      = 120
	shareMaxWatermarkRunes  = 120
	shareMaxExpiryDays      = 3650
	shareMaxPreviewTextSize = 2 << 20 // 2 MiB inline text preview cap
)

var (
	ErrShareLinkNotFound        = errors.New("kb: share link not found")
	ErrShareLinkGone            = errors.New("kb: share link revoked, expired, or view limit reached")
	ErrShareLinkLocked          = errors.New("kb: share link requires password verification")
	ErrShareLinkInvalidPassword = errors.New("kb: invalid share link password")
	ErrShareLinkRateLimited     = errors.New("kb: too many share link password attempts")
	ErrShareLinkDisabled        = fmt.Errorf("%w: public share links are disabled by space policy", ErrACLForbidden)
	ErrShareTargetNotFound      = errors.New("kb: shared file or folder not found")
	ErrShareDownloadDisabled    = errors.New("kb: raw download is disabled for this share link")
)

// ShareWatermark carries optional display watermark metadata for a read-only share link.
type ShareWatermark struct {
	Enabled bool   `json:"enabled"`
	Text    string `json:"text,omitempty"`
}

// ShareLink is the authenticated management view of a controlled read-only share link.
// Never exposes token_hash or password_hash.
type ShareLink struct {
	ID            string         `json:"id"`
	SpaceSlug     string         `json:"space_slug"`
	TargetType    string         `json:"target_type"` // "file" | "folder"
	TargetID      string         `json:"target_id"`
	TargetPath    string         `json:"target_path"`
	Title         string         `json:"title,omitempty"`
	Label         string         `json:"label,omitempty"`
	HasPassword   bool           `json:"has_password"`
	PublishedOnly bool           `json:"published_only"`
	VersionPin    *int           `json:"version_pin,omitempty"`
	AllowDownload bool           `json:"allow_download"`
	Watermark     ShareWatermark `json:"watermark"`
	MaxViews      *int           `json:"max_views,omitempty"`
	ViewCount     int            `json:"view_count"`
	Status        string         `json:"status"` // "active" | "revoked" | "expired" | "exhausted"
	ExpiresAt     *time.Time     `json:"expires_at,omitempty"`
	RevokedAt     *time.Time     `json:"revoked_at,omitempty"`
	CreatedBy     string         `json:"created_by,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
}

// CreateShareLinkInput configures POST /api/v1/spaces/{slug}/shares.
type CreateShareLinkInput struct {
	TargetType    string     `json:"target_type"` // "file" | "folder"
	TargetPath    string     `json:"target_path"`
	Title         string     `json:"title,omitempty"`
	Label         string     `json:"label,omitempty"`
	Password      string     `json:"password,omitempty"`
	PublishedOnly *bool      `json:"published_only,omitempty"`
	VersionPin    *int       `json:"version_pin,omitempty"`
	AllowDownload *bool      `json:"allow_download,omitempty"`
	WatermarkText string     `json:"watermark_text,omitempty"`
	MaxViews      *int       `json:"max_views,omitempty"`
	ExpiresInDays *int       `json:"expires_in_days,omitempty"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
}

// CreateShareLinkResult returns the created share link plus the one-time 32-byte random token.
type CreateShareLinkResult struct {
	Share ShareLink `json:"share"`
	Token string    `json:"token"`
}

// ListShareLinksResult wraps GET /api/v1/spaces/{slug}/shares.
type ListShareLinksResult struct {
	Items []ShareLink `json:"items"`
}

// ShareResolvedLink holds server-side resolved share link state for public request handling.
// Never serialize this struct directly to public HTTP responses.
type ShareResolvedLink struct {
	ID              string
	OrgID           string
	SpaceID         string
	SpaceSlug       string
	TargetType      string
	TargetID        string
	TargetPath      string
	Title           string
	Label           string
	HasPassword     bool
	PasswordHash    string
	PasswordVersion int
	PublishedOnly   bool
	VersionPin      *int
	AllowDownload   bool
	WatermarkText   string
	MaxViews        *int
	ViewCount       int
	ExpiresAt       *time.Time
	RevokedAt       *time.Time
}

// PublicShareEntry represents a single visible published file inside a shared folder.
// Zero internal identifiers (no org_id, user_id, space_id, space_slug, mount_path, or file_id).
type PublicShareEntry struct {
	Name               string    `json:"name"`
	RelPath            string    `json:"rel_path"`
	SizeBytes          int64     `json:"size_bytes"`
	MimeType           string    `json:"mime_type"`
	PublishedVersionNo int       `json:"published_version_no,omitempty"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// PublicShareMeta is the zero-leak public metadata payload for GET /api/v1/public/shares/{token}.
type PublicShareMeta struct {
	TargetType         string             `json:"target_type"` // "file" | "folder"
	Title              string             `json:"title"`
	Label              string             `json:"label,omitempty"`
	FileName           string             `json:"file_name,omitempty"`
	MimeType           string             `json:"mime_type,omitempty"`
	SizeBytes          int64              `json:"size_bytes,omitempty"`
	PublishedVersionNo int                `json:"published_version_no,omitempty"`
	HasPassword        bool               `json:"has_password"`
	Unlocked           bool               `json:"unlocked"`
	AllowDownload      bool               `json:"allow_download"`
	Watermark          ShareWatermark     `json:"watermark"`
	ExpiresAt          *time.Time         `json:"expires_at,omitempty"`
	MaxViews           *int               `json:"max_views,omitempty"`
	ViewCount          int                `json:"view_count"`
	IsText             bool               `json:"is_text,omitempty"`
	Content            string             `json:"content,omitempty"`
	Files              []PublicShareEntry `json:"files,omitempty"`
}

// PublicShareFilePayload holds a resolved file payload ready for safe HTTP streaming or preview.
type PublicShareFilePayload struct {
	FileName           string
	RelPath            string
	MimeType           string
	SizeBytes          int64
	Bytes              []byte
	IsText             bool
	PublishedVersionNo int
	AllowDownload      bool
	Watermark          ShareWatermark
}

// HashShareToken returns the SHA-256 digest stored in share_links.token_hash.
func HashShareToken(rawToken string) []byte {
	sum := sha256.Sum256([]byte(strings.TrimSpace(rawToken)))
	return sum[:]
}

func generateShareToken() (rawToken string, tokenHash []byte, err error) {
	var buf [shareTokenBytes]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", nil, fmt.Errorf("kb: generate share token: %w", err)
	}
	rawToken = base64.RawURLEncoding.EncodeToString(buf[:])
	return rawToken, HashShareToken(rawToken), nil
}

func validateSharePassword(pw string) error {
	if pw == "" {
		return nil
	}
	if len(pw) < shareMinPasswordBytes {
		return fmt.Errorf("%w: password must be at least %d characters", ErrInvalidInput, shareMinPasswordBytes)
	}
	if len(pw) > shareMaxPasswordBytes {
		return fmt.Errorf("%w: password must be at most %d bytes", ErrInvalidInput, shareMaxPasswordBytes)
	}
	return nil
}

// VerifySharePassword checks a plaintext password against a resolved share link's bcrypt hash.
func VerifySharePassword(link *ShareResolvedLink, password string) error {
	if link == nil {
		return ErrShareLinkNotFound
	}
	if !link.HasPassword {
		return nil
	}
	if strings.TrimSpace(password) == "" || len(password) > shareMaxPasswordBytes {
		return ErrShareLinkInvalidPassword
	}
	if err := bcrypt.CompareHashAndPassword([]byte(link.PasswordHash), []byte(password)); err != nil {
		return ErrShareLinkInvalidPassword
	}
	return nil
}

func computeShareStatus(revokedAt, expiresAt *time.Time, maxViews *int, viewCount int, now time.Time) string {
	if revokedAt != nil {
		return ShareStatusRevoked
	}
	if expiresAt != nil && !expiresAt.After(now) {
		return ShareStatusExpired
	}
	if maxViews != nil && viewCount >= *maxViews {
		return ShareStatusExhausted
	}
	return ShareStatusActive
}

func buildShareWatermark(text string) ShareWatermark {
	t := strings.TrimSpace(text)
	return ShareWatermark{
		Enabled: t != "",
		Text:    t,
	}
}

// --- Per-IP+Token Password Rate Limiter ---

type shareRateBucket struct {
	failures    []time.Time
	lockedUntil time.Time
	lastSeen    time.Time
}

// SharePasswordRateLimiter bounds brute-force password verification attempts per (clientIP, tokenHash).
type SharePasswordRateLimiter struct {
	mu          sync.Mutex
	buckets     map[string]*shareRateBucket
	lastSweep   time.Time
	window      time.Duration
	lockout     time.Duration
	maxFailures int
	maxBuckets  int
}

// NewSharePasswordRateLimiter constructs a bounded per-IP+token rate limiter.
func NewSharePasswordRateLimiter(window, lockout time.Duration, maxFailures, maxBuckets int) *SharePasswordRateLimiter {
	if window <= 0 {
		window = 5 * time.Minute
	}
	if lockout <= 0 {
		lockout = 5 * time.Minute
	}
	if maxFailures <= 0 {
		maxFailures = 5
	}
	if maxBuckets <= 0 {
		maxBuckets = 10000
	}
	return &SharePasswordRateLimiter{
		buckets:     make(map[string]*shareRateBucket),
		window:      window,
		lockout:     lockout,
		maxFailures: maxFailures,
		maxBuckets:  maxBuckets,
	}
}

// Check reports whether key is currently allowed to attempt password verification.
func (l *SharePasswordRateLimiter) Check(key string, now time.Time) (allowed bool, retryAfterSec int) {
	if l == nil {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.maybeSweepLocked(now)
	b, ok := l.buckets[key]
	if !ok {
		return true, 0
	}
	if b.lockedUntil.After(now) {
		sec := int(b.lockedUntil.Sub(now).Seconds()) + 1
		if sec < 1 {
			sec = 1
		}
		return false, sec
	}
	return true, 0
}

// RecordFailure records a failed verification attempt and returns whether key is now locked out.
func (l *SharePasswordRateLimiter) RecordFailure(key string, now time.Time) (locked bool, retryAfterSec int) {
	if l == nil {
		return false, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.maybeSweepLocked(now)
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= l.maxBuckets {
			l.evictOldestLocked(now)
		}
		b = &shareRateBucket{}
		l.buckets[key] = b
	}
	cutoff := now.Add(-l.window)
	kept := b.failures[:0]
	for _, ts := range b.failures {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	kept = append(kept, now)
	b.failures = kept
	b.lastSeen = now
	if len(b.failures) >= l.maxFailures {
		b.lockedUntil = now.Add(l.lockout)
		sec := int(l.lockout.Seconds())
		if sec < 1 {
			sec = 1
		}
		return true, sec
	}
	return false, 0
}

// Reset clears failure history for key after a successful password verification.
func (l *SharePasswordRateLimiter) Reset(key string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	delete(l.buckets, key)
	l.mu.Unlock()
}

func (l *SharePasswordRateLimiter) maybeSweepLocked(now time.Time) {
	if !l.lastSweep.IsZero() && now.Sub(l.lastSweep) < time.Minute && len(l.buckets) < l.maxBuckets {
		return
	}
	l.lastSweep = now
	expiry := now.Add(-l.window)
	for k, b := range l.buckets {
		if b.lockedUntil.After(now) {
			continue
		}
		if b.lastSeen.Before(expiry) {
			delete(l.buckets, k)
		}
	}
}

func (l *SharePasswordRateLimiter) evictOldestLocked(now time.Time) {
	l.lastSweep = time.Time{}
	l.maybeSweepLocked(now)
	if len(l.buckets) < l.maxBuckets {
		return
	}
	var oldestKey string
	var oldestTime time.Time
	first := true
	for k, b := range l.buckets {
		if first || b.lastSeen.Before(oldestTime) {
			oldestKey = k
			oldestTime = b.lastSeen
			first = false
		}
	}
	if oldestKey != "" {
		delete(l.buckets, oldestKey)
	}
}

// --- Space Policy & ACL Enforcement ---

func parseAllowPublicSharesFlag(rawJSON []byte) (explicit bool, allowed bool) {
	if len(rawJSON) == 0 {
		return false, true
	}
	var m map[string]any
	if err := json.Unmarshal(rawJSON, &m); err != nil || m == nil {
		return false, true
	}
	v, ok := m["allow_public_shares"]
	if !ok {
		return false, true
	}
	switch tv := v.(type) {
	case bool:
		return true, tv
	case string:
		lower := strings.ToLower(strings.TrimSpace(tv))
		if lower == "false" || lower == "0" || lower == "no" {
			return true, false
		}
		if lower == "true" || lower == "1" || lower == "yes" {
			return true, true
		}
	}
	return false, true
}

// CheckSpaceAllowPublicShares enforces the space policy `allow_public_shares` check.
// Checks spaces.refinery_policy->>'allow_public_shares' (and organizations.settings->>'allow_public_shares').
// When either explicitly sets allow_public_shares=false, share link creation is rejected with ErrShareLinkDisabled.
func (s *VFSService) CheckSpaceAllowPublicShares(ctx context.Context, space spaceRecord) error {
	if s == nil || s.pool == nil {
		return ErrDatabaseRequired
	}
	var spacePolicyRaw, orgSettingsRaw []byte
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(sp.refinery_policy, '{}'::jsonb),
		       COALESCE(o.settings, '{}'::jsonb)
		FROM spaces sp
		JOIN organizations o ON o.id = sp.org_id
		WHERE sp.id = $1::uuid
		LIMIT 1
	`, space.ID).Scan(&spacePolicyRaw, &orgSettingsRaw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: %s", ErrSpaceNotFound, space.Slug)
		}
		return fmt.Errorf("kb: check space allow_public_shares policy: %w", err)
	}
	if explicit, allowed := parseAllowPublicSharesFlag(orgSettingsRaw); explicit && !allowed {
		return ErrShareLinkDisabled
	}
	if explicit, allowed := parseAllowPublicSharesFlag(spacePolicyRaw); explicit && !allowed {
		return ErrShareLinkDisabled
	}
	return nil
}

// CreateShareLink creates a controlled read-only share link for a single file or folder.
// Enforces:
//  1. Space policy `allow_public_shares` check
//  2. Caller SpaceACL ∩ PathACL >= write/manage check
//  3. 32-byte random token (returned once; SHA-256 hash persisted)
//  4. Optional bcrypt password hash, expiry, max_views, published_only, allow_download, watermark_text
//  5. Audit CloudEvent emission
func (s *VFSService) CreateShareLink(
	ctx context.Context,
	spaceSlug string,
	in CreateShareLinkInput,
	caller CallerIdentity,
	l1SpacePerm string,
) (*CreateShareLinkResult, error) {
	if s == nil || s.pool == nil {
		return nil, ErrDatabaseRequired
	}
	space, err := s.lookupSpace(ctx, spaceSlug)
	if err != nil {
		return nil, err
	}

	// 1. Enforce space policy allow_public_shares.
	if err := s.CheckSpaceAllowPublicShares(ctx, space); err != nil {
		return nil, err
	}

	// 2. Enforce caller SpaceACL ∩ PathACL write/manage check.
	if strings.TrimSpace(l1SpacePerm) == "" {
		resolvedPerm, pErr := s.ResolveCallerSpacePerm(ctx, space, caller)
		if pErr != nil {
			return nil, pErr
		}
		l1SpacePerm = resolvedPerm
	}
	if aclPermRank(l1SpacePerm) < aclPermRank(ACLPermWrite) {
		return nil, ErrACLForbidden
	}

	targetType := strings.ToLower(strings.TrimSpace(in.TargetType))
	if targetType != ShareTargetFile && targetType != ShareTargetFolder {
		return nil, fmt.Errorf("%w: target_type must be 'file' or 'folder'", ErrInvalidInput)
	}

	isDir := targetType == ShareTargetFolder
	cleanPath, err := sanitizeRelPath(in.TargetPath, false)
	if err != nil {
		return nil, err
	}
	if _, err := s.EnforcePathACL(ctx, space.ID, cleanPath, isDir, caller, l1SpacePerm, ACLPermWrite); err != nil {
		return nil, err
	}

	// Resolve target_id & verify target exists.
	var targetID string
	var defaultTitle string
	if targetType == ShareTargetFile {
		var fileID string
		err := s.pool.QueryRow(ctx, `
			SELECT id::text FROM space_files
			WHERE space_id = $1::uuid AND rel_path = $2 AND deleted_at IS NULL
			LIMIT 1
		`, space.ID, cleanPath).Scan(&fileID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, fmt.Errorf("%w: %s", ErrFileNotFound, cleanPath)
			}
			return nil, fmt.Errorf("kb: lookup share target file: %w", err)
		}
		targetID = fileID
		defaultTitle = path.Base(cleanPath)
	} else {
		exists, fErr := s.folderExistsAnywhere(ctx, space, cleanPath)
		if fErr != nil {
			return nil, fErr
		}
		if !exists {
			return nil, fmt.Errorf("%w: %s", ErrFolderNotFound, cleanPath)
		}
		folderID, fErr := s.ensureSpaceFolderRowID(ctx, space.ID, cleanPath)
		if fErr != nil {
			return nil, fErr
		}
		targetID = folderID
		defaultTitle = path.Base(cleanPath)
	}

	// Validate inputs.
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = defaultTitle
	}
	if utf8.RuneCountInString(title) > shareMaxTitleRunes {
		return nil, fmt.Errorf("%w: title exceeds %d characters", ErrInvalidInput, shareMaxTitleRunes)
	}
	label := strings.TrimSpace(in.Label)
	if utf8.RuneCountInString(label) > shareMaxLabelRunes {
		return nil, fmt.Errorf("%w: label exceeds %d characters", ErrInvalidInput, shareMaxLabelRunes)
	}
	watermarkText := strings.TrimSpace(in.WatermarkText)
	if utf8.RuneCountInString(watermarkText) > shareMaxWatermarkRunes {
		return nil, fmt.Errorf("%w: watermark_text exceeds %d characters", ErrInvalidInput, shareMaxWatermarkRunes)
	}

	if err := validateSharePassword(in.Password); err != nil {
		return nil, err
	}
	var passwordHash any
	if in.Password != "" {
		hashed, hErr := bcrypt.GenerateFromPassword([]byte(in.Password), bcrypt.DefaultCost)
		if hErr != nil {
			return nil, fmt.Errorf("kb: hash share password: %w", hErr)
		}
		passwordHash = string(hashed)
	}

	publishedOnly := true
	if in.PublishedOnly != nil {
		publishedOnly = *in.PublishedOnly
	}
	if targetType == ShareTargetFolder {
		// Folder links ALWAYS enforce published-only visibility.
		publishedOnly = true
	}

	allowDownload := true
	if in.AllowDownload != nil {
		allowDownload = *in.AllowDownload
	}

	var versionPinArg any
	if in.VersionPin != nil {
		if *in.VersionPin <= 0 {
			return nil, fmt.Errorf("%w: version_pin must be positive", ErrInvalidInput)
		}
		versionPinArg = *in.VersionPin
	}

	var maxViewsArg any
	if in.MaxViews != nil {
		if *in.MaxViews <= 0 {
			return nil, fmt.Errorf("%w: max_views must be positive", ErrInvalidInput)
		}
		maxViewsArg = *in.MaxViews
	}

	now := s.now()
	var expiresAt *time.Time
	if in.ExpiresAt != nil {
		t := in.ExpiresAt.UTC()
		if !t.After(now) {
			return nil, fmt.Errorf("%w: expires_at must be in the future", ErrInvalidInput)
		}
		expiresAt = &t
	} else if in.ExpiresInDays != nil {
		if *in.ExpiresInDays <= 0 || *in.ExpiresInDays > shareMaxExpiryDays {
			return nil, fmt.Errorf("%w: expires_in_days must be between 1 and %d", ErrInvalidInput, shareMaxExpiryDays)
		}
		t := now.Add(time.Duration(*in.ExpiresInDays) * 24 * time.Hour)
		expiresAt = &t
	}

	rawToken, tokenHash, err := generateShareToken()
	if err != nil {
		return nil, err
	}

	var (
		link        ShareLink
		pwHashOut   sql.NullString
		verPinOut   sql.NullInt32
		maxViewsOut sql.NullInt32
		expOut      sql.NullTime
		revOut      sql.NullTime
		wmTextOut   string
	)
	err = s.pool.QueryRow(ctx, `
		INSERT INTO share_links (
			org_id, space_id, token_hash, target_type, target_id,
			password_hash, watermark_text, allow_download, max_views,
			expires_at, created_by, version_pin, published_only,
			label, title, target_path, password_version, updated_at
		)
		VALUES (
			$1::uuid, $2::uuid, $3, $4, $5::uuid,
			$6, $7, $8, $9,
			$10, $11::uuid, $12, $13,
			$14, $15, $16, 1, now()
		)
		RETURNING id::text, target_type, target_id::text, target_path,
		          title, label, password_hash, published_only, version_pin,
		          allow_download, watermark_text, max_views, view_count,
		          expires_at, revoked_at, COALESCE(created_by::text, ''),
		          created_at, updated_at
	`,
		space.OrgID, space.ID, tokenHash, targetType, targetID,
		passwordHash, watermarkText, allowDownload, maxViewsArg,
		expiresAt, nullableUUID(caller.UserID), versionPinArg, publishedOnly,
		label, title, cleanPath,
	).Scan(
		&link.ID, &link.TargetType, &link.TargetID, &link.TargetPath,
		&link.Title, &link.Label, &pwHashOut, &link.PublishedOnly, &verPinOut,
		&link.AllowDownload, &wmTextOut, &maxViewsOut, &link.ViewCount,
		&expOut, &revOut, &link.CreatedBy,
		&link.CreatedAt, &link.UpdatedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("kb: insert share_link: %w", err)
	}

	link.SpaceSlug = space.Slug
	link.HasPassword = pwHashOut.Valid && pwHashOut.String != ""
	link.Watermark = buildShareWatermark(wmTextOut)
	if verPinOut.Valid {
		v := int(verPinOut.Int32)
		link.VersionPin = &v
	}
	if maxViewsOut.Valid {
		v := int(maxViewsOut.Int32)
		link.MaxViews = &v
	}
	if expOut.Valid {
		t := expOut.Time.UTC()
		link.ExpiresAt = &t
	}
	if revOut.Valid {
		t := revOut.Time.UTC()
		link.RevokedAt = &t
	}
	link.CreatedAt = link.CreatedAt.UTC()
	link.UpdatedAt = link.UpdatedAt.UTC()
	link.Status = computeShareStatus(link.RevokedAt, link.ExpiresAt, link.MaxViews, link.ViewCount, now)

	s.emitShareAuditEvent(ctx, space, EventKBShareLinkCreated, link.ID, map[string]any{
		"target_type":    link.TargetType,
		"target_path":    link.TargetPath,
		"published_only": link.PublishedOnly,
		"allow_download": link.AllowDownload,
		"has_password":   link.HasPassword,
		"has_watermark":  link.Watermark.Enabled,
		"max_views":      link.MaxViews,
		"actor_id":       caller.UserID,
	})

	return &CreateShareLinkResult{
		Share: link,
		Token: rawToken,
	}, nil
}

// ListShareLinks returns all single-file and folder share links for spaceSlug.
func (s *VFSService) ListShareLinks(ctx context.Context, spaceSlug string) (*ListShareLinksResult, error) {
	if s == nil || s.pool == nil {
		return nil, ErrDatabaseRequired
	}
	space, err := s.lookupSpace(ctx, spaceSlug)
	if err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id::text, target_type, target_id::text, COALESCE(target_path, ''),
		       COALESCE(title, ''), COALESCE(label, ''), password_hash,
		       published_only, version_pin, allow_download,
		       COALESCE(watermark_text, ''), max_views, view_count,
		       expires_at, revoked_at, COALESCE(created_by::text, ''),
		       created_at, updated_at
		FROM share_links
		WHERE space_id = $1::uuid
		  AND target_type IN ('file', 'folder')
		ORDER BY created_at DESC, id DESC
	`, space.ID)
	if err != nil {
		return nil, fmt.Errorf("kb: list share_links: %w", err)
	}
	defer rows.Close()

	now := s.now()
	items := make([]ShareLink, 0)
	for rows.Next() {
		var (
			link        ShareLink
			pwHashOut   sql.NullString
			verPinOut   sql.NullInt32
			maxViewsOut sql.NullInt32
			expOut      sql.NullTime
			revOut      sql.NullTime
			wmTextOut   string
		)
		if err := rows.Scan(
			&link.ID, &link.TargetType, &link.TargetID, &link.TargetPath,
			&link.Title, &link.Label, &pwHashOut,
			&link.PublishedOnly, &verPinOut, &link.AllowDownload,
			&wmTextOut, &maxViewsOut, &link.ViewCount,
			&expOut, &revOut, &link.CreatedBy,
			&link.CreatedAt, &link.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("kb: scan share_link: %w", err)
		}
		link.SpaceSlug = space.Slug
		link.HasPassword = pwHashOut.Valid && pwHashOut.String != ""
		link.Watermark = buildShareWatermark(wmTextOut)
		if verPinOut.Valid {
			v := int(verPinOut.Int32)
			link.VersionPin = &v
		}
		if maxViewsOut.Valid {
			v := int(maxViewsOut.Int32)
			link.MaxViews = &v
		}
		if expOut.Valid {
			t := expOut.Time.UTC()
			link.ExpiresAt = &t
		}
		if revOut.Valid {
			t := revOut.Time.UTC()
			link.RevokedAt = &t
		}
		link.CreatedAt = link.CreatedAt.UTC()
		link.UpdatedAt = link.UpdatedAt.UTC()
		link.Status = computeShareStatus(link.RevokedAt, link.ExpiresAt, link.MaxViews, link.ViewCount, now)
		items = append(items, link)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &ListShareLinksResult{Items: items}, nil
}

// RevokeShareLink marks a share link as revoked (so subsequent public access returns 410 GONE).
// Enforces SpaceACL ∩ PathACL write/manage check on the share target before revoking.
func (s *VFSService) RevokeShareLink(
	ctx context.Context,
	spaceSlug, linkID string,
	caller CallerIdentity,
	l1SpacePerm string,
) error {
	if s == nil || s.pool == nil {
		return ErrDatabaseRequired
	}
	if _, err := uuid.Parse(strings.TrimSpace(linkID)); err != nil {
		return ErrShareLinkNotFound
	}
	space, err := s.lookupSpace(ctx, spaceSlug)
	if err != nil {
		return err
	}

	if strings.TrimSpace(l1SpacePerm) == "" {
		resolvedPerm, pErr := s.ResolveCallerSpacePerm(ctx, space, caller)
		if pErr != nil {
			return pErr
		}
		l1SpacePerm = resolvedPerm
	}
	if aclPermRank(l1SpacePerm) < aclPermRank(ACLPermWrite) {
		return ErrACLForbidden
	}

	var targetType, targetPath string
	err = s.pool.QueryRow(ctx, `
		SELECT target_type, COALESCE(target_path, '')
		FROM share_links
		WHERE id = $1::uuid AND space_id = $2::uuid AND target_type IN ('file', 'folder')
		LIMIT 1
	`, linkID, space.ID).Scan(&targetType, &targetPath)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrShareLinkNotFound
		}
		return fmt.Errorf("kb: lookup share_link for revoke: %w", err)
	}

	if targetPath != "" {
		if _, aclErr := s.EnforcePathACL(ctx, space.ID, targetPath, targetType == ShareTargetFolder, caller, l1SpacePerm, ACLPermWrite); aclErr != nil {
			return aclErr
		}
	}

	tag, err := s.pool.Exec(ctx, `
		UPDATE share_links
		SET revoked_at = COALESCE(revoked_at, now()), updated_at = now()
		WHERE id = $1::uuid AND space_id = $2::uuid AND target_type IN ('file', 'folder')
	`, linkID, space.ID)
	if err != nil {
		return fmt.Errorf("kb: revoke share_link: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrShareLinkNotFound
	}

	s.emitShareAuditEvent(ctx, space, EventKBShareLinkRevoked, linkID, map[string]any{
		"target_type": targetType,
		"target_path": targetPath,
		"actor_id":    caller.UserID,
	})
	return nil
}

// ResolveShareLinkByToken resolves a share link from its plaintext token (via SHA-256 token_hash).
// Returns ErrShareLinkNotFound (404) if token does not exist, or ErrShareLinkGone (410) if
// revoked, expired, or view_count >= max_views.
func (s *VFSService) ResolveShareLinkByToken(ctx context.Context, rawToken string) (*ShareResolvedLink, error) {
	if s == nil || s.pool == nil {
		return nil, ErrDatabaseRequired
	}
	trimmed := strings.TrimSpace(rawToken)
	if trimmed == "" {
		return nil, ErrShareLinkNotFound
	}
	return s.resolveShareLinkQuery(ctx, `
		SELECT l.id::text, l.org_id::text, l.space_id::text, sp.slug,
		       l.target_type, l.target_id::text, COALESCE(l.target_path, ''),
		       COALESCE(l.title, ''), COALESCE(l.label, ''),
		       COALESCE(l.password_hash, ''), l.password_version,
		       l.published_only, l.version_pin, l.allow_download,
		       COALESCE(l.watermark_text, ''), l.max_views, l.view_count,
		       l.expires_at, l.revoked_at
		FROM share_links l
		JOIN spaces sp ON sp.id = l.space_id
		WHERE l.token_hash = $1
		  AND l.target_type IN ('file', 'folder')
		LIMIT 1
	`, HashShareToken(trimmed))
}

// ResolveShareLinkByID resolves an active share link by its UUID (e.g. from a verified session cookie).
func (s *VFSService) ResolveShareLinkByID(ctx context.Context, linkID string) (*ShareResolvedLink, error) {
	if s == nil || s.pool == nil {
		return nil, ErrDatabaseRequired
	}
	if _, err := uuid.Parse(strings.TrimSpace(linkID)); err != nil {
		return nil, ErrShareLinkNotFound
	}
	return s.resolveShareLinkQuery(ctx, `
		SELECT l.id::text, l.org_id::text, l.space_id::text, sp.slug,
		       l.target_type, l.target_id::text, COALESCE(l.target_path, ''),
		       COALESCE(l.title, ''), COALESCE(l.label, ''),
		       COALESCE(l.password_hash, ''), l.password_version,
		       l.published_only, l.version_pin, l.allow_download,
		       COALESCE(l.watermark_text, ''), l.max_views, l.view_count,
		       l.expires_at, l.revoked_at
		FROM share_links l
		JOIN spaces sp ON sp.id = l.space_id
		WHERE l.id = $1::uuid
		  AND l.target_type IN ('file', 'folder')
		LIMIT 1
	`, linkID)
}

func (s *VFSService) resolveShareLinkQuery(ctx context.Context, query string, arg any) (*ShareResolvedLink, error) {
	var (
		link        ShareResolvedLink
		verPinOut   sql.NullInt32
		maxViewsOut sql.NullInt32
		expOut      sql.NullTime
		revOut      sql.NullTime
	)
	err := s.pool.QueryRow(ctx, query, arg).Scan(
		&link.ID, &link.OrgID, &link.SpaceID, &link.SpaceSlug,
		&link.TargetType, &link.TargetID, &link.TargetPath,
		&link.Title, &link.Label,
		&link.PasswordHash, &link.PasswordVersion,
		&link.PublishedOnly, &verPinOut, &link.AllowDownload,
		&link.WatermarkText, &maxViewsOut, &link.ViewCount,
		&expOut, &revOut,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrShareLinkNotFound
		}
		return nil, fmt.Errorf("kb: resolve share_link: %w", err)
	}
	link.HasPassword = link.PasswordHash != ""
	if verPinOut.Valid {
		v := int(verPinOut.Int32)
		link.VersionPin = &v
	}
	if maxViewsOut.Valid {
		v := int(maxViewsOut.Int32)
		link.MaxViews = &v
	}
	if expOut.Valid {
		t := expOut.Time.UTC()
		link.ExpiresAt = &t
	}
	if revOut.Valid {
		t := revOut.Time.UTC()
		link.RevokedAt = &t
	}

	now := s.now()
	if computeShareStatus(link.RevokedAt, link.ExpiresAt, link.MaxViews, link.ViewCount, now) != ShareStatusActive {
		return nil, ErrShareLinkGone
	}
	return &link, nil
}

// ConsumeShareLinkView atomically increments view_count in PostgreSQL only while the link is
// not revoked, not expired, and below max_views. Returns ErrShareLinkGone (410) when 0 rows update.
func (s *VFSService) ConsumeShareLinkView(ctx context.Context, linkID string) (int, error) {
	if s == nil || s.pool == nil {
		return 0, ErrDatabaseRequired
	}
	if _, err := uuid.Parse(strings.TrimSpace(linkID)); err != nil {
		return 0, ErrShareLinkNotFound
	}
	var newCount int
	err := s.pool.QueryRow(ctx, `
		UPDATE share_links
		SET view_count = view_count + 1
		WHERE id = $1::uuid
		  AND revoked_at IS NULL
		  AND (expires_at IS NULL OR expires_at > now())
		  AND (max_views IS NULL OR view_count < max_views)
		RETURNING view_count
	`, linkID).Scan(&newCount)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrShareLinkGone
		}
		return 0, fmt.Errorf("kb: increment share_link view_count: %w", err)
	}
	return newCount, nil
}

// sanitizeShareSubPath validates a relative path requested inside a folder share link
// and prevents any directory traversal outside link.TargetPath.
func sanitizeShareSubPath(rootFolder, requestedRel string) (spaceRelPath string, displayRelPath string, err error) {
	cleanRoot, err := sanitizeRelPath(rootFolder, false)
	if err != nil {
		return "", "", ErrShareTargetNotFound
	}
	trimmed := strings.TrimSpace(requestedRel)
	if trimmed == "" || trimmed == "." {
		return cleanRoot, "", nil
	}
	cleanSub, err := sanitizeRelPath(trimmed, false)
	if err != nil {
		return "", "", ErrShareTargetNotFound
	}
	combined := cleanRoot + "/" + cleanSub
	if !strings.HasPrefix(combined, cleanRoot+"/") {
		return "", "", ErrShareTargetNotFound
	}
	return combined, cleanSub, nil
}

// ListShareFolderFiles lists published, non-restricted files within a folder share link.
// Hard-prunes `acl_scope_id IS NOT NULL`, enforces `lifecycle_status = 'published'`,
// excludes `raw_archive`, and defends against path traversal.
func (s *VFSService) ListShareFolderFiles(ctx context.Context, link *ShareResolvedLink, subPath string) ([]PublicShareEntry, error) {
	if s == nil || s.pool == nil {
		return nil, ErrDatabaseRequired
	}
	if link == nil || link.TargetType != ShareTargetFolder {
		return nil, ErrShareTargetNotFound
	}
	cleanRoot, err := sanitizeRelPath(link.TargetPath, false)
	if err != nil {
		return nil, ErrShareTargetNotFound
	}
	searchPrefix := cleanRoot
	if strings.TrimSpace(subPath) != "" {
		combined, _, sErr := sanitizeShareSubPath(cleanRoot, subPath)
		if sErr != nil {
			return nil, sErr
		}
		searchPrefix = combined
	}

	restrictedPolicies, err := s.loadSpaceRestrictedPoliciesFresh(ctx, link.SpaceID)
	if err != nil {
		return nil, err
	}

	likePrefix := escapeLikePrefix(searchPrefix) + "/%"
	rows, err := s.pool.Query(ctx, `
		SELECT f.rel_path, f.size_bytes, COALESCE(f.mime_type, ''), f.updated_at,
		       COALESCE(g.published_version_no, 0)
		FROM space_files f
		JOIN kb_doc_governance g ON g.file_id = f.id
		WHERE f.space_id = $1::uuid
		  AND f.deleted_at IS NULL
		  AND g.acl_scope_id IS NULL
		  AND g.lifecycle_status = 'published'
		  AND g.published_version_no IS NOT NULL
		  AND g.published_version_no > 0
		  AND COALESCE(f.source_role, 'canonical') <> 'raw_archive'
		  AND f.rel_path LIKE $2 ESCAPE '\'
		ORDER BY f.rel_path ASC
	`, link.SpaceID, likePrefix)
	if err != nil {
		return nil, fmt.Errorf("kb: list share folder files: %w", err)
	}
	defer rows.Close()

	rootPrefix := cleanRoot + "/"
	entries := make([]PublicShareEntry, 0)
	for rows.Next() {
		var (
			spaceRelPath string
			sizeBytes    int64
			mimeType     string
			updatedAt    time.Time
			pubVerNo     int
		)
		if err := rows.Scan(&spaceRelPath, &sizeBytes, &mimeType, &updatedAt, &pubVerNo); err != nil {
			return nil, fmt.Errorf("kb: scan share folder file: %w", err)
		}
		if !strings.HasPrefix(spaceRelPath, rootPrefix) {
			continue
		}
		if isPathRestrictedByPolicies(spaceRelPath, false, restrictedPolicies) {
			continue
		}
		rel := strings.TrimPrefix(spaceRelPath, rootPrefix)
		if mimeType == "" {
			mimeType = detectMimeType(spaceRelPath)
		}
		entries = append(entries, PublicShareEntry{
			Name:               path.Base(rel),
			RelPath:            rel,
			SizeBytes:          sizeBytes,
			MimeType:           mimeType,
			PublishedVersionNo: pubVerNo,
			UpdatedAt:          updatedAt.UTC(),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

// ReadShareFile reads the authorized file bytes for a single-file or folder share link.
//   - Single-file with `published_only = true`: pins strictly to `published_version_no` snapshot.
//   - Single-file with `version_pin`: reads that pinned `version_no` snapshot.
//   - Folder link: validates anti-traversal under `link.TargetPath`, hard-prunes `acl_scope_id IS NOT NULL`
//     (and fresh restricted ACL policies), enforces `lifecycle_status = 'published'`, and reads published snapshot.
func (s *VFSService) ReadShareFile(ctx context.Context, link *ShareResolvedLink, requestedRelPath string) (*PublicShareFilePayload, error) {
	if s == nil || s.pool == nil {
		return nil, ErrDatabaseRequired
	}
	if link == nil {
		return nil, ErrShareLinkNotFound
	}
	space, err := s.lookupSpaceByID(ctx, link.SpaceID)
	if err != nil {
		return nil, ErrShareTargetNotFound
	}

	var (
		fileID       string
		spaceRelPath string
		displayRel   string
		mimeType     string
		sizeBytes    int64
		lifecycle    string
		aclScopeID   sql.NullString
		pubVerNo     sql.NullInt32
		sourceRole   string
	)

	if link.TargetType == ShareTargetFile {
		err = s.pool.QueryRow(ctx, `
			SELECT f.id::text, f.rel_path, COALESCE(f.mime_type, ''), f.size_bytes,
			       COALESCE(g.lifecycle_status, 'draft'), g.acl_scope_id::text,
			       g.published_version_no, COALESCE(f.source_role, 'canonical')
			FROM space_files f
			LEFT JOIN kb_doc_governance g ON g.file_id = f.id
			WHERE f.id = $1::uuid AND f.space_id = $2::uuid AND f.deleted_at IS NULL
			LIMIT 1
		`, link.TargetID, link.SpaceID).Scan(
			&fileID, &spaceRelPath, &mimeType, &sizeBytes,
			&lifecycle, &aclScopeID, &pubVerNo, &sourceRole,
		)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, ErrShareTargetNotFound
			}
			return nil, fmt.Errorf("kb: lookup single-file share target: %w", err)
		}
		displayRel = path.Base(spaceRelPath)
	} else if link.TargetType == ShareTargetFolder {
		if strings.TrimSpace(requestedRelPath) == "" {
			return nil, ErrShareTargetNotFound
		}
		combined, cleanSub, sErr := sanitizeShareSubPath(link.TargetPath, requestedRelPath)
		if sErr != nil {
			return nil, sErr
		}
		restrictedPolicies, pErr := s.loadSpaceRestrictedPoliciesFresh(ctx, link.SpaceID)
		if pErr != nil {
			return nil, pErr
		}
		if isPathRestrictedByPolicies(combined, false, restrictedPolicies) {
			return nil, ErrShareTargetNotFound
		}

		err = s.pool.QueryRow(ctx, `
			SELECT f.id::text, f.rel_path, COALESCE(f.mime_type, ''), f.size_bytes,
			       g.lifecycle_status, g.acl_scope_id::text,
			       g.published_version_no, COALESCE(f.source_role, 'canonical')
			FROM space_files f
			JOIN kb_doc_governance g ON g.file_id = f.id
			WHERE f.space_id = $1::uuid
			  AND f.rel_path = $2
			  AND f.deleted_at IS NULL
			  AND g.acl_scope_id IS NULL
			  AND g.lifecycle_status = 'published'
			  AND g.published_version_no IS NOT NULL
			  AND g.published_version_no > 0
			  AND COALESCE(f.source_role, 'canonical') <> 'raw_archive'
			LIMIT 1
		`, link.SpaceID, combined).Scan(
			&fileID, &spaceRelPath, &mimeType, &sizeBytes,
			&lifecycle, &aclScopeID, &pubVerNo, &sourceRole,
		)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, ErrShareTargetNotFound
			}
			return nil, fmt.Errorf("kb: lookup folder share file: %w", err)
		}
		displayRel = cleanSub
	} else {
		return nil, ErrShareTargetNotFound
	}

	// Determine which exact snapshot/bytes to read.
	var (
		rawBytes  []byte
		versionNo int
	)
	if link.TargetType == ShareTargetFolder {
		if lifecycle != LifecyclePublished || !pubVerNo.Valid || pubVerNo.Int32 <= 0 {
			return nil, ErrShareTargetNotFound
		}
		versionNo = int(pubVerNo.Int32)
		rawBytes, err = s.ReadVersionBytes(ctx, space, fileID, spaceRelPath, versionNo)
		if err != nil {
			return nil, ErrShareTargetNotFound
		}
	} else if link.PublishedOnly {
		// Dual-track KB governance preserves published_version_no while a v2 draft is edited;
		// pin strictly to the immutable published snapshot unless deprecated/archived.
		if !pubVerNo.Valid || pubVerNo.Int32 <= 0 || lifecycle == LifecycleDeprecated || lifecycle == LifecycleArchived {
			return nil, ErrShareTargetNotFound
		}
		versionNo = int(pubVerNo.Int32)
		rawBytes, err = s.ReadVersionBytes(ctx, space, fileID, spaceRelPath, versionNo)
		if err != nil {
			return nil, ErrShareTargetNotFound
		}
	} else if link.VersionPin != nil && *link.VersionPin > 0 {
		versionNo = *link.VersionPin
		rawBytes, err = s.ReadVersionBytes(ctx, space, fileID, spaceRelPath, versionNo)
		if err != nil {
			return nil, ErrShareTargetNotFound
		}
	} else {
		// Current active file bytes (published_only = false on single-file link).
		rawBytes, versionNo, err = s.readCurrentShareFileBytes(ctx, space, fileID, spaceRelPath)
		if err != nil {
			return nil, ErrShareTargetNotFound
		}
	}

	if mimeType == "" {
		mimeType = detectMimeType(spaceRelPath)
	}
	return &PublicShareFilePayload{
		FileName:           filepath.Base(spaceRelPath),
		RelPath:            displayRel,
		MimeType:           mimeType,
		SizeBytes:          int64(len(rawBytes)),
		Bytes:              rawBytes,
		IsText:             isShareTextPreviewable(spaceRelPath, mimeType, rawBytes),
		PublishedVersionNo: versionNo,
		AllowDownload:      link.AllowDownload,
		Watermark:          buildShareWatermark(link.WatermarkText),
	}, nil
}

func (s *VFSService) readCurrentShareFileBytes(ctx context.Context, space spaceRecord, fileID, relPath string) ([]byte, int, error) {
	var latestVer sql.NullInt32
	_ = s.pool.QueryRow(ctx, `
		SELECT MAX(version_no) FROM space_file_versions WHERE file_id = $1::uuid
	`, fileID).Scan(&latestVer)
	if latestVer.Valid && latestVer.Int32 > 0 {
		if raw, err := s.ReadVersionBytes(ctx, space, fileID, relPath, int(latestVer.Int32)); err == nil {
			return raw, int(latestVer.Int32), nil
		}
	}
	h, err := s.getSpaceHandleForSpace(space)
	if err != nil {
		return nil, 0, err
	}
	raw, err := h.root.ReadFile(relPath)
	if err != nil {
		return nil, 0, err
	}
	return raw, int(latestVer.Int32), nil
}

func isShareTextPreviewable(filename, mimeType string, content []byte) bool {
	if len(content) > shareMaxPreviewTextSize {
		return false
	}
	if isUnsafeInlineExtension(filename) || isUnsafeInlineMime(mimeType) {
		return false
	}
	ext := strings.ToLower(path.Ext(filename))
	switch ext {
	case ".md", ".markdown", ".txt", ".csv", ".tsv", ".json", ".yaml", ".yml", ".log":
		return utf8.Valid(content)
	}
	baseMime := strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0]))
	if baseMime == "text/plain" || baseMime == "text/markdown" || baseMime == "text/csv" || baseMime == "application/json" {
		return utf8.Valid(content)
	}
	return false
}

// BuildPublicShareMeta constructs the zero-leak public metadata payload for a share link.
// When unlocked is false (password-protected link before verification), omits file contents and directory listings.
func (s *VFSService) BuildPublicShareMeta(ctx context.Context, link *ShareResolvedLink, unlocked bool) (*PublicShareMeta, error) {
	if link == nil {
		return nil, ErrShareLinkNotFound
	}
	meta := &PublicShareMeta{
		TargetType:    link.TargetType,
		Title:         link.Title,
		Label:         link.Label,
		HasPassword:   link.HasPassword,
		Unlocked:      unlocked,
		AllowDownload: link.AllowDownload,
		Watermark:     buildShareWatermark(link.WatermarkText),
		ExpiresAt:     link.ExpiresAt,
		MaxViews:      link.MaxViews,
		ViewCount:     link.ViewCount,
	}
	if !unlocked {
		return meta, nil
	}

	if link.TargetType == ShareTargetFile {
		payload, err := s.ReadShareFile(ctx, link, "")
		if err != nil {
			return nil, err
		}
		meta.FileName = payload.FileName
		meta.MimeType = payload.MimeType
		meta.SizeBytes = payload.SizeBytes
		meta.PublishedVersionNo = payload.PublishedVersionNo
		meta.IsText = payload.IsText
		if payload.IsText {
			meta.Content = string(payload.Bytes)
		}
		return meta, nil
	}

	files, err := s.ListShareFolderFiles(ctx, link, "")
	if err != nil {
		return nil, err
	}
	meta.Files = files
	return meta, nil
}

func (s *VFSService) emitShareAuditEvent(ctx context.Context, space spaceRecord, eventType, linkID string, detail map[string]any) {
	if s == nil || s.eventBus == nil {
		return
	}
	if detail == nil {
		detail = map[string]any{}
	}
	detail["share_link_id"] = linkID
	detail["space_slug"] = space.Slug
	data, err := json.Marshal(detail)
	if err != nil {
		return
	}
	_ = s.eventBus.Publish(ctx, drivers.Event{
		SpecVersion: drivers.CloudEventsSpecVersion,
		ID:          uuid.NewString(),
		Type:        eventType,
		Source:      "/modules/kb/share_links",
		OrgID:       space.OrgID,
		SpaceID:     space.ID,
		SubjectURI:  fmt.Sprintf("fdb://%s/kb/share/%s", space.Slug, linkID),
		Time:        s.now(),
		Data:        data,
	})
}
