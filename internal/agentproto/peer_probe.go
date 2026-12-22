package agentproto

import "regexp"

const PeerProbeClaimPath = APIPrefix + "/peer-probes/claim"
const PeerProbeResultPath = APIPrefix + "/peer-probes/result/"

type PeerProbeWork struct {
	ID         string `json:"id"`
	Lease      string `json:"lease"`
	TargetNode string `json:"targetNode"`
	Address    string `json:"address"`
	Port       int    `json:"port"`
}

type PeerProbeResult struct {
	Lease  string `json:"lease"`
	Status string `json:"status"`
}

func ValidPeerProbeReceipt(status string) bool {
	return status == "reachable" || status == "unreachable" || status == "refused"
}

var peerProbeTargetPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

func ValidPeerProbeTarget(id string) bool { return peerProbeTargetPattern.MatchString(id) }
