package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Canonical TurnContextBlock.Kind values persisted in `messages.content_json` (zero DDL).
const (
	TurnBlockWorkspaceEnv        = "workspace_env"
	TurnBlockMemorySnapshot      = "memory_snapshot"
	TurnBlockMemoryDelta         = "memory_delta"
	TurnBlockSkillActivatedOnce  = "skill_activated_once"
	TurnBlockOntologyMentionOnce = "ontology_mention_once"
)

// TurnContextEnvelope holds per-turn context blocks persisted verbatim in `messages.content_json`
// so historical turns replay byte-for-byte without busting upstream Prompt KV Cache.
type TurnContextEnvelope struct {
	FrozenPrefixBlocks []TurnContextBlock `json:"frozen_prefix_blocks,omitempty"` // 首轮固化：工作区摘要、记忆快照、<available_deferred_tools> 1行目录
	OnceBlocks         []TurnContextBlock `json:"once_blocks,omitempty"`          // 本轮增量：新激活 SKILL.md、@Ontology 详情、<memory_delta version="N">
	LoadedTools        []string           `json:"loaded_tools,omitempty"`         // 截至本轮累计激活工具名集合
}

// TurnContextBlock is an immutable content block attached to a single conversation turn.
// Once persisted, Content MUST be replayed verbatim without re-rendering or whitespace mutation.
type TurnContextBlock struct {
	Kind    string `json:"kind"`          // "workspace_env" | "memory_snapshot" | "memory_delta" | "skill_activated_once" | "ontology_mention_once"
	Key     string `json:"key,omitempty"` // 去重键（如 skill slug 或 memory version）
	Content string `json:"content"`       // 冻结原字节文本，重放禁止修改
}

// IsEmpty reports whether the envelope carries no frozen blocks, no once blocks, and no loaded tools.
func (e *TurnContextEnvelope) IsEmpty() bool {
	if e == nil {
		return true
	}
	return len(e.FrozenPrefixBlocks) == 0 && len(e.OnceBlocks) == 0 && len(e.LoadedTools) == 0
}

// HasRenderableBlocks reports whether the envelope produces any text prefix on a user message.
func (e *TurnContextEnvelope) HasRenderableBlocks() bool {
	if e == nil {
		return false
	}
	for _, b := range e.FrozenPrefixBlocks {
		if b.Content != "" {
			return true
		}
	}
	for _, b := range e.OnceBlocks {
		if b.Content != "" {
			return true
		}
	}
	return false
}

// RenderTurnContextEnvelope renders an envelope's frozen and once blocks verbatim in exact order,
// preserving every byte of each block's Content without trimming or re-formatting.
func RenderTurnContextEnvelope(env *TurnContextEnvelope) string {
	if !env.HasRenderableBlocks() {
		return ""
	}
	var sb strings.Builder
	wrote := false
	appendBlocks := func(blocks []TurnContextBlock) {
		for _, b := range blocks {
			if b.Content == "" {
				continue
			}
			if wrote {
				sb.WriteString("\n\n")
			}
			sb.WriteString(b.Content)
			wrote = true
		}
	}
	appendBlocks(env.FrozenPrefixBlocks)
	appendBlocks(env.OnceBlocks)
	return sb.String()
}

// ComposeUserMessageWithEnvelope prepends the verbatim rendered envelope ahead of userContent.
func ComposeUserMessageWithEnvelope(env *TurnContextEnvelope, userContent string) string {
	prefix := RenderTurnContextEnvelope(env)
	if prefix == "" {
		return userContent
	}
	if userContent == "" {
		return prefix
	}
	return prefix + "\n\n" + userContent
}

// ParseTurnContextEnvelope extracts a persisted TurnContextEnvelope from a message's
// `content_json` payload. Supports both `{"turn_context": {...}}` wrapper objects and
// direct TurnContextEnvelope JSON objects.
func ParseTurnContextEnvelope(contentJSON json.RawMessage) (*TurnContextEnvelope, bool) {
	if len(contentJSON) == 0 {
		return nil, false
	}
	var wrapper struct {
		TurnContext        *TurnContextEnvelope `json:"turn_context"`
		FrozenPrefixBlocks []TurnContextBlock   `json:"frozen_prefix_blocks"`
		OnceBlocks         []TurnContextBlock   `json:"once_blocks"`
		LoadedTools        []string             `json:"loaded_tools"`
	}
	if err := json.Unmarshal(contentJSON, &wrapper); err != nil {
		return nil, false
	}
	if wrapper.TurnContext != nil && !wrapper.TurnContext.IsEmpty() {
		return wrapper.TurnContext, true
	}
	if len(wrapper.FrozenPrefixBlocks) > 0 || len(wrapper.OnceBlocks) > 0 || len(wrapper.LoadedTools) > 0 {
		return &TurnContextEnvelope{
			FrozenPrefixBlocks: wrapper.FrozenPrefixBlocks,
			OnceBlocks:         wrapper.OnceBlocks,
			LoadedTools:        wrapper.LoadedTools,
		}, true
	}
	return nil, false
}

// AttachTurnContextEnvelope merges `"turn_context": env` into an existing `content_json`
// JSON object (preserving other keys such as `thinking`, `context_manifest`, `agent_name`).
func AttachTurnContextEnvelope(contentJSON json.RawMessage, env TurnContextEnvelope) json.RawMessage {
	obj := make(map[string]any)
	if len(contentJSON) > 0 {
		_ = json.Unmarshal(contentJSON, &obj)
	}
	if !env.IsEmpty() {
		obj["turn_context"] = env
	}
	return FormatJSON(obj)
}

// TurnContextBuildStats reports observable context injection flags for ContextManifest.
type TurnContextBuildStats struct {
	MemoryInjected      bool
	ProjectPackInjected bool
	SkillsActivated     []string
}

type historicalEnvelopeState struct {
	hasFrozenPrefix bool
	seenSkills      map[string]struct{}
	seenOntology    map[string]struct{}
	lastMemVersion  int
	lastMemHash     string
	hasMemory       bool
	hasProjectPack  bool
	loadedTools     map[string]struct{}
}

func scanHistoricalEnvelopeState(history []Message) historicalEnvelopeState {
	st := historicalEnvelopeState{
		seenSkills:   make(map[string]struct{}),
		seenOntology: make(map[string]struct{}),
		loadedTools:  make(map[string]struct{}),
	}
	for _, m := range history {
		env, ok := ParseTurnContextEnvelope(m.ContentJSON)
		if !ok {
			continue
		}
		if len(env.FrozenPrefixBlocks) > 0 {
			st.hasFrozenPrefix = true
		}
		for _, t := range env.LoadedTools {
			if norm := strings.TrimSpace(t); norm != "" {
				st.loadedTools[norm] = struct{}{}
			}
		}
		inspectBlocks := func(blocks []TurnContextBlock) {
			for _, b := range blocks {
				switch b.Kind {
				case TurnBlockMemorySnapshot, TurnBlockMemoryDelta:
					st.hasMemory = true
					ver, hash := parseMemoryBlockKey(b.Key)
					if ver > st.lastMemVersion {
						st.lastMemVersion = ver
					}
					if hash != "" {
						st.lastMemHash = hash
					}
				case TurnBlockSkillActivatedOnce:
					if k := strings.TrimSpace(b.Key); k != "" {
						st.seenSkills[k] = struct{}{}
					}
				case TurnBlockOntologyMentionOnce:
					if k := strings.TrimSpace(b.Key); k != "" {
						st.seenOntology[k] = struct{}{}
						if strings.HasPrefix(k, "project_context:") {
							st.hasProjectPack = true
						}
					}
				}
			}
		}
		inspectBlocks(env.FrozenPrefixBlocks)
		inspectBlocks(env.OnceBlocks)
	}
	return st
}

// BuildTurnContextEnvelope builds the immutable per-turn TurnContextEnvelope for the current turn:
//   - Turn 0 (no prior frozen prefix): freezes workspace summary, skills lightweight catalog,
//     initial memory snapshot, and `<available_deferred_tools>` 1-line catalog in FrozenPrefixBlocks.
//   - Subsequent turns: leaves historical FrozenPrefixBlocks untouched in Layer C, emitting only
//     newly activated SKILL.md bodies, new/updated `@Ontology`/Project context, and
//     `<memory_delta version="N">` in OnceBlocks.
func BuildTurnContextEnvelope(
	req RunRequest,
	pctx PromptContext,
	priorHistory []Message,
	toolSet *ActiveToolSet,
) (TurnContextEnvelope, TurnContextBuildStats) {
	hist := scanHistoricalEnvelopeState(priorHistory)
	var (
		env   TurnContextEnvelope
		stats TurnContextBuildStats
	)
	stats.MemoryInjected = hist.hasMemory
	stats.ProjectPackInjected = hist.hasProjectPack

	spaceMem := strings.TrimSpace(pctx.SpaceMemoryMD)
	convMem := strings.TrimSpace(pctx.ConvMemoryMD)
	if convMem == "" {
		convMem = strings.TrimSpace(req.Conversation.MemoryMD)
	}
	memBody := formatCombinedMemoryBody(spaceMem, convMem)
	memHash := ""
	if memBody != "" {
		memHash = shortSHA256Hex(memBody)
	}
	memVer := req.Conversation.MemoryVersion
	if memVer <= 0 && memBody != "" {
		memVer = 1
	}

	// First turn (or first PR-06 turn on a legacy conversation with no prior frozen envelope):
	// freeze Layer C blocks once so all subsequent turns replay them byte-for-byte.
	if !hist.hasFrozenPrefix {
		if wsBlock := formatWorkspaceEnvBlock(pctx.WorkspaceSummary, pctx.Skills); wsBlock != "" {
			env.FrozenPrefixBlocks = append(env.FrozenPrefixBlocks, TurnContextBlock{
				Kind:    TurnBlockWorkspaceEnv,
				Key:     "workspace_env",
				Content: wsBlock,
			})
		}
		if memBody != "" {
			stats.MemoryInjected = true
			env.FrozenPrefixBlocks = append(env.FrozenPrefixBlocks, TurnContextBlock{
				Kind:    TurnBlockMemorySnapshot,
				Key:     formatMemoryBlockKey(memVer, memHash),
				Content: fmt.Sprintf("<memory_snapshot version=\"%d\">\n%s\n</memory_snapshot>", memVer, memBody),
			})
		}
		if toolSet != nil {
			if deferredCatalog := toolSet.RenderDeferredCatalogBlock(); deferredCatalog != "" {
				env.FrozenPrefixBlocks = append(env.FrozenPrefixBlocks, TurnContextBlock{
					Kind:    TurnBlockWorkspaceEnv,
					Key:     "deferred_tools",
					Content: deferredCatalog,
				})
			}
		}
	} else {
		// Subsequent turn: emit <memory_delta version="N"> ONCE only when memory changed or version bumped.
		if memBody != "" && (memHash != hist.lastMemHash || memVer > hist.lastMemVersion) {
			stats.MemoryInjected = true
			nextVer := memVer
			if nextVer <= hist.lastMemVersion {
				nextVer = hist.lastMemVersion + 1
			}
			env.OnceBlocks = append(env.OnceBlocks, TurnContextBlock{
				Kind:    TurnBlockMemoryDelta,
				Key:     formatMemoryBlockKey(nextVer, memHash),
				Content: fmt.Sprintf("<memory_delta version=\"%d\">\n%s\n</memory_delta>", nextVer, memBody),
			})
		}
	}

	// Activated Skills: inject full SKILL.md body ONCE per skill slug (never in system prompt).
	if len(pctx.Skills) > 0 {
		hasExplicitActivation := false
		for _, sk := range pctx.Skills {
			if sk.Activated {
				hasExplicitActivation = true
				break
			}
		}
		// Sort activated skills by slug for byte-level determinism.
		skillsCopy := make([]SkillPrompt, len(pctx.Skills))
		copy(skillsCopy, pctx.Skills)
		sort.SliceStable(skillsCopy, func(i, j int) bool {
			return skillsCopy[i].Slug < skillsCopy[j].Slug
		})
		for _, sk := range skillsCopy {
			// Legacy callers omit both Activated and Description while populating PromptMD directly.
			isLegacyAutoActive := !hasExplicitActivation && strings.TrimSpace(sk.Description) == "" && strings.TrimSpace(sk.PromptMD) != ""
			isActive := sk.Activated || isLegacyAutoActive
			if !isActive || strings.TrimSpace(sk.PromptMD) == "" {
				continue
			}
			stats.SkillsActivated = append(stats.SkillsActivated, sk.Slug)
			if _, already := hist.seenSkills[sk.Slug]; already {
				continue
			}
			body := fmt.Sprintf("<skill_activated slug=%q name=%q>\n### Skill: %s (`/%s`)\n%s\n</skill_activated>",
				sk.Slug, defaultIfEmpty(sk.Name, sk.Slug),
				defaultIfEmpty(sk.Name, sk.Slug), sk.Slug,
				truncateRunes(strings.TrimSpace(sk.PromptMD), 2800),
			)
			env.OnceBlocks = append(env.OnceBlocks, TurnContextBlock{
				Kind:    TurnBlockSkillActivatedOnce,
				Key:     sk.Slug,
				Content: body,
			})
		}
	}

	// Project Context Pack / @Ontology detail: inject ONCE per content digest.
	if projMD := strings.TrimSpace(pctx.ProjectContextMD); projMD != "" {
		stats.ProjectPackInjected = true
		projKey := "project_context:" + shortSHA256Hex(projMD)
		if _, already := hist.seenOntology[projKey]; !already {
			env.OnceBlocks = append(env.OnceBlocks, TurnContextBlock{
				Kind:    TurnBlockOntologyMentionOnce,
				Key:     projKey,
				Content: fmt.Sprintf("<project_context>\n## 关联项目上下文（Project Context Pack）\n%s\n</project_context>", truncateRunes(projMD, 6000)),
			})
		}
	}

	if toolSet != nil {
		env.LoadedTools = toolSet.LoadedToolNames()
	}

	return env, stats
}

// ResolveHistoricalUserEnvelope returns the persisted TurnContextEnvelope attached to
// history[idx] (a user/contact message), falling back to an adjacent paired agent message's
// `content_json.turn_context` when the host persisted RunResult.ContentJSON on the agent row.
func ResolveHistoricalUserEnvelope(history []Message, idx int) *TurnContextEnvelope {
	if idx < 0 || idx >= len(history) {
		return nil
	}
	if env, ok := ParseTurnContextEnvelope(history[idx].ContentJSON); ok {
		return env
	}
	if idx+1 < len(history) && history[idx+1].SenderType == SenderAgent {
		if env, ok := ParseTurnContextEnvelope(history[idx+1].ContentJSON); ok {
			return env
		}
	}
	return nil
}

func formatWorkspaceEnvBlock(workspaceSummary string, skills []SkillPrompt) string {
	var sb strings.Builder
	ws := strings.TrimSpace(workspaceSummary)
	if ws != "" {
		sb.WriteString("## 工作区概览\n")
		sb.WriteString(ws)
	}
	if len(skills) > 0 {
		skillsCopy := make([]SkillPrompt, len(skills))
		copy(skillsCopy, skills)
		sort.SliceStable(skillsCopy, func(i, j int) bool {
			return skillsCopy[i].Slug < skillsCopy[j].Slug
		})
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		sb.WriteString("## 可用工作区技能目录（Skills Catalog — 输入 `/slug` 可显式激活）\n")
		for _, sk := range skillsCopy {
			desc := strings.TrimSpace(sk.Description)
			if desc != "" {
				fmt.Fprintf(&sb, "- `/%s` (**%s**): %s\n", sk.Slug, defaultIfEmpty(sk.Name, sk.Slug), truncateRunes(desc, 140))
			} else {
				fmt.Fprintf(&sb, "- `/%s` (**%s**)\n", sk.Slug, defaultIfEmpty(sk.Name, sk.Slug))
			}
		}
	}
	trimmed := strings.TrimSpace(sb.String())
	if trimmed == "" {
		return ""
	}
	return "<workspace_env>\n" + trimmed + "\n</workspace_env>"
}

func formatCombinedMemoryBody(spaceMem, convMem string) string {
	var sb strings.Builder
	if spaceMem != "" {
		sb.WriteString("## 空间持久记忆（Space MEMORY.md）\n")
		sb.WriteString(truncateRunes(spaceMem, 3000))
	}
	if convMem != "" {
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		sb.WriteString("## 会话持久记忆（Conversation Memory）\n")
		sb.WriteString(truncateRunes(convMem, 2500))
	}
	return strings.TrimSpace(sb.String())
}

func formatMemoryBlockKey(version int, hash string) string {
	return fmt.Sprintf("v%d:%s", version, hash)
}

func parseMemoryBlockKey(key string) (int, string) {
	key = strings.TrimSpace(key)
	if key == "" {
		return 0, ""
	}
	var ver int
	var hash string
	if strings.HasPrefix(key, "v") {
		parts := strings.SplitN(key[1:], ":", 2)
		_, _ = fmt.Sscanf(parts[0], "%d", &ver)
		if len(parts) == 2 {
			hash = strings.TrimSpace(parts[1])
		}
		return ver, hash
	}
	return 0, key
}

func shortSHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}
