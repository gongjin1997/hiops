package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"hiops/internal/delivery"
	"hiops/internal/store"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDeploymentBackgroundResumesAfterProcessRestart(t *testing.T) {
	if schema := os.Getenv("HIOPS_TEST_BACKGROUND_SCHEMA"); schema != "" {
		runDeploymentSchedulerProcess(t, schema)
		return
	}
	server, h := projectionServer(t, Options{})
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	admin := loginProjectionUser(t, h, "admin")
	peer := createProjectionEnvironment(t, h, admin, "后台隔离回放")
	other, err := server.legacyEnvironment(ctx, peer)
	if err != nil {
		t.Fatal(err)
	}
	const fixture = "bg-project"
	seed := func(db *sql.DB, app, parameter string) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO legacy_deploy_project(id,name,version,type)
 VALUES ('bg-project','测试工程','1','upgrade')`); err != nil {
			t.Fatal(err)
		}
		progress := portalInput{
			"6": portalInput{"keep": true},
			"8": portalInput{"templateList": []portalInput{{"id": "bg-validate", "appid": app, "deployType": "appDeploy", "templateType": "model", "status": "success"}}},
		}
		if _, err := db.Exec("INSERT INTO legacy_deploy_progress(id,deploy_preparation) VALUES($1,$2)", fixture, marshalEngineering(progress)); err != nil {
			t.Fatal(err)
		}
		for _, model := range []portalInput{
			{"amId": "bg-validate", "appId": app, "stepParams": []portalInput{{"name": parameter}}},
			{"amId": "bg-check", "appId": app, "steps": []portalInput{{"stepType": "startStep", "stepName": "检查"}}},
		} {
			if _, err := db.Exec("INSERT INTO "+store.LegacyTablePrefix+"deployment_doc(family,id,payload) VALUES('dp_appmodel_t',$1,$2)", model["amId"], marshalEngineering(model)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec(`INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status,dialing_test)
 VALUES ('bg-service',$1,$2,'bg-check','安全本地检查','appDeploy','M2',1,'test','fail',
 '{"delay":60,"config":{"scriptTestConfig":"require","scriptTest":{"testScriptId":"bg-check"}}}')`, fixture, app); err != nil {
			t.Fatal(err)
		}
	}
	seed(server.DB, "main", "provided")
	seed(other.db, peer, "absent")
	if _, err = server.DB.Exec(`INSERT INTO legacy_deploy_parameter_version(id,key_name,key_value,parameter_type,version_tag,appid,version_time)
 VALUES('bg-param','provided','present','global','last','main',1)`); err != nil {
		t.Fatal(err)
	}
	queue := func(environment string, test bool) {
		t.Helper()
		identityRequest(t, h, "POST", testNativeAPI+"/session/environment", portalInput{"environmentId": environment}, admin, 200, nil)
		var result portalInput
		identityRequest(t, h, "POST", engineeringTemplatePrefix+"/validate/async?projectId="+fixture, []string{"bg-validate", "bg-validate"}, admin, 200, &result)
		if !recSuccess(result) {
			t.Fatal(result)
		}
		if test {
			identityRequest(t, h, "POST", engineeringAPI+"/start/test/single?projectId="+fixture+"&deployLevel=M2&id=bg-service", nil, admin, 200, &result)
			if !recSuccess(result) {
				t.Fatal(result)
			}
		}
	}
	queue("main", true)
	queue(peer, false)
	if _, err = server.DB.Exec("UPDATE " + store.LegacyTablePrefix + "engineering_template_work SET state=CASE WHEN validation_inputs IS NULL THEN 'running' ELSE 'snapshot_running' END,lease='previous-process',expires=clock_timestamp()-interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	var schema string
	if err = server.DB.QueryRow("SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	verify := func(db *sql.DB, templateStatus string, jobs int) error {
		var state, raw, preparation string
		var count int
		err := db.QueryRow(`SELECT state,result::text,(SELECT count(*) FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family='dp_appmodel_job_t'),
 (SELECT deploy_preparation FROM legacy_deploy_progress WHERE id='bg-project')
 FROM `+store.LegacyTablePrefix+`engineering_template_work WHERE entry_key='bg-validate' AND result IS NOT NULL`).Scan(&state, &raw, &count, &preparation)
		var result portalInput
		if err != nil || json.Unmarshal([]byte(raw), &result) != nil || state != "done" || portalText(result, "status") != templateStatus || count != jobs {
			return fmt.Errorf("template status=%s jobs=%d (%v)", raw, count, err)
		}
		var progress portalInput
		if json.Unmarshal([]byte(preparation), &progress) != nil || mapField(progress, "6")["keep"] != true ||
			portalText(mapField(mapField(mapField(progress, "8"), "templateValidate"), "bg-validate"), "status") != templateStatus {
			return fmt.Errorf("legacy preparation and queue result diverged")
		}
		return nil
	}
	wait := func(label string, check func() error) {
		t.Helper()
		deadline := time.NewTimer(10 * time.Second)
		defer deadline.Stop()
		interval := time.NewTicker(75 * time.Millisecond)
		defer interval.Stop()
		for {
			if err := check(); err == nil {
				return
			}
			select {
			case <-deadline.C:
				t.Fatalf("%s: %v", label, check())
			case <-interval.C:
			}
		}
	}
	start := func() func() {
		t.Helper()
		worker, stop := context.WithCancel(ctx)
		binary, err := os.Executable()
		if err != nil {
			stop()
			t.Fatal(err)
		}
		command := exec.CommandContext(worker, binary, "-test.run", "^TestDeploymentBackgroundResumesAfterProcessRestart$")
		command.Env = append(os.Environ(), "HIOPS_TEST_BACKGROUND_SCHEMA="+schema)
		if err = command.Start(); err != nil {
			stop()
			t.Fatal(err)
		}
		return sync.OnceFunc(func() { stop(); _ = command.Wait() })
	}
	first := start()
	defer first()
	wait("reclaimed expired validation lease", func() error { return verify(server.DB, "success", 0) })
	wait("second environment produced its own failed validation", func() error { return verify(other.db, "fail", 0) })
	first()
	var pending bool
	if err = server.DB.QueryRow("SELECT state='waiting' AND due>clock_timestamp() FROM " + store.LegacyTablePrefix + "engineering_items WHERE service='bg-service'").Scan(&pending); err != nil || !pending {
		t.Fatal(pending, err)
	}
	if _, err = server.DB.Exec("UPDATE " + store.LegacyTablePrefix + "engineering_items SET due=clock_timestamp() WHERE service='bg-service'"); err != nil {
		t.Fatal(err)
	}
	second := start()
	defer second()
	wait("registered worker resumed delayed script test and committed receipt", func() error {
		if err := verify(server.DB, "success", 1); err != nil {
			return err
		}
		var phase string
		if err := server.DB.QueryRow("SELECT stage||'/'||status FROM legacy_deploy_service_log WHERE id='bg-service'").Scan(&phase); err != nil {
			return err
		}
		if phase != "test/success" {
			return fmt.Errorf("stage %s", phase)
		}
		return verify(other.db, "fail", 0)
	})
}

func runDeploymentSchedulerProcess(t *testing.T, schema string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" && u.Scheme != "postgresql" {
		t.Fatal("expected isolated PostgreSQL URL")
	}
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	server, err := New(ctx, db, Options{
		AdminPassword:  testEnvironmentPassword,
		EnvironmentDSN: dsn,
		Delivery:       delivery.Options{CredentialKey: strings.Repeat("5c", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	server.RunSchedulers(ctx)
}
