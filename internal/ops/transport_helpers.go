package ops

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/hostaction"
)

// RepositoryFileFingerprint separates these sendfile receipts from inline
// transfers. It is assigned by the server, never supplied by a node.
const RepositoryFileFingerprint = "ops-repository-file-v1/"

// 只放行节点程序固定格式的备份说明（agentproto.BackupNote），其他文字可能带目标路径。
var repositoryBackupNote = regexp.MustCompile(`^(目标位置原来没有文件，没有备份|原文件已在同目录备份，文件名后缀为 \.backup-[0-9A-Za-z_-]{1,128})$`)

func PublicStackConfigResult(fingerprint string, out agentproto.OperationResult) agentproto.OperationResult {
	if strings.HasPrefix(fingerprint, hostaction.Prefix) {
		return hostaction.Project(out)
	}
	// Called both after digest verification for the first receipt and for
	// comparing retries with the persisted projection. A node's message can
	// contain the target path, including on a successful transfer.
	if strings.HasPrefix(fingerprint, RepositoryFileFingerprint) {
		if out.Success && out.Canceled {
			// An inconsistent retry must never match a valid terminal state.
			return agentproto.OperationResult{Message: "仓库文件分发状态无效"}
		}
		if out.Success {
			message := "仓库文件已分发"
			if i := strings.LastIndex(out.Message, "；"); i >= 0 {
				if note := out.Message[i+len("；"):]; repositoryBackupNote.MatchString(note) {
					message += "；" + note
				}
			}
			return agentproto.OperationResult{Success: true, SHA256: out.SHA256, Message: message}
		}
		if out.Canceled {
			return agentproto.OperationResult{Canceled: true, Message: "仓库文件分发已取消"}
		}
		return agentproto.OperationResult{Message: "仓库文件分发失败"}
	}
	return out
}

func publicStackConfigResult(fingerprint string, out agentproto.OperationResult) agentproto.OperationResult {
	return PublicStackConfigResult(fingerprint, out)
}

func ReadServiceCheckWork(ctx context.Context, tx *sql.Tx, job string) (agentproto.ServiceCheckWork, error) {
	var raw []byte
	var meta agentproto.ServiceCheckWork
	err := tx.QueryRowContext(ctx, `SELECT parameters->'serviceCheck' FROM ops_basic_jobs
 WHERE job=$1 AND starts_with(fingerprint,$2)`, job, ServiceCheckFingerprintPrefix).Scan(&raw)
	if err != nil {
		return meta, err
	}
	err = json.Unmarshal(raw, &meta)
	return meta, err
}

func readServiceCheckWork(ctx context.Context, tx *sql.Tx, job string) (agentproto.ServiceCheckWork, error) {
	return ReadServiceCheckWork(ctx, tx, job)
}
