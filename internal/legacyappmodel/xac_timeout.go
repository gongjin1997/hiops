package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Expiration is local and never depends on the continued availability of
// the provider. An already handed-off stack retains its physical reservation.
func (s service) expireUnboundStack(ctx context.Context, tx *sql.Tx, app, id string, work runtimeWork, step admittedStackStep, job, task document, now time.Time) (string, *deploymentStepCall, error) {
	var remote sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT remote_id FROM liveops_appmodel_csb_stack_receipt
 WHERE app_id=$1 AND job_id=$2 AND task_id=$3 AND binding=$4 AND attempt=$5`, app, work.jobID, id, work.bindingForStack(task.string("taskType")), work.pendingAttempt.String).Scan(&remote)
	unsubmitted := errors.Is(err, sql.ErrNoRows)
	if unsubmitted {
		call := deploymentStepCall{app: app, actor: work.actor, job: work.jobID, task: id, binding: work.binding, attempt: work.pendingAttempt.String}
		if err = clearDeploymentAttempt(ctx, tx, call); err != nil {
			return "", nil, err
		}
	} else if err != nil {
		return "", nil, err
	}
	if !remote.Valid && (step.Input.EKS == nil || unsubmitted) {
		delete(job, "runtimeAwaitingReceipt")
	}
	step.Result = "timeout"
	if err = s.saveStackStep(ctx, tx, work, id, step); err != nil {
		return "", nil, err
	}
	task["configPhase"] = "expired"
	state := "timeout"
	if job.string("status") == "stop" {
		state = "stop"
	}
	state, err = finishControlStep(ctx, tx, app, id, task, state, stackStepLabel(task.string("taskType"))+"登记暂不可用，步骤已到受理期限", "TimeOut", now)
	return state, nil, err
}
