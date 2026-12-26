package toolproviders

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fdbase/fdbase/server/internal/compose"
	"github.com/fdbase/fdbase/server/internal/core/auth"
	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/internal/modules/kb"
	"github.com/fdbase/fdbase/server/internal/modules/ontology"
	"github.com/fdbase/fdbase/server/internal/modules/tables"
	"github.com/fdbase/fdbase/server/internal/platform/memory"
	"github.com/fdbase/fdbase/server/internal/platform/qjs"
	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

const (
	// PTCAnalysisToolName is the canonical name of the read-only data aggregation PTC tool.
	PTCAnalysisToolName = "run_analysis_script"
	// PTCEnabledEnvVar is the emergency runtime kill-switch for run_analysis_script.
	PTCEnabledEnvVar = "FDBASE_AGENT_PTC_ENABLED"

	// Physical resource fences aligned with Layer 0 internal/platform/qjs.
	DefaultPTCMaxMemoryBytes   = qjs.DefaultMemoryLimitBytes // 32 MiB
	DefaultPTCMaxStackBytes    = qjs.DefaultStackLimitBytes  // 1 MiB
	DefaultPTCExecutionTimeout = qjs.DefaultMaxExecutionGas  // 15s
	MaxBridgeCallsPerScript    = 32
	MaxPTCOutputBytes          = 64 * 1024 // 64 KiB compact summary budget
	MaxPTCQueryLimit           = 500
	DefaultPTCQueryLimit       = 100
	MaxPTCKBTopK               = 20
	DefaultPTCKBTopK           = 5
	MaxPTCCitations            = 100
)

// PTC_TOOL_DENYLIST enumerates tools that are permanently forbidden inside PTC scripts
// (all mutating/write tools, recursive sandboxes, subagent spawning, dynamic tool dispatchers,
// and interactive clarification prompts). The sandbox never exposes any generic callTool
// bridge, enforcing this denylist structurally by construction.
var PTC_TOOL_DENYLIST = map[string]struct{}{
	"run_analysis_script":  {},
	"spawn_subagent":       {},
	"wait_subagent":        {},
	"tool_search":          {},
	"ask_user_question":    {},
	"table_propose_upsert": {},
	"workflow_trigger":     {},
	"approval_request":     {},
	"callTool":             {},
	"call_tool":            {},
}

// IsPTCDeniedTool reports whether toolName is blocked from PTC invocation.
func IsPTCDeniedTool(toolName string) bool {
	norm := strings.TrimSpace(toolName)
	if _, ok := PTC_TOOL_DENYLIST[norm]; ok {
		return true
	}
	_, ok := PTC_TOOL_DENYLIST[strings.ToLower(norm)]
	return ok
}

// IsPTCEnabled checks the emergency runtime switch FDBASE_AGENT_PTC_ENABLED (default enabled).
func IsPTCEnabled() bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(PTCEnabledEnvVar)))
	switch raw {
	case "0", "false", "off", "no":
		return false
	default:
		return true
	}
}

// PTCOntologyQuerier abstracts ontology.Service.QueryObjects for zero-trust read-only PTC queries.
type PTCOntologyQuerier interface {
	QueryObjects(ctx context.Context, spaceID, spaceSlug string, principal extsdk.Principal, in ontology.QueryObjectsInput) (*ontology.QueryObjectsResult, error)
}

// PTCTableQueryRequest carries scoped parameters from JS fdb.queryTable(...) to the host backend.
type PTCTableQueryRequest struct {
	OrgID            string
	SpaceID          string
	SpaceSlug        string
	TableID          string
	Query            string
	Filters          []tables.QueryFilter
	Select           []string
	OrderBy          string
	OrderDesc        bool
	Limit            int
	PublicChannel    bool
	CallerPrincipals []string
	Principal        extsdk.Principal
}

// PTCTableRow represents a single sanitized table record exposed to the PTC script.
type PTCTableRow struct {
	ID         string         `json:"id"`
	AutoNumber int64          `json:"auto_number,omitempty"`
	URI        string         `json:"uri,omitempty"`
	Data       map[string]any `json:"data"`
}

// PTCTableQueryResult returns sanitized records from a read-only table query.
type PTCTableQueryResult struct {
	TableID   string        `json:"table_id"`
	TableName string        `json:"table_name,omitempty"`
	TableURI  string        `json:"table_uri,omitempty"`
	Total     int           `json:"total"`
	Items     []PTCTableRow `json:"items"`
}

// PTCTableQuerier abstracts scoped read-only table queries (defaulting to *tables.Store).
type PTCTableQuerier interface {
	QueryTable(ctx context.Context, req PTCTableQueryRequest) (*PTCTableQueryResult, error)
}

// PTCKBSearchRequest carries scoped parameters from JS fdb.searchKnowledge(...) to the host backend.
type PTCKBSearchRequest struct {
	OrgID            string
	SpaceID          string
	SpaceSlug        string
	Query            string
	TopK             int
	PublicChannel    bool
	CallerPrincipals []string
	Principal        extsdk.Principal
	Invocation       contracts.ToolInvocation
}

// PTCKBHit represents a single ACL-filtered knowledge passage exposed to the PTC script.
type PTCKBHit struct {
	URI        string  `json:"uri"`
	Title      string  `json:"title,omitempty"`
	Snippet    string  `json:"snippet"`
	Score      float64 `json:"score"`
	SourceKind string  `json:"source_kind,omitempty"`
}

// PTCKBSearcher abstracts scoped read-only knowledge base retrieval.
type PTCKBSearcher interface {
	SearchKnowledge(ctx context.Context, req PTCKBSearchRequest) ([]PTCKBHit, error)
}

// PTCAnalysisProvider exposes the read-only data aggregation Programmatic Tool Calling (PTC) tool
// `run_analysis_script`, backed by Layer 0 `internal/platform/qjs` (32 MiB Wasm / 15s hard cap)
// and memory.KindQJS admission control.
type PTCAnalysisProvider struct {
	Admission                  *memory.Admission
	ResolveOntology            func() *ontology.Service
	OntologyQuerier            PTCOntologyQuerier
	TablesStore                *tables.Store
	TableQuerier               PTCTableQuerier
	KBProvider                 *KBProvider
	KBSearcher                 PTCKBSearcher
	PublicChannelAttrsResolver compose.PublicChannelAttrsResolver
	ResolveSpaceSlug           SpaceSlugResolver
	DefaultOntologyNamespace   string

	// Optional overrides used only to keep unit tests fast/deterministic; clamped to hard ceilings.
	MaxExecutionTimeout time.Duration
	MaxMemoryBytes      int
	MaxBridgeCalls      int
	MaxOutputBytes      int
}

var _ compose.ToolProvider = (*PTCAnalysisProvider)(nil)

func (p *PTCAnalysisProvider) Name() string { return "ptc_analysis" }

func (p *PTCAnalysisProvider) Handles(toolName string) bool {
	return toolName == PTCAnalysisToolName
}

func (p *PTCAnalysisProvider) ListTools(_ context.Context, _ contracts.RunRequest) []contracts.ToolDef {
	if !IsPTCEnabled() {
		return nil
	}
	return []contracts.ToolDef{
		{
			Name: PTCAnalysisToolName,
			Description: "在隔离的只读 QuickJS-NG Wasm 沙箱（32 MiB / 15s）中执行一次 JavaScript 聚合分析脚本，通过冻结的异步宿主桥接 " +
				"`await fdb.queryOntology(...)`、`await fdb.queryTable(...)`、`await fdb.searchKnowledge(...)` 跨多维表/本体/知识库联查并在沙箱内完成 Join/分组/统计，" +
				"用 `fdb.cite({uri, title, snippet})` 登记溯源引用后返回紧凑 JSON 结论（零写权限，严格继承当前空间与公开频道 ACL/OSP/PSP）。",
			Parameters: json.RawMessage(`{
				"type": "object",
				"properties": {
					"code": {
						"type": "string",
						"description": "异步 JavaScript 脚本体（支持顶层 await 与 return 结果对象，或定义 async function main(input)）。可用冻结桥接：fdb.queryOntology({namespace?, objectType, filters?, fields?, limit?}), fdb.queryTable({tableId, filters?, select?, orderBy?, limit?, query?}), fdb.searchKnowledge({query, topK?}), fdb.cite({uri, title?, snippet?})."
					},
					"input": {
						"type": "object",
						"description": "可选只读输入参数对象（深度冻结后注入 globalThis.__input 与 input 变量）"
					},
					"timeout_ms": {
						"type": "integer",
						"description": "可选单次执行超时毫秒数（上限 15000ms）"
					}
				},
				"required": ["code"]
			}`),
			Deferred: false,
		},
	}
}

func (p *PTCAnalysisProvider) Execute(ctx context.Context, inv contracts.ToolInvocation) (contracts.ToolResult, error) {
	if inv.ToolName != PTCAnalysisToolName {
		return contracts.ToolResult{IsError: true, Content: fmt.Sprintf("unknown ptc tool %q", inv.ToolName)}, nil
	}
	if !IsPTCEnabled() {
		return contracts.ToolResult{IsError: true, Content: "run_analysis_script is disabled by FDBASE_AGENT_PTC_ENABLED"}, nil
	}

	var args struct {
		Code      string          `json:"code"`
		Input     json.RawMessage `json:"input,omitempty"`
		TimeoutMS int             `json:"timeout_ms,omitempty"`
	}
	if err := json.Unmarshal(inv.Arguments, &args); err != nil {
		return contracts.ToolResult{IsError: true, Content: fmt.Sprintf("invalid run_analysis_script arguments: %v", err)}, nil
	}
	code := strings.TrimSpace(args.Code)
	if code == "" {
		return contracts.ToolResult{IsError: true, Content: "code is required"}, nil
	}

	spaceSlug := resolveSlug(ctx, p.ResolveSpaceSlug, inv)
	isPublic := isPTCPublicChannel(inv.ConversationVisibility)
	execCtx, principal, callerPrincipals := p.resolveExecutionSecurity(ctx, inv, spaceSlug, isPublic)

	timeout := p.MaxExecutionTimeout
	if timeout <= 0 || timeout > DefaultPTCExecutionTimeout {
		timeout = DefaultPTCExecutionTimeout
	}
	if args.TimeoutMS > 0 {
		reqDur := time.Duration(args.TimeoutMS) * time.Millisecond
		if reqDur < timeout {
			timeout = reqDur
		}
	}

	memBytes := p.MaxMemoryBytes
	if memBytes <= 0 || memBytes > DefaultPTCMaxMemoryBytes {
		memBytes = DefaultPTCMaxMemoryBytes
	}
	maxCalls := p.MaxBridgeCalls
	if maxCalls <= 0 || maxCalls > MaxBridgeCallsPerScript {
		maxCalls = MaxBridgeCallsPerScript
	}
	maxOut := p.MaxOutputBytes
	if maxOut <= 0 || maxOut > MaxPTCOutputBytes {
		maxOut = MaxPTCOutputBytes
	}

	var (
		citeMu    sync.Mutex
		citations []contracts.CitationRef
		seenCite  = make(map[string]struct{})
	)

	bridges := map[string]qjs.HostBridgeFunc{
		"queryOntology": func(bCtx context.Context, rawArgs []byte) ([]byte, error) {
			return p.bridgeQueryOntology(bCtx, execCtx, inv, spaceSlug, principal, rawArgs)
		},
		"queryTable": func(bCtx context.Context, rawArgs []byte) ([]byte, error) {
			return p.bridgeQueryTable(bCtx, execCtx, inv, spaceSlug, isPublic, callerPrincipals, principal, rawArgs)
		},
		"searchKnowledge": func(bCtx context.Context, rawArgs []byte) ([]byte, error) {
			return p.bridgeSearchKnowledge(bCtx, execCtx, inv, spaceSlug, isPublic, callerPrincipals, principal, rawArgs)
		},
		"cite": func(_ context.Context, rawArgs []byte) ([]byte, error) {
			var params struct {
				URI     string `json:"uri"`
				Title   string `json:"title"`
				Snippet string `json:"snippet"`
				Kind    string `json:"kind"`
			}
			if err := decodeFirstBridgeArg(rawArgs, &params); err != nil {
				return nil, fmt.Errorf("fdb.cite: %w", err)
			}
			uri := strings.TrimSpace(params.URI)
			if uri == "" {
				return nil, errors.New("fdb.cite: uri is required")
			}
			citeMu.Lock()
			added := false
			if _, exists := seenCite[uri]; !exists && len(citations) < MaxPTCCitations {
				seenCite[uri] = struct{}{}
				citations = append(citations, contracts.CitationRef{
					URI:     uri,
					Title:   strings.TrimSpace(params.Title),
					Kind:    strings.TrimSpace(params.Kind),
					Snippet: ClipRunes(CollapseWhitespace(params.Snippet), 200),
				})
				added = true
			}
			count := len(citations)
			citeMu.Unlock()
			return json.Marshal(map[string]any{"ok": true, "added": added, "count": count})
		},
	}

	evalRes, err := qjs.EvalAsyncDetailed(execCtx, code, qjs.EvalOptions{
		Timeout:        timeout,
		MemoryBytes:    memBytes,
		StackBytes:     DefaultPTCMaxStackBytes,
		MaxOutputBytes: maxOut,
		MaxHostCalls:   maxCalls,
		InputJSON:      args.Input,
		HostBridges:    bridges,
		Admission:      p.Admission,
	})
	if err != nil {
		return contracts.ToolResult{
			IsError: true,
			Content: fmt.Sprintf("run_analysis_script failed: %v", err),
		}, nil
	}

	citeMu.Lock()
	finalCitations := append([]contracts.CitationRef(nil), citations...)
	citeMu.Unlock()

	content := string(evalRes.Output)
	if strings.TrimSpace(content) == "" {
		content = "null"
	}
	return contracts.ToolResult{
		Content:   content,
		Citations: finalCitations,
		Data:      evalRes.Output,
	}, nil
}

func isPTCPublicChannel(visibility string) bool {
	v := strings.ToLower(strings.TrimSpace(visibility))
	return v == "public" || extsdk.IsPublicChannelVisibility(v)
}

func (p *PTCAnalysisProvider) resolveExecutionSecurity(
	ctx context.Context,
	inv contracts.ToolInvocation,
	spaceSlug string,
	isPublic bool,
) (context.Context, extsdk.Principal, []string) {
	orgID := strings.TrimSpace(inv.CallerIdentity.OrgID)
	if orgID == "" {
		orgID = strings.TrimSpace(inv.OrgID)
	}
	userID := strings.TrimSpace(inv.CallerIdentity.UserID)
	if userID == "" {
		userID = strings.TrimSpace(inv.UserID)
	}
	role := strings.TrimSpace(inv.CallerIdentity.Role)
	if role == "" {
		role = strings.TrimSpace(inv.UserRole)
	}
	deptID := strings.TrimSpace(inv.CallerIdentity.DepartmentID)

	var (
		attrs      map[string]any
		scopes     []string
		spaceRoles map[string]string
	)
	if authP, ok := auth.PrincipalFromContext(ctx); ok && (userID == "" || authP.User.ID == userID) {
		attrs = authP.CloneAttrs()
		if len(authP.Scopes) > 0 {
			scopes = append([]string(nil), authP.Scopes...)
		}
		if orgID == "" {
			orgID = authP.Org.ID
		}
		if userID == "" {
			userID = authP.User.ID
		}
		if role == "" {
			role = authP.User.Role
		}
	} else if sp, ok := extsdk.PrincipalFromContext(ctx); ok && (userID == "" || sp.UserID == userID) {
		attrs = sp.CloneAttrs()
		if len(sp.Scopes) > 0 {
			scopes = append([]string(nil), sp.Scopes...)
		}
		if len(sp.SpaceRoles) > 0 {
			spaceRoles = make(map[string]string, len(sp.SpaceRoles))
			for k, v := range sp.SpaceRoles {
				spaceRoles[k] = v
			}
		}
		if orgID == "" {
			orgID = sp.OrgID
		}
		if userID == "" {
			userID = sp.UserID
		}
		if role == "" {
			role = sp.Role
		}
	}
	if deptID != "" {
		if attrs == nil {
			attrs = make(map[string]any, 1)
		}
		if _, exists := attrs["department_id"]; !exists {
			attrs["department_id"] = deptID
		}
	}

	base := extsdk.Principal{
		UserID:     userID,
		OrgID:      orgID,
		Role:       role,
		SpaceSlug:  spaceSlug,
		Scopes:     scopes,
		SpaceRoles: spaceRoles,
		Attrs:      attrs,
	}

	outCtx := ctx
	if outCtx == nil {
		outCtx = context.Background()
	}

	if isPublic {
		// DECISIONS #20: unconditionally downgrade any elevated caller in public #channels
		// to least-privilege channel_public with $caller_principals = ['space:<space_id>'].
		var publicAttrs map[string]any
		if p.PublicChannelAttrsResolver != nil {
			publicAttrs = p.PublicChannelAttrsResolver(outCtx, orgID, inv.SpaceID)
		}
		derived := extsdk.DerivePublicChannelPrincipal(base, inv.SpaceID, publicAttrs)
		if authP, ok := auth.PrincipalFromContext(outCtx); ok {
			outCtx = auth.WithPrincipal(outCtx, auth.DerivePublicChannelPrincipal(authP, inv.SpaceID, publicAttrs))
		}
		outCtx = extsdk.WithPrincipal(outCtx, derived)
		var principals []string
		if sid := strings.TrimSpace(inv.SpaceID); sid != "" {
			principals = []string{"space:" + sid}
		}
		return outCtx, derived, principals
	}

	outCtx = extsdk.WithPrincipal(outCtx, base)
	principals := kb.BuildCallerPrincipals(inv.SpaceID, userID, deptID)
	return outCtx, base, principals
}

func (p *PTCAnalysisProvider) bridgeQueryOntology(
	bCtx, secCtx context.Context,
	inv contracts.ToolInvocation,
	spaceSlug string,
	principal extsdk.Principal,
	rawArgs []byte,
) ([]byte, error) {
	querier := p.OntologyQuerier
	if querier == nil && p.ResolveOntology != nil {
		if svc := p.ResolveOntology(); svc != nil {
			querier = svc
		}
	}
	if querier == nil {
		return nil, errors.New("ontology query service is not configured")
	}

	var params struct {
		Namespace  string                `json:"namespace"`
		ObjectType string                `json:"objectType"`
		ObjectAlt  string                `json:"object_type"`
		Filters    json.RawMessage       `json:"filters"`
		Fields     []string              `json:"fields"`
		Limit      int                   `json:"limit"`
		Offset     int                   `json:"offset"`
		Sort       []ontology.SortSpec   `json:"sort"`
	}
	if err := decodeFirstBridgeArg(rawArgs, &params); err != nil {
		return nil, fmt.Errorf("queryOntology: %w", err)
	}
	objType := strings.TrimSpace(params.ObjectType)
	if objType == "" {
		objType = strings.TrimSpace(params.ObjectAlt)
	}
	if objType == "" {
		return nil, errors.New("queryOntology: objectType is required")
	}
	ns := strings.TrimSpace(params.Namespace)
	if ns == "" {
		ns = strings.TrimSpace(p.DefaultOntologyNamespace)
	}
	if ns == "" {
		ns = "default"
	}

	limit := params.Limit
	if limit <= 0 {
		limit = DefaultPTCQueryLimit
	}
	if limit > MaxPTCQueryLimit {
		limit = MaxPTCQueryLimit
	}

	filters, err := parseOntologyFilters(params.Filters)
	if err != nil {
		return nil, fmt.Errorf("queryOntology filters: %w", err)
	}

	callCtx := mergeBridgeContext(bCtx, secCtx)
	res, err := querier.QueryObjects(callCtx, inv.SpaceID, spaceSlug, principal, ontology.QueryObjectsInput{
		Namespace:  ns,
		ObjectType: objType,
		Filters:    filters,
		Sort:       params.Sort,
		Limit:      limit,
		Offset:     params.Offset,
	})
	if err != nil {
		return nil, err
	}

	fieldSet := toStringSet(params.Fields)
	items := make([]map[string]any, 0, len(res.Items))
	for _, it := range res.Items {
		props := it.Properties
		if len(fieldSet) > 0 {
			projected := make(map[string]any, len(fieldSet))
			for k, v := range props {
				if _, ok := fieldSet[k]; ok {
					projected[k] = v
				}
			}
			props = projected
		}
		items = append(items, map[string]any{
			"id":          it.ID,
			"uri":         it.URI,
			"object_type": it.ObjectType,
			"properties":  props,
		})
	}
	return json.Marshal(map[string]any{
		"namespace":   res.Namespace,
		"object_type": res.ObjectType,
		"total":       res.Total,
		"has_more":    res.HasMore,
		"items":       items,
	})
}

func (p *PTCAnalysisProvider) bridgeQueryTable(
	bCtx, secCtx context.Context,
	inv contracts.ToolInvocation,
	spaceSlug string,
	isPublic bool,
	callerPrincipals []string,
	principal extsdk.Principal,
	rawArgs []byte,
) ([]byte, error) {
	var params struct {
		TableID   string          `json:"tableId"`
		TableAlt  string          `json:"table_id"`
		Query     string          `json:"query"`
		Filters   json.RawMessage `json:"filters"`
		Select    []string        `json:"select"`
		OrderBy   string          `json:"orderBy"`
		OrderAlt  string          `json:"order_by"`
		OrderDesc bool            `json:"orderDesc"`
		Limit     int             `json:"limit"`
	}
	if err := decodeFirstBridgeArg(rawArgs, &params); err != nil {
		return nil, fmt.Errorf("queryTable: %w", err)
	}
	tableID := strings.TrimSpace(params.TableID)
	if tableID == "" {
		tableID = strings.TrimSpace(params.TableAlt)
	}
	if tableID == "" {
		return nil, errors.New("queryTable: tableId is required")
	}

	limit := params.Limit
	if limit <= 0 {
		limit = DefaultPTCQueryLimit
	}
	if limit > MaxPTCQueryLimit {
		limit = MaxPTCQueryLimit
	}
	orderBy := strings.TrimSpace(params.OrderBy)
	if orderBy == "" {
		orderBy = strings.TrimSpace(params.OrderAlt)
	}
	orderDesc := params.OrderDesc
	if strings.HasPrefix(orderBy, "-") {
		orderDesc = true
		orderBy = strings.TrimSpace(strings.TrimPrefix(orderBy, "-"))
	} else if parts := strings.Fields(orderBy); len(parts) == 2 {
		orderBy = parts[0]
		if strings.EqualFold(parts[1], "desc") {
			orderDesc = true
		}
	}

	filters, err := parseTableFilters(params.Filters)
	if err != nil {
		return nil, fmt.Errorf("queryTable filters: %w", err)
	}

	req := PTCTableQueryRequest{
		OrgID:            inv.OrgID,
		SpaceID:          inv.SpaceID,
		SpaceSlug:        spaceSlug,
		TableID:          tableID,
		Query:            strings.TrimSpace(params.Query),
		Filters:          filters,
		Select:           params.Select,
		OrderBy:          orderBy,
		OrderDesc:        orderDesc,
		Limit:            limit,
		PublicChannel:    isPublic,
		CallerPrincipals: append([]string(nil), callerPrincipals...),
		Principal:        principal,
	}

	callCtx := mergeBridgeContext(bCtx, secCtx)
	if p.TableQuerier != nil {
		res, err := p.TableQuerier.QueryTable(callCtx, req)
		if err != nil {
			return nil, err
		}
		return json.Marshal(res)
	}
	res, err := p.queryNativeTableStore(callCtx, req)
	if err != nil {
		return nil, err
	}
	return json.Marshal(res)
}

func (p *PTCAnalysisProvider) queryNativeTableStore(ctx context.Context, req PTCTableQueryRequest) (*PTCTableQueryResult, error) {
	if p.TablesStore == nil {
		return nil, errors.New("tables store is not configured")
	}
	tblSchema, err := p.TablesStore.GetTableWithSchema(ctx, req.TableID)
	if err != nil {
		tblSchema, err = p.TablesStore.GetTableBySlug(ctx, req.SpaceSlug, req.TableID)
		if err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(req.SpaceID) != "" && tblSchema.Table.SpaceID != strings.TrimSpace(req.SpaceID) {
		return nil, errors.New("table does not belong to the active space")
	}

	// Enforce public-channel table allowlist when PublicChannelAttrsResolver supplies public_table_ids.
	if req.PublicChannel && req.Principal.Attrs != nil {
		if rawAllowed, ok := req.Principal.Attrs["public_table_ids"]; ok {
			if !matchesPublicIDSet(rawAllowed, tblSchema.Table.ID, tblSchema.Table.Slug) {
				return nil, errors.New("table is not visible in public channel")
			}
		}
	}

	sensitiveKeys := make(map[string]struct{})
	for _, f := range tblSchema.Fields {
		if f.Sensitive {
			sensitiveKeys[f.FieldKey] = struct{}{}
		}
	}

	res, err := p.TablesStore.QueryRecords(ctx, tblSchema.Table.ID, tables.QueryRecordsInput{
		Limit:            req.Limit,
		Search:           req.Query,
		Filters:          req.Filters,
		CanViewSensitive: false,
	})
	if err != nil {
		return nil, err
	}

	selectSet := toStringSet(req.Select)
	tableURI := fmt.Sprintf("fdb://%s/tables/table/%s", req.SpaceSlug, tblSchema.Table.ID)
	items := make([]PTCTableRow, 0, len(res.Items))
	for _, rec := range res.Items {
		merged := make(map[string]any, len(rec.Data)+len(rec.Computed))
		for k, v := range rec.Data {
			if _, sens := sensitiveKeys[k]; sens {
				continue
			}
			if len(selectSet) > 0 {
				if _, ok := selectSet[k]; !ok {
					continue
				}
			}
			merged[k] = v
		}
		for k, v := range rec.Computed {
			if _, sens := sensitiveKeys[k]; sens {
				continue
			}
			if len(selectSet) > 0 {
				if _, ok := selectSet[k]; !ok {
					continue
				}
			}
			if _, exists := merged[k]; !exists {
				merged[k] = v
			}
		}
		items = append(items, PTCTableRow{
			ID:         rec.ID,
			AutoNumber: rec.AutoNumber,
			URI:        fmt.Sprintf("fdb://%s/tables/record/%s/%s", req.SpaceSlug, tblSchema.Table.ID, rec.ID),
			Data:       merged,
		})
	}

	if req.OrderBy != "" {
		if _, sens := sensitiveKeys[req.OrderBy]; sens {
			return nil, fmt.Errorf("cannot order by sensitive field %q", req.OrderBy)
		}
		sort.SliceStable(items, func(i, j int) bool {
			cmp := comparePTCValues(items[i].Data[req.OrderBy], items[j].Data[req.OrderBy])
			if req.OrderDesc {
				return cmp > 0
			}
			return cmp < 0
		})
	}

	return &PTCTableQueryResult{
		TableID:   tblSchema.Table.ID,
		TableName: tblSchema.Table.Name,
		TableURI:  tableURI,
		Total:     int(res.Total),
		Items:     items,
	}, nil
}

func (p *PTCAnalysisProvider) bridgeSearchKnowledge(
	bCtx, secCtx context.Context,
	inv contracts.ToolInvocation,
	spaceSlug string,
	isPublic bool,
	callerPrincipals []string,
	principal extsdk.Principal,
	rawArgs []byte,
) ([]byte, error) {
	var params struct {
		Query   string `json:"query"`
		TopK    int    `json:"topK"`
		TopKAlt int    `json:"top_k"`
	}
	if err := decodeFirstBridgeArg(rawArgs, &params); err != nil {
		return nil, fmt.Errorf("searchKnowledge: %w", err)
	}
	query := strings.TrimSpace(params.Query)
	if query == "" {
		return nil, errors.New("searchKnowledge: query is required")
	}
	topK := params.TopK
	if topK <= 0 {
		topK = params.TopKAlt
	}
	if topK <= 0 {
		topK = DefaultPTCKBTopK
	}
	if topK > MaxPTCKBTopK {
		topK = MaxPTCKBTopK
	}

	callCtx := mergeBridgeContext(bCtx, secCtx)
	if p.KBSearcher != nil {
		hits, err := p.KBSearcher.SearchKnowledge(callCtx, PTCKBSearchRequest{
			OrgID:            inv.OrgID,
			SpaceID:          inv.SpaceID,
			SpaceSlug:        spaceSlug,
			Query:            query,
			TopK:             topK,
			PublicChannel:    isPublic,
			CallerPrincipals: append([]string(nil), callerPrincipals...),
			Principal:        principal,
			Invocation:       inv,
		})
		if err != nil {
			return nil, err
		}
		if hits == nil {
			hits = []PTCKBHit{}
		}
		return json.Marshal(map[string]any{"hits": hits})
	}

	if p.KBProvider == nil {
		return nil, errors.New("knowledge search service is not configured")
	}
	kbInv := inv
	kbInv.ToolName = "kb_search"
	if isPublic {
		// Ensure KBProvider recognizes both "public" and "space" as DECISIONS #20 public channel.
		kbInv.ConversationVisibility = "space"
	}
	kbInv.Arguments, _ = json.Marshal(map[string]any{"query": query, "top_k": topK})
	res, err := p.KBProvider.Execute(callCtx, kbInv)
	if err != nil {
		return nil, err
	}
	if res.IsError {
		return nil, errors.New(res.Content)
	}

	var parsed struct {
		Hits []kb.SearchHit `json:"hits"`
	}
	_ = json.Unmarshal(res.Data, &parsed)
	hits := make([]PTCKBHit, 0, len(parsed.Hits))
	for i, h := range parsed.Hits {
		uri := h.SourceURI
		if i < len(res.Citations) && strings.TrimSpace(res.Citations[i].URI) != "" {
			uri = res.Citations[i].URI
		}
		title := h.HeadingPath
		if title == "" && i < len(res.Citations) {
			title = res.Citations[i].Title
		}
		hits = append(hits, PTCKBHit{
			URI:        uri,
			Title:      title,
			Snippet:    CollapseWhitespace(h.Snippet),
			Score:      h.Score,
			SourceKind: h.SourceKind,
		})
	}
	return json.Marshal(map[string]any{"hits": hits})
}

func decodeFirstBridgeArg(rawArgs []byte, dst any) error {
	var arr []json.RawMessage
	if err := json.Unmarshal(rawArgs, &arr); err != nil {
		return err
	}
	if len(arr) == 0 {
		return nil
	}
	return json.Unmarshal(arr[0], dst)
}

func parseOntologyFilters(raw json.RawMessage) ([]ontology.FilterClause, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var list []ontology.FilterClause
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	if strings.HasPrefix(trimmed, "{") {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make([]ontology.FilterClause, 0, len(keys))
		for _, k := range keys {
			out = append(out, ontology.FilterClause{Property: k, Op: "eq", Value: m[k]})
		}
		return out, nil
	}
	return nil, errors.New("filters must be an array or object")
}

func parseTableFilters(raw json.RawMessage) ([]tables.QueryFilter, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var list []tables.QueryFilter
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	if strings.HasPrefix(trimmed, "{") {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make([]tables.QueryFilter, 0, len(keys))
		for _, k := range keys {
			out = append(out, tables.QueryFilter{Field: k, Op: "eq", Value: m[k]})
		}
		return out, nil
	}
	return nil, errors.New("filters must be an array or object")
}

func toStringSet(items []string) map[string]struct{} {
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(items))
	for _, s := range items {
		if t := strings.TrimSpace(s); t != "" {
			out[t] = struct{}{}
		}
	}
	return out
}

func matchesPublicIDSet(raw any, candidates ...string) bool {
	allowed := make(map[string]struct{})
	switch v := raw.(type) {
	case []string:
		for _, s := range v {
			allowed[strings.TrimSpace(s)] = struct{}{}
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				allowed[strings.TrimSpace(s)] = struct{}{}
			}
		}
	default:
		return false
	}
	for _, c := range candidates {
		if _, ok := allowed[strings.TrimSpace(c)]; ok {
			return true
		}
	}
	return false
}

func comparePTCValues(a, b any) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return -1
	}
	if b == nil {
		return 1
	}
	if fa, okA := toFloat64(a); okA {
		if fb, okB := toFloat64(b); okB {
			switch {
			case fa < fb:
				return -1
			case fa > fb:
				return 1
			default:
				return 0
			}
		}
	}
	sa, sb := fmt.Sprint(a), fmt.Sprint(b)
	switch {
	case sa < sb:
		return -1
	case sa > sb:
		return 1
	default:
		return 0
	}
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func mergeBridgeContext(deadlineCtx, securityCtx context.Context) context.Context {
	if deadlineCtx == nil {
		return securityCtx
	}
	if securityCtx == nil {
		return deadlineCtx
	}
	// Preserve security principals from secCtx while honoring QJS execution deadline/cancel from bCtx.
	out := deadlineCtx
	if authP, ok := auth.PrincipalFromContext(securityCtx); ok {
		out = auth.WithPrincipal(out, authP)
	}
	if sdkP, ok := extsdk.PrincipalFromContext(securityCtx); ok {
		out = extsdk.WithPrincipal(out, sdkP)
	}
	return out
}
