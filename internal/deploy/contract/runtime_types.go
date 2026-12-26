package contract

const (
	CatalogStepType = "createStack"
)

// ModelUpdateConfigItem mirrors one entry of the deployment template's
// configs list. PID is the parameter ID in the selected environment.
type ModelUpdateConfigItem struct {
	PID   string `json:"pid"`
	Key   string `json:"key"`
	Value string `json:"value"`
	Type  string `json:"type"`
	Name  string `json:"name"`
}

type ModelScriptExport struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}
