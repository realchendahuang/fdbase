# FDBase Mobile Shared Contracts (SSOT)

This directory is the upstream Single Source of Truth (SSOT) for shared contracts consumed by both pure-native mobile client repositories:

- **iOS (Swift 6 + SwiftUI)**: [`github.com/fdbase/ios`](https://github.com/fdbase/ios)
- **Android (Kotlin 2 + Jetpack Compose)**: [`github.com/fdbase/android`](https://github.com/fdbase/android)

## Contract Files

| File | Purpose |
| :--- | :--- |
| [`MOBILE_PLUGIN_PROTOCOL.md`](MOBILE_PLUGIN_PROTOCOL.md) | Unified cross-repo mobile external plugin & L2 Agent stream protocol (`render_tier`/`render_mode` derivation, `tone_ir_endpoint` security contract, `mobile_fallback` matrix, L2 `/events`·`/steer`·`/clarify`, `ToneIRCallbacks`, and `org.mode` behavior). |
| [`tone-tokens.json`](tone-tokens.json) | Tone UI v1.3 design token source for deterministic native code generation (`ToneTokens.swift` / `ToneTokens.kt`). |
| [`tone-ir-golden.json`](tone-ir-golden.json) | L1 Tone IR v1/v2 14-block / 9-chart cross-client conformance test vectors, including Tone IR v2 `clarify_form` and `ontology_impact_card` mobile native fallback cards. |
| [`diagnostics-redaction-golden.json`](diagnostics-redaction-golden.json) | Native crash/feedback/telemetry PII & secret redaction golden test vectors. |
| [`thread-state-ledger-golden.json`](thread-state-ledger-golden.json) | Cross-platform `ThreadStateLedger` Golden test vectors (`L-01` ~ `L-12`: 8-row `decideSnapshotApplication` truth table, stale snapshot retention, tombstones, in-place anchor recovery, `slotId` replacement, `SendKey` claim parity, `buildToolPartKey`, `reason: "reset"` guard, `VanishGuard`, and `1000`-entry FIFO bound). |
| [`agent-stream-wire-golden.json`](agent-stream-wire-golden.json) | L2 `GET /api/v1/agent/runs/{run_id}/events` canonical `AgentStreamEnvelope` wire frames (21 frames covering all 14 event types + 4 terminal reasons + `buffer.gap` → `run.snapshot` + `> 32 KiB` CAS truncation), `/steer`, `/clarify/{question_id}`, and `ActionImpactPreview` Golden JSON vectors. |

## Upstream Lock Mechanism (`contracts/upstream-lock.json`)

Per [DECISIONS.md #34](../../DECISIONS.md), each standalone mobile repository mirrors all JSON contract artifacts under its local `contracts/` directory and pins the exact `fdbase/fdbase` `main` commit SHA and SHA-256 digests in `contracts/upstream-lock.json`.

| Upstream Path (`fdbase/fdbase`) | Mobile Mirror Path | Verification Command |
| :--- | :--- | :--- |
| `docs/contracts/mobile/tone-tokens.json` | `contracts/tone-tokens.json` | `shasum -a 256` matches `upstream-lock.json` |
| `docs/contracts/mobile/tone-ir-golden.json` | `contracts/tone-ir-golden.json` | `shasum -a 256` + Go `extsdk.ValidateToneIRDocument` |
| `docs/contracts/mobile/diagnostics-redaction-golden.json` | `contracts/diagnostics-redaction-golden.json` | `shasum -a 256` matches `upstream-lock.json` |
| `docs/contracts/mobile/thread-state-ledger-golden.json` | `contracts/thread-state-ledger-golden.json` | `shasum -a 256` + Web/iOS/Android Ledger Runner |
| `docs/contracts/mobile/agent-stream-wire-golden.json` | `contracts/agent-stream-wire-golden.json` | `shasum -a 256` + Go `internal/ext/contracts` Golden test |

Local and CI checks in `fdbase/fdbase` (`server/internal/ext/contracts/agent_stream_golden_test.go` and `web/src/__tests__/thread-state-ledger-golden.test.ts`) verify zero schema drift before merge; downstream `fdbase/ios` and `fdbase/android` CI gates verify zero digest drift against `contracts/upstream-lock.json`.
