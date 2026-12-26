package agent

import (
	"context"
	"fmt"
	"math"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/fdbase/fdbase/server/internal/core/gateway"
	"github.com/fdbase/fdbase/server/internal/platform/drivers"
	"github.com/fdbase/fdbase/server/internal/platform/memory"
)

const (
	// EnvAnchoredCompaction disables LLM 4-section anchored compaction when set to "0" or "false",
	// rolling back to read-only tail window truncation while keeping ThinkingBindingLedger active.
	EnvAnchoredCompaction = "FDBASE_AGENT_ANCHORED_COMPACTION"

	// MaxInlineToolOutputBytes is the symmetric 32 KiB ceiling before tool outputs spill to S3 CAS.
	MaxInlineToolOutputBytes = 32 * 1024

	// KeepLastToolResults protects the newest 3 tool outputs from Step 1 output clearing.
	KeepLastToolResults = 3

	// MinClearableToolOutputChars is the minimum rune length of an old tool output eligible for Step 1 clearing.
	MinClearableToolOutputChars = 600

	// MinClearableToolSavingsTokens is the minimum cumulative token savings required to trigger Step 1 clearing.
	MinClearableToolSavingsTokens = 8000

	// MaxCompactionArchiveBytes caps a single streaming compaction archive object at 10 MiB.
	MaxCompactionArchiveBytes = 10 * 1024 * 1024

	// compactionPipeBufSize bounds io.Pipe writer buffering so peak streaming archive RAM stays < 64 KiB.
	compactionPipeBufSize = 16 * 1024

	// MinStepsBetweenCompactions prevents oscillation / repeated summarizer billing on back-to-back steps.
	MinStepsBetweenCompactions = 2

	// CompactionMinReductionRatio requires at least 10% token reduction; otherwise CompactionSuspended=true.
	CompactionMinReductionRatio = 0.10

	// CompactionTargetWindowRatio converges compacted context (including 800-step single turns) to <= 50% of window.
	CompactionTargetWindowRatio = 0.50

	// DefaultCompactionStreamTimeout gives streaming LLM summarization a generous ceiling (never 30s non-stream).
	DefaultCompactionStreamTimeout = 180 * time.Second

	// DefaultCompactionAdmissionWait caps waiting for KindCompaction (4 MiB) admission before deterministic fallback.
	DefaultCompactionAdmissionWait = 15 * time.Second

	// CompactionAckAssistantText is the canonical assistant acknowledgement paired with <context_summary>.
	CompactionAckAssistantText = "Understood. I have reviewed the conversation summary and will continue from here."

	// ToolNameReadCompactionArchive is the built-in read-only tool for inspecting BlobStore compaction archives.
	ToolNameReadCompactionArchive = "read_compaction_archive"

	// Canonical 5 exit paths guarded by TurnSession defer flush & lock release.
	CompactionExitCompleted = "completed"
	CompactionExitAborted   = "aborted"
	CompactionExitWatchdog  = "watchdog"
	CompactionExitError     = "error"
	CompactionExitSteer     = "steer"
)

var (
	reAnalysisBlock  = regexp.MustCompile(`(?is)<analysis>.*?</analysis>`)
	reArchiveEntry   = regexp.MustCompile(`(?m)^-\s*uri:\s*(fdb://blob/\S+).*$`)
	anchoredFieldsOrder = []string{
		"Original request:",
		"Done:",
		"In progress:",
		"Not done (priority order):",
		"Promised, not yet delivered:",
		"Waiting on:",
		"First next action:",
		"Hard facts (verbatim):",
	}
)

// IsAnchoredCompactionDisabled reports whether the rollback escape hatch
// `FDBASE_AGENT_ANCHORED_COMPACTION=0` is active.
func IsAnchoredCompactionDisabled() bool {
	v := strings.TrimSpace(os.Getenv(EnvAnchoredCompaction))
	return v == "0" || strings.EqualFold(v, "false")
}

// StripAnalysisBlocks removes `<analysis>...</analysis>` scratchpad blocks from summarizer output.
func StripAnalysisBlocks(s string) string {
	return strings.TrimSpace(reAnalysisBlock.ReplaceAllString(s, ""))
}

// NormalizeAnchoredSummary enforces the exact 4-section anchored skeleton with all 8 mandatory
// bold fields inside `## Active work` in canonical order (filling `None` when empty).
func NormalizeAnchoredSummary(raw string) string {
	cleaned := StripAnalysisBlocks(raw)
	cleaned = unwrapContextSummaryTags(cleaned)

	// Extract existing <compaction_archives> block if present so it is preserved at the tail.
	archivesBlock := extractCompactionArchivesBlock(cleaned)
	bodyOnly := stripCompactionArchivesBlock(cleaned)

	sections := parseAnchoredSections(bodyOnly)
	activeFields := parseActiveWorkFields(sections["active work"])

	var sb strings.Builder
	sb.WriteString("## Active work\n")
	for _, field := range anchoredFieldsOrder {
		val := strings.TrimSpace(activeFields[field])
		if val == "" {
			val = "None"
		}
		fmt.Fprintf(&sb, "- **%s** %s\n", field, val)
	}

	writeSection := func(heading, key string) {
		sb.WriteString("\n## ")
		sb.WriteString(heading)
		sb.WriteByte('\n')
		content := strings.TrimSpace(sections[key])
		if content == "" {
			sb.WriteString("- None\n")
			return
		}
		sb.WriteString(content)
		sb.WriteByte('\n')
	}

	writeSection("Constraints", "constraints")
	writeSection("Decisions", "decisions")
	writeSection("Context", "context")

	if archivesBlock != "" {
		sb.WriteByte('\n')
		sb.WriteString(archivesBlock)
		sb.WriteByte('\n')
	}
	return strings.TrimSpace(sb.String())
}

// AppendCompactionArchiveIndex deterministically appends rec into the `<compaction_archives>`
// block at the bottom of summary (preserving any prior archive entries).
func AppendCompactionArchiveIndex(summary string, rec CompactionArchiveRecord) string {
	if strings.TrimSpace(rec.URI) == "" {
		return summary
	}
	existingBlock := extractCompactionArchivesBlock(summary)
	base := strings.TrimRight(stripCompactionArchivesBlock(summary), "\n")

	var entries []string
	seen := make(map[string]struct{})
	if existingBlock != "" {
		for _, m := range reArchiveEntry.FindAllStringSubmatch(existingBlock, -1) {
			if len(m) >= 2 {
				if _, dup := seen[m[1]]; !dup {
					seen[m[1]] = struct{}{}
					entries = append(entries, strings.TrimSpace(m[0]))
				}
			}
		}
	}
	if _, dup := seen[rec.URI]; !dup {
		entries = append(entries, fmt.Sprintf("- uri: %s | messages: %d | bytes: %d | checkpoint: %d",
			rec.URI, rec.MessageCount, rec.BytesWritten, rec.Checkpoint))
	}

	var sb strings.Builder
	sb.WriteString(base)
	sb.WriteString("\n\n<compaction_archives>\n")
	for _, e := range entries {
		sb.WriteString(e)
		sb.WriteByte('\n')
	}
	sb.WriteString("</compaction_archives>")
	return sb.String()
}

func buildCompactionSummaryMessagePair(summaryText string) []gateway.ChatMessage {
	body := strings.TrimSpace(summaryText)
	if !strings.HasPrefix(body, "<context_summary>") {
		body = "<context_summary>\n" + body + "\n</context_summary>"
	}
	return []gateway.ChatMessage{
		{
			Role:    "user",
			Content: body,
		},
		{
			Role:    "assistant",
			Content: CompactionAckAssistantText,
		},
	}
}

func unwrapContextSummaryTags(s string) string {
	t := strings.TrimSpace(s)
	if strings.HasPrefix(t, "<context_summary>") {
		t = strings.TrimPrefix(t, "<context_summary>")
		if idx := strings.LastIndex(t, "</context_summary>"); idx >= 0 {
			t = t[:idx]
		}
	}
	return strings.TrimSpace(t)
}

func extractCompactionArchivesBlock(s string) string {
	start := strings.Index(s, "<compaction_archives>")
	if start < 0 {
		return ""
	}
	end := strings.Index(s[start:], "</compaction_archives>")
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(s[start : start+end+len("</compaction_archives>")])
}

func stripCompactionArchivesBlock(s string) string {
	start := strings.Index(s, "<compaction_archives>")
	if start < 0 {
		return strings.TrimSpace(s)
	}
	end := strings.Index(s[start:], "</compaction_archives>")
	if end < 0 {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(s[:start] + s[start+end+len("</compaction_archives>"):])
}

func parseAnchoredSections(body string) map[string]string {
	sections := make(map[string]string)
	var current string
	var buf strings.Builder
	flush := func() {
		if current != "" {
			sections[current] = strings.TrimSpace(buf.String())
		}
		buf.Reset()
	}

	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") {
			flush()
			heading := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trimmed, "## ")))
			switch {
			case strings.HasPrefix(heading, "active work"):
				current = "active work"
			case strings.HasPrefix(heading, "constraint"):
				current = "constraints"
			case strings.HasPrefix(heading, "decision"):
				current = "decisions"
			case strings.HasPrefix(heading, "context"):
				current = "context"
			default:
				// Preserve unrecognised subsections inside context.
				current = "context"
				buf.WriteString("### " + strings.TrimSpace(strings.TrimPrefix(trimmed, "## ")) + "\n")
			}
			continue
		}
		if current == "" {
			if trimmed != "" {
				current = "context"
				buf.WriteString(line + "\n")
			}
			continue
		}
		buf.WriteString(line + "\n")
	}
	flush()
	return sections
}

func parseActiveWorkFields(section string) map[string]string {
	fields := make(map[string]string, len(anchoredFieldsOrder))
	for _, line := range strings.Split(section, "\n") {
		trimmed := strings.TrimSpace(line)
		for _, f := range anchoredFieldsOrder {
			prefix := "- **" + f + "**"
			if strings.HasPrefix(trimmed, prefix) {
				fields[f] = strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
				break
			}
			altPrefix := "**" + f + "**"
			if strings.HasPrefix(trimmed, altPrefix) {
				fields[f] = strings.TrimSpace(strings.TrimPrefix(trimmed, altPrefix))
				break
			}
		}
	}
	return fields
}

// EstimateMessagesTokens estimates the total prompt token count of a chat message slice.
func EstimateMessagesTokens(msgs []gateway.ChatMessage) int {
	total := 0
	for _, m := range msgs {
		total += EstimateMessageTokens(m)
	}
	return total
}

// EstimateMessageTokens estimates the token count of one chat message including tool calls.
func EstimateMessageTokens(m gateway.ChatMessage) int {
	toks := EstimateTokens(m.Content) + 6
	if m.ReasoningContent != "" {
		toks += EstimateTokens(m.ReasoningContent)
	}
	for _, tc := range m.ToolCalls {
		toks += EstimateTokens(tc.Function.Name) + EstimateTokens(tc.Function.Arguments) + 8
	}
	return toks
}

// CalibrateWireToEstimateRatio updates wireToEstimateRatio = clamp(measured / estimated, 1.0, 3.0)
// whenever estimated >= 8,000 tokens and upstream returns real PromptTokens > 0.
func CalibrateWireToEstimateRatio(current float64, estimatedPromptTokens, measuredPromptTokens int) float64 {
	if current < 1.0 || current > 3.0 || math.IsNaN(current) {
		current = 1.0
	}
	if estimatedPromptTokens < 8000 || measuredPromptTokens <= 0 {
		return current
	}
	ratio := float64(measuredPromptTokens) / float64(estimatedPromptTokens)
	if ratio < 1.0 {
		return 1.0
	}
	if ratio > 3.0 {
		return 3.0
	}
	return ratio
}

// CalibratedTokenEstimate scales a raw token estimate by wireToEstimateRatio (clamped to [1.0, 3.0]).
func CalibratedTokenEstimate(rawTokens int, wireRatio float64) int {
	if wireRatio < 1.0 || math.IsNaN(wireRatio) {
		wireRatio = 1.0
	}
	if wireRatio > 3.0 {
		wireRatio = 3.0
	}
	return int(math.Ceil(float64(rawTokens) * wireRatio))
}

// atomicMessageUnit groups messages that MUST NOT be split apart:
// an assistant message with tool_calls plus all immediately following matching tool results.
type atomicMessageUnit struct {
	msgs   []gateway.ChatMessage
	tokens int
}

func groupAtomicMessageUnits(msgs []gateway.ChatMessage) []atomicMessageUnit {
	var units []atomicMessageUnit
	for i := 0; i < len(msgs); {
		m := msgs[i]
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			end := i + 1
			for end < len(msgs) && msgs[end].Role == "tool" {
				end++
			}
			slice := msgs[i:end]
			units = append(units, atomicMessageUnit{
				msgs:   slice,
				tokens: EstimateMessagesTokens(slice),
			})
			i = end
			continue
		}
		units = append(units, atomicMessageUnit{
			msgs:   msgs[i : i+1],
			tokens: EstimateMessageTokens(m),
		})
		i++
	}
	return units
}

// SplitMessagesForCompaction partitions non-system conversation messages into (toCompact, toKeep)
// on atomic tool_use/tool_result boundaries so even an 800-step giant single user turn splits
// cleanly and converges strictly to <= 50% of windowBudget.
func SplitMessagesForCompaction(
	nonSystemMsgs []gateway.ChatMessage,
	systemTokens int,
	windowBudget int,
) (toCompact []gateway.ChatMessage, toKeep []gateway.ChatMessage, summaryBudget int) {
	targetTotal := int(float64(windowBudget) * CompactionTargetWindowRatio)
	if targetTotal < 600 {
		targetTotal = 600
	}
	availAfterSys := targetTotal - systemTokens
	if availAfterSys < 400 {
		availAfterSys = 400
	}
	// Reserve up to 35% of available post-compaction target for the 4-section anchored summary
	// + ack pair, leaving 65% for recent verbatim tail atomic steps.
	summaryBudget = int(float64(availAfterSys) * 0.35)
	if summaryBudget < 200 {
		summaryBudget = 200
	}
	if summaryBudget > 3500 {
		summaryBudget = 3500
	}
	tailBudget := availAfterSys - summaryBudget
	if tailBudget < 128 {
		tailBudget = 128
	}

	units := groupAtomicMessageUnits(nonSystemMsgs)
	if len(units) <= 1 {
		return nil, nonSystemMsgs, summaryBudget
	}

	// Walk backwards keeping whole atomic units while staying within tailBudget.
	acc := 0
	keepStartUnit := len(units)
	for i := len(units) - 1; i >= 1; i-- {
		if acc+units[i].tokens > tailBudget && keepStartUnit < len(units) {
			break
		}
		if acc+units[i].tokens > tailBudget && keepStartUnit == len(units) {
			// Even the single newest unit exceeds tailBudget; keep it only if it fits availAfterSys,
			// otherwise still keep the single newest unit so the active turn isn't empty.
			keepStartUnit = i
			acc += units[i].tokens
			break
		}
		acc += units[i].tokens
		keepStartUnit = i
	}
	if keepStartUnit <= 0 {
		return nil, nonSystemMsgs, summaryBudget
	}

	for i := 0; i < keepStartUnit; i++ {
		toCompact = append(toCompact, units[i].msgs...)
	}
	for i := keepStartUnit; i < len(units); i++ {
		toKeep = append(toKeep, units[i].msgs...)
	}
	return toCompact, toKeep, summaryBudget
}

// CompactionState tracks mutable per-conversation compaction invariants across steps and turns.
type CompactionState struct {
	CompactionEpoch           uint32
	CheckpointSeq             int
	LastCompactionStep        int
	HasCompacted              bool
	CompactionSuspended       bool
	WireToEstimateRatio       float64
	ToolOutputsClearedThrough string
	SummaryText               string
	ArchiveURIs               []string
	PendingFlush              bool
	LastCompactedFingerprint  string
}

// NewCompactionState returns a CompactionState initialized with safe defaults.
func NewCompactionState() CompactionState {
	return CompactionState{
		LastCompactionStep:  -MinStepsBetweenCompactions,
		WireToEstimateRatio: 1.0,
	}
}

// OnNewUserMessage resets CompactionSuspended so the next user turn can compact again.
func (s *CompactionState) OnNewUserMessage() {
	if s == nil {
		return
	}
	s.CompactionSuspended = false
}

// AnchoredCompactionRequest configures a single execution of the 5-step compaction pipeline.
type AnchoredCompactionRequest struct {
	OrgID            string
	SpaceID          string
	UserID           string
	ConversationID   string
	RunID            string
	ModelAlias       string
	Step             int
	WindowBudget     int // Context window budget in tokens
	TriggerRatio     float64
	Force            bool
	Messages         []gateway.ChatMessage
	ExistingSummary  string
	State            *CompactionState
	Client           GatewayChatClient // Optional: if nil, uses deterministic 4-section anchored builder + Gap Audit
	BlobStore        drivers.BlobStore // Optional: enables streaming io.Pipe archive & CAS offload
	Admission        *memory.Admission // Optional: acquires KindCompaction (4 MiB) with 15s cap
	StreamTimeout    time.Duration
}

// AnchoredCompactionResult reports the output of RunAnchoredCompaction.
type AnchoredCompactionResult struct {
	Compacted          bool
	ClearedOutputsOnly bool
	Suspended          bool
	SkippedReason      string
	Messages           []gateway.ChatMessage
	SummaryText        string
	CompactedCount     int
	TokensBefore       int
	TokensAfter        int
	Archive            CompactionArchiveRecord
	GapReport          GapAuditReport
	UsedLLMSummarizer  bool
}

// RunAnchoredCompaction executes the 5-step anchored compaction pipeline:
//   Step 1: ClearOldToolOutputs (KEEP_LAST_RESULTS=3, >=600 chars, >=8,000 tokens savings)
//   Step 2: StreamArchiveToBlobStore via io.Pipe (<64 KiB peak RAM, 10 MiB cap)
//   Step 3: 4-section anchored iterative merge + 800-step intra-turn split (ReasoningEffort="none", DisableThinking=true, streaming)
//   Step 4: Pure-Go regex Gap Audit + dropProven + gapBackstop (>=95% hard fact retention)
//   Step 5: Anti-oscillation (MIN_STEPS_BETWEEN_COMPACTIONS=2, <10% reduction -> CompactionSuspended=true)
func RunAnchoredCompaction(ctx context.Context, req AnchoredCompactionRequest) (AnchoredCompactionResult, error) {
	state := req.State
	if state == nil {
		tmp := NewCompactionState()
		state = &tmp
	}
	if state.WireToEstimateRatio < 1.0 || state.WireToEstimateRatio > 3.0 {
		state.WireToEstimateRatio = 1.0
	}

	windowBudget := req.WindowBudget
	if windowBudget < MinContextBudgetTokens {
		windowBudget = MinContextBudgetTokens
	}
	triggerRatio := req.TriggerRatio
	if triggerRatio <= 0 || triggerRatio > 1.0 {
		triggerRatio = 0.80
	}
	triggerTokens := int(float64(windowBudget) * triggerRatio)

	rawBefore := EstimateMessagesTokens(req.Messages)
	calibratedBefore := CalibratedTokenEstimate(rawBefore, state.WireToEstimateRatio)

	result := AnchoredCompactionResult{
		Messages:     req.Messages,
		SummaryText:  defaultIfEmpty(strings.TrimSpace(req.ExistingSummary), strings.TrimSpace(state.SummaryText)),
		TokensBefore: calibratedBefore,
		TokensAfter:  calibratedBefore,
	}

	// Step 5 guard: suspended until next new user message.
	if state.CompactionSuspended && !req.Force {
		result.Suspended = true
		result.SkippedReason = "compaction_suspended"
		return result, nil
	}

	// Step 5 guard: enforce MIN_STEPS_BETWEEN_COMPACTIONS = 2.
	if state.HasCompacted && !req.Force && (req.Step-state.LastCompactionStep) < MinStepsBetweenCompactions {
		result.SkippedReason = "min_steps_cooldown"
		return result, nil
	}

	// Not over budget and not forced: skip compaction cleanly (0 duplicate compactions).
	if !req.Force && calibratedBefore <= triggerTokens {
		result.SkippedReason = "under_budget"
		return result, nil
	}

	// Prevent re-compacting the exact same message sequence on back-to-back sends.
	fp := fingerprintMessages(req.Messages)
	if !req.Force && state.LastCompactedFingerprint != "" && fp == state.LastCompactedFingerprint {
		result.SkippedReason = "identical_history"
		return result, nil
	}

	// Rollback switch (§8): FDBASE_AGENT_ANCHORED_COMPACTION=0 falls back to read-only tail window truncation.
	if IsAnchoredCompactionDisabled() {
		return runReadOnlyTailFallback(req.Messages, windowBudget, state)
	}

	scopeID := defaultIfEmpty(strings.TrimSpace(req.ConversationID), defaultIfEmpty(strings.TrimSpace(req.RunID), "headless"))

	// Step 1: cache-preserving historical tool output clearing before LLM summarization.
	cleared := ClearOldToolOutputs(ctx, req.BlobStore, req.OrgID, scopeID, req.Messages, state.ToolOutputsClearedThrough)
	workingMsgs := cleared.Messages
	if cleared.ClearedThroughCallID != "" {
		state.ToolOutputsClearedThrough = cleared.ClearedThroughCallID
	}
	if len(cleared.ArchivedURIs) > 0 {
		state.ArchiveURIs = appendUniqueArchiveURIs(state.ArchiveURIs, cleared.ArchivedURIs...)
	}

	afterStep1 := CalibratedTokenEstimate(EstimateMessagesTokens(workingMsgs), state.WireToEstimateRatio)
	if cleared.ClearedCount > 0 && !req.Force && afterStep1 <= triggerTokens {
		state.PendingFlush = true
		return AnchoredCompactionResult{
			Compacted:          false,
			ClearedOutputsOnly: true,
			Messages:           workingMsgs,
			SummaryText:        result.SummaryText,
			TokensBefore:       calibratedBefore,
			TokensAfter:        afterStep1,
		}, nil
	}

	// Separate Layer A system prompt and any previous <context_summary>/ack pair.
	var (
		systemMsg   *gateway.ChatMessage
		bodyStart   int
		prevSummary = result.SummaryText
	)
	if len(workingMsgs) > 0 && workingMsgs[0].Role == "system" {
		m0 := workingMsgs[0]
		systemMsg = &m0
		bodyStart = 1
	}
	nonSys := workingMsgs[bodyStart:]
	if len(nonSys) >= 2 && nonSys[0].Role == "user" && strings.HasPrefix(strings.TrimSpace(nonSys[0].Content), "<context_summary>") {
		if prevSummary == "" {
			prevSummary = unwrapContextSummaryTags(nonSys[0].Content)
		}
		if nonSys[1].Role == "assistant" {
			nonSys = nonSys[2:]
		} else {
			nonSys = nonSys[1:]
		}
	}

	sysTokens := 0
	if systemMsg != nil {
		sysTokens = EstimateMessageTokens(*systemMsg)
	}

	// Step 3a: split on atomic tool_use/tool_result boundaries (handles 800-step giant single turns).
	toCompact, toKeep, summaryBudget := SplitMessagesForCompaction(nonSys, sysTokens, windowBudget)
	if len(toCompact) == 0 {
		state.CompactionSuspended = true
		result.Suspended = true
		result.SkippedReason = "nothing_to_compact"
		return result, nil
	}

	// Step 2: stream compacted messages to BlobStore via io.Pipe (< 64 KiB peak RAM, 10 MiB cap).
	nextCheckpoint := state.CheckpointSeq + 1
	archiveRec, archiveErr := StreamArchiveToBlobStore(ctx, req.BlobStore, req.OrgID, scopeID, nextCheckpoint, toCompact)
	if archiveErr != nil {
		// Non-fatal degradation: keep going with compaction even if external BlobStore had a transient error,
		// omitting the broken archive URI rather than blocking compaction.
		archiveRec = CompactionArchiveRecord{Checkpoint: nextCheckpoint, MessageCount: len(toCompact)}
	} else if archiveRec.URI != "" && req.BlobStore != nil {
		state.ArchiveURIs = appendUniqueArchiveURIs(state.ArchiveURIs, archiveRec.URI)
	}

	// Step 3b: generate 4-section anchored iterative merge summary.
	draftSummary, usedLLM := generateAnchoredSummary(ctx, req, prevSummary, toCompact, summaryBudget)

	// Step 4: deterministic pure-Go regex Gap Audit + dropProven + gapBackstop.
	auditedSummary, gapReport := AuditAndBackfillGaps(draftSummary, toCompact)

	// Bound summary length so total post-compaction tokens always converge <= 50% of window
	// while keeping backfilled hard facts and constraints intact.
	auditedSummary = fitAnchoredSummaryToBudget(auditedSummary, summaryBudget)

	// Append deterministic <compaction_archives> index block (never left to LLM).
	if req.BlobStore != nil && archiveRec.URI != "" {
		auditedSummary = AppendCompactionArchiveIndex(auditedSummary, archiveRec)
	}

	// Reassemble: [Layer A system, Layer C <context_summary> + ack pair, kept atomic tail].
	rebuilt := make([]gateway.ChatMessage, 0, len(toKeep)+3)
	if systemMsg != nil {
		rebuilt = append(rebuilt, *systemMsg)
	}
	rebuilt = append(rebuilt, buildCompactionSummaryMessagePair(auditedSummary)...)
	rebuilt = append(rebuilt, toKeep...)

	rawAfter := EstimateMessagesTokens(rebuilt)
	calibratedAfter := CalibratedTokenEstimate(rawAfter, state.WireToEstimateRatio)

	// Step 5: convergence & anti-oscillation check (< 10% reduction or still > hard window limit -> suspend).
	minExpectedCeiling := int(float64(calibratedBefore) * (1.0 - CompactionMinReductionRatio))
	if calibratedAfter >= minExpectedCeiling || calibratedAfter > windowBudget {
		state.CompactionSuspended = true
	}

	state.CompactionEpoch++
	state.CheckpointSeq = nextCheckpoint
	state.LastCompactionStep = req.Step
	state.HasCompacted = true
	state.SummaryText = auditedSummary
	state.PendingFlush = true
	state.LastCompactedFingerprint = fingerprintMessages(rebuilt)

	return AnchoredCompactionResult{
		Compacted:         true,
		Suspended:         state.CompactionSuspended,
		Messages:          rebuilt,
		SummaryText:       auditedSummary,
		CompactedCount:    len(toCompact),
		TokensBefore:      calibratedBefore,
		TokensAfter:       calibratedAfter,
		Archive:           archiveRec,
		GapReport:         gapReport,
		UsedLLMSummarizer: usedLLM,
	}, nil
}

func runReadOnlyTailFallback(msgs []gateway.ChatMessage, windowBudget int, state *CompactionState) (AnchoredCompactionResult, error) {
	before := CalibratedTokenEstimate(EstimateMessagesTokens(msgs), state.WireToEstimateRatio)
	var systemMsg *gateway.ChatMessage
	nonSys := msgs
	if len(msgs) > 0 && msgs[0].Role == "system" {
		m0 := msgs[0]
		systemMsg = &m0
		nonSys = msgs[1:]
	}
	sysTokens := 0
	if systemMsg != nil {
		sysTokens = EstimateMessageTokens(*systemMsg)
	}
	toCompact, toKeep, _ := SplitMessagesForCompaction(nonSys, sysTokens, windowBudget)
	rebuilt := make([]gateway.ChatMessage, 0, len(toKeep)+1)
	if systemMsg != nil {
		rebuilt = append(rebuilt, *systemMsg)
	}
	rebuilt = append(rebuilt, toKeep...)
	after := CalibratedTokenEstimate(EstimateMessagesTokens(rebuilt), state.WireToEstimateRatio)
	state.LastCompactedFingerprint = fingerprintMessages(rebuilt)
	return AnchoredCompactionResult{
		Compacted:      len(toCompact) > 0,
		Messages:       rebuilt,
		CompactedCount: len(toCompact),
		TokensBefore:   before,
		TokensAfter:    after,
	}, nil
}

func generateAnchoredSummary(
	ctx context.Context,
	req AnchoredCompactionRequest,
	prevSummary string,
	toCompact []gateway.ChatMessage,
	summaryBudget int,
) (string, bool) {
	if req.Client != nil {
		var lease *memory.Lease
		admitted := true
		if req.Admission != nil {
			aCtx, aCancel := context.WithTimeout(ctx, DefaultCompactionAdmissionWait)
			l, err := req.Admission.Acquire(aCtx, memory.KindCompaction, memory.DefaultWeightCompactionMB)
			aCancel()
			if err != nil {
				admitted = false
			} else {
				lease = l
				defer lease.Release()
			}
		}
		if admitted {
			timeout := req.StreamTimeout
			if timeout <= 0 {
				timeout = DefaultCompactionStreamTimeout
			}
			sCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()

			promptMsgs := BuildAnchoredSummaryPrompt(prevSummary, toCompact)
			var streamed strings.Builder
			resp, err := req.Client.StreamChatCompletion(sCtx, gateway.ChatRequest{
				OrgID:           req.OrgID,
				SpaceID:         req.SpaceID,
				UserID:          req.UserID,
				ConversationID:  req.ConversationID,
				RunID:           req.RunID,
				ModelAlias:      req.ModelAlias,
				Messages:        promptMsgs,
				MaxTokens:       max(1024, summaryBudget),
				Source:          "compaction_summarizer",
				Stream:          true,
				ReasoningEffort: "none",
				DisableThinking: true,
			}, func(d gateway.ChatDelta) {
				if d.TextDelta != "" {
					streamed.WriteString(d.TextDelta)
				}
			})
			if err == nil {
				text := strings.TrimSpace(resp.Content)
				if text == "" {
					text = strings.TrimSpace(streamed.String())
				}
				if text != "" {
					return NormalizeAnchoredSummary(text), true
				}
			}
		}
	}

	return BuildDeterministicAnchoredSummary(prevSummary, toCompact), false
}

// BuildAnchoredSummaryPrompt constructs the streaming summarizer prompt enforcing the
// 4-section anchored iterative merge schema.
func BuildAnchoredSummaryPrompt(prevSummary string, toCompact []gateway.ChatMessage) []gateway.ChatMessage {
	sysPrompt := `You are a precision conversation state compactor. Output ONLY valid Markdown with these exact 4 H2 headings in order (no preamble, strip any scratchpad <analysis>):

## Active work
- **Original request:** <concise original user goal>
- **Done:** <completed items or None>
- **In progress:** <active step or None>
- **Not done (priority order):** <remaining tasks or None>
- **Promised, not yet delivered:** <commitments or None>
- **Waiting on:** <blockers/approvals or None>
- **First next action:** <immediate next step or None>
- **Hard facts (verbatim):** <verbatim backticked UUIDs, fdb:// URIs, file paths, exact error strings, table/key names, or None>

## Constraints
- "<verbatim user constraints in original language — NEVER paraphrase>"

## Decisions
- (user) or (agent) decisions, plus dead ends as: - ✗ <approach> — <reason> — don't retry

## Context
### <topic>
<domain context>`

	var userBuf strings.Builder
	if strings.TrimSpace(prevSummary) != "" {
		userBuf.WriteString("<existing_summary>\n")
		userBuf.WriteString(strings.TrimSpace(prevSummary))
		userBuf.WriteString("\n</existing_summary>\n\nUpdate and merge the following newly compacted messages into the anchored 4-section summary above. Preserve all active constraints, decisions, dead-ends, and verbatim hard facts.\n\n")
	} else {
		userBuf.WriteString("Compact the following conversation messages into the 4-section anchored summary.\n\n")
	}
	userBuf.WriteString("<messages_to_compact>\n")
	for i, m := range toCompact {
		fmt.Fprintf(&userBuf, "[%d %s]: %s\n", i+1, m.Role, truncateRunes(strings.TrimSpace(m.Content), 1200))
	}
	userBuf.WriteString("</messages_to_compact>")

	return []gateway.ChatMessage{
		{Role: "system", Content: sysPrompt},
		{Role: "user", Content: userBuf.String()},
	}
}

// BuildDeterministicAnchoredSummary builds a 4-section anchored summary deterministically in pure Go
// (merging onto prevSummary when present) without calling an external LLM.
func BuildDeterministicAnchoredSummary(prevSummary string, toCompact []gateway.ChatMessage) string {
	prevClean := stripCompactionArchivesBlock(unwrapContextSummaryTags(prevSummary))
	prevSections := parseAnchoredSections(prevClean)
	prevFields := parseActiveWorkFields(prevSections["active work"])

	origReq := strings.TrimSpace(prevFields["Original request:"])
	var (
		doneItems      []string
		inProgress     = strings.TrimSpace(prevFields["In progress:"])
		firstNext      = strings.TrimSpace(prevFields["First next action:"])
		contextLines   []string
		decisionsLines []string
	)
	if prevDone := strings.TrimSpace(prevFields["Done:"]); prevDone != "" && !strings.EqualFold(prevDone, "None") {
		doneItems = append(doneItems, prevDone)
	}
	if prevDec := strings.TrimSpace(prevSections["decisions"]); prevDec != "" && prevDec != "- None" {
		decisionsLines = append(decisionsLines, prevDec)
	}
	if prevCtx := strings.TrimSpace(prevSections["context"]); prevCtx != "" && prevCtx != "- None" {
		contextLines = append(contextLines, prevCtx)
	}

	toolSteps := 0
	for _, m := range toCompact {
		body := strings.TrimSpace(stripEnvelopeXMLTags(m.Content))
		if body == "" {
			continue
		}
		switch m.Role {
		case "user":
			if origReq == "" || strings.EqualFold(origReq, "None") {
				origReq = truncateRunes(singleLine(body), 240)
			}
			inProgress = truncateRunes(singleLine(body), 180)
		case "assistant":
			if len(m.ToolCalls) > 0 {
				toolSteps += len(m.ToolCalls)
			} else if len(contextLines) < 8 {
				contextLines = append(contextLines, "- "+truncateRunes(singleLine(body), 200))
			}
		case "tool":
			toolSteps++
		}
	}
	if toolSteps > 0 {
		doneItems = append(doneItems, fmt.Sprintf("Executed %d tool step(s) archived to BlobStore", toolSteps))
	}
	if origReq == "" {
		origReq = "None"
	}
	doneStr := "None"
	if len(doneItems) > 0 {
		doneStr = strings.Join(doneItems, "; ")
	}
	if inProgress == "" {
		inProgress = "None"
	}
	if firstNext == "" {
		firstNext = "Continue from latest retained tail messages"
	}

	hardFacts := strings.TrimSpace(prevFields["Hard facts (verbatim):"])
	if hardFacts == "" {
		hardFacts = "None"
	}

	constraints := strings.TrimSpace(prevSections["constraints"])
	if constraints == "" {
		constraints = "- None"
	}

	decisions := "- None"
	if len(decisionsLines) > 0 {
		decisions = strings.Join(decisionsLines, "\n")
	}

	ctxSection := "### Conversation summary\n- None"
	if len(contextLines) > 0 {
		if strings.HasPrefix(strings.TrimSpace(contextLines[0]), "### ") {
			ctxSection = strings.Join(contextLines, "\n")
		} else {
			ctxSection = "### Conversation summary\n" + strings.Join(contextLines, "\n")
		}
	}

	raw := fmt.Sprintf(`## Active work
- **Original request:** %s
- **Done:** %s
- **In progress:** %s
- **Not done (priority order):** %s
- **Promised, not yet delivered:** %s
- **Waiting on:** %s
- **First next action:** %s
- **Hard facts (verbatim):** %s

## Constraints
%s

## Decisions
%s

## Context
%s`,
		origReq,
		doneStr,
		inProgress,
		defaultIfEmpty(strings.TrimSpace(prevFields["Not done (priority order):"]), "None"),
		defaultIfEmpty(strings.TrimSpace(prevFields["Promised, not yet delivered:"]), "None"),
		defaultIfEmpty(strings.TrimSpace(prevFields["Waiting on:"]), "None"),
		firstNext,
		hardFacts,
		constraints,
		decisions,
		ctxSection,
	)

	// Preserve existing archive block if present in prevSummary.
	if prevArchives := extractCompactionArchivesBlock(prevSummary); prevArchives != "" {
		raw += "\n\n" + prevArchives
	}
	return NormalizeAnchoredSummary(raw)
}

func fitAnchoredSummaryToBudget(summary string, budgetTokens int) string {
	if budgetTokens <= 0 || EstimateTokens(summary) <= budgetTokens {
		return summary
	}
	// Trim only the ## Context section first so ## Active work (including Hard facts),
	// ## Constraints, and ## Decisions are never truncated.
	sections := parseAnchoredSections(stripCompactionArchivesBlock(summary))
	archives := extractCompactionArchivesBlock(summary)
	ctxText := sections["context"]
	if ctxText != "" && ctxText != "- None" {
		excess := EstimateTokens(summary) - budgetTokens
		ctxRunes := []rune(ctxText)
		targetRunes := len(ctxRunes) - excess*2
		if targetRunes < 80 {
			sections["context"] = "### Summary\n- Earlier prose trimmed to preserve hard facts and constraints; inspect compaction archive for full text."
		} else {
			sections["context"] = string(ctxRunes[:targetRunes]) + "…"
		}
		var sb strings.Builder
		sb.WriteString("## Active work\n")
		sb.WriteString(sections["active work"])
		sb.WriteString("\n\n## Constraints\n")
		sb.WriteString(defaultIfEmpty(sections["constraints"], "- None"))
		sb.WriteString("\n\n## Decisions\n")
		sb.WriteString(defaultIfEmpty(sections["decisions"], "- None"))
		sb.WriteString("\n\n## Context\n")
		sb.WriteString(sections["context"])
		if archives != "" {
			sb.WriteString("\n\n")
			sb.WriteString(archives)
		}
		return NormalizeAnchoredSummary(sb.String())
	}
	return summary
}

