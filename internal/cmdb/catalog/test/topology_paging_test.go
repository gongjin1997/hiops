package catalog_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/cmdb/catalog"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
)

type topologyPageEnvelope struct {
	Items      []map[string]any `json:"items"`
	Total      int              `json:"total"`
	NextCursor string           `json:"nextCursor"`
}

type g05ErrorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			Fields []struct {
				Field   string `json:"field"`
				Message string `json:"message"`
			} `json:"fields"`
		} `json:"details"`
	} `json:"error"`
}

func doTopoJSON(t *testing.T, h http.Handler, method, path string, body any, cookie *http.Cookie, wantStatus int, dst any) []byte {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != wantStatus {
		t.Fatalf("%s %s: HTTP %d, want %d; body=%s", method, path, rec.Code, wantStatus, rec.Body.String())
	}
	if dst != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), dst); err != nil {
			t.Fatalf("%s %s decode %s: %v", method, path, rec.Body.String(), err)
		}
	}
	return rec.Body.Bytes()
}

func loginTopoUser(t *testing.T, h http.Handler, username, password string) *http.Cookie {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"username": username, "password": password})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/login", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login %s failed: HTTP %d %s", username, rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == httpx.SessionCookieName {
			return c
		}
	}
	t.Fatalf("login %s returned no session cookie", username)
	return nil
}

func createTopoMember(t *testing.T, h http.Handler, admin *http.Cookie, envID, username, displayName, finalPass, level string) *http.Cookie {
	t.Helper()
	var created struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
		TemporaryPassword string `json:"temporaryPassword"`
	}
	doTopoJSON(t, h, http.MethodPost, "/api/v1/accounts", map[string]any{
		"username": username,
		"name":     displayName,
	}, admin, http.StatusCreated, &created)
	if envID != "" {
		doTopoJSON(t, h, http.MethodPut, "/api/v1/system/environments/"+envID+"/members/"+created.Account.ID, map[string]any{
			"level": level,
		}, admin, http.StatusOK, nil)
	}
	tempCookie := loginTopoUser(t, h, username, created.TemporaryPassword)
	doTopoJSON(t, h, http.MethodPost, "/api/v1/me/password", map[string]any{
		"current": created.TemporaryPassword,
		"new":     finalPass,
	}, tempCookie, http.StatusOK, nil)
	return loginTopoUser(t, h, username, finalPass)
}

func assertG05Fields(t *testing.T, raw []byte, wantFields ...string) {
	t.Helper()
	var env g05ErrorEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode G05 error %s: %v", string(raw), err)
	}
	if env.Error.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("code=%q, want %q; body=%s", env.Error.Code, httpx.ErrCodeValidationFailed, string(raw))
	}
	got := map[string]bool{}
	for _, f := range env.Error.Details.Fields {
		if strings.TrimSpace(f.Message) == "" {
			t.Fatalf("empty field message for %q in %s", f.Field, string(raw))
		}
		got[f.Field] = true
	}
	for _, wf := range wantFields {
		if !got[wf] {
			t.Fatalf("missing field %q in G05 details.fields; body=%s", wf, string(raw))
		}
	}
}

func TestTopologyPagingCompatOver200AndIsolationPostgres(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const adminPass = "TopoPage-Admin!2026"
	srv, err := app.New(ctx, db, app.Options{
		AdminPassword:  adminPass,
		EnvironmentDSN: dsn,
		Delivery:       delivwire.Options{CredentialKey: strings.Repeat("7c", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	platformH := srv.Handler(nil)
	admin := loginTopoUser(t, platformH, "admin", adminPass)

	// Mount standalone paged topology handler with the exact same IAM + OpenEnvDB closures as app.Server.
	pagedMux := http.NewServeMux()
	api := catalog.V1API{
		ControlDB:   db,
		ProjectAuth: srv.IAMService().Project,
		OpenEnvDB: func(ctx context.Context, envID string) (*sql.DB, string, error) {
			target, err := srv.OpenEnvironment(ctx, envID)
			if err != nil {
				return nil, "", err
			}
			return target.DB, target.LegacyAppID(), nil
		},
	}
	pagedMux.HandleFunc("GET /api/v1/environments/{project}/cmdb/topology", api.HandleListTopologyPaged)

	// Create second environment and role-scoped members.
	var envBeta struct {
		ID string `json:"id"`
	}
	doTopoJSON(t, platformH, http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":      "topo-beta-env",
		"class":     "staging",
		"stageRoot": filepath.Join(t.TempDir(), "stage-beta"),
	}, admin, http.StatusCreated, &envBeta)

	viewerMain := createTopoMember(t, platformH, admin, "main", "topo-vw-main", "主环境只读", "TopoVwMain!2026a", "read")
	viewerBeta := createTopoMember(t, platformH, admin, envBeta.ID, "topo-vw-beta", "测试环境只读", "TopoVwBeta!2026b", "read")
	outsider := createTopoMember(t, platformH, admin, "", "topo-outsider", "无权限账号", "TopoOut!2026c", "")

	// 1. Legacy compatibility on fresh env: idle group preserved, nextCursor omitted.
	var initPage topologyPageEnvelope
	initRaw := doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology", nil, viewerMain, http.StatusOK, &initPage)
	if strings.Contains(string(initRaw), `"nextCursor"`) {
		t.Fatalf("expected nextCursor omitted when total <= 200, got %s", string(initRaw))
	}
	if initPage.Total != len(initPage.Items) || initPage.Total < 1 {
		t.Fatalf("unexpected fresh topology page: total=%d len=%d", initPage.Total, len(initPage.Items))
	}
	foundIdle := false
	for _, it := range initPage.Items {
		if it["objName"] == "空闲分组" {
			foundIdle = true
			if it["name"] != "空闲分组" || it["objId"] != "m_tenant" || it["appid"] != "cmdb_system" {
				t.Fatalf("idle group legacy fields broken: %#v", it)
			}
			if _, hasOrphan := it["orphan"]; hasOrphan {
				t.Fatalf("idle root group must not be marked orphan: %#v", it)
			}
		}
	}
	if !foundIdle {
		t.Fatalf("expected seeded idle group in fresh env topology")
	}

	// 2. Seed canonical v1 hierarchy + legacy nested child tree + legacy parent_id + stale orphan + foreign appid rows.
	var biz, cluster, mod struct {
		ID string `json:"id"`
	}
	doTopoJSON(t, platformH, http.MethodPost, "/api/v1/environments/main/cmdb/topology", map[string]any{
		"name":  "核心交易业务",
		"level": "business",
	}, admin, http.StatusCreated, &biz)
	doTopoJSON(t, platformH, http.MethodPost, "/api/v1/environments/main/cmdb/topology", map[string]any{
		"name":     "华东集群",
		"parentId": biz.ID,
		"level":    "cluster",
	}, admin, http.StatusCreated, &cluster)
	doTopoJSON(t, platformH, http.MethodPost, "/api/v1/environments/main/cmdb/topology", map[string]any{
		"name":     "清算模块",
		"parentId": cluster.ID,
		"level":    "module",
	}, admin, http.StatusCreated, &mod)

	mainEnv, err := srv.OpenEnvironment(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	mainAppID := mainEnv.LegacyAppID()

	legacyTreeRaw, _ := json.Marshal(map[string]any{
		"id":       "legacy-biz-tree-147",
		"instId":   "inst-root-147",
		"instName": "legacy-root-147",
		"objId":    "m_biz",
		"objName":  "遗留业务根",
		"appid":    mainAppID,
		"child": []map[string]any{
			{
				"instId":   "inst-child-147",
				"instName": "遗留集群子项",
				"objId":    "m_set",
			},
		},
	})
	if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO cmdb_topology_nodes(id, payload) VALUES
		('legacy-biz-tree-147', $1::jsonb),
		('legacy-parent-snake-147', jsonb_build_object('id','legacy-parent-snake-147','name','旧下划线父引用','parent_id',$2::text,'appid',$3::text)),
		('stale-orphan-cleared-147', jsonb_build_object('id','stale-orphan-cleared-147','name','恢复父节点记录','parentId',$2::text,'orphan',true,'orphanReason','stale','appid',$3::text)),
		('legacy-null-name-147', jsonb_build_object('id','legacy-null-name-147','name',NULL,'appid',$3::text)),
		('foreign-topo-appid-147', '{"id":"foreign-topo-appid-147","name":"跨环境拓扑节点A","appid":"foreign-env-app"}'::jsonb),
		('foreign-topo-camel-147', '{"id":"foreign-topo-camel-147","name":"跨环境拓扑节点B","appId":"foreign-env-app"}'::jsonb)`,
		string(legacyTreeRaw), biz.ID, mainAppID); err != nil {
		t.Fatalf("seed legacy topology rows: %v", err)
	}

	// Verify legacy compat + stale orphan clearing + foreign exclusion.
	var compatPage topologyPageEnvelope
	doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology", nil, viewerMain, http.StatusOK, &compatPage)
	byID := map[string]map[string]any{}
	for _, it := range compatPage.Items {
		id, _ := it["id"].(string)
		byID[id] = it
	}
	if _, leaked := byID["foreign-topo-appid-147"]; leaked {
		t.Fatal("foreign appid topology node leaked")
	}
	if _, leaked := byID["foreign-topo-camel-147"]; leaked {
		t.Fatal("foreign appId topology node leaked")
	}
	if byID["legacy-biz-tree-147"]["name"] != "遗留业务根" || byID["legacy-biz-tree-147"]["level"] != "business" {
		t.Fatalf("legacy nested tree not normalized: %#v", byID["legacy-biz-tree-147"])
	}
	if children, ok := byID["legacy-biz-tree-147"]["child"].([]any); !ok || len(children) != 1 {
		t.Fatalf("legacy nested child lost: %#v", byID["legacy-biz-tree-147"]["child"])
	}
	if _, hasOrphan := byID["legacy-parent-snake-147"]["orphan"]; hasOrphan {
		t.Fatalf("valid parent_id node should not be orphan: %#v", byID["legacy-parent-snake-147"])
	}
	if _, hasOrphan := byID["stale-orphan-cleared-147"]["orphan"]; hasOrphan {
		t.Fatalf("stale orphan field must be cleared when parent exists: %#v", byID["stale-orphan-cleared-147"])
	}
	if byID["legacy-null-name-147"]["name"] != "" {
		t.Fatalf("null-safe legacy name expected empty string, got %#v", byID["legacy-null-name-147"])
	}

	// 3. Exact 200 vs 201 boundary checks with default limit=200.
	// Insert a cross-page child FIRST (low seq -> page 1) whose parent will be inserted at the end (high seq -> page 2).
	if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO cmdb_topology_nodes(id, payload) VALUES
		('cross-page-child-147', jsonb_build_object('id','cross-page-child-147','name','跨页子节点','parentId','cross-page-parent-147','level','module','appid',$1::text)),
		('orphan-missing-147', jsonb_build_object('id','orphan-missing-147','name','缺失父孤儿','parentId','no-such-parent-147','level','module','appid',$1::text)),
		('orphan-foreign-parent-147', jsonb_build_object('id','orphan-foreign-parent-147','name','跨环境父孤儿','parentId','foreign-topo-appid-147','level','module','appid',$1::text)),
		('orphan-self-147', jsonb_build_object('id','orphan-self-147','name','自引用孤儿','parentId','orphan-self-147','level','module','appid',$1::text)),
		('like-literal-147', jsonb_build_object('id','like-literal-147','name','50%_literal\topo','level','cluster','appid',$1::text)),
		('like-distractor-147', jsonb_build_object('id','like-distractor-147','name','500Xliteraltopo','level','cluster','appid',$1::text))`,
		mainAppID); err != nil {
		t.Fatalf("seed special topology rows: %v", err)
	}

	var currentVisible int
	if err := mainEnv.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM cmdb_topology_nodes WHERE COALESCE(NULLIF(btrim(payload->>'appid'),''), NULLIF(btrim(payload->>'appId'),''), '') IN ('', 'cmdb_system', $1)`, mainAppID).Scan(&currentVisible); err != nil {
		t.Fatal(err)
	}
	fillTo200 := 200 - currentVisible
	if fillTo200 <= 0 {
		t.Fatalf("unexpected starting count %d", currentVisible)
	}
	for i := 1; i <= fillTo200; i++ {
		id := fmt.Sprintf("bulk-topo-%03d", i)
		if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO cmdb_topology_nodes(id, payload) VALUES ($1, jsonb_build_object('id',$1::text,'name',$2::text,'parentId',$3::text,'level','module','appid',$4::text))`,
			id, fmt.Sprintf("批量拓扑节点-%03d", i), cluster.ID, mainAppID); err != nil {
			t.Fatalf("seed bulk %d: %v", i, err)
		}
	}

	// Exactly 200 visible rows: default request MUST return 200 items, total=200, NO nextCursor!
	var exact200 topologyPageEnvelope
	raw200 := doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology", nil, viewerMain, http.StatusOK, &exact200)
	if len(exact200.Items) != 200 || exact200.Total != 200 || exact200.NextCursor != "" || strings.Contains(string(raw200), `"nextCursor"`) {
		t.Fatalf("exact 200 boundary failed: len=%d total=%d nextCursor=%q", len(exact200.Items), exact200.Total, exact200.NextCursor)
	}

	// Add 1 row (the cross-page parent!) -> 201 visible rows!
	if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO cmdb_topology_nodes(id, payload) VALUES ('cross-page-parent-147', jsonb_build_object('id','cross-page-parent-147','name','跨页父节点','level','business','appid',$1::text))`, mainAppID); err != nil {
		t.Fatal(err)
	}
	var p1Of201, p2Of201 topologyPageEnvelope
	doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology", nil, viewerMain, http.StatusOK, &p1Of201)
	if len(p1Of201.Items) != 200 || p1Of201.Total != 201 || p1Of201.NextCursor == "" {
		t.Fatalf("201 page 1 failed: len=%d total=%d nextCursor=%q", len(p1Of201.Items), p1Of201.Total, p1Of201.NextCursor)
	}
	rawP2 := doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?cursor="+url.QueryEscape(p1Of201.NextCursor), nil, viewerMain, http.StatusOK, &p2Of201)
	if len(p2Of201.Items) != 1 || p2Of201.Total != 201 || p2Of201.NextCursor != "" || strings.Contains(string(rawP2), `"nextCursor"`) {
		t.Fatalf("201 page 2 failed: len=%d total=%d nextCursor=%q", len(p2Of201.Items), p2Of201.Total, p2Of201.NextCursor)
	}
	if p2Of201.Items[0]["id"] != "cross-page-parent-147" {
		t.Fatalf("expected 201st item cross-page-parent-147, got %#v", p2Of201.Items[0]["id"])
	}

	// 4. Add 34 more rows including 3 equal-seq tie-break rows (total = 235) and traverse with limit=37.
	for i := 1; i <= 31; i++ {
		id := fmt.Sprintf("extra-topo-%03d", i)
		if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO cmdb_topology_nodes(id, payload) VALUES ($1, jsonb_build_object('id',$1::text,'name',$2::text,'parentId',$3::text,'level','module','appid',$4::text))`,
			id, fmt.Sprintf("扩展拓扑节点-%03d", i), biz.ID, mainAppID); err != nil {
			t.Fatalf("seed extra %d: %v", i, err)
		}
	}
	// Insert equal-seq rows out of alphabetical order to verify deterministic seq ASC, id ASC tie-breaking.
	if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO cmdb_topology_nodes(id, seq, payload) VALUES
		('tie-topo-c', 90000, jsonb_build_object('id','tie-topo-c','name','同序号C','parentId',$1::text,'appid',$2::text)),
		('tie-topo-a', 90000, jsonb_build_object('id','tie-topo-a','name','同序号A','parentId',$1::text,'appid',$2::text)),
		('tie-topo-b', 90000, jsonb_build_object('id','tie-topo-b','name','同序号B','parentId',$1::text,'appid',$2::text))`,
		biz.ID, mainAppID); err != nil {
		t.Fatalf("seed equal-seq tie rows: %v", err)
	}

	const wantTotal = 235
	seen := map[string]map[string]any{}
	var orderedIDs []string
	cursor := ""
	pages := 0
	for {
		pages++
		if pages > 20 {
			t.Fatalf("pagination loop exceeded 20 pages")
		}
		path := "/api/v1/environments/main/cmdb/topology?limit=37"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		var pg topologyPageEnvelope
		raw := doTopoJSON(t, pagedMux, http.MethodGet, path, nil, viewerMain, http.StatusOK, &pg)
		if pg.Total != wantTotal {
			t.Fatalf("page %d total=%d, want %d", pages, pg.Total, wantTotal)
		}
		if len(pg.Items) == 0 || len(pg.Items) > 37 {
			t.Fatalf("page %d unexpected item count=%d", pages, len(pg.Items))
		}
		for _, it := range pg.Items {
			id, _ := it["id"].(string)
			if id == "" {
				t.Fatalf("page %d item missing id: %#v", pages, it)
			}
			if _, dup := seen[id]; dup {
				t.Fatalf("duplicate topology id %q on page %d", id, pages)
			}
			seen[id] = it
			orderedIDs = append(orderedIDs, id)
		}
		if pg.NextCursor == "" {
			if strings.Contains(string(raw), `"nextCursor"`) {
				t.Fatalf("final page should omit nextCursor, got %s", string(raw))
			}
			break
		}
		cursor = pg.NextCursor
	}
	if len(seen) != wantTotal {
		t.Fatalf("collected %d unique items across %d pages, want %d", len(seen), pages, wantTotal)
	}
	// Last 3 items must be the equal-seq tie rows in exact ascending id order.
	tail := orderedIDs[len(orderedIDs)-3:]
	if tail[0] != "tie-topo-a" || tail[1] != "tie-topo-b" || tail[2] != "tie-topo-c" {
		t.Fatalf("equal-seq tie-break order wrong: got %v", tail)
	}

	// Verify boundary split right between equal-seq rows (limit=233 puts tie-topo-a on page 1, tie-topo-b/c on page 2).
	var split1, split2 topologyPageEnvelope
	doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?limit=200", nil, viewerMain, http.StatusOK, &split1)
	doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?limit=33&cursor="+url.QueryEscape(split1.NextCursor), nil, viewerMain, http.StatusOK, &split2)
	if split2.Items[len(split2.Items)-1]["id"] != "tie-topo-a" || split2.NextCursor == "" {
		t.Fatalf("expected split right after tie-topo-a, got last=%v nextCursor=%q", split2.Items[len(split2.Items)-1]["id"], split2.NextCursor)
	}
	var split3 topologyPageEnvelope
	doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?limit=33&cursor="+url.QueryEscape(split2.NextCursor), nil, viewerMain, http.StatusOK, &split3)
	if len(split3.Items) != 2 || split3.Items[0]["id"] != "tie-topo-b" || split3.Items[1]["id"] != "tie-topo-c" || split3.NextCursor != "" {
		t.Fatalf("equal-seq split page 3 wrong: len=%d items=%v next=%q", len(split3.Items), split3.Items, split3.NextCursor)
	}

	// Verify server-side orphan marking across page boundaries.
	if _, hasOrphan := seen["cross-page-child-147"]["orphan"]; hasOrphan {
		t.Fatalf("cross-page child whose valid parent lives on later page must NOT be orphan: %#v", seen["cross-page-child-147"])
	}
	if seen["orphan-missing-147"]["orphan"] != true || seen["orphan-missing-147"]["orphanReason"] != "父节点不存在或不在当前环境" {
		t.Fatalf("missing-parent orphan mismatch: %#v", seen["orphan-missing-147"])
	}
	if seen["orphan-foreign-parent-147"]["orphan"] != true || seen["orphan-foreign-parent-147"]["orphanReason"] != "父节点不存在或不在当前环境" {
		t.Fatalf("foreign-parent orphan mismatch: %#v", seen["orphan-foreign-parent-147"])
	}
	if seen["orphan-self-147"]["orphan"] != true || seen["orphan-self-147"]["orphanReason"] != "节点不能以自身为父节点" {
		t.Fatalf("self-parent orphan mismatch: %#v", seen["orphan-self-147"])
	}

	// 5. Keyword search: LIKE literal escaping + filtered pagination without false orphan flags.
	var litPage topologyPageEnvelope
	doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?q="+url.QueryEscape(`50%_literal\topo`), nil, viewerMain, http.StatusOK, &litPage)
	if litPage.Total != 1 || len(litPage.Items) != 1 || litPage.Items[0]["id"] != "like-literal-147" {
		t.Fatalf("LIKE literal escape failed: %#v", litPage)
	}
	var qChild topologyPageEnvelope
	doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?q="+url.QueryEscape("跨页子节点"), nil, viewerMain, http.StatusOK, &qChild)
	if qChild.Total != 1 || len(qChild.Items) != 1 {
		t.Fatalf("unexpected filtered child result: %#v", qChild)
	}
	if _, hasOrphan := qChild.Items[0]["orphan"]; hasOrphan {
		t.Fatalf("child filtered by ?q= whose parent exists in env must NOT be orphan: %#v", qChild.Items[0])
	}

	// 6. Permissions & cross-environment isolation.
	doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology", nil, nil, http.StatusUnauthorized, nil)
	for _, tc := range []struct {
		name   string
		path   string
		cookie *http.Cookie
	}{
		{"outsider-main", "/api/v1/environments/main/cmdb/topology", outsider},
		{"viewerMain-beta", "/api/v1/environments/" + envBeta.ID + "/cmdb/topology", viewerMain},
		{"viewerBeta-main", "/api/v1/environments/main/cmdb/topology", viewerBeta},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.AddCookie(tc.cookie)
		rec := httptest.NewRecorder()
		pagedMux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Fatalf("%s got HTTP %d, want 403 or 404; body=%s", tc.name, rec.Code, rec.Body.String())
		}
	}
	var betaPage topologyPageEnvelope
	doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/"+envBeta.ID+"/cmdb/topology", nil, viewerBeta, http.StatusOK, &betaPage)
	for _, it := range betaPage.Items {
		if id, _ := it["id"].(string); strings.HasPrefix(id, "bulk-topo-") || id == biz.ID {
			t.Fatalf("main env topology node %q leaked into env-beta", id)
		}
	}

	// 7. Cursor tampering, cross-env/subject/filter/kind replay & invalid parameter G05 422 (zero echo).
	validCursor := split1.NextCursor
	// Cross-subject replay (viewerMain cursor replayed by admin on same env).
	errSub := doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?cursor="+url.QueryEscape(validCursor), nil, admin, http.StatusUnprocessableEntity, nil)
	assertG05Fields(t, errSub, "cursor")

	// Cross-environment replay (admin's main cursor replayed on env-beta by admin).
	var adminMainP1 topologyPageEnvelope
	doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?limit=2", nil, admin, http.StatusOK, &adminMainP1)
	errEnv := doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/"+envBeta.ID+"/cmdb/topology?limit=2&cursor="+url.QueryEscape(adminMainP1.NextCursor), nil, admin, http.StatusUnprocessableEntity, nil)
	assertG05Fields(t, errEnv, "cursor")

	// Filter drift replay (unfiltered cursor replayed with ?q=).
	errDrift := doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?q=bulk&cursor="+url.QueryEscape(validCursor), nil, viewerMain, http.StatusUnprocessableEntity, nil)
	assertG05Fields(t, errDrift, "cursor")

	// Cross-kind cursor (master-data cursor replayed on topology).
	wrongKindCur := httpx.EncodeCursor(map[string]any{
		"v": 1, "kind": "config_master_data", "env": "main", "app": mainAppID, "sub": "user:admin", "seq": 1, "id": "x",
	})
	errKind := doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?cursor="+url.QueryEscape(wrongKindCur), nil, admin, http.StatusUnprocessableEntity, nil)
	assertG05Fields(t, errKind, "cursor")

	// Malformed, extra field, trailing bytes, negative seq, empty id, oversized cursor — ZERO echo!
	const secretSentinel = "SECRET_CUR_ECHO_9911"
	extraFieldCur := base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"kind":"cmdb_topology","env":"main","app":"main","sub":"x","seq":1,"id":"a","extra":1}`))
	trailingCur := base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"kind":"cmdb_topology","env":"main","app":"main","sub":"x","seq":1,"id":"a"}{"junk":true}`))
	negSeqCur := httpx.EncodeCursor(map[string]any{"v": 1, "kind": "cmdb_topology", "env": "main", "app": mainAppID, "sub": "x", "seq": -1, "id": "a"})
	oversizedCur := strings.Repeat("A", 2050) + secretSentinel
	for _, badCur := range []string{"not-valid-base64-" + secretSentinel, extraFieldCur, trailingCur, negSeqCur, oversizedCur} {
		rawErr := doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?cursor="+url.QueryEscape(badCur), nil, viewerMain, http.StatusUnprocessableEntity, nil)
		assertG05Fields(t, rawErr, "cursor")
		if strings.Contains(string(rawErr), secretSentinel) {
			t.Fatalf("error echoed malformed cursor sentinel: %s", string(rawErr))
		}
	}

	// Invalid limit & oversized q & combined errors (zero echo).
	for _, badLimit := range []string{"0", "-5", "201", "abc-" + secretSentinel} {
		rawErr := doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?limit="+url.QueryEscape(badLimit), nil, viewerMain, http.StatusUnprocessableEntity, nil)
		assertG05Fields(t, rawErr, "limit")
		if strings.Contains(string(rawErr), secretSentinel) {
			t.Fatalf("error echoed invalid limit sentinel: %s", string(rawErr))
		}
	}
	longQ := strings.Repeat("测", 201) + secretSentinel
	rawQErr := doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?q="+url.QueryEscape(longQ), nil, viewerMain, http.StatusUnprocessableEntity, nil)
	assertG05Fields(t, rawQErr, "q")
	if strings.Contains(string(rawQErr), secretSentinel) {
		t.Fatalf("error echoed oversized q sentinel: %s", string(rawQErr))
	}
	rawBoth := doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?limit=999&cursor=bad", nil, viewerMain, http.StatusUnprocessableEntity, nil)
	assertG05Fields(t, rawBoth, "limit", "cursor")
}

func mutateCursorJSON(t *testing.T, rawCur string, fn func(m map[string]any)) string {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(rawCur)
	if err != nil {
		t.Fatalf("decode real cursor: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal real cursor: %v", err)
	}
	fn(m)
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal mutated cursor: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(out)
}

func TestTopologyPagingOwnershipConflictMissingSeqAndPGTextPostgres(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const adminPass = "TopoR2-Admin!2026aa"
	srv, err := app.New(ctx, db, app.Options{
		AdminPassword:  adminPass,
		EnvironmentDSN: dsn,
		Delivery:       delivwire.Options{CredentialKey: strings.Repeat("7c", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	platformH := srv.Handler(nil)
	admin := loginTopoUser(t, platformH, "admin", adminPass)
	viewer := createTopoMember(t, platformH, admin, "main", "topo-r2-viewer", "只读复核", "TopoR2Vw!2026aa", "read")

	pagedMux := http.NewServeMux()
	api := catalog.V1API{
		ControlDB:   db,
		ProjectAuth: srv.IAMService().Project,
		OpenEnvDB: func(ctx context.Context, envID string) (*sql.DB, string, error) {
			target, err := srv.OpenEnvironment(ctx, envID)
			if err != nil {
				return nil, "", err
			}
			return target.DB, target.LegacyAppID(), nil
		},
	}
	pagedMux.HandleFunc("GET /api/v1/environments/{project}/cmdb/topology", api.HandleListTopologyPaged)

	mainEnv, err := srv.OpenEnvironment(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	mainAppID := mainEnv.LegacyAppID()

	var basePage topologyPageEnvelope
	doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology", nil, viewer, http.StatusOK, &basePage)
	baseTotal := basePage.Total

	// Seed allowed ownership variations (6 parents + 6 children = 12 visible rows)
	// AND disallowed conflicting/foreign/abnormal-type rows (9 excluded rows)
	// plus 5 visible children pointing to disallowed parents (total +17 visible rows).
	if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO cmdb_topology_nodes(id, payload) VALUES
		-- Allowed parents (6): legacy absent, blank/null, system lower, system camel, consistent dual, current+null
		('own-ok-absent', '{"id":"own-ok-absent","name":"无归属旧父"}'::jsonb),
		('own-ok-blank-null', '{"id":"own-ok-blank-null","name":"空与null归属旧父","appid":"","appId":null}'::jsonb),
		('own-ok-sys-lower', '{"id":"own-ok-sys-lower","name":"系统小写父","appid":"cmdb_system"}'::jsonb),
		('own-ok-sys-camel', '{"id":"own-ok-sys-camel","name":"系统驼峰父","appId":"cmdb_system"}'::jsonb),
		('own-ok-dual', jsonb_build_object('id','own-ok-dual','name','双字段一致父','appid',$1::text,'appId',$1::text)),
		('own-ok-cur-null', jsonb_build_object('id','own-ok-cur-null','name','本环境加null父','appid',NULL,'appId',$1::text)),
		-- Children of allowed parents (6): MUST NOT be orphan
		('child-ok-absent', jsonb_build_object('id','child-ok-absent','name','子-无归属','parentId','own-ok-absent','appid',$1::text)),
		('child-ok-blank-null', jsonb_build_object('id','child-ok-blank-null','name','子-空null','parentId','own-ok-blank-null','appid',$1::text)),
		('child-ok-sys-lower', jsonb_build_object('id','child-ok-sys-lower','name','子-系统小写','parentId','own-ok-sys-lower','appid',$1::text)),
		('child-ok-sys-camel', jsonb_build_object('id','child-ok-sys-camel','name','子-系统驼峰','parentId','own-ok-sys-camel','appid',$1::text)),
		('child-ok-dual', jsonb_build_object('id','child-ok-dual','name','子-双一致','parentId','own-ok-dual','appid',$1::text)),
		('child-ok-cur-null', jsonb_build_object('id','child-ok-cur-null','name','子-本环境null','parentId','own-ok-cur-null','appid',$1::text)),
		-- Disallowed rows (9): MUST be excluded from items, total, and parent EXISTS
		('own-bad-cur-foreign', jsonb_build_object('id','own-bad-cur-foreign','name','冲突-本与异','appid',$1::text,'appId','other-env')),
		('own-bad-foreign-cur', jsonb_build_object('id','own-bad-foreign-cur','name','冲突-异与本','appid','other-env','appId',$1::text)),
		('own-bad-cur-sys', jsonb_build_object('id','own-bad-cur-sys','name','冲突-本与系统','appid',$1::text,'appId','cmdb_system')),
		('own-bad-sys-foreign', '{"id":"own-bad-sys-foreign","name":"冲突-系统与异","appid":"cmdb_system","appId":"other-env"}'::jsonb),
		('own-bad-foreign-only', '{"id":"own-bad-foreign-only","name":"显式异环境","appid":"other-env"}'::jsonb),
		('own-bad-type-num', '{"id":"own-bad-type-num","name":"异常类型-数字","appid":123}'::jsonb),
		('own-bad-type-bool', '{"id":"own-bad-type-bool","name":"异常类型-布尔","appId":true}'::jsonb),
		('own-bad-type-arr', jsonb_build_object('id','own-bad-type-arr','name','异常类型-数组','appid',$1::text,'appId',jsonb_build_array($1::text))),
		('own-bad-type-obj', jsonb_build_object('id','own-bad-type-obj','name','异常类型-对象','appid',jsonb_build_object('env',$1::text),'appId',$1::text)),
		-- Children pointing to disallowed parents (5): MUST be visible AND marked orphan
		('child-orphan-cur-foreign', jsonb_build_object('id','child-orphan-cur-foreign','name','子-冲突本异','parentId','own-bad-cur-foreign','appid',$1::text)),
		('child-orphan-foreign-cur', jsonb_build_object('id','child-orphan-foreign-cur','name','子-冲突异本','parentId','own-bad-foreign-cur','appid',$1::text)),
		('child-orphan-cur-sys', jsonb_build_object('id','child-orphan-cur-sys','name','子-冲突本系统','parentId','own-bad-cur-sys','appid',$1::text)),
		('child-orphan-type-arr', jsonb_build_object('id','child-orphan-type-arr','name','子-异常数组父','parentId','own-bad-type-arr','appid',$1::text)),
		('child-orphan-type-num', jsonb_build_object('id','child-orphan-type-num','name','子-异常数字父','parentId','own-bad-type-num','appid',$1::text))`,
		mainAppID); err != nil {
		t.Fatalf("seed ownership conflict rows: %v", err)
	}

	var pg topologyPageEnvelope
	doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology", nil, viewer, http.StatusOK, &pg)
	wantVisible := baseTotal + 17
	if pg.Total != wantVisible || len(pg.Items) != wantVisible {
		t.Fatalf("unified visibility count mismatch: total=%d len=%d want=%d", pg.Total, len(pg.Items), wantVisible)
	}
	byID := map[string]map[string]any{}
	for _, it := range pg.Items {
		id, _ := it["id"].(string)
		byID[id] = it
	}
	for _, badID := range []string{
		"own-bad-cur-foreign", "own-bad-foreign-cur", "own-bad-cur-sys", "own-bad-sys-foreign",
		"own-bad-foreign-only", "own-bad-type-num", "own-bad-type-bool", "own-bad-type-arr", "own-bad-type-obj",
	} {
		if _, leaked := byID[badID]; leaked {
			t.Fatalf("disallowed ownership row %q leaked into topology list", badID)
		}
	}
	for _, okChild := range []string{
		"child-ok-absent", "child-ok-blank-null", "child-ok-sys-lower",
		"child-ok-sys-camel", "child-ok-dual", "child-ok-cur-null",
	} {
		row := byID[okChild]
		if row == nil {
			t.Fatalf("missing allowed child %q", okChild)
		}
		if _, hasOrphan := row["orphan"]; hasOrphan {
			t.Fatalf("child %q with valid legacy/system/env parent must not be orphan: %#v", okChild, row)
		}
	}
	for _, orphanChild := range []string{
		"child-orphan-cur-foreign", "child-orphan-foreign-cur", "child-orphan-cur-sys",
		"child-orphan-type-arr", "child-orphan-type-num",
	} {
		row := byID[orphanChild]
		if row == nil {
			t.Fatalf("missing visible child %q", orphanChild)
		}
		if row["orphan"] != true || row["orphanReason"] != "父节点不存在或不在当前环境" {
			t.Fatalf("child %q pointing to excluded parent must be marked orphan: %#v", orphanChild, row)
		}
	}

	// Environment label isolation across envId, environmentId, projectId (items, total, parent EXISTS & filtered orphan).
	for _, envKey := range []string{"envId", "environmentId", "projectId"} {
		prefix := "envlbl-topo-" + envKey + "-"
		insertEnvRow := func(suffix, k string, val any, parentID string) {
			doc := map[string]any{
				"id":    prefix + suffix,
				"name":  prefix + suffix,
				"appid": mainAppID,
			}
			if k != "" {
				doc[k] = val
			}
			if parentID != "" {
				doc["parentId"] = parentID
			}
			raw, _ := json.Marshal(doc)
			if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO cmdb_topology_nodes(id, payload) VALUES ($1, $2::jsonb)`, prefix+suffix, string(raw)); err != nil {
				t.Fatalf("seed %s%s: %v", prefix, suffix, err)
			}
		}
		insertEnvRow("local", envKey, "main", "")
		insertEnvRow("empty", envKey, "", "")
		insertEnvRow("null", envKey, nil, "")
		insertEnvRow("legacy", "", nil, "")
		insertEnvRow("other", envKey, "other-env", "")
		insertEnvRow("invalid-num", envKey, 77, "")
		insertEnvRow("invalid-arr", envKey, []string{"main"}, "")
		insertEnvRow("child-other", envKey, "main", prefix+"other")
		insertEnvRow("child-invalid", envKey, "main", prefix+"invalid-num")
		insertEnvRow("child-valid", envKey, "main", prefix+"local")

		var envPg topologyPageEnvelope
		doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?q="+url.QueryEscape(prefix), nil, viewer, http.StatusOK, &envPg)
		if envPg.Total != 7 || len(envPg.Items) != 7 {
			t.Fatalf("%s want 7/7 visible (4 roots + 3 children), got list=%d total=%d", envKey, len(envPg.Items), envPg.Total)
		}
		gotEnv := map[string]map[string]any{}
		for _, it := range envPg.Items {
			gotEnv[fmt.Sprint(it["id"])] = it
		}
		for _, excluded := range []string{"other", "invalid-num", "invalid-arr"} {
			if gotEnv[prefix+excluded] != nil {
				t.Fatalf("%s excluded row %s leaked", envKey, excluded)
			}
		}
		if _, hasOrphan := gotEnv[prefix+"child-valid"]["orphan"]; hasOrphan {
			t.Fatalf("%s child-valid must not be orphan: %#v", envKey, gotEnv[prefix+"child-valid"])
		}
		for _, orphanSuffix := range []string{"child-other", "child-invalid"} {
			if gotEnv[prefix+orphanSuffix]["orphan"] != true || gotEnv[prefix+orphanSuffix]["orphanReason"] != "父节点不存在或不在当前环境" {
				t.Fatalf("%s %s must be marked orphan: %#v", envKey, orphanSuffix, gotEnv[prefix+orphanSuffix])
			}
			var single topologyPageEnvelope
			doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?q="+url.QueryEscape(prefix+orphanSuffix), nil, viewer, http.StatusOK, &single)
			if single.Total != 1 || len(single.Items) != 1 || single.Items[0]["orphan"] != true {
				t.Fatalf("%s filtered %s must still report orphan=true: %#v", envKey, orphanSuffix, single)
			}
		}
	}

	// Obtain a REAL valid cursor for viewer on main, then test missing seq, null seq, negative seq, and NUL in cursor ID.
	var realP1 topologyPageEnvelope
	doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?limit=2", nil, viewer, http.StatusOK, &realP1)
	if realP1.NextCursor == "" {
		t.Fatal("expected real nextCursor")
	}
	missingSeqCur := mutateCursorJSON(t, realP1.NextCursor, func(m map[string]any) { delete(m, "seq") })
	nullSeqCur := mutateCursorJSON(t, realP1.NextCursor, func(m map[string]any) { m["seq"] = nil })
	negSeqCur := mutateCursorJSON(t, realP1.NextCursor, func(m map[string]any) { m["seq"] = -1 })
	nulIDCur := mutateCursorJSON(t, realP1.NextCursor, func(m map[string]any) { m["id"] = "bad\x00id" })
	for _, tc := range []struct {
		name string
		cur  string
	}{
		{"missing-seq", missingSeqCur},
		{"null-seq", nullSeqCur},
		{"neg-seq", negSeqCur},
		{"nul-in-id", nulIDCur},
	} {
		rawErr := doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?limit=2&cursor="+url.QueryEscape(tc.cur), nil, viewer, http.StatusUnprocessableEntity, nil)
		assertG05Fields(t, rawErr, "cursor")
	}

	// PG-incompatible text inputs (NUL byte, invalid UTF-8, malformed percent-escape) MUST return 422 on exact field, NEVER 500, zero echo.
	const sentinel = "SENSITIVE_NUL_TOKEN_147"
	for _, tc := range []struct {
		rawQuery string
		field    string
	}{
		{"q=" + sentinel + "%00tail", "q"},
		{"q=%00", "q"},
		{"q=%ff%fe" + sentinel, "q"},
		{"q=%ZZ" + sentinel, "q"},
		{"q=ok&q=%00" + sentinel, "q"},
		{"limit=10%00" + sentinel, "limit"},
		{"limit=%00", "limit"},
		{"limit=%ff" + sentinel, "limit"},
		{"limit=%ZZ" + sentinel, "limit"},
		{"cursor=abc%00" + sentinel, "cursor"},
		{"cursor=%00", "cursor"},
		{"cursor=%ff%fe" + sentinel, "cursor"},
		{"cursor=%ZZ" + sentinel, "cursor"},
	} {
		rawErr := doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?"+tc.rawQuery, nil, viewer, http.StatusUnprocessableEntity, nil)
		assertG05Fields(t, rawErr, tc.field)
		if strings.Contains(string(rawErr), sentinel) {
			t.Fatalf("query %q echoed sentinel in 422 body: %s", tc.rawQuery, string(rawErr))
		}
	}
}

func TestQueryTopologyPageDirectEdgeCases(t *testing.T) {
	resp, err := catalog.QueryTopologyPage(context.Background(), nil, catalog.TopologyPageQuery{EnvID: "main", AppID: "main"})
	if err != nil {
		t.Fatalf("nil DB query failed: %v", err)
	}
	if resp.Total != 0 || resp.Items == nil || len(resp.Items) != 0 || resp.NextCursor != "" {
		t.Fatalf("unexpected nil DB response: %#v", resp)
	}
	_, err = catalog.QueryTopologyPage(context.Background(), nil, catalog.TopologyPageQuery{Limit: 201})
	fe, ok := httpx.AsFieldErrors(err)
	if !ok || len(fe.List()) != 1 || fe.List()[0].Field != "limit" {
		t.Fatalf("expected limit field error, got err=%v", err)
	}
	_, err = catalog.QueryTopologyPage(context.Background(), nil, catalog.TopologyPageQuery{
		EnvID:   "main\x00",
		AppID:   string([]byte{0xff}),
		Subject: "sub\x00",
		Query:   "q\x00",
		Cursor:  "c\x00",
	})
	fe, ok = httpx.AsFieldErrors(err)
	if !ok {
		t.Fatalf("expected FieldErrors for invalid PG text, got %v", err)
	}
	gotFields := map[string]bool{}
	for _, f := range fe.List() {
		gotFields[f.Field] = true
	}
	for _, want := range []string{"envId", "appId", "subject", "q", "cursor"} {
		if !gotFields[want] {
			t.Fatalf("missing field %q in direct PG text error: %#v", want, fe.List())
		}
	}
}
