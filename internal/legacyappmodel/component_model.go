package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

const componentStepType = "createComponent"
const componentPlugin = "local-model-component"
const componentOnlyPrefix = "component-deployment:"

var componentName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,44}[a-z0-9]$`)
var componentVariable = regexp.MustCompile(`^\$\{[\w.-]+(?:\[(?:\d[\s,;])*\d?\](?:\[\w+\])?|\[[\s,;]?\]\[\w+\])?\}$`)

// The original constructor supplies optional numeric defaults. An empty
// numeric form field and an omitted optional text field stay absent on the wire.
type ComponentSpec struct {
	ClusterID       string   `json:"clusterId"`
	Name            string   `json:"name"`
	Type            string   `json:"type"`
	ImageName       string   `json:"imageName"`
	ServiceStatus   string   `json:"serviceStatus"`
	Description     *string  `json:"description,omitempty"`
	ServiceType     *string  `json:"serviceType,omitempty"`
	Instances       int      `json:"instances"`
	MaxSurge        *int     `json:"maxSurge,omitempty"`
	MaxUnavailable  *int     `json:"maxUnavailable,omitempty"`
	Memory          *int     `json:"memory,omitempty"`
	MinReadySeconds *int     `json:"minReadySeconds,omitempty"`
	CPU             *float64 `json:"cpu,omitempty"`
}

type modelComponentStep struct {
	Origin  *eksComponentOrigin     `json:"eksOrigin,omitempty"`
	Spec    ComponentSpec           `json:"spec"`
	Timeout int                     `json:"timeout,omitempty"`
	Target  string                  `json:"target,omitempty"`
	Context ComponentRuntimeContext `json:"context,omitempty"`
}

func componentInt(point document, key string, fallback *int) (*int, error) {
	value := point[key]
	if value == nil {
		return fallback, nil
	}
	var n int64
	var err error
	switch v := value.(type) {
	case string:
		if v == "" || v == "null" || v == "NULL" {
			return nil, nil
		}
		n, err = strconv.ParseInt(v, 10, 32)
	case json.Number, float64:
		// The DTO truncates a native JSON decimal toward zero. A textual
		// decimal takes the integer parser and must be rejected.
		var d float64
		d, err = strconv.ParseFloat(point.string(key), 64)
		d = math.Trunc(d)
		if math.IsNaN(d) || d < math.MinInt32 || d > math.MaxInt32 {
			return nil, modelError("容器组件参数 " + key + " 超出整数范围")
		}
		n = int64(d)
	case int:
		n = int64(v)
	default:
		return nil, modelError("容器组件参数 " + key + " 须为整数")
	}
	if err != nil || n < math.MinInt32 || n > math.MaxInt32 {
		return nil, modelError("容器组件参数 " + key + " 须为整数")
	}
	result := int(n)
	return &result, nil
}

func readComponentStep(point document) (*modelComponentStep, error) {
	spec := ComponentSpec{ClusterID: point.string("clusterId"), Name: point.string("name"), Type: point.string("type"), ImageName: point.string("imageName"), ServiceStatus: point.string("serviceStatus")}
	if !componentVariable.MatchString(spec.ClusterID) || len(spec.ClusterID) > 64 || !componentVariable.MatchString(spec.ImageName) {
		return nil, modelError("容器组件的集群和镜像须分别引用完整的部署变量，集群变量最长 64 个字符")
	}
	if !componentName.MatchString(spec.Name) || spec.Type != "deployment" && spec.Type != "statefulSet" || spec.ServiceStatus != "enable" && spec.ServiceStatus != "disable" {
		return nil, modelError("容器组件名称、类型或服务发布状态无效")
	}
	for _, field := range []struct {
		key  string
		dest **string
	}{{"description", &spec.Description}, {"serviceType", &spec.ServiceType}} {
		if point[field.key] != nil {
			value, ok := point[field.key].(string)
			if !ok || field.key == "description" && len(utf16.Encode([]rune(value))) > 64 {
				return nil, modelError("容器组件参数 " + field.key + " 无效")
			}
			*field.dest = &value
		}
	}
	instances, err := componentInt(point, "instances", nil)
	if err != nil || instances == nil || *instances < 1 || *instances > 10 {
		return nil, modelError("容器组件实例数须为 1 至 10")
	}
	spec.Instances = *instances
	zero, one, hundred := 0, 1, 100
	for _, field := range []struct {
		key      string
		dest     **int
		fallback *int
		positive bool
	}{
		{"maxSurge", &spec.MaxSurge, &one, true}, {"maxUnavailable", &spec.MaxUnavailable, &one, true}, {"memory", &spec.Memory, &hundred, false}, {"minReadySeconds", &spec.MinReadySeconds, &zero, false},
	} {
		number, err := componentInt(point, field.key, field.fallback)
		if err != nil || number != nil && field.positive && *number < 1 {
			return nil, modelError("容器组件参数 " + field.key + " 无效")
		}
		*field.dest = number
	}
	cpu := 0.1
	if raw := point["cpu"]; raw == nil {
		spec.CPU = &cpu
	} else if raw != "" && raw != "null" && raw != "NULL" {
		cpu, err = strconv.ParseFloat(point.string("cpu"), 64)
		if err != nil || math.IsNaN(cpu) || math.IsInf(cpu, 0) {
			return nil, modelError("容器组件 CPU 值无效")
		}
		spec.CPU = &cpu
	}
	timeout, err := componentInt(point, "timeOut", &zero)
	if err != nil || timeout != nil && (*timeout < 0 || *timeout > 604800) {
		return nil, modelError("容器组件步骤超时秒数无效")
	}
	result := &modelComponentStep{Spec: spec}
	if timeout != nil {
		result.Timeout = *timeout
	}
	return result, nil
}

func componentGraphBinding(job document, refs []document) string {
	return deploymentGraphBinding("component-deployment-graph-v1", job, refs)
}
func validComponentGraph(w runtimeWork, job document) bool {
	return w.componentBinding != "" && w.componentGraph == componentGraphBinding(job, job.objects("taskList")) && (deploymentDriver(job) == componentPlugin || deploymentDriver(job) == eksPlugin || deploymentDriver(job) == ecsPlugin)
}

func (s service) resolveComponent(ctx context.Context, tx *sql.Tx, id string, job, run document, w runtimeWork, step admittedStackStep) (CSBStackInput, string, error) {
	in := step.Input
	model := *in.Component
	if model.Target != "" {
		return in, model.Spec.Name, nil
	}
	spec := &model.Spec
	if err := s.resolveDeploymentFields(ctx, tx, w.appID, job, run, w.inputs, []*string{&spec.ClusterID, &spec.ImageName}, maxCSBStackBody); err != nil {
		return in, "", err
	}
	scope := DeploymentFunctionScope{Environment: s.parameterEnvironment, App: w.appID, Actor: w.actor, StepType: componentStepType}
	resolver := s.resourceFunctionResolver(tx, &in.FunctionReads)
	for _, field := range []*string{&spec.ClusterID, &spec.ImageName, spec.Description, spec.ServiceType} {
		if field == nil || !hasDeploymentFunction(*field) {
			continue
		}
		value, err := resolveBoundedDeploymentFunctionText(ctx, *field, scope, resolver, maxCSBStackBody)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return in, "", err
			}
			return in, "", modelError("容器组件步骤的部署函数无法取值")
		}
		*field = value
		in.FunctionReads.Expanded = true
	}
	target, err := s.resolveComponentRoute(ctx, tx, w.appID, w.componentTargets, &model, w.inputs[eksHeaderOutput])
	if err != nil {
		return in, "", err
	}
	if target.runtime != nil && w.componentTargets[componentContextKey(model.registrationID(), model.Context)] != target.binding {
		return in, "", errComponentTarget
	}
	in.Component = &model
	step.Input = in
	if err := s.saveStackStep(ctx, tx, w, id, step); err != nil {
		return in, "", err
	}
	return in, spec.Name, nil
}

// A parameter from an earlier step or another member is checked after
// resolution. Reject an already supplied cluster outside the admitted site.
func (s service) validateComponentPlan(ctx context.Context, tx *sql.Tx, app string, plan *deploymentJob, point document) error {
	m := controlVariable.FindStringSubmatch(point.string("clusterId"))
	if len(m) == 0 || m[1] == "" || strings.Contains(m[1], ".") {
		return nil
	}
	if value, known := knownClusterInput(plan, m[1]); known && s.provider.componentSite(app, value) == nil {
		_, err := s.findProvisionedComponent(ctx, tx, app, value, s.provider.componentTargets(app), plan.inputs[eksHeaderOutput])
		return err
	}
	return nil
}
