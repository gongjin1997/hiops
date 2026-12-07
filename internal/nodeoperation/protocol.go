// Package nodeoperation defines file exchange and registered operational checks on enrolled nodes.
package nodeoperation

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const Prefix = "/liveops/api/v1/agent/operations/"

// FileReceiptHeader advertises support for verifying the selected owner,
// its primary group and the persisted mode on the new file descriptor.
const FileReceiptHeader = "X-LiveOps-File-Receipt"
const FileReceiptVersion = "owner-mode-v1"

const ModelFileHeader = "X-LiveOps-Model-File"
const ModelFileVersion = "model-file-v1"

type ModelFileWork struct {
	Deadline time.Time `json:"deadline"`
}

const ScriptReceiptHeader = "X-LiveOps-Script-Receipt"
const ScriptReceiptVersion = "iac-script-v1"

const StackStatusHeader = "X-LiveOps-Stack-Status"
const StackStatusVersion = "stack-status-v1"
const (
	StackRunning = "running"
	StackStopped = "stopped"
	StackUnknown = "unknown"
)

type StackStatusWork struct {
	EnvironmentID string    `json:"environmentId"`
	ServiceID     string    `json:"serviceId"`
	Selector      string    `json:"selector"`
	Deadline      time.Time `json:"deadline,omitzero"`
}

type StackStatusResult struct {
	ServiceID string `json:"serviceId"`
	Selector  string `json:"selector"`
	State     string `json:"state"`
}

var statusID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func ValidStackStatusID(s string) bool { return statusID.MatchString(s) }

func StackStatusSelector(port, rule string) string {
	sum := sha256.Sum256([]byte(port + "\x00" + rule))
	return hex.EncodeToString(sum[:])
}

func (w StackStatusWork) Valid() bool {
	digest, err := hex.DecodeString(w.Selector)
	return ValidStackStatusID(w.EnvironmentID) && ValidStackStatusID(w.ServiceID) &&
		err == nil && len(digest) == sha256.Size && strings.ToLower(w.Selector) == w.Selector
}

func (r *StackStatusResult) ValidFor(w *StackStatusWork, success bool) bool {
	return r != nil && w != nil && r.ServiceID == w.ServiceID && r.Selector == w.Selector &&
		(r.State == StackUnknown && !success || (r.State == StackRunning || r.State == StackStopped) && success)
}

const (
	MaxIACScriptOutputNames = 100
	MaxIACScriptOutputValue = 8192
	MaxIACScriptOutputBytes = 65536
)

var iacScriptOutputName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

func ValidIACScriptNames(names []string) bool {
	if len(names) > MaxIACScriptOutputNames {
		return false
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if !iacScriptOutputName.MatchString(name) || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}

type IACScriptWork struct {
	EnvironmentID string    `json:"environmentId"`
	Outputs       []string  `json:"outputs,omitempty"`
	Deadline      time.Time `json:"deadline,omitzero"`
}

type IACScriptResult struct {
	Digest   string            `json:"digest"`
	User     string            `json:"user"`
	ExitCode *int              `json:"exitCode,omitempty"`
	Outputs  map[string]string `json:"outputs,omitempty"`
}

func (r *IACScriptResult) ValidFor(digest, user string, names []string, success bool) bool {
	if r == nil || r.Digest != digest || r.User != user || user == "" || !ValidIACScriptNames(names) {
		return false
	}
	decoded, err := hex.DecodeString(digest)
	if err != nil || len(decoded) != sha256.Size || strings.ToLower(digest) != digest {
		return false
	}
	if r.ExitCode != nil && (*r.ExitCode < 0 || *r.ExitCode > 255) {
		return false
	}
	if !success {
		return len(r.Outputs) == 0
	}
	if r.ExitCode == nil || *r.ExitCode != 0 || len(r.Outputs) != len(names) {
		return false
	}
	total := 0
	for _, name := range names {
		value, ok := r.Outputs[name]
		if !ok || len(value) > MaxIACScriptOutputValue || strings.ContainsRune(value, 0) || !utf8.ValidString(value) {
			return false
		}
		total += len(value)
	}
	return total <= MaxIACScriptOutputBytes
}

type Work struct {
	ModelFile         *ModelFileWork    `json:"modelFile,omitempty"`
	ID                string            `json:"id"`
	Lease             string            `json:"lease"`
	Kind              string            `json:"kind"`
	Application       string            `json:"application"`
	Environment       string            `json:"environment"`
	Path              string            `json:"path,omitempty"`
	Size              int64             `json:"size,omitempty"`
	SHA256            string            `json:"sha256,omitempty"`
	Mode              uint32            `json:"mode,omitempty"`
	Backup            bool              `json:"backup,omitempty"`
	User              string            `json:"user,omitempty"`
	OwnerPrimaryGroup bool              `json:"ownerPrimaryGroup,omitempty"`
	Group             string            `json:"group,omitempty"`
	Check             string            `json:"check,omitempty"`
	ScriptDigest      string            `json:"scriptDigest,omitempty"`
	ScriptType        string            `json:"scriptType,omitempty"`
	IACScript         *IACScriptWork    `json:"iacScript,omitempty"`
	StackStatus       *StackStatusWork  `json:"stackStatus,omitempty"`
	Parameters        map[string]string `json:"parameters,omitempty"`
	Timeout           int               `json:"timeout"`
}

type Result struct {
	Success           bool               `json:"success"`
	FileMode          string             `json:"fileMode,omitempty"`
	FileUser          string             `json:"fileUser,omitempty"`
	OwnerPrimaryGroup bool               `json:"ownerPrimaryGroup,omitempty"`
	Message           string             `json:"message"`
	SHA256            string             `json:"sha256,omitempty"`
	IACScript         *IACScriptResult   `json:"iacScript,omitempty"`
	StackStatus       *StackStatusResult `json:"stackStatus,omitempty"`
}

func (r Result) Equal(other Result) bool {
	leftStatus, rightStatus := r.StackStatus, other.StackStatus
	if leftStatus == nil && rightStatus != nil || leftStatus != nil && (rightStatus == nil || *leftStatus != *rightStatus) {
		return false
	}
	r.StackStatus, other.StackStatus = nil, nil
	left, right := r.IACScript, other.IACScript
	r.IACScript, other.IACScript = nil, nil
	if r != other {
		return false
	}
	if left == nil || right == nil {
		return left == right
	}
	if left.Digest != right.Digest || left.User != right.User || !maps.Equal(left.Outputs, right.Outputs) {
		return false
	}
	if left.ExitCode == nil || right.ExitCode == nil {
		return left.ExitCode == right.ExitCode
	}
	return *left.ExitCode == *right.ExitCode
}

func ValidPath(s string) bool {
	if len(s) < 2 || len(s) > 1024 || !strings.HasPrefix(s, "/") || strings.ContainsAny(s, "\\\x00\r\n") {
		return false
	}
	return path.Clean(s) == s
}
