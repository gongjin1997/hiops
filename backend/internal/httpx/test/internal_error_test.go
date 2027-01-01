package httpx_test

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
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lib/pq"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
)

const correlationHeader = "X-Request-Id"
const sampleID = "req_3f9c2a1e4d6b708192a3b4c5"

var generatedID = regexp.MustCompile(`^req_[0-9a-f]{24}$`)

// Keep failure diagnostics synthetic even when the implementation leaks.
// These tests own the standard logger only during non-parallel test cases.
func captureFailures(t *testing.T) *bytes.Buffer {
	t.Helper()
	dst := new(bytes.Buffer)
	previous := log.Writer()
	log.SetOutput(dst)
	t.Cleanup(func() { log.SetOutput(previous) })
	return dst
}

func checkFailure(t *testing.T, w *httptest.ResponseRecorder, records *bytes.Buffer, want, code string) string {
	t.Helper()
	result := w.Result()
	defer result.Body.Close()
	ids := result.Header.Values(correlationHeader)
	if result.StatusCode != 500 || result.Header.Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatal("wrong status or content type")
	}
	if len(ids) != 1 {
		t.Fatalf("request ID header count %d, want 1", len(ids))
	}
	id := ids[0]
	if want != "" && id != want || want == "" && !generatedID.MatchString(id) {
		t.Fatal("wrong request ID selection")
	}
	short := id
	if generatedID.MatchString(id) {
		short = id[4:]
	}
	if len(short) > 8 {
		short = short[:8]
	}
	var body httpx.ErrorEnvelope
	if json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error.Code != code || len(body.Error.Details) != 1 || body.Error.Details["requestId"] != id {
		t.Fatal("error code or request ID details mismatch")
	}
	if body.Error.Message != "操作未完成（编号 "+short+"），请稍后重试或把编号发给管理员" {
		t.Fatal("unexpected user message")
	}
	if strings.Count(records.String(), "request failed id="+id+":") != 1 || strings.Count(records.String(), "\n") != 1 {
		t.Fatal("expected one matching failure log")
	}
	for _, raw := range []string{records.String(), w.Body.String(), fmt.Sprint(result.Header)} {
		if strings.Contains(raw, "SYNTHETIC_PRIVATE") || strings.Contains(raw, "SYNTHETIC_DATABASE") {
			t.Fatal("private input was disclosed")
		}
	}
	return id
}

func TestE02InternalError(t *testing.T) {
	for _, tc := range []struct {
		name string
		ids  []string
		want string
	}{
		{"absent", nil, ""},
		{"example", []string{sampleID}, sampleID},
		{"short", []string{"T7"}, "T7"},
		{"external-prefix", []string{"req_TraceId1Route90000000000"}, "req_TraceId1Route90000000000"},
		{"mixed", []string{"abc.A-09_x"}, "abc.A-09_x"},
		{"limit", []string{strings.Repeat("a", 128)}, strings.Repeat("a", 128)},
		{"over-limit", []string{strings.Repeat("z", 129)}, ""},
		{"duplicate", []string{"legit", "duplicate"}, ""},
		{"injection", []string{"one\r\nSYNTHETIC_PRIVATE"}, ""},
		{"space", []string{"first second"}, ""},
		{"platform-token", []string{"hiops_pat_SYNTHETIC_PRIVATE"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dst := captureFailures(t)
			rec := httptest.NewRecorder()
			for _, v := range tc.ids {
				rec.Header().Add(correlationHeader, v)
			}
			httpx.InternalError(rec, errors.New("SYNTHETIC_DATABASE\nSYNTHETIC_PRIVATE"))
			checkFailure(t, rec, dst, tc.want, httpx.ErrCodeInternal)
		})
	}
}

func TestReadErrorCanceledRequest(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, done := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer done()
	queryCanceled := fmt.Errorf("query: %w", &pq.Error{Code: "57014", Message: "SYNTHETIC_PRIVATE"})
	write := httpx.WriteFailure{Err: queryCanceled}
	if strings.Contains(write.Error(), "SYNTHETIC_PRIVATE") || !errors.Is(write, queryCanceled) {
		t.Fatal("write failure must hide the reason and keep the cause")
	}
	for _, tc := range []struct {
		name, method string
		ctx          context.Context
		err          error
		disconnected bool
	}{
		{"left page", "GET", canceled, fmt.Errorf("rows: %w", context.Canceled), true},
		{"query canceled during navigation", "GET", canceled, queryCanceled, true},
		{"write during refresh", "GET", canceled, fmt.Errorf("sync: %w", write), false},
		{"transaction rolled back during navigation", "GET", canceled, sql.ErrTxDone, true},
		{"pq discarded connection during navigation", "GET", canceled, driver.ErrBadConn, true},
		{"live request", "GET", t.Context(), context.Canceled, false},
		{"lost connection", "GET", t.Context(), driver.ErrBadConn, false},
		{"completed transaction", "GET", t.Context(), sql.ErrTxDone, false},
		{"timed out transaction", "GET", expired, sql.ErrTxDone, false},
		{"lost write connection", "POST", canceled, driver.ErrBadConn, false},
		{"database timeout", "GET", t.Context(), queryCanceled, false},
		{"request deadline", "GET", expired, queryCanceled, false},
		{"storage failure", "GET", canceled, &pq.Error{Code: "58030", Message: "SYNTHETIC_PRIVATE"}, false},
		{"mutation", "POST", canceled, context.Canceled, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dst := captureFailures(t)
			rec := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(tc.ctx, tc.method, "/api/v1/environments", nil)
			httpx.ReadError(rec, r, tc.err)
			if tc.disconnected {
				if rec.Body.Len() != 0 || rec.Header().Get(correlationHeader) != "" || dst.Len() != 0 {
					t.Fatal("disconnected reader generated an internal failure")
				}
				return
			}
			checkFailure(t, rec, dst, "", httpx.ErrCodeInternal)
		})
	}
}

func TestAgentPollError(t *testing.T) {
	left, cancel := context.WithCancel(t.Context())
	cancel()
	expired, done := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer done()
	for _, tc := range []struct {
		name   string
		ctx    context.Context
		err    error
		status int
	}{
		{"stopped", left, context.Canceled, 0},
		{"query stopped", left, &pq.Error{Code: "57014"}, 0},
		{"still polling", t.Context(), context.Canceled, 500},
		{"expired", expired, &pq.Error{Code: "57014"}, 500},
		{"storage", left, &pq.Error{Code: "58030"}, 500},
		{"denied", left, &httpx.ReleaseError{Status: 401, Message: "节点身份无效"}, 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureFailures(t)
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(tc.ctx, http.MethodPost, "/agent/v1/claim", nil)
			httpx.AgentPollError(rec, req, tc.err)
			switch tc.status {
			case 0:
				if logs.Len() != 0 || rec.Body.Len() != 0 || rec.Code >= 400 {
					t.Fatal("canceled poll reported failure")
				}
			case 500:
				checkFailure(t, rec, logs, "", httpx.ErrCodeInternal)
			default:
				if rec.Code != tc.status {
					t.Fatalf("HTTP %d, want %d", rec.Code, tc.status)
				}
			}
		})
	}
}

func TestE02EnvelopeCompatibility(t *testing.T) {
	records := captureFailures(t)
	for _, tc := range []struct {
		name  string
		code  string
		write func(http.ResponseWriter)
	}{
		{"nil", httpx.ErrCodeInternal, func(w http.ResponseWriter) { httpx.InternalError(w, nil) }},
		{"fallback", httpx.ErrCodeInternal, func(w http.ResponseWriter) { httpx.ChangeHTTP(w, errors.New("SYNTHETIC_DATABASE")) }},
		{"status", httpx.ErrCodeInternal, func(w http.ResponseWriter) { httpx.Fail(w, 500, "SYNTHETIC_PRIVATE") }},
		{"explicit", "CUSTOM_FAILURE", func(w http.ResponseWriter) {
			httpx.FailCode(w, 500, "CUSTOM_FAILURE", "SYNTHETIC_PRIVATE", map[string]any{"field": "SYNTHETIC_DATABASE", "requestId": "conflict"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records.Reset()
			rec := httptest.NewRecorder()
			rec.Header().Set(correlationHeader, "example-id")
			tc.write(rec)
			checkFailure(t, rec, records, "example-id", tc.code)
		})
	}
	records.Reset()
	for _, tc := range []struct {
		status    int
		code, msg string
		details   map[string]any
	}{
		{403, httpx.ErrCodeForbidden, "没有权限", nil},
		{409, "REVISION_CONFLICT", "请刷新", map[string]any{"revision": float64(4)}},
		{422, httpx.ErrCodeValidationFailed, "参数无效", map[string]any{"field": "name"}},
		{503, httpx.ErrCodeServiceUnavailable, "服务暂不可用", nil},
	} {
		rec := httptest.NewRecorder()
		httpx.FailCode(rec, tc.status, tc.code, tc.msg, tc.details)
		want, _ := json.Marshal(httpx.ErrorEnvelope{Error: httpx.ErrorBody{Code: tc.code, Message: tc.msg, Details: tc.details}})
		if rec.Code != tc.status || !bytes.Equal(bytes.TrimSpace(rec.Body.Bytes()), want) || rec.Header().Get(correlationHeader) != "" {
			t.Fatal("unrelated status or details changed")
		}
	}
	if records.Len() != 0 {
		t.Fatal("unexpected 500 log for another status")
	}
}

func TestE02ConcurrentIsolation(t *testing.T) {
	const n = 96
	records := captureFailures(t)
	handler := audit.RequestContextMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpx.InternalError(w, errors.New("SYNTHETIC_DATABASE"))
	}))
	var wg sync.WaitGroup
	replies := make([]*httptest.ResponseRecorder, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest("GET", "/api/v1/sample?value=SYNTHETIC_PRIVATE", nil)
			req.Header.Set("Authorization", "Bearer SYNTHETIC_PRIVATE")
			if i%3 == 0 {
				req.Header.Set(correlationHeader, fmt.Sprintf("case-%03d", i))
			}
			if i%3 == 1 {
				req.Header.Set(correlationHeader, "bad SYNTHETIC_PRIVATE")
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			replies[i] = rec
		}()
	}
	wg.Wait()
	logged := records.String()
	if strings.Count(logged, "\n") != n || strings.Contains(logged, "SYNTHETIC_") {
		t.Fatal("unsafe concurrent logging")
	}
	seen := map[string]bool{}
	for i, w := range replies {
		var env httpx.ErrorEnvelope
		id := w.Header().Get(correlationHeader)
		if w.Code != 500 || json.Unmarshal(w.Body.Bytes(), &env) != nil || env.Error.Details["requestId"] != id || seen[id] || strings.Count(logged, "request failed id="+id+":") != 1 {
			t.Fatal("lost or crossed request identity")
		}
		if i%3 == 0 && id != fmt.Sprintf("case-%03d", i) || i%3 != 0 && !generatedID.MatchString(id) {
			t.Fatal("wrong concurrent request identity")
		}
		seen[id] = true
	}
}

func TestE02BufferedResponsePostgres(t *testing.T) {
	db := testkit.Platform(t)
	for _, atomic := range []bool{false, true} {
		t.Run(fmt.Sprintf("atomic-%t", atomic), func(t *testing.T) {
			records := captureFailures(t)
			calls := 0
			var auditID string
			perform := func(w http.ResponseWriter, r *http.Request) {
				calls++
				auditID = audit.RequestMetaFromContext(r.Context()).RequestID
				if calls == 1 {
					httpx.InternalError(w, errors.New("SYNTHETIC_DATABASE"))
					return
				}
				httpx.WriteJSON(w, 202, map[string]bool{"accepted": true})
			}
			actor := func(*http.Request) string { return "fixture" }
			next := httpx.IdempotencyMiddleware(db, time.Hour, actor, perform)
			if atomic {
				next = httpx.AtomicIdempotency(db, actor, func(w http.ResponseWriter, r *http.Request, _ *sql.Tx) { perform(w, r) })
			}
			handler := audit.RequestContextMiddleware(next)
			post := func(id string) *httptest.ResponseRecorder {
				req := httptest.NewRequest("POST", "/api/v1/sample", strings.NewReader(`{"value":"SYNTHETIC_PRIVATE"}`))
				req.Header.Set(httpx.IdempotencyKeyHeader, fmt.Sprintf("case-%t", atomic))
				req.Header.Set(correlationHeader, id)
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				return rec
			}
			first := post(sampleID)
			if checkFailure(t, first, records, sampleID, httpx.ErrCodeInternal) != auditID {
				t.Fatal("audit context differs from buffered error")
			}
			for _, id := range []string{"retry", "replay"} {
				rec := post(id)
				if rec.Code != 202 || calls != 2 || len(rec.Header().Values(correlationHeader)) != 1 || rec.Header().Get(correlationHeader) != id {
					t.Fatal("cache affected status, identity or retry")
				}
			}
		})
	}
}

func TestE02WireSample(t *testing.T) {
	records := captureFailures(t)
	server := httptest.NewServer(audit.RequestContextMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpx.InternalError(w, errors.New("SYNTHETIC_DATABASE"))
	})))
	t.Cleanup(server.Close)
	req, err := http.NewRequest("GET", server.URL+"/api/v1/example?test=SYNTHETIC_PRIVATE", nil)
	if err != nil {
		t.Fatal("unable to construct local request")
	}
	req.Header.Set(correlationHeader, sampleID)
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal("local test request failed")
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	const expected = `{"error":{"code":"INTERNAL_ERROR","message":"操作未完成（编号 3f9c2a1e），请稍后重试或把编号发给管理员","details":{"requestId":"req_3f9c2a1e4d6b708192a3b4c5"}}}`
	if err != nil || res.StatusCode != 500 || len(res.Header.Values(correlationHeader)) != 1 || res.Header.Get(correlationHeader) != sampleID || string(bytes.TrimSpace(raw)) != expected {
		t.Fatal("wire sample mismatch")
	}
	server.Close() // Wait for the handler before inspecting the shared log.
	if !strings.Contains(records.String(), "request failed id="+sampleID+":") || strings.Contains(records.String(), "SYNTHETIC_") {
		t.Fatal("wire log mismatch")
	}
	t.Logf("verified HTTP 500 X-Request-Id=%s %s", sampleID, expected)
}
