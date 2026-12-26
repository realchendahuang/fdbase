package agent

import (
	"errors"
	"strings"
)

// ErrRunawayToolInput is returned when RunawayToolInputGuard detects a periodic repeating pattern
// in streamed tool call arguments (e.g. runaway JSON generation).
var ErrRunawayToolInput = errors.New("agent runaway tool input repetition detected")

const (
	runawayInputBufSize    = 16 * 1024 // 16 KiB fixed sliding buffer
	runawayInputMinWindow  = 16 * 1024 // start probing once buffer reaches 16 KiB
	runawayInputProbeEvery = 1024      // probe every 1,024 B
	runawayInputTailWindow = 4096      // verify trailing 4096 B (>= 16 full periods for maxPeriod=256)
	runawayInputMaxPeriod  = 256       // test periods p in [1, 256]
	runawayReadableMaxLen  = 80        // truncate readable repeating unit to <= 80 chars
)

// RunawayToolInputGuard is a pure-Go, zero-allocation periodic repetition detector for streamed
// tool_call_input_delta chunks.
type RunawayToolInputGuard struct {
	buf        [runawayInputBufSize]byte
	used       int
	sinceProbe int

	minWindow  int
	probeEvery int
	tailWindow int
	maxPeriod  int
	disabled   bool
}

func newRunawayToolInputGuardValue(disabled bool) RunawayToolInputGuard {
	return RunawayToolInputGuard{
		minWindow:  runawayInputMinWindow,
		probeEvery: runawayInputProbeEvery,
		tailWindow: runawayInputTailWindow,
		maxPeriod:  runawayInputMaxPeriod,
		disabled:   disabled,
	}
}

// NewRunawayToolInputGuard constructs a RunawayToolInputGuard with ADR-0017 defaults
// (16 KiB buffer, probe every 1 KiB, period p in [1, 256] over trailing 4096 B).
func NewRunawayToolInputGuard() *RunawayToolInputGuard {
	g := newRunawayToolInputGuardValue(false)
	return &g
}

// NewRunawayToolInputGuardWithThreshold constructs a guard with a custom minimum window.
// Passing minWindow <= 0 disables the guard.
func NewRunawayToolInputGuardWithThreshold(minWindow int) *RunawayToolInputGuard {
	g := NewRunawayToolInputGuard()
	if minWindow <= 0 {
		g.disabled = true
		return g
	}
	if minWindow > runawayInputBufSize {
		minWindow = runawayInputBufSize
	}
	if minWindow < g.tailWindow {
		g.tailWindow = minWindow
	}
	g.minWindow = minWindow
	return g
}

// Reset clears the fixed sliding buffer for the next tool call or step without reallocating.
func (g *RunawayToolInputGuard) Reset() {
	if g == nil {
		return
	}
	g.used = 0
	g.sinceProbe = 0
}

// Feed ingests a streamed tool input string delta with zero heap allocations.
// Returns (true, period) when a periodic repeating pattern p in [1, 256] covers the trailing 4096 B.
func (g *RunawayToolInputGuard) Feed(chunk string) (bool, int) {
	if g == nil || g.disabled || len(chunk) == 0 {
		return false, 0
	}
	for len(chunk) > 0 {
		n := len(chunk)
		if n > runawayInputBufSize {
			chunk = chunk[n-runawayInputBufSize:]
			n = runawayInputBufSize
		}
		if g.used+n > runawayInputBufSize {
			drop := (g.used + n) - runawayInputBufSize
			if drop >= g.used {
				g.used = 0
			} else {
				copy(g.buf[:g.used-drop], g.buf[drop:g.used])
				g.used -= drop
			}
		}
		copy(g.buf[g.used:g.used+n], chunk)
		g.used += n
		g.sinceProbe += n
		chunk = chunk[n:]

		if g.used >= g.minWindow && g.sinceProbe >= g.probeEvery {
			g.sinceProbe = 0
			if p := g.detectPeriod(); p > 0 {
				return true, p
			}
		}
	}
	return false, 0
}

// FeedBytes ingests a byte slice with zero heap allocations.
func (g *RunawayToolInputGuard) FeedBytes(chunk []byte) (bool, int) {
	if g == nil || g.disabled || len(chunk) == 0 {
		return false, 0
	}
	for len(chunk) > 0 {
		n := len(chunk)
		if n > runawayInputBufSize {
			chunk = chunk[n-runawayInputBufSize:]
			n = runawayInputBufSize
		}
		if g.used+n > runawayInputBufSize {
			drop := (g.used + n) - runawayInputBufSize
			if drop >= g.used {
				g.used = 0
			} else {
				copy(g.buf[:g.used-drop], g.buf[drop:g.used])
				g.used -= drop
			}
		}
		copy(g.buf[g.used:g.used+n], chunk)
		g.used += n
		g.sinceProbe += n
		chunk = chunk[n:]

		if g.used >= g.minWindow && g.sinceProbe >= g.probeEvery {
			g.sinceProbe = 0
			if p := g.detectPeriod(); p > 0 {
				return true, p
			}
		}
	}
	return false, 0
}

// detectPeriod checks whether trailing tailWindow bytes are strictly periodic with some p in [1, maxPeriod].
func (g *RunawayToolInputGuard) detectPeriod() int {
	if g.used < g.tailWindow {
		return 0
	}
	tail := g.buf[g.used-g.tailWindow : g.used]
	maxP := min(g.maxPeriod, len(tail)/2)
	for p := 1; p <= maxP; p++ {
		periodic := true
		for i := p; i < len(tail); i++ {
			if tail[i] != tail[i-p] {
				periodic = false
				break
			}
		}
		if periodic {
			return p
		}
	}
	return 0
}

// ExtractReadableUnit extracts a deduplicated human-readable repeating unit (<= 80 chars)
// for diagnostic reporting and compact-rewrite nudge injection. Called only when tripped.
func (g *RunawayToolInputGuard) ExtractReadableUnit(period int) string {
	if g == nil || period <= 0 || g.used < period {
		return ""
	}
	raw := string(g.buf[g.used-period : g.used])
	cleaned := strings.ReplaceAll(strings.ReplaceAll(raw, "\n", `\n`), "\r", `\r`)
	if len(cleaned) > runawayReadableMaxLen {
		cleaned = cleaned[:runawayReadableMaxLen]
	}
	return cleaned
}
