package api_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"hiops/internal/configcenter"
	api "hiops/internal/deploy/api"
	"hiops/internal/deploy/contract"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

func configURL(h *sampleproduct.ClusterHarness) string {
	return "/api/v1/environments/" + h.EnvID + "/deploy"
}

func seedConfig(t *testing.T, h *sampleproduct.ClusterHarness) {
	t.Helper()
	db := h.EnvDB()
	writeFixture(t, db, `INSERT INTO config_labels(id,payload) VALUES('label',jsonb_build_object('appId',$1::text,'name','group'))`, h.EnvServer().LegacyAppID())
	writeFixture(t, db, `INSERT INTO config_items(id,payload)
 SELECT id,jsonb_build_object('confId','label','key',id,'name',id,'type','string','value','initial') FROM unnest(array['first','second']) id`)
}

func configRow(id string, value any) stepMap {
	return stepMap{"pid": id, "key": id, "name": id, "type": "string", "confId": "label", "value": value}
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
func assertConfigRow(t *testing.T, db *sql.DB, id, value string, revisions int) {
	t.Helper()
	var same, hist bool
	err := db.QueryRow(`SELECT payload->>'value'=$2,
 (SELECT count(*)=$3 AND coalesce(max(revision),0)=$3
 AND coalesce(bool_and(body->'sensitive'='false'::jsonb AND NOT body ? 'secretEncB64'),true)
 FROM config_item_histories WHERE conf_id=$1)
 FROM config_items WHERE id=$1`, id, value, revisions).Scan(&same, &hist)
	if err != nil || !same || !hist {
		t.Fatalf("item %s value match=%t history match=%t", id, same, hist)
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
	tplID := configSave(t, h, configTemplate(0, configRow("first", value), configRow("second", false)))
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
	db := h.EnvDB()
	assertConfigRow(t, db, "first", value, 1)
	assertConfigRow(t, db, "second", "false", 1)
	var ok bool
	if err := db.QueryRow(`SELECT
 (SELECT count(*)=2 FROM config_items i JOIN config_item_histories h ON h.conf_id=i.id
 WHERE h.project_id=$1 AND h.environment=$1 AND h.tag='label' AND h.actor=$2 AND h.body->'value'=i.payload->'value')
 AND (SELECT count(*)=1 FROM audit_env_events WHERE project_id=$1 AND action='deploy.config.update' AND resource_id=$3 AND actor_id=$2 AND strpos(detail::text,$4)=0)
 AND (SELECT receipt_json->>'count'='2' AND strpos(receipt_json::text,$4)=0 FROM exec_targets WHERE id=$3)
 AND (SELECT input_json ? 'sealed' AND strpos(input_json::text,$4)=0 FROM exec_steps WHERE id=$5)`, h.EnvID, saved.CreatedBy, target.ID, value, step.ID).Scan(&ok); err != nil || !ok {
		t.Fatal("history, audit, receipt or sealed input mismatch")
	}
	// An already committed target must not write twice even after an attempt reset.
	writeFixture(t, h.DB, `UPDATE exec_targets SET status='pending',max_attempts=2 WHERE id=$1`, target.ID)
	writeFixture(t, h.DB, `UPDATE exec_steps SET status='pending' WHERE id=$1`, step.ID)
	writeFixture(t, h.DB, `UPDATE exec_runs SET status='running' WHERE id=$1`, saved.ExecutionRunID)
	if _, err := h.Server.ExecutionService().AdvanceRun(t.Context(), saved.ExecutionRunID); err != nil {
		t.Fatal("recovery failed")
	}
	if err := h.DB.QueryRow(`SELECT count(*)=2 AND count(DISTINCT idempotency_key)=1 AND bool_and(status='succeeded') FROM exec_attempts WHERE target_id=$1`, target.ID).Scan(&ok); err != nil || !ok {
		t.Fatal("stable attempt identity missing")
	}
	assertConfigRow(t, db, "first", value, 1)
	assertConfigRow(t, db, "second", "false", 1)
	t.Log("one external batch, two ordinary rows, HTTP replay and committed receipt replay, one revision per row")
}

func TestUpdateConfigGuardsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	db := h.EnvDB()
	base := configURL(h)
	safe := configTemplate(0, configRow("first", "changed"))
	id := configSave(t, h, safe)
	snapshot := deploymentState(t, db)
	for _, tc := range []struct {
		name    string
		changes stepMap
		field   string
	}{
		{"unknown", stepMap{"pid": "missing"}, "pid"},
		{"label", stepMap{"confId": "outside"}, "confId"},
		{"name", stepMap{"name": "wrong"}, "name"},
		{"type", stepMap{"type": "pwd"}, "type"},
		{"key", stepMap{"key": "other"}, "key"},
		{"revision", stepMap{"revision": 1}, "revision"},
		{"blank", stepMap{"value": "   "}, "value"},
		{"empty", stepMap{"value": nil}, "value"},
		{"reference", stepMap{"value": "${absent}"}, "value"},
		{"nested", stepMap{"value": stepMap{"password": "private-fixture"}}, "value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := configRow("first", "private-fixture")
			for k, v := range tc.changes {
				row[k] = v
			}
			badStep(t, h, "POST", base+"/templates", configTemplate(0, row), "steps[0].config.configs[0]."+tc.field)
		})
	}
	badStep(t, h, "PUT", base+"/templates/"+id, configTemplate(0, configRow("first", 0), configRow("missing", false)), "steps[0].config.configs[1].pid")
	badStep(t, h, "POST", base+"/templates/import", stepMap{"template": stepMap{"name": "bad", "steps": []stepMap{{"stepType": "updateConfig", "configs": []stepMap{configRow("missing", "private-fixture")}}}}}, "steps[0].configs[0].pid")
	policyBody := configTemplate(0, configRow("first", false))
	policyBody["steps"].([]stepMap)[0]["policy"] = stepMap{"onFailure": "continue", "retryCount": 1, "failureTolerancePercent": 100}
	badStep(t, h, "POST", base+"/templates", policyBody, "steps[0].policy.onFailure", "steps[0].policy.retryCount", "steps[0].policy.failureTolerancePercent")
	bad := configTemplate(0, configRow("first", "${hidden}"))
	bad["parameters"] = []stepMap{{"key": "hidden", "type": "string", "sensitive": true}}
	badStep(t, h, "POST", base+"/templates", bad, "steps[0].config.configs[0].value")
	for _, tc := range []struct{ name, addition string }{
		{"pwd", `{"type":"PwD"}`}, {"unknown-type", `{"type":"unknown"}`}, {"missing-name", `{"name":null}`}, {"missing-type", `{"type":null}`},
		{"sensitive", `{"sensitive":true}`}, {"invalid-sensitive", `{"sensitive":"false"}`}, {"enc-key", `{"secretEncB64":null}`},
		{"secret-key", `{"secretValue":null}`}, {"app", `{"appId":"other"}`}, {"env", `{"environmentId":"other"}`},
		{"foreign-id", `{"paramsId":"other"}`}, {"wrong-label", `{"labelId":"unknown"}`}, {"no-label", `{"confId":"missing"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFixture(t, db, `UPDATE config_items SET payload=payload||$1::jsonb WHERE id='first'`, tc.addition)
			defer writeFixture(t, db, `UPDATE config_items SET payload='{"key":"first","name":"first","value":"initial","type":"string","confId":"label"}' WHERE id='first'`)
			badStep(t, h, "POST", base+"/templates", safe, "steps[0].config.configs[0].pid")
			badStep(t, h, "POST", base+"/templates/"+id+"/save-as", stepMap{"name": "copy"}, "steps[0].config.configs[0].pid")
			badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": id}, "steps[0].config.configs[0].pid")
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
	assertConfigRow(t, db, "first", "initial", 0)
}

func releaseConfig(t *testing.T, h *sampleproduct.ClusterHarness, id string) execution.Run {
	t.Helper()
	writeFixture(t, h.DB, `UPDATE exec_steps SET started_at=now()-interval '2 hours' WHERE run_id=$1`, id)
	if _, err := h.Server.ExecutionService().AdvanceRun(t.Context(), id); err != nil {
		t.Fatal("failed advancing batch")
	}
	r, err := h.Server.ExecutionService().GetRun(t.Context(), h.EnvID, id)
	if err != nil {
		t.Fatal("cannot read run")
	}
	return r
}
func TestUpdateConfigRollbackPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	db := h.EnvDB()
	id := configSave(t, h, configTemplate(0, configRow("first", "new"), configRow("second", "private-fixture")))
	writeFixture(t, db, `CREATE FUNCTION block_history() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.conf_id='second' THEN RAISE EXCEPTION 'private-fixture'; END IF; RETURN NEW; END $$;
 CREATE TRIGGER block_history BEFORE INSERT ON config_item_histories FOR EACH ROW EXECUTE FUNCTION block_history()`)
	stack := configStack(t, h, id)
	if stack.Status != execution.StatusFailed {
		t.Fatalf("history fault status %s", stack.Status)
	}
	assertConfigRow(t, db, "first", "initial", 0)
	assertConfigRow(t, db, "second", "initial", 0)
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
	writeFixture(t, db, "DROP TRIGGER block_history ON config_item_histories")
	configHTTP(t, h, "POST", configURL(h)+"/stacks/"+stack.ID+"/actions/retry", nil, 200, &stack, nil)
	if stack.Status != execution.StatusSucceeded {
		t.Errorf("retry status %s", stack.Status)
	}
	assertConfigRow(t, db, "first", "new", 1)
	assertConfigRow(t, db, "second", "private-fixture", 1)
	t.Log("second history insertion fault rolled back both values, revisions and receipt; manual retry committed once")
}

func TestUpdateConfigConcurrentRevisionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	db := h.EnvDB()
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
	svc := h.Server.ExecutionService()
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
	assertConfigRow(t, db, "first", winner, 1)
	assertConfigRow(t, db, "second", winner, 1)
	// A path with no history change must also invalidate the frozen version.
	pending := plan("stale")
	writeFixture(t, db, `UPDATE config_items SET payload=payload||'{"value":"edited"}' WHERE id='second'`)
	run := releaseConfig(t, h, pending.ExecutionRunID)
	if run.Status != execution.StatusFailed {
		t.Fatal("stale execution overwrote later edit")
	}
	assertConfigRow(t, db, "first", winner, 1)
	assertConfigRow(t, db, "second", "edited", 1)
	t.Log("parallel preflight snapshots, one complete winner; subsequent unversioned edit preserved")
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
	db := h.EnvDB()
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
		assertConfigRow(t, db, "first", "initial", 0)
		configHTTP(t, h, "PUT", url, stepMap{"level": "operate"}, 200, nil, nil)
	}
	st := configStack(t, user, id)
	r := releaseConfig(t, h, st.ExecutionRunID)
	if r.Status != execution.StatusSucceeded {
		t.Fatal("authorized operator failed")
	}
	assertConfigRow(t, db, "first", "changed", 1)
	t.Log("read-only 403, revoked 404, both delayed executions rejected, admin cannot retry as the original actor, fresh operator run succeeded")
}

func TestUpdateConfigIsolationAndExecutionRecheckPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	other := *h
	other.EnvID = "main"
	seedConfig(t, &other)
	db := h.EnvDB()
	template := configTemplate(600, configRow("first", "write"), configRow("second", "second-change"))
	id := configSave(t, h, template)
	run := configStack(t, h, id)
	configHTTP(t, h, "POST", configURL(&other)+"/stacks", stepMap{"templateId": id}, 404, nil, nil)
	for _, tc := range []struct{ name, sql, undo string }{
		{"flag", `UPDATE config_items SET payload=payload||'{"sensitive":true}' WHERE id='second'`, `UPDATE config_items SET payload=payload-'sensitive' WHERE id='second'`},
		{"legacy-password", `UPDATE config_items SET payload=payload||'{"type":"pwd"}' WHERE id='second'`, `UPDATE config_items SET payload=payload||'{"type":"string"}' WHERE id='second'`},
		{"foreign-label", `UPDATE config_labels SET payload=payload||'{"appId":"another-app"}'`, `UPDATE config_labels SET payload=payload||jsonb_build_object('appId',$1::text)`},
		{"unknown", `UPDATE config_items SET payload=payload-'name' WHERE id='second'`, `UPDATE config_items SET payload=payload||'{"name":"second"}' WHERE id='second'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pending := configStack(t, h, id)
			writeFixture(t, db, tc.sql)
			defer func() {
				if tc.name == "foreign-label" {
					writeFixture(t, db, tc.undo, h.EnvServer().LegacyAppID())
				} else {
					writeFixture(t, db, tc.undo)
				}
			}()
			r := releaseConfig(t, h, pending.ExecutionRunID)
			if r.Status != execution.StatusFailed {
				t.Fatal("execution did not recheck all targets")
			}
			if tc.name != "foreign-label" && !strings.Contains(r.Steps[0].Targets[0].ErrorMessage, "第 2 行") {
				t.Fatal("missing safe row location")
			}
			assertConfigRow(t, db, "first", "initial", 0)
			var clean bool
			if db.QueryRow(`SELECT NOT EXISTS(SELECT 1 FROM config_item_histories WHERE conf_id='second')`).Scan(&clean) != nil || !clean {
				t.Fatal("ineligible target has history")
			}
		})
	}
	// Restore the original metadata but the original snapshot must remain stale.
	if r := releaseConfig(t, h, run.ExecutionRunID); r.Status != execution.StatusFailed {
		t.Fatal("stale binding accepted")
	}
	assertConfigRow(t, other.EnvDB(), "first", "initial", 0)
	local := configStack(t, h, configSave(t, h, configTemplate(0, configRow("first", 0))))
	if local.Status != execution.StatusSucceeded {
		t.Fatal("local write failed")
	}
	assertConfigRow(t, db, "first", "0", 1)
	assertConfigRow(t, other.EnvDB(), "first", "initial", 0)
}

func TestUpdateConfigGroupAndComponentPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	db := h.EnvDB()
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
	runPath := base + "/run-groups/" + group.ID + "/execute"
	inputs := stepMap{"parameters": stepMap{"enabled": false}}
	privateID := configSave(t, h, stepMap{"name": "protected-parameter", "steps": []stepMap{{"type": "startStep", "name": "control"}}, "parameters": []stepMap{{"key": "enabled", "type": "bool", "sensitive": true}}})
	var protected api.RunGroupRecord
	configHTTP(t, h, "POST", base+"/run-groups", stepMap{"name": "mixed", "members": []stepMap{{"templateId": id}, {"templateId": privateID}}}, 201, &protected, nil)
	badStep(t, h, "POST", base+"/run-groups/"+protected.ID+"/execute", inputs, "members[0].steps[0].config.configs[0].value")
	writeFixture(t, db, `UPDATE config_items SET payload=payload||'{"sensitive":true}' WHERE id='first'`)
	before := deploymentState(t, db)
	badStep(t, h, "POST", runPath, inputs, "members[0].steps[0].config.configs[0].pid")
	badStep(t, h, "POST", base+"/components/"+component.ID+"/expand", stepMap{"revision": component.Revision}, "steps[0].config.configs[0].pid")
	if deploymentState(t, db) != before {
		t.Fatal("invalid group or expansion committed")
	}
	writeFixture(t, db, `UPDATE config_items SET payload=payload-'sensitive' WHERE id='first'`)
	var st api.StackRecord
	configHTTP(t, h, "POST", runPath, inputs, 202, &st, nil)
	if st.Status != execution.StatusSucceeded || st.Run == nil || len(st.Run.Steps) != 1 || !strings.HasPrefix(st.Run.Steps[0].StepKey, "left:") {
		t.Fatal("group did not commit the prepared member")
	}
	assertConfigRow(t, db, "first", "false", 1)
}

func TestUpdateConfigNoHostFanoutPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	exec, ok := h.Server.ExecutionService().Registry.Get("updateConfig")
	if !ok || exec.TargetsHosts() {
		t.Fatal("configuration updates must not be host targets")
	}
	targets, err := exec.ExpandTargets(t.Context(), execution.ExpandRequest{StepKey: "write", RunInputs: json.RawMessage(`{"hosts":["a","b"]}`), StepInput: json.RawMessage(`{"hosts":["a","b"]}`)})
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
			assertConfigRow(t, h.EnvDB(), "first", "initial", 0)
		} else {
			if r.Status != execution.StatusSucceeded {
				t.Fatal("active token rejected")
			}
			assertConfigRow(t, h.EnvDB(), "first", "new", 1)
		}
	}
}

func TestUpdateConfigTypesAndHistoryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	db := h.EnvDB()
	base := configURL(h)
	writeFixture(t, db, `UPDATE config_items SET payload=payload||jsonb_build_object('type',CASE id WHEN 'first' THEN 'json' ELSE 'hosts' END) WHERE id IN ('first','second')`)
	one, two := configRow("first", "[]"), configRow("second", "[]")
	one["type"], two["type"] = "json", "hosts"
	badStep(t, h, "POST", base+"/templates", configTemplate(0, one, two), "steps[0].config.configs[0].value", "steps[0].config.configs[1].value")
	const obj = `{"count":0,"enabled":false}`
	const hosts = `[{"hostName":"sample","ip":"127.0.0.1"}]`
	one["value"], two["value"] = obj, hosts
	one["revision"], two["revision"] = 0, 0
	id := configSave(t, h, configTemplate(0, one, two))
	run := configStack(t, h, id)
	if run.Status != execution.StatusSucceeded {
		t.Fatal("ordinary typed rows rejected")
	}
	assertConfigRow(t, db, "first", obj, 1)
	assertConfigRow(t, db, "second", hosts, 1)
	badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": id}, "steps[0].config.configs[0].revision", "steps[0].config.configs[1].revision")
	one["revision"], two["revision"] = 1, 1
	one["value"] = `{"count":1}`
	run = configStack(t, h, configSave(t, h, configTemplate(0, one, two)))
	if run.Status != execution.StatusSucceeded {
		t.Fatal("current revision rejected")
	}
	assertConfigRow(t, db, "first", `{"count":1}`, 2)
	var intact bool
	if db.QueryRow(`SELECT body->>'value'=$1 FROM config_item_histories WHERE revision=1 AND conf_id='first'`, obj).Scan(&intact) != nil || !intact {
		t.Fatal("prior revision was modified")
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
	if _, err := h.Server.ExecutionService().AdvanceRun(t.Context(), st.ExecutionRunID); err == nil {
		t.Fatal("receipt fault ignored")
	}
	assertConfigRow(t, h.EnvDB(), "first", "initial", 0)
	var empty bool
	if h.DB.QueryRow(`SELECT NOT EXISTS (SELECT 1 FROM audit_env_events WHERE action='deploy.config.update') AND NOT EXISTS(SELECT 1 FROM exec_attempts WHERE run_id=$1)`, st.ExecutionRunID).Scan(&empty) != nil || !empty {
		t.Fatal("receipt fault left partial work")
	}
	writeFixture(t, h.DB, "DROP TRIGGER block_config_receipt ON exec_targets")
	r := releaseConfig(t, h, st.ExecutionRunID)
	if r.Status != execution.StatusSucceeded {
		t.Fatal("recovery failed")
	}
	assertConfigRow(t, h.EnvDB(), "first", "new", 1)
	t.Log("receipt failed after business write, history, audit and attempt rolled back, next advance applied once")
}

func TestUpdateConfigStorageAndReferencesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base, db := configURL(h), h.EnvDB()
	if raw := configHTTP(t, h, "GET", base+"/step-types", nil, 200, nil, nil); bytes.Contains(raw, []byte("updateConfig")) {
		t.Fatal("updateConfig listed with no ordinary items")
	}
	seedConfig(t, h)
	body := configTemplate(0, configRow("first", "${optional}"))
	body["parameters"] = []stepMap{{"key": "optional", "type": "string"}}
	id := configSave(t, h, body)
	badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": id}, "steps[0].config.configs[0].value")
	badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": id, "parameters": stepMap{"optional": "   "}}, "steps[0].config.configs[0].value")
	body = configTemplate(0, configRow("first", 0), configRow("second", "other"), configRow("first", false))
	configHTTP(t, h, "PUT", base+"/templates/"+id, body, 200, nil, nil)
	var stored []byte
	if db.QueryRow(`SELECT payload->'steps'->0 FROM deploy_templates WHERE id=$1`, id).Scan(&stored) != nil {
		t.Fatal("missing stored step")
	}
	doc, err := contract.DecodeDocument(stored)
	if err != nil || len(doc.Objects("configUpdateRows")) != 3 {
		t.Fatal("ordered rows not persisted")
	}
	if _, err := contract.ReadModelUpdateConfigItems(doc); err == nil {
		t.Fatal("legacy model could consume a unified batch")
	}
	var export struct{ Template api.TemplateRecord }
	raw := configHTTP(t, h, "GET", base+"/templates/"+id+"/export", nil, 200, &export, nil)
	if len(export.Template.Steps) != 1 || bytes.Contains(raw, []byte("configUpdateRows")) {
		t.Fatal("private storage format surfaced")
	}
	rows, ok := export.Template.Steps[0].Config["configs"].([]any)
	if !ok || len(rows) != 3 || rows[2].(map[string]any)["value"] != false {
		t.Fatal("export lost rows or explicit false")
	}
	var copy api.TemplateRecord
	configHTTP(t, h, "POST", base+"/templates/import", stepMap{"template": export.Template}, 201, &copy, nil)
	st := configStack(t, h, copy.ID)
	if st.Status != execution.StatusSucceeded {
		t.Fatal("repeated target failed")
	}
	var count int
	if h.DB.QueryRow(`SELECT receipt_json->>'count' FROM exec_targets WHERE run_id=$1`, st.ExecutionRunID).Scan(&count) != nil || count != 2 {
		t.Fatal("count must reflect distinct committed items")
	}
	assertConfigRow(t, db, "first", "false", 1)
	assertConfigRow(t, db, "second", "other", 1)
	badStep(t, h, "POST", base+"/templates", configTemplate(0, configRow("first", ""), configRow("first", true)), "steps[0].config.configs[0].value")
	t.Log("missing references rejected before execution, duplicate inputs validated in order, one revision per distinct target, legacy parser refused batch")
}

func TestUpdateConfigLegacyAndCancelPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedConfig(t, h)
	db, base := h.EnvDB(), configURL(h)
	old := stepMap{"stepType": "updateConfig", "stepName": "old", "configs": []stepMap{configRow("first", "private-fixture")}}
	legacy, _ := json.Marshal(stepMap{"steps": []stepMap{old}, "name": "legacy"})
	writeFixture(t, db, `INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t','old',$1),('dp_component_t','old',$1)`, legacy)
	for _, path := range []string{"/templates", "/templates/old", "/templates/old/export", "/components/old", "/components/old/export"} {
		if raw := configHTTP(t, h, "GET", base+path, nil, 200, nil, nil); bytes.Contains(raw, []byte("private-fixture")) {
			t.Fatal("legacy value exposed")
		}
	}
	badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": "old"}, "steps[0].config.configs")
	configHTTP(t, h, "POST", base+"/components/old/expand", stepMap{"revision": 1}, 409, nil, nil)
	var unchanged bool
	if db.QueryRow(`SELECT count(*)=2 AND bool_and(payload=$1::jsonb) FROM deploy_templates WHERE id='old'`, legacy).Scan(&unchanged) != nil || !unchanged {
		t.Fatal("legacy payload changed")
	}
	id := configSave(t, h, configTemplate(600, configRow("first", "new")))
	st := configStack(t, h, id)
	configHTTP(t, h, "POST", base+"/stacks/"+st.ID+"/actions/cancel", nil, 200, nil, nil)
	if r := releaseConfig(t, h, st.ExecutionRunID); r.Status != execution.StatusCancelled {
		t.Fatal("cancelled batch advanced")
	}
	assertConfigRow(t, db, "first", "initial", 0)
	st = configStack(t, h, id)
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal("missing lock transaction")
	}
	defer tx.Rollback()
	if yes, err := configcenter.TryLockDeploymentConfigs(t.Context(), tx); err != nil || !yes {
		t.Fatal("cannot acquire compatibility lock")
	}
	if r := releaseConfig(t, h, st.ExecutionRunID); r.Status != execution.StatusFailed {
		t.Fatal("batch bypassed existing configuration writer")
	}
	if tx.Rollback() != nil {
		t.Fatal("cannot release compatibility lock")
	}
	assertConfigRow(t, db, "first", "initial", 0)
	t.Log("legacy data protected, cancelled and locked batches did not write")
}
