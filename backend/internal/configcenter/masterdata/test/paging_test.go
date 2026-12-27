package masterdata_test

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

func TestMasterDataPagingCompatOver200AndIsolationPostgres(t *testing.T) {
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

	// Mount standalone masterdata.ServePaged with the exact same IAM + OpenEnvDB closures as app.Server.
	pagedMux := http.NewServeMux()
	openEnvDB := func(ctx context.Context, envID string) (*sql.DB, string, error) {
		target, err := srv.OpenEnvironment(ctx, envID)
		if err != nil {
			return nil, "", err
		}
		return target.DB, target.LegacyAppID(), nil
	}
	pagedMux.HandleFunc("GET /api/v1/environments/{project}/master-data", func(w http.ResponseWriter, r *http.Request) {
		masterdata.ServePaged(w, r, srv.IAMService().Project, openEnvDB)
	})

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

	// 1. Fresh environment compatibility: seeded free_group preserved, nextCursor omitted.
	var initPage masterDataPageEnvelope
	initRaw := doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data", nil, viewerMain, http.StatusOK, &initPage)
	if strings.Contains(string(initRaw), `"nextCursor"`) {
		t.Fatalf("expected nextCursor omitted on small list, got %s", string(initRaw))
	}
	if initPage.Total != len(initPage.Items) || initPage.Total < 1 {
		t.Fatalf("unexpected fresh master-data page: total=%d len=%d", initPage.Total, len(initPage.Items))
	}

	// 2. Seed canonical v1 enterprise -> region -> security_domain plus legacy formats & root sentinels & foreign appId.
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

	if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO config_master_data(id, payload) VALUES
		('legacy-root-default-147', jsonb_build_object('sourceId','src-legacy-ent-147','sourceType','enterprise','sourceName','旧默认根企业','sourceParentId','default','sourceObj',jsonb_build_object('data','legacy-ent-code'),'appId',$1::text)),
		('legacy-root-upper-147', jsonb_build_object('sourceId','src-legacy-upper-147','sourceType','enterprise','sourceName','旧大写默认根','sourceParentId','DEFAULT','appId',$1::text)),
		('legacy-root-zero-147', jsonb_build_object('sourceId','src-legacy-zero-147','sourceType','enterprise','sourceName','旧零根企业','sourceParentId','0','appId',$1::text)),
		('legacy-child-by-srcid-147', jsonb_build_object('sourceId','src-legacy-reg-147','sourceType','region','sourceName','按sourceId挂接区域','sourceParentId','src-legacy-ent-147','sourceGrandId','default','appId',$1::text)),
		('legacy-parentid-only-147', jsonb_build_object('sourceType','region','sourceName','仅parentId区域','parentId',$2::text,'appId',$1::text)),
		('stale-orphan-md-147', jsonb_build_object('sourceId','stale-orphan-md-147','sourceType','region','sourceName','恢复父节点基础数据','sourceParentId',$2::text,'orphan',true,'orphanReason','stale','appId',$1::text)),
		('nonobj-sourceobj-147', jsonb_build_object('sourceId','nonobj-sourceobj-147','sourceType','region','sourceName','非对象扩展区域','sourceParentId',$2::text,'sourceObj','raw-string','appId',$1::text)),
		('foreign-md-app-147', '{"sourceId":"foreign-ent-src","sourceType":"enterprise","sourceName":"跨环境企业A","isShare":"Y","appId":"foreign-env-app"}'::jsonb),
		('foreign-md-lower-147', '{"sourceId":"foreign-ent-lower","sourceType":"enterprise","sourceName":"跨环境企业B","appid":"foreign-env-app"}'::jsonb)`,
		mainAppID, ent.ID); err != nil {
		t.Fatalf("seed legacy master-data rows: %v", err)
	}

	var compatPage masterDataPageEnvelope
	doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data", nil, viewerMain, http.StatusOK, &compatPage)
	byID := map[string]map[string]any{}
	for _, it := range compatPage.Items {
		id, _ := it["id"].(string)
		byID[id] = it
	}
	if _, leaked := byID["foreign-md-app-147"]; leaked {
		t.Fatal("foreign appId master-data row leaked (even with isShare=Y)")
	}
	if _, leaked := byID["foreign-md-lower-147"]; leaked {
		t.Fatal("foreign appid master-data row leaked")
	}
	for _, rootID := range []string{"legacy-root-default-147", "legacy-root-upper-147", "legacy-root-zero-147", "legacy-child-by-srcid-147", "legacy-parentid-only-147", "stale-orphan-md-147"} {
		row := byID[rootID]
		if row == nil {
			t.Fatalf("missing seeded row %s", rootID)
		}
		if _, hasOrphan := row["orphan"]; hasOrphan {
			t.Fatalf("valid/root row %s must NOT be marked orphan: %#v", rootID, row)
		}
	}
	// Legacy nested sourceObj and sourceGrandId must be preserved verbatim.
	if obj, ok := byID["legacy-root-default-147"]["sourceObj"].(map[string]any); !ok || obj["data"] != "legacy-ent-code" {
		t.Fatalf("legacy sourceObj not preserved: %#v", byID["legacy-root-default-147"])
	}
	if byID["legacy-child-by-srcid-147"]["sourceGrandId"] != "default" {
		t.Fatalf("legacy sourceGrandId not preserved: %#v", byID["legacy-child-by-srcid-147"])
	}

	// 3. Seed cross-page child + true orphans + LIKE literal rows, then verify exact 200 vs 201 boundaries.
	if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO config_master_data(id, payload) VALUES
		('cross-page-region-147', jsonb_build_object('sourceId','cross-page-region-147','sourceType','region','sourceName','跨页区域','sourceParentId','src-cross-page-ent-147','appId',$1::text)),
		('orphan-md-missing-147', jsonb_build_object('sourceId','orphan-md-missing-147','sourceType','region','sourceName','缺失父区域','sourceParentId','missing-ent-404','appId',$1::text)),
		('orphan-md-foreign-147', jsonb_build_object('sourceId','orphan-md-foreign-147','sourceType','region','sourceName','跨环境父区域','sourceParentId','foreign-ent-src','appId',$1::text)),
		('orphan-md-self-id-147', jsonb_build_object('sourceId','src-other-147','sourceType','region','sourceName','按id自引用区域','sourceParentId','orphan-md-self-id-147','appId',$1::text)),
		('orphan-md-self-src-147', jsonb_build_object('sourceId','src-self-ref-147','sourceType','region','sourceName','按sourceId自引用区域','sourceParentId','src-self-ref-147','appId',$1::text)),
		('md-like-literal-147', jsonb_build_object('sourceId','md-like-literal-147','sourceType','security_domain','sourceName','100%_zone\east','code','z_100%','sourceParentId',$2::text,'appId',$1::text)),
		('md-like-distractor-147', jsonb_build_object('sourceId','md-like-distractor-147','sourceType','security_domain','sourceName','1000Xzoneeast','code','z01000','sourceParentId',$2::text,'appId',$1::text))`,
		mainAppID, reg.ID); err != nil {
		t.Fatalf("seed special master-data rows: %v", err)
	}

	var currentVisible int
	if err := mainEnv.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM config_master_data WHERE COALESCE(NULLIF(btrim(payload->>'appId'),''), NULLIF(btrim(payload->>'appid'),''), '') IN ('', 'cmdb_system', $1)`, mainAppID).Scan(&currentVisible); err != nil {
		t.Fatal(err)
	}
	fillTo200 := 200 - currentVisible
	if fillTo200 <= 0 {
		t.Fatalf("unexpected starting count %d", currentVisible)
	}
	for i := 1; i <= fillTo200; i++ {
		id := fmt.Sprintf("bulk-md-reg-%03d", i)
		if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO config_master_data(id, payload) VALUES ($1, jsonb_build_object('sourceId',$1::text,'sourceType','region','sourceName',$2::text,'sourceParentId',$3::text,'code',$4::text,'appId',$5::text))`,
			id, fmt.Sprintf("批量区域-%03d", i), ent.ID, fmt.Sprintf("reg-%03d", i), mainAppID); err != nil {
			t.Fatalf("seed bulk md %d: %v", i, err)
		}
	}

	// Exact 200 boundary: default limit=200 returns 200 items, total=200, NO nextCursor.
	var exact200 masterDataPageEnvelope
	raw200 := doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data", nil, viewerMain, http.StatusOK, &exact200)
	if len(exact200.Items) != 200 || exact200.Total != 200 || exact200.NextCursor != "" || strings.Contains(string(raw200), `"nextCursor"`) {
		t.Fatalf("exact 200 boundary failed: len=%d total=%d nextCursor=%q", len(exact200.Items), exact200.Total, exact200.NextCursor)
	}

	// Add 1 row (the enterprise parent for cross-page-region-147, matched by sourceId!) -> 201 rows.
	if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO config_master_data(id, payload) VALUES ('cross-page-ent-row-147', jsonb_build_object('sourceId','src-cross-page-ent-147','sourceType','enterprise','sourceName','跨页企业父节点','sourceParentId','default','appId',$1::text))`, mainAppID); err != nil {
		t.Fatal(err)
	}
	var p1Of201, p2Of201 masterDataPageEnvelope
	doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data", nil, viewerMain, http.StatusOK, &p1Of201)
	if len(p1Of201.Items) != 200 || p1Of201.Total != 201 || p1Of201.NextCursor == "" {
		t.Fatalf("201 page 1 failed: len=%d total=%d nextCursor=%q", len(p1Of201.Items), p1Of201.Total, p1Of201.NextCursor)
	}
	rawP2 := doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?cursor="+url.QueryEscape(p1Of201.NextCursor), nil, viewerMain, http.StatusOK, &p2Of201)
	if len(p2Of201.Items) != 1 || p2Of201.Total != 201 || p2Of201.NextCursor != "" || strings.Contains(string(rawP2), `"nextCursor"`) {
		t.Fatalf("201 page 2 failed: len=%d total=%d nextCursor=%q", len(p2Of201.Items), p2Of201.Total, p2Of201.NextCursor)
	}

	// 4. Add 39 more rows including 3 equal-sequence tie-break rows (total = 240) and traverse with limit=41.
	for i := 1; i <= 36; i++ {
		id := fmt.Sprintf("extra-md-zone-%03d", i)
		if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO config_master_data(id, payload) VALUES ($1, jsonb_build_object('sourceId',$1::text,'sourceType','security_domain','sourceName',$2::text,'sourceParentId',$3::text,'appId',$4::text))`,
			id, fmt.Sprintf("扩展安全域-%03d", i), reg.ID, mainAppID); err != nil {
			t.Fatalf("seed extra md %d: %v", i, err)
		}
	}
	if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO config_master_data(id, sequence, payload) VALUES
		('md-tie-c', 90000, jsonb_build_object('sourceId','md-tie-c','sourceType','region','sourceName','同序区域C','sourceParentId',$1::text,'appId',$2::text)),
		('md-tie-a', 90000, jsonb_build_object('sourceId','md-tie-a','sourceType','region','sourceName','同序区域A','sourceParentId',$1::text,'appId',$2::text)),
		('md-tie-b', 90000, jsonb_build_object('sourceId','md-tie-b','sourceType','region','sourceName','同序区域B','sourceParentId',$1::text,'appId',$2::text))`,
		ent.ID, mainAppID); err != nil {
		t.Fatalf("seed equal-sequence rows: %v", err)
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
		raw := doMDJSON(t, pagedMux, http.MethodGet, path, nil, viewerMain, http.StatusOK, &pg)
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
	doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?limit=200", nil, viewerMain, http.StatusOK, &sp1)
	doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?limit=38&cursor="+url.QueryEscape(sp1.NextCursor), nil, viewerMain, http.StatusOK, &sp2)
	if sp2.Items[len(sp2.Items)-1]["id"] != "md-tie-a" || sp2.NextCursor == "" {
		t.Fatalf("expected split right after md-tie-a, got last=%v next=%q", sp2.Items[len(sp2.Items)-1]["id"], sp2.NextCursor)
	}
	doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?limit=38&cursor="+url.QueryEscape(sp2.NextCursor), nil, viewerMain, http.StatusOK, &sp3)
	if len(sp3.Items) != 2 || sp3.Items[0]["id"] != "md-tie-b" || sp3.Items[1]["id"] != "md-tie-c" || sp3.NextCursor != "" {
		t.Fatalf("equal-sequence split page 3 wrong: %#v", sp3)
	}

	// Verify orphan marking across pages and across sourceType filter.
	if _, hasOrphan := seen["cross-page-region-147"]["orphan"]; hasOrphan {
		t.Fatalf("cross-page region whose enterprise parent exists on page 2 must NOT be orphan: %#v", seen["cross-page-region-147"])
	}
	if seen["orphan-md-missing-147"]["orphan"] != true || seen["orphan-md-missing-147"]["orphanReason"] != "父节点不存在或不在当前环境" {
		t.Fatalf("missing parent orphan mismatch: %#v", seen["orphan-md-missing-147"])
	}
	if seen["orphan-md-foreign-147"]["orphan"] != true || seen["orphan-md-foreign-147"]["orphanReason"] != "父节点不存在或不在当前环境" {
		t.Fatalf("foreign parent orphan mismatch: %#v", seen["orphan-md-foreign-147"])
	}
	if seen["orphan-md-self-id-147"]["orphan"] != true || seen["orphan-md-self-id-147"]["orphanReason"] != "节点不能以自身为父节点" {
		t.Fatalf("self-id parent orphan mismatch: %#v", seen["orphan-md-self-id-147"])
	}
	if seen["orphan-md-self-src-147"]["orphan"] != true || seen["orphan-md-self-src-147"]["orphanReason"] != "节点不能以自身为父节点" {
		t.Fatalf("self-sourceId parent orphan mismatch: %#v", seen["orphan-md-self-src-147"])
	}

	// 5. ?sourceType=region pagination + no false orphan when parent has sourceType=enterprise + ?q= literal LIKE escape.
	regionSeen := map[string]map[string]any{}
	regCur := ""
	var regTotal int
	for {
		path := "/api/v1/environments/main/master-data?sourceType=region&limit=50"
		if regCur != "" {
			path += "&cursor=" + url.QueryEscape(regCur)
		}
		var pg masterDataPageEnvelope
		doMDJSON(t, pagedMux, http.MethodGet, path, nil, viewerMain, http.StatusOK, &pg)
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
	if _, hasOrphan := regionSeen["cross-page-region-147"]["orphan"]; hasOrphan {
		t.Fatalf("region filtered by ?sourceType=region must NOT falsely mark orphan when enterprise parent exists: %#v", regionSeen["cross-page-region-147"])
	}
	var litPage masterDataPageEnvelope
	doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?q="+url.QueryEscape(`100%_zone\east`), nil, viewerMain, http.StatusOK, &litPage)
	if litPage.Total != 1 || len(litPage.Items) != 1 || litPage.Items[0]["id"] != "md-like-literal-147" {
		t.Fatalf("LIKE literal escape failed: %#v", litPage)
	}

	// 6. Permissions & cross-environment isolation.
	doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data", nil, nil, http.StatusUnauthorized, nil)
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
		pagedMux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Fatalf("%s got HTTP %d, want 403 or 404; body=%s", tc.name, rec.Code, rec.Body.String())
		}
	}
	var betaPage masterDataPageEnvelope
	doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/"+envBeta.ID+"/master-data", nil, viewerBeta, http.StatusOK, &betaPage)
	for _, it := range betaPage.Items {
		if id, _ := it["id"].(string); strings.HasPrefix(id, "bulk-md-reg-") || id == ent.ID {
			t.Fatalf("main env master-data node %q leaked into env-beta", id)
		}
	}

	// 7. Cursor tampering, cross-env/subject/sourceType/q/kind replay & invalid param G05 422 (zero echo).
	var regP1 masterDataPageEnvelope
	doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?sourceType=region&limit=5", nil, viewerMain, http.StatusOK, &regP1)
	if regP1.NextCursor == "" {
		t.Fatal("expected non-empty region nextCursor")
	}

	// sourceType drift.
	assertMDG05Fields(t, doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?limit=5&cursor="+url.QueryEscape(regP1.NextCursor), nil, viewerMain, http.StatusUnprocessableEntity, nil), "cursor")
	assertMDG05Fields(t, doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?sourceType=enterprise&limit=5&cursor="+url.QueryEscape(regP1.NextCursor), nil, viewerMain, http.StatusUnprocessableEntity, nil), "cursor")
	// q drift.
	assertMDG05Fields(t, doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?sourceType=region&q=foo&limit=5&cursor="+url.QueryEscape(regP1.NextCursor), nil, viewerMain, http.StatusUnprocessableEntity, nil), "cursor")
	// Cross-subject replay.
	assertMDG05Fields(t, doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?sourceType=region&limit=5&cursor="+url.QueryEscape(regP1.NextCursor), nil, admin, http.StatusUnprocessableEntity, nil), "cursor")
	// Cross-env replay.
	var adminMainP1 masterDataPageEnvelope
	doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?limit=2", nil, admin, http.StatusOK, &adminMainP1)
	assertMDG05Fields(t, doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/"+envBeta.ID+"/master-data?limit=2&cursor="+url.QueryEscape(adminMainP1.NextCursor), nil, admin, http.StatusUnprocessableEntity, nil), "cursor")
	// Cross-kind replay (topology cursor on master-data).
	topoKindCur := httpx.EncodeCursor(map[string]any{
		"v": 1, "kind": "cmdb_topology", "env": "main", "app": mainAppID, "sub": "user:admin", "seq": 1, "id": "x",
	})
	assertMDG05Fields(t, doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?cursor="+url.QueryEscape(topoKindCur), nil, admin, http.StatusUnprocessableEntity, nil), "cursor")

	// Malformed, extra field, trailing bytes, negative seq, oversized cursor — ZERO echo.
	const secretSentinel = "SECRET_MD_ECHO_7733"
	extraFieldCur := base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"kind":"config_master_data","env":"main","app":"main","sub":"x","seq":1,"id":"a","extra":1}`))
	trailingCur := base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"kind":"config_master_data","env":"main","app":"main","sub":"x","seq":1,"id":"a"}{"junk":1}`))
	negSeqCur := httpx.EncodeCursor(map[string]any{"v": 1, "kind": "config_master_data", "env": "main", "app": mainAppID, "sub": "x", "seq": -1, "id": "a"})
	oversizedCur := strings.Repeat("B", 2050) + secretSentinel
	for _, badCur := range []string{"bad-cur-" + secretSentinel, extraFieldCur, trailingCur, negSeqCur, oversizedCur} {
		rawErr := doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?cursor="+url.QueryEscape(badCur), nil, viewerMain, http.StatusUnprocessableEntity, nil)
		assertMDG05Fields(t, rawErr, "cursor")
		if strings.Contains(string(rawErr), secretSentinel) {
			t.Fatalf("error echoed malformed cursor sentinel: %s", string(rawErr))
		}
	}

	// Invalid limit, oversized q, oversized sourceType & combined fields (zero echo).
	for _, badLimit := range []string{"0", "-2", "201", "xyz-" + secretSentinel} {
		rawErr := doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?limit="+url.QueryEscape(badLimit), nil, viewerMain, http.StatusUnprocessableEntity, nil)
		assertMDG05Fields(t, rawErr, "limit")
		if strings.Contains(string(rawErr), secretSentinel) {
			t.Fatalf("error echoed invalid limit sentinel: %s", string(rawErr))
		}
	}
	rawQErr := doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?q="+url.QueryEscape(strings.Repeat("查", 201)+secretSentinel), nil, viewerMain, http.StatusUnprocessableEntity, nil)
	assertMDG05Fields(t, rawQErr, "q")
	if strings.Contains(string(rawQErr), secretSentinel) {
		t.Fatalf("error echoed oversized q sentinel: %s", string(rawQErr))
	}
	rawTypeErr := doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?sourceType="+url.QueryEscape(strings.Repeat("t", 129)+secretSentinel), nil, viewerMain, http.StatusUnprocessableEntity, nil)
	assertMDG05Fields(t, rawTypeErr, "sourceType")
	if strings.Contains(string(rawTypeErr), secretSentinel) {
		t.Fatalf("error echoed oversized sourceType sentinel: %s", string(rawTypeErr))
	}
	rawMulti := doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?limit=500&cursor=bad", nil, viewerMain, http.StatusUnprocessableEntity, nil)
	assertMDG05Fields(t, rawMulti, "limit", "cursor")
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

func TestMasterDataPagingOwnershipConflictMissingSeqAndPGTextPostgres(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const adminPass = "MasterR2-Admin!2026a"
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
	viewer := createMDMember(t, platformH, admin, "main", "md-r2-viewer", "基础数据只读复核", "MdR2Vw!2026aaaa", "read")

	pagedMux := http.NewServeMux()
	openEnvDB := func(ctx context.Context, envID string) (*sql.DB, string, error) {
		target, err := srv.OpenEnvironment(ctx, envID)
		if err != nil {
			return nil, "", err
		}
		return target.DB, target.LegacyAppID(), nil
	}
	pagedMux.HandleFunc("GET /api/v1/environments/{project}/master-data", func(w http.ResponseWriter, r *http.Request) {
		masterdata.ServePaged(w, r, srv.IAMService().Project, openEnvDB)
	})

	mainEnv, err := srv.OpenEnvironment(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	mainAppID := mainEnv.LegacyAppID()

	var basePage masterDataPageEnvelope
	doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data", nil, viewer, http.StatusOK, &basePage)
	baseTotal := basePage.Total

	// Seed allowed ownership variations (6 parents + 6 children = 12 visible rows)
	// AND disallowed conflicting/foreign/abnormal-type rows (9 excluded rows)
	// plus 5 visible children pointing to disallowed parents (total +17 visible rows).
	if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO config_master_data(id, payload) VALUES
		-- Allowed parents (6)
		('md-ok-absent', '{"sourceId":"src-md-ok-absent","sourceType":"enterprise","sourceName":"无归属旧企业","sourceParentId":"default"}'::jsonb),
		('md-ok-blank-null', '{"sourceId":"src-md-ok-blank-null","sourceType":"enterprise","sourceName":"空与null旧企业","sourceParentId":"","appId":"","appid":null}'::jsonb),
		('md-ok-sys-camel', '{"sourceId":"src-md-ok-sys-camel","sourceType":"enterprise","sourceName":"系统驼峰企业","sourceParentId":"0","appId":"cmdb_system"}'::jsonb),
		('md-ok-sys-lower', '{"sourceId":"src-md-ok-sys-lower","sourceType":"enterprise","sourceName":"系统小写企业","appid":"cmdb_system"}'::jsonb),
		('md-ok-dual', jsonb_build_object('sourceId','src-md-ok-dual','sourceType','enterprise','sourceName','双字段一致企业','appId',$1::text,'appid',$1::text)),
		('md-ok-cur-null', jsonb_build_object('sourceId','src-md-ok-cur-null','sourceType','enterprise','sourceName','本环境加null企业','appId',$1::text,'appid',NULL)),
		-- Children of allowed parents (6, matched by sourceId): MUST NOT be orphan
		('md-child-ok-absent', jsonb_build_object('sourceId','md-child-ok-absent','sourceType','region','sourceName','区域-无归属','sourceParentId','src-md-ok-absent','appId',$1::text)),
		('md-child-ok-blank-null', jsonb_build_object('sourceId','md-child-ok-blank-null','sourceType','region','sourceName','区域-空null','sourceParentId','src-md-ok-blank-null','appId',$1::text)),
		('md-child-ok-sys-camel', jsonb_build_object('sourceId','md-child-ok-sys-camel','sourceType','region','sourceName','区域-系统驼峰','sourceParentId','src-md-ok-sys-camel','appId',$1::text)),
		('md-child-ok-sys-lower', jsonb_build_object('sourceId','md-child-ok-sys-lower','sourceType','region','sourceName','区域-系统小写','sourceParentId','src-md-ok-sys-lower','appId',$1::text)),
		('md-child-ok-dual', jsonb_build_object('sourceId','md-child-ok-dual','sourceType','region','sourceName','区域-双一致','sourceParentId','src-md-ok-dual','appId',$1::text)),
		('md-child-ok-cur-null', jsonb_build_object('sourceId','md-child-ok-cur-null','sourceType','region','sourceName','区域-本环境null','sourceParentId','src-md-ok-cur-null','appId',$1::text)),
		-- Disallowed rows (9): MUST be excluded from items, total, and parent EXISTS
		('md-bad-cur-foreign', jsonb_build_object('sourceId','src-md-bad-cur-foreign','sourceType','enterprise','sourceName','冲突-本与异','appId',$1::text,'appid','other-env')),
		('md-bad-foreign-cur', jsonb_build_object('sourceId','src-md-bad-foreign-cur','sourceType','enterprise','sourceName','冲突-异与本','appId','other-env','appid',$1::text)),
		('md-bad-cur-sys', jsonb_build_object('sourceId','src-md-bad-cur-sys','sourceType','enterprise','sourceName','冲突-本与系统','appId',$1::text,'appid','cmdb_system')),
		('md-bad-sys-foreign', '{"sourceId":"src-md-bad-sys-foreign","sourceType":"enterprise","sourceName":"冲突-系统与异","appId":"cmdb_system","appid":"other-env"}'::jsonb),
		('md-bad-foreign-only', '{"sourceId":"src-md-bad-foreign-only","sourceType":"enterprise","sourceName":"显式异环境","appId":"other-env","isShare":"Y"}'::jsonb),
		('md-bad-type-num', '{"sourceId":"src-md-bad-type-num","sourceType":"enterprise","sourceName":"异常类型-数字","appId":42}'::jsonb),
		('md-bad-type-bool', '{"sourceId":"src-md-bad-type-bool","sourceType":"enterprise","sourceName":"异常类型-布尔","appid":false}'::jsonb),
		('md-bad-type-arr', jsonb_build_object('sourceId','src-md-bad-type-arr','sourceType','enterprise','sourceName','异常类型-数组','appId',$1::text,'appid',jsonb_build_array($1::text))),
		('md-bad-type-obj', jsonb_build_object('sourceId','src-md-bad-type-obj','sourceType','enterprise','sourceName','异常类型-对象','appId',jsonb_build_object('env',$1::text),'appid',$1::text)),
		-- Children pointing to disallowed parents (5): MUST be visible AND marked orphan
		('md-child-orphan-cur-foreign', jsonb_build_object('sourceId','md-child-orphan-cur-foreign','sourceType','region','sourceName','子-冲突本异','sourceParentId','src-md-bad-cur-foreign','appId',$1::text)),
		('md-child-orphan-foreign-cur', jsonb_build_object('sourceId','md-child-orphan-foreign-cur','sourceType','region','sourceName','子-冲突异本','sourceParentId','src-md-bad-foreign-cur','appId',$1::text)),
		('md-child-orphan-cur-sys', jsonb_build_object('sourceId','md-child-orphan-cur-sys','sourceType','region','sourceName','子-冲突本系统','sourceParentId','src-md-bad-cur-sys','appId',$1::text)),
		('md-child-orphan-type-arr', jsonb_build_object('sourceId','md-child-orphan-type-arr','sourceType','region','sourceName','子-异常数组父','sourceParentId','src-md-bad-type-arr','appId',$1::text)),
		('md-child-orphan-type-num', jsonb_build_object('sourceId','md-child-orphan-type-num','sourceType','region','sourceName','子-异常数字父','sourceParentId','src-md-bad-type-num','appId',$1::text))`,
		mainAppID); err != nil {
		t.Fatalf("seed ownership conflict rows: %v", err)
	}

	var pg masterDataPageEnvelope
	doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data", nil, viewer, http.StatusOK, &pg)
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
		"md-bad-cur-foreign", "md-bad-foreign-cur", "md-bad-cur-sys", "md-bad-sys-foreign",
		"md-bad-foreign-only", "md-bad-type-num", "md-bad-type-bool", "md-bad-type-arr", "md-bad-type-obj",
	} {
		if _, leaked := byID[badID]; leaked {
			t.Fatalf("disallowed ownership row %q leaked into master-data list", badID)
		}
	}
	for _, okChild := range []string{
		"md-child-ok-absent", "md-child-ok-blank-null", "md-child-ok-sys-camel",
		"md-child-ok-sys-lower", "md-child-ok-dual", "md-child-ok-cur-null",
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
		"md-child-orphan-cur-foreign", "md-child-orphan-foreign-cur", "md-child-orphan-cur-sys",
		"md-child-orphan-type-arr", "md-child-orphan-type-num",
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
		prefix := "envlbl-md-" + envKey + "-"
		insertEnvRow := func(suffix, k string, val any, parentID string) {
			doc := map[string]any{
				"sourceId":   prefix + suffix,
				"sourceType": "region",
				"sourceName": prefix + suffix,
				"appId":      mainAppID,
			}
			if k != "" {
				doc[k] = val
			}
			if parentID != "" {
				doc["sourceParentId"] = parentID
			}
			raw, _ := json.Marshal(doc)
			if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO config_master_data(id, payload) VALUES ($1, $2::jsonb)`, prefix+suffix, string(raw)); err != nil {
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

		var envPg masterDataPageEnvelope
		doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?q="+url.QueryEscape(prefix), nil, viewer, http.StatusOK, &envPg)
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
			var single masterDataPageEnvelope
			doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?q="+url.QueryEscape(prefix+orphanSuffix), nil, viewer, http.StatusOK, &single)
			if single.Total != 1 || len(single.Items) != 1 || single.Items[0]["orphan"] != true {
				t.Fatalf("%s filtered %s must still report orphan=true: %#v", envKey, orphanSuffix, single)
			}
		}
	}

	// Obtain a REAL valid cursor for viewer on main, then test missing seq, null seq, negative seq, and NUL in cursor ID.
	var realP1 masterDataPageEnvelope
	doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?sourceType=region&limit=2", nil, viewer, http.StatusOK, &realP1)
	if realP1.NextCursor == "" {
		t.Fatal("expected real nextCursor")
	}
	missingSeqCur := mutateMDCursorJSON(t, realP1.NextCursor, func(m map[string]any) { delete(m, "seq") })
	nullSeqCur := mutateMDCursorJSON(t, realP1.NextCursor, func(m map[string]any) { m["seq"] = nil })
	negSeqCur := mutateMDCursorJSON(t, realP1.NextCursor, func(m map[string]any) { m["seq"] = -1 })
	nulIDCur := mutateMDCursorJSON(t, realP1.NextCursor, func(m map[string]any) { m["id"] = "bad\x00id" })
	for _, tc := range []struct {
		name string
		cur  string
	}{
		{"missing-seq", missingSeqCur},
		{"null-seq", nullSeqCur},
		{"neg-seq", negSeqCur},
		{"nul-in-id", nulIDCur},
	} {
		rawErr := doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?sourceType=region&limit=2&cursor="+url.QueryEscape(tc.cur), nil, viewer, http.StatusUnprocessableEntity, nil)
		assertMDG05Fields(t, rawErr, "cursor")
	}

	// PG-incompatible text inputs (NUL byte, invalid UTF-8, malformed percent-escape) MUST return 422 on exact field, NEVER 500, zero echo.
	const sentinel = "SENSITIVE_MD_NUL_147"
	for _, tc := range []struct {
		rawQuery string
		field    string
	}{
		{"q=" + sentinel + "%00tail", "q"},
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
		rawErr := doMDJSON(t, pagedMux, http.MethodGet, "/api/v1/environments/main/master-data?"+tc.rawQuery, nil, viewer, http.StatusUnprocessableEntity, nil)
		assertMDG05Fields(t, rawErr, tc.field)
		if strings.Contains(string(rawErr), sentinel) {
			t.Fatalf("query %q echoed sentinel in 422 body: %s", tc.rawQuery, string(rawErr))
		}
	}
}

func TestQueryMasterDataPageDirectEdgeCases(t *testing.T) {
	resp, err := masterdata.QueryPageForTest(context.Background(), nil, masterdata.PageQuery{EnvID: "main", AppID: "main"})
	if err != nil {
		t.Fatalf("nil DB query failed: %v", err)
	}
	if resp.Total != 0 || resp.Items == nil || len(resp.Items) != 0 || resp.NextCursor != "" {
		t.Fatalf("unexpected nil DB response: %#v", resp)
	}
	_, err = masterdata.QueryPageForTest(context.Background(), nil, masterdata.PageQuery{Limit: -1})
	fe, ok := httpx.AsFieldErrors(err)
	if !ok || len(fe.List()) != 1 || fe.List()[0].Field != "limit" {
		t.Fatalf("expected limit field error, got err=%v", err)
	}
	_, err = masterdata.QueryPageForTest(context.Background(), nil, masterdata.PageQuery{
		EnvID:      "main\x00",
		AppID:      string([]byte{0xff}),
		Subject:    "sub\x00",
		SourceType: "region\x00",
		Query:      "q\x00",
		Cursor:     "c\x00",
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
