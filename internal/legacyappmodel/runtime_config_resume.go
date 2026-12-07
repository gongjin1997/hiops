package legacyappmodel

import (
	"context"
	"database/sql"
	"strings"
)

// Resume from the recorded cursor. A write already in flight remains a
// readback candidate, including when the operator stopped the entire group.
func (s service) resumeRuntimeDeployment(ctx context.Context, tx *sql.Tx, app string, target document, now string) (document, error) {
	if target.string("parentId") != "" || target.string("status") != "stop" {
		return nil, modelError("请选择已停止的根部署作业")
	}
	seen := map[string]bool{}
	if target.string("groupId") == "" {
		return nil, s.resumeRuntimeJob(ctx, tx, app, target, seen)
	}
	run, err := findRunForMember(ctx, tx, app, target)
	if err != nil {
		return nil, err
	}
	if run == nil || run.string("status") != "stop" && run.string("status") != "running" && run.string("status") != "create" {
		return nil, modelError("无法确认需要续跑的部署运行组")
	}
	resumeAll := run.string("status") == "stop"
	for _, member := range run.objects("groupMembers") {
		job, err := resolveRunMember(ctx, tx, app, run, member)
		if err != nil {
			return nil, err
		}
		if !resumeAll && job.string("jobId") != target.string("jobId") {
			continue
		}
		if err := s.resumeRuntimeJob(ctx, tx, app, job, seen); err != nil {
			return nil, err
		}
		member["jobId"], member["status"] = job["jobId"], job["status"]
		if !terminalJob(job.string("status")) {
			delete(member, "endTime")
		}
	}
	run["status"], run["lastUpdateTime"] = "running", now
	delete(run, "endTime")
	delete(run, "endDate")
	delete(run, "stopScope")
	return run, saveDocument(ctx, tx, modelGroupJobFamily, run.string("id"), run)
}

func (s service) resumeRuntimeJob(ctx context.Context, tx *sql.Tx, app string, job document, seen map[string]bool) error {
	id := job.string("jobId")
	if id == "" || seen[id] || len(seen) >= 1000 || job["runtimeGlobalWork"] != true {
		return modelError("部署作业与关联步骤无法确认")
	}
	seen[id] = true
	if job.string("status") == "success" {
		return nil
	}
	if job.string("status") != "stop" {
		return modelError("部署作业不在可续跑的停止状态")
	}
	work, found, err := s.readRuntimeWork(ctx, tx, id, app)
	if err != nil {
		return err
	}
	if !found || work.actor != job.string("createBy") || !s.deploymentBindingAvailable(app, work) {
		return modelError("部署作业与受理时的目标不匹配")
	}
	if work.ecsBinding != "" && !validECSGraph(work, job) || work.eksBinding != "" && !validEKSGraph(work, job) {
		return modelError("集群步骤与受理的部署图不一致")
	}
	if work.componentBinding != "" && !validComponentGraph(work, job) {
		return modelError("容器组件步骤与受理时的部署图不一致")
	}
	if work.ecrBinding != "" && !validECRGraph(work, job) {
		return modelError("镜像仓库步骤与受理时的部署图不一致")
	}
	if work.updateConfigBinding != "" {
		if work.updateConfigGraph != modelUpdateConfigGraph(job, job.objects("taskList")) {
			return modelError("配置步骤与受理时的部署图不一致")
		}
		ok, err := s.canUpdateModelConfig(ctx, tx, app, work.actor, work.action, false)
		if err != nil {
			return err
		}
		if !ok {
			return modelError("原账号无权恢复本环境配置更新")
		}
	}
	if work.fileBinding != "" {
		if work.fileGraph != modelFileGraphBinding(job, job.objects("taskList")) {
			return modelError("文件部署步骤与受理时不符")
		}
		allowed, err := s.canDeployStack(ctx, tx, work.actor, work.action, false)
		if err != nil {
			return err
		}
		if !allowed || s.iacAgent.Authorize == nil {
			return modelError("原账号无权恢复文件分发")
		}
		allowed, err = s.iacAgent.Authorize(ctx, tx, work.actor)
		if err != nil {
			return err
		}
		if !allowed {
			return modelError("原账号无权恢复文件分发")
		}
	}
	if work.scriptBinding != "" {
		if work.scriptGraph != modelScriptGraphBinding(job, job.objects("taskList")) {
			return modelError("脚本部署步骤与受理时不符")
		}
		allowed, err := s.canDeployStack(ctx, tx, work.actor, work.action, false)
		if err != nil {
			return err
		}
		if !allowed || s.iacAgent.Authorize == nil {
			return modelError("原账号无权恢复脚本执行")
		}
		allowed, err = s.iacAgent.Authorize(ctx, tx, work.actor)
		if err != nil {
			return err
		}
		if !allowed {
			return modelError("原账号无权恢复脚本执行")
		}
	}
	if work.apiBinding != "" {
		if work.apiGraph != modelSendAPIGraphBinding(job, job.objects("taskList")) {
			return modelError("接口调用步骤与受理时不符")
		}
		allowed, err := s.canDeployStack(ctx, tx, work.actor, work.action, false)
		if err != nil {
			return err
		}
		if !allowed {
			return modelError("原账号无权恢复接口调用")
		}
	}
	if work.resourceBinding != "" {
		if work.resourceGraph != modelResourceGraphBinding(job, job.objects("taskList")) {
			return modelError("资源部署步骤与受理时不符")
		}
		allowed, err := s.canDeployStack(ctx, tx, work.actor, work.action, false)
		if err != nil {
			return err
		}
		if !allowed {
			return modelError("原账号无权恢复资源部署步骤")
		}
	}
	for _, step := range work.catalogSteps {
		if step.Disabled || step.Result != "" {
			continue
		}
		allowed, err := s.canRecordStack(ctx, tx, app, work.actor, work.action, false)
		if err != nil {
			return err
		}
		if !allowed {
			return modelError("原操作账号无权恢复本环境的运维堆栈登记")
		}
		break
	}
	for _, step := range work.basementSteps {
		if step.Disabled {
			continue
		}
		o := ModelBasementOrder{Project: s.parameterEnvironment, App: app, Actor: work.actor, Action: work.action, Role: step.Spec.Role}
		allowed, err := s.canInstallBasement(ctx, tx, o, false)
		if err != nil {
			return err
		}
		if !allowed {
			return modelError("原操作账号无权恢复本环境的基础组件安装")
		}
	}
	if work.minionBinding != "" {
		ok, err := s.canInstallModelNode(ctx, tx, app, work.actor, work.action)
		if err != nil {
			return err
		}
		if !ok {
			return modelError("原操作账号无权恢复模型节点安装")
		}
	}
	if work.masterBinding != "" {
		ok, err := s.canReportMaster(ctx, tx, work.actor, work.action)
		if err != nil {
			return err
		}
		if !ok {
			return modelError("原账号无权恢复主节点登记")
		}
	}
	if work.ecsBinding != "" || work.eksBinding != "" || work.componentBinding != "" || work.ecrBinding != "" || work.xacBinding != "" || work.stackBinding != "" || work.elbCreateBinding != "" || work.modelEC2Binding != "" {
		ok, err := s.canDeployStack(ctx, tx, work.actor, work.action, false)
		if err != nil {
			return err
		}
		if !ok {
			return modelError("原账号无权恢复本环境的资源栈部署")
		}
	}
	if !strings.HasPrefix(work.binding, modelUpdateConfigPrefix) && !strings.HasPrefix(work.binding, modelFilePrefix) && !strings.HasPrefix(work.binding, catalogBindingPrefix) && !strings.HasPrefix(work.binding, ecsOnlyPrefix) && !strings.HasPrefix(work.binding, eksOnlyPrefix) && !strings.HasPrefix(work.binding, componentOnlyPrefix) && !strings.HasPrefix(work.binding, ecrOnlyBindingPrefix) && !strings.HasPrefix(work.binding, xacOnlyBindingPrefix) && !strings.HasPrefix(work.binding, modelBasementPrefix) && !strings.HasPrefix(work.binding, modelInstallPrefix) && !strings.HasPrefix(work.binding, csbLocalAppPrefix) && !isMasterOnlyBinding(work.binding) && !strings.HasPrefix(work.binding, csbOnlyBindingPrefix) && !strings.HasPrefix(work.binding, elbOnlyBindingPrefix) && !strings.HasPrefix(work.binding, modelEC2OnlyPrefix) && s.authorizeRuntimeWrite != nil {
		allowed, err := s.authorizeRuntimeWrite(ctx, tx, work.actor, work.action)
		if err != nil {
			return err
		}
		if !allowed {
			return modelError("原操作账号未获得当前配置写入权限")
		}
	}
	if work.protectedDefaults {
		allowed, err := s.canDecryptDeploymentDefaults(ctx, tx, work.actor)
		if err != nil {
			return err
		}
		if !allowed {
			return modelError(protectedDefaultDenied)
		}
	}
	for _, ref := range job.objects("taskList") {
		childID := ref.string("taskId")
		switch strings.ToLower(ref.string("taskType")) {
		case "app", "common":
			child, err := findDocument(ctx, tx, modelJobFamily, childID, "jobId", app, false)
			if err != nil {
				return err
			}
			if child.string("parentId") != id || child.string("groupId") != job.string("groupId") {
				return modelError("部署子作业关联无效")
			}
			if err := s.resumeRuntimeJob(ctx, tx, app, child, seen); err != nil {
				return err
			}
		default:
			task, err := readResourceJobTask(ctx, tx, app, id, childID)
			if err != nil {
				return err
			}
			if !strings.EqualFold(task.string("taskType"), ref.string("taskType")) {
				return modelError("部署步骤的类型与作业不一致")
			}
			if step, ok := work.stackSteps[childID]; ok && step.Input.ECR != nil && (step.Result == "fail" || step.Result == "timeout") {
				return modelError("已终止的镜像仓库步骤需要新的部署作业")
			}
			if step, ok := work.updateConfigSteps[childID]; ok && (step.Result == "fail" || step.Result == "timeout") {
				return modelError("已结束的配置更新需要新的部署作业")
			}
			if step, ok := work.fileSteps[childID]; ok && (step.Result == "fail" || step.Result == "timeout") {
				return modelError("已结束的文件步骤需要新的部署作业")
			}
			if step, ok := work.scriptSteps[childID]; ok && (step.Result == "fail" || step.Result == "timeout") {
				return modelError("已结束的脚本步骤需要新的部署作业")
			}
			if step, ok := work.apiSteps[childID]; ok && (step.Result == "fail" || step.Result == "timeout") {
				return modelError("已结束的接口调用步骤需要新的部署作业")
			}
			if step, ok := work.catalogSteps[childID]; ok && (step.Result == "fail" || step.Result == "timeout") {
				return modelError("已终止的运维堆栈登记需要新的部署作业")
			}
			if step, ok := work.basementSteps[childID]; ok && (step.Result == "fail" || step.Result == "timeout") {
				return modelError("已终止的基础组件步骤需要新的部署作业")
			}
			if step, ok := work.stackSteps[childID]; ok && step.Input.XAC != nil && (step.Result == "fail" || step.Result == "timeout") {
				return modelError("已结束的 XAC 步骤需要新的部署作业")
			}
			if task.string("status") == "success" {
				continue
			}
			if step, ok := work.minionSteps[childID]; ok && (step.Result == "fail" || step.Result == "timeout") {
				return modelError("已经结束的节点安装需要新的部署作业")
			}
			if step, ok := work.stackSteps[childID]; ok && (step.Result == "fail" || step.Result == "timeout") {
				return modelError("已结束的资源栈步骤需要新的部署作业")
			}
			if task.string("status") != "stop" && task.string("status") != "create" || task.string("configPhase") == "rejected" || task.string("configPhase") == "expired" || task.string("configPhase") == elbCreateUnconfirmedPhase || task.string("configPhase") == modelEC2Unconfirmed {
				return modelError("已失败的步骤需要新的部署作业")
			}
			task["status"] = "create"
			delete(task, "endDate")
			delete(task, "startDate")
			if work.pendingTask.Valid && work.pendingTask.String == childID || work.fileSteps[childID].Order != nil || work.scriptSteps[childID].Order != nil || !work.updateConfigSteps[childID].Deadline.IsZero() {
				task["status"] = "running"
			}
			if err := saveDocument(ctx, tx, taskFamily, childID, task); err != nil {
				return err
			}
		}
	}
	job["status"] = "running"
	if job.string("parentId") != "" && job.string("controlReleasedBy") == "" {
		job["status"] = "create"
	}
	delete(job, "endDate")
	delete(job, "stopScope")
	delete(job, "controlCheckedAt")
	return saveDocument(ctx, tx, modelJobFamily, id, job)
}
