package agent

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/fdbase/fdbase/server/internal/core/gateway"
	"github.com/fdbase/fdbase/server/internal/platform/drivers"
)

// ToolOutputSpillResult describes the symmetric head/tail preview + CAS pointer produced when
// a single tool output exceeds 32 KiB.
type ToolOutputSpillResult struct {
	Content       string
	Spilled       bool
	CASRef        string
	BlobKey       string
	OriginalBytes int
	SHA256        string
}

// SpillLargeToolOutput enforces Step 1 symmetric truncation across RunEventRing (SSE) and PG17:
// any output > 32 KiB is written to BlobStore CAS (when configured) and replaced with a
// deterministic <= 32 KiB head+tail preview citing `cas_ref`.
func SpillLargeToolOutput(ctx context.Context, blobs drivers.BlobStore, orgID, toolName, toolCallID, output string) ToolOutputSpillResult {
	origBytes := len(output)
	if origBytes <= MaxInlineToolOutputBytes {
		return ToolOutputSpillResult{
			Content:       output,
			Spilled:       false,
			OriginalBytes: origBytes,
		}
	}

	sum := sha256.Sum256([]byte(output))
	digest := hex.EncodeToString(sum[:])
	blobKey := drivers.CASBlobKey(orgID, digest)
	casRef := "fdb://blob/" + blobKey

	if blobs != nil {
		putCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		_, _ = blobs.Put(putCtx, blobKey, strings.NewReader(output), int64(origBytes), "text/plain; charset=utf-8")
		cancel()
	}

	header := fmt.Sprintf("[tool output spilled to CAS: %s (tool=%s, call_id=%s, original_bytes=%d, sha256=%s)]\n",
		casRef, strings.TrimSpace(toolName), strings.TrimSpace(toolCallID), origBytes, digest[:16])
	midMarker := fmt.Sprintf("\n\n...[omitted middle bytes; use %s(uri=%q) to inspect full output]...\n\n",
		ToolNameReadCompactionArchive, casRef)

	avail := MaxInlineToolOutputBytes - len(header) - len(midMarker)
	if avail < 256 {
		avail = 256
	}
	headBytes := avail / 2
	tailBytes := avail - headBytes

	head := clipValidUTF8Prefix(output, headBytes)
	tail := clipValidUTF8Suffix(output, tailBytes)

	preview := header + head + midMarker + tail
	if len(preview) > MaxInlineToolOutputBytes {
		preview = clipValidUTF8Prefix(preview, MaxInlineToolOutputBytes)
	}

	return ToolOutputSpillResult{
		Content:       preview,
		Spilled:       true,
		CASRef:        casRef,
		BlobKey:       blobKey,
		OriginalBytes: origBytes,
		SHA256:        digest,
	}
}

func clipValidUTF8Prefix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func clipValidUTF8Suffix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

// ClearOldToolOutputsResult describes Step 1 cache-preserving historical tool output clearing.
type ClearOldToolOutputsResult struct {
	Messages             []gateway.ChatMessage
	ClearedCount         int
	SavedTokens          int
	ClearedThroughCallID string
	ArchivedURIs         []string
}

// ClearOldToolOutputs implements Step 1 historical tool output clearing before LLM compaction:
//   - Protects the newest KEEP_LAST_RESULTS = 3 tool outputs untouched.
//   - Deterministically replays clearing up through prevClearedThrough for byte-exact replay.
//   - Clears older outputs >= 600 chars ONLY when cumulative savings >= 8,000 tokens.
func ClearOldToolOutputs(
	ctx context.Context,
	blobs drivers.BlobStore,
	orgID, scopeID string,
	msgs []gateway.ChatMessage,
	prevClearedThrough string,
) ClearOldToolOutputsResult {
	out := make([]gateway.ChatMessage, len(msgs))
	copy(out, msgs)

	var toolIndices []int
	for i, m := range out {
		if m.Role == "tool" {
			toolIndices = append(toolIndices, i)
		}
	}
	if len(toolIndices) <= KeepLastToolResults {
		return ClearOldToolOutputsResult{
			Messages:             out,
			ClearedThroughCallID: prevClearedThrough,
		}
	}

	eligibleEnd := len(toolIndices) - KeepLastToolResults
	eligibleIndices := toolIndices[:eligibleEnd]

	replayEndPos := -1
	if prevClearedThrough != "" {
		for pos, msgIdx := range eligibleIndices {
			if out[msgIdx].ToolCallID == prevClearedThrough {
				replayEndPos = pos
				break
			}
		}
	}

	buildPlaceholder := func(m gateway.ChatMessage) (blobKey, placeholder string) {
		sum := sha256.Sum256([]byte(m.Content))
		callSeg := sanitizeArchiveSegment(defaultIfEmpty(strings.TrimSpace(m.ToolCallID), hex.EncodeToString(sum[:8])))
		blobKey = fmt.Sprintf("compaction/%s/%s/tool-output-%s.txt",
			sanitizeArchiveSegment(orgID), sanitizeArchiveSegment(scopeID), callSeg)
		placeholder = fmt.Sprintf("[tool output cleared to archive: fdb://blob/%s (tool=%s, call_id=%s, bytes=%d) — use %s to inspect]",
			blobKey, defaultIfEmpty(m.Name, "tool"), m.ToolCallID, len(m.Content), ToolNameReadCompactionArchive)
		return blobKey, placeholder
	}

	isAlreadyCleared := func(content string) bool {
		return strings.HasPrefix(content, "[tool output cleared to archive:")
	}

	var newCandidates []int
	potentialSavings := 0
	for pos, msgIdx := range eligibleIndices {
		m := out[msgIdx]
		if isAlreadyCleared(m.Content) || pos <= replayEndPos {
			continue
		}
		if utf8.RuneCountInString(m.Content) < MinClearableToolOutputChars {
			continue
		}
		_, ph := buildPlaceholder(m)
		saving := EstimateTokens(m.Content) - EstimateTokens(ph)
		if saving > 0 {
			potentialSavings += saving
			newCandidates = append(newCandidates, msgIdx)
		}
	}

	res := ClearOldToolOutputsResult{
		Messages:             out,
		ClearedThroughCallID: prevClearedThrough,
	}

	clearMsg := func(msgIdx int) {
		m := out[msgIdx]
		if isAlreadyCleared(m.Content) {
			return
		}
		blobKey, ph := buildPlaceholder(m)
		if blobs != nil {
			putCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			_, _ = blobs.Put(putCtx, blobKey, strings.NewReader(m.Content), int64(len(m.Content)), "text/plain; charset=utf-8")
			cancel()
		}
		saving := EstimateTokens(m.Content) - EstimateTokens(ph)
		if saving > 0 {
			res.SavedTokens += saving
		}
		out[msgIdx].Content = ph
		res.ClearedCount++
		res.ArchivedURIs = append(res.ArchivedURIs, "fdb://blob/"+blobKey)
		if m.ToolCallID != "" {
			res.ClearedThroughCallID = m.ToolCallID
		}
	}

	if replayEndPos >= 0 {
		for pos := 0; pos <= replayEndPos; pos++ {
			msgIdx := eligibleIndices[pos]
			if utf8.RuneCountInString(out[msgIdx].Content) >= MinClearableToolOutputChars {
				clearMsg(msgIdx)
			}
		}
	}

	if potentialSavings >= MinClearableToolSavingsTokens {
		for _, msgIdx := range newCandidates {
			clearMsg(msgIdx)
		}
	}

	return res
}

// CompactionArchiveRecord captures metadata for a streamed BlobStore transcript archive.
type CompactionArchiveRecord struct {
	URI          string
	Key          string
	MessageCount int
	BytesWritten int64
	Checkpoint   int
	Truncated    bool
}

// CompactionArchiveKey constructs the canonical BlobStore object key:
//
//	compaction/<org_id>/<conv_or_run_id>/checkpoint-<seq>.md
func CompactionArchiveKey(orgID, scopeID string, checkpointSeq int) string {
	if checkpointSeq <= 0 {
		checkpointSeq = 1
	}
	return fmt.Sprintf("compaction/%s/%s/checkpoint-%d.md",
		sanitizeArchiveSegment(orgID),
		sanitizeArchiveSegment(scopeID),
		checkpointSeq,
	)
}

// StreamArchiveToBlobStore implements Step 2: streams compacted messages to BlobStore via io.Pipe
// with a 16 KiB buffer (peak RAM < 64 KiB) and a strict 10 MiB hard ceiling.
func StreamArchiveToBlobStore(
	ctx context.Context,
	blobs drivers.BlobStore,
	orgID, scopeID string,
	checkpointSeq int,
	msgs []gateway.ChatMessage,
) (CompactionArchiveRecord, error) {
	key := CompactionArchiveKey(orgID, scopeID, checkpointSeq)
	rec := CompactionArchiveRecord{
		URI:          "fdb://blob/" + key,
		Key:          key,
		MessageCount: len(msgs),
		Checkpoint:   checkpointSeq,
	}
	if blobs == nil {
		return rec, nil
	}

	pr, pw := io.Pipe()
	var (
		written   int64
		truncated bool
		writeErr  error
		wg        sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		bw := bufio.NewWriterSize(pw, compactionPipeBufSize)
		const capNotice = "\n\n[archive truncated at 10 MiB hard ceiling]\n"
		hardLimit := int64(MaxCompactionArchiveBytes - len(capNotice))

		writeChunk := func(s string) bool {
			if writeErr != nil || truncated {
				return false
			}
			rem := hardLimit - written
			if rem <= 0 {
				truncated = true
				return false
			}
			if int64(len(s)) > rem {
				clipped := clipValidUTF8Prefix(s, int(rem))
				n, err := bw.WriteString(clipped)
				written += int64(n)
				if err != nil {
					writeErr = err
					return false
				}
				truncated = true
				return false
			}
			n, err := bw.WriteString(s)
			written += int64(n)
			if err != nil {
				writeErr = err
				return false
			}
			return true
		}

		writeChunk(fmt.Sprintf("# Compaction Archive Checkpoint %d\n\n- org_id: %s\n- scope_id: %s\n- message_count: %d\n\n---\n\n",
			checkpointSeq, sanitizeArchiveSegment(orgID), sanitizeArchiveSegment(scopeID), len(msgs)))

		for i, m := range msgs {
			if !writeChunk(fmt.Sprintf("### [%d] role=%s", i+1, m.Role)) {
				break
			}
			if m.Name != "" && !writeChunk(" name="+m.Name) {
				break
			}
			if m.ToolCallID != "" && !writeChunk(" tool_call_id="+m.ToolCallID) {
				break
			}
			if !writeChunk("\n\n") {
				break
			}
			if m.Content != "" {
				if !writeChunk(m.Content) || !writeChunk("\n\n") {
					break
				}
			}
			for _, tc := range m.ToolCalls {
				line := fmt.Sprintf("```tool_call id=%s name=%s\n%s\n```\n\n", tc.ID, tc.Function.Name, tc.Function.Arguments)
				if !writeChunk(line) {
					break
				}
			}
		}
		if truncated && writeErr == nil {
			n, err := bw.WriteString(capNotice)
			written += int64(n)
			if err != nil {
				writeErr = err
			}
		}
		if writeErr == nil {
			writeErr = bw.Flush()
		}
		_ = pw.CloseWithError(writeErr)
	}()

	putInfo, putErr := blobs.Put(ctx, key, pr, -1, "text/markdown; charset=utf-8")
	if putErr != nil {
		_ = pr.CloseWithError(putErr)
		wg.Wait()
		return rec, fmt.Errorf("compaction archive put %s: %w", key, putErr)
	}
	_ = pr.Close()
	wg.Wait()
	if writeErr != nil {
		return rec, fmt.Errorf("compaction archive stream %s: %w", key, writeErr)
	}
	rec.BytesWritten = putInfo.SizeBytes
	if rec.BytesWritten == 0 {
		rec.BytesWritten = written
	}
	rec.Truncated = truncated
	return rec, nil
}

// ReadCompactionArchiveToolDef returns the canonical ToolDef for the read-only
// `read_compaction_archive(uri, offset, limit)` tool.
func ReadCompactionArchiveToolDef() ToolDef {
	return ToolDef{
		Name:        ToolNameReadCompactionArchive,
		Description: "Read a byte range from a compacted conversation archive or spilled CAS tool output URI (fdb://blob/...).",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"uri": {"type": "string", "description": "Canonical fdb://blob/... archive URI from <compaction_archives> or CAS pointer."},
				"offset": {"type": "integer", "minimum": 0, "description": "Byte offset to start reading from (default 0)."},
				"limit": {"type": "integer", "minimum": 1, "maximum": 32768, "description": "Maximum bytes to read (default 8192, max 32768)."}
			},
			"required": ["uri"]
		}`),
	}
}

// ExecuteReadCompactionArchive executes the built-in read-only `read_compaction_archive` tool
// with strict org-scoped prefix confinement and bounded GetRange streaming.
func ExecuteReadCompactionArchive(ctx context.Context, blobs drivers.BlobStore, orgID string, rawArgs json.RawMessage) (ToolResult, error) {
	if blobs == nil {
		return ToolResult{IsError: true, Content: "compaction archive storage is unavailable"}, nil
	}
	var args struct {
		URI    string `json:"uri"`
		Offset int64  `json:"offset"`
		Limit  int64  `json:"limit"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return ToolResult{IsError: true, Content: fmt.Sprintf("invalid arguments: %v", err)}, nil
	}
	uri := strings.TrimSpace(args.URI)
	if !strings.HasPrefix(uri, "fdb://blob/") {
		return ToolResult{IsError: true, Content: fmt.Sprintf("invalid archive URI %q: must start with fdb://blob/", uri)}, nil
	}
	key := strings.TrimPrefix(uri, "fdb://blob/")
	if key == "" || strings.Contains(key, "..") || strings.HasPrefix(key, "/") || strings.Contains(key, "\\") {
		return ToolResult{IsError: true, Content: "invalid archive key path"}, nil
	}
	orgSeg := sanitizeArchiveSegment(orgID)
	allowedCompaction := "compaction/" + orgSeg + "/"
	allowedCAS := "blobs/" + orgSeg + "/"
	if !strings.HasPrefix(key, allowedCompaction) && !strings.HasPrefix(key, allowedCAS) {
		return ToolResult{IsError: true, Content: fmt.Sprintf("access denied: archive %q is outside organization scope", uri)}, nil
	}

	offset := args.Offset
	if offset < 0 {
		offset = 0
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 8192
	}
	if limit > MaxInlineToolOutputBytes {
		limit = MaxInlineToolOutputBytes
	}

	rc, info, err := blobs.GetRange(ctx, key, offset, limit)
	if err != nil {
		return ToolResult{IsError: true, Content: fmt.Sprintf("failed to read archive %s: %v", uri, err)}, nil
	}
	defer rc.Close()

	data, err := io.ReadAll(io.LimitReader(rc, limit))
	if err != nil {
		return ToolResult{IsError: true, Content: fmt.Sprintf("failed reading archive stream: %v", err)}, nil
	}
	text := strings.ToValidUTF8(string(data), "")
	return ToolResult{
		Content: text,
		Citations: []CitationRef{{
			URI:   uri,
			Title: key,
			Kind:  "compaction_archive",
		}},
		Data: FormatJSON(map[string]any{
			"uri":        uri,
			"offset":     offset,
			"bytes_read": len(data),
			"remaining":  max(int64(0), info.SizeBytes-int64(len(data))),
		}),
	}, nil
}

// ============================================================================
// Step 5: Per-conversation Compaction Lock & 5-Exit-Path OnlyIfLast Guard
// ============================================================================

// CompactionPersistInput carries optimistic-concurrency (`OnlyIfLast`) compaction persistence
// metadata flushed on all 5 TurnSession exit paths.
type CompactionPersistInput struct {
	ConversationID            string
	RunID                     string
	ExpectedLastMessageSeq    int64 // OnlyIfLast guard: reject write if a newer message arrived
	SummaryText               string
	CompactionEpoch           uint32
	ToolOutputsClearedThrough string
	ArchiveURIs               []string
	ExitPath                  string // completed | aborted | watchdog | error | steer
}

// CompactionStateStore is an optional extension implemented by stores supporting `OnlyIfLast`
// optimistic concurrency when persisting compacted conversation state.
type CompactionStateStore interface {
	PersistCompactionStateOnlyIfLast(ctx context.Context, in CompactionPersistInput) (applied bool, err error)
}

// CompactionLockManager coordinates per-conversation compaction locks across concurrent runs
// and guarantees zero leaked locks across all 5 exit paths.
type CompactionLockManager struct {
	mu    sync.Mutex
	locks map[string]string // conversationID -> owner runID
}

// NewCompactionLockManager constructs an empty CompactionLockManager.
func NewCompactionLockManager() *CompactionLockManager {
	return &CompactionLockManager{
		locks: make(map[string]string),
	}
}

// TryLock acquires the per-conversation compaction lock for (convID, runID).
func (m *CompactionLockManager) TryLock(convID, runID string) bool {
	if m == nil {
		return true
	}
	cid := strings.TrimSpace(convID)
	if cid == "" {
		return true
	}
	rid := defaultIfEmpty(strings.TrimSpace(runID), "run")
	m.mu.Lock()
	defer m.mu.Unlock()
	if owner, held := m.locks[cid]; held && owner != rid {
		return false
	}
	m.locks[cid] = rid
	return true
}

// Unlock releases the compaction lock if currently held by runID.
func (m *CompactionLockManager) Unlock(convID, runID string) {
	if m == nil {
		return
	}
	cid := strings.TrimSpace(convID)
	if cid == "" {
		return
	}
	rid := defaultIfEmpty(strings.TrimSpace(runID), "run")
	m.mu.Lock()
	defer m.mu.Unlock()
	if owner, held := m.locks[cid]; held && owner == rid {
		delete(m.locks, cid)
	}
}

// IsLocked reports whether convID currently holds an active compaction lock.
func (m *CompactionLockManager) IsLocked(convID string) bool {
	if m == nil {
		return false
	}
	cid := strings.TrimSpace(convID)
	if cid == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, held := m.locks[cid]
	return held
}

// ActiveLockCount returns the total number of currently held compaction locks.
func (m *CompactionLockManager) ActiveLockCount() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.locks)
}

// CompactionExitGuard ensures that regardless of how a TurnSession exits
// (completed | aborted | watchdog | error | steer), any pending compaction state is flushed
// with OnlyIfLast optimistic concurrency and the conversation compaction lock is released.
type CompactionExitGuard struct {
	mu           sync.Mutex
	locks        *CompactionLockManager
	store        ConversationSummaryStore
	convID       string
	runID        string
	expectedSeq  int64
	lockHeld     bool
	exitPath     string
	pending      *CompactionPersistInput
	flushed      bool
	flushApplied bool
	flushErr     error
}

// NewCompactionExitGuard initializes an exit guard for a TurnSession.
func NewCompactionExitGuard(
	locks *CompactionLockManager,
	store ConversationSummaryStore,
	convID, runID string,
	expectedLastMsgSeq int64,
) *CompactionExitGuard {
	return &CompactionExitGuard{
		locks:       locks,
		store:       store,
		convID:      strings.TrimSpace(convID),
		runID:       defaultIfEmpty(strings.TrimSpace(runID), "run"),
		expectedSeq: expectedLastMsgSeq,
		exitPath:    CompactionExitCompleted,
	}
}

// AcquireLock attempts to acquire the per-conversation compaction lock for this session.
func (g *CompactionExitGuard) AcquireLock() bool {
	if g == nil || g.convID == "" {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.lockHeld {
		return true
	}
	if g.locks == nil || g.locks.TryLock(g.convID, g.runID) {
		g.lockHeld = true
		return true
	}
	return false
}

// StageCompaction records completed compaction output to be flushed on exit (or immediately).
func (g *CompactionExitGuard) StageCompaction(state CompactionState) {
	if g == nil || g.convID == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pending = &CompactionPersistInput{
		ConversationID:            g.convID,
		RunID:                     g.runID,
		ExpectedLastMessageSeq:    g.expectedSeq,
		SummaryText:               state.SummaryText,
		CompactionEpoch:           state.CompactionEpoch,
		ToolOutputsClearedThrough: state.ToolOutputsClearedThrough,
		ArchiveURIs:               append([]string(nil), state.ArchiveURIs...),
	}
}

// MarkExitPath records which of the 5 exit paths terminated the TurnSession.
func (g *CompactionExitGuard) MarkExitPath(path string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.exitPath = defaultIfEmpty(strings.TrimSpace(path), CompactionExitCompleted)
	g.mu.Unlock()
}

// FlushAndUnlock flushes any staged compaction state using a detached timeout context
// (surviving cancelled/aborted/watchdog contexts) with OnlyIfLast protection, and ALWAYS
// releases the per-conversation compaction lock. Safe to call in `defer`; idempotent.
func (g *CompactionExitGuard) FlushAndUnlock(ctx context.Context) (applied bool, err error) {
	if g == nil {
		return false, nil
	}
	g.mu.Lock()
	if g.flushed {
		applied, err = g.flushApplied, g.flushErr
		g.mu.Unlock()
		return applied, err
	}
	g.flushed = true
	pending := g.pending
	exitPath := g.exitPath
	lockHeld := g.lockHeld
	g.lockHeld = false
	locks := g.locks
	store := g.store
	convID := g.convID
	runID := g.runID
	g.mu.Unlock()

	defer func() {
		if lockHeld && locks != nil && convID != "" {
			locks.Unlock(convID, runID)
		}
	}()

	if pending == nil || store == nil || convID == "" {
		return false, nil
	}
	pending.ExitPath = exitPath

	baseCtx := ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	flushCtx, cancel := context.WithTimeout(context.WithoutCancel(baseCtx), 3*time.Second)
	defer cancel()

	if optStore, ok := store.(CompactionStateStore); ok {
		applied, err = optStore.PersistCompactionStateOnlyIfLast(flushCtx, *pending)
	} else if strings.TrimSpace(pending.SummaryText) != "" {
		err = store.UpdateConversationSummary(flushCtx, convID, pending.SummaryText)
		applied = err == nil
	}

	g.mu.Lock()
	g.flushApplied = applied
	g.flushErr = err
	g.mu.Unlock()
	return applied, err
}

// ClassifyCompactionExitPath maps a run termination error/flag to one of the 5 canonical exit paths.
func ClassifyCompactionExitPath(err error, steeredOut bool) string {
	if steeredOut {
		return CompactionExitSteer
	}
	if err == nil {
		return CompactionExitCompleted
	}
	if errors.Is(err, context.Canceled) {
		return CompactionExitAborted
	}
	lower := strings.ToLower(err.Error())
	if errors.Is(err, context.DeadlineExceeded) ||
		strings.Contains(lower, "inactivity timeout") ||
		strings.Contains(lower, "keepalive") ||
		strings.Contains(lower, "watchdog") {
		return CompactionExitWatchdog
	}
	return CompactionExitError
}

func sanitizeArchiveSegment(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return "global"
	}
	var sb strings.Builder
	sb.Grow(len(trimmed))
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			sb.WriteByte(c)
		} else {
			sb.WriteByte('_')
		}
	}
	res := strings.Trim(sb.String(), "_")
	if res == "" || res == "." || res == ".." {
		return "global"
	}
	return res
}

func fingerprintMessages(msgs []gateway.ChatMessage) string {
	h := sha256.New()
	for _, m := range msgs {
		_, _ = io.WriteString(h, m.Role)
		_, _ = io.WriteString(h, "\x00")
		_, _ = io.WriteString(h, m.ToolCallID)
		_, _ = io.WriteString(h, "\x00")
		_, _ = io.WriteString(h, m.Content)
		_, _ = io.WriteString(h, "\x01")
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func appendUniqueArchiveURIs(dst []string, items ...string) []string {
	seen := make(map[string]struct{}, len(dst)+len(items))
	for _, s := range dst {
		seen[s] = struct{}{}
	}
	for _, s := range items {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		dst = append(dst, s)
	}
	return dst
}
