package group

import (
	"context"
	"database/sql"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/install"
	"hiops/internal/deploy/modelfile"
	"hiops/internal/deploy/runconfig"
	"hiops/internal/deploy/stack"
	"hiops/internal/deploy/step"
)

func resolveStandaloneControlSkips(plan *contract.DeploymentJob) error {
	for i := range plan.Steps {
		st := &plan.Steps[i]
		if st.Child != nil {
			if err := resolveStandaloneControlSkips(st.Child); err != nil {
				return err
			}
		} else if st.Point.String("stepType") == "sleepStep" && st.Point["disable"] != true {
			var err error
			st.Skip, err = runconfig.ResolveControlSkip(st.Point, plan.Inputs, nil, nil)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (s Service) deploymentRuntimeBinding(ctx context.Context, tx *sql.Tx, app, actor, action string, plans []*contract.DeploymentJob) (string, error) {
	var updates, files, scripts, apis, resSteps, installsMinion, catalog bool
	for _, plan := range plans {
		updates = updates || plan.UpdatesConfig
		files = files || plan.SendsFiles
		scripts = scripts || plan.RunsScripts
		apis = apis || plan.SendsAPIs
		resSteps = resSteps || plan.RunsResources
		installsMinion = installsMinion || plan.InstallsMinion
		catalog = catalog || plan.RecordsStacks
	}
	if !updates && !files && !scripts && !apis && !resSteps && !catalog && !installsMinion {
		return "", nil
	}
	if actor == "" || action == "" {
		return "", contract.ModelError("缺少部署作业的原操作账号和动作")
	}
	var binding string
	if installsMinion {
		ok, err := install.New(s.Service).CanInstallModelNode(ctx, tx, app, actor, action)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", contract.ModelError("当前环境或原申请人无权执行模型节点安装")
		}
		target := install.ModelInstallBinding(s.ParameterEnvironment, app)
		for _, plan := range plans {
			plan.MinionBinding = target
		}
		if binding == "" {
			binding = target
		}
	}
	if catalog {
		target := stack.New(s.Service).CatalogBindingFor(app)
		allowed, err := stack.New(s.Service).CanRecordStack(ctx, tx, app, actor, action, false)
		if err != nil {
			return "", err
		}
		if target == "" || !allowed {
			return "", contract.ModelError("当前账号无权在本环境登记运维堆栈组和成员")
		}
		for _, plan := range plans {
			plan.CatalogBinding = target
		}
		if binding == "" {
			binding = target
		}
	}
	if updates {
		target := step.ModelUpdateConfigBinding(s.ParameterEnvironment, app)
		allowed, err := step.New(s.Service).CanUpdateModelConfig(ctx, tx, app, actor, action, false)
		if err != nil {
			return "", err
		}
		if !allowed {
			return "", contract.ModelError("原账号无权更新本环境应用的配置项")
		}
		for _, plan := range plans {
			plan.UpdateConfigBinding = target
		}
		if binding == "" {
			binding = target
		}
	}
	if files {
		target, err := modelfile.New(s.Service).AdmitModelFilePlans(ctx, tx, app, actor, action, plans)
		if err != nil {
			return "", err
		}
		if binding == "" {
			binding = target
		}
	}
	if scripts {
		target, err := step.New(s.Service).AdmitModelScriptPlans(ctx, tx, app, actor, action, plans)
		if err != nil {
			return "", err
		}
		if binding == "" {
			binding = target
		}
	}
	if apis {
		target, err := step.New(s.Service).AdmitModelSendAPIPlans(ctx, tx, app, actor, action, plans)
		if err != nil {
			return "", err
		}
		if binding == "" {
			binding = target
		}
	}
	if resSteps {
		target, err := step.New(s.Service).AdmitModelResourcePlans(ctx, tx, app, actor, action, plans)
		if err != nil {
			return "", err
		}
		if binding == "" {
			binding = target
		}
	}
	return binding, nil
}

func saveSynchronousDeploymentLog(ctx context.Context, tx *sql.Tx, app, id, now string, plan *contract.DeploymentJob, st contract.DeploymentStep) error {
	msg, kind := "发送启动命令", st.Point.String("stepType")
	switch {
	case st.Point["disable"] == true:
		msg = "步骤已禁用，跳过"
	case kind == "sleepStep" && st.Skip:
		msg = "skip=true,步骤跳过"
	case kind == "sleepStep" && plan.Job.String("groupId") != "":
		msg = "获取启动信号"
	case kind == "sleepStep":
		msg = "模板独立运行，步骤跳过"
	}
	logID := contract.UUID()
	log := contract.Document{"logId": logID, "taskId": id, "taskType": kind, "appId": app, "status": "success", "hostName": "local",
		"execResult": []contract.Document{{"time": now, "message": msg, "msg": msg, "status": "success"}}}
	return contract.SaveDocument(ctx, tx, contract.TaskLogFamily, logID, log)
}
