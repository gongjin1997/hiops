package legacyappmodel

import (
	"context"
	"database/sql"
	"time"
)

type deploymentReceipt struct {
	work            runtimeWork
	job, task, body document
}

type deploymentReceiptProgress struct {
	phase, state, kind, message string
	nextRead                    time.Time
}

// Resolve the local owner again after the remote call. A late response for
// a superseded attempt cannot advance the graph or change its projection.
func (s service) pendingDeploymentReceipt(ctx context.Context, tx *sql.Tx, call deploymentStepCall, stepType string) (*deploymentReceipt, error) {
	work, found, err := s.readRuntimeWork(ctx, tx, call.job, call.app)
	if err != nil || !found {
		return nil, err
	}
	if work.actor != call.actor || work.binding != call.binding || !work.pendingTask.Valid || work.pendingTask.String != call.task ||
		work.pendingAttempt.String != call.attempt || !work.pendingItem.Valid || work.pendingItem.Int64 != int64(call.item) {
		return nil, nil
	}
	if call.master != nil && work.masterBinding != call.masterBinding || call.stack != nil && work.bindingForStack(stepType) != call.stackBinding ||
		call.elbCreate != nil && work.elbCreateBinding != call.elbCreateBinding || call.modelEC2 != nil && work.modelEC2Binding != call.modelEC2Binding {
		return nil, nil
	}
	task, err := readResourceJobTask(ctx, tx, call.app, call.job, call.task)
	if err != nil {
		return nil, err
	}
	job, err := findDocument(ctx, tx, modelJobFamily, call.job, "jobId", call.app, false)
	if err != nil {
		return nil, err
	}
	if task.string("taskType") != stepType || job.string("createBy") != call.actor {
		return nil, modelError("部署回执的步骤类型或作业归属不一致")
	}
	body, err := readResourceExecution(task)
	if err != nil {
		return nil, err
	}
	return &deploymentReceipt{work, job, task, body}, nil
}

func clearDeploymentAttempt(ctx context.Context, tx *sql.Tx, call deploymentStepCall) error {
	res, err := tx.ExecContext(ctx, "UPDATE liveops_appmodel_runtime_work SET pending_task=NULL,pending_item=NULL,pending_attempt=NULL,pending_request=NULL"+runtimeAttemptOwner, call.ownerArgs()...)
	return requireRuntimeWorkRow(res, err)
}

func storeDeploymentReceipt(ctx context.Context, tx *sql.Tx, call deploymentStepCall, entry *deploymentReceipt, update deploymentReceiptProgress, now time.Time, handedOff bool) error {
	job, task := entry.job, entry.task
	if err := storeControlBody(task, entry.body); err != nil {
		return err
	}
	task["configPhase"] = update.phase
	if update.nextRead.IsZero() {
		if (call.elbCreate == nil || update.phase != elbCreateUnconfirmedPhase) && (call.modelEC2 == nil || update.phase != modelEC2Unconfirmed) && update.phase != xacUnconfirmedPhase && update.phase != ecrReadRefusedPhase {
			if err := clearDeploymentAttempt(ctx, tx, call); err != nil {
				return err
			}
		}
		delete(task, "configCheckAfter")
		delete(job, "runtimeAwaitingReceipt")
	} else {
		task["configCheckAfter"] = workerTimestamp(update.nextRead)
	}
	if terminalJob(job.string("status")) || task.string("status") == "stop" {
		update.state = task.string("status")
	}
	if handedOff {
		delete(job, "controlCheckedAt")
	}
	if err := saveDocument(ctx, tx, modelJobFamily, call.job, job); err != nil {
		return err
	}
	_, err := finishControlStep(ctx, tx, call.app, call.task, task, update.state, update.message, update.kind, now)
	return err
}
