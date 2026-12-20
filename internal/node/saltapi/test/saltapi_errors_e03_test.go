package saltapi_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/node/saltapi"
	"hiops/internal/testkit/sampleproduct"
)

const (
	e03SaltCanary    = "SYNTHETIC_SALT_FAULT_E03"
	e03SaltSecret    = "SaltPassSecret!E03_9921"
	e03SaltKeySecret = "BadKeySecret!E03_8812"
	e03SaltURLCred   = "UrlCredSecret!E03_7713"
)

type e03SaltConn struct {
	mu    sync.Mutex
	err   error
	rows  []driver.Value
	hits  int
	query string
}

type e03SaltRows struct {
	values []driver.Value
}

func (r *e03SaltRows) Columns() []string { return make([]string, len(r.values)) }
func (*e03SaltRows) Close() error        { return nil }
func (r *e03SaltRows) Next(dst []driver.Value) error {
	if r.values == nil {
		return io.EOF
	}
	copy(dst, r.values)
	r.values = nil
	return nil
}

func (c *e03SaltConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (*e03SaltConn) Driver() driver.Driver                          { return nil }
func (*e03SaltConn) Close() error                                   { return nil }
func (*e03SaltConn) Prepare(string) (driver.Stmt, error)            { return nil, errors.New("unused") }
func (c *e03SaltConn) Begin() (driver.Tx, error)                    { return c, nil }
func (*e03SaltConn) Commit() error                                  { return nil }
func (*e03SaltConn) Rollback() error                                { return nil }
func (*e03SaltConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(q, "pg_advisory_xact_lock") || strings.Contains(q, "INSERT INTO cmdb_instances") {
		return driver.RowsAffected(1), nil
	}
	return nil, errors.New("unexpected write")
}

func (c *e03SaltConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hits++
	c.query = query
	// Supply current master and owner rows so injected constraints still exercise the binding write.
	switch {
	case strings.Contains(query, "SELECT endpoint FROM node_salt_masters"):
		return &e03SaltRows{values: []driver.Value{"https://198.51.100.10:8000"}}, nil
	case strings.Contains(query, "SELECT id,coalesce(payload"):
		return &e03SaltRows{values: []driver.Value{"asset-1", "web-01", "192.0.2.11", "", false, ""}}, nil
	case strings.Contains(query, "SELECT EXISTS(SELECT 1 FROM node_agents"):
		return &e03SaltRows{values: []driver.Value{false, false}}, nil
	case strings.Contains(query, "SELECT payload FROM cmdb_instances"):
		return &e03SaltRows{values: []driver.Value{[]byte(`{"id":"asset-1","appid":"app-demo","host_name":"web-01","host_innerip":"192.0.2.11"}`)}}, nil
	}
	if c.err != nil {
		return nil, c.err
	}
	vals := make([]driver.Value, len(c.rows))
	copy(vals, c.rows)
	return &e03SaltRows{values: vals}, nil
}

func hasChineseRune(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func assertNoSaltLeaks(t *testing.T, label, body, logs, headers string, extra ...string) {
	t.Helper()
	combined := body + "\n" + logs + "\n" + headers
	forbidden := []string{
		e03SaltCanary,
		e03SaltSecret,
		e03SaltKeySecret,
		e03SaltURLCred,
		"pq:",
		"SELECT ",
		"INSERT ",
		"/private/",
		"salt_fixture.sql",
		"node_salt_masters",
		"node_salt_minion_bindings",
		"duplicate key",
		"foreign key",
		"violates",
	}
	forbidden = append(forbidden, extra...)
	for _, marker := range forbidden {
		if marker != "" && strings.Contains(combined, marker) {
			t.Fatalf("%s: leaked marker %q\nbody=%s\nlogs=%s", label, marker, body, logs)
		}
	}
}

func TestSaltAPISafeErrorsAndBusinessRejectionsSynthetic(t *testing.T) {
	var logBuf bytes.Buffer
	prevLog := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(prevLog) })

	conn := &e03SaltConn{}
	envDB := sql.OpenDB(conn)
	defer envDB.Close()

	var (
		authDenied bool
		openErr    error
		credKey    = strings.Repeat("c", 64)
	)

	svc := saltapi.NewService(saltapi.Options{
		Routes:        httpx.NewRouteRegistry("", nil),
		CredentialKey: credKey,
		ProjectAuth: func(w http.ResponseWriter, _ *http.Request, _ string) (httpx.Actor, bool) {
			if authDenied {
				httpx.Fail(w, http.StatusForbidden, "没有维护 Salt 主控或归属绑定的权限")
				return httpx.Actor{}, false
			}
			return httpx.Actor{ID: "u-admin", Username: "admin", SubjectType: "user", IsAdmin: true}, true
		},
		OpenEnvDB: func(context.Context, string) (*sql.DB, string, error) {
			if openErr != nil {
				return nil, "", openErr
			}
			return envDB, "app-demo", nil
		},
	})
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	handler := audit.RequestContextMiddleware(mux)

	doReq := func(method, subPath, body, reqID string) *httptest.ResponseRecorder {
		t.Helper()
		logBuf.Reset()
		req := httptest.NewRequest(method, "/api/v1/environments/env-demo/salt"+subPath, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if reqID != "" {
			req.Header.Set(httpx.RequestIDHeader, reqID)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	const validMasterBody = `{"endpoint":"https://198.51.100.10:8000","address":"192.0.2.10","username":"saltadmin","password":"` + e03SaltSecret + `"}`
	const validBindingBody = `{"assetId":"asset-1","hostName":"web-01","hostIp":"192.0.2.11","masterId":7,"minionId":"minion-01"}`

	// 1. Permissions must remain enforced on both handlers.
	authDenied = true
	conn.hits = 0
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodPost, "/masters", validMasterBody},
		{http.MethodPut, "/bindings", validBindingBody},
	} {
		rec := doReq(tc.method, tc.path, tc.body, "salt-perm-001")
		if rec.Code != http.StatusForbidden || conn.hits != 0 {
			t.Fatalf("%s %s permission check failed: status=%d hits=%d", tc.method, tc.path, rec.Code, conn.hits)
		}
		if rec.Header().Get(httpx.RequestIDHeader) != "salt-perm-001" {
			t.Fatalf("missing request id header: %q", rec.Header().Get(httpx.RequestIDHeader))
		}
	}
	authDenied = false

	// 2. Outbound security rejection on POST /masters: fixed Chinese 422 field error, no purpose/IP/URL-credential leak.
	for _, tc := range []struct {
		name     string
		endpoint string
		extra    []string
	}{
		{
			name:     "metadata-with-userinfo",
			endpoint: "http://admin:" + e03SaltURLCred + "@169.254.169.254:8000",
			extra:    []string{"salt-master", "169.254.169.254"},
		},
		{
			name:     "unspecified-ip",
			endpoint: "http://0.0.0.0:8000",
			extra:    []string{"salt-master", "0.0.0.0"},
		},
	} {
		t.Run("master-outbound-"+tc.name, func(t *testing.T) {
			conn.hits = 0
			payload, _ := json.Marshal(map[string]any{
				"endpoint": tc.endpoint,
				"address":  "192.0.2.10",
				"username": "saltadmin",
				"password": e03SaltSecret,
			})
			rec := doReq(http.MethodPost, "/masters", string(payload), "salt-outbound-"+tc.name)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("got %d want 422: %s", rec.Code, rec.Body.String())
			}
			if conn.hits != 0 {
				t.Fatalf("outbound rejection should not hit DB, hits=%d", conn.hits)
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
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode error envelope: %v", err)
			}
			if env.Error.Code != httpx.ErrCodeValidationFailed || !hasChineseRune(env.Error.Message) {
				t.Fatalf("unexpected error envelope: %+v", env)
			}
			if len(env.Error.Details.Fields) != 1 || env.Error.Details.Fields[0].Field != "endpoint" {
				t.Fatalf("expected endpoint field error, got %+v", env.Error.Details.Fields)
			}
			assertNoSaltLeaks(t, tc.name, rec.Body.String(), logBuf.String(), fmt.Sprint(rec.Header()), tc.extra...)
		})
	}

	// 3. Field validation errors preserved (including IPv6 zone rejection before DB ::inet cast).
	t.Run("master-field-validation", func(t *testing.T) {
		conn.hits = 0
		rec := doReq(http.MethodPost, "/masters", `{"endpoint":"ftp://bad","address":"fe80::1%eth0","username":"ab","password":""}`, "salt-fields-001")
		if rec.Code != http.StatusUnprocessableEntity || conn.hits != 0 {
			t.Fatalf("got status=%d hits=%d body=%s", rec.Code, conn.hits, rec.Body.String())
		}
		for _, field := range []string{`"field":"endpoint"`, `"field":"address"`, `"field":"username"`, `"field":"password"`} {
			if !strings.Contains(rec.Body.String(), field) {
				t.Fatalf("missing %s in %s", field, rec.Body.String())
			}
		}
	})

	// 4. Credential sealing failure in handleCreateMaster: keeps 422, fixed Chinese, logs requestId without key or password.
	t.Run("master-seal-failure", func(t *testing.T) {
		svc.CredentialKey = "invalid-" + e03SaltKeySecret
		t.Cleanup(func() { svc.CredentialKey = credKey })
		rec := doReq(http.MethodPost, "/masters", validMasterBody, "salt-seal-001")
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("got %d want 422: %s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get(httpx.RequestIDHeader) != "salt-seal-001" {
			t.Fatalf("request id header mismatch: %q", rec.Header().Get(httpx.RequestIDHeader))
		}
		if !strings.Contains(rec.Body.String(), "加密 Salt 主控凭据失败") {
			t.Fatalf("missing expected seal message: %s", rec.Body.String())
		}
		if !strings.Contains(logBuf.String(), "id=salt-seal-001") {
			t.Fatalf("missing correlated request id in log: %s", logBuf.String())
		}
		assertNoSaltLeaks(t, "master-seal-failure", rec.Body.String(), logBuf.String(), fmt.Sprint(rec.Header()))
	})

	// 5. DB constraint & driver errors on POST /masters: preserve 409 CONFLICT, fixed Chinese, correlated log, zero leaks.
	for _, tc := range []struct {
		name         string
		err          error
		wantContains string
		wantSQLState string
	}{
		{
			name:         "unique-23505",
			err:          &pq.Error{Code: "23505", Message: "pq: duplicate key value violates unique constraint \"node_salt_masters_endpoint_address_key\" " + e03SaltCanary + " /private/salt_fixture.sql"},
			wantContains: "该主控地址已存在",
			wantSQLState: "sqlstate=23505",
		},
		{
			name:         "check-23514",
			err:          &pq.Error{Code: "23514", Message: "pq: check constraint violates " + e03SaltCanary + " /private/salt_fixture.sql"},
			wantContains: "不符合数据约束",
			wantSQLState: "sqlstate=23514",
		},
		{
			name:         "driver-xx000",
			err:          &pq.Error{Code: "XX000", Message: "pq: SELECT " + e03SaltCanary + " FROM /private/salt_fixture.sql"},
			wantContains: "登记 Salt 主控失败",
			wantSQLState: "sqlstate=XX000",
		},
		{
			name:         "plain-driver-and-nonstandard-code",
			err:          &pq.Error{Code: pq.ErrorCode(e03SaltCanary), Message: "INSERT " + e03SaltCanary + " /private/salt_fixture.sql"},
			wantContains: "登记 Salt 主控失败",
		},
	} {
		t.Run("master-db-"+tc.name, func(t *testing.T) {
			conn.err = tc.err
			conn.rows = nil
			reqID := "salt-master-" + tc.name
			rec := doReq(http.MethodPost, "/masters", validMasterBody, reqID)
			if rec.Code != http.StatusConflict {
				t.Fatalf("got %d want 409: %s", rec.Code, rec.Body.String())
			}
			if rec.Header().Get(httpx.RequestIDHeader) != reqID {
				t.Fatalf("request id mismatch: %q", rec.Header().Get(httpx.RequestIDHeader))
			}
			var env httpx.ErrorEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode error envelope: %v", err)
			}
			if env.Error.Code != httpx.ErrCodeConflict || !hasChineseRune(env.Error.Message) || !strings.Contains(env.Error.Message, tc.wantContains) {
				t.Fatalf("unexpected error envelope: %+v", env)
			}
			if !strings.Contains(logBuf.String(), "id="+reqID) {
				t.Fatalf("missing correlated request id in log: %s", logBuf.String())
			}
			if tc.wantSQLState != "" && !strings.Contains(logBuf.String(), tc.wantSQLState) {
				t.Fatalf("missing %s in log: %s", tc.wantSQLState, logBuf.String())
			}
			assertNoSaltLeaks(t, tc.name, rec.Body.String(), logBuf.String(), fmt.Sprint(rec.Header()))
		})
	}

	// 6. Normal POST /masters succeeds with 201 and never echoes password.
	t.Run("master-normal-create", func(t *testing.T) {
		conn.err = nil
		conn.rows = []driver.Value{int64(42)}
		rec := doReq(http.MethodPost, "/masters", validMasterBody, "salt-master-ok")
		if rec.Code != http.StatusCreated {
			t.Fatalf("got %d want 201: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"id":42`) || !strings.Contains(rec.Body.String(), `"hasPassword":true`) {
			t.Fatalf("unexpected create response: %s", rec.Body.String())
		}
		assertNoSaltLeaks(t, "master-normal-create", rec.Body.String(), logBuf.String(), fmt.Sprint(rec.Header()))
	})

	// 7. DB constraint & driver errors on PUT /bindings: preserve 409 CONFLICT, fixed Chinese by source, correlated log, zero leaks.
	for _, tc := range []struct {
		name         string
		err          error
		wantContains string
		wantSQLState string
	}{
		{
			name:         "unique-23505",
			err:          &pq.Error{Code: "23505", Message: "pq: duplicate key violates node_salt_minion_bindings " + e03SaltCanary + " /private/salt_fixture.sql"},
			wantContains: "该 Minion 标识已绑定当前环境的其他主机",
			wantSQLState: "sqlstate=23505",
		},
		{
			name:         "fk-23503",
			err:          &pq.Error{Code: "23503", Message: "pq: insert or update on table node_salt_minion_bindings violates foreign key constraint " + e03SaltCanary + " /private/salt_fixture.sql"},
			wantContains: "指定的 Salt 主控不存在或已被删除",
			wantSQLState: "sqlstate=23503",
		},
		{
			name:         "check-23514",
			err:          &pq.Error{Code: "23514", Message: "pq: check constraint " + e03SaltCanary + " /private/salt_fixture.sql"},
			wantContains: "不符合数据约束",
			wantSQLState: "sqlstate=23514",
		},
		{
			name:         "driver-plain",
			err:          errors.New("pq: SELECT " + e03SaltCanary + " FROM /private/salt_fixture.sql"),
			wantContains: "保存 Salt Minion 归属绑定失败",
		},
	} {
		t.Run("binding-db-"+tc.name, func(t *testing.T) {
			conn.err = tc.err
			conn.rows = nil
			reqID := "salt-binding-" + tc.name
			rec := doReq(http.MethodPut, "/bindings", validBindingBody, reqID)
			if rec.Code != http.StatusConflict {
				t.Fatalf("got %d want 409: %s", rec.Code, rec.Body.String())
			}
			if rec.Header().Get(httpx.RequestIDHeader) != reqID {
				t.Fatalf("request id mismatch: %q", rec.Header().Get(httpx.RequestIDHeader))
			}
			var env httpx.ErrorEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode error envelope: %v", err)
			}
			if env.Error.Code != httpx.ErrCodeConflict || !hasChineseRune(env.Error.Message) || !strings.Contains(env.Error.Message, tc.wantContains) {
				t.Fatalf("unexpected error envelope: %+v", env)
			}
			if !strings.Contains(logBuf.String(), "id="+reqID) {
				t.Fatalf("missing correlated request id in log: %s", logBuf.String())
			}
			if tc.wantSQLState != "" && !strings.Contains(logBuf.String(), tc.wantSQLState) {
				t.Fatalf("missing %s in log: %s", tc.wantSQLState, logBuf.String())
			}
			assertNoSaltLeaks(t, tc.name, rec.Body.String(), logBuf.String(), fmt.Sprint(rec.Header()))
		})
	}

	// 8. Normal PUT /bindings succeeds with 200 and returns bindingVersion.
	t.Run("binding-normal-upsert", func(t *testing.T) {
		conn.err = nil
		conn.rows = []driver.Value{"00000000-0000-4000-8000-000000000001"}
		rec := doReq(http.MethodPut, "/bindings", validBindingBody, "salt-binding-ok")
		if rec.Code != http.StatusOK {
			t.Fatalf("got %d want 200: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"bindingVersion":"00000000-0000-4000-8000-000000000001"`) {
			t.Fatalf("unexpected binding response: %s", rec.Body.String())
		}
	})

	// 9. OpenEnvDB failure in same handlers returns 500 with matching requestId and zero leakage.
	t.Run("open-env-db-500", func(t *testing.T) {
		openErr = errors.New("pq: SELECT " + e03SaltCanary + " FROM /private/salt_fixture.sql")
		t.Cleanup(func() { openErr = nil })
		for _, tc := range []struct {
			method, path, body, reqID string
		}{
			{http.MethodPost, "/masters", validMasterBody, "salt-open-500-m"},
			{http.MethodPut, "/bindings", validBindingBody, "salt-open-500-b"},
		} {
			rec := doReq(tc.method, tc.path, tc.body, tc.reqID)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("%s %s got %d want 500: %s", tc.method, tc.path, rec.Code, rec.Body.String())
			}
			var env struct {
				Error struct {
					Code    string `json:"code"`
					Message string `json:"message"`
					Details struct {
						RequestID string `json:"requestId"`
					} `json:"details"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode 500 envelope: %v", err)
			}
			if env.Error.Code != httpx.ErrCodeInternal || env.Error.Details.RequestID != tc.reqID || rec.Header().Get(httpx.RequestIDHeader) != tc.reqID {
				t.Fatalf("unexpected 500 envelope/header: %+v hdr=%q", env, rec.Header().Get(httpx.RequestIDHeader))
			}
			assertNoSaltLeaks(t, tc.reqID, rec.Body.String(), logBuf.String(), fmt.Sprint(rec.Header()))
		}
	})
}

func TestSaltAPIConstraintFaultsAndNormalPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	envID := h.EnvID
	mastersURL := fmt.Sprintf("/api/v1/environments/%s/salt/masters", envID)
	bindingsURL := fmt.Sprintf("/api/v1/environments/%s/salt/bindings", envID)

	// 1. Outbound metadata rejection returns 422 VALIDATION_FAILED on field endpoint with zero internal leak.
	metaResp := h.DoRaw(http.MethodPost, mastersURL, map[string]any{
		"endpoint": "http://user:" + e03SaltURLCred + "@169.254.169.254:8000",
		"address":  "169.254.169.254",
		"username": "saltapi",
		"password": e03SaltSecret,
	}, map[string]string{httpx.RequestIDHeader: "pg-salt-outbound-1"})
	metaBody, _ := io.ReadAll(metaResp.Body)
	_ = metaResp.Body.Close()
	if metaResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("metadata outbound got %d want 422: %s", metaResp.StatusCode, metaBody)
	}
	if !strings.Contains(string(metaBody), `"field":"endpoint"`) || !strings.Contains(string(metaBody), "Salt 主控地址未通过出站安全校验") {
		t.Fatalf("unexpected outbound 422 body: %s", metaBody)
	}
	assertNoSaltLeaks(t, "pg-outbound", string(metaBody), "", fmt.Sprint(metaResp.Header), "salt-master", "169.254.169.254")

	// 2. Normal create master succeeds (201).
	var master struct {
		ID int64 `json:"id"`
	}
	h.API(http.MethodPost, mastersURL, map[string]any{
		"endpoint": "https://127.0.0.1:8000",
		"address":  "127.0.0.1",
		"username": "saltadmin",
		"password": e03SaltSecret,
	}, http.StatusCreated, &master)
	if master.ID <= 0 {
		t.Fatalf("expected positive master id, got %+v", master)
	}

	// 3. Duplicate (endpoint, address) triggers real PG 23505 -> 409 CONFLICT fixed Chinese, no pq/constraint leak.
	dupMasterResp := h.DoRaw(http.MethodPost, mastersURL, map[string]any{
		"endpoint": "https://127.0.0.1:8000",
		"address":  "127.0.0.1",
		"username": "saltadmin",
		"password": e03SaltSecret,
	}, map[string]string{httpx.RequestIDHeader: "pg-salt-dup-master"})
	dupMasterBody, _ := io.ReadAll(dupMasterResp.Body)
	_ = dupMasterResp.Body.Close()
	if dupMasterResp.StatusCode != http.StatusConflict || dupMasterResp.Header.Get(httpx.RequestIDHeader) != "pg-salt-dup-master" {
		t.Fatalf("dup master got %d hdr=%q body=%s", dupMasterResp.StatusCode, dupMasterResp.Header.Get(httpx.RequestIDHeader), dupMasterBody)
	}
	if !strings.Contains(string(dupMasterBody), "登记 Salt 主控失败，该主控地址已存在") {
		t.Fatalf("unexpected dup master body: %s", dupMasterBody)
	}
	assertNoSaltLeaks(t, "pg-dup-master", string(dupMasterBody), "", fmt.Sprint(dupMasterResp.Header))

	// 4. Nonexistent masterId is rejected before the binding write -> 409 CONFLICT fixed Chinese, no pq/FK leak.
	fkResp := h.DoRaw(http.MethodPut, bindingsURL, map[string]any{
		"assetId":  "asset-fk-1",
		"hostName": "host-fk-1",
		"hostIp":   "192.0.2.31",
		"masterId": 999999,
		"minionId": "minion-fk-1",
	}, map[string]string{httpx.RequestIDHeader: "pg-salt-fk-binding"})
	fkBody, _ := io.ReadAll(fkResp.Body)
	_ = fkResp.Body.Close()
	if fkResp.StatusCode != http.StatusConflict || fkResp.Header.Get(httpx.RequestIDHeader) != "pg-salt-fk-binding" {
		t.Fatalf("fk binding got %d hdr=%q body=%s", fkResp.StatusCode, fkResp.Header.Get(httpx.RequestIDHeader), fkBody)
	}
	if !strings.Contains(string(fkBody), "指定的 Salt 主控不存在或已被删除") {
		t.Fatalf("unexpected fk binding body: %s", fkBody)
	}
	assertNoSaltLeaks(t, "pg-fk-binding", string(fkBody), "", fmt.Sprint(fkResp.Header))

	// 5. Normal binding upsert succeeds (200), then conflicting minionId on another asset triggers real PG 23505 -> 409 fixed Chinese.
	h.API(http.MethodPut, bindingsURL, map[string]any{
		"assetId":  createSaltAsset(t, h, "host-bind-1", "192.0.2.32"),
		"hostName": "host-bind-1",
		"hostIp":   "192.0.2.32",
		"masterId": master.ID,
		"minionId": "minion-shared",
	}, http.StatusOK, nil)

	dupBindResp := h.DoRaw(http.MethodPut, bindingsURL, map[string]any{
		"assetId":  createSaltAsset(t, h, "host-bind-2", "192.0.2.33"),
		"hostName": "host-bind-2",
		"hostIp":   "192.0.2.33",
		"masterId": master.ID,
		"minionId": "minion-shared",
	}, map[string]string{httpx.RequestIDHeader: "pg-salt-dup-binding"})
	dupBindBody, _ := io.ReadAll(dupBindResp.Body)
	_ = dupBindResp.Body.Close()
	if dupBindResp.StatusCode != http.StatusConflict || dupBindResp.Header.Get(httpx.RequestIDHeader) != "pg-salt-dup-binding" {
		t.Fatalf("dup binding got %d hdr=%q body=%s", dupBindResp.StatusCode, dupBindResp.Header.Get(httpx.RequestIDHeader), dupBindBody)
	}
	if !strings.Contains(string(dupBindBody), "该 Minion 标识已绑定当前环境的其他主机") {
		t.Fatalf("unexpected dup binding body: %s", dupBindBody)
	}
	assertNoSaltLeaks(t, "pg-dup-binding", string(dupBindBody), "", fmt.Sprint(dupBindResp.Header))
}
