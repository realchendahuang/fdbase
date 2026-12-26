package workflows

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	platformqjs "github.com/fdbase/fdbase/server/internal/platform/qjs"
)

const (
	// DefaultJSSandboxMemoryBytes caps QuickJS Wasm heap memory at 32 MiB.
	DefaultJSSandboxMemoryBytes = platformqjs.DefaultMemoryLimitBytes
	// DefaultJSSandboxStackBytes caps QuickJS Wasm JS stack at 1 MiB.
	DefaultJSSandboxStackBytes = platformqjs.DefaultStackLimitBytes
	// DefaultJSSandboxTimeout is the default hard wall-clock deadline for Code nodes.
	DefaultJSSandboxTimeout = 3 * time.Second
	// MaxJSSandboxTimeout caps user-configured Code node timeouts.
	MaxJSSandboxTimeout = platformqjs.DefaultMaxExecutionGas
	// maxJSSandboxCodeBytes caps script source size at 128 KiB.
	maxJSSandboxCodeBytes = platformqjs.DefaultMaxCodeBytes
	// maxJSSandboxLogBytes caps captured console output at 64 KiB.
	maxJSSandboxLogBytes = platformqjs.DefaultMaxLogBytes
	// MaxJSSandboxOutputBytes caps JSON output returned from a Code node at 256 KiB to protect PG WAL.
	MaxJSSandboxOutputBytes = platformqjs.DefaultMaxOutputBytes
)

// JSSandboxRequest defines inputs and resource limits for a sandboxed QuickJS Wasm execution.
type JSSandboxRequest struct {
	Code             string         `json:"code"`
	Input            map[string]any `json:"input,omitempty"`
	Timeout          time.Duration  `json:"-"`
	MemoryLimitBytes int            `json:"-"`
	MaxOutputBytes   int            `json:"-"`
}

// JSSandboxOptions aliases JSSandboxRequest for backwards-compatible caller ergonomics.
type JSSandboxOptions = JSSandboxRequest

// JSSandboxResult holds the JSON-serialized output and captured bounded logs of a Code node.
type JSSandboxResult struct {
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

// RunJSCode executes untrusted JavaScript inside the shared Layer 0 pure-Go (CGO_ENABLED=0)
// wazero + QuickJS-NG WebAssembly runtime (`internal/platform/qjs`) with strict memory (<= 32 MiB),
// stack (1 MiB), isolated 0500 empty WASI directory, and context-deadline termination guarantees.
//
// Supported user script styles:
//  1. Defining `function main(input) { return { ... }; }` (invoked automatically with `input`).
//  2. Inline body with `return ...` referencing `input`, `nodes`, `trigger`, `vars`, `item`, `index`.
func RunJSCode(ctx context.Context, req JSSandboxRequest) (JSSandboxResult, error) {
	code := strings.TrimSpace(req.Code)
	if code == "" {
		return JSSandboxResult{}, fmt.Errorf("%w: code is required", ErrInvalidInput)
	}
	if len(code) > maxJSSandboxCodeBytes {
		return JSSandboxResult{}, fmt.Errorf("%w: code exceeds maximum size (%d bytes)", ErrInvalidInput, maxJSSandboxCodeBytes)
	}

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = DefaultJSSandboxTimeout
	}
	if timeout > MaxJSSandboxTimeout {
		timeout = MaxJSSandboxTimeout
	}

	memLimit := req.MemoryLimitBytes
	if memLimit <= 0 || memLimit > DefaultJSSandboxMemoryBytes {
		memLimit = DefaultJSSandboxMemoryBytes
	}

	maxOutBytes := req.MaxOutputBytes
	if maxOutBytes <= 0 || maxOutBytes > MaxJSSandboxOutputBytes {
		maxOutBytes = MaxJSSandboxOutputBytes
	}

	inputMap := req.Input
	if inputMap == nil {
		inputMap = map[string]any{}
	}
	inputJSON, err := json.Marshal(inputMap)
	if err != nil {
		return JSSandboxResult{}, fmt.Errorf("workflows sandbox: marshal input: %w", err)
	}

	res, evalErr := platformqjs.EvalSyncDetailed(ctx, code, platformqjs.EvalOptions{
		Timeout:         timeout,
		MemoryBytes:     memLimit,
		StackBytes:      DefaultJSSandboxStackBytes,
		MaxCodeBytes:    maxJSSandboxCodeBytes,
		MaxLogBytes:     maxJSSandboxLogBytes,
		MaxOutputBytes:  maxOutBytes,
		InputJSON:       inputJSON,
		WrapWorkflowDAG: true,
	})
	out := JSSandboxResult{
		Output:     res.Output,
		Logs:       res.Logs,
		DurationMS: res.DurationMS,
	}
	if evalErr != nil {
		return out, mapPlatformQJSError(evalErr)
	}
	return out, nil
}

func mapPlatformQJSError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, platformqjs.ErrTimeout):
		return fmt.Errorf("%w: %v", ErrSandboxTimeout, err)
	case errors.Is(err, platformqjs.ErrOOM):
		return fmt.Errorf("%w: %v", ErrSandboxOOM, err)
	case errors.Is(err, platformqjs.ErrOutputTooLarge):
		return fmt.Errorf("%w: %v", ErrSandboxOutputTooLarge, err)
	default:
		return fmt.Errorf("workflows sandbox: %w", err)
	}
}
