package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// WithApprovalImpactPreviewer attaches the optional Layer 2 What-If previewer SPI.
func WithApprovalImpactPreviewer(p ApprovalImpactPreviewer) ServiceOption {
	return func(s *Service) {
		s.impactPreviewer = p
	}
}

// WithPendingApprovalCanceller attaches the optional Layer 2 pending approval canceller SPI
// invoked during Phase C Steer.
func WithPendingApprovalCanceller(c PendingApprovalCanceller) ServiceOption {
	return func(s *Service) {
		s.approvalCanceller = c
	}
}

// WithRingRetainAfterClose overrides how long a closed RunEventRing stays in memory for late reconnects.
func WithRingRetainAfterClose(d time.Duration) ServiceOption {
	return func(s *Service) {
		if d >= 0 {
			s.ringRetainAfterClose = d
		}
	}
}

// GetRunRing returns the in-memory RunEventRing for runID (if active or within post-close retention).
func (s *Service) GetRunRing(runID string) *RunEventRing {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rings[strings.TrimSpace(runID)]
}

// GetActiveController returns the live ActiveRunController for runID when executing on this node.
func (s *Service) GetActiveController(runID string) *ActiveRunController {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if active := s.activeRuns[strings.TrimSpace(runID)]; active != nil {
		return active.ctrl
	}
	return nil
}

// ImpactPreviewer returns the configured What-If ApprovalImpactPreviewer SPI, if any.
func (s *Service) ImpactPreviewer() ApprovalImpactPreviewer {
	if s == nil {
		return nil
	}
	return s.impactPreviewer
}

// SteerRun applies a server-authoritative mid-flight steer command to runID.
func (s *Service) SteerRun(ctx context.Context, runID, callerUserID string, req SteerRunRequest) (SteerRunResponse, error) {
	if s == nil || s.store == nil {
		return SteerRunResponse{}, ErrNotFound
	}
	runID = strings.TrimSpace(runID)
	s.mu.Lock()
	active := s.activeRuns[runID]
	s.mu.Unlock()
	if active != nil && active.ctrl != nil {
		return active.ctrl.Steer(ctx, callerUserID, req)
	}
	run, err := s.store.GetRun(ctx, runID)
	if err != nil {
		return SteerRunResponse{}, err
	}
	if IsTerminalRunStatus(run.Status) {
		return SteerRunResponse{}, ErrRunAlreadyTerminal
	}
	return SteerRunResponse{}, fmt.Errorf("%w: run %s has no active local controller", ErrConflict, runID)
}

// ClarifyRun delivers the run initiator's structured answer to a pending clarify question.
func (s *Service) ClarifyRun(ctx context.Context, runID, questionID, callerUserID string, req ClarifyAnswerRequest) (ClarifyAnswerResponse, error) {
	if s == nil || s.store == nil {
		return ClarifyAnswerResponse{}, ErrNotFound
	}
	runID = strings.TrimSpace(runID)
	s.mu.Lock()
	active := s.activeRuns[runID]
	s.mu.Unlock()
	if active != nil && active.ctrl != nil {
		return active.ctrl.AnswerClarify(callerUserID, questionID, req.Answers)
	}
	run, err := s.store.GetRun(ctx, runID)
	if err != nil {
		return ClarifyAnswerResponse{}, err
	}
	if IsTerminalRunStatus(run.Status) {
		return ClarifyAnswerResponse{}, ErrRunAlreadyTerminal
	}
	return ClarifyAnswerResponse{}, ErrClarifyNotPending
}

// ExtractOutputMD extracts persisted assistant markdown output from an AgentRun's RunnerMeta JSON.
func ExtractOutputMD(runnerMeta json.RawMessage) string {
	return extractMetaString(runnerMeta, "output_md")
}

// ExtractLeaseEpoch reads the active lease_epoch from runner_meta (defaulting to 1).
func ExtractLeaseEpoch(runnerMeta json.RawMessage) int64 {
	if len(runnerMeta) == 0 {
		return 1
	}
	var meta map[string]any
	if err := json.Unmarshal(runnerMeta, &meta); err != nil || meta == nil {
		return 1
	}
	switch v := meta["lease_epoch"].(type) {
	case float64:
		if int64(v) > 0 {
			return int64(v)
		}
	case int64:
		if v > 0 {
			return v
		}
	case json.Number:
		if n, err := v.Int64(); err == nil && n > 0 {
			return n
		}
	}
	return 1
}

func extractMetaString(raw json.RawMessage, key string) string {
	if len(raw) == 0 {
		return ""
	}
	var meta map[string]any
	if err := json.Unmarshal(raw, &meta); err != nil || meta == nil {
		return ""
	}
	v, _ := meta[key].(string)
	return v
}

func mergeRunMeta(existing, incoming json.RawMessage, leaseEpoch int64, phase string, extra map[string]any) (json.RawMessage, error) {
	merged := make(map[string]any)
	if len(existing) > 0 {
		_ = json.Unmarshal(existing, &merged)
	}
	if len(incoming) > 0 && strings.TrimSpace(string(incoming)) != "null" {
		var patch map[string]any
		if err := json.Unmarshal(incoming, &patch); err != nil {
			return nil, fmt.Errorf("%w: runner_meta must be a JSON object", ErrInvalid)
		}
		for k, v := range patch {
			merged[k] = v
		}
	}
	for k, v := range extra {
		merged[k] = v
	}
	merged["lease_epoch"] = leaseEpoch
	merged["last_sync_phase"] = phase
	merged["last_sync_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	return FormatJSON(merged), nil
}
