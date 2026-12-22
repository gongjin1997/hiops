package httpx

// Names used by local projections and tests. These paths are never mounted
// by the public server. Versioned data is read separately from the public API.
const (
	LegacyPrefix = "/retired"

	LegacySecretPrefix  = "hiops:v1:"
	LegacyFileScheme    = "HiopsFile:"
	LegacyPackageScheme = "HiopsPackage:"

	LegacyComponentType         = "native"
	LegacyComponentTypeExternal = "external"
	LegacySaltEAuth             = "local"
	LegacyUpgradeFieldUpdate    = "updatePlatform"
	LegacyUpgradeFieldExternal  = "updateExternal"
	LegacyUpgradeFieldApps      = "platformApps"
	LegacyUpgradeAppValue       = "hiops"
	LegacyUpgradeStageCheck     = "checkPlatform"
	LegacyUpgradeStageStart     = "startPlatform"
	LegacyWatchProvider         = "release"
	LegacyAuditServicePrefix    = "service.admin."
	LegacyAuditControllerPrefix = "controller."

	LegacyLangCookie       = "_LANG"
	LegacyTextCheckSegment = "common"

	LegacyTemplateReleaseRoot  = "templateRelease"
	LegacyDisableUploadSetting = "disableObjectUpload"
	LegacyGlobalParamSegment   = "global-parameters"

	LegacyProbeType              = "PROBE"
	LegacyProbeTestConfigKey     = "probeTestConfig"
	LegacyProbeTestKey           = "probeTest"
	LegacyExternalArtifactSource = "external"
	LegacyStoreType              = "object"
	LegacyStoreTypeUpper         = "OBJECT"
	LegacyFieldSourceStore       = "sourceObjectStore"
	LegacyFieldTargetStore       = "targetObjectStore"
	LegacyFieldSourceStoreName   = "sourceObjectStoreName"
	LegacyFieldTargetStoreName   = "targetObjectStoreName"
	LegacyFieldStoreConfigID     = "objectStoreConfigId"

	LegacyStoreConfigFromKey     = "object.config.from"
	LegacyGlobalStoreEndpointKey = "Global.object-endpoint"
	LegacyStoreMinIOKey          = "object-minio"
	LegacyStoreScheme            = "object://"

	LegacyDeleteStoreSuccessMsg = "delete object storage config success"

	LegacyDeployTypeContainer   = "container"
	LegacyStorageTypeMount      = "mount"
	LegacyStorageTypeMountUpper = "MOUNT"
	LegacyInstallKindPing       = "nodePing"
	LegacyFnRandomDBPwd         = "randomDatabasePwd"
	LegacyStepDBOp              = "databaseOp"
	LegacyStepDBOpLower         = "databaseop"
)
