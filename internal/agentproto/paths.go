package agentproto

import (
	"net/url"
	"regexp"
)

// Optional build identifiers are observations, never part of authentication.
const (
	AgentVersionHeader  = "X-HiOPS-Agent-Version"
	AgentRevisionHeader = "X-HiOPS-Agent-Revision"
)

var (
	ValidAgentVersion  = regexp.MustCompile(`^v?[0-9]+([.][0-9]+){1,3}([-+][0-9a-zA-Z.+-]+)?$`).MatchString
	ValidAgentRevision = regexp.MustCompile(`^([a-f0-9]{40}|[a-f0-9]{64})(-dirty)?$`).MatchString
)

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
