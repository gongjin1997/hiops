package modelfile

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
	"hiops/internal/store"
)

func ModelFileGraphBinding(job contract.Document, steps []contract.Document) string {
	return runconfig.DeploymentGraphBinding("model-file-graph-v1", job, steps)
}

// ModelFileGraphAllowed verifies that the current graph and its private parent
// admissions agree before a file may leave staging or be handed to a node.
func (s Service) ModelFileGraphAllowed(ctx context.Context, tx *sql.Tx, work runconfig.RuntimeWork, order contract.ModelFileOrder) (bool, bool, error) {
	allowed, paused, err := runconfig.ModelStepGraphClaimAllowed(ctx, tx, order.Environment, order.App, order.Actor, order.ModelJob, order.ModelTask, "sendFile", s.Provider)
	if err != nil || !allowed && !paused {
		return false, false, err
	}
	rc := runconfig.New(s.Service)
	for id, depth := order.ModelJob, 0; id != ""; depth++ {
		if depth > 30 {
			return false, false, nil
		}
		job, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, id, "jobId", order.App, false)
		if err != nil {
			return false, false, err
		}
		if id != order.ModelJob {
			var ok bool
			work, ok, err = rc.ReadRuntimeWork(ctx, tx, id, order.App)
			if err != nil || !ok {
				return false, false, err
			}
		}
		if work.Actor != order.Actor || work.Action != order.Action || work.FileBinding != ModelFileBinding(order.Environment, order.App) || work.FileGraph != ModelFileGraphBinding(job, job.Objects("taskList")) {
			return false, false, nil
		}
		id = job.String("parentId")
	}
	return allowed, paused, nil
}

func (s Service) AdvanceModelFile(ctx context.Context, tx *sql.Tx, job, task, run contract.Document, now time.Time) (string, *contract.DeploymentStepCall, error) {
	app, id := job.String("appId"), task.String("taskId")
	rc := runconfig.New(s.Service)
	work, found, err := rc.ReadRuntimeWork(ctx, tx, job.String("jobId"), app)
	if err != nil || !found {
		return "", nil, err
	}
	step, found := work.FileSteps[id]
	if !found || work.Actor != job.String("createBy") || step.ModelID != job.String("amId") || !runconfig.ModelTaskMember(job, id, "sendFile") {
		return "", nil, nil
	}
	finish := func(state, message string) (string, *contract.DeploymentStepCall, error) {
		ClearModelFileSchedule(job, id)
		err := s.finishModelFile(ctx, tx, work, task, step, state, message, now)
		return state, nil, err
	}
	if step.Disabled {
		if step.Result == "success" && task.String("status") == "success" {
			return "success", nil, nil
		}
		return finish("success", "步骤已禁用，跳过")
	}
	if work.FileBinding == "" || work.FileGraph != ModelFileGraphBinding(job, job.Objects("taskList")) {
		return "", nil, nil
	}
	if step.Result != "" {
		ClearModelFileSchedule(job, id)
		if task.String("status") != step.Result {
			if err := s.projectModelFile(ctx, tx, work, task, step, now); err != nil {
				return "", nil, err
			}
		}
		return step.Result, nil, nil
	}
	if !s.ModelFileTransportReady() || work.FileBinding != ModelFileBinding(s.ParameterEnvironment, app) {
		return finish("fail", "模型文件执行环境或登记已变更")
	}
	allowed, err := rc.CanDeployStack(ctx, tx, work.Actor, work.Action, true)
	if err != nil {
		return "", nil, err
	}
	if !allowed {
		return finish("fail", "文件步骤的原部署权限已撤销")
	}
	if step.Order == nil {
		order, err := s.ResolveModelFileOrder(ctx, tx, work, job, task, run, step, now)
		var business contract.ModelError
		if errors.As(err, &business) {
			return finish("fail", business.Error())
		}
		if err != nil {
			return "", nil, err
		}
		step.Order = order
		step.StageAttempt = contract.UUID()
		work.FileSteps[id] = step
		if err = rc.UpdateRuntimeWorkInputs(ctx, tx, work, work.Inputs); err != nil {
			return "", nil, err
		}
	}
	order := step.Order
	job["modelFilePending"], job["modelFileCheckAt"] = id, contract.WorkerTimestamp(order.Deadline)
	if !s.IACAgent.Files.AdmitsModelFile(*order) {
		return finish("fail", "文件登记已删除或变更")
	}
	if len(step.Leases) == 0 {
		if !now.Before(order.Deadline) {
			return finish("timeout", "模型文件准备超时")
		}
		if task.String("status") != "running" {
			task["status"], task["startDate"], task["filePhase"] = "running", now.Format(contract.TimeFormat), "staging"
			delete(task, "endDate")
			if err = contract.SaveDocument(ctx, tx, contract.TaskFamily, id, task); err != nil {
				return "", nil, err
			}
		}
		return "running", &contract.DeploymentStepCall{App: app, Job: work.JobID, Task: id, Actor: work.Actor, Binding: work.Binding, Attempt: step.StageAttempt, ModelFile: order}, nil
	}
	observations, err := s.IACAgent.ModelFiles.Observe(ctx, tx, *order, step.Leases)
	err = ModelFileBusinessError(err)
	var business contract.ModelError
	if errors.As(err, &business) {
		return finish("fail", business.Error())
	}
	if err != nil {
		return "", nil, err
	}
	state := ModelFileOutcome(*order, observations)
	previous := step.Observations
	step.Observations = observations
	switch state {
	case "success":
		return finish(state, "所有目标节点已确认文件摘要、属主、属组及权限")
	case "fail":
		return finish(state, "存在失败或无效的文件回执")
	case "timeout":
		return finish(state, "文件分发超时")
	}
	if !now.Before(order.Deadline) {
		return finish("timeout", "文件分发超时")
	}
	if !reflect.DeepEqual(previous, observations) || task.String("status") != "running" {
		work.FileSteps[id] = step
		if err := rc.UpdateRuntimeWorkInputs(ctx, tx, work, work.Inputs); err != nil {
			return "", nil, err
		}
		err = s.projectModelFile(ctx, tx, work, task, step, now)
	}
	return "running", nil, err
}

func ModelFileReceiptMatches(order contract.ModelFileOrder, receipt *contract.ModelFileReceipt) bool {
	return receipt != nil && receipt.OwnerPrimaryGroup && receipt.User == order.User && receipt.Target == order.Target && receipt.SHA256 == order.SHA256 && receipt.Mode == fmt.Sprintf("%04o", order.Mode)
}

func ModelFileOutcome(order contract.ModelFileOrder, results map[string]contract.ModelFileObservation) string {
	if len(results) != len(order.Hosts) || len(order.Hosts) == 0 {
		return "fail"
	}
	aggregate := "success"
	for _, host := range order.Hosts {
		current := results[host]
		switch current.State {
		case "success":
			if !ModelFileReceiptMatches(order, current.Receipt) {
				return "fail"
			}
		case "queued", "running":
			if aggregate == "success" {
				aggregate = "running"
			}
		case "timeout":
			aggregate = "timeout"
		default:
			return "fail"
		}
	}
	return aggregate
}

func (s Service) finishModelFile(ctx context.Context, tx *sql.Tx, work runconfig.RuntimeWork, task contract.Document, step contract.ModelFileStep, state, message string, now time.Time) error {
	id := task.String("taskId")
	if state != "success" && step.Order != nil && len(step.Leases) > 0 && s.IACAgent.ModelFiles.Cancel != nil {
		if err := s.IACAgent.ModelFiles.Cancel(ctx, tx, *step.Order); err != nil {
			return ModelFileBusinessError(err)
		}
	}
	step.Result, step.Message, step.StageAttempt = state, message, ""
	work.FileSteps[id] = step
	if err := runconfig.New(s.Service).UpdateRuntimeWorkInputs(ctx, tx, work, work.Inputs); err != nil {
		return err
	}
	return s.projectModelFile(ctx, tx, work, task, step, now)
}

func (s Service) projectModelFile(ctx context.Context, tx *sql.Tx, work runconfig.RuntimeWork, task contract.Document, step contract.ModelFileStep, now time.Time) error {
	id := task.String("taskId")
	if step.Order == nil {
		_, err := runconfig.FinishControlStep(ctx, tx, work.AppID, id, task, step.Result, step.Message, "endLog", now)
		return err
	}
	order := step.Order
	stamp := now.Format(contract.TimeFormat)
	if task.String("startDate") == "" || task.String("startDate") == "-" {
		task["startDate"] = stamp
	}
	state := "running"
	if step.Result != "" {
		state = step.Result
		task["endDate"] = stamp
	} else {
		delete(task, "endDate")
	}
	task["status"], task["filePhase"], task["fileJobId"] = state, state, order.ID
	if step.Signature != "" {
		task["fileSignature"] = step.Signature
	}
	if err := contract.SaveDocument(ctx, tx, contract.TaskFamily, id, task); err != nil {
		return err
	}
	for _, host := range order.Hosts {
		logID := contract.ResourceNetworkID("model-file-host-log-v1", id, host)
		observed := step.Observations[host]
		hostState := observed.State
		if hostState == "" {
			hostState = "queued"
		}
		if step.Result != "" && hostState != "success" && hostState != "fail" && hostState != "timeout" {
			hostState = step.Result
		}
		if hostState == "canceled" || hostState == "failed" {
			hostState = "fail"
		}
		if hostState == "success" && !ModelFileReceiptMatches(*order, observed.Receipt) {
			hostState = "fail"
		}
		logDoc, err := contract.FindDocument(ctx, tx, contract.TaskLogFamily, logID, "logId", work.AppID, false)
		if errors.Is(err, sql.ErrNoRows) {
			logDoc = contract.Document{"logId": logID, "taskId": id, "taskType": "sendFile", "appId": work.AppID, "hostName": host, "hostIp": order.Nodes[host].Address, "startDate": task["startDate"]}
		} else if err != nil {
			return err
		}
		entries := logDoc.Objects("execResult")
		appendEvent := func(kind, status, msg string) {
			entries = append(entries, contract.Document{"time": stamp, "message": msg, "msg": msg, "status": status, "logType": kind})
		}
		if logDoc["signature"] == nil && step.Signature != "" {
			status := "success"
			if step.Signature == "unverified" {
				status = "fail"
			} else if step.Signature == "unconfigured" {
				status = "skipped"
			}
			appendEvent("signature", status, map[string]string{"verified": "文件签名通过", "unverified": "文件签名未通过", "unconfigured": "未配置文件签名"}[step.Signature])
			logDoc["signature"] = step.Signature
		}
		if lease := step.Leases[host]; lease != "" {
			logDoc["jid"] = lease
		}
		if logDoc.String("status") != hostState || len(entries) == 0 {
			msg := map[string]string{"queued": "等待目标节点领取文件", "running": "目标节点已领取文件", "success": "节点已确认写入文件及 SHA-256", "fail": "文件分发失败", "timeout": "文件分发超时"}[hostState]
			if hostState != "success" && step.Message != "" {
				msg = step.Message
			}
			appendEvent("sendFile", hostState, msg)
			if hostState == "success" {
				r := observed.Receipt
				appendEvent("chown", "success", "已确认属主、主组及权限 "+r.Mode)
				logDoc["sha256"], logDoc["targetPath"], logDoc["execUser"], logDoc["fileMode"], logDoc["ownerPrimaryGroup"] = r.SHA256, r.Target, r.User, r.Mode, r.OwnerPrimaryGroup
			}
		}
		if contract.TerminalJob(hostState) && logDoc.String("endDate") == "" {
			logDoc["endDate"] = stamp
		}
		logDoc["status"], logDoc["execResult"] = hostState, entries
		if err := contract.SaveDocument(ctx, tx, contract.TaskLogFamily, logID, logDoc); err != nil {
			return err
		}
	}
	return nil
}

func ValidModelFileLeases(order contract.ModelFileOrder, leases map[string]string) bool {
	if len(leases) != len(order.Hosts) {
		return false
	}
	seen := map[string]bool{}
	for _, host := range order.Hosts {
		id := leases[host]
		if id == "" || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

// SendModelFileStage runs outside the model write lock to stream, verify, and
// queue the file transfer attempt.
func (s Service) SendModelFileStage(ctx context.Context, call contract.DeploymentStepCall) error {
	order := *call.ModelFile
	active, cancel := context.WithDeadline(ctx, order.Deadline)
	defer cancel()
	tx, err := s.DB.BeginTx(active, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var acquired bool
	err = tx.QueryRowContext(active, `SELECT pg_try_advisory_xact_lock(hashtextextended(current_schema()||':model-file-staging:'||$1,0))`, order.ID).Scan(&acquired)
	if err != nil || !acquired {
		return err
	}
	rc := runconfig.New(s.Service)
	loadStep := func() (runconfig.RuntimeWork, contract.ModelFileStep, bool, error) {
		work, found, err := rc.ReadRuntimeWork(active, tx, call.Job, call.App)
		step, ok := work.FileSteps[call.Task]
		return work, step, found && ok && work.Actor == call.Actor && work.Binding == call.Binding && step.Result == "" && len(step.Leases) == 0 && step.Order != nil && step.Order.ID == order.ID && step.StageAttempt == call.Attempt, err
	}
	work, _, valid, err := loadStep()
	if err != nil || !valid {
		return err
	}
	rule, found := s.IACAgent.Files[order.Registration]
	if !found || !s.IACAgent.Files.AdmitsModelFile(order) {
		err = contract.ModelError("模型文件登记已删除或变更")
	}
	signature := ""
	var size int64
	if err == nil {
		allowed, _, e := s.ModelFileGraphAllowed(active, tx, work, order)
		if e != nil || !allowed {
			return e
		}
		source, length, e := s.OpenIACFile(active, rule)
		if e == nil {
			size = length
			e = StageVerifiedIACFile(active, tx, source, length, order.SHA256)
			closeErr := source.Close()
			if e == nil && size < 0 {
				e = tx.QueryRowContext(active, "SELECT coalesce(sum(octet_length(contents)),0) FROM pg_temp."+store.LegacyTablePrefix+"incoming_parts").Scan(&size)
			}
			if e == nil && closeErr != nil {
				e = contract.ModelError("读取登记文件时中断")
			}
		}
		err = e
	}
	if err == nil {
		key := ""
		if rule.Source == "s3" {
			key = rule.Reference
		}
		signature, err = CheckModelFileSignature(active, order.App, order.Actor, key, order.SHA256, rule.Signature)
	}
	if err == nil {
		err = contract.LockModelWrites(active, tx)
	}
	if err == nil {
		var step contract.ModelFileStep
		work, step, valid, err = loadStep()
		if err != nil || !valid {
			return err
		}
		allowed, _, e := s.ModelFileGraphAllowed(active, tx, work, order)
		if e != nil || !allowed {
			return e
		}
		step.Leases, err = s.IACAgent.ModelFiles.Queue(active, tx, order)
		err = ModelFileBusinessError(err)
		if err == nil && !ValidModelFileLeases(order, step.Leases) {
			err = contract.ModelError("文件传输未得到全部主机的唯一租约")
		}
		if err == nil {
			step.Signature, step.StageAttempt = signature, ""
			work.FileSteps[call.Task] = step
			if err = rc.UpdateRuntimeWorkInputs(active, tx, work, work.Inputs); err != nil {
				return err
			}
			task, e := runconfig.ReadResourceJobTask(active, tx, call.App, call.Job, call.Task)
			if e != nil {
				return e
			}
			task["fileSize"] = strconv.FormatInt(size, 10)
			hosts := make([]contract.Document, 0, len(order.Hosts))
			for _, name := range order.Hosts {
				hosts = append(hosts, contract.Document{"hostName": name, "ip": order.Nodes[name].Address})
			}
			body := contract.Document{"stepName": task.String("taskName"), "stepType": "sendFile", "hostInfos": hosts, "targetPath": order.Target, "execUser": order.User, "fileSize": task["fileSize"], "sourceType": rule.Source}
			switch rule.Source {
			case "attachment":
				body["filePath"] = rule.Reference
			case "s3":
				body["s3FilePath"] = rule.Reference
			}
			if err = runconfig.StoreControlBody(task, body); err != nil {
				return err
			}
			if rule.Source == "s3" {
				task["s3FilePath"] = rule.Reference
			}
			if e = s.projectModelFile(active, tx, work, task, step, time.Now()); e != nil {
				return e
			}
			job, e := contract.FindDocument(active, tx, contract.ModelJobFamily, call.Job, "jobId", call.App, false)
			if e != nil {
				return e
			}
			job["modelFileQueued"] = call.Task
			if e = contract.SaveDocument(active, tx, contract.ModelJobFamily, call.Job, job); e != nil {
				return e
			}
			return tx.Commit()
		}
	}
	tx.Rollback()
	var business contract.ModelError
	if !errors.As(err, &business) {
		return err
	}
	return s.failModelFileStage(ctx, call, business.Error())
}

func (s Service) failModelFileStage(ctx context.Context, call contract.DeploymentStepCall, message string) error {
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	work, ok, err := runconfig.New(s.Service).ReadRuntimeWork(ctx, tx, call.Job, call.App)
	if err != nil || !ok {
		return err
	}
	step := work.FileSteps[call.Task]
	if step.Result != "" || len(step.Leases) != 0 || step.StageAttempt != call.Attempt || step.Order == nil || step.Order.ID != call.ModelFile.ID {
		return nil
	}
	allowed, _, err := s.ModelFileGraphAllowed(ctx, tx, work, *step.Order)
	if err != nil || !allowed {
		return err
	}
	task, err := runconfig.ReadResourceJobTask(ctx, tx, call.App, call.Job, call.Task)
	if err != nil {
		return err
	}
	if err = s.finishModelFile(ctx, tx, work, task, step, "fail", message, time.Now()); err != nil {
		return err
	}
	return tx.Commit()
}
