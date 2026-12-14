package audit_test

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
)

func TestE02RequestContext(t *testing.T) {
	const header = "X-Request-Id"
	fallback := regexp.MustCompile(`^req_[0-9a-f]{24}$`)
	for _, tc := range []struct {
		name  string
		input http.Header
		want  string
	}{
		{"missing", nil, ""},
		{"normal", http.Header{header: {"Trace-7.a_2"}}, "Trace-7.a_2"},
		{"case-insensitive", http.Header{"x-request-id": {"trace"}}, "trace"},
		{"maximum", http.Header{header: {strings.Repeat("Q", 128)}}, strings.Repeat("Q", 128)},
		{"oversize", http.Header{header: {strings.Repeat("X", 129)}}, ""},
		{"empty", http.Header{header: {""}}, ""},
		{"whitespace", http.Header{header: {"  "}}, ""},
		{"unsafe", http.Header{header: {"x;SYNTHETIC_PRIVATE"}}, ""},
		{"control", http.Header{header: {"good\r\nSYNTHETIC_PRIVATE"}}, ""},
		{"nonascii", http.Header{header: {"标识"}}, ""},
		{"multi", http.Header{header: {"same", "same"}}, ""},
		{"aliases", http.Header{header: {"one"}, "X-Request-ID": {"two"}}, ""},
		{"comma", http.Header{header: {"one,two"}}, ""},
		{"pat", http.Header{header: {"hiops_pat_SYNTHETIC_PRIVATE"}}, ""},
		{"service", http.Header{header: {"hiops_sa_SYNTHETIC_PRIVATE"}}, ""},
		{"jwt", http.Header{header: {"eyJheader.SYNTHETIC_PRIVATE.example"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/api/v1/sample", nil)
			req.Header = tc.input
			req.RemoteAddr = "192.0.2.1:3210"
			w := httptest.NewRecorder()
			var meta audit.RequestMeta
			audit.RequestContextMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				meta = audit.RequestMetaFromContext(r.Context())
				httpx.FailField(w, "name", "请填写名称")
			})).ServeHTTP(w, req)
			got := w.Result().Header.Values(header)
			if len(got) != 1 || meta.SourceIP != "192.0.2.1" || meta.RequestID != got[0] || tc.want == "" && !fallback.MatchString(got[0]) || tc.want != "" && got[0] != tc.want {
				t.Fatal("wrong request identity or source")
			}
			if w.Code != 422 || strings.Contains(w.Body.String(), "requestId") || !strings.Contains(w.Body.String(), `"field":"name"`) {
				t.Fatal("validation response changed")
			}
			if audit.RequestMetaFromContext(req.Context()).RequestID != "" {
				t.Fatal("input context mutated")
			}
		})
	}
}

func TestE02AuditAndFailurePostgres(t *testing.T) {
	db := testkit.Postgres(t)
	if _, err := db.Exec(`CREATE FUNCTION deny_frozen_overwrite() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'immutable'; END $$;` + audit.UnifiedAuditSchema); err != nil {
		t.Fatal("cannot prepare synthetic audit tables")
	}
	if err := audit.RefreshPartitionState(t.Context(), db); err != nil {
		t.Fatal("cannot initialize audit state")
	}
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(httpx.NewLiveSensitiveLogWriter(&out))
	t.Cleanup(func() { log.SetOutput(old) })
	fallback := regexp.MustCompile(`^req_[0-9a-f]{24}$`)
	for _, tc := range []struct {
		name, input string
		replace     bool
	}{
		{"unsafe", "invalid SYNTHETIC_PRIVATE", true},
		{"lower-dot", "eyJdemo.01", true},
		{"upper-dot", "EYJdemo.01", true},
		{"upper-two", "EYJdemo.01.examples", true},
		{"two-dots", "eyJdemo.01.examples", true},
		{"no-dot", "EYJdemo01", false},
		{"embedded", "trace.eyJdemo.01", false},
		{"ordinary", "Trace-7.a_2", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out.Reset()
			var metaID string
			handler := audit.RequestContextMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx := r.Context()
				metaID = audit.RequestMetaFromContext(ctx).RequestID
				ev := audit.Event{Action: "sample.failure", Outcome: "failure", ActorID: "tester", ResourceType: "sample", ResourceID: tc.name}
				if err := audit.RecordPlatform(ctx, db, ev); err != nil {
					t.Fatal("platform event not recorded")
				}
				ev.ProjectID = "fixture"
				if err := audit.RecordEnv(ctx, db, ev); err != nil {
					t.Fatal("environment event not recorded")
				}
				var n int
				err := db.QueryRowContext(ctx, `SELECT 'SYNTHETIC_DATABASE'::int`).Scan(&n)
				if err == nil {
					t.Fatal("expected synthetic database failure")
				}
				httpx.InternalError(w, err)
			}))
			req := httptest.NewRequest("GET", "/api/v1/sample?value=SYNTHETIC_PRIVATE", nil)
			req.Header.Set("X-Request-Id", tc.input)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			ids := rec.Result().Header.Values("X-Request-Id")
			if rec.Code != 500 || len(ids) != 1 {
				t.Fatal("expected one request ID header on HTTP 500")
			}
			id := ids[0]
			var env httpx.ErrorEnvelope
			if id == "" || id != metaID || json.Unmarshal(rec.Body.Bytes(), &env) != nil || env.Error.Code != httpx.ErrCodeInternal || env.Error.Details["requestId"] != id || strings.Count(out.String(), "request failed id="+id+":") != 1 {
				t.Fatal("response, context and service log disagree")
			}
			var platformID, environmentID string
			if err := db.QueryRow(`SELECT
 (SELECT request_id FROM audit_platform_logs WHERE resource_id=$1),
 (SELECT request_id FROM audit_env_events WHERE resource_id=$1)`, tc.name).Scan(&platformID, &environmentID); err != nil || platformID != id || environmentID != id {
				t.Fatal("written audit IDs disagree with error response")
			}
			all := out.String() + rec.Body.String() + id + platformID + environmentID
			if strings.Contains(all, "SYNTHETIC_") {
				t.Fatal("unsafe failure diagnostics")
			}
			if tc.replace {
				if !fallback.MatchString(id) || strings.Contains(all, tc.input) {
					t.Fatal("unsafe ID was not fully replaced")
				}
				if !strings.Contains(env.Error.Message, "（编号 "+id[4:12]+"）") {
					t.Fatal("message does not display the new short ID")
				}
			} else if id != tc.input {
				t.Fatal("valid ID was replaced")
			}
			t.Logf("HTTP=500 headerCount=1 fullIDMatches=true auditBoth=true replaced=%t", tc.replace)
		})
	}
}
