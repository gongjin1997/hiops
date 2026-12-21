package agentproto

import "net/url"

// The node and the server share the current protocol. Compatibility aliases
// are server-only and must never be used to build a new node request.
const (
	APIPrefix           = "/agent/v1"
	ReleaseClaimPath    = APIPrefix + "/claim"
	InventoryPath       = APIPrefix + "/inventory"
	taskPrefix          = APIPrefix + "/tasks/"
	TaskPattern         = taskPrefix + "{task}"
	TaskArtifact        = "/artifact"
	TaskSoftwarePackage = "/software-package"
	TaskReport          = "/report"
)

// TaskPath escapes the ID as one segment before the caller appends a task suffix.
func TaskPath(id string) string { return taskPrefix + url.PathEscape(id) }
