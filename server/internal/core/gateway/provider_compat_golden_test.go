package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestReasoningEffortMapping(t *testing.T) {
	t.Run("OpenAI 8-tier mapping and xhigh fallback", func(t *testing.T) {
		if m := MapReasoningEffortForProtocol(ProtocolOpenAI, "o3", ReasoningEffortNone, false, 0); m != nil {
			t.Fatalf("expected nil for none, got %v", m)
		}
		if m := MapReasoningEffortForProtocol(ProtocolOpenAI, "o3", ReasoningEffortMinimal, false, 0); m["reasoning_effort"] != "low" {
			t.Fatalf("expected low for minimal, got %v", m)
		}
		if m := MapReasoningEffortForProtocol(ProtocolOpenAI, "o3", ReasoningEffortMedium, false, 0); m["reasoning_effort"] != "medium" {
			t.Fatalf("expected medium, got %v", m)
		}
		if m := MapReasoningEffortForProtocol(ProtocolOpenAI, "o3", ReasoningEffortXHigh, false, 0); m["reasoning_effort"] != "high" {
			t.Fatalf("expected o3 xhigh fallback to high, got %v", m)
		}
		if m := MapReasoningEffortForProtocol(ProtocolOpenAI, "gpt-5", ReasoningEffortXHigh, false, 0); m["reasoning_effort"] != "xhigh" {
			t.Fatalf("expected gpt-5 xhigh, got %v", m)
		}
		if m := MapReasoningEffortForProtocol(ProtocolOpenAI, "gpt-5", ReasoningEffortMax, false, 0); m["reasoning_effort"] != "xhigh" {
			t.Fatalf("expected gpt-5 max->xhigh, got %v", m)
		}
	})

	t.Run("Anthropic 4.6+ adaptive vs legacy budget", func(t *testing.T) {
		adaptive := MapReasoningEffortForProtocol(ProtocolAnthropic, "claude-opus-4-6", ReasoningEffortHigh, false, 16384)
		thinking, _ := adaptive["thinking"].(map[string]any)
		outCfg, _ := adaptive["output_config"].(map[string]any)
		if thinking["type"] != "adaptive" || outCfg["effort"] != "high" {
			t.Fatalf("expected adaptive+high for claude-opus-4-6, got %v", adaptive)
		}

		legacy := MapReasoningEffortForProtocol(ProtocolAnthropic, "claude-3-7-sonnet", ReasoningEffortMedium, false, 16384)
		lThink, _ := legacy["thinking"].(map[string]any)
		if lThink["type"] != "enabled" || lThink["budget_tokens"] != 8192 {
			t.Fatalf("expected enabled+8192 for claude-3-7-sonnet, got %v", legacy)
		}
	})

	t.Run("Gemini 3+ thinkingLevel vs 2.5 thinkingBudget", func(t *testing.T) {
		g3 := MapReasoningEffortForProtocol(ProtocolGemini, "gemini-3-pro", ReasoningEffortHigh, false, 0)
		tc3, _ := g3["thinkingConfig"].(map[string]any)
		if tc3["thinkingLevel"] != "HIGH" {
			t.Fatalf("expected thinkingLevel=HIGH for gemini-3-pro, got %v", g3)
		}

		g25 := MapReasoningEffortForProtocol(ProtocolGemini, "gemini-2.5-pro", ReasoningEffortLow, false, 0)
		tc25, _ := g25["thinkingConfig"].(map[string]any)
		if tc25["thinkingBudget"] != 2048 {
			t.Fatalf("expected thinkingBudget=2048 for gemini-2.5-pro, got %v", g25)
		}

		gOff := MapReasoningEffortForProtocol(ProtocolGemini, "gemini-2.5-pro", ReasoningEffortNone, false, 0)
		tcOff, _ := gOff["thinkingConfig"].(map[string]any)
		if tcOff["thinkingBudget"] != 0 {
			t.Fatalf("expected thinkingBudget=0 for none, got %v", gOff)
		}
	})

	t.Run("Internal auxiliary calls force reasoning none", func(t *testing.T) {
		payload := map[string]any{"model": "gpt-5", "reasoning_effort": "high"}
		applyReasoningEffortToOpenAIPayload(payload, "gpt-5", ReasoningEffortMax, false, "title_gen")
		if _, exists := payload["reasoning_effort"]; exists {
			t.Fatalf("expected title_gen to strip reasoning_effort, got %v", payload)
		}

		anthro := map[string]any{"model": "claude-opus-4-6", "max_tokens": 4096}
		applyReasoningEffortToAnthropicPayload(anthro, "claude-opus-4-6", ReasoningEffortMax, false, 4096, "compaction")
		if _, exists := anthro["thinking"]; exists {
			t.Fatalf("expected compaction to disable thinking, got %v", anthro)
		}
	})
}

func TestFoldSSEToChatResponse(t *testing.T) {
	t.Run("OpenAI forced-SSE body sniffed when stream=false", func(t *testing.T) {
		sseBody := strings.Join([]string{
			": keepalive",
			`data: {"choices":[{"delta":{"reasoning_content":"step1 "}}]}`,
			`data: {"choices":[{"delta":{"content":"Hello "}}]}`,
			`data: {"choices":[{"delta":{"content":"world","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"search","arguments":"{\"q\":"}}]}}]}`,
			`data: {"choices":[{"finish_reason":"tool_calls","delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"go\"}"}}]}}],"usage":{"prompt_tokens":12,"completion_tokens":8,"total_tokens":20}}`,
			`data: [DONE]`,
			"",
		}, "\n")

		var sawKeepalive bool
		var toolInputChunks strings.Builder
		resp, metrics, err := parseOpenAINonStreamResponse(strings.NewReader(sseBody), func(d ChatDelta) {
			if d.IsKeepalive {
				sawKeepalive = true
			}
			if d.ToolInputDelta != "" {
				toolInputChunks.WriteString(d.ToolInputDelta)
			}
		})
		if err != nil {
			t.Fatalf("parseOpenAINonStreamResponse failed on forced SSE: %v", err)
		}
		if !sawKeepalive {
			t.Fatalf("expected : keepalive line to emit IsKeepalive delta")
		}
		if resp.Content != "Hello world" || resp.ReasoningContent != "step1 " {
			t.Fatalf("unexpected folded content/reasoning: %+v", resp)
		}
		if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Name != "search" || resp.ToolCalls[0].Function.Arguments != `{"q":"go"}` {
			t.Fatalf("unexpected folded tool calls: %+v", resp.ToolCalls)
		}
		if toolInputChunks.String() != `{"q":"go"}` {
			t.Fatalf("unexpected tool input delta stream: %q", toolInputChunks.String())
		}
		if metrics.PromptTokens != 12 || metrics.CompletionTokens != 8 {
			t.Fatalf("unexpected usage metrics: %+v", metrics)
		}
	})

	t.Run("Anthropic forced-SSE via Client.ChatCompletion with text/event-stream header", func(t *testing.T) {
		var capturedReq map[string]any
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			_ = json.NewDecoder(r.Body).Decode(&capturedReq)
			body := strings.Join([]string{
				": keepalive",
				"event: message_start",
				`data: {"type":"message_start","message":{"usage":{"input_tokens":15}}}`,
				"event: content_block_start",
				`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				"event: content_block_delta",
				`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Folded OK"}}`,
				"event: message_delta",
				`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`,
				"",
			}, "\n")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		})

		backend := &staticTestBackend{
			resolved: &ResolvedModel{
				Alias:         "claude",
				UpstreamModel: "claude-opus-4-6",
				APIKey:        "sk-test",
				Provider: Provider{
					ID:       "prov_anthro",
					Slug:     "anthropic",
					Protocol: ProtocolAnthropic,
					BaseURL:  "https://mock.anthropic.internal",
					IsLocal:  true,
				},
			},
		}
		cl := NewClient(backend, WithClientHTTP(&http.Client{Transport: rt}))
		resp, err := cl.ChatCompletion(context.Background(), ChatRequest{
			OrgID:           "org_1",
			ModelAlias:      "claude",
			ReasoningEffort: ReasoningEffortHigh,
			Messages:        []ChatMessage{{Role: "user", Content: "hi"}},
		})
		if err != nil {
			t.Fatalf("ChatCompletion forced-SSE failed: %v", err)
		}
		if resp.Content != "Folded OK" || resp.FinishReason != "end_turn" {
			t.Fatalf("unexpected Anthropic folded response: %+v", resp)
		}
		if resp.Usage.PromptTokens != 15 || resp.Usage.CompletionTokens != 5 {
			t.Fatalf("unexpected Anthropic folded usage: %+v", resp.Usage)
		}
		thinking, _ := capturedReq["thinking"].(map[string]any)
		if thinking["type"] != "adaptive" {
			t.Fatalf("expected adaptive thinking payload sent upstream, got %v", capturedReq)
		}
	})

	t.Run("OpenAI forced-SSE via Client.ChatCompletion with text/event-stream header", func(t *testing.T) {
		var capturedReq map[string]any
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			_ = json.NewDecoder(r.Body).Decode(&capturedReq)
			body := strings.Join([]string{
				": keepalive",
				`data: {"choices":[{"delta":{"reasoning_content":"plan "}}]}`,
				`data: {"choices":[{"delta":{"content":"OpenAI Folded"}}]}`,
				`data: {"choices":[{"finish_reason":"stop","delta":{}}],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`,
				`data: [DONE]`,
				"",
			}, "\n")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		})
		backend := &staticTestBackend{
			resolved: &ResolvedModel{
				Alias:         "gpt",
				UpstreamModel: "gpt-5",
				APIKey:        "sk-test",
				Provider: Provider{
					ID:       "prov_oai",
					Slug:     "openai",
					Protocol: ProtocolOpenAI,
					BaseURL:  "https://mock.openai.internal/v1",
					IsLocal:  true,
				},
			},
		}
		cl := NewClient(backend, WithClientHTTP(&http.Client{Transport: rt}))
		resp, err := cl.ChatCompletion(context.Background(), ChatRequest{
			OrgID:           "org_1",
			ModelAlias:      "gpt",
			ReasoningEffort: ReasoningEffortXHigh,
			Messages:        []ChatMessage{{Role: "user", Content: "hi"}},
		})
		if err != nil {
			t.Fatalf("OpenAI ChatCompletion forced-SSE failed: %v", err)
		}
		if resp.Content != "OpenAI Folded" || resp.ReasoningContent != "plan " || resp.FinishReason != "stop" {
			t.Fatalf("unexpected OpenAI folded response: %+v", resp)
		}
		if resp.Usage.PromptTokens != 9 || resp.Usage.CompletionTokens != 4 {
			t.Fatalf("unexpected OpenAI folded usage: %+v", resp.Usage)
		}
		if capturedReq["reasoning_effort"] != "xhigh" {
			t.Fatalf("expected reasoning_effort=xhigh sent upstream, got %v", capturedReq)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDedupeToolCallIDs(t *testing.T) {
	msgs := []ChatMessage{
		{Role: "user", Content: "run checks"},
		{
			Role: "assistant",
			ToolCalls: []ChatToolCall{
				{ID: "call_0", Type: "function", Function: ChatToolFunctionCall{Name: "read", Arguments: `{"path":"a.go"}`}},
				// Same-turn identical resend should be dropped.
				{ID: "call_0", Type: "function", Function: ChatToolFunctionCall{Name: "read", Arguments: `{"path":"a.go"}`}},
			},
		},
		{Role: "tool", ToolCallID: "call_0", Content: "file a"},
		// Cross-turn collision (e.g. DeepSeek resetting call_0 on turn 2).
		{
			Role: "assistant",
			ToolCalls: []ChatToolCall{
				{ID: "call_0", Type: "function", Function: ChatToolFunctionCall{Name: "read", Arguments: `{"path":"b.go"}`}},
			},
		},
		{Role: "tool", ToolCallID: "call_0", Content: "file b"},
		// Third turn collision -> call_0_dup_2.
		{
			Role: "assistant",
			ToolCalls: []ChatToolCall{
				{ID: "call_0", Type: "function", Function: ChatToolFunctionCall{Name: "read", Arguments: `{"path":"c.go"}`}},
			},
		},
		{Role: "tool", ToolCallID: "call_0", Content: "file c"},
	}

	got := DedupeToolCallIDs(msgs)
	if len(got[1].ToolCalls) != 1 || got[1].ToolCalls[0].ID != "call_0" {
		t.Fatalf("expected same-turn duplicate dropped, got %+v", got[1].ToolCalls)
	}
	if got[2].ToolCallID != "call_0" {
		t.Fatalf("expected first tool result call_0, got %q", got[2].ToolCallID)
	}
	if got[3].ToolCalls[0].ID != "call_0_dup_1" || got[4].ToolCallID != "call_0_dup_1" {
		t.Fatalf("expected turn 2 remapped to call_0_dup_1, got assistant=%q tool=%q", got[3].ToolCalls[0].ID, got[4].ToolCallID)
	}
	if got[5].ToolCalls[0].ID != "call_0_dup_2" || got[6].ToolCallID != "call_0_dup_2" {
		t.Fatalf("expected turn 3 remapped to call_0_dup_2, got assistant=%q tool=%q", got[5].ToolCalls[0].ID, got[6].ToolCallID)
	}
}

type staticTestBackend struct {
	resolved *ResolvedModel
}

func (b *staticTestBackend) ResolveModelForProtocol(context.Context, string, string, string) (*ResolvedModel, error) {
	return b.resolved, nil
}
func (b *staticTestBackend) SpaceModelPolicy(context.Context, string, string) (string, error) {
	return "", nil
}
func (b *staticTestBackend) RecordUsage(context.Context, UsageRecord) error { return nil }
