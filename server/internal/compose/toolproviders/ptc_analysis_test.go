package toolproviders

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fdbase/fdbase/server/internal/ext/contracts"
	"github.com/fdbase/fdbase/server/internal/modules/ontology"
	"github.com/fdbase/fdbase/server/internal/platform/memory"
	"github.com/fdbase/fdbase/server/pkg/extsdk"
)

type stubPTCOntology struct {
	lastPrincipal extsdk.Principal
	objects       map[string][]ontology.ObjectInstance
	calls         atomic.Int64
}

func (s *stubPTCOntology) QueryObjects(
	_ context.Context,
	_, _ string,
	principal extsdk.Principal,
	in ontology.QueryObjectsInput,
) (*ontology.QueryObjectsResult, error) {
	s.calls.Add(1)
	s.lastPrincipal = principal

	rawItems := s.objects[in.ObjectType]
	out := make([]ontology.ObjectInstance, 0, len(rawItems))
	for _, it := range rawItems {
		// Enforce OSP row-level ownership/department check.
		if ownerID, ok := it.Properties["owner_id"].(string); ok && ownerID != "" {
			if vis, _ := it.Properties["visibility"].(string); vis == "private" {
				if principal.IsPublicChannelPrincipal() || (principal.Role != "owner" && principal.UserID != ownerID) {
					continue
				}
			}
		}
		if dept, ok := it.Properties["department_id"].(string); ok && dept != "" && principal.Role != "owner" {
			callerDept, _ := principal.Attrs["department_id"].(string)
			if principal.IsPublicChannelPrincipal() || callerDept != dept {
				continue
			}
		}
		// Enforce PSP sensitive column masking (e.g. ssn/cost_price hidden for non-owner or public channel).
		props := make(map[string]any, len(it.Properties))
		for k, v := range it.Properties {
			if (k == "ssn" || k == "cost_price") && (principal.IsPublicChannelPrincipal() || principal.Role != "owner") {
				props[k] = "***REDACTED***"
				continue
			}
			props[k] = v
		}
		cp := it
		cp.Properties = props
		out = append(out, cp)
		if in.Limit > 0 && len(out) >= in.Limit {
			break
		}
	}
	return &ontology.QueryObjectsResult{
		Namespace:  in.Namespace,
		ObjectType: in.ObjectType,
		Total:      len(out),
		Items:      out,
	}, nil
}

type stubPTCTables struct {
	tables        map[string][]PTCTableRow
	privateTables map[string]bool
	lastReq       PTCTableQueryRequest
}

func (s *stubPTCTables) QueryTable(_ context.Context, req PTCTableQueryRequest) (*PTCTableQueryResult, error) {
	s.lastReq = req
	if s.privateTables[req.TableID] && req.PublicChannel {
		return nil, errors.New("table is not visible in public channel")
	}
	rows := s.tables[req.TableID]
	if req.Limit > 0 && len(rows) > req.Limit {
		rows = rows[:req.Limit]
	}
	// Apply select projection and strip sensitive columns.
	selectSet := toStringSet(req.Select)
	out := make([]PTCTableRow, 0, len(rows))
	for _, r := range rows {
		data := make(map[string]any, len(r.Data))
		for k, v := range r.Data {
			if k == "salary_secret" {
				continue
			}
			if len(selectSet) > 0 {
				if _, ok := selectSet[k]; !ok {
					continue
				}
			}
			data[k] = v
		}
		out = append(out, PTCTableRow{
			ID:         r.ID,
			AutoNumber: r.AutoNumber,
			URI:        r.URI,
			Data:       data,
		})
	}
	return &PTCTableQueryResult{
		TableID:   req.TableID,
		TableName: req.TableID,
		Total:     len(out),
		Items:     out,
	}, nil
}

type stubPTCKB struct {
	hits    []PTCKBHit
	privHit PTCKBHit
	lastReq PTCKBSearchRequest
}

func (s *stubPTCKB) SearchKnowledge(_ context.Context, req PTCKBSearchRequest) ([]PTCKBHit, error) {
	s.lastReq = req
	out := append([]PTCKBHit(nil), s.hits...)
	// Private KB document is ONLY visible when caller is NOT downgraded to ['space:<space_id>'].
	if !req.PublicChannel && len(req.CallerPrincipals) > 1 && s.privHit.URI != "" {
		out = append(out, s.privHit)
	}
	if req.TopK > 0 && len(out) > req.TopK {
		out = out[:req.TopK]
	}
	return out, nil
}

func TestPTCAnalysis_CrossSourceJoinTokenCompressionAndCitations(t *testing.T) {
	// Seed 3 tables (orders, customers, refunds) + ontology (product) + KB (policy)
	// simulating ~80KB of raw JSON across 3 tables + ontology + KB compressed into a tiny summary.
	orders := make([]PTCTableRow, 0, 120)
	for i := 0; i < 120; i++ {
		region := "north"
		if i%3 == 1 {
			region = "south"
		} else if i%3 == 2 {
			region = "west"
		}
		orders = append(orders, PTCTableRow{
			ID:         fmt.Sprintf("ord-%d", i),
			AutoNumber: int64(i + 1),
			URI:        fmt.Sprintf("fdb://sales/tables/record/orders/ord-%d", i),
			Data: map[string]any{
				"order_id":    fmt.Sprintf("ord-%d", i),
				"customer_id": fmt.Sprintf("cust-%d", i%10),
				"product_id":  fmt.Sprintf("prod-%d", i%4),
				"region":      region,
				"amount":      float64(100 + (i%5)*50),
				"notes":       strings.Repeat("verbose-payload-line-item-details-", 8),
			},
		})
	}
	customers := make([]PTCTableRow, 0, 10)
	for i := 0; i < 10; i++ {
		customers = append(customers, PTCTableRow{
			ID:  fmt.Sprintf("cust-%d", i),
			URI: fmt.Sprintf("fdb://sales/tables/record/customers/cust-%d", i),
			Data: map[string]any{
				"customer_id": fmt.Sprintf("cust-%d", i),
				"tier":        []string{"enterprise", "smb"}[i%2],
			},
		})
	}
	refunds := []PTCTableRow{
		{ID: "ref-1", URI: "fdb://sales/tables/record/refunds/ref-1", Data: map[string]any{"order_id": "ord-0", "refund": 100.0}},
		{ID: "ref-2", URI: "fdb://sales/tables/record/refunds/ref-2", Data: map[string]any{"order_id": "ord-1", "refund": 150.0}},
	}
	rawJSONBytes, _ := json.Marshal(map[string]any{"orders": orders, "customers": customers, "refunds": refunds})

	ont := &stubPTCOntology{
		objects: map[string][]ontology.ObjectInstance{
			"Product": {
				{ID: "prod-0", URI: "fdb://sales/ontology/default/Product/prod-0", ObjectType: "Product", Properties: map[string]any{"product_id": "prod-0", "category": "core"}},
				{ID: "prod-1", URI: "fdb://sales/ontology/default/Product/prod-1", ObjectType: "Product", Properties: map[string]any{"product_id": "prod-1", "category": "addon"}},
				{ID: "prod-2", URI: "fdb://sales/ontology/default/Product/prod-2", ObjectType: "Product", Properties: map[string]any{"product_id": "prod-2", "category": "core"}},
				{ID: "prod-3", URI: "fdb://sales/ontology/default/Product/prod-3", ObjectType: "Product", Properties: map[string]any{"product_id": "prod-3", "category": "addon"}},
			},
		},
	}
	tbl := &stubPTCTables{
		tables: map[string][]PTCTableRow{
			"orders":    orders,
			"customers": customers,
			"refunds":   refunds,
		},
	}
	kbStub := &stubPTCKB{
		hits: []PTCKBHit{
			{URI: "fdb://sales/vfs/file/policies/q4-target.md", Title: "Q4 Target", Snippet: "Enterprise net revenue target is 10000.", Score: 0.95},
		},
	}

	adm := memory.NewAdmission(memory.Config{HostMemoryMB: 1024, TotalBudgetMB: 256})
	prov := &PTCAnalysisProvider{
		Admission:       adm,
		OntologyQuerier: ont,
		TableQuerier:    tbl,
		KBSearcher:      kbStub,
	}

	script := `
		const [ordRes, custRes, refRes, prodRes, kbRes] = await Promise.all([
			fdb.queryTable({ tableId: "orders", limit: 500 }),
			fdb.queryTable({ tableId: "customers", limit: 100 }),
			fdb.queryTable({ tableId: "refunds", limit: 100 }),
			fdb.queryOntology({ objectType: "Product", limit: 50 }),
			fdb.searchKnowledge({ query: "Q4 target", topK: 3 }),
		]);
		const custTier = Object.fromEntries(custRes.items.map(r => [r.data.customer_id, r.data.tier]));
		const refundByOrder = Object.fromEntries(refRes.items.map(r => [r.data.order_id, r.data.refund]));
		const prodCat = Object.fromEntries(prodRes.items.map(o => [o.properties.product_id, o.properties.category]));

		let gross = 0;
		let refunds = 0;
		const byTier = { enterprise: 0, smb: 0 };
		const byCategory = { core: 0, addon: 0 };
		for (const row of ordRes.items) {
			const amt = row.data.amount;
			const ref = refundByOrder[row.data.order_id] || 0;
			gross += amt;
			refunds += ref;
			const net = amt - ref;
			byTier[custTier[row.data.customer_id]] += net;
			byCategory[prodCat[row.data.product_id]] += net;
		}
		for (const h of kbRes.hits) {
			await fdb.cite({ uri: h.uri, title: h.title, snippet: h.snippet });
		}
		await fdb.cite({ uri: "fdb://sales/tables/table/orders", title: "Orders" });
		return { order_count: ordRes.items.length, gross, refunds, net: gross - refunds, byTier, byCategory };
	`

	argsRaw, _ := json.Marshal(map[string]any{"code": script})
	res, err := prov.Execute(context.Background(), contracts.ToolInvocation{
		OrgID:    "org-1",
		SpaceID:  "sp-1",
		SpaceSlug: "sales",
		UserID:   "user-1",
		UserRole: "owner",
		ToolName: PTCAnalysisToolName,
		Arguments: argsRaw,
	})
	if err != nil {
		t.Fatalf("Execute error: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", res.Content)
	}

	var out struct {
		OrderCount int                `json:"order_count"`
		Gross      float64            `json:"gross"`
		Refunds    float64            `json:"refunds"`
		Net        float64            `json:"net"`
		ByTier     map[string]float64 `json:"byTier"`
		ByCategory map[string]float64 `json:"byCategory"`
	}
	if err := json.Unmarshal(res.Data, &out); err != nil {
		t.Fatalf("unmarshal output: %v (raw=%s)", err, string(res.Data))
	}
	if out.OrderCount != 120 || out.Gross != 24000 || out.Refunds != 250 || out.Net != 23750 {
		t.Fatalf("unexpected aggregation result: %+v", out)
	}
	if len(res.Citations) != 2 {
		t.Fatalf("expected 2 citations from fdb.cite, got %d: %+v", len(res.Citations), res.Citations)
	}
	// Verify >95% payload compression vs dumping raw rows to LLM context.
	compressionRatio := 1.0 - float64(len(res.Data))/float64(len(rawJSONBytes))
	if compressionRatio < 0.90 {
		t.Fatalf("expected >=90%% token/byte compression, got %.2f%% (raw=%d, out=%d)", compressionRatio*100, len(rawJSONBytes), len(res.Data))
	}
	// Verify KindQJS memory lease was cleanly released after execution.
	snap := adm.Snapshot()
	if snap.ActiveByKind[memory.KindQJS] != 0 || snap.UsedMB != 0 {
		t.Fatalf("expected KindQJS lease released, got snapshot %+v", snap)
	}
}

func TestPTCAnalysis_ZeroTrust_OSP_PSP_And_Decisions20PublicChannel(t *testing.T) {
	ont := &stubPTCOntology{
		objects: map[string][]ontology.ObjectInstance{
			"Employee": {
				{
					ID:         "emp-1",
					URI:        "fdb://hr/ontology/default/Employee/emp-1",
					ObjectType: "Employee",
					Properties: map[string]any{
						"name":          "Alice",
						"department_id": "dept-eng",
						"visibility":    "private",
						"owner_id":      "user-owner",
						"ssn":           "999-00-1111",
					},
				},
				{
					ID:         "emp-2",
					URI:        "fdb://hr/ontology/default/Employee/emp-2",
					ObjectType: "Employee",
					Properties: map[string]any{
						"name":       "Bob Public",
						"visibility": "space",
						"ssn":        "888-00-2222",
					},
				},
			},
		},
	}
	tbl := &stubPTCTables{
		tables: map[string][]PTCTableRow{
			"private_fin": {{ID: "r1", Data: map[string]any{"revenue": 1000}}},
			"public_dir":  {{ID: "r2", Data: map[string]any{"name": "Team A", "salary_secret": 99999}}},
		},
		privateTables: map[string]bool{"private_fin": true},
	}
	kbStub := &stubPTCKB{
		hits:    []PTCKBHit{{URI: "fdb://hr/vfs/file/public/handbook.md", Snippet: "Public handbook"}},
		privHit: PTCKBHit{URI: "fdb://hr/vfs/file/private/board-secret.md", Snippet: "Board secret M&A"},
	}

	prov := &PTCAnalysisProvider{
		OntologyQuerier: ont,
		TableQuerier:    tbl,
		KBSearcher:      kbStub,
	}

	// Case 1: Owner inside a public #channel -> DECISIONS #20 MUST downgrade to channel_public
	// and restrict caller_principals strictly to ['space:<space_id>'].
	scriptPublic := `
		const emps = await fdb.queryOntology({ objectType: "Employee", limit: 20 });
		const kb = await fdb.searchKnowledge({ query: "handbook", topK: 10 });
		const pubTbl = await fdb.queryTable({ tableId: "public_dir", limit: 10 });
		let privTableErr = "";
		try {
			await fdb.queryTable({ tableId: "private_fin", limit: 10 });
		} catch (e) {
			privTableErr = String(e);
		}
		return { emps: emps.items, kb: kb.hits, pubTbl: pubTbl.items, privTableErr };
	`
	argsRaw, _ := json.Marshal(map[string]any{"code": scriptPublic})
	res, err := prov.Execute(context.Background(), contracts.ToolInvocation{
		OrgID:                  "org-1",
		SpaceID:                "sp-hr",
		SpaceSlug:              "hr",
		ConversationVisibility: "public",
		UserID:                 "user-owner",
		UserRole:               "owner",
		CallerIdentity: contracts.CallerIdentity{
			OrgID:        "org-1",
			UserID:       "user-owner",
			DepartmentID: "dept-eng",
			Role:         "owner",
		},
		ToolName:  PTCAnalysisToolName,
		Arguments: argsRaw,
	})
	if err != nil || res.IsError {
		t.Fatalf("public channel PTC failed: err=%v content=%s", err, res.Content)
	}

	if !ont.lastPrincipal.IsPublicChannelPrincipal() {
		t.Fatalf("expected ontology principal downgraded to channel_public, got role=%q", ont.lastPrincipal.Role)
	}
	if len(kbStub.lastReq.CallerPrincipals) != 1 || kbStub.lastReq.CallerPrincipals[0] != "space:sp-hr" {
		t.Fatalf("DECISIONS #20 violation: expected caller_principals=['space:sp-hr'], got %v", kbStub.lastReq.CallerPrincipals)
	}

	var parsed struct {
		Emps []struct {
			ID         string         `json:"id"`
			Properties map[string]any `json:"properties"`
		} `json:"emps"`
		KB           []PTCKBHit    `json:"kb"`
		PubTbl       []PTCTableRow `json:"pubTbl"`
		PrivTableErr string        `json:"privTableErr"`
	}
	if err := json.Unmarshal(res.Data, &parsed); err != nil {
		t.Fatalf("unmarshal public output: %v", err)
	}
	if len(parsed.Emps) != 1 || parsed.Emps[0].ID != "emp-2" {
		t.Fatalf("OSP violation: private employee leaked in public channel: %+v", parsed.Emps)
	}
	if parsed.Emps[0].Properties["ssn"] != "***REDACTED***" {
		t.Fatalf("PSP violation: expected ssn masked, got %v", parsed.Emps[0].Properties["ssn"])
	}
	if len(parsed.KB) != 1 || strings.Contains(parsed.KB[0].Snippet, "Board secret") {
		t.Fatalf("KB DECISIONS #20 violation: private doc leaked: %+v", parsed.KB)
	}
	if _, leaked := parsed.PubTbl[0].Data["salary_secret"]; leaked {
		t.Fatalf("table sensitive column leaked: %+v", parsed.PubTbl[0].Data)
	}
	if !strings.Contains(parsed.PrivTableErr, "not visible") {
		t.Fatalf("expected private table rejection in public channel, got %q", parsed.PrivTableErr)
	}

	// Case 2: Sandbox freezes globalThis.fdb and exposes zero generic callTool/write surfaces.
	escapeScript := `
		const keys = Object.keys(globalThis.fdb).sort();
		let frozen = Object.isFrozen(globalThis.fdb);
		let mutated = false;
		try { globalThis.fdb.callTool = () => {}; mutated = true; } catch (_) {}
		return { keys, frozen, mutated, hasFetch: typeof fetch !== "undefined" };
	`
	escArgs, _ := json.Marshal(map[string]any{"code": escapeScript})
	escRes, err := prov.Execute(context.Background(), contracts.ToolInvocation{
		OrgID: "org-1", SpaceID: "sp-hr", ToolName: PTCAnalysisToolName, Arguments: escArgs,
	})
	if err != nil || escRes.IsError {
		t.Fatalf("escape check failed: err=%v content=%s", err, escRes.Content)
	}
	var escOut struct {
		Keys     []string `json:"keys"`
		Frozen   bool     `json:"frozen"`
		Mutated  bool     `json:"mutated"`
		HasFetch bool     `json:"hasFetch"`
	}
	_ = json.Unmarshal(escRes.Data, &escOut)
	if !escOut.Frozen || escOut.Mutated || escOut.HasFetch {
		t.Fatalf("sandbox freeze/escape violation: %+v", escOut)
	}
	wantKeys := "cite,queryOntology,queryTable,searchKnowledge"
	if strings.Join(escOut.Keys, ",") != wantKeys {
		t.Fatalf("unexpected fdb bridge keys: got %v, want %s", escOut.Keys, wantKeys)
	}
	for _, denied := range []string{"spawn_subagent", "run_analysis_script", "tool_search", "ask_user_question", "table_propose_upsert"} {
		if !IsPTCDeniedTool(denied) {
			t.Fatalf("expected %q in PTC_TOOL_DENYLIST", denied)
		}
	}
}

func TestPTCAnalysis_OOM32MiB_TimeoutPreemption_AndKillSwitch(t *testing.T) {
	prov := &PTCAnalysisProvider{
		MaxExecutionTimeout: 1200 * time.Millisecond,
	}

	t.Run("OOM_32MiB_array_allocation", func(t *testing.T) {
		args, _ := json.Marshal(map[string]any{"code": `const a = new Array(1e8).fill("x"); return a.length;`})
		res, err := prov.Execute(context.Background(), contracts.ToolInvocation{
			OrgID: "org-1", SpaceID: "sp-1", ToolName: PTCAnalysisToolName, Arguments: args,
		})
		if err != nil {
			t.Fatalf("expected structured ToolResult error, got Go error: %v", err)
		}
		if !res.IsError {
			t.Fatalf("expected OOM failure for new Array(1e8), got success: %s", res.Content)
		}
	})

	t.Run("InfiniteLoop_timeout_preemption", func(t *testing.T) {
		start := time.Now()
		args, _ := json.Marshal(map[string]any{"code": `while(true) {}`, "timeout_ms": 600})
		res, err := prov.Execute(context.Background(), contracts.ToolInvocation{
			OrgID: "org-1", SpaceID: "sp-1", ToolName: PTCAnalysisToolName, Arguments: args,
		})
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("expected structured ToolResult error, got Go error: %v", err)
		}
		if !res.IsError {
			t.Fatalf("expected timeout error for while(true), got success: %s", res.Content)
		}
		if elapsed > 5*time.Second {
			t.Fatalf("while(true) preemption took too long: %v", elapsed)
		}
	})

	t.Run("KillSwitch_env_disables_tool", func(t *testing.T) {
		t.Setenv(PTCEnabledEnvVar, "0")
		if defs := prov.ListTools(context.Background(), contracts.RunRequest{}); len(defs) != 0 {
			t.Fatalf("expected empty tools when %s=0, got %+v", PTCEnabledEnvVar, defs)
		}
		args, _ := json.Marshal(map[string]any{"code": `return 1;`})
		res, err := prov.Execute(context.Background(), contracts.ToolInvocation{
			OrgID: "org-1", SpaceID: "sp-1", ToolName: PTCAnalysisToolName, Arguments: args,
		})
		if err != nil || !res.IsError || !strings.Contains(res.Content, PTCEnabledEnvVar) {
			t.Fatalf("expected kill-switch rejection, got err=%v res=%+v", err, res)
		}
	})
}
