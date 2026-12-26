package gateway

import (
	"context"
	"io"
	"strings"

	"github.com/fdbase/fdbase/server/internal/platform/llmproviders"
)

// Re-exported 8-tier ReasoningEffort constants and pure-protocol helpers from L2 platform/llmproviders.
const (
	ReasoningEffortNone     = llmproviders.ReasoningEffortNone
	ReasoningEffortMinimal  = llmproviders.ReasoningEffortMinimal
	ReasoningEffortLow      = llmproviders.ReasoningEffortLow
	ReasoningEffortMedium   = llmproviders.ReasoningEffortMedium
	ReasoningEffortHigh     = llmproviders.ReasoningEffortHigh
	ReasoningEffortXHigh    = llmproviders.ReasoningEffortXHigh
	ReasoningEffortMax      = llmproviders.ReasoningEffortMax
	ReasoningEffortAdaptive = llmproviders.ReasoningEffortAdaptive
)

type (
	ChatMessage   = llmproviders.ChatMessage
	ChatToolDef   = llmproviders.ChatToolDef
	ChatDelta     = llmproviders.ChatDelta
	ChatUsage     = llmproviders.ChatUsage
	ChatResponse  = llmproviders.ChatResponse
	EmbedRequest  = llmproviders.EmbedRequest
	EmbedResponse = llmproviders.EmbedResponse
)

var (
	NormalizeReasoningEffort               = llmproviders.NormalizeReasoningEffort
	MapReasoningEffortForProtocol          = llmproviders.MapReasoningEffortForProtocol
	DedupeToolCallIDs                      = llmproviders.DedupeToolCallIDs
	applyReasoningEffortToOpenAIPayload    = llmproviders.ApplyReasoningEffortToOpenAIPayload
	applyReasoningEffortToAnthropicPayload = llmproviders.ApplyReasoningEffortToAnthropicPayload
	looksLikeSSEBody                       = llmproviders.LooksLikeSSEBody
	newSSEKeepaliveSniffReader             = llmproviders.NewSSEKeepaliveSniffReader
	estimateChatRequestBytes               = llmproviders.EstimateChatRequestBytes
	supportsDimensionsParam                = llmproviders.SupportsDimensionsParam
	formatUpstreamHTTPError                = llmproviders.FormatUpstreamHTTPError
)

// FoldSSEToChatResponse folds an upstream SSE stream (OpenAI or Anthropic) into a complete ChatResponse.
func FoldSSEToChatResponse(ctx context.Context, protocol string, r io.Reader, onDelta func(ChatDelta)) (ChatResponse, UsageMetrics, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.EqualFold(strings.TrimSpace(protocol), ProtocolAnthropic) {
		return parseAnthropicStreamResponse(ctx, r, onDelta)
	}
	return parseOpenAIStreamResponse(ctx, r, onDelta)
}
