package observe_test

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func TestOverviewAttentionExpiredPrecheckTitleAndOwnershipPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := h.EnvID
	otherEnv := "main"
	if env == otherEnv {
		t.Fatalf("expected harness env != main, got %q", env)
	}

	const (
		platVerID        = "abed81fa2483431f622813063940702a"
		localVerID       = "da3b0a03303fa115d61f52cb0c14a90d"
		foreignEnvVerID  = "ef94f3012be9f7026d181d239dcbbb8b"
		wrongProdVerID   = "8b1ed51ff26904164d75d45579afac5e"
		importingVerID   = "4c81c15438e4750e03e34df5e6051f32"
		corruptScopeID   = "afc0e7679bf817d43b78a6a714d3251b"
		missingVerID     = "20c2c4f8cd9c6f71721b7a4bf133a465"
		foreignEnvOnlyID = "8bf399ea65d1f0869329c42c9303b2c8"
	)

	const (
		canaryForeignVer  = "FOREIGN_ENV_SECRET_VER_9_9"
		canaryWrongProd   = "WRONG_PROD_SECRET_VER_8_8"
		canaryImporting   = "IMPORTING_SECRET_VER_7_7"
		canaryCorrupt     = "CORRUPT_SCOPE_SECRET_VER_6_6"
		canaryForeignOnly = "FOREIGN_ONLY_SECRET_VER_5_5"
	)

	digest := strings.Repeat("a", 64)
	u01Exec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,name,version,format_version,scope,env_id,status,manifest_sha256) VALUES
		($1,'redis-cluster-native','Redis 集群','2.0.5',2,'platform','','ready',$8),
		($2,'legacy-erp','旧版 ERP','1.0.2',1,'env_local',$9,'ready',$8),
		($3,'legacy-erp','他环境旧版',$11,1,'env_local',$10,'ready',$8),
		($4,'other-secret-product','其他产品',$12,2,'platform','','ready',$8),
		($5,'redis-sentinel','导入中版本',$13,2,'platform','','importing',$8),
		($6,'redis-corrupt','异常作用域',$14,2,'platform',$10,'ready',$8),
		($7,'foreign-only-product','他环境产品',$15,1,'env_local',$10,'ready',$8)`,
		platVerID, localVerID, foreignEnvVerID, wrongProdVerID, importingVerID, corruptScopeID, foreignEnvOnlyID,
		digest, env, otherEnv,
		canaryForeignVer, canaryWrongProd, canaryImporting, canaryCorrupt, canaryForeignOnly)

	// Attach a unique delivery project to platVerID so projectId jump target is preserved.
	const projID = "proj-redis-cluster-205"
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_projects(id,env_id,name,product,scenario,status,current_step,target_version_id)
		VALUES($1,$2,'Redis 交付工程','redis-cluster-native','deploy','planned','precheck',$3)`,
		projID, env, platVerID)

	// Seed expired prechecks (> 24h default PrecheckMaxAge; backdate by 48h).
	baseAt := time.Now().UTC().Add(-48 * time.Hour)
	u01Exec(t, h.DB, `INSERT INTO delivery_precheck_runs(id,env_id,product,version_id,status,gate_satisfied,created_at) VALUES
		('pre-plat',$1,'redis-cluster-native',$3,'passed',true,$11),
		('pre-local',$1,'legacy-erp',$4,'passed',true,$12),
		('pre-foreign-ver',$1,'legacy-erp',$5,'passed',true,$13),
		('pre-wrong-prod',$1,'redis-wrong-ref',$6,'passed',true,$14),
		('pre-importing',$1,'redis-sentinel',$7,'passed',true,$15),
		('pre-corrupt',$1,'redis-corrupt',$8,'passed',true,$16),
		('pre-missing',$1,'redis-missing',$9,'passed',true,$17),
		('pre-other-env',$2,'foreign-only-product',$10,'passed',true,$11)`,
		env, otherEnv,
		platVerID, localVerID, foreignEnvVerID, wrongProdVerID, importingVerID, corruptScopeID, missingVerID, foreignEnvOnlyID,
		baseAt,
		baseAt.Add(-time.Minute),
		baseAt.Add(-2*time.Minute),
		baseAt.Add(-3*time.Minute),
		baseAt.Add(-4*time.Minute),
		baseAt.Add(-5*time.Minute),
		baseAt.Add(-6*time.Minute))

	route := "/api/v1/environments/" + env + attentionSuffix
	resp, raw := doReq(t, h, http.MethodGet, route+"?limit=20", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: got %d (%s)", route, resp.StatusCode, string(raw))
	}
	var out observe.OverviewAttention
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode attention: %v", err)
	}
	if out.Total != 7 || out.CountsByType.PrecheckExpired != 7 || len(out.Items) != 7 {
		t.Fatalf("unexpected counts/items: total=%d counts=%+v len=%d", out.Total, out.CountsByType, len(out.Items))
	}

	// Never leak foreign-env, wrong-product, importing, corrupt-scope, or foreign-only version strings.
	bodyStr := string(raw)
	for _, secret := range []string{
		canaryForeignVer, canaryWrongProd, canaryImporting, canaryCorrupt, canaryForeignOnly,
		"other-secret-product", "foreign-only-product", "pre-other-env",
	} {
		if strings.Contains(bodyStr, secret) {
			t.Fatalf("response leaked untrusted/foreign version string %q: %s", secret, bodyStr)
		}
	}

	byPrecheck := map[string]observe.AttentionItem{}
	for _, it := range out.Items {
		byPrecheck[it.PrecheckID] = it
		// User-facing title must NEVER contain raw 32-char hex versionId.
		if strings.Contains(it.Title, it.VersionID) {
			t.Fatalf("item %s title still exposes raw versionId %q: %q", it.PrecheckID, it.VersionID, it.Title)
		}
		if it.Key != "precheck_expired:"+it.PrecheckID || it.SourceLabel != "部署前预检" || it.StatusLabel != "已过期" {
			t.Fatalf("unexpected metadata on %s: %+v", it.PrecheckID, it)
		}
	}

	// 1. Trusted platform v2 version displays business version AND preserves jump IDs.
	plat := byPrecheck["pre-plat"]
	if plat.Title != "「redis-cluster-native」版本「2.0.5」的预检已过期" {
		t.Fatalf("platform title = %q", plat.Title)
	}
	if plat.VersionID != platVerID || plat.PrecheckID != "pre-plat" || plat.ProjectID != projID || plat.Product != "redis-cluster-native" {
		t.Fatalf("platform jump references altered: %+v", plat)
	}

	// 2. Trusted current-env env_local v1 version displays business version AND preserves jump IDs.
	loc := byPrecheck["pre-local"]
	if loc.Title != "「legacy-erp」版本「1.0.2」的预检已过期" {
		t.Fatalf("env_local title = %q", loc.Title)
	}
	if loc.VersionID != localVerID || loc.PrecheckID != "pre-local" || loc.Product != "legacy-erp" {
		t.Fatalf("env_local jump references altered: %+v", loc)
	}

	// 3. Untrusted / foreign / wrong-product / importing / corrupt / missing fall back safely
	//    while retaining original versionId & precheckId references.
	for _, tc := range []struct {
		id      string
		verID   string
		product string
		want    string
	}{
		{"pre-foreign-ver", foreignEnvVerID, "legacy-erp", "「legacy-erp」的目标版本预检已过期"},
		{"pre-wrong-prod", wrongProdVerID, "redis-wrong-ref", "「redis-wrong-ref」的目标版本预检已过期"},
		{"pre-importing", importingVerID, "redis-sentinel", "「redis-sentinel」的目标版本预检已过期"},
		{"pre-corrupt", corruptScopeID, "redis-corrupt", "「redis-corrupt」的目标版本预检已过期"},
		{"pre-missing", missingVerID, "redis-missing", "「redis-missing」的目标版本预检已过期"},
	} {
		it, ok := byPrecheck[tc.id]
		if !ok {
			t.Fatalf("missing item %s", tc.id)
		}
		if it.Title != tc.want {
			t.Fatalf("item %s title = %q, want %q", tc.id, it.Title, tc.want)
		}
		if it.VersionID != tc.verID || it.Product != tc.product {
			t.Fatalf("item %s references altered: %+v", tc.id, it)
		}
	}

	// 4. Permissions & revocation: create dedicated user, check unauth (401), non-member (404),
	//    read-only (0 expired items, zero version leak), operate (sees 7 with cursor paging),
	//    and downgrade back to read with stale cursor (0 items, zero leak).
	var created struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API(http.MethodPost, "/api/v1/accounts", map[string]string{"username": "b201-checker", "name": "预检标题验权"}, http.StatusCreated, &created)
	member := *h
	member.AdminCookie, member.CSRFCookie = nil, nil

	// Anonymous -> 401
	member.API(http.MethodGet, route, nil, http.StatusUnauthorized, nil)

	login := func(pwd string) {
		t.Helper()
		member.AdminCookie, member.CSRFCookie = nil, nil
		r := member.DoRaw(http.MethodPost, "/api/v1/login", map[string]string{"username": "b201-checker", "password": pwd}, nil)
		defer r.Body.Close()
		for _, c := range r.Cookies() {
			switch c.Name {
			case httpx.SessionCookieName:
				member.AdminCookie = c
			case httpx.CSRFCookieName:
				member.CSRFCookie = c
			}
		}
		if r.StatusCode != http.StatusOK || member.AdminCookie == nil || member.CSRFCookie == nil {
			t.Fatalf("member login failed: %d", r.StatusCode)
		}
	}
	login(created.TemporaryPassword)
	newPass := "Check!9" + rand.Text()[:12]
	member.API(http.MethodPost, "/api/v1/me/password", map[string]string{"current": created.TemporaryPassword, "new": newPass}, http.StatusOK, nil)
	login(newPass)

	// Non-member -> 404 without leaking version string
	respNM, bodyNM := doReq(t, &member, http.MethodGet, route, nil)
	if respNM.StatusCode != http.StatusNotFound || strings.Contains(string(bodyNM), "2.0.5") || strings.Contains(string(bodyNM), "1.0.2") {
		t.Fatalf("non-member unexpected status=%d body=%s", respNM.StatusCode, string(bodyNM))
	}

	setLevel := func(level string) {
		t.Helper()
		h.API(http.MethodPut, "/api/v1/system/environments/"+env+"/members/"+created.Account.ID, map[string]string{"level": level}, http.StatusOK, nil)
	}

	// Read-only member lacks delivery.project:execute -> 200 with 0 items and zero version leak
	setLevel("read")
	respRO, bodyRO := doReq(t, &member, http.MethodGet, route+"?limit=20", nil)
	var ro observe.OverviewAttention
	if respRO.StatusCode != http.StatusOK || json.Unmarshal(bodyRO, &ro) != nil {
		t.Fatalf("read-only GET failed: %d %s", respRO.StatusCode, string(bodyRO))
	}
	if ro.Total != 0 || ro.CountsByType.PrecheckExpired != 0 || len(ro.Items) != 0 || strings.Contains(string(bodyRO), "2.0.5") || strings.Contains(string(bodyRO), "1.0.2") {
		t.Fatalf("read-only member exposed expired prechecks: %s", string(bodyRO))
	}

	// Operator sees paginated expired items with resolved business versions
	setLevel("operate")
	var page1 observe.OverviewAttention
	member.API(http.MethodGet, route+"?limit=3", nil, http.StatusOK, &page1)
	if page1.Total != 7 || len(page1.Items) != 3 || page1.NextCursor == "" {
		t.Fatalf("operator page1 unexpected: total=%d len=%d cursor=%q", page1.Total, len(page1.Items), page1.NextCursor)
	}
	if page1.Items[0].Title != "「redis-cluster-native」版本「2.0.5」的预检已过期" || page1.Items[1].Title != "「legacy-erp」版本「1.0.2」的预检已过期" {
		t.Fatalf("operator page1 titles unexpected: %+v", page1.Items)
	}

	// Downgrade back to read and replay previous cursor -> 0 items, zero leak
	setLevel("read")
	respDown, bodyDown := doReq(t, &member, http.MethodGet, route+"?limit=3&cursor="+url.QueryEscape(page1.NextCursor), nil)
	var down observe.OverviewAttention
	if respDown.StatusCode != http.StatusOK || json.Unmarshal(bodyDown, &down) != nil {
		t.Fatalf("downgraded GET failed: %d %s", respDown.StatusCode, string(bodyDown))
	}
	if down.Total != 0 || len(down.Items) != 0 || strings.Contains(string(bodyDown), "2.0.5") {
		t.Fatalf("downgraded operator leaked items via stale cursor: %s", string(bodyDown))
	}

	// Revoke session directly -> 401
	u01Exec(t, h.DB, `DELETE FROM iam_sessions WHERE token_hash=$1`, store.TokenDigest(member.AdminCookie.Value))
	member.API(http.MethodGet, route, nil, http.StatusUnauthorized, nil)
}
