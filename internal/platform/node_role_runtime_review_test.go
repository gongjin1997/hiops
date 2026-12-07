package platform

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"liveops/internal/legacyagent"
)

func TestNodeRoleLifecycleSiteReviewHTTPPostgres(t *testing.T) {
	const app = "site-review-app"
	const id = 91
	var requests atomic.Int32
	runtime := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, `{"msg":"fixture lacks execution evidence"}`)
	}))
	defer runtime.Close()
	provider := func(project, app string) *legacyagent.HeartbeatProvider {
		t.Helper()
		p, err := legacyagent.NewHeartbeatProvider(legacyagent.HeartbeatProviderConfig{
			Project: project, AppID: app, URL: runtime.URL, Token: "fixture-token",
			RoleRuntime: &legacyagent.RoleRuntimeConfig{StartKey: "start", StopKey: "stop",
				Targets: []legacyagent.RoleRuntimeTarget{{Role: "router", DirectoryID: id, HostName: "site-router", HostIP: "192.0.2.91", ParentID: -1}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	s, h := projectionServer(t, Options{LegacyAppID: app, HeartbeatProviders: map[string]*legacyagent.HeartbeatProvider{"main": provider("main", app)}})
	admin := loginProjectionUser(t, h, "admin")
	wrongEnv := createProjectionEnvironment(t, h, admin, "Site review isolated")
	grantProjectionUser(t, h, admin, "main", "site-reviewer-operator", "operator")
	operator := loginProjectionUser(t, h, "site-reviewer-operator")
	grantProjectionUser(t, h, admin, wrongEnv, "site-reviewer-other-admin", "admin")
	otherAdmin := loginProjectionUser(t, h, "site-reviewer-other-admin")
	if _, err := s.DB.Exec(`INSERT INTO ap_router_t(id,app_id,host_name,host_ip,parent_id,state,version)
 VALUES($1,$2,'site-router','192.0.2.91',-1,0,'legacy-v1')`, id, app); err != nil {
		t.Fatal(err)
	}

	var work portalInput
	identityRequest(t, h, "POST", "/liveops/agent-platform/api/router/stop", portalInput{"routerId": id}, admin, 200, &work)
	if work["source"] != "site" || work["status"] != "unknown" || work["needsReview"] != true {
		t.Fatalf("expected persisted site uncertainty: %+v", work)
	}
	job, _ := work["requestId"].(string)
	statusURL, _ := work["statusUrl"].(string)
	if len(job) != 32 || statusURL != testNativeAPI+"/environments/main/role-lifecycle/"+job {
		t.Fatalf("missing site status URL: %+v", work)
	}
	var status legacyagent.SiteRoleLifecycleStatus
	got := identityRequest(t, h, "GET", statusURL, nil, admin, 200, &status)
	if status.ID != job || status.Source != "site" || status.Status != "unknown" || !status.NeedsReview || status.Review != nil ||
		got.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("site GET: %+v", status)
	}
	observation := legacyagent.SiteRoleReviewInput{State: "inactive", Note: "值班人员从原站点本机确认角色进程已退出"}
	identityRequest(t, h, "POST", statusURL+"/review", observation, operator, 403, nil)
	identityRequest(t, h, "GET", statusURL, nil, operator, 403, nil)
	wrongURL := strings.Replace(statusURL, "/environments/main/", "/environments/"+wrongEnv+"/", 1)
	identityRequest(t, h, "GET", wrongURL, nil, otherAdmin, 404, nil)
	identityRequest(t, h, "POST", wrongURL+"/review", observation, otherAdmin, 404, nil)
	identityRequest(t, h, "POST", statusURL+"/review", legacyagent.SiteRoleReviewInput{State: "inactive"}, admin, 422, nil)
	calls := requests.Load()
	identityRequest(t, h, "POST", statusURL+"/review", observation, admin, 200, &status)
	if status.ID != job || status.Status != "unknown" || status.NeedsReview || status.Review == nil ||
		status.Review.State != observation.State || status.Review.Note != observation.Note || status.Review.Source != "manual" ||
		status.Review.Actor == "" || status.Review.ObservedAt.IsZero() || requests.Load() != calls {
		t.Fatalf("site review HTTP result: %+v", status)
	}
	when := status.Review.ObservedAt
	identityRequest(t, h, "POST", statusURL+"/review", observation, admin, 200, &status)
	if status.Review == nil || !when.Equal(status.Review.ObservedAt) {
		t.Fatalf("same review did not replay unchanged: %+v", status)
	}
	identityRequest(t, h, "POST", statusURL+"/review", legacyagent.SiteRoleReviewInput{State: "active", Note: "不同观察"}, admin, 409, nil)
	identityRequest(t, h, "GET", statusURL, nil, admin, 200, &status)
	if status.Status != "unknown" || status.NeedsReview || status.Review == nil || requests.Load() != calls {
		t.Fatalf("review changed original result or used transport: %+v", status)
	}
}

func TestNodeRoleMaintenanceSiteHTTPPostgres(t *testing.T) {
	const app = "site-maint-app"
	const pass = "site-maint-secret"
	secret := filepath.Join(t.TempDir(), "site-pass")
	if err := os.WriteFile(secret, []byte(pass+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	var inProgress atomic.Bool
	runtime := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.Header.Get("appKey") == "install" {
			switch body["softwareType"] {
			case "master":
				if inProgress.Load() {
					_, _ = io.WriteString(w, `{"status":0,"msg":"ok","data":{"site-master":"running"}}`)
					return
				}
				_, _ = io.WriteString(w, `{"status":0,"msg":"ok","data":{"site-master":"success"}}`)
				return
			case "router":
				_, _ = io.WriteString(w, `{"status":0,"msg":"ok","data":{"site-child-router":"success"}}`)
				return
			}
		}
		_, _ = io.WriteString(w, `{"status":0,"msg":"ok"}`)
	}))
	defer runtime.Close()
	certs := x509.NewCertPool()
	certs.AddCert(runtime.Certificate())
	prev := http.DefaultTransport
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: certs}}
	http.DefaultTransport = transport
	t.Cleanup(func() {
		http.DefaultTransport = prev
		transport.CloseIdleConnections()
	})
	targets := []legacyagent.RoleRuntimeTarget{
		{Role: "router", DirectoryID: 50, HostName: "site-root-router", HostIP: "192.0.2.50", ParentID: -1},
		{Role: "router", DirectoryID: 51, HostName: "site-child-router", HostIP: "192.0.2.51", ParentID: 50, ParentHostName: "site-root-router", SSHPort: 22, ArchType: "x86_64", PasswordFile: secret},
		{Role: "master", DirectoryID: 61, HostName: "site-master", HostIP: "192.0.2.61", ParentID: 50, ParentHostName: "site-root-router", SSHPort: 22, ArchType: "x86_64", PasswordFile: secret},
		{Role: "agent", DirectoryID: 71, HostName: "site-agent", HostIP: "192.0.2.71", ParentID: 61, ParentHostName: "site-master", SSHPort: 22, ArchType: "x86_64", PasswordFile: secret},
	}
	p, err := legacyagent.NewHeartbeatProvider(legacyagent.HeartbeatProviderConfig{
		Project: "main", AppID: app, URL: runtime.URL, Token: "fixture-token",
		RoleRuntime: &legacyagent.RoleRuntimeConfig{
			StartKey: "start", StopKey: "stop",
			InstallKey: "install", UpgradeKey: "upgrade", UninstallKey: "uninstall",
			Targets: targets,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	s, h := projectionServer(t, Options{LegacyAppID: app, HeartbeatProviders: map[string]*legacyagent.HeartbeatProvider{"main": p}})
	admin := loginProjectionUser(t, h, "admin")
	otherEnv := createProjectionEnvironment(t, h, admin, "Site maintenance isolated")
	grantProjectionUser(t, h, admin, "main", "site-maint-operator", "operator")
	operator := loginProjectionUser(t, h, "site-maint-operator")
	grantProjectionUser(t, h, admin, otherEnv, "site-maint-other-admin", "admin")
	otherAdmin := loginProjectionUser(t, h, "site-maint-other-admin")

	for _, stmt := range []string{
		`INSERT INTO ap_router_t(id,app_id,host_name,host_ip,parent_id,tcp_port,state,version) VALUES
 (50,$1,'site-root-router','192.0.2.50',-1,5670,0,'v1'),
 (51,$1,'site-child-router','192.0.2.51',50,5671,1,'v1')`,
		`INSERT INTO ap_master_t(id,app_id,host_name,host_ip,router_id,pub_port,rep_port,state,version) VALUES
 (61,$1,'site-master','192.0.2.61',50,4505,4506,1,'v1')`,
		`INSERT INTO ap_agent_t(id,app_id,host_name,host_ip,master_id,router_id,tcp_port,state,version) VALUES
 (71,$1,'site-agent','192.0.2.71','61','50',8009,1,'v1')`,
	} {
		if _, err := s.DB.Exec(stmt, app); err != nil {
			t.Fatal(err)
		}
	}

	// Maintenance view exposes legacySite=true for external registered site agent.
	var view portalInput
	identityRequest(t, h, "GET", testNativeAPI+"/environments/main/agent-directory/71/maintenance", nil, admin, 200, &view)
	if view["legacySite"] != true {
		t.Fatalf("expected legacySite=true for site agent, got %+v", view)
	}

	// Non-admin operator rejected without reaching site Runtime.
	var opMaster, opAgent portalInput
	identityRequest(t, h, "POST", "/liveops/foundation/api/master/install", portalInput{"masterId": 61}, operator, 200, &opMaster)
	identityRequest(t, h, "POST", "/liveops/agent-platform/api/agent/install", portalInput{"agentId": 71}, operator, 200, &opAgent)
	if opMaster["code"] != "201" || opAgent["code"] != "201" || requests.Load() != 0 {
		t.Fatalf("operator request reached Runtime: master=%+v agent=%+v calls=%d", opMaster, opAgent, requests.Load())
	}

	// In-progress master install -> unknown + needsReview, then admin review -> active, then agent install/upgrade/uninstall & router install/upgrade/uninstall!
	inProgress.Store(true)
	var work portalInput
	identityRequest(t, h, "POST", "/liveops/foundation/api/master/install", portalInput{"masterId": 61}, admin, 200, &work)
	if work["source"] != "site" || work["status"] != "unknown" || work["needsReview"] != true {
		t.Fatalf("master install in-progress: %+v", work)
	}
	statusURL, _ := work["statusUrl"].(string)
	var status legacyagent.SiteRoleLifecycleStatus
	identityRequest(t, h, "POST", statusURL+"/review", legacyagent.SiteRoleReviewInput{State: "active", Note: "现场确认主节点已就绪"}, admin, 200, &status)
	if status.NeedsReview || status.Review == nil || status.Review.State != "active" {
		t.Fatalf("master install review: %+v", status)
	}
	inProgress.Store(false)

	// Exercise all 9 role maintenance actions across both gateway prefixes.
	for _, step := range []struct {
		path string
		body portalInput
	}{
		{"/liveops/agent-platform/api/agent/install", portalInput{"agentId": 71}},
		{"/liveops/foundation/api/agent/upgrade", portalInput{"agentId": 71}},
		{"/liveops/agent-platform/api/agent/uninstall", portalInput{"agentId": 71}},
		{"/liveops/foundation/api/router/install", portalInput{"routerId": 51}},
		{"/liveops/agent-platform/api/router/upgrade", portalInput{"routerId": 51}},
		{"/liveops/foundation/api/router/uninstall", portalInput{"routerId": 51}},
		{"/liveops/agent-platform/api/master/upgrade", portalInput{"masterId": 61}},
	} {
		var out portalInput
		identityRequest(t, h, "POST", step.path, step.body, admin, 200, &out)
		if out["code"] != "200" || out["source"] != "site" || out["status"] != "succeeded" {
			t.Fatalf("%s failed: %+v", step.path, out)
		}
	}

	// Master uninstall is blocked while child agent row still references master 61.
	var blocked portalInput
	identityRequest(t, h, "POST", "/liveops/foundation/api/master/uninstall", portalInput{"masterId": 61}, admin, 200, &blocked)
	if blocked["code"] != "201" || !strings.Contains(portalText(blocked, "message"), "子节点") {
		t.Fatalf("occupied master uninstall not rejected: %+v", blocked)
	}
	var delOut portalInput
	identityRequest(t, h, "POST", "/liveops/foundation/api/agent/delete", portalInput{"agentId": 71}, admin, 200, &delOut)
	if delOut["code"] != "200" {
		t.Fatalf("delete uninstalled agent: %+v", delOut)
	}
	var masterUninstall portalInput
	identityRequest(t, h, "POST", "/liveops/foundation/api/master/uninstall", portalInput{"masterId": 61}, admin, 200, &masterUninstall)
	if masterUninstall["code"] != "200" || masterUninstall["source"] != "site" || masterUninstall["status"] != "succeeded" {
		t.Fatalf("master uninstall after agent delete failed: %+v", masterUninstall)
	}

	// Cross-environment isolation: otherEnv admin must not touch main's Runtime.
	callsBefore := requests.Load()
	var crossOut portalInput
	identityRequest(t, h, "POST", "/liveops/foundation/api/router/upgrade", portalInput{"routerId": 51}, otherAdmin, 200, &crossOut)
	if crossOut["code"] != "201" || requests.Load() != callsBefore {
		t.Fatalf("cross-env request leaked to Runtime: %+v", crossOut)
	}

	// Native node exclusion: even a disabled node in `nodes` must never fall back to site Runtime!
	if _, err := s.DB.Exec(`INSERT INTO nodes(id,project_id,name,address,environment,token_hash,disabled_at)
 VALUES('disabled-site-router','main','site-child-router','192.0.2.51','staging','hash',now())`); err != nil {
		t.Fatal(err)
	}
	var nativeOut portalInput
	identityRequest(t, h, "POST", "/liveops/foundation/api/router/install", portalInput{"routerId": 51}, admin, 200, &nativeOut)
	if nativeOut["code"] != "201" || requests.Load() != callsBefore {
		t.Fatalf("disabled native node downgraded to site Runtime: %+v", nativeOut)
	}
}
