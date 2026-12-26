package agent

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/fdbase/fdbase/server/internal/core/gateway"
	"github.com/fdbase/fdbase/server/internal/platform/textutil"
)

const (
	// DefaultContextBudgetTokens mirrors DefaultConversationPolicyJSON.
	DefaultContextBudgetTokens = 24000
	// MinContextBudgetTokens prevents degenerate budgets that drop all recent context.
	MinContextBudgetTokens = 2000
	// MaxContextBudgetTokens bounds runaway budget overrides.
	MaxContextBudgetTokens = 200000
	// DefaultKeepRecentMessages is the minimum tail window preserved verbatim during compaction.
	DefaultKeepRecentMessages = 6
	// MaxCompactedSummaryRunes caps the rolling summary_text persisted to PostgreSQL.
	MaxCompactedSummaryRunes = 8000
)

// CompactionOutcome describes the result of evaluating and optionally compacting
// conversation history against the active token budget.
type CompactionOutcome struct {
	Compacted             bool
	CompactedMessages     int
	KeptMessages          []Message
	SummaryText           string
	EstimatedTokensBefore int
	EstimatedTokensAfter  int
}

// EstimateTokens computes a fast, deterministic token estimate supporting both
// CJK scripts and ASCII/Latin text, delegating to internal/platform/textutil.EstimateTokens.
func EstimateTokens(text string) int {
	return textutil.EstimateTokens(text)
}

// ResolveContextBudgetTokens resolves the active token budget in precedence order:
// AgentPolicy.ContextBudgetTokens > Conversation.Policy.context_budget_tokens > DefaultContextBudgetTokens.
func ResolveContextBudgetTokens(convPolicy json.RawMessage, agentPolicy *AgentPolicy) int {
	budget := DefaultContextBudgetTokens
	if len(convPolicy) > 0 {
		var parsed struct {
			ContextBudgetTokens int `json:"context_budget_tokens"`
		}
		if json.Unmarshal(convPolicy, &parsed) == nil && parsed.ContextBudgetTokens > 0 {
			budget = parsed.ContextBudgetTokens
		}
	}
	if agentPolicy != nil && agentPolicy.ContextBudgetTokens > 0 {
		budget = agentPolicy.ContextBudgetTokens
	}
	if budget < MinContextBudgetTokens {
		budget = MinContextBudgetTokens
	}
	if budget > MaxContextBudgetTokens {
		budget = MaxContextBudgetTokens
	}
	return budget
}

// ShouldAutoCompact returns whether automatic history compaction is enabled for the run.
func ShouldAutoCompact(convPolicy json.RawMessage, agentPolicy *AgentPolicy) bool {
	if agentPolicy != nil && agentPolicy.AutoCompact != nil {
		return *agentPolicy.AutoCompact
	}
	if len(convPolicy) > 0 {
		var parsed struct {
			AutoCompact *bool `json:"auto_compact"`
		}
		if json.Unmarshal(convPolicy, &parsed) == nil && parsed.AutoCompact != nil {
			return *parsed.AutoCompact
		}
	}
	return true
}

// CompactHistoryMessages delegates historical conversation compaction to the 4-section anchored
// compaction & deterministic Gap Audit pipeline in compaction_anchored.go (replacing the legacy
// 180-character lossy line truncation). Respects `FDBASE_AGENT_ANCHORED_COMPACTION=0` rollback.
func CompactHistoryMessages(
	history []Message,
	existingSummary string,
	historyBudgetTokens int,
	keepRecent int,
	force bool,
) CompactionOutcome {
	if keepRecent <= 0 {
		keepRecent = DefaultKeepRecentMessages
	}
	if historyBudgetTokens < 512 {
		historyBudgetTokens = 512
	}

	// Filter to non-empty user/contact/agent turns.
	filtered := make([]Message, 0, len(history))
	totalBefore := 0
	for _, m := range history {
		content := strings.TrimSpace(m.ContentMD)
		if content == "" {
			continue
		}
		switch m.SenderType {
		case SenderUser, SenderContact, SenderAgent:
			filtered = append(filtered, m)
			totalBefore += EstimateTokens(content) + 6
		}
	}

	summary := strings.TrimSpace(existingSummary)
	if len(filtered) == 0 {
		return CompactionOutcome{
			Compacted:             false,
			KeptMessages:          nil,
			SummaryText:           summary,
			EstimatedTokensBefore: EstimateTokens(summary),
			EstimatedTokensAfter:  EstimateTokens(summary),
		}
	}

	beforeWithSummary := totalBefore + EstimateTokens(summary)
	if !force && totalBefore <= historyBudgetTokens {
		return CompactionOutcome{
			Compacted:             false,
			KeptMessages:          filtered,
			SummaryText:           summary,
			EstimatedTokensBefore: beforeWithSummary,
			EstimatedTokensAfter:  beforeWithSummary,
		}
	}

	// Select tail messages to keep verbatim while respecting keepRecent floor and budget.
	keepCount := keepRecent
	if keepCount >= len(filtered) {
		if !force || len(filtered) <= 2 {
			return CompactionOutcome{
				Compacted:             false,
				KeptMessages:          filtered,
				SummaryText:           summary,
				EstimatedTokensBefore: beforeWithSummary,
				EstimatedTokensAfter:  beforeWithSummary,
			}
		}
		keepCount = len(filtered) / 2
		if keepCount < 2 {
			keepCount = 2
		}
	}

	tailBudget := (historyBudgetTokens * 7) / 10
	if tailBudget < 400 {
		tailBudget = 400
	}
	splitIdx := len(filtered) - keepCount
	if !force {
		acc := 0
		dynamicSplit := len(filtered)
		for i := len(filtered) - 1; i >= 0; i-- {
			cost := EstimateTokens(filtered[i].ContentMD) + 6
			if acc+cost > tailBudget && (len(filtered)-dynamicSplit) >= 2 {
				break
			}
			acc += cost
			dynamicSplit = i
		}
		if dynamicSplit > splitIdx {
			splitIdx = dynamicSplit
		}
	}
	if splitIdx <= 0 {
		return CompactionOutcome{
			Compacted:             false,
			KeptMessages:          filtered,
			SummaryText:           summary,
			EstimatedTokensBefore: beforeWithSummary,
			EstimatedTokensAfter:  beforeWithSummary,
		}
	}

	older := filtered[:splitIdx]
	kept := filtered[splitIdx:]

	// Rollback switch: FDBASE_AGENT_ANCHORED_COMPACTION=0 performs read-only tail truncation only.
	if IsAnchoredCompactionDisabled() {
		afterTokens := EstimateTokens(summary)
		for _, m := range kept {
			afterTokens += EstimateTokens(m.ContentMD) + 6
		}
		return CompactionOutcome{
			Compacted:             true,
			CompactedMessages:     len(older),
			KeptMessages:          kept,
			SummaryText:           summary,
			EstimatedTokensBefore: beforeWithSummary,
			EstimatedTokensAfter:  afterTokens,
		}
	}

	mergedSummary := BuildCompactSummary(summary, older)
	afterTokens := EstimateTokens(mergedSummary)
	for _, m := range kept {
		afterTokens += EstimateTokens(m.ContentMD) + 6
	}

	return CompactionOutcome{
		Compacted:             true,
		CompactedMessages:     len(older),
		KeptMessages:          kept,
		SummaryText:           mergedSummary,
		EstimatedTokensBefore: beforeWithSummary,
		EstimatedTokensAfter:  afterTokens,
	}
}

// BuildCompactSummary delegates to the 4-section anchored summary builder + deterministic
// Gap Audit backstop in compaction_anchored.go & compaction_gaps.go.
func BuildCompactSummary(existingSummary string, older []Message) string {
	chatMsgs := make([]gateway.ChatMessage, 0, len(older))
	for _, m := range older {
		body := strings.TrimSpace(m.ContentMD)
		if body == "" {
			continue
		}
		role := "user"
		if m.SenderType == SenderAgent {
			role = "assistant"
		}
		chatMsgs = append(chatMsgs, gateway.ChatMessage{
			Role:    role,
			Content: body,
		})
	}
	draft := BuildDeterministicAnchoredSummary(existingSummary, chatMsgs)
	audited, _ := AuditAndBackfillGaps(draft, chatMsgs)
	return audited
}

// BuildCompactPersonaSkillsHeader formats a concise Persona + Skills preamble suitable for
// external CLI runners (PiRPCRunner / ACPRunner) without exceeding CLI arg/prompt limits.
func BuildCompactPersonaSkillsHeader(policy *AgentPolicy, activatedSkills []SkillPrompt) string {
	var sb strings.Builder
	if policy != nil {
		if name := strings.TrimSpace(policy.ProfileName); name != "" {
			fmt.Fprintf(&sb, "You are %s", name)
			if slug := strings.TrimSpace(policy.ProfileSlug); slug != "" {
				fmt.Fprintf(&sb, " (@%s)", slug)
			}
			sb.WriteString(".\n")
		}
		if persona := strings.TrimSpace(policy.PersonaMD); persona != "" {
			sb.WriteString("\n## Role Persona\n")
			sb.WriteString(truncateRunes(persona, 1500))
			sb.WriteString("\n")
		}
	}
	for _, sk := range activatedSkills {
		if !sk.Activated || strings.TrimSpace(sk.PromptMD) == "" {
			continue
		}
		fmt.Fprintf(&sb, "\n## Active Skill: %s (%s)\n%s\n", sk.Name, sk.Slug, truncateRunes(strings.TrimSpace(sk.PromptMD), 1200))
	}
	return truncateRunes(strings.TrimSpace(sb.String()), 4000)
}
