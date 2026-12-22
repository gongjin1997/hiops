package node_test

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

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/audit"
	"hiops/internal/cmdb/collect"
	"hiops/internal/httpx"
	"hiops/internal/node"
	"hiops/internal/release"
	"hiops/internal/testkit/sampleproduct"
)

const (
	e03AgentCanary = "SYNTHETIC_AGENT_FAULT_E03"
	e03AgentToken  = "agent-secret-token-e03"
)

type e03AgentDBConn struct {
	mu          sync.Mutex
	tokenHash   string
	scopedFault error
	controlErr  error
	isScoped    bool
}

type e03AgentRows struct {
	values []driver.Value
}

func (r *e03AgentRows) Columns() []string { return make([]string, len(r.values)) }
func (*e03AgentRows) Close() error        { return nil }
func (r *e03AgentRows) Next(dst []driver.Value) error {
	if r.values == nil {
		return io.EOF
	}
	copy(dst, r.values)
	r.values = nil
	return nil
}

func (c *e03AgentDBConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (*e03AgentDBConn) Driver() driver.Driver                          { return nil }
func (*e03AgentDBConn) Close() error                                   { return nil }
func (*e03AgentDBConn) Prepare(string) (driver.Stmt, error)            { return nil, errors.New("unused") }
func (c *e03AgentDBConn) Begin() (driver.Tx, error)                    { return c, nil }
func (c *e03AgentDBConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return c, nil
}
func (*e03AgentDBConn) Commit() error   { return nil }
func (*e03AgentDBConn) Rollback() error { return nil }

func (c *e03AgentDBConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.isScoped {
		if c.scopedFault != nil {
			return nil, c.scopedFault
		}
		return driver.RowsAffected(1), nil
	}
	if c.controlErr != nil && strings.Contains(query, "UPDATE node_agents") {
		return nil, c.controlErr
	}
	return driver.RowsAffected(1), nil
}

func (c *e03AgentDBConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.isScoped {
		if c.scopedFault != nil {
			return nil, c.scopedFault
		}
		if strings.Contains(query, "FROM cmdb_instances WHERE kind=$1 AND id=$2") {
			return &e03AgentRows{}, nil
		}
		if strings.Contains(query, "SELECT EXISTS(SELECT 1 FROM node_agents") {
			return &e03AgentRows{values: []driver.Value{false}}, nil
		}
		// Another writer holds the catalog lock: the report is accepted and the host waits for the next one.
		if strings.Contains(query, "pg_try_advisory_xact_lock") {
			return &e03AgentRows{values: []driver.Value{false}}, nil
		}
		return &e03AgentRows{}, nil
	}
	switch {
	case strings.Contains(query, "SELECT project_id,token_hash FROM node_agents"):
		return &e03AgentRows{values: []driver.Value{"env-demo", c.tokenHash}}, nil
	case strings.Contains(query, "SELECT environment,token_hash FROM node_agents"):
		return &e03AgentRows{values: []driver.Value{"staging", c.tokenHash}}, nil
	case strings.Contains(query, "SELECT name,coalesce(address,''),retired_at IS NOT NULL FROM node_agents"):
		return &e03AgentRows{values: []driver.Value{"host-01", "192.0.2.10", false}}, nil
	default:
		return &e03AgentRows{values: []driver.Value{int64(1)}}, nil
	}
}

func assertNoAgentLeaks(t *testing.T, label, body, logs, headers string) {
	t.Helper()
	combined := body + "\n" + logs + "\n" + headers
	for _, marker := range []string{
		e03AgentCanary,
		e03AgentToken,
		"pq:",
		"SELECT ",
		"INSERT ",
		"/private/",
		"agent_fixture.sql",
		"cmdb_inventory_snapshots",
	} {
		if strings.Contains(combined, marker) {
			t.Fatalf("%s: leaked marker %q\nbody=%s\nlogs=%s", label, marker, body, logs)
		}
	}
}

func TestRecordReleaseAgentInventorySafeErrorsSynthetic(t *testing.T) {
	var logBuf bytes.Buffer
	prevLog := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(prevLog) })

	tokenHash := release.ReleaseHash([]byte(e03AgentToken))
	controlConn := &e03AgentDBConn{tokenHash: tokenHash}
	scopedConn := &e03AgentDBConn{isScoped: true}
	controlDB := sql.OpenDB(controlConn)
	defer controlDB.Close()
	scopedDB := sql.OpenDB(scopedConn)
	defer scopedDB.Close()

	var openScopedErr error
	svc := &node.Service{
		DB:            controlDB,
		Release:       &release.Service{DB: controlDB},
		LegacyProject: func() string { return "legacy" },
		LegacyAppID:   func() string { return "legacy-app" },
		OpenScopedDB: func(context.Context, string) (*sql.DB, error) {
			if openScopedErr != nil {
				return nil, openScopedErr
			}
			return scopedDB, nil
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /agent/v1/inventory", svc.RecordReleaseAgentInventory)
	handler := audit.RequestContextMiddleware(mux)

	validPayload, _ := json.Marshal(agentproto.InventorySnapshot{
		Hostname:    "host-01",
		OS:          "linux",
		Arch:        "amd64",
		CPUCount:    4,
		MemoryBytes: 4096,
		DiskBytes:   8192,
	})

	doReq := func(body string, withAuth bool, reqID string) *httptest.ResponseRecorder {
		t.Helper()
		logBuf.Reset()
		req := httptest.NewRequest(http.MethodPost, "/agent/v1/inventory", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(httpx.RequestIDHeader, reqID)
		if withAuth {
			req.Header.Set("X-Node-ID", "node-1")
			req.Header.Set("Authorization", "Bearer "+e03AgentToken)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. Unauthorized request returns 401 and preserves auth boundary.
	t.Run("unauthorized", func(t *testing.T) {
		rec := doReq(string(validPayload), false, "agent-unauth-1")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("got %d want 401: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "节点身份无效") {
			t.Fatalf("unexpected 401 body: %s", rec.Body.String())
		}
	})

	// 2. Malformed/unknown-field JSON returns 400 with fixed Chinese message.
	t.Run("unknown-field-json", func(t *testing.T) {
		rec := doReq(`{"hostname":"host-01","unknown":1}`, true, "agent-bad-json-1")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), collect.InvalidInventoryMessage) {
			t.Fatalf("got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	// 3. Invalid inventory payload triggers collect.ErrInvalidInventory -> 400 fixed Chinese.
	t.Run("invalid-inventory", func(t *testing.T) {
		badPayload, _ := json.Marshal(agentproto.InventorySnapshot{
			Hostname: "host-01",
			OS:       "linux",
			Arch:     "amd64",
			CPUCount: 0,
		})
		rec := doReq(string(badPayload), true, "agent-invalid-1")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("got %d want 400: %s", rec.Code, rec.Body.String())
		}
		var env httpx.ErrorEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode error: %v", err)
		}
		if env.Error.Code != httpx.ErrCodeBadRequest || env.Error.Message != collect.InvalidInventoryMessage {
			t.Fatalf("unexpected 400 envelope: %+v", env)
		}
	})

	// 4. Wrapped collect.ErrInvalidInventory must NEVER leak outer context in 400 response or logs.
	t.Run("wrapped-invalid-inventory-no-leak", func(t *testing.T) {
		openScopedErr = fmt.Errorf("pq: SELECT %s FROM /private/agent_fixture.sql: %w", e03AgentCanary, collect.ErrInvalidInventory)
		t.Cleanup(func() { openScopedErr = nil })
		rec := doReq(string(validPayload), true, "agent-wrapped-400")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("got %d want 400: %s", rec.Code, rec.Body.String())
		}
		var env httpx.ErrorEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode error: %v", err)
		}
		if env.Error.Code != httpx.ErrCodeBadRequest || env.Error.Message != collect.InvalidInventoryMessage {
			t.Fatalf("expected fixed message %q, got %+v", collect.InvalidInventoryMessage, env)
		}
		assertNoAgentLeaks(t, "wrapped-invalid-inventory", rec.Body.String(), logBuf.String(), fmt.Sprint(rec.Header()))
	})

	// 5. DB constraint / driver errors on scoped storage return 500 with requestId and zero leakage.
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"pq-23505", &pq.Error{Code: "23505", Message: "pq: duplicate key cmdb_inventory_snapshots " + e03AgentCanary + " /private/agent_fixture.sql"}},
		{"pq-xx000", &pq.Error{Code: "XX000", Message: "pq: INSERT " + e03AgentCanary + " /private/agent_fixture.sql"}},
		{"plain-driver", errors.New("pq: SELECT " + e03AgentCanary + " FROM /private/agent_fixture.sql")},
	} {
		t.Run("scoped-db-"+tc.name, func(t *testing.T) {
			scopedConn.scopedFault = tc.err
			t.Cleanup(func() { scopedConn.scopedFault = nil })
			reqID := "agent-500-" + tc.name
			rec := doReq(string(validPayload), true, reqID)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("got %d want 500: %s", rec.Code, rec.Body.String())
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
			if env.Error.Code != httpx.ErrCodeInternal || env.Error.Details.RequestID != reqID || rec.Header().Get(httpx.RequestIDHeader) != reqID {
				t.Fatalf("unexpected 500 envelope/header: %+v hdr=%q", env, rec.Header().Get(httpx.RequestIDHeader))
			}
			if !strings.Contains(logBuf.String(), "id="+reqID) {
				t.Fatalf("missing request id in log: %s", logBuf.String())
			}
			assertNoAgentLeaks(t, tc.name, rec.Body.String(), logBuf.String(), fmt.Sprint(rec.Header()))
		})
	}

	// 6. Normal inventory report succeeds with 200 {"accepted":true}.
	t.Run("normal-accepted", func(t *testing.T) {
		rec := doReq(string(validPayload), true, "agent-ok-1")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"accepted":true`) {
			t.Fatalf("got %d body=%s", rec.Code, rec.Body.String())
		}
		assertNoAgentLeaks(t, "normal-accepted", rec.Body.String(), logBuf.String(), fmt.Sprint(rec.Header()))
	})
}

func TestRecordReleaseAgentInventoryNormalAndRejectedPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	const (
		nodeID = "node-e03-pg"
		token  = "tok-e03-pg-secret"
	)
	if _, err := h.DB.Exec(`INSERT INTO node_agents(id, project_id, name, address, environment, token_hash, last_seen)
VALUES($1, $2, 'e03-host-1', '192.0.2.55', 'staging', $3, now())`, nodeID, h.EnvID, release.ReleaseHash([]byte(token))); err != nil {
		t.Fatalf("seed node_agents: %v", err)
	}

	send := func(body, tok, reqID string) (int, string, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, h.HTTP.URL+"/agent/v1/inventory", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Node-ID", nodeID)
		req.Header.Set(httpx.RequestIDHeader, reqID)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := h.HTTP.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw), resp.Header.Get(httpx.RequestIDHeader)
	}

	// Unauthorized returns 401.
	st, body, _ := send(`{"hostname":"e03-host-1","os":"linux","arch":"amd64","cpuCount":2}`, "wrong-token", "pg-inv-unauth")
	if st != http.StatusUnauthorized || !strings.Contains(body, "节点身份无效") {
		t.Fatalf("wrong token got %d body=%s", st, body)
	}

	// Invalid inventory returns 400 fixed Chinese.
	st, body, hdr := send(`{"hostname":"e03-host-1","os":"linux","arch":"amd64","cpuCount":0}`, token, "pg-inv-invalid")
	if st != http.StatusBadRequest || hdr != "pg-inv-invalid" || !strings.Contains(body, collect.InvalidInventoryMessage) {
		t.Fatalf("invalid inventory got %d hdr=%q body=%s", st, hdr, body)
	}

	// Valid inventory succeeds (200) and persists snapshot.
	st, body, hdr = send(`{"hostname":"e03-host-1","os":"linux","arch":"amd64","cpuCount":4,"memoryBytes":8192,"diskBytes":16384}`, token, "pg-inv-ok")
	if st != http.StatusOK || hdr != "pg-inv-ok" || !strings.Contains(body, `"accepted":true`) {
		t.Fatalf("valid inventory got %d hdr=%q body=%s", st, hdr, body)
	}
	var count int
	if err := h.EnvDB().QueryRow(`SELECT count(*) FROM cmdb_inventory_snapshots WHERE node_id=$1`, nodeID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected 1 persisted inventory snapshot, count=%d err=%v", count, err)
	}
}
