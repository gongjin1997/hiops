package store

// Temporary names for building a new schema. The final namespace and columns
// are selected by the ordinary environment and control schema setup steps.
// Existing installations are checked against their own immutable ledger.
const (
	BootstrapTablePrefix      = "initial_"
	BootstrapEnvSchemaPrefix  = BootstrapTablePrefix + "env_"
	BootstrapObjectStoreTable = "ops_obsconfig_t"
	BootstrapSourceStore      = "source_ref"
	BootstrapTargetStore      = "target_ref"
	BootstrapStoreRule        = "storage_rule"
	BootstrapRegistryRule     = "registry_rule"
	BootstrapStorePath        = "storage_path"
)
