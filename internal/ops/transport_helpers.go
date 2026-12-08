package ops

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/deploy"
	execpkg "hiops/internal/exec"
	"hiops/internal/store"
)

const StackStatusFingerprint = "stack-status-v1/"

const stackStatusFingerprint = StackStatusFingerprint

func IACFileWork(plan deploy.IACFileHandoff) agentproto.OperationWork {
	return agentproto.OperationWork{Path: plan.Target, User: plan.User, Mode: plan.Mode, OwnerPrimaryGroup: true, Timeout: plan.Timeout}
}

func iacFileWork(plan deploy.IACFileHandoff) agentproto.OperationWork {
	return IACFileWork(plan)
}

func LoadModelScriptOutputs(ctx context.Context, tx *sql.Tx, job string) ([]string, error) {
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(parameters->'modelScript'->'Outputs','[]'::jsonb) FROM `+store.LegacyTablePrefix+`basic_jobs WHERE job=$1`, job).Scan(&raw); err != nil {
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

func PublicStackConfigResult(fingerprint string, out agentproto.OperationResult) agentproto.OperationResult {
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

func ModelFileClaimMatches(claim BasicClaim, order deploy.ModelFileOrder) bool {
	if claim.digest != order.SHA256 || claim.pathname != order.Target || claim.fileUser != order.User || !claim.requiresOwner {
		return false
	}
	if order.StackConfig == nil {
		return true
	}
	mode, err := strconv.ParseUint(claim.fileMode, 10, 32)
	return err == nil && uint32(mode) == order.Mode && order.StackConfig.Size == claim.size
}

func modelFileClaimMatches(claim basicClaim, order deploy.ModelFileOrder) bool {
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
	fail(w, http.StatusBadRequest, "模型文件回执字段重复、缺失或无效")
	return false
}

func readModelFileReceipt(w http.ResponseWriter, r *http.Request, out *agentproto.OperationResult) bool {
	return ReadModelFileReceipt(w, r, out)
}

func ReadStackStatusWork(ctx context.Context, tx *sql.Tx, job string, meta *agentproto.StackStatusWork) (bool, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT parameters->'stackStatus' FROM `+store.LegacyTablePrefix+`basic_jobs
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
	err := tx.QueryRowContext(ctx, `SELECT parameters->'serviceCheck' FROM `+store.LegacyTablePrefix+`basic_jobs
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
	fail(w, http.StatusBadRequest, "堆栈状态回执字段重复、缺失或无效")
	return false
}

func readStackStatusReceipt(w http.ResponseWriter, r *http.Request, out *agentproto.OperationResult) bool {
	return ReadStackStatusReceipt(w, r, out)
}
