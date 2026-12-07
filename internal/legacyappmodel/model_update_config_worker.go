package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"liveops/internal/legacyconfigcenter"
)

const modelUpdateConfigPlugin = "local-model-update-config"
const modelUpdateConfigPrefix = "model-update-config:"

type admittedModelUpdateConfig struct {
	ModelID         string
	FunctionFields  []string
	Deadline        time.Time
	Timeout         int
	Items           []modelUpdateConfigItem
	Disabled        bool
	Result, Message string
}

func modelUpdateConfigBinding(env, app string) string {
	return modelUpdateConfigPrefix + resourceNetworkID(env, app)
}
func modelUpdateConfigGraph(job document, steps []document) string {
	return deploymentGraphBinding("model-update-config-graph-v1", job, steps)
}

// Use the initiating deployment privilege and the selected environment's
// native configuration-update privilege, including after job recovery.
func (s service) canUpdateModelConfig(ctx context.Context, tx *sql.Tx, app, actor, action string, stable bool) (bool, error) {
	if s.parameterEnvironment == "" || s.parameterApp != app || app == "" {
		return false, nil
	}
	ok, err := s.canDeployStack(ctx, tx, actor, action, stable)
	if !ok || err != nil {
		return false, err
	}
	return s.canDeployStack(ctx, tx, actor, legacyconfigcenter.DeploymentConfigUpdatePath, stable)
}

// The graph lock, parameter changes, and sealed result use one transaction.
// Replaying a committed step only restores its public projection.
func (s service) advanceModelUpdateConfig(ctx context.Context, tx *sql.Tx, job, task, run document, now time.Time) (string, error) {
	app, id := job.string("appId"), task.string("taskId")
	work, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil || !found {
		return "", err
	}
	step, ok := work.updateConfigSteps[id]
	if !ok || step.ModelID != job.string("amId") || work.actor != job.string("createBy") || !modelTaskMember(job, id, "updateConfig") {
		return "", nil
	}
	if step.Result != "" {
		if task.string("status") == step.Result {
			return step.Result, nil
		}
		return finishControlStep(ctx, tx, app, id, task, step.Result, step.Message, "updateConfig", now)
	}
	finish := func(state, msg string) (string, error) {
		step.Result, step.Message = state, msg
		work.updateConfigSteps[id] = step
		if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
			return "", err
		}
		return finishControlStep(ctx, tx, app, id, task, state, msg, "updateConfig", now)
	}
	if step.Disabled {
		return finish("success", "步骤已禁用，跳过")
	}
	if work.updateConfigBinding != modelUpdateConfigBinding(s.parameterEnvironment, app) || work.updateConfigGraph != modelUpdateConfigGraph(job, job.objects("taskList")) {
		return "", nil
	}
	valid, err := s.ownsUpdateConfigParents(ctx, tx, job, work)
	if err != nil || !valid {
		return "", err
	}
	if !step.Deadline.IsZero() && !now.Before(step.Deadline) {
		return finish("timeout", "等待配置更新超时")
	}
	allowed, err := s.canUpdateModelConfig(ctx, tx, app, work.actor, work.action, true)
	if err != nil {
		return "", err
	}
	if !allowed {
		return finish("fail", "原账号的应用配置更新权限已撤销")
	}
	free, err := legacyconfigcenter.TryLockDeploymentConfigs(ctx, tx)
	if err != nil {
		return "", err
	}
	if !free {
		if step.Deadline.IsZero() {
			step.Deadline = now.Add(time.Duration(step.Timeout) * time.Second).UTC()
			work.updateConfigSteps[id] = step
			if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
				return "", err
			}
			task["startDate"] = now.Format(timeFormat)
		}
		if task.string("status") != "running" {
			task["status"] = "running"
			delete(task, "endDate")
			if err := saveDocument(ctx, tx, taskFamily, id, task); err != nil {
				return "", err
			}
		}
		return "running", nil
	}
	batch, err := s.resolveModelConfigBatch(ctx, tx, work, job, run, step)
	if err != nil {
		var invalid modelError
		if errors.As(err, &invalid) {
			return finish("fail", invalid.Error())
		}
		return "", err
	}
	err = legacyconfigcenter.UpdateDeploymentConfigs(ctx, tx, legacyconfigcenter.Options{WorkKey: s.configWorkKey}, app, work.actor, "", batch)
	if err != nil {
		var rejected legacyconfigcenter.DeploymentConfigRejection
		if !errors.As(err, &rejected) {
			return "", err
		}
		return finish("fail", rejected.Error())
	}
	return finish("success", fmt.Sprintf("已更新当前应用的 %d 项部署配置", len(batch)))
}

// controlRun checks release and group membership. Every ancestor of a new
// configuration write must also match the ordered private plan it admitted.
func (s service) ownsUpdateConfigParents(ctx context.Context, tx *sql.Tx, job document, work runtimeWork) (bool, error) {
	for depth := 0; job.string("parentId") != ""; depth++ {
		if depth >= 30 {
			return false, nil
		}
		id := job.string("parentId")
		parent, err := findDocument(ctx, tx, modelJobFamily, id, "jobId", work.appID, false)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !linkedControlChild(parent, job) || job.string("controlReleasedBy") != id || terminalJob(parent.string("status")) {
			return false, nil
		}
		origin, found, err := s.readRuntimeWork(ctx, tx, id, work.appID)
		if err != nil || !found {
			return false, err
		}
		if origin.actor != work.actor || origin.action != work.action || origin.updateConfigBinding != work.updateConfigBinding ||
			origin.updateConfigGraph != modelUpdateConfigGraph(parent, parent.objects("taskList")) {
			return false, nil
		}
		job = parent
	}
	return true, nil
}

// The original normal-field substitution walks all strings in configs,
// including the selected PID; fixed labels such as [appid] inside a nested
// config row remain literal. Function expansion follows normal substitution.
func (s service) resolveModelConfigBatch(ctx context.Context, tx *sql.Tx, work runtimeWork, job, run document, step admittedModelUpdateConfig) ([]map[string]any, error) {
	items := step.Items
	const maxBody = 4 << 20 // Same bound as a model admission request.
	names := [...]string{"pid", "key", "value", "type", "name"}
	rows := make([][len(names)]string, len(items))
	var refs []string
	for i, row := range items {
		rows[i] = [len(names)]string{row.PID, row.Key, row.Value, row.Type, row.Name}
		for _, text := range rows[i] {
			if strings.Contains(text, "${") {
				refs = append(refs, text)
			}
		}
	}
	values, err := s.loadDeploymentFields(ctx, tx, work.appID, job, run, work.inputs, refs)
	if err != nil {
		return nil, err
	}
	scope := DeploymentFunctionScope{Environment: s.parameterEnvironment, App: work.appID, Actor: work.actor, StepType: "updateConfig"}
	resolver := s.deploymentFunctionResolver(tx)
	remaining := maxBody
	for _, raw := range step.FunctionFields {
		value, err := resolveBoundedDeploymentFunctionText(ctx, raw, scope, resolver, remaining)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, modelError("配置步骤的部署函数无法取值")
		}
		remaining -= len(value)
	}
	batch := make([]map[string]any, 0, len(rows))
	for i, fields := range rows {
		out := make(map[string]any, len(names))
		for j, raw := range fields {
			value, err := values.text(raw, remaining)
			if err != nil {
				return nil, modelError(fmt.Sprintf("配置第 %d 项的 %s 输入无法解析或过长", i+1, names[j]))
			}
			if hasDeploymentFunction(value) {
				value, err = resolveBoundedDeploymentFunctionText(ctx, value, scope, resolver, remaining)
				if err != nil {
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					return nil, modelError(fmt.Sprintf("配置第 %d 项的 %s 部署函数无法取值", i+1, names[j]))
				}
			}
			remaining -= len(value)
			out[names[j]] = value
		}
		batch = append(batch, out)
	}
	return batch, nil
}

// Revocation may be noticed by the environment scheduler before route-level
// reconciliation. Close only this actor's uncommitted configuration steps.
func (s service) retireRevokedConfigUpdates(ctx context.Context, tx *sql.Tx, app string, job document, now time.Time) error {
	if !slices.ContainsFunc(job.objects("taskList"), func(ref document) bool { return ref.string("taskType") == "updateConfig" }) {
		return nil
	}
	work, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil || !found || work.actor != job.string("createBy") || work.updateConfigBinding != modelUpdateConfigBinding(s.parameterEnvironment, app) || work.updateConfigGraph != modelUpdateConfigGraph(job, job.objects("taskList")) {
		return err
	}
	closed := false
	for id, step := range work.updateConfigSteps {
		if step.Disabled || step.Result != "" || !modelTaskMember(job, id, "updateConfig") {
			continue
		}
		task, err := readResourceJobTask(ctx, tx, app, work.jobID, id)
		if err != nil {
			return err
		}
		step.Result, step.Message = "fail", "原账号的环境权限已撤销"
		work.updateConfigSteps[id] = step
		if _, err = finishControlStep(ctx, tx, app, id, task, step.Result, step.Message, "updateConfig", now); err != nil {
			return err
		}
		closed = true
	}
	if !closed {
		return nil
	}
	if err = s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
		return err
	}
	if !terminalJob(job.string("status")) {
		job["status"], job["endDate"] = "fail", now.Format(timeFormat)
		_, err = updateRunFromMember(ctx, tx, app, job, now.Format(timeFormat))
	}
	return err
}
