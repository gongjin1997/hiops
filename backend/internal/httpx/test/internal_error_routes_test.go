package httpx_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/iam/perm"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hiops/internal/audit"
	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/ops/jobsapi"

	"github.com/lib/pq"
)

// All failures below are synthetic. No socket, writable database or executor is used.
const canary = "SYNTHETIC_DATABASE_E03"

type e03Conn struct {
	mode string
	hits int
}
type e03Rows struct {
	n      int
	values []driver.Value
	err    error
}

func (r *e03Rows) Columns() []string { return make([]string, r.n) }
func (*e03Rows) Close() error        { return nil }
func (r *e03Rows) Next(dst []driver.Value) error {
	if r.err != nil {
		return r.err
	}
	if r.values == nil {
		return io.EOF
	}
	copy(dst, r.values)
	r.values = nil
	return nil
}
func e03Row(v ...driver.Value) (driver.Rows, error)             { return &e03Rows{n: len(v), values: v}, nil }
func (c *e03Conn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (*e03Conn) Driver() driver.Driver                          { return nil }
func (*e03Conn) Close() error                                   { return nil }
func (*e03Conn) Prepare(string) (driver.Stmt, error)            { panic("no SQL preparation") }
func (c *e03Conn) fault() error {
	c.hits++
	if c.mode == "unique" {
		return &pq.Error{Code: "23505", Message: canary}
	}
	if c.mode == "plain" {
		return errors.New(canary)
	}
	return &pq.Error{Code: "XX000", Message: canary}
}
func (c *e03Conn) Begin() (driver.Tx, error) { return nil, c.fault() }
func (c *e03Conn) BeginTx(_ context.Context, o driver.TxOptions) (driver.Tx, error) {
	// Let each business case reach its statement. A transaction setup
	// failure has no execution lock, validation result or unique constraint.
	switch c.mode {
	case "input", "terminal", "draft", "frozen", "unique", "locked", "admit", "read", "signed", "empty":
		return c, nil
	}
	return nil, c.fault()
}

// Commit only ends the read-only transaction of an empty list.
func (c *e03Conn) Commit() error {
	if c.mode != "empty" {
		panic("no commit")
	}
	return nil
}
func (*e03Conn) Rollback() error { return nil }
func (c *e03Conn) ExecContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Result, error) {
	if c.mode == "locked" {
		return nil, execution.TargetLockConflict{HolderRunID: "existing", ServiceName: "service", TargetKey: "host"}
	}
	if c.mode == "terminal" {
		return driver.RowsAffected(0), nil
	}
	return nil, c.fault()
}
func (c *e03Conn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, "FROM env_environments") {
		return e03Row("lab", "staging")
	}
	now := time.Unix(1, 0)
	switch c.mode {
	case "signed":
		return e03Row(true)
	case "empty":
		if strings.HasPrefix(q, "SELECT count(*)") {
			return e03Row(int64(0))
		}
		return &e03Rows{n: 1}, nil
	case "draft", "frozen":
		return e03Row("p", "lab", "name", "product", "产品", "deploy", "", "", "draft", "scene_confirm",
			"", now, now, "{}", "{}", "", "", c.mode == "frozen", "", "", "", "", nil)
	case "terminal":
		if strings.Contains(q, "FROM exec_runs ") {
			b := []byte("{}")
			return e03Row("run", "lab", execution.KindOpsJob, "fixture", "", "", "", "u", "user", "succeeded", b, b, b, b, "", int64(0), "", "", nil, now, nil, nil, now)
		}
		return &e03Rows{n: 1}, nil
	}
	return nil, c.fault()
}

func TestE03BusinessResponses(t *testing.T) {
	recs := captureFailures(t)
	const p = "delivery/projects/p"
	const report = p + "/acceptance-report"
	const create = `{"name":"sample","product":"fixture","scenario":"rollback"}`
	const validation = "VALIDATION_FAILED"
	const validRun = `{"kind":"template","steps":[{"stepKey":"first","executorType":"startStep"}]}`
	cases := []struct {
		label, method, path, body, mode string
		status                          int
		code, contains, field           string
	}{
		{"account-conflict", "POST", "ops/accounts", `{"name":"test","username":"runner"}`, "unique", 409, "CONFLICT", "", ""},
		{"dispatch-authorization", "POST", "ops/file-dispatch", `{"hosts":["host"],"path":"/srv/example","uploadId":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}`, "query", 500, httpx.ErrCodeInternal, "", ""},
		{"command-authorization", "POST", "ops/commands", `{}`, "query", 500, httpx.ErrCodeInternal, "", ""},
		{"create-unique", "POST", "delivery/projects", create, "unique", 409, "CONFLICT", "", ""},
		{"create-error", "POST", "delivery/projects", create, "query", 500, httpx.ErrCodeInternal, "", ""},
		{"config-begin", "PATCH", p, `{}`, "query", 500, httpx.ErrCodeInternal, "", ""},
		{"config-read", "PATCH", p, `{}`, "read", 422, validation, "", ""},
		{"stream-read", "GET", p + "/events", "", "query", 500, httpx.ErrCodeInternal, "", ""},
		{"report-format", "GET", report + "?format=csv", "", "input", 400, httpx.ErrCodeBadRequest, "报告格式", ""},
		{"report-read", "GET", report, "", "query", 500, httpx.ErrCodeInternal, "", ""},
		{"report-sign", "POST", report + "/signoff", `{"signedBy":"fixture"}`, "query", 500, httpx.ErrCodeInternal, "", ""},
		{"run-begin", "POST", "executions", validRun, "query", 500, httpx.ErrCodeInternal, "", ""},
		{"run-create", "POST", "executions", validRun, "admit", 400, validation, "", ""},
		{"run-cancel", "POST", "executions/run/actions/cancel", `{}`, "query", 409, "GATE_UNSATISFIED", "", ""},
		{"missing-input", "POST", "executions", `{}`, "input", 422, validation, "缺少执行类型", ""},
		{"empty-steps", "POST", "executions", `{"kind":"template"}`, "input", 422, validation, "执行步骤不能为空", ""},
		{"invalid-delay", "POST", "executions", `{"kind":"template","steps":[{"stepKey":"pause","executorType":"sleepStep","input":{"seconds":-1}}]}`, "input", 422, validation, "延时范围", ""},
		{"cycle", "POST", "executions", `{"kind":"template","steps":[{"stepKey":"a","executorType":"startStep","dependsOn":["a"]}]}`, "input", 422, validation, "不能依赖自身", ""},
		{"locked", "POST", "executions", validRun, "locked", 409, "CONFLICT", "existing", ""},
		{"terminal", "POST", "executions/run/actions/cancel", `{}`, "terminal", 409, "GATE_UNSATISFIED", "终态", ""},
		{"field", "PATCH", p, `{"selectedServices":[]}`, "draft", 422, validation, `"field":"selectedServices"`, ""},
		{"gate", "PATCH", p, `{}`, "frozen", 409, "GATE_UNSATISFIED", "plan_frozen", ""},
		{"missing-product", "POST", "delivery/projects", `{"name":"test","scenario":"rollback"}`, "input", 422, validation, "产品标识", "product"},
		{"missing-version-and-product", "POST", "delivery/projects", `{"name":"test","scenario":"deploy"}`, "input", 422, validation, "目标产品版本", "targetVersionId"},
		{"missing-version", "POST", "delivery/projects", `{"name":"test","product":"fixture","scenario":"deploy"}`, "input", 422, validation, "目标产品版本", "targetVersionId"},
		{"signed", "POST", report + "/signoff", `{"signedBy":"ok"}`, "signed", 422, validation, "已完成客户签收", ""},
		{"not-found", "GET", report, "", "empty", 404, "NOT_FOUND", "不存在", ""},
		{"valid-list", "GET", "ops/accounts", "", "empty", 200, "", `"items":[]`, ""},
	}
	for i, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			recs.Reset()
			c := &e03Conn{mode: tc.mode}
			db := sql.OpenDB(c)
			defer db.Close()
			reg := httpx.NewRouteRegistry(nil)
			auth := func(http.ResponseWriter, *http.Request, perm.Level) (httpx.Actor, bool) {
				return httpx.Actor{ID: "tester", SubjectType: "user", IsAdmin: true}, true
			}
			mux := http.NewServeMux()
			ex := execution.NewService(execution.Options{DB: db, Routes: reg, ProjectAuth: auth})
			ex.RegisterRoutes(mux)
			jobsapi.NewService(jobsapi.Options{DB: db, Routes: reg, ExecutionService: ex, ProjectAuth: auth, CredentialKey: "bad-SYNTHETIC_PRIVATE"}).RegisterRoutes(mux)
			workflow.NewService(workflow.Options{DB: db, Routes: reg, ProjectAuth: auth, ActorAuth: func(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool) { return auth(w, r, perm.LevelRead) }}).RegisterRoutes(mux)
			path := "/api/v1/environments/lab/" + tc.path

			req := httptest.NewRequest(tc.method, path, strings.NewReader(tc.body))
			id := fmt.Sprintf("case-%03d-safe", i)
			req.Header.Set(httpx.RequestIDHeader, id)
			rec := httptest.NewRecorder()
			audit.RequestContextMiddleware(mux).ServeHTTP(rec, req)
			var env httpx.ErrorEnvelope
			if rec.Code != tc.status || json.Unmarshal(rec.Body.Bytes(), &env) != nil || env.Error.Code != tc.code || rec.Header().Get(httpx.RequestIDHeader) != id {
				t.Fatalf("unexpected response %d, want %d (%s)", rec.Code, tc.status, tc.code)
			}
			if tc.code == httpx.ErrCodeInternal && env.Error.Details["requestId"] != id {
				t.Fatal("request ID missing from internal error")
			}
			if tc.mode == "input" && c.hits != 0 {
				t.Fatal("invalid input reached the database")
			}
			if tc.label == "run-create" && (env.Error.Details != nil || c.hits != 1) {
				t.Fatal("internal transaction failure incorrectly classified as editable input")
			}
			if tc.contains == "" && c.hits == 0 {
				t.Fatal("did not reach fault")
			}
			if !strings.Contains(rec.Body.String(), tc.contains) {
				t.Fatal("business message, field or gate lost")
			}
			if tc.field != "" {
				var detailEnv struct {
					Error struct {
						Message string `json:"message"`
						Details struct {
							Fields []httpx.FieldError `json:"fields"`
						} `json:"details"`
					} `json:"error"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &detailEnv); err != nil {
					t.Fatalf("decode field error details: %v", err)
				}
				if len(detailEnv.Error.Details.Fields) != 1 ||
					detailEnv.Error.Details.Fields[0].Field != tc.field ||
					!strings.Contains(detailEnv.Error.Details.Fields[0].Message, tc.contains) ||
					!strings.Contains(detailEnv.Error.Message, tc.contains) ||
					c.hits != 0 {
					t.Fatalf("unexpected field validation envelope: fields=%+v msg=%q hits=%d", detailEnv.Error.Details.Fields, detailEnv.Error.Message, c.hits)
				}
			}
			if strings.Contains(rec.Body.String()+recs.String()+fmt.Sprint(rec.Header()), "SYNTHETIC_") {
				t.Fatal("private diagnostics escaped")
			}
		})
	}
}
