package group

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/install"
	modelpkg "hiops/internal/deploy/model"
	"hiops/internal/deploy/modelfile"
	"hiops/internal/deploy/runconfig"
	"hiops/internal/deploy/stack"
	steppkg "hiops/internal/deploy/step"
	"hiops/internal/execution"
	"hiops/internal/httpx"
)

func protectedTargetError(err error) error {
	var re *httpx.ReleaseError
	if errors.As(err, &re) {
		return contract.ModelError(re.Message)
	}
	var business contract.ModelError
	if errors.As(err, &business) {
		return business
	}
	return err
}

func (s Service) deployApp(r *http.Request, in contract.Document) (contract.Reply, error) {
	if strings.TrimSpace(in.String("jobName")) == "" {
		return contract.Reply{}, contract.ModelError("作业名参数jobName不能为空!")
	}
	if in.String("regions") == "" || in.String("amId") == "" {
		return contract.Reply{}, contract.ModelError("配置中心标签参数 regions 和模板 amId 不能为空")
	}
	timeout, err := strconv.Atoi(in.String("timeOut"))
	if err != nil || timeout < 1 || timeout > 7*24*3600 {
		return contract.Reply{}, contract.ModelError("任务超时参数 timeOut 须为秒数")
	}
	targetEnv := strings.TrimSpace(in.String("targetEnvironment"))
	if targetEnv == "" {
		targetEnv = strings.TrimSpace(in.String("environment"))
	}
	if targetEnv == "" {
		targetEnv = strings.TrimSpace(r.Header.Get("X-Target-Environment"))
	}
	changePlanID := strings.TrimSpace(in.String("changePlanId"))
	if changePlanID == "" {
		changePlanID = strings.TrimSpace(r.Header.Get("X-Change-Plan-Id"))
	}
	input, err := runconfig.ReadDeploymentInputs(in)
	if err != nil {
		return contract.Reply{}, err
	}
	ctx, app, actor := modelfile.ModelDeploymentContext(r), contract.AppID(r), r.Header.Get("userid")
	job, err := s.AdmitWithDeploymentDefaults(ctx, app, actor, func(tx *sql.Tx, defaults *DeploymentDefaultInputs) (contract.Document, error) {
		plan, err := s.SubmitDeploymentModelWithDefaults(ctx, tx, app, actor, contract.DeployPrefix+"/deployApp", in.String("amId"), in, input, defaults)
		if err != nil {
			return nil, err
		}
		resolvedTarget, verifiedChange := targetEnv, changePlanID
		if s.AuthorizeProtectedTarget != nil {
			hosts, hasHostSteps, hasDynamicHosts := CollectPlanDeploymentHosts([]*contract.DeploymentJob{plan})
			resolvedTarget, verifiedChange, err = s.AuthorizeProtectedTarget(ctx, tx, targetEnv, changePlanID, hosts, !hasHostSteps, hasDynamicHosts)
			if err != nil {
				return nil, protectedTargetError(err)
			}
		}
		if resolvedTarget != "" || verifiedChange != "" {
			if resolvedTarget != "" {
				plan.Job["targetEnvironment"] = resolvedTarget
			}
			if verifiedChange != "" {
				plan.Job["changePlanId"] = verifiedChange
			}
			if err := contract.SaveDocument(ctx, tx, contract.ModelJobFamily, plan.Job.String("jobId"), plan.Job); err != nil {
				return nil, err
			}
		}
		return plan.Job, nil
	})
	if err != nil {
		return contract.Reply{}, err
	}
	id := job.String("jobId")
	s.Record(r, "job.deploy", id)
	return contract.Reply{Code: "200", Fields: contract.Document{"jobId": id}}, nil
}

func (s Service) SubmitDeploymentModel(ctx context.Context, tx *sql.Tx, app, actor, action, model string,
	in contract.Document, inputs map[string]contract.Document) (*contract.DeploymentJob, error) {
	return s.SubmitDeploymentModelWithDefaults(ctx, tx, app, actor, action, model, in, inputs, s.LocalDeploymentDefaults(app, actor, action))
}

func (s Service) SubmitDeploymentModelWithDefaults(ctx context.Context, tx *sql.Tx, app, actor, action, model string,
	in contract.Document, inputs map[string]contract.Document, defaults *DeploymentDefaultInputs) (*contract.DeploymentJob, error) {
	plan, err := BuildDeploymentJob(ctx, tx, app, actor, in, model, "", "", inputs, map[string]bool{}, new(int), action != "", defaults)
	if err != nil {
		return nil, err
	}
	binding, err := s.deploymentRuntimeBinding(ctx, tx, app, actor, action, []*contract.DeploymentJob{plan})
	if err != nil {
		return nil, err
	}
	if binding == "" {
		if err := resolveStandaloneControlSkips(plan); err != nil {
			return nil, err
		}
	}
	if defaults != nil && defaults.protected {
		plan.ProtectedDefaults = true
	}
	if err := CheckSameTargetActiveDeploymentTx(ctx, tx, app, []*contract.DeploymentJob{plan}); err != nil {
		return nil, err
	}
	return plan, s.saveDeploymentPlan(ctx, tx, app, plan, binding, action)
}

func BuildDeploymentJob(ctx context.Context, tx *sql.Tx, app, actor string, in contract.Document, modelID, parentID, groupRun string,
	input map[string]contract.Document, path map[string]bool, size *int, runtimeAllowed bool, defaults *DeploymentDefaultInputs) (*contract.DeploymentJob, error) {
	return buildDeploymentJobFrom(ctx, tx, app, actor, in, modelID, parentID, groupRun, input, path, size, runtimeAllowed, defaults, nil)
}

type planModelLoader func(context.Context, *sql.Tx, string, string) (contract.Document, error)

func buildDeploymentJobFrom(ctx context.Context, tx *sql.Tx, app, actor string, in contract.Document, modelID, parentID, groupRun string,
	input map[string]contract.Document, path map[string]bool, size *int, runtimeAllowed bool, defaults *DeploymentDefaultInputs, load planModelLoader) (*contract.DeploymentJob, error) {
	if path[modelID] || len(path) > 30 || *size >= 1000 {
		return nil, contract.ModelError("部署模板存在循环引用或步骤超过限制")
	}
	*size = *size + 1
	path[modelID] = true
	defer delete(path, modelID)
	var model contract.Document
	var err error
	if load == nil {
		model, err = modelpkg.FindModelForDeployment(ctx, tx, app, modelID, in.String("amVersion"))
	} else {
		model, err = load(ctx, tx, app, modelID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, contract.ModelError("部署应用/集群不存在或不可访问")
	}
	if err != nil {
		return nil, err
	}
	now := time.Now().Format(contract.TimeFormat)
	id := contract.UUID()
	job := contract.Document{"jobId": id, "jobName": in.String("jobName"), "amId": modelID, "amName": model["amName"], "amVersion": model["amVersion"],
		"amType": model["amType"], "appId": app, "createBy": actor, "createDate": now, "startDate": now, "endDate": now, "status": "success",
		"regions": in.String("regions"), "timeOut": in.String("timeOut"), "pluginType": "local"}
	if parentID != "" {
		job["parentId"] = parentID
	}
	if groupRun != "" {
		job["groupId"] = groupRun
	}
	for _, key := range []string{"opsId", "environmentId", "subscribeId", "subSubscribeId", "fourNumber", "fourNumberType", "serviceName"} {
		if in.String(key) != "" {
			job[key] = in.String(key)
		}
	}
	steps := model.Objects("steps")
	if len(steps) == 0 {
		return nil, contract.ModelError("部署模板的执行步骤为空")
	}
	if dv := modelpkg.DeclaredVarDefaults(model); len(dv) > 0 {
		input = MergeDeploymentInputs(dv, input)
	}
	if defaults != nil {
		values, err := defaults.forModel(ctx, tx, model, input)
		if err != nil {
			return nil, err
		}
		input = MergeDeploymentInputs(values, input)
	}
	plan := &contract.DeploymentJob{Job: job, Model: model, Inputs: copyDeploymentInputs(input)}
	if groupRun == "" {
		if err := applyInputDefaults(plan, false); err != nil {
			return nil, err
		}
	}
	if err := planLocalSteps(ctx, tx, app, actor, in, plan, steps, path, size, 0, runtimeAllowed, load); err != nil {
		return nil, err
	}
	return plan, nil
}

func planLocalSteps(ctx context.Context, tx *sql.Tx, app, actor string, in contract.Document, plan *contract.DeploymentJob, steps []contract.Document,
	path map[string]bool, size *int, depth int, runtimeAllowed bool, load planModelLoader) error {
	if depth >= 30 {
		return contract.ModelError("组合步骤超过嵌套限制")
	}
	id, groupRun := plan.Job.String("jobId"), plan.Job.String("groupId")
	for _, step := range steps {
		if *size >= 1000 {
			return contract.ModelError("部署步骤超过限制")
		}
		*size += 1
		if step == nil || strings.TrimSpace(step.String("stepName")) == "" {
			return contract.ModelError("组合步骤缺少步骤名称")
		}
		point := contract.DeploymentStep{Point: step}
		kind := step.String("stepType")
		if step["disable"] != true {
			var err error
			switch kind {
			case "app":
				childIn := maps.Clone(in)
				if stepVer := strings.TrimSpace(step.String("amVersion")); stepVer != "" {
					childIn["amVersion"] = stepVer
				} else {
					delete(childIn, "amVersion")
				}
				point.Child, err = buildDeploymentJobFrom(ctx, tx, app, actor, childIn, step.String("amId"), id, groupRun, plan.Inputs, path, size, runtimeAllowed, nil, load)
			case "common":
				point.Child, err = planLocalCommon(ctx, tx, app, actor, in, plan, step, path, size, depth, runtimeAllowed, load)
			case "startStep", "sleepStep":
			case "updateConfig":
				if !runtimeAllowed {
					return contract.ModelError("当前入口未绑定模型配置更新")
				}
				if _, err = contract.ReadModelUpdateConfigItems(step); err != nil {
					return err
				}
				plan.UpdatesConfig = true
			case "sendFile":
				if !runtimeAllowed {
					return contract.ModelError("当前入口未绑定模型文件分发")
				}
				_, err = modelfile.ModelFileSpec(step)
				plan.SendsFiles = true
			case "script":
				if !runtimeAllowed {
					return contract.ModelError("当前入口未绑定模型脚本执行")
				}
				_, _, err = steppkg.ModelScriptSpec(step)
				plan.RunsScripts = true
			case "addGroup", "delGroup", "addUser", "delUser", "updateUser",
				"copyFile", "deleteFile", "sedProfile", "uncompress", "updatePermissions":
				if !runtimeAllowed {
					return contract.ModelError("当前入口未绑定内置运维步骤 " + kind)
				}
				_, _, err = steppkg.CompileBuiltinStepToScript(step)
				plan.RunsScripts = true
			case "sendAPI":
				if steppkg.IsRemoteSendAPIStep(step) {
					if !runtimeAllowed {
						return contract.ModelError("当前入口未绑定远程接口脚本执行")
					}
					_, _, err = steppkg.CompileRemoteSendAPIToScript(step)
					plan.RunsScripts = true
				} else {
					if !runtimeAllowed {
						return contract.ModelError("当前入口未绑定模型接口调用")
					}
					_, err = steppkg.ModelSendAPISpec(step)
					plan.SendsAPIs = true
				}
			case contract.SQLToolStepType:
				if !runtimeAllowed {
					return contract.ModelError("当前入口未绑定数据库脚本步骤 " + kind)
				}
				_, err = steppkg.ValidateModelResourceStep(kind, step)
				plan.RunsResources = true
			case "installMinion":
				if !runtimeAllowed {
					return contract.ModelError("当前入口未绑定模型节点安装")
				}
				if _, err = install.DeploymentInstallSpec(step); err == nil {
					plan.InstallsMinion = true
				}
			case contract.CatalogStepType:
				if !runtimeAllowed {
					return contract.ModelError("当前入口未绑定运维堆栈登记")
				}
				err = stack.ValidateCatalogStep(step)
				plan.RecordsStacks = true
			default:
				if !modelpkg.IsActiveStepType(kind) {
					return contract.ModelError(contract.RetiredStepTypeLabel + ": " + kind)
				}
				return contract.ModelError("步骤 " + kind + " 需要已配置且授权的执行器")
			}
			if err != nil {
				return err
			}
		}
		if point.Child != nil {
			plan.UpdatesConfig = plan.UpdatesConfig || point.Child.UpdatesConfig
			plan.SendsFiles = plan.SendsFiles || point.Child.SendsFiles
			plan.RunsScripts = plan.RunsScripts || point.Child.RunsScripts
			plan.SendsAPIs = plan.SendsAPIs || point.Child.SendsAPIs
			plan.RunsResources = plan.RunsResources || point.Child.RunsResources
			plan.InstallsMinion = plan.InstallsMinion || point.Child.InstallsMinion
			plan.RecordsStacks = plan.RecordsStacks || point.Child.RecordsStacks
		}
		plan.Steps = append(plan.Steps, point)
	}
	return nil
}

func planLocalCommon(ctx context.Context, tx *sql.Tx, app, actor string, in contract.Document, parent *contract.DeploymentJob, step contract.Document,
	path map[string]bool, size *int, depth int, runtimeAllowed bool, load planModelLoader) (*contract.DeploymentJob, error) {
	steps, err := contract.ReadCommonSteps(step)
	if err != nil {
		return nil, err
	}
	job := maps.Clone(parent.Job)
	job["jobId"], job["parentId"], job["jobName"], job["amName"], job["amType"] =
		contract.UUID(), parent.Job["jobId"], step["stepName"], step["stepName"], "commonSteps"
	child := &contract.DeploymentJob{Job: job, Model: contract.Document{"amId": parent.Model["amId"], "assAmIds": parent.Model["assAmIds"]}, Inputs: copyDeploymentInputs(parent.Inputs)}
	for _, sub := range steps {
		if sub == nil {
			return nil, contract.ModelError("组合子步骤须为对象")
		}
		if err := modelpkg.ValidateStep(sub); err != nil {
			return nil, err
		}
	}
	if err := planLocalSteps(ctx, tx, app, actor, in, child, steps, path, size, depth+1, runtimeAllowed, load); err != nil {
		return nil, err
	}
	return child, nil
}

func (s Service) saveDeploymentPlan(ctx context.Context, tx *sql.Tx, app string, plan *contract.DeploymentJob, binding, action string) error {
	id, now := plan.Job.String("jobId"), plan.Job.String("createDate")
	status := "success"
	if binding != "" {
		status = "create"
		plan.Job["runtimeGlobalWork"], plan.Job["status"], plan.Job["pluginType"] = true, status, "local-environment"
		// v79 can still run its own admitted tasks. Its reconciler must skip
		// the new private envelope without repeatedly claiming an unreadable job.
		if plan.ProtectedDefaults {
			plan.Job["pluginType"] = "local-work-v2"
		}
		if plan.UpdateConfigBinding != "" {
			plan.Job["pluginType"] = contract.ModelUpdateConfigPlugin
		}
		if plan.FileBinding != "" {
			plan.Job["pluginType"] = contract.ModelFilePlugin
		}
		if plan.ScriptBinding != "" {
			plan.Job["pluginType"] = contract.ModelScriptPlugin
		}
		if plan.APIBinding != "" {
			plan.Job["pluginType"] = contract.ModelSendAPIPlugin
		}
		if plan.ResourceBinding != "" {
			plan.Job["pluginType"] = contract.ModelResourcePlugin
		}
		if plan.CatalogBinding != "" {
			plan.Job["pluginType"] = contract.CatalogPlugin
		}
		if plan.MinionBinding != "" {
			plan.Job["pluginType"] = contract.ModelInstallPlugin
		}
		plan.Job["inputParams"] = runconfig.RuntimeWorkInputMetadata(plan.Inputs, plan.Mapped)
		delete(plan.Job, "startDate")
		delete(plan.Job, "endDate")
	}
	var configSteps map[string]contract.AdmittedModelUpdateConfig
	var fileSteps map[string]contract.ModelFileStep
	var scriptSteps map[string]contract.ModelScriptStep
	var apiSteps map[string]contract.ModelSendAPIStep
	var resourceSteps map[string]contract.ModelResourceStep
	var catalogSteps map[string]contract.CatalogStep
	var minionSteps map[string]contract.AdmittedInstallStep
	tasks := make([]contract.Document, 0, len(plan.Steps))
	for _, st := range plan.Steps {
		point := st.Point
		kind := point.String("stepType")
		if point["disable"] == true && (kind == "app" || kind == "common") {
			continue
		}
		if st.Child != nil {
			st.Child.ProtectedDefaults = plan.ProtectedDefaults
			st.Child.UpdateConfigBinding = plan.UpdateConfigBinding
			st.Child.FileBinding, st.Child.FileRules, st.Child.FileApproval = plan.FileBinding, plan.FileRules, plan.FileApproval
			st.Child.ScriptBinding, st.Child.ScriptApproval = plan.ScriptBinding, plan.ScriptApproval
			st.Child.APIBinding = plan.APIBinding
			st.Child.ResourceBinding = plan.ResourceBinding
			st.Child.MinionBinding = plan.MinionBinding
			st.Child.CatalogBinding = plan.CatalogBinding
			if err := s.saveDeploymentPlan(ctx, tx, app, st.Child, binding, action); err != nil {
				return err
			}
			tasks = append(tasks, contract.Document{"taskId": st.Child.Job["jobId"], "taskType": kind, "taskName": point["stepName"]})
			continue
		}
		taskID := contract.UUID()
		exec := contract.Document{"stepName": point["stepName"], "stepType": kind}
		if binding != "" && point["disable"] == true {
			exec["disable"] = true
		}
		if kind == "updateConfig" && binding != "" {
			cfgStep := contract.AdmittedModelUpdateConfig{ModelID: plan.Job.String("amId"), Disabled: point["disable"] == true}
			if !cfgStep.Disabled {
				var err error
				cfgStep.Items, err = contract.ReadModelUpdateConfigItems(point)
				cfgStep.Timeout = int(install.ModelInstallDuration(contract.ModelInstallSpec{}, plan.Job) / time.Second)
				// The original expands Fn over its full execution body after the
				// normal configs fields. Preserve declared scalar context as well.
				for _, key := range []string{"stepName", "execUser", "appid", "hostInfos"} {
					text := strings.NewReplacer("[userid]", plan.Job.String("createBy"), "[appid]", app).Replace(point.String(key))
					if runconfig.HasDeploymentFunction(text) {
						cfgStep.FunctionFields = append(cfgStep.FunctionFields, text)
					}
				}
				if err != nil {
					return err
				}
			}
			if configSteps == nil {
				configSteps = map[string]contract.AdmittedModelUpdateConfig{}
			}
			configSteps[taskID] = cfgStep
		}
		if kind == "sendFile" && binding != "" {
			admitted := contract.ModelFileStep{ModelID: plan.Job.String("amId"), Disabled: point["disable"] == true}
			if !admitted.Disabled {
				var err error
				admitted.Spec, err = modelfile.ModelFileSpec(point)
				if err != nil {
					return err
				}
				seconds, _ := strconv.Atoi(point.String("timeOut"))
				admitted.Timeout = int(install.ModelInstallDuration(contract.ModelInstallSpec{Timeout: seconds}, plan.Job) / time.Second)
			}
			if fileSteps == nil {
				fileSteps = map[string]contract.ModelFileStep{}
			}
			fileSteps[taskID] = admitted
		}
		if (kind == "script" || contract.IsBuiltinScriptStep(kind) || steppkg.IsRemoteSendAPIStep(point)) && binding != "" {
			admitted := contract.ModelScriptStep{ModelID: plan.Job.String("amId"), Disabled: point["disable"] == true}
			if !admitted.Disabled {
				var err error
				switch {
				case kind == "script":
					admitted.Spec, admitted.Exports, err = steppkg.ModelScriptSpec(point)
				case steppkg.IsRemoteSendAPIStep(point):
					admitted.Spec, admitted.Exports, err = steppkg.CompileRemoteSendAPIToScript(point)
				default:
					admitted.Spec, admitted.Exports, err = steppkg.CompileBuiltinStepToScript(point)
				}
				if err != nil {
					return err
				}
				seconds, _ := strconv.Atoi(point.String("timeOut"))
				admitted.Timeout = int(install.ModelInstallDuration(contract.ModelInstallSpec{Timeout: seconds}, plan.Job) / time.Second)
			}
			if scriptSteps == nil {
				scriptSteps = map[string]contract.ModelScriptStep{}
			}
			scriptSteps[taskID] = admitted
		}
		if kind == "sendAPI" && !steppkg.IsRemoteSendAPIStep(point) && binding != "" {
			admitted := contract.ModelSendAPIStep{ModelID: plan.Job.String("amId"), Disabled: point["disable"] == true}
			if !admitted.Disabled {
				spec, err := steppkg.ModelSendAPISpec(point)
				if err != nil {
					return err
				}
				spec.ModelID = plan.Job.String("amId")
				admitted = spec
			}
			if apiSteps == nil {
				apiSteps = map[string]contract.ModelSendAPIStep{}
			}
			apiSteps[taskID] = admitted
		}
		if contract.IsModelResourceStep(kind) && binding != "" {
			admitted, err := steppkg.ValidateModelResourceStep(kind, point)
			if err != nil {
				return err
			}
			admitted.ModelID = plan.Job.String("amId")
			if resourceSteps == nil {
				resourceSteps = map[string]contract.ModelResourceStep{}
			}
			resourceSteps[taskID] = admitted
		}
		if kind == contract.CatalogStepType && binding != "" {
			if catalogSteps == nil {
				catalogSteps = make(map[string]contract.CatalogStep)
			}
			admitted := contract.CatalogStep{Disabled: point["disable"] == true, ModelID: plan.Job.String("amId")}
			if !admitted.Disabled {
				admitted.Spec = stack.CatalogStepBody(point, plan.Job)
			}
			catalogSteps[taskID] = admitted
		}
		if kind == "installMinion" && plan.MinionBinding != "" {
			admitted := contract.AdmittedInstallStep{Disabled: point["disable"] == true}
			if !admitted.Disabled {
				spec, err := install.DeploymentInstallSpec(point)
				if err != nil {
					return err
				}
				admitted.Spec = spec
			}
			if minionSteps == nil {
				minionSteps = make(map[string]contract.AdmittedInstallStep)
			}
			minionSteps[taskID] = admitted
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
		task := contract.Document{"taskId": taskID, "taskType": kind, "taskName": point["stepName"], "jobId": id, "appId": app, "status": status,
			"createDate": now, "execBody": string(body)}
		if binding == "" {
			task["startDate"], task["endDate"] = now, now
		} else {
			task["timeOut"] = plan.Job["timeOut"]
			if (kind == "sleepStep" || kind == "installMinion") && point["timeOut"] != nil {
				task["timeOut"] = point["timeOut"]
			}
		}
		if err := contract.SaveDocument(ctx, tx, contract.TaskFamily, taskID, task); err != nil {
			return err
		}
		if binding == "" {
			if err := saveSynchronousDeploymentLog(ctx, tx, app, taskID, now, plan, st); err != nil {
				return err
			}
		}
		tasks = append(tasks, contract.Document{"taskId": taskID, "taskType": kind, "taskName": point["stepName"]})
	}
	plan.Job["taskList"] = tasks
	if err := contract.SaveDocument(ctx, tx, contract.ModelJobFamily, id, plan.Job); err != nil {
		return err
	}
	if binding != "" {
		graph := ""
		if plan.FileBinding != "" {
			graph = modelfile.ModelFileGraphBinding(plan.Job, tasks)
		}
		scriptGraph := ""
		if plan.ScriptBinding != "" {
			scriptGraph = steppkg.ModelScriptGraphBinding(plan.Job, tasks)
		}
		apiGraph := ""
		if plan.APIBinding != "" {
			apiGraph = steppkg.ModelSendAPIGraphBinding(plan.Job, tasks)
		}
		resourceGraph := ""
		if plan.ResourceBinding != "" {
			resourceGraph = steppkg.ModelResourceGraphBinding(plan.Job, tasks)
		}
		configGraph := ""
		if plan.UpdateConfigBinding != "" {
			configGraph = steppkg.ModelUpdateConfigGraph(plan.Job, tasks)
		}
		if err := runconfig.New(s.Service).CreateRuntimeWork(ctx, tx, runconfig.RuntimeWork{
			UpdateConfigBinding: plan.UpdateConfigBinding, UpdateConfigGraph: configGraph, UpdateConfigSteps: configSteps,
			JobID: id, AppID: app, Actor: plan.Job.String("createBy"), Binding: binding, Action: action, Inputs: plan.Inputs,
			FileGraph: graph, FileBinding: plan.FileBinding, FileRules: plan.FileRules, FileApproval: plan.FileApproval, FileSteps: fileSteps,
			ScriptGraph: scriptGraph, ScriptBinding: plan.ScriptBinding, ScriptApproval: plan.ScriptApproval, ScriptSteps: scriptSteps,
			APIGraph: apiGraph, APIBinding: plan.APIBinding, APISteps: apiSteps,
			ResourceGraph: resourceGraph, ResourceBinding: plan.ResourceBinding, ResourceSteps: resourceSteps,
			CatalogBinding: plan.CatalogBinding, CatalogSteps: catalogSteps,
			ProtectedDefaults: plan.ProtectedDefaults,
			MinionBinding:     plan.MinionBinding, MinionSteps: minionSteps,
		}); err != nil {
			return err
		}
	}
	if plan.Job.String("amType") == "commonSteps" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE deploy_templates SET payload=jsonb_set(payload,'{deployNum}',
 to_jsonb((CASE WHEN (payload->>'deployNum') ~ '^[0-9]{1,18}$' THEN (payload->>'deployNum')::bigint ELSE 0 END + 1)::text))
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, contract.ModelFamily, plan.Model.String("amId"), app)
	if err != nil {
		return err
	}
	return modelpkg.IncrementVersionedModelDeployNum(ctx, tx, app, plan.Model.String("amId"), plan.Model.String("amVersion"))
}

// collectPlanDeploymentHosts walks every active step in plans (recursing into
// nested app and commonSteps children) and resolves the concrete host names/IPs
// using the same parameter resolution logic as step execution. hasHostSteps is
// true whenever at least one active step targets hosts; hasDynamicHosts is true
// whenever a host-targeting step resolves its hosts dynamically from a prior
// step's runtime outParam (方案 6.7 / 问题 10a).
func CollectPlanDeploymentHosts(plans []*contract.DeploymentJob) ([]string, bool, bool) {
	peers := make(map[string][]*contract.DeploymentJob, len(plans))
	for _, p := range plans {
		if p == nil {
			continue
		}
		if amID := p.Model.String("amId"); amID != "" {
			peers[amID] = append(peers[amID], p)
		}
	}
	seen := make(map[string]bool)
	var hosts []string
	var hasHostSteps bool
	var hasDynamicHosts bool
	addHost := func(ref string) {
		ref = strings.TrimSpace(ref)
		if ref == "" || ref == "default" || seen[ref] {
			return
		}
		seen[ref] = true
		hosts = append(hosts, ref)
	}
	var visit func(p *contract.DeploymentJob, outParams map[string]bool)
	visit = func(p *contract.DeploymentJob, outParams map[string]bool) {
		if p == nil {
			return
		}
		var related []string
		if raw, ok := p.Model["assAmIds"].([]any); ok {
			for _, item := range raw {
				if id, ok := item.(string); ok && id != "" {
					related = append(related, id)
				}
			}
		}
		v := runconfig.DeploymentFieldValues{Own: p.Inputs, Related: related, Peers: peers}
		for _, st := range p.Steps {
			step := st.Point
			if step == nil || step["disable"] == true {
				continue
			}
			if st.Child != nil {
				visit(st.Child, outParams)
				continue
			}
			kind := step.String("stepType")
			stepTargetsHost := isHostTargetingStep(kind, step)
			before := len(hosts)
			refersDynamicOut := extractHostsFromStep(step, v, outParams, addHost)
			if out := strings.TrimSpace(step.String("outParam")); out != "" {
				outParams[out] = true
			}
			if stepTargetsHost && refersDynamicOut {
				hasDynamicHosts = true
				hasHostSteps = true
			} else if len(hosts) > before || stepTargetsHost {
				hasHostSteps = true
			}
		}
	}
	for _, p := range plans {
		visit(p, map[string]bool{})
	}
	return hosts, hasHostSteps, hasDynamicHosts
}

func isHostTargetingStep(kind string, step contract.Document) bool {
	switch kind {
	case "script", "sendFile", "addGroup", "delGroup", "addUser", "delUser", "updateUser",
		"copyFile", "deleteFile", "sedProfile", "uncompress", "updatePermissions",
		contract.CatalogStepType, "installMinion":
		return true
	case "sendAPI":
		return steppkg.IsRemoteSendAPIStep(step)
	default:
		return false
	}
}

func extractHostsFromStep(step contract.Document, v runconfig.DeploymentFieldValues, outParams map[string]bool, addHost func(string)) bool {
	refersOutParam := false
	if rawHosts := step["hosts"]; rawHosts != nil {
		switch typed := rawHosts.(type) {
		case string:
			for _, tok := range runconfig.ELBHostToken.FindAllStringSubmatch(typed, -1) {
				if outParams[tok[1]] {
					refersOutParam = true
				}
			}
		case []any:
			for _, item := range typed {
				if s, ok := item.(string); ok {
					for _, tok := range runconfig.ELBHostToken.FindAllStringSubmatch(s, -1) {
						if outParams[tok[1]] {
							refersOutParam = true
						}
					}
				}
			}
		}
		if list, err := contract.ReadIACHosts(rawHosts); err == nil {
			for _, h := range list {
				if !strings.Contains(h, "${") {
					addHost(h)
				}
			}
		}
	}
	if raw := step["hostInfos"]; raw != nil {
		switch typed := raw.(type) {
		case []any:
			for _, item := range typed {
				if row, ok := runconfig.CloudELBObject(item); ok {
					addHostObject(row, addHost)
				} else if s, ok := item.(string); ok {
					addHost(s)
				}
			}
		case []contract.Document:
			for _, row := range typed {
				addHostObject(row, addHost)
			}
		case string:
			trimmed := strings.TrimSpace(typed)
			if trimmed != "" {
				if tokens := runconfig.ELBHostToken.FindAllStringSubmatch(trimmed, -1); len(tokens) > 0 {
					for _, tok := range tokens {
						if outParams[tok[1]] {
							refersOutParam = true
						}
					}
					if rows, err := v.ResourceHosts(tokens); err == nil && len(rows) > 0 {
						for _, row := range rows {
							addHostObject(row, addHost)
						}
					} else if resolved, err := v.Text(trimmed, 16384); err == nil && strings.TrimSpace(resolved) != "" {
						parseRawHostString(resolved, addHost)
					}
				} else {
					parseRawHostString(trimmed, addHost)
				}
			}
		}
	}
	if step.String("stepType") == "installMinion" {
		if name, err := v.Text(step.String("minionHostName"), 512); err == nil && strings.TrimSpace(name) != "" {
			addHost(name)
		} else if ip, err := v.Text(step.String("minionIp"), 512); err == nil && strings.TrimSpace(ip) != "" {
			addHost(ip)
		} else {
			refersOutParam = true
		}
	}
	return refersOutParam
}

func addHostObject(row contract.Document, addHost func(string)) {
	hn := strings.TrimSpace(row.String("hostName"))
	ip := strings.TrimSpace(row.String("ip"))
	if hn == "default" && (ip == "" || ip == "default") {
		return
	}
	if hn != "" {
		addHost(hn)
	} else if ip != "" {
		addHost(ip)
	}
}

func parseRawHostString(raw string, addHost func(string)) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	if strings.HasPrefix(raw, "[") {
		var rows []contract.Document
		if json.Unmarshal([]byte(raw), &rows) == nil {
			for _, row := range rows {
				addHostObject(row, addHost)
			}
			return
		}
		var names []string
		if json.Unmarshal([]byte(raw), &names) == nil {
			for _, n := range names {
				addHost(n)
			}
			return
		}
	}
	for _, part := range strings.Split(raw, ",") {
		addHost(part)
	}
}

// CheckSameTargetActiveDeploymentTx enforces 方案 6.7 / 问题 26 ("同目标互斥与重试"):
// within the same environment/application, rejects submitting a template when an
// unfinished job for the same template already targets any overlapping host.
// Uses CollectPlanDeploymentHosts so mutual exclusion and protected-target checks
// rely on the exact same resolved host set, and records targetHosts on each plan.
func CheckSameTargetActiveDeploymentTx(ctx context.Context, tx *sql.Tx, app string, plans []*contract.DeploymentJob) error {
	if len(plans) == 0 {
		return nil
	}
	// Flatten top-level plans and any nested child app plans (skipping commonSteps wrappers).
	var checkList []*contract.DeploymentJob
	var collect func(p *contract.DeploymentJob)
	collect = func(p *contract.DeploymentJob) {
		if p == nil || p.Job == nil {
			return
		}
		if p.Job.String("amType") != "commonSteps" {
			checkList = append(checkList, p)
		}
		for _, st := range p.Steps {
			if st.Child != nil {
				collect(st.Child)
			}
		}
	}
	for _, p := range plans {
		collect(p)
	}

	batchSeen := make(map[string]map[string]string) // amId -> lowerHost -> jobName
	for _, p := range checkList {
		hosts, _, _ := CollectPlanDeploymentHosts([]*contract.DeploymentJob{p})
		if len(hosts) == 0 {
			continue
		}
		p.Job["targetHosts"] = hosts
		amID := strings.TrimSpace(p.Job.String("amId"))
		if amID == "" {
			continue
		}
		want := make(map[string]string, len(hosts))
		for _, h := range hosts {
			key := strings.ToLower(strings.TrimSpace(h))
			if key != "" {
				want[key] = h
			}
		}
		if len(want) == 0 {
			continue
		}
		svcKey := strings.TrimSpace(p.Job.String("serviceName"))
		lockGroup := amID
		if svcKey != "" {
			lockGroup = "svc:" + svcKey
		}
		if existingBatch := batchSeen[lockGroup]; len(existingBatch) > 0 {
			var overlap []string
			for key, orig := range want {
				if _, dup := existingBatch[key]; dup {
					overlap = append(overlap, orig)
				}
			}
			if len(overlap) > 0 {
				sort.Strings(overlap)
				return contract.ModelError(fmt.Sprintf("模板 %s 在同一次提交中对主机 %s 存在重复部署冲突", amID, strings.Join(overlap, ",")))
			}
		}
		if batchSeen[lockGroup] == nil {
			batchSeen[lockGroup] = make(map[string]string, len(want))
		}
		for key := range want {
			batchSeen[lockGroup][key] = p.Job.String("jobName")
		}

		// Legacy per-template host check applies when no explicit serviceName is specified;
		// when serviceName is specified, exec_target_locks enforces strict service-instance mutex
		// across BOTH identical and different templates (方案 6.7 / P5-15).
		if svcKey == "" {
			rows, err := tx.QueryContext(ctx, `SELECT id, coalesce(payload->'targetHosts', '[]'::jsonb)
 FROM deploy_stacks
 WHERE family = $1
   AND payload->>'appId' = $2
   AND payload->>'amId' = $3
   AND coalesce(payload->>'amType', '') <> 'commonSteps'
   AND lower(coalesce(payload->>'status', '')) IN ('create', 'running', 'dispatching', 'unconfirmed')
 ORDER BY seq ASC`, contract.ModelJobFamily, app, amID)
			if err != nil {
				return err
			}
			type activeJob struct {
				id    string
				hosts []string
			}
			var active []activeJob
			for rows.Next() {
				var existingID string
				var rawHosts []byte
				if err := rows.Scan(&existingID, &rawHosts); err != nil {
					rows.Close()
					return err
				}
				var parsed []string
				_ = json.Unmarshal(rawHosts, &parsed)
				active = append(active, activeJob{id: existingID, hosts: parsed})
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()

			for _, aj := range active {
				existingHosts := aj.hosts
				if len(existingHosts) == 0 {
					existingHosts = loadUnfinishedJobTaskHostsTx(ctx, tx, app, aj.id)
				}
				var overlap []string
				seenOverlap := map[string]bool{}
				for _, eh := range existingHosts {
					key := strings.ToLower(strings.TrimSpace(eh))
					if orig, hit := want[key]; hit && !seenOverlap[key] {
						seenOverlap[key] = true
						overlap = append(overlap, orig)
					}
				}
				if len(overlap) > 0 {
					sort.Strings(overlap)
					return contract.ModelError(fmt.Sprintf("模板 %s 在主机 %s 上已有未结束的部署作业（%s），请等待完成或先终止后再提交", amID, strings.Join(overlap, ","), aj.id))
				}
			}
		}

		// Service-instance target lock via execution kernel table exec_target_locks (方案 6.7 / P5-15):
		// Rejects concurrent deployments targeting the SAME (env, service_name, host) even across
		// two DIFFERENT templates or between a template and a kernel execution/release.
		if err := acquireTemplateTargetLocksTx(ctx, tx, app, p, want); err != nil {
			return err
		}
	}
	return nil
}

func acquireTemplateTargetLocksTx(ctx context.Context, tx *sql.Tx, app string, p *contract.DeploymentJob, want map[string]string) error {
	var hasLocksTable bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('exec_target_locks') IS NOT NULL`).Scan(&hasLocksTable); err != nil || !hasLocksTable {
		return nil
	}
	svcName := strings.TrimSpace(p.Job.String("serviceName"))
	if svcName == "" {
		svcName = strings.TrimSpace(p.Job.String("amId"))
	}
	jobID := strings.TrimSpace(p.Job.String("jobId"))
	if svcName == "" || jobID == "" {
		return nil
	}
	keys := make([]execution.TargetLockKey, 0, len(want))
	for lowerHost := range want {
		keys = append(keys, execution.TargetLockKey{
			EnvID:       app,
			ServiceName: svcName,
			TargetKey:   lowerHost,
		})
	}
	// Auto-reap any stale template locks whose deploy_stacks job has already reached terminal state
	// (e.g. completed asynchronously or updated directly in legacy paths). Kernel template runs
	// also hold locks with owner_kind "template"; their run_id is an exec_runs row and the kernel
	// releases them itself, so they are never reaped here (P-03).
	if _, err := tx.ExecContext(ctx, `DELETE FROM exec_target_locks l
 WHERE l.env_id=$1 AND l.service_name=$2 AND l.owner_kind=$3
   AND NOT EXISTS (SELECT 1 FROM exec_runs er WHERE er.id=l.run_id)
   AND NOT EXISTS (
     SELECT 1 FROM deploy_stacks d
     WHERE d.family=$4 AND d.id=l.run_id
       AND lower(coalesce(d.payload->>'status','')) IN ('create','running','dispatching','unconfirmed')
   )`, app, svcName, execution.KindTemplate, contract.ModelJobFamily); err != nil {
		return err
	}

	if err := execution.AcquireTargetLocksTx(ctx, tx, jobID, execution.KindTemplate, keys); err != nil {
		if errors.Is(err, execution.ErrTargetLocked) {
			return contract.ModelError(execution.AdmissionMessage(err))
		}
		return err
	}
	return nil
}

func loadUnfinishedJobTaskHostsTx(ctx context.Context, tx *sql.Tx, app, jobID string) []string {
	rows, err := tx.QueryContext(ctx, `SELECT payload->>'execBody'
 FROM deploy_stack_tasks
 WHERE family = $1 AND payload->>'appId' = $2 AND payload->>'jobId' = $3`, contract.TaskFamily, app, jobID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	seen := map[string]bool{}
	var out []string
	add := func(ref string) {
		ref = strings.TrimSpace(ref)
		if ref == "" || ref == "default" || seen[ref] {
			return
		}
		seen[ref] = true
		out = append(out, ref)
	}
	for rows.Next() {
		var raw sql.NullString
		if err := rows.Scan(&raw); err != nil || !raw.Valid || strings.TrimSpace(raw.String) == "" {
			continue
		}
		var body contract.Document
		if json.Unmarshal([]byte(raw.String), &body) != nil {
			continue
		}
		extractHostsFromStep(body, runconfig.DeploymentFieldValues{}, map[string]bool{}, add)
	}
	_ = rows.Err()
	return out
}
