package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

const ecsPlugin = "local-model-ecs"
const ecsOnlyPrefix = "ecs-deployment:"
const ecsHostWaiting = "waiting-nodes"

type ecsModelStep struct {
	Plan     ECSPlan `json:"plan"`
	Output   string  `json:"outParam,omitempty"`
	UserData string  `json:"user_data,omitempty"`
	Site     string  `json:"site,omitempty"`
}

// Use the DTO fields that contribute ordinary variables. The archived form
// writes user_data while the old cloud-init builder looks up a different key.
var ecsInputNames = []string{"sourceName", "region", "name", "availability_zone", "imageRef", "volumetype", "volumeSize", "dataVolumesType", "dataVolumesSize", "flavorRef", "vpcid", "subnetId", "adminPass", "count", "user_data"}

func readECSStep(point document) (*ecsModelStep, error) {
	for _, key := range []string{"sourceName", "name", "volumetype", "flavorRef", "adminPass"} {
		if strings.TrimSpace(point.string(key)) == "" {
			return nil, modelError("云主机模板的 " + key + " 不能为空")
		}
	}
	result := &ecsModelStep{Plan: ECSPlan{
		SourceName: point.string("sourceName"), Region: point.string("region"), Name: point.string("name"), AZ: point.string("availability_zone"),
		ImageRef: point.string("imageRef"), RootType: point.string("volumetype"), DataType: point.string("dataVolumesType"), Flavor: point.string("flavorRef"),
		VPC: point.string("vpcid"), Subnet: point.string("subnetId"), AdminPass: point.string("adminPass"),
	}, Output: point.string("outParam"), UserData: point.string("user_data")}
	if value, found := point["userData"]; found && value != nil {
		result.UserData = point.string("userData")
	}
	if len(result.Output) > 1024 || strings.ContainsAny(result.Output, "\x00\r\n") {
		return nil, modelError("云主机输出名称无效")
	}
	var err error
	result.Plan.RootSize, err = componentInt(point, "volumeSize", nil)
	if err != nil {
		return nil, modelError("云主机系统盘大小须为整数")
	}
	result.Plan.DataSize, err = componentInt(point, "dataVolumesSize", nil)
	if err != nil {
		return nil, modelError("云主机数据盘大小须为整数")
	}
	count, err := componentInt(point, "count", nil)
	if err != nil || count != nil && (*count < 1 || *count > 10) {
		return nil, modelError("云主机数量须为 1 至 10")
	}
	if count != nil {
		result.Plan.Count = *count
	}
	return result, nil
}

func ecsGraphBinding(job document, refs []document) string {
	return deploymentGraphBinding("ecs-deployment-graph-v1", job, refs)
}
func validECSGraph(w runtimeWork, job document) bool {
	return w.ecsBinding != "" && deploymentDriver(job) == ecsPlugin && w.ecsGraph == ecsGraphBinding(job, job.objects("taskList"))
}

func (m *ecsModelStep) textFields() []*string {
	p := &m.Plan
	return []*string{&p.SourceName, &p.Region, &p.Name, &p.AZ, &p.ImageRef, &p.RootType, &p.DataType, &p.Flavor, &p.VPC, &p.Subnet, &p.AdminPass, &m.UserData}
}
func (s service) resolveECS(ctx context.Context, tx *sql.Tx, id string, job, run document, w runtimeWork, step admittedStackStep) (CSBStackInput, string, error) {
	in := step.Input
	model := *in.ECS
	if model.Site != "" {
		if _, ok := s.currentECSSite(w.appID, w, &model); !ok {
			return in, "", errECSSiteSelection
		}
		return in, model.Plan.SourceName, nil
	}
	fields := model.textFields()
	if err := s.resolveDeploymentFields(ctx, tx, w.appID, job, run, w.inputs, fields, maxCSBStackBody); err != nil {
		return in, "", err
	}
	scope := DeploymentFunctionScope{Environment: s.parameterEnvironment, App: w.appID, Actor: w.actor, StepType: ecsStepType}
	resolver := s.resourceFunctionResolver(tx, &in.FunctionReads)
	for _, f := range fields {
		if hasDeploymentFunction(*f) {
			value, err := resolveBoundedDeploymentFunctionText(ctx, *f, scope, resolver, maxCSBStackBody)
			if err != nil {
				if ctx.Err() != nil {
					return in, "", ctx.Err()
				}
				return in, "", modelError("云主机的部署函数未取得授权值")
			}
			*f = value
			in.FunctionReads.Expanded = true
		}
	}
	if ecsCredentialHandle(model.Plan.AdminPass) || model.Plan.AdminPass == "" {
		return in, "", errECSCredential
	}
	if err := s.ecsDictionaryDefaults(ctx, tx, w, &model.Plan, &in.FunctionReads); err != nil {
		return in, "", err
	}
	site, err := s.provider.selectECSSite(w.appID, w.ecsTargets, model.Plan)
	if err != nil {
		return in, "", err
	}
	model.Plan, err = site.prepare(model.Plan)
	if err != nil {
		return in, "", err
	}
	model.Site = site.binding
	model.UserData = "" // Only the environment's registered boot configuration is sent.
	in.ECS = &model
	step.Input = in
	if err = s.saveStackStep(ctx, tx, w, id, step); err != nil {
		return in, "", err
	}
	return in, model.Plan.SourceName, nil
}

// Templates can use the original dictionary defaults. If a default is absent,
// the registered target can supply it. Only consumed dictionary values need
// continuing permission to read that dictionary.
func (s service) ecsDictionaryDefaults(ctx context.Context, tx *sql.Tx, w runtimeWork, p *ECSPlan, reads *cloudELBFunctionReads) error {
	scope := DeploymentFunctionScope{Environment: s.parameterEnvironment, App: w.appID, Actor: w.actor, StepType: ecsStepType}
	if s.authorizeDeploymentDictionary == nil {
		return nil
	}
	allowed, err := s.deploymentFunctionReadAllowed(ctx, tx, scope, false)
	if err != nil {
		return err
	}
	if !allowed {
		return nil
	}
	get := s.deploymentFunctionResolver(tx).Dictionary
	for _, field := range []struct {
		key   string
		value *string
	}{{"hcsRegion", &p.Region}, {"hcsAz", &p.AZ}, {"hcsImageId", &p.ImageRef}, {"hcsVpcId", &p.VPC}, {"hcsEcsSubnetId", &p.Subnet}} {
		if strings.TrimSpace(*field.value) != "" {
			continue
		}
		value, err := get(ctx, scope, field.key)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return err
		}
		if value != nil && *value != "" {
			*field.value = *value
			reads.Dictionary = true
		}
	}
	return nil
}
func (s service) currentECSSite(app string, w runtimeWork, m *ecsModelStep) (*ecsRegisteredSite, bool) {
	if m == nil || m.Site == "" || w.ecsBinding == "" || s.provider.ECSBinding(app) != w.ecsBinding {
		return nil, false
	}
	site, err := s.provider.selectECSSite(app, w.ecsTargets, m.Plan)
	return site, err == nil && site.binding == m.Site
}
func (s service) ecsCallSite(call deploymentStepCall) *ecsRegisteredSite {
	m := call.stack.Input.ECS
	if m == nil || s.provider.ECSBinding(call.app) == "" || s.provider.ECSBinding(call.app) != call.stackBinding {
		return nil
	}
	for _, site := range s.provider.ecs.sites {
		if site.binding == m.Site && site.scope() == call.stack.ReceiptScope {
			return site
		}
	}
	return nil
}
func (s service) validateECSPlan(plan *deploymentJob, point document, app string, future map[string]bool) error {
	m, err := readECSStep(point)
	if err != nil {
		return err
	}
	if m.Plan.DataType != "" && m.Plan.DataSize == nil {
		return modelError("填写数据盘类型后须提供数据盘大小")
	}
	if m.Plan.Count < 1 {
		return modelError("提交云主机作业时须填写主机数量")
	}
	// Known selection fields may reject this submission before a local job
	// exists, while variables from an earlier step are resolved at execution.
	values := deploymentFieldValues{own: plan.inputs}
	unknown := false
	for _, f := range m.textFields() {
		expression := *f
		deferred := false
		for _, ref := range controlVariable.FindAllStringSubmatch(expression, -1) {
			key := ref[1] + ref[2]
			if future[key] || plan.mapped[key] || strings.Contains(key, ".") || plan.inputs[key]["value"] == nil {
				deferred = true
				break
			}
		}
		if deferred || hasDeploymentFunction(expression) {
			unknown = true
			continue
		}
		if strings.Contains(expression, "${") {
			*f, err = values.text(expression, maxCSBStackBody)
			if err != nil {
				return err
			}
		}
		if hasDeploymentFunction(*f) {
			unknown = true
		}
	}
	if s.provider.ECSBinding(app) == "" {
		return errECSSiteSelection
	}
	// Complete only the unknown fields with a possible value from this site.
	// A deferred password cannot make a known, unregistered disk or image pass.
	pending := func(v string) bool { return controlVariable.MatchString(v) || hasDeploymentFunction(v) }
	canUseDictionary := m.Plan.Region == "" || m.Plan.AZ == "" || m.Plan.VPC == "" || m.Plan.Subnet == "" || m.Plan.ImageRef == ""
	if unknown || canUseDictionary {
		for _, site := range s.provider.ecs.sites {
			probe := m.Plan
			config := site.config
			for value, fallback := range map[*string]string{&probe.SourceName: "pending-stack", &probe.Name: "pending-host", &probe.Region: config.Region, &probe.AZ: config.AZ, &probe.VPC: config.VPC, &probe.Subnet: config.Subnet, &probe.Flavor: config.Flavors[0], &probe.ImageRef: config.Images[0]} {
				if pending(*value) {
					*value = fallback
				}
			}
			if probe.ImageRef == "" {
				probe.ImageRef = config.Images[0]
			}
			if pending(probe.RootType) {
				probe.RootType = ""
				for typ, limit := range config.RootVolumes {
					if probe.RootSize == nil || limit.allows(*probe.RootSize) {
						probe.RootType = typ
						break
					}
				}
				if probe.RootType == "" {
					continue
				}
			}
			if pending(probe.DataType) && probe.DataSize != nil && *probe.DataSize > 0 {
				probe.DataType = ""
				for typ, limit := range config.DataVolumes {
					if limit.allows(*probe.DataSize) {
						probe.DataType = typ
						break
					}
				}
				if probe.DataType == "" {
					continue
				}
			}
			if _, err := site.prepare(probe); err == nil {
				return nil
			}
		}
		return errECSSiteSelection
	}
	_, err = s.provider.selectECSSite(app, s.provider.ecsTargets(app), m.Plan)
	return err
}
func (w *runtimeWork) publishECSHosts(key string, hosts []ECSHost) error {
	if key == "" {
		return nil
	}
	values := make([]document, 0, len(hosts))
	for _, host := range hosts {
		values = append(values, document{"hostName": host.Name, "ip": host.IP, "desc": "true"})
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return err
	}
	s := string(raw)
	w.removeHostOutputAliases(w.inputs, key)
	if w.ecsOutputs == nil {
		w.ecsOutputs = map[string]string{}
	}
	w.ecsOutputs[key] = xacOutputDigest(s)
	w.inputs[key] = document{"key": key, "name": key, "type": "hosts", "value": s, "mapped": true}
	return nil
}
func ecsOutputMatches(w runtimeWork, key string, p document) bool {
	value, ok := p["value"].(string)
	return ok && p.string("type") == "hosts" && w.ecsOutputs[key] != "" && w.ecsOutputs[key] == xacOutputDigest(value)
}
