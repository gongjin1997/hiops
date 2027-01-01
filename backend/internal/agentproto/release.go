package agentproto

type ReleaseWork struct {
	PackageFormat string `json:"packageFormat,omitempty"`
	ReleaseID     string `json:"releaseId"`
	TaskID        string `json:"taskId"`
	Attempt       int    `json:"attempt"`
	LeaseToken    string `json:"leaseToken"`
	LeaseSeconds  int    `json:"leaseSeconds"`
	Application   string `json:"application"`
	ArtifactID    string `json:"artifactId"`
	Filename      string `json:"filename"`
	SHA256        string `json:"sha256"`
	Size          int64  `json:"size"`
	ConfigSize    int64  `json:"configSize"`
	ConfigSHA256  string `json:"configSha256"`
	InstallKey    string `json:"installKey"`
	Cancel        bool   `json:"cancelRequested"`
	Reconcile     bool   `json:"reconcileOnly"`
}

type ReleaseTaskReport struct {
	LeaseToken string `json:"leaseToken"`
	Status     string `json:"status"`
	Progress   int    `json:"progress"`
	Message    string `json:"message"`
}

type ReleaseReportReply struct {
	Accepted        bool `json:"accepted"`
	CancelRequested bool `json:"cancelRequested"`
	LeaseSeconds    int  `json:"leaseSeconds"`
}
