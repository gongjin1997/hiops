package step

// ContainerDeploy is the editable part of a container step. Only the workflow adds version and snapshot fields.
type ContainerDeploy struct {
	ServiceName           string            `json:"serviceName" required:"true"`
	ManifestRevisionID    string            `json:"manifestRevisionId" required:"true"`
	Namespace             string            `json:"namespace,omitempty"`
	Replicas              int               `json:"replicas,omitempty"`
	Spec                  map[string]string `json:"spec,omitempty" field:"stringMap"`
	RegistryHost          string            `json:"registryHost,omitempty"`
	RolloutTimeoutSeconds int               `json:"rolloutTimeoutSeconds,omitempty"`
}
