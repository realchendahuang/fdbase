package devstudio

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/fdbase/fdbase/server/internal/platform/crypto"
	"github.com/fdbase/fdbase/server/internal/platform/netsec"
)

const (
	// MCPOAuthChallengeKind reuses auth_challenges.kind='oidc_state' with zero DDL migrations.
	MCPOAuthChallengeKind = "oidc_state"
	// MCPOAuthChallengeTTL bounds single-use PKCE authorization challenges to 15 minutes.
	MCPOAuthChallengeTTL = 15 * time.Minute
	// MCPOAuthRefreshSkewSec triggers proactive refresh when access token expires within 300s.
	MCPOAuthRefreshSkewSec = 300
	mcpOAuthFlowMarker     = "mcp_oauth2_pkce"
)

// OAuthChallengeCreateInput mirrors core auth.CreateChallengeInput so devstudio persists
// HA-safe single-use PKCE state via auth_challenges without direct cross-owner SQL.
type OAuthChallengeCreateInput struct {
	Kind          string
	RawCode       string
	OrgID         string
	UserID        string
	Origin        string
	CodeChallenge string
	Payload       any
	TTL           time.Duration
}

// OAuthChallengeRecord mirrors core auth.AuthChallenge returned on atomic consumption.
type OAuthChallengeRecord struct {
	Kind          string
	OrgID         string
	UserID        string
	Origin        string
	CodeChallenge string
	Payload       json.RawMessage
	ExpiresAt     time.Time
}

// OAuthChallengeStore abstracts HA-safe single-use storage backed by `auth_challenges`.
type OAuthChallengeStore interface {
	CreateChallenge(ctx context.Context, in OAuthChallengeCreateInput) (rawCode string, expiresAt time.Time, err error)
	ConsumeChallenge(ctx context.Context, kind, rawCode, expectedOrigin string) (OAuthChallengeRecord, error)
}

// memoryOAuthChallengeStore is an in-process fallback used only in isolated unit tests
// when no PostgreSQL-backed auth.Service challenge store is wired.
type memoryOAuthChallengeStore struct {
	mu      sync.Mutex
	entries map[string]OAuthChallengeRecord
}

func newMemoryOAuthChallengeStore() *memoryOAuthChallengeStore {
	return &memoryOAuthChallengeStore{entries: make(map[string]OAuthChallengeRecord)}
}

func (m *memoryOAuthChallengeStore) CreateChallenge(_ context.Context, in OAuthChallengeCreateInput) (string, time.Time, error) {
	code := strings.TrimSpace(in.RawCode)
	if code == "" {
		var err error
		code, err = randomBase64URLBytes(32)
		if err != nil {
			return "", time.Time{}, err
		}
	}
	ttl := in.TTL
	if ttl <= 0 {
		ttl = MCPOAuthChallengeTTL
	}
	exp := time.Now().UTC().Add(ttl)
	rawPayload, _ := json.Marshal(in.Payload)
	m.mu.Lock()
	m.entries[in.Kind+":"+code] = OAuthChallengeRecord{
		Kind:          in.Kind,
		OrgID:         strings.TrimSpace(in.OrgID),
		UserID:        strings.TrimSpace(in.UserID),
		Origin:        strings.TrimSpace(in.Origin),
		CodeChallenge: strings.TrimSpace(in.CodeChallenge),
		Payload:       rawPayload,
		ExpiresAt:     exp,
	}
	m.mu.Unlock()
	return code, exp, nil
}

func (m *memoryOAuthChallengeStore) ConsumeChallenge(_ context.Context, kind, rawCode, expectedOrigin string) (OAuthChallengeRecord, error) {
	key := kind + ":" + strings.TrimSpace(rawCode)
	m.mu.Lock()
	rec, ok := m.entries[key]
	if ok {
		delete(m.entries, key)
	}
	m.mu.Unlock()
	if !ok || time.Now().UTC().After(rec.ExpiresAt) {
		return OAuthChallengeRecord{}, ErrMCPOAuthInvalidState
	}
	if expectedOrigin != "" && rec.Origin != expectedOrigin {
		return OAuthChallengeRecord{}, ErrMCPOAuthInvalidState
	}
	return rec, nil
}

// MCPOAuthVaultPayload is the canonical Vault-encrypted JSON payload stored inside
// `mcp_servers.auth_config_enc` bound to `crypto.RowAAD("mcp_servers", serverID, "auth_config_enc")`.
type MCPOAuthVaultPayload struct {
	AuthType              string            `json:"auth_type,omitempty"`
	StartupTimeoutSec     int               `json:"startup_timeout_sec,omitempty"`
	BearerToken           string            `json:"bearer_token,omitempty"`
	Token                 string            `json:"token,omitempty"`
	APIKey                string            `json:"api_key,omitempty"`
	Headers               map[string]string `json:"headers,omitempty"`
	ClientID              string            `json:"client_id,omitempty"`
	ClientSecret          string            `json:"client_secret,omitempty"`
	TokenEndpoint         string            `json:"token_endpoint,omitempty"`
	AuthorizationEndpoint string            `json:"authorization_endpoint,omitempty"`
	RegistrationEndpoint  string            `json:"registration_endpoint,omitempty"`
	RevocationEndpoint    string            `json:"revocation_endpoint,omitempty"`
	Scopes                []string          `json:"scopes,omitempty"`
	AccessToken           string            `json:"access_token,omitempty"`
	RefreshToken          string            `json:"refresh_token,omitempty"`
	ExpiresAtUnix         int64             `json:"expires_at_unix,omitempty"`
	RedirectURI           string            `json:"redirect_uri,omitempty"`
}

// MCPOAuthStartInput configures initiation of an OAuth 2.1 S256 PKCE flow for an external MCP server.
type MCPOAuthStartInput struct {
	OrgID           string
	SpaceID         string
	ServerID        string
	InitiatorUserID string
	RedirectURI     string
	Scopes          []string
}

// MCPOAuthStartResult is returned by POST /api/v1/spaces/{space_slug}/mcp-servers/{server_id}/oauth/start.
type MCPOAuthStartResult struct {
	AuthorizationURL string    `json:"authorization_url"`
	State            string    `json:"state"`
	ExpiresAt        time.Time `json:"expires_at"`
}

// MCPOAuthCallbackInput carries callback query parameters and authenticated caller identity.
type MCPOAuthCallbackInput struct {
	CallerOrgID  string
	CallerUserID string
	Code         string
	State        string
}

// MCPOAuthCallbackResult summarizes completed OAuth token exchange and initial paginated probe.
type MCPOAuthCallbackResult struct {
	ServerID    string          `json:"server_id"`
	Slug        string          `json:"slug"`
	Connected   bool            `json:"connected"`
	ExpiresAt   *time.Time      `json:"expires_at,omitempty"`
	ProbeResult *MCPProbeResult `json:"probe_result,omitempty"`
}

// MCPOAuthRevokeResult summarizes OAuth credential revocation.
type MCPOAuthRevokeResult struct {
	ServerID      string `json:"server_id"`
	Revoked       bool   `json:"revoked"`
	RemoteRevoked bool   `json:"remote_revoked"`
}

type mcpOAuthChallengePayload struct {
	Flow            string `json:"flow"`
	OrgID           string `json:"org_id"`
	SpaceID         string `json:"space_id,omitempty"`
	ServerID        string `json:"server_id"`
	InitiatorUserID string `json:"initiator_user_id"`
	CodeVerifier    string `json:"code_verifier"`
	RedirectURI     string `json:"redirect_uri"`
	TokenEndpoint   string `json:"token_endpoint"`
	ClientID        string `json:"client_id"`
}

type mcpOAuthDiscoveredMeta struct {
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	RegistrationEndpoint  string   `json:"registration_endpoint"`
	RevocationEndpoint    string   `json:"revocation_endpoint"`
	ScopesSupported       []string `json:"scopes_supported"`
}

// DecryptMCPAuthPayload decrypts `mcp_servers.auth_config_enc` bound strictly to
// `crypto.RowAAD("mcp_servers", serverID, "auth_config_enc")`. Cross-row ciphertext swapping
// fails AEAD verification deterministically.
func (s *Service) DecryptMCPAuthPayload(serverID, authEnc string) (*MCPOAuthVaultPayload, map[string]any, error) {
	if strings.TrimSpace(authEnc) == "" {
		return &MCPOAuthVaultPayload{}, map[string]any{}, nil
	}
	if s == nil || s.vault == nil {
		return nil, nil, ErrVaultRequired
	}
	plain, err := s.vault.DecryptSecret(authEnc, crypto.RowAAD("mcp_servers", strings.TrimSpace(serverID), "auth_config_enc"))
	if err != nil {
		return nil, nil, err
	}
	var rawMap map[string]any
	if err := json.Unmarshal(plain, &rawMap); err != nil {
		return nil, nil, err
	}
	var payload MCPOAuthVaultPayload
	_ = json.Unmarshal(plain, &payload)
	if payload.Headers == nil {
		if hdrs, ok := rawMap["headers"].(map[string]any); ok {
			payload.Headers = make(map[string]string, len(hdrs))
			for k, v := range hdrs {
				if ks := strings.TrimSpace(k); ks != "" {
					payload.Headers[ks] = fmt.Sprint(v)
				}
			}
		}
	}
	return &payload, rawMap, nil
}

func (s *Service) encryptMCPAuthPayload(serverID string, payload *MCPOAuthVaultPayload, extra map[string]any) (string, error) {
	if s == nil || s.vault == nil {
		return "", ErrVaultRequired
	}
	merged := make(map[string]any)
	for k, v := range extra {
		merged[k] = v
	}
	rawStruct, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	var structMap map[string]any
	_ = json.Unmarshal(rawStruct, &structMap)
	for k, v := range structMap {
		merged[k] = v
	}
	// Explicitly clear empty token keys so revoke really erases them from Vault ciphertext.
	if payload.AccessToken == "" {
		delete(merged, "access_token")
	}
	if payload.RefreshToken == "" {
		delete(merged, "refresh_token")
	}
	if payload.ExpiresAtUnix == 0 {
		delete(merged, "expires_at_unix")
	}
	encoded, err := json.Marshal(merged)
	if err != nil {
		return "", err
	}
	return s.vault.EncryptSecret(encoded, crypto.RowAAD("mcp_servers", strings.TrimSpace(serverID), "auth_config_enc"))
}

// StartMCPOAuth performs RFC 9728 / RFC 8414 metadata discovery (plus optional RFC 7591 DCR),
// persists a 32-byte CSPRNG state + S256 PKCE verifier into `auth_challenges` (15m TTL),
// and returns the authorization redirect URL.
func (s *Service) StartMCPOAuth(ctx context.Context, in MCPOAuthStartInput) (*MCPOAuthStartResult, error) {
	if s == nil || s.pool == nil {
		return nil, ErrDatabaseRequired
	}
	if s.vault == nil {
		return nil, ErrVaultRequired
	}
	orgID := strings.TrimSpace(in.OrgID)
	serverID := strings.TrimSpace(in.ServerID)
	userID := strings.TrimSpace(in.InitiatorUserID)
	if _, err := uuid.Parse(orgID); err != nil {
		return nil, fmt.Errorf("%w: valid org_id is required", ErrInvalidInput)
	}
	if _, err := uuid.Parse(serverID); err != nil {
		return nil, fmt.Errorf("%w: valid server_id is required", ErrInvalidInput)
	}
	if userID == "" {
		return nil, fmt.Errorf("%w: initiator_user_id is required", ErrInvalidInput)
	}

	srv, authEnc, err := s.loadMCPServerRow(ctx, orgID, serverID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.SpaceID) != "" && srv.SpaceID != "" && srv.SpaceID != strings.TrimSpace(in.SpaceID) {
		return nil, ErrNotFound
	}
	if srv.Transport == MCPTransportStdio {
		return nil, fmt.Errorf("%w: oauth2_pkce is only supported for HTTP MCP servers", ErrInvalidInput)
	}

	policy := s.currentMCPNetPolicy()
	if _, err := policy.ValidateURL(srv.EndpointURL); err != nil {
		return nil, fmt.Errorf("mcp %s: %w", srv.Slug, err)
	}

	payload, rawMap, err := s.DecryptMCPAuthPayload(srv.ID, authEnc)
	if err != nil {
		return nil, fmt.Errorf("decrypt mcp auth config: %w", err)
	}
	payload.AuthType = MCPAuthTypeOAuth2PKCE

	timeoutSec := clampMCPTimeoutSec(payload.StartupTimeoutSec, DefaultMCPStartupTimeoutSec)
	client := netsec.NewSafeHTTPClient(policy, time.Duration(timeoutSec)*time.Second)

	// RFC 9728 / RFC 8414 metadata discovery when endpoints are not preconfigured.
	if payload.AuthorizationEndpoint == "" || payload.TokenEndpoint == "" {
		meta, dErr := discoverMCPOAuthMetadata(ctx, client, policy, srv.EndpointURL)
		if dErr != nil {
			return nil, fmt.Errorf("mcp oauth discovery: %w", dErr)
		}
		if payload.AuthorizationEndpoint == "" {
			payload.AuthorizationEndpoint = meta.AuthorizationEndpoint
		}
		if payload.TokenEndpoint == "" {
			payload.TokenEndpoint = meta.TokenEndpoint
		}
		if payload.RegistrationEndpoint == "" {
			payload.RegistrationEndpoint = meta.RegistrationEndpoint
		}
		if payload.RevocationEndpoint == "" {
			payload.RevocationEndpoint = meta.RevocationEndpoint
		}
		if len(payload.Scopes) == 0 && len(meta.ScopesSupported) > 0 {
			payload.Scopes = meta.ScopesSupported
		}
	}
	if payload.AuthorizationEndpoint == "" || payload.TokenEndpoint == "" {
		return nil, fmt.Errorf("%w: authorization_endpoint and token_endpoint could not be discovered", ErrInvalidInput)
	}
	if _, err := policy.ValidateURL(payload.AuthorizationEndpoint); err != nil {
		return nil, fmt.Errorf("authorization_endpoint blocked: %w", err)
	}
	if _, err := policy.ValidateURL(payload.TokenEndpoint); err != nil {
		return nil, fmt.Errorf("token_endpoint blocked: %w", err)
	}

	redirectURI := strings.TrimSpace(in.RedirectURI)
	if redirectURI == "" {
		redirectURI = strings.TrimSpace(payload.RedirectURI)
	}
	if redirectURI == "" {
		redirectURI = "/api/v1/mcp/oauth/callback"
	}
	payload.RedirectURI = redirectURI

	// RFC 7591 Dynamic Client Registration (DCR) if client_id is absent and registration_endpoint is advertised.
	if strings.TrimSpace(payload.ClientID) == "" && strings.TrimSpace(payload.RegistrationEndpoint) != "" {
		if _, err := policy.ValidateURL(payload.RegistrationEndpoint); err != nil {
			return nil, fmt.Errorf("registration_endpoint blocked: %w", err)
		}
		cid, csec, rErr := registerMCPOAuthDynamicClient(ctx, client, payload.RegistrationEndpoint, redirectURI)
		if rErr != nil {
			return nil, fmt.Errorf("mcp oauth dynamic client registration: %w", rErr)
		}
		payload.ClientID = cid
		payload.ClientSecret = csec
	}
	if strings.TrimSpace(payload.ClientID) == "" {
		return nil, fmt.Errorf("%w: client_id is required (and server does not advertise registration_endpoint)", ErrInvalidInput)
	}

	scopes := in.Scopes
	if len(scopes) == 0 {
		scopes = payload.Scopes
	}
	payload.Scopes = scopes

	// Persist discovered endpoints + DCR client credentials encrypted with RowAAD.
	updatedEnc, err := s.encryptMCPAuthPayload(srv.ID, payload, rawMap)
	if err != nil {
		return nil, fmt.Errorf("encrypt mcp oauth config: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE mcp_servers SET auth_config_enc = $3, updated_at = now()
		WHERE id = $1::uuid AND org_id = $2::uuid
	`, srv.ID, orgID, updatedEnc); err != nil {
		return nil, fmt.Errorf("persist mcp oauth config: %w", err)
	}

	// Generate 32-byte CSPRNG state + 32-byte S256 PKCE code_verifier.
	state, err := randomBase64URLBytes(32)
	if err != nil {
		return nil, err
	}
	codeVerifier, err := randomBase64URLBytes(32) // 43 unpadded base64url chars (RFC 7636)
	if err != nil {
		return nil, err
	}
	codeChallenge := computePKCES256(codeVerifier)

	chPayload := mcpOAuthChallengePayload{
		Flow:            mcpOAuthFlowMarker,
		OrgID:           orgID,
		SpaceID:         srv.SpaceID,
		ServerID:        srv.ID,
		InitiatorUserID: userID,
		CodeVerifier:    codeVerifier,
		RedirectURI:     redirectURI,
		TokenEndpoint:   payload.TokenEndpoint,
		ClientID:        payload.ClientID,
	}
	_, expiresAt, err := s.oauthChallenges.CreateChallenge(ctx, OAuthChallengeCreateInput{
		Kind:          MCPOAuthChallengeKind,
		RawCode:       state,
		OrgID:         orgID,
		UserID:        userID,
		Origin:        "mcp_oauth:" + srv.ID,
		CodeChallenge: codeChallenge,
		Payload:       chPayload,
		TTL:           MCPOAuthChallengeTTL,
	})
	if err != nil {
		return nil, fmt.Errorf("persist mcp oauth challenge: %w", err)
	}

	authU, err := url.Parse(payload.AuthorizationEndpoint)
	if err != nil {
		return nil, err
	}
	q := authU.Query()
	q.Set("response_type", "code")
	q.Set("client_id", payload.ClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	if len(scopes) > 0 {
		q.Set("scope", strings.Join(scopes, " "))
	}
	authU.RawQuery = q.Encode()

	return &MCPOAuthStartResult{
		AuthorizationURL: authU.String(),
		State:            state,
		ExpiresAt:        expiresAt,
	}, nil
}

// CompleteMCPOAuthCallback atomically consumes the PKCE state challenge across HA replicas,
// verifies initiator identity, exchanges the authorization code for tokens via SSRF-safe HTTP,
// encrypts the Vault payload with `crypto.RowAAD`, and triggers a paginated ProbeMCPServer.
func (s *Service) CompleteMCPOAuthCallback(ctx context.Context, in MCPOAuthCallbackInput) (*MCPOAuthCallbackResult, error) {
	if s == nil || s.pool == nil {
		return nil, ErrDatabaseRequired
	}
	if s.vault == nil {
		return nil, ErrVaultRequired
	}
	code := strings.TrimSpace(in.Code)
	state := strings.TrimSpace(in.State)
	if code == "" || state == "" {
		return nil, fmt.Errorf("%w: code and state are required", ErrInvalidInput)
	}
	callerUserID := strings.TrimSpace(in.CallerUserID)
	callerOrgID := strings.TrimSpace(in.CallerOrgID)
	if callerUserID == "" || callerOrgID == "" {
		return nil, ErrMCPOAuthForbidden
	}

	ch, err := s.oauthChallenges.ConsumeChallenge(ctx, MCPOAuthChallengeKind, state, "")
	if err != nil {
		return nil, ErrMCPOAuthInvalidState
	}

	var chPayload mcpOAuthChallengePayload
	if err := json.Unmarshal(ch.Payload, &chPayload); err != nil || chPayload.Flow != mcpOAuthFlowMarker {
		return nil, ErrMCPOAuthInvalidState
	}
	if chPayload.InitiatorUserID != callerUserID || chPayload.OrgID != callerOrgID {
		return nil, ErrMCPOAuthForbidden
	}

	srv, authEnc, err := s.loadMCPServerRow(ctx, chPayload.OrgID, chPayload.ServerID)
	if err != nil {
		return nil, err
	}
	payload, rawMap, err := s.DecryptMCPAuthPayload(srv.ID, authEnc)
	if err != nil {
		return nil, fmt.Errorf("decrypt mcp auth config: %w", err)
	}
	tokenEndpoint := strings.TrimSpace(payload.TokenEndpoint)
	if tokenEndpoint == "" {
		tokenEndpoint = strings.TrimSpace(chPayload.TokenEndpoint)
	}

	policy := s.currentMCPNetPolicy()
	if _, err := policy.ValidateURL(tokenEndpoint); err != nil {
		return nil, fmt.Errorf("token_endpoint blocked: %w", err)
	}

	timeoutSec := clampMCPTimeoutSec(payload.StartupTimeoutSec, DefaultMCPStartupTimeoutSec)
	client := netsec.NewSafeHTTPClient(policy, time.Duration(timeoutSec)*time.Second)

	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", chPayload.RedirectURI)
	form.Set("client_id", payload.ClientID)
	form.Set("code_verifier", chPayload.CodeVerifier)
	if payload.ClientSecret != "" {
		form.Set("client_secret", payload.ClientSecret)
	}

	tokResp, err := postMCPOAuthTokenForm(ctx, client, tokenEndpoint, form)
	if err != nil {
		return nil, fmt.Errorf("mcp oauth token exchange: %w", err)
	}

	payload.AuthType = MCPAuthTypeOAuth2PKCE
	payload.AccessToken = tokResp.AccessToken
	if tokResp.RefreshToken != "" {
		payload.RefreshToken = tokResp.RefreshToken
	}
	var expTime *time.Time
	if tokResp.ExpiresIn > 0 {
		exp := time.Now().UTC().Add(time.Duration(tokResp.ExpiresIn) * time.Second)
		payload.ExpiresAtUnix = exp.Unix()
		expTime = &exp
	}

	updatedEnc, err := s.encryptMCPAuthPayload(srv.ID, payload, rawMap)
	if err != nil {
		return nil, fmt.Errorf("encrypt mcp oauth tokens: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE mcp_servers SET auth_config_enc = $3, updated_at = now()
		WHERE id = $1::uuid AND org_id = $2::uuid
	`, srv.ID, chPayload.OrgID, updatedEnc); err != nil {
		return nil, fmt.Errorf("save mcp oauth tokens: %w", err)
	}
	invalidateMCPToolsCache(srv.ID)

	probe, _ := s.ProbeMCPServer(ctx, chPayload.OrgID, srv.ID)
	return &MCPOAuthCallbackResult{
		ServerID:    srv.ID,
		Slug:        srv.Slug,
		Connected:   true,
		ExpiresAt:   expTime,
		ProbeResult: probe,
	}, nil
}

// RevokeMCPOAuth revokes remote OAuth tokens (best-effort if revocation_endpoint is known)
// and clears access/refresh tokens from `mcp_servers.auth_config_enc`.
func (s *Service) RevokeMCPOAuth(ctx context.Context, orgID, serverID string) (*MCPOAuthRevokeResult, error) {
	if s == nil || s.pool == nil {
		return nil, ErrDatabaseRequired
	}
	if s.vault == nil {
		return nil, ErrVaultRequired
	}
	srv, authEnc, err := s.loadMCPServerRow(ctx, strings.TrimSpace(orgID), strings.TrimSpace(serverID))
	if err != nil {
		return nil, err
	}
	payload, rawMap, err := s.DecryptMCPAuthPayload(srv.ID, authEnc)
	if err != nil {
		return nil, fmt.Errorf("decrypt mcp auth config: %w", err)
	}

	remoteRevoked := false
	policy := s.currentMCPNetPolicy()
	if revURL := strings.TrimSpace(payload.RevocationEndpoint); revURL != "" && (payload.RefreshToken != "" || payload.AccessToken != "") {
		if _, vErr := policy.ValidateURL(revURL); vErr == nil {
			client := netsec.NewSafeHTTPClient(policy, 10*time.Second)
			tok := payload.RefreshToken
			if tok == "" {
				tok = payload.AccessToken
			}
			form := url.Values{}
			form.Set("token", tok)
			if payload.ClientID != "" {
				form.Set("client_id", payload.ClientID)
			}
			if payload.ClientSecret != "" {
				form.Set("client_secret", payload.ClientSecret)
			}
			if req, rErr := http.NewRequestWithContext(ctx, http.MethodPost, revURL, strings.NewReader(form.Encode())); rErr == nil {
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				if resp, dErr := client.Do(req); dErr == nil {
					_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
					_ = resp.Body.Close()
					if resp.StatusCode >= 200 && resp.StatusCode < 300 {
						remoteRevoked = true
					}
				}
			}
		}
	}

	payload.AccessToken = ""
	payload.RefreshToken = ""
	payload.ExpiresAtUnix = 0

	updatedEnc, err := s.encryptMCPAuthPayload(srv.ID, payload, rawMap)
	if err != nil {
		return nil, fmt.Errorf("encrypt revoked mcp auth config: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE mcp_servers SET auth_config_enc = $3, updated_at = now()
		WHERE id = $1::uuid AND org_id = $2::uuid
	`, srv.ID, srv.OrgID, updatedEnc); err != nil {
		return nil, fmt.Errorf("clear mcp oauth tokens: %w", err)
	}
	invalidateMCPToolsCache(srv.ID)

	return &MCPOAuthRevokeResult{
		ServerID:      srv.ID,
		Revoked:       true,
		RemoteRevoked: remoteRevoked,
	}, nil
}

// resolveMCPAuthHeaders decrypts `mcp_servers.auth_config_enc` with `crypto.RowAAD` and, for
// `oauth2_pkce` servers, proactively refreshes expiring tokens (< 300s remaining) using
// singleflight + short PostgreSQL row lock (`FOR UPDATE`).
func (s *Service) resolveMCPAuthHeaders(ctx context.Context, srv MCPServer, authEnc string) (map[string]string, int, error) {
	headers := make(map[string]string)
	if strings.TrimSpace(authEnc) == "" || s.vault == nil {
		return headers, DefaultMCPStartupTimeoutSec, nil
	}
	payload, _, err := s.DecryptMCPAuthPayload(srv.ID, authEnc)
	if err != nil {
		return nil, DefaultMCPStartupTimeoutSec, fmt.Errorf("decrypt mcp auth_config_enc: %w", err)
	}
	timeoutSec := clampMCPTimeoutSec(payload.StartupTimeoutSec, DefaultMCPStartupTimeoutSec)

	for k, v := range payload.Headers {
		if ks := strings.TrimSpace(k); ks != "" {
			headers[ks] = v
		}
	}

	if strings.EqualFold(strings.TrimSpace(payload.AuthType), MCPAuthTypeOAuth2PKCE) {
		accessTok, err := s.ensureValidOAuthToken(ctx, srv, payload)
		if err != nil {
			return nil, timeoutSec, err
		}
		headers["Authorization"] = "Bearer " + accessTok
		return headers, timeoutSec, nil
	}

	switch {
	case strings.TrimSpace(payload.BearerToken) != "":
		headers["Authorization"] = "Bearer " + strings.TrimSpace(payload.BearerToken)
	case strings.TrimSpace(payload.Token) != "":
		headers["Authorization"] = "Bearer " + strings.TrimSpace(payload.Token)
	case strings.TrimSpace(payload.APIKey) != "":
		headers["Authorization"] = "Bearer " + strings.TrimSpace(payload.APIKey)
	}
	return headers, timeoutSec, nil
}

func (s *Service) ensureValidOAuthToken(ctx context.Context, srv MCPServer, payload *MCPOAuthVaultPayload) (string, error) {
	nowUnix := time.Now().UTC().Unix()
	needsRefresh := payload.AccessToken == "" ||
		(payload.ExpiresAtUnix > 0 && payload.ExpiresAtUnix-nowUnix < MCPOAuthRefreshSkewSec)

	if !needsRefresh {
		return payload.AccessToken, nil
	}
	if strings.TrimSpace(payload.RefreshToken) == "" {
		if payload.AccessToken != "" && (payload.ExpiresAtUnix == 0 || payload.ExpiresAtUnix > nowUnix) {
			return payload.AccessToken, nil
		}
		return "", fmt.Errorf("%w: server %q has no valid OAuth token", ErrMCPOAuthRequired, srv.Slug)
	}

	val, err, _ := s.oauthRefreshGroup.Do(srv.ID, func() (any, error) {
		return s.refreshMCPOAuthTokenLocked(ctx, srv.OrgID, srv.ID)
	})
	if err != nil {
		return "", err
	}
	return val.(string), nil
}

func (s *Service) refreshMCPOAuthTokenLocked(ctx context.Context, orgID, serverID string) (string, error) {
	if s.pool == nil {
		return "", ErrDatabaseRequired
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("begin oauth refresh tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var curEnc string
	if err := tx.QueryRow(ctx, `
		SELECT auth_config_enc
		FROM mcp_servers
		WHERE id = $1::uuid AND org_id = $2::uuid
		FOR UPDATE
	`, serverID, orgID).Scan(&curEnc); err != nil {
		return "", mapPGError(err, "mcp_server")
	}

	payload, rawMap, err := s.DecryptMCPAuthPayload(serverID, curEnc)
	if err != nil {
		return "", err
	}
	nowUnix := time.Now().UTC().Unix()
	// Double-check after acquiring row lock: sibling HA replica may have already refreshed it.
	if payload.AccessToken != "" && (payload.ExpiresAtUnix == 0 || payload.ExpiresAtUnix-nowUnix >= MCPOAuthRefreshSkewSec) {
		return payload.AccessToken, nil
	}
	if strings.TrimSpace(payload.RefreshToken) == "" || strings.TrimSpace(payload.TokenEndpoint) == "" {
		return "", fmt.Errorf("%w: refresh_token or token_endpoint missing", ErrMCPOAuthRequired)
	}

	policy := s.currentMCPNetPolicy()
	if _, err := policy.ValidateURL(payload.TokenEndpoint); err != nil {
		return "", fmt.Errorf("token_endpoint blocked: %w", err)
	}
	client := netsec.NewSafeHTTPClient(policy, 15*time.Second)

	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", payload.RefreshToken)
	if payload.ClientID != "" {
		form.Set("client_id", payload.ClientID)
	}
	if payload.ClientSecret != "" {
		form.Set("client_secret", payload.ClientSecret)
	}

	tokResp, err := postMCPOAuthTokenForm(ctx, client, payload.TokenEndpoint, form)
	if err != nil {
		return "", fmt.Errorf("%w: refresh failed: %v", ErrMCPOAuthRequired, err)
	}

	payload.AccessToken = tokResp.AccessToken
	if tokResp.RefreshToken != "" {
		payload.RefreshToken = tokResp.RefreshToken
	}
	if tokResp.ExpiresIn > 0 {
		payload.ExpiresAtUnix = time.Now().UTC().Add(time.Duration(tokResp.ExpiresIn) * time.Second).Unix()
	}
	newEnc, err := s.encryptMCPAuthPayload(serverID, payload, rawMap)
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE mcp_servers SET auth_config_enc = $3, updated_at = now()
		WHERE id = $1::uuid AND org_id = $2::uuid
	`, serverID, orgID, newEnc); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return payload.AccessToken, nil
}

type mcpTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
}

func postMCPOAuthTokenForm(ctx context.Context, client *http.Client, tokenEndpoint string, form url.Values) (mcpTokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return mcpTokenResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return mcpTokenResponse{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 128*1024))
	if err != nil {
		return mcpTokenResponse{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return mcpTokenResponse{}, fmt.Errorf("token endpoint HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out mcpTokenResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return mcpTokenResponse{}, fmt.Errorf("decode token response: %w", err)
	}
	if strings.TrimSpace(out.AccessToken) == "" {
		return mcpTokenResponse{}, errors.New("token response missing access_token")
	}
	return out, nil
}

func discoverMCPOAuthMetadata(ctx context.Context, client *http.Client, policy netsec.Policy, endpointURL string) (mcpOAuthDiscoveredMeta, error) {
	u, err := url.Parse(endpointURL)
	if err != nil {
		return mcpOAuthDiscoveredMeta{}, err
	}
	origin := u.Scheme + "://" + u.Host

	// Step 1: RFC 9728 Protected Resource Metadata (`/.well-known/oauth-protected-resource`)
	authServerOrigin := origin
	prmCandidates := []string{
		origin + "/.well-known/oauth-protected-resource" + strings.TrimRight(u.Path, "/"),
		origin + "/.well-known/oauth-protected-resource",
	}
	for _, prmURL := range prmCandidates {
		if _, vErr := policy.ValidateURL(prmURL); vErr != nil {
			continue
		}
		var prm struct {
			AuthorizationServers []string `json:"authorization_servers"`
			ScopesSupported      []string `json:"scopes_supported"`
		}
		if fetchOAuthJSON(ctx, client, prmURL, &prm) == nil && len(prm.AuthorizationServers) > 0 {
			if candidate := strings.TrimRight(strings.TrimSpace(prm.AuthorizationServers[0]), "/"); candidate != "" {
				authServerOrigin = candidate
				break
			}
		}
	}

	// Step 2: RFC 8414 Authorization Server Metadata (`/.well-known/oauth-authorization-server`)
	asCandidates := []string{
		authServerOrigin + "/.well-known/oauth-authorization-server",
		authServerOrigin + "/.well-known/openid-configuration",
	}
	for _, asURL := range asCandidates {
		if _, vErr := policy.ValidateURL(asURL); vErr != nil {
			return mcpOAuthDiscoveredMeta{}, fmt.Errorf("authorization server metadata URL blocked: %w", vErr)
		}
		var meta mcpOAuthDiscoveredMeta
		if err := fetchOAuthJSON(ctx, client, asURL, &meta); err == nil && meta.AuthorizationEndpoint != "" && meta.TokenEndpoint != "" {
			return meta, nil
		}
	}
	return mcpOAuthDiscoveredMeta{}, errors.New("failed to discover RFC 9728/8414 OAuth metadata")
}

func registerMCPOAuthDynamicClient(ctx context.Context, client *http.Client, registrationURL, redirectURI string) (string, string, error) {
	bodyBytes, _ := json.Marshal(map[string]any{
		"client_name":                "FDBase MCP Client",
		"redirect_uris":              []string{redirectURI},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, registrationURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return "", "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("DCR HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", "", err
	}
	if strings.TrimSpace(out.ClientID) == "" {
		return "", "", errors.New("DCR response missing client_id")
	}
	return strings.TrimSpace(out.ClientID), strings.TrimSpace(out.ClientSecret), nil
}

func fetchOAuthJSON(ctx context.Context, client *http.Client, targetURL string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 128*1024))
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

func randomBase64URLBytes(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func computePKCES256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (s *Service) loadMCPServerRow(ctx context.Context, orgID, serverID string) (MCPServer, string, error) {
	var srv MCPServer
	var authEnc string
	if err := s.pool.QueryRow(ctx, `
		SELECT id::text, org_id::text, COALESCE(space_id::text, ''), slug, name,
			transport, endpoint_url, auth_config_enc, exposure, enabled, created_at, updated_at
		FROM mcp_servers
		WHERE id = $1::uuid AND org_id = $2::uuid
	`, serverID, orgID).Scan(
		&srv.ID, &srv.OrgID, &srv.SpaceID, &srv.Slug, &srv.Name,
		&srv.Transport, &srv.EndpointURL, &authEnc, &srv.Exposure, &srv.Enabled, &srv.CreatedAt, &srv.UpdatedAt,
	); err != nil {
		return MCPServer{}, "", mapPGError(err, "mcp_server")
	}
	srv.HasAuthConfig = authEnc != ""
	s.populateMCPServerAuthMeta(&srv, authEnc)
	return srv, authEnc, nil
}

func (s *Service) populateMCPServerAuthMeta(srv *MCPServer, authEnc string) {
	if srv == nil || strings.TrimSpace(authEnc) == "" || s == nil || s.vault == nil {
		return
	}
	payload, _, err := s.DecryptMCPAuthPayload(srv.ID, authEnc)
	if err != nil {
		return
	}
	if payload.AuthType != "" {
		srv.AuthType = payload.AuthType
	} else if payload.BearerToken != "" || payload.Token != "" || payload.APIKey != "" {
		srv.AuthType = MCPAuthTypeBearer
	} else if len(payload.Headers) > 0 {
		srv.AuthType = MCPAuthTypeHeader
	}
	if payload.StartupTimeoutSec > 0 {
		srv.StartupTimeoutSec = payload.StartupTimeoutSec
	}
	if strings.EqualFold(payload.AuthType, MCPAuthTypeOAuth2PKCE) && payload.AccessToken != "" {
		srv.OAuthConnected = true
	}
}
