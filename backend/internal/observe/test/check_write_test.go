package observe_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/testkit/sampleproduct"
)

type checkBody = map[string]any

func checksURL(project string) string {
	return "/api/v1/environments/" + project + "/checks"
}

func writeCheck(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, input any, status int) []byte {
	t.Helper()
	res := h.DoRaw(method, path, input, nil)
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != status || !json.Valid(raw) {
		t.Fatalf("%s %s status %d, want %d and JSON", method, path, res.StatusCode, status)
	}
	if status >= 400 && bytes.Contains(raw, []byte("private-marker")) {
		t.Fatal("rejected content in error")
	}
	return raw
}

func savedCheck(t *testing.T, h *sampleproduct.ClusterHarness, id string, input any) observe.CheckDefinition {
	t.Helper()
	method, path, status, action := "POST", checksURL(h.EnvID), 201, "observe.check.create"
	if id != "" {
		method, path, status, action = "PUT", path+"/"+id, 200, "observe.check.update"
	}
	raw := writeCheck(t, h, method, path, input, status)
	var got observe.CheckDefinition
	if json.Unmarshal(raw, &got) != nil || got.ID == "" || (id != "" && got.ID != id) || got.EnvID != h.EnvID || got.CreatedBy == "" || got.UpdatedBy == "" {
		t.Fatal("invalid check identity")
	}
	stored, err := h.Server.ObserveService().GetCheck(t.Context(), h.EnvID, got.ID)
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(stored)
	if err != nil || !bytes.Equal(a, b) {
		t.Fatal("response does not match stored definition")
	}
	var ok bool
	err = h.DB.QueryRowContext(t.Context(), `SELECT EXISTS(SELECT 1 FROM audit_env_events WHERE environment_id=$1 AND resource_id=$2 AND action=$3 AND actor_id=$4 AND outcome='success')`, h.EnvID, got.ID, action, got.UpdatedBy).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("missing check audit")
	}
	return got
}

// Compare all environments, including complete row data and successful mutation
// events. Never print these snapshots. No worker or scheduler is started.
func checkWriteState(t *testing.T, h *sampleproduct.ClusterHarness) string {
	t.Helper()
	var state string
	var sideEffects int
	err := h.DB.QueryRowContext(t.Context(), `SELECT jsonb_build_array(
  (SELECT jsonb_agg(to_jsonb(c) ORDER BY id) FROM observe_checks c),
  (SELECT jsonb_agg(to_jsonb(b) ORDER BY instance_id) FROM notification_bindings b),
  (SELECT jsonb_agg(to_jsonb(a) ORDER BY id) FROM audit_env_events a WHERE action IN ('observe.check.create','observe.check.update')) )::text,
  (SELECT count(*) FROM observe_check_runs)+(SELECT count(*) FROM observe_check_results)+(SELECT count(*) FROM notification_deliveries)`).Scan(&state, &sideEffects)
	if err != nil || sideEffects != 0 {
		t.Fatalf("state read err=%v, unexpected runs, results or deliveries=%d", err, sideEffects)
	}
	return state
}

func TestCheckWriteRejectsBeforeMutationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rule := savedCheck(t, h, "", checkBody{"name": "保留项", "checkType": "tcp", "status": "disabled", "config": checkBody{"host": "example.invalid", "port": 80}})
	before := checkWriteState(t, h)
	for _, method := range []string{"POST", "PUT"} {
		url := checksURL(h.EnvID)
		if method == "PUT" {
			url += "/" + rule.ID
		}
		reject := func(body any, status int, fields ...string) {
			t.Helper()
			raw := writeCheck(t, h, method, url, body, status)
			var e struct {
				Error struct {
					Code, Message string
					Details       struct{ Fields []httpx.FieldError }
				}
			}
			if json.Unmarshal(raw, &e) != nil || e.Error.Message == "" {
				t.Fatal("invalid error envelope")
			}
			if status == 422 {
				if e.Error.Code != httpx.ErrCodeValidationFailed {
					t.Fatal("missing validation code")
				}
				var got []string
				for _, f := range e.Error.Details.Fields {
					if strings.TrimSpace(f.Message) == "" {
						t.Fatal("empty field message")
					}
					got = append(got, f.Field)
				}
				slices.Sort(got)
				slices.Sort(fields)
				if !slices.Equal(got, fields) {
					t.Fatalf("%s got %v, want %v", method, got, fields)
				}
			} else if len(e.Error.Details.Fields) != 0 {
				t.Fatal("decode error was treated as semantic validation")
			}
			if checkWriteState(t, h) != before {
				t.Fatal("rejection changed check, audit or subscription")
			}
		}
		reject(nil, 400)
		reject(checkBody{"other": "private-marker"}, 400)
		reject(checkBody{"projectId": "private-marker"}, 400)
		reject(checkBody{"timeoutSeconds": "private-marker"}, 400)
		reject(checkBody{"config": checkBody{"extra": 1}}, 400)
		reject(checkBody{"config": checkBody{"headers": map[string]int{"bad": 1}}}, 400)
		reject(checkBody{"name": strings.Repeat("x", 2<<20)}, 400)
		reject(checkBody{}, 422, "name", "checkType")
		reject(checkBody{"name": "零字符", "scopeId": "private-marker\x00", "stage": "s\x00", "checkType": "tcp", "config": checkBody{
			"host": "\x00", "port": 80, "headers": map[string]string{"private-marker\x00": "x"}, "scriptArgs": map[string]string{"item": "\x00"}, "targetHosts": []string{"ok", "\x00"}}}, 422, "scopeId", "stage", "config.host", "config.headers", "config.scriptArgs", "config.targetHosts[1]")
		reject(checkBody{"name": "主机列表", "checkType": "process", "config": checkBody{"processName": "api", "targetHosts": []any{"sample-a", "  ", nil, "sample-b"}}}, 422, "config.targetHosts[1]", "config.targetHosts[2]")
		reject(checkBody{"name": "缺主机", "checkType": "tcp", "config": checkBody{"port": 65536}}, 422, "config.host", "config.port")
		reject(checkBody{"name": strings.Repeat("界", 129), "scopeType": "x", "checkType": "x", "executor": "x", "status": "x",
			"startupDelaySeconds": 3601, "attempts": 21, "intervalSeconds": 301, "timeoutSeconds": 121, "passThresholdPercent": 101, "periodSeconds": 86401, "alertAfterFailures": 101}, 422,
			"name", "scopeType", "checkType", "executor", "status", "startupDelaySeconds", "attempts", "intervalSeconds", "timeoutSeconds", "passThresholdPercent", "periodSeconds", "alertAfterFailures")
		reject(checkBody{"name": "　", "checkType": "http", "startupDelaySeconds": -1, "attempts": -1, "intervalSeconds": -1, "timeoutSeconds": -1, "passThresholdPercent": -1, "periodSeconds": -1, "alertAfterFailures": -1,
			"config": checkBody{"url": "invalid private-marker", "headers": map[string]string{"x-test": "private-marker"}, "method": "other", "expectStatusMin": 450, "expectStatusMax": 200}}, 422,
			"name", "startupDelaySeconds", "attempts", "intervalSeconds", "timeoutSeconds", "passThresholdPercent", "periodSeconds", "alertAfterFailures", "config.url", "config.method", "config.expectStatusMin", "config.expectStatusMax")
		reject(checkBody{"name": "缺目标", "checkType": "http", "config": checkBody{"expectStatusMax": 299}}, 422, "config.expectStatusMin", "config.url")
		reject(checkBody{"name": "状态码下限", "checkType": "http", "config": checkBody{"url": "https://example.invalid", "expectStatusMin": 99}}, 422, "config.expectStatusMin")
		reject(checkBody{"name": "状态码上限", "checkType": "http", "config": checkBody{"url": "https://example.invalid", "expectStatusMin": 100, "expectStatusMax": 600}}, 422, "config.expectStatusMax")
		reject(checkBody{"name": "缺目标", "checkType": "tcp"}, 422, "config.host", "config.port")
		reject(checkBody{"name": "目标", "checkType": "tcp", "config": checkBody{"host": "private-marker host", "port": 65536}}, 422, "config.host", "config.port")
		reject(checkBody{"name": "目标", "checkType": "tcp", "status": "pending_config", "config": checkBody{"host": "example.invalid", "port": -1}}, 422, "config.port")
		reject(checkBody{"name": "进程", "checkType": "process", "executor": "platform", "config": checkBody{"minInstances": 1001}}, 422, "executor", "config.minInstances", "config.processName", "config.processPattern")
		reject(checkBody{"name": "脚本", "checkType": "script", "executor": "platform", "config": checkBody{"scriptArgs": map[string]string{"note": "private-marker"}}}, 422, "executor", "config.scriptId")
		for _, field := range []string{"scriptName", "scriptDigest", "scriptType"} {
			reject(checkBody{"name": "脚本", "checkType": "script", "config": checkBody{"scriptId": "script-a", field: "private-marker"}}, 400)
		}
	}
	t.Log("POST and PUT: strict 400, aggregate 422 with nested paths, no definition, audit or subscription changes")
}

func TestCheckCreateReturnsStoredHistoryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	saved := savedCheck(t, h, "", checkBody{
		"name": "状态回读", "checkType": "tcp", "config": checkBody{"host": "example.invalid", "port": 443},
		"consecutiveFailures": 10, "lastVerdict": "failed", "lastRunAt": "2026-01-01T00:00:00Z",
	})
	if saved.ConsecutiveFailures != 0 || saved.LastVerdict != "" || saved.LastRunAt != nil {
		t.Fatal("new check inherited caller-supplied history")
	}
}

func TestCheckWriteDefaultsAndStatePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	saved := savedCheck(t, h, "", checkBody{"name": " 独立项 ", "checkType": " HTTP ", "config": checkBody{"url": " https://example.invalid/status "}})
	if saved.Name != "独立项" || saved.ScopeType != "periodic" || saved.Executor != "platform" || saved.Status != "active" || saved.Attempts != 1 || saved.TimeoutSeconds != 10 || saved.IntervalSeconds != 0 || saved.PassThresholdPercent != 100 || saved.AlertAfterFailures != 3 || saved.Config.Method != "GET" || saved.Config.ExpectStatusMin != 200 || saved.Config.ExpectStatusMax != 399 || saved.Config.URL != "https://example.invalid/status" {
		t.Fatal("default values changed")
	}
	// Simulate an existing subscription without creating a live channel.
	if _, err := h.DB.ExecContext(t.Context(), `INSERT INTO notification_bindings(environment_id,purpose,source_id,revision,channel_ids,events)
   VALUES($1,'alert',$2,7,ARRAY['fixture'],ARRAY['triggered','recovered'])`, h.EnvID, saved.ID); err != nil {
		t.Fatal(err)
	}
	binding := func() string {
		var value string
		if err := h.DB.QueryRowContext(t.Context(), `SELECT to_jsonb(b)::text FROM notification_bindings b WHERE environment_id=$1 AND check_id=$2`, h.EnvID, saved.ID).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	original := binding()
	before := checkWriteState(t, h)
	writeCheck(t, h, "PUT", checksURL(h.EnvID)+"/"+saved.ID, checkBody{"name": "拒绝", "checkType": "http"}, 422)
	if checkWriteState(t, h) != before {
		t.Fatal("invalid edit changed bound check")
	}
	// Server-managed fields in the response must come from the stored check.
	full := saved
	full.ID = "body-id"
	full.EnvID = "different-env"
	full.CreatedBy = "different-user"
	full.UpdatedBy = "different-user"
	full.ConsecutiveFailures = 10
	full.LastVerdict = "failed"
	full.AlertAfterFailures = 5
	full.Config.Method = " head "
	full.Config.ExpectStatusMin = 204
	full.Config.ExpectStatusMax = 0
	edit := savedCheck(t, h, saved.ID, full)
	if edit.CreatedBy != saved.CreatedBy || edit.UpdatedBy != saved.UpdatedBy || !edit.CreatedAt.Equal(saved.CreatedAt) || edit.LastVerdict != saved.LastVerdict || edit.ConsecutiveFailures != 0 || edit.AlertAfterFailures != 5 || edit.Config.Method != "HEAD" || edit.Config.ExpectStatusMax != 204 || binding() != original {
		t.Fatal("update identity, normalization, history or binding changed")
	}

	for _, kind := range []string{"http", "tcp", "process", "script"} {
		pending := savedCheck(t, h, "", checkBody{"name": "待配置", "checkType": kind, "status": "pending_config"})
		if pending.Status != "pending_config" {
			t.Fatal("missing pending status")
		}
	}
	for _, owner := range []struct{ scope, id, stage string }{{"service", "sample-service", "start"}, {"stack", "sample-stack", "test"}, {"periodic", "probe", "daily"}} {
		req := checkBody{"name": strings.Repeat("界", 128), "scopeType": owner.scope, "scopeId": owner.id, "stage": owner.stage, "checkType": "TCP", "status": "disabled", "executor": "NODE",
			"config":              checkBody{"host": "2001:db8::2", "port": 65535, "targetHosts": []string{" sample-a ", "sample-b", "sample-a"}},
			"startupDelaySeconds": 3600, "attempts": 20, "intervalSeconds": 300, "timeoutSeconds": 120, "passThresholdPercent": 100, "periodSeconds": 86400, "alertAfterFailures": 100}
		d := savedCheck(t, h, "", req)
		if !slices.Equal(d.Config.TargetHosts, []string{"sample-a", "sample-b"}) {
			t.Fatal("targets must be trimmed and unique in request order")
		}
		req["name"] = "新名称"
		u := savedCheck(t, h, d.ID, req)
		if u.ScopeType != owner.scope || u.ScopeID != owner.id || u.Stage != owner.stage || u.Name != "新名称" || u.Executor != "node" || u.Config.Port != 65535 || !reflect.DeepEqual(u.Config.TargetHosts, []string{"sample-a", "sample-b"}) {
			t.Fatal("owner, stage or target changed")
		}
	}
	for _, field := range []string{"processName", "processPattern"} {
		d := savedCheck(t, h, "", checkBody{"name": "进程", "checkType": "process", "config": checkBody{field: "sample"}})
		if d.Executor != "node" || d.Config.MinInstances != 1 {
			t.Fatal("process defaults")
		}
	}
	script := savedCheck(t, h, "", checkBody{"name": "脚本", "checkType": "script", "config": checkBody{"scriptId": " sample "}})
	if script.Executor != "node" || script.Config.ScriptID != "sample" || script.Config.ExpectExitCode == nil || *script.Config.ExpectExitCode != 0 {
		t.Fatal("script defaults")
	}
	explicit := observe.CheckDefinition{ID: "fixture-check", Name: "指定编号", CheckType: "http", Config: observe.CheckConfig{Method: "post", URL: "http://example.invalid", ExpectStatusMin: 100, ExpectStatusMax: 599}}
	if got := savedCheck(t, h, "", explicit); got.ID != explicit.ID || got.Config.Method != "POST" {
		t.Fatal("explicit creation ID or HTTP method")
	}
	if binding() != original {
		t.Fatal("notification subscription changed")
	}
	checkWriteState(t, h)
	t.Log("201/200 and DB readback, defaults, full input, 4 pending types, 3 scopes, upper bounds and existing subscription verified without execution")
}

func TestCheckWritePermissionsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var other struct{ ID string }
	h.API("POST", "/api/v1/system/environments", checkBody{"name": "check-other", "class": "staging", "stageRoot": filepath.Join(t.TempDir(), "staging")}, 201, &other)
	if other.ID == "" || other.ID == h.EnvID {
		t.Fatal("expected a second environment")
	}
	rule := savedCheck(t, h, "", checkBody{"name": "服务项", "scopeType": "service", "scopeId": "sample-service", "stage": "start", "checkType": "script", "status": "pending_config"})
	body := checkBody{"name": "修改", "checkType": "script", "scopeType": rule.ScopeType, "scopeId": rule.ScopeID, "stage": rule.Stage, "status": "pending_config"}
	before := checkWriteState(t, h)
	writeCheck(t, h, "PUT", checksURL(other.ID)+"/"+rule.ID, body, 404)
	if checkWriteState(t, h) != before {
		t.Fatal("cross-environment update accepted")
	}
	user := *h
	user.AdminCookie, user.CSRFCookie = nil, nil
	denied := func(env string, status int) {
		t.Helper()
		before := checkWriteState(t, h)
		writeCheck(t, &user, "POST", checksURL(env), body, status)
		writeCheck(t, &user, "PUT", checksURL(env)+"/"+rule.ID, body, status)
		if before != checkWriteState(t, h) {
			t.Fatal("denied write changed state")
		}
	}
	denied(h.EnvID, 401)
	var account struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API("POST", "/api/v1/accounts", checkBody{"username": "check-editor", "name": "检查维护员"}, 201, &account)
	member := "/api/v1/system/environments/" + h.EnvID + "/members/" + account.Account.ID
	h.API("PUT", member, checkBody{"level": "read"}, 200, nil)
	login := func(pass string) {
		user.AdminCookie, user.CSRFCookie = nil, nil
		res := user.DoRaw(http.MethodPost, "/api/v1/login", checkBody{"username": "check-editor", "password": pass}, nil)
		defer res.Body.Close()
		for _, c := range res.Cookies() {
			switch c.Name {
			case httpx.SessionCookieName:
				user.AdminCookie = c
			case httpx.CSRFCookieName:
				user.CSRFCookie = c
			}
		}
		if res.StatusCode != 200 || user.AdminCookie == nil || user.CSRFCookie == nil {
			t.Fatal("login failed")
		}
	}
	login(account.TemporaryPassword)
	pass := "Check!8" + account.Account.ID
	writeCheck(t, &user, "POST", "/api/v1/me/password", checkBody{"current": account.TemporaryPassword, "new": pass}, 200)
	login(pass)
	denied(h.EnvID, 403)
	h.API("PUT", member, checkBody{"level": "operate"}, 200, nil)
	created := savedCheck(t, &user, "", body)
	edit := savedCheck(t, &user, rule.ID, body)
	if created.CreatedBy != account.Account.ID || edit.UpdatedBy != account.Account.ID || edit.CreatedBy != rule.CreatedBy {
		t.Fatal("actor identity changed")
	}
	denied(other.ID, 404)
	h.API("DELETE", member, nil, 200, nil)
	denied(h.EnvID, 404)
	t.Log("anonymous 401, reader 403, operator 201 and 200, revoked or foreign 404, unchanged state on denial")
}

func TestCheckRunTargetOverridesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	check := savedCheck(t, h, "", checkBody{
		"name": "手动检查", "scopeType": "service", "scopeId": "sample-service", "stage": "test",
		"executor": "node", "checkType": "tcp", "config": checkBody{"host": "localhost", "port": 8080},
	})
	url := checksURL(h.EnvID) + "/" + check.ID + "/run"
	before := checkWriteState(t, h)
	for _, tc := range []struct {
		name   string
		input  any
		status int
	}{
		{"object required", json.RawMessage("null"), 400},
		{"unknown field", checkBody{"targetHost": []string{"private-marker"}}, 400},
		{"wrong shape", checkBody{"targetHosts": "private-marker"}, 400},
		{"partially valid", checkBody{"targetHosts": []any{"private-marker", 42}}, 400},
		{"too large", checkBody{"targetHosts": []string{strings.Repeat("x", 64<<10)}}, 400},
		{"null list", checkBody{"targetHosts": nil}, 422},
		{"empty list", checkBody{"targetHosts": []string{}}, 422},
		{"empty item", checkBody{"targetHosts": []string{"private-marker", "  "}}, 422},
		{"invalid item", checkBody{"targetHosts": []string{"private-marker\x00"}}, 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := writeCheck(t, h, http.MethodPost, url, tc.input, tc.status)
			if tc.status == 422 && !bytes.Contains(raw, []byte("targetHosts")) {
				t.Fatal("missing target field hint")
			}
		})
	}
	if after := checkWriteState(t, h); before != after {
		t.Fatal("invalid overrides changed check state")
	}
	// Clients that omit the optional request body or omit targetHosts still
	// use the saved definition and receive the ordinary pending verdict.
	for _, input := range []any{nil, checkBody{}} {
		raw := writeCheck(t, h, http.MethodPost, url, input, 200)
		var run observe.CheckRun
		if err := json.Unmarshal(raw, &run); err != nil || run.Status != observe.VerdictPendingConfig {
			t.Fatalf("optional targets: status=%s err=%v", run.Status, err)
		}
	}
}

func TestServiceCheckScriptLabelsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var script struct {
		ID       string
		Revision int64
	}
	h.API("POST", "/api/v1/environments/"+h.EnvID+"/ops/scripts", checkBody{"scriptName": "probe", "type": "shell", "uploadId": h.UploadScript("echo private-marker")}, 201, &script)
	testURL := checksURL(h.EnvID)
	item := savedCheck(t, h, "", checkBody{"name": "探活", "checkType": "script", "config": checkBody{"scriptId": script.ID}})
	assertLabel := func(want string) {
		t.Helper()
		raw := writeCheck(t, h, "GET", testURL, nil, 200)
		var got observe.CheckList
		if err := json.Unmarshal(raw, &got); err != nil || got.ScriptNames[script.ID] != want || bytes.Contains(raw, []byte("private-marker")) {
			t.Fatalf("wrong script label or script body returned (%v)", err)
		}
		for _, row := range got.Items {
			if row.ID == item.ID && row.Config.ScriptID == script.ID {
				return
			}
		}
		t.Fatal("check lost its registration")
	}
	assertLabel("probe")
	h.API("PUT", "/api/v1/environments/"+h.EnvID+"/ops/scripts/"+script.ID, checkBody{"revision": script.Revision, "scriptName": "probe-renamed", "type": "shell", "uploadId": h.UploadScript("echo private-marker")}, 200, nil)
	assertLabel("probe-renamed")
}
