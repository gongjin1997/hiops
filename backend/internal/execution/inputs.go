package execution

import (
	"encoding/json"
	"errors"

	"hiops/internal/execution/hoststep"
)

// FileInput 是部署模板与运维作业共同交给节点的分发输入。User 是文件属主。
type FileInput struct {
	Hosts                []string `json:"hosts"`
	Path                 string   `json:"path"`
	UploadID             string   `json:"uploadId,omitempty"`
	RepositoryFileID     string   `json:"repositoryFileId,omitempty"`
	RepositoryFileSHA256 string   `json:"repositoryFileSha256,omitempty"`
	User                 string   `json:"user,omitempty"`
	Group                string   `json:"group,omitempty"`
	Mode                 *int     `json:"mode,omitempty"`
	Backup               bool     `json:"backup,omitempty"`
	Timeout              int      `json:"timeout,omitempty"`
}

// FileMode 区分默认权限和显式的 0000。
func FileMode(mode *int) (uint32, error) {
	if mode == nil {
		return 0600, nil
	}
	if *mode < 0 || *mode > 0777 {
		return 0, errors.New("文件权限应为八进制 0000 到 0777")
	}
	return uint32(*mode), nil
}

// StepOpsCommand is set by the registered-command endpoint only.
const StepOpsCommand = "command-exec"

// StepOpsFile identifies uploaded and repository files admitted by operations.
const StepOpsFile = "file-dispatch"

// Do not expose the sealed admission envelope through stack detail, live run
// queries or event snapshots. It is meaningful only inside the worker.
func (s Step) MarshalJSON() ([]byte, error) {
	type wire Step
	if hoststep.Fields(s.ExecutorType) != nil || s.ExecutorType == "updateConfig" || s.ExecutorType == APICallType ||
		(s.ExecutorType == "script" && s.StepKey == StepOpsCommand) || s.ExecutorType == "sendFile" {
		s.Input = nil
	}
	return json.Marshal(wire(s))
}
