package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hiops/internal/store"
	"reflect"
	"strconv"
	"time"
)

func modelFileGraphBinding(job document, steps []document) string {
	return deploymentGraphBinding("model-file-graph-v1", job, steps)
}

// The current graph and its private parent admissions must agree before a
// file may leave staging or be handed to a node. Paused work can report an
// existing delivery but cannot start another one.
func (s service) modelFileGraphAllowed(ctx context.Context, tx *sql.Tx, work runtimeWork, order ModelFileOrder) (bool, bool, error) {
	allowed, paused, err := modelStepGraphClaimAllowed(ctx, tx, order.Environment, order.App, order.Actor, order.ModelJob, order.ModelTask, "sendFile", s.provider)
	if err != nil || !allowed && !paused {
		return false, false, err
	}
	for id, depth := order.ModelJob, 0; id != ""; depth++ {
		if depth > 30 {
			return false, false, nil
		}
		job, err := findDocument(ctx, tx, modelJobFamily, id, "jobId", order.App, false)
		if err != nil {
			return false, false, err
		}
		if id != order.ModelJob {
			var ok bool
			work, ok, err = s.readRuntimeWork(ctx, tx, id, order.App)
			if err != nil || !ok {
				return false, false, err
			}
		}
		if work.actor != order.Actor || work.action != order.Action || work.fileBinding != modelFileBinding(order.Environment, order.App) || work.fileGraph != modelFileGraphBinding(job, job.objects("taskList")) {
			return false, false, nil
		}
		id = job.string("parentId")
	}
	return allowed, paused, nil
}

func (s service) advanceModelFile(ctx context.Context, tx *sql.Tx, job, task, run document, now time.Time) (string, *deploymentStepCall, error) {
	app, id := job.string("appId"), task.string("taskId")
	work, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil || !found {
		return "", nil, err
	}
	step, found := work.fileSteps[id]
	if !found || work.actor != job.string("createBy") || step.ModelID != job.string("amId") || !modelTaskMember(job, id, "sendFile") {
		return "", nil, nil
	}
	finish := func(state, message string) (string, *deploymentStepCall, error) {
		clearModelFileSchedule(job, id)
		err := s.finishModelFile(ctx, tx, work, task, step, state, message, now)
		return state, nil, err
	}
	if step.Disabled {
		if step.Result == "success" && task.string("status") == "success" {
			return "success", nil, nil
		}
		return finish("success", "步骤已禁用，跳过")
	}
	if work.fileBinding == "" || work.fileGraph != modelFileGraphBinding(job, job.objects("taskList")) {
		return "", nil, nil
	}
	if step.Result != "" {
		clearModelFileSchedule(job, id)
		if task.string("status") != step.Result {
			if err := s.projectModelFile(ctx, tx, work, task, step, now); err != nil {
				return "", nil, err
			}
		}
		return step.Result, nil, nil
	}
	if !s.modelFileTransportReady() || work.fileBinding != modelFileBinding(s.parameterEnvironment, app) {
		return finish("fail", "模型文件执行环境或登记已变更")
	}
	allowed, err := s.canDeployStack(ctx, tx, work.actor, work.action, true)
	if err != nil {
		return "", nil, err
	}
	if !allowed {
		return finish("fail", "文件步骤的原部署权限已撤销")
	}
	if step.Order == nil {
		order, err := s.resolveModelFileOrder(ctx, tx, work, job, task, run, step, now)
		var business modelError
		if errors.As(err, &business) {
			return finish("fail", business.Error())
		}
		if err != nil {
			return "", nil, err
		}
		step.Order = order
		step.StageAttempt = uuid()
		work.fileSteps[id] = step
		if err = s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
			return "", nil, err
		}
	}
	order := step.Order
	job["modelFilePending"], job["modelFileCheckAt"] = id, workerTimestamp(order.Deadline)
	if !s.iacAgent.Files.AdmitsModelFile(*order) {
		return finish("fail", "文件登记已删除或变更")
	}
	if len(step.Leases) == 0 {
		if !now.Before(order.Deadline) {
			return finish("timeout", "模型文件准备超时")
		}
		if task.string("status") != "running" {
			task["status"], task["startDate"], task["filePhase"] = "running", now.Format(timeFormat), "staging"
			delete(task, "endDate")
			if err = saveDocument(ctx, tx, taskFamily, id, task); err != nil {
				return "", nil, err
			}
		}
		return "running", &deploymentStepCall{app: app, job: work.jobID, task: id, actor: work.actor, binding: work.binding, attempt: step.StageAttempt, modelFile: order}, nil
	}
	observations, err := s.iacAgent.ModelFiles.Observe(ctx, tx, *order, step.Leases)
	err = modelFileBusinessError(err)
	var business modelError
	if errors.As(err, &business) {
		return finish("fail", business.Error())
	}
	if err != nil {
		return "", nil, err
	}
	state := modelFileOutcome(*order, observations)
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
	if !reflect.DeepEqual(previous, observations) || task.string("status") != "running" {
		work.fileSteps[id] = step
		if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
			return "", nil, err
		}
		err = s.projectModelFile(ctx, tx, work, task, step, now)
	}
	return "running", nil, err
}

func modelFileReceiptMatches(order ModelFileOrder, receipt *ModelFileReceipt) bool {
	return receipt != nil && receipt.OwnerPrimaryGroup && receipt.User == order.User && receipt.Target == order.Target && receipt.SHA256 == order.SHA256 && receipt.Mode == fmt.Sprintf("%04o", order.Mode)
}

func modelFileOutcome(order ModelFileOrder, results map[string]ModelFileObservation) string {
	if len(results) != len(order.Hosts) || len(order.Hosts) == 0 {
		return "fail"
	}
	aggregate := "success"
	for _, host := range order.Hosts {
		current := results[host]
		switch current.State {
		case "success":
			if !modelFileReceiptMatches(order, current.Receipt) {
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

func (s service) finishModelFile(ctx context.Context, tx *sql.Tx, work runtimeWork, task document, step modelFileStep, state, message string, now time.Time) error {
	id := task.string("taskId")
	if state != "success" && step.Order != nil && len(step.Leases) > 0 && s.iacAgent.ModelFiles.Cancel != nil {
		if err := s.iacAgent.ModelFiles.Cancel(ctx, tx, *step.Order); err != nil {
			return modelFileBusinessError(err)
		}
	}
	step.Result, step.Message, step.StageAttempt = state, message, ""
	work.fileSteps[id] = step
	if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
		return err
	}
	return s.projectModelFile(ctx, tx, work, task, step, now)
}

func (s service) projectModelFile(ctx context.Context, tx *sql.Tx, work runtimeWork, task document, step modelFileStep, now time.Time) error {
	id := task.string("taskId")
	if step.Order == nil {
		_, err := finishControlStep(ctx, tx, work.appID, id, task, step.Result, step.Message, "endLog", now)
		return err
	}
	order := step.Order
	stamp := now.Format(timeFormat)
	if task.string("startDate") == "" || task.string("startDate") == "-" {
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
	if err := saveDocument(ctx, tx, taskFamily, id, task); err != nil {
		return err
	}
	for _, host := range order.Hosts {
		logID := resourceNetworkID("model-file-host-log-v1", id, host)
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
		if hostState == "success" && !modelFileReceiptMatches(*order, observed.Receipt) {
			hostState = "fail"
		}
		log, err := findDocument(ctx, tx, taskLogFamily, logID, "logId", work.appID, false)
		if errors.Is(err, sql.ErrNoRows) {
			log = document{"logId": logID, "taskId": id, "taskType": "sendFile", "appId": work.appID, "hostName": host, "hostIp": order.Nodes[host].Address, "startDate": task["startDate"]}
		} else if err != nil {
			return err
		}
		entries := log.objects("execResult")
		appendEvent := func(kind, status, msg string) {
			entries = append(entries, document{"time": stamp, "message": msg, "msg": msg, "status": status, "logType": kind})
		}
		if log["signature"] == nil && step.Signature != "" {
			status := "success"
			if step.Signature == "unverified" {
				status = "fail"
			} else if step.Signature == "unconfigured" {
				status = "skipped"
			}
			appendEvent("signature", status, map[string]string{"verified": "文件签名通过", "unverified": "文件签名未通过", "unconfigured": "未配置文件签名"}[step.Signature])
			log["signature"] = step.Signature
		}
		if lease := step.Leases[host]; lease != "" {
			log["jid"] = lease
		}
		if log.string("status") != hostState || len(entries) == 0 {
			msg := map[string]string{"queued": "等待目标节点领取文件", "running": "目标节点已领取文件", "success": "节点已确认写入文件及 SHA-256", "fail": "文件分发失败", "timeout": "文件分发超时"}[hostState]
			if hostState != "success" && step.Message != "" {
				msg = step.Message
			}
			appendEvent("sendFile", hostState, msg)
			if hostState == "success" {
				r := observed.Receipt
				appendEvent("chown", "success", "已确认属主、主组及权限 "+r.Mode)
				log["sha256"], log["targetPath"], log["execUser"], log["fileMode"], log["ownerPrimaryGroup"] = r.SHA256, r.Target, r.User, r.Mode, r.OwnerPrimaryGroup
			}
		}
		if terminalJob(hostState) && log.string("endDate") == "" {
			log["endDate"] = stamp
		}
		log["status"], log["execResult"] = hostState, entries
		if err := saveDocument(ctx, tx, taskLogFamily, logID, log); err != nil {
			return err
		}
	}
	return nil
}

func validModelFileLeases(order ModelFileOrder, leases map[string]string) bool {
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

// A transfer-specific transaction lock disappears on process exit. Other
// workers can retry the same immutable attempt at the next reconciliation.
func (s service) sendModelFileStage(ctx context.Context, call deploymentStepCall) error {
	order := *call.modelFile
	active, cancel := context.WithDeadline(ctx, order.Deadline)
	defer cancel()
	tx, err := s.db.BeginTx(active, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var acquired bool
	err = tx.QueryRowContext(active, `SELECT pg_try_advisory_xact_lock(hashtextextended(current_schema()||':model-file-staging:'||$1,0))`, order.ID).Scan(&acquired)
	if err != nil || !acquired {
		return err
	}
	loadStep := func() (runtimeWork, modelFileStep, bool, error) {
		work, found, err := s.readRuntimeWork(active, tx, call.job, call.app)
		step, ok := work.fileSteps[call.task]
		return work, step, found && ok && work.actor == call.actor && work.binding == call.binding && step.Result == "" && len(step.Leases) == 0 && step.Order != nil && step.Order.ID == order.ID && step.StageAttempt == call.attempt, err
	}
	work, _, valid, err := loadStep()
	if err != nil || !valid {
		return err
	}
	rule, found := s.iacAgent.Files[order.Registration]
	if !found || !s.iacAgent.Files.AdmitsModelFile(order) {
		err = modelError("模型文件登记已删除或变更")
	}
	signature := ""
	var size int64
	if err == nil {
		allowed, _, e := s.modelFileGraphAllowed(active, tx, work, order)
		if e != nil || !allowed {
			return e
		}
		source, length, e := s.openIACFile(active, rule)
		if e == nil {
			size = length
			e = StageVerifiedIACFile(active, tx, source, length, order.SHA256)
			closeErr := source.Close()
			if e == nil && size < 0 {
				e = tx.QueryRowContext(active, "SELECT coalesce(sum(octet_length(contents)),0) FROM pg_temp."+store.LegacyTablePrefix+"incoming_parts").Scan(&size)
			}
			if e == nil && closeErr != nil {
				e = modelError("读取登记文件时中断")
			}
		}
		err = e
	}
	if err == nil {
		key := ""
		if rule.Source == "s3" {
			key = rule.Reference
		}
		signature, err = checkModelFileSignature(active, order.App, order.Actor, key, order.SHA256, rule.Signature)
	}
	if err == nil {
		err = lockModelWrites(active, tx)
	}
	if err == nil {
		var step modelFileStep
		work, step, valid, err = loadStep()
		if err != nil || !valid {
			return err
		}
		allowed, _, e := s.modelFileGraphAllowed(active, tx, work, order)
		if e != nil || !allowed {
			return e
		}
		step.Leases, err = s.iacAgent.ModelFiles.Queue(active, tx, order)
		err = modelFileBusinessError(err)
		if err == nil && !validModelFileLeases(order, step.Leases) {
			err = modelError("文件传输未得到全部主机的唯一租约")
		}
		if err == nil {
			step.Signature, step.StageAttempt = signature, ""
			work.fileSteps[call.task] = step
			if err = s.updateRuntimeWorkInputs(active, tx, work, work.inputs); err != nil {
				return err
			}
			task, e := readResourceJobTask(active, tx, call.app, call.job, call.task)
			if e != nil {
				return e
			}
			task["fileSize"] = strconv.FormatInt(size, 10)
			hosts := make([]document, 0, len(order.Hosts))
			for _, name := range order.Hosts {
				hosts = append(hosts, document{"hostName": name, "ip": order.Nodes[name].Address})
			}
			body := document{"stepName": task.string("taskName"), "stepType": "sendFile", "hostInfos": hosts, "targetPath": order.Target, "execUser": order.User, "fileSize": task["fileSize"], "sourceType": rule.Source}
			switch rule.Source {
			case "attachment":
				body["filePath"] = rule.Reference
			case "s3":
				body["s3FilePath"] = rule.Reference
			}
			if err = storeControlBody(task, body); err != nil {
				return err
			}
			if rule.Source == "s3" {
				task["s3FilePath"] = rule.Reference
			}
			if e = s.projectModelFile(active, tx, work, task, step, time.Now()); e != nil {
				return e
			}
			job, e := findDocument(active, tx, modelJobFamily, call.job, "jobId", call.app, false)
			if e != nil {
				return e
			}
			job["modelFileQueued"] = call.task
			if e = saveDocument(active, tx, modelJobFamily, call.job, job); e != nil {
				return e
			}
			return tx.Commit()
		}
	}
	// Roll back the staged bytes and every partial target before saving a
	// business failure in a fresh transaction. Database errors remain retryable.
	tx.Rollback()
	var business modelError
	if !errors.As(err, &business) {
		return err
	}
	return s.failModelFileStage(ctx, call, business.Error())
}

func (s service) failModelFileStage(ctx context.Context, call deploymentStepCall, message string) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	work, ok, err := s.readRuntimeWork(ctx, tx, call.job, call.app)
	if err != nil || !ok {
		return err
	}
	step := work.fileSteps[call.task]
	if step.Result != "" || len(step.Leases) != 0 || step.StageAttempt != call.attempt || step.Order == nil || step.Order.ID != call.modelFile.ID {
		return nil
	}
	allowed, _, err := s.modelFileGraphAllowed(ctx, tx, work, *step.Order)
	if err != nil || !allowed {
		return err
	}
	task, err := readResourceJobTask(ctx, tx, call.app, call.job, call.task)
	if err != nil {
		return err
	}
	if err = s.finishModelFile(ctx, tx, work, task, step, "fail", message, time.Now()); err != nil {
		return err
	}
	return tx.Commit()
}
