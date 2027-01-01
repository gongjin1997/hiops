package step

// ContainerDeploy is the editable part of a container step. Only the workflow adds version and snapshot fields.
type ContainerDeploy struct {
	Product               string            `json:"product" required:"true"`
	ServiceName           string            `json:"serviceName" required:"true"`
	ManifestRevisionID    string            `json:"manifestRevisionId" required:"true"`
	Namespace             string            `json:"namespace,omitempty"`
	Replicas              int               `json:"replicas,omitempty"`
	Spec                  map[string]string `json:"spec,omitempty" field:"stringMap"`
	RegistryHost          string            `json:"registryHost,omitempty"`
	RolloutTimeoutSeconds int               `json:"rolloutTimeoutSeconds,omitempty"`
}

// ContainerTargetKey 由模板、工程计划、执行锁、台账及漂移记录共用。
func ContainerTargetKey(product, service string) string {
	return "container:" + product + "/" + service
}
