// Package nodepeerprobe describes the registered TCP heartbeat checks.
package nodepeerprobe

import "regexp"

const ClaimPath = "/liveops/api/v1/agent/peer-probes/claim"
const ResultPath = "/liveops/api/v1/agent/peer-probes/result/"

type Work struct {
	ID         string `json:"id"`
	Lease      string `json:"lease"`
	TargetNode string `json:"targetNode"`
	Address    string `json:"address"`
	Port       int    `json:"port"`
}

type Result struct {
	Lease  string `json:"lease"`
	Status string `json:"status"`
}

func ValidReceipt(status string) bool {
	return status == "reachable" || status == "unreachable" || status == "refused"
}

var targetPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

func ValidTarget(id string) bool { return targetPattern.MatchString(id) }
