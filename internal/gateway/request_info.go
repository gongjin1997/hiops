package gateway

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"
)

// RequestInfoSchema retains Migration v73 DDL for checksum compatibility;
// Migration v119 consolidates call receipts into gateway_calls.
const RequestInfoSchema = `
CREATE TABLE legacy_runtime_request_info (
  id text PRIMARY KEY,
  app_id text NOT NULL,
  api_id text NOT NULL,
  method text NOT NULL,
  http_status integer CHECK (http_status BETWEEN 100 AND 599),
  created_at timestamptz NOT NULL,
  completed_at timestamptz,
  limit_unit text,
  configured_limit bigint,
  observed_limit bigint,
  CHECK ((completed_at IS NULL) = (http_status IS NULL)),
  CHECK ((limit_unit IS NULL AND configured_limit IS NULL AND observed_limit IS NULL)
      OR (limit_unit IN ('MINUTES','HOURS','DAYS') AND configured_limit IS NOT NULL AND observed_limit IS NOT NULL))
);
CREATE INDEX legacy_runtime_request_info_lookup ON legacy_runtime_request_info(api_id,created_at DESC,id);
`

func (s *Store) beginRequestInfo(ctx context.Context, id, project, app, callerType, callerID, api, ruleName, method, reqPath string, at time.Time) error {
	if callerType == "" {
		callerType = "user"
	}
	if callerID == "" {
		callerID = app
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO gateway_calls (
 id, project_id, rule_id, rule_name, caller_type, caller_id, app_id, method, request_path, has_receipt, created_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, true, $10)`,
		id, project, api, ruleName, callerType, callerID, app, method, reqPath, at)
	return err
}

func (s *Store) recordRequestInfo(ctx context.Context, id, project, app, callerType, callerID, api, ruleName, method, reqPath string, status, upstreamStatus int, elapsedMs *int64, at time.Time, limit *rateRejection) error {
	var unit *string
	var max, observed *int64
	if limit != nil {
		unit, max, observed = &limit.unit, &limit.max, &limit.last
	}
	if callerType == "" {
		callerType = "user"
	}
	if callerID == "" {
		callerID = app
	}
	outcome := "success"
	if status >= 400 {
		outcome = "fail"
	}
	var upPtr *int
	if upstreamStatus > 0 {
		upPtr = &upstreamStatus
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO gateway_calls (
 id, project_id, rule_id, rule_name, caller_type, caller_id, app_id, method, request_path,
 status, upstream_status, elapsed_ms, outcome, limit_unit, configured_limit, observed_limit,
 has_receipt, created_at, ended_at
) VALUES (
 $1, $2, $3, $4, $5, $6, $7, $8, $9,
 $10, $11, $12, $13, $14, $15, $16,
 true, $17, clock_timestamp()
)
ON CONFLICT (id) DO UPDATE SET
 status = EXCLUDED.status,
 upstream_status = COALESCE(EXCLUDED.upstream_status, gateway_calls.upstream_status),
 elapsed_ms = COALESCE(EXCLUDED.elapsed_ms, gateway_calls.elapsed_ms),
 outcome = EXCLUDED.outcome,
 limit_unit = COALESCE(EXCLUDED.limit_unit, gateway_calls.limit_unit),
 configured_limit = COALESCE(EXCLUDED.configured_limit, gateway_calls.configured_limit),
 observed_limit = COALESCE(EXCLUDED.observed_limit, gateway_calls.observed_limit),
 has_receipt = true,
 ended_at = EXCLUDED.ended_at
WHERE gateway_calls.ended_at IS NULL OR NOT gateway_calls.has_receipt`,
		id, project, api, ruleName, callerType, callerID, app, method, reqPath,
		status, upPtr, elapsedMs, outcome, unit, max, observed, at)
	return err
}

type requestInfo struct {
	ID              string     `json:"id"`
	AppID           string     `json:"appid"`
	APIID           string     `json:"apiId"`
	Method          string     `json:"method"`
	State           string     `json:"state"`
	HTTPStatus      *int       `json:"httpStatus,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`
	CompletedAt     *time.Time `json:"completedAt,omitempty"`
	LimitUnit       *string    `json:"limitUnit,omitempty"`
	ConfiguredLimit *int64     `json:"configuredLimit,omitempty"`
	ObservedLimit   *int64     `json:"observedLimit,omitempty"`
}

func (s handlers) queryRequestInfo(w http.ResponseWriter, r *http.Request) {
	var item requestInfo
	id := r.PathValue("call")
	if len(id) != 36 || r.Header.Get("appid") == "" {
		http.NotFound(w, r)
		return
	}
	err := s.store.db.QueryRowContext(r.Context(), `
SELECT id, app_id, rule_id, method, status,
 created_at, ended_at, limit_unit, configured_limit, observed_limit
FROM gateway_calls
WHERE id=$1 AND app_id=$2 AND has_receipt=true`, id, r.Header.Get("appid")).
		Scan(&item.ID, &item.AppID, &item.APIID, &item.Method, &item.HTTPStatus, &item.CreatedAt, &item.CompletedAt, &item.LimitUnit, &item.ConfiguredLimit, &item.ObservedLimit)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)
	case err != nil:
		http.Error(w, "无法读取路由调用回执", http.StatusInternalServerError)
	default:
		item.State = "unconfirmed"
		if item.CompletedAt != nil {
			item.State = "completed"
		}
		write(w, item)
	}
}
