package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"maps"
	"unicode/utf16"

	"errors"
	"gopkg.in/yaml.v3"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type deploymentJob struct {
	updatesConfig             bool
	updateConfigBinding       string
	sendsFiles                bool
	fileBinding, fileApproval string
	fileRules                 map[string]string
	runsScripts               bool
	scriptBinding             string
	scriptApproval            string
	sendsAPIs                 bool
	apiBinding                string
	runsResources             bool
	resourceBinding           string
	usesCSB                   bool
	job                       document
	model                     document
	steps                     []deploymentStep
	inputs                    map[string]document
	mapped                    map[string]bool
	recovery                  bool
	basementRoles             map[string]bool
	basementBinding           string
	installsMinion            bool
	minionBinding             string
	reportMasters             bool
	masterBinding             string
	recordsStacks             bool
	catalogBinding            string
	createsECS                bool
	ecsBinding                string
	ecsTargets                map[string]string
	createsEKS                bool
	eksBinding                string
	eksTargets                map[string]string
	createsComponent          bool
	componentBinding          string
	componentTargets          map[string]string
	createsECR                bool
	ecrBinding                string
	deploysXAC                bool
	xacBinding                string
	deploysStacks             bool
	resourceGraph             bool
	createsELB                bool
	createsEC2                bool
	modelEC2Binding           string
	elbCreateBinding          string
	stackBinding              string
	runtimeWrites             bool
	protectedDefaults         bool
}

type deploymentStep struct {
	point   document
	child   *deploymentJob
	skip    bool
	task    document
	message string
}

func (s service) deployApp(r *http.Request, in document) (reply, error) {
	if strings.TrimSpace(in.string("jobName")) == "" {
		return reply{}, modelError("作业名参数jobName不能为空!")
	}
	if in.string("regions") == "" || in.string("amId") == "" {
		return reply{}, modelError("配置中心标签参数 regions 和模板 amId 不能为空")
	}
	timeout, err := strconv.Atoi(in.string("timeOut"))
	if err != nil || timeout < 1 || timeout > 7*24*3600 {
		return reply{}, modelError("任务超时参数 timeOut 须为秒数")
	}
	input, err := readDeploymentInputs(in)
	if err != nil {
		return reply{}, err
	}
	ctx, app, actor := modelDeploymentContext(r), appID(r), r.Header.Get("userid")
	job, err := s.admitWithDeploymentDefaults(ctx, app, actor, func(tx *sql.Tx, defaults *deploymentDefaultInputs) (document, error) {
		plan, err := s.submitDeploymentModelWithDefaults(ctx, tx, app, actor, DeployPrefix+"/deployApp", in.string("amId"), in, input, defaults)
		if err != nil {
			return nil, err
		}
		return plan.job, nil
	})
	if err != nil {
		return reply{}, err
	}
	id := job.string("jobId")
	s.record(r, "job.deploy", id)
	return reply{Code: "200", Fields: document{"jobId": id}}, nil
}

func readDeploymentInputs(in document) (map[string]document, error) {
	input := map[string]document{}
	if in["inputParams"] == nil {
		return input, nil
	}
	for _, item := range in.objects("inputParams") {
		key := item.string("key")
		if key == "" || input[key] != nil {
			return nil, modelError("部署输入参数键为空或重复")
		}
		input[key] = item
	}
	return input, nil
}

func planLocalJob(ctx context.Context, tx *sql.Tx, app, actor string, in document, modelID, parentID, groupRun string,
	input map[string]document, path map[string]bool, size *int) (*deploymentJob, error) {
	plan, err := buildDeploymentJob(ctx, tx, app, actor, in, modelID, parentID, groupRun, input, path, size, false, nil)
	if err != nil {
		return nil, err
	}
	if groupRun == "" {
		return plan, resolveStandaloneControlSkips(plan)
	}
	return plan, nil
}

func (s service) submitDeploymentModel(ctx context.Context, tx *sql.Tx, app, actor, action, model string,
	in document, inputs map[string]document) (*deploymentJob, error) {
	return s.submitDeploymentModelWithDefaults(ctx, tx, app, actor, action, model, in, inputs, s.localDeploymentDefaults(app, actor, action))
}

func (s service) submitDeploymentModelWithDefaults(ctx context.Context, tx *sql.Tx, app, actor, action, model string,
	in document, inputs map[string]document, defaults *deploymentDefaultInputs) (*deploymentJob, error) {
	plan, err := buildDeploymentJob(ctx, tx, app, actor, in, model, "", "", inputs, map[string]bool{}, new(int), action != "", defaults)
	if err != nil {
		return nil, err
	}
	binding, err := s.deploymentRuntimeBinding(ctx, tx, app, actor, action, []*deploymentJob{plan})
	if err != nil {
		return nil, err
	}
	if binding == "" {
		if err := resolveStandaloneControlSkips(plan); err != nil {
			return nil, err
		}
	}
	if defaults != nil && defaults.protected {
		plan.protectedDefaults = true
	}
	return plan, s.saveDeploymentPlan(ctx, tx, app, plan, binding, action)
}

func buildDeploymentJob(ctx context.Context, tx *sql.Tx, app, actor string, in document, modelID, parentID, groupRun string,
	input map[string]document, path map[string]bool, size *int, runtimeAllowed bool, defaults *deploymentDefaultInputs) (*deploymentJob, error) {
	return buildDeploymentJobFrom(ctx, tx, app, actor, in, modelID, parentID, groupRun, input, path, size, runtimeAllowed, defaults, nil)
}

type planModelLoader func(context.Context, *sql.Tx, string, string) (document, error)

func buildDeploymentJobFrom(ctx context.Context, tx *sql.Tx, app, actor string, in document, modelID, parentID, groupRun string,
	input map[string]document, path map[string]bool, size *int, runtimeAllowed bool, defaults *deploymentDefaultInputs, load planModelLoader) (*deploymentJob, error) {
	if path[modelID] || len(path) > 30 || *size >= 1000 {
		return nil, modelError("部署模板存在循环引用或步骤超过限制")
	}
	*size = *size + 1
	path[modelID] = true
	defer delete(path, modelID)
	var model document
	var err error
	if load == nil {
		model, err = findModelForDeployment(ctx, tx, app, modelID, in.string("amVersion"))
	} else {
		model, err = load(ctx, tx, app, modelID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, modelError("部署应用/集群不存在或不可访问")
	}
	if err != nil {
		return nil, err
	}
	now := time.Now().Format(timeFormat)
	id := uuid()
	job := document{"jobId": id, "jobName": in.string("jobName"), "amId": modelID, "amName": model["amName"], "amVersion": model["amVersion"],
		"amType": model["amType"], "appId": app, "createBy": actor, "createDate": now, "startDate": now, "endDate": now, "status": "success",
		"regions": in.string("regions"), "timeOut": in.string("timeOut"), "pluginType": "local"}
	if parentID != "" {
		job["parentId"] = parentID
	}
	if groupRun != "" {
		job["groupId"] = groupRun
	}
	for _, key := range []string{"opsId", "environmentId", "subscribeId", "subSubscribeId", "fourNumber", "fourNumberType"} {
		if in.string(key) != "" {
			job[key] = in.string(key)
		}
	}
	steps := model.objects("steps")
	if len(steps) == 0 {
		return nil, modelError("部署模板的执行步骤为空")
	}
	if dv := declaredVarDefaults(model); len(dv) > 0 {
		input = mergeDeploymentInputs(dv, input)
	}
	if defaults != nil {
		values, err := defaults.forModel(ctx, tx, model, input)
		if err != nil {
			return nil, err
		}
		input = mergeDeploymentInputs(values, input)
	}
	plan := &deploymentJob{job: job, model: model, inputs: copyDeploymentInputs(input)}
	if groupRun == "" {
		if err := plan.applyInputDefaults(false); err != nil {
			return nil, err
		}
	}
	if err := planLocalSteps(ctx, tx, app, actor, in, plan, steps, path, size, 0, runtimeAllowed, load); err != nil {
		return nil, err
	}
	return plan, nil
}

func planLocalSteps(ctx context.Context, tx *sql.Tx, app, actor string, in document, plan *deploymentJob, steps []document,
	path map[string]bool, size *int, depth int, runtimeAllowed bool, load planModelLoader) error {
	if depth >= 30 {
		return modelError("组合步骤超过嵌套限制")
	}
	id, groupRun := plan.job.string("jobId"), plan.job.string("groupId")
	for _, step := range steps {
		if *size >= 1000 {
			return modelError("部署步骤超过限制")
		}
		*size += 1
		if step == nil || strings.TrimSpace(step.string("stepName")) == "" {
			return modelError("组合步骤缺少步骤名称")
		}
		point := deploymentStep{point: step}
		kind := step.string("stepType")
		if step["disable"] != true {
			var err error
			switch kind {
			case "app":
				childIn := maps.Clone(in)
				if stepVer := strings.TrimSpace(step.string("amVersion")); stepVer != "" {
					childIn["amVersion"] = stepVer
				} else {
					delete(childIn, "amVersion")
				}
				point.child, err = buildDeploymentJobFrom(ctx, tx, app, actor, childIn, step.string("amId"), id, groupRun, plan.inputs, path, size, runtimeAllowed, nil, load)
			case "common":
				point.child, err = planLocalCommon(ctx, tx, app, actor, in, plan, step, path, size, depth, runtimeAllowed, load)
			case "startStep", "sleepStep":
			case "updateConfig":
				if !runtimeAllowed {
					return modelError("当前入口未绑定模型配置更新")
				}
				if _, err = readModelUpdateConfigItems(step); err != nil {
					return err
				}
				plan.updatesConfig = true
			case "sendFile":
				if !runtimeAllowed {
					return modelError("当前入口未绑定模型文件分发")
				}
				_, err = modelFileSpec(step)
				plan.sendsFiles = true
			case "script":
				if !runtimeAllowed {
					return modelError("当前入口未绑定模型脚本执行")
				}
				_, _, err = modelScriptSpec(step)
				plan.runsScripts = true
			case "addGroup", "delGroup", "addUser", "delUser", "updateUser",
				"copyFile", "deleteFile", "sedProfile", "uncompress", "updatePermissions":
				if !runtimeAllowed {
					return modelError("当前入口未绑定内置运维步骤 " + kind)
				}
				_, _, err = compileBuiltinStepToScript(step)
				plan.runsScripts = true
			case "sendAPI":
				if isRemoteSendAPIStep(step) {
					if !runtimeAllowed {
						return modelError("当前入口未绑定远程接口脚本执行")
					}
					_, _, err = compileRemoteSendAPIToScript(step)
					plan.runsScripts = true
				} else {
					if !runtimeAllowed {
						return modelError("当前入口未绑定模型接口调用")
					}
					_, err = modelSendAPISpec(step)
					plan.sendsAPIs = true
				}
			case "aclRuleCreate", "aclCreate", "aclRuleDel", "gaussOp", "dnsBind", "initMaster", "createVPCHWC", "createSubNetHWC", sqlToolStepType:
				if !runtimeAllowed {
					return modelError("当前入口未绑定模型资源步骤 " + kind)
				}
				_, err = validateModelResourceStep(kind, step)
				plan.runsResources = true
				if kind == "gaussOp" {
					plan.usesCSB = true
				}
			case ecsStepType:
				if !runtimeAllowed {
					return modelError("当前入口未绑定云主机创建动作")
				}
				if _, err = readECSStep(step); err == nil {
					plan.createsECS = true
					plan.usesCSB = true
				}
			case eksStepType:
				if !runtimeAllowed {
					return modelError("当前入口未绑定建群动作")
				}
				if err = validateEKSOutput(step); err == nil {
					plan.createsEKS = true
				}
			case componentStepType:
				if !runtimeAllowed {
					return modelError("当前入口未绑定容器组件部署动作")
				}
				if _, err = readComponentStep(step); err == nil {
					plan.createsComponent = true
				}
			case ecrStepType:
				if !runtimeAllowed {
					return modelError("当前入口未绑定镜像仓库部署动作")
				}
				if _, err = readECRStep(step); err == nil {
					plan.createsECR = true
				}
			case xacStepType:
				if !runtimeAllowed {
					return modelError("当前入口未绑定 XAC 部署动作")
				}
				if _, err = readXACStep(step); err != nil {
					return err
				}
				plan.deploysXAC = true
			case "deployByCsb", cloudDNSStep, cloudELBStep:
				if !runtimeAllowed {
					return modelError("当前入口未绑定资源栈部署动作")
				}
				if _, err = deploymentStackSpec(step); err != nil {
					return err
				}
				plan.deploysStacks = true
				plan.usesCSB = true
				plan.resourceGraph = plan.resourceGraph || resourceStep(kind)
			case "createHedsEC2", "newCreateHedsEC2":
				if !runtimeAllowed {
					return modelError("当前入口未绑定云主机部署动作")
				}
				if err = validateModelEC2Step(step); err == nil {
					plan.createsEC2 = true
				}
			case elbCreateStepType:
				if !runtimeAllowed {
					return modelError("当前入口未绑定负载均衡部署动作")
				}
				if err = validateELBCreateStep(step); err == nil {
					plan.createsELB = true
				}
			case "installBasement":
				if !runtimeAllowed {
					return modelError("当前入口未绑定基础组件安装")
				}
				spec, e := basementStepSpec(step)
				if e != nil {
					return e
				}
				if plan.basementRoles == nil {
					plan.basementRoles = make(map[string]bool)
				}
				plan.basementRoles[spec.Role] = true
			case "installMinion":
				if !runtimeAllowed {
					return modelError("当前入口未绑定模型节点安装")
				}
				if _, err = deploymentInstallSpec(step); err == nil {
					plan.installsMinion = true
				}
			case catalogStepType:
				if !runtimeAllowed {
					return modelError("当前入口未绑定运维堆栈登记")
				}
				err = validateCatalogStep(step)
				plan.recordsStacks = true
			case "reportMaster":
				if !runtimeAllowed {
					return modelError("当前入口不支持受授权的 Master 登记")
				}
				if _, err = deploymentMasterSpec(step); err != nil {
					return err
				}
				plan.reportMasters = true
			case "syncIacConfigs":
				var configs []document
				configs, err = parseDeploymentSyncConfigs(step)
				if err == nil && len(configs) > 0 && !runtimeAllowed {
					return modelError("步骤 syncIacConfigs 需要支持原 Runtime 回执的受理入口")
				}
				point.point = maps.Clone(step)
				point.point["configs"] = configs
				plan.runtimeWrites = plan.runtimeWrites || len(configs) > 0
			default:
				return modelError("步骤 " + kind + " 需要已配置且授权的执行器")
			}
			if err != nil {
				return err
			}
		}
		if point.child != nil {
			plan.updatesConfig = plan.updatesConfig || point.child.updatesConfig
			plan.sendsFiles = plan.sendsFiles || point.child.sendsFiles
			plan.runsScripts = plan.runsScripts || point.child.runsScripts
			plan.sendsAPIs = plan.sendsAPIs || point.child.sendsAPIs
			plan.runsResources = plan.runsResources || point.child.runsResources
			plan.runtimeWrites = plan.runtimeWrites || point.child.runtimeWrites
			if len(point.child.basementRoles) != 0 {
				if plan.basementRoles == nil {
					plan.basementRoles = make(map[string]bool)
				}
				maps.Copy(plan.basementRoles, point.child.basementRoles)
			}
			plan.installsMinion = plan.installsMinion || point.child.installsMinion
			plan.recordsStacks = plan.recordsStacks || point.child.recordsStacks
			plan.reportMasters = plan.reportMasters || point.child.reportMasters
			plan.createsECS = plan.createsECS || point.child.createsECS
			plan.createsEKS = plan.createsEKS || point.child.createsEKS
			plan.createsComponent = plan.createsComponent || point.child.createsComponent
			plan.createsECR = plan.createsECR || point.child.createsECR
			plan.deploysXAC = plan.deploysXAC || point.child.deploysXAC
			plan.deploysStacks = plan.deploysStacks || point.child.deploysStacks
			plan.resourceGraph = plan.resourceGraph || point.child.resourceGraph
			plan.createsELB = plan.createsELB || point.child.createsELB
			plan.createsEC2 = plan.createsEC2 || point.child.createsEC2
		}
		plan.steps = append(plan.steps, point)
	}
	return nil
}

func readCommonSteps(step document) ([]document, error) {
	raw := step.string("yamlString")
	if len(utf16.Encode([]rune(raw))) > 20000 {
		return nil, modelError("组合步骤 YAML 超过长度限制")
	}
	dec := yaml.NewDecoder(strings.NewReader(raw))
	var input map[string]any
	if err := dec.Decode(&input); err != nil {
		return nil, modelError("组合步骤 YAML 格式错误")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, modelError("组合步骤须提供单个 YAML 文档")
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return nil, modelError("组合步骤 YAML 无法转换为步骤")
	}
	wrapped, err := decodeDocument(encoded)
	if err != nil {
		return nil, modelError("组合步骤 YAML 格式错误")
	}
	steps := wrapped.objects("steps")
	if len(steps) == 0 || len(steps) > 50 {
		return nil, modelError("组合步骤须包含 1 到 50 个子步骤")
	}
	return steps, nil
}

func planLocalCommon(ctx context.Context, tx *sql.Tx, app, actor string, in document, parent *deploymentJob, step document,
	path map[string]bool, size *int, depth int, runtimeAllowed bool, load planModelLoader) (*deploymentJob, error) {
	steps, err := readCommonSteps(step)
	if err != nil {
		return nil, err
	}
	job := maps.Clone(parent.job)
	job["jobId"], job["parentId"], job["jobName"], job["amName"], job["amType"] =
		uuid(), parent.job["jobId"], step["stepName"], step["stepName"], "commonSteps"
	child := &deploymentJob{job: job, model: document{"amId": parent.model["amId"], "assAmIds": parent.model["assAmIds"]}, inputs: copyDeploymentInputs(parent.inputs)}
	for _, sub := range steps {
		if sub == nil {
			return nil, modelError("组合子步骤须为对象")
		}
		if err := validateStep(sub); err != nil {
			return nil, err
		}
	}
	if err := planLocalSteps(ctx, tx, app, actor, in, child, steps, path, size, depth+1, runtimeAllowed, load); err != nil {
		return nil, err
	}
	return child, nil
}

func saveLocalJob(ctx context.Context, tx *sql.Tx, app string, plan *deploymentJob) error {
	return (service{}).saveDeploymentPlan(ctx, tx, app, plan, "", "")
}

func (s service) saveDeploymentPlan(ctx context.Context, tx *sql.Tx, app string, plan *deploymentJob, binding, action string) error {
	id, now := plan.job.string("jobId"), plan.job.string("createDate")
	status := "success"
	if binding != "" {
		status = "create"
		plan.job["runtimeGlobalWork"], plan.job["status"], plan.job["pluginType"] = true, status, runtimeConfigPlugin(binding)
		// v79 can still run its own admitted tasks. Its reconciler must skip
		// the new private envelope without repeatedly claiming an unreadable job.
		if plan.protectedDefaults {
			plan.job["pluginType"] = "local-work-v2"
		}
		if plan.updateConfigBinding != "" {
			plan.job["pluginType"] = modelUpdateConfigPlugin
		}
		if plan.fileBinding != "" {
			plan.job["pluginType"] = modelFilePlugin
		}
		if plan.scriptBinding != "" {
			plan.job["pluginType"] = modelScriptPlugin
		}
		if plan.apiBinding != "" {
			plan.job["pluginType"] = modelSendAPIPlugin
		}
		if plan.resourceBinding != "" {
			plan.job["pluginType"] = modelResourcePlugin
		}
		if plan.catalogBinding != "" {
			plan.job["pluginType"] = catalogPlugin
		}
		if plan.masterBinding != "" {
			plan.job["pluginType"] = masterReportPlugin
		}
		if plan.stackBinding != "" {
			plan.job["pluginType"] = csbStackPlugin
			if plan.resourceGraph {
				plan.job["pluginType"] = resourceStackPlugin
			}
		}
		if plan.elbCreateBinding != "" {
			plan.job["pluginType"] = elbCreatePlugin
		}
		if plan.modelEC2Binding != "" {
			plan.job["pluginType"] = modelEC2Plugin
		}
		if plan.minionBinding != "" {
			plan.job["pluginType"] = modelInstallPlugin
		}
		if plan.basementBinding != "" {
			plan.job["pluginType"] = modelBasementPlugin
		}
		if plan.xacBinding != "" {
			plan.job["pluginType"] = xacPlugin
		}
		if plan.ecrBinding != "" {
			plan.job["pluginType"] = ecrPlugin
		}
		if plan.componentBinding != "" {
			plan.job["pluginType"] = componentPlugin
		}
		if plan.eksBinding != "" {
			plan.job["pluginType"] = eksPlugin
		}
		if plan.ecsBinding != "" {
			plan.job["pluginType"] = ecsPlugin
		}
		if plan.job.string("csbDeployTaskId") != "" {
			plan.job["csbAppDriver"], plan.job["pluginType"] = plan.job["pluginType"], csbAppPlugin
		}
		plan.job["inputParams"] = runtimeWorkInputMetadata(plan.inputs, plan.mapped)
		delete(plan.job, "startDate")
		delete(plan.job, "endDate")
	}
	var configSteps map[string]admittedModelUpdateConfig
	var fileSteps map[string]modelFileStep
	var scriptSteps map[string]modelScriptStep
	var apiSteps map[string]modelSendAPIStep
	var resourceSteps map[string]modelResourceStep
	var catalogSteps map[string]catalogStep
	var basementSteps map[string]admittedBasementStep
	var minionSteps map[string]admittedInstallStep
	var masterSteps map[string]admittedMasterStep
	var stackSteps map[string]admittedStackStep
	var elbSteps map[string]runtimeELBCreateStep
	var computeSteps map[string]runtimeModelEC2Step
	tasks := make([]document, 0, len(plan.steps))
	for _, step := range plan.steps {
		point := step.point
		kind := point.string("stepType")
		if point["disable"] == true && (kind == "app" || kind == "common") {
			continue
		}
		if step.child != nil {
			if id := plan.job.string("csbDeployTaskId"); id != "" {
				step.child.job["csbDeployTaskId"] = id
			}
			step.child.protectedDefaults = plan.protectedDefaults
			step.child.updateConfigBinding = plan.updateConfigBinding
			step.child.fileBinding, step.child.fileRules, step.child.fileApproval = plan.fileBinding, plan.fileRules, plan.fileApproval
			step.child.scriptBinding, step.child.scriptApproval = plan.scriptBinding, plan.scriptApproval
			step.child.apiBinding = plan.apiBinding
			step.child.resourceBinding = plan.resourceBinding
			step.child.minionBinding = plan.minionBinding
			step.child.basementBinding = plan.basementBinding
			step.child.catalogBinding = plan.catalogBinding
			step.child.masterBinding = plan.masterBinding
			step.child.stackBinding = plan.stackBinding
			step.child.ecsBinding, step.child.ecsTargets = plan.ecsBinding, plan.ecsTargets
			step.child.eksBinding, step.child.eksTargets = plan.eksBinding, plan.eksTargets
			step.child.componentBinding, step.child.componentTargets = plan.componentBinding, plan.componentTargets
			step.child.ecrBinding = plan.ecrBinding
			step.child.xacBinding = plan.xacBinding
			step.child.resourceGraph = plan.resourceGraph
			step.child.elbCreateBinding = plan.elbCreateBinding
			step.child.modelEC2Binding = plan.modelEC2Binding
			if err := s.saveDeploymentPlan(ctx, tx, app, step.child, binding, action); err != nil {
				return err
			}
			tasks = append(tasks, document{"taskId": step.child.job["jobId"], "taskType": kind, "taskName": point["stepName"]})
			continue
		}
		taskID := uuid()
		exec := document{"stepName": point["stepName"], "stepType": kind}
		if binding != "" && point["disable"] == true {
			exec["disable"] = true
		}
		if kind == "updateConfig" && binding != "" {
			step := admittedModelUpdateConfig{ModelID: plan.job.string("amId"), Disabled: point["disable"] == true}
			if !step.Disabled {
				var err error
				step.Items, err = readModelUpdateConfigItems(point)
				step.Timeout = int(modelInstallDuration(modelInstallSpec{}, plan.job) / time.Second)
				// The original expands Fn over its full execution body after the
				// normal configs fields. Preserve declared scalar context as well.
				for _, key := range []string{"stepName", "execUser", "appid", "hostInfos"} {
					text := strings.NewReplacer("[userid]", plan.job.string("createBy"), "[appid]", app).Replace(point.string(key))
					if hasDeploymentFunction(text) {
						step.FunctionFields = append(step.FunctionFields, text)
					}
				}
				if err != nil {
					return err
				}
			}
			if configSteps == nil {
				configSteps = map[string]admittedModelUpdateConfig{}
			}
			configSteps[taskID] = step
		}
		if kind == "sendFile" && binding != "" {
			admitted := modelFileStep{ModelID: plan.job.string("amId"), Disabled: point["disable"] == true}
			if !admitted.Disabled {
				var err error
				admitted.Spec, err = modelFileSpec(point)
				if err != nil {
					return err
				}
				seconds, _ := strconv.Atoi(point.string("timeOut"))
				admitted.Timeout = int(modelInstallDuration(modelInstallSpec{Timeout: seconds}, plan.job) / time.Second)
			}
			if fileSteps == nil {
				fileSteps = map[string]modelFileStep{}
			}
			fileSteps[taskID] = admitted
		}
		if (kind == "script" || isBuiltinScriptStep(kind) || isRemoteSendAPIStep(point)) && binding != "" {
			admitted := modelScriptStep{ModelID: plan.job.string("amId"), Disabled: point["disable"] == true}
			if !admitted.Disabled {
				var err error
				switch {
				case kind == "script":
					admitted.Spec, admitted.Exports, err = modelScriptSpec(point)
				case isRemoteSendAPIStep(point):
					admitted.Spec, admitted.Exports, err = compileRemoteSendAPIToScript(point)
				default:
					admitted.Spec, admitted.Exports, err = compileBuiltinStepToScript(point)
				}
				if err != nil {
					return err
				}
				seconds, _ := strconv.Atoi(point.string("timeOut"))
				admitted.Timeout = int(modelInstallDuration(modelInstallSpec{Timeout: seconds}, plan.job) / time.Second)
			}
			if scriptSteps == nil {
				scriptSteps = map[string]modelScriptStep{}
			}
			scriptSteps[taskID] = admitted
		}
		if kind == "sendAPI" && !isRemoteSendAPIStep(point) && binding != "" {
			admitted := modelSendAPIStep{ModelID: plan.job.string("amId"), Disabled: point["disable"] == true}
			if !admitted.Disabled {
				spec, err := modelSendAPISpec(point)
				if err != nil {
					return err
				}
				spec.ModelID = plan.job.string("amId")
				admitted = spec
			}
			if apiSteps == nil {
				apiSteps = map[string]modelSendAPIStep{}
			}
			apiSteps[taskID] = admitted
		}
		if isModelResourceStep(kind) && binding != "" {
			admitted, err := validateModelResourceStep(kind, point)
			if err != nil {
				return err
			}
			admitted.ModelID = plan.job.string("amId")
			if resourceSteps == nil {
				resourceSteps = map[string]modelResourceStep{}
			}
			resourceSteps[taskID] = admitted
		}
		if kind == catalogStepType && binding != "" {
			if catalogSteps == nil {
				catalogSteps = make(map[string]catalogStep)
			}
			admitted := catalogStep{Disabled: point["disable"] == true, ModelID: plan.job.string("amId")}
			if !admitted.Disabled {
				admitted.Spec = catalogStepBody(point, plan.job)
			}
			catalogSteps[taskID] = admitted
		}
		if kind == "installBasement" && plan.basementBinding != "" {
			admitted := admittedBasementStep{Disabled: point["disable"] == true}
			if !admitted.Disabled {
				spec, err := basementStepSpec(point)
				if err != nil {
					return err
				}
				// Resolve the inherited timeout once when the original model is
				// admitted, before any public job progress can be edited.
				spec.Timeout = int(modelInstallDuration(modelInstallSpec{Timeout: spec.Timeout}, plan.job) / time.Second)
				admitted.Spec = spec
			}
			if basementSteps == nil {
				basementSteps = make(map[string]admittedBasementStep)
			}
			basementSteps[taskID] = admitted
		}
		if kind == "installMinion" && plan.minionBinding != "" {
			admitted := admittedInstallStep{Disabled: point["disable"] == true}
			if !admitted.Disabled {
				spec, err := deploymentInstallSpec(point)
				if err != nil {
					return err
				}
				admitted.Spec = spec
			}
			if minionSteps == nil {
				minionSteps = make(map[string]admittedInstallStep)
			}
			minionSteps[taskID] = admitted
		}
		if kind == "reportMaster" && point["disable"] != true {
			spec, err := deploymentMasterSpec(point)
			if err != nil {
				return err
			}
			if masterSteps == nil {
				masterSteps = make(map[string]admittedMasterStep)
			}
			masterSteps[taskID] = admittedMasterStep{MasterReportInput: spec}
		}
		if kind == ecsStepType && binding != "" {
			admitted := admittedStackStep{Disabled: point["disable"] == true, Input: CSBStackInput{ECS: &ecsModelStep{}}}
			if !admitted.Disabled {
				spec, err := readECSStep(point)
				if err != nil {
					return err
				}
				spec.Plan.AdminPass, err = s.ecsPlanPassword(ctx, tx, app, plan.model.string("amId"), spec.Plan.AdminPass)
				if err != nil {
					return err
				}
				admitted.Input.ECS = spec
				admitted.Timeout = eksStepTimeout(point, plan.job)
			}
			if stackSteps == nil {
				stackSteps = map[string]admittedStackStep{}
			}
			stackSteps[taskID] = admitted
		}
		if kind == eksStepType && binding != "" {
			admitted := admittedStackStep{Disabled: point["disable"] == true, Input: CSBStackInput{EKS: &eksModelStep{}}}
			if !admitted.Disabled {
				if err := validateEKSOutput(point); err != nil {
					return err
				}

				admitted.Input.EKS = &eksModelStep{Plan: eksTemplatePlan(), Output: point.string("outParam")}
				admitted.Timeout = eksStepTimeout(point, plan.job)
			}
			if stackSteps == nil {
				stackSteps = map[string]admittedStackStep{}
			}
			stackSteps[taskID] = admitted
		}
		if kind == componentStepType && binding != "" {
			admitted := admittedStackStep{Disabled: point["disable"] == true, Input: CSBStackInput{Component: &modelComponentStep{}}}
			if !admitted.Disabled {
				spec, err := readComponentStep(point)
				if err != nil {
					return err
				}
				admitted.Input.Component = spec
				admitted.Timeout = int(modelInstallDuration(modelInstallSpec{Timeout: spec.Timeout}, plan.job) / time.Second)
			}
			if stackSteps == nil {
				stackSteps = map[string]admittedStackStep{}
			}
			stackSteps[taskID] = admitted
		}
		if kind == ecrStepType && binding != "" {
			admitted := admittedStackStep{Disabled: point["disable"] == true, Input: CSBStackInput{ECR: &ecrModelStep{}}}
			if !admitted.Disabled {
				spec, err := readECRStep(point)
				if err != nil {
					return err
				}
				admitted.Input.ECR = spec
				admitted.Timeout = int(modelInstallDuration(modelInstallSpec{Timeout: spec.Timeout}, plan.job) / time.Second)
			}
			if stackSteps == nil {
				stackSteps = map[string]admittedStackStep{}
			}
			stackSteps[taskID] = admitted
		}
		if kind == xacStepType && (plan.xacBinding != "" || plan.ecrBinding != "" || plan.componentBinding != "" || plan.eksBinding != "" || plan.ecsBinding != "") {
			step := admittedStackStep{Disabled: point["disable"] == true}
			if !step.Disabled {
				spec, err := readXACStep(point)
				if err != nil {
					return err
				}
				step.Input.XAC = &spec
				step.Timeout = int(modelInstallDuration(modelInstallSpec{Timeout: spec.Timeout}, plan.job) / time.Second)
			}
			if stackSteps == nil {
				stackSteps = make(map[string]admittedStackStep)
			}
			stackSteps[taskID] = step
		}
		if (kind == "deployByCsb" || resourceStep(kind)) && point["disable"] != true {
			spec, err := deploymentStackSpec(point)
			if err != nil {
				return err
			}
			if stackSteps == nil {
				stackSteps = make(map[string]admittedStackStep)
			}
			// The task title is the original template label. The execution
			// snapshot records the label in the admitted job's context.
			exec["stepName"], err = s.provider.csbStack.taskField(plan.job.string("createBy"), point.string("stepName"))
			if err != nil {
				return err
			}
			if spec.Resource != nil {
				spec.Resource, err = s.provider.csbStack.bindResourceContext(plan.job.string("createBy"), spec.Resource)
				if err != nil {
					return err
				}
			}
			stackSteps[taskID] = admittedStackStep{Input: spec}
		}
		if modelEC2Kind(kind) && point["disable"] != true {
			if computeSteps == nil {
				computeSteps = make(map[string]runtimeModelEC2Step)
			}
			computeSteps[taskID] = runtimeModelEC2Step{Spec: modelEC2Original(point)}
		}
		if kind == elbCreateStepType && point["disable"] != true {
			if elbSteps == nil {
				elbSteps = make(map[string]runtimeELBCreateStep)
			}
			elbSteps[taskID] = runtimeELBCreateStep{Spec: document{
				"stepType": kind, "relatedEc2": point["relatedEc2"], "listeners": point["listeners"], "outParam": point["outParam"],
			}}
		}
		if kind == "syncIacConfigs" && point["disable"] != true {
			exec["configs"] = point["configs"]
		}
		if kind == "sleepStep" {
			for _, key := range []string{"startAmId", "startName", "amName", "dependList", "skip"} {
				if value, exists := point[key]; exists {
					exec[key] = value
				}
			}
		}
		body, err := json.Marshal(exec)
		if err != nil {
			return err
		}
		task := document{"taskId": taskID, "taskType": kind, "taskName": point["stepName"], "jobId": id, "appId": app, "status": status,
			"createDate": now, "execBody": string(body)}
		if binding == "" {
			task["startDate"], task["endDate"] = now, now
		} else {
			task["timeOut"] = plan.job["timeOut"]
			if (kind == "sleepStep" || kind == "reportMaster" || kind == "installMinion" || kind == "installBasement" || scopedStackKind(kind)) && point["timeOut"] != nil {
				task["timeOut"] = point["timeOut"]
			}
		}
		if err := saveDocument(ctx, tx, taskFamily, taskID, task); err != nil {
			return err
		}
		if binding == "" {
			if err := saveSynchronousDeploymentLog(ctx, tx, app, taskID, now, plan, step); err != nil {
				return err
			}
		}
		tasks = append(tasks, document{"taskId": taskID, "taskType": kind, "taskName": point["stepName"]})
	}
	plan.job["taskList"] = tasks
	if err := saveDocument(ctx, tx, modelJobFamily, id, plan.job); err != nil {
		return err
	}
	if binding != "" {
		graph := ""
		if plan.fileBinding != "" {
			graph = modelFileGraphBinding(plan.job, tasks)
		}
		scriptGraph := ""
		if plan.scriptBinding != "" {
			scriptGraph = modelScriptGraphBinding(plan.job, tasks)
		}
		apiGraph := ""
		if plan.apiBinding != "" {
			apiGraph = modelSendAPIGraphBinding(plan.job, tasks)
		}
		resourceGraph := ""
		if plan.resourceBinding != "" {
			resourceGraph = modelResourceGraphBinding(plan.job, tasks)
		}
		configGraph := ""
		if plan.updateConfigBinding != "" {
			configGraph = modelUpdateConfigGraph(plan.job, tasks)
		}
		ecsGraph := ""
		if plan.ecsBinding != "" {
			ecsGraph = ecsGraphBinding(plan.job, tasks)
		}
		eksGraph := ""
		if plan.eksBinding != "" {
			eksGraph = eksGraphBinding(plan.job, tasks)
		}
		componentGraph := ""
		if plan.componentBinding != "" {
			componentGraph = componentGraphBinding(plan.job, tasks)
		}
		ecrGraph := ""
		if plan.ecrBinding != "" {
			ecrGraph = ecrGraphBinding(plan.job, tasks)
		}
		if err := s.createRuntimeWork(ctx, tx, runtimeWork{ecsBinding: plan.ecsBinding, ecsGraph: ecsGraph, ecsTargets: plan.ecsTargets, eksBinding: plan.eksBinding, eksTargets: plan.eksTargets, eksGraph: eksGraph, componentBinding: plan.componentBinding, componentTargets: plan.componentTargets, componentGraph: componentGraph, ecrBinding: plan.ecrBinding, ecrGraph: ecrGraph, updateConfigBinding: plan.updateConfigBinding, updateConfigGraph: configGraph, updateConfigSteps: configSteps,
			jobID: id, appID: app, actor: plan.job.string("createBy"), binding: binding, action: action, inputs: plan.inputs,
			fileGraph: graph, fileBinding: plan.fileBinding, fileRules: plan.fileRules, fileApproval: plan.fileApproval, fileSteps: fileSteps,
			scriptGraph: scriptGraph, scriptBinding: plan.scriptBinding, scriptApproval: plan.scriptApproval, scriptSteps: scriptSteps,
			apiGraph: apiGraph, apiBinding: plan.apiBinding, apiSteps: apiSteps,
			resourceGraph: resourceGraph, resourceBinding: plan.resourceBinding, resourceSteps: resourceSteps,
			catalogBinding: plan.catalogBinding, catalogSteps: catalogSteps,
			protectedDefaults: plan.protectedDefaults, masterBinding: plan.masterBinding, masterSteps: masterSteps,
			stackBinding: plan.stackBinding, stackSteps: stackSteps, xacBinding: plan.xacBinding,
			elbCreateBinding: plan.elbCreateBinding, elbCreateSteps: elbSteps,
			modelEC2Binding: plan.modelEC2Binding, modelEC2Steps: computeSteps,
			minionBinding: plan.minionBinding, minionSteps: minionSteps,
			basementBinding: plan.basementBinding, basementSteps: basementSteps,
		}); err != nil {
			return err
		}
	}
	if plan.job.string("amType") == "commonSteps" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{deployNum}',
 to_jsonb((CASE WHEN (payload->>'deployNum') ~ '^[0-9]{1,18}$' THEN (payload->>'deployNum')::bigint ELSE 0 END + 1)::text))
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, modelFamily, plan.model.string("amId"), app)
	if err != nil {
		return err
	}
	return incrementVersionedModelDeployNum(ctx, tx, app, plan.model.string("amId"), plan.model.string("amVersion"))
}
