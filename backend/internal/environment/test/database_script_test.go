package environment_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"hiops/internal/app"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/environment/dbconn"
	"hiops/internal/execution"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func TestD26NamedScriptStackPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	in, schema := localConnection(t, h, "业务库")
	path := connectionPath(h.EnvID)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	other, otherSchema := localConnection(t, h, in.Name)
	databaseRequest(t, h, "POST", connectionPath("main"), other, 201, nil)
	config := map[string]any{"connectionRef": in.Name, "sqlContent": "CREATE TABLE IF NOT EXISTS d26_sample(n int); INSERT INTO d26_sample VALUES (NUM)", "replace": []map[string]string{{"key": "NUM", "value": "42"}}}
	tpl := deployapi.DeployTemplateCreateRequest{Name: "样例", Steps: []deployapi.TemplateStep{{Key: "database", Type: "sqlTool", Config: config}}}
	expectField := func(method, url string, body any, field string) {
		t.Helper()
		raw := databaseRequest(t, h, method, url, body, 422, nil)
		if !bytes.Contains(raw, []byte(`"field":"`+field+`"`)) {
			t.Fatal("field missing", field)
		}
	}
	const ref = "steps[0].config.connectionRef"
	expectField("POST", base+"/templates", tpl, ref)
	var d dbconn.DatabaseConnectionDetail
	databaseRequest(t, h, "POST", path, in, 201, &d)
	for _, k := range []string{"envId", "host", "password", "username", "connectionUrl", "paramSnapshotId", "sslmode", "settings"} {
		config[k] = "fixture-not-a-secret"
		expectField("POST", base+"/templates", tpl, ref)
		delete(config, k)
	}
	var saved deployapi.TemplateRecord
	databaseRequest(t, h, "POST", base+"/templates", tpl, 201, &saved)
	if strings.TrimSpace(saved.Version) == "" {
		t.Fatal("missing saved template version")
	}
	exists := func(raw []byte) {
		t.Helper()
		for _, k := range []string{"connectionUrl", "username", "password", "127.0.0.1", schema, "postgres://"} {
			if bytes.Contains(raw, []byte(k)) {
				t.Fatalf("connection attribute in template or execution")
			}
		}
		if !bytes.Contains(raw, []byte(in.Name)) {
			t.Fatal("missing saved reference")
		}
	}
	exists(databaseRequest(t, h, "GET", base+"/templates/"+saved.ID+"/export", nil, 200, nil))
	run := func(id string) deployapi.StackRecord {
		t.Helper()
		var st deployapi.StackRecord
		raw := databaseRequest(t, h, "POST", base+"/stacks", map[string]string{"templateId": id}, 202, &st)
		exists(raw)
		if st.Status != execution.StatusSucceeded {
			t.Fatalf("expected completed SQL stack, got %s", st.Status)
		}
		return st
	}
	st := run(saved.ID)
	run(saved.ID)
	var n int
	if err := h.DB.QueryRow(`SELECT count(*) FROM "` + schema + `".d26_sample WHERE n=42`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("direct executions count=%d error=%v", n, err)
	}
	var absent bool
	if err := h.DB.QueryRow("SELECT to_regclass($1) IS NULL", otherSchema+".d26_sample").Scan(&absent); err != nil || !absent {
		t.Fatal("wrote to other environment")
	}
	var persisted []byte
	if err := h.DB.QueryRow("SELECT input_json FROM exec_steps WHERE run_id=$1", st.ExecutionRunID).Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	exists(persisted)
	testkit.SaveDeliveryFile(t, h.DB, h.EnvID, "d26-sample.sql", "INSERT INTO d26_sample VALUES(101);")
	tpl.Version = saved.Version
	tpl.Steps[0].Config = map[string]any{"connectionRef": in.Name, "sqlFile": "s3://delivery/d26-sample.sql", "sqlVersion": "d26-v1"}
	databaseRequest(t, h, "PUT", base+"/templates/"+saved.ID, tpl, 200, nil)
	run(saved.ID)
	run(saved.ID)
	if err := h.DB.QueryRow(`SELECT count(*) FROM "` + schema + `".d26_sample WHERE n=101`).Scan(&n); err != nil || n != 1 {
		t.Fatal("file not idempotent")
	}
	var g deployapi.RunGroupRecord
	databaseRequest(t, h, "POST", base+"/run-groups", deployapi.DeployRunGroupCreateRequest{Name: "本地组合模板", Members: []deployapi.RunGroupMember{{TemplateID: saved.ID}}}, 201, &g)
	databaseRequest(t, h, "POST", base+"/stacks", map[string]any{"templateKind": "group", "templateId": g.ID}, 202, nil)
	in.Name = "已改名"
	in.Revision = d.Revision
	in.Password = ""
	databaseRequest(t, h, "PUT", path+"/"+d.ID, in, 200, nil)
	expectField("PUT", base+"/templates/"+saved.ID, tpl, ref)
	expectField("POST", base+"/templates/"+saved.ID+"/save-as", map[string]any{}, ref)
	var preview deployapi.TemplatePreview
	databaseRequest(t, h, "POST", base+"/templates/preview", deployapi.TemplateArchive{FormatVersion: 1, Template: tpl}, 200, &preview)
	if len(preview.Issues) != 1 || preview.Issues[0].Field != ref {
		t.Fatalf("missing connection not identified in preview: %+v", preview.Issues)
	}
	expectField("POST", base+"/templates", preview.Template, ref)
	expectField("POST", base+"/components", map[string]any{"name": tpl.Name, "code": "database", "steps": tpl.Steps}, ref)
	expectField("POST", base+"/stacks", map[string]string{"templateId": saved.ID}, ref)
	expectField("POST", base+"/stacks", map[string]any{"templateKind": "group", "templateId": g.ID}, "members[0]."+ref)
	// Dispatch a previously admitted step after the registration was renamed.
	exec := h.Server.Execution
	req := execution.CreateRunRequest{EnvID: h.EnvID, Kind: execution.KindTemplate, Name: "已改名", Actor: "initial-admin", SourceRef: saved.ID,
		Steps: []execution.StepSpec{{Key: "sql", ExecutorType: "sqlTool", Input: persisted}}}
	pending, err := exec.CreateRun(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = exec.AdvanceRun(t.Context(), pending.ID); err != nil {
		t.Fatal(err)
	}
	checked, err := exec.GetRun(t.Context(), h.EnvID, pending.ID)
	if err != nil || checked.Status != execution.StatusFailed {
		t.Fatalf("invalidated execution got %s", checked.Status)
	}
	if err = h.DB.QueryRow(`SELECT count(*) FROM "` + schema + `".d26_sample`).Scan(&n); err != nil || n != 3 {
		t.Fatal("stale action side effect")
	}
	t.Log("authenticated deployment, exact environment, inline twice, environment file once, group, five save paths, stale stack and group 422, stale dispatch failed")
}

func TestD26RegisteredStepAndRetryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	in, _ := localConnection(t, h, "样例连接")
	path := connectionPath(h.EnvID)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	var d dbconn.DatabaseConnectionDetail
	databaseRequest(t, h, "POST", path, in, 201, &d)
	var tpl deployapi.TemplateRecord
	cfg := map[string]any{"connectionRef": in.Name, "sqlContent": "SELECT 1"}
	databaseRequest(t, h, "POST", base+"/templates", deployapi.DeployTemplateCreateRequest{Name: "测试", Steps: []deployapi.TemplateStep{{Key: "a", Type: "sqlTool", Config: cfg}}}, 201, &tpl)
	h.API("PUT", "/api/v1/system/settings/security", map[string]any{"outboundStrict": true, "outboundAllowlist": []string{}}, 200, nil)
	var st deployapi.StackRecord
	raw := databaseRequest(t, h, "POST", base+"/stacks", map[string]string{"templateId": tpl.ID}, 202, &st)
	if st.Status != execution.StatusFailed || bytes.Contains(raw, []byte(in.Host)) {
		t.Fatal("dispatch must recheck live policy and hide host")
	}
	h.AllowLocalOutbound()
	in.Revision = 1
	in.Name = "changed"
	in.Password = ""
	databaseRequest(t, h, "PUT", path+"/"+d.ID, in, 200, nil)
	databaseRequest(t, h, "POST", base+"/stacks/"+st.ID+"/actions/retry", map[string]any{}, 422, nil)
	// Stored steps and newly submitted steps require the same registered name.
	for _, field := range []string{"connectionUrl", "paramSnapshotId"} {
		bad := deployapi.TemplateRecord{ID: store.UID(), Version: "v1", Name: "未登记连接", Steps: []deployapi.TemplateStep{
			{Key: "sql", Type: "sqlTool", Config: map[string]any{field: "invalid-target", "sqlContent": "SELECT 1"}},
		}}
		sampleproduct.SaveTemplate(t, h.DB, h.EnvID, bad)
		raw := databaseRequest(t, h, "POST", base+"/stacks", map[string]string{"templateId": bad.ID}, 422, nil)
		if bytes.Contains(raw, []byte("invalid-target")) || !bytes.Contains(raw, []byte("steps[0]")) {
			t.Errorf("invalid %s must be rejected at the template step", field)
		}
	}
}

func TestD26QueuedRegistrationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	in, id, original := h.RegisterProductConnection(h.EnvID, "队列库")
	_, _, other := h.RegisterProductConnection(h.EnvID, "另一个库")
	base := "/api/v1/environments/" + h.EnvID + "/deploy"
	var tpl deployapi.TemplateRecord
	h.API("POST", base+"/templates", deployapi.DeployTemplateCreateRequest{Name: "排队脚本", Steps: []deployapi.TemplateStep{
		{Key: "wait", Type: "sleepStep", Config: map[string]any{"seconds": 1}},
		{Key: "database", Type: "sqlTool", DependsOn: []string{"wait"}, Config: map[string]any{"connectionRef": in.Name, "sqlContent": "CREATE TABLE queued_data(n int)"}},
	}}, 201, &tpl)
	stack := func() deployapi.StackRecord {
		t.Helper()
		var st deployapi.StackRecord
		h.API("POST", base+"/stacks", map[string]string{"templateId": tpl.ID}, 202, &st)
		return st
	}
	h.API("POST", "/api/v1/environments/"+h.EnvID+"/executions", map[string]any{
		"kind": "template", "name": "脱离模板", "steps": []map[string]any{{"stepKey": "db", "executorType": "sqlTool", "input": tpl.Steps[1].Config}},
	}, 422, nil)
	st := stack()
	path := connectionPath(h.EnvID) + "/" + id
	in.Password = ""
	in.Revision = 1
	in.Settings[1].Value = other
	h.API("PUT", path, in, 200, nil)
	if h.WaitJob(st.ExecutionRunID).Status != execution.StatusFailed {
		t.Fatal("stale stack ran")
	}
	h.API("POST", base+"/stacks/"+st.ID+"/actions/retry", map[string]any{}, 422, nil)
	var untouched bool
	if err := h.DB.QueryRow(`SELECT to_regclass($1) IS NULL AND to_regclass($2) IS NULL`, original+".queued_data", other+".queued_data").Scan(&untouched); err != nil || !untouched {
		t.Fatal("stale SQL write", err)
	}
	next := stack()
	h.API("POST", path+"/test", map[string]int{"revision": 2}, 200, nil)
	if h.WaitJob(next.ExecutionRunID).Status != execution.StatusSucceeded {
		t.Fatal("new stack did not use updated registration")
	}
	if err := h.DB.QueryRow(`SELECT to_regclass($1) IS NULL AND to_regclass($2) IS NOT NULL`, original+".queued_data", other+".queued_data").Scan(&untouched); err != nil || !untouched {
		t.Fatal("new stack used the wrong database", err)
	}
}

func TestD26OpenAPI(t *testing.T) {
	doc := app.CollectOpenAPIDocument()
	base := "/environments/{environment}/database-connections"
	for _, pair := range []string{"get ", "post ", "get /{id}", "put /{id}", "post /{id}/test", "get /candidates"} {
		method, suffix, _ := strings.Cut(pair, " ")
		op := doc.Paths[base+suffix][method]
		if op == nil {
			t.Fatal("missing operation", pair)
		}
		b, _ := json.Marshal(op)
		if !bytes.Contains(b, []byte("environment")) {
			t.Fatal("scope missing")
		}
	}
	b, _ := json.Marshal(doc.Components.Schemas["DatabaseConnectionInput"])
	if !bytes.Contains(b, []byte(`"writeOnly":true`)) || !bytes.Contains(b, []byte(`"host"`)) {
		t.Fatal("incomplete schema")
	}
}
