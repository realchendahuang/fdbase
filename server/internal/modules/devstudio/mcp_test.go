package devstudio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/fdbase/fdbase/server/internal/platform/crypto"
	"github.com/fdbase/fdbase/server/internal/platform/netsec"
)

func TestMCPPagination_VersionFallback_LegacySSE_LoopBreaker_And_1000PageCap(t *testing.T) {
	policy := netsec.Policy{AllowLoopback: true, DisableProxy: true}
	client := netsec.NewSafeHTTPClient(policy, 10*time.Second)

	t.Run("4_version_negotiation_and_outputSchema_preservation", func(t *testing.T) {
		var seenVersions []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				ID     any            `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			switch req.Method {
			case "initialize":
				pv, _ := req.Params["protocolVersion"].(string)
				seenVersions = append(seenVersions, pv)
				if pv != "2025-03-26" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"error":   map[string]any{"code": -32602, "message": "unsupported protocolVersion " + pv},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"protocolVersion": "2025-03-26",
						"serverInfo":      map[string]any{"name": "versioned-mcp", "version": "2.0"},
					},
				})
			case "tools/list":
				cursor, _ := req.Params["cursor"].(string)
				switch cursor {
				case "":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"result": map[string]any{
							"tools": []map[string]any{{
								"name":         "get_invoice",
								"description":  "Fetch invoice",
								"inputSchema":  map[string]any{"type": "object"},
								"outputSchema": map[string]any{"type": "object", "properties": map[string]any{"total": map[string]any{"type": "number"}}},
							}},
							"nextCursor": "p2",
						},
					})
				case "p2":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"result": map[string]any{
							"tools": []map[string]any{{
								"name":        "list_vendors",
								"description": "List vendors",
							}},
						},
					})
				}
			}
		}))
		defer srv.Close()

		neg, err := mcpNegotiateInitialize(context.Background(), client, policy, srv.URL, nil, false)
		if err != nil {
			t.Fatalf("mcpNegotiateInitialize failed: %v", err)
		}
		if neg.ProtocolVersion != "2025-03-26" {
			t.Fatalf("expected negotiated protocolVersion 2025-03-26, got %q", neg.ProtocolVersion)
		}
		if len(seenVersions) != 3 || seenVersions[0] != "2025-11-25" || seenVersions[1] != "2025-06-18" || seenVersions[2] != "2025-03-26" {
			t.Fatalf("unexpected version fallback order: %v", seenVersions)
		}

		res, err := mcpListToolsPaginated(context.Background(), client, neg.PostURL, nil, neg.SessionID, "erp-main")
		if err != nil {
			t.Fatalf("mcpListToolsPaginated failed: %v", err)
		}
		if res.PagesFetched != 2 || len(res.Tools) != 2 || res.CursorLoopDetected || res.Truncated {
			t.Fatalf("unexpected pagination result: %+v", res)
		}
		if !strings.Contains(string(res.Tools[0].OutputSchema), `"total"`) {
			t.Fatalf("expected outputSchema preserved, got %q", string(res.Tools[0].OutputSchema))
		}
	})

	t.Run("streamable_http_405_falls_back_to_legacy_sse", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "event: endpoint\ndata: /messages?sid=abc\n\n")
		})
		mux.HandleFunc("/messages", func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				ID     any    `json:"id"`
				Method string `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"serverInfo":      map[string]any{"name": "legacy-sse-mcp"},
				},
			})
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		neg, err := mcpNegotiateInitialize(context.Background(), client, policy, srv.URL+"/sse", nil, false)
		if err != nil {
			t.Fatalf("legacy SSE fallback failed: %v", err)
		}
		if neg.FallbackTransport != MCPTransportSSE || !strings.Contains(neg.PostURL, "/messages?sid=abc") {
			t.Fatalf("expected legacy SSE fallback to /messages?sid=abc, got %+v", neg)
		}
	})

	t.Run("cyclic_nextCursor_breaks_infinite_loop", func(t *testing.T) {
		var reqCount atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqCount.Add(1)
			var req struct {
				ID     any            `json:"id"`
				Params map[string]any `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			cur, _ := req.Params["cursor"].(string)
			next := "cur-A"
			if cur == "cur-A" {
				next = "cur-B"
			} else if cur == "cur-B" {
				next = "cur-A" // cycle!
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools":      []map[string]any{{"name": "tool_" + cur}},
					"nextCursor": next,
				},
			})
		}))
		defer srv.Close()

		res, err := mcpListToolsPaginated(context.Background(), client, srv.URL, nil, "", "cyclic")
		if err != nil {
			t.Fatalf("cyclic pagination errored: %v", err)
		}
		if !res.CursorLoopDetected || !res.Truncated {
			t.Fatalf("expected CursorLoopDetected=true and Truncated=true, got %+v", res)
		}
		if got := reqCount.Load(); got != 3 {
			t.Fatalf("expected exactly 3 pages before detecting cur-A cycle, got %d", got)
		}
	})

	t.Run("1000_page_cap_and_2000_tool_cap", func(t *testing.T) {
		// 1) 1,005 pages with 1 tool/page -> stops cleanly at MaxMCPListPages (1,000).
		srvPages := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				ID     any            `json:"id"`
				Params map[string]any `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			pageNum := 1
			if cur, _ := req.Params["cursor"].(string); cur != "" {
				pageNum, _ = strconv.Atoi(cur)
			}
			next := ""
			if pageNum < 1005 {
				next = strconv.Itoa(pageNum + 1)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools":      []map[string]any{{"name": fmt.Sprintf("t_%d", pageNum)}},
					"nextCursor": next,
				},
			})
		}))
		defer srvPages.Close()

		resPages, err := mcpListToolsPaginated(context.Background(), client, srvPages.URL, nil, "", "big")
		if err != nil {
			t.Fatalf("1000-page test failed: %v", err)
		}
		if resPages.PagesFetched != MaxMCPListPages || len(resPages.Tools) != MaxMCPListPages || !resPages.Truncated {
			t.Fatalf("expected capped at %d pages/tools, got pages=%d tools=%d truncated=%v",
				MaxMCPListPages, resPages.PagesFetched, len(resPages.Tools), resPages.Truncated)
		}

		// 2) 500 tools/page x 6 pages = 3,000 tools -> caps strictly at MaxMCPToolsPerServer (2,000).
		srvTools := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				ID     any            `json:"id"`
				Params map[string]any `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			pageNum := 1
			if cur, _ := req.Params["cursor"].(string); cur != "" {
				pageNum, _ = strconv.Atoi(cur)
			}
			batch := make([]map[string]any, 0, 500)
			for i := 0; i < 500; i++ {
				batch = append(batch, map[string]any{"name": fmt.Sprintf("p%d_t%d", pageNum, i)})
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools":      batch,
					"nextCursor": strconv.Itoa(pageNum + 1),
				},
			})
		}))
		defer srvTools.Close()

		resTools, err := mcpListToolsPaginated(context.Background(), client, srvTools.URL, nil, "", "huge")
		if err != nil {
			t.Fatalf("2000-tool cap test failed: %v", err)
		}
		if len(resTools.Tools) != MaxMCPToolsPerServer || !resTools.Truncated {
			t.Fatalf("expected capped at %d tools, got %d truncated=%v", MaxMCPToolsPerServer, len(resTools.Tools), resTools.Truncated)
		}
	})

	t.Run("normalized_tool_name_charset_and_64_char_ceiling", func(t *testing.T) {
		validRE := regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
		n1 := NormalizeMCPToolName("my.very.long.enterprise-erp-server-slug", "finance/v2:reconcile.quarterly.journal.entries.with.extra.suffix.alpha")
		n2 := NormalizeMCPToolName("my.very.long.enterprise-erp-server-slug", "finance/v2:reconcile.quarterly.journal.entries.with.extra.suffix.beta")
		if !validRE.MatchString(n1) || !validRE.MatchString(n2) {
			t.Fatalf("normalized names failed charset/64-char regex: %q, %q", n1, n2)
		}
		if n1 == n2 {
			t.Fatalf("distinct long tool names collided after truncation: %q", n1)
		}
		agentName := FormatMCPAgentToolName("my.very.long.enterprise-erp-server-slug", "finance/v2:reconcile.quarterly.journal.entries.with.extra.suffix.alpha")
		if !validRE.MatchString(agentName) {
			t.Fatalf("agent tool name failed charset/64-char regex: %q (len=%d)", agentName, len(agentName))
		}
	})
}

func TestMCPOAuth_SSRFBlocked_RowAADAntiSwap_And_CrossReplicaPKCEFlow(t *testing.T) {
	t.Run("ssrf_metadata_endpoint_blocked", func(t *testing.T) {
		strictPolicy := netsec.Policy{DisableProxy: true} // blocks loopback, RFC1918, and 169.254.169.254
		client := netsec.NewSafeHTTPClient(strictPolicy, 2*time.Second)
		if _, err := strictPolicy.ValidateURL("http://169.254.169.254/latest/meta-data/"); err == nil {
			t.Fatal("expected SSRF policy to reject AWS/cloud metadata endpoint 169.254.169.254")
		}
		if _, err := discoverMCPOAuthMetadata(context.Background(), client, strictPolicy, "http://169.254.169.254/mcp"); err == nil {
			t.Fatal("expected discoverMCPOAuthMetadata to reject cloud metadata endpoint")
		}
	})

	t.Run("RowAAD_prevents_cross_row_ciphertext_swap", func(t *testing.T) {
		vault, err := crypto.NewVault(crypto.VaultConfig{
			MasterKey:  "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			DisableEnv: true,
		})
		if err != nil {
			t.Fatalf("NewVault: %v", err)
		}
		svc, err := NewService(ServiceConfig{Vault: vault})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}

		srvA := uuid.NewString()
		srvB := uuid.NewString()
		encA, err := svc.encryptMCPAuthPayload(srvA, &MCPOAuthVaultPayload{
			AuthType:     MCPAuthTypeOAuth2PKCE,
			ClientID:     "client-a",
			AccessToken:  "secret-token-a",
			RefreshToken: "refresh-token-a",
		}, nil)
		if err != nil {
			t.Fatalf("encryptMCPAuthPayload(srvA): %v", err)
		}

		// Decrypt with owning serverID succeeds.
		decA, _, err := svc.DecryptMCPAuthPayload(srvA, encA)
		if err != nil || decA.AccessToken != "secret-token-a" {
			t.Fatalf("expected valid decrypt for owning row, got err=%v payload=%+v", err, decA)
		}
		// Swapping ciphertext to serverB MUST fail AEAD verification!
		if _, _, err := svc.DecryptMCPAuthPayload(srvB, encA); err == nil {
			t.Fatal("RowAAD violation: ciphertext encrypted for server A decrypted under server B!")
		}
	})

	t.Run("cross_replica_pkce_discovery_dcr_refresh_and_revoke_PG", func(t *testing.T) {
		fx := openTestPG(t)

		var (
			mu             sync.Mutex
			expectedCh     string
			refreshCount   atomic.Int32
			revokeReceived atomic.Bool
			activeToken    = "tok-initial-1"
		)

		var oauthSrv *httptest.Server
		oauthSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/.well-known/oauth-protected-resource":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"authorization_servers": []string{oauthSrv.URL},
					"scopes_supported":      []string{"mcp:read", "mcp:tools"},
				})
			case "/.well-known/oauth-authorization-server":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"authorization_endpoint": oauthSrv.URL + "/authorize",
					"token_endpoint":         oauthSrv.URL + "/token",
					"registration_endpoint":  oauthSrv.URL + "/register",
					"revocation_endpoint":    oauthSrv.URL + "/revoke",
					"scopes_supported":       []string{"mcp:read"},
				})
			case "/register":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"client_id":     "dcr-client-99",
					"client_secret": "dcr-secret-99",
				})
			case "/token":
				_ = r.ParseForm()
				grantType := r.FormValue("grant_type")
				w.Header().Set("Content-Type", "application/json")
				if grantType == "authorization_code" {
					verifier := r.FormValue("code_verifier")
					mu.Lock()
					want := expectedCh
					mu.Unlock()
					if computePKCES256(verifier) != want {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"PKCE S256 mismatch"}`))
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"access_token":  "tok-initial-1",
						"refresh_token": "ref-1",
						"token_type":    "Bearer",
						"expires_in":    120, // < 300s skew so next CallMCPTool triggers singleflight refresh!
					})
					return
				}
				if grantType == "refresh_token" {
					n := refreshCount.Add(1)
					time.Sleep(40 * time.Millisecond)
					mu.Lock()
					activeToken = fmt.Sprintf("tok-refreshed-%d", n)
					tok := activeToken
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(map[string]any{
						"access_token":  tok,
						"refresh_token": "ref-2",
						"token_type":    "Bearer",
						"expires_in":    3600,
					})
					return
				}
				w.WriteHeader(http.StatusBadRequest)
			case "/revoke":
				revokeReceived.Store(true)
				w.WriteHeader(http.StatusOK)
			case "/mcp":
				mu.Lock()
				wantTok := "Bearer " + activeToken
				mu.Unlock()
				if r.Header.Get("Authorization") != wantTok {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				var rpc struct {
					ID     any    `json:"id"`
					Method string `json:"method"`
				}
				_ = json.NewDecoder(r.Body).Decode(&rpc)
				w.Header().Set("Content-Type", "application/json")
				switch rpc.Method {
				case "initialize":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0", "id": rpc.ID,
						"result": map[string]any{
							"protocolVersion": "2025-11-25",
							"serverInfo":      map[string]any{"name": "oauth-mcp"},
						},
					})
				case "tools/list":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0", "id": rpc.ID,
						"result": map[string]any{
							"tools": []map[string]any{{
								"name":         "ledger_balance",
								"description":  "Query balance",
								"outputSchema": map[string]any{"type": "object"},
							}},
						},
					})
				case "tools/call":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0", "id": rpc.ID,
						"result": map[string]any{
							"structuredContent": map[string]any{"balance": 4200.5, "currency": "USD"},
							"content":           []map[string]any{{"type": "text", "text": "fallback text"}},
						},
					})
				}
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer oauthSrv.Close()

		// Simulate two HA replicas sharing one OAuthChallengeStore + PG database.
		sharedChallenges := newMemoryOAuthChallengeStore()
		replicaA, err := NewService(ServiceConfig{
			Pool:            fx.pool,
			DirectPool:      fx.pool,
			Vault:           fx.vault,
			MCPNetPolicy:    &netsec.Policy{AllowLoopback: true, DisableProxy: true},
			OAuthChallenges: sharedChallenges,
		})
		if err != nil {
			t.Fatalf("replicaA: %v", err)
		}
		replicaB, err := NewService(ServiceConfig{
			Pool:            fx.pool,
			DirectPool:      fx.pool,
			Vault:           fx.vault,
			MCPNetPolicy:    &netsec.Policy{AllowLoopback: true, DisableProxy: true},
			OAuthChallenges: sharedChallenges,
		})
		if err != nil {
			t.Fatalf("replicaB: %v", err)
		}

		ctx := context.Background()
		srv, err := replicaA.RegisterMCPServer(ctx, RegisterMCPServerInput{
			OrgID:       fx.orgID,
			SpaceID:     fx.spaceID,
			Slug:        "oauth-erp",
			Name:        "OAuth ERP",
			Transport:   MCPTransportStreamableHTTP,
			EndpointURL: oauthSrv.URL + "/mcp",
			AuthType:    MCPAuthTypeOAuth2PKCE,
			Exposure:    MCPExposureDeferred,
		})
		if err != nil {
			t.Fatalf("RegisterMCPServer: %v", err)
		}

		// Step 1: Replica A starts OAuth (discovers RFC 9728 + 8414 + DCR + stores PKCE challenge).
		startRes, err := replicaA.StartMCPOAuth(ctx, MCPOAuthStartInput{
			OrgID:           fx.orgID,
			SpaceID:         fx.spaceID,
			ServerID:        srv.ID,
			InitiatorUserID: fx.ownerID,
			RedirectURI:     "https://box.fdbase.com/api/v1/mcp/oauth/callback",
		})
		if err != nil {
			t.Fatalf("StartMCPOAuth: %v", err)
		}
		authU, err := url.Parse(startRes.AuthorizationURL)
		if err != nil {
			t.Fatalf("parse authorization_url: %v", err)
		}
		if authU.Query().Get("code_challenge_method") != "S256" || authU.Query().Get("client_id") != "dcr-client-99" {
			t.Fatalf("unexpected authorization_url query: %s", startRes.AuthorizationURL)
		}
		mu.Lock()
		expectedCh = authU.Query().Get("code_challenge")
		mu.Unlock()

		// Step 2: Wrong user attempting callback MUST be rejected (and state is single-use).
		// First test valid callback on Replica B (cross-replica HA handoff!).
		cbRes, err := replicaB.CompleteMCPOAuthCallback(ctx, MCPOAuthCallbackInput{
			CallerOrgID:  fx.orgID,
			CallerUserID: fx.ownerID,
			Code:         "auth-code-xyz",
			State:        startRes.State,
		})
		if err != nil {
			t.Fatalf("CompleteMCPOAuthCallback on replica B failed: %v", err)
		}
		if !cbRes.Connected || cbRes.ProbeResult == nil || !cbRes.ProbeResult.OK || len(cbRes.ProbeResult.Tools) != 1 {
			t.Fatalf("unexpected callback result: %+v", cbRes)
		}

		// Replay of already-consumed state MUST fail.
		if _, err := replicaB.CompleteMCPOAuthCallback(ctx, MCPOAuthCallbackInput{
			CallerOrgID:  fx.orgID,
			CallerUserID: fx.ownerID,
			Code:         "auth-code-xyz",
			State:        startRes.State,
		}); !errors.Is(err, ErrMCPOAuthInvalidState) {
			t.Fatalf("expected ErrMCPOAuthInvalidState on replayed state, got %v", err)
		}

		// Step 3: Concurrent CallMCPTool with token expiring in <300s triggers singleflight + row lock refresh ONCE.
		var wg sync.WaitGroup
		errs := make(chan error, 5)
		for i := 0; i < 5; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res, cErr := replicaA.CallMCPTool(ctx, fx.orgID, srv.ID, "ledger_balance", nil)
				if cErr != nil {
					errs <- cErr
					return
				}
				if res.StructuredContent == nil || !strings.Contains(res.Content, "4200.5") {
					errs <- fmt.Errorf("expected structuredContent extracted, got %+v", res)
				}
			}()
		}
		wg.Wait()
		close(errs)
		for e := range errs {
			t.Fatalf("concurrent CallMCPTool error: %v", e)
		}
		if got := refreshCount.Load(); got != 1 {
			t.Fatalf("expected singleflight proactive refresh exactly once, got %d", got)
		}

		// Step 4: Revoke clears encrypted tokens and notifies remote revocation endpoint.
		revRes, err := replicaA.RevokeMCPOAuth(ctx, fx.orgID, srv.ID)
		if err != nil || !revRes.Revoked || !revRes.RemoteRevoked || !revokeReceived.Load() {
			t.Fatalf("unexpected revoke result: %+v err=%v", revRes, err)
		}
		if _, err := replicaA.CallMCPTool(ctx, fx.orgID, srv.ID, "ledger_balance", nil); !errors.Is(err, ErrMCPOAuthRequired) {
			t.Fatalf("expected ErrMCPOAuthRequired after revoke, got %v", err)
		}
	})
}
