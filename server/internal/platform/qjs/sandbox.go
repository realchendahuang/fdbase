package qjs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	fastqjs "github.com/fastschema/qjs"

	"github.com/fdbase/fdbase/server/internal/platform/memory"
)

const (
	// DefaultMemoryLimitBytes caps QuickJS-NG Wasm linear memory at 32 MiB.
	DefaultMemoryLimitBytes = 32 * 1024 * 1024
	// DefaultStackLimitBytes caps QuickJS-NG Wasm JS call stack at 1 MiB.
	DefaultStackLimitBytes = 1 * 1024 * 1024
	// DefaultMaxExecutionGas bounds single-script wall-clock execution at 15 seconds.
	DefaultMaxExecutionGas = 15 * time.Second
	// DefaultMaxCodeBytes bounds script source size at 128 KiB.
	DefaultMaxCodeBytes = 128 * 1024
	// DefaultMaxLogBytes bounds captured console output at 64 KiB.
	DefaultMaxLogBytes = 64 * 1024
	// DefaultMaxOutputBytes bounds JSON output returned from QuickJS at 256 KiB.
	DefaultMaxOutputBytes = 256 * 1024
	// DefaultAcquireWait bounds how long a script waits for a memory.KindQJS (32 MiB) slot.
	DefaultAcquireWait = 10 * time.Second
	// DefaultMaxHostCalls bounds host bridge calls per script execution when MaxHostCalls <= 0.
	DefaultMaxHostCalls = 64
)

var (
	ErrEmptyCode      = errors.New("qjs: code is required")
	ErrCodeTooLarge   = errors.New("qjs: code exceeds max bytes")
	ErrTimeout        = errors.New("qjs: execution timed out")
	ErrOOM            = errors.New("qjs: memory limit exceeded")
	ErrOutputTooLarge = errors.New("qjs: output exceeds max bytes")
	ErrHostCallLimit  = errors.New("qjs: host bridge call limit exceeded")
)

// HostBridgeFunc defines a controlled host callback mounted under Object.freeze(globalThis.fdb).
// argsJSON is a JSON array of arguments passed from JS; the returned slice must be valid JSON
// (empty/nil returns are normalized to JSON null).
type HostBridgeFunc func(ctx context.Context, argsJSON []byte) ([]byte, error)

// EvalOptions configures a single isolated QuickJS-NG Wasm execution.
type EvalOptions struct {
	Timeout         time.Duration             // Defaults to DefaultMaxExecutionGas (capped at 15s)
	MemoryBytes     int                       // Defaults to DefaultMemoryLimitBytes (capped at 32 MiB)
	StackBytes      int                       // Defaults to DefaultStackLimitBytes (capped at 1 MiB)
	MaxCodeBytes    int                       // Defaults to DefaultMaxCodeBytes (128 KiB)
	MaxLogBytes     int                       // Defaults to DefaultMaxLogBytes (64 KiB)
	MaxOutputBytes  int                       // Defaults to DefaultMaxOutputBytes (capped at 256 KiB)
	MaxHostCalls    int                       // Defaults to DefaultMaxHostCalls (64)
	AcquireWait     time.Duration             // Defaults to DefaultAcquireWait (10s) when Admission != nil
	InputJSON       []byte                    // Injected as deep-frozen globalThis.__input (and workflow aliases when WrapWorkflowCompat is true)
	HostBridges     map[string]HostBridgeFunc // Mounted as frozen functions under Object.freeze(globalThis.fdb)
	Admission       *memory.Controller        // Optional: acquires memory.KindQJS (32 MiB) slot before instantiating Wasm
	WrapWorkflowDAG bool                      // Enables legacy Workflow v2 Code-node wrapper (input/nodes/trigger/vars/main(input))
}

// EvalResult contains the JSON output, bounded console logs, and wall-clock duration of an evaluation.
type EvalResult struct {
	Output     json.RawMessage `json:"output"`
	Logs       string          `json:"logs,omitempty"`
	DurationMS int64           `json:"duration_ms"`
}

type boundedLogWriter struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func (w *boundedLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	rem := w.limit - w.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = w.buf.Write(p[:rem])
		} else {
			_, _ = w.buf.Write(p)
		}
	}
	return len(p), nil
}

func (w *boundedLogWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

var (
	emptyDirOnce sync.Once
	emptyDirPath string
	emptyDirErr  error

	warmupOnce sync.Once
	warmupErr  error
)

func getIsolatedEmptyDir() (string, error) {
	emptyDirOnce.Do(func() {
		dir, err := os.MkdirTemp("", "fdbase-platform-qjs-*")
		if err != nil {
			emptyDirErr = err
			return
		}
		_ = os.Chmod(dir, 0o500)
		emptyDirPath = dir
	})
	return emptyDirPath, emptyDirErr
}

// Warmup compiles and caches the QuickJS-NG Wasm binary once per process (~16 MiB),
// decoupled from per-script execution deadlines.
func Warmup(ctx context.Context) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	emptyDir, err := getIsolatedEmptyDir()
	if err != nil {
		return fmt.Errorf("qjs: prepare isolated empty dir: %w", err)
	}
	warmupOnce.Do(func() {
		sink := &boundedLogWriter{limit: 1024}
		rt, err := fastqjs.New(fastqjs.Option{
			CWD:                emptyDir,
			Context:            context.Background(),
			CloseOnContextDone: true,
			MemoryLimit:        DefaultMemoryLimitBytes,
			MaxStackSize:       DefaultStackLimitBytes,
			Stdout:             sink,
			Stderr:             sink,
		})
		if err != nil {
			warmupErr = err
			return
		}
		safeCloseRuntime(rt)
	})
	return warmupErr
}

func safeCloseRuntime(rt *fastqjs.Runtime) {
	if rt == nil {
		return
	}
	defer func() { _ = recover() }()
	rt.Close()
}

// EvalSync executes synchronous JavaScript inside an isolated pure-Go (CGO_ENABLED=0)
// wazero + QuickJS-NG Wasm sandbox and returns the serialized JSON output bytes.
func EvalSync(ctx context.Context, code string, opts EvalOptions) ([]byte, error) {
	res, err := EvalSyncDetailed(ctx, code, opts)
	if err != nil {
		return nil, err
	}
	return res.Output, nil
}

// EvalSyncDetailed executes synchronous JavaScript and returns Output, captured console Logs, and DurationMS.
func EvalSyncDetailed(ctx context.Context, code string, opts EvalOptions) (EvalResult, error) {
	return evalInternal(ctx, code, opts, false)
}

// EvalAsync executes JavaScript supporting top-level async/await and Promise-returning
// globalThis.fdb.<fn> host bridges, draining the QuickJS microtask queue before returning JSON bytes.
func EvalAsync(ctx context.Context, code string, opts EvalOptions) ([]byte, error) {
	res, err := EvalAsyncDetailed(ctx, code, opts)
	if err != nil {
		return nil, err
	}
	return res.Output, nil
}

// EvalAsyncDetailed executes async/Promise JavaScript and returns Output, captured console Logs, and DurationMS.
func EvalAsyncDetailed(ctx context.Context, code string, opts EvalOptions) (EvalResult, error) {
	return evalInternal(ctx, code, opts, true)
}

func evalInternal(ctx context.Context, code string, opts EvalOptions, asyncMode bool) (res EvalResult, err error) {
	trimmedCode := strings.TrimSpace(code)
	if trimmedCode == "" {
		return EvalResult{}, ErrEmptyCode
	}
	maxCode := opts.MaxCodeBytes
	if maxCode <= 0 || maxCode > DefaultMaxCodeBytes {
		maxCode = DefaultMaxCodeBytes
	}
	if len(trimmedCode) > maxCode {
		return EvalResult{}, fmt.Errorf("%w: %d bytes > limit %d bytes", ErrCodeTooLarge, len(trimmedCode), maxCode)
	}

	if ctx == nil {
		ctx = context.Background()
	}

	// Optional shared memory admission (KindQJS = 32 MiB).
	if opts.Admission != nil {
		waitDur := opts.AcquireWait
		if waitDur <= 0 {
			waitDur = DefaultAcquireWait
		}
		acqCtx, acqCancel := context.WithTimeout(ctx, waitDur)
		lease, acqErr := opts.Admission.Acquire(acqCtx, memory.KindQJS, memory.DefaultWeightQJSMB)
		acqCancel()
		if acqErr != nil {
			return EvalResult{}, acqErr
		}
		defer lease.Release()
	}

	timeout := opts.Timeout
	if timeout <= 0 || timeout > DefaultMaxExecutionGas {
		timeout = DefaultMaxExecutionGas
	}

	memBytes := opts.MemoryBytes
	if memBytes <= 0 || memBytes > DefaultMemoryLimitBytes {
		memBytes = DefaultMemoryLimitBytes
	}
	stackBytes := opts.StackBytes
	if stackBytes <= 0 || stackBytes > DefaultStackLimitBytes {
		stackBytes = DefaultStackLimitBytes
	}
	maxLogBytes := opts.MaxLogBytes
	if maxLogBytes <= 0 || maxLogBytes > DefaultMaxLogBytes {
		maxLogBytes = DefaultMaxLogBytes
	}
	maxOutBytes := opts.MaxOutputBytes
	if maxOutBytes <= 0 || maxOutBytes > DefaultMaxOutputBytes {
		maxOutBytes = DefaultMaxOutputBytes
	}
	maxHostCalls := opts.MaxHostCalls
	if maxHostCalls <= 0 {
		maxHostCalls = DefaultMaxHostCalls
	}

	emptyDir, err := getIsolatedEmptyDir()
	if err != nil {
		return EvalResult{}, fmt.Errorf("qjs: prepare isolated dir: %w", err)
	}
	if err := Warmup(ctx); err != nil {
		return EvalResult{}, fmt.Errorf("qjs: warmup module: %w", err)
	}

	inputJSON := bytes.TrimSpace(opts.InputJSON)
	if len(inputJSON) == 0 {
		inputJSON = []byte("{}")
	} else if !json.Valid(inputJSON) {
		return EvalResult{}, fmt.Errorf("qjs: InputJSON is not valid JSON")
	}

	start := time.Now()
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	logs := &boundedLogWriter{limit: maxLogBytes}

	// Recover from wazero/qjs traps when CloseOnContextDone or linear memory OOM aborts mid-call.
	defer func() {
		if r := recover(); r != nil {
			rErr := fmt.Errorf("%v", r)
			res = EvalResult{
				Logs:       strings.TrimSpace(logs.String()),
				DurationMS: time.Since(start).Milliseconds(),
			}
			err = classifyError(execCtx, rErr)
		}
	}()

	maxExecSec := int(math.Ceil(timeout.Seconds()))
	if maxExecSec < 1 {
		maxExecSec = 1
	}

	rt, err := fastqjs.New(fastqjs.Option{
		CWD:                emptyDir,
		Context:            execCtx,
		CloseOnContextDone: true,
		MemoryLimit:        memBytes,
		MaxStackSize:       stackBytes,
		MaxExecutionTime:   maxExecSec,
		Stdout:             logs,
		Stderr:             logs,
	})
	if err != nil {
		return EvalResult{DurationMS: time.Since(start).Milliseconds()}, classifyError(execCtx, err)
	}
	defer safeCloseRuntime(rt)

	jsCtx := rt.Context()
	if err := installSandboxGlobalsAndBridges(execCtx, jsCtx, inputJSON, logs, opts.HostBridges, maxHostCalls, asyncMode); err != nil {
		return EvalResult{
			Logs:       strings.TrimSpace(logs.String()),
			DurationMS: time.Since(start).Milliseconds(),
		}, classifyError(execCtx, err)
	}

	var (
		rawStr  string
		evalErr error
	)
	if opts.WrapWorkflowDAG {
		wrapped := buildWorkflowCompatScript(trimmedCode)
		rawStr, evalErr = evalScriptToString(rt, "workflow_code.js", wrapped, false)
	} else if asyncMode {
		wrapped := buildAsyncEvalScript(trimmedCode)
		rawStr, evalErr = evalScriptToString(rt, "sandbox_async.js", wrapped, true)
	} else {
		wrapped := buildSyncEvalScript(trimmedCode)
		rawStr, evalErr = evalScriptToString(rt, "sandbox_sync.js", wrapped, false)
	}

	durMS := time.Since(start).Milliseconds()
	if evalErr != nil {
		return EvalResult{
			Logs:       strings.TrimSpace(logs.String()),
			DurationMS: durMS,
		}, classifyError(execCtx, evalErr)
	}

	normalized, normErr := normalizeOutputBytes(rawStr, maxOutBytes, opts.WrapWorkflowDAG)
	if normErr != nil {
		return EvalResult{
			Logs:       strings.TrimSpace(logs.String()),
			DurationMS: durMS,
		}, normErr
	}

	return EvalResult{
		Output:     json.RawMessage(normalized),
		Logs:       strings.TrimSpace(logs.String()),
		DurationMS: durMS,
	}, nil
}

func normalizeOutputBytes(rawStr string, maxOutBytes int, forceObject bool) ([]byte, error) {
	trimmed := strings.TrimSpace(rawStr)
	if len(trimmed) > maxOutBytes {
		return nil, fmt.Errorf("%w: %d bytes > limit %d bytes", ErrOutputTooLarge, len(trimmed), maxOutBytes)
	}
	if trimmed == "" || trimmed == "undefined" {
		if forceObject {
			trimmed = "{}"
		} else {
			trimmed = "null"
		}
	}
	if !json.Valid([]byte(trimmed)) {
		if forceObject {
			encoded, _ := json.Marshal(map[string]any{"result": trimmed})
			trimmed = string(encoded)
		} else {
			encoded, _ := json.Marshal(trimmed)
			trimmed = string(encoded)
		}
	}
	outBytes := bytes.TrimSpace([]byte(trimmed))
	if forceObject && (len(outBytes) == 0 || outBytes[0] != '{') {
		var parsed any
		_ = json.Unmarshal(outBytes, &parsed)
		wrappedObj, _ := json.Marshal(map[string]any{"result": parsed})
		outBytes = wrappedObj
	}
	if len(outBytes) > maxOutBytes {
		return nil, fmt.Errorf("%w: %d bytes > limit %d bytes", ErrOutputTooLarge, len(outBytes), maxOutBytes)
	}
	return outBytes, nil
}

func classifyError(execCtx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrTimeout) || errors.Is(err, ErrOOM) || errors.Is(err, ErrOutputTooLarge) || errors.Is(err, ErrHostCallLimit) {
		return err
	}
	msg := strings.ToLower(err.Error())
	if errors.Is(execCtx.Err(), context.DeadlineExceeded) ||
		strings.Contains(msg, "context deadline") ||
		strings.Contains(msg, "interrupted") ||
		strings.Contains(msg, "module closed with context") ||
		strings.Contains(msg, "execution time") {
		return fmt.Errorf("%w: %v", ErrTimeout, err)
	}
	if strings.Contains(msg, "out of memory") ||
		strings.Contains(msg, "memory limit") ||
		strings.Contains(msg, "cannot allocate") ||
		strings.Contains(msg, "allocation") ||
		strings.Contains(msg, "stack overflow") ||
		strings.Contains(msg, "maximum call stack") ||
		strings.Contains(msg, "string too long") {
		return fmt.Errorf("%w: %v", ErrOOM, err)
	}
	if strings.Contains(msg, "host bridge call limit exceeded") {
		return fmt.Errorf("%w: %v", ErrHostCallLimit, err)
	}
	return fmt.Errorf("qjs: %w", err)
}
