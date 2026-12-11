package group

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/install"
	"hiops/internal/deploy/modelfile"
	"hiops/internal/deploy/runconfig"
	"hiops/internal/deploy/stack"
	"hiops/internal/deploy/step"
	"hiops/internal/execution"
)

const maxJobReconcileErrors = 5

func jobReconcileBackoff(errCount int) time.Duration {
	if errCount < 1 {
		errCount = 1
	}
	shift := errCount - 1
	if shift > 4 {
		shift = 4
	}
	d := contract.ControlPollDelay << uint(shift)
	if d > time.Minute {
		return time.Minute
	}
	return d
}

func docErrorCount(doc contract.Document) int {
	switch v := doc["reconcileErrorCount"].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(v))
		return n
	default:
		return 0
	}
}

// reconcileLocalControls polls durable job graphs, the local counterpart to
// initCheck plus the start/sleep listeners. External tasks remain driven by
// their existing provider. No message is dispatched from this reconciler.
// Per-job errors are isolated to the failing job (recorded with error count,
// backoff, and manual-intervention cap) so one broken job never stalls or
// triggers environment-wide scheduler backoff for healthy jobs (问题 27).
func (s Service) ReconcileLocalControls(ctx context.Context, app string, authorized func(context.Context, string) (bool, error)) error {
	const candidates = `SELECT d.id,coalesce(d.payload->>'createBy','')
 FROM deploy_stacks d WHERE d.family=$1 AND d.payload->>'appId'=$2
 AND coalesce(d.payload->>'manualIntervention','')<>'true'
 AND (coalesce(d.payload->>'reconcileNextRetryAt','')='' OR d.payload->>'reconcileNextRetryAt'<=$4)
 AND (lower(d.payload->>'status') IN ('create','running') OR
   (d.payload->>'status'='stop' AND d.payload->>'runtimeGlobalWork'='true' AND (d.payload->>'modelFileCheckAt'<=$3 OR d.payload->>'modelScriptCheckAt'<=$3)) OR
   (d.payload->>'status'='stop' AND d.payload->>'runtimeGlobalWork'='true' AND d.payload->>'runtimeAwaitingReceipt'='true'))
 AND coalesce(d.payload->>'executor','')='' AND coalesce(d.payload->>'providerJobId','')=''
 AND coalesce(d.payload->>'createBy','')<>''
 AND coalesce(d.payload->>'controlCheckedAt','') < $3
 AND (d.payload->>'runtimeGlobalWork' IS DISTINCT FROM 'true' AND EXISTS (
    SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(d.payload->'taskList')='array'
      THEN d.payload->'taskList' ELSE '[]'::jsonb END) ref
    WHERE lower(ref->>'taskType') IN ('startstep','sleepstep','app','common'))`
	const privateWork = ` OR (d.payload->>'runtimeGlobalWork'='true' AND EXISTS (
    SELECT 1 FROM deploy_runtime_works w
    WHERE w.job_id=d.id AND w.app_id=$2 AND w.actor=d.payload->>'createBy'))`
	const order = `) ORDER BY coalesce(d.payload->>'controlCheckedAt',''),d.seq LIMIT 64`
	now := time.Now()
	cutoff := contract.WorkerTimestamp(now.Add(-contract.ControlPollDelay))
	nowStamp := contract.WorkerTimestamp(now)
	rows, err := s.DB.QueryContext(ctx, candidates+privateWork+order, contract.ModelJobFamily, app, cutoff, nowStamp)
	var pgError *pq.Error
	if errors.As(err, &pgError) && pgError.Code == "42P01" {
		// Historical stores may contain only the original deployment documents.
		rows, err = s.DB.QueryContext(ctx, candidates+order, contract.ModelJobFamily, app, cutoff, nowStamp)
	}
	if err != nil {
		return err
	}
	type candidate struct{ id, actor string }
	var batch []candidate
	for rows.Next() {
		var item candidate
		if err := rows.Scan(&item.id, &item.actor); err != nil {
			rows.Close()
			return err
		}
		batch = append(batch, item)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range batch {
		if err := ctx.Err(); err != nil {
			return err
		}
		ok, err := authorized(ctx, item.actor)
		if err == nil {
			err = s.AdvanceLocalControl(ctx, app, item.id, item.actor, ok, time.Now())
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Printf("deploy reconcile error app=%s job=%s actor=%s: %v", app, item.id, item.actor, err)
			if recErr := s.recordJobReconcileFailure(ctx, app, item.id, err, time.Now()); recErr != nil {
				log.Printf("deploy reconcile record-failure app=%s job=%s: %v", app, item.id, recErr)
			}
		}
	}
	return nil
}

func (s Service) recordJobReconcileFailure(ctx context.Context, app, id string, cause error, now time.Time) error {
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	job, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, id, "jobId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if job["manualIntervention"] == true {
		return nil
	}
	count := docErrorCount(job) + 1
	job["reconcileErrorCount"] = count
	job["reconcileLastError"] = fmt.Sprintf("作业 %s 对账失败：%s", id, cause.Error())
	job["controlCheckedAt"] = contract.WorkerTimestamp(now)
	if count >= maxJobReconcileErrors {
		endStamp := now.Format(contract.TimeFormat)
		reason := fmt.Sprintf("作业 %s 连续对账失败 %d 次（需人工处理）：%s", id, count, cause.Error())
		job["status"] = "fail"
		job["manualIntervention"] = true
		job["manualInterventionReason"] = reason
		job["message"] = reason
		job["endDate"] = endStamp
		delete(job, "reconcileNextRetryAt")
		log.Printf("deploy reconcile manual_intervention app=%s job=%s errors=%d reason=%s", app, id, count, reason)
		_, _ = runconfig.UpdateRunFromMember(ctx, tx, app, job, endStamp)
	} else {
		job["reconcileNextRetryAt"] = contract.WorkerTimestamp(now.Add(jobReconcileBackoff(count)))
	}
	if err := contract.SaveDocument(ctx, tx, contract.ModelJobFamily, id, job); err != nil {
		return err
	}
	return tx.Commit()
}

func (s Service) AdvanceLocalControl(ctx context.Context, app, id, actor string, permitted bool, now time.Time) error {
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	job, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, id, "jobId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	pausedFile := job.String("status") == "stop" && job["runtimeGlobalWork"] == true && job.String("modelFilePending") != ""
	pausedScript := job.String("status") == "stop" && job["runtimeGlobalWork"] == true && job.String("modelScriptPending") != ""
	observingStop := pausedFile || pausedScript || (job.String("status") == "stop" || contract.SupportsModelMinion(contract.DeploymentDriver(job)) && job.String("status") == "fail") &&
		job["runtimeGlobalWork"] == true && job["runtimeAwaitingReceipt"] == true
	if contract.TerminalJob(job.String("status")) && !observingStop || job.String("createBy") != actor || contract.ExternallyDispatchedJob(job) ||
		job.String("executor") != "" || !contract.ControlPlugin(contract.DeploymentDriver(job)) ||
		job.String("controlCheckedAt") >= contract.WorkerTimestamp(now.Add(-contract.ControlPollDelay)) {
		return nil
	}
	job["controlCheckedAt"] = contract.WorkerTimestamp(now)
	if !permitted {
		if job["runtimeGlobalWork"] == true {
			if err := step.New(s.Service).RetireRevokedConfigUpdates(ctx, tx, app, job, now); err != nil {
				return err
			}
			if err := modelfile.New(s.Service).RetireRevokedModelFiles(ctx, tx, app, job, now); err != nil {
				return err
			}
			if err := step.New(s.Service).RetireRevokedModelScripts(ctx, tx, app, job, now); err != nil {
				return err
			}
		}
		if contract.SupportsModelMinion(contract.DeploymentDriver(job)) && job["runtimeGlobalWork"] == true {
			if err := install.New(s.Service).RetireRevokedModelInstall(ctx, tx, app, job, now); err != nil {
				return err
			}
		}
		if err := contract.SaveDocument(ctx, tx, contract.ModelJobFamily, id, job); err != nil {
			return err
		}
		return tx.Commit()
	}
	run, owned, err := runconfig.ControlRun(ctx, tx, app, job, !observingStop)
	if err != nil {
		return err
	}
	if !owned || !observingStop && run != nil && contract.TerminalJob(run.String("status")) {
		if err := contract.SaveDocument(ctx, tx, contract.ModelJobFamily, id, job); err != nil {
			return err
		}
		return tx.Commit()
	}
	if job["runtimeGlobalWork"] == true && !observingStop {
		work, found, err := runconfig.New(s.Service).ReadRuntimeWork(ctx, tx, id, app)
		if err != nil {
			return err
		}
		if found && work.UpdateConfigBinding != "" && work.UpdateConfigGraph != step.ModelUpdateConfigGraph(job, job.Objects("taskList")) {
			return nil
		}
		if found && work.FileBinding != "" && work.FileGraph != modelfile.ModelFileGraphBinding(job, job.Objects("taskList")) {
			return nil
		}
		if found && work.ScriptBinding != "" && work.ScriptGraph != step.ModelScriptGraphBinding(job, job.Objects("taskList")) {
			return nil
		}
		if found && work.APIBinding != "" && work.APIGraph != step.ModelSendAPIGraphBinding(job, job.Objects("taskList")) {
			return nil
		}
		if found && work.ResourceBinding != "" && work.ResourceGraph != step.ModelResourceGraphBinding(job, job.Objects("taskList")) {
			return nil
		}
		if found && work.Actor == actor && work.ProtectedDefaults && !(job["runtimeAwaitingReceipt"] == true && work.PendingTask.Valid) {
			allowed, err := s.canDecryptDeploymentDefaults(ctx, tx, actor)
			if err != nil {
				return err
			}
			if !allowed {
				if err := contract.SaveDocument(ctx, tx, contract.ModelJobFamily, id, job); err != nil {
					return err
				}
				return tx.Commit()
			}
		}
	}
	var state string
	var outgoing *contract.DeploymentStepCall
	if pausedFile {
		err = modelfile.New(s.Service).ExpireStoppedModelFile(ctx, tx, app, job, now)
	} else if pausedScript {
		err = step.New(s.Service).ExpireStoppedModelScript(ctx, tx, app, job, now)
	} else if observingStop {
		// Stopped jobs may observe an already dispatched item. They never
		// advance to another task or issue a new write.
		var id string
		err = tx.QueryRowContext(ctx, `SELECT pending_task FROM deploy_runtime_works
 WHERE job_id=$1 AND app_id=$2 AND actor=$3 AND pending_task IS NOT NULL`, job.String("jobId"), app, actor).Scan(&id)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			delete(job, "runtimeAwaitingReceipt")
			err = nil
		case err == nil:
			var task contract.Document
			task, err = runconfig.ReadResourceJobTask(ctx, tx, app, job.String("jobId"), id)
			if err == nil && task.String("taskType") == "installMinion" {
				_, err = install.New(s.Service).AdvanceModelInstall(ctx, tx, app, id, job, task, run, now)
			}
		}
	} else {
		state, outgoing, err = s.advanceControlSteps(ctx, tx, app, job, run, now)
	}
	if err != nil {
		return err
	}
	if state != "" {
		job["status"] = state
		if contract.TerminalJob(state) {
			endStamp := now.Format(contract.TimeFormat)
			job["endDate"] = endStamp
			if _, err = runconfig.UpdateRunFromMember(ctx, tx, app, job, endStamp); err != nil {
				return err
			}
			var hasLocks bool
			if tx.QueryRowContext(ctx, `SELECT to_regclass('exec_target_locks') IS NOT NULL`).Scan(&hasLocks) == nil && hasLocks {
				if err = execution.ReleaseTargetLocksTx(ctx, tx, id); err != nil {
					return err
				}
			}
		} else if job.String("startDate") == "" || job.String("startDate") == "-" {
			job["startDate"] = now.Format(contract.TimeFormat)
		}
	}
	delete(job, "reconcileErrorCount")
	delete(job, "reconcileLastError")
	delete(job, "reconcileNextRetryAt")
	if err = contract.SaveDocument(ctx, tx, contract.ModelJobFamily, id, job); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if outgoing != nil {
		return s.SendDeploymentStep(ctx, *outgoing)
	}
	return nil
}

func (s Service) advanceControlSteps(ctx context.Context, tx *sql.Tx, app string, job, run contract.Document, now time.Time) (string, *contract.DeploymentStepCall, error) {
	steps := job.Objects("taskList")
	if len(steps) == 0 || len(steps) > 1000 {
		return "", nil, nil
	}
	for _, ref := range steps {
		id, kind := ref.String("taskId"), strings.ToLower(ref.String("taskType"))
		if id == "" {
			return "", nil, nil
		}
		if kind == "common" || kind == "app" {
			state, err := s.advanceControlChild(ctx, tx, app, job, ref)
			if err != nil || state != "success" {
				return state, nil, err
			}
			continue
		}
		task, err := runconfig.ReadResourceJobTask(ctx, tx, app, job.String("jobId"), id)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil, nil
		}
		if err != nil {
			return "", nil, err
		}
		if !strings.EqualFold(task.String("taskType"), kind) {
			return "", nil, nil
		}
		// Pre-v83 local admissions could omit the deadline on their task.
		// The original StepsTypeCheckHelp copies the parent job's seconds.
		if task.String("timeOut") == "" && job.String("timeOut") != "" {
			task["timeOut"] = job["timeOut"]
		}
		state := strings.ToLower(task.String("status"))
		// Model installation advances only from the private plan. Its public
		// status and execution body are also used by imports and operators.
		if kind == "installminion" && job["runtimeGlobalWork"] == true && contract.SupportsModelMinion(contract.DeploymentDriver(job)) {
			state, err = install.New(s.Service).AdvanceModelInstall(ctx, tx, app, id, job, task, run, now)
			if err != nil || state != "success" {
				return contract.ControlJobOutcome(state), nil, err
			}
			continue
		}
		if kind == "updateconfig" && job["runtimeGlobalWork"] == true {
			state, err = step.New(s.Service).AdvanceModelUpdateConfig(ctx, tx, job, task, run, now)
			if err != nil || state != "success" {
				return contract.ControlJobOutcome(state), nil, err
			}
			continue
		}
		if kind == "sendfile" && job["runtimeGlobalWork"] == true {
			state, call, err := modelfile.New(s.Service).AdvanceModelFile(ctx, tx, job, task, run, now)
			if err != nil || call != nil || state != "success" {
				return contract.ControlJobOutcome(state), call, err
			}
			continue
		}
		if (kind == "script" || contract.IsBuiltinScriptStepLower(kind)) && job["runtimeGlobalWork"] == true {
			state, err = step.New(s.Service).AdvanceModelScript(ctx, tx, job, task, run, now)
			if err != nil || state != "success" {
				return contract.ControlJobOutcome(state), nil, err
			}
			continue
		}
		if kind == "sendapi" && job["runtimeGlobalWork"] == true {
			if work, found, werr := runconfig.New(s.Service).ReadRuntimeWork(ctx, tx, job.String("jobId"), app); werr == nil && found {
				if _, isRemoteScript := work.ScriptSteps[task.String("taskId")]; isRemoteScript {
					state, err = step.New(s.Service).AdvanceModelScript(ctx, tx, job, task, run, now)
					if err != nil || state != "success" {
						return contract.ControlJobOutcome(state), nil, err
					}
					continue
				}
			}
			state, call, err := step.New(s.Service).AdvanceModelSendAPI(ctx, tx, job, task, run, now)
			if err != nil || call != nil || state != "success" {
				return contract.ControlJobOutcome(state), call, err
			}
			continue
		}
		if contract.IsModelResourceStepLower(kind) && job["runtimeGlobalWork"] == true {
			state, call, err := step.New(s.Service).AdvanceModelResource(ctx, tx, job, task, run, now)
			if err != nil || call != nil || state != "success" {
				return contract.ControlJobOutcome(state), call, err
			}
			continue
		}
		if kind == "createstack" && job["runtimeGlobalWork"] == true {
			state, err = stack.New(s.Service).AdvanceCatalogStep(ctx, tx, app, id, job, task, now)
			if err != nil || state != "success" {
				return contract.ControlJobOutcome(state), nil, err
			}
			continue
		}
		if state == "success" {
			continue
		}
		if contract.TerminalJob(state) {
			return contract.ControlJobOutcome(state), nil, nil
		}
		if job["runtimeGlobalWork"] == true {
			body, err := runconfig.ReadResourceExecution(task)
			if err != nil {
				return "", nil, err
			}
			if body["disable"] == true {
				if _, err := runconfig.FinishControlStep(ctx, tx, app, id, task, "success", "步骤已禁用，跳过", "endLog", now); err != nil {
					return "", nil, err
				}
				continue
			}
		}
		switch kind {
		case "startstep":
			state, err = runconfig.FinishControlStep(ctx, tx, app, id, task, "success", "发送启动命令", "startStep", now)
		case "sleepstep":
			state, err = s.advanceControlWait(ctx, tx, app, id, task, job, run, now)
		default:
			return "", nil, nil
		}
		if err != nil || state != "success" {
			return contract.ControlJobOutcome(state), nil, err
		}
	}
	return "success", nil, nil
}

func (s Service) advanceControlChild(ctx context.Context, tx *sql.Tx, app string, parent, ref contract.Document) (string, error) {
	id := ref.String("taskId")
	child, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, id, "jobId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	parentID := parent.String("jobId")
	if !runconfig.LinkedControlChild(parent, child) {
		return "", nil
	}
	state := strings.ToLower(child.String("status"))
	if contract.TerminalJob(state) {
		if state == "success" && ref["controlOutputsMerged"] != true {
			if err := s.mergeControlChildInputs(ctx, tx, app, parent, child); err != nil {
				return "", err
			}
			ref["controlOutputsMerged"] = true
		}
		return contract.ControlJobOutcome(state), nil
	}
	if state != "create" && state != "running" || contract.ExternallyDispatchedJob(child) || child.String("executor") != "" ||
		!contract.ControlPlugin(contract.DeploymentDriver(child)) {
		return "", nil
	}
	if child.String("controlReleasedBy") == "" {
		if state == "create" && parent["inputParams"] != nil {
			if child["runtimeGlobalWork"] == true {
				if err := s.mergeControlChildInputs(ctx, tx, app, child, parent); err != nil {
					return "", err
				}
			} else {
				child["inputParams"] = parent["inputParams"]
			}
		}
		child["controlReleasedBy"] = parentID
		if err := contract.SaveDocument(ctx, tx, contract.ModelJobFamily, id, child); err != nil {
			return "", err
		}
	}
	return "running", nil
}

func (s Service) mergeControlChildInputs(ctx context.Context, tx *sql.Tx, app string, parent, child contract.Document) error {
	old, work, err := runconfig.New(s.Service).ControlInputs(ctx, tx, app, parent)
	if err != nil {
		return err
	}
	output, source, err := runconfig.New(s.Service).ControlInputs(ctx, tx, app, child)
	if err != nil {
		return err
	}
	for name, value := range output {
		// Current local synchronous records intentionally omit values.
		if value["value"] != nil || value["mapped"] == true || old[name] == nil {
			old[name] = value
		}
	}
	if work != nil && source != nil && work.MinionBinding != "" && work.MinionBinding == source.MinionBinding &&
		work.Actor == source.Actor && work.Action == source.Action {
		for name, host := range source.MinionOutputs {
			if runconfig.VerifiedInstallHostMatches(host, output[name]) {
				work.PublishModelInstallOutput(old, name, host)
			}
		}
	}
	return runconfig.New(s.Service).WriteControlInputs(ctx, tx, parent, work, old)
}

func (s Service) advanceControlWait(ctx context.Context, tx *sql.Tx, app, id string, task, job, run contract.Document, now time.Time) (string, error) {
	if runconfig.ControlTimedOut(task, now) {
		return runconfig.FinishControlStep(ctx, tx, app, id, task, "timeout", "执行超时!", "TimeOut", now)
	}
	body := contract.ObjectField(task, "execBody")
	if body == nil {
		body, _ = contract.DecodeDocument([]byte(task.String("execBody")))
	}
	if body == nil {
		return runconfig.FinishControlStep(ctx, tx, app, id, task, "fail", "sleepTask get no exeBody", "endLog", now)
	}
	failedInput := func(err error) (string, error) {
		var invalid contract.ModelError
		if errors.As(err, &invalid) {
			return runconfig.FinishControlStep(ctx, tx, app, id, task, "fail", invalid.Error(), "endLog", now)
		}
		return "", err
	}
	input, work, err := runconfig.New(s.Service).ControlInputs(ctx, tx, app, job)
	if err != nil {
		return failedInput(err)
	}
	expression := body.String("skip")
	var related []string
	peers := map[string][]*contract.DeploymentJob{}
	if run != nil && strings.Contains(expression, ".") && runconfig.ControlVariable.MatchString(expression) {
		model, err := runconfig.SavedControlModel(ctx, tx, app, job)
		if err != nil {
			return "", err
		}
		related = runconfig.ReferencedControlModels(expression, model)
		sources, err := runconfig.New(s.Service).OwnedControlJobs(ctx, tx, app, run, related)
		if err != nil {
			return failedInput(err)
		}
		for _, source := range sources {
			modelID := source.Job.String("amId")
			peers[modelID] = append(peers[modelID], source)
		}
	}
	skip, err := runconfig.ResolveControlSkip(body, input, related, peers)
	if err != nil {
		return failedInput(err)
	}
	if body.String("skip") != expression {
		if err := runconfig.StoreControlBody(task, body); err != nil {
			return "", err
		}
	}
	if skip {
		return runconfig.FinishControlStep(ctx, tx, app, id, task, "success", "skip=true,步骤跳过", "endLog", now)
	}
	if run == nil {
		return runconfig.FinishControlStep(ctx, tx, app, id, task, "success", "模板独立运行，步骤跳过", "endLog", now)
	}
	state, sources, err := s.readControlSignals(ctx, tx, app, run, body)
	if err != nil {
		return failedInput(err)
	}
	switch state {
	case "success":
		if len(body.Objects("dependList")) != 0 {
			waiter := &contract.DeploymentJob{Job: job, Inputs: input}
			if err := mapWaitingOutputs(waiter, body, sources); err != nil {
				return failedInput(err)
			}
			for key := range waiter.Mapped {
				input[key]["mapped"] = true
			}
			if err := runconfig.New(s.Service).WriteControlInputs(ctx, tx, job, work, input); err != nil {
				return "", err
			}
		}
		return runconfig.FinishControlStep(ctx, tx, app, id, task, "success", "获取启动信号", "endLog", now)
	case "stop":
		return runconfig.FinishControlStep(ctx, tx, app, id, task, "stop", "依赖任务中止，等待结束", "endLog", now)
	default:
		return runconfig.FinishControlStep(ctx, tx, app, id, task, "running", "等待获取启动信号", "sleepStep", now)
	}
}

func (s Service) readControlSignals(ctx context.Context, tx *sql.Tx, app string, run, body contract.Document) (string, []*contract.DeploymentJob, error) {
	model, name := body.String("startAmId"), body.String("startName")
	if model == "" || name == "" {
		return "", nil, nil
	}
	sources, err := runconfig.New(s.Service).OwnedControlJobs(ctx, tx, app, run, []string{model})
	if err != nil {
		return "", nil, err
	}
	var successful, stopped, matched int
	for _, member := range sources {
		source := member.Job
		for _, ref := range source.Objects("taskList") {
			if !strings.EqualFold(ref.String("taskType"), "startStep") {
				continue
			}
			task, err := runconfig.ReadResourceJobTask(ctx, tx, app, source.String("jobId"), ref.String("taskId"))
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return "", nil, err
			}
			if !strings.EqualFold(task.String("taskType"), "startStep") || task.String("taskName") != name {
				continue
			}
			matched++
			if strings.EqualFold(task.String("status"), "success") {
				successful++
			}
			sourceState := strings.ToLower(source.String("status"))
			if sourceState == "stop" || sourceState == "fail" {
				stopped++
			}
		}
	}
	// The original returns success before testing a stopped producer if all
	// matching start receipts have already succeeded.
	if matched > 0 && matched == successful {
		return "success", sources, nil
	}
	if stopped > 0 {
		return "stop", nil, nil
	}
	return "", nil, nil
}

func (s Service) SendDeploymentStep(ctx context.Context, call contract.DeploymentStepCall) error {
	if call.ModelFile != nil {
		return modelfile.New(s.Service).SendModelFileStage(ctx, call)
	}
	if call.ModelSendAPI != nil {
		return step.New(s.Service).SendModelAPI(ctx, call)
	}
	if call.ModelResource != nil {
		return step.New(s.Service).SendModelResourceStep(ctx, call)
	}
	return nil
}
