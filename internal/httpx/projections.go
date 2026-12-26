package httpx

// Names used by local projections and tests. These paths are never mounted
// by the public server. Versioned data is read separately from the public API.
const (
	LegacyPrefix = "/retired"

	LegacySecretPrefix = "hiops:v1:"
	LegacyFileScheme   = "HiopsFile:"

	LegacyComponentType         = "native"
	LegacyComponentTypeExternal = "external"
	LegacyUpgradeFieldUpdate    = "updatePlatform"
	LegacyUpgradeFieldExternal  = "updateExternal"
	LegacyUpgradeFieldApps      = "platformApps"
	LegacyUpgradeAppValue       = "hiops"
	LegacyUpgradeStageCheck     = "checkPlatform"
	LegacyUpgradeStageStart     = "startPlatform"
	LegacyWatchProvider         = "release"
	LegacyAuditServicePrefix    = "service.admin."

	LegacyProbeType = "PROBE"

	LegacyExternalArtifactSource = "external"
	LegacyStoreType              = "object"
	LegacyStoreTypeUpper         = "OBJECT"

	LegacyStoreConfigFromKey     = "object.config.from"
	LegacyGlobalStoreEndpointKey = "Global.object-endpoint"
	LegacyStoreMinIOKey          = "object-minio"
	LegacyStoreScheme            = "object://"

	LegacyDeployTypeContainer   = "container"
	LegacyStorageTypeMount      = "mount"
	LegacyStorageTypeMountUpper = "MOUNT"

	LegacyFnRandomDBPwd = "randomDatabasePwd"
)
