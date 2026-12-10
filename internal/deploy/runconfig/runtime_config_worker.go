package runconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

const (
	RuntimeWriteTimeout = 30 * time.Second
	RuntimeConfirmDelay = 15 * time.Second
	RuntimeAttemptOwner = ` WHERE job_id=$1 AND app_id=$2 AND actor=$3 AND binding=$4 AND pending_task=$5 AND pending_item=$6 AND pending_attempt=$7`
)

func (s Service) SealDeploymentRequest(ctx context.Context, tx *sql.Tx, work RuntimeWork, call contract.DeploymentStepCall, value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	key, err := keyring.SelectWorkInputKey(ctx, tx, s.CredentialKey)
	if err != nil {
		return nil, err
	}
	return key.Seal(work.RequestBinding(call.Task, call.Item, call.Attempt), string(raw))
}

func (s Service) PrepareDeploymentAttempt(ctx context.Context, tx *sql.Tx, work RuntimeWork, call *contract.DeploymentStepCall, value any, task contract.Document, now time.Time) error {
	call.Attempt = contract.UUID()
	sealed, err := s.SealDeploymentRequest(ctx, tx, work, *call, value)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`appmodel_runtime_work SET pending_task=$2,pending_item=$3,pending_attempt=$4,pending_request=$5
 WHERE job_id=$1 AND app_id=$6 AND actor=$7 AND binding=$8 AND pending_task IS NULL`, call.Job, call.Task, call.Item, call.Attempt, sealed, call.App, call.Actor, call.Binding)
	if err = RequireRuntimeWorkRow(res, err); err != nil {
		return err
	}
	task["configPhase"], task["configCheckAfter"] = "preparing", contract.WorkerTimestamp(now.Add(RuntimeWriteTimeout+RuntimeConfirmDelay))
	return nil
}

func (s Service) FinishModelResourceCall(ctx context.Context, call contract.DeploymentStepCall, state, message string) error {
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"appmodel_runtime_work SET pending_task=NULL,pending_item=NULL,pending_attempt=NULL,pending_request=NULL"+RuntimeAttemptOwner, call.OwnerArgs()...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return err
	}
	work, found, err := s.ReadRuntimeWork(ctx, tx, call.Job, call.App)
	if err != nil || !found {
		return err
	}
	step, ok := work.ResourceSteps[call.Task]
	if !ok {
		return nil
	}
	task, err := ReadResourceJobTask(ctx, tx, call.App, call.Job, call.Task)
	if err != nil {
		return err
	}
	if state == "success" || state == "fail" || state == "timeout" {
		step.Result, step.Message = state, message
	}
	work.ResourceSteps[call.Task] = step
	if err := s.UpdateRuntimeWorkInputs(ctx, tx, work, work.Inputs); err != nil {
		return err
	}
	now := time.Now()
	task["configPhase"] = state
	if _, err := FinishControlStep(ctx, tx, call.App, call.Task, task, state, message, step.Kind, now); err != nil {
		return err
	}
	job, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, call.Job, "jobId", call.App, false)
	if err != nil {
		return err
	}
	delete(job, "controlCheckedAt")
	if err := contract.SaveDocument(ctx, tx, contract.ModelJobFamily, call.Job, job); err != nil {
		return err
	}
	return tx.Commit()
}

func ReadResourceJobTask(ctx context.Context, tx *sql.Tx, app, jobID, taskID string) (contract.Document, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT payload FROM `+store.LegacyTablePrefix+`deployment_doc
WHERE family='dp_appmodel_task_t' AND id=$1 AND payload->>'jobId'=$2
 AND (payload->>'appId' IS NULL OR payload->>'appId'=$3)`, taskID, jobID, app).Scan(&raw)
	if err != nil {
		return nil, err
	}
	return contract.DecodeDocument(raw)
}
