package agent

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// ErrRepeatedToolCallAbort is returned when RepeatedToolCallGuard reaches Level 2 hard abort.
var ErrRepeatedToolCallAbort = errors.New("agent repeated tool call loop aborted")

// RepeatGuardAction represents the graduated intervention level for repeated identical tool calls.
type RepeatGuardAction int

const (
	RepeatActionNone RepeatGuardAction = iota
	RepeatActionNudge
	RepeatActionAbort
)

const (
	repeatRingCapacity       = 16
	defaultRepeatWindowSize  = 12
	defaultNudgeConsecutive  = 3
	defaultNudgeWindowCount  = 4
	defaultAbortConsecutive  = 5
	defaultAbortWindowCount  = 6
	defaultRepeatNudgePrompt = "[SYSTEM GUARD] You have invoked the same tool with identical arguments and received the same result multiple times. Stop repeating this call: change your arguments, inspect a different source, or summarize your findings and ask the user if you are blocked."
)

// RepeatedToolCallGuard detects when an agent loops on the same tool call + outcome using a
// 16-slot fixed ring buffer of SHA-256 fingerprints with volatile field stripping.
type RepeatedToolCallGuard struct {
	ring  [repeatRingCapacity][32]byte
	head  int
	count int

	windowSize       int
	nudgeConsecutive int
	nudgeWindowCount int
	abortConsecutive int
	abortWindowCount int
	disabled         bool
}

func newRepeatedToolCallGuardValue(disabled bool) RepeatedToolCallGuard {
	return RepeatedToolCallGuard{
		windowSize:       defaultRepeatWindowSize,
		nudgeConsecutive: defaultNudgeConsecutive,
		nudgeWindowCount: defaultNudgeWindowCount,
		abortConsecutive: defaultAbortConsecutive,
		abortWindowCount: defaultAbortWindowCount,
		disabled:         disabled,
	}
}

// NewRepeatedToolCallGuard constructs a RepeatedToolCallGuard with ADR-0017 defaults:
// Level 1 Nudge at 3 consecutive (or 4 in 12-step window), Level 2 Abort at 5 consecutive (or 6 in 12-step window).
func NewRepeatedToolCallGuard() *RepeatedToolCallGuard {
	g := newRepeatedToolCallGuardValue(false)
	return &g
}

// NewRepeatedToolCallGuardWithThresholds constructs a guard with custom thresholds.
// Passing abortConsecutive <= 0 disables the guard.
func NewRepeatedToolCallGuardWithThresholds(nudgeConsec, abortConsec int) *RepeatedToolCallGuard {
	g := NewRepeatedToolCallGuard()
	if abortConsec <= 0 {
		g.disabled = true
		return g
	}
	if nudgeConsec > 0 {
		g.nudgeConsecutive = nudgeConsec
		g.nudgeWindowCount = nudgeConsec + 1
	}
	g.abortConsecutive = abortConsec
	g.abortWindowCount = abortConsec + 1
	return g
}

// Reset clears the 16-slot ring buffer.
func (g *RepeatedToolCallGuard) Reset() {
	if g == nil {
		return
	}
	g.head = 0
	g.count = 0
}

// Record hashes (toolName, canonicalArgs, statusFlag, strippedOutput), stores it in the 16-slot ring,
// and returns the intervention level (None, Nudge, or Abort) along with the nudge message when applicable.
func (g *RepeatedToolCallGuard) Record(toolName, rawArgs string, isErr bool, rawOutput string) (RepeatGuardAction, string) {
	if g == nil || g.disabled {
		return RepeatActionNone, ""
	}
	fp := FingerprintToolCall(toolName, rawArgs, isErr, rawOutput)

	g.ring[g.head] = fp
	g.head = (g.head + 1) % repeatRingCapacity
	if g.count < repeatRingCapacity {
		g.count++
	}

	consec := 0
	windowHits := 0
	limit := min(g.count, g.windowSize)
	for i := 0; i < limit; i++ {
		idx := (g.head - 1 - i + repeatRingCapacity) % repeatRingCapacity
		if g.ring[idx] == fp {
			windowHits++
			if i == consec {
				consec++
			}
		}
	}

	if (g.abortConsecutive > 0 && consec >= g.abortConsecutive) ||
		(g.abortWindowCount > 0 && windowHits >= g.abortWindowCount) {
		return RepeatActionAbort, ""
	}
	if (g.nudgeConsecutive > 0 && consec >= g.nudgeConsecutive) ||
		(g.nudgeWindowCount > 0 && windowHits >= g.nudgeWindowCount) {
		return RepeatActionNudge, defaultRepeatNudgePrompt
	}
	return RepeatActionNone, ""
}

// FingerprintToolCall computes SHA256(toolName + "\x00" + canonicalArgs + "\x00" + status + "\x00" + strippedOutput).
func FingerprintToolCall(toolName, rawArgs string, isErr bool, rawOutput string) [32]byte {
	canonArgs := CanonicalizeToolJSON(rawArgs)
	strippedOut := CanonicalizeToolJSON(rawOutput)
	statusFlag := "ok"
	if isErr {
		statusFlag = "err"
	}

	h := sha256.New()
	_, _ = h.Write([]byte(strings.TrimSpace(toolName)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(canonArgs))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(statusFlag))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strippedOut))

	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

// CanonicalizeToolJSON parses JSON (when valid), recursively strips volatile timestamp/duration/ID
// keys, and re-marshals with deterministic sorted keys. Non-JSON strings are trimmed and returned as-is.
func CanonicalizeToolJSON(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return trimmed
	}
	cleaned := stripVolatileValue(parsed)
	b, err := json.Marshal(cleaned)
	if err != nil {
		return trimmed
	}
	return string(b)
}

func stripVolatileValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, child := range val {
			if isVolatileKey(k, child) {
				continue
			}
			out[k] = stripVolatileValue(child)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = stripVolatileValue(item)
		}
		return out
	default:
		return v
	}
}

func isVolatileKey(key string, val any) bool {
	lk := strings.ToLower(strings.TrimSpace(key))
	switch lk {
	case "timestamp", "ts", "ts_ms", "duration", "duration_ms", "elapsed_ms", "took_ms",
		"request_id", "trace_id", "run_id", "tool_call_id":
		return true
	}
	if strings.HasSuffix(key, "_at") || strings.HasSuffix(key, "_ms") ||
		strings.HasSuffix(key, "At") || strings.HasSuffix(key, "Ms") {
		switch tv := val.(type) {
		case float64, int, int64:
			return true
		case string:
			if _, err := time.Parse(time.RFC3339, tv); err == nil {
				return true
			}
			if _, err := time.Parse(time.RFC3339Nano, tv); err == nil {
				return true
			}
		}
	}
	return false
}
