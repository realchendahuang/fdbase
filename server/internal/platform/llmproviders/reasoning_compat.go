package llmproviders

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// ChatMessage represents a single turn in a multi-turn LLM conversation.
type ChatMessage struct {
	Role             string         `json:"role"` // system | user | assistant | tool
	Content          string         `json:"content,omitempty"`
	ReasoningContent string         `json:"reasoning_content,omitempty"`
	Name             string         `json:"name,omitempty"`
	ToolCallID       string         `json:"tool_call_id,omitempty"`
	ToolCalls        []ChatToolCall `json:"tool_calls,omitempty"`
}

// ChatToolDef describes a callable tool exposed to the LLM.
type ChatToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// ChatDelta carries incremental streamed tokens from an upstream LLM.
type ChatDelta struct {
	ThinkingDelta  string
	TextDelta      string
	ToolInputDelta string
	IsKeepalive    bool
}

// ChatUsage summarizes token accounting and estimated cost for an LLM call.
type ChatUsage struct {
	PromptTokens       int    `json:"prompt_tokens"`
	CompletionTokens   int    `json:"completion_tokens"`
	CachedTokens       int    `json:"cached_tokens,omitempty"`
	TotalTokens        int    `json:"total_tokens"`
	EstimatedCostCents int64  `json:"estimated_cost_cents,omitempty"`
	Model              string `json:"model,omitempty"`
	ProviderSlug       string `json:"provider_slug,omitempty"`
}

// ChatResponse is the assembled terminal output of a chat completion call.
type ChatResponse struct {
	Content          string
	ReasoningContent string
	ToolCalls        []ChatToolCall
	FinishReason     string
	Usage            ChatUsage
}

// EmbedRequest configures a batch text embedding call through the Model Gateway.
type EmbedRequest struct {
	OrgID      string
	SpaceID    string
	UserID     string
	ModelAlias string
	Texts      []string
	Dimensions int
}

// EmbedResponse returns normalized float32 embedding vectors ordered identically to EmbedRequest.Texts.
type EmbedResponse struct {
	Embeddings [][]float32
	Model      string
	Dim        int
	Usage      ChatUsage
}

// EstimateChatRequestBytes sums message and tool-call payload sizes for rate-limit estimation.
func EstimateChatRequestBytes(msgs []ChatMessage) int {
	total := 0
	for _, m := range msgs {
		total += len(m.Content) + len(m.ReasoningContent)
		for _, tc := range m.ToolCalls {
			total += len(tc.Function.Name) + len(tc.Function.Arguments)
		}
	}
	return total
}

// SupportsDimensionsParam reports whether model accepts OpenAI's dimensions parameter.
func SupportsDimensionsParam(model string) bool {
	lm := strings.ToLower(strings.TrimSpace(model))
	return strings.Contains(lm, "text-embedding-3") || strings.Contains(lm, "text-embedding-v3") || strings.Contains(lm, "text-embedding-v4")
}

// FormatUpstreamHTTPError builds a concise error from an upstream HTTP error status and body.
func FormatUpstreamHTTPError(status int, body []byte) error {
	trimmed := strings.TrimSpace(string(body))
	var envelope struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &envelope) == nil && strings.TrimSpace(envelope.Error.Message) != "" {
		return fmt.Errorf("gateway: upstream HTTP %d: %s", status, strings.TrimSpace(envelope.Error.Message))
	}
	if len(trimmed) > 300 {
		trimmed = trimmed[:300] + "..."
	}
	if trimmed == "" {
		return fmt.Errorf("gateway: upstream HTTP %d", status)
	}
	return fmt.Errorf("gateway: upstream HTTP %d: %s", status, trimmed)
}

// Canonical 8-tier ReasoningEffort levels supported across OpenAI, Anthropic, and Gemini.
const (
	ReasoningEffortNone     = "none"
	ReasoningEffortMinimal  = "minimal"
	ReasoningEffortLow      = "low"
	ReasoningEffortMedium   = "medium"
	ReasoningEffortHigh     = "high"
	ReasoningEffortXHigh    = "xhigh"
	ReasoningEffortMax      = "max"
	ReasoningEffortAdaptive = "adaptive"
)

// NormalizeReasoningEffort canonicalizes a user or policy reasoning effort string.
// When disableThinking is true, it always resolves to ReasoningEffortNone.
func NormalizeReasoningEffort(effort string, disableThinking bool) string {
	if disableThinking {
		return ReasoningEffortNone
	}
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "":
		return ""
	case "none", "off", "disabled", "0":
		return ReasoningEffortNone
	case "minimal":
		return ReasoningEffortMinimal
	case "low":
		return ReasoningEffortLow
	case "medium", "med", "default":
		return ReasoningEffortMedium
	case "high":
		return ReasoningEffortHigh
	case "xhigh", "extra_high", "extra-high":
		return ReasoningEffortXHigh
	case "max", "maximum":
		return ReasoningEffortMax
	case "adaptive", "auto":
		return ReasoningEffortAdaptive
	default:
		return ""
	}
}

func isInternalAuxSource(source string) bool {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "title", "title_gen", "compaction", "context_compaction", "summary", "gap", "gap_fill":
		return true
	default:
		return false
	}
}

func isOpenAIXHighModel(model string) bool {
	lm := strings.ToLower(strings.TrimSpace(model))
	return strings.Contains(lm, "gpt-5") || strings.Contains(lm, "o3-pro") || strings.Contains(lm, "o4")
}

func isAnthropicAdaptiveModel(model string) bool {
	lm := strings.ToLower(strings.TrimSpace(model))
	return strings.Contains(lm, "4-6") || strings.Contains(lm, "4.6") ||
		strings.Contains(lm, "4-7") || strings.Contains(lm, "4.7") || strings.Contains(lm, "claude-5")
}

func isGemini3PlusModel(model string) bool {
	lm := strings.ToLower(strings.TrimSpace(model))
	return strings.Contains(lm, "gemini-3") || strings.Contains(lm, "gemini-4")
}

// MapReasoningEffortForProtocol returns the provider-specific request payload fields for the
// given protocol ("openai" | "anthropic" | "gemini"), model, 8-tier effort, and maxTokens.
func MapReasoningEffortForProtocol(protocol, model, effort string, disableThinking bool, maxTokens int) map[string]any {
	norm := NormalizeReasoningEffort(effort, disableThinking)
	if norm == "" {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case ProtocolAnthropic:
		if norm == ReasoningEffortNone {
			return nil
		}
		if isAnthropicAdaptiveModel(model) {
			eff := "medium"
			switch norm {
			case ReasoningEffortMinimal, ReasoningEffortLow:
				eff = "low"
			case ReasoningEffortMedium:
				eff = "medium"
			case ReasoningEffortHigh:
				eff = "high"
			case ReasoningEffortXHigh, ReasoningEffortMax, ReasoningEffortAdaptive:
				eff = "max"
			}
			return map[string]any{
				"thinking":      map[string]any{"type": "adaptive"},
				"output_config": map[string]any{"effort": eff},
			}
		}
		budget := 8192
		switch norm {
		case ReasoningEffortMinimal, ReasoningEffortLow:
			budget = 2048
		case ReasoningEffortMedium:
			budget = 8192
		case ReasoningEffortHigh:
			budget = 16384
		case ReasoningEffortXHigh, ReasoningEffortMax, ReasoningEffortAdaptive:
			if maxTokens > 4096 {
				budget = min(31999, maxTokens-4096)
			} else {
				budget = 31999
			}
		}
		return map[string]any{"thinking": map[string]any{"type": "enabled", "budget_tokens": budget}}

	case ProtocolGemini, ProtocolVertex:
		if norm == ReasoningEffortNone {
			return map[string]any{"thinkingConfig": map[string]any{"thinkingBudget": 0}}
		}
		if isGemini3PlusModel(model) {
			level := "MEDIUM"
			switch norm {
			case ReasoningEffortMinimal, ReasoningEffortLow:
				level = "LOW"
			case ReasoningEffortMedium:
				level = "MEDIUM"
			case ReasoningEffortHigh, ReasoningEffortXHigh, ReasoningEffortMax, ReasoningEffortAdaptive:
				level = "HIGH"
			}
			return map[string]any{"thinkingConfig": map[string]any{"thinkingLevel": level}}
		}
		budget := 8192
		switch norm {
		case ReasoningEffortMinimal, ReasoningEffortLow:
			budget = 2048
		case ReasoningEffortMedium:
			budget = 8192
		case ReasoningEffortHigh:
			budget = 16384
		case ReasoningEffortXHigh, ReasoningEffortMax, ReasoningEffortAdaptive:
			budget = 24576
		}
		return map[string]any{"thinkingConfig": map[string]any{"thinkingBudget": budget}}

	default:
		if norm == ReasoningEffortNone {
			return nil
		}
		switch norm {
		case ReasoningEffortMinimal, ReasoningEffortLow:
			return map[string]any{"reasoning_effort": "low"}
		case ReasoningEffortMedium:
			return map[string]any{"reasoning_effort": "medium"}
		case ReasoningEffortHigh:
			return map[string]any{"reasoning_effort": "high"}
		case ReasoningEffortXHigh, ReasoningEffortMax, ReasoningEffortAdaptive:
			if isOpenAIXHighModel(model) {
				return map[string]any{"reasoning_effort": "xhigh"}
			}
			return map[string]any{"reasoning_effort": "high"}
		default:
			return nil
		}
	}
}

// ApplyReasoningEffortToOpenAIPayload applies 8-tier ReasoningEffort to an OpenAI-compatible payload,
// forcing none for internal auxiliary sources.
func ApplyReasoningEffortToOpenAIPayload(payload map[string]any, model, effort string, disableThinking bool, source string) {
	norm := NormalizeReasoningEffort(effort, disableThinking || isInternalAuxSource(source))
	if norm == "" {
		return
	}
	if norm == ReasoningEffortNone {
		delete(payload, "reasoning_effort")
		delete(payload, "thinking")
		return
	}
	for k, v := range MapReasoningEffortForProtocol(ProtocolOpenAI, model, norm, false, 0) {
		payload[k] = v
	}
}

// ApplyReasoningEffortToAnthropicPayload applies 8-tier ReasoningEffort to an Anthropic payload,
// forcing none for internal auxiliary sources and raising max_tokens above budget_tokens if needed.
func ApplyReasoningEffortToAnthropicPayload(payload map[string]any, model, effort string, disableThinking bool, maxTokens int, source string) {
	norm := NormalizeReasoningEffort(effort, disableThinking || isInternalAuxSource(source))
	if norm == "" {
		return
	}
	if norm == ReasoningEffortNone {
		delete(payload, "thinking")
		delete(payload, "output_config")
		return
	}
	mapped := MapReasoningEffortForProtocol(ProtocolAnthropic, model, norm, false, maxTokens)
	for k, v := range mapped {
		payload[k] = v
	}
	if thinking, ok := mapped["thinking"].(map[string]any); ok {
		if budget, ok := thinking["budget_tokens"].(int); ok && budget > 0 {
			if curMax, _ := payload["max_tokens"].(int); curMax <= budget {
				payload["max_tokens"] = budget + 4096
			}
		}
	}
}

// DedupeToolCallIDs sanitizes multi-turn messages so tool call IDs are globally unique across turns
// and paired 1:1 with subsequent `role: "tool"` messages.
func DedupeToolCallIDs(messages []ChatMessage) []ChatMessage {
	if len(messages) == 0 {
		return messages
	}
	out := make([]ChatMessage, len(messages))
	copy(out, messages)

	usedIDs := make(map[string]struct{}, len(messages))
	dupCounter := make(map[string]int, len(messages))
	var activeRemap map[string][]string

	for i := range out {
		msg := &out[i]
		switch msg.Role {
		case "assistant":
			if len(msg.ToolCalls) == 0 {
				activeRemap = nil
				continue
			}
			activeRemap = make(map[string][]string)
			seenInTurnSig := make(map[string]struct{}, len(msg.ToolCalls))
			deduped := make([]ChatToolCall, 0, len(msg.ToolCalls))
			for _, tc := range msg.ToolCalls {
				origID := strings.TrimSpace(tc.ID)
				if origID == "" {
					origID = fmt.Sprintf("call_%d", i+1)
				}
				sig := origID + "\x00" + tc.Function.Name + "\x00" + strings.TrimSpace(tc.Function.Arguments)
				if _, dupSig := seenInTurnSig[sig]; dupSig {
					continue
				}
				seenInTurnSig[sig] = struct{}{}
				finalID := origID
				if _, exists := usedIDs[finalID]; exists {
					for {
						dupCounter[origID]++
						candidate := fmt.Sprintf("%s_dup_%d", origID, dupCounter[origID])
						if _, taken := usedIDs[candidate]; !taken {
							finalID = candidate
							break
						}
					}
				}
				usedIDs[finalID] = struct{}{}
				if finalID != origID {
					activeRemap[origID] = append(activeRemap[origID], finalID)
				}
				tcCopy := tc
				tcCopy.ID = finalID
				deduped = append(deduped, tcCopy)
			}
			msg.ToolCalls = deduped
		case "tool":
			if len(activeRemap) == 0 {
				continue
			}
			origID := strings.TrimSpace(msg.ToolCallID)
			if queue, ok := activeRemap[origID]; ok && len(queue) > 0 {
				msg.ToolCallID = queue[0]
				if len(queue) == 1 {
					delete(activeRemap, origID)
				} else {
					activeRemap[origID] = queue[1:]
				}
			}
		default:
			activeRemap = nil
		}
	}
	return out
}

// LooksLikeSSEBody sniffs the leading bytes of a response body to detect forced-SSE proxies.
func LooksLikeSSEBody(raw []byte) bool {
	trimmed := bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	trimmed = bytes.TrimLeft(trimmed, " \t\r\n")
	return bytes.HasPrefix(trimmed, []byte("data:")) ||
		bytes.HasPrefix(trimmed, []byte("event:")) ||
		bytes.HasPrefix(trimmed, []byte(":"))
}

// NewSSEKeepaliveSniffReader wraps r to invoke onKeepalive once per SSE comment line (':') without allocating.
func NewSSEKeepaliveSniffReader(r io.Reader, onKeepalive func()) io.Reader {
	if onKeepalive == nil {
		return r
	}
	return &sseKeepaliveSniffReader{r: r, atLineStart: true, onKeepalive: onKeepalive}
}

type sseKeepaliveSniffReader struct {
	r           io.Reader
	atLineStart bool
	onKeepalive func()
}

func (s *sseKeepaliveSniffReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	for i := 0; i < n; i++ {
		b := p[i]
		if s.atLineStart {
			if b == ':' {
				s.onKeepalive()
				s.atLineStart = false
			} else if b != '\r' && b != '\n' {
				s.atLineStart = false
			}
		} else if b == '\n' {
			s.atLineStart = true
		}
	}
	return n, err
}
