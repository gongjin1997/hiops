package audit_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
)

func TestEnvironmentAuditContinuationPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	if _, err := db.Exec(`CREATE FUNCTION deny_frozen_overwrite() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'immutable'; END $$;` + audit.UnifiedAuditSchema + audit.SignKeyIDSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE iam_users(id text PRIMARY KEY,name text,username text);
 INSERT INTO audit_env_events(project_id,occurred_at,action)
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
	service := audit.SearchService{DB: db, ProjectAuth: func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool) {
		return httpx.Actor{ID: actor}, true
	}}
	get := func(env, query string, status int) page {
		t.Helper()
		r := httptest.NewRequest("GET", "/audit-logs?limit=2&"+query, nil)
		r.SetPathValue("project", env)
		w := httptest.NewRecorder()
		service.ListEnvAuditLogs(w, r)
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
	check(get("one", "before="+strconv.FormatInt(first.Items[1].ID, 10), 200))
	if _, err := db.Exec(`INSERT INTO audit_env_events(project_id,occurred_at,action) VALUES ('one','2025-01-04','test'),('one','2025-01-01','test')`); err != nil {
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
	get("one", next+"!", 400)
	get("two", next, 400)
	actor = "other"
	get("one", start, 400)
	get("one", next, 400)

	// Historical imports may not have passed through RecordEnv. Only the
	// public search fields can match. Never search or return hidden values.
	if _, err := db.Exec(`INSERT INTO audit_env_events(project_id,actor_name,action,resource_type,resource_id,detail)
	 VALUES ('one','reviewer','check.review','check','case-42',
	 '{"accessKey":"fixture-hidden","runs":[{"api_key":"fixture-nested","result":"passed"}]}')`); err != nil {
		t.Fatal(err)
	}
	for _, term := range []string{"fixture-hidden", "fixture-nested"} {
		if p := get("one", "q="+term, 200); p.Total != 0 || len(p.Items) != 0 {
			t.Error("hidden detail matched public search")
		}
	}
	p := get("one", "q=reviewer&action=check.review&object=case-42&resourceType=check", 200)
	if p.Total != 1 || len(p.Items) != 1 {
		t.Fatal("expected one public match")
	}
	raw, err := json.Marshal(p.Items[0].Detail)
	if err != nil || string(raw) != `{"accessKey":"******","runs":[{"api_key":"******","result":"passed"}]}` {
		t.Fatal("expected nested details masked without removing non-sensitive fields")
	}
}
