package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const xacUnconfirmedPhase = "xacUnconfirmed"

func (w runtimeWork) bindingForStack(kind string) string {
	if kind == ecsStepType {
		return w.ecsBinding
	}
	if kind == eksStepType {
		return w.eksBinding
	}
	if kind == componentStepType {
		return w.componentBinding
	}
	if kind == ecrStepType {
		return w.ecrBinding
	}
	if kind == xacStepType {
		return w.xacBinding
	}
	return w.stackBinding
}

func (s service) stackBindingCurrent(app, binding, kind string) bool {
	if kind == ecsStepType {
		return binding != "" && s.provider.ECSBinding(app) == binding
	}
	if kind == eksStepType {
		return binding != "" && s.provider.EKSBinding(app) == binding
	}
	if kind == componentStepType {
		return binding != "" && s.provider.ComponentBinding(app) == binding
	}
	if kind == ecrStepType {
		return binding != "" && s.provider.ECRBinding(app) == binding
	}
	if kind == xacStepType {
		return binding != "" && binding == s.provider.XACBinding(app)
	}
	return s.provider.currentStackBinding(app, binding)
}

func (s service) stackReceiptScope(call deploymentStepCall) string {
	if call.stack.Input.EKS != nil || call.stack.Input.ECS != nil {
		return call.stack.ReceiptScope
	}
	if m := call.stack.Input.Component; m != nil {
		if call.stack.ReceiptScope != "" {
			return call.stack.ReceiptScope
		}
		if target := s.provider.preparedComponentSite(call.app, m); target != nil {
			return target.scope(m)
		}
		return ""
	}
	if spec := call.stack.Input.ECR; spec != nil {
		if call.stack.ReceiptScope != "" {
			return call.stack.ReceiptScope
		}
		if spec.Repository == nil {
			return ""
		}
		return s.provider.ECRReceiptScope(call.app, *spec.Repository)
	}
	if call.stack.Input.XAC != nil {
		return s.provider.XACReceiptScope(call.app)
	}
	return s.provider.CSBStackReceiptScope(call.app)
}

// The local stack table is per environment. Hold the physical XAC stack
// across schemas as well, including while an ambiguous response is audited.
func (s service) physicalStackKey(call deploymentStepCall) string {
	if m := call.stack.Input.ECS; m != nil {
		return resourceNetworkID("ecs-physical-stack-v1", s.stackReceiptScope(call), m.Plan.SourceName)
	}
	if m := call.stack.Input.EKS; m != nil {
		return resourceNetworkID("eks-physical-cluster-v1", call.stack.ReceiptScope, m.Plan["clusterName"])
	}
	if m := call.stack.Input.Component; m != nil {
		scope := s.stackReceiptScope(call)
		if m.Context.Account != "" {
			scope = resourceNetworkID(scope, m.Spec.ClusterID)
		}
		return resourceNetworkID("component-physical-v1", scope, m.Spec.Name)
	}
	if spec := call.stack.Input.ECR; spec != nil {
		if spec.Repository == nil {
			return ""
		}
		repo := spec.Repository
		return resourceNetworkID("ecr-physical-repository-v1", s.stackReceiptScope(call), repo.Region, repo.Partition, repo.RepoName)
	}
	spec := call.stack.Input.XAC
	return resourceNetworkID("xac-physical-stack-v1", s.stackReceiptScope(call), spec.App, spec.Environment, call.stack.Name)
}

// A repository ID names a lasting resource, so successive authorized builds
// of the same repository may each record it. The installation table binds
// that ID to its physical repository and local environment; the receipt row
// keeps the independent history of each operation.
func (s service) stackHistoryScope(call deploymentStepCall) string {
	scope := s.stackReceiptScope(call)
	if scope != "" && call.stack.Input.ECR != nil {
		return resourceNetworkID("ecr-history-v1", scope, call.job, call.task, call.attempt)
	}
	return scope
}

func (s service) stackRowName(call deploymentStepCall) string {
	if call.stack.Input.ECS != nil {
		return "ecs:" + s.physicalStackKey(call)
	}
	if call.stack.Input.EKS != nil {
		return "eks:" + s.physicalStackKey(call)
	}
	if call.stack.Input.Component != nil {
		return "component:" + s.physicalStackKey(call)
	}
	if call.stack.Input.ECR != nil {
		return "ecr:" + s.physicalStackKey(call)
	}
	if call.stack.Input.XAC != nil {
		return "xac:" + s.physicalStackKey(call)
	}
	return call.stack.Name
}

func (s service) stackOwnerKey(call deploymentStepCall) string {
	domain := "xac-attempt-v1"
	if call.stack.Input.ECS != nil {
		domain = "ecs-create-attempt-v1"
	}
	if call.stack.Input.EKS != nil {
		domain = "eks-create-attempt-v1"
	}
	if call.stack.Input.Component != nil {
		domain = "component-attempt-v1"
	}
	if call.stack.Input.ECR != nil {
		domain = "ecr-attempt-v1"
	}
	return resourceNetworkID(domain, s.parameterEnvironment, call.app, call.job, call.task, call.attempt)
}

// The v84 installation-wide ownership table uses opaque namespaced keys. The
// assignment for a remote ID stays after job deletion. Only the active stack
// reservation is released by a definitive provider result.
func (s service) ownerOfStackKey(call deploymentStepCall, key string) string {
	if call.stack.Input.ECR != nil {
		physical := s.physicalStackKey(call)
		if key != physical {
			return resourceNetworkID("ecr-repository-owner-v1", s.parameterEnvironment, call.app, physical)
		}
	}
	return s.stackOwnerKey(call)
}

func (s service) holdStackKey(ctx context.Context, tx *sql.Tx, call deploymentStepCall, key string) (bool, error) {
	result, err := tx.ExecContext(ctx, `INSERT INTO liveops_elb_resource_owner(resource_key,owner_key) VALUES($1,$2)
 ON CONFLICT (resource_key) DO UPDATE SET owner_key=EXCLUDED.owner_key
 WHERE liveops_elb_resource_owner.owner_key=EXCLUDED.owner_key`, key, s.ownerOfStackKey(call, key))
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (s service) ownsStackKey(ctx context.Context, tx *sql.Tx, call deploymentStepCall, key string) (bool, error) {
	var ok bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM liveops_elb_resource_owner WHERE resource_key=$1 AND owner_key=$2)", key, s.ownerOfStackKey(call, key)).Scan(&ok)
	return ok, err
}

func (s service) stackRemoteKey(call deploymentStepCall, id string) string {
	domain := "xac-remote-id-v1"
	if call.stack.Input.ECS != nil {
		domain = "ecs-stack-uid-v1"
	}
	if call.stack.Input.EKS != nil {
		domain = "eks-cluster-uid-v1"
	}
	if call.stack.Input.Component != nil {
		domain = "component-remote-id-v1"
	}
	if call.stack.Input.ECR != nil {
		domain = "ecr-remote-id-v1"
	}
	return resourceNetworkID(domain, s.stackReceiptScope(call), id)
}

func (s service) releasePhysicalStack(ctx context.Context, tx *sql.Tx, call deploymentStepCall) error {
	result, err := tx.ExecContext(ctx, "DELETE FROM liveops_elb_resource_owner WHERE resource_key=$1 AND owner_key=$2", s.physicalStackKey(call), s.stackOwnerKey(call))
	return requireRuntimeWorkRow(result, err)
}

func (step admittedStackStep) deadlineElapsed(now time.Time) bool {
	deadline, err := time.Parse(time.RFC3339Nano, step.Deadline)
	return err != nil || !now.Before(deadline)
}

func (s service) saveStackStep(ctx context.Context, tx *sql.Tx, work runtimeWork, id string, step admittedStackStep) error {
	work.stackSteps[id] = step
	return s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs)
}

func xacOutputDigest(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return csbStackHash(string(raw))
}

func (w *runtimeWork) publishXACOutputs(inputs map[string]document, outputs map[string]any) {
	for name, value := range outputs {
		w.removeHostOutputAliases(inputs, name)
		if w.xacOutputs == nil {
			w.xacOutputs = make(map[string]string)
		}
		w.xacOutputs[name] = xacOutputDigest(value)
		inputs[name] = document{"key": name, "type": "string", "value": value, "mapped": true}
	}
}

// A revoked actor cannot start another XAC operation. Preserve an accepted or
// possibly sent request for readback while retiring the local business step.
func (s service) revokeScopedStack(ctx context.Context, tx *sql.Tx, app, kind string, job document, now time.Time) (bool, error) {
	w, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil || !found || w.bindingForStack(kind) == "" || w.actor != job.string("createBy") {
		return false, err
	}
	id := w.pendingTask.String
	if !w.pendingTask.Valid {
		if terminalJob(job.string("status")) {
			return false, nil
		}
		for _, ref := range job.objects("taskList") {
			if ref.string("taskType") == kind {
				step := w.stackSteps[ref.string("taskId")]
				if !step.Disabled && step.Result == "" {
					id = ref.string("taskId")
					break
				}
			}
		}
	}
	step, ok := w.stackSteps[id]
	if !ok || step.Input.stepType() != kind || !scopedStackMember(w, job, id, kind) {
		return false, nil
	}
	task, err := readResourceJobTask(ctx, tx, app, w.jobID, id)
	if err != nil {
		return false, err
	}
	message := "原账号的环境或部署授权已变更，" + stackStepLabel(kind) + "步骤已终止"
	if w.pendingTask.Valid {
		var state string
		err := tx.QueryRowContext(ctx, `SELECT state FROM liveops_appmodel_csb_stack_receipt WHERE job_id=$1 AND task_id=$2 AND app_id=$3 AND binding=$4 AND attempt=$5`,
			w.jobID, id, app, w.bindingForStack(kind), w.pendingAttempt.String).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			call := deploymentStepCall{app: app, job: w.jobID, actor: w.actor, binding: w.binding, task: id, attempt: w.pendingAttempt.String}
			if err = clearDeploymentAttempt(ctx, tx, call); err != nil {
				return false, err
			}
			delete(job, "runtimeAwaitingReceipt")
		} else if err != nil {
			return false, err
		}
	}
	if step.Result == "" {
		step.Result = "fail"
		if err := s.saveStackStep(ctx, tx, w, id, step); err != nil {
			return false, err
		}
	}
	state := step.Result
	if step.Result == task.string("status") && terminalJob(job.string("status")) {
		return true, nil
	}
	if task.string("status") == "stop" {
		state = "stop"
	}
	if _, err = finishControlStep(ctx, tx, app, id, task, state, message, "taskFail", now); err != nil {
		return false, err
	}
	if !terminalJob(job.string("status")) {
		job["status"], job["endDate"] = controlJobOutcome(state), now.Format(timeFormat)
		_, err = updateRunFromMember(ctx, tx, app, job, now.Format(timeFormat))
	}
	return true, err
}
