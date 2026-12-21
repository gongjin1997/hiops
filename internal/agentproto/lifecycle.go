package agentproto

const LifecycleClaimPath = APIPrefix + "/lifecycle/claim"
const InstalledServicesClaimPath = APIPrefix + "/installed-services/claim"
const LifecycleResultPath = APIPrefix + "/lifecycle/result/"

const (
	HealthHealthy    = "healthy"
	HealthUnhealthy  = "unhealthy"
	HealthNotRunning = "not-running"
	HealthUnknown    = "unknown"

	ReasonInstallationChanged = "installation-changed"
	ReasonPolicyUnavailable   = "policy-unavailable"
	ReasonServiceUnavailable  = "service-unavailable"
	ReasonHealthCheckFailed   = "health-check-failed"
	ReasonActionUnconfirmed   = "action-unconfirmed"
)

type LifecycleWork struct {
	ID          string                 `json:"id"`
	Lease       string                 `json:"lease"`
	Action      string                 `json:"action"`
	Application string                 `json:"application"`
	Environment string                 `json:"environment"`
	Installed   *LifecycleInstallation `json:"installed,omitempty"`
}

type LifecycleInstallation struct {
	TaskID         string `json:"taskId"`
	ReleaseID      string `json:"releaseId"`
	ArtifactSHA256 string `json:"artifactSha256"`
	ConfigSHA256   string `json:"configSha256"`
	PackageFormat  string `json:"packageFormat"`
}

type LifecycleResult struct {
	Lease     string `json:"lease"`
	State     string `json:"state"`
	Success   bool   `json:"success"`
	Uncertain bool   `json:"uncertain,omitempty"`
	Health    string `json:"health,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

func ValidLifecycleAction(action string) bool {
	switch action {
	case "start", "stop", "reload", "status":
		return true
	}
	return false
}

func ValidLifecycleState(action, state string) bool {
	switch action {
	case "start", "reload":
		return state == "active"
	case "stop":
		return state == "inactive"
	case "status":
		switch state {
		case "active", "inactive", "activating", "deactivating", "failed", "reloading", "maintenance":
			return true
		}
	}
	return false
}

func ValidInstalledServiceAction(action string) bool {
	switch action {
	case "start", "stop", "restart", "status":
		return true
	}
	return false
}
