package execution_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"hiops/internal/httpx"
)

func TestKernelProductionConfirmPostgres(t *testing.T) {
	for _, action := range []string{"create", "retry"} {
		for _, class := range []string{"production", "staging"} {
			t.Run(action+"/"+class, func(t *testing.T) {
				s, run := failedProbeRun(t)
				retrySQL(t, s, `UPDATE env_environments SET environment_class=$1 WHERE id='main'`, class)
				s.ProjectAuth = func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool) {
					return httpx.Actor{ID: "operator", Name: "operator"}, true
				}
				mux := http.NewServeMux()
				s.RegisterRoutes(mux)
				path := "/api/v1/environments/main/executions"
				body := map[string]any{}
				want := http.StatusOK
				if action == "create" {
					want = http.StatusAccepted
					body["kind"] = "template"
					body["name"] = "demo"
					body["serviceName"] = "cart"
					body["steps"] = []map[string]any{{"stepKey": "one", "executorType": "admissionProbe", "input": map[string]any{"hosts": []string{"node"}}}}
				} else {
					path += "/" + run.ID + "/actions/retry"
					body["stepId"] = "apply"
				}
				post := func(expect int) {
					t.Helper()
					raw, err := json.Marshal(body)
					if err != nil {
						t.Fatal(err)
					}
					req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, bytes.NewReader(raw))
					req.Header.Set("Content-Type", "application/json")
					w := httptest.NewRecorder()
					mux.ServeHTTP(w, req)
					if w.Code != expect {
						t.Fatalf("HTTP %d, want %d", w.Code, expect)
					}
					if expect == 422 {
						var response struct {
							Error httpx.ErrorBody `json:"error"`
						}
						if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.Error.Code != httpx.ErrCodeProductionConfirmRequired {
							t.Fatalf("confirmation code=%q error=%v", response.Error.Code, err)
						}
					}
					var runs, locks, audits int
					var original string
					if err := s.DB.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM exec_runs),
 (SELECT count(*) FROM exec_target_locks),(SELECT count(*) FROM audit_env_events WHERE action IN ('execution.create','execution.retry')),
 (SELECT status FROM exec_runs WHERE id=$1)`, run.ID).Scan(&runs, &locks, &audits, &original); err != nil {
						t.Fatal(err)
					}
					expectedRuns, expectedWrites, expectedStatus := 1, 0, "failed"
					if expect == want {
						expectedWrites = 1
						if action == "create" {
							expectedRuns = 2
						} else {
							expectedStatus = "running"
						}
					}
					if runs != expectedRuns || locks != expectedWrites || audits != expectedWrites || original != expectedStatus {
						t.Fatalf("runs=%d locks=%d audits=%d original=%s", runs, locks, audits, original)
					}
				}
				if class == "production" {
					post(422)
					body["confirmEnvironment"] = "其他环境"
					post(422)
					body["confirmEnvironment"] = "演练环境"
				}
				post(want)
			})
		}
	}
}
