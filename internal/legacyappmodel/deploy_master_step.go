package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"unicode/utf16"
)

const elbOnlyBindingPrefix = "elb-create:"
const masterOnlyBindingPrefix = "master-report:"
const masterReportPlugin = "local-master-report"

// DeployFunctions.resolveFn handles these six names over the complete legacy
// execution body, including script. Their values cannot be inferred locally.
var masterDeploymentFunction = regexp.MustCompile(`\{Fn::(?:envVal|randomPass|randomEcsPwd|randomGaussPwd|randomRedisPwd|getToken)(?:\((?:\w+(?:,\w+)?)?\))?\}`)

// The released DTO used an unescaped dot as its separator. Saving a template
// preserves that validation. The eventual target must be an exact registered IPv4.
var masterTemplateAddress = regexp.MustCompile(`^(?:[1-9]|[1-9]\d|1\d{2}|2[0-4]\d|25[0-5])(?:.(?:\d|[1-9]\d|1\d{2}|2[0-4]\d|25[0-5])){3}$`)

func validateMasterReportStep(step document) error {
	for _, field := range []string{"masterIp", "e4xIp", "enterprise", "script"} {
		value, ok := step[field].(string)
		if !ok || strings.TrimSpace(value) == "" {
			return modelError(field + "不能为空")
		}
		if controlVariable.FindString(value) == value {
			continue
		}
		switch field {
		case "masterIp", "e4xIp":
			if !masterTemplateAddress.MatchString(value) {
				return modelError(field + "格式校验失败")
			}
		case "enterprise":
			if !masterReportEnterprise.MatchString(value) {
				return modelError("企业ID格式校验失败")
			}
		case "script":
			if len(utf16.Encode([]rune(value))) > 5000 {
				return modelError("脚本命令长度不能大于5000")
			}
		}
	}
	return nil
}

func isMasterOnlyBinding(binding string) bool {
	return strings.HasPrefix(binding, masterOnlyBindingPrefix)
}

func (s service) deploymentBindingAvailable(app string, work runtimeWork) bool {
	if work.ecsBinding != "" && (work.ecsBinding != s.provider.ECSBinding(app) || s.parameterApp != app) {
		return false
	}
	if strings.HasPrefix(work.binding, ecsOnlyPrefix) {
		return work.ecsBinding != "" && work.binding == ecsOnlyPrefix+work.ecsBinding
	}
	if work.eksBinding != "" && (work.eksBinding != s.provider.EKSBinding(app) || s.parameterApp != app) {
		return false
	}
	if strings.HasPrefix(work.binding, eksOnlyPrefix) {
		return work.eksBinding != "" && work.binding == eksOnlyPrefix+work.eksBinding
	}
	if work.componentBinding != "" && (s.provider.ComponentBinding(app) != work.componentBinding || app != s.parameterApp) {
		return false
	}
	if strings.HasPrefix(work.binding, componentOnlyPrefix) {
		return work.componentBinding != "" && work.binding == componentOnlyPrefix+work.componentBinding
	}
	if work.ecrBinding != "" && (work.ecrBinding != s.provider.ECRBinding(app) || app != s.parameterApp) {
		return false
	}
	if strings.HasPrefix(work.binding, ecrOnlyBindingPrefix) {
		return work.ecrBinding != "" && work.binding == ecrOnlyBindingPrefix+work.ecrBinding
	}
	if work.updateConfigBinding != "" && work.updateConfigBinding != modelUpdateConfigBinding(s.parameterEnvironment, app) {
		return false
	}
	if strings.HasPrefix(work.binding, modelUpdateConfigPrefix) {
		return work.updateConfigBinding != "" && work.binding == work.updateConfigBinding
	}
	if work.fileBinding != "" && (work.fileBinding != modelFileBinding(s.parameterEnvironment, app) || !s.modelFileTransportReady()) {
		return false
	}
	if strings.HasPrefix(work.binding, modelFilePrefix) {
		return work.fileBinding != "" && work.fileBinding == work.binding
	}
	if work.scriptBinding != "" && (work.scriptBinding != modelScriptBinding(s.parameterEnvironment, app) || !s.modelScriptTransportReady()) {
		return false
	}
	if strings.HasPrefix(work.binding, modelScriptPrefix) {
		return work.scriptBinding != "" && work.scriptBinding == work.binding
	}
	if work.apiBinding != "" && (work.apiBinding != modelSendAPIBinding(s.parameterEnvironment, app) || len(s.iacAgent.SendAPIRules) == 0) {
		return false
	}
	if strings.HasPrefix(work.binding, modelSendAPIPrefix) {
		return work.apiBinding != "" && work.apiBinding == work.binding
	}
	if !s.modelResourceBindingsAvailable(app, work) {
		return false
	}
	if strings.HasPrefix(work.binding, modelResourcePrefix) {
		return work.resourceBinding != "" && work.resourceBinding == work.binding
	}
	if work.catalogBinding != "" && work.catalogBinding != s.catalogBindingFor(app) {
		return false
	}
	if strings.HasPrefix(work.binding, catalogBindingPrefix) {
		return work.catalogBinding != "" && work.binding == work.catalogBinding
	}
	if work.xacBinding != "" && work.xacBinding != s.provider.XACBinding(app) {
		return false
	}
	if strings.HasPrefix(work.binding, xacOnlyBindingPrefix) {
		return work.xacBinding != "" && work.binding == xacOnlyBindingPrefix+work.xacBinding
	}
	if work.basementBinding != "" && (s.iacInstallMinion.Basement.Admit == nil || work.basementBinding != modelBasementBinding(s.parameterEnvironment, app)) {
		return false
	}
	if strings.HasPrefix(work.binding, modelBasementPrefix) {
		return work.binding == work.basementBinding
	}
	if work.minionBinding != "" && (s.iacInstallMinion.AdmitModel == nil || work.minionBinding != modelInstallBinding(s.parameterEnvironment, app)) {
		return false
	}
	if strings.HasPrefix(work.binding, modelInstallPrefix) {
		return work.binding == work.minionBinding
	}
	if strings.HasPrefix(work.binding, csbLocalAppPrefix) {
		return work.binding == csbLocalAppPrefix+resourceNetworkID(s.parameterEnvironment, app)
	}
	if work.modelEC2Binding != "" {
		if _, ok := s.modelEC2Cloud(app, work.modelEC2Binding); !ok {
			return false
		}
	}
	if work.elbCreateBinding != "" && !s.currentELBCreateBinding(app, work.elbCreateBinding) {
		return false
	}
	if work.stackBinding != "" && !s.provider.currentStackBinding(app, work.stackBinding) {
		return false
	}
	if work.masterBinding != "" && s.provider.MasterReportBinding(app) != work.masterBinding {
		return false
	}
	if strings.HasPrefix(work.binding, modelEC2OnlyPrefix) {
		return work.modelEC2Binding != "" && work.binding == modelEC2OnlyPrefix+work.modelEC2Binding
	}
	if strings.HasPrefix(work.binding, elbOnlyBindingPrefix) {
		return work.elbCreateBinding != "" && work.binding == elbOnlyBindingPrefix+work.elbCreateBinding
	}
	if isMasterOnlyBinding(work.binding) {
		return work.masterBinding != "" && work.binding == masterOnlyBindingPrefix+work.masterBinding
	}
	if strings.HasPrefix(work.binding, csbOnlyBindingPrefix) {
		return work.stackBinding != "" && work.binding == csbOnlyBindingPrefix+work.stackBinding
	}
	return s.parameterBindingAvailable(app, work.binding)
}

func (s service) canReportMaster(ctx context.Context, tx *sql.Tx, actor, action string) (bool, error) {
	if s.authorizeMasterReport == nil || actor == "" || action == "" {
		return false, nil
	}
	return s.authorizeMasterReport(ctx, tx, actor, action)
}

func deploymentMasterSpec(step document) (MasterReportInput, error) {
	fields := []string{"masterIp", "e4xIp", "enterprise", "script"}
	for _, field := range fields {
		v, ok := step[field].(string)
		if !ok || strings.TrimSpace(v) == "" || len(utf16.Encode([]rune(v))) > 5000 {
			return MasterReportInput{}, modelError("主节点登记缺少有效的 " + field)
		}
		if masterDeploymentFunction.MatchString(v) {
			return MasterReportInput{}, modelError("主节点登记步骤中的 " + field + " 需要现场函数展开")
		}
	}
	return MasterReportInput{MasterIP: step.string("masterIp"), E4XIP: step.string("e4xIp"), Enterprise: step.string("enterprise"), Script: step.string("script")}, nil
}

// ReportMasterService expands its normal fields before constructing the save
// request. The script itself is compared literally to the registered script.
func inHasMasterReferences(in MasterReportInput) bool {
	return controlVariable.MatchString(in.MasterIP) || controlVariable.MatchString(in.E4XIP) || controlVariable.MatchString(in.Enterprise)
}

func (s service) resolveMasterReport(ctx context.Context, tx *sql.Tx, app string, job, run document, in MasterReportInput, work runtimeWork) (MasterReportInput, error) {
	if !inHasMasterReferences(in) {
		return in, s.provider.PrepareMasterReport(app, work.masterBinding, in)
	}
	fields := []*string{&in.MasterIP, &in.E4XIP, &in.Enterprise}
	if err := s.resolveDeploymentFields(ctx, tx, app, job, run, work.inputs, fields, 5000); err != nil {
		return in, err
	}
	if err := s.provider.PrepareMasterReport(app, work.masterBinding, in); err != nil {
		return in, modelError("主节点登记参数与本环境目标不一致")
	}
	return in, nil
}

func masterSpecError(err error) bool {
	var invalid modelError
	return errors.As(err, &invalid) || errors.Is(err, errMasterReportTarget)
}
