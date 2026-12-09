package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/lib/pq"
	"hiops/internal/cmdb"
	"hiops/internal/configcenter"
	"hiops/internal/store"
)

func closeProjectionScopes(s *Server) {
	_ = s.Close()
}

func projectionServer(t *testing.T, options Options) (*Server, http.Handler) {
	t.Helper()
	db := environmentTestDB(t)
	options.AdminPassword = testEnvironmentPassword
	options.EnvironmentDSN = os.Getenv("HIOPS_TEST_DATABASE_URL")
	s, err := New(t.Context(), db, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeProjectionScopes(s)
		rows, err := db.Query("SELECT current_schema(),environment_id,namespace FROM " + store.LegacyTablePrefix + "environment_storage")
		if err != nil {
			t.Error(err)
			return
		}
		var names []string
		for rows.Next() {
			var central, environment, namespace string
			if err = rows.Scan(&central, &environment, &namespace); err != nil {
				t.Error(err)
				break
			}
			if namespace == environmentNamespace(central, environment) {
				names = append(names, namespace)
			}
		}
		if err = rows.Close(); err != nil {
			t.Error(err)
		}
		for _, name := range names {
			if _, err := db.Exec("DROP SCHEMA " + pq.QuoteIdentifier(name) + " CASCADE"); err != nil {
				t.Error(err)
			}
		}
	})
	mux := s.Handler(nil)
	return s, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

func loginProjectionUser(t *testing.T, h http.Handler, user string) *http.Cookie {
	t.Helper()
	login := identityRequest(t, h, "POST", testNativeAPI+"/login",
		map[string]string{"username": user, "password": testEnvironmentPassword}, nil, 200, nil)
	return login.Result().Cookies()[0]
}

func createProjectionEnvironment(t *testing.T, h http.Handler, admin *http.Cookie, name string) string {
	t.Helper()
	var env environmentView
	identityRequest(t, h, "POST", testSystemEnvironments, map[string]string{"name": name, "class": "staging"}, admin, 201, &env)
	return env.ID
}

func grantProjectionUser(t *testing.T, h http.Handler, admin *http.Cookie, environment, user, role string) nativeAccount {
	t.Helper()
	var credential accountCredential
	identityRequest(t, h, "POST", testNativeAPI+"/accounts", map[string]string{"username": user, "name": user}, admin, 201, &credential)
	identityRequest(t, h, "POST", testNativeAPI+"/account/activate", map[string]string{"code": credential.Code, "password": testEnvironmentPassword}, nil, 200, nil)
	identityRequest(t, h, "PUT", testSystemEnvironments+"/"+environment+"/members/"+credential.Account.ID, map[string]string{"role": role}, admin, 200, nil)
	return credential.Account
}

func projectionSchema(t *testing.T, s *Server, environment string) string {
	t.Helper()
	var namespace string
	if err := s.DB.QueryRow("SELECT namespace FROM "+store.LegacyTablePrefix+"environment_storage WHERE environment_id=$1", environment).Scan(&namespace); err != nil {
		t.Fatal(err)
	}
	return pq.QuoteIdentifier(namespace)
}

func TestGatewayProjectionInAuthorizedEnvironment(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"status":"ready"}`)
	}))
	defer upstream.Close()
	origins, _ := json.Marshal(map[string]string{"fixture": upstream.URL})
	s, h := projectionServer(t, Options{Upstreams: string(origins), LegacyAppID: "installed-app"})
	db := s.DB
	// First use must not need a second connection while the rule transaction holds the first.
	db.SetMaxOpenConns(1)
	admin := loginProjectionUser(t, h, "admin")
	blue := createProjectionEnvironment(t, h, admin, "网关蓝环境")
	green := createProjectionEnvironment(t, h, admin, "网关绿环境")
	identityRequest(t, h, "POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": green}, admin, 200, nil)

	rule := gatewayInput{Name: "健康检查", Service: "fixture", Method: "GET", Path: "/ready", PerMinute: 10, Enabled: true}
	type receipt struct {
		ID       string
		Revision int
	}
	gatewayPath := func(environment string) string { return testNativeAPI + "/environments/" + environment + "/gateway" }
	saveRule := func(environment string) receipt {
		t.Helper()
		var created receipt
		identityRequest(t, h, "POST", gatewayPath(environment)+"/rules", rule, admin, 200, &created)
		if created.ID == "" || created.Revision != 1 {
			t.Fatalf("unexpected rule creation: %+v", created)
		}
		return created
	}
	mainRule, blueRule, greenRule := saveRule("main"), saveRule(blue), saveRule(green)
	blueSchema, greenSchema := projectionSchema(t, s, blue), projectionSchema(t, s, green)
	for _, test := range []struct{ app, id, table string }{
		{"installed-app", mainRule.ID, "legacy_limit_config"},
		{blue, blueRule.ID, blueSchema + ".legacy_limit_config"},
		{green, greenRule.ID, greenSchema + ".legacy_limit_config"},
	} {
		var app string
		if err := db.QueryRow("SELECT payload->>'appid' FROM "+test.table+" WHERE id=$1", test.id).Scan(&app); err != nil || app != test.app {
			t.Fatalf("%s app=%q, want %q: %v", test.table, app, test.app, err)
		}
	}
	operator := grantProjectionUser(t, h, admin, blue, "gateway-operator", "operator")
	worker := loginProjectionUser(t, h, operator.Username)
	identityRequest(t, h, "POST", gatewayPath(blue)+"/rules", rule, worker, 403, nil)
	identityRequest(t, h, "GET", gatewayPath(green)+"/invoke/"+greenRule.ID, nil, worker, 404, nil)

	call := identityRequest(t, h, "GET", gatewayPath(blue)+"/invoke/"+blueRule.ID, nil, admin, 200, nil).Header().Get("X-Relay-Call")
	var isolated bool
	err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM gateway_calls WHERE id=$1 AND project_id=$2 AND status=200 AND ended_at IS NOT NULL)
 AND EXISTS(SELECT 1 FROM `+blueSchema+`.legacy_request_data WHERE id=$1 AND api_id=$3)
 AND EXISTS(SELECT 1 FROM `+blueSchema+`.legacy_request_monitor WHERE id=$1 AND api_id=$3 AND status='success')
 AND NOT EXISTS(SELECT 1 FROM legacy_request_data WHERE id=$1)
 AND NOT EXISTS(SELECT 1 FROM `+greenSchema+`.legacy_request_monitor WHERE id=$1)
 AND EXISTS(SELECT 1 FROM audit_events WHERE project_id=$2 AND action='gateway.rule' AND target=$3)`,
		call, blue, blueRule.ID).Scan(&isolated)
	if err != nil || !isolated {
		t.Fatalf("gateway call, preview, monitoring or central audit escaped its scope: %v", err)
	}

	// A failed monitor write also rolls back the preview and the completion of the native call.
	if _, err = db.Exec("ALTER TABLE " + blueSchema + ".legacy_request_monitor ADD CONSTRAINT refuse_projection CHECK (false) NOT VALID"); err != nil {
		t.Fatal(err)
	}
	failed := identityRequest(t, h, "GET", gatewayPath(blue)+"/invoke/"+blueRule.ID, nil, admin, 500, nil).Header().Get("X-Relay-Call")
	err = db.QueryRow(`SELECT EXISTS(SELECT 1 FROM gateway_calls WHERE id=$1 AND project_id=$2 AND ended_at IS NULL)
 AND NOT EXISTS(SELECT 1 FROM `+blueSchema+`.legacy_request_data WHERE id=$1)`, failed, blue).Scan(&isolated)
	if err != nil || !isolated {
		t.Fatalf("gateway completion or preview was partly committed: %v", err)
	}
	// An absent scoped table cannot leak the write to the installation namespace.
	if _, err = db.Exec("ALTER TABLE " + blueSchema + ".legacy_limit_config RENAME TO missing_projection_fixture"); err != nil {
		t.Fatal(err)
	}
	update := rule
	update.ID, update.Revision, update.Name = blueRule.ID, blueRule.Revision, "未提交的修改"
	identityRequest(t, h, "POST", gatewayPath(blue)+"/rules", update, admin, 500, nil)
	err = db.QueryRow(`SELECT EXISTS(SELECT 1 FROM gateway_rules WHERE project_id=$1 AND id=$2 AND revision=1 AND name=$3)
 AND NOT EXISTS(SELECT 1 FROM legacy_limit_config WHERE id=$2)`, blue, blueRule.ID, rule.Name).Scan(&isolated)
	if err != nil || !isolated {
		t.Fatalf("missing scoped table altered a rule or wrote to the installation: %v", err)
	}
}

func TestNativeCMDBQueuePreservesEnvironmentAndMemberRights(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	blue := createProjectionEnvironment(t, h, admin, "CMDB 蓝环境")
	green := createProjectionEnvironment(t, h, admin, "CMDB 绿环境")
	operator := grantProjectionUser(t, h, admin, blue, "cmdb-push-operator", "operator")
	viewer := grantProjectionUser(t, h, admin, blue, "cmdb-push-viewer", "viewer")
	workerCookie := loginProjectionUser(t, h, operator.Username)
	viewerCookie := loginProjectionUser(t, h, viewer.Username)
	identityRequest(t, h, "POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": green}, workerCookie, 404, nil)
	identityRequest(t, h, "POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": green}, admin, 200, nil)

	// The legacy API must take its app and actor from the authorized context.
	legacy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-USER-APPID", green)
		r.Header.Set("appid", "main")
		r.Header.Set("ops-appid", "main")
		r.Header.Set("userid", "initial-admin")
		h.ServeHTTP(w, r)
	})
	const metadata = configcenter.MetadataPrefix
	type legacyResult struct {
		Code    string
		Data    string
		Message string
	}
	var source legacyResult
	identityRequest(t, legacy, "POST", metadata+"/save", map[string]any{
		"sourceName": "独立环境验收企业", "sourceType": "enterprise",
		"sourceObj": map[string]string{"data": "scoped-tenant"}, "parentId": "default", "parentCode": "current", "isUsed": "yes",
	}, workerCookie, 200, &source)
	if source.Code != "200" || source.Data == "" {
		t.Fatalf("could not create scoped metadata: %s", source.Message)
	}
	// CMDB reads enterprise/region/security_domain directly from the environment's master data.
	var blueSources map[string]any
	identityRequest(t, legacy, "GET", cmdb.Prefix+"/sourcemanager", nil, viewerCookie, 200, &blueSources)
	if blueSources["total"] != float64(1) {
		t.Fatalf("expected blue sourcemanager to see 1 master-data enterprise directly, got %v", blueSources)
	}
	identityRequest(t, legacy, "POST", metadata+"/save", map[string]any{
		"sourceName": "只读成员不可写入", "sourceType": "enterprise",
		"sourceObj": map[string]string{"data": "viewer-denied"}, "parentId": "default", "parentCode": "current", "isUsed": "yes",
	}, viewerCookie, 403, nil)
	var greenSources map[string]any
	identityRequest(t, legacy, "GET", cmdb.Prefix+"/sourcemanager", nil, admin, 200, &greenSources)
	if greenSources["total"] != float64(0) {
		t.Fatalf("expected green sourcemanager to be isolated from blue master data, got %v", greenSources)
	}
	blueSchema, greenSchema := projectionSchema(t, s, blue), projectionSchema(t, s, green)
	var owned bool
	err := s.DB.QueryRow(`SELECT
		EXISTS(SELECT 1 FROM `+blueSchema+`.legacy_config_center_docs WHERE kind='dp_metaresource_t' AND payload->'sourceObj'->>'data'='scoped-tenant' AND payload->>'appId'=$1)
		AND NOT EXISTS(SELECT 1 FROM legacy_config_center_docs WHERE kind='dp_metaresource_t' AND payload->'sourceObj'->>'data'='scoped-tenant')
		AND NOT EXISTS(SELECT 1 FROM `+greenSchema+`.legacy_config_center_docs WHERE kind='dp_metaresource_t' AND payload->'sourceObj'->>'data'='scoped-tenant')
		AND NOT EXISTS(SELECT 1 FROM `+blueSchema+`.legacy_cmdb_documents WHERE kind='cmdb_m_tenant_t')`, blue).Scan(&owned)
	if err != nil || !owned {
		t.Fatalf("master data was not isolated or still created CMDB copy: %v", err)
	}
	// Push endpoint is permanently removed.
	identityRequest(t, legacy, "POST", metadata+"/pushCmdb", map[string]string{"sourceId": source.Data}, workerCookie, 404, nil)
}
