package flow_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/flow"
	"hiops/internal/httpx"
)

func TestFlowScheduleG05FieldErrorsContractOffline(t *testing.T) {
	mux := http.NewServeMux()
	svc := &flow.Service{
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool) {
			return httpx.Actor{ID: "synthetic-operator", Username: "op"}, true
		},
	}
	svc.RegisterSchedules(mux)

	cases := []struct {
		name       string
		body       string
		wantFields []string
	}{
		{
			name:       "missingNameTemplateRevision",
			body:       `{"name":"","templateId":"","revision":0,"kind":"daily","timezone":"Asia/Shanghai","localStart":"2026-12-20T09:00","missedPolicy":"skip"}`,
			wantFields: []string{"name", "templateId", "revision"},
		},
		{
			name:       "invalidMissedPolicy",
			body:       `{"name":"nightly","templateId":"tpl-1","revision":1,"kind":"daily","timezone":"Asia/Shanghai","localStart":"2026-12-20T09:00","missedPolicy":"bad"}`,
			wantFields: []string{"missedPolicy"},
		},
		{
			name:       "invalidKind",
			body:       `{"name":"nightly","templateId":"tpl-1","revision":1,"kind":"monthly","timezone":"Asia/Shanghai","localStart":"2026-12-20T09:00","missedPolicy":"skip"}`,
			wantFields: []string{"kind"},
		},
		{
			name:       "invalidTimezone",
			body:       `{"name":"nightly","templateId":"tpl-1","revision":1,"kind":"daily","timezone":"Invalid/Zone","localStart":"2026-12-20T09:00","missedPolicy":"skip"}`,
			wantFields: []string{"timezone"},
		},
		{
			name:       "invalidLocalStart",
			body:       `{"name":"nightly","templateId":"tpl-1","revision":1,"kind":"daily","timezone":"Asia/Shanghai","localStart":"bad-time","missedPolicy":"skip"}`,
			wantFields: []string{"localStart"},
		},
		{
			name:       "invalidBindingEmptyOverride",
			body:       `{"name":"nightly","templateId":"tpl-1","revision":1,"kind":"daily","timezone":"Asia/Shanghai","localStart":"2026-12-20T09:00","missedPolicy":"skip","bindings":{"deploy":{}}}`,
			wantFields: []string{"bindings"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/schedules", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("HTTP %d, want 400: %s", rec.Code, rec.Body.String())
			}
			var env struct {
				Error struct {
					Code    string `json:"code"`
					Details struct {
						Fields []httpx.FieldError `json:"fields"`
					} `json:"details"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatal(err)
			}
			if env.Error.Code != httpx.ErrCodeValidationFailed {
				t.Fatalf("code = %q, want %q", env.Error.Code, httpx.ErrCodeValidationFailed)
			}
			got := map[string]bool{}
			for _, f := range env.Error.Details.Fields {
				got[f.Field] = true
			}
			for _, wf := range tc.wantFields {
				if !got[wf] {
					t.Fatalf("missing field %q in %+v (body=%s)", wf, env.Error.Details.Fields, rec.Body.String())
				}
			}
		})
	}
}
