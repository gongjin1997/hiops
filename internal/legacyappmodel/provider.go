package legacyappmodel

// Provider holds explicitly enabled application deployment integrations.
// The Salt gateway runtime remains here until P3-06 migrates stack scripts
// onto the unified execution channel.
type Provider struct {
	cloudRuntime *CloudRuntime
}
