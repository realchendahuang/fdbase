package devstudio

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/fdbase/fdbase/server/internal/platform/netsec"
)

const (
	// MaxMCPListPages bounds paginated `tools/list` crawling to 1,000 pages per server.
	MaxMCPListPages = 1000
	// MaxMCPToolsPerServer caps total discovered tools per external MCP server.
	MaxMCPToolsPerServer = 2000
	// DefaultMCPStartupTimeoutSec is the default per-connection/handshake timeout (30s).
	DefaultMCPStartupTimeoutSec = 30
	// DefaultMCPListTotalBudgetSec is the default aggregate budget for paginated tools/list (120s).
	DefaultMCPListTotalBudgetSec = 120
	// MaxMCPStartupTimeoutSec is the hard upper ceiling for startup/probe timeout (300s).
	MaxMCPStartupTimeoutSec = 300
	// MaxNormalizedMCPToolNameLen caps normalized MCP tool identifiers to 64 ASCII characters.
	MaxNormalizedMCPToolNameLen = 64
)

// SupportedMCPProtocolVersions lists MCP protocol revisions tried in descending order during `initialize`.
var SupportedMCPProtocolVersions = []string{
	"2025-11-25",
	"2025-06-18",
	"2025-03-26",
	"2024-11-05",
}

type mcpHTTPError struct {
	StatusCode int
	Body       string
}

func (e *mcpHTTPError) Error() string {
	return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Body)
}

type mcpNegotiationResult struct {
	InitResult        map[string]any
	ProtocolVersion   string
	SessionID         string
	PostURL           string
	FallbackTransport string
}

type mcpPaginationResult struct {
	Tools              []MCPToolSummary
	PagesFetched       int
	Truncated          bool
	CursorLoopDetected bool
}

// sanitizeMCPIdentifier replaces any character outside [a-zA-Z0-9_-] with '_' and trims edges.
func sanitizeMCPIdentifier(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "unnamed"
	}
	var sb strings.Builder
	sb.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			sb.WriteByte(c)
		} else {
			sb.WriteByte('_')
		}
	}
	out := strings.Trim(sb.String(), "_")
	if out == "" {
		return "unnamed"
	}
	return out
}

// NormalizeMCPToolName produces a deterministic `[a-zA-Z0-9_-]` tool identifier of at most 64 chars
// in the canonical form `{sanitized_server_slug}__{sanitized_tool_name}`.
func NormalizeMCPToolName(serverSlug, toolName string) string {
	sSlug := sanitizeMCPIdentifier(serverSlug)
	sTool := sanitizeMCPIdentifier(toolName)
	combined := sSlug + "__" + sTool
	if len(combined) <= MaxNormalizedMCPToolNameLen {
		return combined
	}
	sum := sha256.Sum256([]byte(serverSlug + "\x00" + toolName))
	hashSuffix := "_" + hex.EncodeToString(sum[:4]) // 9 chars
	prefixBudget := MaxNormalizedMCPToolNameLen - len(hashSuffix)
	if len(sSlug) > prefixBudget-4 {
		sSlug = sSlug[:max(1, prefixBudget-4)]
	}
	rem := prefixBudget - len(sSlug) - 2
	if rem < 1 {
		return combined[:prefixBudget] + hashSuffix
	}
	if len(sTool) > rem {
		sTool = sTool[:rem]
	}
	return sSlug + "__" + sTool + hashSuffix
}

// FormatMCPAgentToolName builds the agent-visible `mcp__{slug}__{tool}` name bounded to <= 64 chars.
func FormatMCPAgentToolName(serverSlug, toolName string) string {
	sSlug := sanitizeMCPIdentifier(serverSlug)
	sTool := sanitizeMCPIdentifier(toolName)
	combined := "mcp__" + sSlug + "__" + sTool
	if len(combined) <= MaxNormalizedMCPToolNameLen {
		return combined
	}
	sum := sha256.Sum256([]byte(serverSlug + "\x00" + toolName))
	hashSuffix := "_" + hex.EncodeToString(sum[:4]) // 9 chars
	// Budget after "mcp__" (5) + "__" (2) + hashSuffix (9) = 48 chars
	maxSlug := 20
	if len(sSlug) > maxSlug {
		sSlug = sSlug[:maxSlug]
	}
	rem := MaxNormalizedMCPToolNameLen - len("mcp__") - len(sSlug) - 2 - len(hashSuffix)
	if rem < 1 {
		return combined[:MaxNormalizedMCPToolNameLen-len(hashSuffix)] + hashSuffix
	}
	if len(sTool) > rem {
		sTool = sTool[:rem]
	}
	return "mcp__" + sSlug + "__" + sTool + hashSuffix
}

func clampMCPTimeoutSec(sec, fallback int) int {
	if sec <= 0 {
		sec = fallback
	}
	if sec > MaxMCPStartupTimeoutSec {
		sec = MaxMCPStartupTimeoutSec
	}
	return sec
}

// mcpNegotiateInitialize performs 4-revision MCP `initialize` negotiation
// (2025-11-25 -> 2025-06-18 -> 2025-03-26 -> 2024-11-05) over Streamable HTTP,
// falling back automatically to Legacy SSE on HTTP 404/405 when transport is not locked.
func mcpNegotiateInitialize(
	ctx context.Context,
	client *http.Client,
	policy netsec.Policy,
	endpointURL string,
	authHeaders map[string]string,
	lockedTransport bool,
) (mcpNegotiationResult, error) {
	postURL := endpointURL
	fallbackTransport := ""

	tryInit := func(targetURL string) (mcpNegotiationResult, error) {
		var lastErr error
		for _, ver := range SupportedMCPProtocolVersions {
			initPayload := map[string]any{
				"jsonrpc": "2.0",
				"id":      1,
				"method":  "initialize",
				"params": map[string]any{
					"protocolVersion": ver,
					"capabilities":    map[string]any{},
					"clientInfo": map[string]any{
						"name":    "fdbase",
						"version": "1.0.0",
					},
				},
			}
			res, sessionID, err := callMCPJSONRPC(ctx, client, targetURL, authHeaders, "", initPayload)
			if err == nil {
				pv := ver
				if serverPV, ok := res["protocolVersion"].(string); ok && strings.TrimSpace(serverPV) != "" {
					pv = strings.TrimSpace(serverPV)
				}
				return mcpNegotiationResult{
					InitResult:        res,
					ProtocolVersion:   pv,
					SessionID:         sessionID,
					PostURL:           targetURL,
					FallbackTransport: fallbackTransport,
				}, nil
			}
			lastErr = err
			var httpErr *mcpHTTPError
			if errors.As(err, &httpErr) {
				if httpErr.StatusCode == http.StatusUnauthorized {
					return mcpNegotiationResult{}, fmt.Errorf("%w: %v", ErrMCPOAuthRequired, err)
				}
				if httpErr.StatusCode == http.StatusNotFound || httpErr.StatusCode == http.StatusMethodNotAllowed {
					return mcpNegotiationResult{}, err
				}
			}
			if !isMCPVersionNegotiationError(err) {
				return mcpNegotiationResult{}, err
			}
		}
		return mcpNegotiationResult{}, lastErr
	}

	res, err := tryInit(postURL)
	if err == nil {
		return res, nil
	}
	var httpErr *mcpHTTPError
	if !lockedTransport && errors.As(err, &httpErr) &&
		(httpErr.StatusCode == http.StatusNotFound || httpErr.StatusCode == http.StatusMethodNotAllowed) {
		ssePostURL, sseErr := discoverLegacySSEEndpoint(ctx, client, policy, endpointURL, authHeaders)
		if sseErr != nil {
			return mcpNegotiationResult{}, fmt.Errorf("streamable_http failed (%v) and legacy SSE fallback failed: %w", err, sseErr)
		}
		fallbackTransport = MCPTransportSSE
		return tryInit(ssePostURL)
	}
	return mcpNegotiationResult{}, err
}

func isMCPVersionNegotiationError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "protocolversion") ||
		strings.Contains(msg, "protocol version") ||
		strings.Contains(msg, "unsupported version") ||
		strings.Contains(msg, "invalid params") ||
		strings.Contains(msg, "-32602") ||
		strings.Contains(msg, "http 400")
}

// discoverLegacySSEEndpoint performs a GET against a legacy MCP SSE endpoint, reads the
// initial `event: endpoint` frame, validates the resolved POST URL against SSRF policy,
// and returns the absolute POST endpoint.
func discoverLegacySSEEndpoint(
	ctx context.Context,
	client *http.Client,
	policy netsec.Policy,
	endpointURL string,
	authHeaders map[string]string,
) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpointURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "text/event-stream")
	for k, v := range authHeaders {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		return "", fmt.Errorf("%w: legacy SSE returned HTTP 401", ErrMCPOAuthRequired)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("legacy SSE handshake HTTP %d", resp.StatusCode)
	}

	scanner := bufio.NewScanner(io.LimitReader(resp.Body, 64*1024))
	var currentEvent string
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "event:") {
			currentEvent = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if strings.HasPrefix(line, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data == "" {
				continue
			}
			if currentEvent == "" || strings.EqualFold(currentEvent, "endpoint") {
				baseU, bErr := url.Parse(endpointURL)
				if bErr != nil {
					return "", bErr
				}
				relU, rErr := url.Parse(data)
				if rErr != nil {
					return "", rErr
				}
				resolved := baseU.ResolveReference(relU).String()
				if _, vErr := policy.ValidateURL(resolved); vErr != nil {
					return "", fmt.Errorf("legacy SSE endpoint blocked by SSRF policy: %w", vErr)
				}
				return resolved, nil
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", errors.New("legacy SSE stream closed without endpoint event")
}

// mcpListToolsPaginated fetches all pages of `tools/list` up to MaxMCPListPages (1,000)
// and MaxMCPToolsPerServer (2,000), stopping immediately on empty or cyclic nextCursor.
func mcpListToolsPaginated(
	ctx context.Context,
	client *http.Client,
	postURL string,
	authHeaders map[string]string,
	sessionID string,
	serverSlug string,
) (mcpPaginationResult, error) {
	out := mcpPaginationResult{
		Tools: make([]MCPToolSummary, 0),
	}
	seenCursors := make(map[string]struct{})
	cursor := ""

	for page := 1; page <= MaxMCPListPages; page++ {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		toolsPayload := map[string]any{
			"jsonrpc": "2.0",
			"id":      page + 1,
			"method":  "tools/list",
			"params":  params,
		}
		toolsRes, newSessionID, err := callMCPJSONRPC(ctx, client, postURL, authHeaders, sessionID, toolsPayload)
		if err != nil {
			if page == 1 {
				return out, err
			}
			// Preserve already collected pages on mid-pagination failure.
			out.Truncated = true
			return out, nil
		}
		if newSessionID != "" {
			sessionID = newSessionID
		}
		out.PagesFetched = page

		if rawTools, ok := toolsRes["tools"].([]any); ok {
			for _, item := range rawTools {
				if len(out.Tools) >= MaxMCPToolsPerServer {
					out.Truncated = true
					return out, nil
				}
				tm, ok := item.(map[string]any)
				if !ok {
					continue
				}
				name := strings.TrimSpace(fmt.Sprint(tm["name"]))
				if name == "" || name == "<nil>" {
					continue
				}
				ts := MCPToolSummary{
					Name:           name,
					NormalizedName: NormalizeMCPToolName(serverSlug, name),
				}
				if d, ok := tm["description"].(string); ok {
					ts.Description = d
				}
				if schema, ok := tm["inputSchema"].(map[string]any); ok {
					ts.InputSchema = schema
				}
				if rawOut, exists := tm["outputSchema"]; exists && rawOut != nil {
					if encoded, mErr := json.Marshal(rawOut); mErr == nil && json.Valid(encoded) {
						ts.OutputSchema = json.RawMessage(encoded)
					}
				}
				out.Tools = append(out.Tools, ts)
			}
		}

		if len(out.Tools) >= MaxMCPToolsPerServer {
			out.Truncated = true
			return out, nil
		}

		nextCursor, _ := toolsRes["nextCursor"].(string)
		nextCursor = strings.TrimSpace(nextCursor)
		if nextCursor == "" {
			return out, nil
		}
		if _, dup := seenCursors[nextCursor]; dup {
			out.CursorLoopDetected = true
			out.Truncated = true
			return out, nil
		}
		seenCursors[nextCursor] = struct{}{}
		cursor = nextCursor
		if page == MaxMCPListPages {
			out.Truncated = true
		}
	}
	return out, nil
}

func extractMCPToolCallOutput(rawRes map[string]any) (content string, structured any, isErr bool) {
	isErr, _ = rawRes["isError"].(bool)
	if sc, ok := rawRes["structuredContent"]; ok && sc != nil {
		structured = sc
	}
	var textParts []string
	if blocks, ok := rawRes["content"].([]any); ok {
		for _, blk := range blocks {
			bm, ok := blk.(map[string]any)
			if !ok {
				continue
			}
			if txt, ok := bm["text"].(string); ok && strings.TrimSpace(txt) != "" {
				textParts = append(textParts, txt)
			}
		}
	}
	if structured != nil {
		if encoded, err := json.Marshal(structured); err == nil {
			content = string(encoded)
		}
	}
	if strings.TrimSpace(content) == "" {
		content = strings.Join(textParts, "\n")
	}
	if strings.TrimSpace(content) == "" {
		if encoded, mErr := json.Marshal(rawRes); mErr == nil {
			content = string(encoded)
		}
	}
	return content, structured, isErr
}

// Ensure unused bytes import avoided if refactored; used in SSE helper if needed.
var _ = bytes.TrimSpace
