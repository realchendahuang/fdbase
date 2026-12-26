package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/fdbase/fdbase/server/internal/core/gateway"
)

// CacheBreakpointPlan identifies the 3 prompt-cache breakpoints across Layers A, B, and C:
//   - Breakpoint #1: Layer A end (StaticSystemPrompt at messages[0])
//   - Breakpoint #2: Layer B end (last tool definition in Tools, when Tools is non-empty)
//   - Breakpoint #3: Layer C end (end of immutable replayed conversation prefix before Dynamic Tail)
type CacheBreakpointPlan struct {
	SystemIndex    int   `json:"system_index"`
	ToolEndIndex   int   `json:"tool_end_index"`
	PrefixMsgIndex int   `json:"prefix_msg_index"`
	MessageIndices []int `json:"message_indices"`
}

// PromptBuildResult bundles the 4-layer prompt messages, cache breakpoint plan, active tool set,
// immutable per-turn TurnContextEnvelope, manifest, and compaction output.
type PromptBuildResult struct {
	StaticSystemPrompt string
	SystemPromptHash   string // full 64-char SHA-256 hex
	SystemPromptHash16 string // first 16 hex chars
	Messages           []gateway.ChatMessage
	ToolSet            *ActiveToolSet
	TurnEnvelope       TurnContextEnvelope
	CachePlan          CacheBreakpointPlan
	Manifest           ContextManifest
	CompactedSummary   string
	CompactionEpoch    uint32
}

// BuildStaticSystemPrompt constructs Layer A (100% static system prompt):
// ONLY kernel safety rules, static AgentProfile PersonaMD, and fixed output/mode rules.
// STRICTLY FORBIDDEN here: time.Now(), WorkspaceSummary, SpaceMemoryMD, ConvMemoryMD,
// ProjectContextMD, Skills catalog/bodies, DeferredCatalog, or Compacted SummaryText.
func BuildStaticSystemPrompt(req RunRequest, pctx PromptContext) (prompt string, fullHash string, hash16 string) {
	var sys strings.Builder
	persona := strings.TrimSpace(pctx.PersonaMD)
	if persona == "" && req.AgentPolicy != nil {
		persona = strings.TrimSpace(req.AgentPolicy.PersonaMD)
	}
	if req.AgentPolicy != nil && strings.TrimSpace(req.AgentPolicy.ProfileName) != "" {
		fmt.Fprintf(&sys, "你是 FDBase AI 员工 **%s**", strings.TrimSpace(req.AgentPolicy.ProfileName))
		if slug := strings.TrimSpace(req.AgentPolicy.ProfileSlug); slug != "" {
			fmt.Fprintf(&sys, "（`@%s`）", slug)
		}
		sys.WriteString("。请基于工作区真实数据与工具调用结果给出清晰、准确、结构化的 Markdown 回答。\n")
	} else {
		sys.WriteString("你是 FDBase 智能工作台内置 AI 助手。请基于工作区真实数据与工具调用结果给出清晰、准确、结构化的 Markdown 回答。\n")
	}
	if persona != "" {
		sys.WriteString("\n## 角色人设与行为准则（Persona）\n")
		sys.WriteString(truncateRunes(persona, 4000))
		sys.WriteString("\n")
	}

	sys.WriteString("\n## 通用规则\n")
	sys.WriteString("1. 需要查文档、表格记录、项目上下文、会议纪要或资源详情时，优先调用可用工具获取事实，不要编造数据。\n")
	sys.WriteString("2. 引用工作区文件、数据表、记录、项目或会议时，尽量保留其 `fdb://` 规范链接方便用户一键跳转。\n")
	sys.WriteString("3. 默认使用用户提问的语言回复，内容简洁直接。\n")

	switch req.Mode {
	case RunModePlan:
		sys.WriteString("4. 当前运行模式为 `plan`（只读规划）：请先给出清晰的执行计划与检查点，严禁执行写入或触发外部副作用操作。\n")
	case RunModeDeepPlan:
		sys.WriteString("4. 当前运行模式为 `deep_plan`（深度只读方案）：请充分检索上下文后给出包含风险、依赖与验收标准的深度方案，严禁执行写入操作。\n")
	}

	prompt = sys.String()
	sum := sha256.Sum256([]byte(prompt))
	fullHash = hex.EncodeToString(sum[:])
	hash16 = fullHash[:16]
	return prompt, fullHash, hash16
}

// ComputeCacheBreakpoints computes the 3 prompt-cache breakpoints for a message sequence:
//   - Breakpoint #1: messages[0] (Layer A static system prompt)
//   - Breakpoint #2: last tool definition in Layer B (`len(tools)-1`, or -1 if no tools)
//   - Breakpoint #3: end of Layer C immutable prefix (second-to-last turn before Dynamic Tail)
func ComputeCacheBreakpoints(msgs []gateway.ChatMessage, toolCount int) CacheBreakpointPlan {
	plan := CacheBreakpointPlan{
		SystemIndex:    -1,
		ToolEndIndex:   -1,
		PrefixMsgIndex: -1,
	}
	if len(msgs) > 0 && msgs[0].Role == "system" {
		plan.SystemIndex = 0
		plan.MessageIndices = append(plan.MessageIndices, 0)
	}
	if toolCount > 0 {
		plan.ToolEndIndex = toolCount - 1
	}
	// Layer C ends at the message immediately preceding the Dynamic Tail (len(msgs)-2),
	// provided there is at least one replayed historical message after system.
	if len(msgs) >= 3 {
		prefixEnd := len(msgs) - 2
		if prefixEnd > 0 {
			plan.PrefixMsgIndex = prefixEnd
			plan.MessageIndices = append(plan.MessageIndices, prefixEnd)
		}
	}
	return plan
}

// ComputeLayerHashes returns deterministic SHA-256 hex digests for Layer A (static system prompt)
// and Layer B (monotonic active tool definitions) for cache stability verification & metrics.
func ComputeLayerHashes(staticSystemPrompt string, tools []gateway.ChatToolDef) (layerAHash, layerBHash string) {
	sumA := sha256.Sum256([]byte(staticSystemPrompt))
	layerAHash = hex.EncodeToString(sumA[:])

	bBytes, _ := json.Marshal(tools)
	sumB := sha256.Sum256(bBytes)
	layerBHash = hex.EncodeToString(sumB[:])
	return layerAHash, layerBHash
}

func (r *GatewayRunner) buildInitialMessages(req RunRequest, pctx PromptContext) []gateway.ChatMessage {
	msgs, _, _ := r.buildInitialMessagesWithBudget(req, pctx, nil)
	return msgs
}

func (r *GatewayRunner) buildInitialMessagesWithBudget(
	req RunRequest,
	pctx PromptContext,
	toolDefs []ToolDef,
) ([]gateway.ChatMessage, ContextManifest, string) {
	built := r.buildFourLayerPrompt(req, pctx, toolDefs, ActiveToolSetOptions{})
	return built.Messages, built.Manifest, built.CompactedSummary
}

func (r *GatewayRunner) buildFourLayerPrompt(
	req RunRequest,
	pctx PromptContext,
	toolDefs []ToolDef,
	toolOpts ActiveToolSetOptions,
) PromptBuildResult {
	budgetTokens := ResolveContextBudgetTokens(req.Conversation.Policy, req.AgentPolicy)
	approvalMode := resolveApprovalMode(req.AgentPolicy)

	// Exclude the triggering user message before running history budget & compaction.
	priorHistory := make([]Message, 0, len(pctx.History))
	for _, m := range pctx.History {
		if req.UserMessage.ID > 0 && m.ID == req.UserMessage.ID {
			continue
		}
		if m.Seq > 0 && req.UserMessage.Seq > 0 && m.Seq >= req.UserMessage.Seq {
			continue
		}
		priorHistory = append(priorHistory, m)
	}

	// Layer A: 100% static system prompt (zero dynamic memory, skills, workspace, or summary).
	staticSystem, fullSysHash, sysHash16 := BuildStaticSystemPrompt(req, pctx)

	// Layer B: thread-monotonic ActiveToolSet (CoreTools + restored loaded_tools, sorted by Name).
	if len(toolOpts.History) == 0 {
		toolOpts.History = priorHistory
	}
	if len(toolOpts.ActivatedSkills) == 0 {
		toolOpts.ActivatedSkills = pctx.Skills
	}
	if toolOpts.AgentPolicy == nil {
		toolOpts.AgentPolicy = req.AgentPolicy
	}
	toolSet := NewActiveToolSet(toolDefs, toolOpts)
	activeGWTools := toolSet.GatewayToolDefs()

	// Build immutable per-turn TurnContextEnvelope for the current turn (Turn 0 freezes
	// workspace/memory/deferred catalog; subsequent turns emit only OnceBlocks deltas).
	turnEnv, envStats := BuildTurnContextEnvelope(req, pctx, priorHistory, toolSet)
	currentUserContent := ComposeUserMessageWithEnvelope(&turnEnv, req.UserMessage.ContentMD)

	existingSummary := strings.TrimSpace(pctx.SummaryText)
	if existingSummary == "" {
		existingSummary = strings.TrimSpace(req.Conversation.SummaryText)
	}

	baseTokens := EstimateTokens(staticSystem) + EstimateTokens(currentUserContent) + 1024
	historyBudget := budgetTokens - baseTokens
	if historyBudget < 1024 {
		historyBudget = 1024
	}

	var outcome CompactionOutcome
	if ShouldAutoCompact(req.Conversation.Policy, req.AgentPolicy) {
		outcome = CompactHistoryMessages(priorHistory, existingSummary, historyBudget, DefaultKeepRecentMessages, false)
	} else {
		trimmed := priorHistory
		if len(trimmed) > r.cfg.MaxHistoryMessages {
			trimmed = trimmed[len(trimmed)-r.cfg.MaxHistoryMessages:]
		}
		toks := EstimateTokens(existingSummary)
		for _, m := range trimmed {
			toks += EstimateTokens(m.ContentMD) + 6
		}
		outcome = CompactionOutcome{
			Compacted:             false,
			KeptMessages:          trimmed,
			SummaryText:           existingSummary,
			EstimatedTokensBefore: toks,
			EstimatedTokensAfter:  toks,
		}
	}

	// Assemble strict 4-layer message sequence:
	//   Layer A: [system]
	//   Layer C: optional [user(<context_summary>), assistant(Understood...)] + verbatim replayed history
	//   Layer D: [user(current turn with TurnContextEnvelope)]
	msgs := make([]gateway.ChatMessage, 0, len(outcome.KeptMessages)+4)
	msgs = append(msgs, gateway.ChatMessage{
		Role:    "system",
		Content: staticSystem,
	})

	summaryInjected := false
	if outcome.SummaryText != "" && (outcome.Compacted || len(priorHistory) > len(outcome.KeptMessages) || len(priorHistory) >= DefaultKeepRecentMessages) {
		summaryInjected = true
		msgs = append(msgs, buildCompactionSummaryMessagePair(outcome.SummaryText)...)
	}

	kept := outcome.KeptMessages
	if len(kept) > r.cfg.MaxHistoryMessages {
		kept = kept[len(kept)-r.cfg.MaxHistoryMessages:]
	}
	for i, m := range kept {
		switch m.SenderType {
		case SenderUser, SenderContact:
			histEnv := ResolveHistoricalUserEnvelope(kept, i)
			replayed := ComposeUserMessageWithEnvelope(histEnv, m.ContentMD)
			if strings.TrimSpace(replayed) == "" {
				continue
			}
			msgs = append(msgs, gateway.ChatMessage{
				Role:    "user",
				Content: replayed,
			})
		case SenderAgent:
			content := strings.TrimSpace(m.ContentMD)
			if content == "" {
				continue
			}
			msg := gateway.ChatMessage{
				Role:    "assistant",
				Content: content,
			}
			if reasoning := extractPersistedThinkingFromContentJSON(m.ContentJSON); reasoning != "" {
				msg.ReasoningContent = reasoning
			}
			msgs = append(msgs, msg)
		}
	}

	// Layer D: current user message with immutable TurnContextEnvelope.
	msgs = append(msgs, gateway.ChatMessage{
		Role:    "user",
		Content: currentUserContent,
	})

	cachePlan := ComputeCacheBreakpoints(msgs, len(activeGWTools))

	estTokens := EstimateMessagesTokens(msgs)
	mcpUsed := collectMCPServersFromTools(toolDefs, pctx.MCPServersUsed)
	manifest := ContextManifest{
		Engine:              defaultIfEmpty(strings.TrimSpace(req.Run.Engine), "gateway"),
		ModelAlias:          defaultIfEmpty(strings.TrimSpace(req.ModelAlias), "default"),
		ApprovalMode:        approvalMode,
		SkillsCatalogCount:  len(pctx.Skills),
		SkillsActivated:     envStats.SkillsActivated,
		MCPServersUsed:      mcpUsed,
		ToolsCount:          len(activeGWTools),
		MemoryInjected:      envStats.MemoryInjected,
		SummaryInjected:     summaryInjected,
		ProjectPackInjected: envStats.ProjectPackInjected,
		Compacted:           outcome.Compacted,
		CompactedMessages:   outcome.CompactedMessages,
		EstimatedTokens:     estTokens,
		BudgetTokens:        budgetTokens,
	}
	if req.AgentPolicy != nil {
		manifest.AgentProfileID = req.AgentPolicy.ProfileID
		manifest.AgentProfileSlug = req.AgentPolicy.ProfileSlug
		manifest.AgentProfileName = req.AgentPolicy.ProfileName
	} else if req.AgentProfileID != "" {
		manifest.AgentProfileID = req.AgentProfileID
	}

	compactedSummary := ""
	var compactionEpoch uint32
	if outcome.Compacted {
		compactedSummary = outcome.SummaryText
		compactionEpoch = 1
	}
	return PromptBuildResult{
		StaticSystemPrompt: staticSystem,
		SystemPromptHash:   fullSysHash,
		SystemPromptHash16: sysHash16,
		Messages:           msgs,
		ToolSet:            toolSet,
		TurnEnvelope:       turnEnv,
		CachePlan:          cachePlan,
		Manifest:           manifest,
		CompactedSummary:   compactedSummary,
		CompactionEpoch:    compactionEpoch,
	}
}

func extractPersistedThinkingFromContentJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var obj struct {
		Thinking string `json:"thinking"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return ""
	}
	return obj.Thinking
}

func resolveApprovalMode(policy *AgentPolicy) string {
	if policy == nil {
		return ApprovalModeAuto
	}
	switch strings.ToLower(strings.TrimSpace(policy.ApprovalPolicy)) {
	case ApprovalModeConfirmWrite:
		return ApprovalModeConfirmWrite
	case ApprovalModeConfirmAll:
		return ApprovalModeConfirmAll
	default:
		return ApprovalModeAuto
	}
}

func isSideEffectTool(toolName string) bool {
	lower := strings.ToLower(strings.TrimSpace(toolName))
	if lower == "workflow_trigger" {
		return true
	}
	if strings.HasPrefix(lower, "mcp__") {
		// Treat read/list/search/get/query MCP tools as read-only; others as side-effecting.
		parts := strings.SplitN(lower, "__", 3)
		raw := lower
		if len(parts) == 3 {
			raw = parts[2]
		}
		for _, ro := range []string{"get", "list", "read", "search", "query", "find", "lookup", "describe", "inspect", "fetch"} {
			if strings.HasPrefix(raw, ro) || strings.Contains(raw, "_"+ro) {
				return false
			}
		}
		return true
	}
	return false
}

// isParallelReadOnlyTool reports whether toolName is safe to execute concurrently with
// other read-only tools within the same LLM turn (no side effects, no state mutation).
func isParallelReadOnlyTool(toolName string) bool {
	lower := strings.ToLower(strings.TrimSpace(toolName))
	if lower == "" || lower == "approval_request" || isSideEffectTool(lower) {
		return false
	}
	mutatingTokens := []string{
		"create", "update", "delete", "remove", "upsert", "write", "edit",
		"patch", "put", "post", "send", "publish", "commit", "propose",
		"move", "rename", "exec", "run", "trigger", "abort", "cancel",
		"approve", "reject", "revoke", "upload", "import", "apply",
		"stage", "undo", "rollback", "mkdir", "sync", "drop",
	}
	for _, seg := range strings.FieldsFunc(lower, func(r rune) bool {
		return r == '_' || r == '-' || r == '.' || r == ':' || r == '/'
	}) {
		for _, tok := range mutatingTokens {
			if seg == tok {
				return false
			}
		}
	}
	return true
}

func requiresHITLApproval(approvalMode, toolName string) bool {
	switch approvalMode {
	case ApprovalModeConfirmAll:
		// Never recursively gate approval_request itself.
		return toolName != "approval_request"
	case ApprovalModeConfirmWrite:
		return isSideEffectTool(toolName)
	default:
		return false
	}
}

func filterToolsForRun(defs []ToolDef, mode string, policy *AgentPolicy) []ToolDef {
	if len(defs) == 0 {
		return nil
	}
	isReadOnlyMode := mode == RunModePlan || mode == RunModeDeepPlan

	var allowSet map[string]struct{}
	var mcpAllowSet map[string]struct{}
	var denySet map[string]struct{}
	if policy != nil {
		if len(policy.AllowedTools) > 0 {
			allowSet = make(map[string]struct{}, len(policy.AllowedTools))
			for _, t := range policy.AllowedTools {
				if norm := strings.ToLower(strings.TrimSpace(t)); norm != "" {
					allowSet[norm] = struct{}{}
				}
			}
		}
		if len(policy.MCPServerSlugs) > 0 {
			mcpAllowSet = make(map[string]struct{}, len(policy.MCPServerSlugs))
			for _, s := range policy.MCPServerSlugs {
				if norm := strings.ToLower(strings.TrimSpace(s)); norm != "" {
					mcpAllowSet[norm] = struct{}{}
				}
			}
		}
		if len(policy.DeniedTools) > 0 {
			denySet = make(map[string]struct{}, len(policy.DeniedTools))
			for _, t := range policy.DeniedTools {
				if norm := strings.ToLower(strings.TrimSpace(t)); norm != "" {
					denySet[norm] = struct{}{}
				}
			}
		}
	}

	out := make([]ToolDef, 0, len(defs))
	for _, d := range defs {
		name := strings.ToLower(strings.TrimSpace(d.Name))
		if name == "" {
			continue
		}
		if isReadOnlyMode && isSideEffectTool(name) {
			continue
		}
		if _, denied := denySet[name]; denied {
			continue
		}
		if len(allowSet) > 0 {
			_, ok := allowSet[name]
			if !ok && strings.HasPrefix(name, "mcp__") {
				parts := strings.SplitN(name, "__", 3)
				if len(parts) == 3 {
					_, serverAllowed := mcpAllowSet[parts[1]]
					_, wildcardAllowed := allowSet["mcp__"+parts[1]+"__*"]
					_, allMCP := allowSet["mcp__*"]
					ok = serverAllowed || wildcardAllowed || allMCP
				}
			}
			if !ok {
				continue
			}
		}
		out = append(out, d)
	}
	return out
}

func collectMCPServersFromTools(defs []ToolDef, extra []string) []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(slug string) {
		slug = strings.TrimSpace(slug)
		if slug == "" {
			return
		}
		if _, ok := seen[slug]; ok {
			return
		}
		seen[slug] = struct{}{}
		out = append(out, slug)
	}
	for _, s := range extra {
		add(s)
	}
	for _, d := range defs {
		if strings.HasPrefix(d.Name, "mcp__") {
			parts := strings.SplitN(d.Name, "__", 3)
			if len(parts) == 3 {
				add(parts[1])
			}
		}
	}
	return out
}

func toGatewayToolDefs(defs []ToolDef) []gateway.ChatToolDef {
	if len(defs) == 0 {
		return nil
	}
	out := make([]gateway.ChatToolDef, 0, len(defs))
	for _, d := range defs {
		name := strings.TrimSpace(d.Name)
		if name == "" {
			continue
		}
		var params json.RawMessage
		if len(d.Parameters) > 0 {
			params = json.RawMessage(canonicalJSONSchemaString(d.Parameters))
		}
		out = append(out, gateway.ChatToolDef{
			Name:        name,
			Description: d.Description,
			Parameters:  params,
		})
	}
	return out
}

func normalizeJSONArgs(raw string) json.RawMessage {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return json.RawMessage(`{}`)
	}
	if json.Valid([]byte(trimmed)) {
		return json.RawMessage(trimmed)
	}
	b, _ := json.Marshal(map[string]string{"raw": trimmed})
	return b
}
