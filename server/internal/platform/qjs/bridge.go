package qjs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	fastqjs "github.com/fastschema/qjs"
)

var validBridgeNameRE = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

var forbiddenBridgeNames = map[string]bool{
	"__proto__":          true,
	"constructor":        true,
	"prototype":          true,
	"eval":               true,
	"Function":           true,
	"fetch":              true,
	"XMLHttpRequest":     true,
	"WebSocket":          true,
	"process":            true,
	"require":            true,
	"fs":                 true,
	"child_process":      true,
	"Deno":               true,
	"Bun":                true,
}

func installSandboxGlobalsAndBridges(
	execCtx context.Context,
	jsCtx *fastqjs.Context,
	inputJSON []byte,
	logs *boundedLogWriter,
	bridges map[string]HostBridgeFunc,
	maxHostCalls int,
	asyncMode bool,
) error {
	global := jsCtx.Global()
	global.SetPropertyStr("__fdbase_input_json__", jsCtx.NewString(string(inputJSON)))

	// Console capture hook -> boundedLogWriter.
	jsCtx.SetFunc("__fdbase_log__", func(this *fastqjs.This) (*fastqjs.Value, error) {
		args := this.Args()
		parts := make([]string, 0, len(args))
		for _, a := range args {
			parts = append(parts, a.String())
		}
		_, _ = logs.Write([]byte(strings.Join(parts, " ") + "\n"))
		return this.Context().NewUndefined(), nil
	})

	// Validate bridge names deterministically and prevent escape primitives.
	bridgeNames := make([]string, 0, len(bridges))
	for name, fn := range bridges {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" || fn == nil {
			continue
		}
		if !validBridgeNameRE.MatchString(trimmed) || forbiddenBridgeNames[trimmed] {
			return fmt.Errorf("invalid or forbidden host bridge name %q", name)
		}
		bridgeNames = append(bridgeNames, trimmed)
	}
	sort.Strings(bridgeNames)

	var hostCallCount int
	jsCtx.SetFunc("__fdbase_host_call__", func(this *fastqjs.This) (*fastqjs.Value, error) {
		if err := execCtx.Err(); err != nil {
			return nil, err
		}
		hostCallCount++
		if maxHostCalls > 0 && hostCallCount > maxHostCalls {
			return nil, fmt.Errorf("%w: %d > %d", ErrHostCallLimit, hostCallCount, maxHostCalls)
		}
		args := this.Args()
		if len(args) < 2 {
			return nil, fmt.Errorf("missing bridge name or arguments payload")
		}
		fnName := strings.TrimSpace(args[0].String())
		rawArgs := []byte(args[1].String())
		fn, ok := bridges[fnName]
		if !ok || fn == nil {
			return nil, fmt.Errorf("unknown host bridge %q", fnName)
		}
		if len(rawArgs) == 0 {
			rawArgs = []byte("[]")
		} else if !json.Valid(rawArgs) {
			return nil, fmt.Errorf("bridge %q received invalid JSON arguments", fnName)
		}
		outBytes, callErr := fn(execCtx, rawArgs)
		if callErr != nil {
			return nil, callErr
		}
		trimmedOut := bytes.TrimSpace(outBytes)
		if len(trimmedOut) == 0 {
			trimmedOut = []byte("null")
		} else if !json.Valid(trimmedOut) {
			return nil, fmt.Errorf("bridge %q returned invalid JSON", fnName)
		}
		return this.Context().NewString(string(trimmedOut)), nil
	})

	namesJSON, _ := json.Marshal(bridgeNames)
	asyncLit := "false"
	if asyncMode {
		asyncLit = "true"
	}

	// Install hardened sandbox prelude:
	//  - Scrub escape surfaces (fetch, WebSocket, process, require, fs, eval/Function tampering of globalThis.fdb)
	//  - Deep-freeze globalThis.__input
	//  - Mount non-configurable, non-writable Object.freeze(globalThis.fdb)
	prelude := fmt.Sprintf(`
(function() {
  "use strict";
  const __deepFreeze = function(obj) {
    if (obj === null || typeof obj !== "object") {
      return obj;
    }
    Object.freeze(obj);
    for (const key of Object.keys(obj)) {
      const val = obj[key];
      if (val !== null && typeof val === "object" && !Object.isFrozen(val)) {
        __deepFreeze(val);
      }
    }
    return obj;
  };

  for (const forbidden of ["fetch", "XMLHttpRequest", "WebSocket", "process", "require", "fs", "Deno", "Bun"]) {
    try {
      delete globalThis[forbidden];
    } catch (_) {}
    try {
      Object.defineProperty(globalThis, forbidden, {
        value: undefined,
        writable: false,
        configurable: false,
        enumerable: false,
      });
    } catch (_) {}
  }

  const __console = Object.freeze({
    log: (...a) => __fdbase_log__(...a.map(x => typeof x === "string" ? x : JSON.stringify(x))),
    info: (...a) => __fdbase_log__(...a.map(x => typeof x === "string" ? x : JSON.stringify(x))),
    warn: (...a) => __fdbase_log__(...a.map(x => typeof x === "string" ? x : JSON.stringify(x))),
    error: (...a) => __fdbase_log__(...a.map(x => typeof x === "string" ? x : JSON.stringify(x))),
  });
  Object.defineProperty(globalThis, "console", {
    value: __console,
    writable: false,
    configurable: false,
    enumerable: true,
  });

  const __parsedInput = __deepFreeze(JSON.parse(__fdbase_input_json__ || "{}"));
  Object.defineProperty(globalThis, "__input", {
    value: __parsedInput,
    writable: false,
    configurable: false,
    enumerable: false,
  });

  const __rawHostCall = __fdbase_host_call__;
  try { delete globalThis.__fdbase_host_call__; } catch (_) {}

  const __bridgeNames = %s;
  const __isAsync = %s;
  const __fdb = Object.create(null);
  for (const name of __bridgeNames) {
    const fn = __isAsync
      ? function(...callArgs) {
          return Promise.resolve().then(() => {
            const payload = JSON.stringify(callArgs === undefined ? [] : callArgs);
            const rawRes = __rawHostCall(name, payload);
            return JSON.parse(rawRes);
          });
        }
      : function(...callArgs) {
          const payload = JSON.stringify(callArgs === undefined ? [] : callArgs);
          const rawRes = __rawHostCall(name, payload);
          return JSON.parse(rawRes);
        };
    Object.freeze(fn);
    Object.defineProperty(__fdb, name, {
      value: fn,
      writable: false,
      configurable: false,
      enumerable: true,
    });
  }
  Object.freeze(__fdb);
  Object.defineProperty(globalThis, "fdb", {
    value: __fdb,
    writable: false,
    configurable: false,
    enumerable: true,
  });
})();
`, string(namesJSON), asyncLit)

	val, err := jsCtx.Eval("sandbox_prelude.js", fastqjs.Code(prelude))
	if err != nil {
		return err
	}
	safeFreeValue(val)
	return nil
}

func evalScriptToString(rt *fastqjs.Runtime, filename, wrappedCode string, awaitPromise bool) (string, error) {
	opts := []fastqjs.EvalOptionFunc{fastqjs.Code(wrappedCode)}
	if awaitPromise {
		opts = append(opts, fastqjs.FlagAsync())
	}
	val, err := rt.Eval(filename, opts...)
	if err != nil {
		return "", err
	}
	defer safeFreeValue(val)

	// If val is still a Promise object (when FlagAsync isn't used or nested promise resolves),
	// await it safely via qjs Value.Await() if needed.
	if val != nil && val.IsPromise() {
		resolved, aErr := val.Await()
		if aErr != nil {
			return "", aErr
		}
		// Note: Await returns a resolved Value view; guard Free against double-free panic.
		if resolved != nil && resolved != val {
			defer safeFreeValue(resolved)
			return resolved.String(), nil
		}
	}
	if val == nil {
		return "", nil
	}
	return val.String(), nil
}

func safeFreeValue(v *fastqjs.Value) {
	if v == nil {
		return
	}
	defer func() { _ = recover() }()
	v.Free()
}

func buildSyncEvalScript(userCode string) string {
	return `
(function() {
  "use strict";
  const input = globalThis.__input;
  const fdb = globalThis.fdb;
  const __fn = function(input, fdb, console) {
` + userCode + `
    if (typeof main === "function") {
      return main(input);
    }
    return undefined;
  };
  const __res = __fn(input, fdb, globalThis.console);
  if (__res === undefined) {
    return "null";
  }
  const __enc = JSON.stringify(__res);
  return __enc === undefined ? "null" : __enc;
})();
`
}

func buildAsyncEvalScript(userCode string) string {
	return `
(async function() {
  "use strict";
  const input = globalThis.__input;
  const fdb = globalThis.fdb;
  const __fn = async function(input, fdb, console) {
` + userCode + `
    if (typeof main === "function") {
      return await main(input);
    }
    return undefined;
  };
  const __res = await __fn(input, fdb, globalThis.console);
  if (__res === undefined) {
    return "null";
  }
  const __enc = JSON.stringify(__res);
  return __enc === undefined ? "null" : __enc;
})()
`
}

func buildWorkflowCompatScript(userCode string) string {
	return `
(function() {
  "use strict";
  const console = {
    log: (...a) => __fdbase_log__(...a),
    info: (...a) => __fdbase_log__(...a),
    warn: (...a) => __fdbase_log__(...a),
    error: (...a) => __fdbase_log__(...a),
  };
  const input = JSON.parse(__fdbase_input_json__ || "{}");
  const nodes = input.nodes || {};
  const steps = nodes;
  const trigger = input.trigger || {};
  const vars = input.vars || {};
  const item = input.item;
  const index = input.index || 0;
  const env = input.env || {};

  const __runUser = function(input, nodes, steps, trigger, vars, item, index, env, console) {
` + userCode + `
    if (typeof main === "function") {
      return main(input);
    }
    return undefined;
  };

  const __res = __runUser(input, nodes, steps, trigger, vars, item, index, env, console);
  if (__res === undefined) {
    return "{}";
  }
  const __enc = JSON.stringify(__res);
  return __enc === undefined ? "{}" : __enc;
})();
`
}
