package execution_test

import (
	"bytes"
	"context"
	"encoding/json"
	"hiops/internal/iam/perm"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"hiops/internal/execution"
	"hiops/internal/httpx"
)

type streamResponse struct {
	*httptest.ResponseRecorder
	afterHeader func()
}

func (w *streamResponse) Flush() {
	w.ResponseRecorder.Flush()
	if f := w.afterHeader; f != nil {
		w.afterHeader = nil
		f()
	}
}

func TestExecutionEventCatchupPostgres(t *testing.T) {
	for _, tc := range []struct {
		name, query, last, status string
		seen, initial, want       int
		appendOnFlush             bool
	}{
		{"terminal", "", "", "succeeded", 0, 605, 605, false},
		{"header wins", "?after=2", "410", "failed", 205, 605, 605, false},
		{"header zero", "?after=100", "0", "succeeded", 0, 2, 2, false},
		{"query", "?after=1208", "", "succeeded", 604, 605, 605, false},
		{"current", "?after=1210", "", "cancelled", 605, 605, 605, false},
		{"snapshot", "?follow=false", "", "running", 0, 401, 401, true},
		{"transition", "", "", "succeeded", 0, 0, 605, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, count := countedExecution(t)
			s.ProjectAuth = func(http.ResponseWriter, *http.Request, perm.Level) (httpx.Actor, bool) {
				return httpx.Actor{ID: "viewer"}, true
			}
			s.DB.SetMaxOpenConns(1)
			status := tc.status
			if tc.appendOnFlush {
				status = execution.StatusRunning
			}
			retrySQL(t, s, "INSERT INTO exec_runs(id,environment_id,kind,status) VALUES('r','main','template',$1)", status)
			// Global sequence numbers are not contiguous within one execution.
			seed := func(from, to int) {
				retrySQL(t, s, `INSERT INTO exec_events(seq,run_id,environment_id,event_type,message)
 SELECT i*2,'r','main','target.progress',i::text FROM generate_series($1::int,$2::int) i`, from, to)
			}
			seed(1, tc.initial)
			retrySQL(t, s, `INSERT INTO env_environments(id,name) VALUES ('other','其他环境');
 INSERT INTO exec_runs(id,environment_id,kind) VALUES ('remote','other','template');
 INSERT INTO exec_events(seq,run_id,environment_id,event_type) VALUES (1211,'remote','other','foreign')`)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			req := httptest.NewRequestWithContext(ctx, "GET", "/api/v1/environments/main/executions/r/events"+tc.query, nil)
			if tc.last != "" {
				req.Header.Set("Last-Event-ID", tc.last)
			}
			w := &streamResponse{ResponseRecorder: httptest.NewRecorder()}
			if tc.appendOnFlush {
				w.afterHeader = func() {
					seed(tc.initial+1, 605)
					retrySQL(t, s, "UPDATE exec_runs SET status='succeeded' WHERE id='r'")
				}
			}
			count.calls.Store(0)
			mux := http.NewServeMux()
			s.RegisterRoutes(mux)
			mux.ServeHTTP(w, req)
			if w.Code != 200 || !w.Flushed || ctx.Err() != nil {
				t.Fatalf("status=%d flush=%v err=%v", w.Code, w.Flushed, ctx.Err())
			}
			frames := strings.Split(strings.TrimSuffix(w.Body.String(), "\n\n"), "\n\n")
			if len(frames) != tc.want-tc.seen+1 {
				t.Fatalf("got %d frames, want %d events then stream.end", len(frames), tc.want-tc.seen)
			}
			for i, frame := range frames[:len(frames)-1] {
				n := i + tc.seen + 1
				prefix := "id: " + strconv.Itoa(2*n) + "\nevent: target.progress\ndata: "
				raw, ok := strings.CutPrefix(frame, prefix)
				var ev execution.Event
				if !ok || json.Unmarshal([]byte(raw), &ev) != nil || ev.Seq != int64(2*n) || ev.Message != strconv.Itoa(n) || ev.EnvID != "main" {
					t.Fatalf("wrong frame at event %d", n)
				}
			}
			last := frames[len(frames)-1]
			if !strings.HasPrefix(last, "id: "+strconv.Itoa(2*tc.want)+"\nevent: stream.end\n") || !strings.Contains(last, `"status":"`+tc.status+`"`) {
				t.Fatal("end marker did not match last delivered event and status")
			}
			if !tc.appendOnFlush && int(count.calls.Load()) > 1+(tc.want-tc.seen+199)/200 {
				t.Fatalf("loaded execution details or reread pages: %d queries", count.calls.Load())
			}
		})
	}
}

func TestKernelProductionConfirmPostgres(t *testing.T) {
	for _, action := range []string{"create", "retry"} {
		for _, class := range []string{"production", "staging"} {
			t.Run(action+"/"+class, func(t *testing.T) {
				s, run := failedProbeRun(t)
				retrySQL(t, s, `UPDATE env_environments SET environment_class=$1 WHERE id='main'`, class)
				s.ProjectAuth = func(http.ResponseWriter, *http.Request, perm.Level) (httpx.Actor, bool) {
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

func TestExecutionEventQueryPostgres(t *testing.T) {
	s, _ := countedExecution(t)
	s.ProjectAuth = func(http.ResponseWriter, *http.Request, perm.Level) (httpx.Actor, bool) {
		return httpx.Actor{ID: "viewer"}, true
	}
	retrySQL(t, s, "INSERT INTO exec_runs(id,environment_id,kind,status) VALUES('r','main','template','succeeded')")
	for _, tc := range []struct{ query, last string }{
		{"?after=-1", ""}, {"?afterSeq=1", ""}, {"?after=2&after=3", ""}, {"?after=1", "bad"}, {"?after=0", "-1"}, {"?follow=oops", ""},
	} {
		req := httptest.NewRequest("GET", "/api/v1/environments/main/executions/r/events"+tc.query, nil)
		if tc.last != "" {
			req.Header.Set("Last-Event-ID", tc.last)
		}
		w := httptest.NewRecorder()
		mux := http.NewServeMux()
		s.RegisterRoutes(mux)
		mux.ServeHTTP(w, req)
		if w.Code != 400 || w.Flushed || strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") {
			t.Errorf("无效续读条件 %v 未在写事件流前返回 400，状态 %d", tc, w.Code)
		}
	}
}
