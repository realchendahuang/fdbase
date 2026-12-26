package workflows

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fdbase/fdbase/server/internal/storage"
)

func openSingleConnWorkflowsPG(t *testing.T) (*pgxpool.Pool, string, string, string) {
	t.Helper()

	var candidates []string
	for _, key := range []string{"TEST_DATABASE_URL", "FDBASE_DATABASE_URL", "DATABASE_URL"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			candidates = append(candidates, v)
		}
	}
	if len(candidates) == 0 {
		candidates = []string{
			"postgres://fdbase:fdbase_change_me@127.0.0.1:5435/fdbase?sslmode=disable",
			"postgres://fdbox:fdbox_change_me@127.0.0.1:5435/fdbox?sslmode=disable",
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	var adminPool *pgxpool.Pool
	var baseDSN string
	var lastErr error
	for _, cand := range candidates {
		p, err := pgxpool.New(ctx, cand)
		if err != nil {
			lastErr = err
			continue
		}
		if err := p.Ping(ctx); err != nil {
			lastErr = err
			p.Close()
			continue
		}
		adminPool = p
		baseDSN = cand
		break
	}
	if adminPool == nil {
		t.Skipf("PG17 unreachable for single-conn workflow deadlock test: %v", lastErr)
	}

	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	dbName := "fdbase_wf_1conn_" + hex.EncodeToString(rnd[:])
	if _, err := adminPool.Exec(ctx, fmt.Sprintf(`CREATE DATABASE %s`, dbName)); err != nil {
		adminPool.Close()
		t.Fatalf("create isolated db %s: %v", dbName, err)
	}
	t.Cleanup(func() {
		defer adminPool.Close()
		cCtx, cCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cCancel()
		_, _ = adminPool.Exec(cCtx, fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE)`, dbName))
	})

	u, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	u.Path = "/" + dbName

	// Run schema migrations on a temporary setup pool, then close it and open a strict MaxConns=1 pool.
	setupPool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatalf("connect setup pool: %v", err)
	}
	if err := storage.Migrate(ctx, setupPool); err != nil {
		setupPool.Close()
		t.Fatalf("storage.Migrate: %v", err)
	}
	if err := Migrate(ctx, setupPool); err != nil {
		setupPool.Close()
		t.Fatalf("workflows.Migrate: %v", err)
	}

	var orgID, userID, spaceID string
	if err := setupPool.QueryRow(ctx, `
		INSERT INTO organizations (slug, name, mode, base_currency, default_locale, default_timezone)
		VALUES ('wf-1conn-org', 'WF 1Conn Org', 'enterprise', 'USD', 'en', 'UTC')
		RETURNING id::text
	`).Scan(&orgID); err != nil {
		setupPool.Close()
		t.Fatalf("seed org: %v", err)
	}
	if err := setupPool.QueryRow(ctx, `
		INSERT INTO users (org_id, username, email, display_name, role, status)
		VALUES ($1::uuid, 'wf_1conn_owner', 'wf_1conn_owner@test.local', 'Owner', 'owner', 'active')
		RETURNING id::text
	`, orgID).Scan(&userID); err != nil {
		setupPool.Close()
		t.Fatalf("seed user: %v", err)
	}
	if err := setupPool.QueryRow(ctx, `
		INSERT INTO spaces (org_id, owner_id, kind, slug, name, mount_path)
		VALUES ($1::uuid, $2::uuid, 'team', 'wf-1conn-space', 'WF 1Conn Space', '/tmp/fdbase-wf-1conn')
		RETURNING id::text
	`, orgID, userID).Scan(&spaceID); err != nil {
		setupPool.Close()
		t.Fatalf("seed space: %v", err)
	}
	setupPool.Close()

	poolCfg, err := pgxpool.ParseConfig(u.String())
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

	return singlePool, orgID, spaceID, userID
}

// TestSingleConnNoDeadlock enforces ADR-0017 Phase 0 gate G-P0-02 (PM-415):
// Under a strict single-connection PostgreSQL pool (MaxConns=1), 16 concurrent goroutines
// creating, triggering, suspending, resuming, and querying DAG v2 workflows must complete
// within 25s with zero nested-cursor connection deadlocks.
func TestSingleConnNoDeadlock(t *testing.T) {
	singlePool, orgID, spaceID, _ := openSingleConnWorkflowsPG(t)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	var approvalSeq atomic.Int64
	exec := ActionExecutorFuncs{
		CreateApprovalFunc: func(_ context.Context, sc StepContext, _ ApprovalCreateRequest) (string, json.RawMessage, error) {
			id := fmt.Sprintf("apv-1conn-%s-%d", sc.NodeID, approvalSeq.Add(1))
			out, _ := json.Marshal(map[string]any{"approval_id": id})
			return id, out, nil
		},
		NotifyFunc: func(_ context.Context, sc StepContext, _ json.RawMessage) (json.RawMessage, error) {
			return json.Marshal(map[string]any{"notified": sc.NodeID})
		},
	}
	svc := NewService(singlePool, exec, nil)

	// Workflow A: pure DAG v2 with parallel branches + QuickJS Code node.
	fastGraph := WorkflowGraph{
		SchemaVersion: 2,
		Nodes: []WorkflowNode{
			{ID: "trig", Type: NodeTypeTrigger},
			{ID: "js", Type: NodeTypeCode, Config: json.RawMessage(`{"code":"return { total: (trigger.v || 1) * 2 };"}`)},
			{ID: "note", Type: StepTypeNotify, Config: json.RawMessage(`{"title":"ok"}`)},
			{ID: "join", Type: NodeTypeMerge, JoinMode: JoinModeAll},
		},
		Edges: []WorkflowEdge{
			{ID: "e1", Source: "trig", Target: "js"},
			{ID: "e2", Source: "trig", Target: "note"},
			{ID: "e3", Source: "js", Target: "join"},
			{ID: "e4", Source: "note", Target: "join"},
		},
	}
	wfFast, err := svc.CreateWorkflow(ctx, CreateWorkflowInput{
		OrgID:         orgID,
		SpaceID:       spaceID,
		Name:          "1Conn Fast DAG",
		TriggerType:   TriggerManual,
		SchemaVersion: 2,
		Graph:         &fastGraph,
	})
	if err != nil {
		t.Fatalf("CreateWorkflow fast: %v", err)
	}

	// Workflow B: 0-RAM suspension & resume via approval_gate.
	waitGraph := WorkflowGraph{
		SchemaVersion: 2,
		Nodes: []WorkflowNode{
			{ID: "trig", Type: NodeTypeTrigger},
			{ID: "gate", Type: StepTypeApprovalGate, Config: json.RawMessage(`{"title":"Sign-off"}`)},
			{ID: "done", Type: StepTypeNotify, Config: json.RawMessage(`{"title":"approved"}`)},
		},
		Edges: []WorkflowEdge{
			{ID: "e1", Source: "trig", Target: "gate"},
			{ID: "e2", Source: "gate", SourceHandle: "approved", Target: "done"},
		},
	}
	wfWait, err := svc.CreateWorkflow(ctx, CreateWorkflowInput{
		OrgID:         orgID,
		SpaceID:       spaceID,
		Name:          "1Conn Suspend Resume DAG",
		TriggerType:   TriggerManual,
		SchemaVersion: 2,
		Graph:         &waitGraph,
	})
	if err != nil {
		t.Fatalf("CreateWorkflow wait: %v", err)
	}

	const workers = 16
	var wg sync.WaitGroup
	errCh := make(chan error, workers*3)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for iter := 0; iter < 2; iter++ {
				if (workerID+iter)%2 == 0 {
					run, rErr := svc.TriggerRun(ctx, wfFast.ID, TriggerRunInput{
						TriggerEvent: json.RawMessage(fmt.Sprintf(`{"v":%d}`, workerID+1)),
					})
					if rErr != nil {
						errCh <- fmt.Errorf("worker %d TriggerRun fast: %w", workerID, rErr)
						return
					}
					if run.Status != RunStatusSucceeded {
						errCh <- fmt.Errorf("worker %d fast status=%s err=%s", workerID, run.Status, run.Error)
						return
					}
					if _, gErr := svc.GetRunWithNodes(ctx, run.ID); gErr != nil {
						errCh <- fmt.Errorf("worker %d GetRunWithNodes: %w", workerID, gErr)
						return
					}
				} else {
					run, rErr := svc.TriggerRun(ctx, wfWait.ID, TriggerRunInput{
						TriggerEvent: json.RawMessage(fmt.Sprintf(`{"worker":%d}`, workerID)),
					})
					if rErr != nil {
						errCh <- fmt.Errorf("worker %d TriggerRun wait: %w", workerID, rErr)
						return
					}
					var apvKey string
					for _, wt := range run.Waits {
						if wt.WaitKind == WaitKindApproval {
							apvKey = wt.ExternalKey
							break
						}
					}
					if apvKey == "" {
						errCh <- fmt.Errorf("worker %d missing approval wait on run %s", workerID, run.ID)
						return
					}
					resumed, resErr := svc.ResumeFromApproval(ctx, apvKey, DecisionApproved)
					if resErr != nil {
						errCh <- fmt.Errorf("worker %d ResumeFromApproval: %w", workerID, resErr)
						return
					}
					if resumed.Status != RunStatusSucceeded {
						errCh <- fmt.Errorf("worker %d resumed status=%s err=%s", workerID, resumed.Status, resumed.Error)
						return
					}
				}
				if _, lErr := svc.ListRuns(ctx, wfFast.ID, 5); lErr != nil {
					errCh <- fmt.Errorf("worker %d ListRuns: %w", workerID, lErr)
					return
				}
			}
		}(w)
	}

	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("MaxConns=1 workflow deadlock/error detected: %v", e)
	}
}
