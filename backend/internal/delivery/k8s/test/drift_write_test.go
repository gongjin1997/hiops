package k8s_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"hiops/internal/delivery/k8s"
)

func TestK8sDriftSnapshotPostgres(t *testing.T) {
	ctx := t.Context()
	var unavailable, replace atomic.Bool
	var payload atomic.Value
	var requests atomic.Int32
	var update func()
	cluster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if unavailable.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if raw, _ := payload.Load().(string); raw != "" {
			_, _ = w.Write([]byte(raw))
			return
		}
		if replace.Swap(false) {
			update()
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer cluster.Close()
	h := newRolloutHarness(t, cluster.URL)
	path := "/api/v1/environments/" + h.EnvID + "/k8s/drift-check"
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	update = func() {
		if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_k8s_applied_snapshots SET applied_run_id='replacement',updated_at=clock_timestamp() WHERE service_name='app'`); err != nil {
			t.Error(err)
		}
	}
	call := func(svc string, code int) k8s.K8sDriftReport {
		t.Helper()
		r, b := doJSON(t, h, "POST", path, map[string]string{"serviceName": svc})
		if r.StatusCode != code {
			t.Errorf("%q: HTTP %d, want %d", svc, r.StatusCode, code)
		}
		var out k8s.K8sDriftReport
		if code == 200 {
			if err := json.Unmarshal(b, &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	counts := func(changes, audits int) {
		t.Helper()
		var n, a int
		err := h.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM delivery_live_inventory_events WHERE environment_id=$1 AND source_kind='k8s_drift'),
 (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action='k8s.drift_check')`, h.EnvID).Scan(&n, &a)
		if err != nil || n != changes || a != audits {
			t.Errorf("changes=%d audits=%d want %d/%d err=%v", n, a, changes, audits, err)
		}
	}
	call("app", 422)
	exec(`INSERT INTO delivery_k8s_applied_snapshots(environment_id,service_name)VALUES($1,'app')`, h.EnvID)
	for _, doc := range []string{"null", "[]", "{}", "[null]", `[{"kind":"ConfigMap"}]`} {
		exec(`UPDATE delivery_k8s_applied_snapshots SET rendered_docs=$1::jsonb WHERE service_name='app'`, doc)
		if _, ok, err := k8s.LoadAppliedSnapshot(ctx, h.DB, h.EnvID, "app"); ok || err == nil {
			t.Errorf("loaded invalid snapshot %s", doc)
		}
		call("app", 422)
	}
	if requests.Load() != 0 {
		t.Error("read cluster with invalid snapshot")
	}
	for _, svc := range []string{"app", "worker"} {
		snap := k8s.AppliedSnapshot{EnvID: h.EnvID, ServiceName: svc}
		if err := k8s.SaveAppliedSnapshot(ctx, h.DB, snap); err == nil {
			t.Error("saved empty snapshot")
		}
		snap.RenderedDocs = []map[string]any{{"kind": "ConfigMap", "metadata": map[string]any{"name": svc}}}
		if err := k8s.SaveAppliedSnapshot(ctx, h.DB, snap); err != nil {
			t.Fatal(err)
		}
	}
	unavailable.Store(true)
	call("app", 422)
	unavailable.Store(false)
	for _, raw := range []string{"null", "{}", `{"kind":"ConfigMap","metadata":{"name":"another"}}`, `{"kind":"Service","metadata":{"name":"app"}}`, `{"kind":"ConfigMap","metadata":{"name":"app","namespace":"elsewhere"}}`} {
		payload.Store(raw)
		call("app", 422)
	}
	payload.Store("")
	replace.Store(true)
	call("app", 409)
	counts(0, 0)
	exec(`CREATE FUNCTION suppress_drift() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
 CREATE TRIGGER suppress_drift BEFORE INSERT ON delivery_live_inventory_events FOR EACH ROW WHEN (NEW.target_key='container:worker') EXECUTE FUNCTION suppress_drift()`)
	call("", 500)
	counts(0, 0)
	exec(`DROP TRIGGER suppress_drift ON delivery_live_inventory_events;
 CREATE TRIGGER suppress_drift BEFORE INSERT ON audit_env_events FOR EACH ROW WHEN (NEW.action='k8s.drift_check') EXECUTE FUNCTION suppress_drift()`)
	call("", 500)
	counts(0, 0)
	exec(`DROP TRIGGER suppress_drift ON audit_env_events`)
	report := call("", 200)
	if !report.Drifted || report.DriftedCount != 2 || report.CheckedObjects != 2 || report.CheckedServices != 2 {
		t.Errorf("expected two missing objects, got %+v", report)
	}
	counts(2, 1)
}
