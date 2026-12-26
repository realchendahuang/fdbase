package agent

import (
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fdbase/fdbase/server/internal/ext/contracts"
)

const (
	// DefaultRingMaxFrames is the maximum number of SSE frames retained per run in memory.
	DefaultRingMaxFrames = 256
	// DefaultRingMaxBytes is the maximum aggregate encoded SSE byte budget per run in memory (256 KiB).
	DefaultRingMaxBytes = 256 * 1024
	// DefaultMaxFramePayloadBytes caps a single SSE frame's payload before deterministic truncation (32 KiB).
	DefaultMaxFramePayloadBytes = 32 * 1024
	// DefaultSubscriberChanCap bounds each live SSE subscriber's unread buffer so slow clients never block publishers.
	DefaultSubscriberChanCap = 64
	// DefaultRingRetainAfterClose keeps a closed ring briefly in memory so late reconnects see the terminal frame.
	DefaultRingRetainAfterClose = 30 * time.Second
)

// RunEventRingConfig tunes the bounded per-run SSE ring buffer.
type RunEventRingConfig struct {
	MaxFrames            int
	MaxBytes             int
	MaxFramePayloadBytes int
	SubscriberChanCap    int
}

type ringFrame struct {
	seq  int64
	wire []byte
}

type ringSubscriber struct {
	ch     chan []byte
	lagged bool
}

// RunEventRing is a strictly bounded per-run ring buffer that pre-encodes each SSE frame once
// and fans out the immutable `[]byte` slice zero-copy across all concurrent subscribers.
type RunEventRing struct {
	runID                string
	maxFrames            int
	maxBytes             int
	maxFramePayloadBytes int
	subChanCap           int

	mu         sync.Mutex
	frames     []ringFrame
	totalBytes int
	latestSeq  int64
	closed     bool
	nextSubID  uint64
	subs       map[uint64]*ringSubscriber
}

// NewRunEventRing creates a bounded RunEventRing for runID.
func NewRunEventRing(runID string, cfg RunEventRingConfig) *RunEventRing {
	maxFrames := cfg.MaxFrames
	if maxFrames <= 0 {
		maxFrames = DefaultRingMaxFrames
	}
	maxBytes := cfg.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultRingMaxBytes
	}
	maxPayload := cfg.MaxFramePayloadBytes
	if maxPayload <= 0 {
		maxPayload = DefaultMaxFramePayloadBytes
	}
	subCap := cfg.SubscriberChanCap
	if subCap <= 0 {
		subCap = DefaultSubscriberChanCap
	}
	return &RunEventRing{
		runID:                strings.Clone(strings.TrimSpace(runID)),
		maxFrames:            maxFrames,
		maxBytes:             maxBytes,
		maxFramePayloadBytes: maxPayload,
		subChanCap:           subCap,
		frames:               make([]ringFrame, 0, min(maxFrames, 32)),
		subs:                 make(map[uint64]*ringSubscriber),
	}
}

// RunID returns the owning run identifier.
func (r *RunEventRing) RunID() string {
	if r == nil {
		return ""
	}
	return r.runID
}

// Stats returns the current buffered frame count, byte usage, latest sequence, and closed state.
func (r *RunEventRing) Stats() (frameCount, totalBytes int, latestSeq int64, closed bool) {
	if r == nil {
		return 0, 0, 0, true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.frames), r.totalBytes, r.latestSeq, r.closed
}

// Publish encodes an SSE frame once, appends it to the bounded ring, and fans out the
// immutable `[]byte` slice zero-copy to all active subscribers. Returns the assigned sequence.
func (r *RunEventRing) Publish(eventType, reason string, payload json.RawMessage) int64 {
	return r.publishWithOptions(eventType, reason, payload, false)
}

// PublishHidden publishes an SSE frame marked `"hidden": true` (for silent self-healing
// deferred tool activations that the UI collapses without flashing error chrome).
func (r *RunEventRing) PublishHidden(eventType, reason string, payload json.RawMessage) int64 {
	return r.publishWithOptions(eventType, reason, payload, true)
}

func (r *RunEventRing) publishWithOptions(eventType, reason string, payload json.RawMessage, hidden bool) int64 {
	if r == nil {
		return 0
	}
	evType := strings.Clone(strings.TrimSpace(eventType))
	if evType == "" {
		evType = contracts.StreamEventStatus
	}
	cleanReason := strings.Clone(strings.TrimSpace(reason))

	boundedPayload, truncated := truncateSSEPayload(payload, r.maxFramePayloadBytes)

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return 0
	}
	r.latestSeq++
	seq := r.latestSeq
	wire := encodeSSEFrame(seq, r.runID, evType, cleanReason, time.Now().UTC(), boundedPayload, truncated, hidden)
	r.appendFrameLocked(ringFrame{seq: seq, wire: wire})
	r.fanoutLocked(wire)
	r.mu.Unlock()
	return seq
}

// PublishRunEvent bridges a Runner's RunEvent into the canonical L2 SSE event envelope.
func (r *RunEventRing) PublishRunEvent(ev RunEvent) int64 {
	if r == nil {
		return 0
	}
	switch ev.Type {
	case RunEventThinkingDelta:
		if ev.Delta == "" {
			return 0
		}
		return r.publishWithOptions(contracts.StreamEventThinkingDelta, "", encodeDeltaPayload(ev.Delta), ev.Hidden)
	case RunEventTextDelta:
		if ev.Delta == "" {
			return 0
		}
		return r.publishWithOptions(contracts.StreamEventTextDelta, "", encodeDeltaPayload(ev.Delta), ev.Hidden)
	case RunEventToolStart:
		return r.publishWithOptions(contracts.StreamEventToolStart, "", encodeToolEventPayload(ev), ev.Hidden)
	case RunEventToolUpdate:
		return r.publishWithOptions(contracts.StreamEventToolUpdate, "", encodeToolEventPayload(ev), ev.Hidden)
	case RunEventToolEnd:
		return r.publishWithOptions(contracts.StreamEventToolEnd, "", encodeToolEventPayload(ev), ev.Hidden)
	case RunEventStatus:
		if strings.EqualFold(strings.TrimSpace(ev.Delta), contracts.EventContextCompacted) {
			return r.publishWithOptions(contracts.StreamEventContextCompacted, "", ev.Payload, ev.Hidden)
		}
		return r.publishWithOptions(contracts.StreamEventStatus, "", encodeStatusEventPayload(ev), ev.Hidden)
	case RunEventGuardTripped, RunEventSteerFolded:
		return r.publishWithOptions(string(ev.Type), "", ev.Payload, ev.Hidden)
	default:
		if string(ev.Type) == contracts.EventContextCompacted {
			return r.publishWithOptions(contracts.StreamEventContextCompacted, "", ev.Payload, ev.Hidden)
		}
		return r.publishWithOptions(contracts.StreamEventStatus, "", encodeStatusEventPayload(ev), ev.Hidden)
	}
}

// Close emits the final `run.terminal` frame with an explicit reason (`completed | aborted | error | reset`),
// marks the ring closed, and closes all active subscriber channels. Idempotent.
func (r *RunEventRing) Close(reason string, detail map[string]any) int64 {
	if r == nil {
		return 0
	}
	cleanReason := strings.Clone(strings.TrimSpace(reason))
	if cleanReason == "" {
		cleanReason = contracts.TerminalReasonCompleted
	}
	var payload json.RawMessage
	if len(detail) > 0 {
		payload, _ = json.Marshal(detail)
	}

	r.mu.Lock()
	if r.closed {
		seq := r.latestSeq
		r.mu.Unlock()
		return seq
	}
	r.latestSeq++
	seq := r.latestSeq
	wire := encodeSSEFrame(seq, r.runID, contracts.StreamEventRunTerminal, cleanReason, time.Now().UTC(), payload, false, false)
	r.appendFrameLocked(ringFrame{seq: seq, wire: wire})
	r.fanoutLocked(wire)
	r.closed = true
	for id, sub := range r.subs {
		close(sub.ch)
		delete(r.subs, id)
	}
	r.mu.Unlock()
	return seq
}

// Subscribe attaches a live SSE subscriber and computes deterministic `Last-Event-ID` catch-up frames.
// If frames after `lastEventID` were already evicted from the bounded ring, a `buffer.gap` degradation
// frame is prepended ahead of the available catch-up frames.
func (r *RunEventRing) Subscribe(lastEventID int64) (catchup [][]byte, ch <-chan []byte, closed bool, unsub func()) {
	if r == nil {
		return nil, nil, true, func() {}
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	if lastEventID > 0 {
		if len(r.frames) > 0 && lastEventID < r.frames[0].seq-1 {
			gapPayload, _ := json.Marshal(map[string]any{
				"requested_after_seq":  lastEventID,
				"oldest_available_seq": r.frames[0].seq,
				"latest_seq":           r.latestSeq,
				"dropped_frames":       r.frames[0].seq - 1 - lastEventID,
			})
			catchup = append(catchup, encodeSSEFrame(0, r.runID, contracts.StreamEventBufferGap, "", time.Now().UTC(), gapPayload, false, false))
		} else if len(r.frames) == 0 && lastEventID < r.latestSeq {
			gapPayload, _ := json.Marshal(map[string]any{
				"requested_after_seq": lastEventID,
				"latest_seq":          r.latestSeq,
				"dropped_frames":      r.latestSeq - lastEventID,
			})
			catchup = append(catchup, encodeSSEFrame(0, r.runID, contracts.StreamEventBufferGap, "", time.Now().UTC(), gapPayload, false, false))
		}
	}

	for _, f := range r.frames {
		if f.seq > lastEventID {
			catchup = append(catchup, f.wire)
		}
	}

	if r.closed {
		return catchup, nil, true, func() {}
	}

	r.nextSubID++
	subID := r.nextSubID
	sub := &ringSubscriber{ch: make(chan []byte, r.subChanCap)}
	r.subs[subID] = sub

	var once sync.Once
	unsub = func() {
		once.Do(func() {
			r.mu.Lock()
			if s, ok := r.subs[subID]; ok {
				delete(r.subs, subID)
				close(s.ch)
			}
			r.mu.Unlock()
		})
	}
	return catchup, sub.ch, false, unsub
}

func (r *RunEventRing) appendFrameLocked(f ringFrame) {
	frameSize := len(f.wire)
	for len(r.frames) > 0 && (len(r.frames) >= r.maxFrames || r.totalBytes+frameSize > r.maxBytes) {
		r.totalBytes -= len(r.frames[0].wire)
		r.frames[0].wire = nil // allow GC of evicted frame
		r.frames = r.frames[1:]
	}
	// Compact backing array periodically so slice head never retains evicted references.
	if cap(r.frames) > r.maxFrames*2 && len(r.frames) <= r.maxFrames {
		compacted := make([]ringFrame, len(r.frames), r.maxFrames)
		copy(compacted, r.frames)
		r.frames = compacted
	}
	r.frames = append(r.frames, f)
	r.totalBytes += frameSize
}

func (r *RunEventRing) fanoutLocked(wire []byte) {
	for _, sub := range r.subs {
		if sub.lagged {
			// Try emitting a buffer.gap marker once space opens; otherwise keep skipping without blocking.
			gapPayload, _ := json.Marshal(map[string]any{
				"latest_seq": r.latestSeq,
				"reason":     "slow_subscriber",
			})
			gapWire := encodeSSEFrame(0, r.runID, contracts.StreamEventBufferGap, "", time.Now().UTC(), gapPayload, false, false)
			select {
			case sub.ch <- gapWire:
				sub.lagged = false
			default:
				continue
			}
		}
		select {
		case sub.ch <- wire:
		default:
			sub.lagged = true
		}
	}
}

// BuildTerminalSnapshotFrames synthesizes SSE frames from a persisted terminal AgentRun row
// when its in-memory RunEventRing is no longer present (e.g., after restart or GC retention expiry).
func BuildTerminalSnapshotFrames(run AgentRun) [][]byte {
	now := time.Now().UTC()
	if run.FinishedAt != nil && !run.FinishedAt.IsZero() {
		now = run.FinishedAt.UTC()
	}
	var frames [][]byte
	var seq int64

	if output := ExtractOutputMD(run.RunnerMeta); output != "" {
		seq++
		payload, _ := json.Marshal(map[string]any{
			"delta":    output,
			"snapshot": true,
		})
		bounded, truncated := truncateSSEPayload(payload, DefaultMaxFramePayloadBytes)
		frames = append(frames, encodeSSEFrame(seq, run.ID, contracts.StreamEventTextDelta, "", now, bounded, truncated, false))
	}

	seq++
	reason := TerminalReasonForStatus(run.Status)
	detail := map[string]any{
		"status":   run.Status,
		"snapshot": true,
	}
	if strings.TrimSpace(run.Error) != "" {
		detail["error"] = strings.TrimSpace(run.Error)
	}
	termPayload, _ := json.Marshal(detail)
	frames = append(frames, encodeSSEFrame(seq, run.ID, contracts.StreamEventRunTerminal, reason, now, termPayload, false, false))
	return frames
}

// TerminalReasonForStatus maps a persisted AgentRun status to a canonical `run.terminal` reason.
func TerminalReasonForStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case RunStatusCompleted:
		return contracts.TerminalReasonCompleted
	case RunStatusAborted:
		return contracts.TerminalReasonAborted
	case RunStatusFailed:
		return contracts.TerminalReasonError
	default:
		return contracts.TerminalReasonReset
	}
}

func truncateSSEPayload(payload json.RawMessage, maxBytes int) (json.RawMessage, bool) {
	if len(payload) == 0 || maxBytes <= 0 || len(payload) <= maxBytes {
		return payload, false
	}
	previewLen := maxBytes - 128
	if previewLen < 64 {
		previewLen = 64
	}
	if previewLen > len(payload) {
		previewLen = len(payload)
	}
	preview := strings.ToValidUTF8(string(payload[:previewLen]), "")
	wrapped, _ := json.Marshal(map[string]any{
		"truncated":      true,
		"original_bytes": len(payload),
		"preview":        preview,
	})
	return wrapped, true
}

// encodeSSEFrame builds the complete wire SSE frame in a single allocation with zero reflection.
func encodeSSEFrame(seq int64, runID, eventType, reason string, ts time.Time, payload json.RawMessage, truncated, hidden bool) []byte {
	est := 144 + len(runID) + len(eventType)*2 + len(reason) + len(payload)
	buf := make([]byte, 0, est)
	if seq > 0 {
		buf = append(buf, "id: "...)
		buf = strconv.AppendInt(buf, seq, 10)
		buf = append(buf, '\n')
	}
	buf = append(buf, "event: "...)
	buf = append(buf, eventType...)
	buf = append(buf, "\ndata: {\"seq\":"...)
	buf = strconv.AppendInt(buf, seq, 10)
	buf = append(buf, ",\"run_id\":"...)
	buf = appendJSONString(buf, runID)
	buf = append(buf, ",\"type\":"...)
	buf = appendJSONString(buf, eventType)
	if reason != "" {
		buf = append(buf, ",\"reason\":"...)
		buf = appendJSONString(buf, reason)
	}
	buf = append(buf, ",\"timestamp\":\""...)
	buf = ts.UTC().AppendFormat(buf, time.RFC3339Nano)
	buf = append(buf, '"')
	if truncated {
		buf = append(buf, ",\"truncated\":true"...)
	}
	if hidden {
		buf = append(buf, ",\"hidden\":true"...)
	}
	if len(payload) > 0 {
		buf = append(buf, ",\"payload\":"...)
		buf = append(buf, payload...)
	}
	buf = append(buf, "}\n\n"...)
	return buf
}

func encodeDeltaPayload(delta string) json.RawMessage {
	buf := make([]byte, 0, len(delta)+16)
	buf = append(buf, "{\"delta\":"...)
	buf = appendJSONString(buf, delta)
	buf = append(buf, '}')
	return buf
}

func encodeToolEventPayload(ev RunEvent) json.RawMessage {
	m := map[string]any{}
	if ev.ToolCallID != "" {
		m["tool_call_id"] = strings.Clone(ev.ToolCallID)
	}
	if ev.ToolName != "" {
		m["tool_name"] = strings.Clone(ev.ToolName)
	}
	if ev.Delta != "" {
		m["delta"] = ev.Delta
	}
	if len(ev.Payload) > 0 && json.Valid(ev.Payload) {
		m["data"] = json.RawMessage(ev.Payload)
	}
	raw, _ := json.Marshal(m)
	return raw
}

func encodeStatusEventPayload(ev RunEvent) json.RawMessage {
	if len(ev.Payload) > 0 && json.Valid(ev.Payload) && ev.Delta == "" {
		return ev.Payload
	}
	m := map[string]any{}
	if ev.Delta != "" {
		m["message"] = strings.Clone(ev.Delta)
	}
	if len(ev.Payload) > 0 && json.Valid(ev.Payload) {
		m["data"] = json.RawMessage(ev.Payload)
	}
	raw, _ := json.Marshal(m)
	return raw
}

func appendJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' && c != '<' && c != '>' && c != '&' {
			dst = append(dst, c)
			continue
		}
		switch c {
		case '"':
			dst = append(dst, '\\', '"')
		case '\\':
			dst = append(dst, '\\', '\\')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		default:
			const hex = "0123456789abcdef"
			dst = append(dst, '\\', 'u', '0', '0', hex[c>>4], hex[c&0x0f])
		}
	}
	dst = append(dst, '"')
	return dst
}
