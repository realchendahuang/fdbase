package agent

import (
	"bytes"
	"errors"
)

// ErrThinkingLoop is returned when ThinkingLoopGuard detects a degenerate repeating reasoning loop.
// Its error message intentionally contains zero digits (no 429/500) and zero network keywords
// (no timeout/connection/stream) so transport-level retry classifiers NEVER retry it.
var ErrThinkingLoop = errors.New("Model reasoning degenerated into a repetitive loop; stopping generation")

// ErrReasoningLoop aliases ErrThinkingLoop for callers checking either sentinel.
var ErrReasoningLoop = ErrThinkingLoop

const (
	thinkingLoopBufSize    = 32 * 1024 // 32 KiB fixed sliding window
	thinkingLoopMinWindow  = 4000      // start probing once >= 4000 bytes observed
	thinkingLoopProbeEvery = 512       // probe every 512 bytes
	thinkingLoopNeedleLen  = 200       // trailing 200 B needle
	thinkingLoopMinMatches = 4         // >= 4 non-overlapping matches
	thinkingLoopMinSpan    = 4000      // distance from first match to tail >= 4000 B
)

// ThinkingLoopGuard is a pure-Go, zero-allocation sliding-window detector for degenerate
// repeating reasoning/thinking streams.
type ThinkingLoopGuard struct {
	buf        [thinkingLoopBufSize]byte
	used       int
	sinceProbe int

	minWindow  int
	probeEvery int
	needleLen  int
	minMatches int
	minSpan    int
	disabled   bool
}

func newThinkingLoopGuardValue(disabled bool) ThinkingLoopGuard {
	return ThinkingLoopGuard{
		minWindow:  thinkingLoopMinWindow,
		probeEvery: thinkingLoopProbeEvery,
		needleLen:  thinkingLoopNeedleLen,
		minMatches: thinkingLoopMinMatches,
		minSpan:    thinkingLoopMinSpan,
		disabled:   disabled,
	}
}

// NewThinkingLoopGuard constructs a ThinkingLoopGuard with default thresholds
// (32 KiB window, 200 B needle, >= 4 non-overlapping matches spanning >= 4000 B).
func NewThinkingLoopGuard() *ThinkingLoopGuard {
	g := newThinkingLoopGuardValue(false)
	return &g
}

// NewThinkingLoopGuardWithThreshold constructs a ThinkingLoopGuard with a custom match threshold.
// Passing minMatches <= 0 disables the guard (zero-overhead bypass).
func NewThinkingLoopGuardWithThreshold(minMatches int) *ThinkingLoopGuard {
	g := NewThinkingLoopGuard()
	if minMatches <= 0 {
		g.disabled = true
	} else {
		g.minMatches = minMatches
	}
	return g
}

// Reset clears the sliding window for the next turn without reallocating.
func (g *ThinkingLoopGuard) Reset() {
	if g == nil {
		return
	}
	g.used = 0
	g.sinceProbe = 0
}

// Feed ingests a thinking/reasoning string delta with zero heap allocations.
// Returns ErrThinkingLoop if a degenerate reasoning loop is detected.
func (g *ThinkingLoopGuard) Feed(chunk string) error {
	if g == nil || g.disabled || len(chunk) == 0 {
		return nil
	}
	// Process chunk in slices that fit into the fixed 32 KiB buffer without allocating.
	for len(chunk) > 0 {
		n := len(chunk)
		if n > thinkingLoopBufSize {
			// Skip ahead to the trailing 32 KiB when a single chunk exceeds window capacity.
			chunk = chunk[n-thinkingLoopBufSize:]
			n = thinkingLoopBufSize
		}
		if g.used+n > thinkingLoopBufSize {
			drop := (g.used + n) - thinkingLoopBufSize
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
			if g.detectLoop() {
				return ErrThinkingLoop
			}
		}
	}
	return nil
}

// FeedBytes ingests a byte slice with zero heap allocations.
func (g *ThinkingLoopGuard) FeedBytes(chunk []byte) error {
	if g == nil || g.disabled || len(chunk) == 0 {
		return nil
	}
	for len(chunk) > 0 {
		n := len(chunk)
		if n > thinkingLoopBufSize {
			chunk = chunk[n-thinkingLoopBufSize:]
			n = thinkingLoopBufSize
		}
		if g.used+n > thinkingLoopBufSize {
			drop := (g.used + n) - thinkingLoopBufSize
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
			if g.detectLoop() {
				return ErrThinkingLoop
			}
		}
	}
	return nil
}

func (g *ThinkingLoopGuard) detectLoop() bool {
	if g.used < g.needleLen || g.used < g.minSpan {
		return false
	}
	needle := g.buf[g.used-g.needleLen : g.used]
	window := g.buf[:g.used]

	matches := 0
	firstPos := -1
	offset := 0
	for offset+g.needleLen <= len(window) {
		idx := bytes.Index(window[offset:], needle)
		if idx < 0 {
			break
		}
		pos := offset + idx
		if firstPos < 0 {
			firstPos = pos
		}
		matches++
		if matches >= g.minMatches && (g.used-firstPos) >= g.minSpan {
			return true
		}
		offset = pos + g.needleLen
	}
	return false
}
