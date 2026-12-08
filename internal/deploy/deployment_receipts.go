package deploy

import (
	"context"
	"database/sql"
	"hiops/internal/store"
)

func clearDeploymentAttempt(ctx context.Context, tx *sql.Tx, call deploymentStepCall) error {
	res, err := tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"appmodel_runtime_work SET pending_task=NULL,pending_item=NULL,pending_attempt=NULL,pending_request=NULL"+runtimeAttemptOwner, call.ownerArgs()...)
	return requireRuntimeWorkRow(res, err)
}
