package host_test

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
	"time"
	"unicode"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/host"
	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

const e03HostCanary = "SYNTHETIC_HOST_FAULT_E03"

type e03HostConn struct {
	mu                sync.Mutex
	findMatchCalls    int
	raceSecondMatch   bool
	persistErr        error
	usageInsertErr    error
	usageReturnErr    error
	controlQueryError error
}

type e03HostRows struct {
	values []driver.Value
}

func (r *e03HostRows) Columns() []string { return make([]string, len(r.values)) }
func (*e03HostRows) Close() error        { return nil }
func (r *e03HostRows) Next(dst []driver.Value) error {
	if r.values == nil {
		return io.EOF
	}
	copy(dst, r.values)
	r.values = nil
	return nil
}

func (c *e03HostConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (*e03HostConn) Driver() driver.Driver                          { return nil }
func (*e03HostConn) Close() error                                   { return nil }
func (*e03HostConn) Prepare(string) (driver.Stmt, error)            { return nil, errors.New("unused") }
func (c *e03HostConn) Begin() (driver.Tx, error)                    { return c, nil }
func (c *e03HostConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return c, nil
}
func (*e03HostConn) Commit() error   { return nil }
func (*e03HostConn) Rollback() error { return nil }

func (c *e03HostConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if strings.Contains(query, "INSERT INTO cmdb_instances") && c.persistErr != nil {
		return nil, c.persistErr
	}
	return driver.RowsAffected(1), nil
}

func (c *e03HostConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case strings.Contains(query, "pg_advisory_xact_lock"):
		return &e03HostRows{values: []driver.Value{nil}}, nil
	case strings.Contains(query, "SELECT u.is_admin"), strings.Contains(query, "FROM iam_sessions"):
		return &e03HostRows{values: []driver.Value{true}}, nil
	case strings.Contains(query, "to_regclass"), strings.Contains(query, "SELECT EXISTS(SELECT 1 FROM approval_resource_requests"):
		return &e03HostRows{values: []driver.Value{false}}, nil
	case strings.Contains(query, "FROM cmdb_instances") && strings.Contains(query, "host_name"):
		c.findMatchCalls++
		if c.raceSecondMatch && c.findMatchCalls == 2 {
			return &e03HostRows{values: []driver.Value{[]byte(`{"id":"dup-1","appid":"app-demo","host_name":"web-01","host_innerip":"192.0.2.20"}`)}}, nil
		}
		return &e03HostRows{}, nil
	case strings.Contains(query, "FROM cmdb_instances") && strings.Contains(query, "id="):
		return &e03HostRows{values: []driver.Value{[]byte(`{"id":"host-1","appid":"app-demo","host_name":"web-01","host_innerip":"192.0.2.20","lifecycle_status":"active"}`)}}, nil
	case strings.Contains(query, "FROM cmdb_region_rules"):
		return &e03HostRows{}, nil
	case strings.Contains(query, "INSERT INTO approval_resource_requests"):
		if c.usageInsertErr != nil {
			return nil, c.usageInsertErr
		}
		now := time.Now().UTC()
		return &e03HostRows{values: []driver.Value{"req-1", "host-1", "web-01", "u-op", "测试用途", "assigned", int64(1), "测试用途", now, now}}, nil
	case strings.Contains(query, "UPDATE approval_resource_requests"):
		if c.usageReturnErr != nil {
			return nil, c.usageReturnErr
		}
		now := time.Now().UTC()
		return &e03HostRows{values: []driver.Value{"req-1", "host-1", "web-01", "u-op", "测试用途", "returned", int64(2), "归还主机使用登记", now, now}}, nil
	case strings.Contains(query, "FROM node_agents"), strings.Contains(query, "FROM node_salt_minion_bindings"), strings.Contains(query, "FROM approval_resource_requests"):
		if c.controlQueryError != nil {
			return nil, c.controlQueryError
		}
		return &e03HostRows{}, nil
	default:
		return &e03HostRows{}, nil
	}
}

func assertNoHostFaultLeaks(t *testing.T, label, body, logs, headers string) {
	t.Helper()
	combined := body + "\n" + logs + "\n" + headers
	for _, marker := range []string{
		e03HostCanary,
		"pq:",
		"SELECT ",
		"INSERT ",
		"/private/",
		"host_fixture.sql",
		"cmdb_instances",
		"approval_resource_requests",
		"duplicate key",
		"foreign key",
		"violates",
		"The host(host_name or host_innerip) already exists!",
	} {
		if strings.Contains(combined, marker) {
			t.Fatalf("%s: leaked marker %q\nbody=%s\nlogs=%s", label, marker, body, logs)
		}
	}
}

func TestHostCreateSafeErrorsAndBusinessRejectionsSynthetic(t *testing.T) {
	var logBuf bytes.Buffer
	prevLog := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(prevLog) })

	conn := &e03HostConn{}
	db := sql.OpenDB(conn)
	defer db.Close()

	var authDenied bool
	cfg := &catalog.NativeConfig{
		DB:     db,
		Routes: httpx.NewRouteRegistry("", nil),
		ProjectAuth: func(w http.ResponseWriter, _ *http.Request, _ string) (httpx.Actor, bool) {
			if authDenied {
				httpx.Fail(w, http.StatusForbidden, "没有维护主机资产的权限")
				return httpx.Actor{}, false
			}
			return httpx.Actor{ID: "u-op", Name: "操作员", Username: "op", SubjectType: "user", IsAdmin: true}, true
		},
		OpenScopedAppDB: func(context.Context, string) (*sql.DB, string, error) {
			return db, "app-demo", nil
		},
	}
	mux := http.NewServeMux()
	host.RegisterHostAssetRoutes(cfg, mux)
	handler := audit.RequestContextMiddleware(mux)

	doReq := func(method, path, body, reqID string) *httptest.ResponseRecorder {
		t.Helper()
		logBuf.Reset()
		req := httptest.NewRequest(method, "/api/v1/environments/env-demo"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: "fixture"})
		req.Header.Set(httpx.RequestIDHeader, reqID)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	const validHostBody = `{"hostName":"web-01","address":"192.0.2.20","lifecycleStatus":"active"}`

	// 1. Permission check preserved.
	authDenied = true
	rec := doReq(http.MethodPost, "/hosts", validHostBody, "host-perm-001")
	if rec.Code != http.StatusForbidden || rec.Header().Get(httpx.RequestIDHeader) != "host-perm-001" {
		t.Fatalf("permission check failed: status=%d hdr=%q", rec.Code, rec.Header().Get(httpx.RequestIDHeader))
	}
	authDenied = false

	// 2. Concurrent duplicate caught inside SaveManagedHostWithSource -> mapped to Chinese 409, no English raw leak.
	t.Run("save-managed-host-duplicate-business-error", func(t *testing.T) {
		conn.findMatchCalls = 0
		conn.raceSecondMatch = true
		t.Cleanup(func() { conn.raceSecondMatch = false })
		rec := doReq(http.MethodPost, "/hosts", validHostBody, "host-race-dup")
		if rec.Code != http.StatusConflict {
			t.Fatalf("got %d want 409: %s", rec.Code, rec.Body.String())
		}
		var env httpx.ErrorEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode error envelope: %v", err)
		}
		if env.Error.Code != httpx.ErrCodeConflict || !strings.Contains(env.Error.Message, "主机名或 IP 地址在当前环境已存在") {
			t.Fatalf("unexpected envelope: %+v", env)
		}
		assertNoHostFaultLeaks(t, "save-managed-host-duplicate", rec.Body.String(), logBuf.String(), fmt.Sprint(rec.Header()))
	})

	// 3. PG constraint & driver faults during SaveManagedHostWithSource / Persist.
	for _, tc := range []struct {
		name         string
		err          error
		wantStatus   int
		wantCode     string
		wantContains string
		wantSQLState string
	}{
		{
			name:         "unique-23505",
			err:          &pq.Error{Code: "23505", Message: "pq: duplicate key cmdb_instances " + e03HostCanary + " /private/host_fixture.sql"},
			wantStatus:   http.StatusConflict,
			wantCode:     httpx.ErrCodeConflict,
			wantContains: "主机名或 IP 地址在当前环境已存在",
			wantSQLState: "sqlstate=23505",
		},
		{
			name:         "check-23514",
			err:          &pq.Error{Code: "23514", Message: "pq: check constraint cmdb_instances " + e03HostCanary + " /private/host_fixture.sql"},
			wantStatus:   http.StatusUnprocessableEntity,
			wantCode:     httpx.ErrCodeValidationFailed,
			wantContains: "主机引用的对象或输入参数无效",
			wantSQLState: "sqlstate=23514",
		},
		{
			name:         "fk-23503",
			err:          &pq.Error{Code: "23503", Message: "pq: foreign key cmdb_instances " + e03HostCanary + " /private/host_fixture.sql"},
			wantStatus:   http.StatusUnprocessableEntity,
			wantCode:     httpx.ErrCodeValidationFailed,
			wantContains: "主机引用的对象或输入参数无效",
			wantSQLState: "sqlstate=23503",
		},
		{
			name:         "driver-xx000",
			err:          &pq.Error{Code: "XX000", Message: "pq: INSERT " + e03HostCanary + " /private/host_fixture.sql"},
			wantStatus:   http.StatusInternalServerError,
			wantCode:     httpx.ErrCodeInternal,
			wantContains: "操作未完成",
		},
		{
			name:         "plain-driver-err",
			err:          errors.New("pq: SELECT " + e03HostCanary + " FROM /private/host_fixture.sql"),
			wantStatus:   http.StatusInternalServerError,
			wantCode:     httpx.ErrCodeInternal,
			wantContains: "操作未完成",
		},
	} {
		t.Run("create-host-"+tc.name, func(t *testing.T) {
			conn.findMatchCalls = 0
			conn.persistErr = tc.err
			t.Cleanup(func() { conn.persistErr = nil })
			reqID := "host-create-" + tc.name
			rec := doReq(http.MethodPost, "/hosts", validHostBody, reqID)
			if rec.Code != tc.wantStatus {
				t.Fatalf("got %d want %d: %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if rec.Header().Get(httpx.RequestIDHeader) != reqID {
				t.Fatalf("request id header mismatch: %q", rec.Header().Get(httpx.RequestIDHeader))
			}
			var env httpx.ErrorEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode error envelope: %v", err)
			}
			if env.Error.Code != tc.wantCode || !strings.Contains(env.Error.Message, tc.wantContains) {
				t.Fatalf("unexpected error envelope: %+v", env)
			}
			if !strings.ContainsFunc(env.Error.Message, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
				t.Fatalf("expected Chinese message, got %q", env.Error.Message)
			}
			if tc.wantStatus == http.StatusInternalServerError {
				if env.Error.Details["requestId"] != reqID {
					t.Fatalf("expected details.requestId=%q, got %+v", reqID, env.Error.Details)
				}
			}
			if !strings.Contains(logBuf.String(), "id="+reqID) {
				t.Fatalf("missing correlated request id in log: %s", logBuf.String())
			}
			if tc.wantSQLState != "" && !strings.Contains(logBuf.String(), tc.wantSQLState) {
				t.Fatalf("missing %s in log: %s", tc.wantSQLState, logBuf.String())
			}
			assertNoHostFaultLeaks(t, tc.name, rec.Body.String(), logBuf.String(), fmt.Sprint(rec.Header()))
		})
	}

	// 4. Same-file usage register & return DB constraint/driver errors via catalog.InventoryError.
	t.Run("usage-register-and-return-db-faults", func(t *testing.T) {
		conn.usageInsertErr = &pq.Error{Code: "23505", Message: "pq: duplicate key approval_resource_requests " + e03HostCanary + " /private/host_fixture.sql"}
		rec := doReq(http.MethodPost, "/hosts/host-1/requests", `{"purpose":"测试登记冲突"}`, "host-usage-23505")
		conn.usageInsertErr = nil
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "冲突") {
			t.Fatalf("usage 23505 got %d body=%s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(logBuf.String(), "id=host-usage-23505") {
			t.Fatalf("missing request id in log: %s", logBuf.String())
		}
		assertNoHostFaultLeaks(t, "usage-23505", rec.Body.String(), logBuf.String(), fmt.Sprint(rec.Header()))

		conn.usageReturnErr = &pq.Error{Code: "XX000", Message: "pq: UPDATE approval_resource_requests " + e03HostCanary + " /private/host_fixture.sql"}
		rec = doReq(http.MethodPost, "/hosts/host-1/requests/req-1/return", `{}`, "host-return-xx000")
		conn.usageReturnErr = nil
		if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"requestId":"host-return-xx000"`) {
			t.Fatalf("return xx000 got %d body=%s", rec.Code, rec.Body.String())
		}
		assertNoHostFaultLeaks(t, "return-xx000", rec.Body.String(), logBuf.String(), fmt.Sprint(rec.Header()))
	})

	// 5. Normal POST /hosts succeeds with 201 Created.
	t.Run("create-host-normal", func(t *testing.T) {
		conn.findMatchCalls = 0
		conn.persistErr = nil
		rec := doReq(http.MethodPost, "/hosts", validHostBody, "host-create-ok")
		if rec.Code != http.StatusCreated {
			t.Fatalf("got %d want 201: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"hostName":"web-01"`) || !strings.Contains(rec.Body.String(), `"address":"192.0.2.20"`) {
			t.Fatalf("unexpected create response: %s", rec.Body.String())
		}
	})
}

func TestHostCreateNormalAndRejectedPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	hostsURL := fmt.Sprintf("/api/v1/environments/%s/hosts", h.EnvID)

	// Normal manual create succeeds (201).
	var created host.HostAssetView
	doHostJSON(t, h, http.MethodPost, hostsURL, map[string]any{
		"hostName": "e03-manual-01",
		"address":  "10.88.1.10",
	}, http.StatusCreated, &created)
	if created.ID == "" || created.HostName != "e03-manual-01" || created.Address != "10.88.1.10" {
		t.Fatalf("unexpected created host: %+v", created)
	}

	// Duplicate manual create returns 409 CONFLICT fixed Chinese without SQL/internal details.
	dupRaw := doHostJSON(t, h, http.MethodPost, hostsURL, map[string]any{
		"hostName": "e03-manual-01",
		"address":  "10.88.1.11",
	}, http.StatusConflict, nil)
	if !strings.Contains(string(dupRaw), "主机名或 IP 地址在当前环境已存在") {
		t.Fatalf("unexpected duplicate response: %s", dupRaw)
	}
	assertNoHostFaultLeaks(t, "pg-host-dup", string(dupRaw), "", "")

	// Invalid fields return 422 VALIDATION_FAILED with details.fields.
	badBody := `{"hostName":"bad host!","address":"not-ip"}`
	st, raw := doHostRawText(t, h, http.MethodPost, hostsURL, &badBody, true)
	assertHostValidationFields(t, "pg-host-invalid-fields", st, raw, []string{"hostName", "address"})
}
