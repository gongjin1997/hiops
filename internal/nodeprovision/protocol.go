// Package nodeprovision is the wire contract of the local Agent supervisor.
package nodeprovision

import (
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
)

const BasePath = "/liveops/api/v1/agent/provision/"
const CandidatePath = BasePath + "candidate"
const ClaimPath = BasePath + "claim"

// ClaimLeaseHeader carries the supervisor's random lease across claim attempts.
// The control plane returns it only to the authenticated node and stores its hash.
const ClaimLeaseHeader = "X-LiveOps-Provision-Claim-Lease"

// LifecycleHeader opts a supervisor into the fixed start and stop actions.
const LifecycleHeader = "X-LiveOps-Role-Lifecycle"

// ParentBootHeader proves which running Router acknowledged the child event.
const ParentBootHeader = "X-LiveOps-Parent-Boot-Nonce"

const ObservePath = BasePath + "boot"
const ResultPath = BasePath + "result/"

type Candidate struct {
	Role    string `json:"role,omitempty"`
	Version string `json:"version"`
	Digest  string `json:"sha256"`
}

type Work struct {
	ID     string      `json:"id"`
	Lease  string      `json:"lease"`
	Action string      `json:"action"`
	Config *RoleConfig `json:"roleConfig,omitempty"`
	Candidate
}

type Boot struct {
	Role   string `json:"role,omitempty"`
	Nonce  string `json:"nonce"`
	Digest string `json:"sha256"`
}

type Result struct {
	Role   string `json:"role,omitempty"`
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

func IsRoleLifecycle(action string) bool { return action == "start" || action == "stop" }

// RoleConfig records the immutable directory topology used by a role task.
type RoleConfig struct {
	Role          string `json:"role"`
	Application   string `json:"application"`
	Directory     int    `json:"directoryId"`
	Parent        int    `json:"parentId"`
	Address       string `json:"address"`
	ParentAddress string `json:"parentAddress,omitempty"`
	Ports         []int  `json:"ports"`
}

func NormalizeRole(role string) string {
	if role == "" {
		return "agent"
	}
	return role
}

func ValidRole(role string) bool {
	return role == "agent" || role == "master" || role == "router"
}

const RoleEventRequestPath = BasePath + "role-event/request"
const RoleEventReceivePath = BasePath + "role-event/receive"
const RoleHealthPath = BasePath + "role-health"
const PeerEventPath = "/liveops-node/v1/role/health"

type RoleEvent struct {
	ID   string `json:"id"`
	Role string `json:"role,omitempty"`
}

func ValidRoleConfig(c RoleConfig) bool {
	if (c.Role != "master" && c.Role != "router") || c.Application == "" || c.Directory <= 0 ||
		!validRoleIP(c.Address) || len(c.Ports) < 1 || len(c.Ports) > 2 ||
		(c.Role == "master" && (len(c.Ports) != 2 || c.Parent <= 0)) ||
		(c.Role == "router" && (c.Parent == c.Directory || c.Parent != -1 && c.Parent <= 0)) ||
		(c.Parent > 0 && !validRolePeer(c.ParentAddress)) {
		return false
	}
	if len(c.Ports) == 2 && c.Ports[0] == c.Ports[1] {
		return false
	}
	for _, p := range c.Ports {
		if p < 1 || p > 65535 {
			return false
		}
	}
	return true
}

func validRolePeer(value string) bool {
	host, port, err := net.SplitHostPort(value)
	n, conv := strconv.Atoi(port)
	return err == nil && conv == nil && validRoleIP(host) && n > 0 && n <= 65535
}

func validRoleIP(value string) bool {
	address, err := netip.ParseAddr(value)
	return err == nil && address.Zone() == "" && !address.IsMulticast() && !address.IsUnspecified()
}

func SameRoleConfig(a, b RoleConfig) bool {
	return a.Role == b.Role && a.Application == b.Application && a.Directory == b.Directory &&
		a.Parent == b.Parent && a.Address == b.Address && a.ParentAddress == b.ParentAddress && slices.Equal(a.Ports, b.Ports)
}
