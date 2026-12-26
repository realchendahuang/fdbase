package agent

import (
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/fdbase/fdbase/server/internal/api/httpx"
	"github.com/fdbase/fdbase/server/internal/core/auth"
	"github.com/fdbase/fdbase/server/internal/platform/ha"
	runtimeagent "github.com/fdbase/fdbase/server/internal/runtime/agent"
)

var (
	sseKeepaliveInterval = 15 * time.Second
	sseDBPollInterval    = 500 * time.Millisecond
)

func (h *Handler) handleRunEventsSSE(w http.ResponseWriter, r *http.Request) {
	runID := strings.TrimSpace(chi.URLParam(r, "run_id"))
	run, err := h.requireRunAccess(r.Context(), runID, auth.PermRead)
	if err != nil {
		httpx.WriteRawErr(w, err)
		return
	}

	lastEventID := parseLastEventID(r)

	// HA multi-replica forwarding: if the run is still active on a remote owner_node,
	// proxy the SSE stream directly to that peer over HMAC-authenticated HTTP (zero Redis).
	if !runtimeagent.IsTerminalRunStatus(run.Status) &&
		h.HA != nil &&
		strings.TrimSpace(run.OwnerNode) != "" &&
		strings.TrimSpace(run.OwnerNode) != h.HA.NodeID() &&
		!ha.DetectProxyLoop(r, h.HA.NodeID()) {
		if peerURL, ok := h.HA.ResolvePeerURL(run.OwnerNode); ok && peerURL != "" {
			if secret := strings.TrimSpace(h.HA.ClusterSecret()); secret != "" {
				proxy, pErr := ha.NewInternalRunEventsProxy(
					peerURL,
					run.ID,
					h.HA.NodeID(),
					run.OwnerNode,
					secret,
					nil,
					func(ew http.ResponseWriter, er *http.Request, proxyErr error) {
						slog.Warn("agent run SSE peer proxy failed; falling back to local DB snapshot/poll",
							"run_id", run.ID, "owner_node", run.OwnerNode, "error", proxyErr)
						ew.Header().Set(ha.HeaderProxyFallback, "peer_unreachable")
						h.serveLocalRunEventsSSE(ew, er, run, lastEventID)
					},
				)
				if pErr == nil {
					proxy.ServeHTTP(w, r)
					return
				}
			}
		}
	}

	h.serveLocalRunEventsSSE(w, r, run, lastEventID)
}

func (h *Handler) handleInternalClusterRunEvents(w http.ResponseWriter, r *http.Request) {
	if h.HA == nil || h.Agent == nil {
		httpx.WriteJSONStatusError(w, http.StatusServiceUnavailable, "ha cluster run events unavailable")
		return
	}
	secret := strings.TrimSpace(h.HA.ClusterSecret())
	if secret == "" {
		httpx.WriteJSONStatusError(w, http.StatusServiceUnavailable, "cluster HMAC secret not configured")
		return
	}
	if _, ok := ha.VerifyRequest(r, secret, time.Now().UTC(), ha.DefaultSignatureMaxSkew); !ok {
		httpx.WriteJSONStatusError(w, http.StatusUnauthorized, "invalid cluster HMAC signature")
		return
	}
	runID := strings.TrimSpace(chi.URLParam(r, "run_id"))
	run, err := h.Agent.GetRun(r.Context(), runID)
	if err != nil {
		httpx.WriteRawErr(w, err)
		return
	}
	h.serveLocalRunEventsSSE(w, r, run, parseLastEventID(r))
}

func (h *Handler) serveLocalRunEventsSSE(w http.ResponseWriter, r *http.Request, run runtimeagent.AgentRun, lastEventID int64) {
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	flush := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}
	writeFrame := func(frame []byte) bool {
		if len(frame) == 0 {
			return true
		}
		if _, err := w.Write(frame); err != nil {
			return false
		}
		flush()
		return true
	}

	// Fast path: live or recently-closed in-memory RunEventRing on this owner node.
	if ring := h.Agent.GetRunRing(run.ID); ring != nil {
		catchup, ch, closed, unsub := ring.Subscribe(lastEventID)
		defer unsub()
		for _, frame := range catchup {
			if !writeFrame(frame) {
				return
			}
		}
		if closed {
			return
		}
		keepalive := time.NewTicker(sseKeepaliveInterval)
		defer keepalive.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case frame, ok := <-ch:
				if !ok {
					return
				}
				if !writeFrame(frame) {
					return
				}
			case <-keepalive.C:
				if !writeFrame([]byte(": keepalive\n\n")) {
					return
				}
			}
		}
	}

	// Fallback path 1: terminal run already persisted in DB -> emit deterministic snapshot + run.terminal.
	if runtimeagent.IsTerminalRunStatus(run.Status) {
		for _, frame := range runtimeagent.BuildTerminalSnapshotFrames(run) {
			if !writeFrame(frame) {
				return
			}
		}
		return
	}

	// Fallback path 2: active run without local ring (e.g. desktop_local or unreachable peer) ->
	// keepalive + bounded DB poll until terminal status or client disconnect.
	flush()
	keepalive := time.NewTicker(sseKeepaliveInterval)
	defer keepalive.Stop()
	poll := time.NewTicker(sseDBPollInterval)
	defer poll.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			if !writeFrame([]byte(": keepalive\n\n")) {
				return
			}
		case <-poll.C:
			if ring := h.Agent.GetRunRing(run.ID); ring != nil {
				// Ring appeared locally; drain remaining frames.
				catchup, _, closed, unsub := ring.Subscribe(lastEventID)
				unsub()
				for _, frame := range catchup {
					if !writeFrame(frame) {
						return
					}
				}
				if closed {
					return
				}
			}
			latest, err := h.Agent.GetRun(r.Context(), run.ID)
			if err != nil {
				return
			}
			if runtimeagent.IsTerminalRunStatus(latest.Status) {
				for _, frame := range runtimeagent.BuildTerminalSnapshotFrames(latest) {
					if !writeFrame(frame) {
						return
					}
				}
				return
			}
		}
	}
}

func parseLastEventID(r *http.Request) int64 {
	raw := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if raw == "" {
		raw = strings.TrimSpace(r.URL.Query().Get("last_event_id"))
	}
	if raw == "" {
		return 0
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 0 {
		return 0
	}
	return id
}
