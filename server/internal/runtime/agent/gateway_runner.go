package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/fdbase/fdbase/server/internal/core/gateway"
	"github.com/fdbase/fdbase/server/internal/platform/drivers"
	"github.com/fdbase/fdbase/server/internal/platform/memory"
)

const (
	// DefaultGatewayMaxToolTurns caps multi-step tool-calling loops per run to prevent runaway loops.
	DefaultGatewayMaxToolTurns = 12

	// MaxGatewayToolTurns is the hard upper ceiling for long-running tool-calling iterations in a single run.
	MaxGatewayToolTurns = 30

	// DefaultGatewayMaxHistoryMessages bounds prior conversation turns injected into the LLM prompt.
	DefaultGatewayMaxHistoryMessages = 20

	// maxToolResultBytes caps individual tool outputs injected back into LLM context (32 KiB symmetric CAS ceiling).
	maxToolResultBytes = MaxInlineToolOutputBytes

	// DefaultGatewayToolTimeout bounds each individual tool execution so a hung external
	// MCP or storage call cannot stall the entire conversation turn.
	DefaultGatewayToolTimeout = 120 * time.Second
)

var reFDBURI = regexp.MustCompile(`fdb://[^\s\)\]\>"'\x60,]+`)

// GatewayChatClient abstracts *gateway.Client for streaming chat completions.
type GatewayChatClient interface {
	StreamChatCompletion(ctx context.Context, req gateway.ChatRequest, onDelta func(gateway.ChatDelta)) (gateway.ChatResponse, error)
}

// GatewayRunnerConfig configures a native Go GatewayRunner.
type GatewayRunnerConfig struct {
	// Client executes streaming OpenAI-compatible & Anthropic chat completions via the Model Gateway.
	Client GatewayChatClient

	// Tools registers FDBase tools callable during both LLM runs and Zero-Key Local Assistant runs.
	Tools ToolExecutor

	// Context supplies conversation history, Project Context Pack, active Skills, and workspace summary.
	Context ContextProvider

	// Store optionally enables GatewayRunner to persist conversations.summary_text directly
	// even if invoked outside Service.executeRun.
	Store ConversationSummaryStore

	// PiRunner optionally preserves legacy/explicit `pi` CLI execution when engine == "pi_rpc"
	// (or when PiAvailable returns true and caller explicitly opted into pi_rpc).
	PiRunner Runner

	// MaxToolTurns caps multi-step tool call rounds (default: 12, max: 30).
	MaxToolTurns int

	// MaxHistoryMessages caps prior conversation messages included in the prompt (default: 20).
	MaxHistoryMessages int

	// ToolTimeout caps each single tool invocation (default: 120s).
	ToolTimeout time.Duration

	// SessionBaseDir is an optional base path used to populate RunResult.SessionDir.
	SessionBaseDir string

	// WatchdogConfig optionally overrides the default 4-layer InactivityWatchdog timings (used in tests).
	WatchdogConfig *WatchdogConfig

	// GuardsDisabled bypasses anti-degeneration guards when true (equivalent to FDBASE_AGENT_GUARDS_DISABLED=1).
	GuardsDisabled bool

	// BlobStore optionally enables streaming io.Pipe compaction archiving and >32 KiB CAS tool output spill.
	BlobStore drivers.BlobStore

	// Admission optionally gates concurrent LLM compaction summarizer calls via KindCompaction (4 MiB).
	Admission *memory.Admission

	// ThinkingLedger optionally injects a shared bounded 20,000-slot ThinkingBindingLedger (defaults to per-runner).
	ThinkingLedger *ThinkingBindingLedger

	// CompactionLocks optionally injects a shared per-conversation compaction lock manager.
	CompactionLocks *CompactionLockManager
}

// GatewayRunner is FDBase's universal native Go AI Runner:
//   - Streams directly through the org's configured Model Gateway provider (OpenAI-compatible & Anthropic)
//   - Executes multi-step structured FDBase tool calls with live RunEvent emissions
//   - Injects conversation history, Project Context Pack, active Space/Org Skills, and workspace summary
//   - Protects every turn with 0-alloc anti-degeneration guards and 4-layer InactivityWatchdog
//   - Gracefully runs a Grounded Zero-Key Local Assistant with real fdb:// citations when no API key is configured
//   - Requires zero external `pi` binary while keeping optional PiRPCRunner delegation available
type GatewayRunner struct {
	cfg GatewayRunnerConfig
}

// Compile-time check ensuring *GatewayRunner satisfies Runner.
var _ Runner = (*GatewayRunner)(nil)

// NewGatewayRunner constructs a GatewayRunner with safe defaults.
func NewGatewayRunner(cfg GatewayRunnerConfig) *GatewayRunner {
	if cfg.MaxToolTurns <= 0 {
		cfg.MaxToolTurns = DefaultGatewayMaxToolTurns
	} else if cfg.MaxToolTurns > MaxGatewayToolTurns {
		cfg.MaxToolTurns = MaxGatewayToolTurns
	}
	if cfg.MaxHistoryMessages <= 0 {
		cfg.MaxHistoryMessages = DefaultGatewayMaxHistoryMessages
	}
	if cfg.ToolTimeout <= 0 {
		cfg.ToolTimeout = DefaultGatewayToolTimeout
	}
	if cfg.ThinkingLedger == nil {
		cfg.ThinkingLedger = NewThinkingBindingLedger()
	}
	if cfg.CompactionLocks == nil {
		cfg.CompactionLocks = NewCompactionLockManager()
	}
	return &GatewayRunner{cfg: cfg}
}

type gatewayTrackedToolCall struct {
	ToolCallID string          `json:"tool_call_id"`
	ToolName   string          `json:"tool_name"`
	Args       json.RawMessage `json:"args,omitempty"`
	Status     string          `json:"status"`
	IsError    bool            `json:"is_error,omitempty"`
	DurationMs int64           `json:"duration_ms,omitempty"`
	Summary    string          `json:"summary,omitempty"`
}

// Run executes a conversation turn via the 5-stage GatewayRunner pipeline, or via the
// Grounded Zero-Key Local Assistant when no upstream model key is configured.
func (r *GatewayRunner) Run(ctx context.Context, req RunRequest, emit func(RunEvent)) (RunResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return RunResult{}, err
	}
	if emit == nil {
		emit = func(RunEvent) {}
	}

	// Optional explicit delegation to PiRPCRunner when caller specifically requests engine="pi_rpc".
	if strings.EqualFold(strings.TrimSpace(req.Run.Engine), "pi_rpc") && r.cfg.PiRunner != nil {
		return r.cfg.PiRunner.Run(ctx, req, emit)
	}

	return r.runWithRecoveryShell(ctx, req, emit)
}

func (r *GatewayRunner) safeExecuteTool(ctx context.Context, inv ToolInvocation) (res ToolResult, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("tool %s panic: %v", inv.ToolName, rec)
		}
	}()
	if inv.ToolName == SpawnSubagentToolName || inv.ToolName == WaitSubagentToolName {
		if mgr := SubagentManagerFromContext(ctx); mgr != nil {
			return mgr.ExecuteTool(ctx, inv)
		}
	}
	if r.cfg.Tools == nil {
		return ToolResult{IsError: true, Content: fmt.Sprintf("tool %q unavailable", inv.ToolName)}, nil
	}
	return r.cfg.Tools.ExecuteTool(ctx, inv)
}

func (r *GatewayRunner) persistSummaryIfStandalone(ctx context.Context, convID, summaryText string) {
	if r.cfg.Store == nil || strings.TrimSpace(convID) == "" || strings.TrimSpace(summaryText) == "" {
		return
	}
	uCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_ = r.cfg.Store.UpdateConversationSummary(uCtx, convID, summaryText)
}

func encodeToolMeta(calls []gatewayTrackedToolCall) json.RawMessage {
	return encodeToolMetaWithLoadedTools(calls, nil)
}

func encodeToolMetaWithLoadedTools(calls []gatewayTrackedToolCall, loadedTools []string) json.RawMessage {
	if len(calls) == 0 && len(loadedTools) == 0 {
		return nil
	}
	m := make(map[string]any, 2)
	if len(calls) > 0 {
		m["tool_calls"] = calls
	}
	if len(loadedTools) > 0 {
		m["loaded_tools"] = loadedTools
	}
	return FormatJSON(m)
}

func encodeCitations(citations []CitationRef) json.RawMessage {
	if len(citations) == 0 {
		return nil
	}
	return FormatJSON(citations)
}

func extractFDBURIs(text string) []string {
	if text == "" {
		return nil
	}
	matches := reFDBURI.FindAllString(text, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		cleaned := strings.TrimRight(m, ".,;:!?。，；：！？")
		if cleaned == "" {
			continue
		}
		if _, ok := seen[cleaned]; ok {
			continue
		}
		seen[cleaned] = struct{}{}
		out = append(out, cleaned)
	}
	return out
}

func mergeCitations(existing []CitationRef, rawURIs []string) []CitationRef {
	seen := make(map[string]struct{}, len(existing)+len(rawURIs))
	out := make([]CitationRef, 0, len(existing)+len(rawURIs))
	for _, c := range existing {
		u := strings.TrimSpace(c.URI)
		if u == "" {
			continue
		}
		if _, ok := seen[u]; ok {
			continue
		}
		seen[u] = struct{}{}
		c.URI = u
		out = append(out, c)
	}
	for _, u := range rawURIs {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		if _, ok := seen[u]; ok {
			continue
		}
		seen[u] = struct{}{}
		out = append(out, CitationRef{URI: u})
	}
	return out
}
