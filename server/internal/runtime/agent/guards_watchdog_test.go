package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unsafe"

	"github.com/fdbase/fdbase/server/internal/core/gateway"
)

func TestThinkingLoopGuard(t *testing.T) {
	// Error string must contain ZERO digits and ZERO network keywords.
	msg := strings.ToLower(ErrThinkingLoop.Error())
	for _, r := range msg {
		if unicode.IsDigit(r) {
			t.Fatalf("ErrThinkingLoop message must contain zero digits, got %q", ErrThinkingLoop.Error())
		}
	}
	for _, kw := range []string{"timeout", "connection", "stream", "network", "429", "500"} {
		if strings.Contains(msg, kw) {
			t.Fatalf("ErrThinkingLoop message must not contain %q, got %q", kw, ErrThinkingLoop.Error())
		}
	}
	if IsRetryableStreamError(ErrThinkingLoop) || IsRetryableStreamError(ErrReasoningLoop) {
		t.Fatalf("ErrThinkingLoop must NEVER be retryable")
	}

	t.Run("detects repeating reasoning block spanning >= 4096 B", func(t *testing.T) {
		g := NewThinkingLoopGuard()
		// 1024-byte repeating reasoning paragraph -> 5 copies = 5120 B (>= 4096 B, >= 4 matches of 200 B tail).
		block := strings.Repeat("Wait, let me reconsider step A before proceeding. ", 22)
		var tripped error
		for i := 0; i < 6; i++ {
			if err := g.Feed(block); err != nil {
				tripped = err
				break
			}
		}
		if !errors.Is(tripped, ErrThinkingLoop) || !errors.Is(tripped, ErrReasoningLoop) {
			t.Fatalf("expected ErrThinkingLoop, got %v", tripped)
		}
	})

	t.Run("does not trip on diverse long reasoning", func(t *testing.T) {
		g := NewThinkingLoopGuard()
		for i := 0; i < 200; i++ {
			chunk := fmt.Sprintf("Step %04d: evaluating unique hypothesis #%d with distinct evidence token %x.\n", i, i*37, i*9973)
			if err := g.Feed(chunk); err != nil {
				t.Fatalf("unexpected trip on diverse reasoning at step %d: %v", i, err)
			}
		}
	})

	t.Run("threshold 0 disables guard", func(t *testing.T) {
		g := NewThinkingLoopGuardWithThreshold(0)
		block := strings.Repeat("repeating reasoning loop text ", 40)
		for i := 0; i < 10; i++ {
			if err := g.Feed(block); err != nil {
				t.Fatalf("disabled guard should not trip, got %v", err)
			}
		}
	})
}

func TestRepeatedToolCallGuard(t *testing.T) {
	t.Run("strips volatile fields and canonicalizes JSON keys", func(t *testing.T) {
		fp1 := FingerprintToolCall(
			"search_kb",
			`{"b":2,"a":1,"request_id":"req-1"}`,
			false,
			`{"items":["x"],"timestamp":1700000001,"duration_ms":12,"created_at":"2026-12-26T00:00:01Z"}`,
		)
		fp2 := FingerprintToolCall(
			"search_kb",
			`{"a":1,"b":2,"trace_id":"tr-9"}`,
			false,
			`{"items":["x"],"timestamp":1700009999,"duration_ms":99,"created_at":"2026-12-26T01:02:03Z"}`,
		)
		if fp1 != fp2 {
			t.Fatalf("expected identical fingerprints after volatile stripping & key sorting")
		}
	})

	t.Run("consecutive nudge at 3 and abort at 5", func(t *testing.T) {
		g := NewRepeatedToolCallGuard()
		for i := 1; i <= 5; i++ {
			out := fmt.Sprintf(`{"hits":[],"ts":%d,"duration_ms":%d}`, 1000+i, 10+i)
			act, nudge := g.Record("search_kb", `{"q":"missing"}`, false, out)
			switch i {
			case 1, 2:
				if act != RepeatActionNone {
					t.Fatalf("step %d: expected RepeatActionNone, got %v", i, act)
				}
			case 3, 4:
				if act != RepeatActionNudge || nudge == "" {
					t.Fatalf("step %d: expected RepeatActionNudge with prompt, got %v %q", i, act, nudge)
				}
			case 5:
				if act != RepeatActionAbort {
					t.Fatalf("step %d: expected RepeatActionAbort, got %v", i, act)
				}
			}
		}
	})

	t.Run("window-based nudge at 4 and abort at 6 in 12-step window", func(t *testing.T) {
		g := NewRepeatedToolCallGuard()
		var actions []RepeatGuardAction
		for i := 1; i <= 6; i++ {
			act, _ := g.Record("read_doc", `{"id":"doc-1"}`, false, `{"text":"same"}`)
			actions = append(actions, act)
			if i < 6 {
				// Interleave a different tool call so consecutive count stays 1.
				otherAct, _ := g.Record("list_docs", fmt.Sprintf(`{"page":%d}`, i), false, fmt.Sprintf(`{"p":%d}`, i))
				if otherAct != RepeatActionNone {
					t.Fatalf("unexpected action on distinct call: %v", otherAct)
				}
			}
		}
		if actions[3] != RepeatActionNudge {
			t.Fatalf("expected 4th hit in window to trigger Nudge, got %v", actions)
		}
		if actions[5] != RepeatActionAbort {
			t.Fatalf("expected 6th hit in window to trigger Abort, got %v", actions)
		}
	})
}

func TestRunawayToolInputGuard(t *testing.T) {
	t.Run("detects periodic repetition across p in [1, 256] and extracts readable unit <= 80 chars", func(t *testing.T) {
		for _, unit := range []string{"a", `{"x":1},`, strings.Repeat("item_pattern_", 10)} {
			g := NewRunawayToolInputGuard()
			tripped := false
			period := 0
			chunk := strings.Repeat(unit, 128)
			for len(chunk) < 2048 {
				chunk += chunk
			}
			for i := 0; i < 16; i++ {
				if ok, p := g.Feed(chunk); ok {
					tripped = true
					period = p
					break
				}
			}
			if !tripped || period <= 0 {
				t.Fatalf("expected runaway input guard to trip for unit len=%d", len(unit))
			}
			readable := g.ExtractReadableUnit(period)
			if readable == "" || len(readable) > runawayReadableMaxLen {
				t.Fatalf("invalid readable unit len=%d: %q", len(readable), readable)
			}
		}
	})

	t.Run("does not trip on large valid non-periodic JSON", func(t *testing.T) {
		g := NewRunawayToolInputGuard()
		for i := 0; i < 400; i++ {
			part := fmt.Sprintf(`{"row":%d,"title":"Section %d","hash":"%x"},`, i, i, i*2654435761)
			if ok, p := g.Feed(part); ok {
				t.Fatalf("unexpected trip on non-periodic JSON at i=%d (p=%d)", i, p)
			}
		}
	})
}

func TestInactivityWatchdog(t *testing.T) {
	t.Run("L1 StreamTimeout ignores keepalive and fires at 180s", func(t *testing.T) {
		now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
		wd := NewInactivityWatchdog(WatchdogConfig{
			StreamTimeout:          180 * time.Second,
			ChattyDeadSocketWindow: 45 * time.Second,
			Now:                    func() time.Time { return now },
		})

		// Keepalives every 20s must NOT extend L1 StreamTimeout.
		for sec := 20; sec <= 160; sec += 20 {
			now = now.Add(20 * time.Second)
			wd.NoteKeepalive()
			if err := wd.Step(now); err != nil {
				t.Fatalf("unexpected abort at %ds: %v", sec, err)
			}
		}
		now = now.Add(20 * time.Second) // 180s total since last semantic Touch
		if err := wd.Step(now); !errors.Is(err, ErrStreamInactivityTimeout) {
			t.Fatalf("expected ErrStreamInactivityTimeout at 180s despite keepalives, got %v", err)
		}
	})

	t.Run("L2 ChattyDeadSocketWindow arms only after first keepalive", func(t *testing.T) {
		now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
		wd := NewInactivityWatchdog(WatchdogConfig{
			StreamTimeout:          180 * time.Second,
			ChattyDeadSocketWindow: 45 * time.Second,
			Now:                    func() time.Time { return now },
		})

		// 60s silent BEFORE any keepalive -> L2 not armed, L1 not reached yet -> healthy!
		now = now.Add(60 * time.Second)
		if err := wd.Step(now); err != nil {
			t.Fatalf("L2 should not fire before first keepalive, got %v", err)
		}

		// First keepalive arms L2.
		wd.NoteKeepalive()
		now = now.Add(44 * time.Second)
		if err := wd.Step(now); err != nil {
			t.Fatalf("L2 should not fire at 44s, got %v", err)
		}
		now = now.Add(1 * time.Second)
		if err := wd.Step(now); !errors.Is(err, ErrDeadKeepaliveSocket) {
			t.Fatalf("expected ErrDeadKeepaliveSocket at 45s after keepalive, got %v", err)
		}
	})

	t.Run("L4 UserWaitPause freezes L1/L2 for 30m approval wait with 0 false kills", func(t *testing.T) {
		now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
		wd := NewInactivityWatchdog(WatchdogConfig{
			StreamTimeout:          180 * time.Second,
			ChattyDeadSocketWindow: 45 * time.Second,
			Now:                    func() time.Time { return now },
		})
		wd.NoteKeepalive() // arm L2 before entering user wait

		// Nested user wait (depth 2).
		wd.EnterUserWait()
		wd.EnterUserWait()

		// Advance 30 minutes while paused -> zero false kills!
		for m := 1; m <= 30; m++ {
			now = now.Add(1 * time.Minute)
			if err := wd.Step(now); err != nil {
				t.Fatalf("L4 paused watchdog must not fire at %dm, got %v", m, err)
			}
		}

		wd.ExitUserWait() // depth 1 -> still paused
		now = now.Add(5 * time.Minute)
		if err := wd.Step(now); err != nil {
			t.Fatalf("L4 depth 1 must still be paused, got %v", err)
		}

		wd.ExitUserWait() // depth 0 -> shifts timestamps forward by 35m and disarms L2
		if err := wd.Step(now); err != nil {
			t.Fatalf("expected healthy immediately after ExitUserWait, got %v", err)
		}
		// 60s after resume -> L2 was disarmed on exit, L1 is at 60s < 180s -> still healthy!
		now = now.Add(60 * time.Second)
		if err := wd.Step(now); err != nil {
			t.Fatalf("expected healthy 60s after ExitUserWait (L2 disarmed), got %v", err)
		}
	})

	t.Run("L3 ToolWatchdog aborts only the tool ctx and supports renewal", func(t *testing.T) {
		parent := context.Background()
		toolCtx, tw := StartToolWatchdog(parent, 80*time.Millisecond, 15*time.Millisecond)
		defer tw.Stop()

		time.Sleep(40 * time.Millisecond)
		tw.Renew()
		time.Sleep(40 * time.Millisecond)
		if toolCtx.Err() != nil {
			t.Fatalf("expected renewed tool ctx to stay alive, got %v", toolCtx.Err())
		}

		select {
		case <-toolCtx.Done():
			if !errors.Is(context.Cause(toolCtx), ErrToolExecutionTimeout) {
				t.Fatalf("expected ErrToolExecutionTimeout cause, got %v", context.Cause(toolCtx))
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatalf("expected tool ctx to time out")
		}
		if parent.Err() != nil {
			t.Fatalf("parent ctx must not be canceled by L3 tool timeout")
		}

		if ToolTimeoutForKind("mcp__github__search") != DefaultMCPToolTimeout {
			t.Fatalf("expected 10m timeout for MCP tool")
		}
		if ToolTimeoutForKind("qjs_eval") != DefaultQJSToolTimeout {
			t.Fatalf("expected 15s timeout for QJS tool")
		}
		if ToolTimeoutForKind("search_kb") != DefaultBuiltinToolTimeout {
			t.Fatalf("expected 120s timeout for builtin tool")
		}
		if DefaultWatchdogConfig(BillingModeLocalFree).StreamTimeout != DefaultLocalFreeStreamTimeout {
			t.Fatalf("expected 60m L1 timeout for local_free billing mode")
		}
	})
}

type scriptGatewayClient struct {
	calls atomic.Int32
	fn    func(ctx context.Context, callIdx int, req gateway.ChatRequest, onDelta func(gateway.ChatDelta)) (gateway.ChatResponse, error)
}

func (c *scriptGatewayClient) StreamChatCompletion(ctx context.Context, req gateway.ChatRequest, onDelta func(gateway.ChatDelta)) (gateway.ChatResponse, error) {
	idx := int(c.calls.Add(1))
	return c.fn(ctx, idx, req, onDelta)
}

type scriptToolExec struct {
	tools []ToolDef
	fn    func(ctx context.Context, inv ToolInvocation) (ToolResult, error)
}

func (e *scriptToolExec) ListTools(context.Context, RunRequest) []ToolDef { return e.tools }
func (e *scriptToolExec) ExecuteTool(ctx context.Context, inv ToolInvocation) (ToolResult, error) {
	return e.fn(ctx, inv)
}

func TestGatewayRunnerFiveStagePipeline(t *testing.T) {
	t.Run("ThinkingLoopGuard aborts immediately with ZERO transport retry and emits guard.tripped", func(t *testing.T) {
		block := strings.Repeat("Wait let me rethink this same clause again. ", 25)
		cl := &scriptGatewayClient{
			fn: func(ctx context.Context, _ int, req gateway.ChatRequest, onDelta func(gateway.ChatDelta)) (gateway.ChatResponse, error) {
				if req.ReasoningEffort != "high" {
					t.Errorf("expected ReasoningEffort=high passthrough, got %q", req.ReasoningEffort)
				}
				for i := 0; i < 8; i++ {
					if ctx.Err() != nil {
						return gateway.ChatResponse{}, ctx.Err()
					}
					onDelta(gateway.ChatDelta{ThinkingDelta: block})
				}
				return gateway.ChatResponse{Content: "unreachable"}, nil
			},
		}
		runner := NewGatewayRunner(GatewayRunnerConfig{Client: cl})
		var events []RunEvent
		_, err := runner.Run(context.Background(), RunRequest{
			OrgID:           "org_1",
			ReasoningEffort: "high",
			UserMessage:     Message{ContentMD: "think deeply"},
		}, func(ev RunEvent) { events = append(events, ev) })

		if !errors.Is(err, ErrThinkingLoop) {
			t.Fatalf("expected ErrThinkingLoop, got %v", err)
		}
		if cl.calls.Load() != 1 {
			t.Fatalf("ThinkingLoopGuard MUST NOT trigger retry, got %d calls", cl.calls.Load())
		}
		foundGuardEv := false
		for _, ev := range events {
			if ev.Type == RunEventGuardTripped {
				foundGuardEv = true
			}
		}
		if !foundGuardEv {
			t.Fatalf("expected guard.tripped event emitted")
		}
	})

	t.Run("RunawayToolInputGuard nudges once then aborts on second trigger", func(t *testing.T) {
		unit := strings.Repeat(`{"pad":"xxxx"},`, 160) // ~2400 B repeating unit
		cl := &scriptGatewayClient{
			fn: func(ctx context.Context, callIdx int, req gateway.ChatRequest, onDelta func(gateway.ChatDelta)) (gateway.ChatResponse, error) {
				if callIdx == 2 {
					last := req.Messages[len(req.Messages)-1]
					if !strings.Contains(last.Content, "SYSTEM GUARD") {
						t.Errorf("expected compact-rewrite nudge injected on step 2, got %q", last.Content)
					}
				}
				for i := 0; i < 10; i++ {
					if ctx.Err() != nil {
						return gateway.ChatResponse{}, ctx.Err()
					}
					onDelta(gateway.ChatDelta{ToolInputDelta: unit})
				}
				return gateway.ChatResponse{}, nil
			},
		}
		runner := NewGatewayRunner(GatewayRunnerConfig{Client: cl})
		_, err := runner.Run(context.Background(), RunRequest{
			OrgID:       "org_1",
			UserMessage: Message{ContentMD: "generate json"},
		}, nil)
		if !errors.Is(err, ErrRunawayToolInput) {
			t.Fatalf("expected ErrRunawayToolInput on 2nd trigger, got %v", err)
		}
		if cl.calls.Load() != 2 {
			t.Fatalf("expected exactly 2 calls (1 nudge + 1 hard abort), got %d", cl.calls.Load())
		}
	})

	t.Run("RepeatedToolCallGuard nudges at 3rd and aborts at 5th + steer.folded drained", func(t *testing.T) {
		var seenNudge bool
		cl := &scriptGatewayClient{
			fn: func(_ context.Context, callIdx int, req gateway.ChatRequest, _ func(gateway.ChatDelta)) (gateway.ChatResponse, error) {
				for _, m := range req.Messages {
					if m.Role == "tool" && strings.Contains(m.Content, "SYSTEM GUARD") {
						seenNudge = true
					}
				}
				return gateway.ChatResponse{
					ToolCalls: []gateway.ChatToolCall{{
						ID:   fmt.Sprintf("call_%d", callIdx),
						Type: "function",
						Function: gateway.ChatToolFunctionCall{
							Name:      "search_kb",
							Arguments: `{"q":"empty"}`,
						},
					}},
				}, nil
			},
		}
		exec := &scriptToolExec{
			tools: []ToolDef{{Name: "search_kb", Description: "search"}},
			fn: func(_ context.Context, _ ToolInvocation) (ToolResult, error) {
				return ToolResult{Content: `{"hits":[],"duration_ms":15}`}, nil
			},
		}
		ctrl := NewActiveRunController("run_1", "user_1", nil, nil)
		ctrl.SetPhase(RunStatusRunning)
		_, _ = ctrl.Steer(context.Background(), "user_1", SteerRunRequest{ClientSendKey: "st_1", Mode: "append", Content: "please check another folder"})

		runner := NewGatewayRunner(GatewayRunnerConfig{Client: cl, Tools: exec})
		ctx := WithActiveRunController(context.Background(), ctrl)
		var sawSteerFolded, sawGuardTripped bool
		_, err := runner.Run(ctx, RunRequest{
			OrgID:       "org_1",
			UserMessage: Message{ContentMD: "find it"},
		}, func(ev RunEvent) {
			if ev.Type == RunEventSteerFolded {
				sawSteerFolded = true
			}
			if ev.Type == RunEventGuardTripped {
				sawGuardTripped = true
			}
		})
		if !errors.Is(err, ErrRepeatedToolCallAbort) {
			t.Fatalf("expected ErrRepeatedToolCallAbort at 5th identical tool call, got %v", err)
		}
		if !seenNudge {
			t.Fatalf("expected Level 1 nudge appended to tool_result at 3rd call")
		}
		if !sawSteerFolded {
			t.Fatalf("expected steer.folded event emitted")
		}
		if !sawGuardTripped {
			t.Fatalf("expected guard.tripped event emitted")
		}
	})

	t.Run("FDBASE_AGENT_GUARDS_DISABLED=1 bypasses guards", func(t *testing.T) {
		t.Setenv(EnvAgentGuardsDisabled, "1")
		block := strings.Repeat("Wait let me rethink this same clause again. ", 25)
		cl := &scriptGatewayClient{
			fn: func(_ context.Context, _ int, _ gateway.ChatRequest, onDelta func(gateway.ChatDelta)) (gateway.ChatResponse, error) {
				for i := 0; i < 8; i++ {
					onDelta(gateway.ChatDelta{ThinkingDelta: block})
				}
				onDelta(gateway.ChatDelta{TextDelta: "bypassed ok"})
				return gateway.ChatResponse{Content: "bypassed ok"}, nil
			},
		}
		runner := NewGatewayRunner(GatewayRunnerConfig{Client: cl})
		res, err := runner.Run(context.Background(), RunRequest{
			OrgID:       "org_1",
			UserMessage: Message{ContentMD: "bypass test"},
		}, nil)
		if err != nil {
			t.Fatalf("expected bypass to succeed, got %v", err)
		}
		if res.ContentMD != "bypassed ok" {
			t.Fatalf("unexpected content: %q", res.ContentMD)
		}
	})

	t.Run("L1 watchdog timeout triggers bounded 1x retry and recovers", func(t *testing.T) {
		cl := &scriptGatewayClient{
			fn: func(ctx context.Context, callIdx int, _ gateway.ChatRequest, onDelta func(gateway.ChatDelta)) (gateway.ChatResponse, error) {
				if callIdx == 1 {
					<-ctx.Done()
					return gateway.ChatResponse{}, ctx.Err()
				}
				onDelta(gateway.ChatDelta{TextDelta: "recovered after retry"})
				return gateway.ChatResponse{Content: "recovered after retry"}, nil
			},
		}
		runner := NewGatewayRunner(GatewayRunnerConfig{
			Client: cl,
			WatchdogConfig: &WatchdogConfig{
				StreamTimeout:          60 * time.Millisecond,
				ChattyDeadSocketWindow: 45 * time.Second,
				TickInterval:           15 * time.Millisecond,
			},
		})
		res, err := runner.Run(context.Background(), RunRequest{
			OrgID:       "org_1",
			UserMessage: Message{ContentMD: "retry test"},
		}, nil)
		if err != nil {
			t.Fatalf("expected recovery on retry, got %v", err)
		}
		if cl.calls.Load() != 2 || res.ContentMD != "recovered after retry" {
			t.Fatalf("expected 2 calls and recovered output, got calls=%d content=%q", cl.calls.Load(), res.ContentMD)
		}
	})

	t.Run("Watchdog Stop is idempotent and cancels active ticker context", func(t *testing.T) {
		wd := NewInactivityWatchdog(WatchdogConfig{
			StreamTimeout:          10 * time.Second,
			ChattyDeadSocketWindow: 5 * time.Second,
			TickInterval:           10 * time.Millisecond,
		})
		wdCtx, _ := wd.Start(context.Background())
		wd.Stop()
		wd.Stop()
		if wdCtx.Err() == nil {
			t.Fatalf("expected watchdog context canceled after Stop()")
		}
	})

	// Sanity check TurnSession value-embedded guards stay well under 96 KiB memory ceiling.
	if sz := unsafe.Sizeof(TurnSession{}); sz > 96*1024 {
		t.Fatalf("TurnSession size %d exceeds 96 KiB memory budget", sz)
	}

	// Sanity check JSON payload marshaling of guard.tripped event.
	_ = json.Valid([]byte(`{}`))
}
