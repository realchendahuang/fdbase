//go:build e2e

package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/sync/semaphore"

	apiagent "github.com/fdbase/fdbase/server/internal/api/agent"
	"github.com/fdbase/fdbase/server/internal/core/auth"
	"github.com/fdbase/fdbase/server/internal/core/gateway"
	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/internal/platform/drivers"
	"github.com/fdbase/fdbase/server/internal/platform/memory"
	"github.com/fdbase/fdbase/server/internal/platform/qjs"
	runtimeagent "github.com/fdbase/fdbase/server/internal/runtime/agent"
)

const (
	soakDefaultDuration        = 5 * time.Minute
	soakPeakRSSLimitBytes      = 320 << 20 // 320 MiB hard seal ceiling
	soakSteadyRSSLimitBytes    = 165 << 20 // 165 MiB post-drain steady ceiling
	soakMaxGoroutineLeakDelta  = 8
	soakMaxSSEFrameBytes       = 64 * 1024 // 64 KiB single SSE frame hard cap
	soakActiveRunSlots         = 50
	soakExcessRunRequests      = 5
	soakViewerConcurrency      = 100
	soakCompactionWorkers      = 4
	soakQJSWorkers             = 6
	soakQJSMaxConcurrentSlots  = 3
	soakLargeToolOutputBytes   = 256 * 1024 // 256 KiB (> 32 KiB CAS threshold)
	soakCASOffloadThreshold    = 32 * 1024
	soakMaxGoMemLimitBytes     = 400 << 20 // 400 MiB red line
)

type soakRunStore struct {
	mu      sync.Mutex
	runs    map[string]runtimeagent.AgentRun
	order   []string
	maxKeep int
}

func newSoakRunStore(maxKeep int) *soakRunStore {
	if maxKeep <= 0 {
		maxKeep = 512
	}
	return &soakRunStore{
		runs:    make(map[string]runtimeagent.AgentRun, maxKeep),
		order:   make([]string, 0, maxKeep),
		maxKeep: maxKeep,
	}
}

func (s *soakRunStore) CreateRun(_ context.Context, in runtimeagent.CreateRunInput) (runtimeagent.AgentRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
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
	s.runs[id] = run
	s.order = append(s.order, id)
	for len(s.order) > s.maxKeep {
		oldID := s.order[0]
		if old, ok := s.runs[oldID]; ok && !runtimeagent.IsTerminalRunStatus(old.Status) {
			break
		}
		s.order = s.order[1:]
		delete(s.runs, oldID)
	}
	return run, nil
}

func (s *soakRunStore) GetRun(_ context.Context, runID string) (runtimeagent.AgentRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok {
		return runtimeagent.AgentRun{}, runtimeagent.ErrNotFound
	}
	return r, nil
}

func (s *soakRunStore) ListRuns(_ context.Context, convID string) ([]runtimeagent.AgentRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]runtimeagent.AgentRun, 0, len(s.runs))
	for _, r := range s.runs {
		if convID == "" || r.ConversationID == convID {
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *soakRunStore) ListRunsByFilter(_ context.Context, _ runtimeagent.ListRunsFilter) ([]runtimeagent.AgentRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]runtimeagent.AgentRun, 0, len(s.runs))
	for _, r := range s.runs {
		out = append(out, r)
	}
	return out, nil
}

func (s *soakRunStore) UpdateRunStatus(_ context.Context, runID, status, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok {
		return runtimeagent.ErrNotFound
	}
	r.Status = status
	r.Error = errMsg
	if runtimeagent.IsTerminalRunStatus(status) {
		now := time.Now().UTC()
		r.FinishedAt = &now
	}
	s.runs[runID] = r
	return nil
}

func (s *soakRunStore) UpdateRunContextManifest(_ context.Context, runID string, manifest json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok {
		return runtimeagent.ErrNotFound
	}
	r.ContextManifest = manifest
	s.runs[runID] = r
	return nil
}

func (s *soakRunStore) UpdateRunSync(_ context.Context, in runtimeagent.UpdateRunSyncInput) (runtimeagent.AgentRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[in.RunID]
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
	s.runs[in.RunID] = r
	return r, nil
}

func (s *soakRunStore) AbortRun(_ context.Context, runID, reason string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok {
		return false, runtimeagent.ErrNotFound
	}
	r.Status = runtimeagent.RunStatusAborted
	r.Error = reason
	now := time.Now().UTC()
	r.FinishedAt = &now
	s.runs[runID] = r
	return true, nil
}

func (s *soakRunStore) AbortActiveRunsByConversation(_ context.Context, _, _ string) ([]string, error) {
	return nil, nil
}

func (s *soakRunStore) AbortActiveRunsByOrg(_ context.Context, _, _ string) ([]runtimeagent.AbortedRunRef, error) {
	return nil, nil
}

func (s *soakRunStore) Clear() {
	s.mu.Lock()
	clear(s.runs)
	s.order = nil
	s.mu.Unlock()
}

type soakMockGatewayClient struct {
	runTurnDuration time.Duration
	largeToolEvery  time.Duration
	lastLargeUnixNs atomic.Int64
}

func (c *soakMockGatewayClient) StreamChatCompletion(
	ctx context.Context,
	req gateway.ChatRequest,
	onDelta func(gateway.ChatDelta),
) (gateway.ChatResponse, error) {
	hasToolOutput := false
	for _, m := range req.Messages {
		if m.Role == "tool" {
			hasToolOutput = true
			break
		}
	}

	// Turn 0: stream thinking + text and optionally trigger the 256 KiB CAS tool.
	steps := 8
	stepDelay := c.runTurnDuration / time.Duration(steps)
	if stepDelay < 15*time.Millisecond {
		stepDelay = 15 * time.Millisecond
	}

	if !hasToolOutput {
		nowNs := time.Now().UnixNano()
		prevNs := c.lastLargeUnixNs.Load()
		shouldCallLargeTool := nowNs-prevNs >= c.largeToolEvery.Nanoseconds() &&
			c.lastLargeUnixNs.CompareAndSwap(prevNs, nowNs)

		for i := 0; i < 3; i++ {
			select {
			case <-ctx.Done():
				return gateway.ChatResponse{}, ctx.Err()
			case <-time.After(stepDelay):
			}
			onDelta(gateway.ChatDelta{
				ThinkingDelta: fmt.Sprintf("step %d evaluating order metrics; ", i),
			})
		}

		if shouldCallLargeTool {
			return gateway.ChatResponse{
				Content: "",
				ToolCalls: []gateway.ChatToolCall{
					{
						ID:   "call_0",
						Type: "function",
						Function: struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						}{
							Name:      "soak_large_dataset",
							Arguments: `{"bytes":262144}`,
						},
					},
				},
			}, nil
		}
	}

	var out strings.Builder
	for i := 0; i < steps; i++ {
		select {
		case <-ctx.Done():
			return gateway.ChatResponse{}, ctx.Err()
		case <-time.After(stepDelay):
		}
		chunk := fmt.Sprintf("chunk-%d: verified run %s; ", i, req.RunID[:8])
		out.WriteString(chunk)
		onDelta(gateway.ChatDelta{TextDelta: chunk})
	}
	return gateway.ChatResponse{Content: out.String()}, nil
}

type soakToolExecutor struct {
	blobs        drivers.BlobStore
	casOffloaded atomic.Int64
	largePayload []byte
}

func newSoakToolExecutor(blobs drivers.BlobStore) *soakToolExecutor {
	buf := bytes.Repeat([]byte("FDBASE_SOAK_TOOL_ROW_DATA_0123456789ABCDEF\n"), soakLargeToolOutputBytes/43+2)
	return &soakToolExecutor{
		blobs:        blobs,
		largePayload: buf[:soakLargeToolOutputBytes],
	}
}

func (e *soakToolExecutor) ListTools(_ context.Context, _ runtimeagent.RunRequest) []runtimeagent.ToolDef {
	return []runtimeagent.ToolDef{
		{
			Name:        "soak_large_dataset",
			Description: "Emits a 256 KiB payload offloaded to BlobStore CAS before entering RunEventRing",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"bytes":{"type":"integer"}}}`),
		},
	}
}

func (e *soakToolExecutor) ExecuteTool(ctx context.Context, inv runtimeagent.ToolInvocation) (runtimeagent.ToolResult, error) {
	sum := sha256.Sum256(e.largePayload)
	key := drivers.CASBlobKey(inv.OrgID, hex.EncodeToString(sum[:]))
	if _, err := e.blobs.Put(ctx, key, bytes.NewReader(e.largePayload), int64(len(e.largePayload)), "text/plain"); err != nil {
		return runtimeagent.ToolResult{}, err
	}
	e.casOffloaded.Add(1)
	preview := map[string]any{
		"truncated":      true,
		"original_bytes": len(e.largePayload),
		"blob_ref":       key,
		"preview":        string(e.largePayload[:256]),
	}
	rawPreview, _ := json.Marshal(preview)
	return runtimeagent.ToolResult{
		Content: fmt.Sprintf("offloaded %d bytes to %s", len(e.largePayload), key),
		Data:    rawPreview,
	}, nil
}

func readProcessRSSBytes() (rssBytes uint64, source string) {
	if runtime.GOOS == "linux" {
		if raw, err := os.ReadFile("/proc/self/statm"); err == nil {
			fields := strings.Fields(string(raw))
			if len(fields) >= 2 {
				if pages, pErr := strconv.ParseUint(fields[1], 10, 64); pErr == nil && pages > 0 {
					return pages * uint64(os.Getpagesize()), "/proc/self/statm"
				}
			}
		}
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapInuse + ms.StackInuse + ms.MSpanInuse + ms.MCacheInuse, "runtime.MemStats"
}

func resolveSoakDuration(t *testing.T) time.Duration {
	t.Helper()
	raw := strings.TrimSpace(os.Getenv("FDBASE_SOAK_DURATION"))
	if raw == "" {
		return soakDefaultDuration
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		t.Fatalf("invalid FDBASE_SOAK_DURATION %q: %v", raw, err)
	}
	return d
}

// Test512MB50ConcurrentStreams is the ADR-0017 G-P2-02 constitutional soak seal:
//   - 50 concurrent active GatewayRunner streaming runs (KindGatewayRun = 2 MiB) + 51st..55th HTTP 429 Retry-After: 5
//   - 100 concurrent HTTP SSE viewers with periodic disconnect & Last-Event-ID reconnect
//   - Periodic 256 KiB large tool outputs offloaded to BlobStore CAS (SSE single frame <= 64 KiB)
//   - 4 concurrent streaming compaction archive workers (KindCompaction = 4 MiB) with io.Pipe -> BlobStore & /steer interrupts
//   - 3-slot capped QuickJS Wasm PTC burst (KindQJS = 32 MiB) with 6 competing workers (4th..6th queued)
//   - 500ms RSS sampling asserting 0 OOMKilled, Peak RSS <= 320 MiB, post-drain steady RSS <= 165 MiB, goroutine delta <= 8.
func Test512MB50ConcurrentStreams(t *testing.T) {
	soakDuration := resolveSoakDuration(t)

	// Enforce GOMEMLIMIT <= 400 MiB per ADR-0017 red line.
	curLimit := debug.SetMemoryLimit(-1)
	if curLimit <= 0 || curLimit > soakMaxGoMemLimitBytes {
		prev := debug.SetMemoryLimit(soakMaxGoMemLimitBytes)
		t.Cleanup(func() { debug.SetMemoryLimit(prev) })
	}

	ctx := context.Background()
	if err := qjs.Warmup(ctx); err != nil {
		t.Fatalf("qjs.Warmup: %v", err)
	}

	blobDir := t.TempDir()
	blobs, err := drivers.NewLocalCASBlobStore(blobDir)
	if err != nil {
		t.Fatalf("NewLocalCASBlobStore: %v", err)
	}
	if err := blobs.EnsureReady(ctx); err != nil {
		t.Fatalf("blobs.EnsureReady: %v", err)
	}
	t.Cleanup(func() { _ = blobs.Close() })

	// Exact 512 MB container admission budget (TotalBudgetMB = 352 MiB, MaxGatewayRunsGlobal = 50, PerOrg = 15).
	admission := memory.NewAdmission(memory.Config{
		HostMemoryMB: 512,
	})
	store := newSoakRunStore(512)

	largeToolInterval := 10 * time.Second
	viewerReconnectInterval := 15 * time.Second
	runTurnDuration := 1500 * time.Millisecond
	if soakDuration < 45*time.Second {
		largeToolInterval = 1 * time.Second
		viewerReconnectInterval = 2 * time.Second
		runTurnDuration = 800 * time.Millisecond
	}

	mockGW := &soakMockGatewayClient{
		runTurnDuration: runTurnDuration,
		largeToolEvery:  largeToolInterval,
	}
	toolExec := newSoakToolExecutor(blobs)
	runner := runtimeagent.NewGatewayRunner(runtimeagent.GatewayRunnerConfig{
		Client:       mockGW,
		Tools:        toolExec,
		MaxToolTurns: 2,
	})
	svc := runtimeagent.NewService(store, admission, runner,
		runtimeagent.WithOwnerNode("soak-node-1"),
		runtimeagent.WithRingRetainAfterClose(150*time.Millisecond),
	)

	// 4 orgs x <= 13 slots = 50 concurrent runs (honoring default per-org 15 and global 50 caps).
	orgIDs := []string{uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()}
	excessOrgID := uuid.NewString()
	spaceID := uuid.NewString()

	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			orgID := strings.TrimSpace(r.Header.Get("X-Soak-Org-ID"))
			if orgID == "" {
				orgID = orgIDs[0]
			}
			p := auth.Principal{
				User: auth.User{
					ID:          "soak-owner-user",
					Username:    "soakowner",
					DisplayName: "Soak Owner",
					Role:        auth.RoleOwner,
				},
				Org: auth.Organization{
					ID:            orgID,
					Name:          "Soak Org",
					DefaultLocale: "en",
				},
				AuthMethod: "pat",
				Scopes:     []string{"*"},
			}
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
		})
	})
	h := &apiagent.Handler{Agent: svc}
	h.RegisterRaw(router, func(method, pattern string, hf http.HandlerFunc) {
		router.Method(method, pattern, hf)
	})
	humaAPI := humachi.New(router, huma.DefaultConfig("FDBase Soak", "1.0.0"))
	h.RegisterHuma(humaAPI)

	srv := httptest.NewServer(router)
	defer srv.Close()

	httpTransport := &http.Transport{
		MaxIdleConns:        200,
		MaxIdleConnsPerHost: 200,
		IdleConnTimeout:     5 * time.Second,
	}
	httpClient := &http.Client{Transport: httpTransport}

	// Capture baseline goroutines after server & QJS warmup.
	runtime.GC()
	time.Sleep(50 * time.Millisecond)
	baselineGoroutines := runtime.NumGoroutine()

	soakCtx, soakCancel := context.WithTimeout(ctx, soakDuration)
	defer soakCancel()

	var (
		slotRunMu      sync.RWMutex
		slotRunIDs     = make([]string, soakActiveRunSlots)
		activeRunCount atomic.Int32
		totalRunsOK    atomic.Int64
		total429OK     atomic.Int64
		totalSteerOK   atomic.Int64
		totalClarifyOK atomic.Int64
		totalSSEFrames atomic.Int64
		maxSSEFrameLen atomic.Int64
		sseOrderErrors atomic.Int64
		sseFrameErrors atomic.Int64
		compactionsOK  atomic.Int64
		qjsCompleted   atomic.Int64
		qjsInFlight    atomic.Int32
		qjsMaxInFlight atomic.Int32
		peakRSSBytes   atomic.Uint64
		peakHeapBytes  atomic.Uint64
		rssSource      atomic.Value
	)
	rssSource.Store("uninitialized")

	// Start 500ms RSS & HeapInuse sampler.
	samplerDone := make(chan struct{})
	go func() {
		defer close(samplerDone)
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		sample := func() {
			rss, src := readProcessRSSBytes()
			rssSource.Store(src)
			for {
				prev := peakRSSBytes.Load()
				if rss <= prev || peakRSSBytes.CompareAndSwap(prev, rss) {
					break
				}
			}
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			for {
				prev := peakHeapBytes.Load()
				if ms.HeapInuse <= prev || peakHeapBytes.CompareAndSwap(prev, ms.HeapInuse) {
					break
				}
			}
		}
		sample()
		progressTicker := time.NewTicker(60 * time.Second)
		defer progressTicker.Stop()
		for {
			select {
			case <-soakCtx.Done():
				sample()
				return
			case <-ticker.C:
				sample()
			case <-progressTicker.C:
				curRSS, src := readProcessRSSBytes()
				var ms runtime.MemStats
				runtime.ReadMemStats(&ms)
				t.Logf("soak progress (rss_source=%s): cur_rss=%.1fMiB peak_rss=%.1fMiB heap_inuse=%.1fMiB runs=%d sse_frames=%d compactions=%d qjs=%d goroutines=%d",
					src,
					float64(curRSS)/(1024*1024),
					float64(peakRSSBytes.Load())/(1024*1024),
					float64(ms.HeapInuse)/(1024*1024),
					totalRunsOK.Load(), totalSSEFrames.Load(), compactionsOK.Load(), qjsCompleted.Load(), runtime.NumGoroutine(),
				)
			}
		}
	}()

	createRunHTTP := func(c context.Context, orgID, prompt string) (int, http.Header, string, error) {
		body, _ := json.Marshal(map[string]any{
			"space_id": spaceID,
			"prompt":   prompt,
			"engine":   "gateway",
			"mode":     "execute",
		})
		req, err := http.NewRequestWithContext(c, http.MethodPost, srv.URL+"/api/v1/agent/runs", bytes.NewReader(body))
		if err != nil {
			return 0, nil, "", err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Soak-Org-ID", orgID)
		resp, err := httpClient.Do(req)
		if err != nil {
			return 0, nil, "", err
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
			return resp.StatusCode, resp.Header.Clone(), "", nil
		}
		var out struct {
			Run struct {
				ID string `json:"id"`
			} `json:"run"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return resp.StatusCode, resp.Header.Clone(), "", err
		}
		return resp.StatusCode, resp.Header.Clone(), out.Run.ID, nil
	}

	var wg sync.WaitGroup

	// Barrier signaled when all 50 active slots have launched their first run simultaneously.
	all50Full := make(chan struct{})
	var fullOnce sync.Once

	// 1. 50 Concurrent Active GatewayRunner Streaming Run Slots
	for slot := 0; slot < soakActiveRunSlots; slot++ {
		wg.Add(1)
		go func(slotIdx int) {
			defer wg.Done()
			orgID := orgIDs[slotIdx%len(orgIDs)]
			iter := 0
			for soakCtx.Err() == nil {
				iter++
				status, _, runID, err := createRunHTTP(soakCtx, orgID, fmt.Sprintf("soak slot=%d iter=%d", slotIdx, iter))
				if err != nil {
					if soakCtx.Err() != nil {
						return
					}
					time.Sleep(25 * time.Millisecond)
					continue
				}
				if status != http.StatusOK && status != http.StatusCreated {
					time.Sleep(20 * time.Millisecond)
					continue
				}
				totalRunsOK.Add(1)
				slotRunMu.Lock()
				slotRunIDs[slotIdx] = runID
				slotRunMu.Unlock()

				cur := activeRunCount.Add(1)
				if cur >= soakActiveRunSlots {
					fullOnce.Do(func() { close(all50Full) })
				}

				// Periodically exercise mid-flight /steer on slot 0..3 and /clarify on slot 4.
				if slotIdx < 4 && iter%2 == 0 {
					steerBody, _ := json.Marshal(contracts.SteerRunRequest{
						Mode:          contracts.SteerModeAppend,
						Content:       fmt.Sprintf("adjust focus slot=%d iter=%d", slotIdx, iter),
						ClientSendKey: fmt.Sprintf("soak-steer-%d-%d", slotIdx, iter),
					})
					sReq, _ := http.NewRequestWithContext(soakCtx, http.MethodPost, srv.URL+"/api/v1/agent/runs/"+runID+"/steer", bytes.NewReader(steerBody))
					if sReq != nil {
						sReq.Header.Set("Content-Type", "application/json")
						sReq.Header.Set("X-Soak-Org-ID", orgID)
						if sResp, sErr := httpClient.Do(sReq); sErr == nil {
							_, _ = io.Copy(io.Discard, sResp.Body)
							_ = sResp.Body.Close()
							if sResp.StatusCode == http.StatusOK {
								totalSteerOK.Add(1)
							}
						}
					}
				} else if slotIdx == 4 && iter%2 == 1 {
					if ctrl := svc.GetActiveController(runID); ctrl != nil {
						qID := fmt.Sprintf("soak-q-%d", iter)
						clarifyDone := make(chan struct{})
						go func() {
							defer close(clarifyDone)
							cCtx, cCancel := context.WithTimeout(soakCtx, 2*time.Second)
							defer cCancel()
							_, _ = ctrl.RequestClarify(cCtx, contracts.ClarifyQuestion{
								QuestionID: qID,
								Title:      "Soak clarify check",
								Items: []contracts.ClarifyQuestionItem{
									{ID: "scope", Prompt: "Confirm scope", Kind: "single_select", Required: true},
								},
							})
						}()
						time.Sleep(20 * time.Millisecond)
						ansBody, _ := json.Marshal(contracts.ClarifyAnswerRequest{
							Answers: map[string]any{"scope": "eu_vip"},
						})
						cReq, _ := http.NewRequestWithContext(soakCtx, http.MethodPost, srv.URL+"/api/v1/agent/runs/"+runID+"/clarify/"+qID, bytes.NewReader(ansBody))
						if cReq != nil {
							cReq.Header.Set("Content-Type", "application/json")
							cReq.Header.Set("X-Soak-Org-ID", orgID)
							if cResp, cErr := httpClient.Do(cReq); cErr == nil {
								_, _ = io.Copy(io.Discard, cResp.Body)
								_ = cResp.Body.Close()
								if cResp.StatusCode == http.StatusOK {
									totalClarifyOK.Add(1)
								}
							}
						}
						<-clarifyDone
					}
				}

				// Wait for run completion or soak expiry.
				svc.WaitRun(soakCtx, runID, 15*time.Second)
				activeRunCount.Add(-1)
			}
		}(slot)
	}

	// Excess 51st..55th Request Backpressure Verifier (HTTP 429 + Retry-After: 5)
	var backpressureErr atomic.Value
	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case <-all50Full:
		case <-soakCtx.Done():
			return
		}
		// Hammer excess 51..55 requests while all 50 slots are saturated.
		verifiedBurst := false
		for attempt := 0; attempt < 20 && !verifiedBurst && soakCtx.Err() == nil; attempt++ {
			if activeRunCount.Load() < soakActiveRunSlots {
				time.Sleep(25 * time.Millisecond)
				continue
			}
			allGot429 := true
			for k := 0; k < soakExcessRunRequests; k++ {
				status, hdr, _, err := createRunHTTP(soakCtx, excessOrgID, fmt.Sprintf("excess-%d-%d", attempt, k))
				if err != nil {
					if soakCtx.Err() != nil {
						return
					}
					allGot429 = false
					break
				}
				if status == http.StatusTooManyRequests {
					if hdr.Get("Retry-After") != "5" {
						backpressureErr.Store(fmt.Errorf("expected Retry-After=5 on 429, got %q", hdr.Get("Retry-After")))
						return
					}
					total429OK.Add(1)
				} else {
					allGot429 = false
				}
			}
			if allGot429 {
				verifiedBurst = true
			}
		}
		if !verifiedBurst && total429OK.Load() == 0 && soakCtx.Err() == nil {
			backpressureErr.Store(errors.New("51st..55th excess requests never observed HTTP 429 backpressure"))
		}
	}()

	// 2. 100 Concurrent HTTP SSE Viewers (2 per run) with Periodic Disconnect & Last-Event-ID Reconnect
	for v := 0; v < soakViewerConcurrency; v++ {
		wg.Add(1)
		go func(viewerIdx int) {
			defer wg.Done()
			targetSlot := viewerIdx % soakActiveRunSlots
			var lastRunID string
			var lastSeq int64

			for soakCtx.Err() == nil {
				slotRunMu.RLock()
				runID := slotRunIDs[targetSlot]
				slotRunMu.RUnlock()
				if runID == "" {
					time.Sleep(30 * time.Millisecond)
					continue
				}
				if runID != lastRunID {
					lastRunID = runID
					lastSeq = 0
				}

				connCtx, connCancel := context.WithTimeout(soakCtx, viewerReconnectInterval)
				req, err := http.NewRequestWithContext(connCtx, http.MethodGet, srv.URL+"/api/v1/agent/runs/"+runID+"/events", nil)
				if err != nil {
					connCancel()
					return
				}
				req.Header.Set("X-Soak-Org-ID", orgIDs[targetSlot%len(orgIDs)])
				if lastSeq > 0 {
					req.Header.Set("Last-Event-ID", strconv.FormatInt(lastSeq, 10))
				}

				resp, err := httpClient.Do(req)
				if err != nil {
					connCancel()
					if soakCtx.Err() != nil {
						return
					}
					time.Sleep(25 * time.Millisecond)
					continue
				}
				if resp.StatusCode != http.StatusOK {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					connCancel()
					time.Sleep(25 * time.Millisecond)
					continue
				}

				scanner := bufio.NewScanner(resp.Body)
				scanner.Buffer(make([]byte, 8*1024), 128*1024)
				for scanner.Scan() {
					line := scanner.Bytes()
					if len(line) > soakMaxSSEFrameBytes {
						sseFrameErrors.Add(1)
					}
					for {
						prev := maxSSEFrameLen.Load()
						if int64(len(line)) <= prev || maxSSEFrameLen.CompareAndSwap(prev, int64(len(line))) {
							break
						}
					}
					if bytes.HasPrefix(line, []byte("data: ")) {
						payload := line[len("data: "):]
						var env contracts.AgentStreamEnvelope
						if uErr := json.Unmarshal(payload, &env); uErr == nil {
							totalSSEFrames.Add(1)
							if env.Seq > 0 {
								if env.Seq < lastSeq {
									sseOrderErrors.Add(1)
								}
								lastSeq = env.Seq
							}
						}
					}
				}
				_ = resp.Body.Close()
				connCancel()
			}
		}(v)
	}

	// 4. 4 Concurrent Streaming Compaction Archive Workers (KindCompaction = 4 MiB, 800-msg history, io.Pipe -> BlobStore)
	syntheticHistory := make([]runtimeagent.Message, 800)
	for i := range syntheticHistory {
		sender := runtimeagent.SenderUser
		if i%2 == 1 {
			sender = runtimeagent.SenderAgent
		}
		syntheticHistory[i] = runtimeagent.Message{
			ID:         int64(i + 1),
			Seq:        int64(i + 1),
			SenderType: sender,
			ContentMD:  fmt.Sprintf("step #%d: verified fdb://org-all/tables/orders/row-%d margin=24.8%%", i+1, i+1),
		}
	}
	for cIdx := 0; cIdx < soakCompactionWorkers; cIdx++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			iter := 0
			for soakCtx.Err() == nil {
				iter++
				lease, acqErr := admission.Acquire(soakCtx, memory.KindCompaction, memory.DefaultWeightCompactionMB)
				if acqErr != nil {
					if soakCtx.Err() != nil {
						return
					}
					time.Sleep(50 * time.Millisecond)
					continue
				}

				func() {
					defer lease.Release() // Guaranteed release across all exit paths including steer interrupts.
					iterCtx, iterCancel := context.WithCancel(soakCtx)
					defer iterCancel()

					outcome := runtimeagent.CompactHistoryMessages(syntheticHistory, "", 4000, 6, true)
					if !outcome.Compacted {
						return
					}

					// Stream 800-message archive via io.Pipe into BlobStore without holding full archive in RAM.
					pr, pw := io.Pipe()
					archiveKey := fmt.Sprintf("blobs/soak-compaction/%02d/w%d-iter%d.jsonl", workerID, workerID, iter)
					go func() {
						enc := json.NewEncoder(pw)
						for idx, m := range syntheticHistory {
							// Periodically simulate mid-flight /steer cancel during compaction streaming.
							if iter%5 == 0 && idx == 400 {
								iterCancel()
								_ = pw.CloseWithError(context.Canceled)
								return
							}
							if err := enc.Encode(m); err != nil {
								_ = pw.CloseWithError(err)
								return
							}
						}
						_ = pw.Close()
					}()

					_, putErr := blobs.Put(iterCtx, archiveKey, pr, -1, "application/x-ndjson")
					_ = pr.Close()
					if putErr == nil {
						compactionsOK.Add(1)
						_ = blobs.Delete(context.Background(), archiveKey)
					}
				}()

				select {
				case <-soakCtx.Done():
					return
				case <-time.After(150 * time.Millisecond):
				}
			}
		}(cIdx)
	}

	// 5. QuickJS Wasm PTC Burst: 3-Slot Cap + 4th..6th Queuing (KindQJS = 32 MiB)
	qjsSem := semaphore.NewWeighted(soakQJSMaxConcurrentSlots)
	hashJoinScript := `
		const orders = [];
		const customers = new Map();
		for (let i = 0; i < 100; i++) {
			customers.set("c_" + i, { tier: i % 3 === 0 ? "vip" : "std", region: i % 2 === 0 ? "EU" : "US" });
		}
		for (let i = 0; i < 500; i++) {
			orders.push({ id: i, cid: "c_" + (i % 100), amount: (i % 50) * 10 + 100 });
		}
		const totals = {};
		for (const o of orders) {
			const c = customers.get(o.cid);
			const key = c.region + ":" + c.tier;
			totals[key] = (totals[key] || 0) + o.amount;
		}
		return { rows: orders.length, groups: Object.keys(totals).length, totals };
	`
	nearLimitScript := `
		const buf = new Uint8Array(20 * 1024 * 1024);
		buf[0] = 42;
		buf[buf.length - 1] = 99;
		return { allocated: buf.length, checksum: buf[0] + buf[buf.length - 1] };
	`
	for qIdx := 0; qIdx < soakQJSWorkers; qIdx++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			iter := 0
			for soakCtx.Err() == nil {
				iter++
				if err := qjsSem.Acquire(soakCtx, 1); err != nil {
					return
				}
				cur := qjsInFlight.Add(1)
				for {
					prev := qjsMaxInFlight.Load()
					if cur <= prev || qjsMaxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}

				script := hashJoinScript
				if workerID == soakQJSWorkers-1 && iter%3 == 0 {
					script = nearLimitScript
				}
				_, qErr := qjs.EvalAsync(soakCtx, script, qjs.EvalOptions{
					Timeout:     10 * time.Second,
					MemoryBytes: qjs.DefaultMemoryLimitBytes,
					Admission:   admission,
				})
				qjsInFlight.Add(-1)
				qjsSem.Release(1)

				if qErr == nil || errors.Is(qErr, qjs.ErrOOM) {
					qjsCompleted.Add(1)
				}

				select {
				case <-soakCtx.Done():
					return
				case <-time.After(250 * time.Millisecond):
				}
			}
		}(qIdx)
	}

	// Wait for soak duration to finish and all 6 workload groups to exit cleanly.
	wg.Wait()
	<-samplerDone

	// 6. Drain & Post-GC Memory / Goroutine Leak Final Verification
	httpClient.CloseIdleConnections()
	srv.CloseClientConnections()
	drainCtx, drainCancel := context.WithTimeout(context.Background(), 10*time.Second)
	_ = svc.Close(drainCtx)
	drainCancel()
	store.Clear()

	// Wait past RunEventRing post-close retention TTL (150ms) so all closed rings are evicted.
	time.Sleep(400 * time.Millisecond)
	for i := 0; i < 3; i++ {
		runtime.GC()
		debug.FreeOSMemory()
		time.Sleep(150 * time.Millisecond)
	}

	steadyRSSBytes, finalRSSSource := readProcessRSSBytes()
	finalGoroutines := runtime.NumGoroutine()
	goroutineDelta := finalGoroutines - baselineGoroutines
	admSnap := admission.Snapshot()

	peakMiB := float64(peakRSSBytes.Load()) / (1024 * 1024)
	steadyMiB := float64(steadyRSSBytes) / (1024 * 1024)
	peakHeapMiB := float64(peakHeapBytes.Load()) / (1024 * 1024)

	t.Logf(
		"512MB Soak Summary (duration=%s, rss_source=%s): runs=%d, 429s=%d, steers=%d, clarifies=%d, sse_frames=%d, max_sse_frame=%dB, cas_offloads=%d, compactions=%d, qjs_ok=%d (max_concurrent=%d), peak_rss=%.1fMiB, peak_heap=%.1fMiB, steady_rss=%.1fMiB, goroutines=%d->%d (delta=%+d), admission_used=%dMiB",
		soakDuration, finalRSSSource,
		totalRunsOK.Load(), total429OK.Load(), totalSteerOK.Load(), totalClarifyOK.Load(),
		totalSSEFrames.Load(), maxSSEFrameLen.Load(),
		toolExec.casOffloaded.Load(), compactionsOK.Load(),
		qjsCompleted.Load(), qjsMaxInFlight.Load(),
		peakMiB, peakHeapMiB, steadyMiB,
		baselineGoroutines, finalGoroutines, goroutineDelta,
		admSnap.UsedMB,
	)

	if bpErr, ok := backpressureErr.Load().(error); ok && bpErr != nil {
		t.Fatalf("backpressure gate failed: %v", bpErr)
	}
	if totalRunsOK.Load() < soakActiveRunSlots {
		t.Fatalf("expected >= %d runs launched, got %d", soakActiveRunSlots, totalRunsOK.Load())
	}
	if total429OK.Load() == 0 {
		t.Fatalf("expected 51st..55th excess requests to trigger HTTP 429, got 0")
	}
	if totalSSEFrames.Load() == 0 {
		t.Fatalf("expected SSE viewers to receive frames, got 0")
	}
	if sseOrderErrors.Load() > 0 {
		t.Fatalf("observed %d out-of-order SSE frames across viewers", sseOrderErrors.Load())
	}
	if sseFrameErrors.Load() > 0 || maxSSEFrameLen.Load() > soakMaxSSEFrameBytes {
		t.Fatalf("SSE frame exceeded 64 KiB cap: errors=%d maxBytes=%d", sseFrameErrors.Load(), maxSSEFrameLen.Load())
	}
	if toolExec.casOffloaded.Load() == 0 {
		t.Fatalf("expected >= 1 large 256 KiB tool output CAS offload, got 0")
	}
	if compactionsOK.Load() == 0 {
		t.Fatalf("expected >= 1 streaming compaction archive, got 0")
	}
	if qjsCompleted.Load() == 0 {
		t.Fatalf("expected >= 1 QuickJS Wasm PTC execution, got 0")
	}
	if qjsMaxInFlight.Load() > soakQJSMaxConcurrentSlots {
		t.Fatalf("QuickJS concurrency exceeded 3-slot semaphore cap: max=%d", qjsMaxInFlight.Load())
	}
	if admSnap.UsedMB != 0 {
		t.Fatalf("memory admission leak after drain: UsedMB=%d ActiveByKind=%+v", admSnap.UsedMB, admSnap.ActiveByKind)
	}
	if peakRSSBytes.Load() > soakPeakRSSLimitBytes {
		t.Fatalf("Peak RSS %.1f MiB exceeded 320 MiB hard seal ceiling (source=%s)", peakMiB, rssSource.Load())
	}
	if steadyRSSBytes > soakSteadyRSSLimitBytes {
		t.Fatalf("Post-drain steady RSS %.1f MiB exceeded 165 MiB ceiling (source=%s)", steadyMiB, finalRSSSource)
	}
	if goroutineDelta > soakMaxGoroutineLeakDelta {
		t.Fatalf("Goroutine leak detected after drain: baseline=%d final=%d delta=%+d (limit <= +%d)",
			baselineGoroutines, finalGoroutines, goroutineDelta, soakMaxGoroutineLeakDelta)
	}
}
