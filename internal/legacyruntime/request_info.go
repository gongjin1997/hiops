package legacyruntime

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"
)

// RequestInfoSchema is the local form of ops-runtime's requestinfo index.
// The rule ID identifies the configured request without retaining the app key
// or original request parameters, which can contain credentials or body data.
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

func (s *Store) beginRequestInfo(ctx context.Context, id, app, api, method string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO legacy_runtime_request_info
 (id,app_id,api_id,method,created_at) VALUES($1,$2,$3,$4,$5)`, id, app, api, method, at)
	return err
}

func (s *Store) recordRequestInfo(ctx context.Context, id, app, api, method string, status int, at time.Time, limit *rateRejection) error {
	var unit *string
	var max, observed *int64
	if limit != nil {
		unit, max, observed = &limit.unit, &limit.max, &limit.last
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO legacy_runtime_request_info
  (id,app_id,api_id,method,http_status,created_at,completed_at,limit_unit,configured_limit,observed_limit)
  VALUES($1,$2,$3,$4,$5,$6,clock_timestamp(),$7,$8,$9)
  ON CONFLICT(id) DO UPDATE SET http_status=EXCLUDED.http_status,completed_at=EXCLUDED.completed_at
  WHERE legacy_runtime_request_info.completed_at IS NULL`,
		id, app, api, method, status, at, unit, max, observed)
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
	err := s.store.db.QueryRowContext(r.Context(), `SELECT id,app_id,api_id,method,http_status,
 created_at,completed_at,limit_unit,configured_limit,observed_limit
 FROM legacy_runtime_request_info WHERE id=$1 AND app_id=$2`, id, r.Header.Get("appid")).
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
