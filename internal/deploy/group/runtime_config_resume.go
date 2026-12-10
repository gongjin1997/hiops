package group

import (
	"context"
	"database/sql"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/install"
	"hiops/internal/deploy/modelfile"
	"hiops/internal/deploy/runconfig"
	"hiops/internal/deploy/stack"
	"hiops/internal/deploy/step"
)

// Resume from the recorded cursor.
func (s Service) resumeRuntimeDeployment(ctx context.Context, tx *sql.Tx, app string, target contract.Document, now string) (contract.Document, error) {
	if target.String("parentId") != "" || target.String("status") != "stop" {
		return nil, contract.ModelError("请选择已停止的根部署作业")
	}
	seen := map[string]bool{}
	if target.String("groupId") == "" {
		return nil, s.resumeRuntimeJob(ctx, tx, app, target, seen)
	}
	run, err := runconfig.FindRunForMember(ctx, tx, app, target)
	if err != nil {
		return nil, err
	}
	if run == nil || run.String("status") != "stop" && run.String("status") != "running" && run.String("status") != "create" {
		return nil, contract.ModelError("无法确认需要续跑的部署运行组")
	}
	resumeAll := run.String("status") == "stop"
	for _, member := range run.Objects("groupMembers") {
		job, err := resolveRunMember(ctx, tx, app, run, member)
		if err != nil {
			return nil, err
		}
		if !resumeAll && job.String("jobId") != target.String("jobId") {
			continue
		}
		if err := s.resumeRuntimeJob(ctx, tx, app, job, seen); err != nil {
			return nil, err
		}
		member["jobId"], member["status"] = job["jobId"], job["status"]
		if !contract.TerminalJob(job.String("status")) {
			delete(member, "endTime")
		}
	}
	run["status"], run["lastUpdateTime"] = "running", now
	delete(run, "endTime")
	delete(run, "endDate")
	delete(run, "stopScope")
	return run, contract.SaveDocument(ctx, tx, contract.ModelGroupJobFamily, run.String("id"), run)
}

func (s Service) resumeRuntimeJob(ctx context.Context, tx *sql.Tx, app string, job contract.Document, seen map[string]bool) error {
	id := job.String("jobId")
	if id == "" || seen[id] || len(seen) >= 1000 || job["runtimeGlobalWork"] != true {
		return contract.ModelError("部署作业与关联步骤无法确认")
	}
	seen[id] = true
	if job.String("status") == "success" {
		return nil
	}
	if job.String("status") != "stop" {
		return contract.ModelError("部署作业不在可续跑的停止状态")
	}
	work, found, err := runconfig.New(s.Service).ReadRuntimeWork(ctx, tx, id, app)
	if err != nil {
		return err
	}
	if !found || work.Actor != job.String("createBy") || !s.deploymentBindingAvailable(app, work) {
		return contract.ModelError("部署作业与受理时的目标不匹配")
	}
	if work.UpdateConfigBinding != "" {
		if work.UpdateConfigGraph != step.ModelUpdateConfigGraph(job, job.Objects("taskList")) {
			return contract.ModelError("配置步骤与受理时的部署图不一致")
		}
		ok, err := step.New(s.Service).CanUpdateModelConfig(ctx, tx, app, work.Actor, work.Action, false)
		if err != nil {
			return err
		}
		if !ok {
			return contract.ModelError("原账号无权恢复本环境配置更新")
		}
	}
	if work.FileBinding != "" {
		if work.FileGraph != modelfile.ModelFileGraphBinding(job, job.Objects("taskList")) {
			return contract.ModelError("文件部署步骤与受理时不符")
		}
		allowed, err := runconfig.New(s.Service).CanDeployStack(ctx, tx, work.Actor, work.Action, false)
		if err != nil {
			return err
		}
		if !allowed || s.IACAgent.Authorize == nil {
			return contract.ModelError("原账号无权恢复文件分发")
		}
		allowed, err = s.IACAgent.Authorize(ctx, tx, work.Actor)
		if err != nil {
			return err
		}
		if !allowed {
			return contract.ModelError("原账号无权恢复文件分发")
		}
	}
	if work.ScriptBinding != "" {
		if work.ScriptGraph != step.ModelScriptGraphBinding(job, job.Objects("taskList")) {
			return contract.ModelError("脚本部署步骤与受理时不符")
		}
		allowed, err := runconfig.New(s.Service).CanDeployStack(ctx, tx, work.Actor, work.Action, false)
		if err != nil {
			return err
		}
		if !allowed || s.IACAgent.Authorize == nil {
			return contract.ModelError("原账号无权恢复脚本执行")
		}
		allowed, err = s.IACAgent.Authorize(ctx, tx, work.Actor)
		if err != nil {
			return err
		}
		if !allowed {
			return contract.ModelError("原账号无权恢复脚本执行")
		}
	}
	if work.APIBinding != "" {
		if work.APIGraph != step.ModelSendAPIGraphBinding(job, job.Objects("taskList")) {
			return contract.ModelError("接口调用步骤与受理时不符")
		}
		allowed, err := runconfig.New(s.Service).CanDeployStack(ctx, tx, work.Actor, work.Action, false)
		if err != nil {
			return err
		}
		if !allowed {
			return contract.ModelError("原账号无权恢复接口调用")
		}
	}
	if work.ResourceBinding != "" {
		if work.ResourceGraph != step.ModelResourceGraphBinding(job, job.Objects("taskList")) {
			return contract.ModelError("数据库脚本步骤与受理时不符")
		}
		allowed, err := runconfig.New(s.Service).CanDeployStack(ctx, tx, work.Actor, work.Action, false)
		if err != nil {
			return err
		}
		if !allowed {
			return contract.ModelError("原账号无权恢复数据库脚本步骤")
		}
	}
	for _, step := range work.CatalogSteps {
		if step.Disabled || step.Result != "" {
			continue
		}
		allowed, err := stack.New(s.Service).CanRecordStack(ctx, tx, app, work.Actor, work.Action, false)
		if err != nil {
			return err
		}
		if !allowed {
			return contract.ModelError("原操作账号无权恢复本环境的运维堆栈登记")
		}
		break
	}
	if work.MinionBinding != "" {
		ok, err := install.New(s.Service).CanInstallModelNode(ctx, tx, app, work.Actor, work.Action)
		if err != nil {
			return err
		}
		if !ok {
			return contract.ModelError("原操作账号无权恢复模型节点安装")
		}
	}
	if !strings.HasPrefix(work.Binding, contract.ModelUpdateConfigPrefix) && !strings.HasPrefix(work.Binding, contract.ModelFilePrefix) && !strings.HasPrefix(work.Binding, contract.ModelScriptPrefix) && !strings.HasPrefix(work.Binding, contract.ModelSendAPIPrefix) && !strings.HasPrefix(work.Binding, contract.ModelResourcePrefix) && !strings.HasPrefix(work.Binding, contract.CatalogBindingPrefix) && !strings.HasPrefix(work.Binding, contract.ModelInstallPrefix) && s.AuthorizeRuntimeWrite != nil {
		allowed, err := s.AuthorizeRuntimeWrite(ctx, tx, work.Actor, work.Action)
		if err != nil {
			return err
		}
		if !allowed {
			return contract.ModelError("原操作账号未获得当前配置写入权限")
		}
	}
	if work.ProtectedDefaults {
		allowed, err := s.canDecryptDeploymentDefaults(ctx, tx, work.Actor)
		if err != nil {
			return err
		}
		if !allowed {
			return contract.ModelError(protectedDefaultDenied)
		}
	}
	for _, ref := range job.Objects("taskList") {
		childID := ref.String("taskId")
		switch strings.ToLower(ref.String("taskType")) {
		case "app", "common":
			child, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, childID, "jobId", app, false)
			if err != nil {
				return err
			}
			if child.String("parentId") != id || child.String("groupId") != job.String("groupId") {
				return contract.ModelError("部署子作业关联无效")
			}
			if err := s.resumeRuntimeJob(ctx, tx, app, child, seen); err != nil {
				return err
			}
		default:
			task, err := runconfig.ReadResourceJobTask(ctx, tx, app, id, childID)
			if err != nil {
				return err
			}
			if !strings.EqualFold(task.String("taskType"), ref.String("taskType")) {
				return contract.ModelError("部署步骤的类型与作业不一致")
			}
			if step, ok := work.UpdateConfigSteps[childID]; ok && (step.Result == "fail" || step.Result == "timeout") {
				return contract.ModelError("已结束的配置更新需要新的部署作业")
			}
			if step, ok := work.FileSteps[childID]; ok && (step.Result == "fail" || step.Result == "timeout") {
				return contract.ModelError("已结束的文件步骤需要新的部署作业")
			}
			if step, ok := work.ScriptSteps[childID]; ok && (step.Result == "fail" || step.Result == "timeout") {
				return contract.ModelError("已结束的脚本步骤需要新的部署作业")
			}
			if step, ok := work.APISteps[childID]; ok && (step.Result == "fail" || step.Result == "timeout") {
				return contract.ModelError("已结束的接口调用步骤需要新的部署作业")
			}
			if step, ok := work.ResourceSteps[childID]; ok && (step.Result == "fail" || step.Result == "timeout") {
				return contract.ModelError("已结束的数据库脚本步骤需要新的部署作业")
			}
			if step, ok := work.CatalogSteps[childID]; ok && (step.Result == "fail" || step.Result == "timeout") {
				return contract.ModelError("已终止的运维堆栈登记需要新的部署作业")
			}
			if task.String("status") == "success" {
				continue
			}
			if step, ok := work.MinionSteps[childID]; ok && (step.Result == "fail" || step.Result == "timeout") {
				return contract.ModelError("已经结束的节点安装需要新的部署作业")
			}
			if task.String("status") != "stop" && task.String("status") != "create" || task.String("configPhase") == "rejected" || task.String("configPhase") == "expired" {
				return contract.ModelError("已失败的步骤需要新的部署作业")
			}
			task["status"] = "create"
			delete(task, "endDate")
			delete(task, "startDate")
			if work.PendingTask.Valid && work.PendingTask.String == childID || work.FileSteps[childID].Order != nil || work.ScriptSteps[childID].Order != nil || !work.UpdateConfigSteps[childID].Deadline.IsZero() {
				task["status"] = "running"
			}
			if err := contract.SaveDocument(ctx, tx, contract.TaskFamily, childID, task); err != nil {
				return err
			}
		}
	}
	job["status"] = "running"
	if job.String("parentId") != "" && job.String("controlReleasedBy") == "" {
		job["status"] = "create"
	}
	delete(job, "endDate")
	delete(job, "stopScope")
	delete(job, "controlCheckedAt")
	return contract.SaveDocument(ctx, tx, contract.ModelJobFamily, id, job)
}
