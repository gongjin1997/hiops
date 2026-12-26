package agentproto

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

const OperationPrefix = APIPrefix + "/operations/"

// FileReceiptHeader advertises support for verifying the selected owner,
// its primary group and the persisted mode on the new file descriptor.
const FileReceiptHeader = "X-HiOPS-File-Receipt"
const FileReceiptVersion = "owner-mode-v1"

const ModelFileHeader = "X-HiOPS-Model-File"
const ModelFileVersion = "model-file-v1"

type ModelFileWork struct {
	Deadline time.Time `json:"deadline"`
}

const ScriptReceiptHeader = "X-HiOPS-Script-Receipt"
const ScriptReceiptVersion = "iac-script-v1"

const StackStatusHeader = "X-HiOPS-Stack-Status"
const StackStatusVersion = "stack-status-v1"

const ServiceCheckHeader = "X-HiOPS-Service-Check"
const ServiceCheckVersion = "service-check-v1"
const (
	CheckVerdictPassed  = "passed"
	CheckVerdictFailed  = "failed"
	CheckVerdictTimeout = "timeout"
)

// 文件核对（checkType=file）的结论。空表示没有核对成，原因在 message。
const (
	FileStateMatch    = "match"
	FileStateMismatch = "mismatch"
	FileStateMissing  = "missing"
)

// 节点领取任务时用这个头声明会核对文件。旧版节点会领走再丢掉，所以平台不能派给它。
const (
	FileCheckHeader  = "X-HiOPS-File-Check"
	FileCheckVersion = "file-check-v1"
)

type ServiceCheckWork struct {
	CheckID            string            `json:"checkId,omitempty"`
	CheckName          string            `json:"checkName,omitempty"`
	CheckType          string            `json:"checkType"`
	Method             string            `json:"method,omitempty"`
	URL                string            `json:"url,omitempty"`
	Headers            map[string]string `json:"headers,omitempty"`
	ExpectStatusMin    int               `json:"expectStatusMin,omitempty"`
	ExpectStatusMax    int               `json:"expectStatusMax,omitempty"`
	ExpectBodyContains string            `json:"expectBodyContains,omitempty"`
	Host               string            `json:"host,omitempty"`
	Port               int               `json:"port,omitempty"`
	ProcessName        string            `json:"processName,omitempty"`
	ProcessPattern     string            `json:"processPattern,omitempty"`
	MinInstances       int               `json:"minInstances,omitempty"`
	ScriptType         string            `json:"scriptType,omitempty"`
	ScriptDigest       string            `json:"scriptDigest,omitempty"`
	ScriptUser         string            `json:"scriptUser,omitempty"`
	ScriptArgs         map[string]string `json:"scriptArgs,omitempty"`
	ExpectExitCode     *int              `json:"expectExitCode,omitempty"`
	FilePath           string            `json:"filePath,omitempty"`
	FileSHA256         string            `json:"fileSha256,omitempty"`
	TimeoutSeconds     int               `json:"timeoutSeconds,omitempty"`
	Deadline           time.Time         `json:"deadline,omitzero"`
}

type ServiceCheckResult struct {
	CheckID          string `json:"checkId,omitempty"`
	CheckType        string `json:"checkType"`
	Verdict          string `json:"verdict"`
	DurationMS       int64  `json:"durationMs"`
	StatusCode       int    `json:"statusCode,omitempty"`
	ExitCode         *int   `json:"exitCode,omitempty"`
	MatchedInstances int    `json:"matchedInstances,omitempty"`
	FileState        string `json:"fileState,omitempty"`
	Message          string `json:"message,omitempty"`
}

func (w ServiceCheckWork) Valid() bool {
	if w.TimeoutSeconds < 0 || w.TimeoutSeconds > 120 {
		return false
	}
	if len(w.CheckID) > 128 || len(w.CheckName) > 256 {
		return false
	}
	switch w.CheckType {
	case "http":
		if strings.TrimSpace(w.URL) == "" || len(w.URL) > 2048 {
			return false
		}
		if !strings.HasPrefix(w.URL, "http://") && !strings.HasPrefix(w.URL, "https://") {
			return false
		}
		if w.Method != "" && w.Method != "GET" && w.Method != "HEAD" && w.Method != "POST" {
			return false
		}
		if w.ExpectStatusMin != 0 || w.ExpectStatusMax != 0 {
			minCode, maxCode := w.ExpectStatusMin, w.ExpectStatusMax
			if maxCode == 0 {
				maxCode = minCode
			}
			if minCode < 100 || maxCode > 599 || minCode > maxCode {
				return false
			}
		}
		return len(w.Headers) <= 32 && len(w.ExpectBodyContains) <= 1024
	case "tcp":
		host := strings.TrimSpace(w.Host)
		return host != "" && len(host) <= 255 && !strings.ContainsAny(host, " \t\r\n/") && w.Port >= 1 && w.Port <= 65535
	case "process":
		if strings.TrimSpace(w.ProcessName) == "" && strings.TrimSpace(w.ProcessPattern) == "" {
			return false
		}
		if len(w.ProcessName) > 256 || len(w.ProcessPattern) > 512 {
			return false
		}
		return w.MinInstances >= 0 && w.MinInstances <= 1000
	case "script":
		switch w.ScriptType {
		case "shell", "sh", "python", "python3":
		default:
			return false
		}
		decoded, err := hex.DecodeString(w.ScriptDigest)
		if err != nil || len(decoded) != sha256.Size || strings.ToLower(w.ScriptDigest) != w.ScriptDigest {
			return false
		}
		if w.ExpectExitCode != nil && (*w.ExpectExitCode < 0 || *w.ExpectExitCode > 255) {
			return false
		}
		return len(w.ScriptArgs) <= 64
	case "file":
		digest, err := hex.DecodeString(w.FileSHA256)
		return ValidOperationPath(w.FilePath) && err == nil && len(digest) == sha256.Size && strings.ToLower(w.FileSHA256) == w.FileSHA256
	default:
		return false
	}
}

func (r *ServiceCheckResult) ValidFor(w *ServiceCheckWork, success bool) bool {
	if r == nil || w == nil || r.CheckType != w.CheckType || r.DurationMS < 0 {
		return false
	}
	if w.CheckID != "" && r.CheckID != w.CheckID {
		return false
	}
	if len(r.Message) > 4096 || strings.ContainsRune(r.Message, 0) || !utf8.ValidString(r.Message) {
		return false
	}
	if r.ExitCode != nil && (*r.ExitCode < -1 || *r.ExitCode > 255) {
		return false
	}
	if r.FileState != "" && (w.CheckType != "file" || (r.FileState == FileStateMatch) != success ||
		r.FileState != FileStateMatch && r.FileState != FileStateMismatch && r.FileState != FileStateMissing) {
		return false
	}
	switch r.Verdict {
	case CheckVerdictPassed:
		return success
	case CheckVerdictFailed, CheckVerdictTimeout:
		return !success
	default:
		return false
	}
}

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

type StageArtifactWork struct {
	StageRoot  string `json:"stageRoot,omitempty"`
	RelPath    string `json:"relPath"`
	VersionID  string `json:"versionId,omitempty"`
	ArtifactID string `json:"artifactId,omitempty"`
}

type OperationWork struct {
	Collection        *CollectionOptions `json:"collection,omitempty"`
	ModelFile         *ModelFileWork     `json:"modelFile,omitempty"`
	StageArtifact     *StageArtifactWork `json:"stageArtifact,omitempty"`
	ID                string             `json:"id"`
	Lease             string             `json:"lease"`
	Kind              string             `json:"kind"`
	Application       string             `json:"application"`
	Environment       string             `json:"environment"`
	Path              string             `json:"path,omitempty"`
	Size              int64              `json:"size,omitempty"`
	SHA256            string             `json:"sha256,omitempty"`
	Mode              uint32             `json:"mode,omitempty"`
	Backup            bool               `json:"backup,omitempty"`
	User              string             `json:"user,omitempty"`
	OwnerPrimaryGroup bool               `json:"ownerPrimaryGroup,omitempty"`
	Group             string             `json:"group,omitempty"`
	Check             string             `json:"check,omitempty"`
	ScriptDigest      string             `json:"scriptDigest,omitempty"`
	ScriptType        string             `json:"scriptType,omitempty"`
	IACScript         *IACScriptWork     `json:"iacScript,omitempty"`
	StackStatus       *StackStatusWork   `json:"stackStatus,omitempty"`
	ServiceCheck      *ServiceCheckWork  `json:"serviceCheck,omitempty"`
	Parameters        map[string]string  `json:"parameters,omitempty"`
	Timeout           int                `json:"timeout"`
}

type OperationHeartbeatResponse struct {
	CollectionBinding string `json:"collectionBinding,omitempty"`
	Status            string `json:"status"`
}

type OperationResult struct {
	Success              bool                `json:"success"`
	Canceled             bool                `json:"canceled,omitempty"`
	ExitCode             *int                `json:"exitCode,omitempty"`
	FileMode             string              `json:"fileMode,omitempty"`
	FileUser             string              `json:"fileUser,omitempty"`
	OwnerPrimaryGroup    bool                `json:"ownerPrimaryGroup,omitempty"`
	StageArtifactSkipped bool                `json:"stageArtifactSkipped,omitempty"`
	Message              string              `json:"message"`
	SHA256               string              `json:"sha256,omitempty"`
	IACScript            *IACScriptResult    `json:"iacScript,omitempty"`
	StackStatus          *StackStatusResult  `json:"stackStatus,omitempty"`
	ServiceCheck         *ServiceCheckResult `json:"serviceCheck,omitempty"`
}

func (r OperationResult) Equal(other OperationResult) bool {
	if (r.ExitCode == nil) != (other.ExitCode == nil) {
		return false
	}
	if r.ExitCode != nil && *r.ExitCode != *other.ExitCode {
		return false
	}
	r.ExitCode, other.ExitCode = nil, nil
	leftCheck, rightCheck := r.ServiceCheck, other.ServiceCheck
	if leftCheck == nil && rightCheck != nil || leftCheck != nil && rightCheck == nil {
		return false
	}
	if leftCheck != nil {
		if leftCheck.CheckID != rightCheck.CheckID || leftCheck.CheckType != rightCheck.CheckType ||
			leftCheck.Verdict != rightCheck.Verdict || leftCheck.DurationMS != rightCheck.DurationMS ||
			leftCheck.StatusCode != rightCheck.StatusCode || leftCheck.MatchedInstances != rightCheck.MatchedInstances ||
			leftCheck.FileState != rightCheck.FileState || leftCheck.Message != rightCheck.Message {
			return false
		}
		if (leftCheck.ExitCode == nil) != (rightCheck.ExitCode == nil) {
			return false
		}
		if leftCheck.ExitCode != nil && *leftCheck.ExitCode != *rightCheck.ExitCode {
			return false
		}
	}
	r.ServiceCheck, other.ServiceCheck = nil, nil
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

func ValidOperationPath(s string) bool {
	if len(s) < 2 || len(s) > 1024 || !strings.HasPrefix(s, "/") || strings.ContainsAny(s, "\\\x00\r\n") {
		return false
	}
	return path.Clean(s) == s
}

// BackupSuffix 是覆盖前备份的文件名后缀。备份和目标文件在同一个目录。
func BackupSuffix(id string) string { return ".backup-" + id }

// BackupNote 说明这次覆盖前有没有备份。不带目标路径，隐藏路径的作业也能直接展示。
func BackupNote(id string, existed bool) string {
	if !existed {
		return "目标位置原来没有文件，没有备份"
	}
	return "原文件已在同目录备份，文件名后缀为 " + BackupSuffix(id)
}
