package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"
)

// TaskKind classifies workloads coordinated by the global memory admission controller.
type TaskKind string

const (
	KindPi         TaskKind = "pi"
	KindDuckDB     TaskKind = "duckdb"
	KindExcelize   TaskKind = "excelize"
	KindRefinery   TaskKind = "refinery"
	KindHNSW       TaskKind = "hnsw"
	KindGatewayRun TaskKind = "gateway_run"
	KindCompaction TaskKind = "compaction"
	KindQJS        TaskKind = "qjs"

	DefaultWeightGatewayRunMB = 2
	DefaultWeightCompactionMB = 4
	DefaultWeightQJSMB        = 32

	MaxConcurrentGatewayRunsGlobal = 50
	MaxConcurrentGatewayRunsPerOrg = 15

	// SoftHeapWatermarkBytes (80% of 400 MiB DefaultGoMemLimitBytes) signals background warmup backpressure.
	SoftHeapWatermarkBytes uint64 = 320 << 20
	// HardHeapWatermarkBytes (90% of 400 MiB DefaultGoMemLimitBytes) fast-fails new GatewayRun and QJS tasks.
	HardHeapWatermarkBytes uint64 = 360 << 20

	// FallbackHostMemoryMB is used when host RAM cannot be detected on an unsupported platform.
	FallbackHostMemoryMB = 4096
	// MinTotalBudgetMB is the default floor for heavy-task admission on >=1 GiB hosts.
	MinTotalBudgetMB = 512
	// MinLowMemBudgetMB is the floor for heavy-task admission on constrained (<1 GiB, e.g. 512 MiB) containers.
	MinLowMemBudgetMB = 128
	// ControlPlaneReserveMB reserves steady-state RSS for fdbased control plane, Go runtime, caches, and DB pools.
	ControlPlaneReserveMB = 160
	// LowMemoryThresholdMB marks hosts/containers where heavy-task admission derives headroom from cgroup minus reserve.
	LowMemoryThresholdMB = 1024

	// DefaultGoMemLimitBytes is the default Go GC soft memory limit (400 MiB) for 512 MB container density
	// when neither GOMEMLIMIT nor a container cgroup memory limit is present.
	DefaultGoMemLimitBytes int64 = 400 << 20
	// MinGoMemLimitBytes floors computed GOMEMLIMIT values against tiny/corrupt cgroup readings.
	MinGoMemLimitBytes int64 = 64 << 20

	cgroupUnlimitedSentinel = uint64(1) << 50 // 1 PiB sentinel for "unlimited" cgroup v1
)

var (
	ErrUnknownTaskKind         = errors.New("memory: unknown task kind")
	ErrExceedsBudget           = errors.New("memory: requested weight exceeds total memory budget")
	ErrGatewayRunLimitExceeded = errors.New("memory: concurrent gateway run limit exceeded")
	ErrMemoryHighWatermark     = errors.New("memory: heap usage above hard watermark")
)

// WatermarkLevel classifies live Go heap memory pressure relative to the 400 MiB soft limit.
type WatermarkLevel uint8

const (
	WatermarkNormal WatermarkLevel = iota
	WatermarkSoft
	WatermarkHard
)

// Controller is an alias for Admission for ergonomic cross-package dependency injection.
type Controller = Admission

// Config configures the global memory admission controller.
// All zero fields are dynamically derived from detected host/cgroup RAM so small
// 512MB/4GB/8GB boxes stay OOM-safe while larger servers can freely raise every quota.
type Config struct {
	HostMemoryMB         int
	TotalBudgetMB        int
	MaintenanceWorkMemMB int
	DefaultWeights       map[TaskKind]int
	MaxGatewayRunsGlobal int
	MaxGatewayRunsPerOrg int
	HeapInuseReader      func() uint64
}

// Snapshot reports live memory admission utilization for observability and /metrics.
type Snapshot struct {
	HostMemoryMB         int              `json:"host_memory_mb"`
	TotalBudgetMB        int              `json:"total_budget_mb"`
	UsedMB               int              `json:"used_mb"`
	AvailableMB          int              `json:"available_mb"`
	MaintenanceWorkMemMB int              `json:"maintenance_work_mem_mb"`
	Watermark            WatermarkLevel   `json:"watermark"`
	ActiveByKind         map[TaskKind]int `json:"active_by_kind"`
	UsedByKindMB         map[TaskKind]int `json:"used_by_kind_mb"`
}

// Lease represents an admitted memory reservation that must be released when the task completes.
type Lease struct {
	admission  *Admission
	kind       TaskKind
	weightMB   int
	acquiredAt time.Time
	once       sync.Once
}

// Kind returns the workload class associated with this lease.
func (l *Lease) Kind() TaskKind {
	if l == nil {
		return ""
	}
	return l.kind
}

// WeightMB returns the reserved memory weight in MiB.
func (l *Lease) WeightMB() int {
	if l == nil {
		return 0
	}
	return l.weightMB
}

// AcquiredAt returns the UTC timestamp when the lease was granted.
func (l *Lease) AcquiredAt() time.Time {
	if l == nil {
		return time.Time{}
	}
	return l.acquiredAt
}

// Release returns the reserved memory weight to the admission controller. It is idempotent.
func (l *Lease) Release() {
	if l == nil || l.admission == nil {
		return
	}
	l.once.Do(func() {
		l.admission.releaseInternal(l.kind, l.weightMB)
	})
}

// Admission coordinates concurrent heavy and streaming workloads (pi, gateway_run, compaction,
// qjs, duckdb, excelize, refinery, hnsw) under a shared memory budget to prevent OOM spikes.
type Admission struct {
	hostMemoryMB         int
	totalBudgetMB        int
	maintenanceWorkMemMB int
	defaultWeights       map[TaskKind]int
	maxGatewayRunsGlobal int
	maxGatewayRunsPerOrg int

	sem *semaphore.Weighted

	mu                 sync.Mutex
	usedMB             int
	activeByKind       map[TaskKind]int
	usedByKindMB       map[TaskKind]int
	activeGatewayByOrg map[string]int
	heapInuseFn        func() uint64
}

func defaultHeapInuseBytes() uint64 {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapInuse
}

func parsePositiveEnvInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	if n, err := strconv.Atoi(raw); err == nil && n > 0 {
		return n
	}
	return fallback
}

// NewAdmission initializes a global memory admission controller.
func NewAdmission(cfg Config) *Admission {
	hostMB := cfg.HostMemoryMB
	if hostMB <= 0 {
		hostMB = DetectHostMemoryMB()
		if hostMB <= 0 {
			hostMB = FallbackHostMemoryMB
		}
	}

	maintMB := cfg.MaintenanceWorkMemMB
	if maintMB <= 0 {
		maintMB = ComputeMaintenanceWorkMemMB(hostMB)
	}

	budgetMB := cfg.TotalBudgetMB
	if budgetMB <= 0 {
		budgetMB = ComputeDefaultBudgetMB(hostMB)
	}
	minFloor := MinTotalBudgetMB
	if hostMB < LowMemoryThresholdMB {
		minFloor = MinLowMemBudgetMB
	}
	if budgetMB < minFloor {
		budgetMB = minFloor
	}

	weights := map[TaskKind]int{
		KindPi:         384,
		KindDuckDB:     256,
		KindExcelize:   256,
		KindRefinery:   512,
		KindHNSW:       maintMB,
		KindGatewayRun: DefaultWeightGatewayRunMB,
		KindCompaction: DefaultWeightCompactionMB,
		KindQJS:        DefaultWeightQJSMB,
	}
	for k, w := range weights {
		if w > budgetMB {
			weights[k] = budgetMB
		}
	}
	for k, w := range cfg.DefaultWeights {
		if w > 0 {
			if w > budgetMB {
				w = budgetMB
			}
			weights[k] = w
		}
	}

	maxGlobal := cfg.MaxGatewayRunsGlobal
	if maxGlobal <= 0 {
		maxGlobal = parsePositiveEnvInt("FDBASE_MAX_CONCURRENT_GATEWAY_RUNS", MaxConcurrentGatewayRunsGlobal)
	}
	maxPerOrg := cfg.MaxGatewayRunsPerOrg
	if maxPerOrg <= 0 {
		maxPerOrg = parsePositiveEnvInt("FDBASE_MAX_CONCURRENT_GATEWAY_RUNS_PER_ORG", MaxConcurrentGatewayRunsPerOrg)
	}
	if maxPerOrg > maxGlobal {
		maxPerOrg = maxGlobal
	}

	heapFn := cfg.HeapInuseReader
	if heapFn == nil {
		heapFn = defaultHeapInuseBytes
	}

	return &Admission{
		hostMemoryMB:         hostMB,
		totalBudgetMB:        budgetMB,
		maintenanceWorkMemMB: maintMB,
		defaultWeights:       weights,
		maxGatewayRunsGlobal: maxGlobal,
		maxGatewayRunsPerOrg: maxPerOrg,
		sem:                  semaphore.NewWeighted(int64(budgetMB)),
		activeByKind:         make(map[TaskKind]int),
		usedByKindMB:         make(map[TaskKind]int),
		activeGatewayByOrg:   make(map[string]int),
		heapInuseFn:          heapFn,
	}
}

// SetHeapInuseReader overrides the HeapInuse reader (primarily for deterministic watermark tests).
func (a *Admission) SetHeapInuseReader(fn func() uint64) {
	if a == nil {
		return
	}
	a.mu.Lock()
	if fn == nil {
		a.heapInuseFn = defaultHeapInuseBytes
	} else {
		a.heapInuseFn = fn
	}
	a.mu.Unlock()
}

// CurrentWatermark inspects current Go heap usage against SoftHeapWatermarkBytes (320 MiB)
// and HardHeapWatermarkBytes (360 MiB).
func (a *Admission) CurrentWatermark() WatermarkLevel {
	fn := defaultHeapInuseBytes
	if a != nil {
		a.mu.Lock()
		if a.heapInuseFn != nil {
			fn = a.heapInuseFn
		}
		a.mu.Unlock()
	}
	inuse := fn()
	switch {
	case inuse >= HardHeapWatermarkBytes:
		return WatermarkHard
	case inuse >= SoftHeapWatermarkBytes:
		return WatermarkSoft
	default:
		return WatermarkNormal
	}
}

// TryAcquireGatewayRun performs non-blocking admission for a pure-Go GatewayRunner turn:
//  1. Fast-fails with ErrMemoryHighWatermark when CurrentWatermark() == WatermarkHard (>= 360 MiB).
//  2. Enforces global (50) and per-org (15) concurrent gateway_run caps (ErrGatewayRunLimitExceeded).
//  3. Non-blockingly acquires DefaultWeightGatewayRunMB (2 MiB) from the shared budget semaphore.
//  4. Returns an idempotent release closure safe for multiple invocations.
func (a *Admission) TryAcquireGatewayRun(orgID string) (func(), error) {
	if a == nil {
		return func() {}, nil
	}
	if a.CurrentWatermark() == WatermarkHard {
		return nil, ErrMemoryHighWatermark
	}
	w, err := a.resolveWeight(KindGatewayRun, 0)
	if err != nil {
		return nil, err
	}
	orgKey := strings.TrimSpace(orgID)

	a.mu.Lock()
	if a.activeByKind[KindGatewayRun] >= a.maxGatewayRunsGlobal {
		a.mu.Unlock()
		return nil, fmt.Errorf("%w: global active gateway runs reached %d", ErrGatewayRunLimitExceeded, a.maxGatewayRunsGlobal)
	}
	if orgKey != "" && a.activeGatewayByOrg[orgKey] >= a.maxGatewayRunsPerOrg {
		a.mu.Unlock()
		return nil, fmt.Errorf("%w: org %s active gateway runs reached %d", ErrGatewayRunLimitExceeded, orgKey, a.maxGatewayRunsPerOrg)
	}
	if !a.sem.TryAcquire(int64(w)) {
		a.mu.Unlock()
		return nil, fmt.Errorf("%w: shared memory budget exhausted", ErrGatewayRunLimitExceeded)
	}
	a.usedMB += w
	a.activeByKind[KindGatewayRun]++
	a.usedByKindMB[KindGatewayRun] += w
	if orgKey != "" {
		a.activeGatewayByOrg[orgKey]++
	}
	a.mu.Unlock()

	var once sync.Once
	release := func() {
		once.Do(func() {
			a.mu.Lock()
			if orgKey != "" {
				a.activeGatewayByOrg[orgKey]--
				if a.activeGatewayByOrg[orgKey] <= 0 {
					delete(a.activeGatewayByOrg, orgKey)
				}
			}
			a.mu.Unlock()
			a.releaseInternal(KindGatewayRun, w)
		})
	}
	return release, nil
}

// ComputeMaintenanceWorkMemMB calculates PostgreSQL HNSW maintenance_work_mem (in MB)
// from available host/cgroup memory per ARCHITECTURE.md §4.3 & TECH_STACK.md §2.2A:
//   - < 1 GB hosts:    64 MB (512 MB low-memory container guardrail)
//   - 1 GB..3.9 GB:   128 MB
//   - 4 GB..7.9 GB:   256 MB (within 128–256 MB tier)
//   - >= 8 GB hosts:  512 MB
func ComputeMaintenanceWorkMemMB(hostMemoryMB int) int {
	switch {
	case hostMemoryMB < LowMemoryThresholdMB:
		return 64
	case hostMemoryMB < 4096:
		return 128
	case hostMemoryMB < 8192:
		return 256
	default:
		return 512
	}
}

// ComputeDefaultBudgetMB allocates heavy-task admission budget from host/cgroup RAM:
//   - >= 1 GiB hosts: ~50% of host RAM (leaving room for OS page cache, PG, control plane), floored at 512 MB.
//   - < 1 GiB containers (e.g. 512 MB): cgroup/host limit minus ControlPlaneReserveMB (160 MB),
//     clamped to [MinLowMemBudgetMB (128 MB), MinTotalBudgetMB (512 MB)] so heavy Refinery/sync
//     jobs cannot blindside the 400 MiB Go soft memory limit.
func ComputeDefaultBudgetMB(hostMemoryMB int) int {
	if hostMemoryMB <= 0 {
		return MinTotalBudgetMB
	}
	if hostMemoryMB < LowMemoryThresholdMB {
		headroom := hostMemoryMB - ControlPlaneReserveMB
		if headroom < MinLowMemBudgetMB {
			return MinLowMemBudgetMB
		}
		if headroom > MinTotalBudgetMB {
			return MinTotalBudgetMB
		}
		return headroom
	}
	budget := hostMemoryMB / 2
	if budget < MinTotalBudgetMB {
		return MinTotalBudgetMB
	}
	return budget
}

// DetectCgroupMemoryLimitBytes reads Linux cgroup v2/v1 container memory limits in bytes.
// Returns 0 when running outside a memory-limited cgroup (e.g. macOS or unlimited host).
func DetectCgroupMemoryLimitBytes() uint64 {
	return detectCgroupMemoryLimitBytesFromPaths(
		"/sys/fs/cgroup/memory.max",
		"/sys/fs/cgroup/memory/memory.limit_in_bytes",
	)
}

func detectCgroupMemoryLimitBytesFromPaths(v2Path, v1Path string) uint64 {
	if data, err := os.ReadFile(v2Path); err == nil {
		s := strings.TrimSpace(string(data))
		if s != "" && s != "max" {
			if v, err := strconv.ParseUint(s, 10, 64); err == nil && v > 0 && v < cgroupUnlimitedSentinel {
				return v
			}
		}
	}
	if data, err := os.ReadFile(v1Path); err == nil {
		s := strings.TrimSpace(string(data))
		if v, err := strconv.ParseUint(s, 10, 64); err == nil && v > 0 && v < cgroupUnlimitedSentinel {
			return v
		}
	}
	return 0
}

// ComputeProcessMemoryLimitBytes computes the cgroup-aware Go soft memory limit (GOMEMLIMIT):
//   - If a cgroup memory limit is active: 80% of the cgroup limit (e.g. ~409 MiB on 512 MiB cgroup).
//   - Else if hostMemoryMB is tiny (< 500 MiB): 80% of hostMemoryMB.
//   - Else: DefaultGoMemLimitBytes (400 MiB).
//
// All results are floored at MinGoMemLimitBytes (64 MiB).
func ComputeProcessMemoryLimitBytes(cgroupLimitBytes uint64, hostMemoryMB int) int64 {
	if cgroupLimitBytes > 0 {
		// Compute 80% safely without uint64 overflow.
		limit := (cgroupLimitBytes / 5) * 4
		if int64(limit) < MinGoMemLimitBytes {
			return MinGoMemLimitBytes
		}
		return int64(limit)
	}
	if hostMemoryMB > 0 {
		hostBytes := int64(hostMemoryMB) * (1 << 20)
		eightyPct := (hostBytes / 5) * 4
		if eightyPct < DefaultGoMemLimitBytes {
			if eightyPct < MinGoMemLimitBytes {
				return MinGoMemLimitBytes
			}
			return eightyPct
		}
	}
	return DefaultGoMemLimitBytes
}

// ApplyProcessMemoryLimit configures debug.SetMemoryLimit on process boot unless the operator
// explicitly set the GOMEMLIMIT environment variable. Returns the active limit and whether
// this call applied a new default limit.
func ApplyProcessMemoryLimit() (int64, bool) {
	if strings.TrimSpace(os.Getenv("GOMEMLIMIT")) != "" {
		return debug.SetMemoryLimit(-1), false
	}
	limit := ComputeProcessMemoryLimitBytes(DetectCgroupMemoryLimitBytes(), DetectHostMemoryMB())
	debug.SetMemoryLimit(limit)
	return limit, true
}

// HostMemoryMB returns the configured or detected host/cgroup memory in MB.
func (a *Admission) HostMemoryMB() int {
	return a.hostMemoryMB
}

// TotalBudgetMB returns the total heavy-task memory budget in MB.
func (a *Admission) TotalBudgetMB() int {
	return a.totalBudgetMB
}

// MaintenanceWorkMemMB returns the dynamic PG HNSW maintenance_work_mem in MB.
func (a *Admission) MaintenanceWorkMemMB() int {
	return a.maintenanceWorkMemMB
}

// MaintenanceWorkMem returns the PostgreSQL GUC literal (e.g. "256MB" or "512MB").
func (a *Admission) MaintenanceWorkMem() string {
	return fmt.Sprintf("%dMB", a.maintenanceWorkMemMB)
}

// DefaultWeightMB returns the default memory weight in MB for kind.
func (a *Admission) DefaultWeightMB(kind TaskKind) int {
	if w, ok := a.defaultWeights[kind]; ok && w > 0 {
		return w
	}
	return 256
}

// Acquire blocks until weightMB of budget is available for kind or ctx is canceled.
// When weightMB <= 0, the configured default weight for kind is used.
func (a *Admission) Acquire(ctx context.Context, kind TaskKind, weightMB int) (*Lease, error) {
	if (kind == KindQJS || kind == KindGatewayRun) && a.CurrentWatermark() == WatermarkHard {
		return nil, ErrMemoryHighWatermark
	}
	w, err := a.resolveWeight(kind, weightMB)
	if err != nil {
		return nil, err
	}
	if err := a.sem.Acquire(ctx, int64(w)); err != nil {
		return nil, err
	}
	if (kind == KindQJS || kind == KindGatewayRun) && a.CurrentWatermark() == WatermarkHard {
		a.sem.Release(int64(w))
		return nil, ErrMemoryHighWatermark
	}
	a.recordAcquire(kind, w)
	return &Lease{
		admission:  a,
		kind:       kind,
		weightMB:   w,
		acquiredAt: time.Now().UTC(),
	}, nil
}

// TryAcquire attempts to acquire weightMB without blocking.
func (a *Admission) TryAcquire(kind TaskKind, weightMB int) (*Lease, bool, error) {
	if (kind == KindQJS || kind == KindGatewayRun) && a.CurrentWatermark() == WatermarkHard {
		return nil, false, ErrMemoryHighWatermark
	}
	w, err := a.resolveWeight(kind, weightMB)
	if err != nil {
		return nil, false, err
	}
	if !a.sem.TryAcquire(int64(w)) {
		return nil, false, nil
	}
	a.recordAcquire(kind, w)
	return &Lease{
		admission:  a,
		kind:       kind,
		weightMB:   w,
		acquiredAt: time.Now().UTC(),
	}, true, nil
}

// Release releases a previously acquired Lease (convenience alias for lease.Release()).
func (a *Admission) Release(lease *Lease) {
	if lease != nil {
		lease.Release()
	}
}

// Snapshot returns a point-in-time copy of current memory budget usage.
func (a *Admission) Snapshot() Snapshot {
	wm := a.CurrentWatermark()

	a.mu.Lock()
	defer a.mu.Unlock()

	active := make(map[TaskKind]int, len(a.activeByKind))
	for k, v := range a.activeByKind {
		if v > 0 {
			active[k] = v
		}
	}
	usedKind := make(map[TaskKind]int, len(a.usedByKindMB))
	for k, v := range a.usedByKindMB {
		if v > 0 {
			usedKind[k] = v
		}
	}
	return Snapshot{
		HostMemoryMB:         a.hostMemoryMB,
		TotalBudgetMB:        a.totalBudgetMB,
		UsedMB:               a.usedMB,
		AvailableMB:          a.totalBudgetMB - a.usedMB,
		MaintenanceWorkMemMB: a.maintenanceWorkMemMB,
		Watermark:            wm,
		ActiveByKind:         active,
		UsedByKindMB:         usedKind,
	}
}

func (a *Admission) resolveWeight(kind TaskKind, weightMB int) (int, error) {
	if !isValidTaskKind(kind) {
		return 0, fmt.Errorf("%w: %q", ErrUnknownTaskKind, kind)
	}
	w := weightMB
	if w <= 0 {
		w = a.DefaultWeightMB(kind)
	}
	if w > a.totalBudgetMB {
		return 0, fmt.Errorf("%w: requested %dMB for %s > budget %dMB", ErrExceedsBudget, w, kind, a.totalBudgetMB)
	}
	return w, nil
}

func (a *Admission) recordAcquire(kind TaskKind, weightMB int) {
	a.mu.Lock()
	a.usedMB += weightMB
	a.activeByKind[kind]++
	a.usedByKindMB[kind] += weightMB
	a.mu.Unlock()
}

func (a *Admission) releaseInternal(kind TaskKind, weightMB int) {
	a.mu.Lock()
	a.usedMB -= weightMB
	if a.usedMB < 0 {
		a.usedMB = 0
	}
	a.activeByKind[kind]--
	if a.activeByKind[kind] <= 0 {
		delete(a.activeByKind, kind)
	}
	a.usedByKindMB[kind] -= weightMB
	if a.usedByKindMB[kind] <= 0 {
		delete(a.usedByKindMB, kind)
	}
	a.mu.Unlock()

	a.sem.Release(int64(weightMB))
}

func isValidTaskKind(kind TaskKind) bool {
	switch kind {
	case KindPi, KindDuckDB, KindExcelize, KindRefinery, KindHNSW,
		KindGatewayRun, KindCompaction, KindQJS:
		return true
	default:
		return false
	}
}
