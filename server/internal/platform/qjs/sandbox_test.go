package qjs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fdbase/fdbase/server/internal/platform/memory"
)

func TestWarmupAndEvalSync_BasicAndFrozenGlobals(t *testing.T) {
	ctx := context.Background()
	if err := Warmup(ctx); err != nil {
		t.Fatalf("Warmup failed: %v", err)
	}

	out, err := EvalSync(ctx, `
		const total = input.items.reduce((acc, x) => acc + x, 0);
		return {
			total,
			hasFetch: typeof globalThis.fetch !== "undefined",
			hasProcess: typeof globalThis.process !== "undefined",
			hasRequire: typeof globalThis.require !== "undefined",
			hasFS: typeof globalThis.fs !== "undefined",
			fdbFrozen: Object.isFrozen(globalThis.fdb),
			inputFrozen: Object.isFrozen(input),
		};
	`, EvalOptions{
		InputJSON: []byte(`{"items":[10,20,35]}`),
	})
	if err != nil {
		t.Fatalf("EvalSync failed: %v", err)
	}

	var parsed struct {
		Total       int  `json:"total"`
		HasFetch    bool `json:"hasFetch"`
		HasProcess  bool `json:"hasProcess"`
		HasRequire  bool `json:"hasRequire"`
		HasFS       bool `json:"hasFS"`
		FDBFrozen   bool `json:"fdbFrozen"`
		InputFrozen bool `json:"inputFrozen"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("unmarshal output (%s): %v", string(out), err)
	}
	if parsed.Total != 65 {
		t.Fatalf("Total = %d, want 65", parsed.Total)
	}
	if parsed.HasFetch || parsed.HasProcess || parsed.HasRequire || parsed.HasFS {
		t.Fatalf("escape surface leaked: %+v", parsed)
	}
	if !parsed.FDBFrozen || !parsed.InputFrozen {
		t.Fatalf("expected globalThis.fdb and input to be Object.freeze'd: %+v", parsed)
	}

	// Attempting to overwrite or mutate globalThis.fdb in strict mode MUST throw.
	_, err = EvalSync(ctx, `
		globalThis.fdb.hacked = () => 1;
		return { ok: true };
	`, EvalOptions{
		HostBridges: map[string]HostBridgeFunc{
			"ping": func(_ context.Context, _ []byte) ([]byte, error) {
				return []byte(`"pong"`), nil
			},
		},
	})
	if err == nil {
		t.Fatalf("expected strict-mode mutation of frozen globalThis.fdb to fail")
	}

	// Attempting to replace globalThis.fdb itself MUST also throw.
	_, err = EvalSync(ctx, `
		globalThis.fdb = { ping: () => "spoofed" };
		return { ok: true };
	`, EvalOptions{})
	if err == nil {
		t.Fatalf("expected overwriting non-writable globalThis.fdb property to fail")
	}
}

func TestEvalAsync_PromiseHostBridgesAndAdmission(t *testing.T) {
	ctx := context.Background()
	adm := memory.NewAdmission(memory.Config{
		HostMemoryMB: 512,
	})

	var calls atomic.Int32
	bridges := map[string]HostBridgeFunc{
		"queryTable": func(_ context.Context, argsJSON []byte) ([]byte, error) {
			calls.Add(1)
			var args []map[string]any
			if err := json.Unmarshal(argsJSON, &args); err != nil {
				return nil, err
			}
			table := ""
			if len(args) > 0 {
				table, _ = args[0]["table"].(string)
			}
			return json.Marshal(map[string]any{
				"table": table,
				"rows": []map[string]any{
					{"region": "east", "revenue": 120},
					{"region": "west", "revenue": 80},
					{"region": "east", "revenue": 150},
				},
			})
		},
		"cite": func(_ context.Context, argsJSON []byte) ([]byte, error) {
			calls.Add(1)
			var args []string
			_ = json.Unmarshal(argsJSON, &args)
			refKey := ""
			if len(args) > 0 {
				refKey = args[0]
			}
			return json.Marshal(map[string]any{"cited": refKey})
		},
	}

	res, err := EvalAsyncDetailed(ctx, `
		console.log("starting async analysis");
		const data = await fdb.queryTable({ table: "orders_q4" });
		const eastTotal = data.rows
			.filter(r => r.region === "east")
			.reduce((sum, r) => sum + r.revenue, 0);
		const ref = await fdb.cite("sales/tables/orders_q4");
		return {
			table: data.table,
			east_total: eastTotal,
			citation: ref.cited,
		};
	`, EvalOptions{
		HostBridges: bridges,
		Admission:   adm,
	})
	if err != nil {
		t.Fatalf("EvalAsyncDetailed failed: %v", err)
	}
	if !strings.Contains(res.Logs, "starting async analysis") {
		t.Fatalf("expected captured console.log, got %q", res.Logs)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 host bridge calls, got %d", calls.Load())
	}
	if snap := adm.Snapshot(); snap.UsedMB != 0 || len(snap.ActiveByKind) != 0 {
		t.Fatalf("expected KindQJS admission lease released after EvalAsync, got %+v", snap)
	}

	var out struct {
		Table     string `json:"table"`
		EastTotal int    `json:"east_total"`
		Citation  string `json:"citation"`
	}
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatalf("unmarshal async output: %v", err)
	}
	if out.Table != "orders_q4" || out.EastTotal != 270 || out.Citation != "sales/tables/orders_q4" {
		t.Fatalf("unexpected async output: %+v", out)
	}
}

func TestSandboxGuards_TimeoutOOMOutputLimitAndConcurrency(t *testing.T) {
	ctx := context.Background()

	// 1. Infinite loop preemption -> ErrTimeout.
	start := time.Now()
	_, err := EvalSync(ctx, `while (true) {}`, EvalOptions{
		Timeout: 250 * time.Millisecond,
	})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("expected ErrTimeout for infinite loop, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("infinite loop preemption took too long: %v", elapsed)
	}

	// 2. 32 MiB linear memory hard cap -> ErrOOM.
	_, err = EvalSync(ctx, `
		return new ArrayBuffer(40 * 1024 * 1024).byteLength;
	`, EvalOptions{
		Timeout: 3 * time.Second,
	})
	if !errors.Is(err, ErrOOM) {
		t.Fatalf("expected ErrOOM when allocating >32 MiB, got %v", err)
	}

	// 3. Output byte cap -> ErrOutputTooLarge.
	_, err = EvalSync(ctx, `
		return { blob: "x".repeat(4096) };
	`, EvalOptions{
		MaxOutputBytes: 1024,
	})
	if !errors.Is(err, ErrOutputTooLarge) {
		t.Fatalf("expected ErrOutputTooLarge, got %v", err)
	}

	// 4. Hard watermark on Admission rejects QJS execution immediately with ErrMemoryHighWatermark.
	highHeapAdm := memory.NewAdmission(memory.Config{
		HostMemoryMB:    512,
		HeapInuseReader: func() uint64 { return memory.HardHeapWatermarkBytes + (4 << 20) },
	})
	_, err = EvalSync(ctx, `return 1 + 1;`, EvalOptions{
		Admission: highHeapAdm,
	})
	if !errors.Is(err, memory.ErrMemoryHighWatermark) {
		t.Fatalf("expected ErrMemoryHighWatermark when heap exceeds 360 MiB, got %v", err)
	}

	// 5. Concurrent -race stress across 8 goroutines sharing memory.Admission.
	raceAdm := memory.NewAdmission(memory.Config{HostMemoryMB: 512})
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			raw, rErr := EvalAsync(ctx, `
				const v = await fdb.doubleVal(input.n);
				return { id: input.id, doubled: v };
			`, EvalOptions{
				InputJSON: []byte(fmt.Sprintf(`{"id":%d,"n":%d}`, id, id+10)),
				Admission: raceAdm,
				HostBridges: map[string]HostBridgeFunc{
					"doubleVal": func(_ context.Context, argsJSON []byte) ([]byte, error) {
						var nums []int
						if err := json.Unmarshal(argsJSON, &nums); err != nil || len(nums) == 0 {
							return nil, fmt.Errorf("bad args: %s", string(argsJSON))
						}
						return json.Marshal(nums[0] * 2)
					},
				},
			})
			if rErr != nil {
				errCh <- rErr
				return
			}
			var got struct {
				ID      int `json:"id"`
				Doubled int `json:"doubled"`
			}
			if uErr := json.Unmarshal(raw, &got); uErr != nil {
				errCh <- uErr
				return
			}
			if got.ID != id || got.Doubled != (id+10)*2 {
				errCh <- fmt.Errorf("goroutine %d got %+v", id, got)
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("concurrent EvalAsync error: %v", e)
	}
	if snap := raceAdm.Snapshot(); snap.UsedMB != 0 {
		t.Fatalf("expected UsedMB == 0 after concurrent QJS stress, got %+v", snap)
	}
}

// TestEvalAsync_ZeroHeapLeakAcrossRepeatedInvocations guards against the fastschema/qjs <= v0.0.6
// wazero host-module leak (missing wazero.Runtime.Close) discovered by the 512MB 5-min soak seal.
func TestEvalAsync_ZeroHeapLeakAcrossRepeatedInvocations(t *testing.T) {
	ctx := context.Background()
	if err := Warmup(ctx); err != nil {
		t.Fatalf("Warmup: %v", err)
	}
	// Warm up a baseline batch so runtime caches stabilize.
	for i := 0; i < 40; i++ {
		if _, err := EvalAsync(ctx, `return { ok: true, n: 1 + 1 };`, EvalOptions{}); err != nil {
			t.Fatalf("warmup iter %d: %v", i, err)
		}
	}
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	for i := 0; i < 200; i++ {
		if _, err := EvalAsync(ctx, `return { ok: true, n: 2 + 2 };`, EvalOptions{}); err != nil {
			t.Fatalf("iter %d: %v", i, err)
		}
	}
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	var growthBytes uint64
	if after.HeapAlloc > before.HeapAlloc {
		growthBytes = after.HeapAlloc - before.HeapAlloc
	}
	// Before v0.0.9 fix, 200 invocations permanently leaked > 4 MiB of compiled WASI/env host modules.
	const maxAllowedGrowthBytes = 2 << 20 // 2 MiB generous ceiling
	if growthBytes > maxAllowedGrowthBytes {
		t.Fatalf("HeapAlloc grew by %d bytes across 200 EvalAsync invocations (limit %d); wazero runtime leak?",
			growthBytes, maxAllowedGrowthBytes)
	}
}
