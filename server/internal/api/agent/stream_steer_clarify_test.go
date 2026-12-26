package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/internal/platform/memory"
	runtimeagent "github.com/fdbase/fdbase/server/internal/runtime/agent"
)

type memRunStore struct {
	mu   sync.Mutex
	runs map[string]runtimeagent.AgentRun
}

func newMemRunStore() *memRunStore {
	return &memRunStore{runs: make(map[string]runtimeagent.AgentRun)}
}

func (m *memRunStore) CreateRun(_ context.Context, in runtimeagent.CreateRunInput) (runtimeagent.AgentRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := uuid.NewString()
	now := time.Now().UTC()
	run := runtimeagent.AgentRun{
		ID:                id,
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
		StartedAt:         now,
	}
	m.runs[id] = run
	return run, nil
}

func (m *memRunStore) GetRun(_ context.Context, runID string) (runtimeagent.AgentRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[runID]
	if !ok {
		return runtimeagent.AgentRun{}, runtimeagent.ErrNotFound
	}
	return r, nil
}

func (m *memRunStore) ListRuns(_ context.Context, convID string) ([]runtimeagent.AgentRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]runtimeagent.AgentRun, 0, len(m.runs))
	for _, r := range m.runs {
		if convID == "" || r.ConversationID == convID {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memRunStore) ListRunsByFilter(_ context.Context, _ runtimeagent.ListRunsFilter) ([]runtimeagent.AgentRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]runtimeagent.AgentRun, 0, len(m.runs))
	for _, r := range m.runs {
		out = append(out, r)
	}
	return out, nil
}

func (m *memRunStore) UpdateRunStatus(_ context.Context, runID, status, errMsg string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[runID]
	if !ok {
		return runtimeagent.ErrNotFound
	}
	r.Status = status
	r.Error = errMsg
	if runtimeagent.IsTerminalRunStatus(status) {
		now := time.Now().UTC()
		r.FinishedAt = &now
	}
	m.runs[runID] = r
	return nil
}

func (m *memRunStore) UpdateRunContextManifest(_ context.Context, runID string, manifest json.RawMessage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[runID]
	if !ok {
		return runtimeagent.ErrNotFound
	}
	r.ContextManifest = manifest
	m.runs[runID] = r
	return nil
}

func (m *memRunStore) UpdateRunSync(_ context.Context, in runtimeagent.UpdateRunSyncInput) (runtimeagent.AgentRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[in.RunID]
	if !ok {
		return runtimeagent.AgentRun{}, runtimeagent.ErrNotFound
	}
	if in.OnlyIfActive && runtimeagent.IsTerminalRunStatus(r.Status) {
		return runtimeagent.AgentRun{}, runtimeagent.ErrConflict
	}
	if in.Status != "" {
		r.Status = in.Status
	}
	if in.Error != "" {
		r.Error = in.Error
	}
	if len(in.RunnerMeta) > 0 {
		r.RunnerMeta = in.RunnerMeta
	}
	if runtimeagent.IsTerminalRunStatus(r.Status) {
		now := time.Now().UTC()
		r.FinishedAt = &now
	}
	m.runs[in.RunID] = r
	return r, nil
}

func (m *memRunStore) AbortRun(_ context.Context, runID, reason string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[runID]
	if !ok {
		return false, runtimeagent.ErrNotFound
	}
	r.Status = runtimeagent.RunStatusAborted
	r.Error = reason
	now := time.Now().UTC()
	r.FinishedAt = &now
	m.runs[runID] = r
	return true, nil
}

func (m *memRunStore) AbortActiveRunsByConversation(_ context.Context, _, _ string) ([]string, error) {
	return nil, nil
}

func (m *memRunStore) AbortActiveRunsByOrg(_ context.Context, _, _ string) ([]runtimeagent.AbortedRunRef, error) {
	return nil, nil
}

func buildTestAgentRouter(svc *runtimeagent.Service) chi.Router {
	r := chi.NewRouter()
	h := &Handler{Agent: svc}
	h.RegisterRaw(r, func(method, pattern string, hf http.HandlerFunc) {
		r.Method(method, pattern, hf)
	})
	api := humachi.New(r, huma.DefaultConfig("FDBase Test", "1.0.0"))
	h.RegisterHuma(api)
	return r
}

func TestAgentRunEventsSSE_LiveAndTerminalSnapshot(t *testing.T) {
	store := newMemRunStore()
	gate := make(chan struct{})
	runner := runtimeagent.RunnerFunc(func(ctx context.Context, req runtimeagent.RunRequest, emit func(runtimeagent.RunEvent)) (runtimeagent.RunResult, error) {
		emit(runtimeagent.RunEvent{Type: runtimeagent.RunEventThinkingDelta, Delta: "planning..."})
		emit(runtimeagent.RunEvent{Type: runtimeagent.RunEventToolStart, ToolCallID: "tc-1", ToolName: "kb_search"})
		emit(runtimeagent.RunEvent{Type: runtimeagent.RunEventToolEnd, ToolCallID: "tc-1", ToolName: "kb_search"})
		<-gate
		emit(runtimeagent.RunEvent{Type: runtimeagent.RunEventTextDelta, Delta: "final answer"})
		return runtimeagent.RunResult{ContentMD: "final answer"}, nil
	})
	svc := runtimeagent.NewService(store, memory.NewAdmission(memory.Config{}), runner,
		runtimeagent.WithOwnerNode("node-a"),
		runtimeagent.WithRingRetainAfterClose(0),
	)
	router := buildTestAgentRouter(svc)

	orgID := uuid.NewString()
	spaceID := uuid.NewString()
	res, err := svc.CreateRun(context.Background(), runtimeagent.StartRunInput{
		OrgID:   orgID,
		SpaceID: spaceID,
		Prompt:  "analyze Q4",
		Engine:  "gateway",
		Actor:   runtimeagent.Actor{OrgID: orgID, UserID: "user-1"},
	})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	// Open SSE stream while run is active, then release gate so terminal frame arrives.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/agent/runs/"+res.Run.ID+"/events", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		router.ServeHTTP(rec, req)
	}()

	time.Sleep(30 * time.Millisecond)
	close(gate)
	<-done

	if rec.Code != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"event: thinking.delta",
		"event: tool.start",
		"event: tool.end",
		"event: text.delta",
		"event: run.terminal",
		`"reason":"completed"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("SSE body missing %q:\n%s", want, body)
		}
	}

	// Now ring is evicted (retain=0); reconnecting to /events must emit DB terminal snapshot + run.terminal.
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/agent/runs/"+res.Run.ID+"/events", nil)
	router.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("snapshot SSE status = %d, want 200", rec2.Code)
	}
	snapBody := rec2.Body.String()
	if !strings.Contains(snapBody, "final answer") || !strings.Contains(snapBody, "event: run.terminal") {
		t.Fatalf("expected terminal DB snapshot frames, got:\n%s", snapBody)
	}
}

func TestAgentRunSteerAndClarifyEndpoints(t *testing.T) {
	store := newMemRunStore()
	clarifyReady := make(chan struct{})
	var clarifyAns map[string]any

	runner := runtimeagent.RunnerFunc(func(ctx context.Context, req runtimeagent.RunRequest, emit func(runtimeagent.RunEvent)) (runtimeagent.RunResult, error) {
		ctrl := runtimeagent.ActiveRunControllerFromContext(ctx)
		if ctrl != nil {
			go func() {
				time.Sleep(15 * time.Millisecond)
				close(clarifyReady)
			}()
			ans, err := ctrl.RequestClarify(ctx, contracts.ClarifyQuestion{
				QuestionID: "q-currency",
				Title:      "Select currency",
			})
			if err != nil {
				return runtimeagent.RunResult{}, err
			}
			clarifyAns = ans
		}
		return runtimeagent.RunResult{ContentMD: "done"}, nil
	})
	svc := runtimeagent.NewService(store, memory.NewAdmission(memory.Config{}), runner, runtimeagent.WithOwnerNode("node-a"))
	router := buildTestAgentRouter(svc)

	orgID := uuid.NewString()
	spaceID := uuid.NewString()
	res, err := svc.CreateRun(context.Background(), runtimeagent.StartRunInput{
		OrgID:   orgID,
		SpaceID: spaceID,
		Prompt:  "run report",
		Engine:  "gateway",
		Actor:   runtimeagent.Actor{OrgID: orgID},
	})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	<-clarifyReady

	// Steer mid-flight + idempotent replay.
	steerBody := `{"mode":"interrupt","content":"use USD","client_send_key":"send-key-1"}`
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodPost, "/api/v1/agent/runs/"+res.Run.ID+"/steer", bytes.NewBufferString(steerBody))
	req1.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("steer status = %d, body=%s", rec1.Code, rec1.Body.String())
	}
	var steerResp runtimeagent.SteerRunResponse
	if err := json.Unmarshal(rec1.Body.Bytes(), &steerResp); err != nil || !steerResp.Accepted || steerResp.Deduplicated {
		t.Fatalf("unexpected steer response: %+v err=%v", steerResp, err)
	}

	// Clarify answer resumes runner to completion.
	clarifyBody := `{"answers":{"currency":"USD"}}`
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/agent/runs/"+res.Run.ID+"/clarify/q-currency", bytes.NewBufferString(clarifyBody))
	req2.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("clarify status = %d, body=%s", rec2.Code, rec2.Body.String())
	}

	svc.WaitRun(context.Background(), res.Run.ID, 2*time.Second)
	if clarifyAns["currency"] != "USD" {
		t.Fatalf("expected runner to receive clarify answer USD, got %+v", clarifyAns)
	}

	// Phase D: steering a terminal run must return HTTP 409 Conflict.
	rec3 := httptest.NewRecorder()
	req3 := httptest.NewRequest(http.MethodPost, "/api/v1/agent/runs/"+res.Run.ID+"/steer", bytes.NewBufferString(`{"mode":"append","content":"late","client_send_key":"send-key-2"}`))
	req3.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusConflict {
		t.Fatalf("Phase D steer status = %d, want 409; body=%s", rec3.Code, rec3.Body.String())
	}
}
