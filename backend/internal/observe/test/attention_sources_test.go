package observe_test

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestAttentionCheckpointAndExpiryPostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	db := testkit.FreshDB(t, dsn)
	srv, err := app.New(t.Context(), db, app.Options{DSN: dsn, AdminPassword: rand.Text() + "-Aa2", Delivery: wire.Options{PrecheckMaxAge: time.Hour}})
	if err != nil {
		t.Fatal(err)
	}

	session := rand.Text()
	if _, err = db.Exec(`INSERT INTO iam_sessions(token_hash,user_id,expires_at) VALUES($1,'initial-admin',now()+interval '1 hour')`, store.TokenDigest(session)); err != nil {
		t.Fatal(err)
	}
	testkit.AddEnvironment(t, db, "elsewhere")
	_, err = db.Exec(`INSERT INTO delivery_precheck_runs(id,environment_id,product,version_id,status,gate_satisfied,created_at) VALUES
 ('old','main','lab','v1','passed',true,now()-interval '2 hours'),
 ('failed','main','lab','v2','failed',false,now()-interval '2 hours'),
 ('obsolete','main','lab','v3','passed',true,now()-interval '2 hours'),
 ('new','main','lab','v3','passed',true,now()),
 ('foreign','elsewhere','lab','v1','passed',true,now());
 INSERT INTO flow_templates(environment_id,id,name,revision) VALUES('main','check','复核',1);
 INSERT INTO flow_versions(environment_id,template,revision,spec) VALUES('main','check',1,'{}');
 INSERT INTO flow_runs(environment_id,id,template,revision,owner_id,state,intent_key,fingerprint,created_at)
 VALUES('main','own','check',1,'initial-admin','running','a','a',now()-interval '1 minute'),('main','past','check',1,'initial-admin','failed','b','b',now());
 INSERT INTO flow_steps(environment_id,run_id,key,kind,state) VALUES('main','own','one','checkpoint','waiting'),('main','own','two','checkpoint','waiting'),
 ('main','past','three','checkpoint','waiting');
 INSERT INTO flow_steps(environment_id,run_id,key,kind,state,delivery_project_id)
 VALUES('main','own','other','wait_acceptance','waiting','project');
 INSERT INTO flow_events(environment_id,run_id,step,action,actor,reason) VALUES('main','own','one','waiting','worker','private-fixture')`)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/api/v1/environments/main/overview/attention", nil)
	r.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: session})
	w := httptest.NewRecorder()
	srv.Handler(nil).ServeHTTP(w, r)
	var p observe.OverviewAttention
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &p) != nil || strings.Contains(w.Body.String(), "private-fixture") {
		t.Fatal("attention response", w.Code)
	}
	if p.Total != 3 || p.CountsByType.WorkflowCheckpoint != 2 || p.CountsByType.PrecheckExpired != 1 || len(p.Items) != 3 {
		t.Fatal("counts", p.CountsByType)
	}
	if p.Items[0].Key != "workflow_checkpoint:own:one" || p.Items[1].StepKey != "two" || p.Items[2].PrecheckID != "old" || p.Items[2].VersionID != "v1" {
		t.Fatal("missing references")
	}
}
