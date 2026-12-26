package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/fdbase/fdbase/server/internal/ext/contracts"
)

func TestRunEventRing_BoundsCatchupGapTruncationAndZeroCopy(t *testing.T) {
	ring := NewRunEventRing("run-ring-1", RunEventRingConfig{
		MaxFrames:            4,
		MaxBytes:             4096,
		MaxFramePayloadBytes: 128,
		SubscriberChanCap:    8,
	})

	// Subscribe 2 live clients before publishing to verify shared zero-copy slice backing.
	_, ch1, closed1, unsub1 := ring.Subscribe(0)
	defer unsub1()
	_, ch2, closed2, unsub2 := ring.Subscribe(0)
	defer unsub2()
	if closed1 || closed2 {
		t.Fatalf("expected active ring subscriptions")
	}

	seq1 := ring.Publish(contracts.StreamEventTextDelta, "", json.RawMessage(`{"delta":"hello"}`))
	if seq1 != 1 {
		t.Fatalf("seq1 = %d, want 1", seq1)
	}
	f1 := <-ch1
	f2 := <-ch2
	if unsafe.SliceData(f1) != unsafe.SliceData(f2) {
		t.Fatalf("expected zero-copy shared []byte backing across subscribers")
	}
	if !strings.Contains(string(f1), "id: 1\nevent: text.delta\n") {
		t.Fatalf("unexpected SSE wire format: %q", string(f1))
	}

	// Publish oversized frame > 128B to verify deterministic truncation.
	huge := json.RawMessage(`{"delta":"` + strings.Repeat("A", 300) + `"}`)
	ring.Publish(contracts.StreamEventTextDelta, "", huge)
	tf := <-ch1
	<-ch2
	if !strings.Contains(string(tf), `"truncated":true`) {
		t.Fatalf("expected truncated frame, got: %q", string(tf))
	}

	// Push 5 more frames so MaxFrames=4 evicts seq 1..3.
	for i := 0; i < 5; i++ {
		ring.Publish(contracts.StreamEventThinkingDelta, "", json.RawMessage(`{"delta":"step"}`))
		<-ch1
		<-ch2
	}
	count, totalBytes, latestSeq, closed := ring.Stats()
	if count > 4 {
		t.Fatalf("frame count = %d, exceeds MaxFrames=4", count)
	}
	if totalBytes > 4096 {
		t.Fatalf("totalBytes = %d, exceeds MaxBytes=4096", totalBytes)
	}
	if latestSeq != 7 || closed {
		t.Fatalf("latestSeq=%d closed=%v, want 7/false", latestSeq, closed)
	}

	// Reconnecting with Last-Event-ID=1 must prepend a buffer.gap degradation frame.
	catchup, _, _, unsub3 := ring.Subscribe(1)
	defer unsub3()
	if len(catchup) == 0 || !strings.Contains(string(catchup[0]), "event: buffer.gap") {
		t.Fatalf("expected leading buffer.gap frame, got %d frames (first=%q)", len(catchup), string(catchup[0]))
	}

	// Closing emits run.terminal with explicit reason and closes subscriber channels.
	ring.Close(contracts.TerminalReasonCompleted, map[string]any{"status": RunStatusCompleted})
	lastFrame := <-ch1
	if !strings.Contains(string(lastFrame), "event: run.terminal") || !strings.Contains(string(lastFrame), `"reason":"completed"`) {
		t.Fatalf("expected run.terminal completed frame, got: %q", string(lastFrame))
	}
	if _, ok := <-ch1; ok {
		t.Fatalf("expected subscriber channel closed after ring.Close")
	}
}

func TestRunEventRing_ByteCeilingEviction(t *testing.T) {
	ring := NewRunEventRing("run-bytes", RunEventRingConfig{
		MaxFrames:            256,
		MaxBytes:             1024,
		MaxFramePayloadBytes: 512,
	})
	payload := json.RawMessage(`{"delta":"` + strings.Repeat("x", 200) + `"}`)
	for i := 0; i < 20; i++ {
		ring.Publish(contracts.StreamEventTextDelta, "", payload)
	}
	_, totalBytes, _, _ := ring.Stats()
	if totalBytes > 1024 {
		t.Fatalf("totalBytes = %d, exceeds strict ceiling 1024", totalBytes)
	}
}

type fakeApprovalCanceller struct {
	mu    sync.Mutex
	calls []struct{ id, actor, reason string }
}

func (f *fakeApprovalCanceller) CancelPendingApproval(_ context.Context, approvalID, actor, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, struct{ id, actor, reason string }{approvalID, actor, reason})
	return nil
}

func TestActiveRunController_SteerPhasesAndClarify(t *testing.T) {
	ring := NewRunEventRing("run-ctrl-1", RunEventRingConfig{})
	canceller := &fakeApprovalCanceller{}
	ctrl := NewActiveRunController("run-ctrl-1", "user-initiator", ring, canceller)

	// Phase A (queued) steer + idempotency check.
	resp1, err := ctrl.Steer(context.Background(), "user-initiator", contracts.SteerRunRequest{
		Mode:          contracts.SteerModeInterrupt,
		Content:       "focus on Q4 revenue",
		ClientSendKey: "key-1",
	})
	if err != nil || !resp1.Accepted || resp1.Deduplicated || resp1.Phase != RunStatusQueued {
		t.Fatalf("Phase A steer unexpected: resp=%+v err=%v", resp1, err)
	}
	dup, err := ctrl.Steer(context.Background(), "user-initiator", contracts.SteerRunRequest{
		Mode:          contracts.SteerModeInterrupt,
		Content:       "focus on Q4 revenue",
		ClientSendKey: "key-1",
	})
	if err != nil || !dup.Deduplicated {
		t.Fatalf("expected deduplicated steer on duplicate client_send_key: resp=%+v err=%v", dup, err)
	}

	// Phase B (running) promote_subagent steer.
	ctrl.SetPhase(RunStatusRunning)
	resp2, err := ctrl.Steer(context.Background(), "user-initiator", contracts.SteerRunRequest{
		Mode:              contracts.SteerModePromoteSubagent,
		ClientSendKey:     "key-2",
		PromoteSubagentID: "sub-42",
	})
	if err != nil || ctrl.PromotedSubagentID() != "sub-42" || resp2.QueueDepth != 2 {
		t.Fatalf("Phase B promote steer failed: resp=%+v promoted=%q err=%v", resp2, ctrl.PromotedSubagentID(), err)
	}

	// Phase C (waiting_approval): must cancel pending approval with reason "cancelled_by_steer" (NEVER approve).
	ctrl.RegisterPendingApproval("app-99")
	if ctrl.Phase() != RunStatusWaitingApproval {
		t.Fatalf("phase = %q, want waiting_approval", ctrl.Phase())
	}
	resp3, err := ctrl.Steer(context.Background(), "user-initiator", contracts.SteerRunRequest{
		Mode:          contracts.SteerModeInterrupt,
		Content:       "abort write, just summarize",
		ClientSendKey: "key-3",
	})
	if err != nil {
		t.Fatalf("Phase C steer failed: %v", err)
	}
	if len(resp3.CancelledApprovalIDs) != 1 || resp3.CancelledApprovalIDs[0] != "app-99" {
		t.Fatalf("expected cancelled approval app-99, got %+v", resp3.CancelledApprovalIDs)
	}
	if len(canceller.calls) != 1 || canceller.calls[0].reason != contracts.ApprovalCancelReasonSteer {
		t.Fatalf("expected CancelPendingApproval with reason %q, got %+v", contracts.ApprovalCancelReasonSteer, canceller.calls)
	}
	if ctrl.Phase() != RunStatusRunning {
		t.Fatalf("expected phase restored to running after Phase C steer, got %q", ctrl.Phase())
	}

	// Clarify suspend/resume + strict TriggeredByUserID check.
	errCh := make(chan error, 1)
	ansCh := make(chan map[string]any, 1)
	go func() {
		ans, cErr := ctrl.RequestClarify(context.Background(), contracts.ClarifyQuestion{
			QuestionID: "q-1",
			Title:      "Choose currency",
		})
		if cErr != nil {
			errCh <- cErr
			return
		}
		ansCh <- ans
	}()

	// Wait briefly for RequestClarify to register q-1.
	time.Sleep(20 * time.Millisecond)

	// Non-initiator must be rejected with ErrClarifyForbidden.
	if _, err := ctrl.AnswerClarify("other-user", "q-1", map[string]any{"currency": "USD"}); !errors.Is(err, ErrClarifyForbidden) {
		t.Fatalf("expected ErrClarifyForbidden for non-initiator, got %v", err)
	}

	// Initiator answer resumes the suspended runner.
	cResp, err := ctrl.AnswerClarify("user-initiator", "q-1", map[string]any{"currency": "CNY"})
	if err != nil || !cResp.Accepted {
		t.Fatalf("AnswerClarify failed: resp=%+v err=%v", cResp, err)
	}
	select {
	case cErr := <-errCh:
		t.Fatalf("RequestClarify returned error: %v", cErr)
	case got := <-ansCh:
		if got["currency"] != "CNY" {
			t.Fatalf("unexpected clarify answer: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for clarify resume")
	}

	// Phase D (terminal): must reject steer with ErrRunAlreadyTerminal (HTTP 409).
	ctrl.SetPhase(RunStatusCompleted)
	if _, err := ctrl.Steer(context.Background(), "user-initiator", contracts.SteerRunRequest{
		Mode:          contracts.SteerModeAppend,
		Content:       "too late",
		ClientSendKey: "key-4",
	}); !errors.Is(err, ErrRunAlreadyTerminal) {
		t.Fatalf("expected ErrRunAlreadyTerminal in Phase D, got %v", err)
	}
}

func BenchmarkRunEventRingPublish(b *testing.B) {
	ring := NewRunEventRing("run-bench-1", RunEventRingConfig{
		MaxFrames:         DefaultRingMaxFrames,
		MaxBytes:          DefaultRingMaxBytes,
		SubscriberChanCap: 1024,
	})
	payload := json.RawMessage(`{"delta":"token chunk for zero-copy fanout benchmark"}`)

	// Attach 4 concurrent subscribers and drain them asynchronously to measure zero-copy fanout.
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		_, ch, _, unsub := ring.Subscribe(0)
		defer unsub()
		wg.Add(1)
		go func(c <-chan []byte) {
			defer wg.Done()
			for {
				select {
				case _, ok := <-c:
					if !ok {
						return
					}
				case <-stop:
					return
				}
			}
		}(ch)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ring.Publish(contracts.StreamEventTextDelta, "", payload)
	}
	b.StopTimer()
	close(stop)
	ring.Close(contracts.TerminalReasonCompleted, nil)
	wg.Wait()
}
