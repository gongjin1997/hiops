package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

const ecrStepType = "createECR"
const ecrPlugin = "local-model-ecr"
const ecrOnlyBindingPrefix = "ecr-repository:"
const ecrReadRefusedPhase = "ecrReadRejected"

var ecrParameterFields = [...]string{"projectId", "accountId", "repoName", "readonly", "hedsRegionCode", "hedsPartitionCode", "repoType", "repoDesc"}

type ecrModelStep struct {
	Parameters document       `json:"parameters,omitempty"`
	Output     string         `json:"outParam"`
	Timeout    int            `json:"timeout,omitempty"`
	Repository *ECRRepository `json:"repository,omitempty"`
}

type ecrOutput struct {
	RepoID   string `json:"repoId"`
	RepoName string `json:"repoName"`
}

func readECRStep(point document) (*ecrModelStep, error) {
	spec := &ecrModelStep{Parameters: document{}, Output: point.string("outParam")}
	if strings.TrimSpace(spec.Output) == "" || len(spec.Output) > 256 || strings.ContainsAny(spec.Output, "\r\n\x00") {
		return nil, modelError("镜像仓库步骤须指定有效的输出参数名")
	}
	for _, key := range ecrParameterFields {
		if value := point[key]; value != nil {
			switch value.(type) {
			case string:
			case bool, json.Number, float64:
				if key != "readonly" {
					return nil, modelError("镜像仓库参数须为文本")
				}
			default:
				return nil, modelError("镜像仓库参数格式无效")
			}
			spec.Parameters[key] = point.string(key)
		}
	}
	for _, key := range []string{"projectId", "accountId", "repoName", "hedsRegionCode", "hedsPartitionCode"} {
		if strings.TrimSpace(spec.Parameters.string(key)) == "" {
			return nil, modelError("镜像仓库参数 " + key + " 不能为空")
		}
	}
	if raw := point["timeOut"]; raw != nil {
		n, err := strconv.Atoi(point.string("timeOut"))
		if err != nil || n < 0 || n > 604800 {
			return nil, modelError("镜像仓库步骤的超时秒数无效")
		}
		spec.Timeout = n
	}
	return spec, nil
}

func ecrGraphBinding(job document, refs []document) string {
	return deploymentGraphBinding("ecr-deployment-graph-v1", job, refs)
}

func validECRGraph(w runtimeWork, job document) bool {
	return w.ecrBinding != "" && supportsECR(deploymentDriver(job)) && w.ecrGraph == ecrGraphBinding(job, job.objects("taskList"))
}

func ecrReadOnly(text string) (bool, error) {
	switch text {
	case "", "0", "N", "F", "f", "null", "NULL":
		return false, nil
	case "1", "Y", "y", "T":
		return true, nil
	}
	if strings.EqualFold(text, "true") {
		return true, nil
	}
	if strings.EqualFold(text, "false") {
		return false, nil
	}
	return false, modelError("镜像仓库 readonly 参数无效")
}

// Resolve the released normal fields in the accepted account's context. Keep
// the resolved repository with the sealed step across waits and restarts.
func (s service) resolveECR(ctx context.Context, tx *sql.Tx, id string, job, run document, w runtimeWork, step admittedStackStep) (CSBStackInput, string, error) {
	in := step.Input
	spec := *in.ECR
	if spec.Repository == nil {
		var values [len(ecrParameterFields)]string
		fields := make([]*string, len(values))
		replacements := []string{"[appid]", w.appID, "[userid]", w.actor}
		if enterprise := job.string("enterpriseId"); enterprise != "" {
			replacements = append(replacements, "[enterpriseId]", enterprise)
		}
		fixed := strings.NewReplacer(replacements...)
		for i, key := range ecrParameterFields {
			values[i] = fixed.Replace(spec.Parameters.string(key))
			fields[i] = &values[i]
		}
		if err := s.resolveDeploymentFields(ctx, tx, w.appID, job, run, w.inputs, fields, maxCSBStackBody); err != nil {
			return in, "", err
		}
		scope := DeploymentFunctionScope{Environment: s.parameterEnvironment, App: w.appID, Actor: w.actor, StepType: ecrStepType}
		resolver := s.resourceFunctionResolver(tx, &in.FunctionReads)
		for _, field := range fields {
			if hasDeploymentFunction(*field) {
				value, err := resolveBoundedDeploymentFunctionText(ctx, *field, scope, resolver, maxCSBStackBody)
				if err != nil {
					if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
						return in, "", err
					}
					return in, "", modelError("镜像仓库步骤的部署函数无法取值")
				}
				*field = value
				in.FunctionReads.Expanded = true
			}
		}
		readonly, err := ecrReadOnly(values[3])
		if err != nil {
			return in, "", err
		}
		spec.Repository = &ECRRepository{ProjectID: values[0], AccountID: values[1], RepoName: values[2], Readonly: readonly, Region: values[4], Partition: values[5], RepoType: values[6], RepoDesc: values[7], OmitRepoType: spec.Parameters["repoType"] == nil, OmitRepoDesc: spec.Parameters["repoDesc"] == nil}
		in.ECR = &spec
		if err := s.provider.prepareECR(w.appID, w.ecrBinding, *spec.Repository); err != nil {
			return in, "", modelError("镜像仓库或云资源范围与本环境登记不符")
		}
		step.Input = in
		if err := s.saveStackStep(ctx, tx, w, id, step); err != nil {
			return in, "", err
		}
	}
	return in, spec.Repository.RepoName, nil
}

// The original output is typed as string, but its actual value is the object
// {repoId,repoName}. Only the pair from a recorded submission may be exposed.
func (w *runtimeWork) publishECROutput(key string, value ecrOutput) {
	w.removeHostOutputAliases(w.inputs, key)
	if w.ecrOutputs == nil {
		w.ecrOutputs = map[string]ecrOutput{}
	}
	w.ecrOutputs[key] = value
	w.inputs[key] = document{"key": key, "name": key, "type": "string", "value": document{"repoId": value.RepoID, "repoName": value.RepoName}, "mapped": true}
}

func (v ecrOutput) matches(param document) bool {
	value, _ := cloudELBObject(param["value"])
	return v.RepoID != "" && v.RepoName != "" && len(value) == 2 && param.string("type") == "string" &&
		value.string("repoId") == v.RepoID && value.string("repoName") == v.RepoName
}

func scopedStackKind(kind string) bool {
	return kind == xacStepType || kind == ecrStepType || kind == componentStepType || kind == eksStepType || kind == ecsStepType
}

func supportsECR(plugin string) bool {
	return plugin == ecrPlugin || plugin == componentPlugin || plugin == eksPlugin || plugin == ecsPlugin
}
func supportsXAC(plugin string) bool { return plugin == xacPlugin || supportsECR(plugin) }

func scopedStackMember(work runtimeWork, job document, id, kind string) bool {
	if kind == ecsStepType {
		return validECSGraph(work, job) && modelTaskMember(job, id, kind)
	}
	if kind == eksStepType {
		return (validEKSGraph(work, job) || work.stackSteps[id].Disabled && validECSGraph(work, job)) && modelTaskMember(job, id, kind)
	}
	if kind == componentStepType {
		return (validComponentGraph(work, job) || work.stackSteps[id].Disabled && (validEKSGraph(work, job) || validECSGraph(work, job))) && modelTaskMember(job, id, kind)
	}
	if kind == ecrStepType {
		return (validECRGraph(work, job) || work.stackSteps[id].Disabled && (validComponentGraph(work, job) || validEKSGraph(work, job) || validECSGraph(work, job))) && modelTaskMember(job, id, kind)
	}
	return kind == xacStepType && supportsXAC(deploymentDriver(job)) && modelTaskMember(job, id, kind)
}

func stackStepLabel(kind string) string {
	switch kind {
	case ecsStepType:
		return "云主机"
	case eksStepType:
		return "Kubernetes 集群"
	case componentStepType:
		return "容器组件"
	case ecrStepType:
		return "镜像仓库"
	case xacStepType:
		return "XAC"
	default:
		return "资源栈"
	}
}

func (w *runtimeWork) publishAcceptedECR(step admittedStackStep) error {
	spec := step.Input.ECR
	if spec == nil || spec.Repository == nil || spec.Output == "" || !validECRID(step.RepoID) {
		return modelError("镜像仓库输出缺少已核实的编号、名称或输出参数")
	}
	w.publishECROutput(spec.Output, ecrOutput{RepoID: step.RepoID, RepoName: spec.Repository.RepoName})
	return nil
}

func (s service) validateECRScopeDefinition(app string, step document) error {
	fields := []string{step.string("projectId"), step.string("accountId"), step.string("hedsRegionCode"), step.string("hedsPartitionCode")}
	for _, value := range fields {
		if controlVariable.MatchString(value) || hasDeploymentFunction(value) || strings.Contains(value, "[") {
			return nil
		}
	}
	repo := ECRRepository{ProjectID: fields[0], AccountID: fields[1], Region: fields[2], Partition: fields[3]}
	if s.provider.ECRReceiptScope(app, repo) == "" {
		return modelError("镜像仓库指定的云账号、地域或分区不属于本环境登记")
	}
	return nil
}

func (s service) currentECRCall(call deploymentStepCall) bool {
	spec := call.stack.Input.ECR
	return spec != nil && spec.Repository != nil && call.stack.ReceiptScope != "" &&
		s.provider.ECRBinding(call.app) == call.stackBinding && s.provider.ECRReceiptScope(call.app, *spec.Repository) == call.stack.ReceiptScope
}
