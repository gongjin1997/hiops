package agentproto

import "regexp"

const ProvisionBasePath = APIPrefix + "/provision/"
const ProvisionCandidatePath = ProvisionBasePath + "candidate"
const ProvisionClaimPath = ProvisionBasePath + "claim"

// ProvisionClaimLeaseHeader carries the supervisor's random lease across claim attempts.
// The control plane returns it only to the authenticated node and stores its hash.
const ProvisionClaimLeaseHeader = "X-HiOPS-Provision-Claim-Lease"

const ProvisionObservePath = ProvisionBasePath + "boot"
const ProvisionResultPath = ProvisionBasePath + "result/"

type ProvisionCandidate struct {
	Version string `json:"version"`
	Digest  string `json:"sha256"`
}

type ProvisionWork struct {
	ID     string `json:"id"`
	Lease  string `json:"lease"`
	Action string `json:"action"`
	ProvisionCandidate
}

type ProvisionBoot struct {
	Nonce  string `json:"nonce"`
	Digest string `json:"sha256"`
}

type ProvisionResult struct {
	Lease  string `json:"lease"`
	Status string `json:"status"`
	Nonce  string `json:"nonce,omitempty"`
	Digest string `json:"sha256,omitempty"`
}

var provisionVersionSyntax = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]{0,63}$`)
var provisionDigestSyntax = regexp.MustCompile(`^[0-9a-f]{64}$`)

func ValidProvisionVersion(v string) bool { return provisionVersionSyntax.MatchString(v) }
func ValidProvisionDigest(v string) bool  { return provisionDigestSyntax.MatchString(v) }
func ValidProvisionAction(v string) bool  { return v == "install" || v == "upgrade" || v == "uninstall" }
