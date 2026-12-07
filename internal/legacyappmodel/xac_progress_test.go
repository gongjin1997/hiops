package legacyappmodel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestXACProgressRequiresCurrentGrantPostgres(t *testing.T) {
	f := newXACFlowFixture(t)
	job, _, _ := f.requests("read scoped diagnostics", 120)
	f.tickUntil(func() bool { return f.reads.Load() > 0 })
	get := func(actor, role string) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, IACTemplatePrefix+"/job?jobId="+job+"&isGroup=false", nil)
		r.Header.Set("appid", f.spec.App)
		r.Header.Set("userid", actor)
		r.Header.Set("LiveOps-Role", role)
		resp, err := f.s.queryIACTemplateJob(r, nil)
		if err != nil || resp.Code != "200" {
			t.Fatal(err, resp.Code)
		}
		raw, err := json.Marshal(resp.Data)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if got := get(xacFlowActor, "operator"); !strings.Contains(got, "still running") {
		t.Fatal("original actor did not see site progress", got)
	}
	if got := get("another-user", "viewer"); strings.Contains(got, "still running") {
		t.Fatal("public task logs disclosed private site progress")
	}
	f.allowed.Store(false)
	if got := get(xacFlowActor, "operator"); strings.Contains(got, "still running") {
		t.Fatal("revoked actor still saw private site progress")
	}
	f.allowed.Store(true)
	f.status.Store(4)
	f.tickUntil(func() bool { return f.state(job) == "fail" })
	if got := get(xacFlowActor, "operator"); !strings.Contains(got, "provider failed") {
		t.Fatal("provider failure reason missing", got)
	}
	msg := redactXACMessage("failed fixture-password with private-host", "fixture-password", []xacTemplateParam{{Key: "host", Value: "private-host"}})
	if strings.Contains(msg, "fixture-password") || strings.Contains(msg, "private-host") {
		t.Fatal("XAC registration or supplied values in diagnostic")
	}
}
