package legacyagent

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
)

func TestSiteRoleReviewPostgres(t *testing.T) {
	db := heartbeatTestDB(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(RoleRuntimeSchema + `
INSERT INTO ap_router_t(id,app_id,host_name,host_ip,parent_id,state,version,created_date) VALUES
 (90,'scoped','parent','192.0.2.90',-1,0,'parent-v1',now()),
 (91,'scoped','site-one','192.0.2.91',90,0,'v1',now()),
 (92,'scoped','site-two','192.0.2.92',90,0,'v1',now()),
 (93,'scoped','site-three','192.0.2.93',90,0,'v1',now());
`)
	secret := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(secret, []byte("isolated-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	manager := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("appKey") == "start" {
			_, _ = io.WriteString(w, `{"status":0,"msg":"runtime-started"}`)
			return
		}
		_, _ = io.WriteString(w, `{"msg":"unknown stop"}`)
	}))
	defer manager.Close()
	targets := []RoleRuntimeTarget{
		{Role: "router", DirectoryID: 91, HostName: "site-one", HostIP: "192.0.2.91", ParentID: 90, ParentHostName: "parent", SSHPort: 2222, ArchType: "x86_64", PasswordFile: secret},
		{Role: "router", DirectoryID: 92, HostName: "site-two", HostIP: "192.0.2.92", ParentID: 90, ParentHostName: "parent", SSHPort: 2222, ArchType: "x86_64", PasswordFile: secret},
		{Role: "router", DirectoryID: 93, HostName: "site-three", HostIP: "192.0.2.93", ParentID: 90, ParentHostName: "parent", SSHPort: 2222, ArchType: "x86_64", PasswordFile: secret},
	}
	p, err := NewHeartbeatProvider(HeartbeatProviderConfig{Project: "managed", AppID: "scoped", URL: manager.URL, Token: "fixture",
		RoleRuntime: &RoleRuntimeConfig{StartKey: "start", StopKey: "stop", Targets: targets}})
	if err != nil {
		t.Fatal(err)
	}
	p.client.Transport = manager.Client().Transport
	s := Service{db: db, heartbeats: p}
	submit := func(action string, id int, key string) doc {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/local", nil)
		req.SetPathValue("project", "managed")
		req.Header.Set("ops-appid", "scoped")
		req.Header.Set("userid", "fixture-operator")
		req.Header.Set("Idempotency-Key", key)
		result, matched, err := s.siteRoleLifecycle(req, "router", action, id)
		if err != nil || !matched {
			t.Fatalf("claim error %v, matched=%v", err, matched)
		}
		return result
	}
	read := func(environment, app, id string) (SiteRoleLifecycleStatus, error) {
		t.Helper()
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		result, err := ReadSiteRoleLifecycle(t.Context(), tx, environment, app, id)
		if err == nil {
			err = tx.Commit()
		}
		return result, err
	}
	review := func(id, actor string, in SiteRoleReviewInput) (SiteRoleLifecycleStatus, error) {
		t.Helper()
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		result, err := ReviewSiteRoleLifecycle(t.Context(), tx, p, "managed", "scoped", id, actor, in)
		if err == nil {
			err = tx.Commit()
		}
		return result, err
	}

	initial := submit("stop", 91, "initial-stop")
	requestID := fmt.Sprint(initial["requestId"])
	expectedURL := "/liveops/api/v1/environments/managed/role-lifecycle/" + requestID
	if initial["status"] != "unknown" || initial["needsReview"] != true || initial["source"] != "site" || initial["statusUrl"] != expectedURL {
		t.Fatalf("unknown site response: %+v", initial)
	}
	if got, err := read("managed", "scoped", requestID); err != nil || got.ID != requestID || got.Status != "unknown" ||
		!got.NeedsReview || got.Source != "site" || got.Review != nil {
		t.Fatalf("unknown read: %+v %v", got, err)
	}
	if _, err := read("wrong", "scoped", requestID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross environment read: %v", err)
	}
	if _, err := read("managed", "wrong", requestID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross application read: %v", err)
	}
	if got := submit("start", 91, "blocked-before-review"); got["requestId"] != requestID || got["needsReview"] != true || got["conflict"] != true ||
		got["action"] != "stop" || calls.Load() != 1 {
		t.Fatalf("unknown slot was not exposed to authorized callers: %+v", got)
	}

	if _, err := review(requestID, "fixture-admin", SiteRoleReviewInput{State: "inactive"}); !errors.Is(err, ErrSiteRoleReviewInput) {
		t.Fatalf("missing review evidence: %v", err)
	}
	exec("UPDATE ap_router_t SET description='non-identity edit' WHERE id=91")
	in := SiteRoleReviewInput{State: "inactive", Note: "服务器本机确认旧角色进程已退出"}
	saved, err := review(requestID, "fixture-admin", in)
	if err != nil || saved.Status != "unknown" || saved.NeedsReview || saved.Review == nil ||
		saved.Review.State != in.State || saved.Review.Note != in.Note || saved.Review.Actor != "fixture-admin" ||
		saved.Review.Source != "manual" || saved.Review.ObservedAt.IsZero() || calls.Load() != 1 {
		t.Fatalf("site review: %+v %v", saved, err)
	}
	if replayed, err := review(requestID, "fixture-admin", in); err != nil || !reflect.DeepEqual(replayed, saved) {
		t.Fatalf("review replay: %+v %v", replayed, err)
	}
	if _, err := review(requestID, "fixture-admin", SiteRoleReviewInput{State: "active", Note: "different"}); !errors.Is(err, ErrSiteRoleReviewConflict) {
		t.Fatalf("conflicting review: %v", err)
	}
	if _, err := review(requestID, "different-admin", in); !errors.Is(err, ErrSiteRoleReviewConflict) {
		t.Fatalf("reviewer conflict: %v", err)
	}
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_router_t WHERE id=91 AND state=1 AND version='v1' AND last_updated_by='fixture-admin'`)
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM liveops_role_runtime w JOIN ap_operate_log_t old ON old.id=w.log_id
 JOIN ap_operate_log_t review ON review.id=w.review_log_id WHERE w.request_id=$1 AND w.outcome='unknown'
 AND old.operate_result='unknown' AND review.operate_type='roleStateReview' AND review.operate_result='observed'
 AND review.operate_log LIKE '%'||$1||'%' AND review.created_by='fixture-admin'`, requestID)

	if got := submit("stop", 91, "initial-stop"); got["requestId"] != requestID || got["status"] != "unknown" ||
		got["needsReview"] != false || got["review"] == nil || calls.Load() != 1 {
		t.Fatalf("old key after review: %+v", got)
	}
	next := submit("start", 91, "new-start")
	if next["status"] != "succeeded" || next["requestId"] == requestID || calls.Load() != 2 {
		t.Fatalf("new action after manual state observation: %+v", next)
	}
	if old, err := read("managed", "scoped", requestID); err != nil || !reflect.DeepEqual(saved, old) {
		t.Fatalf("previous operation changed after new success: %+v %v", old, err)
	}
	if _, err := review(fmt.Sprint(next["requestId"]), "fixture-admin", in); !errors.Is(err, ErrSiteRoleReviewConflict) {
		t.Fatalf("review accepted a successful operation: %v", err)
	}

	modifiedID := fmt.Sprint(submit("stop", 92, "rebind-stop")["requestId"])
	exec("UPDATE ap_router_t SET host_ip='192.0.2.192' WHERE id=92")
	if _, err := review(modifiedID, "fixture-admin", in); !errors.Is(err, ErrSiteRoleReviewConflict) {
		t.Fatalf("review accepted a changed host binding: %v", err)
	}
	exec("UPDATE ap_router_t SET host_ip='192.0.2.92' WHERE id=92")
	exec(`INSERT INTO ap_operate_log_t(app_id,target_type,target_id,operate_type,operate_result)
 VALUES('scoped','router',92,'start','success')`)
	if _, err := review(modifiedID, "fixture-admin", in); !errors.Is(err, ErrSiteRoleReviewConflict) {
		t.Fatalf("review superseded a newer successful operation: %v", err)
	}

	// Simulate an interrupted delivery by committing the handoff and dropping
	// its in-memory caller. The public status read reconciles its deadline.
	op := siteRoleOperation{environment: "managed", app: "scoped", actor: "fixture-operator", action: "stop", target: targets[2],
		binding: p.siteRoleBinding("stop", targets[2]), requestKey: siteRoleHash("interrupted")}
	before, _, dispatched, err := s.claimSiteRole(t.Context(), &op)
	if err != nil || !dispatched {
		t.Fatalf("persist handoff: %v dispatched=%v", err, dispatched)
	}
	if got, err := read("managed", "scoped", op.requestID); err != nil || got.Status != "leased" || got.NeedsReview {
		t.Fatalf("in-flight read: %+v %v", got, err)
	}
	exec("UPDATE liveops_role_runtime SET due=clock_timestamp()-interval '1 second' WHERE request_id=$1", op.requestID)
	if got, err := read("managed", "scoped", op.requestID); err != nil || got.Status != "unknown" || !got.NeedsReview {
		t.Fatalf("abandoned handoff status: %+v %v", got, err)
	}
	if _, err := review(op.requestID, "fixture-admin", in); err != nil {
		t.Fatal(err)
	}
	if err := s.finishSiteRole(t.Context(), &op, before, siteRoleOutcome{"success", "stale remote success"}); err != nil {
		t.Fatal(err)
	}
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM liveops_role_runtime WHERE request_id=$1 AND outcome='unknown' AND review_state='inactive'`, op.requestID)
	if calls.Load() != 3 {
		t.Fatalf("review or replay made remote calls: %d", calls.Load())
	}
}
