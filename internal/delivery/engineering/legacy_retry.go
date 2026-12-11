package engineering

import (
	"context"
	"database/sql"
	"hiops/internal/httpx"
)

func resetEngineeringDeployChecks(ctx context.Context, tx *sql.Tx, id string, snapshot httpx.PortalInput) error {
	for _, stage := range []string{"start", "test"} {
		document := mapField(snapshot, stage)
		for _, field := range []string{"status", "message", "result", "call", "testSummary", "startSummary", "observation",
			"successPercentage", "beginTime", "loopBeginTime", "retryTime", "retryMaxTime", "retryDelayTime", "retryIntervalTime", "beginTimeStr", "endTimeStr"} {
			delete(document, field)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_service_logs SET deploy_result='{}',start_result=$2,dialing_test=$3 WHERE id=$1`, id, Marshal(snapshot["start"]), Marshal(snapshot["test"])); err != nil {
		return err
	}
	return nil
}
