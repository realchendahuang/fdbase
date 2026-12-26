package agent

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

	"github.com/fdbase/fdbase/server/internal/core/gateway"
	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/internal/platform/memory"
)

// singleConnMemRunStore simulates a strict MaxConns=1 PostgreSQL pool where every store call
// acquires a 1-slot connection semaphore before reading/writing `agent_runs`. Any nested DB
// call while holding a connection immediately deadlocks until context timeout.
type singleConnMemRunStore struct {
	connSem chan struct{}
	mu      sync.Mutex
	runs    map[string]AgentRun
}

func newSingleConnMemRunStore() *singleConnMemRunStore {
	return &singleConnMemRunStore{
		connSem: make(chan struct{}, 1),
		runs:    make(map[string]AgentRun),
	}
}

func (s *singleConnMemRunStore) withConn(ctx context.Context, fn func() error) error {
	select {
	case s.connSem <- struct{}{}:
		defer func() { <-s.connSem }()
	case <-ctx.Done():
		return ctx.Err()
	}
	return fn()
}

func (s *singleConnMemRunStore) CreateRun(ctx context.Context, in CreateRunInput) (AgentRun, error) {
	var out AgentRun
	err := s.withConn(ctx, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		id := uuid.NewString()
		run := AgentRun{
			ID:                id,
			OrgID:             in.OrgID,
			SpaceID:           in.SpaceID,
			ConversationID:    in.ConversationID,
			TriggeredByUserID: in.TriggeredByUserID,
			OwnerNode:         in.OwnerNode,
			Engine:            in.Engine,
			ModelAlias:        in.ModelAlias,
			Mode:              in.Mode,
			Status:            defaultIfEmpty(in.Status, RunStatusQueued),
			ParentRunID:       in.ParentRunID,
			ExecutionLocality: in.ExecutionLocality,
			BillingMode:       in.BillingMode,
			RunnerMeta:        in.RunnerMeta,
			StartedAt:         time.Now().UTC(),
		}
		s.runs[id] = run
		out = run
		return nil
	})
	return out, err
}

func (s *singleConnMemRunStore) GetRun(ctx context.Context, id string) (AgentRun, error) {
	var out AgentRun
	err := s.withConn(ctx, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		r, ok := s.runs[id]
		if !ok {
			return ErrNotFound
		}
		out = r
		return nil
	})
	return out, err
}

func (s *singleConnMemRunStore) UpdateRunStatus(ctx context.Context, id, status, errMsg string) error {
	return s.withConn(ctx, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		r, ok := s.runs[id]
		if !ok {
			return ErrNotFound
		}
		r.Status = status
		r.Error = errMsg
		if IsTerminalRunStatus(status) {
			now := time.Now().UTC()
			r.FinishedAt = &now
		}
		s.runs[id] = r
		return nil
	})
}

func (s *singleConnMemRunStore) UpdateRunSync(ctx context.Context, in UpdateRunSyncInput) (AgentRun, error) {
	var out AgentRun
	err := s.withConn(ctx, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		r, ok := s.runs[in.RunID]
		if !ok {
			return ErrNotFound
		}
		if in.OnlyIfActive && IsTerminalRunStatus(r.Status) {
			return ErrConflict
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
		if IsTerminalRunStatus(r.Status) {
			now := time.Now().UTC()
			r.FinishedAt = &now
		}
		s.runs[in.RunID] = r
		out = r
		return nil
	})
	return out, err
}

func (s *singleConnMemRunStore) UpdateRunContextManifest(ctx context.Context, id string, manifest json.RawMessage) error {
	return s.withConn(ctx, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		r, ok := s.runs[id]
		if !ok {
			return ErrNotFound
		}
		r.ContextManifest = manifest
		s.runs[id] = r
		return nil
	})
}

func (s *singleConnMemRunStore) ListRuns(ctx context.Context, convID string) ([]AgentRun, error) {
	return s.ListRunsByFilter(ctx, ListRunsFilter{ConversationID: convID})
}

func (s *singleConnMemRunStore) ListRunsByFilter(ctx context.Context, filter ListRunsFilter) ([]AgentRun, error) {
	var out []AgentRun
	err := s.withConn(ctx, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, r := range s.runs {
			if filter.OrgID != "" && r.OrgID != filter.OrgID {
				continue
			}
			out = append(out, r)
		}
		return nil
	})
	return out, err
}

func (s *singleConnMemRunStore) AbortRun(ctx context.Context, id, reason string) (bool, error) {
	var aborted bool
	err := s.withConn(ctx, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		r, ok := s.runs[id]
		if !ok {
			return ErrNotFound
		}
		if !IsTerminalRunStatus(r.Status) {
			r.Status = RunStatusAborted
			r.Error = reason
			now := time.Now().UTC()
			r.FinishedAt = &now
			s.runs[id] = r
			aborted = true
		}
		return nil
	})
	return aborted, err
}

func (s *singleConnMemRunStore) AbortActiveRunsByConversation(ctx context.Context, convID, reason string) ([]string, error) {
	var ids []string
	err := s.withConn(ctx, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		for id, r := range s.runs {
			if r.ConversationID == convID && !IsTerminalRunStatus(r.Status) {
				r.Status = RunStatusAborted
				r.Error = reason
				s.runs[id] = r
				ids = append(ids, id)
			}
		}
		return nil
	})
	return ids, err
}

func (s *singleConnMemRunStore) AbortActiveRunsByOrg(ctx context.Context, orgID, reason string) ([]AbortedRunRef, error) {
	var refs []AbortedRunRef
	err := s.withConn(ctx, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		for id, r := range s.runs {
			if (orgID == "" || r.OrgID == orgID) && !IsTerminalRunStatus(r.Status) {
				r.Status = RunStatusAborted
				r.Error = reason
				s.runs[id] = r
				refs = append(refs, AbortedRunRef{RunID: id, ConversationID: r.ConversationID})
			}
		}
		return nil
	})
	return refs, err
}

func TestSubagent_DepthGuard_And_IsolatedContextBlindReview(t *testing.T) {
	store := newSingleConnMemRunStore()
	adm := memory.NewAdmission(memory.Config{HostMemoryMB: 1024, MaxGatewayRunsGlobal: 50, MaxGatewayRunsPerOrg: 15})

	var (
		mu                  sync.Mutex
		capturedSubMessages []gateway.ChatMessage
		capturedSubTools    []string
	)
	var parentTurn atomic.Int32
	var childTurn atomic.Int32

	gwClient := stubGatewayChatClientFunc(func(_ context.Context, req gateway.ChatRequest, _ func(gateway.ChatDelta)) (gateway.ChatResponse, error) {
		// Identify whether this is the parent run or the child blind-review run.
		isChild := false
		for _, m := range req.Messages {
			if m.Role == "user" && strings.Contains(m.Content, "BLIND_AUDIT_TASK") {
				isChild = true
			}
		}
		if isChild {
			turn := childTurn.Add(1)
			if turn == 1 {
				mu.Lock()
				capturedSubMessages = append([]gateway.ChatMessage(nil), req.Messages...)
				for _, td := range req.Tools {
					capturedSubTools = append(capturedSubTools, td.Name)
				}
				mu.Unlock()
				// Deliberately attempt recursive depth > 1 spawn_subagent call from inside child!
				return gateway.ChatResponse{
					ToolCalls: []gateway.ChatToolCall{{
						ID:   "child-rec-1",
						Type: "function",
						Function: gateway.ChatToolFunctionCall{
							Name:      SpawnSubagentToolName,
							Arguments: `{"task_prompt":"grandchild attempt"}`,
						},
					}},
				}, nil
			}
			// Verify the tool error message explicitly rejected depth > 1.
			lastTool := req.Messages[len(req.Messages)-1].Content
			return gateway.ChatResponse{Content: "child_saw:" + lastTool}, nil
		}

		// Parent run: turn 1 spawns blind-review subagent; turn 2 synthesizes.
		if parentTurn.Add(1) == 1 {
			return gateway.ChatResponse{
				ToolCalls: []gateway.ChatToolCall{{
					ID:   "parent-tc-1",
					Type: "function",
					Function: gateway.ChatToolFunctionCall{
						Name:      SpawnSubagentToolName,
						Arguments: `{"task_prompt":"BLIND_AUDIT_TASK","role":"盲审核对员","isolated_context":true}`,
					},
				}},
			}, nil
		}
		return gateway.ChatResponse{Content: "parent_done:" + req.Messages[len(req.Messages)-1].Content}, nil
	})

	runner := NewGatewayRunner(GatewayRunnerConfig{
		Client: gwClient,
		Context: ContextProviderFunc(func(_ context.Context, _ RunRequest) (PromptContext, error) {
			return PromptContext{
				History: []Message{
					{ID: 1, Seq: 1, SenderType: SenderUser, ContentMD: "TOP_SECRET_PARENT_HISTORY_XYZ"},
				},
				SpaceMemoryMD: "TOP_SECRET_SPACE_MEMORY_XYZ",
				ConvMemoryMD:  "TOP_SECRET_CONV_MEMORY_XYZ",
			}, nil
		}),
	})

	svc := NewService(store, adm, runner)
	orgID, spaceID, userID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	res, err := svc.CreateRun(context.Background(), StartRunInput{
		OrgID:          orgID,
		SpaceID:        spaceID,
		SpaceSlug:      "eng",
		ConversationID: uuid.NewString(),
		Engine:         "gateway",
		Prompt:         "Delegate blind audit",
		Actor:          Actor{UserID: userID, OrgID: orgID, Role: "member"},
		Wait:           true,
		Timeout:        10 * time.Second,
	})
	if err != nil {
		t.Fatalf("CreateRun failed: %v", err)
	}
	if !strings.Contains(res.Output, ErrSubagentDepthExceeded.Error()) {
		t.Fatalf("expected child depth>1 rejection echoed in output, got: %q", res.Output)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, tn := range capturedSubTools {
		if tn == SpawnSubagentToolName || tn == WaitSubagentToolName {
			t.Fatalf("depth <= 1 violation: subagent exposed forbidden tool %q", tn)
		}
	}
	for _, m := range capturedSubMessages {
		if strings.Contains(m.Content, "TOP_SECRET_PARENT_HISTORY_XYZ") ||
			strings.Contains(m.Content, "TOP_SECRET_SPACE_MEMORY_XYZ") ||
			strings.Contains(m.Content, "TOP_SECRET_CONV_MEMORY_XYZ") {
			t.Fatalf("isolated_context violation: parent history/memory leaked into child message: %q", m.Content)
		}
	}
}

func TestSubagent_ConcurrencyLimit4_And_TotalLimit12(t *testing.T) {
	store := newSingleConnMemRunStore()
	adm := memory.NewAdmission(memory.Config{HostMemoryMB: 1024, MaxGatewayRunsGlobal: 50, MaxGatewayRunsPerOrg: 20})

	blockCh := make(chan struct{})
	svc := NewService(store, adm, RunnerFunc(func(ctx context.Context, req RunRequest, _ func(RunEvent)) (RunResult, error) {
		if strings.HasPrefix(req.UserMessage.ContentMD, "hold") {
			select {
			case <-blockCh:
				return RunResult{ContentMD: "done"}, nil
			case <-ctx.Done():
				return RunResult{}, ctx.Err()
			}
		}
		return RunResult{ContentMD: "fast-done"}, nil
	}))

	orgID, spaceID := uuid.NewString(), uuid.NewString()
	parentRun := AgentRun{ID: uuid.NewString(), OrgID: orgID, SpaceID: spaceID}
	parentActive := &activeHeadlessRun{runID: parentRun.ID, ring: NewRunEventRing(parentRun.ID, RunEventRingConfig{})}
	mgr := NewSubagentManager(svc, parentActive, RunRequest{
		OrgID: orgID, SpaceID: spaceID, Run: parentRun, Actor: Actor{OrgID: orgID, UserID: uuid.NewString()},
	})

	// 1. Spawn 4 concurrent background subagents -> all succeed.
	var bgIDs []string
	for i := 0; i < MaxConcurrentSubagentsPerRun; i++ {
		args, _ := json.Marshal(map[string]any{
			"task_prompt":       fmt.Sprintf("hold-%d", i),
			"role":              fmt.Sprintf("worker-%d", i),
			"run_in_background": true,
		})
		res, err := mgr.ExecuteTool(context.Background(), ToolInvocation{
			ToolName: SpawnSubagentToolName, ToolCallID: fmt.Sprintf("tc-%d", i), Arguments: args,
		})
		if err != nil || res.IsError {
			t.Fatalf("spawn #%d failed unexpectedly: err=%v content=%s", i+1, err, res.Content)
		}
		var data struct {
			SubagentRunID string `json:"subagent_run_id"`
		}
		_ = json.Unmarshal(res.Data, &data)
		bgIDs = append(bgIDs, data.SubagentRunID)
	}

	// 2. 5th concurrent subagent MUST be rejected with ErrSubagentConcurrencyLimit.
	fifthArgs, _ := json.Marshal(map[string]any{"task_prompt": "hold-5", "run_in_background": true})
	fifthRes, _ := mgr.ExecuteTool(context.Background(), ToolInvocation{
		ToolName: SpawnSubagentToolName, ToolCallID: "tc-5", Arguments: fifthArgs,
	})
	if !fifthRes.IsError || !strings.Contains(fifthRes.Content, ErrSubagentConcurrencyLimit.Error()) {
		t.Fatalf("expected concurrency cap error on 5th active subagent, got: %+v", fifthRes)
	}

	// Unblock first 4 and wait for them to finish.
	close(blockCh)
	for _, id := range bgIDs {
		wArgs, _ := json.Marshal(map[string]any{"subagent_run_id": id, "timeout_sec": 5})
		wRes, _ := mgr.ExecuteTool(context.Background(), ToolInvocation{ToolName: WaitSubagentToolName, Arguments: wArgs})
		if wRes.IsError {
			t.Fatalf("wait_subagent(%s) failed: %s", id, wRes.Content)
		}
	}

	// 3. Spawn remaining 8 sequentially (total 4 + 8 = 12) -> succeed; 13th MUST fail with ErrSubagentTotalLimit.
	for i := MaxConcurrentSubagentsPerRun; i < MaxTotalSubagentsPerRun; i++ {
		args, _ := json.Marshal(map[string]any{"task_prompt": fmt.Sprintf("fast-%d", i)})
		res, _ := mgr.ExecuteTool(context.Background(), ToolInvocation{ToolName: SpawnSubagentToolName, Arguments: args})
		if res.IsError {
			t.Fatalf("sequential spawn #%d failed: %s", i+1, res.Content)
		}
	}
	overArgs, _ := json.Marshal(map[string]any{"task_prompt": "fast-13"})
	overRes, _ := mgr.ExecuteTool(context.Background(), ToolInvocation{ToolName: SpawnSubagentToolName, Arguments: overArgs})
	if !overRes.IsError || !strings.Contains(overRes.Content, ErrSubagentTotalLimit.Error()) {
		t.Fatalf("expected lifetime total limit error on 13th subagent, got: %+v", overRes)
	}
}

func TestSubagent_SteerPromotesForegroundToBackground_And_WaitRetrievesResult(t *testing.T) {
	store := newSingleConnMemRunStore()
	adm := memory.NewAdmission(memory.Config{HostMemoryMB: 1024, MaxGatewayRunsGlobal: 50, MaxGatewayRunsPerOrg: 15})

	subStarted := make(chan struct{})
	subRelease := make(chan struct{})

	svc := NewService(store, adm, RunnerFunc(func(ctx context.Context, req RunRequest, emit func(RunEvent)) (RunResult, error) {
		if req.Run.ParentRunID != "" {
			// Child subagent: emit streaming deltas + tool event, then wait until released.
			emit(RunEvent{Type: RunEventToolStart, ToolCallID: "sub-t1", ToolName: "kb_search"})
			emit(RunEvent{Type: RunEventTextDelta, Delta: "chunk-1 "})
			emit(RunEvent{Type: RunEventTextDelta, Delta: "chunk-2"})
			close(subStarted)
			select {
			case <-subRelease:
				emit(RunEvent{Type: RunEventToolEnd, ToolCallID: "sub-t1", ToolName: "kb_search"})
				return RunResult{ContentMD: "FINAL_SUBAGENT_ANALYSIS_42"}, nil
			case <-ctx.Done():
				return RunResult{}, ctx.Err()
			}
		}

		// Parent run: invoke foreground spawn_subagent, expect steer promotion, then wait_subagent.
		mgr := SubagentManagerFromContext(ctx)
		if mgr == nil {
			return RunResult{}, errors.New("missing SubagentManager in parent ctx")
		}
		spawnArgs, _ := json.Marshal(map[string]any{
			"task_prompt": "long financial reconciliation",
			"role":        "财务核对员",
		})
		spawnRes, err := mgr.ExecuteTool(ctx, ToolInvocation{
			ToolName:   SpawnSubagentToolName,
			ToolCallID: "call-fg-1",
			Arguments:  spawnArgs,
		})
		if err != nil {
			return RunResult{}, err
		}
		if spawnRes.IsError {
			return RunResult{}, fmt.Errorf("unexpected spawn error: %s", spawnRes.Content)
		}
		if !strings.Contains(spawnRes.Content, "was promoted to continue running in the background because the user sent a new steering instruction") {
			return RunResult{}, fmt.Errorf("expected deterministic promotion message, got: %s", spawnRes.Content)
		}

		var data struct {
			SubagentRunID string `json:"subagent_run_id"`
			Promoted      bool   `json:"promoted"`
		}
		_ = json.Unmarshal(spawnRes.Data, &data)
		if !data.Promoted || data.SubagentRunID == "" {
			return RunResult{}, fmt.Errorf("expected promoted=true and subagent_run_id, got %s", string(spawnRes.Data))
		}

		// Now allow background subagent to finish and retrieve its final result via wait_subagent!
		close(subRelease)
		waitArgs, _ := json.Marshal(map[string]any{
			"subagent_run_id": data.SubagentRunID,
			"timeout_sec":     5,
		})
		waitRes, err := mgr.ExecuteTool(ctx, ToolInvocation{
			ToolName:   WaitSubagentToolName,
			ToolCallID: "call-wait-1",
			Arguments:  waitArgs,
		})
		if err != nil || waitRes.IsError {
			return RunResult{}, fmt.Errorf("wait_subagent failed: err=%v res=%+v", err, waitRes)
		}
		return RunResult{ContentMD: "recovered:" + waitRes.Content}, nil
	}))

	orgID, spaceID, userID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	startRes, err := svc.CreateRun(context.Background(), StartRunInput{
		OrgID:     orgID,
		SpaceID:   spaceID,
		SpaceSlug: "fin",
		Engine:    "gateway",
		Prompt:    "Analyze Q4",
		Actor:     Actor{UserID: userID, OrgID: orgID},
		Wait:      false,
	})
	if err != nil {
		t.Fatalf("CreateRun failed: %v", err)
	}

	// Wait until foreground subagent is actively running, then fire /steer on parent run!
	select {
	case <-subStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for foreground subagent to start")
	}

	steerResp, err := svc.SteerRun(context.Background(), startRes.Run.ID, userID, SteerRunRequest{
		Mode:          contracts.SteerModeInterrupt,
		Content:       "Prioritize Asia region first",
		ClientSendKey: "steer-key-promote-1",
	})
	if err != nil || !steerResp.Accepted {
		t.Fatalf("SteerRun failed: err=%v resp=%+v", err, steerResp)
	}

	finalRun, output, timedOut := svc.WaitRun(context.Background(), startRes.Run.ID, 5*time.Second)
	if timedOut || finalRun.Status != RunStatusCompleted {
		t.Fatalf("parent run failed: status=%s err=%s timedOut=%v", finalRun.Status, finalRun.Error, timedOut)
	}
	if output != "recovered:FINAL_SUBAGENT_ANALYSIS_42" {
		t.Fatalf("expected wait_subagent to recover final output, got %q", output)
	}

	// Verify parent RunEventRing received both `subagent.event` and `subagent.promoted` frames.
	ring := svc.GetRunRing(startRes.Run.ID)
	if ring == nil {
		t.Fatal("expected parent RunEventRing retained")
	}
	frames, _, _, _ := ring.Subscribe(0)
	sawPromoted := false
	sawSubEvent := false
	for _, f := range frames {
		s := string(f)
		if strings.Contains(s, "event: "+contracts.StreamEventSubagentPromoted) {
			sawPromoted = true
		}
		if strings.Contains(s, "event: "+contracts.StreamEventSubagentEvent) {
			sawSubEvent = true
		}
	}
	if !sawPromoted {
		t.Fatalf("expected %q event in parent RunEventRing", contracts.StreamEventSubagentPromoted)
	}
	if !sawSubEvent {
		t.Fatalf("expected %q mirrored event in parent RunEventRing", contracts.StreamEventSubagentEvent)
	}
}

func TestSubagent_CascadeCancel_KillSwitch_And_SingleConnNoDeadlock(t *testing.T) {
	store := newSingleConnMemRunStore()
	adm := memory.NewAdmission(memory.Config{HostMemoryMB: 1024, MaxGatewayRunsGlobal: 50, MaxGatewayRunsPerOrg: 20})

	childRunning := make(chan string, 8)
	childCancelled := make(chan string, 8)

	svc := NewService(store, adm, RunnerFunc(func(ctx context.Context, req RunRequest, _ func(RunEvent)) (RunResult, error) {
		if req.Run.ParentRunID != "" {
			if strings.HasPrefix(req.UserMessage.ContentMD, "hang") {
				childRunning <- req.Run.ID
				<-ctx.Done()
				childCancelled <- req.Run.ID
				return RunResult{}, ctx.Err()
			}
			time.Sleep(15 * time.Millisecond)
			return RunResult{ContentMD: "ok:" + req.UserMessage.ContentMD}, nil
		}

		mgr := SubagentManagerFromContext(ctx)
		if strings.HasPrefix(req.UserMessage.ContentMD, "parallel_single_conn") {
			// Spawn 4 concurrent subagents under strict MaxConns=1 store and wait for all 4.
			ids := make([]string, 0, MaxConcurrentSubagentsPerRun)
			for i := 0; i < MaxConcurrentSubagentsPerRun; i++ {
				a, _ := json.Marshal(map[string]any{
					"task_prompt":       fmt.Sprintf("work-%d", i),
					"run_in_background": true,
				})
				r, _ := mgr.ExecuteTool(ctx, ToolInvocation{ToolName: SpawnSubagentToolName, Arguments: a})
				if r.IsError {
					return RunResult{}, errors.New(r.Content)
				}
				var d struct {
					SubagentRunID string `json:"subagent_run_id"`
				}
				_ = json.Unmarshal(r.Data, &d)
				ids = append(ids, d.SubagentRunID)
			}
			for _, id := range ids {
				wa, _ := json.Marshal(map[string]any{"subagent_run_id": id, "timeout_sec": 5})
				wr, _ := mgr.ExecuteTool(ctx, ToolInvocation{ToolName: WaitSubagentToolName, Arguments: wa})
				if wr.IsError {
					return RunResult{}, errors.New(wr.Content)
				}
			}
			return RunResult{ContentMD: "all-4-complete"}, nil
		}

		// Spawn 2 hanging background subagents, then wait for parent cancel/killswitch.
		for i := 0; i < 2; i++ {
			a, _ := json.Marshal(map[string]any{
				"task_prompt":       fmt.Sprintf("hang-%d", i),
				"run_in_background": true,
			})
			_, _ = mgr.ExecuteTool(ctx, ToolInvocation{ToolName: SpawnSubagentToolName, Arguments: a})
		}
		<-ctx.Done()
		return RunResult{}, ctx.Err()
	}))

	orgID, spaceID, userID := uuid.NewString(), uuid.NewString(), uuid.NewString()

	// 1. MaxConns=1 concurrent 4-subagent fan-out must complete with zero deadlock.
	parRes, err := svc.CreateRun(context.Background(), StartRunInput{
		OrgID: orgID, SpaceID: spaceID, Engine: "gateway", Prompt: "parallel_single_conn",
		Actor: Actor{UserID: userID, OrgID: orgID}, Wait: true, Timeout: 8 * time.Second,
	})
	if err != nil || parRes.TimedOut || parRes.Output != "all-4-complete" {
		t.Fatalf("MaxConns=1 concurrent subagents failed: err=%v res=%+v", err, parRes)
	}

	// 2. Parent CancelRun cascades to all background child subagents.
	p1, err := svc.CreateRun(context.Background(), StartRunInput{
		OrgID: orgID, SpaceID: spaceID, Engine: "gateway", Prompt: "cascade-cancel",
		Actor: Actor{UserID: userID, OrgID: orgID}, Wait: false,
	})
	if err != nil {
		t.Fatalf("CreateRun p1: %v", err)
	}
	var c1IDs []string
	for i := 0; i < 2; i++ {
		select {
		case cid := <-childRunning:
			c1IDs = append(c1IDs, cid)
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for child subagents to start")
		}
	}
	if _, err := svc.CancelRun(context.Background(), p1.Run.ID, "user_cancel"); err != nil {
		t.Fatalf("CancelRun failed: %v", err)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-childCancelled:
		case <-time.After(3 * time.Second):
			t.Fatal("child subagent did not cancel on parent CancelRun")
		}
	}
	for _, cid := range c1IDs {
		r, err := svc.GetRun(context.Background(), cid)
		if err != nil || r.Status != RunStatusAborted {
			t.Fatalf("expected child %s aborted in DB, got status=%q err=%v", cid, r.Status, err)
		}
	}

	// 3. Tenant KillSwitchAll cascades to all parent and child runs.
	_, err = svc.CreateRun(context.Background(), StartRunInput{
		OrgID: orgID, SpaceID: spaceID, Engine: "gateway", Prompt: "cascade-kill",
		Actor: Actor{UserID: userID, OrgID: orgID}, Wait: false,
	})
	if err != nil {
		t.Fatalf("CreateRun p2: %v", err)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-childRunning:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for killswitch child subagents")
		}
	}
	ksRes, err := svc.KillSwitchAll(context.Background(), orgID)
	if err != nil || ksRes.AbortedCount < 3 {
		t.Fatalf("KillSwitchAll expected >=3 aborted runs (parent + 2 children), got %+v err=%v", ksRes, err)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-childCancelled:
		case <-time.After(3 * time.Second):
			t.Fatal("child subagent did not cancel on KillSwitchAll")
		}
	}

	// 4. Verify KindGatewayRun admission returned cleanly to 0 active.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if adm.Snapshot().ActiveByKind[memory.KindGatewayRun] == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := adm.Snapshot().ActiveByKind[memory.KindGatewayRun]; got != 0 {
		t.Fatalf("expected 0 leaked KindGatewayRun leases, got %d", got)
	}

	// 5. Emergency env kill-switch disables subagent tools.
	t.Setenv(SubagentEnabledEnvVar, "0")
	if defs := SubagentToolDefs(); len(defs) != 0 {
		t.Fatalf("expected empty SubagentToolDefs when disabled, got %+v", defs)
	}
}

type stubGatewayChatClientFunc func(ctx context.Context, req gateway.ChatRequest, onDelta func(gateway.ChatDelta)) (gateway.ChatResponse, error)

func (f stubGatewayChatClientFunc) StreamChatCompletion(ctx context.Context, req gateway.ChatRequest, onDelta func(gateway.ChatDelta)) (gateway.ChatResponse, error) {
	return f(ctx, req, onDelta)
}
