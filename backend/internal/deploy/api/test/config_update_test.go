package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	api "hiops/internal/deploy/api"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

func configURL(h *sampleproduct.ClusterHarness) string {
	return "/api/v1/environments/" + h.EnvID + "/deploy"
}

func seedConfig(t *testing.T, h *sampleproduct.ClusterHarness) {
	t.Helper()
	db := h.DB
	writeFixture(t, db, `INSERT INTO config_labels(environment_id,id,name) VALUES($1,'label','group')`, h.EnvID)
	writeFixture(t, db, `INSERT INTO config_items(environment_id,id,label_id,key,value) SELECT $1, id,'label',id,'initial' FROM unnest(array['first','second']) id`, h.EnvID)
}

func configRow(id, value string) stepMap {
	return stepMap{"itemId": id, "key": id, "value": value}
}

func configTemplate(delay int, rows ...stepMap) stepMap {
	return stepMap{"name": "batch", "steps": []stepMap{{"key": "config", "type": "updateConfig", "name": "batch", "config": stepMap{"configs": rows}, "policy": stepMap{"startAfterSeconds": delay}}}}
}

func configHTTP(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, in any, want int, out any, headers map[string]string) []byte {
	t.Helper()
	res := h.DoRaw(method, path, in, headers)
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != want {
		var fail httpx.ErrorEnvelope
		_ = json.Unmarshal(raw, &fail)
		t.Fatalf("%s status %d want %d, code %s", method, res.StatusCode, want, fail.Error.Code)
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		t.Fatal("invalid response")
	}
	return raw
}

func configSave(t *testing.T, h *sampleproduct.ClusterHarness, in stepMap) string {
	t.Helper()
	var tpl api.TemplateRecord
	configHTTP(t, h, "POST", configURL(h)+"/templates", in, 201, &tpl, nil)
	if tpl.ID == "" {
		t.Fatal("missing template ID")
	}
	return tpl.ID
}
func configStack(t *testing.T, h *sampleproduct.ClusterHarness, id string) api.StackRecord {
	t.Helper()
	var stack api.StackRecord
	configHTTP(t, h, "POST", configURL(h)+"/stacks", stepMap{"templateId": id}, 202, &stack, nil)
	if stack.ExecutionRunID == "" || stack.Run == nil {
		t.Fatal("run missing")
	}
	return stack
}

// assertConfigRow 核对一个配置项现在的值，以及它被改过几次、每次都留了历史。
func assertConfigRow(t *testing.T, h *sampleproduct.ClusterHarness, id, value string, changes int) {
	t.Helper()
	var got string
	var revision, kept int
	err := h.DB.QueryRow(`SELECT value,revision,(SELECT count(*) FROM config_item_revisions r WHERE r.environment_id=i.environment_id AND r.item_id=i.id AND r.revision<=i.revision AND NOT r.sensitive)
 FROM config_items i WHERE i.environment_id=$1 AND i.id=$2`, h.EnvID, id).Scan(&got, &revision, &kept)
	if err != nil || got != value || revision != changes+1 || kept != changes {
		t.Fatalf("item %s value match=%t revision %d history %d, want %d changes: %v", id, got == value, revision, kept, changes, err)
	}
}

func TestUpdateConfigSingleBatchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	base := configURL(h)
	var lib struct {
		Items []struct {
			Type                    string
			Available, TargetsHosts bool
			InputFields             []struct {
				Key, Type string
				Required  bool
			}
		}
	}
	configHTTP(t, h, "GET", base+"/step-types", nil, 200, &lib, nil)
	ready := false
	for _, d := range lib.Items {
		if d.Type == "updateConfig" {
			ready = d.Available && !d.TargetsHosts && len(d.InputFields) == 1 && d.InputFields[0].Key == "configs" && d.InputFields[0].Required
		}
	}
	if !ready {
		t.Fatal("safe single-target contract missing")
	}
	const value = "  batch-only-marker  "
	tplID := configSave(t, h, configTemplate(0, configRow("first", value), configRow("second", "false")))
	var saved api.StackRecord
	key := map[string]string{httpx.IdempotencyKeyHeader: "batch-write-001"}
	request := stepMap{"templateId": tplID}
	data := configHTTP(t, h, "POST", base+"/stacks", request, 202, &saved, key)
	replay := configHTTP(t, h, "POST", base+"/stacks", request, 202, nil, key)
	if !bytes.Equal(data, replay) || bytes.Contains(data, []byte("batch-only-marker")) || bytes.Contains(data, []byte("sealed")) {
		t.Fatal("unsafe replay")
	}
	if saved.Run == nil || len(saved.Run.Steps) != 1 || len(saved.Run.Steps[0].Targets) != 1 || saved.Run.Status != execution.StatusSucceeded {
		t.Fatalf("expected one successful batch, status %s", saved.Status)
	}
	step := saved.Run.Steps[0]
	target := step.Targets[0]
	if target.TargetKind != execution.TargetExternal || len(step.Input) > 0 {
		t.Fatal("batch expanded to host or exposed execution input")
	}
	db := h.DB
	assertConfigRow(t, h, "first", value, 1)
	assertConfigRow(t, h, "second", "false", 1)
	var ok bool
	if err := db.QueryRow(`SELECT
 (SELECT count(*)=2 FROM config_items i JOIN config_item_revisions r ON r.item_id=i.id AND r.revision=i.revision
 WHERE i.updated_by=$2 AND r.updated_by=$2 AND r.value=i.value)
 AND (SELECT count(*)=1 FROM audit_env_events WHERE environment_id=$1 AND action='deploy.config.update' AND resource_id=$3 AND actor_id=$2 AND strpos(detail::text,$4)=0)
 AND (SELECT receipt_json->>'count'='2' AND strpos(receipt_json::text,$4)=0 FROM exec_targets WHERE id=$3)
 AND (SELECT input_json ? 'sealed' AND strpos(input_json::text,$4)=0 FROM exec_steps WHERE id=$5)`, h.EnvID, saved.CreatedBy, target.ID, value, step.ID).Scan(&ok); err != nil || !ok {
		t.Fatal("history, audit, receipt or sealed input mismatch")
	}
	// An already committed target must not write twice even after an attempt reset.
	writeFixture(t, h.DB, `UPDATE exec_targets SET status='pending',max_attempts=2 WHERE id=$1`, target.ID)
	writeFixture(t, h.DB, `UPDATE exec_steps SET status='pending' WHERE id=$1`, step.ID)
	writeFixture(t, h.DB, `UPDATE exec_runs SET status='running' WHERE id=$1`, saved.ExecutionRunID)
	if _, err := h.Server.Execution.AdvanceRun(t.Context(), saved.ExecutionRunID); err != nil {
		t.Fatal("recovery failed")
	}
	if err := h.DB.QueryRow(`SELECT count(*)=2 AND count(DISTINCT idempotency_key)=1 AND bool_and(status='succeeded') FROM exec_attempts WHERE target_id=$1`, target.ID).Scan(&ok); err != nil || !ok {
		t.Fatal("stable attempt identity missing")
	}
	assertConfigRow(t, h, "first", value, 1)
	assertConfigRow(t, h, "second", "false", 1)
}

func TestUpdateConfigGuardsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	db := h.DB
	base := configURL(h)
	safe := configTemplate(0, configRow("first", "changed"))
	id := configSave(t, h, safe)
	snapshot := deploymentState(t, db)
	for _, tc := range []struct {
		name    string
		changes stepMap
		field   string
	}{
		{"unknown", stepMap{"itemId": "missing"}, ".itemId"},
		{"no item", stepMap{"itemId": ""}, ".itemId"},
		{"key", stepMap{"key": "other"}, ".itemId"},
		{"no key", stepMap{"key": ""}, ".itemId"},
		{"blank", stepMap{"value": "   "}, ".value"},
		{"empty", stepMap{"value": nil}, ".value"},
		{"reference", stepMap{"value": "${absent}"}, ".value"},
		{"partial reference", stepMap{"value": "v-${absent}"}, ".value"},
		{"nested", stepMap{"value": stepMap{"password": "private-fixture"}}, ""},
		{"extra", stepMap{"revision": 1}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := configRow("first", "private-fixture")
			for k, v := range tc.changes {
				row[k] = v
			}
			badStep(t, h, "POST", base+"/templates", configTemplate(0, row), "steps[0].config.configs[0]"+tc.field)
		})
	}
	badStep(t, h, "PUT", base+"/templates/"+id, configTemplate(0, configRow("first", "0"), configRow("missing", "false")), "steps[0].config.configs[1].itemId")
	badStep(t, h, "POST", base+"/templates", configTemplate(0, configRow("first", "0"), configRow("first", "1")), "steps[0].config.configs[1].itemId")
	badStep(t, h, "POST", base+"/templates/import", stepMap{"formatVersion": 1, "template": stepMap{"name": "bad", "steps": []stepMap{{"type": "updateConfig", "config": stepMap{"configs": []stepMap{configRow("missing", "private-fixture")}}}}}}, "steps[0].config.configs[0].itemId")
	policyBody := configTemplate(0, configRow("first", "false"))
	policyBody["steps"].([]stepMap)[0]["policy"] = stepMap{"onFailure": "continue", "retryCount": 1, "failureTolerancePercent": 100}
	badStep(t, h, "POST", base+"/templates", policyBody, "steps[0].policy.onFailure", "steps[0].policy.retryCount", "steps[0].policy.failureTolerancePercent")
	bad := configTemplate(0, configRow("first", "${hidden}"))
	bad["parameters"] = []stepMap{{"key": "hidden", "type": "string", "sensitive": true}}
	badStep(t, h, "POST", base+"/templates", bad, "steps[0].config.configs[0].value")
	for _, tc := range []struct{ name, change, undo string }{
		{"sensitive", `UPDATE config_items SET sensitive=true,secret='x',value='' WHERE id='first'`, `UPDATE config_items SET sensitive=false,secret=NULL,value='initial' WHERE id='first'`},
		{"renamed", `UPDATE config_items SET key='renamed' WHERE id='first'`, `UPDATE config_items SET key='first' WHERE id='first'`},
		{"deleted", `UPDATE config_items SET id='gone' WHERE id='first'`, `UPDATE config_items SET id='first' WHERE id='gone'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFixture(t, db, tc.change)
			defer writeFixture(t, db, tc.undo)
			badStep(t, h, "POST", base+"/templates", safe, "steps[0].config.configs[0].itemId")
			badStep(t, h, "POST", base+"/templates/"+id+"/save-as", stepMap{"name": "copy"}, "steps[0].config.configs[0].itemId")
			badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": id}, "steps[0].config.configs[0].itemId")
			if snapshot != deploymentState(t, db) {
				t.Error("rejection wrote data")
			}
		})
	}
	// A user cannot enqueue a hand-crafted update through the generic execution API.
	direct := stepMap{"kind": "template", "sourceRef": id, "steps": []stepMap{{"stepKey": "a", "executorType": "updateConfig", "input": stepMap{"configs": []stepMap{configRow("first", "private-fixture")}}}}}
	raw := configHTTP(t, h, "POST", "/api/v1/environments/"+h.EnvID+"/executions", direct, 400, nil, nil)
	if bytes.Contains(raw, []byte("private-fixture")) || snapshot != deploymentState(t, db) {
		t.Error("generic route bypassed admission")
	}
	assertConfigRow(t, h, "first", "initial", 0)
}

func releaseConfig(t *testing.T, h *sampleproduct.ClusterHarness, id string) execution.Run {
	t.Helper()
	writeFixture(t, h.DB, `UPDATE exec_steps SET started_at=now()-interval '2 hours' WHERE run_id=$1`, id)
	if _, err := h.Server.Execution.AdvanceRun(t.Context(), id); err != nil {
		t.Fatal("failed advancing batch")
	}
	r, err := h.Server.Execution.GetRun(t.Context(), h.EnvID, id)
	if err != nil {
		t.Fatal("cannot read run")
	}
	return r
}
func TestUpdateConfigRollbackPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	db := h.DB
	id := configSave(t, h, configTemplate(0, configRow("first", "new"), configRow("second", "private-fixture")))
	writeFixture(t, db, `CREATE FUNCTION block_history() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.item_id='second' THEN RAISE EXCEPTION 'private-fixture'; END IF; RETURN NEW; END $$;
 CREATE TRIGGER block_history BEFORE INSERT ON config_item_revisions FOR EACH ROW EXECUTE FUNCTION block_history()`)
	stack := configStack(t, h, id)
	if stack.Status != execution.StatusFailed {
		t.Fatalf("history fault status %s", stack.Status)
	}
	assertConfigRow(t, h, "first", "initial", 0)
	assertConfigRow(t, h, "second", "initial", 0)
	raw := configHTTP(t, h, "GET", configURL(h)+"/stacks/"+stack.ID, nil, 200, nil, nil)
	if bytes.Contains(raw, []byte("private-fixture")) || bytes.Contains(raw, []byte("sealed")) {
		t.Fatal("failure leaked payload")
	}
	var clean bool
	if err := db.QueryRow(`SELECT NOT EXISTS (SELECT 1 FROM audit_env_events WHERE action='deploy.config.update')
 AND NOT EXISTS (SELECT 1 FROM exec_targets WHERE run_id=$1 AND receipt_json<>'{}'::jsonb)
 AND NOT EXISTS (SELECT 1 FROM exec_events WHERE run_id=$1 AND strpos(message,'private-fixture')>0)`, stack.ExecutionRunID).Scan(&clean); err != nil || !clean {
		t.Error("failed write published success or leaked a diagnostic")
	}
	writeFixture(t, db, "DROP TRIGGER block_history ON config_item_revisions")
	configHTTP(t, h, "POST", configURL(h)+"/stacks/"+stack.ID+"/actions/retry", nil, 200, &stack, nil)
	if stack.Status != execution.StatusSucceeded {
		t.Errorf("retry status %s", stack.Status)
	}
	assertConfigRow(t, h, "first", "new", 1)
	assertConfigRow(t, h, "second", "private-fixture", 1)
}

func TestUpdateConfigConcurrentRevisionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	db := h.DB
	plan := func(value string) api.StackRecord {
		id := configSave(t, h, configTemplate(600, configRow("first", value), configRow("second", value)))
		return configStack(t, h, id)
	}
	a, b := plan("one"), plan("two")
	for _, st := range []api.StackRecord{a, b} {
		writeFixture(t, h.DB, `UPDATE exec_steps SET started_at=now()-interval '2 hours' WHERE run_id=$1`, st.ExecutionRunID)
	}
	done := make(chan error, 2)
	gate := make(chan struct{})
	svc := h.Server.Execution
	for _, id := range []string{a.ExecutionRunID, b.ExecutionRunID} {
		go func() { <-gate; _, err := svc.AdvanceRun(t.Context(), id); done <- err }()
	}
	close(gate)
	for range 2 {
		if <-done != nil {
			t.Error("concurrent advance error")
		}
	}
	var winner string
	for _, st := range []api.StackRecord{a, b} {
		run, err := svc.GetRun(t.Context(), h.EnvID, st.ExecutionRunID)
		if err != nil {
			t.Fatal("missing run")
		}
		switch run.Status {
		case execution.StatusSucceeded:
			if winner != "" {
				t.Fatal("both stale batches wrote")
			}
			winner = "one"
			if st.ID == b.ID {
				winner = "two"
			}
		case execution.StatusFailed:
			badStep(t, h, "POST", configURL(h)+"/stacks/"+st.ID+"/actions/retry", nil, "steps[0].config.configs")
		default:
			t.Fatalf("unexpected state %s", run.Status)
		}
	}
	if winner == "" {
		t.Fatal("no committed batch")
	}
	assertConfigRow(t, h, "first", winner, 1)
	assertConfigRow(t, h, "second", winner, 1)
	// An edit made after the stack was created invalidates the whole batch.
	pending := plan("stale")
	writeFixture(t, db, `WITH edited AS (UPDATE config_items SET value='edited',revision=revision+1 WHERE id='second' RETURNING *)
 INSERT INTO config_item_revisions(environment_id,item_id,revision,label_name,service_name,key,value,sensitive,description,updated_by,updated_at) SELECT $1, id,revision,'group',service_name,key,value,sensitive,description,updated_by,updated_at FROM edited`, h.EnvID)
	run := releaseConfig(t, h, pending.ExecutionRunID)
	if run.Status != execution.StatusFailed {
		t.Fatal("stale execution overwrote later edit")
	}
	assertConfigRow(t, h, "first", winner, 1)
	assertConfigRow(t, h, "second", "edited", 2)
}

func configUser(t *testing.T, h *sampleproduct.ClusterHarness) (*sampleproduct.ClusterHarness, string) {
	t.Helper()
	var account struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	configHTTP(t, h, "POST", "/api/v1/accounts", stepMap{"username": "config-operator", "name": "配置执行"}, 201, &account, nil)
	url := "/api/v1/system/environments/" + h.EnvID + "/members/" + account.Account.ID
	configHTTP(t, h, "PUT", url, stepMap{"level": "operate"}, 200, nil, nil)
	user := *h
	login := func(pass string) {
		user.AdminCookie, user.CSRFCookie = nil, nil
		res := user.DoRaw("POST", "/api/v1/login", stepMap{"username": "config-operator", "password": pass}, nil)
		defer res.Body.Close()
		for _, cookie := range res.Cookies() {
			switch cookie.Name {
			case httpx.SessionCookieName:
				user.AdminCookie = cookie
			case httpx.CSRFCookieName:
				user.CSRFCookie = cookie
			}
		}
		if res.StatusCode != 200 || user.AdminCookie == nil || user.CSRFCookie == nil {
			t.Fatal("login failed")
		}
	}
	login(account.TemporaryPassword)
	replacement := "Test!7" + account.Account.ID
	configHTTP(t, &user, "POST", "/api/v1/me/password", stepMap{"current": account.TemporaryPassword, "new": replacement}, 200, nil, nil)
	login(replacement)
	return &user, url
}

func TestUpdateConfigOriginalActorPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	user, url := configUser(t, h)
	body := configTemplate(600, configRow("first", "changed"))
	id := configSave(t, user, body)
	for _, state := range []string{"read", "revoked"} {
		st := configStack(t, user, id)
		if state == "read" {
			configHTTP(t, h, "PUT", url, stepMap{"level": "read"}, 200, nil, nil)
			configHTTP(t, user, "POST", configURL(h)+"/templates", body, 403, nil, nil)
			configHTTP(t, user, "POST", configURL(h)+"/stacks", stepMap{"templateId": id}, 403, nil, nil)
		} else {
			configHTTP(t, h, "DELETE", url, nil, 200, nil, nil)
			configHTTP(t, user, "GET", configURL(h)+"/step-types", nil, 404, nil, nil)
		}
		r := releaseConfig(t, h, st.ExecutionRunID)
		if r.Status != execution.StatusFailed || !strings.Contains(r.Steps[0].Targets[0].ErrorMessage, "权限") {
			t.Errorf("original actor check failed after %s", state)
		}
		badStep(t, h, "POST", configURL(h)+"/stacks/"+st.ID+"/actions/retry", nil, "steps[0].config.configs")
		assertConfigRow(t, h, "first", "initial", 0)
		configHTTP(t, h, "PUT", url, stepMap{"level": "operate"}, 200, nil, nil)
	}
	st := configStack(t, user, id)
	r := releaseConfig(t, h, st.ExecutionRunID)
	if r.Status != execution.StatusSucceeded {
		t.Fatal("authorized operator failed")
	}
	assertConfigRow(t, h, "first", "changed", 1)
}

func TestUpdateConfigIsolationAndExecutionRecheckPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	other := *h
	other.EnvID = "main"
	seedConfig(t, &other)
	db := h.DB
	template := configTemplate(600, configRow("first", "write"), configRow("second", "second-change"))
	id := configSave(t, h, template)
	run := configStack(t, h, id)
	configHTTP(t, h, "POST", configURL(&other)+"/stacks", stepMap{"templateId": id}, 404, nil, nil)
	for _, tc := range []struct{ name, sql, undo string }{
		{"sensitive", `UPDATE config_items SET sensitive=true,secret='x',value='' WHERE environment_id=$1 AND id='second'`, `UPDATE config_items SET sensitive=false,secret=NULL,value='initial' WHERE environment_id=$1 AND id='second'`},
		{"renamed", `UPDATE config_items SET key='renamed' WHERE environment_id=$1 AND id='second'`, `UPDATE config_items SET key='second' WHERE environment_id=$1 AND id='second'`},
		{"deleted", `UPDATE config_items SET id='gone' WHERE environment_id=$1 AND id='second'`, `UPDATE config_items SET id='second' WHERE environment_id=$1 AND id='gone'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pending := configStack(t, h, id)
			writeFixture(t, db, tc.sql, h.EnvID)
			defer writeFixture(t, db, tc.undo, h.EnvID)
			r := releaseConfig(t, h, pending.ExecutionRunID)
			if r.Status != execution.StatusFailed || !strings.Contains(r.Steps[0].Targets[0].ErrorMessage, "第 2 行") {
				t.Fatal("execution did not recheck all targets, or did not name the row")
			}
			assertConfigRow(t, h, "first", "initial", 0)
		})
	}
	writeFixture(t, db, `UPDATE config_items SET revision=2 WHERE environment_id=$1 AND id='second'`, h.EnvID)
	if r := releaseConfig(t, h, run.ExecutionRunID); r.Status != execution.StatusFailed {
		t.Fatal("stale binding accepted")
	}
	assertConfigRow(t, &other, "first", "initial", 0)
	local := configStack(t, h, configSave(t, h, configTemplate(0, configRow("first", "0"))))
	if local.Status != execution.StatusSucceeded {
		t.Fatal("local write failed")
	}
	assertConfigRow(t, h, "first", "0", 1)
	assertConfigRow(t, &other, "first", "initial", 0)
	assertConfigRow(t, &other, "second", "initial", 0)
}

func TestUpdateConfigGroupAndComponentPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	db := h.DB
	base := configURL(h)
	body := configTemplate(0, configRow("first", "${enabled}"))
	body["code"] = "batch-component"
	var component api.ComponentRecord
	configHTTP(t, h, "POST", base+"/components", body, 201, &component, nil)
	var expanded api.ComponentExpansion
	configHTTP(t, h, "POST", base+"/components/"+component.ID+"/expand", stepMap{"revision": component.Revision}, 200, &expanded, nil)
	defs := []stepMap{{"key": "enabled", "type": "bool", "required": true}}
	id := configSave(t, h, stepMap{"name": "via-component", "steps": expanded.Steps, "parameters": defs})
	var group api.RunGroupRecord
	configHTTP(t, h, "POST", base+"/run-groups", stepMap{"name": "batch group", "members": []stepMap{{"key": "left", "templateId": id}}}, 201, &group, nil)
	runPath := base + "/stacks"
	inputs := stepMap{"templateKind": "group", "templateId": group.ID, "parameters": stepMap{"enabled": false}}
	privateID := configSave(t, h, stepMap{"name": "protected-parameter", "steps": []stepMap{{"type": "startStep", "name": "control"}}, "parameters": []stepMap{{"key": "enabled", "type": "bool", "sensitive": true}}})
	var protected api.RunGroupRecord
	configHTTP(t, h, "POST", base+"/run-groups", stepMap{"name": "mixed", "members": []stepMap{{"templateId": id}, {"templateId": privateID}}}, 201, &protected, nil)
	badStep(t, h, "POST", runPath, stepMap{"templateKind": "group", "templateId": protected.ID, "parameters": inputs["parameters"]}, "members[0].steps[0].config.configs[0].value")
	writeFixture(t, db, `UPDATE config_items SET sensitive=true,secret='x',value='' WHERE id='first'`)
	before := deploymentState(t, db)
	badStep(t, h, "POST", runPath, inputs, "members[0].steps[0].config.configs[0].itemId")
	badStep(t, h, "POST", base+"/components/"+component.ID+"/expand", stepMap{"revision": component.Revision}, "steps[0].config.configs[0].itemId")
	if deploymentState(t, db) != before {
		t.Fatal("invalid group or expansion committed")
	}
	writeFixture(t, db, `UPDATE config_items SET sensitive=false,secret=NULL,value='initial' WHERE id='first'`)
	var st api.StackRecord
	configHTTP(t, h, "POST", runPath, inputs, 202, &st, nil)
	if st.Status != execution.StatusSucceeded || st.Run == nil || len(st.Run.Steps) != 1 || !strings.HasPrefix(st.Run.Steps[0].StepKey, "left:") {
		t.Fatal("group did not commit the prepared member")
	}
	if st.ConfigChanges == nil || st.ConfigChanges.Count != 1 || st.ConfigChanges.Changed != 1 || len(st.ConfigChanges.ParameterNames) != 0 {
		t.Fatalf("existing configuration must not advertise new parameters: %+v", st.ConfigChanges)
	}
	assertConfigRow(t, h, "first", "false", 1)
}

func TestUpdateConfigNoHostFanoutPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	exec, ok := h.Server.Execution.Registry.Get("updateConfig")
	if !ok || exec.TargetsHosts() {
		t.Fatal("configuration updates must not be host targets")
	}
	targets, err := exec.ExpandTargets(t.Context(), execution.ExpandRequest{StepKey: "write", StepInput: json.RawMessage(`{"hosts":["a","b"]}`)})
	if err != nil || len(targets) != 1 || targets[0].Kind != execution.TargetExternal {
		t.Fatal("batch fanned out")
	}
}

func TestUpdateConfigTokenRevocationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	user, _ := configUser(t, h)
	id := configSave(t, user, configTemplate(600, configRow("first", "new")))
	for _, revoke := range []bool{true, false} {
		var pat struct {
			Token string
			Item  struct{ ID string }
		}
		configHTTP(t, user, "POST", "/api/v1/me/tokens", stepMap{"name": "batch-test", "expiresInDays": 1}, 201, &pat, nil)
		bearer := *user
		bearer.AdminCookie, bearer.CSRFCookie = nil, nil
		var stack api.StackRecord
		configHTTP(t, &bearer, "POST", configURL(h)+"/stacks", stepMap{"templateId": id}, 202, &stack, map[string]string{"Authorization": "Bearer " + pat.Token})
		if revoke {
			configHTTP(t, user, "DELETE", "/api/v1/me/tokens/"+pat.Item.ID, nil, 200, nil, nil)
		}
		r := releaseConfig(t, h, stack.ExecutionRunID)
		if revoke {
			if r.Status != execution.StatusFailed {
				t.Fatal("revoked token wrote configuration")
			}
			badStep(t, h, "POST", configURL(h)+"/stacks/"+stack.ID+"/actions/retry", nil, "steps[0].config.configs")
			assertConfigRow(t, h, "first", "initial", 0)
		} else {
			if r.Status != execution.StatusSucceeded {
				t.Fatal("active token rejected")
			}
			assertConfigRow(t, h, "first", "new", 1)
		}
	}
}

// 同一个模板可以反复执行，每次都在当时的修订上改，旧的修订保持原样。
func TestUpdateConfigRunsAgainPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	id := configSave(t, h, configTemplate(0, configRow("first", `{"count":0}`), configRow("second", "x")))
	for range 2 {
		if run := configStack(t, h, id); run.Status != execution.StatusSucceeded {
			t.Fatalf("run status %s", run.Status)
		}
	}
	db := h.DB
	assertConfigRow(t, h, "first", `{"count":0}`, 2)
	assertConfigRow(t, h, "second", "x", 2)
	var kept string
	if err := db.QueryRow(`SELECT value FROM config_item_revisions WHERE revision=2 AND item_id='first'`).Scan(&kept); err != nil || kept != `{"count":0}` {
		t.Fatalf("prior revision was modified: %v", err)
	}
}

func TestUpdateConfigReceiptRollbackPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	id := configSave(t, h, configTemplate(600, configRow("first", "new")))
	st := configStack(t, h, id)
	writeFixture(t, h.DB, `UPDATE exec_steps SET started_at=now()-interval '2 hours' WHERE run_id=$1`, st.ExecutionRunID)
	writeFixture(t, h.DB, `CREATE FUNCTION block_config_receipt() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.receipt_json ? 'batchId' THEN RAISE EXCEPTION 'fixture receipt failure'; END IF; RETURN NEW; END $$;
 CREATE TRIGGER block_config_receipt BEFORE UPDATE ON exec_targets FOR EACH ROW EXECUTE FUNCTION block_config_receipt()`)
	if _, err := h.Server.Execution.AdvanceRun(t.Context(), st.ExecutionRunID); err == nil {
		t.Fatal("receipt fault ignored")
	}
	assertConfigRow(t, h, "first", "initial", 0)
	var empty bool
	if h.DB.QueryRow(`SELECT NOT EXISTS (SELECT 1 FROM audit_env_events WHERE action='deploy.config.update') AND NOT EXISTS(SELECT 1 FROM exec_attempts WHERE run_id=$1)`, st.ExecutionRunID).Scan(&empty) != nil || !empty {
		t.Fatal("receipt fault left partial work")
	}
	writeFixture(t, h.DB, "DROP TRIGGER block_config_receipt ON exec_targets")
	r := releaseConfig(t, h, st.ExecutionRunID)
	if r.Status != execution.StatusSucceeded {
		t.Fatal("recovery failed")
	}
	assertConfigRow(t, h, "first", "new", 1)
}

func TestUpdateConfigStorageAndReferencesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h)
	if raw := configHTTP(t, h, "GET", base+"/step-types", nil, 200, nil, nil); !bytes.Contains(raw, []byte("updateConfig")) {
		t.Fatal("updateConfig missing on an empty site")
	}
	seedConfig(t, h)
	body := configTemplate(0, configRow("first", "${optional}"))
	body["parameters"] = []stepMap{{"key": "optional", "type": "string"}}
	id := configSave(t, h, body)
	badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": id}, "steps[0].config.configs[0].value")
	badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": id, "parameters": stepMap{"optional": "   "}}, "steps[0].config.configs[0].value")
	body = configTemplate(0, configRow("first", "0"), configRow("second", "other"))
	configHTTP(t, h, "PUT", base+"/templates/"+id, body, 200, nil, nil)
	var export struct{ Template api.TemplateRecord }
	configHTTP(t, h, "GET", base+"/templates/"+id+"/export", nil, 200, &export, nil)
	if len(export.Template.Steps) != 1 {
		t.Fatal("missing step")
	}
	rows, ok := export.Template.Steps[0].Config["configs"].([]any)
	if !ok || len(rows) != 2 || rows[1].(map[string]any)["value"] != "other" {
		t.Fatal("export lost rows")
	}
	var copy api.TemplateRecord
	configHTTP(t, h, "POST", base+"/templates/import", stepMap{"formatVersion": 1, "template": export.Template}, 201, &copy, nil)
	st := configStack(t, h, copy.ID)
	if st.Status != execution.StatusSucceeded {
		t.Fatal("imported template failed")
	}
	var count int
	if h.DB.QueryRow(`SELECT receipt_json->>'count' FROM exec_targets WHERE run_id=$1`, st.ExecutionRunID).Scan(&count) != nil || count != 2 {
		t.Fatal("receipt count mismatch")
	}
	assertConfigRow(t, h, "first", "0", 1)
	assertConfigRow(t, h, "second", "other", 1)
}

func TestUpdateConfigCancelPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	db, base := h.DB, configURL(h)
	id := configSave(t, h, configTemplate(600, configRow("first", "new")))
	st := configStack(t, h, id)
	configHTTP(t, h, "POST", base+"/stacks/"+st.ID+"/actions/cancel", nil, 200, nil, nil)
	if r := releaseConfig(t, h, st.ExecutionRunID); r.Status != execution.StatusCancelled {
		t.Fatal("cancelled batch advanced")
	}
	assertConfigRow(t, h, "first", "initial", 0)
	st = configStack(t, h, id)
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal("missing lock transaction")
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`SELECT 1 FROM config_items WHERE id='first' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	if r := releaseConfig(t, h, st.ExecutionRunID); r.Status != execution.StatusFailed {
		t.Fatal("batch bypassed existing configuration writer")
	}
	if tx.Rollback() != nil {
		t.Fatal("cannot release the configuration lock")
	}
	assertConfigRow(t, h, "first", "initial", 0)
}

// Run a preparation template on an empty site, then adopt its ordinary values in a
// real product plan. No deployment result or preexisting configuration is seeded.
func TestTemplateOutputsToSitePlanPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.DB
	base := configURL(h)
	endpoint := "jdbc:postgresql://db.example.test:5432/app"
	b := configTemplate(0, stepMap{"parameter": "DB_JDBC_URL"}, stepMap{"parameter": "SERVICE_PORT_BASE"}, stepMap{"parameter": "MQ_ENABLED"})
	b["parameters"] = []stepMap{
		{"key": "DB_JDBC_URL", "type": "string", "required": true},
		{"key": "SERVICE_PORT_BASE", "type": "string", "defaultValue": "19090"},
		{"key": "MQ_ENABLED", "type": "bool", "defaultValue": "false"},
	}
	id := configSave(t, h, b)
	writeFixture(t, db, `INSERT INTO config_items(environment_id,id,service_name,key,value) VALUES ($1,'other','legacy','DB_JDBC_URL','other')`, h.EnvID)
	run := stepMap{"templateId": id, "parameters": stepMap{"DB_JDBC_URL": endpoint}}
	for _, changed := range []int{3, 0} {
		var stack api.StackRecord
		configHTTP(t, h, "POST", base+"/stacks", run, 202, &stack, nil)
		if stack.Status != execution.StatusSucceeded {
			t.Fatalf("preparation failed: %s", stack.Status)
		}
		var detail api.StackRecord
		configHTTP(t, h, "GET", base+"/stacks/"+stack.ID, nil, 200, &detail, nil)
		for _, receipt := range []*execution.ConfigChanges{stack.ConfigChanges, detail.ConfigChanges} {
			if receipt == nil || receipt.Count != 3 || receipt.Changed != changed || !slices.Equal(receipt.ParameterNames, []string{"DB_JDBC_URL", "MQ_ENABLED", "SERVICE_PORT_BASE"}) {
				t.Fatalf("unexpected committed changes: %+v", receipt)
			}
		}
		if stack.Run == nil || len(stack.Run.Steps) != 1 || len(stack.Run.Steps[0].Targets) != 1 || bytes.Contains(stack.Run.Steps[0].Targets[0].Receipt, []byte(endpoint)) {
			t.Fatal("missing receipt or parameter value in receipt")
		}
	}
	var ok bool
	if err := db.QueryRow(`SELECT (SELECT count(*)=3 AND bool_and(revision=1 AND sensitive=false)
 FROM config_items WHERE service_name='' AND key IN ('DB_JDBC_URL','SERVICE_PORT_BASE','MQ_ENABLED'))
 AND (SELECT count(*)=3 FROM config_item_revisions WHERE key IN ('DB_JDBC_URL','SERVICE_PORT_BASE','MQ_ENABLED'))
 AND (SELECT value='false' FROM config_items WHERE key='MQ_ENABLED')
 AND (SELECT value='other' FROM config_items WHERE id='other')`).Scan(&ok); err != nil || !ok {
		t.Fatalf("unexpected writes: %v", err)
	}
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.1.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	h.API("POST", "/api/v1/system/product-versions/import", stepMap{"sourcePath": "1.1.0/" + sampleproduct.ProductCode + "/manifest-v2.json"}, 201, &pv)
	path := "/api/v1/environments/" + h.EnvID + "/site/plan"
	var view site.SitePlanView
	h.API("GET", path+"?product="+pv.Product+"&versionId="+pv.ID, nil, 200, &view)
	var inputs []site.ParamValueInput
	for _, p := range view.Suggestions {
		if p.Scope == "environment" && ((p.Key == "DB_JDBC_URL" && p.Value == endpoint) || (p.Key == "SERVICE_PORT_BASE" && p.Value == "19090")) {
			inputs = append(inputs, site.ParamValueInput{Scope: p.Scope, Key: p.Key, ConfigSource: &p.ConfigSource})
		}
	}
	if len(inputs) != 2 {
		t.Fatal("expected only declared, usable database and port values")
	}
	var saved site.SitePlanView
	h.API("PUT", path, site.SavePlanRequest{Product: pv.Product, VersionID: pv.ID, Parameters: inputs}, 200, &saved)
	got := map[string]string{}
	for _, p := range saved.Parameters {
		got[p.Key] = p.Value
	}
	if got["DB_JDBC_URL"] != endpoint || got["SERVICE_PORT_BASE"] != "19090" || got["MQ_ENABLED"] != "" {
		t.Fatal("product planning values")
	}
	run["parameters"] = stepMap{"DB_JDBC_URL": "jdbc:postgresql://another.example.test:5432/app"}
	badStep(t, h, "POST", base+"/stacks", run, "steps[0].config.configs[0].parameter")
}

func TestTemplateOutputsGuardAndRollbackPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base, db := configURL(h), h.DB
	publish := stepMap{"parameter": "MQ_HOST"}
	prepare := func(delay int, rows ...stepMap) stepMap {
		template := configTemplate(delay, rows...)
		template["parameters"] = []stepMap{{"key": "MQ_HOST", "type": "string", "defaultValue": "queue.example.test"}, {"key": "PRIVATE", "type": "string", "sensitive": true}, {"key": "NODES", "type": "host"}}
		return template
	}
	for _, row := range []stepMap{{"parameter": "PRIVATE"}, {"parameter": "NODES"}, {"parameter": "unknown"}, {"parameter": "MQ_HOST", "value": "override"}, {"parameter": "MQ_HOST", "itemId": "named"}, {"parameter": "MQ_HOST", "key": "alternate"}} {
		badStep(t, h, "POST", base+"/templates", prepare(0, row), "steps[0].config.configs[0].parameter")
	}
	badStep(t, h, "POST", base+"/templates", prepare(0, publish, publish), "steps[0].config.configs[1].parameter")
	writeFixture(t, db, `INSERT INTO config_items(environment_id,id,key,sensitive,secret) VALUES ($1,'protected','MQ_HOST',true,'test')`, h.EnvID)
	badStep(t, h, "POST", base+"/templates", prepare(0, publish), "steps[0].config.configs[0].parameter")
	writeFixture(t, db, `DELETE FROM config_items WHERE environment_id=$1 AND id='protected'`, h.EnvID)
	writeFixture(t, db, `INSERT INTO config_items(environment_id,id,key,value) VALUES ($1,'existing','existing','old')`, h.EnvID)
	writeFixture(t, db, `CREATE FUNCTION reject_first() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.key='MQ_HOST' THEN RAISE EXCEPTION 'failed'; END IF; RETURN NEW; END $$;
 CREATE TRIGGER fail_insert BEFORE INSERT ON config_item_revisions FOR EACH ROW EXECUTE FUNCTION reject_first()`)
	id := configSave(t, h, prepare(0, configRow("existing", "new"), publish))
	stack := configStack(t, h, id)
	if stack.Status != execution.StatusFailed || stack.ConfigChanges != nil {
		t.Fatalf("expected failed step without published parameters, got %s", stack.Status)
	}
	assertConfigRow(t, h, "existing", "old", 0)
	var count int
	if err := db.QueryRow("SELECT count(*) FROM config_items WHERE key='MQ_HOST'").Scan(&count); err != nil || count != 0 {
		t.Fatal("partial publish", err)
	}
	writeFixture(t, db, "DROP TRIGGER fail_insert ON config_item_revisions")
	configHTTP(t, h, "POST", base+"/stacks/"+stack.ID+"/actions/retry", nil, 200, &stack, nil)
	if stack.Status != execution.StatusSucceeded {
		t.Fatalf("retry failed: %s", stack.Status)
	}
	if stack.ConfigChanges == nil || stack.ConfigChanges.Changed != 2 || !slices.Equal(stack.ConfigChanges.ParameterNames, []string{"MQ_HOST"}) {
		t.Fatalf("retry did not distinguish updates from new parameters: %+v", stack.ConfigChanges)
	}
	assertConfigRow(t, h, "existing", "new", 1)
	var inserted string
	if err := db.QueryRow("SELECT id FROM config_items WHERE key='MQ_HOST'").Scan(&inserted); err != nil {
		t.Fatal(err)
	}
	var recorded bool
	if err := db.QueryRow(`SELECT count(*)=1 AND bool_and(revision=1 AND value='queue.example.test')
 FROM config_item_revisions WHERE item_id=$1`, inserted).Scan(&recorded); err != nil || !recorded {
		t.Fatal("missing initial revision", err)
	}
	badStep(t, h, "POST", base+"/templates", prepare(0, publish, stepMap{"itemId": inserted, "key": "MQ_HOST", "value": "changed"}), "steps[0].config.configs[1].itemId")
}

func TestTemplateOutputsAcrossStepsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h)
	seedConfig(t, h)
	out := stepMap{"parameter": "BROKER_HOST"}
	inputs := []stepMap{{"key": "BROKER_HOST", "type": "string", "defaultValue": "mq.example.test"}}
	draft := configTemplate(0, out)
	draft["parameters"] = inputs
	draft["steps"] = append(draft["steps"].([]stepMap), stepMap{"key": "again", "type": "updateConfig", "name": "publish twice", "config": stepMap{"configs": []stepMap{out}}})
	badStep(t, h, "POST", base+"/templates", draft, "steps[1].config.configs[0].parameter")
	body := configTemplate(600, configRow("first", "new"), out)
	body["parameters"] = inputs
	id := configSave(t, h, body)
	pending := configStack(t, h, id)
	writeFixture(t, h.DB, `INSERT INTO config_items(environment_id,id,key,value) VALUES($1,'concurrent','BROKER_HOST','operator.example.test')`, h.EnvID)
	if result := releaseConfig(t, h, pending.ExecutionRunID); result.Status != execution.StatusFailed {
		t.Fatal("a new setting installed between admission and execution must win")
	}
	badStep(t, h, "POST", base+"/stacks/"+pending.ID+"/actions/retry", nil, "steps[0].config.configs")
	assertConfigRow(t, h, "concurrent", "operator.example.test", 0)
	assertConfigRow(t, h, "first", "initial", 0)
}
