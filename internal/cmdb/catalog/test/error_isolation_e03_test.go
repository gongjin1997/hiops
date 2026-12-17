package catalog_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lib/pq"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
)

const e03CatalogCanary = "SYNTHETIC_CATALOG_FAULT_E03"

func TestBusinessErrorMessageStripsWrappedContext(t *testing.T) {
	inner := catalog.Invalid("明确业务拒绝原因")
	wrapped := fmt.Errorf("pq: SELECT %s FROM /private/catalog.sql: %w", e03CatalogCanary, inner)
	if !catalog.IsBusinessError(wrapped) {
		t.Fatal("expected wrapped business error to match IsBusinessError")
	}
	msg, ok := catalog.BusinessErrorMessage(wrapped)
	if !ok {
		t.Fatal("expected BusinessErrorMessage to match wrapped rejected error")
	}
	if msg != "明确业务拒绝原因" {
		t.Fatalf("expected only inner business message, got %q", msg)
	}
	for _, marker := range []string{e03CatalogCanary, "pq:", "SELECT", "/private/"} {
		if strings.Contains(msg, marker) {
			t.Fatalf("outer error context leaked into BusinessErrorMessage: %q", msg)
		}
	}

	if msg, ok := catalog.BusinessErrorMessage(errors.New("pq: " + e03CatalogCanary)); ok || msg != "" {
		t.Fatalf("expected non-business error to return false, got ok=%v msg=%q", ok, msg)
	}
	if msg, ok := catalog.BusinessErrorMessage(&pq.Error{Code: "23505", Message: e03CatalogCanary}); ok || msg != "" {
		t.Fatalf("expected pq.Error to return false, got ok=%v msg=%q", ok, msg)
	}
}

func TestInventoryErrorSafeResponsesAndLogging(t *testing.T) {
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
			err:          &pq.Error{Code: "23505", Message: "pq: duplicate key " + e03CatalogCanary + " /private/catalog.sql"},
			wantStatus:   http.StatusConflict,
			wantCode:     httpx.ErrCodeConflict,
			wantContains: "名称、资产标识或独占分配发生冲突",
			wantLogID:    true,
		},
		{
			name:         "pq-23503",
			err:          &pq.Error{Code: "23503", Message: "pq: foreign key " + e03CatalogCanary + " /private/catalog.sql"},
			wantStatus:   http.StatusUnprocessableEntity,
			wantCode:     httpx.ErrCodeValidationFailed,
			wantContains: "引用的对象、拓扑树或输入无效",
			wantLogID:    true,
		},
		{
			name:         "pq-23514",
			err:          &pq.Error{Code: "23514", Message: "pq: check constraint " + e03CatalogCanary + " /private/catalog.sql"},
			wantStatus:   http.StatusUnprocessableEntity,
			wantCode:     httpx.ErrCodeValidationFailed,
			wantContains: "引用的对象、拓扑树或输入无效",
			wantLogID:    true,
		},
		{
			name:         "wrapped-release-error",
			err:          fmt.Errorf("pq: %s /private/catalog.sql: %w", e03CatalogCanary, httpx.ReleaseConflict("已退役主机不可变更")),
			wantStatus:   http.StatusConflict,
			wantCode:     httpx.ErrCodeConflict,
			wantContains: "已退役主机不可变更",
		},
		{
			name:         "not-found",
			err:          fmt.Errorf("pq: %s: %w", e03CatalogCanary, sql.ErrNoRows),
			wantStatus:   http.StatusNotFound,
			wantCode:     httpx.ErrCodeNotFound,
			wantContains: "记录不存在",
		},
		{
			name:         "driver-500",
			err:          &pq.Error{Code: "XX000", Message: "pq: SELECT " + e03CatalogCanary + " /private/catalog.sql"},
			wantStatus:   http.StatusInternalServerError,
			wantCode:     httpx.ErrCodeInternal,
			wantContains: "操作未完成",
			wantLogID:    true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logBuf.Reset()
			rec := httptest.NewRecorder()
			reqID := "cat-inv-" + tc.name
			rec.Header().Set(httpx.RequestIDHeader, reqID)
			catalog.InventoryError(rec, tc.err)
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
			for _, marker := range []string{e03CatalogCanary, "pq:", "SELECT", "/private/", "catalog.sql"} {
				if strings.Contains(combined, marker) {
					t.Fatalf("%s leaked marker %q\nbody=%s\nlogs=%s", tc.name, marker, rec.Body.String(), logBuf.String())
				}
			}
		})
	}
}
