package stackops_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/audit"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
	"hiops/internal/deploy/stackops"
	"hiops/internal/httpx"
	"hiops/internal/testkit"

	"github.com/lib/pq"
)

const stackOpsSQLCanary = "SYNTHETIC_STACKOPS_SQL_CANARY_8821"

type stackOpsFaultConn struct {
	beginErr  error
	commitErr error
}

func (c *stackOpsFaultConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *stackOpsFaultConn) Driver() driver.Driver                        { return nil }
func (c *stackOpsFaultConn) Close() error                                 { return nil }
func (c *stackOpsFaultConn) Prepare(string) (driver.Stmt, error)          { panic("unused") }
func (c *stackOpsFaultConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}
func (c *stackOpsFaultConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	if c.beginErr != nil {
		return nil, c.beginErr
	}
	return c, nil
}
func (c *stackOpsFaultConn) Commit() error {
	if c.commitErr != nil {
		return c.commitErr
	}
	return nil
}
func (c *stackOpsFaultConn) Rollback() error { return nil }
func (c *stackOpsFaultConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return nil, io.EOF
}
func (c *stackOpsFaultConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(0), nil
}

func captureStackOpsLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

func TestStackOpsSafeErrorsOffline(t *testing.T) {
	logBuf := captureStackOpsLogs(t)
	const validSaveBody = `{"templateVersion":"v1","commands":[],"statusChecks":[]}`

	var wrappedFE httpx.FieldErrors
	wrappedFE.Add("commands[0].commandName", "堆栈运维命令名不能为空且不超过 64 个字符")

	cases := []struct {
		name       string
		method     string
		path       string
		body       string
		conn       stackOpsFaultConn
		getErr     error
		saveErr    error
		wantStatus int
		wantCode   string
		wantSubstr string
		wantField  string
		wantLogged bool
	}{
		{
			name:       "getRawPQErrorSanitized",
			method:     http.MethodGet,
			path:       "/api/v1/environments/main/deploy/templates/tpl-1/stack-ops?version=v1",
			getErr:     &pq.Error{Code: "XX000", Message: stackOpsSQLCanary},
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   httpx.ErrCodeValidationFailed,
			wantSubstr: "读取堆栈运维配置失败",
			wantLogged: true,
		},
		{
			name:       "getWrappedCheckConfigSentinelStripsOuterCanary",
			method:     http.MethodGet,
			path:       "/api/v1/environments/main/deploy/templates/tpl-1/stack-ops?version=v1",
			getErr:     fmt.Errorf("pq: %s: %w", stackOpsSQLCanary, stack.ErrCheckConfig),
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   httpx.ErrCodeValidationFailed,
			wantSubstr: stack.ErrCheckConfig.Error(),
		},
		{
			name:       "getBeginTxErrorReturns500WithRequestID",
			method:     http.MethodGet,
			path:       "/api/v1/environments/main/deploy/templates/tpl-1/stack-ops?version=v1",
			conn:       stackOpsFaultConn{beginErr: &pq.Error{Code: "08006", Message: stackOpsSQLCanary}},
			wantStatus: http.StatusInternalServerError,
			wantCode:   httpx.ErrCodeInternal,
			wantSubstr: "操作未完成",
			wantLogged: true,
		},
		{
			name:       "saveRawPQErrorSanitized",
			method:     http.MethodPut,
			path:       "/api/v1/environments/main/deploy/templates/tpl-1/stack-ops?version=v1",
			body:       validSaveBody,
			saveErr:    &pq.Error{Code: "XX000", Message: stackOpsSQLCanary},
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   httpx.ErrCodeValidationFailed,
			wantSubstr: "保存堆栈运维配置失败",
			wantLogged: true,
		},
		{
			name:       "saveUniqueViolationSanitized",
			method:     http.MethodPut,
			path:       "/api/v1/environments/main/deploy/templates/tpl-1/stack-ops?version=v1",
			body:       validSaveBody,
			saveErr:    &pq.Error{Code: "23505", Message: stackOpsSQLCanary},
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   httpx.ErrCodeValidationFailed,
			wantSubstr: "不能重复",
		},
		{
			name:       "saveWrappedFieldErrorsStripsOuterCanary",
			method:     http.MethodPut,
			path:       "/api/v1/environments/main/deploy/templates/tpl-1/stack-ops?version=v1",
			body:       validSaveBody,
			saveErr:    fmt.Errorf("pq: %s: %w", stackOpsSQLCanary, &wrappedFE),
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   httpx.ErrCodeValidationFailed,
			wantField:  "commands[0].commandName",
			wantSubstr: "堆栈运维命令名不能为空",
		},
		{
			name:       "saveWrappedInvalidTemplateSentinelStripsOuterCanary",
			method:     http.MethodPut,
			path:       "/api/v1/environments/main/deploy/templates/tpl-1/stack-ops?version=v1",
			body:       validSaveBody,
			saveErr:    fmt.Errorf("pq: %s: %w", stackOpsSQLCanary, stack.ErrInvalidTemplateID),
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   httpx.ErrCodeValidationFailed,
			wantSubstr: stack.ErrInvalidTemplateID.Error(),
		},
		{
			name:       "saveWrappedUninitializedSentinelStripsOuterCanary",
			method:     http.MethodPut,
			path:       "/api/v1/environments/main/deploy/templates/tpl-1/stack-ops?version=v1",
			body:       validSaveBody,
			saveErr:    fmt.Errorf("pq: %s: %w", stackOpsSQLCanary, stack.ErrStackOpsNotInitialized),
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   httpx.ErrCodeValidationFailed,
			wantSubstr: stack.ErrStackOpsNotInitialized.Error(),
		},
		{
			name:       "saveCommitErrorReturns500WithRequestID",
			method:     http.MethodPut,
			path:       "/api/v1/environments/main/deploy/templates/tpl-1/stack-ops?version=v1",
			body:       validSaveBody,
			conn:       stackOpsFaultConn{commitErr: errors.New("driver: " + stackOpsSQLCanary)},
			wantStatus: http.StatusInternalServerError,
			wantCode:   httpx.ErrCodeInternal,
			wantSubstr: "操作未完成",
			wantLogged: true,
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logBuf.Reset()
			conn := tc.conn
			db := sql.OpenDB(&conn)
			defer db.Close()

			mux := http.NewServeMux()
			svc := &stackops.Service{
				DB: db,
				ProjectAuth: func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool) {
					return httpx.Actor{ID: "op-1", Role: "operator"}, true
				},
				OpenEnvScope: func(context.Context, string) (stackops.EnvScope, func(), error) {
					return stackops.EnvScope{DB: db, AppID: "app-demo"}, func() {}, nil
				},
				GetTemplateStackOpsTx: func(context.Context, *sql.Tx, string, string, string) (contract.StackOpsConfig, error) {
					return contract.StackOpsConfig{}, tc.getErr
				},
				SaveTemplateStackOpsTx: func(context.Context, *sql.Tx, string, string, string, string, []contract.StackOpsCommand, []contract.StackOpsCheck) (contract.StackOpsConfig, error) {
					return contract.StackOpsConfig{}, tc.saveErr
				},
				AuditPlatformEvent: func(context.Context, string, string, string, string) error { return nil },
			}
			svc.RegisterRoutes(mux)

			reqID := fmt.Sprintf("stackops-e03-%03d", i)
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set(httpx.RequestIDHeader, reqID)
			w := httptest.NewRecorder()
			audit.RequestContextMiddleware(mux).ServeHTTP(w, req)

			if w.Code != tc.wantStatus {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.wantStatus, w.Body.String())
			}
			if gotID := w.Header().Get(httpx.RequestIDHeader); gotID != reqID {
				t.Fatalf("X-Request-Id=%q want=%q", gotID, reqID)
			}
			var env struct {
				Error struct {
					Code    string `json:"code"`
					Message string `json:"message"`
					Details struct {
						RequestID string             `json:"requestId"`
						Fields    []httpx.FieldError `json:"fields"`
					} `json:"details"`
				} `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode response: %v body=%s", err, w.Body.String())
			}
			if env.Error.Code != tc.wantCode || !hasHan(env.Error.Message) || !strings.Contains(env.Error.Message, tc.wantSubstr) {
				t.Fatalf("unexpected error: %+v want code=%s substr=%q", env, tc.wantCode, tc.wantSubstr)
			}
			if tc.wantStatus == http.StatusInternalServerError && env.Error.Details.RequestID != reqID {
				t.Fatalf("500 missing requestId: got %q want %q", env.Error.Details.RequestID, reqID)
			}
			if tc.wantField != "" {
				found := false
				for _, f := range env.Error.Details.Fields {
					if f.Field == tc.wantField {
						found = true
					}
				}
				if !found {
					t.Fatalf("expected field %q in %+v", tc.wantField, env.Error.Details.Fields)
				}
			}
			if tc.wantLogged && !strings.Contains(logBuf.String(), "id="+reqID) {
				t.Fatalf("expected log line containing id=%s, got %q", reqID, logBuf.String())
			}
			combined := w.Body.String() + logBuf.String() + fmt.Sprint(w.Header())
			for _, forbidden := range []string{stackOpsSQLCanary, "pq:", "driver:"} {
				if strings.Contains(combined, forbidden) {
					t.Fatalf("leaked %q: body=%s log=%s", forbidden, w.Body.String(), logBuf.String())
				}
			}
		})
	}
}

func TestStackOpsSaveReadAndCommandErrorsPostgres(t *testing.T) {
	f := setup(t)
	f.svc.ResolveStackParamMapping = func(doc map[string]any, m map[string]string) map[string]string {
		return stack.ResolveStackParamMappings(doc, m)
	}
	logBuf := captureStackOpsLogs(t)
	handler := audit.RequestContextMiddleware(f.mux)

	send := func(method, path, body, reqID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set(httpx.RequestIDHeader, reqID)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	// Normal save + read.
	savePayload := `{"templateVersion":"v1","commands":[{"commandName":"restart","scriptId":"script-demo","timeoutSeconds":60,"execUser":"runner"}],"statusChecks":[{"name":"tcp-1","checkType":"tcp","timeoutSeconds":5,"config":{"host":"127.0.0.1","port":8080}}]}`
	wSave := send(http.MethodPut, cfgURL, savePayload, "pg-stackops-save")
	if wSave.Code != http.StatusOK || !strings.Contains(wSave.Body.String(), `"commandName":"restart"`) {
		t.Fatalf("save stack-ops failed: %d %s", wSave.Code, wSave.Body.String())
	}
	wGet := send(http.MethodGet, cfgURL, "", "pg-stackops-get")
	if wGet.Code != http.StatusOK || !strings.Contains(wGet.Body.String(), `"commandName":"restart"`) {
		t.Fatalf("get stack-ops failed: %d %s", wGet.Code, wGet.Body.String())
	}

	// Business rejection: 422 details.fields for invalid status check config.
	badCfg := `{"templateVersion":"v1","commands":[],"statusChecks":[{"name":"bad-http","checkType":"http","timeoutSeconds":5,"config":{"method":"TRACE","url":"ftp://bad.invalid"}}]}`
	wBad := send(http.MethodPut, cfgURL, badCfg, "pg-stackops-badcfg")
	if wBad.Code != http.StatusUnprocessableEntity || !strings.Contains(wBad.Body.String(), `"field":"statusChecks[0].config"`) {
		t.Fatalf("expected 422 details.fields for bad check config, got %d %s", wBad.Code, wBad.Body.String())
	}

	// Business rejection: invalid templateId -> 422 ErrInvalidTemplateID.
	wBadTpl := send(http.MethodPut, stackBase+"templates/bad$tpl/stack-ops?version=v1", `{"templateVersion":"v1","commands":[],"statusChecks":[]}`, "pg-stackops-badtpl")
	if wBadTpl.Code != http.StatusUnprocessableEntity || !strings.Contains(wBadTpl.Body.String(), stack.ErrInvalidTemplateID.Error()) {
		t.Fatalf("expected 422 invalid templateId, got %d %s", wBadTpl.Code, wBadTpl.Body.String())
	}

	// Real PG error during save (trigger raising SQL canary) -> 422 safe Chinese, zero leak!
	logBuf.Reset()
	seed(t, f.db, `
CREATE OR REPLACE FUNCTION fail_stackops_e03() RETURNS trigger AS $$
BEGIN
	RAISE EXCEPTION 'STACKOPS_PG_TRIGGER_CANARY_5512';
END;
$$ LANGUAGE plpgsql;
CREATE TRIGGER trg_fail_stackops_e03 BEFORE INSERT ON deploy_template_stack_commands FOR EACH ROW EXECUTE FUNCTION fail_stackops_e03();`)
	wTrig := send(http.MethodPut, cfgURL, savePayload, "pg-stackops-trig")
	if wTrig.Code != http.StatusUnprocessableEntity || !strings.Contains(wTrig.Body.String(), "保存堆栈运维配置失败") {
		t.Fatalf("expected safe 422 on trigger fault, got %d %s", wTrig.Code, wTrig.Body.String())
	}
	if wTrig.Header().Get(httpx.RequestIDHeader) != "pg-stackops-trig" || !strings.Contains(logBuf.String(), "id=pg-stackops-trig") {
		t.Fatalf("missing request ID in header/log: %q / %q", wTrig.Header().Get(httpx.RequestIDHeader), logBuf.String())
	}
	if strings.Contains(wTrig.Body.String()+logBuf.String(), "STACKOPS_PG_TRIGGER_CANARY_5512") {
		t.Fatalf("trigger error leaked: body=%s log=%s", wTrig.Body.String(), logBuf.String())
	}
	seed(t, f.db, `DROP TRIGGER trg_fail_stackops_e03 ON deploy_template_stack_commands`)

	// runStackOpsCommand: DB error inside ops.CheckBasicScriptRules (corrupt config_dictionaries) MUST return 500, NOT leak DB error in 422!
	// First verify script risk rule rejection returns 422 business error.
	riskyScript := "rm -rf /var/tmp/demo"
	sum := sha256.Sum256([]byte(riskyScript))
	seed(t, f.db, `UPDATE ops_scripts SET content=$1, sha256=$2 WHERE id='script-demo'`, riskyScript, hex.EncodeToString(sum[:]))
	seed(t, f.db, `CREATE TABLE config_dictionaries(dic_id text PRIMARY KEY, namespace text, parent_code text, code text, name text, value text, ext_value1 text, order_num int);
INSERT INTO config_dictionaries(dic_id,namespace,parent_code,code,name,value,ext_value1,order_num) VALUES ('d1','platform','script_risk_patterns','rm_root','禁止删根目录','rm\s+-rf\s+/','rm\s+-rf\s+/',1);`)

	wRisk := send(http.MethodPost, stackBase+"stacks/stack-old/ops/commands/restart/run", `{}`, "pg-stackops-risk")
	if wRisk.Code != http.StatusUnprocessableEntity || !strings.Contains(wRisk.Body.String(), "触发环境脚本风险规则") {
		t.Fatalf("expected 422 script risk rule rejection, got %d %s", wRisk.Code, wRisk.Body.String())
	}

	// Now corrupt config_dictionaries schema (missing ext_value1 column) so exec.ReadScriptRules returns a real pq.Error!
	// Previously queueCommandTx wrapped that pq.Error in IACScriptRejection and leaked it as 422.
	logBuf.Reset()
	seed(t, f.db, `ALTER TABLE config_dictionaries DROP COLUMN ext_value1`)
	wRuleDBErr := send(http.MethodPost, stackBase+"stacks/stack-old/ops/commands/restart/run", `{}`, "pg-stackops-rule-dberr")
	if wRuleDBErr.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when ReadScriptRules hits PG error, got %d %s", wRuleDBErr.Code, wRuleDBErr.Body.String())
	}
	if strings.Contains(wRuleDBErr.Body.String()+logBuf.String(), "ext_value1") || strings.Contains(wRuleDBErr.Body.String()+logBuf.String(), "pq:") {
		t.Fatalf("PG error from ReadScriptRules leaked: body=%s log=%s", wRuleDBErr.Body.String(), logBuf.String())
	}
	if wRuleDBErr.Header().Get(httpx.RequestIDHeader) != "pg-stackops-rule-dberr" {
		t.Fatalf("missing X-Request-Id on 500: %q", wRuleDBErr.Header().Get(httpx.RequestIDHeader))
	}
	_ = testkit.DatabaseEnv
}
