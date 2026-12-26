package agent

import (
	"fmt"
	"testing"
)

func BenchmarkThinkingLoopGuard(b *testing.B) {
	g := NewThinkingLoopGuard()
	chunk := "analyzing architectural constraint and verifying state transition safely; "
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%256 == 0 {
			g.Reset()
		}
		_ = g.Feed(chunk)
	}
}

func BenchmarkRunawayToolInputGuard(b *testing.B) {
	g := NewRunawayToolInputGuard()
	chunk := `{"field":"value_alpha","index":42,"nested":{"ok":true}},`
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i%256 == 0 {
			g.Reset()
		}
		_, _ = g.Feed(chunk)
	}
}

func BenchmarkGuardsZeroAlloc(b *testing.B) {
	b.Run("ThinkingLoopGuard_Feed", func(b *testing.B) {
		g := NewThinkingLoopGuard()
		chunk := "evaluating reasoning step without repetition in hot loop path; "
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if i%256 == 0 {
				g.Reset()
			}
			_ = g.Feed(chunk)
		}
	})

	b.Run("RunawayToolInputGuard_Feed", func(b *testing.B) {
		g := NewRunawayToolInputGuard()
		chunk := `{"path":"server/internal/runtime/agent/turn_pipeline.go","line":128}`
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if i%256 == 0 {
				g.Reset()
			}
			_, _ = g.Feed(chunk)
		}
	})

	b.Run("Watchdog_Touch", func(b *testing.B) {
		wd := NewInactivityWatchdog(DefaultWatchdogConfig(BillingModeBYOK))
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			wd.Touch()
		}
	})
}

func BenchmarkRunEventRing(b *testing.B) {
	ring := NewRunEventRing("run_bench", RunEventRingConfig{MaxFrames: 256})
	ev := RunEvent{
		Type:  RunEventTextDelta,
		Delta: "token ",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = ring.PublishRunEvent(ev)
	}
	_, _, seq, _ := ring.Stats()
	_ = fmt.Sprintf("%d", seq)
}
