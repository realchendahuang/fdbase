package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/fdbase/fdbase/server/internal/api/httpx"
	"github.com/fdbase/fdbase/server/internal/core/auth"
	"github.com/fdbase/fdbase/server/internal/platform/ha"
	runtimeagent "github.com/fdbase/fdbase/server/internal/runtime/agent"
)

type SteerAgentRunInput struct {
	RunID string `path:"run_id"`
	Body  struct {
		Mode              string `json:"mode,omitempty" enum:"interrupt,append,promote_subagent" doc:"Server-authoritative steer mode (default interrupt)"`
		Content           string `json:"content,omitempty" doc:"Steering instruction content (required for interrupt and append modes)"`
		ClientSendKey     string `json:"client_send_key" minLength:"1" doc:"Client-generated idempotency key"`
		PromoteSubagentID string `json:"promote_subagent_id,omitempty" doc:"Subagent ID to promote when mode is promote_subagent"`
	}
}

type SteerAgentRunOutput struct {
	Body runtimeagent.SteerRunResponse
}

type ClarifyAgentRunInput struct {
	RunID      string `path:"run_id"`
	QuestionID string `path:"question_id"`
	Body       struct {
		Answers map[string]any `json:"answers" doc:"Structured answers keyed by ClarifyQuestionItem ID"`
	}
}

type ClarifyAgentRunOutput struct {
	Body runtimeagent.ClarifyAnswerResponse
}

func (h *Handler) registerSteerClarifyHumaRoutes(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "steer-agent-run",
		Method:      http.MethodPost,
		Path:        "/api/v1/agent/runs/{run_id}/steer",
		Summary:     "Send a server-authoritative mid-flight steer instruction to an active agent run",
		Tags:        []string{"Agent"},
	}, func(ctx context.Context, in *SteerAgentRunInput) (*SteerAgentRunOutput, error) {
		run, err := h.requireRunAccess(ctx, in.RunID, auth.PermWrite)
		if err != nil {
			return nil, err
		}
		callerUserID := httpx.CurrentUserID(ctx)
		if h.Auth != nil {
			if p, ok := auth.PrincipalFromContext(ctx); ok {
				callerUserID = p.User.ID
				if !httpx.IsAdminRole(p.User.Role) && run.TriggeredByUserID != "" && run.TriggeredByUserID != p.User.ID {
					return nil, httpx.NewCodedError(http.StatusForbidden, "FORBIDDEN", "only the run initiator or org admin may steer this run")
				}
			}
		}
		if runtimeagent.IsTerminalRunStatus(run.Status) {
			return nil, httpx.NewCodedError(http.StatusConflict, "RUN_ALREADY_TERMINAL", runtimeagent.ErrRunAlreadyTerminal.Error())
		}

		// Forward to remote owner_node via HMAC-authenticated internal endpoint when applicable.
		if h.HA != nil && strings.TrimSpace(run.OwnerNode) != "" && strings.TrimSpace(run.OwnerNode) != h.HA.NodeID() {
			if peerURL, ok := h.HA.ResolvePeerURL(run.OwnerNode); ok && peerURL != "" {
				if secret := strings.TrimSpace(h.HA.ClusterSecret()); secret != "" {
					resp, fErr := ha.SendInternalSteer(ctx, peerURL, ha.InternalSteerRequest{
						RunID:             run.ID,
						CallerUserID:      callerUserID,
						Mode:              strings.TrimSpace(in.Body.Mode),
						Content:           in.Body.Content,
						ClientSendKey:     strings.TrimSpace(in.Body.ClientSendKey),
						PromoteSubagentID: strings.TrimSpace(in.Body.PromoteSubagentID),
					}, h.HA.NodeID(), secret, nil)
					if fErr != nil {
						return nil, httpx.ErrServiceUnavailable("owner node steer forward")
					}
					defer resp.Body.Close()
					if resp.StatusCode != http.StatusOK {
						return nil, mapPeerForwardError(resp.StatusCode, resp.Body)
					}
					var body runtimeagent.SteerRunResponse
					if dErr := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&body); dErr != nil {
						return nil, httpx.ErrServiceUnavailable("owner node steer response")
					}
					return &SteerAgentRunOutput{Body: body}, nil
				}
			}
		}

		res, err := h.Agent.SteerRun(ctx, run.ID, callerUserID, runtimeagent.SteerRunRequest{
			Mode:              strings.TrimSpace(in.Body.Mode),
			Content:           in.Body.Content,
			ClientSendKey:     strings.TrimSpace(in.Body.ClientSendKey),
			PromoteSubagentID: strings.TrimSpace(in.Body.PromoteSubagentID),
		})
		if err != nil {
			return nil, httpx.MapErr(err)
		}
		return &SteerAgentRunOutput{Body: res}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "answer-agent-run-clarify",
		Method:      http.MethodPost,
		Path:        "/api/v1/agent/runs/{run_id}/clarify/{question_id}",
		Summary:     "Submit the run initiator's structured answer to a pending clarify question",
		Tags:        []string{"Agent"},
	}, func(ctx context.Context, in *ClarifyAgentRunInput) (*ClarifyAgentRunOutput, error) {
		run, err := h.requireRunAccess(ctx, in.RunID, auth.PermWrite)
		if err != nil {
			return nil, err
		}
		callerUserID := httpx.CurrentUserID(ctx)
		if h.Auth != nil {
			if p, ok := auth.PrincipalFromContext(ctx); ok {
				callerUserID = p.User.ID
				if run.TriggeredByUserID != "" && run.TriggeredByUserID != p.User.ID {
					return nil, httpx.NewCodedError(http.StatusForbidden, "FORBIDDEN", runtimeagent.ErrClarifyForbidden.Error())
				}
			}
		}
		if runtimeagent.IsTerminalRunStatus(run.Status) {
			return nil, httpx.NewCodedError(http.StatusConflict, "RUN_ALREADY_TERMINAL", runtimeagent.ErrRunAlreadyTerminal.Error())
		}

		// Forward to remote owner_node via HMAC-authenticated internal endpoint when applicable.
		if h.HA != nil && strings.TrimSpace(run.OwnerNode) != "" && strings.TrimSpace(run.OwnerNode) != h.HA.NodeID() {
			if peerURL, ok := h.HA.ResolvePeerURL(run.OwnerNode); ok && peerURL != "" {
				if secret := strings.TrimSpace(h.HA.ClusterSecret()); secret != "" {
					resp, fErr := ha.SendInternalClarify(ctx, peerURL, ha.InternalClarifyRequest{
						RunID:        run.ID,
						QuestionID:   strings.TrimSpace(in.QuestionID),
						CallerUserID: callerUserID,
						Answers:      in.Body.Answers,
					}, h.HA.NodeID(), secret, nil)
					if fErr != nil {
						return nil, httpx.ErrServiceUnavailable("owner node clarify forward")
					}
					defer resp.Body.Close()
					if resp.StatusCode != http.StatusOK {
						return nil, mapPeerForwardError(resp.StatusCode, resp.Body)
					}
					var body runtimeagent.ClarifyAnswerResponse
					if dErr := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&body); dErr != nil {
						return nil, httpx.ErrServiceUnavailable("owner node clarify response")
					}
					return &ClarifyAgentRunOutput{Body: body}, nil
				}
			}
		}

		res, err := h.Agent.ClarifyRun(ctx, run.ID, strings.TrimSpace(in.QuestionID), callerUserID, runtimeagent.ClarifyAnswerRequest{
			Answers: in.Body.Answers,
		})
		if err != nil {
			return nil, httpx.MapErr(err)
		}
		return &ClarifyAgentRunOutput{Body: res}, nil
	})
}

func (h *Handler) handleInternalClusterRunSteer(w http.ResponseWriter, r *http.Request) {
	if h.HA == nil || h.Agent == nil {
		httpx.WriteJSONStatusError(w, http.StatusServiceUnavailable, "ha cluster steer unavailable")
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
	var req ha.InternalSteerRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
		httpx.WriteJSONStatusError(w, http.StatusBadRequest, "invalid steer request")
		return
	}
	res, err := h.Agent.SteerRun(r.Context(), strings.TrimSpace(req.RunID), strings.TrimSpace(req.CallerUserID), runtimeagent.SteerRunRequest{
		Mode:              strings.TrimSpace(req.Mode),
		Content:           req.Content,
		ClientSendKey:     strings.TrimSpace(req.ClientSendKey),
		PromoteSubagentID: strings.TrimSpace(req.PromoteSubagentID),
	})
	if err != nil {
		httpx.WriteRawErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(res)
}

func (h *Handler) handleInternalClusterRunClarify(w http.ResponseWriter, r *http.Request) {
	if h.HA == nil || h.Agent == nil {
		httpx.WriteJSONStatusError(w, http.StatusServiceUnavailable, "ha cluster clarify unavailable")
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
	var req ha.InternalClarifyRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
		httpx.WriteJSONStatusError(w, http.StatusBadRequest, "invalid clarify request")
		return
	}
	res, err := h.Agent.ClarifyRun(r.Context(), strings.TrimSpace(req.RunID), strings.TrimSpace(req.QuestionID), strings.TrimSpace(req.CallerUserID), runtimeagent.ClarifyAnswerRequest{
		Answers: req.Answers,
	})
	if err != nil {
		httpx.WriteRawErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(res)
}

func mapPeerForwardError(statusCode int, body io.Reader) error {
	raw, _ := io.ReadAll(io.LimitReader(body, 4096))
	msg := strings.TrimSpace(string(raw))
	if msg == "" {
		msg = http.StatusText(statusCode)
	}
	switch statusCode {
	case http.StatusConflict:
		return httpx.NewCodedError(http.StatusConflict, "RUN_ALREADY_TERMINAL", msg)
	case http.StatusForbidden:
		return httpx.NewCodedError(http.StatusForbidden, "FORBIDDEN", msg)
	case http.StatusNotFound:
		return httpx.NewCodedError(http.StatusNotFound, "NOT_FOUND", msg)
	case http.StatusBadRequest:
		return httpx.NewCodedError(http.StatusBadRequest, "INVALID_INPUT", msg)
	default:
		return errors.New(msg)
	}
}
