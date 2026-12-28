package envapi_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lib/pq"

	"hiops/internal/envapi"
	"hiops/internal/httpx"
)

const canary = "SYNTHETIC_FAULT"

func TestFailKeepsCauseOutOfResponseAndLog(t *testing.T) {
	var logBuf bytes.Buffer
	prevLog := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(prevLog) })

	for _, tc := range []struct {
		name         string
		err          error
		wantStatus   int
		wantCode     string
		wantContains string
		wantLogID    bool
	}{
		{
			name:         "pq-23505",
			err:          &pq.Error{Code: "23505", Message: "pq: duplicate key " + canary + " /private/catalog.sql"},
			wantStatus:   http.StatusConflict,
			wantCode:     httpx.ErrCodeConflict,
			wantContains: "和已有的记录冲突，名称或标识可能重复",
			wantLogID:    true,
		},
		{
			name:         "pq-23503",
			err:          &pq.Error{Code: "23503", Message: "pq: foreign key " + canary + " /private/catalog.sql"},
			wantStatus:   http.StatusUnprocessableEntity,
			wantCode:     httpx.ErrCodeValidationFailed,
			wantContains: "输入无效：引用的对象不存在，或内容不符合要求",
			wantLogID:    true,
		},
		{
			name:         "pq-23514",
			err:          &pq.Error{Code: "23514", Message: "pq: check constraint " + canary + " /private/catalog.sql"},
			wantStatus:   http.StatusUnprocessableEntity,
			wantCode:     httpx.ErrCodeValidationFailed,
			wantContains: "输入无效：引用的对象不存在，或内容不符合要求",
			wantLogID:    true,
		},
		{
			name:         "wrapped-release-error",
			err:          fmt.Errorf("pq: %s /private/catalog.sql: %w", canary, httpx.ReleaseConflict("已退役主机不可变更")),
			wantStatus:   http.StatusConflict,
			wantCode:     httpx.ErrCodeConflict,
			wantContains: "已退役主机不可变更",
		},
		{
			name:         "not-found",
			err:          fmt.Errorf("pq: %s: %w", canary, sql.ErrNoRows),
			wantStatus:   http.StatusNotFound,
			wantCode:     httpx.ErrCodeNotFound,
			wantContains: "记录不存在",
		},
		{
			name:         "blocked",
			err:          envapi.Blocked{Gate: "topology", Code: "has_children", Message: "还有下级，不能删除"},
			wantStatus:   http.StatusConflict,
			wantCode:     httpx.ErrCodeGateUnsatisfied,
			wantContains: "还有下级，不能删除",
		},
		{
			name:         "driver-500",
			err:          &pq.Error{Code: "XX000", Message: "pq: SELECT " + canary + " /private/catalog.sql"},
			wantStatus:   http.StatusInternalServerError,
			wantCode:     httpx.ErrCodeInternal,
			wantContains: "操作未完成",
			wantLogID:    true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logBuf.Reset()
			rec := httptest.NewRecorder()
			reqID := "fail-" + tc.name
			rec.Header().Set(httpx.RequestIDHeader, reqID)
			envapi.Fail(rec, tc.err, "记录不存在")
			if rec.Code != tc.wantStatus {
				t.Fatalf("got %d want %d: %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			var env httpx.ErrorEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("decode error envelope: %v", err)
			}
			if env.Error.Code != tc.wantCode || !strings.Contains(env.Error.Message, tc.wantContains) {
				t.Fatalf("unexpected envelope: %+v", env)
			}
			if tc.wantLogID && !strings.Contains(logBuf.String(), "id="+reqID) {
				t.Fatalf("missing correlated request id %q in log: %s", reqID, logBuf.String())
			}
			combined := rec.Body.String() + "\n" + logBuf.String() + "\n" + fmt.Sprint(rec.Header())
			for _, marker := range []string{canary, "pq:", "SELECT", "/private/", "catalog.sql"} {
				if strings.Contains(combined, marker) {
					t.Fatalf("%s leaked marker %q\nbody=%s\nlogs=%s", tc.name, marker, rec.Body.String(), logBuf.String())
				}
			}
		})
	}
}
