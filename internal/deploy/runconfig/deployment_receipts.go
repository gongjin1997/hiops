package runconfig

import (
	"context"
	"database/sql"

	"hiops/internal/deploy/contract"
	"hiops/internal/store"
)

func ClearDeploymentAttempt(ctx context.Context, tx *sql.Tx, call contract.DeploymentStepCall) error {
	res, err := tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"appmodel_runtime_work SET pending_task=NULL,pending_item=NULL,pending_attempt=NULL,pending_request=NULL"+RuntimeAttemptOwner, call.OwnerArgs()...)
	return RequireRuntimeWorkRow(res, err)
}
