package app

import (
	"net/http"
	"strings"

	auditpkg "hiops/internal/audit"
	"hiops/internal/cmdb"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/configcenter"
	"hiops/internal/delivery"
	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/engineering"
	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/specification"
	"hiops/internal/delivery/wire"
	"hiops/internal/deploy"
	"hiops/internal/deploy/contract"
	"hiops/internal/gateway"
	"hiops/internal/httpx"
	"hiops/internal/iam/menu"
	"hiops/internal/iam/perm"
	"hiops/internal/node/salt"
	"hiops/internal/node/saltjob"
	"hiops/internal/ops"
	"hiops/internal/software"
	"hiops/internal/upgrade"
)

const (
	legacyEngAPI          = httpx.LegacyPrefix + "/model/api/deploy/project/allnew"
	legacyEngServiceAPI   = httpx.LegacyPrefix + "/model/api/deploy/project/service"
	legacyBasicOpsPrefix  = httpx.LegacyPrefix + "/foundation/api/basicom"
	legacyFileCommandPath = httpx.LegacyPrefix + "/opsFile/api/fileManager/execCommand"
	legacyConnCheckPath   = httpx.LegacyPrefix + "/foundation/api/test/connection"
	legacyManualUpload    = wire.FoundationAPI + "file/upLoadFileToS3"
)

func envWriteSpec(method, pattern, permission string) httpx.RouteSpec {
	return httpx.RouteSpec{
		Method:          method,
		Pattern:         pattern,
		Permission:      permission,
		Scope:           httpx.ScopeEnvironment,
		LegacyActiveEnv: true,
	}
}

func envWriteAnySpec(method, pattern string, anyOf ...string) httpx.RouteSpec {
	return httpx.RouteSpec{
		Method:          method,
		Pattern:         pattern,
		AnyOf:           anyOf,
		Scope:           httpx.ScopeEnvironment,
		LegacyActiveEnv: true,
	}
}

func platformWriteSpec(method, pattern, permission string) httpx.RouteSpec {
	return httpx.RouteSpec{
		Method:     method,
		Pattern:    pattern,
		Permission: permission,
		Scope:      httpx.ScopePlatform,
	}
}

func resourceWriteSpec(method, pattern, permission string) httpx.RouteSpec {
	return httpx.RouteSpec{
		Method:          method,
		Pattern:         pattern,
		Permission:      permission,
		Scope:           httpx.ScopeResource,
		LegacyActiveEnv: true,
	}
}

// buildLegacyWriteRouteSpecs declares the complete permission mapping for every legacy write
// route mounted on the legacy mux (P5-01 / 2026-12-09 评审第四节第 8 条).
// Any legacy write route not listed here (and not in legacyReadOnlyPOSTPaths) is rejected
// with 403 fail-closed at runtime and fails the route-guard test.
func buildLegacyWriteRouteSpecs() []httpx.RouteSpec {
	specs := []httpx.RouteSpec{
		// 1. Platform / System legacy portal routes
		platformWriteSpec("POST", upgrade.InstallationAPI+"/start", perm.PermSystemUpgradeExecute),
		platformWriteSpec("POST", upgrade.InstallationAPI+"/manualConfirm", perm.PermSystemUpgradeExecute),
		platformWriteSpec("POST", upgrade.InstallationAPI+"/retry/{projectId}", perm.PermSystemUpgradeExecute),
		platformWriteSpec("DELETE", upgrade.InstallationAPI+"/clear/{projectId}", perm.PermSystemUpgradeExecute),

		platformWriteSpec("POST", menu.MenuPrefix, perm.PermSystemMenuWrite),
		platformWriteSpec("PUT", menu.MenuPrefix, perm.PermSystemMenuWrite),
		platformWriteSpec("DELETE", menu.MenuPrefix, perm.PermSystemMenuWrite),

		platformWriteSpec("POST", accountDirectoryPath, perm.PermSystemUserWrite),
		platformWriteSpec("PUT", accountDirectoryPath, perm.PermSystemUserWrite),
		platformWriteSpec("DELETE", accountDirectoryPath, perm.PermSystemUserWrite),

		{Method: "PUT", Pattern: originalSystem + "/login", Scope: httpx.ScopeAuthenticated},
		{Method: "DELETE", Pattern: originalSystem + "/login", Scope: httpx.ScopeAuthenticated},
		{Method: "POST", Pattern: auditpkg.OperationLogPath + "/add", Scope: httpx.ScopeAuthenticated},

		// 2. Legacy IAM access policies (environment policy write or platform environment write)
		{Method: "POST", Pattern: originalSystem + "/rolesmanager", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},
		{Method: "PUT", Pattern: originalSystem + "/rolesmanager", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},
		{Method: "DELETE", Pattern: originalSystem + "/rolesmanager", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},
		{Method: "POST", Pattern: originalSystem + "/permmanager", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},
		{Method: "PUT", Pattern: originalSystem + "/permmanager", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},
		{Method: "DELETE", Pattern: originalSystem + "/permmanager", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},
		{Method: "POST", Pattern: originalSystem + "/userrolemanager", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},
		{Method: "PUT", Pattern: originalSystem + "/userrolemanager", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},
		{Method: "DELETE", Pattern: originalSystem + "/userrolemanager", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},
		{Method: "POST", Pattern: originalSystem + "/rolepermmanager/updatePermListForRole", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},
		{Method: "POST", Pattern: originalSystem + "/authManager/add", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},
		{Method: "POST", Pattern: originalSystem + "/authManager/edit", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},
		{Method: "DELETE", Pattern: originalSystem + "/authManager/delete", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},
		{Method: "DELETE", Pattern: originalSystem + "/authManager/deleteApi", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},
		{Method: "POST", Pattern: originalSystem + "/projectAuth", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},
		{Method: "PUT", Pattern: originalSystem + "/projectAuth", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},
		{Method: "DELETE", Pattern: originalSystem + "/projectAuth", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},
		{Method: "POST", Pattern: originalSystem + "/projectAuth/save", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},
		{Method: "DELETE", Pattern: originalSystem + "/projectAuth/{id}", Permission: perm.PermEnvPolicyWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, LegacyActiveEnv: true},

		// 3. System config files, dictionaries, and Salt master/bindings/file-rules
		envWriteSpec("POST", configcenter.DictionaryPath, perm.PermConfigDictionaryWrite),
		envWriteSpec("PUT", configcenter.DictionaryPath, perm.PermConfigDictionaryWrite),
		envWriteSpec("DELETE", configcenter.DictionaryPath, perm.PermConfigDictionaryWrite),
		envWriteSpec("POST", configcenter.ConfigPrefix+"manAppConfig", perm.PermConfigFileWrite),
		envWriteSpec("POST", configcenter.ConfigPrefix+"delAppConfig", perm.PermConfigFileWrite),
		envWriteSpec("POST", configcenter.SecretPath, perm.PermConfigFileWrite),
		envWriteSpec("POST", configcenter.CreditPath, perm.PermConfigFileWrite),

		envWriteSpec("POST", salt.MasterConfigPath+"/saveSaltMaster", perm.PermNodeSaltWrite),
		envWriteSpec("POST", salt.MasterConfigPath+"/scanMaster", perm.PermNodeSaltWrite),
		envWriteSpec("PUT", salt.MasterConfigPath+"/edit", perm.PermNodeSaltWrite),
		envWriteSpec("DELETE", salt.MasterConfigPath, perm.PermNodeSaltWrite),
		envWriteSpec("PUT", salt.SaltMinionBindingPath, perm.PermNodeSaltWrite),
		envWriteSpec("DELETE", salt.SaltMinionBindingPath, perm.PermNodeSaltWrite),
		envWriteSpec("PUT", salt.SaltMinionFilesPath, perm.PermNodeSaltWrite),
		envWriteSpec("DELETE", salt.SaltMinionFilesPath, perm.PermNodeSaltWrite),

		// 4. Legacy node/Salt compat and basic operations
		envWriteSpec("POST", saltjob.OriginalSaltAPI+"/login", perm.PermNodeInspectExecute),
		envWriteSpec("POST", saltjob.OriginalSaltAPI, perm.PermNodeInspectExecute),
		envWriteSpec("POST", legacyFileCommandPath, perm.PermOpsDispatchExecute),
		envWriteSpec("POST", legacyConnCheckPath, perm.PermNodeAgentRead),
		envWriteSpec("POST", legacyBasicOpsPrefix+"/script", perm.PermOpsScriptWrite),
		envWriteSpec("PUT", legacyBasicOpsPrefix+"/script", perm.PermOpsScriptWrite),
		envWriteSpec("DELETE", legacyBasicOpsPrefix+"/script", perm.PermOpsScriptWrite),
		envWriteSpec("POST", legacyBasicOpsPrefix+"/sendfile/start", perm.PermOpsDispatchExecute),
		envWriteSpec("POST", legacyBasicOpsPrefix+"/pushfile/start", perm.PermOpsCollectExecute),
		envWriteSpec("POST", legacyBasicOpsPrefix+"/runscript/start", perm.PermOpsCommandExecute),

		// 5. Delivery projects, engineering runs, services, parameters, catalog, rules, kitting
		envWriteSpec("POST", wire.Prefix, perm.PermDeliveryProjectWrite),
		envWriteSpec("PUT", wire.Prefix, perm.PermDeliveryProjectWrite),
		envWriteSpec("DELETE", wire.Prefix, perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", wire.Prefix+"/import", perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", wire.Prefix+"/import/"+httpx.LegacyStoreType, perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", wire.Prefix+"/update/stage/status", perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", wire.Prefix+"/progress/preparation", perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", wire.Prefix+"/progress/preparation/globalparam/from", perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", wire.Prefix+"/progress/preparation/globalparam/to", perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", wire.Prefix+"/progress/deploy", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", wire.Prefix+"/progress/check", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", wire.Prefix+"/progress/cancel", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", wire.Prefix+"/progress/success", perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", wire.Prefix+"/progress/fail", perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", delivery.ServicePrefix+"/init", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", delivery.ServicePrefix+"/cancel", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", delivery.ServicePrefix+"/suspend", perm.PermDeliveryProjectExecute),

		envWriteSpec("POST", legacyEngAPI+"/skip/deploy/stop", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", legacyEngAPI+"/cancel/single", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", legacyEngAPI+"/cancel/batch", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", legacyEngAPI+"/start/deploy/single", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", legacyEngAPI+"/start/deploy/batch", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", legacyEngAPI+"/start/start/single", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", legacyEngAPI+"/start/start/batch", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", legacyEngAPI+"/start/test/single", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", legacyEngAPI+"/start/test/batch", perm.PermDeliveryProjectExecute),

		envWriteSpec("POST", legacyEngServiceAPI+"/retry", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", legacyEngServiceAPI+"/retry/batch", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", legacyEngServiceAPI+"/dialingstart", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", legacyEngServiceAPI+"/dialingtest", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", legacyEngServiceAPI+"/dialingtest/all", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", legacyEngServiceAPI+"/goon", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", legacyEngServiceAPI+"/start", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", legacyEngServiceAPI+"/schedule", perm.PermDeliveryProjectExecute),

		envWriteSpec("POST", engineering.EngineeringTemplatePrefix+"/import/"+httpx.LegacyStoreType, perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", engineering.EngineeringTemplatePrefix+"/import/"+httpx.LegacyStoreType+"/async", perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", engineering.EngineeringTemplatePrefix+"/validate/async", perm.PermDeliveryProjectWrite),

		envWriteSpec("POST", preparation.ConfigPrefix, perm.PermConfigDictionaryWrite),
		envWriteSpec("PUT", preparation.ConfigPrefix, perm.PermConfigDictionaryWrite),
		envWriteSpec("DELETE", preparation.ConfigPrefix, perm.PermConfigDictionaryWrite),
		envWriteSpec("POST", preparation.CatalogPrefix, perm.PermDeliveryCatalogWrite),
		envWriteSpec("PUT", preparation.CatalogPrefix, perm.PermDeliveryCatalogWrite),
		envWriteSpec("DELETE", preparation.CatalogPrefix, perm.PermDeliveryCatalogWrite),
		envWriteSpec("POST", preparation.CatalogPrefix+"/import/file", perm.PermDeliveryCatalogWrite),
		envWriteSpec("POST", preparation.CatalogPrefix+"/import/"+httpx.LegacyStoreType, perm.PermDeliveryCatalogWrite),

		envWriteSpec("POST", specification.SpecificationPrefix, perm.PermDeliveryProjectWrite),
		envWriteSpec("PUT", specification.SpecificationPrefix, perm.PermDeliveryProjectWrite),
		envWriteSpec("DELETE", specification.SpecificationPrefix, perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", specification.SpecificationPrefix+"/import/file", perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", specification.SpecificationPrefix+"/import/"+httpx.LegacyStoreType, perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", specification.SpecificationPrefix+"/change/specification", perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", specification.SpecificationPrefix+"/saveas/specification", perm.PermDeliveryProjectWrite),
		envWriteSpec("DELETE", specification.SpecificationPrefix+"/delete/specification", perm.PermDeliveryProjectWrite),

		envWriteSpec("POST", parameter.ParameterPrefix+"/create/project/service", perm.PermDeliveryParamWrite),
		envWriteSpec("PUT", parameter.ParameterPrefix+"/update/project/service", perm.PermDeliveryParamWrite),
		envWriteSpec("DELETE", parameter.ParameterPrefix+"/delete/project/service", perm.PermDeliveryParamWrite),
		envWriteSpec("POST", parameter.ParameterPrefix+"/save/project/service", perm.PermDeliveryParamWrite),
		envWriteSpec("POST", parameter.ParameterPrefix+"/save/project/global", perm.PermDeliveryParamWrite),
		envWriteSpec("POST", parameter.ParameterPrefix+"/service/last/excel/import/file", perm.PermDeliveryParamWrite),
		envWriteSpec("POST", parameter.ParameterPrefix+"/service/last/excel/import/"+httpx.LegacyStoreType, perm.PermDeliveryParamWrite),
		envWriteSpec("POST", parameter.ServiceParameterImportPath, perm.PermDeliveryParamWrite),
		envWriteSpec("POST", parameter.IntegrationParamFilesPath, perm.PermDeliveryParamWrite),
		envWriteSpec("PUT", parameter.GlobalParameterPath, perm.PermDeliveryParamWrite),
		envWriteSpec("DELETE", parameter.GlobalParameterPath, perm.PermDeliveryParamWrite),
		envWriteSpec("POST", parameter.CertPrefix, perm.PermDeliveryParamWrite),
		envWriteSpec("PUT", parameter.CertPrefix, perm.PermDeliveryParamWrite),
		envWriteSpec("DELETE", parameter.CertPrefix, perm.PermDeliveryParamWrite),
		envWriteSpec("POST", parameter.CertPrefix+"/import/file", perm.PermDeliveryParamWrite),
		envWriteSpec("POST", parameter.CertPrefix+"/import/"+httpx.LegacyStoreType, perm.PermDeliveryParamWrite),
		envWriteSpec("POST", parameter.CertPrefix+"/push/to/iac", perm.PermDeliveryParamWrite),
		envWriteSpec("POST", parameter.CertPrefix+"/push/to/iac/check", perm.PermDeliveryParamWrite),

		envWriteSpec("POST", wire.RuleModelPrefix+"rules/save", perm.PermDeliveryRuleWrite),
		envWriteSpec("POST", wire.RuleModelPrefix+"rules/update", perm.PermDeliveryRuleWrite),
		envWriteSpec("DELETE", wire.RuleModelPrefix+"rules/delete/{id}", perm.PermDeliveryRuleWrite),
		envWriteSpec("POST", wire.RuleModelPrefix+"rules/import", perm.PermDeliveryRuleWrite),
		envWriteSpec("POST", wire.RuleModelPrefix+"ruleset/save", perm.PermDeliveryRuleWrite),
		envWriteSpec("POST", wire.RuleModelPrefix+"ruleset/update", perm.PermDeliveryRuleWrite),
		envWriteSpec("DELETE", wire.RuleModelPrefix+"ruleset/delete/{id}", perm.PermDeliveryRuleWrite),
		envWriteSpec("POST", wire.RuleFoundationPrefix+"rules/save", perm.PermDeliveryRuleWrite),
		envWriteSpec("POST", wire.RuleFoundationPrefix+"rules/update", perm.PermDeliveryRuleWrite),
		envWriteSpec("POST", wire.RuleFoundationPrefix+"rules/delete", perm.PermDeliveryRuleWrite),
		envWriteSpec("POST", wire.RuleFoundationPrefix+"rules/import", perm.PermDeliveryRuleWrite),
		envWriteSpec("POST", wire.RuleFoundationPrefix+"ruleset/save", perm.PermDeliveryRuleWrite),
		envWriteSpec("POST", wire.RuleFoundationPrefix+"ruleset/update", perm.PermDeliveryRuleWrite),
		envWriteSpec("POST", wire.RuleFoundationPrefix+"ruleset/delete", perm.PermDeliveryRuleWrite),

		envWriteSpec("POST", wire.FoundationAPI+"obsconfig/save", perm.PermEnvSettingsWrite),
		envWriteSpec("POST", wire.FoundationAPI+"obsconfig/update", perm.PermEnvSettingsWrite),
		envWriteSpec("POST", wire.FoundationAPI+"obsconfig/delete", perm.PermEnvSettingsWrite),
		envWriteSpec("POST", wire.FoundationAPI+"project/category-save", perm.PermDeliveryRuleWrite),
		envWriteSpec("POST", wire.FoundationAPI+"project/category-update", perm.PermDeliveryRuleWrite),
		envWriteSpec("POST", wire.FoundationAPI+"project/category-delete", perm.PermDeliveryRuleWrite),
		envWriteSpec("POST", wire.FoundationAPI+"project/importdbjson", perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", wire.FoundationAPI+"project/update", perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", wire.FoundationAPI+"project/delete", perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", wire.FoundationAPI+"project/check", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", wire.FoundationAPI+"project/copy", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", wire.FoundationAPI+"project/items-process", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", wire.FoundationAPI+"project/autoMove", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", wire.FoundationAPI+"project/uploadImage", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", wire.FoundationAPI+"project/structure", perm.PermDeliveryProjectWrite),
		envWriteSpec("POST", wire.FoundationAPI+"file/downLoadS3FileToLocal", perm.PermOpsSoftwareWrite),
		envWriteSpec("POST", legacyManualUpload, perm.PermOpsSoftwareWrite),
		envWriteSpec("POST", wire.RuleModelPrefix+"manage/check", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", wire.RuleModelPrefix+"manage/recheck", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", wire.RuleModelPrefix+"manage/push", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", wire.RuleModelPrefix+"manage/retry", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", wire.RuleModelPrefix+"manage/service/push", perm.PermDeliveryProjectExecute),
		envWriteSpec("POST", wire.RuleModelPrefix+"manage/resolve", perm.PermDeliveryProjectWrite),

		// 6. App deploy (models, groups, versions, components, jobs, stacks, attachments, kitting)
		envWriteSpec("POST", contract.Prefix+"/save", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.Prefix+"/update", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.Prefix+"/delete", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.GroupPrefix+"/save", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.GroupPrefix+"/update", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.GroupPrefix+"/delete", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.GroupPrefix+"/deploy", perm.PermDeployStackExecute),
		envWriteSpec("POST", contract.GroupPrefix+"/stop/{id}", perm.PermDeployStackExecute),
		envWriteSpec("POST", contract.GroupPrefix+"/import/json", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.GroupPrefix+"/importPackage/{uuid}/{index}/{last}", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.VersionedModelPrefix+"/delete", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.AppModelVersionPrefix+"/save", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.AppModelVersionPrefix+"/delete", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.VersionedGroupPrefix+"/delete", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.AppModelGroupVersionPref+"/save", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.AppModelGroupVersionPref+"/delete", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.ComponentTemplatePrefix+"/save", perm.PermDeployComponentWrt),
		envWriteSpec("POST", contract.ComponentTemplatePrefix+"/update", perm.PermDeployComponentWrt),
		envWriteSpec("POST", contract.ComponentTemplatePrefix+"/import", perm.PermDeployComponentWrt),
		envWriteSpec("DELETE", contract.ComponentTemplatePrefix+"/delete/{id}", perm.PermDeployComponentWrt),
		envWriteSpec("POST", contract.DeployPrefix+"/deployApp", perm.PermDeployStackExecute),
		envWriteSpec("POST", contract.DeployPrefix+"/deleteJobs", perm.PermDeployStackExecute),
		envWriteSpec("POST", contract.DeployPrefix+"/modifyJobStatus", perm.PermDeployStackExecute),
		envWriteSpec("POST", contract.StackPrefix+"/addGroup", perm.PermDeployStackExecute),
		envWriteSpec("POST", contract.StackPrefix+"/delGroup", perm.PermDeployStackExecute),
		envWriteSpec("POST", contract.StackPrefix+"/addStack", perm.PermDeployStackExecute),
		envWriteSpec("POST", contract.StackPrefix+"/delStack", perm.PermDeployStackExecute),
		envWriteSpec("POST", contract.StackPrefix+"/deployStack", perm.PermDeployStackExecute),
		envWriteSpec("POST", contract.FilePrefix+"/upLoadAppModel", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.FilePrefix+"/upLoadAppModel/json", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.FilePrefix+"/upLoadFileTo", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.FilePrefix+"/chunkUpLoadFile/{uuid}/{index}/{last}", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.FilePrefix+"/importAppModel/{uuid}/{index}/{last}", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.FilePrefix+"/clearModelFiles", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.SyncPrefix+"/pushModels", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.SyncPrefix+"/pushModelGroup", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.SyncPrefix+"/importFromS3", perm.PermDeployTemplateWrite),
		envWriteSpec("POST", contract.SyncPrefix+"/importJson", perm.PermDeployTemplateWrite),
		envWriteSpec("PUT", contract.SyncPrefix+"/importKitting", perm.PermDeployTemplateWrite),

		// 7. CMDB (assets, models, topology, hosts, processes, groups, migration)
		resourceWriteSpec("POST", cmdb.Prefix+"/modelinstance", perm.PermCMDBAssetWrite),
		resourceWriteSpec("PUT", cmdb.Prefix+"/modelinstance", perm.PermCMDBAssetWrite),
		resourceWriteSpec("DELETE", cmdb.Prefix+"/modelinstance", perm.PermCMDBAssetWrite),
		resourceWriteSpec("POST", cmdb.Prefix+"/dynamicmenu/save/{model}", perm.PermCMDBAssetWrite),
		resourceWriteSpec("PUT", cmdb.Prefix+"/dynamicmenu/put/{model}", perm.PermCMDBAssetWrite),
		resourceWriteSpec("DELETE", cmdb.Prefix+"/dynamicmenu/del/{model}", perm.PermCMDBAssetWrite),
		{Method: "POST", Pattern: catalog.RolePath, Scope: httpx.ScopeAuthenticated},
		{Method: "PUT", Pattern: catalog.RolePath, Scope: httpx.ScopeAuthenticated},
		{Method: "DELETE", Pattern: catalog.RolePath, Scope: httpx.ScopeAuthenticated},
		{Method: "PUT", Pattern: catalog.RolePath + "/updatePerm", Scope: httpx.ScopeAuthenticated},
		envWriteSpec("POST", cmdb.Prefix+"/modelcolumns/update/order", perm.PermCMDBModelWrite),
		envWriteSpec("POST", cmdb.Prefix+"/init", perm.PermCMDBModelWrite),
		envWriteSpec("POST", cmdb.Prefix+"/host/save-header-rows", perm.PermCMDBModelWrite),
		envWriteSpec("POST", cmdb.Prefix+"/host/upload", perm.PermCMDBAssetWrite),
		envWriteSpec("POST", cmdb.Prefix+"/host", perm.PermCMDBAssetWrite),
		envWriteSpec("PUT", cmdb.Prefix+"/host", perm.PermCMDBAssetWrite),
		envWriteSpec("DELETE", cmdb.Prefix+"/host", perm.PermCMDBAssetWrite),
		envWriteSpec("POST", cmdb.Prefix+"/host/report", perm.PermCMDBAssetWrite),
		envWriteSpec("POST", cmdb.Prefix+"/host/rescan", perm.PermCMDBAssetWrite),
		envWriteSpec("POST", cmdb.Prefix+"/host/installAgent", perm.PermNodeAgentWrite),
		envWriteSpec("POST", cmdb.Prefix+"/process/businessScan", perm.PermCMDBAssetWrite),
		envWriteSpec("POST", cmdb.Prefix+"/migrationhost/receive", perm.PermCMDBAssetWrite),
		envWriteSpec("POST", cmdb.Prefix+"/migrationhost/push", perm.PermCMDBAssetWrite),
		envWriteSpec("POST", cmdb.Prefix+"/migrationhost/regionSync", perm.PermCMDBRegionWrite),
		envWriteSpec("POST", cmdb.Prefix+"/transferhost", perm.PermCMDBAssetWrite),
		envWriteSpec("POST", cmdb.Prefix+"/host/batchDelete", perm.PermCMDBAssetWrite),
		envWriteSpec("POST", cmdb.Prefix+"/host/batchUpdate", perm.PermCMDBAssetWrite),
		envWriteSpec("POST", cmdb.Prefix+"/host/serviceBind", perm.PermCMDBAssetWrite),
		envWriteSpec("POST", cmdb.Prefix+"/host/deleteByIpAndHostname", perm.PermCMDBAssetWrite),
		envWriteSpec("POST", cmdb.Prefix+"/bizgroup", perm.PermCMDBAssetWrite),
		envWriteSpec("PUT", cmdb.Prefix+"/bizgroup", perm.PermCMDBAssetWrite),
		envWriteSpec("DELETE", cmdb.Prefix+"/bizgroup", perm.PermCMDBAssetWrite),
		envWriteSpec("POST", cmdb.Prefix+"/dynamicgroup", perm.PermCMDBModelWrite),
		envWriteSpec("PUT", cmdb.Prefix+"/dynamicgroup", perm.PermCMDBModelWrite),
		envWriteSpec("DELETE", cmdb.Prefix+"/dynamicgroup", perm.PermCMDBModelWrite),
		envWriteSpec("POST", cmdb.Prefix+"/businessmodel/add", perm.PermCMDBModelWrite),
		envWriteSpec("PUT", cmdb.Prefix+"/modeltopology", perm.PermCMDBModelWrite),
		envWriteSpec("POST", cmdb.Prefix+"/process/bind", perm.PermCMDBAssetWrite),
		envWriteSpec("POST", cmdb.Prefix+"/process/unbind", perm.PermCMDBAssetWrite),
		envWriteSpec("DELETE", cmdb.Prefix+"/log", perm.PermEnvSettingsWrite),
		envWriteSpec("POST", cmdb.Prefix+"/modeltableshow/apply", perm.PermCMDBModelWrite),
		envWriteSpec("POST", cmdb.Prefix+"/process", perm.PermCMDBAssetWrite),
		envWriteSpec("PUT", cmdb.Prefix+"/process", perm.PermCMDBAssetWrite),
		envWriteSpec("DELETE", cmdb.Prefix+"/process", perm.PermCMDBAssetWrite),
		envWriteSpec("POST", cmdb.Prefix+"/systemuser", perm.PermOpsAccountWrite),
		envWriteSpec("PUT", cmdb.Prefix+"/systemuser", perm.PermOpsAccountWrite),
		envWriteSpec("DELETE", cmdb.Prefix+"/systemuser", perm.PermOpsAccountWrite),
		envWriteSpec("POST", cmdb.Prefix+"/systemuserhost", perm.PermOpsAccountWrite),
		envWriteSpec("PUT", cmdb.Prefix+"/systemuserhost", perm.PermOpsAccountWrite),
		envWriteSpec("DELETE", cmdb.Prefix+"/systemuserhost", perm.PermOpsAccountWrite),

		// 8. ConfigCenter (items & master data)
		envWriteSpec("POST", configcenter.ManagerPrefix+"/addLabelConfig", perm.PermConfigItemWrite),
		envWriteSpec("POST", configcenter.ManagerPrefix+"/deleteConfigs", perm.PermConfigItemWrite),
		envWriteSpec("POST", configcenter.ManagerPrefix+"/deleteGroup", perm.PermConfigItemWrite),
		envWriteSpec("POST", configcenter.ManagerPrefix+"/addNewGroup", perm.PermConfigItemWrite),
		envWriteSpec("POST", configcenter.DeploymentConfigUpdatePath, perm.PermConfigItemWrite),
		envWriteSpec("POST", configcenter.MonitorPath, perm.PermConfigItemWrite),
		envWriteSpec("POST", configcenter.MetadataPrefix+"/save", perm.PermConfigMasterdataWrite),
		envWriteSpec("POST", configcenter.MetadataPrefix+"/delete", perm.PermConfigMasterdataWrite),
		envWriteSpec("POST", configcenter.MetadataPrefix+"/update", perm.PermConfigMasterdataWrite),

		// 9. Software repository & transfer
		envWriteSpec("POST", software.Prefix, perm.PermOpsSoftwareWrite),
		envWriteSpec("PUT", software.Prefix, perm.PermOpsSoftwareWrite),
		envWriteSpec("DELETE", software.Prefix, perm.PermOpsSoftwareWrite),
		envWriteSpec("POST", software.RecordPrefix, perm.PermOpsSoftwareWrite),
		envWriteSpec("PUT", software.RecordPrefix, perm.PermOpsSoftwareWrite),
		envWriteSpec("DELETE", software.RecordPrefix, perm.PermOpsSoftwareWrite),
		envWriteSpec("DELETE", software.RepositoryPrefix+"/delete", perm.PermOpsSoftwareWrite),
		envWriteSpec("POST", software.TransferPrefix+"upLoadFile", perm.PermOpsSoftwareWrite),

		// 10. Gateway rules, routers & dispatch
		envWriteSpec("POST", gateway.Prefix, perm.PermGatewayRuleWrite),
		envWriteSpec("PUT", gateway.Prefix, perm.PermGatewayRuleWrite),
		envWriteSpec("DELETE", gateway.Prefix, perm.PermGatewayRuleWrite),
		envWriteSpec("POST", gateway.Prefix+"/delData", perm.PermGatewayRuleWrite),
		envWriteSpec("POST", gateway.Prefix+"/upload", perm.PermGatewayRuleWrite),
		envWriteSpec("PUT", gateway.Prefix+"/batchauth", perm.PermGatewayRuleWrite),
		envWriteSpec("POST", gateway.RouterPrefix+"/save", perm.PermGatewayRuleWrite),
		envWriteSpec("POST", gateway.RouterPrefix+"/delData", perm.PermGatewayRuleWrite),
		envWriteSpec("POST", gateway.RouterPrefix+"/update", perm.PermGatewayRuleWrite),
		envWriteAnySpec("POST", gateway.DispatchPrefix+"checkOut", perm.PermGatewayRuleWrite, perm.PermGatewayRuleRead),
		envWriteAnySpec("PUT", gateway.DispatchPrefix+"checkOut", perm.PermGatewayRuleWrite, perm.PermGatewayRuleRead),
		envWriteAnySpec("DELETE", gateway.DispatchPrefix+"checkOut", perm.PermGatewayRuleWrite, perm.PermGatewayRuleRead),
		envWriteAnySpec("PATCH", gateway.DispatchPrefix+"checkOut", perm.PermGatewayRuleWrite, perm.PermGatewayRuleRead),
		envWriteAnySpec("POST", gateway.DispatchPrefix+"routerCheckOut", perm.PermGatewayRuleWrite, perm.PermGatewayRuleRead),
		envWriteAnySpec("PUT", gateway.DispatchPrefix+"routerCheckOut", perm.PermGatewayRuleWrite, perm.PermGatewayRuleRead),
		envWriteAnySpec("DELETE", gateway.DispatchPrefix+"routerCheckOut", perm.PermGatewayRuleWrite, perm.PermGatewayRuleRead),
		envWriteAnySpec("PATCH", gateway.DispatchPrefix+"routerCheckOut", perm.PermGatewayRuleWrite, perm.PermGatewayRuleRead),
		envWriteAnySpec("POST", gateway.DispatchPrefix+"{resource...}", perm.PermGatewayRuleWrite, perm.PermGatewayRuleRead),
		envWriteAnySpec("PUT", gateway.DispatchPrefix+"{resource...}", perm.PermGatewayRuleWrite, perm.PermGatewayRuleRead),
		envWriteAnySpec("DELETE", gateway.DispatchPrefix+"{resource...}", perm.PermGatewayRuleWrite, perm.PermGatewayRuleRead),
		envWriteAnySpec("PATCH", gateway.DispatchPrefix+"{resource...}", perm.PermGatewayRuleWrite, perm.PermGatewayRuleRead),
	}

	// CMDB catalog schema definitions (modelgroups, models, modelcolumns, modeltypes, modelassociations)
	for _, kind := range []string{catalog.GroupsKind, catalog.ModelsKind, catalog.ColumnsKind, catalog.TypesKind, catalog.AssociationsKind} {
		for _, method := range []string{"POST", "PUT", "DELETE"} {
			specs = append(specs, envWriteSpec(method, cmdb.Prefix+"/"+kind, perm.PermCMDBModelWrite))
		}
	}

	return specs
}

// legacyReadOnlyPOSTPaths lists verified read-only legacy RPC POST queries/exports/downloads.
// Every other POST/PUT/PATCH/DELETE on the legacy mux must be declared in legacyWriteRouteSpecs.
var legacyReadOnlyPOSTPaths = map[string]bool{
	menu.MenuPrefix + "/root":                                true,
	menu.MenuPrefix + "/viewitem":                            true,
	originalSystem + "/userrolemanager/searchone":            true,
	originalSystem + "/rolepermmanager/searchByRole":         true,
	originalSystem + "/authManager/query":                    true,
	originalSystem + "/authManager/findAuthConditions":       true,
	configcenter.ConfigPrefix + "fetchConfig":                true,
	salt.MasterConfigPath + "/search":                        true,
	legacyBasicOpsPrefix + "/job/getProdConfig":              true,
	httpx.LegacyPrefix + "/foundation/api/file/getFileTypes": true,
	ops.EncryptPath:                                                            true,
	ops.TextCheckPath:                                                          true,
	contract.DeployPrefix + "/queryLogs":                                       true,
	contract.DeployPrefix + "/queryConfigs":                                    true,
	contract.DeployPrefix + "/queryGroup":                                      true,
	contract.StackPrefix + "/querAppConfig":                                    true,
	contract.StackPrefix + "/queryGroup":                                       true,
	contract.StackPrefix + "/queryStack":                                       true,
	contract.StackPrefix + "/queryStackLog":                                    true,
	contract.Prefix + "/query":                                                 true,
	contract.GroupPrefix + "/query":                                            true,
	contract.GroupPrefix + "/jobStack":                                         true,
	contract.GroupPrefix + "/export":                                           true,
	contract.GroupPrefix + "/export/json":                                      true,
	contract.VersionedModelPrefix + "/query":                                   true,
	contract.AppModelVersionPrefix + "/queryVersion":                           true,
	contract.VersionedGroupPrefix + "/query":                                   true,
	contract.AppModelGroupVersionPref + "/queryVersion":                        true,
	contract.ComponentTemplatePrefix + "/query":                                true,
	contract.MetaSourcePrefix + "/queryMetaSrcByType":                          true,
	contract.FilePrefix + "/downLoadAppModel":                                  true,
	contract.FilePrefix + "/downLoadAppModel/json":                             true,
	contract.FilePrefix + "/downLoadOpsManFiles":                               true,
	contract.FilePrefix + "/queryOpsManFiles":                                  true,
	wire.Prefix + "/progress/history":                                          true,
	artifact.ProjectImportSelectionPath:                                        true,
	artifact.FilePreviewPath:                                                   true,
	artifact.ProjectParamsPath:                                                 true,
	artifact.ProjectVersionsPath:                                               true,
	artifact.PackageDefinitionPath:                                             true,
	engineering.EngineeringTemplatePrefix + "/select/" + httpx.LegacyStoreType: true,
	parameter.ServiceParameterSelectPath:                                       true,
	specification.SpecificationPrefix + "/view":                                true,
	wire.RuleFoundationPrefix + "rules/query":                                  true,
	wire.RuleFoundationPrefix + "ruleset/query":                                true,
	wire.FoundationAPI + "obsconfig/query":                                     true,
	wire.FoundationAPI + "project/package-version":                             true,
	wire.FoundationAPI + "project/package-json":                                true,
	wire.FoundationAPI + "project/items-query":                                 true,
	software.TransferPrefix + "downLoadFile":                                   true,
	cmdb.Prefix + "/host/list":                                                 true,
	cmdb.Prefix + "/process/find":                                              true,
	cmdb.Prefix + "/dynamicgroup/preview":                                      true,
	cmdb.Prefix + "/business/statistics/chartdata":                             true,
	cmdb.Prefix + "/host/fine-header-rows":                                     true,
	cmdb.Prefix + "/host/fine-template-headers":                                true,
	cmdb.Prefix + "/host/downloadDetail":                                       true,
	configcenter.ManagerPrefix + "/queryConfigs":                               true,
	configcenter.ManagerPrefix + "/queryGroup":                                 true,
	configcenter.ManagerPrefix + "/replaceConfigsByHost":                       true,
	configcenter.MetadataPrefix + "/query":                                     true,
	configcenter.MetadataPrefix + "/query2":                                    true,
	gateway.RouterPrefix + "/list":                                             true,
	gateway.Prefix + "/listData":                                               true,
	gateway.Prefix + "/queryOne":                                               true,
	gateway.Prefix + "/queryData":                                              true,
	gateway.Prefix + "/queryMonitor":                                           true,
}

var (
	legacyWriteSpecsList  = buildLegacyWriteRouteSpecs()
	legacyWriteSpecsIndex = func() map[string]httpx.RouteSpec {
		idx := make(map[string]httpx.RouteSpec, len(legacyWriteSpecsList))
		for _, spec := range legacyWriteSpecsList {
			key := spec.Method + " " + normalizeLegacyPath(spec.Pattern)
			idx[key] = spec
		}
		return idx
	}()
)

func normalizeLegacyPath(pattern string) string {
	p := strings.TrimSpace(pattern)
	if sp := strings.IndexByte(p, ' '); sp > 0 {
		p = strings.TrimSpace(p[sp+1:])
	}
	p = strings.TrimSuffix(p, "/{$}")
	if len(p) > 1 {
		p = strings.TrimSuffix(p, "/")
	}
	return p
}

// LegacyWriteRouteSpecs returns a copy of all declared legacy write route permission specs.
func LegacyWriteRouteSpecs() []httpx.RouteSpec {
	out := make([]httpx.RouteSpec, len(legacyWriteSpecsList))
	copy(out, legacyWriteSpecsList)
	return out
}

// lookupLegacyWritePolicy classifies a legacy mux request as read-only or resolves its
// declared IAM RouteSpec. Unregistered write routes return found=false and must fail closed.
func lookupLegacyWritePolicy(r *http.Request, matchedPattern string) (spec httpx.RouteSpec, isReadOnly bool, found bool) {
	method := strings.ToUpper(strings.TrimSpace(r.Method))
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return httpx.RouteSpec{}, true, true
	}
	cleanPattern := normalizeLegacyPath(matchedPattern)
	if method == http.MethodPost {
		if legacyReadOnlyPOSTPaths[cleanPattern] || legacyRead(r) || deploy.IsRead(r) || cmdb.IsRead(r) || configcenter.IsRead(r) {
			return httpx.RouteSpec{}, true, true
		}
	}
	if s, ok := legacyWriteSpecsIndex[method+" "+cleanPattern]; ok {
		return s, false, true
	}
	return httpx.RouteSpec{}, false, false
}
