package wire

// TemplateValue holds one resolved template parameter value and its sensitivity mark.
type TemplateValue struct {
	Value     string
	Sensitive bool
}

// TemplateValues groups resolved service and global parameter values for template checks.
type TemplateValues struct {
	Service, Global map[string]TemplateValue
}

// NamedTemplateValue retains a parameter's original name in an ordered list.
type NamedTemplateValue struct {
	Name string
	TemplateValue
}

// TemplateServiceSnapshot is the selected mapping's serviceConfig in source order.
// Seal it before persisting it in a worker's queue.
type TemplateServiceSnapshot []TemplateServiceSnapshotEntry

// TemplateServiceSnapshotEntry records one captured service or specification parameter entry.
type TemplateServiceSnapshotEntry struct {
	Name        string  `json:"name"`
	Mapping     string  `json:"mapping"`
	StoredValue string  `json:"storedValue"`
	EncryptTag  *string `json:"encryptTag,omitempty"` // nil identifies a specification value.
}
