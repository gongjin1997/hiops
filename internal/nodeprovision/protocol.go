// Package nodeprovision is the wire contract of the local Agent supervisor.
package nodeprovision

import "regexp"

const BasePath = "/liveops/api/v1/agent/provision/"
const CandidatePath = BasePath + "candidate"
const ClaimPath = BasePath + "claim"

// ClaimLeaseHeader carries the supervisor's random lease across claim attempts.
// The control plane returns it only to the authenticated node and stores its hash.
const ClaimLeaseHeader = "X-LiveOps-Provision-Claim-Lease"

const ObservePath = BasePath + "boot"
const ResultPath = BasePath + "result/"

type Candidate struct {
	Version string `json:"version"`
	Digest  string `json:"sha256"`
}

type Work struct {
	ID     string `json:"id"`
	Lease  string `json:"lease"`
	Action string `json:"action"`
	Candidate
}

type Boot struct {
	Nonce  string `json:"nonce"`
	Digest string `json:"sha256"`
}

type Result struct {
	Lease  string `json:"lease"`
	Status string `json:"status"`
	Nonce  string `json:"nonce,omitempty"`
	Digest string `json:"sha256,omitempty"`
}

var versionSyntax = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]{0,63}$`)
var digestSyntax = regexp.MustCompile(`^[0-9a-f]{64}$`)

func ValidVersion(v string) bool { return versionSyntax.MatchString(v) }
func ValidDigest(v string) bool  { return digestSyntax.MatchString(v) }
func ValidAction(v string) bool  { return v == "install" || v == "upgrade" || v == "uninstall" }
