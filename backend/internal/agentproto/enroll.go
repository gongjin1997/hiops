// Package agentproto defines the wire contracts between the control plane and hiops-agent.
package agentproto

import "time"

const (
	EnrollClaimPath   = APIPrefix + "/enrollment/claim"
	EnrollObservePath = APIPrefix + "/enrollment/observe"
)

type EnrollRecord struct {
	ID          string    `json:"id"`
	NodeID      string    `json:"nodeId"`
	Name        string    `json:"name"`
	Address     string    `json:"address"`
	Environment string    `json:"environment"`
	Status      string    `json:"status"`
	ExpiresAt   time.Time `json:"expiresAt"`
	Token       string    `json:"token,omitempty" readOnly:"true"`
}

type EnrollTicket struct {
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

type EnrollClaim struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Address        string `json:"address"`
	CredentialHash string `json:"credentialHash"`
	AgentSHA256    string `json:"agentSHA256"`
}

type EnrollObserve struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Address     string `json:"address"`
	AgentSHA256 string `json:"agentSHA256"`
}
