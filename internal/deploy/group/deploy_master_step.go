package group

import (
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/install"
	"hiops/internal/deploy/modelfile"
	"hiops/internal/deploy/runconfig"
	"hiops/internal/deploy/stack"
	"hiops/internal/deploy/step"
	"strings"
)

func (s Service) deploymentBindingAvailable(app string, work runconfig.RuntimeWork) bool {
	if work.UpdateConfigBinding != "" && work.UpdateConfigBinding != step.ModelUpdateConfigBinding(s.ParameterEnvironment, app) {
		return false
	}
	if strings.HasPrefix(work.Binding, contract.ModelUpdateConfigPrefix) {
		return work.UpdateConfigBinding != "" && work.Binding == work.UpdateConfigBinding
	}
	if work.FileBinding != "" && (work.FileBinding != modelfile.ModelFileBinding(s.ParameterEnvironment, app) || !modelfile.New(s.Service).ModelFileTransportReady()) {
		return false
	}
	if strings.HasPrefix(work.Binding, contract.ModelFilePrefix) {
		return work.FileBinding != "" && work.FileBinding == work.Binding
	}
	if work.ScriptBinding != "" && (work.ScriptBinding != step.ModelScriptBinding(s.ParameterEnvironment, app) || !step.New(s.Service).ModelScriptTransportReady()) {
		return false
	}
	if strings.HasPrefix(work.Binding, contract.ModelScriptPrefix) {
		return work.ScriptBinding != "" && work.ScriptBinding == work.Binding
	}
	if work.APIBinding != "" && work.APIBinding != step.ModelSendAPIBinding(s.ParameterEnvironment, app) {
		return false
	}
	if strings.HasPrefix(work.Binding, contract.ModelSendAPIPrefix) {
		return work.APIBinding != "" && work.APIBinding == work.Binding
	}
	if !step.New(s.Service).ModelResourceBindingsAvailable(app, work) {
		return false
	}
	if strings.HasPrefix(work.Binding, contract.ModelResourcePrefix) {
		return work.ResourceBinding != "" && work.ResourceBinding == work.Binding
	}
	if work.CatalogBinding != "" && work.CatalogBinding != stack.New(s.Service).CatalogBindingFor(app) {
		return false
	}
	if strings.HasPrefix(work.Binding, contract.CatalogBindingPrefix) {
		return work.CatalogBinding != "" && work.Binding == work.CatalogBinding
	}
	if work.MinionBinding != "" && (s.IACInstallMinion.AdmitModel == nil || work.MinionBinding != install.ModelInstallBinding(s.ParameterEnvironment, app)) {
		return false
	}
	if strings.HasPrefix(work.Binding, contract.ModelInstallPrefix) {
		return work.Binding == work.MinionBinding
	}
	return runconfig.New(s.Service).ParameterBindingAvailable(app, work.Binding)
}
