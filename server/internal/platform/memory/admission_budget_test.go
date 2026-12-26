package memory_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fdbase/fdbase/server/internal/platform/memory"
)

func TestAdmissionBudget512MB_GatewayRunCapsQJSAndWatermarks(t *testing.T) {
	var heapBytes atomic.Uint64
	heapBytes.Store(140 << 20) // 140 MiB steady control plane

	adm := memory.NewAdmission(memory.Config{
		HostMemoryMB:    512,
		HeapInuseReader: heapBytes.Load,
	})

	// 1. 512 MiB host minus 160 MiB reserve -> 352 MiB shared budget; default weights separated cleanly.
	if got := adm.TotalBudgetMB(); got != 352 {
		t.Fatalf("TotalBudgetMB() = %d, want 352", got)
	}
	if w := adm.DefaultWeightMB(memory.KindGatewayRun); w != 2 {
		t.Fatalf("DefaultWeightMB(KindGatewayRun) = %d, want 2", w)
	}
	if w := adm.DefaultWeightMB(memory.KindCompaction); w != 4 {
		t.Fatalf("DefaultWeightMB(KindCompaction) = %d, want 4", w)
	}
	if w := adm.DefaultWeightMB(memory.KindQJS); w != 32 {
		t.Fatalf("DefaultWeightMB(KindQJS) = %d, want 32", w)
	}
	if w := adm.DefaultWeightMB(memory.KindPi); w != 352 {
		t.Fatalf("DefaultWeightMB(KindPi) = %d, want 352 (clamped to budget)", w)
	}

	// 2. Per-org cap (15): 16th concurrent gateway run for the same org fails with ErrGatewayRunLimitExceeded.
	orgAReleases := make([]func(), 0, memory.MaxConcurrentGatewayRunsPerOrg)
	for i := 0; i < memory.MaxConcurrentGatewayRunsPerOrg; i++ {
		rel, err := adm.TryAcquireGatewayRun("org-alpha")
		if err != nil {
			t.Fatalf("org-alpha slot %d failed unexpectedly: %v", i+1, err)
		}
		orgAReleases = append(orgAReleases, rel)
	}
	if _, err := adm.TryAcquireGatewayRun("org-alpha"); !errors.Is(err, memory.ErrGatewayRunLimitExceeded) {
		t.Fatalf("expected 16th org-alpha gateway run to fail with ErrGatewayRunLimitExceeded, got %v", err)
	}
	for _, rel := range orgAReleases {
		rel()
		rel() // Verify idempotent release safety.
	}
	if snap := adm.Snapshot(); snap.UsedMB != 0 || len(snap.ActiveByKind) != 0 {
		t.Fatalf("expected clean 0 usage after idempotent release, got %+v", snap)
	}

	// 3. Global cap (50 across 4 orgs -> 15+15+15+5 = 50, >= 32 streams admitted in 512 MiB container!):
	//    51st stream must immediately return ErrGatewayRunLimitExceeded without blocking.
	globalReleases := make([]func(), 0, memory.MaxConcurrentGatewayRunsGlobal)
	for i := 0; i < memory.MaxConcurrentGatewayRunsGlobal; i++ {
		orgID := fmt.Sprintf("org-%d", i/15)
		rel, err := adm.TryAcquireGatewayRun(orgID)
		if err != nil {
			t.Fatalf("global gateway run #%d (%s) failed: %v", i+1, orgID, err)
		}
		globalReleases = append(globalReleases, rel)
	}
	snap := adm.Snapshot()
	if snap.ActiveByKind[memory.KindGatewayRun] != 50 || snap.UsedMB != 100 {
		t.Fatalf("expected 50 active gateway runs using 100 MiB, got %+v", snap)
	}
	if _, err := adm.TryAcquireGatewayRun("org-extra"); !errors.Is(err, memory.ErrGatewayRunLimitExceeded) {
		t.Fatalf("expected 51st global gateway run to return ErrGatewayRunLimitExceeded, got %v", err)
	}
	for _, rel := range globalReleases {
		rel()
	}

	// 4. KindQJS (32 MiB) mutual exclusion under tight budget (96 MiB = 3 slots; 4th blocks until release).
	qjsAdm := memory.NewAdmission(memory.Config{
		HostMemoryMB:    512,
		TotalBudgetMB:   128,
		HeapInuseReader: heapBytes.Load,
	})
	// Reserve 32 MiB via KindCompaction (8x4 MiB) leaving 96 MiB (= exactly 3 x 32 MiB QJS slots).
	compLeases := make([]*memory.Lease, 0, 8)
	for i := 0; i < 8; i++ {
		l, err := qjsAdm.Acquire(context.Background(), memory.KindCompaction, 0)
		if err != nil {
			t.Fatalf("acquire compaction #%d: %v", i+1, err)
		}
		compLeases = append(compLeases, l)
	}
	qjsLeases := make([]*memory.Lease, 0, 3)
	for i := 0; i < 3; i++ {
		l, err := qjsAdm.Acquire(context.Background(), memory.KindQJS, 0)
		if err != nil {
			t.Fatalf("acquire KindQJS #%d: %v", i+1, err)
		}
		qjsLeases = append(qjsLeases, l)
	}

	// 4th QJS slot must block until one of the 3 active slots releases.
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 35*time.Millisecond)
	defer shortCancel()
	if _, err := qjsAdm.Acquire(shortCtx, memory.KindQJS, 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected 4th KindQJS slot to block and time out, got %v", err)
	}
	qjsLeases[0].Release()
	fourthLease, err := qjsAdm.Acquire(context.Background(), memory.KindQJS, 0)
	if err != nil {
		t.Fatalf("expected 4th KindQJS slot to succeed after slot release, got %v", err)
	}
	fourthLease.Release()
	for _, l := range qjsLeases[1:] {
		l.Release()
	}
	for _, l := range compLeases {
		l.Release()
	}

	// 5. Dual heap watermarks: 320 MiB Soft -> allowed with WatermarkSoft; 360 MiB Hard -> rejects GatewayRun & QJS.
	if wm := adm.CurrentWatermark(); wm != memory.WatermarkNormal {
		t.Fatalf("expected WatermarkNormal at 140 MiB, got %v", wm)
	}
	heapBytes.Store(memory.SoftHeapWatermarkBytes)
	if wm := adm.CurrentWatermark(); wm != memory.WatermarkSoft {
		t.Fatalf("expected WatermarkSoft at 320 MiB, got %v", wm)
	}
	softRel, err := adm.TryAcquireGatewayRun("org-soft")
	if err != nil {
		t.Fatalf("expected Soft watermark to still admit GatewayRun, got %v", err)
	}
	softRel()

	heapBytes.Store(memory.HardHeapWatermarkBytes)
	if wm := adm.CurrentWatermark(); wm != memory.WatermarkHard {
		t.Fatalf("expected WatermarkHard at 360 MiB, got %v", wm)
	}
	if _, err := adm.TryAcquireGatewayRun("org-hard"); !errors.Is(err, memory.ErrMemoryHighWatermark) {
		t.Fatalf("expected ErrMemoryHighWatermark for GatewayRun at 360 MiB, got %v", err)
	}
	if _, err := adm.Acquire(context.Background(), memory.KindQJS, 0); !errors.Is(err, memory.ErrMemoryHighWatermark) {
		t.Fatalf("expected ErrMemoryHighWatermark for KindQJS at 360 MiB, got %v", err)
	}

	// 6. Race test: 64 concurrent goroutines hammering TryAcquireGatewayRun + release.
	heapBytes.Store(150 << 20)
	var wg sync.WaitGroup
	for g := 0; g < 64; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			org := fmt.Sprintf("race-org-%d", id%4)
			for iter := 0; iter < 25; iter++ {
				rel, acqErr := adm.TryAcquireGatewayRun(org)
				if acqErr == nil {
					rel()
				}
			}
		}(g)
	}
	wg.Wait()
	if finalSnap := adm.Snapshot(); finalSnap.UsedMB != 0 || len(finalSnap.ActiveByKind) != 0 {
		t.Fatalf("expected zero leaked budget after concurrent stress, got %+v", finalSnap)
	}
}
