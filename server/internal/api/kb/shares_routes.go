package kb

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fdbase/fdbase/server/internal/api/httpx"
	"github.com/fdbase/fdbase/server/internal/core/auth"
	coreops "github.com/fdbase/fdbase/server/internal/core/ops"
	modkb "github.com/fdbase/fdbase/server/internal/modules/kb"
	platformcrypto "github.com/fdbase/fdbase/server/internal/platform/crypto"
	"github.com/fdbase/fdbase/server/internal/storage"
)

const (
	// ShareUnlockCookieName is the HttpOnly short-lived cookie issued after POST /api/v1/public/shares/{token}/verify.
	ShareUnlockCookieName = "fdbase_share_unlock"

	shareUnlockCookiePath  = "/api/v1/public/shares"
	shareUnlockCookiePref  = "suk1"
	shareUnlockHMACDomain  = "share-link-unlock-cookie:v1"
	shareUnlockCookieTTL   = 30 * time.Minute
	shareRateWindow        = 5 * time.Minute
	shareRateLockout       = 5 * time.Minute
	shareRateMaxFailures   = 5
	shareRateMaxBuckets    = 10000
	shareSecurityCSP       = "default-src 'none'; sandbox"
	shareSecurityNoSniff   = "nosniff"
	shareSecurityReferrer  = "no-referrer"
	shareSecurityCacheCtrl = "private, no-store"
)

func init() {
	httpx.RegisterCodedErrorMapper(func(err error) (int, string) {
		switch {
		case errors.Is(err, modkb.ErrShareLinkGone):
			return http.StatusGone, "SHARE_LINK_GONE"
		case errors.Is(err, modkb.ErrShareLinkNotFound):
			return http.StatusNotFound, "SHARE_LINK_NOT_FOUND"
		case errors.Is(err, modkb.ErrShareTargetNotFound):
			return http.StatusNotFound, "SHARE_TARGET_NOT_FOUND"
		case errors.Is(err, modkb.ErrShareLinkLocked):
			return http.StatusUnauthorized, "SHARE_LINK_LOCKED"
		case errors.Is(err, modkb.ErrShareLinkInvalidPassword):
			return http.StatusUnauthorized, "SHARE_LINK_INVALID_PASSWORD"
		case errors.Is(err, modkb.ErrShareLinkRateLimited):
			return http.StatusTooManyRequests, "SHARE_LINK_RATE_LIMITED"
		case errors.Is(err, modkb.ErrShareDownloadDisabled):
			return http.StatusForbidden, "SHARE_DOWNLOAD_DISABLED"
		case errors.Is(err, modkb.ErrShareLinkDisabled):
			return http.StatusForbidden, "FORBIDDEN"
		default:
			return 0, ""
		}
	})
}

// ShareLinkService abstracts the KB share link operations needed by HTTP routes.
// Satisfied by *modkb.VFSService and by lightweight test fakes.
type ShareLinkService interface {
	CreateShareLink(ctx context.Context, spaceSlug string, in modkb.CreateShareLinkInput, caller modkb.CallerIdentity, l1SpacePerm string) (*modkb.CreateShareLinkResult, error)
	ListShareLinks(ctx context.Context, spaceSlug string) (*modkb.ListShareLinksResult, error)
	RevokeShareLink(ctx context.Context, spaceSlug, linkID string, caller modkb.CallerIdentity, l1SpacePerm string) error
	ResolveShareLinkByToken(ctx context.Context, rawToken string) (*modkb.ShareResolvedLink, error)
	ConsumeShareLinkView(ctx context.Context, linkID string) (int, error)
	ReadShareFile(ctx context.Context, link *modkb.ShareResolvedLink, requestedRelPath string) (*modkb.PublicShareFilePayload, error)
	BuildPublicShareMeta(ctx context.Context, link *modkb.ShareResolvedLink, unlocked bool) (*modkb.PublicShareMeta, error)
}

var _ ShareLinkService = (*modkb.VFSService)(nil)

// ShareLinkRoutesConfig configures RegisterShareLinkRoutes.
type ShareLinkRoutesConfig struct {
	Service ShareLinkService
	Store   storage.Store
	Auth    *auth.Service
	Audit   *coreops.AuditService
	Vault   *platformcrypto.Vault
	Limiter *modkb.SharePasswordRateLimiter
	Now     func() time.Time
}

type shareLinkHTTPHandler struct {
	cfg     ShareLinkRoutesConfig
	limiter *modkb.SharePasswordRateLimiter
	nowFn   func() time.Time

	keyMu       sync.Mutex
	fallbackKey []byte
}

// RegisterShareLinkRoutes mounts controlled read-only share_links management and public routes
// onto a standard Go 1.22+ *http.ServeMux:
//   - GET    /api/v1/spaces/{slug}/shares
//   - POST   /api/v1/spaces/{slug}/shares
//   - DELETE /api/v1/spaces/{slug}/shares
//   - DELETE /api/v1/spaces/{slug}/shares/{id}
//   - GET    /api/v1/public/shares/{token}
//   - POST   /api/v1/public/shares/{token}/verify
func RegisterShareLinkRoutes(mux *http.ServeMux, cfg ShareLinkRoutesConfig) {
	if mux == nil {
		return
	}
	limiter := cfg.Limiter
	if limiter == nil {
		limiter = modkb.NewSharePasswordRateLimiter(shareRateWindow, shareRateLockout, shareRateMaxFailures, shareRateMaxBuckets)
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	h := &shareLinkHTTPHandler{
		cfg:     cfg,
		limiter: limiter,
		nowFn:   nowFn,
	}

	mux.HandleFunc("GET /api/v1/spaces/{slug}/shares", h.handleListShares)
	mux.HandleFunc("POST /api/v1/spaces/{slug}/shares", h.handleCreateShare)
	mux.HandleFunc("DELETE /api/v1/spaces/{slug}/shares", h.handleDeleteShare)
	mux.HandleFunc("DELETE /api/v1/spaces/{slug}/shares/{id}", h.handleDeleteShare)
	mux.HandleFunc("GET /api/v1/public/shares/{token}", h.handlePublicGetShare)
	mux.HandleFunc("POST /api/v1/public/shares/{token}/verify", h.handlePublicVerifyShare)
}

// --- Safe MIME & Security Header Helpers ---

// IsUnsafeShareInlineFile reports whether a filename or MIME type must NEVER be rendered inline
// and must instead carry Content-Disposition: attachment + sandbox CSP + nosniff.
func IsUnsafeShareInlineFile(filename, mimeType string) bool {
	switch strings.ToLower(path.Ext(strings.TrimSpace(filename))) {
	case ".html", ".htm", ".svg", ".svgz", ".xml", ".xhtml", ".mhtml", ".js", ".mjs", ".cjs":
		return true
	}
	base := strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0]))
	switch base {
	case "", "application/octet-stream":
		return true
	case "text/html", "application/xhtml+xml", "image/svg+xml",
		"application/xml", "text/xml",
		"text/javascript", "application/javascript", "application/x-javascript":
		return true
	}
	// Allow-list strictly safe inline MIME types; treat all other types as non-safe inline MIME.
	switch base {
	case "text/plain", "text/markdown", "text/csv", "application/json",
		"application/pdf", "image/png", "image/jpeg", "image/gif", "image/webp":
		return false
	default:
		return true
	}
}

func formatShareAttachmentDisposition(filename string) string {
	var safe strings.Builder
	for _, r := range filename {
		if r >= 0x20 && r <= 0x7e && r != '"' && r != '\\' && r != ';' {
			safe.WriteRune(r)
		} else if r > 0x7e {
			safe.WriteByte('_')
		}
	}
	asciiName := safe.String()
	if asciiName == "" {
		asciiName = "download"
	}
	encoded := url.PathEscape(filename)
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, asciiName, encoded)
}

func applyPublicShareSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("Referrer-Policy", shareSecurityReferrer)
	w.Header().Set("Cache-Control", shareSecurityCacheCtrl)
	w.Header().Set("X-Content-Type-Options", shareSecurityNoSniff)
}

func writeShareJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeShareCodedError(w http.ResponseWriter, status int, code, message string) {
	writeShareJSON(w, status, map[string]any{
		"status": status,
		"code":   code,
		"detail": message,
		"error":  message,
	})
}

func writeShareMappedError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, modkb.ErrShareLinkGone):
		writeShareCodedError(w, http.StatusGone, "SHARE_LINK_GONE", "share link has been revoked, expired, or reached its view limit")
	case errors.Is(err, modkb.ErrShareLinkNotFound):
		writeShareCodedError(w, http.StatusNotFound, "SHARE_LINK_NOT_FOUND", "share link not found")
	case errors.Is(err, modkb.ErrShareTargetNotFound), errors.Is(err, modkb.ErrFileNotFound), errors.Is(err, modkb.ErrFolderNotFound), errors.Is(err, modkb.ErrSpaceNotFound), errors.Is(err, storage.ErrNotFound):
		writeShareCodedError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
	case errors.Is(err, modkb.ErrShareLinkLocked):
		writeShareCodedError(w, http.StatusUnauthorized, "SHARE_LINK_LOCKED", "password verification required")
	case errors.Is(err, modkb.ErrShareLinkInvalidPassword):
		writeShareCodedError(w, http.StatusUnauthorized, "SHARE_LINK_INVALID_PASSWORD", "invalid share password")
	case errors.Is(err, modkb.ErrShareLinkRateLimited):
		writeShareCodedError(w, http.StatusTooManyRequests, "SHARE_LINK_RATE_LIMITED", "too many password attempts; please retry later")
	case errors.Is(err, modkb.ErrShareDownloadDisabled):
		writeShareCodedError(w, http.StatusForbidden, "SHARE_DOWNLOAD_DISABLED", "raw download is disabled for this share link")
	case errors.Is(err, modkb.ErrShareLinkDisabled), errors.Is(err, modkb.ErrACLForbidden):
		writeShareCodedError(w, http.StatusForbidden, "FORBIDDEN", err.Error())
	case errors.Is(err, modkb.ErrInvalidInput), errors.Is(err, modkb.ErrInvalidPath), errors.Is(err, modkb.ErrInvalidSpaceSlug), errors.Is(err, modkb.ErrPathEscape):
		writeShareCodedError(w, http.StatusBadRequest, "INVALID_INPUT", err.Error())
	default:
		writeShareCodedError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "internal server error")
	}
}

// --- HMAC-Signed Share Unlock Cookie ---

type shareUnlockCookieClaims struct {
	ShareLinkID     string `json:"sid"`
	PasswordVersion int    `json:"pv"`
	Exp             int64  `json:"exp"`
}

func (h *shareLinkHTTPHandler) ensureFallbackKey() ([]byte, error) {
	h.keyMu.Lock()
	defer h.keyMu.Unlock()
	if len(h.fallbackKey) == 32 {
		return h.fallbackKey, nil
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate share cookie key: %w", err)
	}
	h.fallbackKey = key
	return h.fallbackKey, nil
}

func (h *shareLinkHTTPHandler) signUnlockCookie(linkID string, passwordVersion int, expiresAt time.Time) (string, error) {
	if passwordVersion <= 0 {
		passwordVersion = 1
	}
	raw, err := json.Marshal(shareUnlockCookieClaims{
		ShareLinkID:     linkID,
		PasswordVersion: passwordVersion,
		Exp:             expiresAt.UTC().Unix(),
	})
	if err != nil {
		return "", err
	}
	payloadB64 := base64.RawURLEncoding.EncodeToString(raw)
	signingInput := shareUnlockCookiePref + "." + payloadB64

	var mac []byte
	if h.cfg.Vault != nil {
		mac, err = h.cfg.Vault.HMACSign(shareUnlockHMACDomain, []byte(signingInput))
		if err != nil {
			return "", err
		}
	} else {
		key, kErr := h.ensureFallbackKey()
		if kErr != nil {
			return "", kErr
		}
		m := hmac.New(sha256.New, key)
		_, _ = m.Write([]byte(signingInput))
		mac = m.Sum(nil)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(mac), nil
}

func (h *shareLinkHTTPHandler) verifyUnlockCookie(rawCookie string, now time.Time) (shareUnlockCookieClaims, bool) {
	val := strings.TrimSpace(rawCookie)
	dot1 := strings.IndexByte(val, '.')
	if dot1 != len(shareUnlockCookiePref) || val[:dot1] != shareUnlockCookiePref {
		return shareUnlockCookieClaims{}, false
	}
	dot2 := strings.LastIndexByte(val, '.')
	if dot2 <= dot1+1 || dot2 >= len(val)-1 {
		return shareUnlockCookieClaims{}, false
	}
	payloadB64 := val[dot1+1 : dot2]
	if strings.IndexByte(payloadB64, '.') >= 0 {
		return shareUnlockCookieClaims{}, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(val[dot2+1:])
	if err != nil || len(sig) != sha256.Size {
		return shareUnlockCookieClaims{}, false
	}
	signingInput := []byte(val[:dot2])
	if h.cfg.Vault != nil {
		if !h.cfg.Vault.HMACVerify(shareUnlockHMACDomain, signingInput, sig) {
			return shareUnlockCookieClaims{}, false
		}
	} else {
		h.keyMu.Lock()
		key := append([]byte(nil), h.fallbackKey...)
		h.keyMu.Unlock()
		if len(key) != 32 {
			return shareUnlockCookieClaims{}, false
		}
		m := hmac.New(sha256.New, key)
		_, _ = m.Write(signingInput)
		if subtle.ConstantTimeCompare(m.Sum(nil), sig) != 1 {
			return shareUnlockCookieClaims{}, false
		}
	}
	payloadJSON, err := base64.RawURLEncoding.DecodeString(payloadB64)
	if err != nil {
		return shareUnlockCookieClaims{}, false
	}
	var claims shareUnlockCookieClaims
	if err := json.Unmarshal(payloadJSON, &claims); err != nil {
		return shareUnlockCookieClaims{}, false
	}
	if strings.TrimSpace(claims.ShareLinkID) == "" || claims.PasswordVersion <= 0 || claims.Exp <= now.UTC().Unix() {
		return shareUnlockCookieClaims{}, false
	}
	return claims, true
}

func (h *shareLinkHTTPHandler) resolveSpaceAndCaller(ctx context.Context, slug, requiredPerm string) (storage.Space, modkb.CallerIdentity, string, error) {
	caller, hasCaller := modkb.CallerFromContext(ctx)
	var sp storage.Space
	if h.cfg.Store != nil {
		var err error
		sp, err = h.cfg.Store.GetSpaceBySlug(ctx, httpx.CurrentOrgID(ctx), slug)
		if err != nil {
			return storage.Space{}, caller, "", err
		}
	} else {
		sp = storage.Space{Slug: slug}
	}

	if h.cfg.Auth == nil {
		return sp, caller, modkb.ACLPermAdmin, nil
	}
	if !hasCaller {
		return storage.Space{}, caller, "", modkb.ErrACLForbidden
	}
	p, ok := auth.PrincipalFromContext(ctx)
	if !ok {
		return storage.Space{}, caller, "", modkb.ErrACLForbidden
	}
	perm, err := h.cfg.Auth.EffectiveSpacePerm(ctx, p.User.ID, sp.ID)
	if err != nil {
		return storage.Space{}, caller, "", err
	}
	if auth.PermissionRank(perm) < auth.PermissionRank(requiredPerm) {
		return storage.Space{}, caller, "", modkb.ErrACLForbidden
	}
	return sp, caller, perm, nil
}

// --- Authenticated Space Share Management Endpoints ---

func (h *shareLinkHTTPHandler) handleListShares(w http.ResponseWriter, r *http.Request) {
	if h.cfg.Service == nil {
		writeShareCodedError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "share link service unavailable")
		return
	}
	slug := strings.TrimSpace(r.PathValue("slug"))
	sp, _, _, err := h.resolveSpaceAndCaller(r.Context(), slug, auth.PermRead)
	if err != nil {
		writeShareMappedError(w, err)
		return
	}
	res, err := h.cfg.Service.ListShareLinks(r.Context(), sp.Slug)
	if err != nil {
		writeShareMappedError(w, err)
		return
	}
	writeShareJSON(w, http.StatusOK, res)
}

func (h *shareLinkHTTPHandler) handleCreateShare(w http.ResponseWriter, r *http.Request) {
	if h.cfg.Service == nil {
		writeShareCodedError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "share link service unavailable")
		return
	}
	slug := strings.TrimSpace(r.PathValue("slug"))
	sp, caller, l1Perm, err := h.resolveSpaceAndCaller(r.Context(), slug, auth.PermWrite)
	if err != nil {
		writeShareMappedError(w, err)
		return
	}

	var in modkb.CreateShareLinkInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := dec.Decode(&in); err != nil {
		writeShareCodedError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid JSON request body")
		return
	}

	res, err := h.cfg.Service.CreateShareLink(r.Context(), sp.Slug, in, caller, l1Perm)
	if err != nil {
		writeShareMappedError(w, err)
		return
	}
	if h.cfg.Audit != nil {
		actor := httpx.CurrentActor(r.Context())
		h.cfg.Audit.Record(r.Context(), coreops.AuditWriteInput{
			OrgID:      sp.OrgID,
			SpaceID:    sp.ID,
			ActorType:  actor.Type,
			ActorID:    actor.ID,
			Action:     modkb.EventKBShareLinkCreated,
			TargetType: "share_link",
			TargetID:   res.Share.ID,
			Detail: map[string]any{
				"target_type":    res.Share.TargetType,
				"target_path":    res.Share.TargetPath,
				"published_only": res.Share.PublishedOnly,
				"allow_download": res.Share.AllowDownload,
				"has_password":   res.Share.HasPassword,
				"has_watermark":  res.Share.Watermark.Enabled,
			},
		})
	}
	writeShareJSON(w, http.StatusCreated, res)
}

func (h *shareLinkHTTPHandler) handleDeleteShare(w http.ResponseWriter, r *http.Request) {
	if h.cfg.Service == nil {
		writeShareCodedError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "share link service unavailable")
		return
	}
	slug := strings.TrimSpace(r.PathValue("slug"))
	linkID := strings.TrimSpace(r.PathValue("id"))
	if linkID == "" {
		linkID = strings.TrimSpace(r.URL.Query().Get("id"))
	}
	if linkID == "" {
		writeShareCodedError(w, http.StatusBadRequest, "INVALID_INPUT", "share link id is required")
		return
	}

	sp, caller, l1Perm, err := h.resolveSpaceAndCaller(r.Context(), slug, auth.PermWrite)
	if err != nil {
		writeShareMappedError(w, err)
		return
	}
	if err := h.cfg.Service.RevokeShareLink(r.Context(), sp.Slug, linkID, caller, l1Perm); err != nil {
		writeShareMappedError(w, err)
		return
	}
	if h.cfg.Audit != nil {
		actor := httpx.CurrentActor(r.Context())
		h.cfg.Audit.Record(r.Context(), coreops.AuditWriteInput{
			OrgID:      sp.OrgID,
			SpaceID:    sp.ID,
			ActorType:  actor.Type,
			ActorID:    actor.ID,
			Action:     modkb.EventKBShareLinkRevoked,
			TargetType: "share_link",
			TargetID:   linkID,
		})
	}
	writeShareJSON(w, http.StatusOK, map[string]any{
		"revoked": true,
		"id":      linkID,
	})
}

// --- Public Share Endpoints (Zero Internal ID Leak + Safe MIME / Sandbox CSP) ---

func (h *shareLinkHTTPHandler) isShareUnlocked(r *http.Request, link *modkb.ShareResolvedLink) bool {
	if !link.HasPassword {
		return true
	}
	cookie, err := r.Cookie(ShareUnlockCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return false
	}
	claims, ok := h.verifyUnlockCookie(cookie.Value, h.nowFn())
	if !ok {
		return false
	}
	expectedVer := link.PasswordVersion
	if expectedVer <= 0 {
		expectedVer = 1
	}
	return claims.ShareLinkID == link.ID && claims.PasswordVersion == expectedVer
}

func (h *shareLinkHTTPHandler) handlePublicGetShare(w http.ResponseWriter, r *http.Request) {
	applyPublicShareSecurityHeaders(w)
	if h.cfg.Service == nil {
		writeShareCodedError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "share link service unavailable")
		return
	}
	rawToken := strings.TrimSpace(r.PathValue("token"))
	if rawToken == "" {
		writeShareCodedError(w, http.StatusNotFound, "SHARE_LINK_NOT_FOUND", "share link not found")
		return
	}

	link, err := h.cfg.Service.ResolveShareLinkByToken(r.Context(), rawToken)
	if err != nil {
		writeShareMappedError(w, err)
		return
	}

	unlocked := h.isShareUnlocked(r, link)
	q := r.URL.Query()
	wantRaw := q.Get("download") == "1" || strings.EqualFold(q.Get("download"), "true") || q.Get("raw") == "1"
	subPath := strings.TrimSpace(q.Get("path"))

	if !unlocked {
		if wantRaw || subPath != "" {
			writeShareCodedError(w, http.StatusUnauthorized, "SHARE_LINK_LOCKED", "password verification required")
			return
		}
		meta, mErr := h.cfg.Service.BuildPublicShareMeta(r.Context(), link, false)
		if mErr != nil {
			writeShareMappedError(w, mErr)
			return
		}
		writeShareJSON(w, http.StatusOK, meta)
		return
	}

	// Atomically increment view_count before serving content; returns 410 GONE if revoked/expired/exhausted.
	newViewCount, err := h.cfg.Service.ConsumeShareLinkView(r.Context(), link.ID)
	if err != nil {
		writeShareMappedError(w, err)
		return
	}
	link.ViewCount = newViewCount

	if h.cfg.Audit != nil {
		h.cfg.Audit.Record(r.Context(), coreops.AuditWriteInput{
			OrgID:      link.OrgID,
			SpaceID:    link.SpaceID,
			ActorType:  "public",
			ActorID:    "anonymous",
			Action:     modkb.EventKBShareLinkAccessed,
			TargetType: "share_link",
			TargetID:   link.ID,
			Detail: map[string]any{
				"target_type": link.TargetType,
				"download":    wantRaw,
				"view_count":  newViewCount,
			},
		})
	}

	// Raw download or folder sub-file streaming.
	if wantRaw || subPath != "" {
		payload, fErr := h.cfg.Service.ReadShareFile(r.Context(), link, subPath)
		if fErr != nil {
			writeShareMappedError(w, fErr)
			return
		}

		unsafeInline := IsUnsafeShareInlineFile(payload.FileName, payload.MimeType)
		if wantRaw {
			if !link.AllowDownload {
				writeShareCodedError(w, http.StatusForbidden, "SHARE_DOWNLOAD_DISABLED", "raw download is disabled for this share link")
				return
			}
			h.writeShareFileBytes(w, payload, true)
			return
		}

		// Sub-file request without ?download=1: return safe text JSON preview when safe,
		// or enforce attachment + sandbox CSP for unsafe MIME (blocking raw stream when allow_download=false).
		if payload.IsText && !unsafeInline {
			writeShareJSON(w, http.StatusOK, map[string]any{
				"file_name":            payload.FileName,
				"rel_path":             payload.RelPath,
				"mime_type":            payload.MimeType,
				"size_bytes":           payload.SizeBytes,
				"published_version_no": payload.PublishedVersionNo,
				"allow_download":       link.AllowDownload,
				"watermark":            payload.Watermark,
				"is_text":              true,
				"content":              string(payload.Bytes),
			})
			return
		}
		if !link.AllowDownload {
			writeShareCodedError(w, http.StatusForbidden, "SHARE_DOWNLOAD_DISABLED", "raw download is disabled for this share link")
			return
		}
		h.writeShareFileBytes(w, payload, unsafeInline)
		return
	}

	// Default metadata + safe preview payload (never leaks org_id / user_id / mount_path).
	meta, err := h.cfg.Service.BuildPublicShareMeta(r.Context(), link, true)
	if err != nil {
		writeShareMappedError(w, err)
		return
	}
	writeShareJSON(w, http.StatusOK, meta)
}

func (h *shareLinkHTTPHandler) writeShareFileBytes(w http.ResponseWriter, payload *modkb.PublicShareFilePayload, forceAttachment bool) {
	mimeType := strings.TrimSpace(payload.MimeType)
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	unsafeInline := IsUnsafeShareInlineFile(payload.FileName, mimeType)

	w.Header().Set("X-Content-Type-Options", shareSecurityNoSniff)
	if unsafeInline || forceAttachment {
		w.Header().Set("Content-Disposition", formatShareAttachmentDisposition(payload.FileName))
		w.Header().Set("Content-Security-Policy", shareSecurityCSP)
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Length", strconv.Itoa(len(payload.Bytes)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload.Bytes)
}

func (h *shareLinkHTTPHandler) handlePublicVerifyShare(w http.ResponseWriter, r *http.Request) {
	applyPublicShareSecurityHeaders(w)
	if h.cfg.Service == nil {
		writeShareCodedError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "share link service unavailable")
		return
	}
	rawToken := strings.TrimSpace(r.PathValue("token"))
	if rawToken == "" {
		writeShareCodedError(w, http.StatusNotFound, "SHARE_LINK_NOT_FOUND", "share link not found")
		return
	}

	var body struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		writeShareCodedError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid JSON request body")
		return
	}

	now := h.nowFn()
	clientIP := strings.TrimSpace(httpx.MetaFromContext(r.Context()).ClientIP)
	if clientIP == "" {
		clientIP = strings.TrimSpace(r.RemoteAddr)
	}
	if clientIP == "" {
		clientIP = "unknown"
	}
	rateKey := clientIP + "|" + hex.EncodeToString(modkb.HashShareToken(rawToken))

	if allowed, retryAfter := h.limiter.Check(rateKey, now); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		writeShareCodedError(w, http.StatusTooManyRequests, "SHARE_LINK_RATE_LIMITED", "too many password attempts; please retry later")
		return
	}

	link, err := h.cfg.Service.ResolveShareLinkByToken(r.Context(), rawToken)
	if err != nil {
		writeShareMappedError(w, err)
		return
	}

	if err := modkb.VerifySharePassword(link, body.Password); err != nil {
		locked, retryAfter := h.limiter.RecordFailure(rateKey, now)
		if locked {
			w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
			writeShareCodedError(w, http.StatusTooManyRequests, "SHARE_LINK_RATE_LIMITED", "too many password attempts; please retry later")
			return
		}
		writeShareCodedError(w, http.StatusUnauthorized, "SHARE_LINK_INVALID_PASSWORD", "invalid share password")
		return
	}

	h.limiter.Reset(rateKey)
	expiresAt := now.Add(shareUnlockCookieTTL)
	signed, err := h.signUnlockCookie(link.ID, link.PasswordVersion, expiresAt)
	if err != nil {
		writeShareCodedError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to issue share unlock cookie")
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     ShareUnlockCookieName,
		Value:    signed,
		Path:     shareUnlockCookiePath,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		Expires:  expiresAt.UTC(),
		MaxAge:   int(shareUnlockCookieTTL.Seconds()),
	})
	writeShareJSON(w, http.StatusOK, map[string]any{
		"unlocked":   true,
		"expires_at": expiresAt.UTC(),
	})
}
