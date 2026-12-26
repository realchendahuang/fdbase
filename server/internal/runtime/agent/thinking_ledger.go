package agent

import (
	"crypto/sha256"
	"encoding/binary"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/fdbase/fdbase/server/internal/core/gateway"
)

const (
	// ThinkingLedgerCapacity is the fixed ring capacity of ThinkingBindingLedger (20,000 slots, < 1.8 MiB RAM).
	ThinkingLedgerCapacity = 20000

	bindingFlagValid       uint32 = 1 << 30
	bindingFlagBlacklisted uint32 = 1 << 31
	bindingEpochMask       uint32 = bindingFlagValid - 1
)

var (
	reRejectedThinkingCoord = regexp.MustCompile(`messages\.(\d+)\.content\.(\d+)`)
)

// ThinkingBlock represents a provider thinking/reasoning block (e.g. Anthropic `thinking` with
// encrypted `signature`, or `redacted_thinking` with `data`).
type ThinkingBlock struct {
	Type      string `json:"type"` // "thinking" | "redacted_thinking"
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`
	Data      string `json:"data,omitempty"`
}

// ThinkingBindingContext identifies the exact prompt/model/compaction epoch under which an
// encrypted thinking signature is valid.
type ThinkingBindingContext struct {
	SysPromptHash8  [8]byte
	ModelHash4      uint32
	CompactionEpoch uint32
	ProviderSlug    string
	Model           string
}

// NewThinkingBindingContext builds a ThinkingBindingContext from StaticSystemPrompt, provider/model,
// and the conversation's compaction epoch.
func NewThinkingBindingContext(staticSystemPrompt, providerSlug, model string, compactionEpoch uint32) ThinkingBindingContext {
	return ThinkingBindingContext{
		SysPromptHash8:  ComputeSysPromptHash8(staticSystemPrompt),
		ModelHash4:      ComputeModelHash4(providerSlug, model),
		CompactionEpoch: compactionEpoch & bindingEpochMask,
		ProviderSlug:    strings.TrimSpace(providerSlug),
		Model:           strings.TrimSpace(model),
	}
}

// ComputeSysPromptHash8 computes the first 8 bytes of SHA-256(staticSystemPrompt).
func ComputeSysPromptHash8(staticSystemPrompt string) [8]byte {
	sum := sha256.Sum256([]byte(staticSystemPrompt))
	var out [8]byte
	copy(out[:], sum[:8])
	return out
}

// ComputeModelHash4 computes a 32-bit digest of providerSlug + model so cross-model switches
// immediately invalidate stale Anthropic thinking signatures.
func ComputeModelHash4(providerSlug, model string) uint32 {
	norm := strings.ToLower(strings.TrimSpace(providerSlug)) + "\x00" + strings.ToLower(strings.TrimSpace(model))
	sum := sha256.Sum256([]byte(norm))
	return binary.LittleEndian.Uint32(sum[:4])
}

// ComputeSignatureKey hashes a raw encrypted signature into a fixed 16-byte lookup key.
func ComputeSignatureKey(signature string) [16]byte {
	sum := sha256.Sum256([]byte(signature))
	var key [16]byte
	copy(key[:], sum[:16])
	return key
}

// bindingEntry is strictly 32 bytes: 20,000 slots = 640,000 bytes (625 KiB).
// Combined with map[[16]byte]uint32 index (~688 KiB), total full-capacity heap stays < 1.8 MiB.
type bindingEntry struct {
	sigKey         [16]byte
	sysPromptHash8 [8]byte
	modelHash4     uint32
	epochFlags     uint32 // bits 0..29: compactionEpoch, bit 30: valid, bit 31: blacklisted
}

func (e bindingEntry) isValid() bool       { return (e.epochFlags & bindingFlagValid) != 0 }
func (e bindingEntry) isBlacklisted() bool { return (e.epochFlags & bindingFlagBlacklisted) != 0 }
func (e bindingEntry) epoch() uint32       { return e.epochFlags & bindingEpochMask }

// ThinkingBindingLedger is a bounded 20,000-slot ring ledger (< 1.8 MiB RAM at full capacity)
// implementing the 3-line defense against Anthropic `HTTP 400 Invalid signature in thinking block`
// permanent conversation deadlocks.
type ThinkingBindingLedger struct {
	mu      sync.RWMutex
	entries [ThinkingLedgerCapacity]bindingEntry
	index   map[[16]byte]uint32
	head    int
	count   int
}

// NewThinkingBindingLedger constructs a bounded 20,000-slot ThinkingBindingLedger.
func NewThinkingBindingLedger() *ThinkingBindingLedger {
	return &ThinkingBindingLedger{
		index: make(map[[16]byte]uint32),
	}
}

// Capacity returns the fixed ring slot ceiling (20,000).
func (l *ThinkingBindingLedger) Capacity() int {
	return ThinkingLedgerCapacity
}

// Len returns the number of active entries currently indexed in the ring (<= 20,000).
func (l *ThinkingBindingLedger) Len() int {
	if l == nil {
		return 0
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	return len(l.index)
}

// Record binds signature to (SysPromptHash8, ModelHash4, CompactionEpoch) in the ring.
// Evicts the oldest slot in O(1) when full so heap stays strictly bounded (< 1.8 MiB).
func (l *ThinkingBindingLedger) Record(signature string, bind ThinkingBindingContext) {
	if l == nil || strings.TrimSpace(signature) == "" {
		return
	}
	sigKey := ComputeSignatureKey(signature)
	flags := (bind.CompactionEpoch & bindingEpochMask) | bindingFlagValid

	l.mu.Lock()
	defer l.mu.Unlock()

	if slot, exists := l.index[sigKey]; exists {
		// Never un-blacklist an already blacklisted signature.
		if l.entries[slot].isBlacklisted() {
			return
		}
		l.entries[slot] = bindingEntry{
			sigKey:         sigKey,
			sysPromptHash8: bind.SysPromptHash8,
			modelHash4:     bind.ModelHash4,
			epochFlags:     flags,
		}
		return
	}

	slot := l.head
	if old := l.entries[slot]; old.isValid() {
		if curSlot, ok := l.index[old.sigKey]; ok && int(curSlot) == slot {
			delete(l.index, old.sigKey)
		}
	}
	l.entries[slot] = bindingEntry{
		sigKey:         sigKey,
		sysPromptHash8: bind.SysPromptHash8,
		modelHash4:     bind.ModelHash4,
		epochFlags:     flags,
	}
	l.index[sigKey] = uint32(slot)
	l.head = (l.head + 1) % ThinkingLedgerCapacity
	if l.count < ThinkingLedgerCapacity {
		l.count++
	}
}

// Verify reports whether signature is recorded, non-blacklisted, and matches bind's
// (SysPromptHash8, ModelHash4, CompactionEpoch).
func (l *ThinkingBindingLedger) Verify(signature string, bind ThinkingBindingContext) bool {
	if l == nil || strings.TrimSpace(signature) == "" {
		return false
	}
	sigKey := ComputeSignatureKey(signature)

	l.mu.RLock()
	defer l.mu.RUnlock()

	slot, ok := l.index[sigKey]
	if !ok {
		return false
	}
	e := l.entries[slot]
	if !e.isValid() || e.isBlacklisted() {
		return false
	}
	return e.sysPromptHash8 == bind.SysPromptHash8 &&
		e.modelHash4 == bind.ModelHash4 &&
		e.epoch() == (bind.CompactionEpoch&bindingEpochMask)
}

// Blacklist permanently marks signature as rejected (inserting a tombstone if absent) so
// subsequent sends will immediately strip it before hitting upstream.
func (l *ThinkingBindingLedger) Blacklist(signature string) {
	if l == nil || strings.TrimSpace(signature) == "" {
		return
	}
	sigKey := ComputeSignatureKey(signature)

	l.mu.Lock()
	defer l.mu.Unlock()

	if slot, ok := l.index[sigKey]; ok {
		l.entries[slot].epochFlags |= bindingFlagValid | bindingFlagBlacklisted
		return
	}

	slot := l.head
	if old := l.entries[slot]; old.isValid() {
		if curSlot, ok := l.index[old.sigKey]; ok && int(curSlot) == slot {
			delete(l.index, old.sigKey)
		}
	}
	l.entries[slot] = bindingEntry{
		sigKey:     sigKey,
		epochFlags: bindingFlagValid | bindingFlagBlacklisted,
	}
	l.index[sigKey] = uint32(slot)
	l.head = (l.head + 1) % ThinkingLedgerCapacity
	if l.count < ThinkingLedgerCapacity {
		l.count++
	}
}

// IsBlacklisted reports whether signature has been explicitly blacklisted.
func (l *ThinkingBindingLedger) IsBlacklisted(signature string) bool {
	if l == nil || strings.TrimSpace(signature) == "" {
		return false
	}
	sigKey := ComputeSignatureKey(signature)
	l.mu.RLock()
	defer l.mu.RUnlock()
	slot, ok := l.index[sigKey]
	if !ok {
		return false
	}
	return l.entries[slot].isBlacklisted()
}

// IsThinkingSignatureExemptProvider reports whether provider/model is Kimi or Moonshot
// (which requires preserving reasoning_content without Anthropic cryptographic signatures).
func IsThinkingSignatureExemptProvider(providerSlug, model string) bool {
	for _, s := range []string{providerSlug, model} {
		lower := strings.ToLower(strings.TrimSpace(s))
		if lower == "" {
			continue
		}
		if strings.Contains(lower, "kimi") || strings.Contains(lower, "moonshot") {
			return true
		}
	}
	return false
}

// ThinkingSanitizeResult summarizes Defenses 1 & 2 applied before sending a ChatRequest.
type ThinkingSanitizeResult struct {
	Messages        []gateway.ChatMessage
	ThinkingByMsg   [][]ThinkingBlock
	ExemptProvider  bool
	StrippedCount   int
	FirstStripIndex int // -1 if nothing stripped
	DisableThinking bool
}

// SanitizeForSend executes Defense 1 (Prefix-Intact signature validation with Kimi/Moonshot
// exemption) and Defense 2 (unclosed tool-loop auto-downgrade `DisableThinking=true`).
func (l *ThinkingBindingLedger) SanitizeForSend(
	msgs []gateway.ChatMessage,
	thinkingByMsg [][]ThinkingBlock,
	bind ThinkingBindingContext,
) ThinkingSanitizeResult {
	outMsgs := make([]gateway.ChatMessage, len(msgs))
	copy(outMsgs, msgs)

	outThinking := make([][]ThinkingBlock, len(msgs))
	for i := 0; i < len(msgs) && i < len(thinkingByMsg); i++ {
		if len(thinkingByMsg[i]) > 0 {
			cp := make([]ThinkingBlock, len(thinkingByMsg[i]))
			copy(cp, thinkingByMsg[i])
			outThinking[i] = cp
		}
	}

	res := ThinkingSanitizeResult{
		Messages:        outMsgs,
		ThinkingByMsg:   outThinking,
		FirstStripIndex: -1,
	}

	// Defense 1 exemption: Kimi / Moonshot preserves reasoning text without stripping.
	if IsThinkingSignatureExemptProvider(bind.ProviderSlug, bind.Model) {
		res.ExemptProvider = true
		return res
	}

	// Defense 1: Prefix-Intact sequential scan. Once any thinking block fails ledger verification,
	// strip all thinking blocks from that message onward through the suffix.
	prefixBroken := false
	for i := range outMsgs {
		if outMsgs[i].Role != "assistant" {
			continue
		}
		blocks := outThinking[i]
		if len(blocks) == 0 {
			continue
		}

		if !prefixBroken {
			for _, blk := range blocks {
				if blk.Type == "redacted_thinking" && strings.TrimSpace(blk.Data) != "" {
					if !l.Verify(blk.Data, bind) {
						prefixBroken = true
						break
					}
					continue
				}
				if strings.TrimSpace(blk.Signature) == "" || !l.Verify(blk.Signature, bind) {
					prefixBroken = true
					break
				}
			}
		}

		if prefixBroken {
			if res.FirstStripIndex < 0 {
				res.FirstStripIndex = i
			}
			res.StrippedCount += len(blocks)
			outThinking[i] = nil
			outMsgs[i].ReasoningContent = ""
		}
	}

	// Defense 2: If the tail is an unclosed tool loop whose trailing assistant(tool_use)
	// lacks a valid signed thinking block, downgrade this step with DisableThinking=true.
	if HasUnclosedToolLoopWithoutThinking(outMsgs, outThinking) {
		res.DisableThinking = true
	}

	return res
}

// HasUnclosedToolLoopWithoutThinking reports whether msgs ends with one or more `tool` results
// immediately following an `assistant` message with `ToolCalls` that has no valid signed
// ThinkingBlock. Automatically returns false again once a new `user` message closes the loop.
func HasUnclosedToolLoopWithoutThinking(msgs []gateway.ChatMessage, thinkingByMsg [][]ThinkingBlock) bool {
	if len(msgs) < 2 {
		return false
	}
	idx := len(msgs) - 1
	sawTool := false
	for idx >= 0 && msgs[idx].Role == "tool" {
		sawTool = true
		idx--
	}
	if !sawTool || idx < 0 {
		return false
	}
	asst := msgs[idx]
	if asst.Role != "assistant" || len(asst.ToolCalls) == 0 {
		return false
	}
	if idx < len(thinkingByMsg) {
		for _, blk := range thinkingByMsg[idx] {
			if (blk.Type == "thinking" || blk.Type == "") && strings.TrimSpace(blk.Signature) != "" {
				return false
			}
			if blk.Type == "redacted_thinking" && strings.TrimSpace(blk.Data) != "" {
				return false
			}
		}
	}
	return true
}

// ParseRejectedThinkingCoordinate parses Anthropic HTTP 400 coordinate references of the form
// `messages.<N>.content.<M>` (e.g., `messages.3.content.0: Invalid signature in thinking block`).
func ParseRejectedThinkingCoordinate(err error) (msgIdx, contentIdx int, ok bool) {
	if err == nil {
		return 0, 0, false
	}
	m := reRejectedThinkingCoord.FindStringSubmatch(err.Error())
	if len(m) != 3 {
		return 0, 0, false
	}
	mi, err1 := strconv.Atoi(m[1])
	ci, err2 := strconv.Atoi(m[2])
	if err1 != nil || err2 != nil || mi < 0 || ci < 0 {
		return 0, 0, false
	}
	return mi, ci, true
}

// IsThinkingSignatureError reports whether err is an upstream HTTP 400 thinking/signature
// rejection eligible for Defense 3 single-shot surgical self-healing.
func IsThinkingSignatureError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	has400 := strings.Contains(lower, "400") || strings.Contains(lower, "invalid_request_error") || strings.Contains(lower, "invalid signature")
	if !has400 {
		return false
	}
	return strings.Contains(lower, "invalid signature") ||
		strings.Contains(lower, "thinking block") ||
		strings.Contains(lower, "redacted_thinking") ||
		(strings.Contains(lower, "thinking") && strings.Contains(lower, "signature")) ||
		strings.Contains(lower, "expected `thinking` or `redacted_thinking`") ||
		strings.Contains(lower, "expected thinking or redacted_thinking")
}

// MapAnthropicMessageIndex maps a 0-based Anthropic wire `messages[N]` index back to the
// corresponding internal gateway.ChatMessage index (accounting for omitted `system` messages
// and coalesced consecutive `role: "tool"` messages).
func MapAnthropicMessageIndex(msgs []gateway.ChatMessage, wireMsgIdx int) int {
	if wireMsgIdx < 0 {
		return -1
	}
	anthroIdx := -1
	prevWasTool := false
	for i, m := range msgs {
		switch m.Role {
		case "system":
			continue
		case "tool":
			if !prevWasTool {
				anthroIdx++
				prevWasTool = true
			}
			if anthroIdx == wireMsgIdx {
				return i
			}
		default:
			prevWasTool = false
			anthroIdx++
			if anthroIdx == wireMsgIdx {
				return i
			}
		}
	}
	return -1
}

// ThinkingRejectionRecovery describes the surgical mutation performed by Defense 3 on HTTP 400.
type ThinkingRejectionRecovery struct {
	Recovered       bool
	UsedCoordinate  bool
	TargetMsgIndex  int
	RemovedBlocks   int
	DisableThinking bool
	Messages        []gateway.ChatMessage
	ThinkingByMsg   [][]ThinkingBlock
}

// HandleSignatureRejection executes Defense 3 on an upstream HTTP 400 thinking/signature error:
//   - If `messages.N.content.M` is parsed, blacklists that block's signature in the ledger and
//     surgically removes the bad block in-place (preserving valid thinking blocks elsewhere).
//   - If no coordinate is present (or index is out of range), blacklists and strips all
//     historical thinking blocks across the message slice.
//   - Sets DisableThinking=true when the resulting tail is an unclosed tool loop without thinking
//     or when the upstream error states thinking blocks are required.
func (l *ThinkingBindingLedger) HandleSignatureRejection(
	err error,
	msgs []gateway.ChatMessage,
	thinkingByMsg [][]ThinkingBlock,
) ThinkingRejectionRecovery {
	outMsgs := make([]gateway.ChatMessage, len(msgs))
	copy(outMsgs, msgs)

	outThinking := make([][]ThinkingBlock, len(msgs))
	for i := 0; i < len(msgs) && i < len(thinkingByMsg); i++ {
		if len(thinkingByMsg[i]) > 0 {
			cp := make([]ThinkingBlock, len(thinkingByMsg[i]))
			copy(cp, thinkingByMsg[i])
			outThinking[i] = cp
		}
	}

	rec := ThinkingRejectionRecovery{
		TargetMsgIndex: -1,
		Messages:       outMsgs,
		ThinkingByMsg:  outThinking,
	}

	if !IsThinkingSignatureError(err) {
		return rec
	}

	stripAll := func() {
		for i := range outMsgs {
			if outMsgs[i].Role != "assistant" {
				continue
			}
			for _, blk := range outThinking[i] {
				if blk.Signature != "" {
					l.Blacklist(blk.Signature)
				}
				if blk.Data != "" {
					l.Blacklist(blk.Data)
				}
			}
			if len(outThinking[i]) > 0 {
				rec.RemovedBlocks += len(outThinking[i])
				outThinking[i] = nil
			}
			outMsgs[i].ReasoningContent = ""
		}
	}

	if wireMsgIdx, contentIdx, hasCoord := ParseRejectedThinkingCoordinate(err); hasCoord {
		internalIdx := MapAnthropicMessageIndex(outMsgs, wireMsgIdx)
		if internalIdx >= 0 && internalIdx < len(outMsgs) && outMsgs[internalIdx].Role == "assistant" {
			rec.UsedCoordinate = true
			rec.TargetMsgIndex = internalIdx
			blocks := outThinking[internalIdx]
			if contentIdx >= 0 && contentIdx < len(blocks) {
				bad := blocks[contentIdx]
				if bad.Signature != "" {
					l.Blacklist(bad.Signature)
				}
				if bad.Data != "" {
					l.Blacklist(bad.Data)
				}
				remaining := make([]ThinkingBlock, 0, len(blocks)-1)
				remaining = append(remaining, blocks[:contentIdx]...)
				remaining = append(remaining, blocks[contentIdx+1:]...)
				outThinking[internalIdx] = remaining
				rec.RemovedBlocks = 1
				if len(remaining) == 0 {
					outMsgs[internalIdx].ReasoningContent = ""
				}
			} else if len(blocks) > 0 {
				for _, bad := range blocks {
					if bad.Signature != "" {
						l.Blacklist(bad.Signature)
					}
					if bad.Data != "" {
						l.Blacklist(bad.Data)
					}
				}
				rec.RemovedBlocks = len(blocks)
				outThinking[internalIdx] = nil
				outMsgs[internalIdx].ReasoningContent = ""
			} else {
				// No structured blocks tracked on target index: clear reasoning_content & fall back to stripAll.
				stripAll()
			}
		} else {
			stripAll()
		}
	} else {
		stripAll()
	}

	lower := strings.ToLower(err.Error())
	if HasUnclosedToolLoopWithoutThinking(outMsgs, outThinking) ||
		strings.Contains(lower, "expected `thinking`") ||
		strings.Contains(lower, "expected thinking") ||
		strings.Contains(lower, "must start with a thinking") {
		rec.DisableThinking = true
	}

	rec.Recovered = true
	return rec
}
