package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDirectoryAgentMaintenanceViewFencesPostgres(t *testing.T) {
	f := newLifecycleDBFixture(t)
	const base = "/liveops/api/v1/environments/main/agent-directory/31/maintenance"
	const submit = "/liveops/agent-platform/api/agent/upgrade"
	var view portalInput
	identityRequest(t, f.handler, "GET", base, nil, f.cookie, 200, &view)
	binding, _ := view["binding"].(string)
	if len(binding) != 64 || view["hostIp"] != f.agent.addr || view["deploymentEnvironment"] != "staging" {
		t.Fatalf("unexpected directory view %+v", view)
	}
	req := func(candidate string) portalInput {
		t.Helper()
		r := httptest.NewRequest("POST", submit, strings.NewReader(`{"agentId":31,"version":"candidate-v2"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-LiveOps-Agent-Binding", binding)
		r.Header.Set("X-LiveOps-Agent-Candidate", candidate)
		r.AddCookie(f.cookie)
		result := httptest.NewRecorder()
		f.handler.ServeHTTP(result, r)
		var out portalInput
		if err := json.Unmarshal(result.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := req(strings.Repeat("1", 64)); out["code"] != "201" || out["requestId"] != nil {
		t.Fatalf("forged candidate submitted a job: %+v", out)
	}
	var candidate string
	if err := f.server.DB.QueryRow("SELECT digest FROM relay_node_agent_candidates WHERE version='candidate-v2' AND node_id=$1", f.agent.id).Scan(&candidate); err != nil {
		t.Fatal(err)
	}
	job := req(candidate)
	if job["code"] != "200" || job["requestId"] == nil {
		t.Fatalf("valid selection was rejected: %+v", job)
	}
	identityRequest(t, f.handler, "GET", base, nil, f.cookie, 200, &view)
	history := view["latest"].(map[string]any)
	if history["requestId"] != job["requestId"] || history["operateLogId"] != job["operateLogId"] {
		t.Fatalf("reopened view lost original job/log: %+v %+v", history, job)
	}
	f.exec("UPDATE ap_agent_t SET host_ip='192.0.2.235' WHERE id=31")
	identityRequest(t, f.handler, "GET", base, nil, f.cookie, http.StatusConflict, nil)
	if out := req(candidate); out["code"] != "201" || out["requestId"] != nil {
		t.Fatalf("old selection submitted after binding change: %+v", out)
	}
}
