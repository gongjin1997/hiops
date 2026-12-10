package step

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"hiops/internal/configcenter"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

func ModelUpdateConfigBinding(env, app string) string {
	return contract.ModelUpdateConfigPrefix + contract.ResourceNetworkID(env, app)
}
func ModelUpdateConfigGraph(job contract.Document, steps []contract.Document) string {
	return runconfig.DeploymentGraphBinding("model-update-config-graph-v1", job, steps)
}

// Use the initiating deployment privilege and the selected environment's
// native configuration-update privilege, including after job recovery.
func (s Service) CanUpdateModelConfig(ctx context.Context, tx *sql.Tx, app, actor, action string, stable bool) (bool, error) {
	if s.ParameterEnvironment == "" || s.ParameterApp != app || app == "" {
		return false, nil
	}
	ok, err := runconfig.New(s.Service).CanDeployStack(ctx, tx, actor, action, stable)
	if !ok || err != nil {
		return false, err
	}
	return runconfig.New(s.Service).CanDeployStack(ctx, tx, actor, configcenter.DeploymentConfigUpdatePath, stable)
}

// The graph lock, parameter changes, and sealed result use one transaction.
// Replaying a committed step only restores its public projection.
func (s Service) AdvanceModelUpdateConfig(ctx context.Context, tx *sql.Tx, job, task, run contract.Document, now time.Time) (string, error) {
	app, id := job.String("appId"), task.String("taskId")
	work, found, err := runconfig.New(s.Service).ReadRuntimeWork(ctx, tx, job.String("jobId"), app)
	if err != nil || !found {
		return "", err
	}
	step, ok := work.UpdateConfigSteps[id]
	if !ok || step.ModelID != job.String("amId") || work.Actor != job.String("createBy") || !runconfig.ModelTaskMember(job, id, "updateConfig") {
		return "", nil
	}
	if step.Result != "" {
		if task.String("status") == step.Result {
			return step.Result, nil
		}
		return runconfig.FinishControlStep(ctx, tx, app, id, task, step.Result, step.Message, "updateConfig", now)
	}
	finish := func(state, msg string) (string, error) {
		step.Result, step.Message = state, msg
		work.UpdateConfigSteps[id] = step
		if err := runconfig.New(s.Service).UpdateRuntimeWorkInputs(ctx, tx, work, work.Inputs); err != nil {
			return "", err
		}
		return runconfig.FinishControlStep(ctx, tx, app, id, task, state, msg, "updateConfig", now)
	}
	if step.Disabled {
		return finish("success", "步骤已禁用，跳过")
	}
	if work.UpdateConfigBinding != ModelUpdateConfigBinding(s.ParameterEnvironment, app) || work.UpdateConfigGraph != ModelUpdateConfigGraph(job, job.Objects("taskList")) {
		return "", nil
	}
	valid, err := s.ownsUpdateConfigParents(ctx, tx, job, work)
	if err != nil || !valid {
		return "", err
	}
	if !step.Deadline.IsZero() && !now.Before(step.Deadline) {
		return finish("timeout", "等待配置更新超时")
	}
	allowed, err := s.CanUpdateModelConfig(ctx, tx, app, work.Actor, work.Action, true)
	if err != nil {
		return "", err
	}
	if !allowed {
		return finish("fail", "原账号的应用配置更新权限已撤销")
	}
	free, err := configcenter.TryLockDeploymentConfigs(ctx, tx)
	if err != nil {
		return "", err
	}
	if !free {
		if step.Deadline.IsZero() {
			step.Deadline = now.Add(time.Duration(step.Timeout) * time.Second).UTC()
			work.UpdateConfigSteps[id] = step
			if err := runconfig.New(s.Service).UpdateRuntimeWorkInputs(ctx, tx, work, work.Inputs); err != nil {
				return "", err
			}
			task["startDate"] = now.Format(contract.TimeFormat)
		}
		if task.String("status") != "running" {
			task["status"] = "running"
			delete(task, "endDate")
			if err := contract.SaveDocument(ctx, tx, contract.TaskFamily, id, task); err != nil {
				return "", err
			}
		}
		return "running", nil
	}
	batch, err := s.resolveModelConfigBatch(ctx, tx, work, job, run, step)
	if err != nil {
		var invalid contract.ModelError
		if errors.As(err, &invalid) {
			return finish("fail", invalid.Error())
		}
		return "", err
	}
	err = configcenter.UpdateDeploymentConfigs(ctx, tx, configcenter.Options{WorkKey: s.ConfigWorkKey}, app, work.Actor, "", batch)
	if err != nil {
		var rejected configcenter.DeploymentConfigRejection
		if !errors.As(err, &rejected) {
			return "", err
		}
		return finish("fail", rejected.Error())
	}
	return finish("success", fmt.Sprintf("已更新当前应用的 %d 项部署配置", len(batch)))
}

// controlRun checks release and group membership. Every ancestor of a new
// configuration write must also match the ordered private plan it admitted.
func (s Service) ownsUpdateConfigParents(ctx context.Context, tx *sql.Tx, job contract.Document, work runconfig.RuntimeWork) (bool, error) {
	for depth := 0; job.String("parentId") != ""; depth++ {
		if depth >= 30 {
			return false, nil
		}
		id := job.String("parentId")
		parent, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, id, "jobId", work.AppID, false)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !runconfig.LinkedControlChild(parent, job) || job.String("controlReleasedBy") != id || contract.TerminalJob(parent.String("status")) {
			return false, nil
		}
		origin, found, err := runconfig.New(s.Service).ReadRuntimeWork(ctx, tx, id, work.AppID)
		if err != nil || !found {
			return false, err
		}
		if origin.Actor != work.Actor || origin.Action != work.Action || origin.UpdateConfigBinding != work.UpdateConfigBinding ||
			origin.UpdateConfigGraph != ModelUpdateConfigGraph(parent, parent.Objects("taskList")) {
			return false, nil
		}
		job = parent
	}
	return true, nil
}

// The original normal-field substitution walks all strings in configs,
// including the selected PID; fixed labels such as [appid] inside a nested
// config row remain literal. Function expansion follows normal substitution.
func (s Service) resolveModelConfigBatch(ctx context.Context, tx *sql.Tx, work runconfig.RuntimeWork, job, run contract.Document, step contract.AdmittedModelUpdateConfig) ([]map[string]any, error) {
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
	values, err := runconfig.New(s.Service).LoadDeploymentFields(ctx, tx, work.AppID, job, run, work.Inputs, refs)
	if err != nil {
		return nil, err
	}
	scope := runconfig.DeploymentFunctionScope{Environment: s.ParameterEnvironment, App: work.AppID, Actor: work.Actor, StepType: "updateConfig"}
	resolver := runconfig.New(s.Service).DeploymentFunctionResolver(tx)
	remaining := maxBody
	for _, raw := range step.FunctionFields {
		value, err := runconfig.ResolveBoundedDeploymentFunctionText(ctx, raw, scope, resolver, remaining)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, contract.ModelError("配置步骤的部署函数无法取值")
		}
		remaining -= len(value)
	}
	batch := make([]map[string]any, 0, len(rows))
	for i, fields := range rows {
		out := make(map[string]any, len(names))
		for j, raw := range fields {
			value, err := values.Text(raw, remaining)
			if err != nil {
				return nil, contract.ModelError(fmt.Sprintf("配置第 %d 项的 %s 输入无法解析或过长", i+1, names[j]))
			}
			if runconfig.HasDeploymentFunction(value) {
				value, err = runconfig.ResolveBoundedDeploymentFunctionText(ctx, value, scope, resolver, remaining)
				if err != nil {
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					return nil, contract.ModelError(fmt.Sprintf("配置第 %d 项的 %s 部署函数无法取值", i+1, names[j]))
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
func (s Service) RetireRevokedConfigUpdates(ctx context.Context, tx *sql.Tx, app string, job contract.Document, now time.Time) error {
	if !slices.ContainsFunc(job.Objects("taskList"), func(ref contract.Document) bool { return ref.String("taskType") == "updateConfig" }) {
		return nil
	}
	work, found, err := runconfig.New(s.Service).ReadRuntimeWork(ctx, tx, job.String("jobId"), app)
	if err != nil || !found || work.Actor != job.String("createBy") || work.UpdateConfigBinding != ModelUpdateConfigBinding(s.ParameterEnvironment, app) || work.UpdateConfigGraph != ModelUpdateConfigGraph(job, job.Objects("taskList")) {
		return err
	}
	closed := false
	for id, step := range work.UpdateConfigSteps {
		if step.Disabled || step.Result != "" || !runconfig.ModelTaskMember(job, id, "updateConfig") {
			continue
		}
		task, err := runconfig.ReadResourceJobTask(ctx, tx, app, work.JobID, id)
		if err != nil {
			return err
		}
		step.Result, step.Message = "fail", "原账号的环境权限已撤销"
		work.UpdateConfigSteps[id] = step
		if _, err = runconfig.FinishControlStep(ctx, tx, app, id, task, step.Result, step.Message, "updateConfig", now); err != nil {
			return err
		}
		closed = true
	}
	if !closed {
		return nil
	}
	if err = runconfig.New(s.Service).UpdateRuntimeWorkInputs(ctx, tx, work, work.Inputs); err != nil {
		return err
	}
	if !contract.TerminalJob(job.String("status")) {
		job["status"], job["endDate"] = "fail", now.Format(contract.TimeFormat)
		_, err = runconfig.UpdateRunFromMember(ctx, tx, app, job, now.Format(contract.TimeFormat))
	}
	return err
}
