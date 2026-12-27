package execution_test

import (
	"context"
	"encoding/json"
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
		{"header wins", "?afterSeq=2", "410", "failed", 205, 605, 605, false},
		{"query", "?afterSeq=1208", "", "succeeded", 604, 605, 605, false},
		{"current", "?afterSeq=1210", "", "cancelled", 605, 605, 605, false},
		{"snapshot", "?follow=false", "", "running", 0, 401, 401, true},
		{"transition", "", "", "succeeded", 0, 0, 605, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, count := countedExecution(t)
			s.ProjectAuth = func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool) {
				return httpx.Actor{ID: "viewer"}, true
			}
			s.DB.SetMaxOpenConns(1)
			status := tc.status
			if tc.appendOnFlush {
				status = execution.StatusRunning
			}
			retrySQL(t, s, "INSERT INTO exec_runs(id,env_id,kind,status) VALUES('r','test','template',$1)", status)
			// Global sequence numbers are not contiguous within one execution.
			seed := func(from, to int) {
				retrySQL(t, s, `INSERT INTO exec_events(seq,run_id,env_id,event_type,message)
 SELECT i*2,'r','test','target.progress',i::text FROM generate_series($1::int,$2::int) i`, from, to)
			}
			seed(1, tc.initial)
			retrySQL(t, s, "INSERT INTO exec_events(seq,run_id,env_id,event_type) VALUES (1211,'r','other','foreign')")
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			req := httptest.NewRequestWithContext(ctx, "GET", "/events"+tc.query, nil)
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
			s.ServeEventsSSE(w, req, "test", "r")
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
				if !ok || json.Unmarshal([]byte(raw), &ev) != nil || ev.Seq != int64(2*n) || ev.Message != strconv.Itoa(n) || ev.EnvID != "test" {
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
