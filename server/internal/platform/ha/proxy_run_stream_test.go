package ha

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestInternalRunEventsProxyAndHMAC(t *testing.T) {
	const secret = "test-cluster-hmac-secret-32bytes!!"
	var gotPath, gotLastID, gotProxiedFrom string
	var verified bool

	owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotLastID = r.Header.Get("Last-Event-ID")
		gotProxiedFrom = r.Header.Get(HeaderProxiedFrom)
		_, verified = VerifyRequest(r, secret, time.Now().UTC(), DefaultSignatureMaxSkew)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "id: 2\nevent: text.delta\ndata: {\"seq\":2}\n\n")
	}))
	defer owner.Close()

	proxy, err := NewInternalRunEventsProxy(owner.URL, "run-abc-123", "node-edge", "node-owner", secret, owner.Client().Transport, nil)
	if err != nil {
		t.Fatalf("NewInternalRunEventsProxy: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "http://edge/api/v1/agent/runs/run-abc-123/events", nil)
	req.Header.Set("Last-Event-ID", "1")
	rec := httptest.NewRecorder()
	proxy.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !verified {
		t.Fatalf("expected owner HMAC verification to succeed")
	}
	if gotPath != "/api/v1/internal/cluster/runs/run-abc-123/events" {
		t.Fatalf("proxied path = %q", gotPath)
	}
	if gotLastID != "1" {
		t.Fatalf("Last-Event-ID = %q, want 1", gotLastID)
	}
	if gotProxiedFrom != "node-edge" {
		t.Fatalf("X-FDBase-Proxied-From = %q, want node-edge", gotProxiedFrom)
	}
	if !strings.Contains(rec.Body.String(), "event: text.delta") {
		t.Fatalf("unexpected proxied body: %q", rec.Body.String())
	}
}

func TestSendInternalSteerAndClarifyHMAC(t *testing.T) {
	const secret = "test-cluster-hmac-secret-32bytes!!"

	owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := VerifyRequest(r, secret, time.Now().UTC(), DefaultSignatureMaxSkew); !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case InternalRunSteerPath:
			var req InternalSteerRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if req.RunID != "run-1" || req.ClientSendKey != "k-1" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"accepted":true,"run_id":"run-1","phase":"running","queue_depth":1}`)
		case InternalRunClarifyPath:
			var req InternalClarifyRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if req.RunID != "run-1" || req.QuestionID != "q-1" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"accepted":true,"run_id":"run-1","question_id":"q-1"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer owner.Close()

	resp, err := SendInternalSteer(context.Background(), owner.URL, InternalSteerRequest{
		RunID:         "run-1",
		CallerUserID:  "user-1",
		Mode:          "interrupt",
		Content:       "switch to summary",
		ClientSendKey: "k-1",
	}, "node-edge", secret, owner.Client())
	if err != nil {
		t.Fatalf("SendInternalSteer: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("steer status = %d, want 200", resp.StatusCode)
	}

	cResp, err := SendInternalClarify(context.Background(), owner.URL, InternalClarifyRequest{
		RunID:        "run-1",
		QuestionID:   "q-1",
		CallerUserID: "user-1",
		Answers:      map[string]any{"q1": "yes"},
	}, "node-edge", secret, owner.Client())
	if err != nil {
		t.Fatalf("SendInternalClarify: %v", err)
	}
	cResp.Body.Close()
	if cResp.StatusCode != http.StatusOK {
		t.Fatalf("clarify status = %d, want 200", cResp.StatusCode)
	}
}
