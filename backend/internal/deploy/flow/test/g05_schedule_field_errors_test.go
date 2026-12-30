package flow_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"hiops/internal/iam/perm"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/deploy/flow"
	"hiops/internal/deploy/release"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
)

func decodeFlowG05(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int) (string, map[string]string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("HTTP %d, want %d: %s", rec.Code, wantStatus, rec.Body.String())
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Details struct {
				Fields []httpx.FieldError `json:"fields"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	got := map[string]string{}
	for _, f := range env.Error.Details.Fields {
		if f.Field == "" || strings.TrimSpace(f.Message) == "" {
			t.Fatalf("empty field error item: %+v", f)
		}
		got[f.Field] = f.Message
	}
	return env.Error.Code, got
}

func TestFlowScheduleG05FieldErrorsContractOffline(t *testing.T) {
	mux := http.NewServeMux()
	svc := &flow.Service{
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, minimum perm.Level) (httpx.Actor, bool) {
			return httpx.Actor{ID: "synthetic-operator", Username: "op"}, true
		},
	}
	svc.RegisterFlows(mux)
	svc.RegisterSchedules(mux)

	cases := []struct {
		name       string
		path       string
		body       string
		wantFields []string
	}{
		{
			name:       "parallelAllScheduleFieldsAndBindings",
			path:       "/api/v1/environments/main/schedules",
			body:       `{"name":"","templateId":"","revision":0,"kind":"monthly","timezone":"Invalid/Zone","localStart":"bad-time","missedPolicy":"bad","bindings":{"stepA":{},"stepB":{"artifactId":"","configVersionId":"","nodeIds":[]}}}`,
			wantFields: []string{"name", "templateId", "revision", "missedPolicy", "bindings.stepA", "bindings.stepB.artifactId", "bindings.stepB.configVersionId", "bindings.stepB.nodeIds", "kind", "timezone", "localStart"},
		},
		{
			name:       "missingNameTemplateRevision",
			path:       "/api/v1/environments/main/schedules",
			body:       `{"name":"","templateId":"","revision":0,"kind":"daily","timezone":"Asia/Shanghai","localStart":"2026-12-20T09:00","missedPolicy":"skip"}`,
			wantFields: []string{"name", "templateId", "revision"},
		},
		{
			name:       "invalidMissedPolicy",
			path:       "/api/v1/environments/main/schedules",
			body:       `{"name":"nightly","templateId":"tpl-1","revision":1,"kind":"daily","timezone":"Asia/Shanghai","localStart":"2026-12-20T09:00","missedPolicy":"bad"}`,
			wantFields: []string{"missedPolicy"},
		},
		{
			name:       "invalidKind",
			path:       "/api/v1/environments/main/schedules",
			body:       `{"name":"nightly","templateId":"tpl-1","revision":1,"kind":"monthly","timezone":"Asia/Shanghai","localStart":"2026-12-20T09:00","missedPolicy":"skip"}`,
			wantFields: []string{"kind"},
		},
		{
			name:       "invalidTimezone",
			path:       "/api/v1/environments/main/schedules",
			body:       `{"name":"nightly","templateId":"tpl-1","revision":1,"kind":"daily","timezone":"Invalid/Zone","localStart":"2026-12-20T09:00","missedPolicy":"skip"}`,
			wantFields: []string{"timezone"},
		},
		{
			name:       "invalidLocalStart",
			path:       "/api/v1/environments/main/schedules",
			body:       `{"name":"nightly","templateId":"tpl-1","revision":1,"kind":"daily","timezone":"Asia/Shanghai","localStart":"bad-time","missedPolicy":"skip"}`,
			wantFields: []string{"localStart"},
		},
		{
			name:       "onceOnNonexistentDSTLocalStart",
			path:       "/api/v1/environments/main/schedules",
			body:       `{"name":"nightly","templateId":"tpl-1","revision":1,"kind":"once","timezone":"America/New_York","localStart":"2025-03-09T02:30","missedPolicy":"skip"}`,
			wantFields: []string{"localStart"},
		},
		{
			name:       "invalidBindingEmptyOverride",
			path:       "/api/v1/environments/main/schedules",
			body:       `{"name":"nightly","templateId":"tpl-1","revision":1,"kind":"daily","timezone":"Asia/Shanghai","localStart":"2026-12-20T09:00","missedPolicy":"skip","bindings":{"deploy":{}}}`,
			wantFields: []string{"bindings.deploy"},
		},
		{
			name:       "invalidBindingSlugKey",
			path:       "/api/v1/environments/main/schedules",
			body:       `{"name":"nightly","templateId":"tpl-1","revision":1,"kind":"daily","timezone":"Asia/Shanghai","localStart":"2026-12-20T09:00","missedPolicy":"skip","bindings":{"-bad-key":{"artifactId":"a1"}}}`,
			wantFields: []string{"bindings"},
		},
		{
			name:       "workflowTemplateDeployStepReleasePathsPrefixed",
			path:       "/api/v1/environments/main/workflows/templates",
			body:       `{"expectedRevision":0,"spec":{"name":"wf-g05","steps":[{"key":"deploy","kind":"deploy","after":[],"release":{"name":"r\u0001","application":"-bad","artifactId":"","configVersionId":"c\u0001","nodeIds":[]}}]}}`,
			wantFields: []string{"spec.steps[0].release.name", "spec.steps[0].release.application", "spec.steps[0].release.artifactId", "spec.steps[0].release.configVersionId", "spec.steps[0].release.nodeIds"},
		},
		{
			name:       "workflowTemplateParallelSpecNameStepKeyKindAfterAndRelease",
			path:       "/api/v1/environments/main/workflows/templates",
			body:       `{"expectedRevision":0,"spec":{"name":"","steps":[{"key":"-bad","kind":"bogus","after":["ghost"]},{"key":"deploy","kind":"deploy","after":["deploy"],"release":{"name":"r\u0001","application":"app","artifactId":"a1","configVersionId":"c1","nodeIds":[]}}]}}`,
			wantFields: []string{"spec.name", "spec.steps[0].key", "spec.steps[0].kind", "spec.steps[0].after", "spec.steps[1].after", "spec.steps[1].release.name", "spec.steps[1].release.nodeIds"},
		},
		{
			name:       "workflowStepFieldsBelongToItsKind",
			path:       "/api/v1/environments/main/workflows/templates",
			body:       `{"expectedRevision":0,"spec":{"name":"mixed","steps":[{"key":"wait","kind":"checkpoint","deliveryProjectId":"other","release":{}},{"key":"plan","kind":"delivery_plan","deliveryProjectId":"project","release":{}},{"key":"app","kind":"deploy","deliveryProjectId":"other","release":{"application":"app","artifactId":"a1","nodeIds":["n1"]}}]}}`,
			wantFields: []string{"spec.steps[0].deliveryProjectId", "spec.steps[0].release", "spec.steps[1].release", "spec.steps[2].deliveryProjectId"},
		},
		{
			name:       "workflowTemplateCycleReturns422SpecSteps",
			path:       "/api/v1/environments/main/workflows/templates",
			body:       `{"expectedRevision":0,"spec":{"name":"cycle-tpl","steps":[{"key":"s1","kind":"checkpoint","after":["s2"]},{"key":"s2","kind":"checkpoint","after":["s1"]}]}}`,
			wantFields: []string{"spec.steps"},
		},
		{
			name:       "workflowTemplateEmptyStepsAndBadNameParallel",
			path:       "/api/v1/environments/main/workflows/templates",
			body:       `{"expectedRevision":0,"spec":{"name":"","steps":[]}}`,
			wantFields: []string{"spec.name", "spec.steps"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			code, got := decodeFlowG05(t, rec, http.StatusUnprocessableEntity)
			if code != httpx.ErrCodeValidationFailed {
				t.Fatalf("code = %q, want %q", code, httpx.ErrCodeValidationFailed)
			}
			for _, wf := range tc.wantFields {
				if _, ok := got[wf]; !ok {
					t.Fatalf("missing field %q in %v (body=%s)", wf, got, rec.Body.String())
				}
			}
		})
	}

	// Malformed JSON, wrong JSON types, and unknown fields MUST stay HTTP 400.
	for _, tc := range []struct {
		name string
		body string
	}{
		{"malformedJSON", `{bad`},
		{"wrongTypeRevision", `{"name":"n","templateId":"t","revision":"one","kind":"daily","timezone":"UTC","localStart":"2026-12-20T09:00","missedPolicy":"skip"}`},
		{"unknownField", `{"name":"n","templateId":"t","revision":1,"kind":"daily","timezone":"UTC","localStart":"2026-12-20T09:00","missedPolicy":"skip","extra":1}`},
	} {
		t.Run("format400_"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/schedules", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("HTTP %d, want 400: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestFlowScheduleG05DatabaseFieldValidationPostgres(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const adminPass = "G05FlowAdmin!2026"
	srv, err := app.New(ctx, db, app.Options{
		AdminPassword: adminPass,
		DSN:           dsn,
		Delivery:      delivwire.Options{CredentialKey: strings.Repeat("6d", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Envs.Close()
	h := srv.Handler(nil)

	doReq := func(method, path string, body any, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if strings.HasSuffix(path, "/workflows/runs") {
			req.Header.Set(httpx.IdempotencyKeyHeader, "validate-missing-refs")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	loginRec := doReq(http.MethodPost, "/api/v1/login", map[string]string{
		"username": "admin",
		"password": adminPass,
	}, nil)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("admin login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var admin *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == httpx.SessionCookieName {
			admin = c
		}
	}
	if admin == nil {
		t.Fatal("missing admin cookie")
	}

	// A checkpoint can be scheduled. Unknown steps cannot be saved.
	cpRec := doReq(http.MethodPost, "/api/v1/environments/main/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name":  "g05-cp-tpl",
			"steps": []map[string]any{{"key": "approve", "kind": "checkpoint", "after": []string{}}},
		},
	}, admin)
	if cpRec.Code != http.StatusCreated {
		t.Fatalf("create checkpoint template failed: %d %s", cpRec.Code, cpRec.Body.String())
	}
	var cpTpl struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	_ = json.Unmarshal(cpRec.Body.Bytes(), &cpTpl)

	invalidStep := doReq(http.MethodPost, "/api/v1/environments/main/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name":  "g05-invalid-kind",
			"steps": []map[string]any{{"key": "bad", "kind": "unknown", "after": []string{}}},
		},
	}, admin)
	if invalidCode, invalidFields := decodeFlowG05(t, invalidStep, http.StatusUnprocessableEntity); invalidCode != httpx.ErrCodeValidationFailed || invalidFields["spec.steps[0].kind"] != "步骤类型不受支持" {
		t.Fatalf("unknown step kind: code=%q fields=%v", invalidCode, invalidFields)
	}
	// A delivery plan is valid for manual runs only.
	manualTpl := struct {
		ID       string
		Revision int
	}{"g05-manual", 1}
	if _, err := db.ExecContext(ctx, `INSERT INTO flow_templates(environment_id,id,name,revision) VALUES('main',$1,'g05-delivery-tpl',1)`, manualTpl.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO flow_versions(environment_id,template,revision,spec) VALUES('main',$1,1,$2)`, manualTpl.ID, `{"name":"g05-delivery-tpl","steps":[{"key":"plan","kind":"delivery_plan","deliveryProjectId":"project-1","after":[]}]}`); err != nil {
		t.Fatal(err)
	}

	future := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Minute).Format("2006-01-02T15:04")
	past := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Minute).Format("2006-01-02T15:04")

	// 1. Delivery template -> 422 templateId
	rec := doReq(http.MethodPost, "/api/v1/environments/main/schedules", map[string]any{
		"name":         "sched-manual",
		"templateId":   manualTpl.ID,
		"revision":     manualTpl.Revision,
		"kind":         "once",
		"timezone":     "UTC",
		"localStart":   future,
		"missedPolicy": "skip",
	}, admin)
	code, fields := decodeFlowG05(t, rec, http.StatusUnprocessableEntity)
	if code != httpx.ErrCodeValidationFailed || fields["templateId"] == "" {
		t.Fatalf("delivery template schedule: code=%q fields=%v", code, fields)
	}

	// 2. Unbound step key in bindings -> 422 bindings.ghost
	rec = doReq(http.MethodPost, "/api/v1/environments/main/schedules", map[string]any{
		"name":         "sched-unbound",
		"templateId":   cpTpl.ID,
		"revision":     cpTpl.Revision,
		"kind":         "once",
		"timezone":     "UTC",
		"localStart":   future,
		"missedPolicy": "skip",
		"bindings":     map[string]any{"ghost": map[string]any{"artifactId": "a1"}},
	}, admin)
	code, fields = decodeFlowG05(t, rec, http.StatusUnprocessableEntity)
	if code != httpx.ErrCodeValidationFailed || fields["bindings.ghost"] == "" {
		t.Fatalf("unbound binding schedule: code=%q fields=%v", code, fields)
	}

	// 3. Past localStart -> 422 localStart
	rec = doReq(http.MethodPost, "/api/v1/environments/main/schedules", map[string]any{
		"name":         "sched-past",
		"templateId":   cpTpl.ID,
		"revision":     cpTpl.Revision,
		"kind":         "once",
		"timezone":     "UTC",
		"localStart":   past,
		"missedPolicy": "skip",
	}, admin)
	code, fields = decodeFlowG05(t, rec, http.StatusUnprocessableEntity)
	if code != httpx.ErrCodeValidationFailed || fields["localStart"] == "" {
		t.Fatalf("past localStart schedule: code=%q fields=%v", code, fields)
	}

	// 4. POST /workflows/templates DB-level deploy step validation prefixes spec.steps[i].release.* in parallel across steps and writes 0 rows.
	var tplCountBefore int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM flow_templates`).Scan(&tplCountBefore); err != nil {
		t.Fatal(err)
	}
	rec = doReq(http.MethodPost, "/api/v1/environments/main/workflows/templates", map[string]any{
		"expectedRevision": 0,
		"spec": map[string]any{
			"name": "wf-db-g05",
			"steps": []map[string]any{
				{"key": "gate", "kind": "checkpoint", "after": []string{}},
				{
					"key":   "deploy-one",
					"kind":  "deploy",
					"after": []string{"gate"},
					"release": map[string]any{
						"name":            "rel-one",
						"application":     "demo",
						"artifactId":      "missing-art-1",
						"configVersionId": "missing-cfg-1",
						"nodeIds":         []string{"missing-node-1"},
					},
				},
			},
		},
	}, admin)
	code, fields = decodeFlowG05(t, rec, http.StatusUnprocessableEntity)
	if code != httpx.ErrCodeValidationFailed ||
		fields["spec.steps[1].release.artifactId"] == "" ||
		fields["spec.steps[1].release.configVersionId"] == "" ||
		fields["spec.steps[1].release.nodeIds"] == "" {
		t.Fatalf("workflow DB deploy step validation: code=%q fields=%v body=%s", code, fields, rec.Body.String())
	}
	var tplCountAfter int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM flow_templates`).Scan(&tplCountAfter); err != nil {
		t.Fatal(err)
	}
	if tplCountAfter != tplCountBefore {
		t.Fatalf("expected template count unchanged (%d -> %d)", tplCountBefore, tplCountAfter)
	}

	if _, err := db.ExecContext(ctx, `INSERT INTO env_apps(environment_id,slug,name,archived) VALUES('main','g05-closed','已归档',true);
 INSERT INTO node_agents(id,environment_id,name,address,token_hash) VALUES ('g05-new','main','待接入节点','192.0.2.2','');
 INSERT INTO flow_templates(environment_id,id,name,revision) VALUES('main','g05-refs','g05-refs',1);
 INSERT INTO flow_versions(environment_id,template,revision,spec) VALUES('main','g05-refs',1,'{"name":"g05-refs","steps":[{"key":"ship","kind":"deploy","after":[],"release":{"application":"demo","artifactId":"lost","configVersionId":"gone","nodeIds":["missing"]}}]}')`); err != nil {
		t.Fatal(err)
	}
	// 同一发布在模板、手动覆盖和定时任务中都应指出全部错误。
	ids := []string{"g05-new", "missing"}
	bindings := map[string]any{"ship": map[string]any{"nodeIds": ids}}
	deploy := map[string]any{"application": "demo", "artifactId": "lost", "configVersionId": "gone", "nodeIds": ids}
	tpl := map[string]any{"spec": map[string]any{"name": "g05-targets", "steps": []any{map[string]any{"key": "ship", "kind": "deploy", "release": deploy}}}}
	for _, tc := range []struct {
		route, prefix string
		body          map[string]any
	}{
		{"workflows/templates", "spec.steps[0].release.", tpl},
		{"workflows/runs", "bindings.ship.", map[string]any{"template": "g05-refs", "revision": 1, "bindings": bindings}},
		{"schedules", "bindings.ship.", map[string]any{"name": "bad-refs", "templateId": "g05-refs", "revision": 1, "kind": "once", "timezone": "UTC", "localStart": future, "missedPolicy": "skip", "bindings": bindings}},
	} {
		rec = doReq(http.MethodPost, "/api/v1/environments/main/"+tc.route, tc.body, admin)
		code, fields = decodeFlowG05(t, rec, http.StatusUnprocessableEntity)
		nodes := fields[tc.prefix+"nodeIds"]
		if code != httpx.ErrCodeValidationFailed || fields[tc.prefix+"artifactId"] == "" || fields[tc.prefix+"configVersionId"] == "" || !strings.Contains(nodes, "待接入节点（未接入）") || !strings.Contains(nodes, "missing（节点不存在）") {
			t.Errorf("%s: code=%s fields=%v", tc.route, code, fields)
		}
	}
	deploy["application"] = "g05-closed"
	if rec = doReq(http.MethodPost, "/api/v1/environments/main/workflows/templates", tpl, admin); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "已归档") {
		t.Errorf("archived application: %d %s", rec.Code, rec.Body.String())
	}
	// 5. Verify zero schedules persisted after all rejected writes.
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM flow_schedules`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("expected 0 persisted schedules after 422 rejections, got %d", count)
	}
}

// Keep a missing name in both requests so the handler reports all field
// errors without looking up a template. A duplicate must not use another slot.
func TestFlowScheduleG05ReleaseNodeLimit(t *testing.T) {
	mux := http.NewServeMux()
	svc := &flow.Service{ProjectAuth: func(http.ResponseWriter, *http.Request, perm.Level) (httpx.Actor, bool) {
		return httpx.Actor{ID: "test-operator"}, true
	}}
	svc.RegisterSchedules(mux)
	for _, n := range []int{1000, 1001} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			ids := make([]string, n)
			for i := range ids {
				ids[i] = "node-" + strconv.Itoa(i)
			}
			ids = append(ids, " node-0 ")
			in := release.ReleaseInput{Name: "release", Application: "app", ArtifactID: "a", ConfigVersionID: "c", NodeIDs: slices.Clone(ids)}
			err := release.NormalizeReleaseInput(&in)
			over := n > 1000
			if (err != nil) != over || len(in.NodeIDs) != n {
				t.Fatalf("release: distinct nodes=%d, err=%v", len(in.NodeIDs), err)
			}
			body, err := json.Marshal(flow.FlowScheduleCreateRequest{
				TemplateID: "tpl", Revision: 1, Kind: "daily", Timezone: "UTC", LocalStart: "2030-01-01T09:00", MissedPolicy: "skip",
				Bindings: map[string]flow.FlowScheduleBinding{"deploy": {NodeIDs: ids}},
			})
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/schedules", bytes.NewReader(body)))
			code, fields := decodeFlowG05(t, rec, http.StatusUnprocessableEntity)
			msg, hasLimit := fields["bindings.deploy.nodeIds"]
			if code != httpx.ErrCodeValidationFailed || fields["name"] == "" || hasLimit != over || (over && !strings.Contains(msg, "1000")) {
				t.Fatalf("schedule: code=%s fields=%v", code, fields)
			}
		})
	}
}
