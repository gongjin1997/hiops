package httpx

// Names found in stored records of older versions. Versioned data is read
// separately from the public API.
const (
	LegacySecretPrefix = "hiops:v1:"

	LegacyComponentType        = "native"
	LegacyUpgradeFieldUpdate   = "updatePlatform"
	LegacyUpgradeFieldExternal = "updateExternal"
	LegacyUpgradeFieldApps     = "platformApps"
	LegacyUpgradeAppValue      = "hiops"
	LegacyUpgradeStageCheck    = "checkPlatform"
	LegacyUpgradeStageStart    = "startPlatform"

	LegacyStoreTypeUpper = "OBJECT"

	LegacyStoreScheme = "object://"

	LegacyStorageTypeMountUpper = "MOUNT"

	LegacyFnRandomDBPwd = "randomDatabasePwd"
)
