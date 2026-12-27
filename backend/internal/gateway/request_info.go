package gateway

import (
	"context"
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
