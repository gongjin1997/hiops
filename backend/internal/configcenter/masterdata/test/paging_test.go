package masterdata_test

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
	"hiops/internal/cmdb/catalog"
	"hiops/internal/configcenter/masterdata"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
)

type masterDataPageEnvelope struct {
	Items      []map[string]any `json:"items"`
	Total      int              `json:"total"`
	NextCursor string           `json:"nextCursor"`
}

type mdG05ErrorEnvelope struct {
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

func doMDJSON(t *testing.T, h http.Handler, method, path string, body any, cookie *http.Cookie, wantStatus int, dst any) []byte {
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

func loginMDUser(t *testing.T, h http.Handler, username, password string) *http.Cookie {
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

func createMDMember(t *testing.T, h http.Handler, admin *http.Cookie, envID, username, displayName, finalPass, level string) *http.Cookie {
	t.Helper()
	var created struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
		TemporaryPassword string `json:"temporaryPassword"`
	}
	doMDJSON(t, h, http.MethodPost, "/api/v1/accounts", map[string]any{
		"username": username,
		"name":     displayName,
	}, admin, http.StatusCreated, &created)
	if envID != "" {
		doMDJSON(t, h, http.MethodPut, "/api/v1/system/environments/"+envID+"/members/"+created.Account.ID, map[string]any{
			"level": level,
		}, admin, http.StatusOK, nil)
	}
	tempCookie := loginMDUser(t, h, username, created.TemporaryPassword)
	doMDJSON(t, h, http.MethodPost, "/api/v1/me/password", map[string]any{
		"current": created.TemporaryPassword,
		"new":     finalPass,
	}, tempCookie, http.StatusOK, nil)
	return loginMDUser(t, h, username, finalPass)
}

func assertMDG05Fields(t *testing.T, raw []byte, wantFields ...string) {
	t.Helper()
	var env mdG05ErrorEnvelope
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

func TestMasterDataPagingAndIsolationPostgres(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const adminPass = "MasterPage-Admin!2026"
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
	admin := loginMDUser(t, platformH, "admin", adminPass)

	// Create second environment and role-scoped members.
	var envBeta struct {
		ID string `json:"id"`
	}
	doMDJSON(t, platformH, http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":      "md-beta-env",
		"class":     "staging",
		"stageRoot": filepath.Join(t.TempDir(), "stage-beta"),
	}, admin, http.StatusCreated, &envBeta)

	viewerMain := createMDMember(t, platformH, admin, "main", "md-vw-main", "主环境只读", "MdVwMain!2026aa", "read")
	viewerBeta := createMDMember(t, platformH, admin, envBeta.ID, "md-vw-beta", "测试环境只读", "MdVwBeta!2026bb", "read")
	outsider := createMDMember(t, platformH, admin, "", "md-outsider", "无权限账号", "MdOutsider!2026c", "")

	var initPage masterDataPageEnvelope
	initRaw := doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data", nil, viewerMain, http.StatusOK, &initPage)
	if strings.Contains(string(initRaw), `"nextCursor"`) {
		t.Fatalf("expected nextCursor omitted on small list, got %s", string(initRaw))
	}
	if initPage.Total != len(initPage.Items) || initPage.Total < 1 {
		t.Fatalf("unexpected fresh master-data page: total=%d len=%d", initPage.Total, len(initPage.Items))
	}

	var ent, reg, zone struct {
		ID string `json:"id"`
	}
	doMDJSON(t, platformH, http.MethodPost, "/api/v1/environments/main/master-data", map[string]any{
		"sourceType": "enterprise",
		"sourceName": "样例总部",
		"code":       "ent-hq",
	}, admin, http.StatusCreated, &ent)
	doMDJSON(t, platformH, http.MethodPost, "/api/v1/environments/main/master-data", map[string]any{
		"sourceType": "region",
		"sourceName": "华东区",
		"parentId":   ent.ID,
		"code":       "cn-east",
	}, admin, http.StatusCreated, &reg)
	doMDJSON(t, platformH, http.MethodPost, "/api/v1/environments/main/master-data", map[string]any{
		"sourceType": "security_domain",
		"sourceName": "生产核心区",
		"parentId":   reg.ID,
		"code":       "sec-prod",
	}, admin, http.StatusCreated, &zone)

	mainEnv, err := srv.OpenEnvironment(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	mainAppID := mainEnv.LegacyAppID()

	if initPage.Total != 1 || initPage.Items[0]["code"] != "free_group" || initPage.Items[0]["appId"] != "cmdb_system" {
		t.Fatal("incorrect built-in group")
	}
	if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO config_master_data(id,app_id,source_type,source_name,updated_by)
 VALUES ('other-app-group','foreign','enterprise','独立企业','test'),
 ('md-like-literal-147',$1,'region','100%_zone\east','test')`, mainAppID); err != nil {
		t.Fatal(err)
	}
	add := func(kind, prefix, parent string, count int) {
		t.Helper()
		if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO config_master_data(id,app_id,source_type,source_name,parent_id,updated_by)
 SELECT $1::text||i,$2,$3,'批量资源'||i,$4,'test' FROM generate_series(1,$5::int)i`, prefix, mainAppID, kind, parent, count); err != nil {
			t.Fatal(err)
		}
	}
	add("region", "bulk-md-reg-", ent.ID, 195)
	// Exact 200 boundary: default limit=200 returns 200 items, total=200, NO nextCursor.
	var exact200 masterDataPageEnvelope
	raw200 := doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data", nil, viewerMain, http.StatusOK, &exact200)
	if len(exact200.Items) != 200 || exact200.Total != 200 || exact200.NextCursor != "" || strings.Contains(string(raw200), `"nextCursor"`) {
		t.Fatalf("exact 200 boundary failed: len=%d total=%d nextCursor=%q", len(exact200.Items), exact200.Total, exact200.NextCursor)
	}

	add("region", "cross-page-region-", ent.ID, 1)
	var p1Of201, p2Of201 masterDataPageEnvelope
	doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data", nil, viewerMain, http.StatusOK, &p1Of201)
	if len(p1Of201.Items) != 200 || p1Of201.Total != 201 || p1Of201.NextCursor == "" {
		t.Fatalf("201 page 1 failed: len=%d total=%d nextCursor=%q", len(p1Of201.Items), p1Of201.Total, p1Of201.NextCursor)
	}
	rawP2 := doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?cursor="+url.QueryEscape(p1Of201.NextCursor), nil, viewerMain, http.StatusOK, &p2Of201)
	if len(p2Of201.Items) != 1 || p2Of201.Total != 201 || p2Of201.NextCursor != "" || strings.Contains(string(rawP2), `"nextCursor"`) {
		t.Fatalf("201 page 2 failed: len=%d total=%d nextCursor=%q", len(p2Of201.Items), p2Of201.Total, p2Of201.NextCursor)
	}

	add("security_domain", "extra-md-zone-", reg.ID, 36)
	if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO config_master_data(id,sequence,app_id,source_type,source_name,parent_id,updated_by)
 SELECT 'md-tie-'||letter,90000,$1,'region','同序区域'||letter,$2,'test' FROM unnest(ARRAY['c','a','b'])letter`, mainAppID, ent.ID); err != nil {
		t.Fatal(err)
	}

	const wantTotal = 240
	seen := map[string]map[string]any{}
	var orderedIDs []string
	cursor := ""
	pages := 0
	for {
		pages++
		if pages > 20 {
			t.Fatalf("pagination loop exceeded 20 pages")
		}
		path := "/api/v1/environments/main/master-data?limit=41"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		var pg masterDataPageEnvelope
		raw := doMDJSON(t, platformH, http.MethodGet, path, nil, viewerMain, http.StatusOK, &pg)
		if pg.Total != wantTotal {
			t.Fatalf("page %d total=%d, want %d", pages, pg.Total, wantTotal)
		}
		if len(pg.Items) == 0 || len(pg.Items) > 41 {
			t.Fatalf("page %d unexpected item count=%d", pages, len(pg.Items))
		}
		for _, it := range pg.Items {
			id, _ := it["id"].(string)
			if _, dup := seen[id]; dup {
				t.Fatalf("duplicate master-data id %q on page %d", id, pages)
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
		t.Fatalf("collected %d unique items, want %d", len(seen), wantTotal)
	}
	tail := orderedIDs[len(orderedIDs)-3:]
	if tail[0] != "md-tie-a" || tail[1] != "md-tie-b" || tail[2] != "md-tie-c" {
		t.Fatalf("equal-sequence tie-break order wrong: %v", tail)
	}

	// Verify equal-sequence split across page boundary (200 + 38 -> last is md-tie-a; next page -> md-tie-b, md-tie-c).
	var sp1, sp2, sp3 masterDataPageEnvelope
	doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?limit=200", nil, viewerMain, http.StatusOK, &sp1)
	doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?limit=38&cursor="+url.QueryEscape(sp1.NextCursor), nil, viewerMain, http.StatusOK, &sp2)
	if sp2.Items[len(sp2.Items)-1]["id"] != "md-tie-a" || sp2.NextCursor == "" {
		t.Fatalf("expected split right after md-tie-a, got last=%v next=%q", sp2.Items[len(sp2.Items)-1]["id"], sp2.NextCursor)
	}
	doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?limit=38&cursor="+url.QueryEscape(sp2.NextCursor), nil, viewerMain, http.StatusOK, &sp3)
	if len(sp3.Items) != 2 || sp3.Items[0]["id"] != "md-tie-b" || sp3.Items[1]["id"] != "md-tie-c" || sp3.NextCursor != "" {
		t.Fatalf("equal-sequence split page 3 wrong: %#v", sp3)
	}

	if seen["other-app-group"] != nil {
		t.Fatal("foreign app in list")
	}
	if seen[reg.ID]["parentId"] != ent.ID || seen[zone.ID]["parentId"] != reg.ID || seen[ent.ID]["childCount"] != float64(200) {
		t.Fatalf("incomplete structure: %v / %v / %v", seen[ent.ID], seen[reg.ID], seen[zone.ID])
	}
	for _, field := range []string{"sourceId", "sourceParentId", "sourceGrandId", "orphan", "sourceObj"} {
		if _, ok := seen[reg.ID][field]; ok {
			t.Fatalf("unexpected field %s", field)
		}
	}
	regionSeen := map[string]map[string]any{}
	regCur := ""
	var regTotal int
	for {
		path := "/api/v1/environments/main/master-data?sourceType=region&limit=50"
		if regCur != "" {
			path += "&cursor=" + url.QueryEscape(regCur)
		}
		var pg masterDataPageEnvelope
		doMDJSON(t, platformH, http.MethodGet, path, nil, viewerMain, http.StatusOK, &pg)
		if regTotal == 0 {
			regTotal = pg.Total
		} else if pg.Total != regTotal {
			t.Fatalf("region filtered total drifted: %d vs %d", pg.Total, regTotal)
		}
		for _, it := range pg.Items {
			if it["sourceType"] != "region" {
				t.Fatalf("non-region row leaked into sourceType=region: %#v", it)
			}
			id, _ := it["id"].(string)
			if _, dup := regionSeen[id]; dup {
				t.Fatalf("duplicate region id %q", id)
			}
			regionSeen[id] = it
		}
		if pg.NextCursor == "" {
			break
		}
		regCur = pg.NextCursor
	}
	if len(regionSeen) != regTotal || regTotal < 180 {
		t.Fatalf("region filtered pagination incomplete: got %d total=%d", len(regionSeen), regTotal)
	}
	if regionSeen["cross-page-region-1"]["parentId"] != ent.ID {
		t.Fatal("filtered page lost parent ID")
	}
	var litPage masterDataPageEnvelope
	doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?q="+url.QueryEscape(`100%_zone\east`), nil, viewerMain, http.StatusOK, &litPage)
	if litPage.Total != 1 || len(litPage.Items) != 1 || litPage.Items[0]["id"] != "md-like-literal-147" {
		t.Fatalf("LIKE literal escape failed: %#v", litPage)
	}

	// 6. Permissions & cross-environment isolation.
	doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data", nil, nil, http.StatusUnauthorized, nil)
	for _, tc := range []struct {
		name   string
		path   string
		cookie *http.Cookie
	}{
		{"outsider-main", "/api/v1/environments/main/master-data", outsider},
		{"viewerMain-beta", "/api/v1/environments/" + envBeta.ID + "/master-data", viewerMain},
		{"viewerBeta-main", "/api/v1/environments/main/master-data", viewerBeta},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.AddCookie(tc.cookie)
		rec := httptest.NewRecorder()
		platformH.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Fatalf("%s got HTTP %d, want 403 or 404; body=%s", tc.name, rec.Code, rec.Body.String())
		}
	}
	var betaPage masterDataPageEnvelope
	doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/"+envBeta.ID+"/master-data", nil, viewerBeta, http.StatusOK, &betaPage)
	for _, it := range betaPage.Items {
		if id, _ := it["id"].(string); strings.HasPrefix(id, "bulk-md-reg-") || id == ent.ID {
			t.Fatalf("main env master-data node %q leaked into env-beta", id)
		}
	}

	// 7. Cursor tampering, cross-env/subject/sourceType/q/kind replay & invalid param G05 422 (zero echo).
	var regP1 masterDataPageEnvelope
	doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?sourceType=region&limit=5", nil, viewerMain, http.StatusOK, &regP1)
	if regP1.NextCursor == "" {
		t.Fatal("expected non-empty region nextCursor")
	}

	// sourceType drift.
	assertMDG05Fields(t, doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?limit=5&cursor="+url.QueryEscape(regP1.NextCursor), nil, viewerMain, http.StatusUnprocessableEntity, nil), "cursor")
	assertMDG05Fields(t, doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?sourceType=enterprise&limit=5&cursor="+url.QueryEscape(regP1.NextCursor), nil, viewerMain, http.StatusUnprocessableEntity, nil), "cursor")
	// q drift.
	assertMDG05Fields(t, doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?sourceType=region&q=foo&limit=5&cursor="+url.QueryEscape(regP1.NextCursor), nil, viewerMain, http.StatusUnprocessableEntity, nil), "cursor")
	// Cross-subject replay.
	assertMDG05Fields(t, doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?sourceType=region&limit=5&cursor="+url.QueryEscape(regP1.NextCursor), nil, admin, http.StatusUnprocessableEntity, nil), "cursor")
	// Cross-env replay.
	var adminMainP1 masterDataPageEnvelope
	doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?limit=2", nil, admin, http.StatusOK, &adminMainP1)
	assertMDG05Fields(t, doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/"+envBeta.ID+"/master-data?limit=2&cursor="+url.QueryEscape(adminMainP1.NextCursor), nil, admin, http.StatusUnprocessableEntity, nil), "cursor")
	// Cross-kind replay (topology cursor on master-data).
	topoKindCur := httpx.EncodeCursor(map[string]any{
		"v": 1, "kind": "cmdb_topology", "env": "main", "app": mainAppID, "sub": "user:admin", "seq": 1, "id": "x",
	})
	assertMDG05Fields(t, doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?cursor="+url.QueryEscape(topoKindCur), nil, admin, http.StatusUnprocessableEntity, nil), "cursor")

	// Malformed, extra field, trailing bytes, negative seq, oversized cursor — ZERO echo.
	const secretSentinel = "SECRET_MD_ECHO_7733"
	extraFieldCur := base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"kind":"config_master_data","env":"main","app":"main","sub":"x","seq":1,"id":"a","extra":1}`))
	trailingCur := base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"kind":"config_master_data","env":"main","app":"main","sub":"x","seq":1,"id":"a"}{"junk":1}`))
	negSeqCur := httpx.EncodeCursor(map[string]any{"v": 1, "kind": "config_master_data", "env": "main", "app": mainAppID, "sub": "x", "seq": -1, "id": "a"})
	oversizedCur := strings.Repeat("B", 2050) + secretSentinel
	for _, badCur := range []string{"bad-cur-" + secretSentinel, extraFieldCur, trailingCur, negSeqCur, oversizedCur} {
		rawErr := doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?cursor="+url.QueryEscape(badCur), nil, viewerMain, http.StatusUnprocessableEntity, nil)
		assertMDG05Fields(t, rawErr, "cursor")
		if strings.Contains(string(rawErr), secretSentinel) {
			t.Fatalf("error echoed malformed cursor sentinel: %s", string(rawErr))
		}
	}

	// Invalid limit, oversized q, oversized sourceType & combined fields (zero echo).
	for _, badLimit := range []string{"0", "-2", "201", "xyz-" + secretSentinel} {
		rawErr := doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?limit="+url.QueryEscape(badLimit), nil, viewerMain, http.StatusUnprocessableEntity, nil)
		assertMDG05Fields(t, rawErr, "limit")
		if strings.Contains(string(rawErr), secretSentinel) {
			t.Fatalf("error echoed invalid limit sentinel: %s", string(rawErr))
		}
	}
	rawQErr := doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?q="+url.QueryEscape(strings.Repeat("查", 201)+secretSentinel), nil, viewerMain, http.StatusUnprocessableEntity, nil)
	assertMDG05Fields(t, rawQErr, "q")
	if strings.Contains(string(rawQErr), secretSentinel) {
		t.Fatalf("error echoed oversized q sentinel: %s", string(rawQErr))
	}
	rawTypeErr := doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?sourceType="+url.QueryEscape(strings.Repeat("t", 129)+secretSentinel), nil, viewerMain, http.StatusUnprocessableEntity, nil)
	assertMDG05Fields(t, rawTypeErr, "sourceType")
	if strings.Contains(string(rawTypeErr), secretSentinel) {
		t.Fatalf("error echoed oversized sourceType sentinel: %s", string(rawTypeErr))
	}
	rawMulti := doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?limit=500&cursor=bad", nil, viewerMain, http.StatusUnprocessableEntity, nil)
	assertMDG05Fields(t, rawMulti, "limit", "cursor")
	missingSeqCur := mutateMDCursorJSON(t, regP1.NextCursor, func(m map[string]any) { delete(m, "seq") })
	nullSeqCur := mutateMDCursorJSON(t, regP1.NextCursor, func(m map[string]any) { m["seq"] = nil })
	badSeq := mutateMDCursorJSON(t, regP1.NextCursor, func(m map[string]any) { m["seq"] = -1 })
	nulIDCur := mutateMDCursorJSON(t, regP1.NextCursor, func(m map[string]any) { m["id"] = "bad\x00id" })
	for _, tc := range []struct {
		name string
		cur  string
	}{
		{"missing-seq", missingSeqCur},
		{"null-seq", nullSeqCur},
		{"neg-seq", badSeq},
		{"nul-in-id", nulIDCur},
	} {
		rawErr := doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?sourceType=region&limit=2&cursor="+url.QueryEscape(tc.cur), nil, viewerMain, http.StatusUnprocessableEntity, nil)
		assertMDG05Fields(t, rawErr, "cursor")
	}

	// PG-incompatible text inputs (NUL byte, invalid UTF-8, malformed percent-escape) MUST return 422 on exact field, NEVER 500, zero echo.
	const sentinel = "SENSITIVE_MD_NUL_147"
	for _, tc := range []struct {
		rawQuery string
		field    string
	}{
		{"q=" + sentinel + "%00tail", "q"},
		{"q=x&%71=y", "q"},
		{"limit=1&limit=2", "limit"},
		{"sourceType=enterprise&sourceType=region", "sourceType"},
		{"cursor=&cursor=", "cursor"},
		{"q=%00", "q"},
		{"q=%ff%fe" + sentinel, "q"},
		{"q=%ZZ" + sentinel, "q"},
		{"q=ok&q=%00" + sentinel, "q"},
		{"sourceType=region%00" + sentinel, "sourceType"},
		{"sourceType=%00", "sourceType"},
		{"sourceType=%ff%fe" + sentinel, "sourceType"},
		{"sourceType=%ZZ" + sentinel, "sourceType"},
		{"sourceType=region&sourceType=%00" + sentinel, "sourceType"},
		{"limit=10%00" + sentinel, "limit"},
		{"limit=%00", "limit"},
		{"limit=%ff" + sentinel, "limit"},
		{"limit=%ZZ" + sentinel, "limit"},
		{"cursor=abc%00" + sentinel, "cursor"},
		{"cursor=%00", "cursor"},
		{"cursor=%ff%fe" + sentinel, "cursor"},
		{"cursor=%ZZ" + sentinel, "cursor"},
	} {
		rawErr := doMDJSON(t, platformH, http.MethodGet, "/api/v1/environments/main/master-data?"+tc.rawQuery, nil, viewerMain, http.StatusUnprocessableEntity, nil)
		assertMDG05Fields(t, rawErr, tc.field)
		if strings.Contains(string(rawErr), sentinel) {
			t.Fatalf("query %q echoed sentinel in 422 body: %s", tc.rawQuery, string(rawErr))
		}
	}
	add("region", "extra-rows-", ent.ID, 10001)
	tree, err := catalog.LoadMasterData(ctx, mainEnv.DB, mainAppID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree[catalog.LevelRegion]) != regTotal+10001 || tree.Find(catalog.LevelRegion, "extra-rows-10001") == nil || tree.Find(catalog.LevelEnterprise, "other-app-group") != nil {
		t.Fatal("truncated or out-of-scope resource groups")
	}
}

func mutateMDCursorJSON(t *testing.T, rawCur string, fn func(m map[string]any)) string {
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

func TestQueryMasterDataPageDirectEdgeCases(t *testing.T) {
	_, err := masterdata.QueryPage(context.Background(), nil, masterdata.PageQuery{RawQuery: "limit=-1"})
	fe, ok := httpx.AsFieldErrors(err)
	if !ok || len(fe.List()) != 1 || fe.List()[0].Field != "limit" {
		t.Fatalf("expected limit field error, got err=%v", err)
	}
	_, err = masterdata.QueryPage(context.Background(), nil, masterdata.PageQuery{
		EnvID:    "main\x00",
		AppID:    string([]byte{0xff}),
		Subject:  "sub\x00",
		RawQuery: "sourceType=region%00&q=q%00&cursor=c%00",
	})
	fe, ok = httpx.AsFieldErrors(err)
	if !ok {
		t.Fatalf("expected FieldErrors for invalid PG text, got %v", err)
	}
	gotFields := map[string]bool{}
	for _, f := range fe.List() {
		gotFields[f.Field] = true
	}
	for _, want := range []string{"envId", "appId", "subject", "sourceType", "q", "cursor"} {
		if !gotFields[want] {
			t.Fatalf("missing field %q in direct PG text error: %#v", want, fe.List())
		}
	}
}
