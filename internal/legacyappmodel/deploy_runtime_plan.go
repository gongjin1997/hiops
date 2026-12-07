package legacyappmodel

import (
	"context"
	"database/sql"
	"maps"
	"unicode/utf16"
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

func parseDeploymentSyncConfigs(step document) ([]document, error) {
	var entries []document
	switch raw := step["configs"].(type) {
	case []any:
		entries = step.objects("configs")
	case []document:
		entries = raw
	default:
		return nil, modelError("同步全局配置的 configs 须为数组")
	}
	configs := make([]document, 0, len(entries))
	for _, entry := range entries {
		key, keyOK := entry["key"].(string)
		source, sourceOK := entry["inputParam"].(string)
		if !keyOK || !sourceOK || !runtimeGlobalParameterKey.MatchString(key) || !runtimeGlobalParameterKey.MatchString(source) {
			return nil, modelError("同步全局配置的 key 或 inputParam 无效")
		}
		config := document{"key": key, "inputParam": source}
		if raw := entry["appid"]; raw != nil {
			target, ok := raw.(string)
			if !ok || target != "" && !runtimeGlobalParameterKey.MatchString(target) {
				return nil, modelError("同步全局配置的应用归属无效")
			}
			config["appid"] = target
		}
		if raw := entry["description"]; raw != nil {
			description, ok := raw.(string)
			if !ok || len(utf16.Encode([]rune(description))) > 256 {
				return nil, modelError("同步全局配置的 description 无效")
			}
			config["description"] = description
		}
		if raw := entry["encrypt"]; raw != nil {
			encrypt, ok := raw.(bool)
			if !ok {
				return nil, modelError("同步全局配置的 encrypt 须为布尔值")
			}
			config["encrypt"] = encrypt
		}
		configs = append(configs, config)
	}
	return configs, nil
}

func planUsesCSB(plan *deploymentJob) bool {
	if plan == nil {
		return false
	}
	if plan.usesCSB {
		return true
	}
	for i := range plan.steps {
		if planUsesCSB(plan.steps[i].child) {
			return true
		}
	}
	return false
}

func (s service) deploymentRuntimeBinding(ctx context.Context, tx *sql.Tx, app, actor, action string, plans []*deploymentJob) (string, error) {
	if s.provider.CSBDisabled() {
		for _, plan := range plans {
			if planUsesCSB(plan) {
				return "", modelError("CSB 通道已停用，请改用本地步骤或 sqlTool")
			}
		}
	}
	basementRoles := make(map[string]bool)
	var updates, files, scripts, apis, resSteps, parameters, masterReports, stacks, resources, elbCreate, modelEC2, installsMinion, xac, ecr, component, eks, ecs, catalog bool
	for _, plan := range plans {
		updates = updates || plan.updatesConfig
		files = files || plan.sendsFiles
		scripts = scripts || plan.runsScripts
		apis = apis || plan.sendsAPIs
		resSteps = resSteps || plan.runsResources
		maps.Copy(basementRoles, plan.basementRoles)
		installsMinion = installsMinion || plan.installsMinion
		parameters = parameters || plan.runtimeWrites
		masterReports = masterReports || plan.reportMasters
		catalog = catalog || plan.recordsStacks
		ecs = ecs || plan.createsECS
		eks = eks || plan.createsEKS
		component = component || plan.createsComponent
		ecr = ecr || plan.createsECR
		xac = xac || plan.deploysXAC
		stacks = stacks || plan.deploysStacks
		resources = resources || plan.resourceGraph
		elbCreate = elbCreate || plan.createsELB
		modelEC2 = modelEC2 || plan.createsEC2
	}
	if !updates && !files && !scripts && !apis && !resSteps && !catalog && !parameters && !masterReports && !stacks && !elbCreate && !modelEC2 && !installsMinion && !ecs && !eks && !component && !ecr && !xac && len(basementRoles) == 0 {
		return "", nil
	}
	if actor == "" || action == "" {
		return "", modelError("缺少部署作业的原操作账号和动作")
	}
	var binding string
	if parameters {
		var err error
		binding, err = s.selectedParameterBinding(ctx, tx, app)
		if err != nil {
			return "", err
		}
		if binding == "" {
			return "", modelError("当前环境尚未登记 Runtime 或启用本环境部署参数")
		}
		if s.authorizeRuntimeWrite != nil {
			ok, err := s.authorizeRuntimeWrite(ctx, tx, actor, action)
			if err != nil {
				return "", err
			}
			if !ok {
				return "", modelError("当前操作人无权提交原 Runtime 全局配置")
			}
		}
	}
	if masterReports {
		target := s.provider.MasterReportBinding(app)
		if target == "" {
			return "", modelError("本环境尚未登记主节点管理服务")
		}
		allowed, err := s.canReportMaster(ctx, tx, actor, action)
		if err != nil {
			return "", err
		}
		if !allowed {
			return "", modelError("主节点登记需要本环境的管理权限")
		}
		for _, plan := range plans {
			plan.masterBinding = target
		}
		if binding == "" {
			binding = masterOnlyBindingPrefix + target
		}
	}
	if stacks || elbCreate || modelEC2 || xac || ecr || component || eks || ecs {
		allowed, err := s.canDeployStack(ctx, tx, actor, action, false)
		if err != nil {
			return "", err
		}
		if !allowed {
			return "", modelError("当前账号无权提交本环境的资源部署")
		}
	}
	if modelEC2 {
		site := s.provider.modelEC2Site(app)
		if site == nil {
			return "", modelError("当前环境尚未登记云主机创建和查询服务")
		}
		for _, plan := range plans {
			plan.modelEC2Binding = site.binding
		}
		if binding == "" {
			binding = modelEC2OnlyPrefix + site.binding
		}
	}
	if elbCreate {
		target := s.provider.ELBCreateBinding(app)
		if target == "" {
			return "", modelError("当前环境尚未登记分步负载均衡服务")
		}
		for _, plan := range plans {
			plan.elbCreateBinding = target
		}
		if binding == "" {
			binding = elbOnlyBindingPrefix + target
		}
	}
	if stacks {
		target := s.provider.CSBStackBinding(app)
		if resources {
			target = s.provider.resourceBinding(app)
		}
		if target == "" {
			return "", modelError("当前环境尚未登记资源栈部署服务")
		}
		for _, plan := range plans {
			plan.stackBinding = target
			plan.resourceGraph = resources
		}
		if binding == "" {
			binding = csbOnlyBindingPrefix + target
		}
	}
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
	if len(basementRoles) != 0 {
		for _, role := range []string{"agent", "master", "router"} {
			if !basementRoles[role] {
				continue
			}
			order := ModelBasementOrder{Project: s.parameterEnvironment, App: app, Actor: actor, Action: action, Role: role}
			allowed, err := s.canInstallBasement(ctx, tx, order, false)
			if err != nil {
				return "", err
			}
			if !allowed {
				return "", modelError("当前账号无权在本环境安装基础组件 " + role)
			}
		}
		target := modelBasementBinding(s.parameterEnvironment, app)
		for _, plan := range plans {
			plan.basementBinding = target
		}
		if binding == "" {
			binding = target
		}
	}
	if ecs {
		target := s.provider.ECSBinding(app)
		if target == "" || s.parameterApp != app {
			return "", modelError("当前环境尚未登记云主机创建和查询站点")
		}
		for _, p := range plans {
			p.ecsBinding, p.ecsTargets = target, s.provider.ecsTargets(app)
		}
		if binding == "" {
			binding = ecsOnlyPrefix + target
		}
	}
	if eks {
		target := s.provider.EKSBinding(app)
		if target == "" || s.parameterApp != app {
			return "", modelError("当前环境尚未登记集群创建和查询站点")
		}
		for _, p := range plans {

			p.eksBinding, p.eksTargets = target, s.provider.eksTargets(app)
		}
		if binding == "" {
			binding = eksOnlyPrefix + target
		}
	}
	if component {
		target := s.provider.ComponentBinding(app)
		if target == "" || s.parameterApp != app {
			return "", modelError("当前环境尚未登记容器组件集群")
		}
		for _, plan := range plans {
			plan.componentBinding, plan.componentTargets = target, s.provider.componentTargets(app)
		}
		if binding == "" {
			binding = componentOnlyPrefix + target
		}
	}
	if ecr {
		target := s.provider.ECRBinding(app)
		if target == "" {
			return "", modelError("当前环境尚未登记镜像仓库创建和查询服务")
		}
		for _, plan := range plans {
			plan.ecrBinding = target
		}
		if binding == "" {
			binding = ecrOnlyBindingPrefix + target
		}
	}
	if xac {
		target := s.provider.XACBinding(app)
		if target == "" {
			return "", modelError("当前环境尚未登记 XAC 栈部署服务")
		}
		for _, plan := range plans {
			plan.xacBinding = target
		}
		if binding == "" {
			binding = xacOnlyBindingPrefix + target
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
	for _, plan := range plans {
		if eks || component || ecs {
			if err := s.checkClusterPlanInputs(ctx, tx, app, plan, map[string]bool{}); err != nil {
				return "", err
			}
		}
		if err := s.validateDeploymentRuntimeTargets(app, binding, plan, plan.masterBinding, plan.stackBinding); err != nil {
			return "", err
		}
	}
	return binding, nil
}

func (s service) validateDeploymentRuntimeTargets(app, binding string, plan *deploymentJob, masterBinding, stackBinding string) error {
	for _, step := range plan.steps {
		if step.point["disable"] == true {
			continue
		}
		if step.child != nil {
			if err := s.validateDeploymentRuntimeTargets(app, binding, step.child, masterBinding, stackBinding); err != nil {
				return err
			}
		} else if step.point.string("stepType") == ecrStepType {
			if err := s.validateECRScopeDefinition(app, step.point); err != nil {
				return err
			}
		} else if step.point.string("stepType") == xacStepType {
			spec, err := readXACStep(step.point)
			if err != nil {
				return err
			}
			if err = s.provider.validateXACDefinition(app, s.provider.XACBinding(app), spec); err != nil {
				return modelError("XAC 模板与当前环境的执行目标不匹配")
			}
		} else if step.point.string("stepType") == "reportMaster" {
			in, err := deploymentMasterSpec(step.point)
			if err != nil {
				return err
			}
			if !inHasMasterReferences(in) {
				if err = s.provider.PrepareMasterReport(app, masterBinding, in); err != nil {
					return modelError("主节点登记参数与本环境目标不一致")
				}
			}
		} else if kind := step.point.string("stepType"); kind == "deployByCsb" || resourceStep(kind) {
			if err := s.validateStackTarget(app, stackBinding, plan.job.string("createBy"), step.point); err != nil {
				return err
			}
		} else if step.point.string("stepType") == "syncIacConfigs" {
			configs, _ := step.point["configs"].([]document)
			for _, config := range configs {
				if !s.parameterTargetAllowed(app, binding, config.string("appid")) {
					return modelError("部署步骤指定的全局配置应用不属于当前环境")
				}
			}
		}
	}
	return nil
}

func saveSynchronousDeploymentLog(ctx context.Context, tx *sql.Tx, app, id, now string, plan *deploymentJob, step deploymentStep) error {
	msg, kind := "发送启动命令", step.point.string("stepType")
	switch {
	case step.point["disable"] == true:
		msg = "步骤已禁用，跳过"
	case kind == "syncIacConfigs":
		msg = "没有待同步的全局配置"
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
