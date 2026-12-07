package legacyappmodel

import "strings"

func (s service) deploymentBindingAvailable(app string, work runtimeWork) bool {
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
	if work.minionBinding != "" && (s.iacInstallMinion.AdmitModel == nil || work.minionBinding != modelInstallBinding(s.parameterEnvironment, app)) {
		return false
	}
	if strings.HasPrefix(work.binding, modelInstallPrefix) {
		return work.binding == work.minionBinding
	}
	return s.parameterBindingAvailable(app, work.binding)
}
