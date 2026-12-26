package synergy

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

type stubSynergyService struct {
	mu          sync.Mutex
	threadReqs  []ThreadToKBRequest
	agentReqs   []AgentExecuteRequest
	threadResp  *ThreadToKBResponse
	threadErr   error
	agentResp   *AgentExecuteResponse
	agentErr    error
}

func (s *stubSynergyService) DistillThreadToKB(_ context.Context, req ThreadToKBRequest) (*ThreadToKBResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.threadReqs = append(s.threadReqs, req)
	if s.threadErr != nil {
		return nil, s.threadErr
	}
	if s.threadResp != nil {
		return s.threadResp, nil
	}
	return &ThreadToKBResponse{
		FileID:            "doc-1",
		DocURI:            "fdb://trade/kb/doc/doc-1",
		RelPath:           "threads/conv-1-42.md",
		Title:             "Freight Policy",
		Status:            "draft",
		SourceURI:         "fdb://trade/conversations/thread/conv-1/42",
		ACLLevel:          "space",
		VersionNo:         1,
		MessageCount:      2,
		ChannelVisibility: "space",
	}, nil
}

func (s *stubSynergyService) ExecuteInlineAgent(_ context.Context, req AgentExecuteRequest) (*AgentExecuteResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agentReqs = append(s.agentReqs, req)
	if s.agentErr != nil {
		return nil, s.agentErr
	}
	if s.agentResp != nil {
		return s.agentResp, nil
	}
	return &AgentExecuteResponse{
		ChannelVisibility: "space",
		CallerPrincipals:  []string{"space:" + req.SpaceID},
		KBHits: []contracts.EffectiveKBHit{
			{FileID: "doc-1", DocURI: "fdb://trade/kb/doc/doc-1", Title: "Pricing Policy"},
		},
		RequiresApproval: true,
		Approval: &ApprovalSummary{
			ApprovalID:  "apr-1",
			Status:      "pending",
			Kind:        "synergy:agent_write",
			RiskLevel:   "high",
			RequestedBy: req.CallerUserID,
		},
		ApprovalCardToneIR: json.RawMessage(`{"schema_version":"tone.blocks/v1","blocks":[{"type":"ApprovalActionCard","title":"Approve write"}]}`),
	}, nil
}

func TestRegisterSynergyRoutes_ThreadToKB(t *testing.T) {
	svc := &stubSynergyService{}
	mux := http.NewServeMux()
	RegisterSynergyRoutes(mux, svc)

	// 1. Happy path POST /api/v1/synergy/thread-to-kb.
	body := `{"space_id":"sp-trade","space_slug":"trade","conversation_id":"conv-1","root_message_id":42,"caller_user_id":"usr-alice"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/synergy/thread-to-kb", bytes.NewBufferString(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body=%s", rec.Code, rec.Body.String())
	}
	var resp ThreadToKBResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.SourceURI != "fdb://trade/conversations/thread/conv-1/42" || resp.Status != "draft" {
		t.Fatalf("unexpected response: %+v", resp)
	}

	// 2. Method not allowed.
	reqGet := httptest.NewRequest(http.MethodGet, "/api/v1/synergy/thread-to-kb", nil)
	recGet := httptest.NewRecorder()
	mux.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d, want 405", recGet.Code)
	}

	// 3. Missing required fields -> 400.
	reqBad := httptest.NewRequest(http.MethodPost, "/api/v1/synergy/thread-to-kb", bytes.NewBufferString(`{"space_id":"sp-trade"}`))
	recBad := httptest.NewRecorder()
	mux.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("invalid input status = %d, want 400", recBad.Code)
	}
}

func TestRegisterSynergyRoutes_AgentExecuteAndErrorMapping(t *testing.T) {
	svc := &stubSynergyService{}
	mux := http.NewServeMux()
	RegisterSynergyRoutes(mux, svc)

	// 1. Happy path POST /api/v1/synergy/agent-execute returning ApprovalActionCard.
	body := `{"space_id":"sp-trade","conversation_id":"conv-public","caller_user_id":"usr-alice","prompt":"@Agent update quote","proposed_action":{"tool_name":"tables.update_row","mode":"write","risk_level":"high"}}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/synergy/agent-execute", bytes.NewBufferString(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var resp AgentExecuteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if !resp.RequiresApproval || resp.Approval == nil || resp.Approval.ApprovalID != "apr-1" {
		t.Fatalf("unexpected agent response: %+v", resp)
	}

	// 2. Error mapping table.
	cases := []struct {
		name       string
		err        error
		wantStatus int
	}{
		{name: "forbidden", err: contracts.ErrSynergyForbidden, wantStatus: http.StatusForbidden},
		{name: "not_found", err: contracts.ErrSynergyNotFound, wantStatus: http.StatusNotFound},
		{name: "conflict", err: contracts.ErrSynergyConflict, wantStatus: http.StatusConflict},
		{name: "depth_exceeded", err: extsdk.ErrEventDepthExceeded, wantStatus: http.StatusTooManyRequests},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc.mu.Lock()
			svc.agentErr = tc.err
			svc.mu.Unlock()

			r := httptest.NewRequest(http.MethodPost, "/api/v1/synergy/agent-execute", bytes.NewBufferString(body))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", w.Code, tc.wantStatus, w.Body.String())
			}
		})
	}
	svc.mu.Lock()
	svc.agentErr = nil
	svc.mu.Unlock()

	// 3. Concurrent race safety.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := httptest.NewRequest(http.MethodPost, "/api/v1/synergy/agent-execute", bytes.NewBufferString(body))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Errorf("concurrent status = %d, want 200", w.Code)
			}
		}()
	}
	wg.Wait()
}
