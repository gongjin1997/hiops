package site_test

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/testkit/sampleproduct"

	"github.com/lib/pq"
)

func TestSitePlanHostListPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	save := func(hosts ...string) (site.SitePlanView, error) {
		draft := site.SavePlanRequest{Product: "erp", Bindings: []site.ServiceBinding{{ServiceName: "api", Hosts: hosts, GroupHosts: []string{"from-client"}}}}
		return h.Server.Sites.SaveSitePlan(ctx, h.EnvID, draft, "u", "u", "user")
	}
	hosts := []string{" app-01 ", "app-02", "app-01"}
	v, err := save(hosts...)
	want := []string{"app-01", "app-02"}
	if err != nil || len(v.Bindings) != 1 || v.Bindings[0].Replicas != 2 || !slices.Equal(v.Bindings[0].Hosts, want) || !slices.Equal(v.GeneratedHostParam["API_HOSTS"], want) || hosts[0] != " app-01 " {
		t.Errorf("persisted hosts, generated hosts, replica count or original input changed unexpectedly: %v", err)
	}
	for _, bad := range []string{"  ", "bad\x00name"} {
		h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", site.SavePlanRequest{
			Product: "erp", Bindings: []site.ServiceBinding{{ServiceName: "api", Hosts: []string{"new", bad}}},
		}, http.StatusUnprocessableEntity, nil)
	}
	var picked []string
	if err := h.DB.QueryRowContext(ctx, `SELECT hosts FROM delivery_site_service_bindings
 WHERE environment_id=$1 AND product='erp' AND 'app-01'=ANY(hosts)`, h.EnvID).Scan(pq.Array(&picked)); err != nil || !slices.Equal(picked, want) {
		t.Fatalf("stored hosts %q, err=%v", picked, err)
	}
	for _, bad := range []string{`ARRAY[NULL::text]`, `ARRAY[['one'],['two']]`} {
		if _, err := h.DB.ExecContext(ctx, "UPDATE delivery_site_service_bindings SET hosts="+bad+" WHERE environment_id=$1", h.EnvID); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	v, err = save()
	if err != nil || len(v.Bindings) != 1 || v.Bindings[0].Hosts == nil || len(v.Bindings[0].Hosts) != 0 {
		t.Fatalf("empty selection: %v", err)
	}
}

func TestSitePlanBatchInputPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	url := "/api/v1/environments/" + h.EnvID + "/site/plan"
	req := site.SavePlanRequest{
		Product: "local",
		Bindings: []site.ServiceBinding{
			{ServiceName: "api"},
			{ServiceName: " api "},
			{ServiceName: "worker", Product: "other"},
			{ServiceName: "web", EnvID: "not-this-environment"},
		},
		Parameters: []site.ParamValueInput{
			{Key: "BASE", Value: "initial"},
			{Key: " BASE ", Scope: "environment", Value: "ambiguous"},
			{Key: "BASE", Scope: "service", Service: "api", Value: "A"},
			{Key: " BASE ", Scope: "service", Service: " api ", Value: "B"},
			{Key: "SCOPE", Scope: "sevice"},
			{Key: "MISSING", Scope: "service", Service: " "},
			{Key: "IGNORED", Scope: "environment", Service: "api"},
			{Key: "CLASH", Scope: "service", Service: "left|right"},
			{Key: "left|right", Scope: "service", Service: "api"},
			{Key: "BAD_TEXT", Value: "a\x00z"},
		},
	}
	fields := decodeG05Fields(t, h.DoRaw(http.MethodPut, url, req, nil), http.StatusUnprocessableEntity)
	want := []string{"bindings[1].serviceName", "bindings[2].product", "bindings[3].envId",
		"parameters[1].key", "parameters[3].key", "parameters[4].scope", "parameters[5].service",
		"parameters[6].service", "parameters[7].service", "parameters[8].key", "parameters[9].value"}
	if len(fields) != len(want) {
		t.Errorf("expected %d errors, got %d", len(want), len(fields))
	}
	for _, name := range want {
		if fields[name] == "" {
			t.Errorf("missing field %s", name)
		}
	}
	var n int
	if err := h.DB.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM delivery_site_service_bindings WHERE environment_id=$1 AND product='local')+
 (SELECT count(*) FROM delivery_site_param_values WHERE environment_id=$1 AND product='local')+
 (SELECT count(*) FROM delivery_param_history WHERE environment_id=$1 AND (description='local' OR scope='local'))+
 (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND resource_id='local' AND action='site.plan.save')`, h.EnvID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("invalid batch left %d rows: %v", n, err)
	}
}

func TestSitePlanBatchScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	svc := *h.Server.Sites
	var callbacks int
	svc.OnSitePlanSaved = func(_ context.Context, env, product, _ string, bindings []site.ServiceBinding, _ string) {
		callbacks++
		if env != h.EnvID || product != "local" || len(bindings) != 1 || bindings[0].ServiceName != "api" || bindings[0].Replicas != 2 {
			t.Error("callback must use the saved service identity and replica count")
		}
	}
	req := site.SavePlanRequest{
		Product:  " local ",
		Bindings: []site.ServiceBinding{{ServiceName: " api ", Hosts: []string{"a", "b"}}},
		Parameters: []site.ParamValueInput{
			{Key: " PORT ", Value: "global"},
			{Key: "PORT", Scope: " service ", Service: " api ", Value: "local-1"},
			{Key: "PORT", Scope: "service", Service: "worker", Value: "local-2"},
		},
	}
	view, err := svc.SaveSitePlan(ctx, h.EnvID, req, "op", "operator", "user")
	if err != nil {
		t.Fatal(err)
	}
	if req.Bindings[0].ServiceName != " api " || req.Bindings[0].Replicas != 0 || req.Parameters[0].Key != " PORT " || req.Parameters[1].Scope != " service " {
		t.Fatal("save mutated input")
	}
	if callbacks != 1 || len(view.Bindings) != 1 || view.Bindings[0].ServiceName != "api" || view.Bindings[0].Replicas != 2 {
		t.Fatalf("callbacks=%d bindings=%d", callbacks, len(view.Bindings))
	}
	values, err := readSavedValues(t, h, "local")
	if err != nil || values["environment||PORT"] != "global" || values["service|api|PORT"] != "local-1" || values["service|worker|PORT"] != "local-2" {
		t.Errorf("same name in different scopes must remain independent: %v", err)
	}
}

func TestSitePlanBatchStatementsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx, svc := t.Context(), *h.Server.Sites
	svc.OnSitePlanSaved = nil
	seed := sitePlanInput("app")
	initial, err := svc.SaveSitePlan(ctx, h.EnvID, seed, "actor", "operator", "user")
	if err != nil {
		t.Fatal(err)
	}
	// Count statements, not rows. Existing and new records share one upsert.
	if _, err := h.DB.ExecContext(ctx, `CREATE TABLE planning_statements(tab text);
 CREATE FUNCTION count_planning_batch() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO planning_statements VALUES(TG_TABLE_NAME); RETURN NULL; END $$;
 CREATE TRIGGER batch_bindings AFTER INSERT ON delivery_site_service_bindings FOR EACH STATEMENT EXECUTE FUNCTION count_planning_batch();
 CREATE TRIGGER batch_params AFTER INSERT ON delivery_site_param_values FOR EACH STATEMENT EXECUTE FUNCTION count_planning_batch();
 CREATE TRIGGER batch_history AFTER INSERT ON delivery_param_history FOR EACH STATEMENT EXECUTE FUNCTION count_planning_batch()`); err != nil {
		t.Fatal(err)
	}
	seed.Bindings[0] = initial.Bindings[0]
	seed.Bindings[0].Replicas = 3
	seed.Bindings = append(seed.Bindings, site.ServiceBinding{ServiceName: "web", Hosts: []string{"web1", "web2"}, Port: 8081, Spec: map[string]string{"cpu": "500m"}}, site.ServiceBinding{ServiceName: "worker", WorkPath: " /tmp/work "})
	seed.Parameters[0].Value = "9090"
	seed.Parameters = append(seed.Parameters, site.ParamValueInput{Key: "PORT", Scope: "service", Service: "web", Value: "8081"}, site.ParamValueInput{Key: "LOGIN", Sensitive: true, Value: "synthetic-credential"}, site.ParamValueInput{Key: "OMITTED", Sensitive: true})
	view, err := svc.SaveSitePlan(ctx, h.EnvID, seed, "actor", "operator", "user")
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Bindings) != 3 || len(view.Parameters) != 3 {
		t.Fatalf("bindings=%d parameters=%d", len(view.Bindings), len(view.Parameters))
	}
	for _, b := range view.Bindings {
		switch b.ServiceName {
		case "db":
			if b.ID != initial.Bindings[0].ID || b.Replicas != 3 || !b.UpdatedAt.After(initial.Bindings[0].UpdatedAt) {
				t.Error("changed binding lost identity or revision")
			}
		case "web":
			if b.Replicas != 2 || len(b.Hosts) != 2 || b.Port != 8081 || b.Spec["cpu"] != "500m" {
				t.Error("batch lost service fields")
			}
		case "worker":
			if b.WorkPath != "/tmp/work" || b.Replicas != 1 || len(b.Hosts) != 0 || len(b.Spec) != 0 {
				t.Error("missing binding defaults")
			}
		default:
			t.Fatal("unexpected service")
		}
	}
	var types, statements, history, updates, hidden int
	if err := h.DB.QueryRowContext(ctx, `SELECT (SELECT count(DISTINCT tab) FROM planning_statements),
 (SELECT count(*) FROM planning_statements),count(*),count(*) FILTER (WHERE action='update'),
 count(*) FILTER (WHERE sensitive AND param_key='LOGIN' AND new_value='已设置' AND old_value='')
 FROM delivery_param_history WHERE environment_id=$1 AND (description='app' OR scope='app')`, h.EnvID).Scan(&types, &statements, &history, &updates, &hidden); err != nil {
		t.Fatal(err)
	}
	if history != 8 || updates != 2 || hidden != 1 {
		t.Fatalf("history=%d updates=%d hidden=%d", history, updates, hidden)
	}
	if types != 3 || statements != 3 {
		t.Errorf("expected one insert per table, got %d statements on %d tables", statements, types)
	}
	// The binding updated above makes this whole draft stale.
	if _, err := svc.SaveSitePlan(ctx, h.EnvID, seed, "actor", "operator", "user"); err == nil {
		t.Fatal("stale batch accepted")
	}
	seed.Bindings[0].UpdatedAt = time.Time{}
	seed.Bindings[0].ID = "replaced"
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", seed, http.StatusConflict, nil)
	if err := h.DB.QueryRowContext(ctx, "SELECT count(*) FROM planning_statements").Scan(&statements); err != nil || statements != 3 {
		t.Fatalf("rejected batch changed the plan: statements=%d err=%v", statements, err)
	}
}

func TestSitePlanBatchShortPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx, svc := t.Context(), *h.Server.Sites
	calls := 0
	svc.OnSitePlanSaved = func(context.Context, string, string, string, []site.ServiceBinding, string) { calls++ }
	for _, check := range []struct{ name, event, table, condition string }{
		{"bindings", "UPDATE", "delivery_site_service_bindings", "NEW.service_name='web'"},
		{"params", "UPDATE", "delivery_site_param_values", "NEW.param_key='SECOND'"},
		{"history", "INSERT", "delivery_param_history", "NEW.param_key='SECOND'"},
	} {
		t.Run(check.name, func(t *testing.T) {
			req := sitePlanInput(check.name)
			req.Bindings = append(req.Bindings, site.ServiceBinding{ServiceName: "web", Replicas: 3})
			req.Parameters = append(req.Parameters, site.ParamValueInput{Key: "SECOND", Value: "initial"})
			if _, err := svc.SaveSitePlan(ctx, h.EnvID, req, "op", "operator", "user"); err != nil {
				t.Fatal(err)
			}
			before := calls
			suppressSiteWrite(t, h.DB, check.event, check.table, check.condition)
			req.Bindings[0].Replicas, req.Bindings[1].Replicas = 5, 6
			req.Parameters[0].Value, req.Parameters[1].Value = "updated", "updated"
			view, err := svc.SaveSitePlan(ctx, h.EnvID, req, "op", "operator", "user")
			if err == nil || view.EnvID != "" || calls != before {
				t.Fatal("incomplete write reported as saved")
			}
			var changes, events int
			if err := h.DB.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM delivery_site_service_bindings WHERE environment_id=$1 AND product=$2 AND replicas>3)+
 (SELECT count(*) FROM delivery_site_param_values WHERE environment_id=$1 AND product=$2 AND value_text='updated')+
 (SELECT count(*) FROM delivery_param_history WHERE environment_id=$1 AND (description=$2 OR scope=$2) AND action='update'),
 (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND resource_id=$2 AND action='site.plan.save')`, h.EnvID, req.Product).Scan(&changes, &events); err != nil || changes != 0 || events != 1 {
				t.Fatalf("after rollback changes=%d events=%d err=%v", changes, events, err)
			}
		})
	}
}

func waitForPlanWriter(t *testing.T, tx *sql.Tx) {
	t.Helper()
	until := time.Now().Add(10 * time.Second)
	for {
		var waiting bool
		if err := tx.QueryRowContext(t.Context(), `SELECT EXISTS(SELECT 1 FROM pg_locks WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(until) {
			t.Fatal("concurrent writer did not wait for the current transaction")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSitePlanWaitRevisionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx, svc := t.Context(), *h.Server.Sites
	svc.OnSitePlanSaved = nil
	req := sitePlanInput("waiting")
	if _, err := svc.SaveSitePlan(ctx, h.EnvID, req, "op", "operator", "user"); err != nil {
		t.Fatal(err)
	}
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(json_build_array('site-plan',$1::text,$2::text)::text,0))`, h.EnvID, req.Product); err != nil {
		t.Fatal(err)
	}
	type response struct {
		view site.SitePlanView
		err  error
	}
	done := make(chan response, 1)
	req.Bindings[0].Replicas = 5
	req.Parameters[0].Value = "new"
	go func() {
		got, err := svc.SaveSitePlan(ctx, h.EnvID, req, "op", "operator", "user")
		done <- response{got, err}
	}()
	waitForPlanWriter(t, tx)
	var prior time.Time
	if err := tx.QueryRowContext(ctx, `UPDATE delivery_site_service_bindings SET replicas=4,updated_at=clock_timestamp() WHERE environment_id=$1 AND product=$2 RETURNING updated_at`, h.EnvID, req.Product).Scan(&prior); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_site_param_values SET value_text='intermediate',updated_at=$3 WHERE environment_id=$1 AND product=$2`, h.EnvID, req.Product, prior); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-done:
		if r.err != nil || len(r.view.Bindings) != 1 || len(r.view.Parameters) != 1 {
			t.Fatalf("save failed: %v", r.err)
		}
		if !r.view.Bindings[0].UpdatedAt.After(prior) || !r.view.Parameters[0].UpdatedAt.After(prior) {
			t.Error("revision moved backward while waiting for a previous save")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("save still blocked")
	}
	var n int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_param_history WHERE environment_id=$1 AND category='site_plan' AND description=$2 AND old_value='intermediate' AND new_value='new' AND created_at>$3`, h.EnvID, req.Product, prior).Scan(&n); err != nil || n != 1 {
		t.Fatalf("history following prior save=%d err=%v", n, err)
	}
}
