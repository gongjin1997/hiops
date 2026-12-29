package audit_test

import (
	"encoding/json"
	"hiops/internal/iam/perm"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
)

func TestAuditResourceTypes(t *testing.T) {
	for action, want := range map[string]string{
		"auth.login": "auth", "iam.token.create": "token", "system.role.update": "role",
		"system.menu.update": "menu", "system.integration.update": "integration", "environment.member.set": "environment",
		"cmdb.host.create": "cmdb", "deploy.stack.command.run": "deploy", "file.upload": "software",
		"schedule.run": "flow", "node.inspect": "node", "artifact.publish": "release", "ops.command.execute": "ops",
		"system.settings.runtime.update": "system", "unknown": "general",
	} {
		if got := audit.InferResourceType(action); got != want {
			t.Errorf("%s: got %s, want %s", action, got, want)
		}
	}
}

func TestEnvironmentAuditContinuationPostgres(t *testing.T) {
	db := testkit.Platform(t)
	for _, table := range []string{"audit_env_events", "audit_platform_logs"} {
		if err := audit.EnsureAuditMonthPartition(t.Context(), db, table, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO audit_platform_logs(occurred_at,action)
VALUES ('2025-01-02','test'), ('2025-01-03','test'), ('2025-01-02','test'), ('2025-01-01','test')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO audit_env_events(environment_id,occurred_at,action)
 VALUES ('one','2025-01-02','test'), ('one','2025-01-03','test'), ('one','2025-01-02','test'), ('two','2025-01-02','test'), ('one','2025-01-01','test')`); err != nil {
		t.Fatal(err)
	}
	type page struct {
		Items   []audit.UnifiedAuditEntry
		First   string
		Next    string
		HasMore bool
		Total   int
	}
	actor := "reader"
	authorize := func(http.ResponseWriter, *http.Request) (httpx.Actor, bool) { return httpx.Actor{ID: actor}, true }
	service := audit.SearchService{DB: db, PlatformAuth: authorize, ProjectAuth: func(w http.ResponseWriter, r *http.Request, _ perm.Level) (httpx.Actor, bool) { return authorize(w, r) }}
	get := func(env, query string, status int) page {
		t.Helper()
		r := httptest.NewRequest("GET", "/audit-logs?limit=2&"+query, nil)
		r.SetPathValue("environment", env)
		w := httptest.NewRecorder()
		if env == "" {
			service.ListPlatformAuditLogs(w, r)
		} else {
			service.ListEnvAuditLogs(w, r)
		}
		if status == 200 && w.Header().Get("Cache-Control") != "private, no-store" {
			t.Error("audit response must not be cached")
		}
		var p page
		if w.Code != status || json.Unmarshal(w.Body.Bytes(), &p) != nil {
			t.Fatalf("status %d want %d", w.Code, status)
		}
		return p
	}
	first := get("one", "", 200)
	if first.Total != 4 || !first.HasMore || first.Next == "" || len(first.Items) != 2 || first.Items[0].ID != 2 || first.Items[1].ID != 3 {
		t.Fatal("first page")
	}
	check := func(p page) {
		t.Helper()
		if p.HasMore || p.Next != "" || len(p.Items) != 2 || p.Items[0].ID != 1 || p.Items[1].ID != 5 {
			t.Fatal("expected remaining tie and older high ID")
		}
	}
	if _, err := db.Exec(`INSERT INTO audit_env_events(environment_id,occurred_at,action) VALUES ('one','2025-01-04','test'),('one','2025-01-01','test')`); err != nil {
		t.Fatal(err)
	}
	next := "before=" + url.QueryEscape(first.Next)
	last := get("one", next, 200)
	check(last)
	if first.First == "" || first.First != last.First || first.First == first.Next {
		t.Fatal("missing or inconsistent first-page cursor")
	}
	// Export from the last page must reproduce the list before both inserts,
	// including the original total and the older event with the higher ID.
	start := "before=" + url.QueryEscape(last.First)
	again := get("one", start, 200)
	if again.Total != first.Total || again.First != first.First || again.Next != first.Next ||
		len(again.Items) != 2 || again.Items[0].ID != 2 || again.Items[1].ID != 3 {
		t.Fatal("first-page cursor lost the original range")
	}
	check(get("one", "before="+url.QueryEscape(again.Next), 200))
	if fresh := get("one", "", 200); fresh.Total != 6 || fresh.First == first.First {
		t.Fatal("refresh must see both inserts")
	}
	get("one", start+"&action=test", 400)
	get("one", start+"&from=2025-01-01", 400)
	get("two", start, 400)
	get("one", next+"&action=other", 400)
	get("one", next+"&before=3", 400)
	for _, q := range []string{"actor=%zz", "resourceId=%ff", "q=%00", "before=+" + url.QueryEscape(first.Next)} {
		get("one", q, 400)
	}
	get("one", next+"!", 400)
	get("two", next, 400)
	// The platform list has no environment, but must use the same display order.
	{
		p := get("", "", 200)
		if p.Total != 4 || !p.HasMore || len(p.Items) != 2 || p.Items[0].ID != 2 || p.Items[1].ID != 3 || p.Next == "" || p.First == "" {
			t.Fatal("platform page must provide a continuation in display order")
		}
		if _, err := db.Exec(`INSERT INTO audit_platform_logs(occurred_at,action) VALUES ('2025-01-04','test'), ('2025-01-01','test')`); err != nil {
			t.Fatal(err)
		}
		after := "before=" + url.QueryEscape(p.Next)
		last := get("", after, 200)
		if last.HasMore || last.Next != "" || len(last.Items) != 2 || last.Items[0].ID != 1 || last.Items[1].ID != 4 || p.First != last.First {
			t.Fatal("lost a tie or replayed an event inserted after page one")
		}
		if back := get("", "before="+url.QueryEscape(last.First), 200); back.Total != 4 || back.Next != p.Next {
			t.Fatal("platform previous page changed")
		}
		if get("", "", 200).Total != 6 {
			t.Fatal("fresh platform range")
		}
		get("", after+"&outcome=denied", 400)
		get("", next, 400)
		get("one", after, 400)
		get("", "before=3", 400)
		get("", after+"&before=3", 400)
		actor = "other"
		get("", after, 400)
		actor = "reader"
	}
	get("one", "before=3", 400)
	for _, query := range []string{"from=2025-01-01", "to=2025-01-02+00:00:00", "from=2025-01-02T00:00:00Z&to=2025-01-01T00:00:00Z", "startTime=2025-01-01", "endTime=2025-01-01"} {
		get("one", query, 400)
	}
	if p := get("one", "from=2025-01-02T08:00:00%2B08:00&to=2025-01-02T00:00:00Z", 200); p.Total != 2 {
		t.Fatal("inclusive time boundaries")
	}
	actor = "other"
	get("one", start, 400)
	get("one", next, 400)

	// The public search covers action, actor and object, never the raw detail.
	const detail = `{"accessKey":"fixture-hidden","runs":[{"api_key":"fixture-nested","result":"passed"}]}`
	if _, err := db.Exec(`INSERT INTO audit_env_events(environment_id,actor_name,action,resource_type,resource_id,detail)
VALUES ('one','reviewer','check.review','check','case-42',$1)`, detail); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO audit_platform_logs(actor_name,action,resource_type,resource_id,detail)
VALUES ('reviewer','check.review','check','case-42',$1)`, detail); err != nil {
		t.Fatal(err)
	}
	for _, env := range []string{"one", ""} {
		for _, term := range []string{"fixture-hidden", "fixture-nested"} {
			if p := get(env, "q="+term, 200); p.Total != 0 || len(p.Items) != 0 {
				t.Error("hidden detail matched public search")
			}
		}
		p := get(env, "q=reviewer&action=check.review&object=case-42&resourceType=check", 200)
		if p.Total != 1 || len(p.Items) != 1 {
			t.Fatal("expected one public match")
		}
		raw, err := json.Marshal(p.Items[0].Detail)
		if err != nil || string(raw) != `{"accessKey":"******","runs":[{"api_key":"******","result":"passed"}]}` {
			t.Fatal("expected nested details masked without removing non-sensitive fields")
		}
	}
}
