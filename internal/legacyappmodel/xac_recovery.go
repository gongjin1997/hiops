package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"liveops/internal/legacyobject"
)

// ReconcileXACReceiptPath attaches a site-confirmed ID to an existing
// handoff. It never prepares or sends a new deployment.
const ReconcileXACReceiptPath = DeployPrefix + "/reconcileXACReceipt"

const ReconcileComponentReceiptPath = DeployPrefix + "/reconcileComponentReceipt"

const ReconcileECRReceiptPath = DeployPrefix + "/reconcileECRReceipt"

type stackReceiptOperation struct {
	kind, path, idField, nameField, statusField, audit string
}

var xacReceiptOperation = stackReceiptOperation{xacStepType, ReconcileXACReceiptPath, "thirdJobId", "stackName", "stackStatus", "job.xac.reconcile"}
var componentReceiptOperation = stackReceiptOperation{componentStepType, ReconcileComponentReceiptPath, "componentJobId", "componentName", "componentStatus", "job.component.reconcile"}
var ecrReceiptOperation = stackReceiptOperation{ecrStepType, ReconcileECRReceiptPath, "repoId", "repoName", "repoStatus", "job.ecr.reconcile"}

type stackRecovery struct {
	call    deploymentStepCall
	entry   deploymentReceipt
	row     stackReceiptRow
	settled bool
}

func (s service) reconcileXACReceipt(r *http.Request, in document) (reply, error) {
	return s.reconcileStackReceipt(r, in, xacReceiptOperation)
}

func (s service) reconcileComponentReceipt(r *http.Request, in document) (reply, error) {
	return s.reconcileStackReceipt(r, in, componentReceiptOperation)
}

func (s service) reconcileECRReceipt(r *http.Request, in document) (reply, error) {
	return s.reconcileStackReceipt(r, in, ecrReceiptOperation)
}

func (s service) reconcileStackReceipt(r *http.Request, in document, op stackReceiptOperation) (reply, error) {
	ctx, app, actor := r.Context(), appID(r), r.Header.Get("userid")
	job, task, remote := in.string("jobId"), in.string("taskId"), in.string(op.idField)
	project := r.PathValue("project")
	idValid := validXACReceiptID(remote)
	if op.kind == ecrStepType {
		idValid = validECRID(remote)
	}
	if len(in) != 3 || !validXACAttempt(job) || !validXACAttempt(task) || !idValid ||
		app == "" || app != s.parameterApp || s.parameterEnvironment == "" || project != "" && project != s.parameterEnvironment {
		return reply{}, modelError("请提供本环境的" + stackStepLabel(op.kind) + "部署作业、步骤和第三方编号")
	}
	admin := r.Header.Get("LiveOps-Role") == "admin"
	initial, err := func() (*stackRecovery, error) {
		tx, err := s.lockWrites(ctx)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		return s.loadStackRecovery(ctx, tx, app, actor, admin, job, task, remote, op)
	}()
	if err != nil {
		return reply{}, err
	}
	if initial.settled {
		return op.reply(remote, initial.row.state), nil
	}
	call := initial.call
	var ok bool
	if (op.kind == ecrStepType || op.kind == componentStepType) && initial.row.remoteID == remote {
		// A prior create acknowledgement already bound this repository to
		// the attempt and tenant. A fresh correlation is only needed to
		// attach an ID that was missing from the modifying response.
		ok = true
	} else if m := call.stack.Input.Component; m != nil {
		site := s.provider.preparedComponentSite(app, m)
		if site.kube != nil {
			id, found, e := site.kube.recover(ctx, m.Spec, call.attempt)
			ok, err = found && id == remote, e
		} else {
			_, ok = site.queryRuntime(ctx, call.actor, call.attempt, remote, m, true)
		}
	} else if spec := call.stack.Input.ECR; spec != nil {
		ok, err = s.provider.confirmECRRequest(ctx, app, call.stackBinding, actor, remote, call.attempt, *spec.Repository)
	} else {
		ok, err = s.provider.confirmXACRequest(ctx, app, call.stackBinding, actor, remote, call.attempt, *call.stack.Input.XAC)
	}
	if err != nil || !ok {
		return reply{}, modelError("登记站点无法确认本次请求、栈及第三方编号的归属")
	}
	// An administrator can retire an already failed or expired handoff even
	// if the original account is no longer active. Do not transfer its grant.
	var status CSBStackReceipt
	if initial.entry.work.stackSteps[task].Result != "" || terminalJob(initial.entry.job.string("status")) || admin && call.actor != actor {
		if m := call.stack.Input.Component; m != nil {
			site := s.provider.preparedComponentSite(app, m)
			if site.kube != nil {
				status, _ = site.kube.observe(ctx, m.Spec, call.attempt, remote, initial.entry.work.stackSteps[task].ComponentServices, nil)
			} else {
				status, _ = site.queryRuntime(ctx, call.actor, call.attempt, remote, m, false)
			}
		} else if spec := call.stack.Input.ECR; spec != nil {
			status, _ = s.provider.queryECR(ctx, app, call.stackBinding, actor, remote, *spec.Repository)
		} else {
			status, _ = s.provider.queryXAC(ctx, app, call.stackBinding, actor, remote, *call.stack.Input.XAC)
		}
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	current, err := s.loadStackRecovery(ctx, tx, app, actor, admin, job, task, remote, op)
	if err != nil {
		return reply{}, err
	}
	if current.settled {
		return op.reply(remote, current.row.state), nil
	}
	if current.call.attempt != call.attempt || current.call.stackBinding != call.stackBinding || current.call.stack.Name != call.stack.Name ||
		current.call.actor != call.actor {
		return reply{}, modelError(stackStepLabel(op.kind) + "受理归属已经变更")
	}
	owned, err := s.holdStackKey(ctx, tx, call, s.stackRemoteKey(call, remote))
	if err != nil {
		return reply{}, err
	}
	if !owned {
		return reply{}, modelError("该" + stackStepLabel(op.kind) + "回执已属于其他部署")
	}
	if current.row.remoteID == "" {
		res, err := tx.ExecContext(ctx, `UPDATE liveops_appmodel_csb_stack_receipt SET state='accepted',remote_id=$6,observed_at=clock_timestamp()
 WHERE app_id=$1 AND job_id=$2 AND task_id=$3 AND binding=$4 AND attempt=$5 AND state IN ('sending','unknown') AND remote_id IS NULL`, app, job, task, call.stackBinding, call.attempt, remote)
		if err = requireRuntimeWorkRow(res, err); err != nil {
			return reply{}, err
		}
	}
	e := &current.entry
	step := e.work.stackSteps[task]
	originalAllowed, err := s.canDeployStack(ctx, tx, call.actor, e.work.action, true)
	if err != nil {
		return reply{}, err
	}
	now := time.Now()
	if step.Result == "" && (step.deadlineElapsed(now) || !originalAllowed || e.job.string("status") == "fail") {
		step.Result = "fail"
		if step.deadlineElapsed(now) {
			step.Result = "timeout"
		}
		if err = s.saveStackStep(ctx, tx, e.work, task, step); err != nil {
			return reply{}, err
		}
	}
	e.body[call.stack.Input.receiptField()], e.body[op.nameField] = remote, call.stack.Name
	if op.kind == ecrStepType {
		step.RepoID = remote
		e.work.stackSteps[task] = step
		if step.Result == "" && originalAllowed && !terminalJob(e.job.string("status")) {
			if err = e.work.publishAcceptedECR(step); err != nil {
				return reply{}, err
			}
		}
		if err = s.writeControlInputs(ctx, tx, e.job, &e.work, e.work.inputs); err != nil {
			return reply{}, err
		}
	}
	e.task["configPhase"] = "accepted"
	delete(e.task, "configCheckAfter")
	delete(e.job, "controlCheckedAt")
	e.job["runtimeAwaitingReceipt"] = true
	localState := e.task.string("status")
	if step.Result != "" && localState != "stop" {
		localState = step.Result
	}
	remoteState := "accepted"
	if (step.Result == "timeout" || step.Result == "fail") && status.ID == remote && status.Terminal && (status.Outcome == CSBStackSucceeded || status.Outcome == CSBStackFailed) {
		remoteState = "success"
		if status.Outcome == CSBStackFailed {
			remoteState = "fail"
		}
		res, err := tx.ExecContext(ctx, `UPDATE liveops_appmodel_csb_stack_receipt SET state=$6,provider_status=$7,observation=NULL,observed_at=clock_timestamp()
 WHERE app_id=$1 AND job_id=$2 AND task_id=$3 AND attempt=$4 AND remote_id=$5 AND state='accepted'`, app, job, task, call.attempt, remote, remoteState, status.Status)
		if err = requireRuntimeWorkRow(res, err); err != nil {
			return reply{}, err
		}
		if err = s.releasePhysicalStack(ctx, tx, call); err != nil {
			return reply{}, err
		}
		if err = clearDeploymentAttempt(ctx, tx, call); err != nil {
			return reply{}, err
		}
		e.body[op.statusField] = status.Status
		delete(e.job, "runtimeAwaitingReceipt")
		e.task["configPhase"] = "reconciled"
	}
	if err = storeControlBody(e.task, e.body); err != nil {
		return reply{}, err
	}
	if _, err = finishControlStep(ctx, tx, app, task, e.task, localState, "已从原"+stackStepLabel(op.kind)+"站点核对请求关联和作业编号", "checkJob", now); err != nil {
		return reply{}, err
	}
	if !terminalJob(e.job.string("status")) && (step.Result == "fail" || step.Result == "timeout") {
		e.job["status"], e.job["endDate"] = "fail", now.Format(timeFormat)
		if _, err = updateRunFromMember(ctx, tx, app, e.job, now.Format(timeFormat)); err != nil {
			return reply{}, err
		}
	}
	if err = saveDocument(ctx, tx, modelJobFamily, job, e.job); err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, op.audit, job)
	return op.reply(remote, remoteState), nil
}

func (op stackReceiptOperation) reply(id, state string) reply {
	return reply{Code: "200", Data: document{op.idField: id, "receiptState": state}}
}

func (s service) loadStackRecovery(ctx context.Context, tx *sql.Tx, app, actor string, admin bool, jobID, taskID, remote string, op stackReceiptOperation) (*stackRecovery, error) {
	denied := modelError("本环境没有可由当前账号核对的" + stackStepLabel(op.kind) + "受理记录")
	w, found, err := s.readRuntimeWork(ctx, tx, jobID, app)
	if err != nil {
		return nil, err
	}
	step, ok := w.stackSteps[taskID]
	binding := w.bindingForStack(op.kind)
	if !found || !ok || step.Input.stepType() != op.kind || !s.stackBindingCurrent(app, binding, op.kind) || actor == "" || actor != w.actor && !admin {
		return nil, denied
	}
	for _, route := range []string{w.action, op.path} {
		allowed, err := s.canDeployStack(ctx, tx, actor, route, true)
		if err != nil {
			return nil, err
		}
		if !allowed {
			return nil, denied
		}
	}
	job, err := findDocument(ctx, tx, modelJobFamily, jobID, "jobId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, denied
	}
	if err != nil {
		return nil, err
	}
	task, err := readResourceJobTask(ctx, tx, app, jobID, taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, denied
	}
	if err != nil {
		return nil, err
	}
	if job.string("createBy") != w.actor || job["runtimeGlobalWork"] != true || job.string("esImportState") == esImportPending ||
		task.string("taskType") != op.kind || !scopedStackMember(w, job, taskID, op.kind) {
		return nil, denied
	}
	_, graph, err := s.controlRun(ctx, tx, app, job, false)
	if err != nil {
		return nil, err
	}
	if !graph {
		return nil, denied
	}
	b, err := readResourceExecution(task)
	if err != nil {
		return nil, err
	}
	call := deploymentStepCall{app: app, actor: w.actor, job: jobID, task: taskID, binding: w.binding, stackBinding: binding, stack: &pendingStackDeployment{Input: step.Input}}
	result := &stackRecovery{entry: deploymentReceipt{work: w, job: job, task: task, body: b}}
	var scope, name string
	err = tx.QueryRowContext(ctx, `SELECT scope,stack_name,attempt,state,coalesce(remote_id,'') FROM liveops_appmodel_csb_stack_receipt
 WHERE app_id=$1 AND job_id=$2 AND task_id=$3 AND binding=$4`, app, jobID, taskID, binding).Scan(&scope, &name, &call.attempt, &result.row.state, &result.row.remoteID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, denied
	}
	if err != nil {
		return nil, err
	}
	if scope != s.stackHistoryScope(call) || !validXACAttempt(call.attempt) || result.row.remoteID != "" && result.row.remoteID != remote {
		return nil, denied
	}
	if result.row.state == "fail" || result.row.state == "success" {
		owns, err := s.ownsStackKey(ctx, tx, call, s.stackRemoteKey(call, remote))
		if err != nil {
			return nil, err
		}
		if !owns || result.row.remoteID != remote {
			return nil, denied
		}
		result.call, result.settled = call, true
		return result, nil
	}
	if result.row.state != "sending" && result.row.state != "unknown" && result.row.state != "accepted" || w.pendingTask.String != taskID || w.pendingAttempt.String != call.attempt || !w.pendingItem.Valid || w.pendingItem.Int64 != 0 {
		return nil, denied
	}
	raw, err := legacyobject.OpenWorkInput(ctx, tx, s.credentialKey, w.requestBinding(taskID, 0, call.attempt), w.pendingRequest)
	if err != nil {
		return nil, err
	}
	if json.Unmarshal([]byte(raw), call.stack) != nil || call.stack.Input.stepType() != op.kind || call.stack.Name == "" {
		return nil, denied
	}
	if m := call.stack.Input.Component; m != nil {
		if !s.currentComponentCall(call) || !w.componentAdmitted(m) || m.Spec.Name != call.stack.Name {
			return nil, denied
		}
	} else if spec := call.stack.Input.ECR; spec != nil {
		if !s.currentECRCall(call) || spec.Repository.RepoName != call.stack.Name || s.provider.prepareECR(app, binding, *spec.Repository) != nil {
			return nil, denied
		}
	} else if call.stack.Input.XAC.Stack != call.stack.Name {
		return nil, denied
	}
	if name != s.stackRowName(call) {
		return nil, denied
	}
	owns, err := s.ownsStackKey(ctx, tx, call, s.physicalStackKey(call))
	if err != nil {
		return nil, err
	}
	if !owns {
		return nil, denied
	}
	if (op.kind == ecrStepType || op.kind == componentStepType) && result.row.remoteID != "" {
		owned, err := s.ownsStackKey(ctx, tx, call, s.stackRemoteKey(call, remote))
		if err != nil {
			return nil, err
		}
		if !owned {
			return nil, denied
		}
	}
	result.call = call
	return result, nil
}
