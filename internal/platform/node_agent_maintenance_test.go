package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"liveops/internal/nodeprovision"
)

func TestLegacyAgentMaintenanceDirectoryReceiptsPostgres(t *testing.T) {
	f := newLifecycleDBFixture(t)
	app := f.server.legacyAppID()
	base := "/liveops/foundation/api/agent/"
	alias := "/liveops/agent-platform/api/agent/"
	submit := func(path, version, key string) portalInput {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"agentId":31,"version":"`+version+`"}`))
		req.AddCookie(f.cookie)
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		out := httptest.NewRecorder()
		f.handler.ServeHTTP(out, req)
		var response portalInput
		if err := json.Unmarshal(out.Body.Bytes(), &response); out.Code != 200 || err != nil {
			t.Fatalf("%d %s %v", out.Code, out.Body.String(), err)
		}
		return response
	}
	assertClaims := func(job portalInput, wantAction string) *nodeprovision.Work {
		t.Helper()
		if job["code"] != "200" || job["status"] != "queued" {
			t.Fatalf("maintenance submission: %+v", job)
		}
		work := f.claim(f.agent, "agent", strings.Repeat("f", 64), true)
		if work == nil || work.ID != job["requestId"] || work.Action != wantAction {
			t.Fatalf("work = %+v, response = %+v", work, job)
		}
		return work
	}
	assertDirectory := func(job portalInput, state int, version, wantLog string) {
		t.Helper()
		var gotState int
		var gotVersion, gotLog, marker string
		err := f.server.DB.QueryRow(`SELECT a.state,a.version,l.operate_result,l.operate_log
 FROM ap_agent_t a JOIN ap_operate_log_t l ON a.app_id=l.app_id AND a.id=l.target_id
 WHERE a.app_id=$1 AND a.id=31 AND l.id=$2`, app, job["operateLogId"]).Scan(&gotState, &gotVersion, &gotLog, &marker)
		if err != nil || gotState != state || gotVersion != version || gotLog != wantLog || marker != "agent-maintenance:"+job["requestId"].(string) {
			t.Fatalf("directory or log = %d %s %s %s (%v), expected %d %s %s", gotState, gotVersion, gotLog, marker, err, state, version, wantLog)
		}
	}
	job := submit(base+"upgrade", "candidate-v2", "same-upgrade")
	if same := submit(alias+"upgrade", "candidate-v2", "same-upgrade"); same["requestId"] != job["requestId"] {
		t.Fatal(same)
	}
	if denied := submit(alias+"uninstall", "", "same-upgrade"); denied["code"] != "201" {
		t.Fatal(denied)
	}
	work := assertClaims(job, "upgrade")
	assertDirectory(job, 0, "installed-v1", "leased")
	nonce := strings.Repeat("a", 64)
	f.nodeCall(f.agent, nodeprovision.ObservePath, nodeprovision.Boot{Nonce: nonce, Digest: f.agent.digest}, nil, 200, nil)
	receipt := nodeprovision.Result{Lease: work.Lease, Status: "rolled_back", Digest: f.agent.digest, Nonce: nonce}
	f.nodeCall(f.agent, nodeprovision.ResultPath+work.ID, receipt, nil, 200, nil)
	f.nodeCall(f.agent, nodeprovision.ResultPath+work.ID, receipt, nil, 200, nil)
	assertDirectory(job, 0, "installed-v1", "fail")
	var polled portalInput
	identityRequest(t, f.handler, "GET", job["statusUrl"].(string), nil, f.cookie, 200, &polled)
	if polled["status"] != "rolled_back" || polled["appliedVersion"] != "installed-v1" || polled["operateLogId"] != job["operateLogId"] {
		t.Fatal(polled)
	}

	job = submit(alias+"uninstall", "", "")
	work = assertClaims(job, "uninstall")
	f.nodeCall(f.agent, nodeprovision.ResultPath+work.ID, nodeprovision.Result{Lease: work.Lease, Status: "succeeded"}, nil, 200, nil)
	assertDirectory(job, 1, "installed-v1", "success")
	if same := submit(base+"uninstall", "", ""); same["requestId"] != job["requestId"] || same["status"] != "succeeded" {
		t.Fatal(same)
	}

	results := make([]portalInput, 5)
	var clicks sync.WaitGroup
	for index := range results {
		clicks.Go(func() { results[index] = submit(base+"install", "installed-v1", "install-key") })
	}
	clicks.Wait()
	job = results[0]
	for _, item := range results {
		if item["requestId"] != job["requestId"] || item["operateLogId"] != job["operateLogId"] {
			t.Fatalf("concurrent submission split work: %+v", results)
		}
	}
	work = assertClaims(job, "install")
	f.nodeCall(f.agent, nodeprovision.ObservePath, nodeprovision.Boot{Nonce: strings.Repeat("e", 64), Digest: f.agent.digest}, nil, 200, nil)
	receipt = nodeprovision.Result{Lease: work.Lease, Status: "succeeded", Digest: f.agent.digest, Nonce: strings.Repeat("e", 64)}
	f.exec("ALTER TABLE ap_operate_log_t ADD CONSTRAINT fixture_fail_agent_log CHECK (operate_result<>'success') NOT VALID")
	f.nodeCall(f.agent, nodeprovision.ResultPath+work.ID, receipt, nil, 500, nil)
	assertDirectory(job, 1, "installed-v1", "leased")
	f.exec("ALTER TABLE ap_operate_log_t DROP CONSTRAINT fixture_fail_agent_log")
	f.nodeCall(f.agent, nodeprovision.ResultPath+work.ID, receipt, nil, 200, nil)
	assertDirectory(job, 0, "installed-v1", "success")
	f.nodeCall(f.agent, nodeprovision.ResultPath+work.ID, receipt, nil, 200, nil)
	var assets, cmdbReports int
	err := f.server.DB.QueryRow(`SELECT
 (SELECT count(*) FROM legacy_cmdb_documents WHERE kind='cmdb_host_t' AND payload->>'appid'=$1
  AND payload->>'host_name'=$2 AND payload->>'host_innerip'=$3),
 (SELECT count(*) FROM ap_operate_log_t WHERE app_id=$1 AND target_id=31 AND operate_type='reportHost'
  AND operate_result='accepted' AND operate_log=$4)`, app, f.agent.id, f.agent.addr, "agent-maintenance:"+work.ID).Scan(&assets, &cmdbReports)
	if err != nil || assets != 1 || cmdbReports != 1 {
		t.Fatalf("actual CMDB assets %d, report receipts %d (%v)", assets, cmdbReports, err)
	}

	job = submit(base+"upgrade", "candidate-v2", "directory-fence")
	work = assertClaims(job, "upgrade")
	f.exec("UPDATE ap_agent_t SET host_ip='192.0.2.99' WHERE app_id=$1 AND id=31", app)
	f.nodeCall(f.agent, nodeprovision.ResultPath+work.ID, nodeprovision.Result{Lease: work.Lease, Status: "failed"}, nil, 409, nil)
	assertDirectory(job, 0, "installed-v1", "unknown")

	f.exec("UPDATE ap_agent_t SET host_ip=$2 WHERE app_id=$1 AND id=31", app, f.agent.addr)
	if blocked := submit(base+"upgrade", "candidate-v2", "while-dispatched"); blocked["code"] != "201" {
		t.Fatal(blocked)
	}
	// Independent restore clears the previous lease before a later callback.
	f.exec("UPDATE relay_node_agent_installs SET lease_hash=NULL,lease_until=NULL WHERE id=$1", work.ID)
	f.nodeCall(f.agent, nodeprovision.ResultPath+work.ID, nodeprovision.Result{Lease: work.Lease, Status: "failed"}, nil, 409, nil)
	assertDirectory(job, 0, "installed-v1", "unknown")
	job = submit(base+"upgrade", "candidate-v2", "rotate-key")
	work = assertClaims(job, "upgrade")
	f.exec("UPDATE nodes SET token_hash=$2 WHERE id=$1", f.agent.id, releaseHash([]byte("next-credential")))
	f.nodeCall(f.agent, nodeprovision.ResultPath+work.ID, nodeprovision.Result{Lease: work.Lease, Status: "failed"}, nil, 401, nil)
	identityRequest(t, f.handler, "GET", job["statusUrl"].(string), nil, f.cookie, 200, &polled)
	if polled["status"] != "unknown" {
		t.Fatal(polled)
	}
	assertDirectory(job, 0, "installed-v1", "unknown")
}
