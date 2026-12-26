package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/fdbase/fdbase/server/internal/core/gateway"
	"github.com/fdbase/fdbase/server/internal/platform/drivers"
)

type spyCompactionStore struct {
	mu          sync.Mutex
	latestSeq   int64
	persisted   []CompactionPersistInput
	rejectedSeq int
}

func (s *spyCompactionStore) UpdateConversationSummary(_ context.Context, id, summaryText string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.persisted = append(s.persisted, CompactionPersistInput{
		ConversationID: id,
		SummaryText:    summaryText,
	})
	return nil
}

func (s *spyCompactionStore) PersistCompactionStateOnlyIfLast(_ context.Context, in CompactionPersistInput) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.latestSeq > 0 && in.ExpectedLastMessageSeq < s.latestSeq {
		s.rejectedSeq++
		return false, nil
	}
	s.persisted = append(s.persisted, in)
	return true, nil
}

type fakeSummaryClient struct {
	mu       sync.Mutex
	requests []gateway.ChatRequest
	reply    string
}

func (f *fakeSummaryClient) StreamChatCompletion(_ context.Context, req gateway.ChatRequest, onDelta func(gateway.ChatDelta)) (gateway.ChatResponse, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	reply := f.reply
	f.mu.Unlock()
	if onDelta != nil && reply != "" {
		onDelta(gateway.ChatDelta{TextDelta: reply})
	}
	return gateway.ChatResponse{Content: reply}, nil
}

// G-P1-04 (1/5): 800-step giant single user turn splits cleanly on tool_use/tool_result boundaries,
// streams archive via io.Pipe to BlobStore, indexes <compaction_archives>, and converges <= 50% window.
func TestCompaction_800StepGiantSingleTurnConvergesUnderHalfWindow(t *testing.T) {
	blobs, err := drivers.NewLocalCASBlobStore(filepath.Join(t.TempDir(), "blobs"))
	if err != nil {
		t.Fatalf("NewLocalCASBlobStore: %v", err)
	}
	defer blobs.Close()

	const windowBudget = 16000
	msgs := make([]gateway.ChatMessage, 0, 2+800*2)
	msgs = append(msgs,
		gateway.ChatMessage{Role: "system", Content: "Static system prompt for FDBase agent."},
		gateway.ChatMessage{Role: "user", Content: "Audit all 800 ledger partitions for org `org-audit-99` and file `fdb://fin/file/reports/q4-ledger.pdf`. 禁止跳过差异对账。"},
	)
	for i := 1; i <= 800; i++ {
		callID := fmt.Sprintf("call_step_%04d", i)
		msgs = append(msgs,
			gateway.ChatMessage{
				Role: "assistant",
				ToolCalls: []gateway.ChatToolCall{{
					ID:   callID,
					Type: "function",
					Function: gateway.ChatToolFunctionCall{
						Name:      "table_query",
						Arguments: fmt.Sprintf(`{"partition":%d,"limit":50}`, i),
					},
				}},
			},
			gateway.ChatMessage{
				Role:       "tool",
				ToolCallID: callID,
				Name:       "table_query",
				Content:    fmt.Sprintf("partition=%d rows=50 checksum=chk_%04d status=ok detail=%s", i, i, strings.Repeat("audit_row_data ", 12)),
			},
		)
	}

	state := NewCompactionState()
	res, err := RunAnchoredCompaction(context.Background(), AnchoredCompactionRequest{
		OrgID:          "org-audit-99",
		ConversationID: "conv-800-steps",
		RunID:          "run-800",
		Step:           800,
		WindowBudget:   windowBudget,
		Messages:       msgs,
		State:          &state,
		BlobStore:      blobs,
	})
	if err != nil {
		t.Fatalf("RunAnchoredCompaction: %v", err)
	}
	if !res.Compacted {
		t.Fatalf("expected 800-step turn to compact; skipped=%q", res.SkippedReason)
	}
	if res.TokensAfter > windowBudget/2 {
		t.Fatalf("800-step single turn failed <= 50%% window convergence: after=%d > halfWindow=%d (before=%d)",
			res.TokensAfter, windowBudget/2, res.TokensBefore)
	}

	// Verify Layer A system prompt was NEVER polluted with summary text.
	if res.Messages[0].Role != "system" || strings.Contains(res.Messages[0].Content, "<context_summary>") {
		t.Fatalf("system prompt must remain untouched, got: %q", res.Messages[0].Content)
	}
	// Verify compacted summary is placed as first user/assistant pair in Layer C.
	if len(res.Messages) < 3 || res.Messages[1].Role != "user" || !strings.HasPrefix(res.Messages[1].Content, "<context_summary>") {
		t.Fatalf("expected <context_summary> as first Layer C user message, got role=%q", res.Messages[1].Role)
	}
	if res.Messages[2].Role != "assistant" || res.Messages[2].Content != CompactionAckAssistantText {
		t.Fatalf("expected canonical ack assistant message, got %+v", res.Messages[2])
	}

	// Verify zero orphaned tool_result or tool_use blocks after intra-turn split.
	for i := 3; i < len(res.Messages); i++ {
		if res.Messages[i].Role == "tool" {
			if i == 3 || (res.Messages[i-1].Role != "assistant" && res.Messages[i-1].Role != "tool") {
				t.Fatalf("orphaned tool message at index %d: prev=%+v cur=%+v", i, res.Messages[i-1], res.Messages[i])
			}
		}
	}

	// Verify streaming io.Pipe archive persisted to BlobStore and is readable via read_compaction_archive.
	wantKey := "compaction/org-audit-99/conv-800-steps/checkpoint-1.md"
	if res.Archive.Key != wantKey || res.Archive.URI != "fdb://blob/"+wantKey {
		t.Fatalf("unexpected archive record: %+v", res.Archive)
	}
	if !strings.Contains(res.SummaryText, "<compaction_archives>") || !strings.Contains(res.SummaryText, res.Archive.URI) {
		t.Fatalf("summary missing deterministic <compaction_archives> index:\n%s", res.SummaryText)
	}

	readArgs, _ := json.Marshal(map[string]any{
		"uri":    res.Archive.URI,
		"offset": 0,
		"limit":  4096,
	})
	toolRes, err := ExecuteReadCompactionArchive(context.Background(), blobs, "org-audit-99", readArgs)
	if err != nil || toolRes.IsError {
		t.Fatalf("read_compaction_archive failed: err=%v res=%+v", err, toolRes)
	}
	if !strings.Contains(toolRes.Content, "call_step_0001") {
		t.Fatalf("expected archived transcript to contain earliest step call_step_0001, got: %q", truncateRunes(toolRes.Content, 300))
	}

	// Cross-tenant isolation check: another org MUST be denied reading this archive.
	deniedRes, err := ExecuteReadCompactionArchive(context.Background(), blobs, "org-other", readArgs)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !deniedRes.IsError || !strings.Contains(deniedRes.Content, "access denied") {
		t.Fatalf("expected cross-tenant archive read denial, got: %+v", deniedRes)
	}
}

// G-P1-04 (2/5): Consecutive 2 sends trigger 0 duplicate compactions, <10% reduction suspends
// compaction until next user message, and wireToEstimateRatio calibrates within [1.0, 3.0].
func TestCompaction_AntiOscillationAndWireRatioCalibration(t *testing.T) {
	// 1. wireToEstimateRatio calibration tests.
	if got := CalibrateWireToEstimateRatio(1.0, 5000, 12000); got != 1.0 {
		t.Fatalf("expected ratio unchanged below 8000 estimated tokens, got %v", got)
	}
	if got := CalibrateWireToEstimateRatio(1.0, 10000, 18000); got != 1.8 {
		t.Fatalf("expected ratio 1.8, got %v", got)
	}
	if got := CalibrateWireToEstimateRatio(1.0, 10000, 5000); got != 1.0 {
		t.Fatalf("expected ratio clamped to floor 1.0, got %v", got)
	}
	if got := CalibrateWireToEstimateRatio(1.0, 10000, 50000); got != 3.0 {
		t.Fatalf("expected ratio clamped to ceiling 3.0, got %v", got)
	}

	// 2. Consecutive 2 sends after compaction -> 0 duplicate compactions.
	msgs := []gateway.ChatMessage{{Role: "system", Content: "Static system."}}
	for i := 1; i <= 20; i++ {
		msgs = append(msgs,
			gateway.ChatMessage{Role: "user", Content: fmt.Sprintf("Turn %d: %s", i, strings.Repeat("discussion payload ", 40))},
			gateway.ChatMessage{Role: "assistant", Content: fmt.Sprintf("Reply %d: %s", i, strings.Repeat("analysis payload ", 40))},
		)
	}

	state := NewCompactionState()
	res1, err := RunAnchoredCompaction(context.Background(), AnchoredCompactionRequest{
		OrgID:          "org-1",
		ConversationID: "conv-osc",
		Step:           0,
		WindowBudget:   3000,
		Messages:       msgs,
		State:          &state,
	})
	if err != nil || !res1.Compacted {
		t.Fatalf("expected initial compaction, compacted=%v err=%v", res1.Compacted, err)
	}

	// Send #1 immediately after compaction (step 1, < MIN_STEPS_BETWEEN_COMPACTIONS=2): 0 duplicate compaction.
	res2, err := RunAnchoredCompaction(context.Background(), AnchoredCompactionRequest{
		OrgID:          "org-1",
		ConversationID: "conv-osc",
		Step:           1,
		WindowBudget:   3000,
		Messages:       res1.Messages,
		State:          &state,
	})
	if err != nil || res2.Compacted {
		t.Fatalf("expected 0 duplicate compaction on consecutive send 1, compacted=%v err=%v", res2.Compacted, err)
	}

	// Send #2 (even at step 3 with same compacted history): 0 duplicate compaction.
	res3, err := RunAnchoredCompaction(context.Background(), AnchoredCompactionRequest{
		OrgID:          "org-1",
		ConversationID: "conv-osc",
		Step:           3,
		WindowBudget:   3000,
		Messages:       res1.Messages,
		State:          &state,
	})
	if err != nil || res3.Compacted {
		t.Fatalf("expected 0 duplicate compaction on consecutive send 2, compacted=%v err=%v", res3.Compacted, err)
	}

	// 3. <10% reduction triggers CompactionSuspended=true until OnNewUserMessage().
	tinyState := NewCompactionState()
	tinyMsgs := []gateway.ChatMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "tiny request 1"},
		{Role: "assistant", Content: "tiny reply 1"},
		{Role: "user", Content: "tiny request 2"},
	}
	resSusp, err := RunAnchoredCompaction(context.Background(), AnchoredCompactionRequest{
		OrgID:          "org-1",
		ConversationID: "conv-susp",
		Step:           0,
		WindowBudget:   2000,
		Force:          true,
		Messages:       tinyMsgs,
		State:          &tinyState,
	})
	if err != nil {
		t.Fatalf("RunAnchoredCompaction: %v", err)
	}
	if !tinyState.CompactionSuspended || !resSusp.Suspended {
		t.Fatalf("expected CompactionSuspended=true when reduction < 10%% (before=%d after=%d)", resSusp.TokensBefore, resSusp.TokensAfter)
	}
	// While suspended, non-forced compaction must skip.
	resSkipped, err := RunAnchoredCompaction(context.Background(), AnchoredCompactionRequest{
		OrgID:          "org-1",
		ConversationID: "conv-susp",
		Step:           5,
		WindowBudget:   2000,
		Messages:       msgs,
		State:          &tinyState,
	})
	if err != nil || resSkipped.Compacted || resSkipped.SkippedReason != "compaction_suspended" {
		t.Fatalf("expected skip while CompactionSuspended=true, got %+v", resSkipped)
	}
	// New user message clears suspension.
	tinyState.OnNewUserMessage()
	if tinyState.CompactionSuspended {
		t.Fatal("expected OnNewUserMessage to clear CompactionSuspended")
	}
}

// G-P1-04 (3/5): All 5 exit paths (completed / aborted / watchdog / error / steer) flush
// staged compaction with OnlyIfLast optimistic concurrency and 100% release the compaction lock.
func TestCompaction_FiveExitPathsFlushAndUnlockOnlyIfLast(t *testing.T) {
	locks := NewCompactionLockManager()
	exitPaths := []string{
		CompactionExitCompleted,
		CompactionExitAborted,
		CompactionExitWatchdog,
		CompactionExitError,
		CompactionExitSteer,
	}

	for i, ep := range exitPaths {
		t.Run(ep, func(t *testing.T) {
			store := &spyCompactionStore{latestSeq: 10}
			convID := fmt.Sprintf("conv-exit-%d", i)
			runID := fmt.Sprintf("run-exit-%d", i)

			ctx, cancel := context.WithCancel(context.Background())
			if ep == CompactionExitAborted || ep == CompactionExitWatchdog {
				// Simulate an already-cancelled / timed-out run context before defer runs.
				cancel()
			} else {
				defer cancel()
			}

			func() {
				guard := NewCompactionExitGuard(locks, store, convID, runID, 10)
				if !guard.AcquireLock() {
					t.Fatalf("expected lock acquisition for %s", convID)
				}
				if !locks.IsLocked(convID) {
					t.Fatalf("expected lock held during turn for %s", convID)
				}
				// Concurrent second run on same conversation MUST NOT steal lock.
				if locks.TryLock(convID, "other-run") {
					t.Fatalf("expected concurrent lock attempt to fail while %s holds lock", runID)
				}
				defer func() {
					applied, err := guard.FlushAndUnlock(ctx)
					if err != nil || !applied {
						t.Errorf("exit path %s: expected flush applied=true err=nil, got applied=%v err=%v", ep, applied, err)
					}
				}()

				guard.StageCompaction(CompactionState{
					SummaryText:               "## Active work\n- **Original request:** path=" + ep,
					CompactionEpoch:           1,
					ToolOutputsClearedThrough: "call_42",
					ArchiveURIs:               []string{"fdb://blob/compaction/org/conv/checkpoint-1.md"},
				})
				guard.MarkExitPath(ep)
			}()

			if locks.IsLocked(convID) {
				t.Fatalf("exit path %s leaked compaction lock for %s", ep, convID)
			}
			store.mu.Lock()
			n := len(store.persisted)
			var last CompactionPersistInput
			if n > 0 {
				last = store.persisted[n-1]
			}
			store.mu.Unlock()
			if n != 1 || last.ExitPath != ep || last.CompactionEpoch != 1 {
				t.Fatalf("exit path %s: unexpected persisted state count=%d last=%+v", ep, n, last)
			}
		})
	}

	if got := locks.ActiveLockCount(); got != 0 {
		t.Fatalf("expected 0 active compaction locks after all 5 exit paths, got %d", got)
	}

	// Verify OnlyIfLast optimistic concurrency rejects stale compaction overwrite when a newer user message arrived.
	staleStore := &spyCompactionStore{latestSeq: 25}
	staleGuard := NewCompactionExitGuard(locks, staleStore, "conv-stale", "run-stale", 20)
	staleGuard.AcquireLock()
	staleGuard.StageCompaction(CompactionState{SummaryText: "stale summary", CompactionEpoch: 1})
	staleGuard.MarkExitPath(CompactionExitSteer)
	applied, err := staleGuard.FlushAndUnlock(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if applied {
		t.Fatal("expected OnlyIfLast to reject stale compaction flush when latestSeq=25 > expectedSeq=20")
	}
	if staleStore.rejectedSeq != 1 || len(staleStore.persisted) != 0 {
		t.Fatalf("expected 1 rejected write and 0 persisted, got rejected=%d persisted=%d", staleStore.rejectedSeq, len(staleStore.persisted))
	}
	if locks.IsLocked("conv-stale") {
		t.Fatal("expected lock released even when OnlyIfLast rejects stale flush")
	}

	// Verify exit path classifier covers all 5 paths.
	if ClassifyCompactionExitPath(nil, false) != CompactionExitCompleted {
		t.Fatal("nil error must classify as completed")
	}
	if ClassifyCompactionExitPath(nil, true) != CompactionExitSteer {
		t.Fatal("steered must classify as steer")
	}
	if ClassifyCompactionExitPath(context.Canceled, false) != CompactionExitAborted {
		t.Fatal("context.Canceled must classify as aborted")
	}
	if ClassifyCompactionExitPath(errors.New("stream inactivity timeout"), false) != CompactionExitWatchdog {
		t.Fatal("watchdog timeout must classify as watchdog")
	}
	if ClassifyCompactionExitPath(errors.New("upstream 500"), false) != CompactionExitError {
		t.Fatal("generic error must classify as error")
	}
}

// G-P1-04 (4/5): 24 preset hard facts retain >= 95% (critical IDs 100%) via pure-Go regex Gap Audit
// and gapBackstop, even when the LLM summarizer emits a lossy draft with <analysis> scratchpad.
func TestCompaction_24HardFactsRetentionAbove95PercentAndDropProven(t *testing.T) {
	// 24 distinct hard facts: 6 UUIDs, 6 fdb:// URIs, 4 file paths, 4 exact backtick/error IDs, 4 constraints.
	hardFacts := []string{
		// 6 UUIDs (critical IDs)
		"11111111-2222-4333-8444-555555555501",
		"11111111-2222-4333-8444-555555555502",
		"11111111-2222-4333-8444-555555555503",
		"11111111-2222-4333-8444-555555555504",
		"11111111-2222-4333-8444-555555555505",
		"11111111-2222-4333-8444-555555555506",
		// 6 fdb:// URIs (critical IDs)
		"fdb://finance/file/contracts/2026-q4.pdf",
		"fdb://finance/table/invoices",
		"fdb://finance/record/invoices/inv-9001",
		"fdb://eng/file/docs/adr/ADR-0017.md",
		"fdb://ops/project/migration-wave-2",
		"fdb://legal/file/policies/retention.md",
		// 4 file paths
		"server/internal/runtime/agent/compaction_anchored.go",
		"server/internal/runtime/agent/thinking_ledger.go",
		"server/internal/runtime/agent/turn_context.go",
		"server/internal/runtime/agent/active_tools.go",
		// 4 exact backtick / structured codes
		"ERR_LEDGER_EPOCH_MISMATCH",
		"PM-470",
		"FDBASE_AGENT_ANCHORED_COMPACTION",
		"toolOutputsClearedThrough",
		// 4 verbatim user constraints (Chinese + English)
		"不要修改任何 PostgreSQL 表结构或迁移文件",
		"禁止将压缩摘要静默写回 Space MEMORY.md",
		"Never drop active UUID identifiers during compaction",
		"Always keep original language verbatim for constraints",
	}
	if len(hardFacts) != 24 {
		t.Fatalf("expected 24 hard facts, got %d", len(hardFacts))
	}

	msgs := []gateway.ChatMessage{
		{Role: "system", Content: "Static system prompt."},
		{
			Role: "user",
			Content: fmt.Sprintf(
				"Please process records %s, %s, %s and docs %s, %s, %s. Check files %s and %s. Error code `%s` (`%s`). 不要修改任何 PostgreSQL 表结构或迁移文件。禁止将压缩摘要静默写回 Space MEMORY.md。",
				hardFacts[0], hardFacts[1], hardFacts[2],
				hardFacts[6], hardFacts[7], hardFacts[8],
				hardFacts[12], hardFacts[13],
				hardFacts[16], hardFacts[17],
			),
		},
		{
			Role: "assistant",
			Content: fmt.Sprintf(
				"Investigated %s, %s, %s with references %s, %s, %s across %s and %s. Flag `%s` and cursor `%s`. Old obsolete token `legacy_v0_flag` noted. %s",
				hardFacts[3], hardFacts[4], hardFacts[5],
				hardFacts[9], hardFacts[10], hardFacts[11],
				hardFacts[14], hardFacts[15],
				hardFacts[18], hardFacts[19],
				strings.Repeat("detailed log context ", 80),
			),
		},
		{
			Role:    "user",
			Content: "Never drop active UUID identifiers during compaction. Always keep original language verbatim for constraints. " + strings.Repeat("additional requirement context ", 140),
		},
		{
			Role:    "assistant",
			Content: "Acknowledged, continuing analysis.",
		},
		{
			Role:    "user",
			Content: "Now finalize the summary and move to next step.",
		},
	}

	// Simulate a deliberately lossy LLM summarizer that wraps <analysis> scratchpad and drops 22 of 24 facts,
	// while marking `legacy_v0_flag` as superseded (dropProven).
	llmClient := &fakeSummaryClient{
		reply: `<analysis>Internal chain of thought that MUST be stripped from final output.</analysis>
## Active work
- **Original request:** Process finance records and contracts.
- **Done:** Replaced legacy_v0_flag (superseded by new pipeline).
- **In progress:** Reviewing final checks.
- **Not done (priority order):** Final verification.
- **Promised, not yet delivered:** None
- **Waiting on:** None
- **First next action:** Continue checks.
- **Hard facts (verbatim):** ` + "`" + hardFacts[0] + "`" + `

## Constraints
- None

## Decisions
- (agent) Use 4-section anchored summary.
- ✗ 180-char truncation — loses critical IDs — don't retry

## Context
### Overview
Finance and runtime compaction verification.`,
	}

	state := NewCompactionState()
	res, err := RunAnchoredCompaction(context.Background(), AnchoredCompactionRequest{
		OrgID:          "org-gap",
		ConversationID: "conv-gap",
		Step:           0,
		WindowBudget:   2000,
		Force:          true,
		Messages:       msgs,
		State:          &state,
		Client:         llmClient,
	})
	if err != nil || !res.Compacted {
		t.Fatalf("expected anchored compaction to succeed, compacted=%v err=%v", res.Compacted, err)
	}
	if !res.UsedLLMSummarizer {
		t.Fatal("expected LLM summarizer to be called")
	}

	// Verify summarizer locked ReasoningEffort="none", DisableThinking=true, Stream=true.
	if len(llmClient.requests) != 1 {
		t.Fatalf("expected 1 summarizer call, got %d", len(llmClient.requests))
	}
	sReq := llmClient.requests[0]
	if sReq.ReasoningEffort != "none" || !sReq.DisableThinking || !sReq.Stream {
		t.Fatalf("summarizer request must enforce ReasoningEffort=none, DisableThinking=true, Stream=true; got %+v", sReq)
	}

	// Verify <analysis> scratchpad was stripped.
	if strings.Contains(res.SummaryText, "<analysis>") || strings.Contains(res.SummaryText, "Internal chain of thought") {
		t.Fatalf("<analysis> scratchpad leaked into summary:\n%s", res.SummaryText)
	}

	// Verify all 4 required H2 headings and all 8 mandatory Active work fields exist in order.
	for _, heading := range []string{"## Active work", "## Constraints", "## Decisions", "## Context"} {
		if !strings.Contains(res.SummaryText, heading) {
			t.Fatalf("missing required heading %q in summary:\n%s", heading, res.SummaryText)
		}
	}
	for _, field := range anchoredFieldsOrder {
		if !strings.Contains(res.SummaryText, "- **"+field+"**") {
			t.Fatalf("missing required Active work field %q in summary:\n%s", field, res.SummaryText)
		}
	}

	// Verify >= 95% hard facts retained and 100% critical IDs retained!
	retained := 0
	for idx, fact := range hardFacts {
		if strings.Contains(res.SummaryText, fact) {
			retained++
		} else if idx < 20 {
			t.Errorf("critical hard fact #%d missing from summary: %q", idx, fact)
		}
	}
	rate := float64(retained) / float64(len(hardFacts))
	if rate < 0.95 {
		t.Fatalf("hard fact retention %.2f%% (%d/%d) below 95%% threshold!\nSummary:\n%s",
			rate*100, retained, len(hardFacts), res.SummaryText)
	}

	// Verify dropProven filtered out `legacy_v0_flag` (it was in Done as superseded, so NOT backfilled to Hard facts).
	hardFactsLine := ""
	for _, line := range strings.Split(res.SummaryText, "\n") {
		if strings.HasPrefix(line, "- **Hard facts (verbatim):**") {
			hardFactsLine = line
			break
		}
	}
	if strings.Contains(hardFactsLine, "legacy_v0_flag") {
		t.Fatalf("expected dropProven to omit superseded token `legacy_v0_flag` from Hard facts line: %s", hardFactsLine)
	}
}

// G-P1-04 (5/5): Step 1 symmetric >32 KiB CAS spill, toolOutputsClearedThrough cursor replay,
// and FDBASE_AGENT_ANCHORED_COMPACTION=0 rollback mode.
func TestCompaction_Step1SymmetricSpillClearOutputsAndRollbackSwitch(t *testing.T) {
	blobs, err := drivers.NewLocalCASBlobStore(filepath.Join(t.TempDir(), "cas"))
	if err != nil {
		t.Fatalf("NewLocalCASBlobStore: %v", err)
	}
	defer blobs.Close()

	// 1. Symmetric > 32 KiB tool output spill.
	bigOutput := "HEAD_MARKER_" + strings.Repeat("0123456789abcdef", 3000) + "_TAIL_MARKER"
	spill := SpillLargeToolOutput(context.Background(), blobs, "org-spill", "table_query", "call-big-1", bigOutput)
	if !spill.Spilled || spill.CASRef == "" {
		t.Fatalf("expected >32 KiB output to spill to CAS, got %+v", spill)
	}
	if len(spill.Content) > MaxInlineToolOutputBytes {
		t.Fatalf("spilled preview exceeds 32 KiB: %d", len(spill.Content))
	}
	if !strings.Contains(spill.Content, "HEAD_MARKER_") || !strings.Contains(spill.Content, "_TAIL_MARKER") || !strings.Contains(spill.Content, spill.CASRef) {
		t.Fatalf("spilled preview missing head/tail/cas_ref")
	}
	// Verify full content stored in BlobStore is readable via read_compaction_archive.
	readArgs, _ := json.Marshal(map[string]any{"uri": spill.CASRef, "offset": 0, "limit": 64})
	got, err := ExecuteReadCompactionArchive(context.Background(), blobs, "org-spill", readArgs)
	if err != nil || got.IsError || !strings.HasPrefix(got.Content, "HEAD_MARKER_") {
		t.Fatalf("expected spilled CAS object readable via read_compaction_archive, got err=%v res=%+v", err, got)
	}

	// 2. Step 1 ClearOldToolOutputs protects newest 3 results and clears older >=600 chars saving >=8,000 tokens.
	msgs := []gateway.ChatMessage{{Role: "system", Content: "sys"}, {Role: "user", Content: "go"}}
	for i := 1; i <= 10; i++ {
		cid := fmt.Sprintf("call_%02d", i)
		msgs = append(msgs,
			gateway.ChatMessage{Role: "assistant", ToolCalls: []gateway.ChatToolCall{{ID: cid, Type: "function", Function: gateway.ChatToolFunctionCall{Name: "kb_read", Arguments: "{}"}}}},
			gateway.ChatMessage{Role: "tool", ToolCallID: cid, Name: "kb_read", Content: fmt.Sprintf("OUTPUT_%02d: %s", i, strings.Repeat("document body chunk ", 300))},
		)
	}
	cleared := ClearOldToolOutputs(context.Background(), blobs, "org-spill", "conv-clear", msgs, "")
	if cleared.ClearedCount != 7 {
		t.Fatalf("expected 7 older tool outputs cleared (protecting latest 3), got %d", cleared.ClearedCount)
	}
	if cleared.ClearedThroughCallID != "call_07" {
		t.Fatalf("expected toolOutputsClearedThrough=call_07, got %q", cleared.ClearedThroughCallID)
	}
	if cleared.SavedTokens < MinClearableToolSavingsTokens {
		t.Fatalf("expected >= %d saved tokens, got %d", MinClearableToolSavingsTokens, cleared.SavedTokens)
	}
	// Verify newest 3 tool outputs (call_08, call_09, call_10) are untouched.
	for _, m := range cleared.Messages {
		if m.Role == "tool" && (m.ToolCallID == "call_08" || m.ToolCallID == "call_09" || m.ToolCallID == "call_10") {
			if strings.HasPrefix(m.Content, "[tool output cleared") {
				t.Fatalf("protected recent tool output %s was cleared!", m.ToolCallID)
			}
		}
	}
	// Verify deterministic cursor replay produces identical bytes.
	replayed := ClearOldToolOutputs(context.Background(), blobs, "org-spill", "conv-clear", msgs, cleared.ClearedThroughCallID)
	for i := range cleared.Messages {
		if cleared.Messages[i].Content != replayed.Messages[i].Content {
			t.Fatalf("cursor replay byte mismatch at index %d", i)
		}
	}

	// 3. Rollback escape hatch FDBASE_AGENT_ANCHORED_COMPACTION=0 skips LLM summarizer.
	t.Setenv(EnvAnchoredCompaction, "0")
	spyLLM := &fakeSummaryClient{reply: "should not be called"}
	rbState := NewCompactionState()
	rbRes, err := RunAnchoredCompaction(context.Background(), AnchoredCompactionRequest{
		OrgID:          "org-spill",
		ConversationID: "conv-rb",
		Step:           0,
		WindowBudget:   2000,
		Force:          true,
		Messages:       msgs,
		State:          &rbState,
		Client:         spyLLM,
	})
	if err != nil || !rbRes.Compacted {
		t.Fatalf("expected rollback tail truncation to succeed, compacted=%v err=%v", rbRes.Compacted, err)
	}
	if len(spyLLM.requests) != 0 {
		t.Fatalf("expected 0 LLM summarizer calls under FDBASE_AGENT_ANCHORED_COMPACTION=0, got %d", len(spyLLM.requests))
	}
}
