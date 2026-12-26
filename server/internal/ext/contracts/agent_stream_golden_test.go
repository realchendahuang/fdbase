package contracts

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

func resolveMobileContractsDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		candidate := filepath.Join(dir, "docs", "contracts", "mobile")
		if st, err := os.Stat(candidate); err == nil && st.IsDir() {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate docs/contracts/mobile from %s", dir)
		}
		dir = parent
	}
}

func decodeStrictJSON(t *testing.T, raw []byte, dst any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		t.Fatalf("strict JSON decode failed: %v\nraw=%s", err, string(raw))
	}
}

func assertJSONSemanticEqual(t *testing.T, label string, wantRaw, gotRaw []byte) {
	t.Helper()
	var wantVal, gotVal any
	if err := json.Unmarshal(wantRaw, &wantVal); err != nil {
		t.Fatalf("%s: unmarshal want: %v", label, err)
	}
	if err := json.Unmarshal(gotRaw, &gotVal); err != nil {
		t.Fatalf("%s: unmarshal got: %v", label, err)
	}
	if !reflect.DeepEqual(wantVal, gotVal) {
		t.Fatalf("%s: round-trip JSON drift\nwant=%s\ngot =%s", label, string(wantRaw), string(gotRaw))
	}
}

func TestAgentStreamWireGoldenVectors(t *testing.T) {
	contractsDir := resolveMobileContractsDir(t)
	raw, err := os.ReadFile(filepath.Join(contractsDir, "agent-stream-wire-golden.json"))
	if err != nil {
		t.Fatalf("read agent-stream-wire-golden.json: %v", err)
	}

	var golden struct {
		SchemaVersion             string   `json:"schema_version"`
		CanonicalEventTypes       []string `json:"canonical_event_types"`
		CanonicalTerminalReasons  []string `json:"canonical_terminal_reasons"`
		CanonicalSteerModes       []string `json:"canonical_steer_modes"`
		CanonicalCancelReasonSteer string  `json:"canonical_approval_cancel_reason_steer"`
		EnvelopeFrames            []struct {
			ID       string          `json:"id"`
			SSEEvent string          `json:"sse_event"`
			SSEID    string          `json:"sse_id"`
			Envelope json.RawMessage `json:"envelope"`
		} `json:"envelope_frames"`
		SteerVectors []struct {
			ID       string          `json:"id"`
			Request  json.RawMessage `json:"request"`
			Response json.RawMessage `json:"response"`
		} `json:"steer_vectors"`
		ClarifyVectors []struct {
			ID             string          `json:"id"`
			Question       json.RawMessage `json:"question"`
			AnswerRequest  json.RawMessage `json:"answer_request"`
			AnswerResponse json.RawMessage `json:"answer_response"`
		} `json:"clarify_vectors"`
		ImpactPreviewVectors []struct {
			ID      string          `json:"id"`
			Preview json.RawMessage `json:"preview"`
		} `json:"impact_preview_vectors"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("parse agent-stream-wire-golden.json: %v", err)
	}

	if golden.SchemaVersion != "fdbase.agent.stream.wire.golden/v1" {
		t.Fatalf("unexpected schema_version %q", golden.SchemaVersion)
	}

	wantEventTypes := []string{
		StreamEventThinkingDelta,
		StreamEventTextDelta,
		StreamEventToolStart,
		StreamEventToolUpdate,
		StreamEventToolEnd,
		StreamEventStatus,
		StreamEventContextCompacted,
		StreamEventSteerAccepted,
		StreamEventClarifyRequested,
		StreamEventClarifyAnswered,
		StreamEventApprovalRequested,
		StreamEventSubagentPromoted,
		StreamEventBufferGap,
		StreamEventRunTerminal,
	}
	if !slices.Equal(golden.CanonicalEventTypes, wantEventTypes) {
		t.Fatalf("canonical_event_types drift:\nwant=%v\ngot =%v", wantEventTypes, golden.CanonicalEventTypes)
	}

	wantTerminalReasons := []string{
		TerminalReasonCompleted,
		TerminalReasonAborted,
		TerminalReasonError,
		TerminalReasonReset,
	}
	if !slices.Equal(golden.CanonicalTerminalReasons, wantTerminalReasons) {
		t.Fatalf("canonical_terminal_reasons drift:\nwant=%v\ngot =%v", wantTerminalReasons, golden.CanonicalTerminalReasons)
	}

	wantSteerModes := []string{
		SteerModeInterrupt,
		SteerModeAppend,
		SteerModePromoteSubagent,
	}
	if !slices.Equal(golden.CanonicalSteerModes, wantSteerModes) {
		t.Fatalf("canonical_steer_modes drift:\nwant=%v\ngot =%v", wantSteerModes, golden.CanonicalSteerModes)
	}
	if golden.CanonicalCancelReasonSteer != ApprovalCancelReasonSteer {
		t.Fatalf("canonical_approval_cancel_reason_steer = %q, want %q", golden.CanonicalCancelReasonSteer, ApprovalCancelReasonSteer)
	}

	if len(golden.EnvelopeFrames) < 20 {
		t.Fatalf("expected >= 20 envelope_frames, got %d", len(golden.EnvelopeFrames))
	}

	seenEvents := make(map[string]bool)
	seenTerminalReasons := make(map[string]bool)
	var sawBufferGap, sawCASTruncated, sawCancelledBySteer, sawSubagentPromoted bool

	for _, f := range golden.EnvelopeFrames {
		t.Run("frame/"+f.ID, func(t *testing.T) {
			var env AgentStreamEnvelope
			decodeStrictJSON(t, f.Envelope, &env)

			if env.RunID == "" {
				t.Fatalf("frame %s missing run_id", f.ID)
			}
			if env.Timestamp.IsZero() {
				t.Fatalf("frame %s missing timestamp", f.ID)
			}
			if f.SSEEvent != env.Type {
				t.Fatalf("frame %s sse_event=%q != envelope.type=%q", f.ID, f.SSEEvent, env.Type)
			}
			if !slices.Contains(wantEventTypes, env.Type) {
				t.Fatalf("frame %s has non-canonical event type %q", f.ID, env.Type)
			}
			if env.Seq > 0 && f.SSEID != strconv.FormatInt(env.Seq, 10) {
				t.Fatalf("frame %s sse_id=%q != seq=%d", f.ID, f.SSEID, env.Seq)
			}
			if env.Seq == 0 && f.SSEID != "" {
				t.Fatalf("frame %s seq=0 must omit sse_id, got %q", f.ID, f.SSEID)
			}

			reEncoded, err := json.Marshal(env)
			if err != nil {
				t.Fatalf("marshal frame %s: %v", f.ID, err)
			}
			assertJSONSemanticEqual(t, f.ID, f.Envelope, reEncoded)

			seenEvents[env.Type] = true

			switch env.Type {
			case StreamEventRunTerminal:
				if !slices.Contains(wantTerminalReasons, env.Reason) {
					t.Fatalf("frame %s invalid terminal reason %q", f.ID, env.Reason)
				}
				seenTerminalReasons[env.Reason] = true
			case StreamEventBufferGap:
				sawBufferGap = true
				var body map[string]any
				if err := json.Unmarshal(env.Payload, &body); err != nil {
					t.Fatalf("frame %s payload: %v", f.ID, err)
				}
				if body["recovery_action"] != "run.snapshot" {
					t.Fatalf("buffer.gap frame %s must instruct run.snapshot recovery, got %v", f.ID, body["recovery_action"])
				}
			case StreamEventClarifyRequested:
				var q ClarifyQuestion
				decodeStrictJSON(t, env.Payload, &q)
				if q.QuestionID == "" || len(q.Items) == 0 {
					t.Fatalf("clarify.requested frame %s incomplete question: %+v", f.ID, q)
				}
			case StreamEventApprovalRequested:
				var body struct {
					ApprovalID    string               `json:"approval_id"`
					Status        string               `json:"status"`
					ImpactPreview *ActionImpactPreview `json:"impact_preview"`
				}
				decodeStrictJSON(t, env.Payload, &body)
				if body.ApprovalID == "" || body.ImpactPreview == nil || !body.ImpactPreview.Valid {
					t.Fatalf("approval.requested frame %s invalid payload: %+v", f.ID, body)
				}
			case StreamEventSteerAccepted:
				if strings.Contains(string(env.Payload), ApprovalCancelReasonSteer) {
					sawCancelledBySteer = true
				}
			case StreamEventSubagentPromoted:
				sawSubagentPromoted = true
			case StreamEventToolEnd:
				if env.Truncated {
					var body struct {
						Truncated     bool   `json:"truncated"`
						OriginalBytes int    `json:"original_bytes"`
						BlobRef       string `json:"blob_ref"`
						Preview       string `json:"preview"`
					}
					decodeStrictJSON(t, env.Payload, &body)
					if !body.Truncated || body.OriginalBytes <= 32*1024 || !strings.HasPrefix(body.BlobRef, "blobs/") || body.Preview == "" {
						t.Fatalf("truncated tool.end frame %s invalid CAS preview: %+v", f.ID, body)
					}
					sawCASTruncated = true
				}
			}
		})
	}

	for _, evType := range wantEventTypes {
		if !seenEvents[evType] {
			t.Errorf("canonical event type %q not covered in agent-stream-wire-golden.json", evType)
		}
	}
	for _, reason := range wantTerminalReasons {
		if !seenTerminalReasons[reason] {
			t.Errorf("canonical terminal reason %q not covered in agent-stream-wire-golden.json", reason)
		}
	}
	if !sawBufferGap || !sawCASTruncated || !sawCancelledBySteer || !sawSubagentPromoted {
		t.Fatalf("missing critical wire coverage: bufferGap=%v casTruncated=%v cancelledBySteer=%v subagentPromoted=%v",
			sawBufferGap, sawCASTruncated, sawCancelledBySteer, sawSubagentPromoted)
	}

	if len(golden.SteerVectors) < 4 {
		t.Fatalf("expected >= 4 steer_vectors, got %d", len(golden.SteerVectors))
	}
	for _, sv := range golden.SteerVectors {
		t.Run("steer/"+sv.ID, func(t *testing.T) {
			var req SteerRunRequest
			var resp SteerRunResponse
			decodeStrictJSON(t, sv.Request, &req)
			decodeStrictJSON(t, sv.Response, &resp)
			if !slices.Contains(wantSteerModes, req.Mode) {
				t.Fatalf("steer %s non-canonical mode %q", sv.ID, req.Mode)
			}
			reqOut, err := json.Marshal(req)
			if err != nil {
				t.Fatalf("marshal steer req: %v", err)
			}
			respOut, err := json.Marshal(resp)
			if err != nil {
				t.Fatalf("marshal steer resp: %v", err)
			}
			assertJSONSemanticEqual(t, sv.ID+"/request", sv.Request, reqOut)
			assertJSONSemanticEqual(t, sv.ID+"/response", sv.Response, respOut)
		})
	}

	if len(golden.ClarifyVectors) < 2 {
		t.Fatalf("expected >= 2 clarify_vectors, got %d", len(golden.ClarifyVectors))
	}
	for _, cv := range golden.ClarifyVectors {
		t.Run("clarify/"+cv.ID, func(t *testing.T) {
			var q ClarifyQuestion
			var aReq ClarifyAnswerRequest
			var aResp ClarifyAnswerResponse
			decodeStrictJSON(t, cv.Question, &q)
			decodeStrictJSON(t, cv.AnswerRequest, &aReq)
			decodeStrictJSON(t, cv.AnswerResponse, &aResp)

			qOut, err := json.Marshal(q)
			if err != nil {
				t.Fatalf("marshal clarify question: %v", err)
			}
			reqOut, err := json.Marshal(aReq)
			if err != nil {
				t.Fatalf("marshal clarify answer req: %v", err)
			}
			respOut, err := json.Marshal(aResp)
			if err != nil {
				t.Fatalf("marshal clarify answer resp: %v", err)
			}
			assertJSONSemanticEqual(t, cv.ID+"/question", cv.Question, qOut)
			assertJSONSemanticEqual(t, cv.ID+"/answer_request", cv.AnswerRequest, reqOut)
			assertJSONSemanticEqual(t, cv.ID+"/answer_response", cv.AnswerResponse, respOut)
		})
	}

	if len(golden.ImpactPreviewVectors) < 2 {
		t.Fatalf("expected >= 2 impact_preview_vectors, got %d", len(golden.ImpactPreviewVectors))
	}
	for _, iv := range golden.ImpactPreviewVectors {
		t.Run("impact/"+iv.ID, func(t *testing.T) {
			var preview ActionImpactPreview
			decodeStrictJSON(t, iv.Preview, &preview)
			out, err := json.Marshal(preview)
			if err != nil {
				t.Fatalf("marshal impact preview: %v", err)
			}
			assertJSONSemanticEqual(t, iv.ID, iv.Preview, out)
		})
	}
}

func TestToneIRGoldenVectorsParity(t *testing.T) {
	contractsDir := resolveMobileContractsDir(t)
	raw, err := os.ReadFile(filepath.Join(contractsDir, "tone-ir-golden.json"))
	if err != nil {
		t.Fatalf("read tone-ir-golden.json: %v", err)
	}

	var golden struct {
		StandardToneBlockTypes []string `json:"standard_tone_block_types"`
		StandardToneChartTypes []string `json:"standard_tone_chart_types"`
		GoldenDocuments        []struct {
			Name          string          `json:"name"`
			ExpectedValid bool            `json:"expectedValid"`
			Doc           json.RawMessage `json:"doc"`
		} `json:"golden_documents"`
		NegativeCases []struct {
			Name                  string          `json:"name"`
			ExpectedValid         bool            `json:"expectedValid"`
			ExpectedErrorContains string          `json:"expectedErrorContains"`
			Doc                   json.RawMessage `json:"doc"`
		} `json:"negative_validation_cases"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("parse tone-ir-golden.json: %v", err)
	}

	if !slices.Equal(golden.StandardToneBlockTypes, extsdk.StandardToneBlockTypes()) {
		t.Fatalf("standard_tone_block_types drift:\ngolden=%v\nextsdk=%v",
			golden.StandardToneBlockTypes, extsdk.StandardToneBlockTypes())
	}
	if !slices.Equal(golden.StandardToneChartTypes, extsdk.StandardToneChartTypes()) {
		t.Fatalf("standard_tone_chart_types drift:\ngolden=%v\nextsdk=%v",
			golden.StandardToneChartTypes, extsdk.StandardToneChartTypes())
	}

	found := map[string]bool{}
	for _, gd := range golden.GoldenDocuments {
		found[gd.Name] = true
		t.Run("positive/"+gd.Name, func(t *testing.T) {
			count, err := extsdk.ValidateToneIRDocument(gd.Doc)
			if gd.ExpectedValid {
				if err != nil {
					t.Fatalf("ValidateToneIRDocument(%s) failed: %v", gd.Name, err)
				}
				if count <= 0 {
					t.Fatalf("ValidateToneIRDocument(%s) returned count=%d, want > 0", gd.Name, count)
				}
			} else if err == nil {
				t.Fatalf("ValidateToneIRDocument(%s) expected error, got nil", gd.Name)
			}
		})
	}

	for _, required := range []string{"clarify_form", "ontology_impact_card"} {
		if !found[required] {
			t.Fatalf("tone-ir-golden.json missing required Tone IR v2 mobile fallback card %q", required)
		}
	}

	for _, nc := range golden.NegativeCases {
		t.Run("negative/"+nc.Name, func(t *testing.T) {
			_, err := extsdk.ValidateToneIRDocument(nc.Doc)
			if err == nil {
				t.Fatalf("negative case %s unexpectedly passed validation", nc.Name)
			}
			if nc.ExpectedErrorContains != "" && !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(nc.ExpectedErrorContains)) {
				t.Fatalf("negative case %s error %q does not contain %q", nc.Name, err.Error(), nc.ExpectedErrorContains)
			}
		})
	}
}

func TestThreadStateLedgerGoldenSchemaIntegrity(t *testing.T) {
	contractsDir := resolveMobileContractsDir(t)
	raw, err := os.ReadFile(filepath.Join(contractsDir, "thread-state-ledger-golden.json"))
	if err != nil {
		t.Fatalf("read thread-state-ledger-golden.json: %v", err)
	}

	var golden struct {
		SchemaVersion string `json:"schema_version"`
		Constants     struct {
			LedgerMaxEntries        int    `json:"ledger_max_entries"`
			VanishGuardWindowMs     int    `json:"vanish_guard_window_ms"`
			PendingReplacementTTLMs int    `json:"pending_replacement_ttl_ms"`
			ToolPartKeySeparator    string `json:"tool_part_key_separator"`
		} `json:"constants"`
		TruthTableCases      []json.RawMessage `json:"truth_table_cases"`
		EntryFetchCases      []json.RawMessage `json:"entry_fetch_cases"`
		SendKeyCases         []json.RawMessage `json:"send_key_cases"`
		ToolPartKeyCases     []json.RawMessage `json:"tool_part_key_cases"`
		GeneratingEventCases []json.RawMessage `json:"generating_event_cases"`
		Scenarios            []struct {
			ID        string `json:"id"`
			Invariant string `json:"invariant"`
		} `json:"scenarios"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("parse thread-state-ledger-golden.json: %v", err)
	}

	if golden.SchemaVersion != "fdbase.ledger.golden/v1" {
		t.Fatalf("unexpected schema_version %q", golden.SchemaVersion)
	}
	if golden.Constants.LedgerMaxEntries != 1000 || golden.Constants.VanishGuardWindowMs != 600000 || golden.Constants.PendingReplacementTTLMs != 300000 {
		t.Fatalf("unexpected constants: %+v", golden.Constants)
	}
	if len(golden.TruthTableCases) != 8 {
		t.Fatalf("expected all 8 truth_table_cases, got %d", len(golden.TruthTableCases))
	}
	if len(golden.Scenarios) < 20 {
		t.Fatalf("expected >= 20 ledger scenarios, got %d", len(golden.Scenarios))
	}
	invariants := map[string]bool{}
	for _, sc := range golden.Scenarios {
		invariants[sc.Invariant] = true
	}
	for _, reqInv := range []string{"L-02", "L-03", "L-04", "L-05", "L-06", "L-07", "L-08", "L-09", "L-10", "L-11"} {
		if !invariants[reqInv] {
			t.Errorf("thread-state-ledger-golden.json missing scenario coverage for %s", reqInv)
		}
	}
}
