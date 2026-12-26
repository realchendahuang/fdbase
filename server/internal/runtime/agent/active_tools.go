package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/fdbase/fdbase/server/internal/core/gateway"
)

const (
	// DefaultCoreToolCap is the soft ceiling for always-loaded CoreTools before non-core tools
	// are placed into DeferredCatalog to save 20k-50k tokens on large toolsets.
	DefaultCoreToolCap = 12

	// DefaultCompanionToolLimit bounds how many sibling companion tools are co-activated
	// alongside a promoted deferred tool to avoid sudden schema bloat.
	DefaultCompanionToolLimit = 8

	// ToolNameToolSearch is the built-in deferred tool discovery tool.
	ToolNameToolSearch = "tool_search"
)

// DefaultCoreToolNames lists the canonical 8-12 always-loaded core tools in FDBase.
var DefaultCoreToolNames = []string{
	"approval_request",
	"ask_user_question",
	"kb_list",
	"kb_read",
	"kb_search",
	"read_compaction_archive",
	"resource_resolve",
	"run_analysis_script",
	"spawn_subagent",
	"table_list",
	"table_query",
	"tool_search",
}

// ActiveToolSetOptions configures how ActiveToolSet partitions CoreTools vs DeferredCatalog
// and restores previously loaded tools from conversation history.
type ActiveToolSetOptions struct {
	CoreNames        []string
	History          []Message
	PreloadedTools   []string
	ActivatedSkills  []SkillPrompt
	AgentPolicy      *AgentPolicy
	ForceDeferNonCore bool
	CompanionLimit   int
}

// ActiveToolSet manages the Layer B thread-monotonic tool catalog:
//   - CoreTools: always present in the active tool definitions sent to the LLM.
//   - DeferredCatalog: advertised once in Turn 0 `<available_deferred_tools>` (~15 tokens/tool).
//   - LoadedTools: monotonic union of promoted deferred tools, persisted to `messages.tool_meta.loaded_tools`
//     and never removed before compaction, keeping Layer B sorted deterministically by Name.
type ActiveToolSet struct {
	allTools        map[string]ToolDef
	coreNames       map[string]struct{}
	loadedTools     map[string]struct{}
	initialDeferred []string
	companionLimit  int
}

// NewActiveToolSet partitions allTools into CoreTools, restored LoadedTools, and DeferredCatalog.
func NewActiveToolSet(allTools []ToolDef, opts ActiveToolSetOptions) *ActiveToolSet {
	companionLimit := opts.CompanionLimit
	if companionLimit <= 0 {
		companionLimit = DefaultCompanionToolLimit
	}

	coreAllow := make(map[string]struct{}, len(DefaultCoreToolNames))
	if len(opts.CoreNames) > 0 {
		for _, n := range opts.CoreNames {
			if norm := strings.TrimSpace(n); norm != "" {
				coreAllow[norm] = struct{}{}
			}
		}
	} else {
		for _, n := range DefaultCoreToolNames {
			coreAllow[n] = struct{}{}
		}
	}

	byName := make(map[string]ToolDef, len(allTools))
	names := make([]string, 0, len(allTools))
	for _, td := range allTools {
		name := strings.TrimSpace(td.Name)
		if name == "" {
			continue
		}
		td.Name = name
		if _, dup := byName[name]; !dup {
			names = append(names, name)
		}
		byName[name] = td
	}
	sort.Strings(names)

	coreNames := make(map[string]struct{})
	loadedTools := make(map[string]struct{})

	// Count non-MCP tools to preserve backward compatibility for small (<12) non-MCP test registries
	// unless ForceDeferNonCore is explicitly requested.
	nonMCPCount := 0
	for _, name := range names {
		if !isMCPToolName(name) {
			nonMCPCount++
		}
	}
	smallNonMCPRegistry := !opts.ForceDeferNonCore && nonMCPCount <= DefaultCoreToolCap

	for _, name := range names {
		if byName[name].Deferred {
			continue
		}
		if _, isCore := coreAllow[name]; isCore {
			coreNames[name] = struct{}{}
			continue
		}
		if smallNonMCPRegistry && !isMCPToolName(name) {
			coreNames[name] = struct{}{}
		}
	}

	// Capture initial deferred list (deterministic sorted order) before restoring history/skill promotions
	// so Turn 0 `<available_deferred_tools>` remains deterministic.
	var initialDeferred []string
	for _, name := range names {
		if _, isCore := coreNames[name]; !isCore {
			initialDeferred = append(initialDeferred, name)
		}
	}

	promoteIfKnown := func(name string) {
		norm := strings.TrimSpace(name)
		if norm == "" {
			return
		}
		if _, exists := byName[norm]; !exists {
			return
		}
		if _, isCore := coreNames[norm]; isCore {
			return
		}
		loadedTools[norm] = struct{}{}
	}

	// 1. Restore previously activated tools from history (`messages.tool_meta.loaded_tools` and
	//    `messages.content_json.turn_context.loaded_tools`) to guarantee monotonicity across restarts.
	for _, name := range ExtractLoadedToolsFromHistory(opts.History) {
		promoteIfKnown(name)
	}
	// 2. Restore explicitly preloaded tools.
	for _, name := range opts.PreloadedTools {
		promoteIfKnown(name)
	}
	// 3. Companion-expand tools explicitly listed by activated skills.
	for _, sk := range opts.ActivatedSkills {
		if !sk.Activated {
			continue
		}
		for _, allowed := range sk.AllowedTools {
			promoteIfKnown(allowed)
		}
	}
	// 4. Explicit non-wildcard tool allowlist entries on AgentPolicy.
	if opts.AgentPolicy != nil {
		for _, allowed := range opts.AgentPolicy.AllowedTools {
			if !strings.Contains(allowed, "*") {
				promoteIfKnown(allowed)
			}
		}
	}

	return &ActiveToolSet{
		allTools:        byName,
		coreNames:       coreNames,
		loadedTools:     loadedTools,
		initialDeferred: initialDeferred,
		companionLimit:  companionLimit,
	}
}

// ActiveDefs returns CoreTools ∪ LoadedTools sorted deterministically by Name ascending (Layer B).
func (s *ActiveToolSet) ActiveDefs() []ToolDef {
	if s == nil || len(s.allTools) == 0 {
		return nil
	}
	names := make([]string, 0, len(s.coreNames)+len(s.loadedTools))
	for n := range s.coreNames {
		if _, ok := s.allTools[n]; ok {
			names = append(names, n)
		}
	}
	for n := range s.loadedTools {
		if _, isCore := s.coreNames[n]; isCore {
			continue
		}
		if _, ok := s.allTools[n]; ok {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	out := make([]ToolDef, 0, len(names))
	for _, n := range names {
		out = append(out, s.allTools[n])
	}
	return out
}

// GatewayToolDefs converts ActiveDefs into deterministically ordered gateway.ChatToolDef entries.
func (s *ActiveToolSet) GatewayToolDefs() []gateway.ChatToolDef {
	return toGatewayToolDefs(s.ActiveDefs())
}

// DeferredDefs returns tools currently in DeferredCatalog (not Core and not yet Loaded), sorted by Name.
func (s *ActiveToolSet) DeferredDefs() []ToolDef {
	if s == nil {
		return nil
	}
	out := make([]ToolDef, 0, len(s.initialDeferred))
	for _, n := range s.initialDeferred {
		if _, loaded := s.loadedTools[n]; loaded {
			continue
		}
		if td, ok := s.allTools[n]; ok {
			out = append(out, td)
		}
	}
	return out
}

// LoadedToolNames returns the sorted slice of promoted deferred tool names for persistence
// in `messages.tool_meta.loaded_tools` and `TurnContextEnvelope.LoadedTools`.
func (s *ActiveToolSet) LoadedToolNames() []string {
	if s == nil || len(s.loadedTools) == 0 {
		return nil
	}
	out := make([]string, 0, len(s.loadedTools))
	for n := range s.loadedTools {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// IsActive reports whether name is currently active (in CoreTools or LoadedTools).
func (s *ActiveToolSet) IsActive(name string) bool {
	if s == nil {
		return false
	}
	n := strings.TrimSpace(name)
	if _, ok := s.coreNames[n]; ok {
		return true
	}
	_, ok := s.loadedTools[n]
	return ok
}

// IsDeferred reports whether name is a known tool currently sitting in DeferredCatalog (not yet active).
func (s *ActiveToolSet) IsDeferred(name string) bool {
	if s == nil {
		return false
	}
	n := strings.TrimSpace(name)
	if _, known := s.allTools[n]; !known {
		return false
	}
	return !s.IsActive(n)
}

// IsKnown reports whether name exists in either CoreTools, LoadedTools, or DeferredCatalog.
func (s *ActiveToolSet) IsKnown(name string) bool {
	if s == nil {
		return false
	}
	_, ok := s.allTools[strings.TrimSpace(name)]
	return ok
}

// Promote activates a deferred tool AND its companion tools in the same namespace group,
// adding them monotonically to LoadedTools. Returns the newly promoted definitions, the
// primary tool definition, and whether name existed in DeferredCatalog.
func (s *ActiveToolSet) Promote(name string) (activated []ToolDef, primary ToolDef, ok bool) {
	if s == nil {
		return nil, ToolDef{}, false
	}
	n := strings.TrimSpace(name)
	td, exists := s.allTools[n]
	if !exists || s.IsActive(n) {
		return nil, ToolDef{}, false
	}

	s.loadedTools[n] = struct{}{}
	activated = append(activated, td)

	groupPrefix := companionGroupPrefix(n)
	if groupPrefix != "" {
		addedCompanions := 0
		for _, candName := range s.initialDeferred {
			if addedCompanions >= s.companionLimit {
				break
			}
			if candName == n || s.IsActive(candName) {
				continue
			}
			if companionGroupPrefix(candName) == groupPrefix {
				s.loadedTools[candName] = struct{}{}
				activated = append(activated, s.allTools[candName])
				addedCompanions++
			}
		}
	}

	sort.Slice(activated, func(i, j int) bool {
		return activated[i].Name < activated[j].Name
	})
	return activated, td, true
}

// SearchDeferred searches deferred tools by substring match on name/description and activates
// up to limit matches (monotonic promotion).
func (s *ActiveToolSet) SearchDeferred(query string, limit int) []ToolDef {
	if s == nil {
		return nil
	}
	if limit <= 0 {
		limit = 6
	}
	q := strings.ToLower(strings.TrimSpace(query))
	tokens := strings.Fields(q)
	var matches []ToolDef
	for _, n := range s.initialDeferred {
		td, ok := s.allTools[n]
		if !ok {
			continue
		}
		hay := strings.ToLower(td.Name + " " + td.Description)
		matched := len(tokens) == 0
		for _, tok := range tokens {
			if strings.Contains(hay, tok) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		if !s.IsActive(td.Name) {
			s.loadedTools[td.Name] = struct{}{}
		}
		matches = append(matches, td)
		if len(matches) >= limit {
			break
		}
	}
	return matches
}

// RenderDeferredCatalogBlock builds the deterministic Turn 0 `<available_deferred_tools>` block
// listing each deferred tool in 1 concise line (~15 tokens/tool).
func (s *ActiveToolSet) RenderDeferredCatalogBlock() string {
	if s == nil || len(s.initialDeferred) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("<available_deferred_tools>\n")
	for _, name := range s.initialDeferred {
		td := s.allTools[name]
		desc := truncateRunes(singleLine(td.Description), 80)
		if desc == "" {
			desc = "Deferred tool (call or use tool_search to load full schema)"
		}
		fmt.Fprintf(&sb, "- %s: %s\n", td.Name, desc)
	}
	sb.WriteString("</available_deferred_tools>")
	return sb.String()
}

// BuildDeferredSelfHealMessage constructs the exact self-healing `tool` message returned to the
// model when it bare-calls a deferred tool directly without calling tool_search first.
func BuildDeferredSelfHealMessage(def ToolDef) string {
	schemaJSON := canonicalJSONSchemaString(def.Parameters)
	return fmt.Sprintf(
		"Tool %q was in the deferred catalog and has just been activated with its full JSON schema: %s. Re-issue your %q call now with arguments matching this schema.",
		def.Name, schemaJSON, def.Name,
	)
}

// ExtractLoadedToolsFromHistory recovers the monotonic union of `loaded_tools` persisted
// across prior messages' `tool_meta.loaded_tools` and `content_json.turn_context.loaded_tools`.
func ExtractLoadedToolsFromHistory(history []Message) []string {
	if len(history) == 0 {
		return nil
	}
	seen := make(map[string]struct{})
	add := func(name string) {
		if norm := strings.TrimSpace(name); norm != "" {
			seen[norm] = struct{}{}
		}
	}
	for _, m := range history {
		if len(m.ToolMeta) > 0 {
			var tm struct {
				LoadedTools []string `json:"loaded_tools"`
			}
			if json.Unmarshal(m.ToolMeta, &tm) == nil {
				for _, n := range tm.LoadedTools {
					add(n)
				}
			}
		}
		if env, ok := ParseTurnContextEnvelope(m.ContentJSON); ok {
			for _, n := range env.LoadedTools {
				add(n)
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func isMCPToolName(name string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), "mcp__")
}

func companionGroupPrefix(toolName string) string {
	lower := strings.ToLower(strings.TrimSpace(toolName))
	if strings.HasPrefix(lower, "mcp__") {
		parts := strings.SplitN(lower, "__", 3)
		if len(parts) == 3 && parts[1] != "" {
			return "mcp__" + parts[1] + "__"
		}
	}
	if idx := strings.IndexByte(lower, '_'); idx > 0 {
		return lower[:idx+1]
	}
	return ""
}

func canonicalJSONSchemaString(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || !json.Valid(trimmed) {
		return `{"type":"object","properties":{}}`
	}
	var parsed any
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return string(trimmed)
	}
	// encoding/json sorts map keys deterministically, guaranteeing stable byte representation.
	canonical, err := json.Marshal(parsed)
	if err != nil {
		return string(trimmed)
	}
	return string(canonical)
}
