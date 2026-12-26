package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

const (
	// MaxSubagentDepth locks subagent spawning strictly to top-level runs (ParentRunID == "").
	MaxSubagentDepth = 1
	// MaxConcurrentSubagentsPerRun caps simultaneously active subagents spawned by one parent run.
	MaxConcurrentSubagentsPerRun = 4
	// MaxTotalSubagentsPerRun caps cumulative subagents spawned across one parent run's lifetime.
	MaxTotalSubagentsPerRun = 12
	// SubagentTextMirrorThrottleMs batches text_delta/thinking_delta frames mirrored to the parent ring.
	SubagentTextMirrorThrottleMs = 250

	// SpawnSubagentToolName and WaitSubagentToolName are the canonical built-in subagent tools.
	SpawnSubagentToolName = "spawn_subagent"
	WaitSubagentToolName  = "wait_subagent"

	// SubagentEnabledEnvVar is the emergency runtime kill-switch for spawn_subagent / wait_subagent.
	SubagentEnabledEnvVar = "FDBASE_AGENT_SUBAGENT_ENABLED"

	defaultWaitSubagentTimeoutSec = 60
	maxWaitSubagentTimeoutSec     = 300
)

var (
	ErrSubagentDepthExceeded    = errors.New("agent: spawn_subagent forbidden inside a subagent (max depth = 1)")
	ErrSubagentConcurrencyLimit = errors.New("agent: max concurrent subagents per parent run reached")
	ErrSubagentTotalLimit       = errors.New("agent: max total subagents per parent run reached")
	ErrSubagentNotFound         = errors.New("agent: subagent run not found for parent run")
	ErrSubagentDisabled         = errors.New("agent: spawn_subagent is disabled by FDBASE_AGENT_SUBAGENT_ENABLED")
)

// IsSubagentEnabled checks FDBASE_AGENT_SUBAGENT_ENABLED (default enabled).
func IsSubagentEnabled() bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(SubagentEnabledEnvVar)))
	switch raw {
	case "0", "false", "off", "no":
		return false
	default:
		return true
	}
}

// SpawnSubagentArgs defines the structured arguments accepted by `spawn_subagent`.
type SpawnSubagentArgs struct {
	TaskPrompt      string `json:"task_prompt" doc:"清晰自包含的子任务指令与期望输出格式"`
	Role            string `json:"role,omitempty" doc:"子代理职责头衔（如 '财务表核对员'），用于 ToneAgentTree 卡片标题"`
	ProfileSlug     string `json:"profile_slug,omitempty" doc:"可选指定同空间下特定 AgentProfile"`
	ModelTier       string `json:"model_tier,omitempty" enum:"fast,default,reasoning" default:"default"`
	IsolatedContext bool   `json:"isolated_context,omitempty" doc:"盲审模式：剥离父会话历史与动态记忆，仅注入静态安全边界与 task_prompt"`
	ReadOnly        bool   `json:"read_only,omitempty" default:"true" doc:"默认仅挂载只读工具集，防并行子代理竞态写"`
	RunInBackground bool   `json:"run_in_background,omitempty" default:"false" doc:"为 true 时立即返回 subagent_run_id 后台运行"`
}

// UnmarshalJSON defaults ReadOnly to true when omitted from the JSON payload.
func (a *SpawnSubagentArgs) UnmarshalJSON(data []byte) error {
	type rawArgs struct {
		TaskPrompt      string `json:"task_prompt"`
		Role            string `json:"role,omitempty"`
		ProfileSlug     string `json:"profile_slug,omitempty"`
		ModelTier       string `json:"model_tier,omitempty"`
		IsolatedContext bool   `json:"isolated_context,omitempty"`
		ReadOnly        *bool  `json:"read_only,omitempty"`
		RunInBackground bool   `json:"run_in_background,omitempty"`
	}
	var raw rawArgs
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	a.TaskPrompt = raw.TaskPrompt
	a.Role = raw.Role
	a.ProfileSlug = raw.ProfileSlug
	a.ModelTier = raw.ModelTier
	a.IsolatedContext = raw.IsolatedContext
	if raw.ReadOnly == nil {
		a.ReadOnly = true
	} else {
		a.ReadOnly = *raw.ReadOnly
	}
	a.RunInBackground = raw.RunInBackground
	return nil
}

// WaitSubagentArgs defines the structured arguments accepted by `wait_subagent`.
type WaitSubagentArgs struct {
	SubagentRunID string `json:"subagent_run_id" doc:"后台运行中的子代理 Run UUID"`
	TimeoutSec    int    `json:"timeout_sec,omitempty" default:"60" doc:"最长等待秒数（上限 300s）"`
}

type subagentManagerContextKey struct{}
type isolatedContextKey struct{}
type subagentEventHookKey struct{}

// WithSubagentManager binds a parent-run SubagentManager into ctx.
func WithSubagentManager(ctx context.Context, mgr *SubagentManager) context.Context {
	if mgr == nil {
		return ctx
	}
	return context.WithValue(ctx, subagentManagerContextKey{}, mgr)
}

// SubagentManagerFromContext extracts the parent-run SubagentManager from ctx, if any.
func SubagentManagerFromContext(ctx context.Context) *SubagentManager {
	if ctx == nil {
		return nil
	}
	mgr, _ := ctx.Value(subagentManagerContextKey{}).(*SubagentManager)
	return mgr
}

// WithIsolatedContext marks a subagent execution context as blind-review isolated
// (strips parent conversation history and dynamic memory).
func WithIsolatedContext(ctx context.Context, isolated bool) context.Context {
	if !isolated {
		return ctx
	}
	return context.WithValue(ctx, isolatedContextKey{}, true)
}

// IsolatedContextFromContext reports whether ctx requests blind-review isolated context.
func IsolatedContextFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(isolatedContextKey{}).(bool)
	return v
}

func withSubagentEventHook(ctx context.Context, hook func(RunEvent)) context.Context {
	if hook == nil {
		return ctx
	}
	return context.WithValue(ctx, subagentEventHookKey{}, hook)
}

func subagentEventHookFromContext(ctx context.Context) func(RunEvent) {
	if ctx == nil {
		return nil
	}
	fn, _ := ctx.Value(subagentEventHookKey{}).(func(RunEvent))
	return fn
}

// SubagentToolDefs returns the built-in ToolDefs for `spawn_subagent` and `wait_subagent`.
func SubagentToolDefs() []ToolDef {
	if !IsSubagentEnabled() {
		return nil
	}
	return []ToolDef{
		{
			Name:        SpawnSubagentToolName,
			Description: "派生一个受深度（<=1）与并发（<=4，累计 <=12）硬封顶保护的轻量进程内子代理执行子任务；支持只读默认、盲审隔离上下文（isolated_context）与后台运行。前台等待期间若收到用户 /steer 指令会自动无损晋升至后台。",
			Parameters: json.RawMessage(`{
				"type": "object",
				"properties": {
					"task_prompt": {"type": "string", "description": "清晰自包含的子任务指令与期望输出格式"},
					"role": {"type": "string", "description": "子代理职责头衔（如 '财务表核对员'）"},
					"profile_slug": {"type": "string", "description": "可选指定同空间下特定 AgentProfile"},
					"model_tier": {"type": "string", "enum": ["fast", "default", "reasoning"], "default": "default"},
					"isolated_context": {"type": "boolean", "description": "盲审模式：剥离父会话历史与动态记忆，仅注入静态安全边界与 task_prompt"},
					"read_only": {"type": "boolean", "default": true, "description": "默认仅挂载只读工具集，防并行子代理竞态写"},
					"run_in_background": {"type": "boolean", "default": false, "description": "为 true 时立即返回 subagent_run_id 后台运行"}
				},
				"required": ["task_prompt"]
			}`),
		},
		{
			Name:        WaitSubagentToolName,
			Description: "等待一个后台运行中（或因 /steer 晋升至后台）的子代理完成并返回其最终结果。",
			Parameters: json.RawMessage(`{
				"type": "object",
				"properties": {
					"subagent_run_id": {"type": "string", "description": "后台运行中的子代理 Run UUID"},
					"timeout_sec": {"type": "integer", "default": 60, "description": "最长等待秒数（上限 300s）"}
				},
				"required": ["subagent_run_id"]
			}`),
		},
	}
}

type managedSubagent struct {
	runID  string
	role   string
	active *activeHeadlessRun
	mirror *subagentEventMirror
}

// SubagentManager coordinates bounded child runs spawned by a single top-level parent run.
type SubagentManager struct {
	svc        *Service
	parentReq  RunRequest
	parentRun  *activeHeadlessRun
	parentRing *RunEventRing
	parentCtrl *ActiveRunController

	mu          sync.Mutex
	activeCount int
	totalCount  int
	children    map[string]*managedSubagent
}

// NewSubagentManager creates a per-parent-run SubagentManager.
func NewSubagentManager(svc *Service, parentRun *activeHeadlessRun, parentReq RunRequest) *SubagentManager {
	var ring *RunEventRing
	var ctrl *ActiveRunController
	if parentRun != nil {
		ring = parentRun.ring
		ctrl = parentRun.ctrl
	}
	return &SubagentManager{
		svc:        svc,
		parentReq:  parentReq,
		parentRun:  parentRun,
		parentRing: ring,
		parentCtrl: ctrl,
		children:   make(map[string]*managedSubagent),
	}
}

// ExecuteTool dispatches `spawn_subagent` and `wait_subagent` calls for the owning parent run.
func (m *SubagentManager) ExecuteTool(ctx context.Context, inv ToolInvocation) (ToolResult, error) {
	if !IsSubagentEnabled() {
		return ToolResult{IsError: true, Content: ErrSubagentDisabled.Error()}, nil
	}
	switch inv.ToolName {
	case SpawnSubagentToolName:
		return m.execSpawn(ctx, inv)
	case WaitSubagentToolName:
		return m.execWait(ctx, inv)
	default:
		return ToolResult{IsError: true, Content: fmt.Sprintf("unknown subagent tool %q", inv.ToolName)}, nil
	}
}

func (m *SubagentManager) execSpawn(ctx context.Context, inv ToolInvocation) (ToolResult, error) {
	if m == nil || m.svc == nil {
		return ToolResult{IsError: true, Content: "subagent manager unavailable"}, nil
	}
	// Hard depth <= 1 guard: a child run can never spawn grandchildren.
	if strings.TrimSpace(m.parentReq.Run.ParentRunID) != "" {
		return ToolResult{IsError: true, Content: ErrSubagentDepthExceeded.Error()}, nil
	}

	var args SpawnSubagentArgs
	if err := json.Unmarshal(inv.Arguments, &args); err != nil {
		return ToolResult{IsError: true, Content: fmt.Sprintf("invalid spawn_subagent arguments: %v", err)}, nil
	}
	taskPrompt := strings.TrimSpace(args.TaskPrompt)
	if taskPrompt == "" {
		return ToolResult{IsError: true, Content: "task_prompt is required"}, nil
	}
	role := strings.TrimSpace(args.Role)
	if role == "" {
		role = "subagent"
	}

	// Atomically reserve concurrency (<=4) and lifetime total (<=12) quotas.
	m.mu.Lock()
	if m.totalCount >= MaxTotalSubagentsPerRun {
		m.mu.Unlock()
		return ToolResult{
			IsError: true,
			Content: fmt.Sprintf("%s (limit=%d)", ErrSubagentTotalLimit.Error(), MaxTotalSubagentsPerRun),
		}, nil
	}
	if m.activeCount >= MaxConcurrentSubagentsPerRun {
		m.mu.Unlock()
		return ToolResult{
			IsError: true,
			Content: fmt.Sprintf("%s (limit=%d)", ErrSubagentConcurrencyLimit.Error(), MaxConcurrentSubagentsPerRun),
		}, nil
	}
	m.activeCount++
	m.totalCount++
	m.mu.Unlock()

	releaseQuota := func() {
		m.mu.Lock()
		if m.activeCount > 0 {
			m.activeCount--
		}
		m.mu.Unlock()
	}

	// Build subagent execution policy inheriting org/space/user/budget from parent.
	subModelAlias := resolveSubagentModelAlias(m.parentReq.ModelAlias, args.ModelTier)
	subMode := m.parentReq.Mode
	if args.ReadOnly {
		subMode = RunModePlan
	} else if subMode == "" {
		subMode = RunModeExecute
	}

	var subPolicy *AgentPolicy
	if m.parentReq.AgentPolicy != nil {
		cp := *m.parentReq.AgentPolicy
		if args.IsolatedContext {
			// Blind review: strip dynamic persona overrides and keep only tool guardrails.
			cp.PersonaMD = ""
		}
		cp.DeniedTools = appendUniqueStrings(cp.DeniedTools, SpawnSubagentToolName, WaitSubagentToolName)
		subPolicy = &cp
	} else {
		subPolicy = &AgentPolicy{
			DeniedTools: []string{SpawnSubagentToolName, WaitSubagentToolName},
		}
	}
	if slug := strings.TrimSpace(args.ProfileSlug); slug != "" {
		subPolicy.ProfileSlug = slug
	}

	convID := m.parentReq.Conversation.ID
	convTitle := m.parentReq.Conversation.Title
	if args.IsolatedContext {
		// Strip conversation reference so ContextProvider never injects parent chat history or dynamic memory.
		convID = ""
		convTitle = ""
	}

	subActor := m.parentReq.Actor
	subActor.ParentRunID = m.parentReq.Run.ID
	subActor.ModelAlias = subModelAlias
	subActor.AgentPolicy = subPolicy

	parentToolCallID := strings.TrimSpace(inv.ToolCallID)
	mirror := newSubagentEventMirror(
		m.parentRing,
		m.parentReq.Run.ID,
		parentToolCallID,
		role,
		time.Duration(SubagentTextMirrorThrottleMs)*time.Millisecond,
	)

	childActive, childRun, err := m.svc.startSubagentRun(ctx, StartRunInput{
		OrgID:               m.parentReq.OrgID,
		SpaceID:             m.parentReq.SpaceID,
		SpaceSlug:           m.parentReq.Conversation.SpaceSlug,
		SpaceModelPolicy:    m.parentReq.SpaceModelPolicy,
		ConversationID:      convID,
		ConversationTitle:   convTitle,
		Visibility:          m.parentReq.Conversation.Visibility,
		Prompt:              taskPrompt,
		Engine:              "gateway",
		ModelAlias:          subModelAlias,
		Mode:                subMode,
		ExecutionLocality:   LocalityServerProcess,
		BillingMode:         m.parentReq.Run.BillingMode,
		ParentRunID:         m.parentReq.Run.ID,
		ThreadRootMessageID: m.parentReq.Run.ThreadRootMessageID,
		AgentProfileID:      m.parentReq.AgentProfileID,
		AgentPolicy:         subPolicy,
		Locale:              m.parentReq.Locale,
		Temperature:         m.parentReq.Temperature,
		ReasoningEffort:     m.parentReq.ReasoningEffort,
		Actor:               subActor,
	}, args.IsolatedContext, mirror)
	if err != nil {
		releaseQuota()
		m.mu.Lock()
		if m.totalCount > 0 {
			m.totalCount--
		}
		m.mu.Unlock()
		return ToolResult{IsError: true, Content: fmt.Sprintf("spawn_subagent failed: %v", err)}, nil
	}

	managed := &managedSubagent{
		runID:  childRun.ID,
		role:   role,
		active: childActive,
		mirror: mirror,
	}
	m.mu.Lock()
	m.children[childRun.ID] = managed
	m.mu.Unlock()

	// Release active concurrency slot as soon as the subagent finishes (foreground or background).
	go func() {
		<-childActive.done
		mirror.Close()
		releaseQuota()
	}()

	if args.RunInBackground {
		payload := map[string]any{
			"subagent_run_id": childRun.ID,
			"parent_run_id":   m.parentReq.Run.ID,
			"role":            role,
			"status":          RunStatusRunning,
			"background":      true,
		}
		return ToolResult{
			Content: fmt.Sprintf("Spawned background subagent %s (%s). Call wait_subagent({\"subagent_run_id\": \"%s\"}) to retrieve its result.", childRun.ID, role, childRun.ID),
			Data:    FormatJSON(payload),
		}, nil
	}

	// Foreground wait with ForegroundPromoter hook for /steer interruption.
	promotedCh := make(chan struct{})
	var promoteOnce sync.Once
	if m.parentCtrl != nil {
		m.parentCtrl.RegisterForegroundPromoter(childRun.ID, parentToolCallID, role, func(_ string) bool {
			didPromote := false
			promoteOnce.Do(func() {
				close(promotedCh)
				didPromote = true
			})
			return didPromote
		})
		defer m.parentCtrl.UnregisterForegroundPromoter(childRun.ID)
	}

	select {
	case <-promotedCh:
		msg := fmt.Sprintf(
			"Subagent %s (%s) was promoted to continue running in the background because the user sent a new steering instruction. Handle the user's steering message first; call wait_subagent({\"subagent_run_id\": \"%s\"}) later when you need its result.",
			childRun.ID, role, childRun.ID,
		)
		return ToolResult{
			Content: msg,
			Data: FormatJSON(map[string]any{
				"subagent_run_id": childRun.ID,
				"parent_run_id":   m.parentReq.Run.ID,
				"role":            role,
				"promoted":        true,
				"background":      true,
			}),
		}, nil
	case <-childActive.done:
		return m.buildCompletedSubagentResult(ctx, managed), nil
	case <-ctx.Done():
		return ToolResult{IsError: true, Content: fmt.Sprintf("subagent %s wait cancelled: %v", childRun.ID, ctx.Err())}, nil
	}
}

func (m *SubagentManager) execWait(ctx context.Context, inv ToolInvocation) (ToolResult, error) {
	if m == nil || m.svc == nil {
		return ToolResult{IsError: true, Content: "subagent manager unavailable"}, nil
	}
	var args WaitSubagentArgs
	if err := json.Unmarshal(inv.Arguments, &args); err != nil {
		return ToolResult{IsError: true, Content: fmt.Sprintf("invalid wait_subagent arguments: %v", err)}, nil
	}
	subID := strings.TrimSpace(args.SubagentRunID)
	if subID == "" {
		return ToolResult{IsError: true, Content: "subagent_run_id is required"}, nil
	}

	timeoutSec := args.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = defaultWaitSubagentTimeoutSec
	}
	if timeoutSec > maxWaitSubagentTimeoutSec {
		timeoutSec = maxWaitSubagentTimeoutSec
	}

	m.mu.Lock()
	managed, ok := m.children[subID]
	m.mu.Unlock()
	if !ok {
		// Fall back to persisted run check only if parent_run_id matches this parent run.
		if run, err := m.svc.GetRun(ctx, subID); err == nil && run.ParentRunID == m.parentReq.Run.ID {
			finalRun, output, timedOut := m.svc.WaitRun(ctx, subID, time.Duration(timeoutSec)*time.Second)
			if timedOut {
				return ToolResult{
					IsError: true,
					Content: fmt.Sprintf("Subagent %s is still running after %ds timeout.", subID, timeoutSec),
					Data:    FormatJSON(map[string]any{"subagent_run_id": subID, "status": finalRun.Status, "timed_out": true}),
				}, nil
			}
			return formatSubagentTerminalResult(finalRun, output, ""), nil
		}
		return ToolResult{IsError: true, Content: fmt.Sprintf("%s: %s", ErrSubagentNotFound.Error(), subID)}, nil
	}

	waitTimer := time.NewTimer(time.Duration(timeoutSec) * time.Second)
	defer waitTimer.Stop()

	select {
	case <-managed.active.done:
		return m.buildCompletedSubagentResult(ctx, managed), nil
	case <-waitTimer.C:
		managed.active.mu.RLock()
		st := managed.active.status
		managed.active.mu.RUnlock()
		return ToolResult{
			IsError: true,
			Content: fmt.Sprintf("Subagent %s (%s) is still running after %ds timeout.", managed.runID, managed.role, timeoutSec),
			Data: FormatJSON(map[string]any{
				"subagent_run_id": managed.runID,
				"role":            managed.role,
				"status":          st,
				"timed_out":       true,
			}),
		}, nil
	case <-ctx.Done():
		return ToolResult{IsError: true, Content: fmt.Sprintf("wait_subagent cancelled: %v", ctx.Err())}, nil
	}
}

func (m *SubagentManager) buildCompletedSubagentResult(ctx context.Context, managed *managedSubagent) ToolResult {
	managed.active.mu.RLock()
	out := managed.active.output
	st := managed.active.status
	managed.active.mu.RUnlock()

	run := AgentRun{
		ID:          managed.runID,
		ParentRunID: m.parentReq.Run.ID,
		Status:      st,
	}
	if m.svc != nil && m.svc.store != nil {
		gCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		if dbRun, err := m.svc.store.GetRun(gCtx, managed.runID); err == nil {
			run = dbRun
			if dbOut := ExtractOutputMD(dbRun.RunnerMeta); dbOut != "" {
				out = dbOut
			}
		}
		cancel()
	}
	return formatSubagentTerminalResult(run, out, managed.role)
}

func formatSubagentTerminalResult(run AgentRun, output, role string) ToolResult {
	isErr := run.Status == RunStatusFailed || run.Status == RunStatusAborted
	content := strings.TrimSpace(output)
	if isErr && content == "" {
		if run.Error != "" {
			content = fmt.Sprintf("Subagent %s %s: %s", run.ID, run.Status, run.Error)
		} else {
			content = fmt.Sprintf("Subagent %s ended with status %s", run.ID, run.Status)
		}
	}
	if content == "" {
		content = fmt.Sprintf("Subagent %s completed with empty output.", run.ID)
	}
	return ToolResult{
		Content: content,
		IsError: isErr,
		Data: FormatJSON(map[string]any{
			"subagent_run_id": run.ID,
			"parent_run_id":   run.ParentRunID,
			"role":            role,
			"status":          run.Status,
			"output":          output,
			"error":           run.Error,
		}),
	}
}

// startSubagentRun persists an `agent_runs` row with ParentRunID, independently acquires a
// KindGatewayRun (2 MiB) memory lease, registers parent->child cascade tracking, and runs
// asynchronously without holding any DB connection across execution.
func (s *Service) startSubagentRun(
	ctx context.Context,
	in StartRunInput,
	isolatedContext bool,
	mirror *subagentEventMirror,
) (*activeHeadlessRun, AgentRun, error) {
	if s == nil || s.store == nil {
		return nil, AgentRun{}, fmt.Errorf("%w: agent run store unavailable", ErrRunnerUnavailable)
	}
	if s.runner == nil {
		return nil, AgentRun{}, fmt.Errorf("%w: no agent runner configured", ErrRunnerUnavailable)
	}
	parentRunID := strings.TrimSpace(in.ParentRunID)
	if parentRunID == "" {
		return nil, AgentRun{}, fmt.Errorf("%w: parent_run_id is required for subagent run", ErrInvalid)
	}

	// Independent 2 MiB KindGatewayRun admission per subagent.
	releaseLease, err := s.acquireSubagentAdmission(ctx, in.OrgID)
	if err != nil {
		return nil, AgentRun{}, fmt.Errorf("%w: %w", ErrAdmissionDenied, err)
	}

	metaMap := map[string]any{
		"headless":         true,
		"subagent":         true,
		"parent_run_id":    parentRunID,
		"isolated_context": isolatedContext,
	}
	run, err := s.store.CreateRun(ctx, CreateRunInput{
		OrgID:               strings.TrimSpace(in.OrgID),
		SpaceID:             strings.TrimSpace(in.SpaceID),
		ConversationID:      strings.TrimSpace(in.ConversationID),
		TriggeredByUserID:   strings.TrimSpace(in.Actor.UserID),
		OwnerNode:           s.ownerNode,
		ComputeNodeID:       strings.TrimSpace(in.ComputeNodeID),
		Engine:              defaultIfEmpty(strings.TrimSpace(in.Engine), "gateway"),
		ModelAlias:          defaultIfEmpty(strings.TrimSpace(in.ModelAlias), "default"),
		Mode:                defaultIfEmpty(strings.TrimSpace(in.Mode), RunModePlan),
		Status:              RunStatusQueued,
		ParentRunID:         parentRunID,
		ThreadRootMessageID: in.ThreadRootMessageID,
		ExecutionLocality:   LocalityServerProcess,
		BillingMode:         defaultIfEmpty(strings.TrimSpace(in.BillingMode), BillingModeBYOK),
		RunnerMeta:          FormatJSON(metaMap),
	})
	if err != nil {
		releaseLease()
		return nil, AgentRun{}, err
	}

	if mirror != nil {
		mirror.SetSubagentRunID(run.ID)
	}

	ring := NewRunEventRing(run.ID, RunEventRingConfig{})
	ctrl := NewActiveRunController(run.ID, strings.TrimSpace(in.Actor.UserID), ring, s.approvalCanceller)
	runCtx, cancel := context.WithCancel(context.Background())
	if strings.TrimSpace(in.SpaceModelPolicy) != "" {
		runCtx = WithSpaceModelPolicy(runCtx, in.SpaceModelPolicy)
	}
	runCtx = WithActiveRunController(runCtx, ctrl)
	runCtx = WithIsolatedContext(runCtx, isolatedContext)
	if mirror != nil {
		runCtx = withSubagentEventHook(runCtx, mirror.OnEvent)
	}

	active := &activeHeadlessRun{
		runID:        run.ID,
		parentRunID:  parentRunID,
		orgID:        strings.TrimSpace(in.OrgID),
		spaceID:      strings.TrimSpace(in.SpaceID),
		convID:       strings.TrimSpace(in.ConversationID),
		cancel:       cancel,
		done:         make(chan struct{}),
		releaseLease: releaseLease,
		ring:         ring,
		ctrl:         ctrl,
		status:       RunStatusQueued,
	}

	s.mu.Lock()
	s.activeRuns[run.ID] = active
	s.rings[run.ID] = ring
	if s.subagentsByParent == nil {
		s.subagentsByParent = make(map[string]map[string]*activeHeadlessRun)
	}
	if s.subagentsByParent[parentRunID] == nil {
		s.subagentsByParent[parentRunID] = make(map[string]*activeHeadlessRun)
	}
	s.subagentsByParent[parentRunID][run.ID] = active
	s.mu.Unlock()

	vis := defaultIfEmpty(strings.TrimSpace(in.Visibility), "private")
	req := RunRequest{
		OrgID:            strings.TrimSpace(in.OrgID),
		SpaceID:          strings.TrimSpace(in.SpaceID),
		SpaceModelPolicy: strings.TrimSpace(in.SpaceModelPolicy),
		Conversation: Conversation{
			ID:         strings.TrimSpace(in.ConversationID),
			OrgID:      strings.TrimSpace(in.OrgID),
			SpaceID:    strings.TrimSpace(in.SpaceID),
			SpaceSlug:  strings.TrimSpace(in.SpaceSlug),
			Title:      strings.TrimSpace(in.ConversationTitle),
			Visibility: vis,
		},
		Run: run,
		UserMessage: Message{
			ConversationID: strings.TrimSpace(in.ConversationID),
			SenderType:     SenderUser,
			ContentMD:      strings.TrimSpace(in.Prompt),
			SentAt:         time.Now().UTC(),
		},
		Actor:           in.Actor,
		Locale:          strings.TrimSpace(in.Locale),
		Mode:            defaultIfEmpty(strings.TrimSpace(in.Mode), RunModePlan),
		ModelAlias:      defaultIfEmpty(strings.TrimSpace(in.ModelAlias), "default"),
		AgentProfileID:  strings.TrimSpace(in.AgentProfileID),
		AgentPolicy:     in.AgentPolicy,
		Temperature:     in.Temperature,
		ReasoningEffort: strings.TrimSpace(in.ReasoningEffort),
	}

	go s.executeRun(runCtx, active, req)
	return active, run, nil
}

func (s *Service) acquireSubagentAdmission(_ context.Context, orgID string) (func(), error) {
	if s == nil || s.admission == nil {
		return func() {}, nil
	}
	return s.admission.TryAcquireGatewayRun(orgID)
}

func (s *Service) unregisterChildRunLocked(active *activeHeadlessRun) {
	if active == nil || active.parentRunID == "" || s.subagentsByParent == nil {
		return
	}
	if kids, ok := s.subagentsByParent[active.parentRunID]; ok {
		delete(kids, active.runID)
		if len(kids) == 0 {
			delete(s.subagentsByParent, active.parentRunID)
		}
	}
}

// cancelChildRuns atomically cancels every active foreground or background subagent owned by
// parentRunID and ensures their persisted rows are marked aborted.
func (s *Service) cancelChildRuns(ctx context.Context, parentRunID, reason string) {
	if s == nil || strings.TrimSpace(parentRunID) == "" {
		return
	}
	var kids []*activeHeadlessRun
	s.mu.Lock()
	if m := s.subagentsByParent[parentRunID]; len(m) > 0 {
		kids = make([]*activeHeadlessRun, 0, len(m))
		for _, k := range m {
			k.aborted.Store(true)
			kids = append(kids, k)
		}
	}
	s.mu.Unlock()

	for _, k := range kids {
		k.cancel()
	}
	if len(kids) == 0 {
		return
	}
	deadline := time.NewTimer(s.killSwitchWait)
	for _, k := range kids {
		select {
		case <-k.done:
		case <-deadline.C:
		case <-ctx.Done():
		}
		if s.store != nil {
			aCtx, aCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			_, _ = s.store.AbortRun(aCtx, k.runID, reason)
			aCancel()
		}
	}
	deadline.Stop()
}

// subagentEventMirror mirrors tool/status events immediately and throttles text/thinking
// deltas every 250ms into the parent RunEventRing as `subagent.event` frames.
type subagentEventMirror struct {
	parentRing       *RunEventRing
	parentRunID      string
	parentToolCallID string
	role             string
	interval         time.Duration

	mu            sync.Mutex
	subagentRunID string
	textBuf       strings.Builder
	thinkingBuf   strings.Builder
	timer         *time.Timer
	closed        bool
}

func newSubagentEventMirror(
	parentRing *RunEventRing,
	parentRunID, parentToolCallID, role string,
	interval time.Duration,
) *subagentEventMirror {
	if interval <= 0 {
		interval = time.Duration(SubagentTextMirrorThrottleMs) * time.Millisecond
	}
	return &subagentEventMirror{
		parentRing:       parentRing,
		parentRunID:      strings.Clone(strings.TrimSpace(parentRunID)),
		parentToolCallID: strings.Clone(strings.TrimSpace(parentToolCallID)),
		role:             strings.Clone(strings.TrimSpace(role)),
		interval:         interval,
	}
}

func (m *subagentEventMirror) SetSubagentRunID(id string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.subagentRunID = strings.Clone(strings.TrimSpace(id))
	m.mu.Unlock()
}

func (m *subagentEventMirror) OnEvent(ev RunEvent) {
	if m == nil || m.parentRing == nil {
		return
	}
	switch ev.Type {
	case RunEventTextDelta:
		if ev.Delta == "" {
			return
		}
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return
		}
		m.textBuf.WriteString(ev.Delta)
		m.scheduleFlushLocked()
		m.mu.Unlock()
	case RunEventThinkingDelta:
		if ev.Delta == "" {
			return
		}
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return
		}
		m.thinkingBuf.WriteString(ev.Delta)
		m.scheduleFlushLocked()
		m.mu.Unlock()
	case RunEventToolStart, RunEventToolUpdate, RunEventToolEnd, RunEventStatus:
		m.Flush()
		m.publishMirrored(string(ev.Type), ev.ToolCallID, ev.ToolName, ev.Delta, ev.Payload)
	}
}

func (m *subagentEventMirror) scheduleFlushLocked() {
	if m.timer != nil {
		return
	}
	m.timer = time.AfterFunc(m.interval, func() {
		m.Flush()
	})
}

func (m *subagentEventMirror) Flush() {
	if m == nil || m.parentRing == nil {
		return
	}
	m.mu.Lock()
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	text := m.textBuf.String()
	m.textBuf.Reset()
	thinking := m.thinkingBuf.String()
	m.thinkingBuf.Reset()
	m.mu.Unlock()

	if thinking != "" {
		m.publishMirrored(contracts.StreamEventThinkingDelta, "", "", thinking, nil)
	}
	if text != "" {
		m.publishMirrored(contracts.StreamEventTextDelta, "", "", text, nil)
	}
}

func (m *subagentEventMirror) Close() {
	if m == nil {
		return
	}
	m.Flush()
	m.mu.Lock()
	m.closed = true
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	m.mu.Unlock()
}

func (m *subagentEventMirror) publishMirrored(eventType, toolCallID, toolName, delta string, data json.RawMessage) {
	if m == nil || m.parentRing == nil {
		return
	}
	m.mu.Lock()
	subID := m.subagentRunID
	m.mu.Unlock()

	payload := map[string]any{
		"subagent_run_id":     subID,
		"parent_run_id":       m.parentRunID,
		"parent_tool_call_id": m.parentToolCallID,
		"role":                m.role,
		"event_type":          eventType,
	}
	if toolCallID != "" {
		payload["tool_call_id"] = toolCallID
	}
	if toolName != "" {
		payload["tool_name"] = toolName
	}
	if delta != "" {
		payload["delta"] = delta
	}
	if len(data) > 0 && json.Valid(data) {
		payload["data"] = json.RawMessage(data)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	m.parentRing.Publish(contracts.StreamEventSubagentEvent, "", raw)
}

func resolveSubagentModelAlias(parentAlias, tier string) string {
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case "fast":
		return "fast"
	case "reasoning":
		return "reasoning"
	default:
		if strings.TrimSpace(parentAlias) != "" {
			return strings.TrimSpace(parentAlias)
		}
		return "default"
	}
}

func appendUniqueStrings(base []string, extras ...string) []string {
	seen := make(map[string]struct{}, len(base)+len(extras))
	out := make([]string, 0, len(base)+len(extras))
	for _, s := range base {
		k := strings.ToLower(strings.TrimSpace(s))
		if k == "" {
			continue
		}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, s)
	}
	for _, s := range extras {
		k := strings.ToLower(strings.TrimSpace(s))
		if k == "" {
			continue
		}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, s)
	}
	return out
}

// Keep unused import check satisfied if extsdk is referenced in future helpers.
var _ = extsdk.EventAgentRunFinished
