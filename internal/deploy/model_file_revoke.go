package deploy

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// A revoked submitter can no longer obtain node bytes. Close outstanding
// reservations with the original private order, including after a restart.
func (s service) retireRevokedModelFiles(ctx context.Context, tx *sql.Tx, app string, job document, now time.Time) error {
	work, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil || !found || work.actor != job.string("createBy") || work.fileBinding != modelFileBinding(s.parameterEnvironment, app) {
		return err
	}
	var closed bool
	for _, ref := range job.objects("taskList") {
		id := ref.string("taskId")
		step, ok := work.fileSteps[id]
		if !ok || step.Result != "" || step.Disabled || ref.string("taskType") != "sendFile" {
			continue
		}
		task, err := readResourceJobTask(ctx, tx, app, work.jobID, id)
		if err != nil {
			return err
		}
		if err = s.finishModelFile(ctx, tx, work, task, step, "fail", "原申请人的环境权限已撤销", now); err != nil {
			return err
		}
		clearModelFileSchedule(job, id)
		closed = true
	}
	if closed && !terminalJob(job.string("status")) {
		job["status"], job["endDate"] = "fail", now.Format(timeFormat)
		_, err = updateRunFromMember(ctx, tx, app, job, now.Format(timeFormat))
	}
	return err
}

func clearModelFileSchedule(job document, id string) {
	if job.string("modelFilePending") == id {
		delete(job, "modelFilePending")
		delete(job, "modelFileCheckAt")
		delete(job, "modelFileQueued")
	}
}

// A pause never releases a successor. If the original deadline passes while
// paused, keep genuine finished host receipts and close unfinished leases.
func (s service) expireStoppedModelFile(ctx context.Context, tx *sql.Tx, app string, job document, now time.Time) error {
	work, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil || !found {
		return err
	}
	id := job.string("modelFilePending")
	step, ok := work.fileSteps[id]
	if !ok || step.Order == nil || step.Order.ModelTask != id || work.actor != job.string("createBy") || work.fileGraph != modelFileGraphBinding(job, job.objects("taskList")) {
		return nil
	}
	if step.Result != "" {
		clearModelFileSchedule(job, id)
		return nil
	}
	if now.Before(step.Order.Deadline) {
		return nil
	}
	task, err := readResourceJobTask(ctx, tx, app, work.jobID, id)
	if err != nil {
		return err
	}
	outcome, message := "timeout", "暂停期间已达到文件分发期限"
	if len(step.Leases) > 0 && s.iacAgent.ModelFiles.Observe != nil {
		observation, err := s.iacAgent.ModelFiles.Observe(ctx, tx, *step.Order, step.Leases)
		if err != nil {
			var rejected modelError
			if !errors.As(modelFileBusinessError(err), &rejected) {
				return err
			}
			outcome, message = "fail", rejected.Error()
		} else {
			step.Observations = observation
			switch modelFileOutcome(*step.Order, observation) {
			case "success":
				clearModelFileSchedule(job, id)
				work.fileSteps[id] = step
				return s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs)
			case "fail":
				outcome, message = "fail", "已收到文件分发失败回执"
			}
		}
	}
	clearModelFileSchedule(job, id)
	return s.finishModelFile(ctx, tx, work, task, step, outcome, message, now)
}
