package httpx

// Names found in stored records of older versions. Versioned data is read
// separately from the public API.
const (
	LegacySecretPrefix = "hiops:v1:"

	LegacyComponentType = "native"

	LegacyStoreTypeUpper = "OBJECT"

	LegacyStoreScheme = "object://"

	LegacyStorageTypeMountUpper = "MOUNT"

	LegacyFnRandomDBPwd = "randomDatabasePwd"
)
