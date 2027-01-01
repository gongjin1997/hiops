package agentproto

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxOperationTimeoutSeconds 是节点领取单个作业允许的最长执行时间。
const MaxOperationTimeoutSeconds = 9999

const OperationPrefix = APIPrefix + "/operations/"

const CheckKind = "check"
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

// MaxHTTPCheckBodyBytes 是平台和节点检查共用的响应读取上限。
const MaxHTTPCheckBodyBytes = 256 << 10

// ScriptBinding 固定任务对应的单条脚本登记，和整个节点登记包的修订分开。
type ScriptBinding struct {
	ScriptID       string `json:"scriptId,omitempty"`
	ScriptRevision int64  `json:"scriptRevision,omitempty"`
	ScriptType     string `json:"scriptType,omitempty"`
	ScriptDigest   string `json:"scriptDigest,omitempty"`
}

func BindScript(id string, revision int64, kind, digest string) ScriptBinding {
	return ScriptBinding{ScriptID: id, ScriptRevision: revision, ScriptType: CanonicalScriptType(kind), ScriptDigest: digest}
}

func (b ScriptBinding) Valid() bool {
	return b.ScriptID != "" && len(b.ScriptID) <= 128 && b.ScriptRevision > 0 &&
		(b.ScriptType == "shell" || b.ScriptType == "python") && sha256HexPattern.MatchString(b.ScriptDigest)
}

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
	ScriptBinding
	ScriptUser     string            `json:"scriptUser,omitempty"`
	ScriptArgs     map[string]string `json:"scriptArgs,omitempty"`
	ExpectExitCode *int              `json:"expectExitCode,omitempty"`
	FilePath       string            `json:"filePath,omitempty"`
	FileSHA256     string            `json:"fileSha256,omitempty"`
	TimeoutSeconds int               `json:"timeoutSeconds,omitempty"`
	Deadline       time.Time         `json:"deadline,omitzero"`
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
		if !w.ScriptBinding.Valid() {
			return false
		}
		if w.ExpectExitCode != nil && (*w.ExpectExitCode < 0 || *w.ExpectExitCode > 255) {
			return false
		}
		return len(w.ScriptArgs) <= MaxScriptParams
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

// 暂存根目录只在保存环境时填默认值，派发和领取都使用计划中的目录。
func ValidStageRoot(root string) bool {
	return len(root) <= 256 && ValidOperationPath(root) && !strings.Contains(root, "..") && root == strings.TrimSpace(root)
}

// 轮询只回传写入能力和对应的路径摘要，不在请求头中传递现场绝对路径。
const StageAccessHeader = "X-HiOPS-Stage-Access"

func StageAccess(root string, writable bool) string {
	sum := sha256.Sum256([]byte(root))
	state := "blocked:"
	if writable {
		state = "writable:"
	}
	return state + hex.EncodeToString(sum[:])
}

func ValidStageAccess(value string) bool {
	state, digest, ok := strings.Cut(value, ":")
	return ok && (state == "writable" || state == "blocked") && sha256HexPattern.MatchString(digest)
}

type StageArtifactWork struct {
	StageRoot  string `json:"stageRoot,omitempty"`
	RelPath    string `json:"relPath"`
	VersionID  string `json:"versionId,omitempty"`
	ArtifactID string `json:"artifactId,omitempty"`
}

// Default file transfers have no fixed execution duration. An explicit step
// timeout remains a hard deadline. The server reclaims a disconnected node.
const TransferLeaseSeconds = 150

type OperationWork struct {
	Collection    *CollectionOptions `json:"collection,omitempty"`
	StageArtifact *StageArtifactWork `json:"stageArtifact,omitempty"`
	ID            string             `json:"id"`
	Lease         string             `json:"lease"`
	Kind          string             `json:"kind"`
	Environment   string             `json:"environment"`
	Path          string             `json:"path,omitempty"`
	Size          int64              `json:"size,omitempty"`
	SHA256        string             `json:"sha256,omitempty"`
	Mode          uint32             `json:"mode,omitempty"`
	Backup        bool               `json:"backup,omitempty"`
	User          string             `json:"user,omitempty"`
	Group         string             `json:"group,omitempty"`
	ScriptBinding
	ServiceCheck *ServiceCheckWork `json:"serviceCheck,omitempty"`
	Parameters   map[string]string `json:"parameters,omitempty"`
	Timeout      int               `json:"timeout"`
}

type OperationHeartbeatResponse struct {
	CollectionBinding string `json:"collectionBinding,omitempty"`
	Status            string `json:"status"`
}

type OperationResult struct {
	Success              bool                `json:"success"`
	Canceled             bool                `json:"canceled,omitempty"`
	ExitCode             *int                `json:"exitCode,omitempty"`
	FileUser             string              `json:"fileUser,omitempty"`
	StageArtifactSkipped bool                `json:"stageArtifactSkipped,omitempty"`
	Message              string              `json:"message"`
	SHA256               string              `json:"sha256,omitempty"`
	ServiceCheck         *ServiceCheckResult `json:"serviceCheck,omitempty"`
}

func (r OperationResult) Equal(other OperationResult) bool { return reflect.DeepEqual(r, other) }

// OperationReport preserves field presence when decoding a node receipt.
// An omitted success flag is not a failure, and a missing exit code cannot
// confirm that a registered script ran successfully.
type OperationReport struct {
	OperationResult
	ReportedSuccess  *bool           `json:"success"`
	ReportedExitCode json.RawMessage `json:"exitCode"`
}

func (r OperationReport) Result(script bool) (OperationResult, bool) {
	out := r.OperationResult
	if r.ReportedSuccess == nil || *r.ReportedSuccess && out.Canceled {
		return OperationResult{}, false
	}
	out.Success = *r.ReportedSuccess
	if len(r.ReportedExitCode) == 0 {
		// A process that never started or was interrupted may have no exit code.
		return out, !script || !out.Success
	}
	if !script || out.Canceled || json.Unmarshal(r.ReportedExitCode, &out.ExitCode) != nil || out.ExitCode == nil {
		return OperationResult{}, false
	}
	code := *out.ExitCode
	return out, code >= 0 && code <= 255 && out.Success == (code == 0)
}

func (r OperationResult) Status() string {
	if r.Success {
		return "success"
	}
	if r.Canceled {
		return "canceled"
	}
	return "fail"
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
