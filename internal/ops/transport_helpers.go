package ops

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/hostaction"
	execpkg "hiops/internal/exec"
	"hiops/internal/httpx"
)

const StackStatusFingerprint = "stack-status-v1/"

const stackStatusFingerprint = StackStatusFingerprint

func IACFileWork(plan contract.IACFileHandoff) agentproto.OperationWork {
	return agentproto.OperationWork{Path: plan.Target, User: plan.User, Mode: plan.Mode, OwnerPrimaryGroup: true, Timeout: plan.Timeout}
}

func iacFileWork(plan contract.IACFileHandoff) agentproto.OperationWork {
	return IACFileWork(plan)
}

func LoadModelScriptOutputs(ctx context.Context, tx *sql.Tx, job string) ([]string, error) {
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(parameters->'modelScript'->'Outputs','[]'::jsonb) FROM ops_basic_jobs WHERE job=$1`, job).Scan(&raw); err != nil {
		return nil, err
	}
	var names []string
	if err := json.Unmarshal(raw, &names); err != nil {
		return nil, err
	}
	return names, nil
}

func loadModelScriptOutputs(ctx context.Context, tx *sql.Tx, job string) ([]string, error) {
	return LoadModelScriptOutputs(ctx, tx, job)
}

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
	if !out.Success && strings.HasPrefix(fingerprint, stackConfigFileFingerprintPrefix) {
		return agentproto.OperationResult{Message: "节点未确认堆栈配置文件落地"}
	}
	return out
}

func publicStackConfigResult(fingerprint string, out agentproto.OperationResult) agentproto.OperationResult {
	return PublicStackConfigResult(fingerprint, out)
}

func ModelFileDownloadStarted(receipt []byte) bool {
	var marker struct {
		DownloadedAllowed bool `json:"downloadAllowed"`
	}
	return json.Unmarshal(receipt, &marker) == nil && marker.DownloadedAllowed
}

func modelFileDownloadStarted(receipt []byte) bool {
	return ModelFileDownloadStarted(receipt)
}

func ModelFileClaimMatches(claim BasicClaim, order contract.ModelFileOrder) bool {
	if claim.digest != order.SHA256 || claim.pathname != order.Target || claim.fileUser != order.User || !claim.requiresOwner {
		return false
	}
	if order.StackConfig == nil {
		return true
	}
	mode, err := strconv.ParseUint(claim.fileMode, 10, 32)
	return err == nil && uint32(mode) == order.Mode && order.StackConfig.Size == claim.size
}

func modelFileClaimMatches(claim basicClaim, order contract.ModelFileOrder) bool {
	return ModelFileClaimMatches(claim, order)
}

func ReadModelFileReceipt(w http.ResponseWriter, r *http.Request, out *agentproto.OperationResult) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 512<<10))
	if err == nil && utf8.Valid(raw) {
		fields, fieldsErr := execpkg.IACReceiptFields(raw, "success", "message", "sha256", "fileUser", "fileMode", "ownerPrimaryGroup")
		if fieldsErr == nil && (string(fields["success"]) == "true" || string(fields["success"]) == "false") &&
			execpkg.IACJSONString(fields["message"]) && json.Unmarshal(raw, out) == nil {
			return true
		}
	}
	httpx.Fail(w, http.StatusBadRequest, "模型文件回执字段重复、缺失或无效")
	return false
}

func readModelFileReceipt(w http.ResponseWriter, r *http.Request, out *agentproto.OperationResult) bool {
	return ReadModelFileReceipt(w, r, out)
}

func ReadStackStatusWork(ctx context.Context, tx *sql.Tx, job string, meta *agentproto.StackStatusWork) (bool, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT parameters->'stackStatus' FROM ops_basic_jobs
 WHERE job=$1 AND starts_with(fingerprint,$2)`, job, stackStatusFingerprint).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, meta)
	}
	return err == nil, err
}

func readStackStatusWork(ctx context.Context, tx *sql.Tx, job string, meta *agentproto.StackStatusWork) (bool, error) {
	return ReadStackStatusWork(ctx, tx, job, meta)
}

func ReadServiceCheckWork(ctx context.Context, tx *sql.Tx, job string) (agentproto.ServiceCheckWork, error) {
	var raw []byte
	var meta agentproto.ServiceCheckWork
	err := tx.QueryRowContext(ctx, `SELECT parameters->'serviceCheck' FROM ops_basic_jobs
 WHERE job=$1 AND starts_with(fingerprint,$2)`, job, serviceCheckFingerprintPrefix).Scan(&raw)
	if err != nil {
		return meta, err
	}
	err = json.Unmarshal(raw, &meta)
	return meta, err
}

func readServiceCheckWork(ctx context.Context, tx *sql.Tx, job string) (agentproto.ServiceCheckWork, error) {
	return ReadServiceCheckWork(ctx, tx, job)
}

func TryStackStatusWriteLock(ctx context.Context, tx *sql.Tx) (bool, error) {
	var locked bool
	err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended(current_schema() || ':hiops-appmodel',0))").Scan(&locked)
	return locked, err
}

func tryStackStatusWriteLock(ctx context.Context, tx *sql.Tx) (bool, error) {
	return TryStackStatusWriteLock(ctx, tx)
}

func ReadStackStatusReceipt(w http.ResponseWriter, r *http.Request, out *agentproto.OperationResult) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2048))
	if err == nil {
		var fields, status map[string]json.RawMessage
		fields, err = execpkg.IACReceiptFields(raw, "success", "message", "stackStatus")
		if err == nil && len(fields) == 3 && (string(fields["success"]) == "true" || string(fields["success"]) == "false") &&
			string(fields["message"]) == "\"\"" {
			status, err = execpkg.IACReceiptFields(fields["stackStatus"], "serviceId", "selector", "state")
			if err == nil && len(status) == 3 && execpkg.IACJSONString(status["serviceId"]) && execpkg.IACJSONString(status["selector"]) &&
				execpkg.IACJSONString(status["state"]) && json.Unmarshal(raw, out) == nil {
				return true
			}
		}
	}
	httpx.Fail(w, http.StatusBadRequest, "堆栈状态回执字段重复、缺失或无效")
	return false
}

func readStackStatusReceipt(w http.ResponseWriter, r *http.Request, out *agentproto.OperationResult) bool {
	return ReadStackStatusReceipt(w, r, out)
}
