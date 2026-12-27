package gateway

import (
	"context"
	"time"
)

func (s *Store) beginRequestInfo(ctx context.Context, id, project, app, callerType, callerID, api, ruleName, method, reqPath string, at time.Time) error {
	if callerType == "" {
		callerType = "user"
	}
	if callerID == "" {
		callerID = app
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO gateway_calls (
 id, environment_id, rule_id, rule_name, caller_type, caller_id, app_id, method, request_path, has_receipt, created_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, true, $10)`,
		id, project, api, ruleName, callerType, callerID, app, method, reqPath, at)
	return err
}
