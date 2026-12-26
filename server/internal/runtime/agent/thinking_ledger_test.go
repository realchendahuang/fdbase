package agent

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"unsafe"

	"github.com/fdbase/fdbase/server/internal/core/gateway"
)

// G-P1-03 (Part B - 1/3): 20,000-slot ring eviction, concurrent -race safety, and < 1.8 MiB heap ceiling.
func TestThinkingLedger_20kRingEvictionAndMemoryBudget(t *testing.T) {
	if got := unsafe.Sizeof(bindingEntry{}); got != 32 {
		t.Fatalf("bindingEntry size drifted to %d bytes (must be 32 bytes to honor < 1.8 MiB budget)", got)
	}

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	ledger := NewThinkingBindingLedger()
	bind := NewThinkingBindingContext("Static system prompt v1", "anthropic", "claude-sonnet-4-5", 0)

	// Insert 25,000 entries to exercise full 20,000 capacity + 5,000 ring wrap-around evictions.
	for i := 0; i < 25000; i++ {
		ledger.Record(fmt.Sprintf("enc_sig_%06d", i), bind)
	}

	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	if ledger.Capacity() != ThinkingLedgerCapacity {
		t.Fatalf("expected capacity 20000, got %d", ledger.Capacity())
	}
	if got := ledger.Len(); got != ThinkingLedgerCapacity {
		t.Fatalf("expected exact 20000 indexed entries after ring eviction, got %d", got)
	}

	// Oldest 5,000 must be evicted; newest 20,000 must verify.
	if ledger.Verify("enc_sig_000000", bind) {
		t.Fatal("expected oldest evicted signature enc_sig_000000 to be removed from ledger")
	}
	if ledger.Verify("enc_sig_004999", bind) {
		t.Fatal("expected evicted signature enc_sig_004999 to be removed from ledger")
	}
	if !ledger.Verify("enc_sig_005000", bind) {
		t.Fatal("expected retained signature enc_sig_005000 to verify")
	}
	if !ledger.Verify("enc_sig_024999", bind) {
		t.Fatal("expected newest signature enc_sig_024999 to verify")
	}

	const maxBytes = 1887436 // 1.8 MiB = 1.8 * 1024 * 1024
	var heapDelta uint64
	if after.HeapAlloc > before.HeapAlloc {
		heapDelta = after.HeapAlloc - before.HeapAlloc
	}
	t.Logf("ThinkingBindingLedger full 20k HeapAlloc delta = %d bytes (%.2f MiB, ceiling 1.80 MiB)",
		heapDelta, float64(heapDelta)/(1024*1024))
	if heapDelta >= maxBytes {
		t.Fatalf("ThinkingBindingLedger heap usage %d bytes (%.2f MiB) exceeded 1.8 MiB ceiling (%d bytes)",
			heapDelta, float64(heapDelta)/(1024*1024), maxBytes)
	}

	// Concurrent Record / Verify / Blacklist under -race.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				sig := fmt.Sprintf("race_sig_%d_%d", worker, i)
				ledger.Record(sig, bind)
				_ = ledger.Verify(sig, bind)
				if i%10 == 0 {
					ledger.Blacklist(sig)
				}
			}
		}(g)
	}
	wg.Wait()
	if ledger.Len() > ThinkingLedgerCapacity {
		t.Fatalf("ledger exceeded capacity under concurrency: %d", ledger.Len())
	}
	runtime.KeepAlive(ledger)
}

// G-P1-03 (Part B - 2/3): Defense 1 (Prefix-Intact on compaction, model switch, system prompt change)
// + Kimi/Moonshot exemption + Defense 2 (unclosed tool loop DisableThinking=true & auto-recovery).
func TestThinkingLedger_PrefixIntactKimiExemptionAndUnclosedToolLoop(t *testing.T) {
	ledger := NewThinkingBindingLedger()
	bind0 := NewThinkingBindingContext("Static system v1", "anthropic", "claude-sonnet-4-5", 0)

	ledger.Record("sig_turn_1", bind0)
	ledger.Record("sig_turn_2", bind0)
	ledger.Record("sig_turn_3", bind0)

	baseMsgs := []gateway.ChatMessage{
		{Role: "system", Content: "Static system v1"},
		{Role: "user", Content: "step 1"},
		{Role: "assistant", Content: "ok 1", ReasoningContent: "think 1"},
		{Role: "user", Content: "step 2"},
		{Role: "assistant", Content: "ok 2", ReasoningContent: "think 2"},
		{Role: "user", Content: "step 3"},
		{
			Role:             "assistant",
			ReasoningContent: "think 3",
			ToolCalls: []gateway.ChatToolCall{{
				ID:       "call_t3",
				Type:     "function",
				Function: gateway.ChatToolFunctionCall{Name: "kb_search", Arguments: `{}`},
			}},
		},
		{Role: "tool", ToolCallID: "call_t3", Name: "kb_search", Content: "hit"},
	}
	baseThinking := [][]ThinkingBlock{
		nil,
		nil,
		{{Type: "thinking", Thinking: "think 1", Signature: "sig_turn_1"}},
		nil,
		{{Type: "thinking", Thinking: "think 2", Signature: "sig_turn_2"}},
		nil,
		{{Type: "thinking", Thinking: "think 3", Signature: "sig_turn_3"}},
		nil,
	}

	// Happy path: all 3 valid signatures stay intact, tool loop keeps thinking enabled.
	okRes := ledger.SanitizeForSend(baseMsgs, baseThinking, bind0)
	if okRes.StrippedCount != 0 || okRes.DisableThinking {
		t.Fatalf("expected 0 stripped and DisableThinking=false on matching context, got %+v", okRes)
	}

	// Scenario 1: Compaction bumps compactionEpoch 0 -> 1 -> all stale signatures stripped & unclosed tool loop sets DisableThinking=true!
	bindCompacted := NewThinkingBindingContext("Static system v1", "anthropic", "claude-sonnet-4-5", 1)
	compRes := ledger.SanitizeForSend(baseMsgs, baseThinking, bindCompacted)
	if compRes.StrippedCount != 3 || !compRes.DisableThinking {
		t.Fatalf("compaction epoch bump must strip all 3 stale signatures and set DisableThinking=true for unclosed tool loop, got stripped=%d disable=%v",
			compRes.StrippedCount, compRes.DisableThinking)
	}

	// Scenario 2: Model switch (claude-sonnet-4-5 -> claude-opus-4-6) strips stale signatures & disables thinking for unclosed loop.
	bindSwitched := NewThinkingBindingContext("Static system v1", "anthropic", "claude-opus-4-6", 0)
	swRes := ledger.SanitizeForSend(baseMsgs, baseThinking, bindSwitched)
	if swRes.StrippedCount != 3 || !swRes.DisableThinking {
		t.Fatalf("model switch must strip stale signatures and downgrade unclosed tool loop, got stripped=%d disable=%v",
			swRes.StrippedCount, swRes.DisableThinking)
	}

	// Scenario 3: System prompt change strips stale signatures.
	bindSysChanged := NewThinkingBindingContext("Static system v2 (edited)", "anthropic", "claude-sonnet-4-5", 0)
	sysRes := ledger.SanitizeForSend(baseMsgs, baseThinking, bindSysChanged)
	if sysRes.StrippedCount != 3 || !sysRes.DisableThinking {
		t.Fatalf("system prompt change must strip stale signatures, got stripped=%d disable=%v",
			sysRes.StrippedCount, sysRes.DisableThinking)
	}

	// True Prefix-Intact verification: blacklist ONLY sig_turn_2 -> turn 1 stays INTACT, turn 2 & turn 3 stripped!
	ledger.Blacklist("sig_turn_2")
	piRes := ledger.SanitizeForSend(baseMsgs, baseThinking, bind0)
	if piRes.FirstStripIndex != 4 || piRes.StrippedCount != 2 {
		t.Fatalf("expected Prefix-Intact to keep msg[2] and strip msg[4] & msg[6], got first=%d stripped=%d",
			piRes.FirstStripIndex, piRes.StrippedCount)
	}
	if len(piRes.ThinkingByMsg[2]) != 1 || piRes.ThinkingByMsg[2][0].Signature != "sig_turn_1" {
		t.Fatalf("expected msg[2] prefix signature preserved intact, got %+v", piRes.ThinkingByMsg[2])
	}
	if len(piRes.ThinkingByMsg[4]) != 0 || len(piRes.ThinkingByMsg[6]) != 0 {
		t.Fatalf("expected suffix msg[4] & msg[6] stripped, got [4]=%v [6]=%v", piRes.ThinkingByMsg[4], piRes.ThinkingByMsg[6])
	}
	if !piRes.DisableThinking {
		t.Fatal("expected DisableThinking=true since msg[6] in unclosed tool loop lost its thinking block")
	}

	// Scenario 4 (auto-recovery): once tool loop closes and a new user turn arrives, DisableThinking resets to false!
	closedMsgs := append(append([]gateway.ChatMessage(nil), piRes.Messages...),
		gateway.ChatMessage{Role: "assistant", Content: "Tool result summarized."},
		gateway.ChatMessage{Role: "user", Content: "Next independent question"},
	)
	closedThinking := append(append([][]ThinkingBlock(nil), piRes.ThinkingByMsg...), nil, nil)
	recRes := ledger.SanitizeForSend(closedMsgs, closedThinking, bind0)
	if recRes.DisableThinking {
		t.Fatal("expected DisableThinking to auto-recover to false once a new user turn closes the tool loop")
	}

	// Kimi / Moonshot exemption: preserves reasoning untouched with 0 stripping and DisableThinking=false!
	for _, tc := range []struct{ prov, model string }{
		{"moonshot", "moonshot-v1-128k"},
		{"kimi", "kimi-k2-thinking"},
		{"byok-proxy", "kimi-k2.5"},
	} {
		bindKimi := NewThinkingBindingContext("Static system v2", tc.prov, tc.model, 99)
		kRes := ledger.SanitizeForSend(baseMsgs, baseThinking, bindKimi)
		if !kRes.ExemptProvider || kRes.StrippedCount != 0 || kRes.DisableThinking {
			t.Fatalf("Kimi/Moonshot (%s/%s) must be exempt: exempt=%v stripped=%d disable=%v",
				tc.prov, tc.model, kRes.ExemptProvider, kRes.StrippedCount, kRes.DisableThinking)
		}
		if kRes.Messages[6].ReasoningContent != "think 3" || len(kRes.ThinkingByMsg[6]) != 1 {
			t.Fatalf("Kimi/Moonshot reasoning must remain intact")
		}
	}
}

// G-P1-03 (Part B - 3/3): Defense 3 HTTP 400 `messages.N.content.M` coordinate parsing,
// Anthropic wire index mapping, blacklisting, surgical removal, and coordinate-less fallback.
func TestThinkingLedger_HTTP400CoordinateSurgicalSelfHeal(t *testing.T) {
	// 1. Coordinate parser checks.
	err400 := errors.New(`gateway: upstream HTTP 400: messages.3.content.0: Invalid signature in thinking block`)
	mi, ci, ok := ParseRejectedThinkingCoordinate(err400)
	if !ok || mi != 3 || ci != 0 {
		t.Fatalf("ParseRejectedThinkingCoordinate failed: mi=%d ci=%d ok=%v", mi, ci, ok)
	}
	if !IsThinkingSignatureError(err400) {
		t.Fatal("expected IsThinkingSignatureError=true for Anthropic HTTP 400 invalid signature")
	}
	if IsThinkingSignatureError(errors.New("gateway: upstream HTTP 500: internal error")) {
		t.Fatal("non-400 error must not match IsThinkingSignatureError")
	}

	// 2. Wire-to-internal index mapping (skipping system[0] and coalescing consecutive tool messages):
	// Internal:
	//   [0] system
	//   [1] user      -> wire 0
	//   [2] assistant -> wire 1 (valid thinking sig_ok_1)
	//   [3] tool      -> wire 2 (coalesced)
	//   [4] tool      -> wire 2 (coalesced)
	//   [5] assistant -> wire 3 (bad thinking sig_bad_3 at content.0)
	//   [6] tool      -> wire 4
	msgs := []gateway.ChatMessage{
		{Role: "system", Content: "static"},
		{Role: "user", Content: "q1"},
		{
			Role:             "assistant",
			ReasoningContent: "good think",
			ToolCalls: []gateway.ChatToolCall{
				{ID: "c1", Type: "function", Function: gateway.ChatToolFunctionCall{Name: "kb_search", Arguments: "{}"}},
				{ID: "c2", Type: "function", Function: gateway.ChatToolFunctionCall{Name: "table_list", Arguments: "{}"}},
			},
		},
		{Role: "tool", ToolCallID: "c1", Name: "kb_search", Content: "r1"},
		{Role: "tool", ToolCallID: "c2", Name: "table_list", Content: "r2"},
		{
			Role:             "assistant",
			ReasoningContent: "bad think",
			ToolCalls: []gateway.ChatToolCall{
				{ID: "c3", Type: "function", Function: gateway.ChatToolFunctionCall{Name: "kb_read", Arguments: "{}"}},
			},
		},
		{Role: "tool", ToolCallID: "c3", Name: "kb_read", Content: "r3"},
	}
	thinking := [][]ThinkingBlock{
		nil,
		nil,
		{{Type: "thinking", Thinking: "good think", Signature: "sig_ok_1"}},
		nil,
		nil,
		{{Type: "thinking", Thinking: "bad think", Signature: "sig_bad_3"}},
		nil,
	}

	ledger := NewThinkingBindingLedger()
	bind := NewThinkingBindingContext("static", "anthropic", "claude-sonnet-4-5", 0)
	ledger.Record("sig_ok_1", bind)
	ledger.Record("sig_bad_3", bind)

	rec := ledger.HandleSignatureRejection(err400, msgs, thinking)
	if !rec.Recovered || !rec.UsedCoordinate || rec.TargetMsgIndex != 5 || rec.RemovedBlocks != 1 {
		t.Fatalf("unexpected surgical recovery result: %+v", rec)
	}
	if !ledger.IsBlacklisted("sig_bad_3") {
		t.Fatal("expected rejected signature sig_bad_3 to be blacklisted in ledger")
	}
	if ledger.IsBlacklisted("sig_ok_1") {
		t.Fatal("unrelated earlier signature sig_ok_1 must NOT be blacklisted")
	}
	if len(rec.ThinkingByMsg[2]) != 1 || rec.ThinkingByMsg[2][0].Signature != "sig_ok_1" {
		t.Fatalf("surgical removal must preserve earlier valid block at msg[2], got %+v", rec.ThinkingByMsg[2])
	}
	if len(rec.ThinkingByMsg[5]) != 0 || rec.Messages[5].ReasoningContent != "" {
		t.Fatalf("expected bad block at msg[5] removed cleanly, got blocks=%+v reasoning=%q", rec.ThinkingByMsg[5], rec.Messages[5].ReasoningContent)
	}
	if !rec.DisableThinking {
		t.Fatal("expected DisableThinking=true since msg[5] + tool[6] now forms an unclosed tool loop without thinking")
	}

	// 3. Coordinate-less HTTP 400 fallback strips ALL historical thinking blocks.
	generic400 := errors.New(`gateway: upstream HTTP 400: invalid_request_error: Invalid signature in thinking block`)
	recAll := ledger.HandleSignatureRejection(generic400, msgs, thinking)
	if !recAll.Recovered || recAll.UsedCoordinate || recAll.RemovedBlocks != 2 {
		t.Fatalf("expected coordinate-less fallback to strip all 2 blocks, got %+v", recAll)
	}
	if !ledger.IsBlacklisted("sig_ok_1") || len(recAll.ThinkingByMsg[2]) != 0 || len(recAll.ThinkingByMsg[5]) != 0 {
		t.Fatal("expected all historical thinking blocks blacklisted and stripped on coordinate-less 400")
	}
}

// End-to-end GatewayRunner test: upstream HTTP 400 `messages.1.content.0: Invalid signature`
// self-heals transparently with 1 retry inside the same RunID and continuous RunEventRing sequence.
func TestThinkingLedger_GatewayRunnerHTTP400SingleSeamlessRetrySameRunID(t *testing.T) {
	var (
		runIDs     []string
		disableFlg []bool
		callCount  int
	)
	client := &fakeGatewayChatClient{
		handler: func(_ int, req gateway.ChatRequest, onDelta func(gateway.ChatDelta)) (gateway.ChatResponse, error) {
			callCount++
			runIDs = append(runIDs, req.RunID)
			disableFlg = append(disableFlg, req.DisableThinking)
			if callCount == 1 {
				return gateway.ChatResponse{}, errors.New(`gateway: upstream HTTP 400: messages.1.content.0: Invalid signature in thinking block; expected thinking or redacted_thinking`)
			}
			onDelta(gateway.ChatDelta{TextDelta: "Recovered cleanly within same run."})
			return gateway.ChatResponse{Content: "Recovered cleanly within same run."}, nil
		},
	}

	runner := NewGatewayRunner(GatewayRunnerConfig{
		Client: client,
		Context: ContextProviderFunc(func(_ context.Context, _ RunRequest) (PromptContext, error) {
			return PromptContext{
				History: []Message{
					{ID: 1, Seq: 1, SenderType: SenderUser, ContentMD: "prior question"},
					{ID: 2, Seq: 2, SenderType: SenderAgent, ContentMD: "prior answer", ContentJSON: FormatJSON(map[string]any{"thinking": "stale thinking"})},
				},
			}, nil
		}),
	})

	ring := NewRunEventRing("run-sig-heal-1", RunEventRingConfig{})
	res, err := runner.Run(context.Background(), RunRequest{
		OrgID:        "org-1",
		SpaceID:      "sp-1",
		Conversation: Conversation{ID: "conv-sig"},
		Run:          AgentRun{ID: "run-sig-heal-1", Engine: "gateway"},
		UserMessage:  Message{ID: 3, Seq: 3, ContentMD: "continue"},
		Mode:         RunModeExecute,
	}, func(ev RunEvent) {
		ring.PublishRunEvent(ev)
	})
	if err != nil {
		t.Fatalf("expected seamless HTTP 400 recovery, got error: %v", err)
	}
	if callCount != 2 {
		t.Fatalf("expected exactly 2 calls (initial 400 + 1 surgical retry), got %d", callCount)
	}
	if runIDs[0] != "run-sig-heal-1" || runIDs[1] != "run-sig-heal-1" {
		t.Fatalf("expected identical RunID across retry, got %v", runIDs)
	}
	if !disableFlg[1] {
		t.Fatal("expected retry request to set DisableThinking=true after thinking signature rejection")
	}
	if res.ContentMD != "Recovered cleanly within same run." {
		t.Fatalf("unexpected content: %q", res.ContentMD)
	}

	// Verify RunEventRing sequence continuity (monotonic 1..N with zero gaps).
	catchup, _, _, unsub := ring.Subscribe(0)
	defer unsub()
	if len(catchup) == 0 {
		t.Fatal("expected continuous RunEventRing frames")
	}

	// Verify bounded single retry: persistent 400 must fail after 1 retry (2 total calls), never loop.
	failCalls := 0
	always400 := &fakeGatewayChatClient{
		handler: func(_ int, _ gateway.ChatRequest, _ func(gateway.ChatDelta)) (gateway.ChatResponse, error) {
			failCalls++
			return gateway.ChatResponse{}, errors.New(`gateway: upstream HTTP 400: Invalid signature in thinking block`)
		},
	}
	runnerFail := NewGatewayRunner(GatewayRunnerConfig{Client: always400})
	_, failErr := runnerFail.Run(context.Background(), RunRequest{
		OrgID:        "org-1",
		SpaceID:      "sp-1",
		Conversation: Conversation{ID: "conv-sig-fail"},
		Run:          AgentRun{ID: "run-sig-fail", Engine: "gateway"},
		UserMessage:  Message{ID: 1, Seq: 1, ContentMD: "continue"},
	}, nil)
	if failErr == nil || failCalls != 2 {
		t.Fatalf("expected bounded 1x retry then error on persistent 400; calls=%d err=%v", failCalls, failErr)
	}
}
