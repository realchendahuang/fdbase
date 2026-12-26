package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fdbase/fdbase/server/internal/ext/contracts"
)

type activeControllerContextKey struct{}

// WithActiveRunController attaches an ActiveRunController to ctx for in-flight runners and HITL hooks.
func WithActiveRunController(ctx context.Context, ctrl *ActiveRunController) context.Context {
	if ctrl == nil {
		return ctx
	}
	return context.WithValue(ctx, activeControllerContextKey{}, ctrl)
}

// ActiveRunControllerFromContext extracts the ActiveRunController attached to ctx, if any.
func ActiveRunControllerFromContext(ctx context.Context) *ActiveRunController {
	if ctx == nil {
		return nil
	}
	ctrl, _ := ctx.Value(activeControllerContextKey{}).(*ActiveRunController)
	return ctrl
}

// QueuedSteer is a server-authoritative mid-flight steer instruction queued on an ActiveRunController.
type QueuedSteer struct {
	ClientSendKey     string    `json:"client_send_key"`
	Mode              string    `json:"mode"`
	Content           string    `json:"content,omitempty"`
	PromoteSubagentID string    `json:"promote_subagent_id,omitempty"`
	CallerUserID      string    `json:"caller_user_id,omitempty"`
	AcceptedAt        time.Time `json:"accepted_at"`
}

const (
	// PromoteReasonSteer is the canonical reason emitted when an incoming /steer
	// promotes a blocking foreground subagent to continue running in the background.
	PromoteReasonSteer = "steer"
)

type foregroundPromoterEntry struct {
	subagentRunID    string
	parentToolCallID string
	role             string
	promote          func(reason string) bool
}

type pendingClarify struct {
	question contracts.ClarifyQuestion
	answerCh chan map[string]any
}

// ActiveRunController coordinates server-authoritative mid-flight Steer (Phases A/B/C/D with
// `client_send_key` idempotency and Phase C pending approval cancellation), foreground subagent
// promotion on steer, and Clarify suspend/resume for a single active AgentRun.
type ActiveRunController struct {
	runID             string
	triggeredByUserID string
	ring              *RunEventRing
	canceller         contracts.PendingApprovalCanceller
	steerNotify       chan struct{}

	mu                  sync.Mutex
	phase               string
	steerQueue          []QueuedSteer
	seenSteerKeys       map[string]contracts.SteerRunResponse
	pendingApprovals    map[string]struct{}
	pendingClarifies    map[string]*pendingClarify
	foregroundPromoters map[string]foregroundPromoterEntry
	promotedSubagentID  string
}

// NewActiveRunController constructs a controller for an active run.
func NewActiveRunController(runID, triggeredByUserID string, ring *RunEventRing, canceller contracts.PendingApprovalCanceller) *ActiveRunController {
	return &ActiveRunController{
		runID:               strings.Clone(strings.TrimSpace(runID)),
		triggeredByUserID:   strings.Clone(strings.TrimSpace(triggeredByUserID)),
		ring:                ring,
		canceller:           canceller,
		steerNotify:         make(chan struct{}, 1),
		phase:               RunStatusQueued,
		seenSteerKeys:       make(map[string]contracts.SteerRunResponse),
		pendingApprovals:    make(map[string]struct{}),
		pendingClarifies:    make(map[string]*pendingClarify),
		foregroundPromoters: make(map[string]foregroundPromoterEntry),
	}
}

// RegisterForegroundPromoter registers a callback invoked when an incoming /steer promotes
// a foreground-blocking subagent to background execution without cancelling it.
func (c *ActiveRunController) RegisterForegroundPromoter(subagentRunID, parentToolCallID, role string, promote func(reason string) bool) {
	if c == nil || promote == nil {
		return
	}
	id := strings.Clone(strings.TrimSpace(subagentRunID))
	if id == "" {
		return
	}
	c.mu.Lock()
	if c.foregroundPromoters == nil {
		c.foregroundPromoters = make(map[string]foregroundPromoterEntry)
	}
	c.foregroundPromoters[id] = foregroundPromoterEntry{
		subagentRunID:    id,
		parentToolCallID: strings.Clone(strings.TrimSpace(parentToolCallID)),
		role:             strings.Clone(strings.TrimSpace(role)),
		promote:          promote,
	}
	c.mu.Unlock()
}

// UnregisterForegroundPromoter removes a previously registered foreground subagent promoter.
func (c *ActiveRunController) UnregisterForegroundPromoter(subagentRunID string) {
	if c == nil {
		return
	}
	id := strings.TrimSpace(subagentRunID)
	if id == "" {
		return
	}
	c.mu.Lock()
	delete(c.foregroundPromoters, id)
	c.mu.Unlock()
}

// PromoteForegroundSubagents promotes all currently blocking foreground subagents of this run
// to background execution (without cancelling their goroutines) and emits `subagent.promoted`
// frames to the parent RunEventRing.
func (c *ActiveRunController) PromoteForegroundSubagents(reason string) []string {
	if c == nil {
		return nil
	}
	cleanReason := strings.Clone(strings.TrimSpace(reason))
	if cleanReason == "" {
		cleanReason = PromoteReasonSteer
	}
	c.mu.Lock()
	if len(c.foregroundPromoters) == 0 {
		c.mu.Unlock()
		return nil
	}
	entries := make([]foregroundPromoterEntry, 0, len(c.foregroundPromoters))
	for _, e := range c.foregroundPromoters {
		entries = append(entries, e)
	}
	clear(c.foregroundPromoters)
	c.mu.Unlock()

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].subagentRunID < entries[j].subagentRunID
	})

	promoted := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.promote == nil || !e.promote(cleanReason) {
			continue
		}
		promoted = append(promoted, e.subagentRunID)
		c.mu.Lock()
		c.promotedSubagentID = e.subagentRunID
		c.mu.Unlock()
		if c.ring != nil {
			pPayload, _ := json.Marshal(map[string]any{
				"subagent_run_id":     e.subagentRunID,
				"subagent_id":         e.subagentRunID,
				"parent_run_id":       c.runID,
				"parent_tool_call_id": e.parentToolCallID,
				"role":                e.role,
				"reason":              cleanReason,
			})
			c.ring.Publish(contracts.StreamEventSubagentPromoted, cleanReason, pPayload)
		}
	}
	return promoted
}

// EnqueueSteer is a semantic alias for Steer invoked by callers enqueueing mid-flight steering.
func (c *ActiveRunController) EnqueueSteer(ctx context.Context, callerUserID string, req contracts.SteerRunRequest) (contracts.SteerRunResponse, error) {
	return c.Steer(ctx, callerUserID, req)
}

// Phase returns the current server-authoritative execution phase.
func (c *ActiveRunController) Phase() string {
	if c == nil {
		return RunStatusCompleted
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.phase
}

// SetPhase updates the run's current phase (queued, running, waiting_approval, completed, aborted, failed).
func (c *ActiveRunController) SetPhase(phase string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.phase = strings.Clone(strings.TrimSpace(phase))
	c.mu.Unlock()
}

// RegisterPendingApproval marks approvalID as pending and transitions the controller into Phase C
// (`waiting_approval`) so any incoming Steer cancels the approval with `"cancelled_by_steer"`.
func (c *ActiveRunController) RegisterPendingApproval(approvalID string) {
	if c == nil {
		return
	}
	id := strings.Clone(strings.TrimSpace(approvalID))
	if id == "" {
		return
	}
	c.mu.Lock()
	c.pendingApprovals[id] = struct{}{}
	if !IsTerminalRunStatus(c.phase) {
		c.phase = RunStatusWaitingApproval
	}
	c.mu.Unlock()
	if c.ring != nil {
		payload, _ := json.Marshal(map[string]any{
			"approval_id": id,
			"status":      RunStatusWaitingApproval,
		})
		c.ring.Publish(contracts.StreamEventApprovalRequested, "", payload)
	}
}

// UnregisterPendingApproval removes approvalID once decided or cancelled, restoring `running`
// when no other pending approvals remain.
func (c *ActiveRunController) UnregisterPendingApproval(approvalID string) {
	if c == nil {
		return
	}
	id := strings.TrimSpace(approvalID)
	if id == "" {
		return
	}
	c.mu.Lock()
	delete(c.pendingApprovals, id)
	if len(c.pendingApprovals) == 0 && c.phase == RunStatusWaitingApproval {
		c.phase = RunStatusRunning
	}
	c.mu.Unlock()
}

// SteerNotify returns a channel signaled whenever a new steer instruction is enqueued.
func (c *ActiveRunController) SteerNotify() <-chan struct{} {
	if c == nil {
		return nil
	}
	return c.steerNotify
}

// DrainSteers removes and returns all queued steer instructions in FIFO order.
func (c *ActiveRunController) DrainSteers() []QueuedSteer {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.steerQueue) == 0 {
		return nil
	}
	out := make([]QueuedSteer, len(c.steerQueue))
	copy(out, c.steerQueue)
	c.steerQueue = c.steerQueue[:0]
	return out
}

// PromotedSubagentID returns the latest foregrounded subagent ID, if any.
func (c *ActiveRunController) PromotedSubagentID() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.promotedSubagentID
}

// Steer applies server-authoritative mid-flight steering across Phases A/B/C/D:
//   - Idempotent on `client_send_key`.
//   - Phase D (terminal): rejects with `ErrRunAlreadyTerminal` (HTTP 409).
//   - Phase C (`waiting_approval`): cancels pending HITL approvals via `PendingApprovalCanceller`
//     with reason `"cancelled_by_steer"` (never auto-approving) and enqueues the steer.
//   - Phase A (`queued`) / Phase B (`running`): enqueues steer and emits `steer.accepted`
//     (plus `subagent.promoted` when mode == `promote_subagent`).
func (c *ActiveRunController) Steer(ctx context.Context, callerUserID string, req contracts.SteerRunRequest) (contracts.SteerRunResponse, error) {
	if c == nil {
		return contracts.SteerRunResponse{}, ErrRunAlreadyTerminal
	}
	sendKey := strings.Clone(strings.TrimSpace(req.ClientSendKey))
	if sendKey == "" {
		return contracts.SteerRunResponse{}, fmt.Errorf("%w: client_send_key is required", ErrInvalid)
	}
	mode := strings.Clone(strings.ToLower(strings.TrimSpace(req.Mode)))
	if mode == "" {
		mode = contracts.SteerModeInterrupt
	}
	content := strings.TrimSpace(req.Content)
	promoteID := strings.Clone(strings.TrimSpace(req.PromoteSubagentID))
	switch mode {
	case contracts.SteerModeInterrupt, contracts.SteerModeAppend:
		if content == "" {
			return contracts.SteerRunResponse{}, fmt.Errorf("%w: content is required for steer mode %q", ErrInvalid, mode)
		}
	case contracts.SteerModePromoteSubagent:
		if promoteID == "" {
			return contracts.SteerRunResponse{}, fmt.Errorf("%w: promote_subagent_id is required for promote_subagent mode", ErrInvalid)
		}
	default:
		return contracts.SteerRunResponse{}, fmt.Errorf("%w: invalid steer mode %q", ErrInvalid, req.Mode)
	}

	c.mu.Lock()
	if prev, dup := c.seenSteerKeys[sendKey]; dup {
		prev.Deduplicated = true
		c.mu.Unlock()
		return prev, nil
	}
	if IsTerminalRunStatus(c.phase) {
		c.mu.Unlock()
		return contracts.SteerRunResponse{}, ErrRunAlreadyTerminal
	}
	prevPhase := c.phase
	var toCancel []string
	if c.phase == RunStatusWaitingApproval && len(c.pendingApprovals) > 0 {
		toCancel = make([]string, 0, len(c.pendingApprovals))
		for id := range c.pendingApprovals {
			toCancel = append(toCancel, id)
		}
		sort.Strings(toCancel)
	}
	c.mu.Unlock()

	// Phase C: cancel all pending HITL approvals with explicit reason "cancelled_by_steer"
	// outside the mutex so DB/network calls never stall concurrent SSE/state readers.
	actor := strings.TrimSpace(callerUserID)
	if actor == "" {
		actor = "system:steer"
	}
	var cancelledIDs []string
	if len(toCancel) > 0 {
		for _, appID := range toCancel {
			if c.canceller != nil {
				if err := c.canceller.CancelPendingApproval(ctx, appID, actor, contracts.ApprovalCancelReasonSteer); err != nil {
					return contracts.SteerRunResponse{}, fmt.Errorf("cancel pending approval %s on steer: %w", appID, err)
				}
			}
			cancelledIDs = append(cancelledIDs, appID)
		}
	}

	c.mu.Lock()
	if prev, dup := c.seenSteerKeys[sendKey]; dup {
		prev.Deduplicated = true
		c.mu.Unlock()
		return prev, nil
	}
	if IsTerminalRunStatus(c.phase) {
		c.mu.Unlock()
		return contracts.SteerRunResponse{}, ErrRunAlreadyTerminal
	}
	for _, appID := range cancelledIDs {
		delete(c.pendingApprovals, appID)
	}
	if len(c.pendingApprovals) == 0 && c.phase == RunStatusWaitingApproval {
		c.phase = RunStatusRunning
	}
	c.steerQueue = append(c.steerQueue, QueuedSteer{
		ClientSendKey:     sendKey,
		Mode:              mode,
		Content:           content,
		PromoteSubagentID: promoteID,
		CallerUserID:      strings.Clone(strings.TrimSpace(callerUserID)),
		AcceptedAt:        time.Now().UTC(),
	})
	if mode == contracts.SteerModePromoteSubagent {
		c.promotedSubagentID = promoteID
	}
	resp := contracts.SteerRunResponse{
		Accepted:             true,
		RunID:                c.runID,
		Phase:                prevPhase,
		CancelledApprovalIDs: cancelledIDs,
		QueueDepth:           len(c.steerQueue),
	}
	c.seenSteerKeys[sendKey] = resp
	c.mu.Unlock()

	select {
	case c.steerNotify <- struct{}{}:
	default:
	}

	if c.ring != nil {
		payload, _ := json.Marshal(map[string]any{
			"client_send_key":        sendKey,
			"mode":                   mode,
			"phase":                  prevPhase,
			"cancelled_approval_ids": cancelledIDs,
			"queue_depth":            resp.QueueDepth,
			"promote_subagent_id":    promoteID,
		})
		c.ring.Publish(contracts.StreamEventSteerAccepted, "", payload)
		if mode == contracts.SteerModePromoteSubagent {
			pPayload, _ := json.Marshal(map[string]any{
				"subagent_id": promoteID,
			})
			c.ring.Publish(contracts.StreamEventSubagentPromoted, "", pPayload)
		}
	}

	// Phase B foreground-to-background promotion: when a steering instruction arrives while
	// the parent run is synchronously waiting on foreground subagents, promote them to
	// background execution immediately so the parent turn unblocks without losing subagent work.
	if mode == contracts.SteerModeInterrupt || mode == contracts.SteerModeAppend {
		c.PromoteForegroundSubagents(PromoteReasonSteer)
	}

	return resp, nil
}

// RequestClarify suspends the calling runner goroutine until the run initiator submits an answer
// via AnswerClarify or ctx is cancelled.
func (c *ActiveRunController) RequestClarify(ctx context.Context, q contracts.ClarifyQuestion) (map[string]any, error) {
	if c == nil {
		return nil, ErrRunAlreadyTerminal
	}
	qID := strings.Clone(strings.TrimSpace(q.QuestionID))
	if qID == "" {
		return nil, fmt.Errorf("%w: question_id is required", ErrInvalid)
	}
	q.QuestionID = qID
	q.RunID = c.runID
	if q.CreatedAt.IsZero() {
		q.CreatedAt = time.Now().UTC()
	}

	pc := &pendingClarify{
		question: q,
		answerCh: make(chan map[string]any, 1),
	}

	c.mu.Lock()
	if IsTerminalRunStatus(c.phase) {
		c.mu.Unlock()
		return nil, ErrRunAlreadyTerminal
	}
	c.pendingClarifies[qID] = pc
	c.mu.Unlock()

	if c.ring != nil {
		raw, _ := json.Marshal(q)
		c.ring.Publish(contracts.StreamEventClarifyRequested, "", raw)
	}

	defer func() {
		c.mu.Lock()
		if cur, ok := c.pendingClarifies[qID]; ok && cur == pc {
			delete(c.pendingClarifies, qID)
		}
		c.mu.Unlock()
	}()

	select {
	case ans := <-pc.answerCh:
		return ans, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// AnswerClarify validates that callerUserID matches the run's TriggeredByUserID and delivers
// structured answers to the suspended RequestClarify waiter.
func (c *ActiveRunController) AnswerClarify(callerUserID, questionID string, answers map[string]any) (contracts.ClarifyAnswerResponse, error) {
	if c == nil {
		return contracts.ClarifyAnswerResponse{}, ErrRunAlreadyTerminal
	}
	qID := strings.TrimSpace(questionID)
	if qID == "" {
		return contracts.ClarifyAnswerResponse{}, fmt.Errorf("%w: question_id is required", ErrInvalid)
	}
	caller := strings.TrimSpace(callerUserID)
	if c.triggeredByUserID != "" && caller != c.triggeredByUserID {
		return contracts.ClarifyAnswerResponse{}, ErrClarifyForbidden
	}

	c.mu.Lock()
	if IsTerminalRunStatus(c.phase) {
		c.mu.Unlock()
		return contracts.ClarifyAnswerResponse{}, ErrRunAlreadyTerminal
	}
	pc, ok := c.pendingClarifies[qID]
	if !ok {
		c.mu.Unlock()
		return contracts.ClarifyAnswerResponse{}, ErrClarifyNotPending
	}
	delete(c.pendingClarifies, qID)
	c.mu.Unlock()

	cp := make(map[string]any, len(answers))
	for k, v := range answers {
		cp[k] = v
	}
	select {
	case pc.answerCh <- cp:
	default:
	}

	if c.ring != nil {
		raw, _ := json.Marshal(map[string]any{
			"question_id": qID,
			"answered_by": caller,
		})
		c.ring.Publish(contracts.StreamEventClarifyAnswered, "", raw)
	}

	return contracts.ClarifyAnswerResponse{
		Accepted:   true,
		RunID:      c.runID,
		QuestionID: qID,
	}, nil
}
