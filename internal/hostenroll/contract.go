// Package hostenroll is the wire contract between the environment registry and
// the operator-started Go process on an existing Linux machine.
package hostenroll

import "time"

const (
	ClaimPath   = "/liveops/api/v1/agent/enrollment/claim"
	ObservePath = "/liveops/api/v1/agent/enrollment/observe"
)

type Record struct {
	ID          string    `json:"id"`
	NodeID      string    `json:"nodeId"`
	Name        string    `json:"name"`
	Address     string    `json:"address"`
	Environment string    `json:"environment"`
	Status      string    `json:"status"`
	ExpiresAt   time.Time `json:"expiresAt"`
	Token       string    `json:"token,omitempty"`
}

type Ticket struct {
	Version     int       `json:"version"`
	Server      string    `json:"server"`
	ID          string    `json:"id"`
	NodeID      string    `json:"nodeId"`
	Name        string    `json:"name"`
	Address     string    `json:"address"`
	Environment string    `json:"environment"`
	ExpiresAt   time.Time `json:"expiresAt"`
	Token       string    `json:"token"`
}

type Claim struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Address        string `json:"address"`
	CredentialHash string `json:"credentialHash"`
	AgentSHA256    string `json:"agentSHA256"`
}

type Observe struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Address     string `json:"address"`
	AgentSHA256 string `json:"agentSHA256"`
}
