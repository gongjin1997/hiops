package legacyappmodel

import (
	"context"
	"database/sql"
)

func resolveStandaloneControlSkips(plan *deploymentJob) error {
	for i := range plan.steps {
		step := &plan.steps[i]
		if step.child != nil {
			if err := resolveStandaloneControlSkips(step.child); err != nil {
				return err
			}
		} else if step.point.string("stepType") == "sleepStep" && step.point["disable"] != true {
			var err error
			step.skip, err = resolveControlSkip(step.point, plan.inputs, nil, nil)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (s service) deploymentRuntimeBinding(ctx context.Context, tx *sql.Tx, app, actor, action string, plans []*deploymentJob) (string, error) {
	var updates, files, scripts, apis, resSteps, installsMinion, catalog bool
	for _, plan := range plans {
		updates = updates || plan.updatesConfig
		files = files || plan.sendsFiles
		scripts = scripts || plan.runsScripts
		apis = apis || plan.sendsAPIs
		resSteps = resSteps || plan.runsResources
		installsMinion = installsMinion || plan.installsMinion
		catalog = catalog || plan.recordsStacks
	}
	if !updates && !files && !scripts && !apis && !resSteps && !catalog && !installsMinion {
		return "", nil
	}
	if actor == "" || action == "" {
		return "", modelError("缺少部署作业的原操作账号和动作")
	}
	var binding string
	if installsMinion {
		ok, err := s.canInstallModelNode(ctx, tx, app, actor, action)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", modelError("当前环境或原申请人无权执行模型节点安装")
		}
		target := modelInstallBinding(s.parameterEnvironment, app)
		for _, plan := range plans {
			plan.minionBinding = target
		}
		if binding == "" {
			binding = target
		}
	}
	if catalog {
		target := s.catalogBindingFor(app)
		allowed, err := s.canRecordStack(ctx, tx, app, actor, action, false)
		if err != nil {
			return "", err
		}
		if target == "" || !allowed {
			return "", modelError("当前账号无权在本环境登记运维堆栈组和成员")
		}
		for _, plan := range plans {
			plan.catalogBinding = target
		}
		if binding == "" {
			binding = target
		}
	}
	if updates {
		target := modelUpdateConfigBinding(s.parameterEnvironment, app)
		allowed, err := s.canUpdateModelConfig(ctx, tx, app, actor, action, false)
		if err != nil {
			return "", err
		}
		if !allowed {
			return "", modelError("原账号无权更新本环境应用的配置项")
		}
		for _, plan := range plans {
			plan.updateConfigBinding = target
		}
		if binding == "" {
			binding = target
		}
	}
	if files {
		target, err := s.admitModelFilePlans(ctx, tx, app, actor, action, plans)
		if err != nil {
			return "", err
		}
		if binding == "" {
			binding = target
		}
	}
	if scripts {
		target, err := s.admitModelScriptPlans(ctx, tx, app, actor, action, plans)
		if err != nil {
			return "", err
		}
		if binding == "" {
			binding = target
		}
	}
	if apis {
		target, err := s.admitModelSendAPIPlans(ctx, tx, app, actor, action, plans)
		if err != nil {
			return "", err
		}
		if binding == "" {
			binding = target
		}
	}
	if resSteps {
		target, err := s.admitModelResourcePlans(ctx, tx, app, actor, action, plans)
		if err != nil {
			return "", err
		}
		if binding == "" {
			binding = target
		}
	}
	return binding, nil
}

func saveSynchronousDeploymentLog(ctx context.Context, tx *sql.Tx, app, id, now string, plan *deploymentJob, step deploymentStep) error {
	msg, kind := "发送启动命令", step.point.string("stepType")
	switch {
	case step.point["disable"] == true:
		msg = "步骤已禁用，跳过"
	case kind == "sleepStep" && step.skip:
		msg = "skip=true,步骤跳过"
	case kind == "sleepStep" && plan.job.string("groupId") != "":
		msg = "获取启动信号"
	case kind == "sleepStep":
		msg = "模板独立运行，步骤跳过"
	}
	logID := uuid()
	log := document{"logId": logID, "taskId": id, "taskType": kind, "appId": app, "status": "success", "hostName": "local",
		"execResult": []document{{"time": now, "message": msg, "msg": msg, "status": "success"}}}
	return saveDocument(ctx, tx, taskLogFamily, logID, log)
}
