package exec

import "errors"

// Channel names the host execution transport in receipts. hiops-agent is the
// only one; historical rows may still carry "salt".
type Channel string

const ChannelAgent Channel = "agent"

// Target is a host selected for execution. ResolveHostChannelsTx fills the node
// fields from the host's enrolled hiops-agent.
type Target struct {
	HostID          string
	HostName        string
	Address         string
	Environment     string
	Channel         Channel
	NodeID          string
	NodeEnvironment string
	CredentialHash  string
}

// Receipt records what was enqueued for one target.
type Receipt struct {
	HostID   string  `json:"hostId,omitempty"`
	HostName string  `json:"hostName,omitempty"`
	Address  string  `json:"address,omitempty"`
	Channel  Channel `json:"channel"`
	TargetID string  `json:"targetId,omitempty"`
	JobID    string  `json:"jobId,omitempty"`
	Status   string  `json:"status"`
}

var (
	ErrHostUnregistered = errors.New("目标主机未唯一登记在当前环境")
	ErrHostRetired      = errors.New("目标主机已退役")
)
