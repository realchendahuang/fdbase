package toolproviders

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/fdbase/fdbase/server/internal/compose"
	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/internal/modules/devstudio"
)

// ExternalMCPProvider dynamically bridges enabled external HTTP/SSE MCP servers registered in
// mod-dev-studio (`mcp_discover`, `mcp__<slug>__<tool>`, and normalized `<slug>__<tool>` <=64 chars).
// External MCP tools default to DeferredCatalog (`ListDeferredTools`) to preserve Prefix KV Cache.
type ExternalMCPProvider struct {
	GetService func() *devstudio.Service
}

var (
	_ compose.ToolProvider         = (*ExternalMCPProvider)(nil)
	_ compose.DeferredToolProvider = (*ExternalMCPProvider)(nil)
)

func (p *ExternalMCPProvider) Name() string { return "devstudio_mcp" }

func (p *ExternalMCPProvider) Handles(toolName string) bool {
	if toolName == "mcp_discover" || strings.HasPrefix(toolName, "mcp__") {
		return true
	}
	return strings.Contains(toolName, "__") && !strings.HasPrefix(toolName, "__")
}

func (p *ExternalMCPProvider) ListTools(ctx context.Context, req contracts.RunRequest) []contracts.ToolDef {
	if p.GetService == nil || strings.TrimSpace(req.OrgID) == "" {
		return nil
	}
	devStudioSvc := p.GetService()
	if devStudioSvc == nil {
		return nil
	}
	boundMCP := collectBoundMCPSlugs(req.AgentPolicy)
	srvs, err := devStudioSvc.ListMCPServers(ctx, devstudio.ListMCPServersFilter{
		OrgID:       req.OrgID,
		SpaceID:     req.SpaceID,
		EnabledOnly: true,
		Limit:       20,
	})
	if err != nil || len(srvs) == 0 {
		return nil
	}

	var defs []contracts.ToolDef
	hasDeferred := false
	for _, srv := range srvs {
		if srv.Transport != devstudio.MCPTransportStreamableHTTP && srv.Transport != devstudio.MCPTransportSSE {
			continue
		}
		_, explicitlyBound := boundMCP[strings.ToLower(strings.TrimSpace(srv.Slug))]
		if srv.Exposure != devstudio.MCPExposureEager && !explicitlyBound {
			hasDeferred = true
			continue
		}
		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		mcpTools, mErr := devStudioSvc.ListMCPServerTools(probeCtx, req.OrgID, srv.ID)
		cancel()
		if mErr != nil || len(mcpTools) == 0 {
			continue
		}
		for _, mt := range mcpTools {
			defs = append(defs, buildMCPToolDef(srv, mt, false))
		}
	}
	if hasDeferred {
		defs = append(defs, contracts.ToolDef{
			Name:        "mcp_discover",
			Description: "列出当前空间/组织已注册的延迟加载（deferred）外部 MCP 服务器及其可用工具清单。",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"server_slug":{"type":"string","description":"可选指定 MCP 服务器 slug"}},"required":[]}`),
		})
	}
	return defs
}

// ListDeferredTools exposes paginated tools from deferred external MCP servers into the
// DeferredCatalog so initial turn Prompt Cache prefixes remain zero-pollution.
func (p *ExternalMCPProvider) ListDeferredTools(ctx context.Context, req contracts.RunRequest) []contracts.ToolDef {
	if p.GetService == nil || strings.TrimSpace(req.OrgID) == "" {
		return nil
	}
	devStudioSvc := p.GetService()
	if devStudioSvc == nil {
		return nil
	}
	boundMCP := collectBoundMCPSlugs(req.AgentPolicy)
	srvs, err := devStudioSvc.ListMCPServers(ctx, devstudio.ListMCPServersFilter{
		OrgID:       req.OrgID,
		SpaceID:     req.SpaceID,
		EnabledOnly: true,
		Limit:       20,
	})
	if err != nil || len(srvs) == 0 {
		return nil
	}

	var defs []contracts.ToolDef
	for _, srv := range srvs {
		if srv.Transport != devstudio.MCPTransportStreamableHTTP && srv.Transport != devstudio.MCPTransportSSE {
			continue
		}
		_, explicitlyBound := boundMCP[strings.ToLower(strings.TrimSpace(srv.Slug))]
		if srv.Exposure == devstudio.MCPExposureEager || explicitlyBound {
			continue
		}
		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		mcpTools, mErr := devStudioSvc.ListMCPServerTools(probeCtx, req.OrgID, srv.ID)
		cancel()
		if mErr != nil || len(mcpTools) == 0 {
			continue
		}
		for _, mt := range mcpTools {
			defs = append(defs, buildMCPToolDef(srv, mt, true))
		}
	}
	return defs
}

func collectBoundMCPSlugs(policy *contracts.AgentPolicy) map[string]struct{} {
	bound := make(map[string]struct{})
	if policy == nil {
		return bound
	}
	for _, slug := range policy.MCPServerSlugs {
		if norm := strings.ToLower(strings.TrimSpace(slug)); norm != "" {
			bound[norm] = struct{}{}
		}
	}
	return bound
}

func buildMCPToolDef(srv devstudio.MCPServer, mt devstudio.MCPToolSummary, deferred bool) contracts.ToolDef {
	fullName := devstudio.FormatMCPAgentToolName(srv.Slug, mt.Name)
	desc := strings.TrimSpace(mt.Description)
	if desc == "" {
		desc = fmt.Sprintf("External MCP tool %s on %s", mt.Name, srv.Name)
	} else {
		desc = fmt.Sprintf("[MCP:%s] %s", srv.Name, desc)
	}
	params := json.RawMessage(`{"type":"object","properties":{}}`)
	if len(mt.InputSchema) > 0 {
		if encoded, err := json.Marshal(mt.InputSchema); err == nil && json.Valid(encoded) {
			params = encoded
		}
	}
	var outSchema json.RawMessage
	if len(mt.OutputSchema) > 0 && json.Valid(mt.OutputSchema) {
		outSchema = mt.OutputSchema
	}
	return contracts.ToolDef{
		Name:         fullName,
		Description:  desc,
		Parameters:   params,
		OutputSchema: outSchema,
		Deferred:     deferred,
	}
}

func (p *ExternalMCPProvider) Execute(ctx context.Context, inv contracts.ToolInvocation) (contracts.ToolResult, error) {
	var devStudioSvc *devstudio.Service
	if p.GetService != nil {
		devStudioSvc = p.GetService()
	}
	if devStudioSvc == nil {
		return contracts.ToolResult{IsError: true, Content: "dev-studio module not enabled"}, nil
	}
	if inv.ToolName == "mcp_discover" {
		return p.execDiscover(ctx, devStudioSvc, inv)
	}
	return p.execExternalTool(ctx, devStudioSvc, inv)
}

func (p *ExternalMCPProvider) execDiscover(ctx context.Context, devStudioSvc *devstudio.Service, inv contracts.ToolInvocation) (contracts.ToolResult, error) {
	var args struct {
		ServerSlug string `json:"server_slug"`
	}
	_ = json.Unmarshal(inv.Arguments, &args)
	targetSlug := strings.ToLower(strings.TrimSpace(args.ServerSlug))

	srvs, err := devStudioSvc.ListMCPServers(ctx, devstudio.ListMCPServersFilter{
		OrgID:       inv.OrgID,
		SpaceID:     inv.SpaceID,
		EnabledOnly: true,
		Limit:       20,
	})
	if err != nil {
		return contracts.ToolResult{IsError: true, Content: err.Error()}, nil
	}
	var sb strings.Builder
	found := 0
	for _, srv := range srvs {
		if targetSlug != "" && strings.ToLower(srv.Slug) != targetSlug {
			continue
		}
		found++
		fmt.Fprintf(&sb, "- **%s** (`%s`, transport=%s, exposure=%s)\n", srv.Name, srv.Slug, srv.Transport, srv.Exposure)
		if srv.Transport == devstudio.MCPTransportStreamableHTTP || srv.Transport == devstudio.MCPTransportSSE {
			pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			tools, tErr := devStudioSvc.ListMCPServerTools(pCtx, inv.OrgID, srv.ID)
			cancel()
			if tErr != nil && (errors.Is(tErr, devstudio.ErrMCPOAuthRequired) || strings.Contains(tErr.Error(), devstudio.ErrMCPOAuthRequired.Error())) {
				fmt.Fprintf(&sb, "  - 需要先完成 OAuth 2.1 授权（`POST /api/v1/spaces/%s/mcp-servers/%s/oauth/start`）\n",
					defaultSpaceSlugForPrompt(inv.SpaceSlug), srv.ID)
				continue
			}
			if tErr == nil && len(tools) > 0 {
				for _, t := range tools {
					fmt.Fprintf(&sb, "  - `%s`: %s\n", devstudio.FormatMCPAgentToolName(srv.Slug, t.Name), ClipRunes(t.Description, 120))
				}
			}
		}
	}
	if found == 0 {
		return contracts.ToolResult{Content: "当前未发现匹配的已启用外部 MCP 服务器。"}, nil
	}
	return contracts.ToolResult{Content: strings.TrimSpace(sb.String())}, nil
}

func (p *ExternalMCPProvider) execExternalTool(ctx context.Context, devStudioSvc *devstudio.Service, inv contracts.ToolInvocation) (contracts.ToolResult, error) {
	var serverSlug, rawToolName string
	if strings.HasPrefix(inv.ToolName, "mcp__") {
		parts := strings.SplitN(inv.ToolName, "__", 3)
		if len(parts) != 3 || parts[1] == "" || parts[2] == "" {
			return contracts.ToolResult{IsError: true, Content: fmt.Sprintf("invalid MCP tool name %q", inv.ToolName)}, nil
		}
		serverSlug, rawToolName = parts[1], parts[2]
	} else {
		parts := strings.SplitN(inv.ToolName, "__", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return contracts.ToolResult{IsError: true, Content: fmt.Sprintf("invalid MCP tool name %q", inv.ToolName)}, nil
		}
		serverSlug, rawToolName = parts[0], parts[1]
	}

	srvs, err := devStudioSvc.ListMCPServers(ctx, devstudio.ListMCPServersFilter{
		OrgID:       inv.OrgID,
		SpaceID:     inv.SpaceID,
		EnabledOnly: true,
		Limit:       50,
	})
	if err != nil {
		return contracts.ToolResult{IsError: true, Content: err.Error()}, nil
	}
	var target *devstudio.MCPServer
	for i := range srvs {
		if strings.EqualFold(srvs[i].Slug, serverSlug) ||
			strings.HasPrefix(devstudio.NormalizeMCPToolName(srvs[i].Slug, rawToolName), serverSlug+"__") {
			target = &srvs[i]
			break
		}
	}
	if target == nil {
		return contracts.ToolResult{IsError: true, Content: fmt.Sprintf("enabled MCP server %q not found", serverSlug)}, nil
	}

	// Resolve normalized or truncated tool names back to the remote MCP server's canonical tool name.
	resolvedToolName := rawToolName
	if tools, tErr := devStudioSvc.ListMCPServerTools(ctx, inv.OrgID, target.ID); tErr == nil {
		for _, mt := range tools {
			if mt.Name == rawToolName ||
				devstudio.FormatMCPAgentToolName(target.Slug, mt.Name) == inv.ToolName ||
				devstudio.NormalizeMCPToolName(target.Slug, mt.Name) == inv.ToolName {
				resolvedToolName = mt.Name
				break
			}
		}
	}

	var argsMap map[string]any
	if len(inv.Arguments) > 0 {
		_ = json.Unmarshal(inv.Arguments, &argsMap)
	}
	res, err := devStudioSvc.CallMCPTool(ctx, inv.OrgID, target.ID, resolvedToolName, argsMap)
	if err != nil {
		if errors.Is(err, devstudio.ErrMCPOAuthRequired) {
			spaceSlug := defaultSpaceSlugForPrompt(inv.SpaceSlug)
			return contracts.ToolResult{
				IsError: true,
				Content: fmt.Sprintf(
					"外部 MCP 服务器 **%s** (`%s`) 需要 OAuth 2.1 授权后才能调用工具 `%s`。请管理员在 Dev Studio 发起授权（`POST /api/v1/spaces/%s/mcp-servers/%s/oauth/start`）完成后重试。",
					target.Name, target.Slug, resolvedToolName, spaceSlug, target.ID,
				),
				Data: contracts.FormatJSON(map[string]any{
					"oauth_required": true,
					"server_id":      target.ID,
					"server_slug":    target.Slug,
					"oauth_start":    fmt.Sprintf("/api/v1/spaces/%s/mcp-servers/%s/oauth/start", spaceSlug, target.ID),
				}),
			}, nil
		}
		return contracts.ToolResult{IsError: true, Content: err.Error()}, nil
	}

	dataPayload := any(res.RawResult)
	if res.StructuredContent != nil {
		dataPayload = map[string]any{
			"structuredContent": res.StructuredContent,
			"raw_result":        res.RawResult,
		}
	}
	return contracts.ToolResult{
		Content: res.Content,
		IsError: res.IsError,
		Data:    contracts.FormatJSON(dataPayload),
	}, nil
}

func defaultSpaceSlugForPrompt(spaceSlug string) string {
	if s := strings.TrimSpace(spaceSlug); s != "" {
		return s
	}
	return "org-all"
}
