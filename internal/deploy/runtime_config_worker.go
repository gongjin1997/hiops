package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"hiops/internal/objectstore"
	"hiops/internal/store"
)

const runtimeWriteTimeout = 30 * time.Second
const runtimeConfirmDelay = 15 * time.Second

type deploymentStepCall struct {
	modelFile                *ModelFileOrder
	modelSendAPI             *pendingModelSendAPI
	modelResource            *pendingModelResource
	app, job, actor, binding string
	task, attempt            string
	item                     int
}

const runtimeAttemptOwner = ` WHERE job_id=$1 AND app_id=$2 AND actor=$3 AND binding=$4 AND pending_task=$5 AND pending_item=$6 AND pending_attempt=$7`

func (call deploymentStepCall) ownerArgs() []any {
	return []any{call.job, call.app, call.actor, call.binding, call.task, call.item, call.attempt}
}

func (s service) sealDeploymentRequest(ctx context.Context, tx *sql.Tx, work runtimeWork, call deploymentStepCall, value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	key, err := objectstore.SelectWorkInputKey(ctx, tx, s.credentialKey)
	if err != nil {
		return nil, err
	}
	return key.Seal(work.requestBinding(call.task, call.item, call.attempt), string(raw))
}

func (s service) prepareDeploymentAttempt(ctx context.Context, tx *sql.Tx, work runtimeWork, call *deploymentStepCall, value any, task document, now time.Time) error {
	call.attempt = uuid()
	sealed, err := s.sealDeploymentRequest(ctx, tx, work, *call, value)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`appmodel_runtime_work SET pending_task=$2,pending_item=$3,pending_attempt=$4,pending_request=$5
 WHERE job_id=$1 AND app_id=$6 AND actor=$7 AND binding=$8 AND pending_task IS NULL`, call.job, call.task, call.item, call.attempt, sealed, call.app, call.actor, call.binding)
	if err = requireRuntimeWorkRow(res, err); err != nil {
		return err
	}
	task["configPhase"], task["configCheckAfter"] = "preparing", workerTimestamp(now.Add(runtimeWriteTimeout+runtimeConfirmDelay))
	return nil
}

func (s service) sendDeploymentStep(ctx context.Context, call deploymentStepCall) error {
	if call.modelFile != nil {
		return s.sendModelFileStage(ctx, call)
	}
	if call.modelSendAPI != nil {
		return s.sendModelAPI(ctx, call)
	}
	if call.modelResource != nil {
		return s.sendModelResourceStep(ctx, call)
	}
	return nil
}

func (s service) finishModelResourceCall(ctx context.Context, call deploymentStepCall, state, message string) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"appmodel_runtime_work SET pending_task=NULL,pending_item=NULL,pending_attempt=NULL,pending_request=NULL"+runtimeAttemptOwner, call.ownerArgs()...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return err
	}
	work, found, err := s.readRuntimeWork(ctx, tx, call.job, call.app)
	if err != nil || !found {
		return err
	}
	step, ok := work.resourceSteps[call.task]
	if !ok {
		return nil
	}
	task, err := readResourceJobTask(ctx, tx, call.app, call.job, call.task)
	if err != nil {
		return err
	}
	if state == "success" || state == "fail" || state == "timeout" {
		step.Result, step.Message = state, message
	}
	work.resourceSteps[call.task] = step
	if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
		return err
	}
	now := time.Now()
	task["configPhase"] = state
	if _, err := finishControlStep(ctx, tx, call.app, call.task, task, state, message, step.Kind, now); err != nil {
		return err
	}
	job, err := findDocument(ctx, tx, modelJobFamily, call.job, "jobId", call.app, false)
	if err != nil {
		return err
	}
	delete(job, "controlCheckedAt")
	if err := saveDocument(ctx, tx, modelJobFamily, call.job, job); err != nil {
		return err
	}
	return tx.Commit()
}

func readResourceJobTask(ctx context.Context, tx *sql.Tx, app, jobID, taskID string) (document, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT payload FROM `+store.LegacyTablePrefix+`deployment_doc
WHERE family='dp_appmodel_task_t' AND id=$1 AND payload->>'jobId'=$2
 AND (payload->>'appId' IS NULL OR payload->>'appId'=$3)`, taskID, jobID, app).Scan(&raw)
	if err != nil {
		return nil, err
	}
	return decodeDocument(raw)
}
