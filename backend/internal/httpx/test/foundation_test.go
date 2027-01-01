package httpx_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/testkit"
)

func TestReadIdempotencyKey(t *testing.T) {
	for _, tc := range []struct {
		values   []string
		optional bool
		want     string
		valid    bool
	}{
		{nil, true, "", true}, {nil, false, "", false}, {[]string{"  a-1\t"}, false, "a-1", true},
		{[]string{"a", "b"}, true, "", false}, {[]string{" "}, true, "", false},
		{[]string{"a b"}, false, "", false}, {[]string{"发布"}, false, "", false},
		{[]string{strings.Repeat("a", 129)}, false, "", false},
	} {
		r := httptest.NewRequest("POST", "/", nil)
		for _, key := range tc.values {
			r.Header.Add(httpx.IdempotencyKeyHeader, key)
		}
		w := httptest.NewRecorder()
		key, ok := httpx.ReadIdempotencyKey(w, r, !tc.optional)
		if key != tc.want || ok != tc.valid || !ok && w.Code != 400 {
			t.Errorf("keys=%q got %q %v http=%d", tc.values, key, ok, w.Code)
		}
	}
}

func TestClientIPKey(t *testing.T) {
	t.Parallel()
	for addr, want := range map[string]string{
		" 192.0.2.5:4200 ": "192.0.2.5", "[2001:db8::5]:8443": "2001:db8::5",
		" 2001:db8::5 ": "2001:db8::5", " 192.0.2.5 ": "192.0.2.5",
		" :9090 ": ":9090", "": "",
	} {
		if got := httpx.ClientIPKey(&http.Request{RemoteAddr: addr}); got != want {
			t.Errorf("RemoteAddr %q: got %q, want %q", addr, got, want)
		}
	}
}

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

	req := httptest.NewRequest("GET", "/api/v1/items?q=prod&page=3&pageSize=50&filter[status]=active&filter[env]=main", nil)
	rec := httptest.NewRecorder()
	p, ok := httpx.ReadPageParams(rec, req, 20, "q", "filter[status]", "filter[env]")
	if !ok {
		t.Fatalf("expected valid page params, got %d %s", rec.Code, rec.Body.String())
	}
	if p.Query != "prod" || p.Page != 3 || p.PageSize != 50 || p.Offset() != 100 {
		t.Fatalf("unexpected page params: %+v", p)
	}
	if p.Values.Get("filter[status]") != "active" || p.Values.Get("filter[env]") != "main" {
		t.Fatalf("unexpected filters: %+v", p.Values)
	}

	badRec := httptest.NewRecorder()
	badReq := httptest.NewRequest("GET", "/api/v1/items?pageSize=201", nil)
	if _, ok := httpx.ReadPageParams(badRec, badReq, 20); ok || badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected pageSize=201 rejected with 400, got ok=%v code=%d", ok, badRec.Code)
	}

	token := httpx.EncodeCursor(map[string]any{"seq": 42, "id": "ev-42"})
	curReq := httptest.NewRequest("GET", "/api/v1/events?limit=100&before="+token, nil)
	curRec := httptest.NewRecorder()
	c, ok := httpx.ReadCursorParams(curRec, curReq, "before", 20, 200)
	if !ok || c.Limit != 100 || c.Cursor != token {
		t.Fatalf("unexpected cursor params: %+v ok=%v", c, ok)
	}
	var decoded map[string]any
	if err := httpx.DecodeCursor(c.Cursor, &decoded); err != nil || decoded["id"] != "ev-42" {
		t.Fatalf("decode cursor failed: %v %+v", err, decoded)
	}

	badCurRec := httptest.NewRecorder()
	if _, ok := httpx.ReadCursorParams(badCurRec, httptest.NewRequest("GET", "/api/v1/events?limit=500", nil), "before", 20, 200); ok || badCurRec.Code != http.StatusBadRequest {
		t.Fatalf("expected limit=500 rejected with 400, got ok=%v code=%d", ok, badCurRec.Code)
	}
}

func TestSSEWriterAndLastEventID(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest("GET", "/api/v1/runs/1/events", nil)
	req.Header.Set("Last-Event-ID", "17")
	rec := httptest.NewRecorder()
	seq, follow, ok := httpx.ReadEventQuery(rec, req, "follow")
	if !ok || !follow || seq != 17 {
		t.Fatalf("序号 %d，跟随 %t，有效 %t", seq, follow, ok)
	}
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
	reg := httpx.NewRouteRegistry(nil)
	httpx.RegisterAPI(mux, reg, httpx.RouteSpec{
		Method:  "POST",
		Pattern: "/environments/{environment}/unprotected",
		Scope:   httpx.ScopeEnvironment,
	}, func(w http.ResponseWriter, r *http.Request) {})
}

type transferRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (r *transferRecorder) SetWriteDeadline(at time.Time) error { r.deadline = at; return nil }

func TestIdempotencyMiddlewarePostgres(t *testing.T) {
	db := testkit.Platform(t)
	ctx := context.Background()

	// Middleware replay, conflict, missing key, and 5xx non-caching behavior.
	var calls atomic.Int32
	failNext := atomic.Bool{}
	handler := httpx.IdempotencyMiddleware(db, time.Hour, func(r *http.Request) string {
		return "user-1"
	}, func(w http.ResponseWriter, r *http.Request) {
		httpx.AllowLongTransfer(w)
		n := calls.Add(1)
		if failNext.Swap(false) {
			httpx.InternalError(w, context.DeadlineExceeded)
			return
		}
		httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"executionId": "exec-1", "attempt": n})
	})

	// Without a key the request simply runs; only the atomic form insists on one.
	noKey := func() *http.Request {
		return httptest.NewRequest("POST", "/api/v1/environments/main/executions", strings.NewReader(`{"a":1}`))
	}
	plainRec := httptest.NewRecorder()
	handler(plainRec, noKey())
	if plainRec.Code != http.StatusAccepted || calls.Swap(0) != 1 {
		t.Fatalf("request without Idempotency-Key: %d %s", plainRec.Code, plainRec.Body.String())
	}
	atomicRec := httptest.NewRecorder()
	httpx.AtomicIdempotency(db, func(*http.Request) string { return "user-1" }, func(http.ResponseWriter, *http.Request, *sql.Tx) {
		t.Error("ran without Idempotency-Key")
	})(atomicRec, noKey())
	if atomicRec.Code != http.StatusBadRequest || !strings.Contains(atomicRec.Body.String(), httpx.ErrCodeIdempotencyRequired) {
		t.Fatalf("expected 400 when Idempotency-Key missing, got %d %s", atomicRec.Code, atomicRec.Body.String())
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
	rec1 := &transferRecorder{ResponseRecorder: httptest.NewRecorder()}
	before := time.Now()
	handler(rec1, req1)
	if rec1.deadline.Before(before.Add(httpx.LongTransferTimeout)) {
		t.Fatalf("buffered transfer deadline=%s", rec1.deadline)
	}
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

func TestCandidateParams(t *testing.T) {
	for _, query := range []string{"before=next", "pageSize=1", "page=2", "other=1", "q=a&q=b", "q=%FF", "q=%ZZ", "cursor=%00", "cursor=one&cursor=two", "limit=201", "limit=0", "limit=20&limit=20", "cursor=" + strings.Repeat("a", 32769)} {
		rec := httptest.NewRecorder()
		if _, ok := httpx.ReadCandidateParams(rec, httptest.NewRequest("GET", "/items?"+query, nil), httpx.DefaultPageSize); ok || rec.Code != 400 {
			t.Errorf("未拒绝错误参数 %q", query[:min(len(query), 28)])
		}
	}
	rec := httptest.NewRecorder()
	p, ok := httpx.ReadCandidateParams(rec, httptest.NewRequest("GET", "/items?q=+查询+&limit=200&cursor=next", nil), httpx.DefaultPageSize)
	if !ok || p.Query != "查询" || p.Cursor != "next" || p.Limit != 200 {
		t.Fatalf("分页信息 %+v", p)
	}
	rec = httptest.NewRecorder()
	p, ok = httpx.ReadCandidateParams(rec, httptest.NewRequest("GET", "/items?product=+P+", nil), 50, "product")
	if !ok || p.Limit != 50 || p.Values.Get("product") != " P " {
		t.Fatalf("业务筛选项或默认条数错误 %+v", p)
	}
	rec = httptest.NewRecorder()
	if _, ok := httpx.ReadCursorParams(rec, httptest.NewRequest("GET", "/history?pageSize=20", nil), "before", 10, 100); ok || rec.Code != 400 {
		t.Fatal("游标列表不应接受页码列表的条数参数")
	}
}

func TestHistoryQueryRejectsAmbiguousPaging(t *testing.T) {
	for _, query := range []string{"cursor=x", "before=first&before=second", "limit=1&limit=2", "q=%zz", "q=%ff", "q=%00", "limit=2&page=3"} {
		rec := httptest.NewRecorder()
		if _, ok := httpx.ReadCursorParams(rec, httptest.NewRequest("GET", "/history?"+query, nil), "before", 20, 100); ok || rec.Code != http.StatusBadRequest {
			t.Errorf("accepted history query %s", query)
		}
	}
}

func TestNumberedPageQuery(t *testing.T) {
	for _, q := range []string{"limit=3", "pageSize=3&limit=4", "cursor=after", "before=older", "page=1&page=2", "pageSize=1&pageSize=1", "q=ok&q=other", "q=%zz", "q=%ff", "q=%00", "unknown=v", "filter[unused]=x"} {
		rec := httptest.NewRecorder()
		if _, ok := httpx.ReadPageParams(rec, httptest.NewRequest("GET", "/items?"+q, nil), 20, "q"); ok || rec.Code != 400 {
			t.Errorf("accepted query %s", q)
		}
	}
}

func TestEventQuery(t *testing.T) {
	for _, tc := range []struct {
		q      string
		ids    []string
		want   int64
		on, ok bool
	}{
		{"", nil, 0, false, true},
		{"?after=8&once=1", []string{"0"}, 0, true, true},
		{"?after=9223372036854775807&once=0", nil, 9223372036854775807, false, true},
		{"?after=9", []string{"4", "4"}, 0, false, false},
		{"?after=9", []string{"bad"}, 0, false, false},
		{"?after=%zz", nil, 0, false, false},
		{"?after=9223372036854775808", nil, 0, false, false},
		{"?once=0&once=1", nil, 0, false, false},
		{"?once=2", nil, 0, false, false},
	} {
		req := httptest.NewRequest("GET", "/events"+tc.q, nil)
		for _, id := range tc.ids {
			req.Header.Add("Last-Event-ID", id)
		}
		w := httptest.NewRecorder()
		got, on, ok := httpx.ReadEventQuery(w, req, "once")
		if got != tc.want || on != tc.on || ok != tc.ok || (!ok && w.Code != 400) || w.Flushed {
			t.Errorf("%+v 得到 %d %t %t HTTP %d", tc, got, on, ok, w.Code)
		}
	}
}
