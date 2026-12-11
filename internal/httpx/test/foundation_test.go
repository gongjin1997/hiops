package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestUnifiedErrorEnvelopeAndFailGate(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	httpx.Fail(rec, http.StatusNotFound, "资源不存在")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
	var env httpx.ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	if env.Error.Code != httpx.ErrCodeNotFound || env.Error.Message != "资源不存在" {
		t.Fatalf("unexpected envelope: %+v", env)
	}

	gateRec := httptest.NewRecorder()
	httpx.FailGate(gateRec, http.StatusConflict, "部署门控未满足", []httpx.GateViolation{
		{Gate: "precheck", Code: "DISK_LOW", Message: "磁盘剩余空间不足", Target: "host-01"},
	})
	if gateRec.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d", gateRec.Code)
	}
	var gateEnv httpx.ErrorEnvelope
	if err := json.Unmarshal(gateRec.Body.Bytes(), &gateEnv); err != nil {
		t.Fatalf("decode gate envelope: %v", err)
	}
	if gateEnv.Error.Code != httpx.ErrCodeGateUnsatisfied || gateEnv.Error.Details == nil {
		t.Fatalf("unexpected gate envelope: %+v", gateEnv)
	}
	violations, ok := gateEnv.Error.Details["violations"].([]any)
	if !ok || len(violations) != 1 {
		t.Fatalf("expected 1 violation in details, got %+v", gateEnv.Error.Details)
	}
}

func TestPaginationAndCursorParsing(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest("GET", "/api/v1/items?q=prod&sort=-updatedAt&page=3&pageSize=50&filter[status]=active&filter[env]=main", nil)
	rec := httptest.NewRecorder()
	p, ok := httpx.ReadPageParams(rec, req, 20, 200)
	if !ok {
		t.Fatalf("expected valid page params, got %d %s", rec.Code, rec.Body.String())
	}
	if p.Query != "prod" || p.Sort != "-updatedAt" || p.Page != 3 || p.PageSize != 50 || p.Offset() != 100 {
		t.Fatalf("unexpected page params: %+v", p)
	}
	if p.Filters["status"] != "active" || p.Filters["env"] != "main" {
		t.Fatalf("unexpected filters: %+v", p.Filters)
	}

	badRec := httptest.NewRecorder()
	badReq := httptest.NewRequest("GET", "/api/v1/items?pageSize=201", nil)
	if _, ok := httpx.ReadPageParams(badRec, badReq, 20, 200); ok || badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected pageSize=201 rejected with 400, got ok=%v code=%d", ok, badRec.Code)
	}

	token := httpx.EncodeCursor(map[string]any{"seq": 42, "id": "ev-42"})
	curReq := httptest.NewRequest("GET", "/api/v1/events?limit=100&before="+token, nil)
	curRec := httptest.NewRecorder()
	c, ok := httpx.ReadCursorParams(curRec, curReq, 20, 200)
	if !ok || c.Limit != 100 || c.Before != token {
		t.Fatalf("unexpected cursor params: %+v ok=%v", c, ok)
	}
	var decoded map[string]any
	if err := httpx.DecodeCursor(c.Before, &decoded); err != nil || decoded["id"] != "ev-42" {
		t.Fatalf("decode cursor failed: %v %+v", err, decoded)
	}

	badCurRec := httptest.NewRecorder()
	if _, ok := httpx.ReadCursorParams(badCurRec, httptest.NewRequest("GET", "/api/v1/events?limit=500", nil), 20, 200); ok || badCurRec.Code != http.StatusBadRequest {
		t.Fatalf("expected limit=500 rejected with 400, got ok=%v code=%d", ok, badCurRec.Code)
	}
}

func TestRateLimiterTokenBucket(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	rl := httpx.NewRateLimiter(1, 2).WithClock(func() time.Time { return now })
	handler := rl.Middleware(func(r *http.Request) string { return "actor-1" }, func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		handler(rec, httptest.NewRequest("GET", "/api/v1/test", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("burst request %d expected 200, got %d", i+1, rec.Code)
		}
	}
	rec3 := httptest.NewRecorder()
	handler(rec3, httptest.NewRequest("GET", "/api/v1/test", nil))
	if rec3.Code != http.StatusTooManyRequests || rec3.Header().Get("Retry-After") == "" {
		t.Fatalf("expected 429 with Retry-After, got %d %s", rec3.Code, rec3.Body.String())
	}
	var env httpx.ErrorEnvelope
	if err := json.Unmarshal(rec3.Body.Bytes(), &env); err != nil || env.Error.Code != httpx.ErrCodeRateLimited {
		t.Fatalf("expected RATE_LIMITED error code, got %+v", env)
	}

	now = now.Add(2 * time.Second)
	rec4 := httptest.NewRecorder()
	handler(rec4, httptest.NewRequest("GET", "/api/v1/test", nil))
	if rec4.Code != http.StatusOK {
		t.Fatalf("expected refilled request 200, got %d", rec4.Code)
	}
}

func TestSSEWriterAndLastEventID(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest("GET", "/api/v1/runs/1/events", nil)
	req.Header.Set("Last-Event-ID", "17")
	seq, err := httpx.LastEventSeq(req)
	if err != nil || seq != 17 {
		t.Fatalf("expected seq=17, got %d err=%v", seq, err)
	}

	rec := httptest.NewRecorder()
	sse, err := httpx.NewSSEWriter(rec)
	if err != nil {
		t.Fatalf("NewSSEWriter: %v", err)
	}
	if err := sse.SendEvent("18", "step.completed", map[string]any{"step": "deploy", "status": "succeeded"}); err != nil {
		t.Fatalf("SendEvent: %v", err)
	}
	if err := sse.Heartbeat(); err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("unexpected content-type: %q", ct)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "id: 18\n") || !strings.Contains(body, "event: step.completed\n") || !strings.Contains(body, ": heartbeat\n\n") {
		t.Fatalf("unexpected SSE frames: %q", body)
	}
}

func TestRouteRegistrationRequiresDeclaredPermission(t *testing.T) {
	t.Parallel()

	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected RegisterAPI without declared permission to panic")
		}
	}()
	mux := http.NewServeMux()
	reg := httpx.NewRouteRegistry("", nil)
	httpx.RegisterAPI(mux, reg, "", httpx.RouteSpec{
		Method:  "POST",
		Pattern: "/environments/{project}/unprotected",
		Scope:   httpx.ScopeEnvironment,
	}, func(w http.ResponseWriter, r *http.Request) {})
}

func TestIdempotencyMigrationThreeWayAndMiddlewarePostgres(t *testing.T) {
	// 1. Fresh install + idempotent replay + step upgrade with existing row (3-way migration test).
	db := testkit.Postgres(t)
	ctx := context.Background()

	apply := func(version int) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		err = store.ApplyMigrations(ctx, tx, []store.Migration{
			{Version: 144, Name: "pre", DDL: "CREATE TABLE IF NOT EXISTS dummy_pre(id text PRIMARY KEY);"},
			{Version: version, Name: "接口幂等键存储表", DDL: httpx.IdempotencySchema},
		})
		if err != nil {
			t.Fatalf("ApplyMigrations: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	// Step upgrade from 144 -> 145
	tx0, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx0, []store.Migration{
		{Version: 144, Name: "pre", DDL: "CREATE TABLE IF NOT EXISTS dummy_pre(id text PRIMARY KEY);"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx0.Commit(); err != nil {
		t.Fatal(err)
	}
	apply(145)
	// Idempotent DDL replay directly on migrated DB
	if _, err := db.ExecContext(ctx, httpx.IdempotencySchema); err != nil {
		t.Fatalf("idempotent replay failed: %v", err)
	}

	// 2. Middleware replay, conflict, required key, and 5xx non-caching behavior.
	var calls atomic.Int32
	failNext := atomic.Bool{}
	handler := httpx.IdempotencyMiddleware(db, time.Hour, true, func(r *http.Request) string {
		return "user-1"
	}, func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if failNext.Swap(false) {
			httpx.InternalError(w, context.DeadlineExceeded)
			return
		}
		httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"executionId": "exec-1", "attempt": n})
	})

	// Missing required key -> 400 IDEMPOTENCY_KEY_REQUIRED
	missingRec := httptest.NewRecorder()
	handler(missingRec, httptest.NewRequest("POST", "/api/v1/environments/main/executions", strings.NewReader(`{"a":1}`)))
	if missingRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when Idempotency-Key missing, got %d %s", missingRec.Code, missingRec.Body.String())
	}

	// First call -> 500 (must NOT be cached!)
	failNext.Store(true)
	reqFail := httptest.NewRequest("POST", "/api/v1/environments/main/executions", strings.NewReader(`{"a":1}`))
	reqFail.Header.Set(httpx.IdempotencyKeyHeader, "idem-key-01")
	recFail := httptest.NewRecorder()
	handler(recFail, reqFail)
	if recFail.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on transient failure, got %d", recFail.Code)
	}

	// Retry same key & body -> succeeds (202, attempt=2)
	req1 := httptest.NewRequest("POST", "/api/v1/environments/main/executions", strings.NewReader(`{"a":1}`))
	req1.Header.Set(httpx.IdempotencyKeyHeader, "idem-key-01")
	rec1 := httptest.NewRecorder()
	handler(rec1, req1)
	if rec1.Code != http.StatusAccepted {
		t.Fatalf("expected 202 on first success, got %d %s", rec1.Code, rec1.Body.String())
	}

	// Duplicate same key & same body -> replayed (202, Idempotency-Replayed=true, calls still 2!)
	req2 := httptest.NewRequest("POST", "/api/v1/environments/main/executions", strings.NewReader(`{"a":1}`))
	req2.Header.Set(httpx.IdempotencyKeyHeader, "idem-key-01")
	rec2 := httptest.NewRecorder()
	handler(rec2, req2)
	if rec2.Code != http.StatusAccepted || rec2.Header().Get(httpx.IdempotencyReplayedHeader) != "true" {
		t.Fatalf("expected replayed 202, got %d headers=%v body=%s", rec2.Code, rec2.Header(), rec2.Body.String())
	}
	if !bytes.Equal(rec1.Body.Bytes(), rec2.Body.Bytes()) || calls.Load() != 2 {
		t.Fatalf("expected identical cached body and calls=2, got calls=%d body1=%s body2=%s", calls.Load(), rec1.Body.String(), rec2.Body.String())
	}

	// Same key & DIFFERENT body -> 409 IDEMPOTENCY_CONFLICT
	req3 := httptest.NewRequest("POST", "/api/v1/environments/main/executions", strings.NewReader(`{"a":2}`))
	req3.Header.Set(httpx.IdempotencyKeyHeader, "idem-key-01")
	rec3 := httptest.NewRecorder()
	handler(rec3, req3)
	if rec3.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict on different body, got %d %s", rec3.Code, rec3.Body.String())
	}
	var env httpx.ErrorEnvelope
	if err := json.Unmarshal(rec3.Body.Bytes(), &env); err != nil || env.Error.Code != httpx.ErrCodeIdempotencyConflict {
		t.Fatalf("expected IDEMPOTENCY_CONFLICT code, got %+v", env)
	}

	// Purge expired keys works cleanly.
	if _, err := db.ExecContext(ctx, `UPDATE api_idempotency_keys SET expires_at = now() - interval '1 minute' WHERE idem_key='idem-key-01'`); err != nil {
		t.Fatal(err)
	}
	purged, err := httpx.PurgeExpiredIdempotencyKeys(ctx, db, 100)
	if err != nil || purged != 1 {
		t.Fatalf("expected 1 purged idempotency key, got %d err=%v", purged, err)
	}
}
