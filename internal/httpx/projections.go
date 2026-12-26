package httpx

// Names found in stored records of older versions. Versioned data is read
// separately from the public API.
const (
	LegacySecretPrefix = "hiops:v1:"
	LegacyFileScheme   = "HiopsFile:"

	LegacyComponentType        = "native"
	LegacyUpgradeFieldUpdate   = "updatePlatform"
	LegacyUpgradeFieldExternal = "updateExternal"
	LegacyUpgradeFieldApps     = "platformApps"
	LegacyUpgradeAppValue      = "hiops"
	LegacyUpgradeStageCheck    = "checkPlatform"
	LegacyUpgradeStageStart    = "startPlatform"
	LegacyWatchProvider        = "release"

	LegacyProbeType = "PROBE"

	LegacyExternalArtifactSource = "external"
	LegacyStoreTypeUpper         = "OBJECT"

	LegacyStoreMinIOKey = "object-minio"
	LegacyStoreScheme   = "object://"

	LegacyStorageTypeMountUpper = "MOUNT"

	LegacyFnRandomDBPwd = "randomDatabasePwd"
)
