package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fdbase/fdbase/server/internal/core/gateway"
)

const (
	// EnvAgentGuardsDisabled is the emergency bypass switch (set to "1" or "true" to disable
	// anti-degeneration guards; defaults to off).
	EnvAgentGuardsDisabled = "FDBASE_AGENT_GUARDS_DISABLED"
)

func areAgentGuardsDisabled(cfgDisabled bool) bool {
	if cfgDisabled {
		return true
	}
	v := strings.TrimSpace(os.Getenv(EnvAgentGuardsDisabled))
	return v == "1" || strings.EqualFold(v, "true")
}

// IsRetryableStreamError reports whether a stream-level error is eligible for the outer
// recovery shell's single backoff retry. Anti-degeneration guard errors (ErrThinkingLoop,
// ErrRepeatedToolCallAbort, ErrRunawayToolInput) are strictly non-retryable.
func IsRetryableStreamError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrThinkingLoop) ||
		errors.Is(err, ErrRepeatedToolCallAbort) ||
		errors.Is(err, ErrRunawayToolInput) ||
		errors.Is(err, context.Canceled) {
		return false
	}
	return errors.Is(err, ErrStreamInactivityTimeout) || errors.Is(err, ErrDeadKeepaliveSocket)
}

// TurnSession holds the mutable state across the 5-stage GatewayRunner execution pipeline.
type TurnSession struct {
	req              RunRequest
	emit             func(RunEvent)
	sessionDir       string
	pctx             PromptContext
	toolDefs         []ToolDef
	allowedToolSet   map[string]struct{}
	gwTools          []gateway.ChatToolDef
	messages         []gateway.ChatMessage
	manifest         ContextManifest
	manifestRaw      json.RawMessage
	compactedSummary string

	approvalMode  string
	hitlApprover  HITLApprovalFunc
	ctrl          *ActiveRunController
	subMgr        *SubagentManager
	isSubagentRun bool

	// Resilience & Anti-Degeneration Guards (value-embedded, fixed-size, total <= 96 KiB)
	watchdog          *InactivityWatchdog
	ThinkingGuard     ThinkingLoopGuard     // 32 KiB fixed array
	RepeatToolGuard   RepeatedToolCallGuard // 16-slot bounded ring
	RunawayInputGuard RunawayToolInputGuard // 16 KiB tail window
	guardsDisabled    bool
	DisableThinking   bool
	runawayNudged     bool

	// ADR-0017 PR-06: 4-Layer Prompt Cache, Monotonic ActiveToolSet, Anchored Compaction & ThinkingBindingLedger
	StaticSystemPrompt string
	SystemPromptHash16 string
	ActiveTools        *ActiveToolSet
	TurnEnvelope       TurnContextEnvelope
	CachePlan          CacheBreakpointPlan
	CompactionState    CompactionState
	CompactionGuard    *CompactionExitGuard
	ThinkingByMsg      [][]ThinkingBlock
	SignatureRetried   bool
	SteeredOut         bool
	windowBudget       int
	activeProviderSlug string
	activeModel        string

	trackedTools []gatewayTrackedToolCall
	citations    []CitationRef
	finalText    strings.Builder
	thinkingText strings.Builder
	totalUsage   gateway.ChatUsage
	maxTurns     int
}

// StepOutcome captures the result of a single streamed LLM step in Stage 3 (streamTurn).
type StepOutcome struct {
	resp           gateway.ChatResponse
	turnText       string
	turnThinking   string
	err            error
	thinkingLooped bool
	runawayTripped bool
	runawayUnit    string
}

func (s *TurnSession) emitGuardTripped(guardName, reason string, extra map[string]any) {
	payload := map[string]any{
		"guard":  guardName,
		"reason": reason,
	}
	for k, v := range extra {
		payload[k] = v
	}
	s.emit(RunEvent{
		Type:    RunEventGuardTripped,
		Payload: FormatJSON(payload),
	})
}

func (s *TurnSession) drainAndFoldSteers() int {
	if s == nil || s.ctrl == nil {
		return 0
	}
	steers := s.ctrl.DrainSteers()
	if len(steers) == 0 {
		return 0
	}
	for _, st := range steers {
		text := strings.TrimSpace(st.Content)
		if text == "" {
			continue
		}
		s.messages = append(s.messages, gateway.ChatMessage{
			Role:    "user",
			Content: text,
		})
		s.ThinkingByMsg = append(s.ThinkingByMsg, nil)
		s.CompactionState.OnNewUserMessage()
		if st.Mode == "interrupt" {
			s.SteeredOut = true
		}
		s.emit(RunEvent{
			Type: RunEventSteerFolded,
			Payload: FormatJSON(map[string]any{
				"client_send_key": st.ClientSendKey,
				"mode":            st.Mode,
				"content":         text,
			}),
		})
	}
	return len(steers)
}

func (s *TurnSession) syncThinkingSlice() {
	if len(s.ThinkingByMsg) < len(s.messages) {
		pad := make([][]ThinkingBlock, len(s.messages)-len(s.ThinkingByMsg))
		s.ThinkingByMsg = append(s.ThinkingByMsg, pad...)
	} else if len(s.ThinkingByMsg) > len(s.messages) {
		s.ThinkingByMsg = s.ThinkingByMsg[:len(s.messages)]
	}
}

func (s *TurnSession) thinkingBindingContext() ThinkingBindingContext {
	prov := s.activeProviderSlug
	model := s.activeModel
	if model == "" {
		model = s.req.ModelAlias
	}
	return NewThinkingBindingContext(s.StaticSystemPrompt, prov, model, s.CompactionState.CompactionEpoch)
}

func (r *GatewayRunner) maybeCompactMidTurn(ctx context.Context, sess *TurnSession, step int) {
	if !ShouldAutoCompact(sess.req.Conversation.Policy, sess.req.AgentPolicy) {
		return
	}
	if sess.CompactionGuard != nil && !sess.CompactionGuard.AcquireLock() {
		return
	}
	res, err := RunAnchoredCompaction(ctx, AnchoredCompactionRequest{
		OrgID:           sess.req.OrgID,
		SpaceID:         sess.req.SpaceID,
		UserID:          sess.req.Actor.UserID,
		ConversationID:  sess.req.Conversation.ID,
		RunID:           sess.req.Run.ID,
		ModelAlias:      sess.req.ModelAlias,
		Step:            step,
		WindowBudget:    sess.windowBudget,
		Messages:        sess.messages,
		ExistingSummary: sess.compactedSummary,
		State:           &sess.CompactionState,
		Client:          r.cfg.Client,
		BlobStore:       r.cfg.BlobStore,
		Admission:       r.cfg.Admission,
	})
	if err != nil {
		return
	}
	if res.Compacted || res.ClearedOutputsOnly {
		sess.messages = res.Messages
		// Compaction replaces historical prefix; align thinking blocks slice length cleanly.
		sess.ThinkingByMsg = make([][]ThinkingBlock, len(sess.messages))
		if res.Compacted {
			sess.compactedSummary = res.SummaryText
			sess.manifest.Compacted = true
			sess.manifest.CompactedMessages += res.CompactedCount
			sess.manifest.SummaryInjected = true
			sess.manifest.EstimatedTokens = res.TokensAfter
			sess.manifestRaw = FormatJSON(sess.manifest)
			if sess.CompactionGuard != nil {
				sess.CompactionGuard.StageCompaction(sess.CompactionState)
			}
			sess.emit(RunEvent{
				Type: RunEventType(EventContextCompacted),
				Payload: FormatJSON(map[string]any{
					"compacted_messages": res.CompactedCount,
					"estimated_tokens":   res.TokensAfter,
					"budget_tokens":      sess.windowBudget,
					"compaction_epoch":   sess.CompactionState.CompactionEpoch,
					"archive_uri":        res.Archive.URI,
				}),
			})
		}
	}
}

// runWithRecoveryShell orchestrates the 5-stage pipeline:
//
//	prepareTurn -> prepareTurnRequest -> streamTurn -> finalizeTurn / finalizeTurnError
//
// wrapped with bounded L1/L2 watchdog recovery (at most 1 retry), Defense 3 HTTP 400
// thinking-signature coordinate self-heal (at most 1 retry in same RunID), 1-shot runaway
// tool input nudge, and 5-exit-path defer compaction flush/unlock.
func (r *GatewayRunner) runWithRecoveryShell(ctx context.Context, req RunRequest, emit func(RunEvent)) (RunResult, error) {
	sess, fallbackRes, handled, err := r.prepareTurn(ctx, req, emit)
	if handled || err != nil {
		return fallbackRes, err
	}
	defer func() {
		if sess != nil && sess.CompactionGuard != nil {
			_, _ = sess.CompactionGuard.FlushAndUnlock(ctx)
		}
	}()

	for turn := 0; turn <= sess.maxTurns; turn++ {
		if err := ctx.Err(); err != nil {
			return r.finalizeTurnError(ctx, sess, err)
		}

		// Fold any queued user steers before preparing the next LLM step.
		sess.drainAndFoldSteers()

		// Step-boundary anchored compaction check (anti-oscillation guarded).
		if turn > 0 {
			r.maybeCompactMidTurn(ctx, sess, turn)
		}

		chatReq := r.prepareTurnRequest(sess, turn)
		estStepPromptTokens := EstimateMessagesTokens(chatReq.Messages)

		var (
			outcome         StepOutcome
			watchdogRetried bool
		)
		for attempt := 0; attempt < 3; attempt++ {
			outcome = r.streamTurn(ctx, sess, turn, chatReq)
			if outcome.err == nil || outcome.thinkingLooped || outcome.runawayTripped {
				break
			}
			// Defense 3 (ThinkingBindingLedger): surgical HTTP 400 coordinate self-heal, max 1 retry in same RunID.
			if !sess.SignatureRetried && IsThinkingSignatureError(outcome.err) && ctx.Err() == nil {
				rec := r.cfg.ThinkingLedger.HandleSignatureRejection(outcome.err, sess.messages, sess.ThinkingByMsg)
				if rec.Recovered {
					sess.SignatureRetried = true
					sess.messages = rec.Messages
					sess.ThinkingByMsg = rec.ThinkingByMsg
					if rec.DisableThinking {
						sess.DisableThinking = true
					}
					sess.watchdog.ResetForStep()
					chatReq = r.prepareTurnRequest(sess, turn)
					estStepPromptTokens = EstimateMessagesTokens(chatReq.Messages)
					continue
				}
			}
			// Bounded 1x retry only for L1/L2 watchdog transport timeouts, never for guard aborts.
			if !watchdogRetried && IsRetryableStreamError(outcome.err) && ctx.Err() == nil {
				watchdogRetried = true
				sess.watchdog.ResetForStep()
				continue
			}
			break
		}

		// Handle runaway tool input repetition: 1-shot compact-rewrite nudge, hard abort on 2nd trigger.
		if outcome.runawayTripped {
			if !sess.runawayNudged {
				sess.runawayNudged = true
				nudge := fmt.Sprintf("[SYSTEM GUARD] Your previous tool call input entered a repeating loop (pattern: %q). Cancel that repetition and rewrite the tool arguments concisely, or respond directly without calling the tool.", outcome.runawayUnit)
				sess.messages = append(sess.messages, gateway.ChatMessage{
					Role:    "user",
					Content: nudge,
				})
				sess.ThinkingByMsg = append(sess.ThinkingByMsg, nil)
				continue
			}
			sess.emitGuardTripped("runaway_tool_input", ErrRunawayToolInput.Error(), map[string]any{
				"pattern": outcome.runawayUnit,
			})
			return r.finalizeTurnError(ctx, sess, ErrRunawayToolInput)
		}

		// ThinkingLoopGuard aborts immediately with ZERO transport retry.
		if outcome.thinkingLooped || errors.Is(outcome.err, ErrThinkingLoop) {
			sess.emitGuardTripped("thinking_loop", ErrThinkingLoop.Error(), nil)
			return r.finalizeTurnError(ctx, sess, ErrThinkingLoop)
		}

		if outcome.err != nil {
			// Seamless Zero-Key fallback on turn 0 when no model provider / API key is configured.
			if turn == 0 && (errors.Is(outcome.err, gateway.ErrNoUsableModel) || errors.Is(outcome.err, gateway.ErrModelNotFound)) {
				return r.runGroundedLocalAssistant(ctx, req, sess.pctx, sess.toolDefs, sess.sessionDir, emit)
			}
			if outcome.turnText != "" {
				sess.finalText.WriteString(outcome.turnText)
			}
			return r.finalizeTurnError(ctx, sess, outcome.err)
		}

		// Calibrate wireToEstimateRatio when upstream reports real PromptTokens on >= 8,000 est tokens.
		sess.CompactionState.WireToEstimateRatio = CalibrateWireToEstimateRatio(
			sess.CompactionState.WireToEstimateRatio,
			estStepPromptTokens,
			outcome.resp.Usage.PromptTokens,
		)
		if outcome.resp.Usage.ProviderSlug != "" {
			sess.activeProviderSlug = outcome.resp.Usage.ProviderSlug
		}
		if outcome.resp.Usage.Model != "" {
			sess.activeModel = outcome.resp.Usage.Model
		}

		r.accumulateStepUsageAndText(sess, outcome)

		if len(outcome.resp.ToolCalls) == 0 || (r.cfg.Tools == nil && r.cfg.BlobStore == nil && sess.subMgr == nil && !sess.isSubagentRun) || turn == sess.maxTurns {
			break
		}

		// Record assistant message with tool_calls (preserving reasoning_content for DeepSeek/Kimi).
		content := outcome.resp.Content
		if content == "" {
			content = outcome.turnText
		}
		sess.messages = append(sess.messages, gateway.ChatMessage{
			Role:             "assistant",
			Content:          content,
			ReasoningContent: outcome.resp.ReasoningContent,
			ToolCalls:        outcome.resp.ToolCalls,
		})
		sess.ThinkingByMsg = append(sess.ThinkingByMsg, nil)

		if toolAbortErr := r.executeStepTools(ctx, sess, turn, outcome.resp.ToolCalls); toolAbortErr != nil {
			return r.finalizeTurnError(ctx, sess, toolAbortErr)
		}

		// Fold any steers submitted while tools were running before starting the next step.
		sess.drainAndFoldSteers()

		if sess.finalText.Len() > 0 {
			emit(RunEvent{Type: RunEventTextDelta, Delta: "\n\n"})
			sess.finalText.WriteString("\n\n")
		}
	}

	return r.finalizeTurn(ctx, sess)
}

// Stage 1: prepareTurn builds context, filters tools, checks Zero-Key fallback, initializes guards & watchdog.
func (r *GatewayRunner) prepareTurn(ctx context.Context, req RunRequest, emit func(RunEvent)) (*TurnSession, RunResult, bool, error) {
	sessionDir := ""
	if r.cfg.SessionBaseDir != "" && strings.TrimSpace(req.Run.ID) != "" {
		sessionDir = filepath.Join(r.cfg.SessionBaseDir, req.Run.ID)
	}

	var pctx PromptContext
	if r.cfg.Context != nil && !IsolatedContextFromContext(ctx) {
		if built, err := r.cfg.Context.BuildContext(ctx, req); err == nil {
			pctx = built
		}
	}

	subMgr := SubagentManagerFromContext(ctx)
	isSubagentRun := strings.TrimSpace(req.Run.ParentRunID) != ""
	var rawDefs []ToolDef
	if r.cfg.Tools != nil {
		rawDefs = append(rawDefs, r.cfg.Tools.ListTools(ctx, req)...)
	}
	if !isSubagentRun && subMgr != nil && IsSubagentEnabled() {
		existing := make(map[string]struct{}, len(rawDefs))
		for _, td := range rawDefs {
			existing[td.Name] = struct{}{}
		}
		for _, td := range SubagentToolDefs() {
			if _, ok := existing[td.Name]; !ok {
				rawDefs = append(rawDefs, td)
			}
		}
	}
	toolDefs := filterToolsForRun(rawDefs, req.Mode, req.AgentPolicy)
	if isSubagentRun {
		// Depth <= 1 invariant: permanently strip spawn_subagent / wait_subagent inside any subagent.
		stripped := toolDefs[:0]
		for _, td := range toolDefs {
			if td.Name == SpawnSubagentToolName || td.Name == WaitSubagentToolName {
				continue
			}
			stripped = append(stripped, td)
		}
		toolDefs = stripped
	}
	if r.cfg.BlobStore != nil {
		hasArchiveTool := false
		for _, td := range toolDefs {
			if td.Name == ToolNameReadCompactionArchive {
				hasArchiveTool = true
				break
			}
		}
		if !hasArchiveTool {
			candidate := filterToolsForRun([]ToolDef{ReadCompactionArchiveToolDef()}, req.Mode, req.AgentPolicy)
			toolDefs = append(toolDefs, candidate...)
		}
	}
	allowedToolSet := make(map[string]struct{}, len(toolDefs))
	for _, td := range toolDefs {
		allowedToolSet[td.Name] = struct{}{}
	}

	if r.cfg.Client == nil {
		res, err := r.runGroundedLocalAssistant(ctx, req, pctx, toolDefs, sessionDir, emit)
		return nil, res, true, err
	}

	built := r.buildFourLayerPrompt(req, pctx, toolDefs, ActiveToolSetOptions{})
	messages := built.Messages
	manifest := built.Manifest
	compactedSummary := built.CompactedSummary
	compState := NewCompactionState()
	compState.CompactionEpoch = built.CompactionEpoch
	compState.SummaryText = compactedSummary
	compGuard := NewCompactionExitGuard(r.cfg.CompactionLocks, r.cfg.Store, req.Conversation.ID, req.Run.ID, req.UserMessage.Seq)
	if manifest.Compacted && compactedSummary != "" {
		compGuard.AcquireLock()
		compGuard.StageCompaction(compState)
		emit(RunEvent{
			Type: RunEventType(EventContextCompacted),
			Payload: FormatJSON(map[string]any{
				"compacted_messages": manifest.CompactedMessages,
				"estimated_tokens":   manifest.EstimatedTokens,
				"budget_tokens":      manifest.BudgetTokens,
			}),
		})
	}
	manifestRaw := FormatJSON(manifest)
	emit(RunEvent{
		Type: RunEventStatus,
		Payload: FormatJSON(map[string]any{
			"status":           "context_ready",
			"context_manifest": manifest,
		}),
	})

	maxTurns := r.cfg.MaxToolTurns
	if req.AgentPolicy != nil && req.AgentPolicy.MaxToolTurns > 0 {
		maxTurns = req.AgentPolicy.MaxToolTurns
		if maxTurns > MaxGatewayToolTurns {
			maxTurns = MaxGatewayToolTurns
		}
	}

	wdCfg := DefaultWatchdogConfig(req.Run.BillingMode)
	if r.cfg.WatchdogConfig != nil {
		wdCfg = *r.cfg.WatchdogConfig
	}

	guardsDisabled := areAgentGuardsDisabled(r.cfg.GuardsDisabled)

	sess := &TurnSession{
		req:                req,
		emit:               emit,
		sessionDir:         sessionDir,
		pctx:               pctx,
		toolDefs:           toolDefs,
		allowedToolSet:     allowedToolSet,
		gwTools:            built.ToolSet.GatewayToolDefs(),
		subMgr:             subMgr,
		isSubagentRun:      isSubagentRun,
		messages:           messages,
		manifest:           manifest,
		manifestRaw:        manifestRaw,
		compactedSummary:   compactedSummary,
		approvalMode:       resolveApprovalMode(req.AgentPolicy),
		hitlApprover:       resolveHITLApproval(ctx, req, nil),
		ctrl:               ActiveRunControllerFromContext(ctx),
		watchdog:           NewInactivityWatchdog(wdCfg),
		ThinkingGuard:      newThinkingLoopGuardValue(guardsDisabled),
		RepeatToolGuard:    newRepeatedToolCallGuardValue(guardsDisabled),
		RunawayInputGuard:  newRunawayToolInputGuardValue(guardsDisabled),
		guardsDisabled:     guardsDisabled,
		StaticSystemPrompt: built.StaticSystemPrompt,
		SystemPromptHash16: built.SystemPromptHash16,
		ActiveTools:        built.ToolSet,
		TurnEnvelope:       built.TurnEnvelope,
		CachePlan:          built.CachePlan,
		CompactionState:    compState,
		CompactionGuard:    compGuard,
		ThinkingByMsg:      make([][]ThinkingBlock, len(messages)),
		windowBudget:       ResolveContextBudgetTokens(req.Conversation.Policy, req.AgentPolicy),
		maxTurns:           maxTurns,
	}
	return sess, RunResult{}, false, nil
}

// Stage 2: prepareTurnRequest assembles the gateway.ChatRequest for a single step with
// 3-breakpoint Prompt Cache hints and ThinkingBindingLedger Defenses 1 & 2.
func (r *GatewayRunner) prepareTurnRequest(sess *TurnSession, turn int) gateway.ChatRequest {
	turnTools := sess.gwTools
	if sess.ActiveTools != nil {
		turnTools = sess.ActiveTools.GatewayToolDefs()
		sess.gwTools = turnTools
	}
	if turn == sess.maxTurns {
		// Final safeguard turn: disable tools so the model produces a definitive synthesis.
		turnTools = nil
	}
	sess.syncThinkingSlice()
	sess.CachePlan = ComputeCacheBreakpoints(sess.messages, len(turnTools))

	sendMsgs := sess.messages
	disableThinking := sess.DisableThinking
	if r.cfg.ThinkingLedger != nil {
		san := r.cfg.ThinkingLedger.SanitizeForSend(sess.messages, sess.ThinkingByMsg, sess.thinkingBindingContext())
		sendMsgs = san.Messages
		if san.DisableThinking {
			disableThinking = true
		}
	}

	return gateway.ChatRequest{
		OrgID:            sess.req.OrgID,
		SpaceID:          sess.req.SpaceID,
		UserID:           sess.req.Actor.UserID,
		ConversationID:   sess.req.Conversation.ID,
		RunID:            sess.req.Run.ID,
		ModelAlias:       sess.req.ModelAlias,
		Messages:         sendMsgs,
		Tools:            turnTools,
		Temperature:      sess.req.Temperature,
		ReasoningEffort:  sess.req.ReasoningEffort,
		DisableThinking:  disableThinking,
		CacheBreakpoints: sess.CachePlan.MessageIndices,
		Source:           "gateway_runner",
		Stream:           true,
	}
}

// Stage 3: streamTurn executes one streaming LLM request under Watchdog + 0-alloc Guards.
func (r *GatewayRunner) streamTurn(ctx context.Context, sess *TurnSession, _ int, chatReq gateway.ChatRequest) StepOutcome {
	sess.watchdog.ResetForStep()
	sess.ThinkingGuard.Reset()
	sess.RunawayInputGuard.Reset()

	wdCtx, stopWD := sess.watchdog.Start(ctx)
	defer stopWD()

	stepCtx, cancelStep := context.WithCancelCause(wdCtx)
	defer cancelStep(nil)

	var (
		turnText       strings.Builder
		turnThinking   strings.Builder
		thinkingLooped bool
		runawayTripped bool
		runawayUnit    string
	)

	resp, err := r.cfg.Client.StreamChatCompletion(stepCtx, chatReq, func(d gateway.ChatDelta) {
		if d.IsKeepalive {
			sess.watchdog.NoteKeepalive()
		}
		if d.ThinkingDelta != "" {
			sess.watchdog.Touch()
			turnThinking.WriteString(d.ThinkingDelta)
			if gErr := sess.ThinkingGuard.Feed(d.ThinkingDelta); gErr != nil {
				thinkingLooped = true
				cancelStep(gErr)
				return
			}
			sess.emit(RunEvent{
				Type:  RunEventThinkingDelta,
				Delta: d.ThinkingDelta,
			})
		}
		if d.TextDelta != "" {
			sess.watchdog.Touch()
			turnText.WriteString(d.TextDelta)
			sess.emit(RunEvent{
				Type:  RunEventTextDelta,
				Delta: d.TextDelta,
			})
		}
		if d.ToolInputDelta != "" {
			sess.watchdog.Touch()
			if tripped, period := sess.RunawayInputGuard.Feed(d.ToolInputDelta); tripped {
				runawayTripped = true
				runawayUnit = sess.RunawayInputGuard.ExtractReadableUnit(period)
				cancelStep(ErrRunawayToolInput)
				return
			}
		}
	})

	if thinkingLooped {
		err = ErrThinkingLoop
	} else if runawayTripped {
		err = ErrRunawayToolInput
	} else if err != nil {
		if cause := context.Cause(stepCtx); cause != nil && !errors.Is(cause, context.Canceled) {
			err = cause
		} else if wdCause := sess.watchdog.Cause(); wdCause != nil {
			err = wdCause
		}
	}

	return StepOutcome{
		resp:           resp,
		turnText:       turnText.String(),
		turnThinking:   turnThinking.String(),
		err:            err,
		thinkingLooped: thinkingLooped,
		runawayTripped: runawayTripped,
		runawayUnit:    runawayUnit,
	}
}

func (r *GatewayRunner) accumulateStepUsageAndText(sess *TurnSession, out StepOutcome) {
	sess.totalUsage.PromptTokens += out.resp.Usage.PromptTokens
	sess.totalUsage.CompletionTokens += out.resp.Usage.CompletionTokens
	sess.totalUsage.CachedTokens += out.resp.Usage.CachedTokens
	sess.totalUsage.TotalTokens += out.resp.Usage.TotalTokens
	sess.totalUsage.EstimatedCostCents += out.resp.Usage.EstimatedCostCents
	if out.resp.Usage.Model != "" {
		sess.totalUsage.Model = out.resp.Usage.Model
	}
	if out.resp.Usage.ProviderSlug != "" {
		sess.totalUsage.ProviderSlug = out.resp.Usage.ProviderSlug
	}

	reasoning := strings.TrimSpace(out.turnThinking)
	if reasoning == "" {
		reasoning = strings.TrimSpace(out.resp.ReasoningContent)
	}
	if reasoning != "" {
		if sess.thinkingText.Len() > 0 {
			sess.thinkingText.WriteString("\n\n")
		}
		sess.thinkingText.WriteString(reasoning)
	}

	content := out.resp.Content
	if content == "" {
		content = out.turnText
	}
	if content != "" {
		if sess.finalText.Len() > 0 && len(out.resp.ToolCalls) == 0 {
			sess.finalText.WriteString("\n\n")
		}
		sess.finalText.WriteString(content)
	}
}

func (r *GatewayRunner) executeStepTools(ctx context.Context, sess *TurnSession, turn int, toolCalls []gateway.ChatToolCall) error {
	type preparedCall struct {
		idx     int
		tc      gateway.ChatToolCall
		callID  string
		argsRaw json.RawMessage
		canPar  bool
	}
	preparedCalls := make([]preparedCall, len(toolCalls))
	for idx, tc := range toolCalls {
		callID := strings.TrimSpace(tc.ID)
		if callID == "" {
			callID = fmt.Sprintf("call_%d_%d", turn+1, idx+1)
		}
		argsRaw := normalizeJSONArgs(tc.Function.Arguments)
		_, allowed := sess.allowedToolSet[tc.Function.Name]
		isDeferred := sess.ActiveTools != nil && sess.ActiveTools.IsDeferred(tc.Function.Name)
		needsHITL := requiresHITLApproval(sess.approvalMode, tc.Function.Name) && sess.hitlApprover != nil
		canPar := len(toolCalls) > 1 && allowed && !isDeferred && !needsHITL && isParallelReadOnlyTool(tc.Function.Name)
		preparedCalls[idx] = preparedCall{
			idx:     idx,
			tc:      tc,
			callID:  callID,
			argsRaw: argsRaw,
			canPar:  canPar,
		}
	}

	buildInvocation := func(call preparedCall) ToolInvocation {
		return ToolInvocation{
			OrgID:                  sess.req.OrgID,
			SpaceID:                sess.req.SpaceID,
			SpaceSlug:              sess.req.Conversation.SpaceSlug,
			ProjectID:              sess.req.Conversation.ProjectID,
			ConversationID:         sess.req.Conversation.ID,
			ConversationVisibility: strings.TrimSpace(sess.req.Conversation.Visibility),
			UserID:                 sess.req.Actor.UserID,
			UserRole:               sess.req.Actor.Role,
			CallerIdentity: CallerIdentity{
				OrgID:        strings.TrimSpace(sess.req.OrgID),
				UserID:       strings.TrimSpace(sess.req.Actor.UserID),
				DepartmentID: strings.TrimSpace(sess.req.Actor.DepartmentID),
				Role:         strings.TrimSpace(sess.req.Actor.Role),
			},
			Locale:     resolveLocalAssistantLocale(sess.req, sess.req.UserMessage.ContentMD),
			RunID:      sess.req.Run.ID,
			ToolCallID: call.callID,
			ToolName:   call.tc.Function.Name,
			Arguments:  call.argsRaw,
		}
	}

	effectiveToolTimeout := func(toolName string) time.Duration {
		t := ToolTimeoutForKind(toolName)
		if r.cfg.ToolTimeout > 0 && r.cfg.ToolTimeout < t {
			t = r.cfg.ToolTimeout
		}
		if toolName == SpawnSubagentToolName || toolName == WaitSubagentToolName {
			if maxSubTimeout := time.Duration(maxWaitSubagentTimeoutSec+10) * time.Second; t < maxSubTimeout {
				t = maxSubTimeout
			}
		}
		return t
	}

	recordToolOutcome := func(pc preparedCall, tRes ToolResult, tErr error, elapsed int64) error {
		sess.watchdog.Touch()
		isErr := tErr != nil || tRes.IsError
		toolOutput := tRes.Content
		if tErr != nil {
			if errors.Is(tErr, context.DeadlineExceeded) || errors.Is(tErr, ErrToolExecutionTimeout) {
				toolOutput = fmt.Sprintf("Tool timeout (%s exceeded %s): please narrow parameters or try another approach.", pc.tc.Function.Name, effectiveToolTimeout(pc.tc.Function.Name))
			} else {
				toolOutput = fmt.Sprintf("Tool error (%s): %v", pc.tc.Function.Name, tErr)
			}
		}
		if toolOutput == "" {
			if len(tRes.Data) > 0 {
				toolOutput = string(tRes.Data)
			} else {
				toolOutput = "{}"
			}
		}
		sess.citations = append(sess.citations, tRes.Citations...)

		status := "ok"
		if isErr {
			status = "error"
		}
		// Step 1 symmetric >32 KiB CAS spill BEFORE entering RunEventRing and PG17/LLM context.
		spill := SpillLargeToolOutput(ctx, r.cfg.BlobStore, sess.req.OrgID, pc.tc.Function.Name, pc.callID, toolOutput)
		boundedOutput := spill.Content

		tracked := gatewayTrackedToolCall{
			ToolCallID: pc.callID,
			ToolName:   pc.tc.Function.Name,
			Args:       pc.argsRaw,
			Status:     status,
			IsError:    isErr,
			DurationMs: elapsed,
			Summary:    truncateRunes(singleLine(boundedOutput), 180),
		}
		sess.trackedTools = append(sess.trackedTools, tracked)

		toolEndPayload := map[string]any{
			"status":      status,
			"is_error":    isErr,
			"duration_ms": elapsed,
			"summary":     tracked.Summary,
		}
		if spill.Spilled {
			toolEndPayload["cas_ref"] = spill.CASRef
			toolEndPayload["original_bytes"] = spill.OriginalBytes
		}
		sess.emit(RunEvent{
			Type:       RunEventToolEnd,
			ToolCallID: pc.callID,
			ToolName:   pc.tc.Function.Name,
			Payload:    FormatJSON(toolEndPayload),
		})

		contentForLLM := boundedOutput
		action, nudge := sess.RepeatToolGuard.Record(pc.tc.Function.Name, string(pc.argsRaw), isErr, boundedOutput)
		switch action {
		case RepeatActionNudge:
			contentForLLM += "\n\n" + nudge
		case RepeatActionAbort:
			sess.messages = append(sess.messages, gateway.ChatMessage{
				Role:       "tool",
				ToolCallID: pc.callID,
				Name:       pc.tc.Function.Name,
				Content:    contentForLLM,
			})
			sess.ThinkingByMsg = append(sess.ThinkingByMsg, nil)
			sess.emitGuardTripped("repeated_tool_call", ErrRepeatedToolCallAbort.Error(), map[string]any{
				"tool_name": pc.tc.Function.Name,
			})
			return ErrRepeatedToolCallAbort
		}

		sess.messages = append(sess.messages, gateway.ChatMessage{
			Role:       "tool",
			ToolCallID: pc.callID,
			Name:       pc.tc.Function.Name,
			Content:    contentForLLM,
		})
		sess.ThinkingByMsg = append(sess.ThinkingByMsg, nil)
		return nil
	}

	executeTool := func(toolCtx context.Context, inv ToolInvocation) (ToolResult, error) {
		if inv.ToolName == ToolNameReadCompactionArchive && r.cfg.BlobStore != nil {
			return ExecuteReadCompactionArchive(toolCtx, r.cfg.BlobStore, inv.OrgID, inv.Arguments)
		}
		if inv.ToolName == ToolNameToolSearch && sess.ActiveTools != nil && r.cfg.Tools == nil {
			var qArgs struct {
				Query string `json:"query"`
				Limit int    `json:"limit"`
			}
			_ = json.Unmarshal(inv.Arguments, &qArgs)
			matches := sess.ActiveTools.SearchDeferred(qArgs.Query, qArgs.Limit)
			sess.gwTools = sess.ActiveTools.GatewayToolDefs()
			sess.TurnEnvelope.LoadedTools = sess.ActiveTools.LoadedToolNames()
			return ToolResult{
				Content: string(FormatJSON(matches)),
				Data:    FormatJSON(matches),
			}, nil
		}
		return r.safeExecuteTool(toolCtx, inv)
	}

	for i := 0; i < len(preparedCalls); {
		if err := ctx.Err(); err != nil {
			return err
		}

		// Contiguous batch of >= 2 parallel-safe read-only tool calls.
		if preparedCalls[i].canPar {
			end := i + 1
			for end < len(preparedCalls) && preparedCalls[end].canPar {
				end++
			}
			if end-i >= 2 {
				batch := preparedCalls[i:end]
				for _, pc := range batch {
					sess.emit(RunEvent{
						Type:       RunEventToolStart,
						ToolCallID: pc.callID,
						ToolName:   pc.tc.Function.Name,
						Payload:    pc.argsRaw,
					})
				}

				type parOutcome struct {
					res     ToolResult
					err     error
					elapsed int64
				}
				outcomes := make([]parOutcome, len(batch))
				const maxParallelTools = 8
				sem := make(chan struct{}, maxParallelTools)
				var wg sync.WaitGroup

				for bIdx, pc := range batch {
					wg.Add(1)
					go func(slot int, call preparedCall) {
						defer wg.Done()
						select {
						case sem <- struct{}{}:
							defer func() { <-sem }()
						case <-ctx.Done():
							outcomes[slot] = parOutcome{err: ctx.Err()}
							return
						}
						startTool := time.Now()
						toolCtx, tw := StartToolWatchdog(ctx, effectiveToolTimeout(call.tc.Function.Name), 0)
						tRes, tErr := executeTool(toolCtx, buildInvocation(call))
						if tErr != nil {
							if cause := context.Cause(toolCtx); errors.Is(cause, ErrToolExecutionTimeout) {
								tErr = ErrToolExecutionTimeout
							}
						}
						tw.Stop()
						outcomes[slot] = parOutcome{
							res:     tRes,
							err:     tErr,
							elapsed: time.Since(startTool).Milliseconds(),
						}
					}(bIdx, pc)
				}
				wg.Wait()

				if err := ctx.Err(); err != nil {
					return err
				}
				for bIdx, pc := range batch {
					if abortErr := recordToolOutcome(pc, outcomes[bIdx].res, outcomes[bIdx].err, outcomes[bIdx].elapsed); abortErr != nil {
						return abortErr
					}
				}
				i = end
				continue
			}
		}

		pc := preparedCalls[i]
		tc := pc.tc
		callID := pc.callID
		argsRaw := pc.argsRaw

		// Deferred tool bare-call self-healing (ADR-0017 PR-06 §4.2):
		// Promote tool + companion group monotonically, emit Hidden:true virtual frames to
		// RunEventRing (zero UI error flash), and return exact full-schema self-heal tool message.
		if sess.ActiveTools != nil && sess.ActiveTools.IsDeferred(tc.Function.Name) {
			if _, primary, ok := sess.ActiveTools.Promote(tc.Function.Name); ok {
				sess.gwTools = sess.ActiveTools.GatewayToolDefs()
				sess.TurnEnvelope.LoadedTools = sess.ActiveTools.LoadedToolNames()
				sess.emit(RunEvent{
					Type:       RunEventToolStart,
					ToolCallID: callID,
					ToolName:   tc.Function.Name,
					Hidden:     true,
					Payload:    argsRaw,
				})
				healMsg := BuildDeferredSelfHealMessage(primary)
				sess.emit(RunEvent{
					Type:       RunEventToolEnd,
					ToolCallID: callID,
					ToolName:   tc.Function.Name,
					Hidden:     true,
					Payload: FormatJSON(map[string]any{
						"status":             "activated",
						"is_error":           false,
						"deferred_self_heal": true,
					}),
				})
				sess.messages = append(sess.messages, gateway.ChatMessage{
					Role:       "tool",
					ToolCallID: callID,
					Name:       tc.Function.Name,
					Content:    healMsg,
				})
				sess.ThinkingByMsg = append(sess.ThinkingByMsg, nil)
				i++
				continue
			}
		}

		sess.emit(RunEvent{
			Type:       RunEventToolStart,
			ToolCallID: callID,
			ToolName:   tc.Function.Name,
			Payload:    argsRaw,
		})

		startTool := time.Now()
		var (
			tRes ToolResult
			tErr error
		)

		if sess.isSubagentRun && (tc.Function.Name == SpawnSubagentToolName || tc.Function.Name == WaitSubagentToolName) {
			tRes = ToolResult{
				IsError: true,
				Content: ErrSubagentDepthExceeded.Error(),
			}
		} else if _, allowed := sess.allowedToolSet[tc.Function.Name]; !allowed {
			tRes = ToolResult{
				IsError: true,
				Content: fmt.Sprintf("Tool %q is blocked by current mode (%s) or agent tool policy. Proceed using only allowed read-only tools.", tc.Function.Name, sess.req.Mode),
			}
		} else if requiresHITLApproval(sess.approvalMode, tc.Function.Name) && sess.hitlApprover != nil {
			sess.emit(RunEvent{
				Type: RunEventStatus,
				Payload: FormatJSON(map[string]any{
					"status":    RunStatusWaitingApproval,
					"tool_name": tc.Function.Name,
				}),
			})
			// L4 UserWaitPause: freeze L1/L2 watchdog clocks while waiting for human approval.
			dec, hErr := func() (HITLPermissionDecision, error) {
				sess.watchdog.EnterUserWait()
				defer sess.watchdog.ExitUserWait()
				return sess.hitlApprover(ctx, HITLPermissionRequest{
					RunID:          sess.req.Run.ID,
					ConversationID: sess.req.Conversation.ID,
					SpaceID:        sess.req.SpaceID,
					ToolName:       tc.Function.Name,
					Summary:        fmt.Sprintf("AI 助手请求执行工具 %s", tc.Function.Name),
					Payload:        argsRaw,
				})
			}()
			sess.emit(RunEvent{
				Type: RunEventStatus,
				Payload: FormatJSON(map[string]any{
					"status": RunStatusRunning,
				}),
			})
			if hErr != nil || !dec.Approved {
				note := dec.Note
				if hErr != nil && note == "" {
					note = hErr.Error()
				}
				if note == "" {
					note = "denied by human approver"
				}
				tRes = ToolResult{
					IsError: true,
					Content: fmt.Sprintf("Tool %q was not approved by user (%s). Do not retry without explicit user instruction.", tc.Function.Name, note),
				}
			} else {
				toolCtx, tw := StartToolWatchdog(ctx, effectiveToolTimeout(tc.Function.Name), 0)
				tRes, tErr = executeTool(toolCtx, buildInvocation(pc))
				if tErr != nil {
					if cause := context.Cause(toolCtx); errors.Is(cause, ErrToolExecutionTimeout) {
						tErr = ErrToolExecutionTimeout
					}
				}
				tw.Stop()
			}
		} else {
			isClarifyTool := strings.EqualFold(tc.Function.Name, "ask_user_question") ||
				strings.EqualFold(tc.Function.Name, "clarify")
			if isClarifyTool {
				// L4 UserWaitPause: freeze L1/L2 watchdog clocks during interactive Clarify wait.
				tRes, tErr = func() (ToolResult, error) {
					sess.watchdog.EnterUserWait()
					defer sess.watchdog.ExitUserWait()
					return executeTool(ctx, buildInvocation(pc))
				}()
			} else {
				toolCtx, tw := StartToolWatchdog(ctx, effectiveToolTimeout(tc.Function.Name), 0)
				tRes, tErr = executeTool(toolCtx, buildInvocation(pc))
				if tErr != nil {
					if cause := context.Cause(toolCtx); errors.Is(cause, ErrToolExecutionTimeout) {
						tErr = ErrToolExecutionTimeout
					}
				}
				tw.Stop()
			}
		}
		elapsed := time.Since(startTool).Milliseconds()
		if abortErr := recordToolOutcome(pc, tRes, tErr, elapsed); abortErr != nil {
			return abortErr
		}
		i++
	}
	return nil
}

// Stage 4: finalizeTurn builds the final RunResult, summary, citations, and usage metadata.
func (r *GatewayRunner) finalizeTurn(ctx context.Context, sess *TurnSession) (RunResult, error) {
	if sess.CompactionGuard != nil {
		sess.CompactionGuard.MarkExitPath(CompactionExitCompleted)
	}
	finalMD := strings.TrimSpace(sess.finalText.String())
	if finalMD == "" {
		finalMD = "已完成处理。"
		sess.emit(RunEvent{Type: RunEventTextDelta, Delta: finalMD})
	}

	mergedCitations := mergeCitations(sess.citations, extractFDBURIs(finalMD))
	baseSummary := sess.compactedSummary
	if baseSummary == "" {
		baseSummary = sess.req.Conversation.SummaryText
	}
	summaryText := BuildDeterministicSummary(baseSummary, sess.req.UserMessage.ContentMD, finalMD)
	if sess.CompactionGuard != nil {
		flushed, _ := sess.CompactionGuard.FlushAndUnlock(ctx)
		if !flushed {
			r.persistSummaryIfStandalone(ctx, sess.req.Conversation.ID, summaryText)
		}
	} else {
		r.persistSummaryIfStandalone(ctx, sess.req.Conversation.ID, summaryText)
	}

	var loadedTools []string
	if sess.ActiveTools != nil {
		loadedTools = sess.ActiveTools.LoadedToolNames()
		sess.TurnEnvelope.LoadedTools = loadedTools
	}

	contentMeta := map[string]any{
		"context_manifest": sess.manifest,
	}
	if !sess.TurnEnvelope.IsEmpty() {
		contentMeta["turn_context"] = sess.TurnEnvelope
	}
	if finalThinking := strings.TrimSpace(sess.thinkingText.String()); finalThinking != "" {
		contentMeta["thinking"] = finalThinking
	}
	if sess.req.AgentPolicy != nil && strings.TrimSpace(sess.req.AgentPolicy.ProfileName) != "" {
		contentMeta["agent_name"] = strings.TrimSpace(sess.req.AgentPolicy.ProfileName)
	}
	contentJSON := FormatJSON(contentMeta)

	return RunResult{
		ContentMD:       finalMD,
		ContentJSON:     contentJSON,
		ToolMeta:        encodeToolMetaWithLoadedTools(sess.trackedTools, loadedTools),
		Citations:       encodeCitations(mergedCitations),
		TokenUsage:      FormatJSON(sess.totalUsage),
		SessionDir:      sess.sessionDir,
		SummaryText:     summaryText,
		ContextManifest: sess.manifestRaw,
	}, nil
}

// Stage 5: finalizeTurnError preserves partial output, tool metadata, and usage on error/abort
// while marking the exact exit path so defer CompactionGuard.FlushAndUnlock persists & unlocks.
func (r *GatewayRunner) finalizeTurnError(_ context.Context, sess *TurnSession, err error) (RunResult, error) {
	if sess.CompactionGuard != nil {
		sess.CompactionGuard.MarkExitPath(ClassifyCompactionExitPath(err, sess.SteeredOut))
	}
	var loadedTools []string
	if sess.ActiveTools != nil {
		loadedTools = sess.ActiveTools.LoadedToolNames()
	}
	return RunResult{
		ContentMD:       sess.finalText.String(),
		ToolMeta:        encodeToolMetaWithLoadedTools(sess.trackedTools, loadedTools),
		TokenUsage:      FormatJSON(sess.totalUsage),
		SessionDir:      sess.sessionDir,
		ContextManifest: sess.manifestRaw,
	}, err
}
