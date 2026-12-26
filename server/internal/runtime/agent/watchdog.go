package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	// ErrStreamInactivityTimeout indicates no semantic stream token arrived within L1 StreamTimeout.
	ErrStreamInactivityTimeout = errors.New("agent stream inactivity timeout")
	// ErrDeadKeepaliveSocket indicates SSE keepalive comments stopped arriving within L2 window.
	ErrDeadKeepaliveSocket = errors.New("agent dead keepalive socket")
	// ErrToolExecutionTimeout indicates a single tool execution exceeded its L3 timeout without heartbeat renewal.
	ErrToolExecutionTimeout = errors.New("agent tool execution timeout")
)

const (
	DefaultCloudStreamTimeout     = 180 * time.Second
	DefaultLocalFreeStreamTimeout = 60 * time.Minute
	DefaultChattyDeadSocketWindow = 45 * time.Second
	DefaultBuiltinToolTimeout     = 120 * time.Second
	DefaultMCPToolTimeout         = 10 * time.Minute
	DefaultQJSToolTimeout         = 15 * time.Second
	DefaultWatchdogTickInterval   = 1 * time.Second
)

// WatchdogConfig configures the 4-layer orthogonal InactivityWatchdog.
type WatchdogConfig struct {
	// StreamTimeout is L1 semantic inactivity timeout (180s cloud, 60m local_free). <=0 disables L1.
	StreamTimeout time.Duration
	// ChattyDeadSocketWindow is L2 dead-socket timeout armed only after first `: keepalive`. <=0 disables L2.
	ChattyDeadSocketWindow time.Duration
	// TickInterval controls the coarse ticker cadence (defaults to 1s; never creates per-token timers).
	TickInterval time.Duration
	// Now overrides time.Now for deterministic unit tests.
	Now func() time.Time
}

// DefaultWatchdogConfig returns the standard L1/L2 configuration for a given billing mode.
func DefaultWatchdogConfig(billingMode string) WatchdogConfig {
	l1 := DefaultCloudStreamTimeout
	if strings.EqualFold(strings.TrimSpace(billingMode), BillingModeLocalFree) {
		l1 = DefaultLocalFreeStreamTimeout
	}
	return WatchdogConfig{
		StreamTimeout:          l1,
		ChattyDeadSocketWindow: DefaultChattyDeadSocketWindow,
		TickInterval:           DefaultWatchdogTickInterval,
	}
}

// InactivityWatchdog enforces 4 orthogonal timeout layers using a single coarse ticker:
//   - L1 StreamTimeout: reset ONLY by real semantic frames via Touch(), never extended by keepalive.
//   - L2 ChattyDeadSocketWindow: armed on first NoteKeepalive(), reset by any wire frame.
//   - L3 ToolExecutionTimeout: enforced per-tool via StartToolWatchdog().
//   - L4 UserWaitPause: nested EnterUserWait()/ExitUserWait() freezes L1/L2 clocks during HITL/Clarify waits.
type InactivityWatchdog struct {
	streamTimeout time.Duration
	deadSocketWin time.Duration
	tickInterval  time.Duration
	nowFn         func() time.Time

	mu                sync.Mutex
	lastSemanticAt    time.Time
	lastAnyWireAt     time.Time
	keepaliveArmed    bool
	userWaitDepth     int
	userWaitEnteredAt time.Time
	abortCause        error
	activeStop        func()
}

// NewInactivityWatchdog constructs a 4-layer InactivityWatchdog.
func NewInactivityWatchdog(cfg WatchdogConfig) *InactivityWatchdog {
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	tick := cfg.TickInterval
	if tick <= 0 {
		tick = DefaultWatchdogTickInterval
	}
	now := nowFn()
	return &InactivityWatchdog{
		streamTimeout:  cfg.StreamTimeout,
		deadSocketWin:  cfg.ChattyDeadSocketWindow,
		tickInterval:   tick,
		nowFn:          nowFn,
		lastSemanticAt: now,
		lastAnyWireAt:  now,
	}
}

// Touch records a real semantic event (thinking/text/tool_call/tool_input/tool_result delta).
// Resets both L1 (semantic) and L2 (any-wire) timestamps. Zero heap allocations.
func (w *InactivityWatchdog) Touch() {
	if w == nil {
		return
	}
	now := w.nowFn()
	w.mu.Lock()
	w.lastSemanticAt = now
	w.lastAnyWireAt = now
	w.mu.Unlock()
}

// NoteKeepalive records an SSE `: keepalive` comment line.
// Arms L2 (ChattyDeadSocketWindow) and updates lastAnyWireAt, but NEVER extends L1 StreamTimeout.
func (w *InactivityWatchdog) NoteKeepalive() {
	if w == nil {
		return
	}
	now := w.nowFn()
	w.mu.Lock()
	w.keepaliveArmed = true
	w.lastAnyWireAt = now
	w.mu.Unlock()
}

// EnterUserWait increments the L4 nested user-wait depth and freezes L1/L2 clocks when entering depth 1.
func (w *InactivityWatchdog) EnterUserWait() {
	if w == nil {
		return
	}
	now := w.nowFn()
	w.mu.Lock()
	if w.userWaitDepth == 0 {
		w.userWaitEnteredAt = now
	}
	w.userWaitDepth++
	w.mu.Unlock()
}

// ExitUserWait decrements the L4 nested user-wait depth. When returning to depth 0, it shifts
// lastSemanticAt and lastAnyWireAt forward by the paused duration and clears keepaliveArmed.
func (w *InactivityWatchdog) ExitUserWait() {
	if w == nil {
		return
	}
	now := w.nowFn()
	w.mu.Lock()
	if w.userWaitDepth > 0 {
		w.userWaitDepth--
		if w.userWaitDepth == 0 {
			pausedDur := now.Sub(w.userWaitEnteredAt)
			if pausedDur > 0 {
				w.lastSemanticAt = w.lastSemanticAt.Add(pausedDur)
				w.lastAnyWireAt = w.lastAnyWireAt.Add(pausedDur)
			}
			w.keepaliveArmed = false
		}
	}
	w.mu.Unlock()
}

// ResetForStep resets L1/L2 timestamps and disarms L2 at the start of a new LLM step.
func (w *InactivityWatchdog) ResetForStep() {
	if w == nil {
		return
	}
	now := w.nowFn()
	w.mu.Lock()
	w.lastSemanticAt = now
	w.lastAnyWireAt = now
	w.keepaliveArmed = false
	w.abortCause = nil
	w.mu.Unlock()
}

// Cause returns the watchdog abort cause if L1 or L2 tripped, or nil otherwise.
func (w *InactivityWatchdog) Cause() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	err := w.abortCause
	w.mu.Unlock()
	return err
}

// Step evaluates L1 and L2 thresholds at timestamp now. Returns nil when healthy or paused in L4.
func (w *InactivityWatchdog) Step(now time.Time) error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.abortCause != nil {
		return w.abortCause
	}
	if w.userWaitDepth > 0 {
		return nil
	}
	if w.streamTimeout > 0 && now.Sub(w.lastSemanticAt) >= w.streamTimeout {
		w.abortCause = ErrStreamInactivityTimeout
		return w.abortCause
	}
	if w.deadSocketWin > 0 && w.keepaliveArmed && now.Sub(w.lastAnyWireAt) >= w.deadSocketWin {
		w.abortCause = ErrDeadKeepaliveSocket
		return w.abortCause
	}
	return nil
}

// Start derives a cancelable child context governed by this watchdog's coarse ticker.
// Callers MUST invoke the returned stop function when the step or run completes.
func (w *InactivityWatchdog) Start(parent context.Context) (context.Context, func()) {
	if w == nil {
		return parent, func() {}
	}
	ctx, cancel := context.WithCancelCause(parent)
	if w.streamTimeout <= 0 && w.deadSocketWin <= 0 {
		return ctx, func() { cancel(nil) }
	}
	done := make(chan struct{})
	var once sync.Once
	stop := func() {
		once.Do(func() {
			close(done)
			cancel(nil)
			w.mu.Lock()
			w.activeStop = nil
			w.mu.Unlock()
		})
	}
	w.mu.Lock()
	prevStop := w.activeStop
	w.activeStop = stop
	w.mu.Unlock()
	if prevStop != nil {
		prevStop()
	}
	go func() {
		ticker := time.NewTicker(w.tickInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := w.Step(w.nowFn()); err != nil {
					cancel(err)
					return
				}
			}
		}
	}()
	return ctx, stop
}

// Stop terminates any active watchdog ticker started via Start. Safe to call multiple times.
func (w *InactivityWatchdog) Stop() {
	if w == nil {
		return
	}
	w.mu.Lock()
	stop := w.activeStop
	w.activeStop = nil
	w.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// ToolTimeoutForKind returns the L3 execution timeout for a tool category.
func ToolTimeoutForKind(toolName string) time.Duration {
	lower := strings.ToLower(strings.TrimSpace(toolName))
	switch {
	case strings.HasPrefix(lower, "mcp__") || strings.HasPrefix(lower, "mcp.") || strings.Contains(lower, ":mcp:"):
		return DefaultMCPToolTimeout
	case strings.HasPrefix(lower, "qjs_") || strings.HasPrefix(lower, "quickjs_") || strings.Contains(lower, "js_eval"):
		return DefaultQJSToolTimeout
	default:
		return DefaultBuiltinToolTimeout
	}
}

// ToolWatchdog manages L3 per-tool execution timeout with heartbeat renewal.
type ToolWatchdog struct {
	timeout      time.Duration
	lastUpdateNs atomic.Int64
	cancel       context.CancelCauseFunc
	stopOnce     sync.Once
	done         chan struct{}
}

// StartToolWatchdog derives a child context for a single tool execution that aborts with
// ErrToolExecutionTimeout if no Renew() occurs within timeout. Aborts ONLY the tool context.
func StartToolWatchdog(parent context.Context, timeout, tickInterval time.Duration) (context.Context, *ToolWatchdog) {
	ctx, cancel := context.WithCancelCause(parent)
	tw := &ToolWatchdog{
		timeout: timeout,
		cancel:  cancel,
		done:    make(chan struct{}),
	}
	tw.lastUpdateNs.Store(time.Now().UnixNano())
	if timeout <= 0 {
		return ctx, tw
	}
	if tickInterval <= 0 {
		tickInterval = DefaultWatchdogTickInterval
		if timeout < tickInterval {
			tickInterval = max(10*time.Millisecond, timeout/4)
		}
	}
	go func() {
		ticker := time.NewTicker(tickInterval)
		defer ticker.Stop()
		for {
			select {
			case <-tw.done:
				return
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				last := time.Unix(0, tw.lastUpdateNs.Load())
				if now.Sub(last) >= tw.timeout {
					cancel(ErrToolExecutionTimeout)
					return
				}
			}
		}
	}()
	return ctx, tw
}

// Renew extends the L3 tool execution deadline (called on tool_update heartbeats).
func (tw *ToolWatchdog) Renew() {
	if tw == nil {
		return
	}
	tw.lastUpdateNs.Store(time.Now().UnixNano())
}

// Stop terminates the L3 tool watchdog goroutine and releases resources.
func (tw *ToolWatchdog) Stop() {
	if tw == nil {
		return
	}
	tw.stopOnce.Do(func() {
		close(tw.done)
		tw.cancel(nil)
	})
}
