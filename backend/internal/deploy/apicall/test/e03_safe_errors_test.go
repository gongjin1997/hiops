package apicall_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/iam/perm"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hiops/internal/audit"
	"hiops/internal/deploy/apicall"
	"hiops/internal/httpx"
	"hiops/internal/testkit"

	"github.com/lib/pq"
)

const (
	apiCallSQLCanary    = "SYNTHETIC_APICALL_PG_SECRET_SQL"
	apiCallURLCanary    = "private-canary-host.invalid"
	apiCallSecretCanary = "SYNTHETIC_APICALL_TOKEN_987654"
)

type apiCallFaultConn struct {
	beginErr  error
	commitErr error
	queryErr  error
	execErr   error
	missing   bool
	hits      int
}

type apiCallStubRows struct {
	cols   []string
	values [][]driver.Value
	idx    int
}

func (r *apiCallStubRows) Columns() []string { return r.cols }
func (r *apiCallStubRows) Close() error      { return nil }
func (r *apiCallStubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.values) {
		return io.EOF
	}
	copy(dest, r.values[r.idx])
	r.idx++
	return nil
}

func (c *apiCallFaultConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *apiCallFaultConn) Driver() driver.Driver                        { return nil }
func (c *apiCallFaultConn) Close() error                                 { return nil }
func (c *apiCallFaultConn) Prepare(string) (driver.Stmt, error)          { panic("unused") }
func (c *apiCallFaultConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}
func (c *apiCallFaultConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	if c.beginErr != nil {
		c.hits++
		return nil, c.beginErr
	}
	return c, nil
}
func (c *apiCallFaultConn) Commit() error {
	if c.commitErr != nil {
		c.hits++
		return c.commitErr
	}
	return nil
}
func (c *apiCallFaultConn) Rollback() error { return nil }

func (c *apiCallFaultConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, "RETURNING") && c.execErr != nil {
		c.hits++
		return nil, c.execErr
	}
	if strings.Contains(q, "SELECT auth_type, credentials_encrypted<>'' FROM env_api_call_rules") {
		if c.missing {
			return &apiCallStubRows{cols: []string{"auth_type", "credentials_encrypted"}}, nil
		}
		if c.queryErr != nil {
			c.hits++
			return nil, c.queryErr
		}
		return &apiCallStubRows{cols: []string{"auth_type", "credentials_encrypted"}, values: [][]driver.Value{{"none", false}}}, nil
	}
	if c.queryErr != nil {
		c.hits++
		return nil, c.queryErr
	}
	return &apiCallStubRows{cols: []string{"id", "environment_id", "name", "https_prefix", "auth_type", "has_creds", "created_by", "created_at", "updated_by", "updated_at"}}, nil
}

func (c *apiCallFaultConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	if c.execErr != nil {
		c.hits++
		return nil, c.execErr
	}
	// A delete marks the row (D61): UPDATE … SET deleted_at affects no row when it is missing.
	if c.missing && (strings.HasPrefix(strings.TrimSpace(q), "DELETE ") || strings.Contains(q, "SET deleted_at")) {
		return driver.RowsAffected(0), nil
	}
	return driver.RowsAffected(1), nil
}

func captureAPICallLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

func TestAPICallSafeErrorsOffline(t *testing.T) {
	logBuf := captureAPICallLogs(t)
	validKey := strings.Repeat("ab", 32)
	const validCreateBody = `{"name":"rule-safe","httpsPrefix":"https://api.example.invalid/v1","authType":"none"}`

	t.Run("malformedPrefixNeverLeaksURLOrSecret", func(t *testing.T) {
		logBuf.Reset()
		mux := http.NewServeMux()
		svc := apicall.APIService{
			ProjectAuth: func(http.ResponseWriter, *http.Request, perm.Level) (httpx.Actor, bool) {
				return httpx.Actor{ID: "admin", IsAdmin: true}, true
			},
			OpenEnvScope: func(context.Context, string) (apicall.EnvScope, error) {
				t.Fatal("OpenEnvScope must not be called for invalid prefix")
				return apicall.EnvScope{}, nil
			},
		}
		svc.RegisterRoutes(mux)

		badBody := fmt.Sprintf(`{"name":"bad-url","httpsPrefix":"https://svc:%s@%s:badport/v1","authType":"bearer","credentials":{"token":"%s"}}`,
			apiCallSecretCanary, apiCallURLCanary, apiCallSecretCanary)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/api-call-rules", strings.NewReader(badBody))
		req.Header.Set(httpx.RequestIDHeader, "apicall-bad-url-001")
		w := httptest.NewRecorder()
		audit.RequestContextMiddleware(mux).ServeHTTP(w, req)

		if w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("got %d want 422: %s", w.Code, w.Body.String())
		}
		var env struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
				Details struct {
					Fields []httpx.FieldError `json:"fields"`
				} `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if env.Error.Code != httpx.ErrCodeValidationFailed || len(env.Error.Details.Fields) == 0 || env.Error.Details.Fields[0].Field != "httpsPrefix" {
			t.Fatalf("expected 422 details.fields for httpsPrefix, got %+v", env)
		}
		combined := w.Body.String() + logBuf.String() + fmt.Sprint(w.Header())
		for _, forbidden := range []string{apiCallSecretCanary, apiCallURLCanary, "badport", "parse ", "invalid port"} {
			if strings.Contains(combined, forbidden) {
				t.Fatalf("leaked %q in response/log: body=%s log=%s", forbidden, w.Body.String(), logBuf.String())
			}
		}
	})

	faultCases := []struct {
		name       string
		method     string
		path       string
		body       string
		credKey    string
		conn       apiCallFaultConn
		wantStatus int
		wantCode   string
		wantSubstr string
		wantField  string
		wantLogged bool
	}{
		{
			name:       "listDBQueryErrorSanitized",
			method:     http.MethodGet,
			path:       "/api/v1/environments/main/api-call-rules",
			conn:       apiCallFaultConn{queryErr: &pq.Error{Code: "XX000", Message: apiCallSQLCanary}},
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   httpx.ErrCodeValidationFailed,
			wantSubstr: "查询接口调用规则失败",
			wantLogged: true,
		},
		{
			name:       "listBeginTxErrorReturns500WithRequestID",
			method:     http.MethodGet,
			path:       "/api/v1/environments/main/api-call-rules",
			conn:       apiCallFaultConn{beginErr: &pq.Error{Code: "08006", Message: apiCallSQLCanary}},
			wantStatus: http.StatusInternalServerError,
			wantCode:   httpx.ErrCodeInternal,
			wantSubstr: "操作未完成",
			wantLogged: true,
		},
		{
			name:       "createDBExecErrorSanitized",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/api-call-rules",
			body:       validCreateBody,
			credKey:    validKey,
			conn:       apiCallFaultConn{execErr: &pq.Error{Code: "XX000", Message: apiCallSQLCanary}},
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   httpx.ErrCodeValidationFailed,
			wantSubstr: "创建接口调用规则失败",
			wantLogged: true,
		},
		{
			name:       "createConcurrentUniqueViolationReturnsFieldError",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/api-call-rules",
			body:       validCreateBody,
			credKey:    validKey,
			conn:       apiCallFaultConn{execErr: &pq.Error{Code: "23505", Message: apiCallSQLCanary}},
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   httpx.ErrCodeValidationFailed,
			wantField:  "name",
			wantSubstr: "名称已存在",
		},
		{
			name:       "createBadCredentialKeyPreservesBusinessMessageWithoutSecret",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/api-call-rules",
			body:       fmt.Sprintf(`{"name":"rule-bearer","httpsPrefix":"https://api.example.invalid/v1","authType":"bearer","credentials":{"token":"%s"}}`, apiCallSecretCanary),
			credKey:    "not-hex-" + apiCallSecretCanary,
			conn:       apiCallFaultConn{},
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   httpx.ErrCodeValidationFailed,
			wantSubstr: "凭据加密失败",
		},
		{
			name:       "updateDBErrorSanitized",
			method:     http.MethodPut,
			path:       "/api/v1/environments/main/api-call-rules/rule-1",
			body:       validCreateBody,
			credKey:    validKey,
			conn:       apiCallFaultConn{execErr: errors.New("driver: bad connection " + apiCallSQLCanary)},
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   httpx.ErrCodeValidationFailed,
			wantSubstr: "更新接口调用规则失败",
			wantLogged: true,
		},
		{
			name:       "updateMissingRulePreservesBusinessMessage",
			method:     http.MethodPut,
			path:       "/api/v1/environments/main/api-call-rules/rule-missing",
			body:       validCreateBody,
			credKey:    validKey,
			conn:       apiCallFaultConn{missing: true},
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   httpx.ErrCodeValidationFailed,
			wantSubstr: "接口调用规则不存在",
		},
		{
			name:       "deleteDBErrorSanitized",
			method:     http.MethodDelete,
			path:       "/api/v1/environments/main/api-call-rules/rule-1",
			conn:       apiCallFaultConn{execErr: &pq.Error{Code: "XX000", Message: apiCallSQLCanary}},
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   httpx.ErrCodeValidationFailed,
			wantSubstr: "删除接口调用规则失败",
			wantLogged: true,
		},
		{
			name:       "deleteMissingRulePreservesBusinessMessage",
			method:     http.MethodDelete,
			path:       "/api/v1/environments/main/api-call-rules/rule-missing",
			conn:       apiCallFaultConn{missing: true},
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   httpx.ErrCodeValidationFailed,
			wantSubstr: "接口调用规则不存在",
		},
		{
			name:       "deleteCommitErrorReturns500WithRequestID",
			method:     http.MethodDelete,
			path:       "/api/v1/environments/main/api-call-rules/rule-1",
			conn:       apiCallFaultConn{commitErr: &pq.Error{Code: "40001", Message: apiCallSQLCanary}},
			wantStatus: http.StatusInternalServerError,
			wantCode:   httpx.ErrCodeInternal,
			wantSubstr: "操作未完成",
			wantLogged: true,
		},
	}

	for i, tc := range faultCases {
		t.Run(tc.name, func(t *testing.T) {
			logBuf.Reset()
			conn := tc.conn
			db := sql.OpenDB(&conn)
			defer db.Close()

			mux := http.NewServeMux()
			svc := apicall.APIService{
				ProjectAuth: func(http.ResponseWriter, *http.Request, perm.Level) (httpx.Actor, bool) {
					return httpx.Actor{ID: "admin", IsAdmin: true}, true
				},
				OpenEnvScope: func(context.Context, string) (apicall.EnvScope, error) {
					return apicall.EnvScope{DB: db, CredentialKey: tc.credKey}, nil
				},
				AuditPlatformEvent: func(context.Context, string, string, string, string) error { return nil },
			}
			svc.RegisterRoutes(mux)

			reqID := fmt.Sprintf("apicall-e03-%03d", i)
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
				t.Fatalf("unmarshal response: %v body=%s", err, w.Body.String())
			}
			if env.Error.Code != tc.wantCode || !hasHan(env.Error.Message) || !strings.Contains(env.Error.Message, tc.wantSubstr) {
				t.Fatalf("unexpected error body: %+v want code=%s substr=%q", env, tc.wantCode, tc.wantSubstr)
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
			for _, forbidden := range []string{apiCallSQLCanary, apiCallSecretCanary, "pq:", "SELECT ", "bad connection"} {
				if strings.Contains(combined, forbidden) {
					t.Fatalf("leaked %q in body/log/header: body=%s log=%s", forbidden, w.Body.String(), logBuf.String())
				}
			}
		})
	}

	t.Run("permissionDeniedPreserved", func(t *testing.T) {
		mux := http.NewServeMux()
		svc := apicall.APIService{
			ProjectAuth: func(w http.ResponseWriter, _ *http.Request, _ perm.Level) (httpx.Actor, bool) {
				httpx.Fail(w, http.StatusForbidden, "权限不足")
				return httpx.Actor{}, false
			},
			OpenEnvScope: func(context.Context, string) (apicall.EnvScope, error) {
				t.Fatal("OpenEnvScope must not be called when unauthorized")
				return apicall.EnvScope{}, nil
			},
		}
		svc.RegisterRoutes(mux)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/api-call-rules", strings.NewReader(validCreateBody))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("got %d want 403: %s", w.Code, w.Body.String())
		}
	})
}

// A deleted rule gives its name back; two live rules never share one.
func TestDeletedAPICallRuleFreesItsNamePostgres(t *testing.T) {
	db := testkit.Environment(t)
	insert := func(id string) error {
		_, err := db.Exec(`INSERT INTO env_api_call_rules(id,environment_id,name,https_prefix,auth_type) VALUES($1,'app','rule','https://a.example.invalid/','none')`, id)
		return err
	}
	if err := insert("r1"); err != nil {
		t.Fatal(err)
	}
	var pqErr *pq.Error
	if err := insert("r2"); !errors.As(err, &pqErr) || pqErr.Code != "23505" {
		t.Fatalf("two live rules share a name: %v", err)
	}
	if _, err := db.Exec(`UPDATE env_api_call_rules SET deleted_at=now(), deleted_by='admin' WHERE id='r1'`); err != nil {
		t.Fatal(err)
	}
	if err := insert("r2"); err != nil {
		t.Fatalf("deleted rule still holds its name: %v", err)
	}
}

func TestAPICallCRUDAndErrorsPostgres(t *testing.T) {
	db := testkit.Environment(t)
	logBuf := captureAPICallLogs(t)
	credKey := strings.Repeat("5a", 32)
	mux := http.NewServeMux()
	svc := apicall.APIService{
		ProjectAuth: func(http.ResponseWriter, *http.Request, perm.Level) (httpx.Actor, bool) {
			return httpx.Actor{ID: "admin-pg", IsAdmin: true}, true
		},
		OpenEnvScope: func(context.Context, string) (apicall.EnvScope, error) {
			return apicall.EnvScope{DB: db, CredentialKey: credKey}, nil
		},
		AuditPlatformEvent: func(context.Context, string, string, string, string) error { return nil },
	}
	svc.RegisterRoutes(mux)
	handler := audit.RequestContextMiddleware(mux)

	do := func(method, path, body, reqID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if reqID != "" {
			req.Header.Set(httpx.RequestIDHeader, reqID)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	// Normal create (with bearer secret that must never be echoed).
	createResp := do(http.MethodPost, "/api/v1/environments/main/api-call-rules",
		fmt.Sprintf(`{"name":"pg-rule","httpsPrefix":"https://api.example.invalid/v1/","authType":"bearer","credentials":{"token":"%s"}}`, apiCallSecretCanary),
		"pg-apicall-create")
	if createResp.Code != http.StatusCreated {
		t.Fatalf("create got %d: %s", createResp.Code, createResp.Body.String())
	}
	if strings.Contains(createResp.Body.String(), apiCallSecretCanary) {
		t.Fatal("create response leaked bearer token")
	}
	if strings.Contains(createResp.Body.String(), `"appId"`) {
		t.Fatal("environment rule contains an application alias")
	}
	var created apicall.APICallRule
	if err := json.Unmarshal(createResp.Body.Bytes(), &created); err != nil || created.ID == "" || !created.HasCredentials {
		t.Fatalf("unexpected created rule: %+v err=%v", created, err)
	}

	// Normal list.
	listResp := do(http.MethodGet, "/api/v1/environments/main/api-call-rules", "", "pg-apicall-list")
	if listResp.Code != http.StatusOK || !strings.Contains(listResp.Body.String(), created.ID) || strings.Contains(listResp.Body.String(), apiCallSecretCanary) {
		t.Fatalf("unexpected list response: %d %s", listResp.Code, listResp.Body.String())
	}

	// Business rejection: duplicate rule name -> 422 details.fields["name"].
	dupResp := do(http.MethodPost, "/api/v1/environments/main/api-call-rules",
		`{"name":"pg-rule","httpsPrefix":"https://api.example.invalid/v2","authType":"none"}`, "pg-apicall-dup")
	if dupResp.Code != http.StatusUnprocessableEntity || !strings.Contains(dupResp.Body.String(), `"field":"name"`) {
		t.Fatalf("expected 422 field name on duplicate, got %d %s", dupResp.Code, dupResp.Body.String())
	}

	// Normal update.
	updResp := do(http.MethodPut, "/api/v1/environments/main/api-call-rules/"+created.ID,
		`{"name":"pg-rule-updated","httpsPrefix":"https://api.example.invalid/v2","authType":"bearer"}`, "pg-apicall-upd")
	if updResp.Code != http.StatusOK || !strings.Contains(updResp.Body.String(), "pg-rule-updated") {
		t.Fatalf("update failed: %d %s", updResp.Code, updResp.Body.String())
	}

	t.Run("concurrentEdit", func(t *testing.T) {
		// A waiting editor must revalidate the newer committed mode. It cannot
		// restore a value omitted by the editor after another writer removed it.
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`UPDATE env_api_call_rules SET auth_type='none', credentials_encrypted='' WHERE id=$1`, created.ID); err != nil {
			t.Fatal(err)
		}
		waiting := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			waiting <- do(http.MethodPut, "/api/v1/environments/main/api-call-rules/"+created.ID,
				`{"name":"pending-edit","httpsPrefix":"https://api.example.invalid/v3","authType":"bearer"}`, "pg-apicall-wait")
		}()
		deadline := time.Now().Add(10 * time.Second)
		for {
			var blocked bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pg_locks WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&blocked); err != nil {
				t.Fatal(err)
			}
			if blocked {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("edit never reached the locked rule")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		res := <-waiting
		if res.Code != http.StatusUnprocessableEntity || !strings.Contains(res.Body.String(), "credentials.token") {
			t.Fatalf("pending edit must recheck the committed mode, got %d", res.Code)
		}
	})

	// Give the original rule a value to clear when deleted.
	replaced := do(http.MethodPut, "/api/v1/environments/main/api-call-rules/"+created.ID,
		fmt.Sprintf(`{"name":"pg-rule-updated","httpsPrefix":"https://api.example.invalid/v2","authType":"bearer","credentials":{"token":"%s"}}`, apiCallSecretCanary), "pg-apicall-replace")
	if replaced.Code != http.StatusOK || !strings.Contains(replaced.Body.String(), `"hasCredentials":true`) {
		t.Fatalf("replace: %d", replaced.Code)
	}

	// Normal delete, then delete again -> business rejection "接口调用规则不存在".
	delResp := do(http.MethodDelete, "/api/v1/environments/main/api-call-rules/"+created.ID, "", "pg-apicall-del")
	if delResp.Code != http.StatusOK {
		t.Fatalf("delete failed: %d %s", delResp.Code, delResp.Body.String())
	}
	delAgain := do(http.MethodDelete, "/api/v1/environments/main/api-call-rules/"+created.ID, "", "pg-apicall-del2")
	if delAgain.Code != http.StatusUnprocessableEntity || !strings.Contains(delAgain.Body.String(), "接口调用规则不存在") {
		t.Fatalf("expected 422 not found on second delete, got %d %s", delAgain.Code, delAgain.Body.String())
	}
	// D61: the row stays with who removed it when, its sealed credentials are
	// cleared, reads and edits skip it, and the name can be used again.
	var deletedBy, name, sealed string
	var deleted bool
	if err := db.QueryRow(`SELECT deleted_at IS NOT NULL, deleted_by, name, credentials_encrypted FROM env_api_call_rules WHERE id=$1`, created.ID).
		Scan(&deleted, &deletedBy, &name, &sealed); err != nil || !deleted || deletedBy != "admin-pg" || name != "pg-rule-updated" || sealed != "" {
		t.Fatalf("soft delete deleted=%v by=%q name=%q sealedCleared=%v err=%v", deleted, deletedBy, name, sealed == "", err)
	}
	if listResp := do(http.MethodGet, "/api/v1/environments/main/api-call-rules", "", "pg-apicall-list2"); listResp.Code != http.StatusOK || strings.Contains(listResp.Body.String(), created.ID) {
		t.Fatalf("deleted rule still listed: %d %s", listResp.Code, listResp.Body.String())
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	_, _, loadErr := apicall.LoadAPICallRuleAuthTx(context.Background(), tx, "main", created.ID, credKey)
	_ = tx.Rollback()
	if !errors.Is(loadErr, apicall.ErrAPICallRuleDeleted) {
		t.Fatalf("deleted rule still loads for a call: %v", loadErr)
	}
	if updResp := do(http.MethodPut, "/api/v1/environments/main/api-call-rules/"+created.ID,
		`{"name":"pg-rule-revived","httpsPrefix":"https://api.example.invalid/v2","authType":"none"}`, "pg-apicall-upd2"); updResp.Code == http.StatusOK {
		t.Fatalf("deleted rule still editable: %s", updResp.Body.String())
	}
	reuse := do(http.MethodPost, "/api/v1/environments/main/api-call-rules",
		`{"name":"pg-rule-updated","httpsPrefix":"https://api.example.invalid/v2","authType":"none"}`, "pg-apicall-reuse")
	if reuse.Code != http.StatusCreated || strings.Contains(reuse.Body.String(), created.ID) {
		t.Fatalf("deleted rule still holds its name: %d %s", reuse.Code, reuse.Body.String())
	}

	// Real PostgreSQL error via raising trigger: must NOT leak trigger SQL/canary text!
	logBuf.Reset()
	if _, err := db.Exec(`
CREATE OR REPLACE FUNCTION fail_apicall_e03() RETURNS trigger AS $$
BEGIN
	RAISE EXCEPTION 'PG_TRIGGER_CANARY_LEAK_4411';
END;
$$ LANGUAGE plpgsql;
CREATE TRIGGER trg_fail_apicall_e03 BEFORE INSERT ON env_api_call_rules FOR EACH ROW EXECUTE FUNCTION fail_apicall_e03();
`); err != nil {
		t.Fatal(err)
	}
	trigResp := do(http.MethodPost, "/api/v1/environments/main/api-call-rules",
		`{"name":"pg-trigger-rule","httpsPrefix":"https://api.example.invalid/v3","authType":"none"}`, "pg-apicall-trig")
	if trigResp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on PG trigger failure, got %d %s", trigResp.Code, trigResp.Body.String())
	}
	if trigResp.Header().Get(httpx.RequestIDHeader) != "pg-apicall-trig" || !strings.Contains(logBuf.String(), "id=pg-apicall-trig") {
		t.Fatalf("missing request ID correlation: header=%q log=%q", trigResp.Header().Get(httpx.RequestIDHeader), logBuf.String())
	}
	if strings.Contains(trigResp.Body.String()+logBuf.String(), "PG_TRIGGER_CANARY_LEAK_4411") {
		t.Fatalf("PG trigger error leaked: body=%s log=%s", trigResp.Body.String(), logBuf.String())
	}
}
