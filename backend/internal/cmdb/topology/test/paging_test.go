package topology_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/app"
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

func TestTopologyPagingAndIsolationPostgres(t *testing.T) {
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

	pagedMux := platformH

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

	// 空闲分组只属于资源分组，业务拓扑从空树开始。
	var initPage topologyPageEnvelope
	initRaw := doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology", nil, viewerMain, http.StatusOK, &initPage)
	if strings.Contains(string(initRaw), `"nextCursor"`) {
		t.Fatalf("expected nextCursor omitted when total <= 200, got %s", string(initRaw))
	}
	if initPage.Total != len(initPage.Items) || initPage.Total != 0 || initPage.Items == nil {
		t.Fatalf("unexpected fresh topology page: total=%d len=%d", initPage.Total, len(initPage.Items))
	}

	mainEnv, err := srv.OpenEnvironment(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	mainAppID := mainEnv.EnvironmentID()
	const base = "/api/v1/environments/main/cmdb/topology"
	page := func(query string) topologyPageEnvelope {
		t.Helper()
		var p topologyPageEnvelope
		doTopoJSON(t, pagedMux, http.MethodGet, base+query, nil, viewerMain, 200, &p)
		return p
	}
	topoExec(t, mainEnv.DB, `INSERT INTO cmdb_topology_nodes(app_id,id,name,level,description,updated_by)
 SELECT $1,'node-'||i,'业务'||i,'business','第'||i||'组','seed' FROM generate_series(1,200) i`, mainAppID)
	topoExec(t, mainEnv.DB, `INSERT INTO cmdb_topology_nodes(app_id,id,name,updated_by)
 VALUES('foreign','foreign','业务','seed'),('cmdb_system','system','业务','seed')`)
	if p := page(""); p.Total != 200 || len(p.Items) != 200 || p.NextCursor != "" {
		t.Fatal("200 条应只有一页")
	}
	// 父节点在下一页。列表仍然返回上级编号，翻完整棵树再关联。
	topoExec(t, mainEnv.DB, `INSERT INTO cmdb_topology_nodes(app_id,id,name,updated_by)
 VALUES($1,'parent','50%_literal\topo','seed')`, mainAppID)
	topoExec(t, mainEnv.DB, `UPDATE cmdb_topology_nodes SET parent_id='parent',name='跨页子节点' WHERE id='node-1'`)
	split1 := page("")
	if split1.Total != 201 || len(split1.Items) != 200 || split1.Items[0]["parentId"] != "parent" || split1.NextCursor == "" {
		t.Fatal("201 条应分两页并保留父节点编号")
	}
	last := page("?cursor=" + url.QueryEscape(split1.NextCursor))
	if last.Total != 201 || len(last.Items) != 1 || last.Items[0]["id"] != "parent" || last.NextCursor != "" {
		t.Fatal("第二页应只有父节点")
	}
	topoExec(t, mainEnv.DB, `INSERT INTO cmdb_topology_nodes(app_id,id,seq,name,updated_by)
 SELECT $1,'same-'||i,1000,'同序号','seed' FROM generate_series(1,34) i`, mainAppID)
	for _, test := range []struct {
		q     string
		total int
	}{
		{"", 235}, {"业务", 199}, {"BUSINESS", 200}, {"第11组", 1}, {`50%_literal\topo`, 1}, {"同序号", 34}, {"node-131", 1}, {"跨页子节点", 1}, {"foreign", 0},
	} {
		seen := map[string]bool{}
		cursor := ""
		for {
			p := page("?q=" + url.QueryEscape(test.q) + "&limit=13&cursor=" + url.QueryEscape(cursor))
			if p.Total != test.total || len(p.Items) > 13 || p.NextCursor != "" && len(p.Items) == 0 {
				t.Fatalf("%q total=%d page=%d", test.q, p.Total, len(p.Items))
			}
			for _, row := range p.Items {
				id, _ := row["id"].(string)
				if id == "" || seen[id] || row["appid"] != mainAppID || len(row) != 8 {
					t.Fatalf("节点丢失、重复或不属于当前应用 %q", id)
				}
				seen[id] = true
			}
			if cursor = p.NextCursor; cursor == "" {
				break
			}
		}
		if len(seen) != test.total {
			t.Fatalf("%q got %d", test.q, len(seen))
		}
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
	if betaPage.Total != 0 || len(betaPage.Items) != 0 {
		t.Fatal("其他环境不应看到主环境节点")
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
	missingSeqCur := mutateCursorJSON(t, validCursor, func(m map[string]any) { delete(m, "seq") })
	nullSeqCur := mutateCursorJSON(t, validCursor, func(m map[string]any) { m["seq"] = nil })
	negative := mutateCursorJSON(t, validCursor, func(m map[string]any) { m["seq"] = -1 })
	nulIDCur := mutateCursorJSON(t, validCursor, func(m map[string]any) { m["id"] = "bad\x00id" })
	for _, tc := range []struct {
		name string
		cur  string
	}{
		{"missing-seq", missingSeqCur},
		{"null-seq", nullSeqCur},
		{"neg-seq", negative},
		{"nul-in-id", nulIDCur},
	} {
		rawErr := doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?limit=2&cursor="+url.QueryEscape(tc.cur), nil, viewerMain, http.StatusUnprocessableEntity, nil)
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
		rawErr := doTopoJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/cmdb/topology?"+tc.rawQuery, nil, viewerMain, http.StatusUnprocessableEntity, nil)
		assertG05Fields(t, rawErr, tc.field)
		if strings.Contains(string(rawErr), sentinel) {
			t.Fatalf("query %q echoed sentinel in 422 body: %s", tc.rawQuery, string(rawErr))
		}
	}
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
