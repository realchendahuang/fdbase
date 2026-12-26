package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fdbase/fdbase/server/internal/platform/memory"
	"github.com/fdbase/fdbase/server/internal/runtime/agent"
	"github.com/fdbase/fdbase/server/internal/testkernel"
)

// TestSingleConnNoDeadlock enforces ADR-0017 Phase 0 gate G-P0-02 (PM-415):
// Under a strict single-connection PostgreSQL pool (MaxConns=1), 16 concurrent goroutines
// executing mixed agent run creations, status updates, external syncs, cancellations, list/get
// queries, and stale-run sweeps must complete cleanly with zero connection-wait deadlocks.
func TestSingleConnNoDeadlock(t *testing.T) {
	tk := testkernel.NewTestKernel(t)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	sp, err := tk.Store.GetSpaceBySlug(ctx, tk.Org.ID, "org-all")
	if err != nil {
		t.Fatalf("GetSpaceBySlug(org-all): %v", err)
	}

	poolCfg, err := pgxpool.ParseConfig(tk.DSN)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	poolCfg.MaxConns = 1
	poolCfg.MinConns = 0

	singlePool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		t.Fatalf("NewWithConfig(MaxConns=1): %v", err)
	}
	t.Cleanup(singlePool.Close)

	adm := memory.NewAdmission(memory.Config{
		HostMemoryMB:         512,
		MaxGatewayRunsGlobal: 50,
		MaxGatewayRunsPerOrg: 32,
	})
	store := agent.NewPGStore(singlePool)
	svc := agent.NewService(
		store,
		adm,
		agent.RunnerFunc(func(rCtx context.Context, req agent.RunRequest, emit func(agent.RunEvent)) (agent.RunResult, error) {
			if strings.HasPrefix(req.UserMessage.ContentMD, "hold:") {
				select {
				case <-time.After(40 * time.Millisecond):
				case <-rCtx.Done():
					return agent.RunResult{}, rCtx.Err()
				}
			}
			out := "ok:" + req.UserMessage.ContentMD
			if emit != nil {
				emit(agent.RunEvent{Type: agent.RunEventTextDelta, Delta: out})
			}
			return agent.RunResult{
				ContentMD:       out,
				ContextManifest: json.RawMessage(`{"engine":"gateway"}`),
			}, nil
		}),
		agent.WithOwnerNode("single-conn-node"),
		agent.WithHeartbeatInterval(20*time.Millisecond),
		agent.WithStaleRunTimeout(5*time.Minute),
	)
	t.Cleanup(func() {
		cCtx, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cCancel()
		_ = svc.Close(cCtx)
	})

	const workers = 16
	var wg sync.WaitGroup
	errCh := make(chan error, workers*4)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for iter := 0; iter < 3; iter++ {
				switch (workerID + iter) % 3 {
				case 0:
					res, cErr := svc.CreateRun(ctx, agent.StartRunInput{
						OrgID:     tk.Org.ID,
						SpaceID:   sp.ID,
						SpaceSlug: sp.Slug,
						Engine:    "gateway",
						Prompt:    fmt.Sprintf("sync-%d-%d", workerID, iter),
						Wait:      true,
						Timeout:   10 * time.Second,
						Actor:     agent.Actor{UserID: tk.Owner.User.ID, OrgID: tk.Org.ID},
					})
					if cErr != nil {
						errCh <- fmt.Errorf("worker %d sync CreateRun: %w", workerID, cErr)
						return
					}
					if _, gErr := svc.GetRun(ctx, res.Run.ID); gErr != nil {
						errCh <- fmt.Errorf("worker %d GetRun: %w", workerID, gErr)
						return
					}
				case 1:
					dl, cErr := svc.CreateRun(ctx, agent.StartRunInput{
						OrgID:             tk.Org.ID,
						SpaceID:           sp.ID,
						SpaceSlug:         sp.Slug,
						ExecutionLocality: agent.LocalityDesktopLocal,
						BillingMode:       agent.BillingModeBYOS,
						Actor:             agent.Actor{UserID: tk.Owner.User.ID, OrgID: tk.Org.ID},
					})
					if cErr != nil {
						errCh <- fmt.Errorf("worker %d desktop CreateRun: %w", workerID, cErr)
						return
					}
					if _, sErr := svc.SyncExternalRun(ctx, agent.SyncRunInput{
						RunID:      dl.Run.ID,
						LeaseEpoch: 1,
						Phase:      agent.SyncPhaseCheckpoint,
						Status:     agent.RunStatusRunning,
					}); sErr != nil {
						errCh <- fmt.Errorf("worker %d checkpoint sync: %w", workerID, sErr)
						return
					}
					if _, sErr := svc.SyncExternalRun(ctx, agent.SyncRunInput{
						RunID:             dl.Run.ID,
						LeaseEpoch:        1,
						Phase:             agent.SyncPhaseFinal,
						Status:            agent.RunStatusCompleted,
						ContentMD:         "done",
						ExternalMessageID: fmt.Sprintf("msg-%d-%d", workerID, iter),
					}); sErr != nil {
						errCh <- fmt.Errorf("worker %d final sync: %w", workerID, sErr)
						return
					}
				default:
					ar, cErr := svc.CreateRun(ctx, agent.StartRunInput{
						OrgID:     tk.Org.ID,
						SpaceID:   sp.ID,
						SpaceSlug: sp.Slug,
						Engine:    "gateway",
						Prompt:    fmt.Sprintf("hold:%d-%d", workerID, iter),
						Wait:      false,
						Actor:     agent.Actor{UserID: tk.Owner.User.ID, OrgID: tk.Org.ID},
					})
					if cErr != nil {
						errCh <- fmt.Errorf("worker %d async CreateRun: %w", workerID, cErr)
						return
					}
					if _, lErr := svc.ListRuns(ctx, agent.ListRunsFilter{OrgID: tk.Org.ID, SpaceID: sp.ID, Limit: 10}); lErr != nil {
						errCh <- fmt.Errorf("worker %d ListRuns: %w", workerID, lErr)
						return
					}
					if _, kErr := svc.CancelRun(ctx, ar.Run.ID, "single_conn_cancel"); kErr != nil {
						errCh <- fmt.Errorf("worker %d CancelRun: %w", workerID, kErr)
						return
					}
					if _, rErr := svc.ReapStaleRuns(ctx); rErr != nil {
						errCh <- fmt.Errorf("worker %d ReapStaleRuns: %w", workerID, rErr)
						return
					}
				}
			}
		}(w)
	}

	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("MaxConns=1 deadlock/error detected: %v", e)
	}
}

// TestService_512MBGatewayRunAdmits36ConcurrentStreamsAndSeparatesKindPi verifies that
// pure-Go GatewayRunner runs use KindGatewayRun (2 MiB) admitting >= 32 concurrent runs
// on a 512 MiB host budget, while explicit `pi` CLI runs continue using KindPi (352 MiB).
func TestService_512MBGatewayRunAdmits36ConcurrentStreamsAndSeparatesKindPi(t *testing.T) {
	var heapBytes atomic.Uint64
	heapBytes.Store(145 << 20)

	adm := memory.NewAdmission(memory.Config{
		HostMemoryMB:    512,
		HeapInuseReader: heapBytes.Load,
	})

	memStore := newInMemoryTestRunStore()
	gateCh := make(chan struct{})
	var activeCount atomic.Int32

	svc := agent.NewService(
		memStore,
		adm,
		agent.RunnerFunc(func(rCtx context.Context, _ agent.RunRequest, _ func(agent.RunEvent)) (agent.RunResult, error) {
			activeCount.Add(1)
			select {
			case <-gateCh:
				return agent.RunResult{ContentMD: "done"}, nil
			case <-rCtx.Done():
				return agent.RunResult{}, rCtx.Err()
			}
		}),
	)
	t.Cleanup(func() { _ = svc.Close(context.Background()) })

	ctx := context.Background()
	orgs := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	spaceID := uuid.NewString()

	// Launch 36 concurrent pure-Go runs across 3 orgs (12 per org, <= 15 per-org cap, >= 32 required).
	runIDs := make([]string, 0, 36)
	for i := 0; i < 36; i++ {
		engine := ""
		if i%2 == 0 {
			engine = "gateway"
		}
		res, err := svc.CreateRun(ctx, agent.StartRunInput{
			OrgID:   orgs[i%len(orgs)],
			SpaceID: spaceID,
			Engine:  engine,
			Prompt:  fmt.Sprintf("stream-%d", i),
			Wait:    false,
		})
		if err != nil {
			t.Fatalf("expected pure-Go stream #%d to be admitted on 512 MiB budget, got: %v", i+1, err)
		}
		runIDs = append(runIDs, res.Run.ID)
	}

	snap := adm.Snapshot()
	if snap.ActiveByKind[memory.KindGatewayRun] != 36 || snap.UsedMB != 72 {
		t.Fatalf("expected 36 KindGatewayRun leases (72 MiB), got %+v", snap)
	}

	// While 72 MiB is in use (leaving 280 MiB < 352 MiB KindPi), an explicit `pi` CLI run blocks on KindPi!
	piCtx, piCancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer piCancel()
	_, piErr := svc.CreateRun(piCtx, agent.StartRunInput{
		OrgID:   orgs[0],
		SpaceID: spaceID,
		Engine:  "pi",
		Prompt:  "heavy cli subprocess",
		Wait:    false,
	})
	if !errors.Is(piErr, agent.ErrAdmissionDenied) {
		t.Fatalf("expected explicit engine='pi' to require KindPi (352 MiB) and fail timeout while 72 MiB active, got %v", piErr)
	}

	// Raising heap to HardHeapWatermarkBytes (360 MiB) rejects new gateway runs with ErrMemoryHighWatermark.
	heapBytes.Store(memory.HardHeapWatermarkBytes)
	_, hwErr := svc.CreateRun(ctx, agent.StartRunInput{
		OrgID:   uuid.NewString(),
		SpaceID: spaceID,
		Engine:  "gateway",
		Prompt:  "above hard watermark",
		Wait:    false,
	})
	if !errors.Is(hwErr, memory.ErrMemoryHighWatermark) || !errors.Is(hwErr, agent.ErrAdmissionDenied) {
		t.Fatalf("expected ErrMemoryHighWatermark wrapped in ErrAdmissionDenied, got %v", hwErr)
	}

	// Release all 36 streams and verify clean 0 MiB return.
	close(gateCh)
	for _, id := range runIDs {
		_, _, timedOut := svc.WaitRun(ctx, id, 5*time.Second)
		if timedOut {
			t.Fatalf("WaitRun(%s) timed out", id)
		}
	}
	if after := adm.Snapshot(); after.UsedMB != 0 || len(after.ActiveByKind) != 0 {
		t.Fatalf("expected UsedMB == 0 after 36 runs complete, got %+v", after)
	}
}

type inMemoryTestRunStore struct {
	mu   sync.Mutex
	runs map[string]agent.AgentRun
}

func newInMemoryTestRunStore() *inMemoryTestRunStore {
	return &inMemoryTestRunStore{runs: make(map[string]agent.AgentRun)}
}

func (s *inMemoryTestRunStore) CreateRun(_ context.Context, in agent.CreateRunInput) (agent.AgentRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := agent.AgentRun{
		ID:                uuid.NewString(),
		OrgID:             in.OrgID,
		SpaceID:           in.SpaceID,
		ConversationID:    in.ConversationID,
		TriggeredByUserID: in.TriggeredByUserID,
		OwnerNode:         in.OwnerNode,
		Engine:            in.Engine,
		ModelAlias:        in.ModelAlias,
		Mode:              in.Mode,
		Status:            in.Status,
		ExecutionLocality: in.ExecutionLocality,
		BillingMode:       in.BillingMode,
		RunnerMeta:        in.RunnerMeta,
		StartedAt:         time.Now().UTC(),
	}
	s.runs[r.ID] = r
	return r, nil
}

func (s *inMemoryTestRunStore) GetRun(_ context.Context, runID string) (agent.AgentRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok {
		return agent.AgentRun{}, agent.ErrNotFound
	}
	return r, nil
}

func (s *inMemoryTestRunStore) ListRuns(_ context.Context, _ string) ([]agent.AgentRun, error) {
	return nil, nil
}

func (s *inMemoryTestRunStore) ListRunsByFilter(_ context.Context, _ agent.ListRunsFilter) ([]agent.AgentRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]agent.AgentRun, 0, len(s.runs))
	for _, r := range s.runs {
		out = append(out, r)
	}
	return out, nil
}

func (s *inMemoryTestRunStore) UpdateRunStatus(_ context.Context, runID, status, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok {
		return agent.ErrNotFound
	}
	r.Status = status
	r.Error = errMsg
	s.runs[runID] = r
	return nil
}

func (s *inMemoryTestRunStore) UpdateRunContextManifest(_ context.Context, runID string, manifest json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok {
		return agent.ErrNotFound
	}
	r.ContextManifest = manifest
	s.runs[runID] = r
	return nil
}

func (s *inMemoryTestRunStore) UpdateRunSync(_ context.Context, in agent.UpdateRunSyncInput) (agent.AgentRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[in.RunID]
	if !ok {
		return agent.AgentRun{}, agent.ErrNotFound
	}
	if in.OnlyIfActive && agent.IsTerminalRunStatus(r.Status) {
		return agent.AgentRun{}, agent.ErrConflict
	}
	r.Status = in.Status
	r.Error = in.Error
	if len(in.RunnerMeta) > 0 {
		r.RunnerMeta = in.RunnerMeta
	}
	s.runs[in.RunID] = r
	return r, nil
}

func (s *inMemoryTestRunStore) AbortRun(_ context.Context, runID, reason string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok || agent.IsTerminalRunStatus(r.Status) {
		return false, nil
	}
	r.Status = agent.RunStatusAborted
	r.Error = reason
	s.runs[runID] = r
	return true, nil
}

func (s *inMemoryTestRunStore) AbortActiveRunsByConversation(_ context.Context, _, _ string) ([]string, error) {
	return nil, nil
}

func (s *inMemoryTestRunStore) AbortActiveRunsByOrg(_ context.Context, _, _ string) ([]agent.AbortedRunRef, error) {
	return nil, nil
}
