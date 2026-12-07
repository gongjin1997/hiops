package platform

import (
	"context"
	"database/sql"
)

func resetEngineeringDeployChecks(ctx context.Context, tx *sql.Tx, id string, snapshot portalInput) error {
	for _, stage := range []string{"start", "test"} {
		document := mapField(snapshot, stage)
		for _, field := range []string{"status", "message", "result", "call", "testSummary", "startSummary", "observation",
			"successPercentage", "beginTime", "loopBeginTime", "retryTime", "retryMaxTime", "retryDelayTime", "retryIntervalTime", "beginTimeStr", "endTimeStr"} {
			delete(document, field)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE legacy_deploy_service_log SET deploy_result='{}',start_result=$2,dialing_test=$3 WHERE id=$1`,
		id, marshalEngineering(snapshot["start"]), marshalEngineering(snapshot["test"])); err != nil {
		return err
	}
	return clearHistoricalFollowup(ctx, tx, id)
}
