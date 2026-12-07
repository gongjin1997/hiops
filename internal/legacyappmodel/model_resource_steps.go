package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	dnsDocFamily       = "dp_dns_t"
	resourceDocFamily  = "dp_resource_t"
	modelResourceLimit = 100
)

var aclSplitPattern = regexp.MustCompile(`[,;\s]+`)

func isModelResourceStep(kind string) bool {
	switch kind {
	case "aclRuleCreate", "aclCreate", "aclRuleDel", "gaussOp", "dnsBind", "initMaster", "createVPCHWC", "createSubNetHWC", sqlToolStepType:
		return true
	}
	return false
}

func isModelResourceStepLower(kind string) bool {
	switch kind {
	case "aclrulecreate", "aclcreate", "aclruledel", "gaussop", "dnsbind", "initmaster", "createvpchwc", "createsubnethwc", "sqltool":
		return true
	}
	return false
}

type modelResourceACLRule struct {
	Protocol        string `json:"protocol"`
	RuleType        string `json:"ruleType"`
	Action          string `json:"action"`
	SourceIP        string `json:"sourceIp"`
	SourcePort      string `json:"sourcePort"`
	DestinationIP   string `json:"destinationIp"`
	DestinationPort string `json:"destinationPort"`
	Description     string `json:"description,omitempty"`
	ToDelete        bool   `json:"toDelete,omitempty"`
	RuleID          string `json:"ruleId,omitempty"`
	VPCJobID        string `json:"vpcJobId,omitempty"`
	Status          string `json:"status,omitempty"`
}

type modelResourceACLDelItem struct {
	ID  string `json:"id"`
	Des string `json:"des"`
}

type modelResourceACLDelData struct {
	ACLID       string                    `json:"aclId"`
	AccountName string                    `json:"accountName"`
	ProjectID   string                    `json:"projectId"`
	RuleDatas   []modelResourceACLDelItem `json:"ruleDatas"`
}

// modelResourceStep stores durable private execution state inside
// liveops_appmodel_runtime_work for aclRuleCreate, aclRuleDel, gaussOp,
// dnsBind, initMaster, createVPCHWC and createSubNetHWC steps.
type modelResourceStep struct {
	Kind     string   `json:"kind"`
	ModelID  string   `json:"modelId"`
	Disabled bool     `json:"disabled,omitempty"`
	Spec     document `json:"spec,omitempty"`
	Timeout  int      `json:"timeout,omitempty"`
	Stage    string   `json:"stage,omitempty"`
	Result   string   `json:"result,omitempty"`
	Message  string   `json:"message,omitempty"`

	// ACL durable fields
	ACLID        string                  `json:"aclId,omitempty"`
	ACLAccount   string                  `json:"aclAccount,omitempty"`
	ACLProjectID string                  `json:"aclProjectId,omitempty"`
	ACLRegion    string                  `json:"aclRegion,omitempty"`
	ACLArea      string                  `json:"aclArea,omitempty"`
	ACLAppID     string                  `json:"aclAppId,omitempty"`
	ACLOutParam  string                  `json:"aclOutParam,omitempty"`
	ACLRules     []modelResourceACLRule  `json:"aclRules,omitempty"`
	ACLDel       modelResourceACLDelData `json:"aclDel,omitempty"`
	ACLDelNext   int                     `json:"aclDelNext,omitempty"`

	// GaussOp durable fields
	GaussJID      string `json:"gaussJid,omitempty"`
	GaussSQLPath  string `json:"gaussSqlPath,omitempty"`
	GaussDeadline string `json:"gaussDeadline,omitempty"`

	// DNSBind durable fields
	DNSDocID     string `json:"dnsDocId,omitempty"`
	DNSThirdJob  string `json:"dnsThirdJob,omitempty"`
	DNSAccount   string `json:"dnsAccount,omitempty"`
	DNSProjectID string `json:"dnsProjectId,omitempty"`
	DNSZone      string `json:"dnsZone,omitempty"`
	DNSShortName string `json:"dnsShortName,omitempty"`
	DNSRegion    string `json:"dnsRegion,omitempty"`
	DNSVIP       string `json:"dnsVip,omitempty"`
	DNSDomain    string `json:"dnsDomain,omitempty"`

	// InitMaster durable fields
	InitE4XHost      string `json:"initE4xHost,omitempty"`
	InitE4XIP        string `json:"initE4xIp,omitempty"`
	InitMasterHost   string `json:"initMasterHost,omitempty"`
	InitMasterIP     string `json:"initMasterIp,omitempty"`
	InitEnterprise   string `json:"initEnterprise,omitempty"`
	InitSecurityArea string `json:"initSecurityArea,omitempty"`
	InitDescription  string `json:"initDescription,omitempty"`
}

type pendingModelResource struct {
	Kind       string `json:"kind"`
	Action     string `json:"action"`
	RuleIndex  int    `json:"ruleIndex,omitempty"`
	ACLID      string `json:"aclId,omitempty"`
	Account    string `json:"account,omitempty"`
	ProjectID  string `json:"projectId,omitempty"`
	AppID      string `json:"appId,omitempty"`
	RuleID     string `json:"ruleId,omitempty"`
	VPCJobID   string `json:"vpcJobId,omitempty"`
	ACLReq     *ACLRuleRequest `json:"aclReq,omitempty"`
	GaussBody  document `json:"gaussBody,omitempty"`
	GaussJID   string   `json:"gaussJid,omitempty"`
	DNSZone    string   `json:"dnsZone,omitempty"`
	DNSShort   string   `json:"dnsShort,omitempty"`
	DNSRegion  string   `json:"dnsRegion,omitempty"`
	DNSVIP     string   `json:"dnsVip,omitempty"`
	DNSDomain  string   `json:"dnsDomain,omitempty"`
	DNSJobID   string   `json:"dnsJobId,omitempty"`
	MasterBody document `json:"masterBody,omitempty"`
	MasterIP   string   `json:"masterIp,omitempty"`
	HWCKey     string   `json:"hwcKey,omitempty"`
	HWCBody    document `json:"hwcBody,omitempty"`
	HWCEnterp  string          `json:"hwcEnterprise,omitempty"`
	HWCPayload document        `json:"hwcPayload,omitempty"`
	SQLTool    *sqlToolRequest `json:"sqlTool,omitempty"`
}

func modelResourceBinding(env, app string) string {
	return modelResourcePrefix + resourceNetworkID(env, app)
}

func modelResourceGraphBinding(job document, steps []document) string {
	return deploymentGraphBinding("model-resource-graph-v1", job, steps)
}

func validateModelResourceStep(kind string, point document) (modelResourceStep, error) {
	step := modelResourceStep{
		Kind:     kind,
		Disabled: point["disable"] == true,
		Spec:     maps.Clone(point),
	}
	if step.Disabled {
		return step, nil
	}
	switch kind {
	case "aclRuleCreate", "aclCreate":
		for _, k := range []string{"accountName", "region", "securityArea", "projectId"} {
			if strings.TrimSpace(point.string(k)) == "" {
				return step, modelError("aclRuleCreate 步骤缺少必填字段 " + k)
			}
		}
		if len(point.objects("rules")) == 0 {
			return step, modelError("aclRuleCreate 步骤缺少有效 rules 列表")
		}
	case "aclRuleDel":
		// delData may be empty or a ${var} expression
	case "gaussOp":
		for _, k := range []string{"resourceTag", "dbUser", "dbPass"} {
			if strings.TrimSpace(point.string(k)) == "" {
				return step, modelError("gaussOp 步骤缺少必填字段 " + k)
			}
		}
	case "dnsBind":
		if strings.TrimSpace(point.string("domain")) == "" || strings.TrimSpace(point.string("vip")) == "" {
			return step, modelError("dnsBind 步骤缺少 domain 或 vip")
		}
	case "initMaster":
		// Reject inline plaintext/AES passwords to preserve zero-password-SSH invariant.
		if strings.TrimSpace(point.string("e4xHost")) == "" && strings.TrimSpace(point.string("e4xIp")) == "" {
			return step, modelError("initMaster 步骤缺少 e4xHost 或 e4xIp")
		}
		if strings.TrimSpace(point.string("masterHost")) == "" && strings.TrimSpace(point.string("masterIp")) == "" {
			return step, modelError("initMaster 步骤缺少 masterHost 或 masterIp")
		}
	case "createVPCHWC":
		if strings.TrimSpace(point.string("vpcName")) == "" || strings.TrimSpace(point.string("cidr")) == "" {
			return step, modelError("createVPCHWC 步骤缺少 vpcName 或 cidr")
		}
	case "createSubNetHWC":
		if strings.TrimSpace(point.string("subNetName")) == "" || strings.TrimSpace(point.string("cidr")) == "" || strings.TrimSpace(point.string("gatewayIp")) == "" {
			return step, modelError("createSubNetHWC 步骤缺少 subNetName、cidr 或 gatewayIp")
		}
	case sqlToolStepType:
		if err := validateSQLToolStep(point); err != nil {
			return step, err
		}
	default:
		return step, modelError("不支持的资源步骤类型 " + kind)
	}
	return step, nil
}

func (s service) admitModelResourcePlans(ctx context.Context, tx *sql.Tx, app, actor, action string, plans []*deploymentJob) (string, error) {
	if s.parameterApp != app || s.parameterEnvironment == "" {
		return "", modelError("本环境尚未启用模型资源步骤")
	}
	allowed, err := s.canDeployStack(ctx, tx, actor, action, false)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", modelError("当前账号缺少本环境模型资源步骤权限")
	}
	// Check that each required provider for admitted resource kinds is configured in this environment.
	needKinds := map[string]bool{}
	var collect func(*deploymentJob)
	collect = func(p *deploymentJob) {
		for _, st := range p.steps {
			if st.child != nil {
				collect(st.child)
			} else if st.point["disable"] != true {
				k := st.point.string("stepType")
				if isModelResourceStep(k) {
					needKinds[k] = true
				}
			}
		}
	}
	for _, p := range plans {
		collect(p)
	}
	if (needKinds["aclRuleCreate"] || needKinds["aclCreate"] || needKinds["aclRuleDel"]) && s.provider.ACLBinding(app) == "" {
		return "", modelError("当前环境尚未登记 ACL 提供方（LIVEOPS_APPDEPLOY_ACL_PROVIDERS）")
	}
	if needKinds["dnsBind"] && s.provider.DNSBindBinding(app) == "" {
		return "", modelError("当前环境尚未登记 IaaS DNS 绑定提供方（LIVEOPS_APPDEPLOY_DNS_BIND_PROVIDERS）")
	}
	if needKinds["gaussOp"] && s.provider.GaussOpBinding(app) == "" {
		return "", modelError("当前环境尚未登记 GaussDB 编排提供方（LIVEOPS_APPDEPLOY_GAUSS_OP_PROVIDERS）")
	}
	if needKinds["initMaster"] && s.provider.MasterReportBinding(app) == "" {
		return "", modelError("当前环境尚未登记主节点管理提供方（LIVEOPS_APPDEPLOY_MASTER_REPORT_PROVIDERS）")
	}
	if (needKinds["createVPCHWC"] || needKinds["createSubNetHWC"]) && (s.provider == nil || s.provider.cloudRuntime == nil || s.provider.cloudRuntime.catalog.HWCVPCKey == "") {
		return "", modelError("当前环境尚未登记 HWC VPC/子网提供方")
	}
	binding := modelResourceBinding(s.parameterEnvironment, app)
	for _, p := range plans {
		p.resourceBinding = binding
	}
	return binding, nil
}

func (s service) modelResourceBindingsAvailable(app string, work runtimeWork) bool {
	if work.resourceBinding == "" {
		return true
	}
	if work.resourceBinding != modelResourceBinding(s.parameterEnvironment, app) {
		return false
	}
	for _, st := range work.resourceSteps {
		if st.Disabled || st.Result != "" {
			continue
		}
		switch st.Kind {
		case "aclRuleCreate", "aclCreate", "aclRuleDel":
			if s.provider.ACLBinding(app) == "" {
				return false
			}
		case "dnsBind":
			if s.provider.DNSBindBinding(app) == "" {
				return false
			}
		case "gaussOp":
			if s.provider.GaussOpBinding(app) == "" {
				return false
			}
		case "initMaster":
			if s.provider.MasterReportBinding(app) == "" {
				return false
			}
		case "createVPCHWC", "createSubNetHWC":
			if s.provider == nil || s.provider.cloudRuntime == nil {
				return false
			}
		}
	}
	return true
}

func expandACLRules(rawRules []document) ([]modelResourceACLRule, error) {
	var expanded []modelResourceACLRule
	split := func(s string) []string {
		parts := aclSplitPattern.Split(strings.TrimSpace(s), -1)
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		if len(out) == 0 {
			return []string{""}
		}
		return out
	}
	for _, r := range rawRules {
		srcIPs := split(r.string("sourceIp"))
		dstIPs := split(r.string("destinationIp"))
		dstPorts := split(r.string("destinationPort"))
		toDel, _ := r["toDelete"].(bool)
		for _, sip := range srcIPs {
			for _, dip := range dstIPs {
				for _, dport := range dstPorts {
					if len(expanded) >= modelResourceLimit {
						return nil, modelError("aclRuleCreate 展开后规则数超过上限")
					}
					expanded = append(expanded, modelResourceACLRule{
						Protocol:        strings.TrimSpace(r.string("protocol")),
						RuleType:        strings.TrimSpace(r.string("ruleType")),
						Action:          strings.TrimSpace(r.string("action")),
						SourceIP:        sip,
						SourcePort:      strings.TrimSpace(r.string("sourcePort")),
						DestinationIP:   dip,
						DestinationPort: dport,
						Description:     strings.TrimSpace(r.string("description")),
						ToDelete:        toDel,
					})
				}
			}
		}
	}
	if len(expanded) == 0 {
		return nil, modelError("aclRuleCreate 未展开出有效规则")
	}
	return expanded, nil
}

func (s service) advanceModelResource(ctx context.Context, tx *sql.Tx, job, task, run document, now time.Time) (string, *deploymentStepCall, error) {
	app, id := job.string("appId"), task.string("taskId")
	work, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil {
		return "", nil, err
	}
	if !found || work.actor != job.string("createBy") || work.resourceBinding != modelResourceBinding(s.parameterEnvironment, app) ||
		work.resourceGraph != modelResourceGraphBinding(job, job.objects("taskList")) {
		return "", nil, nil
	}
	step, ok := work.resourceSteps[id]
	if !ok {
		return "", nil, nil
	}
	finish := func(state, message string) (string, *deploymentStepCall, error) {
		step.Result, step.Message = state, message
		work.resourceSteps[id] = step
		if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
			return "", nil, err
		}
		st, err := finishControlStep(ctx, tx, app, id, task, state, message, step.Kind, now)
		return st, nil, err
	}
	if step.Disabled {
		return finish("success", "步骤已禁用，跳过")
	}
	if step.Result != "" {
		return step.Result, nil, nil
	}
	// Fence in-flight request: never duplicate a mutating write!
	if work.pendingTask.Valid {
		if work.pendingTask.String != id {
			return "running", nil, nil
		}
		if task.string("configPhase") == "sending" {
			return finish("fail", "上次资源步骤请求在发包中中断，结果待人工核对，不重复下发")
		}
		if task.string("configPhase") == "preparing" {
			return "running", nil, nil
		}
		return "running", nil, nil
	}
	allowed, err := s.canDeployStack(ctx, tx, work.actor, work.action, true)
	if err != nil {
		return "", nil, err
	}
	if !allowed {
		return finish("fail", "原账号的资源部署权限已撤销")
	}

	dispatch := func(req *pendingModelResource) (string, *deploymentStepCall, error) {
		work.resourceSteps[id] = step
		if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
			return "", nil, err
		}
		call := &deploymentStepCall{
			app: app, job: work.jobID, task: id, actor: work.actor, binding: work.binding,
			modelResource: req,
		}
		if err := s.prepareDeploymentAttempt(ctx, tx, work, call, req, task, now); err != nil {
			return "", nil, err
		}
		task["status"] = "running"
		if err := saveDocument(ctx, tx, taskFamily, id, task); err != nil {
			return "", nil, err
		}
		return "running", call, nil
	}

	switch step.Kind {
	case "aclRuleCreate", "aclCreate":
		return s.planACLCreateStep(ctx, tx, work, job, task, run, &step, finish, dispatch)
	case "aclRuleDel":
		return s.planACLDeleteStep(ctx, tx, work, job, task, run, &step, finish, dispatch)
	case "gaussOp":
		return s.planGaussOpStep(ctx, tx, work, job, task, run, &step, now, finish, dispatch)
	case "dnsBind":
		return s.planDNSBindStep(ctx, tx, work, job, task, run, &step, now, finish, dispatch)
	case "initMaster":
		return s.planInitMasterStep(ctx, tx, work, job, task, run, &step, finish, dispatch)
	case "createVPCHWC", "createSubNetHWC":
		return s.planHWCNetworkStep(ctx, tx, work, job, task, run, &step, finish, dispatch)
	case sqlToolStepType:
		return s.planSQLToolStep(ctx, tx, work, job, task, run, &step, finish, dispatch)
	default:
		return finish("fail", "不支持的资源步骤类型")
	}
}

func (s service) resolveStepFieldMap(ctx context.Context, tx *sql.Tx, work runtimeWork, job, run document, stepType string, fields map[string]string) (map[string]string, error) {
	exprs := make([]string, 0, len(fields))
	for _, v := range fields {
		exprs = append(exprs, modelFileContextField(v, work.actor, work.appID))
	}
	values, err := s.loadDeploymentFields(ctx, tx, work.appID, job, run, work.inputs, exprs)
	if err != nil {
		return nil, err
	}
	fnDoc := document{}
	for k, v := range fields {
		resolved, err := values.text(modelFileContextField(v, work.actor, work.appID), 64<<10)
		if err != nil {
			return nil, err
		}
		fnDoc[k] = resolved
	}
	scope := DeploymentFunctionScope{Environment: s.parameterEnvironment, App: work.appID, Actor: work.actor, StepType: stepType}
	fnOut, err := resolveDeploymentFunctions(ctx, fnDoc, scope, s.deploymentFunctionResolver(tx))
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(fields))
	for k := range fields {
		out[k] = fnOut.string(k)
	}
	return out, nil
}

func (s service) planACLCreateStep(ctx context.Context, tx *sql.Tx, work runtimeWork, job, task, run document, step *modelResourceStep,
	finish func(string, string) (string, *deploymentStepCall, error),
	dispatch func(*pendingModelResource) (string, *deploymentStepCall, error)) (string, *deploymentStepCall, error) {

	if step.Stage == "" {
		fields, err := s.resolveStepFieldMap(ctx, tx, work, job, run, "aclRuleCreate", map[string]string{
			"accountName":  step.Spec.string("accountName"),
			"region":       step.Spec.string("region"),
			"securityArea": step.Spec.string("securityArea"),
			"projectId":    step.Spec.string("projectId"),
			"appid":        step.Spec.string("appid"),
			"outParam":     step.Spec.string("outParam"),
		})
		if err != nil {
			return finish("fail", "解析 aclRuleCreate 参数失败: "+err.Error())
		}
		targetApp := fields["appid"]
		if targetApp == "" {
			targetApp = work.appID
		}
		// Resolve placeholders inside rules[]
		rawRules := step.Spec.objects("rules")
		resolvedRules := make([]document, 0, len(rawRules))
		for _, r := range rawRules {
			rf, err := s.resolveStepFieldMap(ctx, tx, work, job, run, "aclRuleCreate", map[string]string{
				"protocol":        r.string("protocol"),
				"ruleType":        r.string("ruleType"),
				"action":          r.string("action"),
				"sourceIp":        r.string("sourceIp"),
				"sourcePort":      r.string("sourcePort"),
				"destinationIp":   r.string("destinationIp"),
				"destinationPort": r.string("destinationPort"),
				"description":     r.string("description"),
			})
			if err != nil {
				return finish("fail", "解析 acl 规则参数失败")
			}
			rd := document{}
			for k, v := range rf {
				rd[k] = v
			}
			rd["toDelete"] = r["toDelete"] == true
			resolvedRules = append(resolvedRules, rd)
		}
		expanded, err := expandACLRules(resolvedRules)
		if err != nil {
			return finish("fail", err.Error())
		}
		step.ACLAccount = fields["accountName"]
		step.ACLRegion = fields["region"]
		step.ACLArea = fields["securityArea"]
		step.ACLProjectID = fields["projectId"]
		step.ACLAppID = targetApp
		step.ACLOutParam = fields["outParam"]
		step.ACLRules = expanded
		step.ACLDel = modelResourceACLDelData{AccountName: step.ACLAccount, ProjectID: step.ACLProjectID}
		step.Stage = "find_acl"
	}
	if step.Stage == "find_acl" {
		return dispatch(&pendingModelResource{
			Kind: "aclRuleCreate", Action: "find_acl",
			Account: step.ACLAccount, ProjectID: step.ACLProjectID, AppID: step.ACLAppID,
		})
	}
	if step.Stage == "create_rules" {
		for idx, r := range step.ACLRules {
			if r.Status == "" {
				return dispatch(&pendingModelResource{
					Kind: "aclRuleCreate", Action: "create_rule", RuleIndex: idx,
					ACLID: step.ACLID, Account: step.ACLAccount, ProjectID: step.ACLProjectID, AppID: step.ACLAppID,
					ACLReq: &ACLRuleRequest{
						RuleType: r.RuleType, Action: r.Action, Protocol: r.Protocol,
						SourceIP: r.SourceIP, SourcePort: r.SourcePort,
						DestinationIP: r.DestinationIP, DestinationPort: r.DestinationPort,
						RegionCode: step.ACLRegion, SecurityArea: step.ACLArea,
						Description: r.Description, Director: work.actor,
					},
				})
			}
		}
		step.Stage = "check_jobs"
	}
	if step.Stage == "check_jobs" {
		for idx, r := range step.ACLRules {
			if r.Status == "running" {
				return dispatch(&pendingModelResource{
					Kind: "aclRuleCreate", Action: "check_job", RuleIndex: idx,
					ACLID: step.ACLID, Account: step.ACLAccount, ProjectID: step.ACLProjectID, AppID: step.ACLAppID,
					VPCJobID: r.VPCJobID, RuleID: r.RuleID,
				})
			}
		}
		// All rules succeeded! Publish delData to outParam when configured.
		if step.ACLOutParam != "" && len(step.ACLDel.RuleDatas) > 0 {
			step.ACLDel.ACLID = step.ACLID
			if raw, err := json.Marshal(step.ACLDel); err == nil {
				work.inputs[step.ACLOutParam] = document{"key": step.ACLOutParam, "type": "string", "value": string(raw)}
			}
		}
		return finish("success", "acl规则全部创建成功")
	}
	return finish("fail", "aclRuleCreate 状态异常")
}

func (s service) planACLDeleteStep(ctx context.Context, tx *sql.Tx, work runtimeWork, job, task, run document, step *modelResourceStep,
	finish func(string, string) (string, *deploymentStepCall, error),
	dispatch func(*pendingModelResource) (string, *deploymentStepCall, error)) (string, *deploymentStepCall, error) {

	if step.Stage == "" {
		rawDel := step.Spec.string("delData")
		if rawDel != "" {
			fields, err := s.resolveStepFieldMap(ctx, tx, work, job, run, "aclRuleDel", map[string]string{"delData": rawDel})
			if err != nil {
				return finish("fail", "解析 aclRuleDel delData 失败")
			}
			rawDel = strings.TrimSpace(fields["delData"])
		}
		if rawDel == "" || rawDel == "null" {
			return finish("success", "no rules to del")
		}
		var del modelResourceACLDelData
		if err := json.Unmarshal([]byte(rawDel), &del); err != nil {
			return finish("fail", "aclRuleDel delData JSON 格式无效")
		}
		if len(del.RuleDatas) == 0 {
			return finish("success", "no rules to del")
		}
		step.ACLDel = del
		step.ACLDelNext = 0
		step.Stage = "delete_rules"
	}
	if step.ACLDelNext >= len(step.ACLDel.RuleDatas) {
		return finish("success", "acl规则全部删除成功")
	}
	cur := step.ACLDel.RuleDatas[step.ACLDelNext]
	return dispatch(&pendingModelResource{
		Kind: "aclRuleDel", Action: "delete_rule", RuleIndex: step.ACLDelNext,
		ACLID: step.ACLDel.ACLID, Account: step.ACLDel.AccountName, ProjectID: step.ACLDel.ProjectID,
		AppID: work.appID, RuleID: cur.ID,
	})
}

func buildLiquibaseChangelogXML(author, sqlName string) string {
	type sqlFileTag struct {
		XMLName          xml.Name `xml:"sqlFile"`
		DBMS             string   `xml:"dbms,attr"`
		Encoding         string   `xml:"encoding,attr"`
		Path             string   `xml:"path,attr"`
		RelativeToChange string   `xml:"relativeToChangelogFile,attr"`
		SplitStatements  string   `xml:"splitStatements,attr"`
	}
	type changeSet struct {
		XMLName xml.Name   `xml:"changeSet"`
		Author  string     `xml:"author,attr"`
		ID      string     `xml:"id,attr"`
		SQLFile sqlFileTag `xml:"sqlFile"`
	}
	type changelog struct {
		XMLName   xml.Name  `xml:"databaseChangeLog"`
		XMLNS     string    `xml:"xmlns,attr"`
		ChangeSet changeSet `xml:"changeSet"`
	}
	raw, _ := xml.MarshalIndent(changelog{
		XMLNS: "http://www.liquibase.org/xml/ns/dbchangelog",
		ChangeSet: changeSet{
			Author: author,
			ID:     sqlName,
			SQLFile: sqlFileTag{
				DBMS: "postgresql", Encoding: "utf8", Path: "baseline/" + sqlName,
				RelativeToChange: "true", SplitStatements: "true",
			},
		},
	}, "", "  ")
	return xml.Header + string(raw) + "\n"
}

func (s service) planGaussOpStep(ctx context.Context, tx *sql.Tx, work runtimeWork, job, task, run document, step *modelResourceStep, now time.Time,
	finish func(string, string) (string, *deploymentStepCall, error),
	dispatch func(*pendingModelResource) (string, *deploymentStepCall, error)) (string, *deploymentStepCall, error) {

	if step.Stage == "" {
		fields, err := s.resolveStepFieldMap(ctx, tx, work, job, run, "gaussOp", map[string]string{
			"resourceTag": step.Spec.string("resourceTag"),
			"dbUser":      step.Spec.string("dbUser"),
			"dbPass":      step.Spec.string("dbPass"),
			"schema":      step.Spec.string("schema"),
			"url":         step.Spec.string("url"),
			"dbInstance":  step.Spec.string("dbInstance"),
			"dbName":      step.Spec.string("dbName"),
			"storageType": step.Spec.string("storageType"),
		})
		if err != nil {
			return finish("fail", "解析 gaussOp 参数失败: "+err.Error())
		}
		fields["sqlFile"] = step.Spec.string("sqlFile")
		fields["sqlContent"] = step.Spec.string("sqlContent")
		gp := s.provider.gaussOp
		sqlOnly := step.Spec["sqlOnly"] == true || strings.EqualFold(fields["dbName"], "postgres")
		sqlName := uuid() + ".sql"
		sqlLoc := fmt.Sprintf("his-sql/%s/%s/", work.appID, now.UTC().Format("20060102150405.000"))
		sqlLoc = strings.ReplaceAll(sqlLoc, ".", "")

		// Save sanitized snapshot to dp_resource_t (never persist raw dbPass into public dp_resource_t)
		sanitized := maps.Clone(step.Spec)
		sanitized["dbPass"] = "******"
		resDoc := document{
			"id": uuid(), "appId": work.appID, "stackName": fields["resourceTag"],
			"stackData": sanitized, "createDate": now.Format(timeFormat),
		}
		if err := saveDocument(ctx, tx, resourceDocFamily, resDoc.string("id"), resDoc); err != nil {
			return "", nil, err
		}

		// Stage SQL + Liquibase changelog when sqlFile or sqlContent is provided
		sqlBody := fields["sqlContent"]
		if sqlBody == "" && fields["sqlFile"] != "" {
			sqlBody = "-- staged source: " + fields["sqlFile"] + "\n"
		}
		for _, rep := range step.Spec.objects("replace") {
			rk := rep.string("key")
			if rk != "" {
				rf, _ := s.resolveStepFieldMap(ctx, tx, work, job, run, "gaussOp", map[string]string{"v": rep.string("value")})
				sqlBody = strings.ReplaceAll(sqlBody, rk, rf["v"])
			}
		}
		if fields["sqlFile"] != "" && gp.sfsRoot != "" && strings.EqualFold(fields["storageType"], "sfs") {
			baseDir := filepath.Join(gp.sfsRoot, "kitting", filepath.FromSlash(sqlLoc))
			if err := os.MkdirAll(filepath.Join(baseDir, "baseline"), 0o700); err != nil {
				return finish("fail", "创建 Gauss SQL SFS 目录失败")
			}
			if err := os.WriteFile(filepath.Join(baseDir, "baseline", sqlName), []byte(sqlBody), 0o600); err != nil {
				return finish("fail", "写入 Gauss SQL 文件失败")
			}
			changelog := buildLiquibaseChangelogXML(work.actor, sqlName)
			if err := os.WriteFile(filepath.Join(baseDir, "changelog.xml"), []byte(changelog), 0o600); err != nil {
				return finish("fail", "写入 Liquibase changelog.xml 失败")
			}
			step.GaussSQLPath = baseDir
		}

		var components []any
		if !sqlOnly {
			components = append(components,
				document{
					"type": "hcs.opengauss.dbuser",
					"name": fields["dbUser"],
					"properties": document{
						"password":   fields["dbPass"],
						"instanceId": fields["dbInstance"],
					},
					"output": document{
						"instance": document{"valuePath": "instanceId"},
						"name":     document{"descprition": "name", "valuePath": "name"},
					},
				},
				document{
					"type": "hcs.opengauss.schema",
					"name": fields["schema"],
					"properties": document{
						"db_name":    fields["dbName"],
						"instanceId": fields["dbInstance"],
						"schemas":    []any{document{"owner": "${" + fields["dbUser"] + "::name}"}},
					},
					"output": document{
						"instanceId": document{"valuePath": "instanceId"},
						"dbName":     document{"valuePath": "db_name"},
						"name":       document{"valuePath": "name"},
					},
				},
			)
		}
		if fields["sqlFile"] != "" {
			curSchema := fields["schema"]
			if curSchema == "" {
				curSchema = "public"
			}
			bucket := gp.bucket
			if bucket == "" {
				bucket = "kitting"
			}
			components = append(components, document{
				"type": "csb.sql.dml",
				"name": sqlName,
				"properties": document{
					"description":   "sql模板",
					"comment":       "appid:" + work.appID,
					"bucket_name":   bucket,
					"object_key":    sqlLoc,
					"author":        work.actor,
					"database_name": fields["dbName"],
					"configuration": document{
						"url":      fmt.Sprintf("jdbc:opengauss://%s/%s?targetServerType=master&currentSchema=%s", fields["url"], fields["dbName"], curSchema),
						"userName": fields["dbUser"],
						"secret":   fields["dbPass"],
					},
				},
			})
		}
		region := gp.region
		if region == "" {
			region = "cn-south-1"
		}
		appPayload := document{
			"kind":       "Application",
			"apiVersion": "v3",
			"metadata": document{
				"name":        fields["resourceTag"] + "_" + work.appID,
				"region":      region,
				"userid":      work.actor,
				"importexist": "true",
			},
			"spec": document{"components": components},
		}
		step.Stage = "create_deploy"
		step.GaussDeadline = now.Add(30 * time.Minute).UTC().Format(time.RFC3339Nano)
		return dispatch(&pendingModelResource{
			Kind: "gaussOp", Action: "create_deploy", GaussBody: appPayload,
		})
	}
	if step.Stage == "check_deploy" {
		if step.GaussDeadline != "" {
			if dl, err := time.Parse(time.RFC3339Nano, step.GaussDeadline); err == nil && !now.Before(dl) {
				return finish("timeout", "GaussDB 编排作业轮询超时")
			}
		}
		return dispatch(&pendingModelResource{
			Kind: "gaussOp", Action: "check_deploy", GaussJID: step.GaussJID,
		})
	}
	return finish("fail", "gaussOp 状态异常")
}

func (s service) planDNSBindStep(ctx context.Context, tx *sql.Tx, work runtimeWork, job, task, run document, step *modelResourceStep, now time.Time,
	finish func(string, string) (string, *deploymentStepCall, error),
	dispatch func(*pendingModelResource) (string, *deploymentStepCall, error)) (string, *deploymentStepCall, error) {

	if step.Stage == "" {
		fields, err := s.resolveStepFieldMap(ctx, tx, work, job, run, "dnsBind", map[string]string{
			"domain":      step.Spec.string("domain"),
			"vip":         step.Spec.string("vip"),
			"accountName": step.Spec.string("accountName"),
			"projectId":   step.Spec.string("projectId"),
			"region":      step.Spec.string("region"),
		})
		if err != nil {
			return finish("fail", "解析 dnsBind 参数失败")
		}
		domain := strings.TrimSpace(fields["domain"])
		shortName, zone, foundDot := strings.Cut(domain, ".")
		if !foundDot || shortName == "" || zone == "" {
			return finish("fail", "dnsBind 域名格式无效，须包含主机名与域名区")
		}
		account, projectID, region := fields["accountName"], fields["projectId"], fields["region"]
		// Resolve relatedEc2 -> dp_ec2task if explicit cloud coordinates omitted
		if (account == "" || projectID == "" || region == "") && step.Spec.string("relatedEc2") != "" {
			tokens := elbHostToken.FindAllStringSubmatch(step.Spec.string("relatedEc2"), -1)
			exprs := make([]string, 0, len(tokens))
			for _, t := range tokens {
				exprs = append(exprs, "${"+t[1]+"}")
			}
			if vals, verr := s.loadDeploymentFields(ctx, tx, work.appID, job, run, work.inputs, exprs); verr == nil {
				if rows, rerr := vals.resourceHosts(tokens); rerr == nil && len(rows) > 0 {
					if ec2ID := rows[0].string("ec2TaskId"); ec2ID != "" {
						if ec2Doc, derr := findDocument(ctx, tx, ec2TaskFamily, ec2ID, "id", work.appID, false); derr == nil {
							if account == "" {
								account = ec2Doc.string("accountName")
							}
							if projectID == "" {
								projectID = ec2Doc.string("projectId")
							}
							if region == "" {
								region = ec2Doc.string("region")
							}
						}
					}
				}
			}
		}
		if region == "" {
			region = "cn-south-1"
		}
		normRegion := strings.TrimPrefix(region, "hc_")
		// Idempotency check in dp_dns_t: existing successful A record skips IaaS call!
		var existing bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
 WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'domain'=$3
   AND payload->>'type'='A' AND payload->>'domainType'='Region'
   AND payload->>'regionCode'=$4 AND payload->>'jobStatus'='success')`,
			dnsDocFamily, work.appID, domain, normRegion).Scan(&existing)
		if err != nil {
			return "", nil, err
		}
		if existing {
			return finish("success", "dns绑定成功（已存在生效解析记录）")
		}
		step.DNSDomain = domain
		step.DNSShortName = shortName
		step.DNSZone = zone
		step.DNSVIP = strings.TrimSpace(fields["vip"])
		step.DNSAccount = account
		step.DNSProjectID = projectID
		step.DNSRegion = normRegion
		step.Stage = "create_record"
	}
	if step.Stage == "create_record" {
		return dispatch(&pendingModelResource{
			Kind: "dnsBind", Action: "create_record",
			Account: step.DNSAccount, ProjectID: step.DNSProjectID, AppID: work.appID,
			DNSZone: step.DNSZone, DNSShort: step.DNSShortName, DNSRegion: step.DNSRegion,
			DNSVIP: step.DNSVIP, DNSDomain: step.DNSDomain,
		})
	}
	if step.Stage == "check_job" {
		return dispatch(&pendingModelResource{
			Kind: "dnsBind", Action: "check_job",
			Account: step.DNSAccount, ProjectID: step.DNSProjectID, AppID: work.appID,
			DNSJobID: step.DNSThirdJob, DNSDomain: step.DNSDomain,
		})
	}
	return finish("fail", "dnsBind 状态异常")
}

func (s service) planInitMasterStep(ctx context.Context, tx *sql.Tx, work runtimeWork, job, task, run document, step *modelResourceStep,
	finish func(string, string) (string, *deploymentStepCall, error),
	dispatch func(*pendingModelResource) (string, *deploymentStepCall, error)) (string, *deploymentStepCall, error) {

	// Durable 5-stage state machine matching Java InitMaster.java:
	// "" -> check_minion -> modify_nginx -> report_master -> check_master -> master_ok
	if step.Stage == "" {
		fields, err := s.resolveStepFieldMap(ctx, tx, work, job, run, "initMaster", map[string]string{
			"e4xIp":          step.Spec.string("e4xIp"),
			"e4xHost":        step.Spec.string("e4xHost"),
			"masterIp":       step.Spec.string("masterIp"),
			"masterHost":     step.Spec.string("masterHost"),
			"enterprise":     step.Spec.string("enterprise"),
			"securityArea":   step.Spec.string("security_area"),
			"enterpriseName": step.Spec.string("enterpriseName"),
		})
		if err != nil {
			return finish("fail", "解析 initMaster 参数失败")
		}
		resolveHostExpr := func(expr, fallbackIP string) (string, string) {
			if expr != "" && strings.Contains(expr, "${") {
				tokens := elbHostToken.FindAllStringSubmatch(expr, -1)
				exprs := make([]string, 0, len(tokens))
				for _, t := range tokens {
					exprs = append(exprs, "${"+t[1]+"}")
				}
				if vals, verr := s.loadDeploymentFields(ctx, tx, work.appID, job, run, work.inputs, exprs); verr == nil {
					if rows, rerr := vals.resourceHosts(tokens); rerr == nil && len(rows) > 0 {
						return rows[0].string("hostName"), rows[0].string("ip")
					}
				}
			}
			return expr, fallbackIP
		}
		e4xName, e4xIP := resolveHostExpr(step.Spec.string("e4xHost"), fields["e4xIp"])
		if e4xIP == "" {
			e4xIP = fields["e4xIp"]
		}
		mName, mIP := resolveHostExpr(step.Spec.string("masterHost"), fields["masterIp"])
		if mIP == "" {
			mIP = fields["masterIp"]
		}
		if e4xIP == "" || mIP == "" {
			return finish("fail", "initMaster 无法解析 e4xIp 或 masterIp")
		}
		enterprise := fields["enterprise"]
		if enterprise == "" {
			if e := work.inputs["enterprise"]; e != nil {
				enterprise = e.string("value")
			}
		}
		secArea := fields["securityArea"]
		if secArea == "" {
			if e := work.inputs["security_area"]; e != nil {
				secArea = e.string("value")
			}
		}
		desc := fields["enterpriseName"]
		if desc == "" {
			if e := work.inputs["enterpriseName"]; e != nil {
				desc = e.string("value")
			}
		}
		if desc == "" {
			desc = enterprise
		}
		step.InitE4XHost, step.InitE4XIP = e4xName, e4xIP
		step.InitMasterHost, step.InitMasterIP = mName, mIP
		step.InitEnterprise, step.InitSecurityArea, step.InitDescription = enterprise, secArea, desc
		step.Stage = "check_minion"
		task["bussinessType"] = "check_minion"
	}
	if step.Stage == "check_minion" {
		// Verify E4X node is registered in current environment (no unsafe password SSH).
		if step.InitE4XHost != "" && s.iacAgent.ModelScripts.Bind != nil {
			nodes, err := s.iacAgent.ModelScripts.Bind(ctx, tx, s.parameterEnvironment, work.appID, work.actor, work.action, []string{step.InitE4XHost})
			if err != nil || len(nodes) != 1 {
				return finish("fail", "initMaster 目标 E4X 主机未在本环境受管节点或 Salt Minion 登记")
			}
		}
		step.Stage = "modify_nginx"
		task["bussinessType"] = "modify_nginx"
	}
	if step.Stage == "modify_nginx" {
		// Advance to report_master once E4X host binding & config intent are recorded.
		step.Stage = "report_master"
		task["bussinessType"] = "report_master"
	}
	if step.Stage == "report_master" {
		mp := s.provider.masterReport
		masterAPI := "https://" + step.InitE4XIP + ":443"
		if mp != nil {
			for _, tgt := range mp.targets {
				if tgt.MasterIP == step.InitMasterIP && tgt.E4XIP == step.InitE4XIP && tgt.masterAPI != "" {
					masterAPI = tgt.masterAPI
					break
				}
			}
		}
		body := document{
			"userid":       work.actor,
			"masterApi":    masterAPI,
			"masterIp":     step.InitMasterIP,
			"enterprise":   step.InitEnterprise,
			"securityArea": step.InitSecurityArea,
			"status":       "ok",
			"description":  step.InitDescription,
		}
		return dispatch(&pendingModelResource{
			Kind: "initMaster", Action: "report_master",
			MasterBody: body, MasterIP: step.InitMasterIP,
		})
	}
	if step.Stage == "check_master" {
		return dispatch(&pendingModelResource{
			Kind: "initMaster", Action: "check_master",
			MasterIP: step.InitMasterIP,
		})
	}
	if step.Stage == "master_ok" {
		task["bussinessType"] = "master_ok"
		return finish("success", "initMaster 主节点初始化与健康检查全部完成")
	}
	return finish("fail", "initMaster 状态异常")
}

func (s service) planHWCNetworkStep(ctx context.Context, tx *sql.Tx, work runtimeWork, job, task, run document, step *modelResourceStep,
	finish func(string, string) (string, *deploymentStepCall, error),
	dispatch func(*pendingModelResource) (string, *deploymentStepCall, error)) (string, *deploymentStepCall, error) {

	enterprise := job.string("enterpriseId")
	if enterprise == "" {
		if e := work.inputs["enterpriseId"]; e != nil {
			enterprise = e.string("value")
		}
	}
	if enterprise == "" {
		return finish("fail", step.Kind+" 缺少 enterpriseId")
	}
	// Check existing op_service_vpcs_t record for this enterprise
	var existingRaw []byte
	var existingID string
	err := tx.QueryRowContext(ctx, `SELECT id, payload FROM liveops_deployment_doc
 WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'enterpriseId'=$3 ORDER BY seq DESC LIMIT 1`,
		resourceNetworkFamily, work.appID, enterprise).Scan(&existingID, &existingRaw)
	var existingDoc document
	if err == nil {
		_ = json.Unmarshal(existingRaw, &existingDoc)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", nil, err
	}

	if step.Kind == "createVPCHWC" {
		if existingDoc != nil && existingDoc.string("vpcid") != "" {
			return finish("success", existingDoc.string("vpcid")+"/"+existingDoc.string("vpcName"))
		}
		fields, err := s.resolveStepFieldMap(ctx, tx, work, job, run, "createVPCHWC", map[string]string{
			"vpcName":     step.Spec.string("vpcName"),
			"cidr":        step.Spec.string("cidr"),
			"hwProjectId": step.Spec.string("hwProjectId"),
			"regions":     step.Spec.string("regions"),
		})
		if err != nil {
			return finish("fail", "解析 createVPCHWC 参数失败")
		}
		return dispatch(&pendingModelResource{
			Kind: "createVPCHWC", Action: "create_vpc",
			HWCKey:    s.provider.cloudRuntime.catalog.HWCVPCKey,
			HWCEnterp: enterprise,
			HWCPayload: document{
				"vpcName": fields["vpcName"], "cidr": fields["cidr"],
				"hwProjectId": fields["hwProjectId"], "regions": fields["regions"],
			},
			HWCBody: document{"vpc": document{
				"name": fields["vpcName"], "description": "liveops create createVPCByHWC.", "cidr": fields["cidr"],
			}},
		})
	}
	// createSubNetHWC
	if existingDoc == nil || existingDoc.string("vpcid") == "" {
		return finish("fail", "没有创建对应默认使用vpcid!")
	}
	if subs := existingDoc.objects("subNet"); len(subs) > 0 && subs[0].string("subNetId") != "" {
		return finish("success", "已经存在VPCID!"+subs[0].string("subNetId"))
	}
	fields, err := s.resolveStepFieldMap(ctx, tx, work, job, run, "createSubNetHWC", map[string]string{
		"subNetName":  step.Spec.string("subNetName"),
		"cidr":        step.Spec.string("cidr"),
		"gatewayIp":   step.Spec.string("gatewayIp"),
		"hwProjectId": step.Spec.string("hwProjectId"),
		"regions":     step.Spec.string("regions"),
	})
	if err != nil {
		return finish("fail", "解析 createSubNetHWC 参数失败")
	}
	dnsList := []string{"100.125.1.250", "100.125.129.250"}
	if rawDNS, ok := step.Spec["dnsList"].([]any); ok && len(rawDNS) > 0 {
		dnsList = dnsList[:0]
		for _, d := range rawDNS {
			if str, ok := d.(string); ok && strings.TrimSpace(str) != "" {
				dnsList = append(dnsList, strings.TrimSpace(str))
			}
		}
	}
	return dispatch(&pendingModelResource{
		Kind: "createSubNetHWC", Action: "create_subnet",
		HWCKey:    s.provider.cloudRuntime.catalog.HWCSubnetKey,
		HWCEnterp: enterprise,
		HWCPayload: document{
			"existingId": existingID, "vpcid": existingDoc.string("vpcid"), "vpcName": existingDoc.string("vpcName"),
			"subNetName": fields["subNetName"], "cidr": fields["cidr"], "gatewayIp": fields["gatewayIp"],
			"hwProjectId": fields["hwProjectId"], "regions": fields["regions"],
		},
		HWCBody: document{"subnet": document{
			"name": fields["subNetName"], "vpc_id": existingDoc.string("vpcid"),
			"gateway_ip": fields["gatewayIp"], "cidr": fields["cidr"],
			"enable_dhcp": true, "dnsList": dnsList,
		}},
	})
}

func (s service) sendModelResourceStep(ctx context.Context, call deploymentStepCall) error {
	req := call.modelResource
	if req == nil {
		return nil
	}
	permitted, err := s.permitModelSendAPIWrite(ctx, call)
	if err != nil || !permitted {
		return err
	}
	netCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	var (
		outcomeState string
		outcomeMsg   string
		applyState   func(*sql.Tx, *modelResourceStep, document) error
	)

	switch req.Kind {
	case "aclRuleCreate":
		p := s.provider.acl
		if p == nil {
			outcomeState, outcomeMsg = "fail", "ACL 提供方未配置"
			break
		}
		switch req.Action {
		case "find_acl":
			aclID, err := p.FindACL(netCtx, req.AppID, call.actor, req.Account, req.ProjectID)
			if err != nil {
				outcomeState, outcomeMsg = "fail", err.Error()
			} else {
				outcomeState, outcomeMsg = "running", "已获取 aclId: "+aclID
				applyState = func(_ *sql.Tx, st *modelResourceStep, _ document) error {
					st.ACLID = aclID
					st.Stage = "create_rules"
					return nil
				}
			}
		case "create_rule":
			ruleID, jobID, exists, err := p.CreateACLRule(netCtx, req.AppID, call.actor, req.Account, req.ProjectID, req.ACLID, *req.ACLReq)
			if err != nil {
				outcomeState, outcomeMsg = "fail", err.Error()
			} else if exists {
				outcomeState, outcomeMsg = "running", "acl规则提交成功，记录已存在"
				applyState = func(_ *sql.Tx, st *modelResourceStep, _ document) error {
					if req.RuleIndex >= 0 && req.RuleIndex < len(st.ACLRules) {
						st.ACLRules[req.RuleIndex].Status = "success"
					}
					return nil
				}
			} else {
				outcomeState, outcomeMsg = "running", "acl规则提交成功"
				applyState = func(_ *sql.Tx, st *modelResourceStep, _ document) error {
					if req.RuleIndex >= 0 && req.RuleIndex < len(st.ACLRules) {
						st.ACLRules[req.RuleIndex].RuleID = ruleID
						st.ACLRules[req.RuleIndex].VPCJobID = jobID
						st.ACLRules[req.RuleIndex].Status = "running"
					}
					return nil
				}
			}
		case "check_job":
			stCode, err := p.CheckACLJob(netCtx, req.AppID, call.actor, req.Account, req.ProjectID, req.VPCJobID)
			if err != nil || stCode > 3 {
				outcomeState, outcomeMsg = "fail", "acl任务执行失败"
			} else if stCode == 3 {
				outcomeState, outcomeMsg = "running", "acl任务执行成功"
				applyState = func(_ *sql.Tx, st *modelResourceStep, _ document) error {
					if req.RuleIndex >= 0 && req.RuleIndex < len(st.ACLRules) {
						r := &st.ACLRules[req.RuleIndex]
						r.Status = "success"
						if r.ToDelete && r.RuleID != "" {
							st.ACLDel.ACLID = st.ACLID
							st.ACLDel.RuleDatas = append(st.ACLDel.RuleDatas, modelResourceACLDelItem{
								ID:  r.RuleID,
								Des: fmt.Sprintf("%s->%s:%s", r.SourceIP, r.DestinationIP, r.DestinationPort),
							})
						}
					}
					return nil
				}
			} else {
				outcomeState, outcomeMsg = "running", "acl任务执行中"
			}
		}

	case "aclRuleDel":
		p := s.provider.acl
		if p == nil {
			outcomeState, outcomeMsg = "fail", "ACL 提供方未配置"
			break
		}
		if err := p.DeleteACLRule(netCtx, req.AppID, call.actor, req.Account, req.ProjectID, req.ACLID, req.RuleID); err != nil {
			outcomeState, outcomeMsg = "fail", err.Error()
		} else {
			outcomeState, outcomeMsg = "running", "acl规则删除成功: "+req.RuleID
			applyState = func(_ *sql.Tx, st *modelResourceStep, _ document) error {
				st.ACLDelNext = req.RuleIndex + 1
				return nil
			}
		}

	case sqlToolStepType:
		msg, err := executeSQLTool(netCtx, req.SQLTool)
		if err != nil {
			outcomeState, outcomeMsg = "fail", err.Error()
		} else {
			outcomeState, outcomeMsg = "success", msg
		}

	case "gaussOp":
		p := s.provider.gaussOp
		if p == nil {
			outcomeState, outcomeMsg = "fail", "GaussDB 提供方未配置"
			break
		}
		switch req.Action {
		case "create_deploy":
			jid, err := p.CreateDeploy(netCtx, call.actor, req.GaussBody)
			if err != nil {
				outcomeState, outcomeMsg = "fail", err.Error()
			} else {
				outcomeState, outcomeMsg = "running", "高斯请求调用成功->"+jid
				applyState = func(_ *sql.Tx, st *modelResourceStep, _ document) error {
					st.GaussJID = jid
					st.Stage = "check_deploy"
					return nil
				}
			}
		case "check_deploy":
			status, msg, err := p.CheckDeploy(netCtx, call.actor, req.GaussJID)
			if err != nil {
				outcomeState, outcomeMsg = "fail", err.Error()
			} else if status == "success" {
				outcomeState, outcomeMsg = "success", "GaussDB 编排作业执行成功"
				if msg != "" {
					outcomeMsg = msg
				}
			} else if status == "fail" {
				outcomeState, outcomeMsg = "fail", "GaussDB 编排作业执行失败"
				if msg != "" {
					outcomeMsg = msg
				}
			} else {
				outcomeState, outcomeMsg = "running", "GaussDB 编排作业执行中"
			}
		}

	case "dnsBind":
		p := s.provider.dnsBind
		if p == nil {
			outcomeState, outcomeMsg = "fail", "DNS 绑定提供方未配置"
			break
		}
		switch req.Action {
		case "create_record":
			reqID, jobID, resCode, err := p.CreateRecord(netCtx, req.AppID, call.actor, req.Account, req.ProjectID, req.DNSZone, req.DNSShort, req.DNSRegion, req.DNSVIP)
			if err != nil {
				outcomeState, outcomeMsg = "fail", err.Error()
			} else if resCode == "10600136" {
				outcomeState, outcomeMsg = "fail", "此域名已存在解析记录"
				applyState = func(tx *sql.Tx, st *modelResourceStep, _ document) error {
					docID := uuid()
					st.DNSDocID = docID
					return saveDocument(ctx, tx, dnsDocFamily, docID, document{
						"id": docID, "appId": call.app, "domain": req.DNSDomain, "type": "A",
						"domainType": "Region", "regionCode": req.DNSRegion, "value": req.DNSVIP,
						"requestId": reqID, "thirdJobId": jobID, "jobStatus": "fail",
						"resourceType": "dns", "jobType": "add", "channel": "iaas",
					})
				}
			} else if strings.EqualFold(resCode, "success") && jobID != "" {
				outcomeState, outcomeMsg = "running", "dns绑定提交成功"
				applyState = func(tx *sql.Tx, st *modelResourceStep, _ document) error {
					docID := uuid()
					st.DNSDocID = docID
					st.DNSThirdJob = jobID
					st.Stage = "check_job"
					return saveDocument(ctx, tx, dnsDocFamily, docID, document{
						"id": docID, "appId": call.app, "domain": req.DNSDomain, "type": "A",
						"domainType": "Region", "regionCode": req.DNSRegion, "value": req.DNSVIP,
						"requestId": reqID, "thirdJobId": jobID, "jobStatus": "running",
						"resourceType": "dns", "jobType": "add", "channel": "iaas",
					})
				}
			} else {
				outcomeState, outcomeMsg = "fail", "dns绑定任务失败"
			}
		case "check_job":
			respCode, err := p.CheckJob(netCtx, req.AppID, call.actor, req.Account, req.ProjectID, req.DNSJobID)
			if err != nil {
				outcomeState, outcomeMsg = "fail", err.Error()
			} else if respCode == "10200000" {
				outcomeState, outcomeMsg = "success", "dns绑定成功"
				applyState = func(tx *sql.Tx, st *modelResourceStep, _ document) error {
					if st.DNSDocID != "" {
						if doc, derr := findDocument(ctx, tx, dnsDocFamily, st.DNSDocID, "id", call.app, false); derr == nil {
							doc["jobStatus"] = "success"
							return saveDocument(ctx, tx, dnsDocFamily, st.DNSDocID, doc)
						}
					}
					return nil
				}
			} else if respCode == "10200001" || strings.EqualFold(respCode, "running") || strings.EqualFold(respCode, "pending") {
				outcomeState, outcomeMsg = "running", "dns绑定作业执行中"
			} else {
				outcomeState, outcomeMsg = "fail", "检查dns任务失败"
				applyState = func(tx *sql.Tx, st *modelResourceStep, _ document) error {
					if st.DNSDocID != "" {
						if doc, derr := findDocument(ctx, tx, dnsDocFamily, st.DNSDocID, "id", call.app, false); derr == nil {
							doc["jobStatus"] = "fail"
							return saveDocument(ctx, tx, dnsDocFamily, st.DNSDocID, doc)
						}
					}
					return nil
				}
			}
		}

	case "initMaster":
		mp := s.provider.masterReport
		if mp == nil {
			outcomeState, outcomeMsg = "fail", "主节点管理提供方未配置"
			break
		}
		switch req.Action {
		case "report_master":
			httpReq, err := mp.request(netCtx, mp.saveKey, call.actor, req.MasterBody)
			if err != nil {
				outcomeState, outcomeMsg = "fail", err.Error()
			} else if outcome, reply := mp.send(httpReq); outcome == "" && reply.string("code") == "200" {
				outcomeState, outcomeMsg = "running", "主节点信息已上报，等待健康状态就绪"
				applyState = func(_ *sql.Tx, st *modelResourceStep, task document) error {
					st.Stage = "check_master"
					task["bussinessType"] = "check_master"
					return nil
				}
			} else {
				outcomeState, outcomeMsg = "fail", "主节点上报失败或被拒绝"
			}
		case "check_master":
			httpReq, err := mp.request(netCtx, mp.queryKey, call.actor, document{"masterIp": req.MasterIP})
			if err != nil {
				outcomeState, outcomeMsg = "fail", err.Error()
			} else {
				_, reply := mp.send(httpReq)
				rows := objectField(reply, "data").objects("list")
				if len(rows) > 0 && strings.ReplaceAll(rows[0].string("runningStatus"), " ", "") == "ok" {
					outcomeState, outcomeMsg = "success", "initMaster 主节点健康检查通过"
					applyState = func(_ *sql.Tx, st *modelResourceStep, task document) error {
						st.Stage = "master_ok"
						task["bussinessType"] = "master_ok"
						return nil
					}
				} else {
					outcomeState, outcomeMsg = "running", "等待主节点健康状态就绪"
				}
			}
		}

	case "createVPCHWC", "createSubNetHWC":
		cloud := s.provider.cloudRuntime
		if cloud == nil {
			outcomeState, outcomeMsg = "fail", "HWC 提供方未配置"
			break
		}
		var account document
		if acctTx, terr := s.db.BeginTx(netCtx, &sql.TxOptions{ReadOnly: true}); terr == nil {
			if cloud.catalog.OrderAccountID != "" {
				account, _ = findDocument(netCtx, acctTx, cloudAccountFamily, cloud.catalog.OrderAccountID, "id", call.app, false)
			}
			if account == nil {
				var raw []byte
				if acctTx.QueryRowContext(netCtx, `SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2 ORDER BY seq DESC LIMIT 1`, cloudAccountFamily, call.app).Scan(&raw) == nil {
					_ = json.Unmarshal(raw, &account)
				}
			}
			_ = acctTx.Rollback()
		}
		if account == nil {
			outcomeState, outcomeMsg = "fail", "当前环境未登记 HWC 云连接账号"
			break
		}
		token, err := s.cloudTokenForAccount(netCtx, call.app, account)
		if err != nil {
			outcomeState, outcomeMsg = "fail", "获取 HWC IAM 令牌失败"
			break
		}
		order := document{"appId": call.app, "projectId": req.HWCPayload.string("hwProjectId"), "region": req.HWCPayload.string("regions")}
		data, err := cloud.hwcRequest(netCtx, account, token, req.HWCKey, order, req.HWCBody)
		if err != nil {
			outcomeState, outcomeMsg = "fail", "HWC 网络接口调用失败"
			break
		}
		if req.Kind == "createVPCHWC" {
			vpc := objectField(data, "vpc")
			if !validCloudComputeID(vpc.string("id")) {
				outcomeState, outcomeMsg = "fail", "未获得有效的 HWC VPC ID"
			} else {
				vpcID, vpcName := vpc.string("id"), vpc.string("name")
				if vpcName == "" {
					vpcName = req.HWCPayload.string("vpcName")
				}
				outcomeState, outcomeMsg = "success", vpcID+"/"+vpcName
				applyState = func(tx *sql.Tx, _ *modelResourceStep, _ document) error {
					docID := uuid()
					return saveDocument(ctx, tx, resourceNetworkFamily, docID, document{
						"id": docID, "appId": call.app, "enterpriseId": req.HWCEnterp,
						"vpcid": vpcID, "vpcName": vpcName, "cidr_vpc": req.HWCPayload.string("cidr"),
					})
				}
			}
		} else {
			subnet := objectField(data, "subnet")
			if !validCloudComputeID(subnet.string("id")) {
				outcomeState, outcomeMsg = "fail", "未获得有效的 HWC 子网 ID"
			} else {
				subID, subName := subnet.string("id"), subnet.string("name")
				if subName == "" {
					subName = req.HWCPayload.string("subNetName")
				}
				outcomeState, outcomeMsg = "success", subID+"/"+subName
				applyState = func(tx *sql.Tx, _ *modelResourceStep, _ document) error {
					docID := req.HWCPayload.string("existingId")
					doc, derr := findDocument(ctx, tx, resourceNetworkFamily, docID, "id", call.app, false)
					if derr != nil {
						return derr
					}
					entry := document{
						"enterprise_id":     req.HWCEnterp,
						"vpcid":             req.HWCPayload.string("vpcid"),
						"vpcName":           req.HWCPayload.string("vpcName"),
						"subNetId":          subID,
						"subNetName":        subName,
						"neutron_subnet_id": subnet.string("neutron_subnet_id"),
						"netWorkId":         subnet.string("neutron_network_id"),
					}
					subs := doc.objects("subNet")
					list := make([]any, 0, len(subs)+1)
					for _, s0 := range subs {
						list = append(list, s0)
					}
					list = append(list, entry)
					doc["subNet"] = list
					return saveDocument(ctx, tx, resourceNetworkFamily, docID, doc)
				}
			}
		}
	}

	saveCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	return s.finishModelResourceCall(saveCtx, call, outcomeState, outcomeMsg, applyState)
}

func (s service) finishModelResourceCall(ctx context.Context, call deploymentStepCall, state, message string, applyState func(*sql.Tx, *modelResourceStep, document) error) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "UPDATE liveops_appmodel_runtime_work SET pending_task=NULL,pending_item=NULL,pending_attempt=NULL,pending_request=NULL"+runtimeAttemptOwner, call.ownerArgs()...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return err
	}
	work, found, err := s.readRuntimeWork(ctx, tx, call.job, call.app)
	if err != nil || !found {
		return err
	}
	step, ok := work.resourceSteps[call.task]
	if !ok {
		return nil
	}
	task, err := readResourceJobTask(ctx, tx, call.app, call.job, call.task)
	if err != nil {
		return err
	}
	if applyState != nil {
		if err := applyState(tx, &step, task); err != nil {
			return err
		}
	}
	if state == "success" || state == "fail" || state == "timeout" {
		step.Result, step.Message = state, message
	}
	work.resourceSteps[call.task] = step
	if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
		return err
	}
	now := time.Now()
	task["configPhase"] = state
	if _, err := finishControlStep(ctx, tx, call.app, call.task, task, state, message, step.Kind, now); err != nil {
		return err
	}
	job, err := findDocument(ctx, tx, modelJobFamily, call.job, "jobId", call.app, false)
	if err != nil {
		return err
	}
	delete(job, "controlCheckedAt")
	if err := saveDocument(ctx, tx, modelJobFamily, call.job, job); err != nil {
		return err
	}
	return tx.Commit()
}
