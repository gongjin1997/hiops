package modelfile

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

// RetireRevokedModelFiles closes outstanding reservations with the original
// private order when a submitter's environment access is revoked.
func (s Service) RetireRevokedModelFiles(ctx context.Context, tx *sql.Tx, app string, job contract.Document, now time.Time) error {
	rc := runconfig.New(s.Service)
	work, found, err := rc.ReadRuntimeWork(ctx, tx, job.String("jobId"), app)
	if err != nil || !found || work.Actor != job.String("createBy") || work.FileBinding != ModelFileBinding(s.ParameterEnvironment, app) {
		return err
	}
	var closed bool
	for _, ref := range job.Objects("taskList") {
		id := ref.String("taskId")
		step, ok := work.FileSteps[id]
		if !ok || step.Result != "" || step.Disabled || ref.String("taskType") != "sendFile" {
			continue
		}
		task, err := runconfig.ReadResourceJobTask(ctx, tx, app, work.JobID, id)
		if err != nil {
			return err
		}
		if err = s.finishModelFile(ctx, tx, work, task, step, "fail", "原申请人的环境权限已撤销", now); err != nil {
			return err
		}
		ClearModelFileSchedule(job, id)
		closed = true
	}
	if closed && !contract.TerminalJob(job.String("status")) {
		job["status"], job["endDate"] = "fail", now.Format(contract.TimeFormat)
		_, err = runconfig.UpdateRunFromMember(ctx, tx, app, job, now.Format(contract.TimeFormat))
	}
	return err
}

func ClearModelFileSchedule(job contract.Document, id string) {
	if job.String("modelFilePending") == id {
		delete(job, "modelFilePending")
		delete(job, "modelFileCheckAt")
		delete(job, "modelFileQueued")
	}
}

// ExpireStoppedModelFile keeps genuine finished host receipts and closes
// unfinished leases if the original deadline passes while paused.
func (s Service) ExpireStoppedModelFile(ctx context.Context, tx *sql.Tx, app string, job contract.Document, now time.Time) error {
	rc := runconfig.New(s.Service)
	work, found, err := rc.ReadRuntimeWork(ctx, tx, job.String("jobId"), app)
	if err != nil || !found {
		return err
	}
	id := job.String("modelFilePending")
	step, ok := work.FileSteps[id]
	if !ok || step.Order == nil || step.Order.ModelTask != id || work.Actor != job.String("createBy") || work.FileGraph != ModelFileGraphBinding(job, job.Objects("taskList")) {
		return nil
	}
	if step.Result != "" {
		ClearModelFileSchedule(job, id)
		return nil
	}
	if now.Before(step.Order.Deadline) {
		return nil
	}
	task, err := runconfig.ReadResourceJobTask(ctx, tx, app, work.JobID, id)
	if err != nil {
		return err
	}
	outcome, message := "timeout", "暂停期间已达到文件分发期限"
	if len(step.Leases) > 0 && s.IACAgent.ModelFiles.Observe != nil {
		observation, err := s.IACAgent.ModelFiles.Observe(ctx, tx, *step.Order, step.Leases)
		if err != nil {
			var rejected contract.ModelError
			if !errors.As(ModelFileBusinessError(err), &rejected) {
				return err
			}
			outcome, message = "fail", rejected.Error()
		} else {
			step.Observations = observation
			switch ModelFileOutcome(*step.Order, observation) {
			case "success":
				ClearModelFileSchedule(job, id)
				work.FileSteps[id] = step
				return rc.UpdateRuntimeWorkInputs(ctx, tx, work, work.Inputs)
			case "fail":
				outcome, message = "fail", "已收到文件分发失败回执"
			}
		}
	}
	ClearModelFileSchedule(job, id)
	return s.finishModelFile(ctx, tx, work, task, step, outcome, message, now)
}
