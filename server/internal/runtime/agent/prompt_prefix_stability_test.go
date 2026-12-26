package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/fdbase/fdbase/server/internal/core/gateway"
)

// G-P2-01: 10 consecutive turns across simulated service restarts + memory version increments
// + skill activations + project context updates must produce 100% identical Layer A and Layer B
// SHA-256 digests (0 bytes jitter), with byte-identical Layer C historical replay and 3 cache breakpoints.
func TestPromptPrefixDeterminism_10TurnsRestartAndMemoryVersionBump(t *testing.T) {
	allTools := []ToolDef{
		{Name: "kb_search", Description: "Search knowledge base", Parameters: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"limit":{"type":"integer"}}}`)},
		{Name: "kb_read", Description: "Read file", Parameters: json.RawMessage(`{"properties":{"path":{"type":"string"}},"type":"object"}`)},
		{Name: "table_list", Description: "List tables", Parameters: json.RawMessage(`{"type":"object","properties":{}}`)},
		{Name: "table_query", Description: "Query table", Parameters: json.RawMessage(`{"type":"object","properties":{"table":{"type":"string"}}}`)},
		{Name: "resource_resolve", Description: "Resolve fdb:// URI", Parameters: json.RawMessage(`{"type":"object","properties":{"uri":{"type":"string"}}}`)},
		// Deferred MCP tools (should stay out of Layer B until activated).
		{Name: "mcp__jira__get_issue", Description: "Fetch Jira ticket details", Parameters: json.RawMessage(`{"type":"object","properties":{"key":{"type":"string"}}}`)},
		{Name: "mcp__jira__create_issue", Description: "Create Jira ticket", Parameters: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"}}}`)},
		{Name: "mcp__crm__list_deals", Description: "List CRM deals", Parameters: json.RawMessage(`{"type":"object","properties":{"stage":{"type":"string"}}}`)},
	}

	policy := &AgentPolicy{
		ProfileID:   "prof-1",
		ProfileSlug: "chief-architect",
		ProfileName: "首席架构师",
		PersonaMD:   "你是严谨的系统架构专家，严格遵守 L1/L2 分层边界。",
	}

	var (
		history          []Message
		baselineLayerA   string
		baselineLayerB   string
		frozenUserHashes []string // expected byte-identical SHA-256 of each historical user turn
	)

	for turn := 0; turn < 10; turn++ {
		// Simulate a cold service restart on EVERY turn by instantiating a brand-new GatewayRunner!
		runner := NewGatewayRunner(GatewayRunnerConfig{MaxHistoryMessages: 50})

		// Bump memory version on turns 3 and 7 to verify <memory_delta version="N"> NEVER mutates Layer A or earlier Layer C turns!
		memVersion := 1
		spaceMem := "Space rule v1: Always cite fdb:// URIs."
		if turn >= 3 {
			memVersion = 2
			spaceMem = "Space rule v2: Always cite fdb:// URIs and verify ACL."
		}
		if turn >= 7 {
			memVersion = 3
			spaceMem = "Space rule v3: Always cite fdb:// URIs, verify ACL, and keep latency < 150ms."
		}

		// Activate a skill on turn 5 (must inject once in Layer D OnceBlocks, NEVER in Layer A system prompt).
		skills := []SkillPrompt{
			{
				Slug:        "arch-audit",
				Name:        "Architecture Audit",
				Description: "Audit import boundaries",
				PromptMD:    "Run AST checks before modifying any kernel boundary.",
				Activated:   turn >= 5,
			},
		}

		// Update Project Context Pack on turn 6.
		projectPack := "# Project Apollo v1\nTarget Q4"
		if turn >= 6 {
			projectPack = "# Project Apollo v2\nTarget Q4 + HA Mesh"
		}

		seq := int64(turn*2 + 1)
		userMsg := Message{
			ID:         seq,
			Seq:        seq,
			SenderType: SenderUser,
			ContentMD:  fmt.Sprintf("Turn %d question: verify status #%d", turn, turn),
		}

		req := RunRequest{
			OrgID:   "org-det",
			SpaceID: "sp-det",
			Conversation: Conversation{
				ID:            "conv-det-10",
				MemoryVersion: memVersion,
				Policy:        json.RawMessage(`{"context_budget_tokens": 120000, "auto_compact": false}`),
			},
			Run:         AgentRun{ID: fmt.Sprintf("run-%d", turn), Engine: "gateway"},
			UserMessage: userMsg,
			AgentPolicy: policy,
			Mode:        RunModeExecute,
		}
		pctx := PromptContext{
			History:          history,
			WorkspaceSummary: "Space: eng (4 tables, 12 docs)",
			SpaceMemoryMD:    spaceMem,
			ConvMemoryMD:     "Conv rule: respond concisely.",
			ProjectContextMD: projectPack,
			Skills:           skills,
		}

		built := runner.buildFourLayerPrompt(req, pctx, allTools, ActiveToolSetOptions{})
		layerAHash, layerBHash := ComputeLayerHashes(built.StaticSystemPrompt, built.ToolSet.GatewayToolDefs())

		if turn == 0 {
			baselineLayerA = layerAHash
			baselineLayerB = layerBHash
		} else {
			if layerAHash != baselineLayerA {
				t.Fatalf("turn %d: Layer A SHA-256 jitter! got=%s want=%s", turn, layerAHash, baselineLayerA)
			}
			if layerBHash != baselineLayerB {
				t.Fatalf("turn %d: Layer B SHA-256 jitter! got=%s want=%s", turn, layerBHash, baselineLayerB)
			}
		}

		// Layer A MUST NEVER contain dynamic memory, skills, project context, workspace summary, or deferred catalog.
		sysPrompt := built.Messages[0].Content
		for _, forbidden := range []string{
			"Space rule",
			"Conv rule",
			"Run AST checks",
			"Project Apollo",
			"Space: eng",
			"available_deferred_tools",
			"memory_snapshot",
			"memory_delta",
		} {
			if strings.Contains(sysPrompt, forbidden) {
				t.Fatalf("turn %d: Layer A system prompt polluted with dynamic content %q:\n%s", turn, forbidden, sysPrompt)
			}
		}

		// Verify 3 Cache Breakpoints on turn >= 1 (System #1, Tool End #2, Layer C Prefix End #3).
		if built.CachePlan.SystemIndex != 0 {
			t.Fatalf("turn %d: expected Breakpoint #1 SystemIndex=0, got %d", turn, built.CachePlan.SystemIndex)
		}
		if built.CachePlan.ToolEndIndex != len(built.ToolSet.GatewayToolDefs())-1 {
			t.Fatalf("turn %d: expected Breakpoint #2 ToolEndIndex=%d, got %d", turn, len(built.ToolSet.GatewayToolDefs())-1, built.CachePlan.ToolEndIndex)
		}
		if turn >= 1 && built.CachePlan.PrefixMsgIndex != len(built.Messages)-2 {
			t.Fatalf("turn %d: expected Breakpoint #3 PrefixMsgIndex=%d, got %d", turn, len(built.Messages)-2, built.CachePlan.PrefixMsgIndex)
		}

		// Verify every historical user message in Layer C replayed 100% byte-for-byte identically!
		userIdx := 0
		for _, m := range built.Messages[1 : len(built.Messages)-1] {
			if m.Role != "user" {
				continue
			}
			h := sha256HexString(m.Content)
			if h != frozenUserHashes[userIdx] {
				t.Fatalf("turn %d: Layer C historical user[%d] mutated! got=%s want=%s\ncontent=%q",
					turn, userIdx, h, frozenUserHashes[userIdx], m.Content)
			}
			userIdx++
		}
		if userIdx != len(frozenUserHashes) {
			t.Fatalf("turn %d: expected %d replayed historical user messages, saw %d", turn, len(frozenUserHashes), userIdx)
		}

		// Verify memory_delta emitted ONLY on turns 3 and 7 (when version actually incremented).
		curUserContent := built.Messages[len(built.Messages)-1].Content
		switch turn {
		case 0:
			if !strings.Contains(curUserContent, `<memory_snapshot version="1">`) {
				t.Fatalf("turn 0 missing frozen <memory_snapshot version=\"1\">:\n%s", curUserContent)
			}
			if !strings.Contains(curUserContent, "<available_deferred_tools>") {
				t.Fatalf("turn 0 missing frozen <available_deferred_tools>:\n%s", curUserContent)
			}
		case 3:
			if !strings.Contains(curUserContent, `<memory_delta version="2">`) {
				t.Fatalf("turn 3 missing <memory_delta version=\"2\">:\n%s", curUserContent)
			}
		case 7:
			if !strings.Contains(curUserContent, `<memory_delta version="3">`) {
				t.Fatalf("turn 7 missing <memory_delta version=\"3\">:\n%s", curUserContent)
			}
		default:
			if strings.Contains(curUserContent, "<memory_delta") || strings.Contains(curUserContent, "<memory_snapshot") {
				t.Fatalf("turn %d should not re-inject unchanged memory:\n%s", turn, curUserContent)
			}
		}

		// Verify skill activated once on turn 5 and NEVER duplicated on turns 6..9.
		if turn == 5 && !strings.Contains(curUserContent, "Run AST checks") {
			t.Fatalf("turn 5 missing newly activated skill body:\n%s", curUserContent)
		}
		if turn > 5 && strings.Contains(curUserContent, "Run AST checks") {
			t.Fatalf("turn %d duplicated already-injected skill body:\n%s", turn, curUserContent)
		}

		// Persist user message (with frozen TurnContextEnvelope in messages.content_json) + agent reply to history.
		frozenUserHashes = append(frozenUserHashes, sha256HexString(curUserContent))
		persistedUser := userMsg
		persistedUser.ContentJSON = AttachTurnContextEnvelope(nil, built.TurnEnvelope)
		persistedAgent := Message{
			ID:         seq + 1,
			Seq:        seq + 1,
			SenderType: SenderAgent,
			ContentMD:  fmt.Sprintf("Assistant response for turn %d", turn),
		}
		history = append(history, persistedUser, persistedAgent)
	}
}

// Verify ActiveToolSet monotonic promotion, companion expansion, exact deferred self-healing
// message, Hidden: true SSE frame emission, and restart persistence via messages.tool_meta.
func TestPromptPrefixDeterminism_MonotonicActiveToolsAndDeferredSelfHeal(t *testing.T) {
	allTools := []ToolDef{
		{Name: "kb_search", Description: "Search KB"},
		{Name: "table_query", Description: "Query table"},
		{Name: "mcp__jira__get_issue", Description: "Get Jira issue", Parameters: json.RawMessage(`{"type":"object","properties":{"key":{"type":"string"}},"required":["key"]}`)},
		{Name: "mcp__jira__update_issue", Description: "Update Jira issue", Parameters: json.RawMessage(`{"type":"object","properties":{"key":{"type":"string"}}}`)},
		{Name: "mcp__crm__list_deals", Description: "List CRM deals", Parameters: json.RawMessage(`{"type":"object","properties":{}}`)},
	}

	ts := NewActiveToolSet(allTools, ActiveToolSetOptions{})
	if !ts.IsActive("kb_search") || !ts.IsDeferred("mcp__jira__get_issue") || !ts.IsDeferred("mcp__crm__list_deals") {
		t.Fatalf("unexpected initial partitioning: active=%v deferred=%v", ts.ActiveDefs(), ts.DeferredDefs())
	}

	// Promote bare-called deferred tool `mcp__jira__get_issue` -> co-activates companion `mcp__jira__update_issue`.
	promoted, primary, ok := ts.Promote("mcp__jira__get_issue")
	if !ok || primary.Name != "mcp__jira__get_issue" || len(promoted) != 2 {
		t.Fatalf("expected jira companion group (2 tools) promoted, ok=%v primary=%q promoted=%v", ok, primary.Name, promoted)
	}
	if !ts.IsActive("mcp__jira__get_issue") || !ts.IsActive("mcp__jira__update_issue") || ts.IsActive("mcp__crm__list_deals") {
		t.Fatal("expected only jira group promoted monotonically")
	}

	// Verify exact self-healing tool message contract.
	healMsg := BuildDeferredSelfHealMessage(primary)
	wantPrefix := `Tool "mcp__jira__get_issue" was in the deferred catalog and has just been activated with its full JSON schema:`
	wantSuffix := `Re-issue your "mcp__jira__get_issue" call now with arguments matching this schema.`
	if !strings.HasPrefix(healMsg, wantPrefix) || !strings.HasSuffix(healMsg, wantSuffix) {
		t.Fatalf("unexpected self-healing message: %q", healMsg)
	}

	// Verify Hidden: true SSE frame serialized by RunEventRing.
	ring := NewRunEventRing("run-heal-1", RunEventRingConfig{})
	ring.PublishRunEvent(RunEvent{
		Type:       RunEventToolStart,
		ToolCallID: "call-defer-1",
		ToolName:   "mcp__jira__get_issue",
		Hidden:     true,
		Payload:    FormatJSON(map[string]any{"deferred_self_heal": true}),
	})
	catchup, _, _, unsub := ring.Subscribe(0)
	defer unsub()
	if len(catchup) != 1 || !strings.Contains(string(catchup[0]), `"hidden":true`) {
		t.Fatalf("expected Hidden:true SSE wire frame, got: %q", string(catchup[0]))
	}

	// Verify monotonic restoration after restart from `messages.tool_meta.loaded_tools`.
	persistedHistory := []Message{{
		ID:         1,
		Seq:        1,
		SenderType: SenderAgent,
		ToolMeta:   FormatJSON(map[string]any{"loaded_tools": ts.LoadedToolNames()}),
	}}
	restarted := NewActiveToolSet(allTools, ActiveToolSetOptions{History: persistedHistory})
	_, hashBefore := ComputeLayerHashes("sys", ts.GatewayToolDefs())
	_, hashAfter := ComputeLayerHashes("sys", restarted.GatewayToolDefs())
	if hashBefore != hashAfter {
		t.Fatalf("Layer B SHA-256 mismatch across restart: before=%s after=%s", hashBefore, hashAfter)
	}
}

func TestPromptPrefixDeterminism_GatewayRunnerDeferredToolSelfHealEndToEnd(t *testing.T) {
	jiraSchema := json.RawMessage(`{"type":"object","properties":{"key":{"type":"string"}},"required":["key"]}`)
	execCalls := 0
	tools := &fakeToolExecutor{
		tools: []ToolDef{
			{Name: "kb_search", Description: "Search KB"},
			{Name: "mcp__jira__get_issue", Description: "Fetch Jira issue", Parameters: jiraSchema},
			{Name: "mcp__jira__update_issue", Description: "Update Jira issue", Parameters: jiraSchema},
		},
		exec: func(inv ToolInvocation) (ToolResult, error) {
			execCalls++
			return ToolResult{Content: "Jira ENG-101: Open"}, nil
		},
	}

	var seenRequests []gateway.ChatRequest
	client := &fakeGatewayChatClient{
		handler: func(turn int, req gateway.ChatRequest, onDelta func(gateway.ChatDelta)) (gateway.ChatResponse, error) {
			seenRequests = append(seenRequests, req)
			switch turn {
			case 0:
				// Bare-call deferred tool without calling tool_search first.
				return gateway.ChatResponse{
					ToolCalls: []gateway.ChatToolCall{{
						ID:       "call_bare_1",
						Type:     "function",
						Function: gateway.ChatToolFunctionCall{Name: "mcp__jira__get_issue", Arguments: `{}`},
					}},
				}, nil
			case 1:
				// Verify promoted tool + companion now exist in Layer B req.Tools and self-heal message arrived.
				var foundJiraGet, foundJiraUpd, foundHealMsg bool
				for _, td := range req.Tools {
					if td.Name == "mcp__jira__get_issue" {
						foundJiraGet = true
					}
					if td.Name == "mcp__jira__update_issue" {
						foundJiraUpd = true
					}
				}
				for _, m := range req.Messages {
					if m.Role == "tool" && strings.Contains(m.Content, `was in the deferred catalog and has just been activated`) {
						foundHealMsg = true
					}
				}
				if !foundJiraGet || !foundJiraUpd || !foundHealMsg {
					t.Errorf("turn 1 missing promoted tools or heal msg: get=%v upd=%v heal=%v", foundJiraGet, foundJiraUpd, foundHealMsg)
				}
				return gateway.ChatResponse{
					ToolCalls: []gateway.ChatToolCall{{
						ID:       "call_real_2",
						Type:     "function",
						Function: gateway.ChatToolFunctionCall{Name: "mcp__jira__get_issue", Arguments: `{"key":"ENG-101"}`},
					}},
				}, nil
			default:
				onDelta(gateway.ChatDelta{TextDelta: "ENG-101 is currently Open."})
				return gateway.ChatResponse{Content: "ENG-101 is currently Open."}, nil
			}
		},
	}

	runner := NewGatewayRunner(GatewayRunnerConfig{
		Client: client,
		Tools:  tools,
	})
	ring := NewRunEventRing("run-selfheal-e2e", RunEventRingConfig{})
	res, err := runner.Run(t.Context(), RunRequest{
		OrgID:        "org-1",
		SpaceID:      "sp-1",
		Conversation: Conversation{ID: "conv-selfheal"},
		Run:          AgentRun{ID: "run-selfheal-e2e", Engine: "gateway"},
		UserMessage:  Message{ID: 1, Seq: 1, ContentMD: "Check Jira ENG-101"},
		Mode:         RunModeExecute,
	}, func(ev RunEvent) {
		ring.PublishRunEvent(ev)
	})
	if err != nil {
		t.Fatalf("GatewayRunner.Run failed: %v", err)
	}
	if execCalls != 1 {
		t.Fatalf("expected actual tool executed once after self-heal, got %d", execCalls)
	}
	if !strings.Contains(res.ContentMD, "ENG-101 is currently Open") {
		t.Fatalf("unexpected final response: %q", res.ContentMD)
	}

	// Verify RunEventRing recorded Hidden:true frames for the silent self-healing activation.
	catchup, _, _, unsub := ring.Subscribe(0)
	defer unsub()
	sawHidden := false
	for _, wire := range catchup {
		if strings.Contains(string(wire), `"hidden":true`) && strings.Contains(string(wire), `call_bare_1`) {
			sawHidden = true
			break
		}
	}
	if !sawHidden {
		t.Fatalf("expected Hidden:true SSE frame in RunEventRing for call_bare_1")
	}

	// Verify loaded_tools persisted into RunResult.ToolMeta and turn_context in ContentJSON.
	if !strings.Contains(string(res.ToolMeta), `"loaded_tools"`) || !strings.Contains(string(res.ToolMeta), `"mcp__jira__get_issue"`) {
		t.Fatalf("expected loaded_tools persisted in ToolMeta, got: %s", string(res.ToolMeta))
	}
	if !strings.Contains(string(res.ContentJSON), `"turn_context"`) {
		t.Fatalf("expected turn_context persisted in ContentJSON, got: %s", string(res.ContentJSON))
	}
}

func sha256HexString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
