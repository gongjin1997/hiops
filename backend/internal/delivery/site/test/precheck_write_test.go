package site_test

import (
	"database/sql"
	"reflect"
	"strings"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/store"
)

// A BEFORE trigger returning NULL makes a missing write look successful
// to database/sql. Suppress one part of a command at a time.
func suppressSiteWrite(t *testing.T, db *sql.DB, event, table, condition string) {
	t.Helper()
	if condition != "" {
		condition = " WHEN (" + condition + ")"
	}
	if _, err := db.ExecContext(t.Context(), `CREATE FUNCTION suppress_site_write() RETURNS trigger
 LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
 CREATE TRIGGER suppress_site_write BEFORE `+event+" ON "+table+" FOR EACH ROW"+condition+" EXECUTE FUNCTION suppress_site_write()"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec("DROP TRIGGER suppress_site_write ON " + table + "; DROP FUNCTION suppress_site_write()"); err != nil {
			t.Error(err)
		}
	})
}

func TestPrecheckWriteAtomicPostgres(t *testing.T) {
	h, pv, _ := scopedPrecheckPlan(t)
	ctx, svc := t.Context(), h.Server.SiteService()
	run := func() (site.PrecheckRun, error) {
		return svc.RunProjectPrecheck(ctx, h.EnvID, pv.ID, "", "tester", "tester", store.SubjectTypePersonalToken)
	}
	counts := func() [3]int {
		t.Helper()
		var v [3]int
		if err := h.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM delivery_precheck_runs),
 (SELECT count(*) FROM delivery_precheck_items),
 (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action LIKE 'site.precheck.%')`,
			h.EnvID).Scan(&v[0], &v[1], &v[2]); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, part := range []struct{ table, condition string }{
		{"delivery_precheck_runs", ""},
		{"delivery_precheck_items", "NEW.category='params_valid'"},
		{"audit_env_events", "NEW.action='site.precheck.run'"},
	} {
		t.Run("run/"+part.table, func(t *testing.T) {
			suppressSiteWrite(t, h.DB, "INSERT", part.table, part.condition)
			before := counts()
			if got, err := run(); err == nil || got.ID != "" || counts() != before {
				t.Fatalf("incomplete precheck returned id=%q err=%v before=%v after=%v", got.ID, err, before, counts())
			}
		})
	}
	newFailure := func() (site.PrecheckRun, string) {
		t.Helper()
		before := counts()
		r, err := run()
		if err != nil {
			t.Fatal(err)
		}
		saved, err := svc.GetLatestProjectPrecheck(ctx, h.EnvID, pv.ID, "")
		want := [3]int{before[0] + 1, before[1] + len(r.Items), before[2] + 1}
		if err != nil || saved.ID != r.ID || saved.GateSatisfied || len(saved.Items) != len(r.Items) || counts() != want {
			t.Fatalf("saved precheck: err=%v items=%d want=%v got=%v", err, len(saved.Items), want, counts())
		}
		for _, it := range saved.Items {
			if it.Category == "node_online" && it.Status == site.PrecheckFailed {
				if !it.Waivable {
					t.Fatal("saved failed offline node must be waivable")
				}
				return saved, it.ID
			}
		}
		t.Fatal("expected failed offline node")
		return site.PrecheckRun{}, ""
	}
	waive := func(runID, itemID string) (site.PrecheckRun, error) {
		return svc.WaivePrecheckItem(ctx, h.EnvID, runID, itemID, "现场核对", "tester", "tester", store.SubjectTypePersonalToken)
	}
	for _, part := range []struct{ event, table, condition string }{
		{"UPDATE", "delivery_precheck_items", ""},
		{"UPDATE", "delivery_precheck_runs", ""},
		{"INSERT", "audit_env_events", "NEW.action='site.precheck.waive'"},
	} {
		t.Run("waive/"+part.table, func(t *testing.T) {
			r, id := newFailure()
			before := counts()
			suppressSiteWrite(t, h.DB, part.event, part.table, part.condition)
			got, err := waive(r.ID, id)
			saved, readErr := svc.GetLatestProjectPrecheck(ctx, h.EnvID, pv.ID, "")
			if err == nil || got.ID != "" || readErr != nil || !reflect.DeepEqual(saved, r) || counts() != before {
				t.Fatalf("partial waiver: err=%v read=%v before=%v after=%v", err, readErr, before, counts())
			}
		})
	}
	r, id := newFailure()
	before := counts()
	for _, reason := range []string{"检\x00查", strings.Repeat("检", 501)} {
		if _, err := svc.WaivePrecheckItem(ctx, h.EnvID, r.ID, id, reason, "tester", "tester", store.SubjectTypePersonalToken); err == nil || counts() != before {
			t.Fatal("invalid reason must not change the run or create an audit")
		}
	}
	updated, err := waive(r.ID, id)
	if err != nil || updated.WaivedCount != 1 || updated.FailedCount != r.FailedCount-1 {
		t.Fatalf("waive: err=%v waived=%d", err, updated.WaivedCount)
	}
	for _, it := range updated.Items {
		if it.ID == id && (it.Waivable || it.WaivedAt == nil || it.Status != site.PrecheckWaived) {
			t.Fatalf("waived item: %+v", it)
		}
	}
	if _, err := waive(r.ID, id); err == nil {
		t.Fatal("second waiver must be rejected")
	}
	var audits int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events
 WHERE environment_id=$1 AND resource_id=$2 AND actor_type='user' AND detail->>'authSubjectType'=$3
 AND (action='site.precheck.run' OR (action='site.precheck.waive' AND detail->>'itemId'=$4 AND detail->>'reason'='现场核对'))`,
		h.EnvID, r.ID, store.SubjectTypePersonalToken, id).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("precheck and waiver audits=%d err=%v", audits, err)
	}
}
