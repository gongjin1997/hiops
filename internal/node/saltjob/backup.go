package saltjob

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/node/salt"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"net/http"
	"strconv"
	"time"
)

type saltBackupReceipt struct {
	claim, digest, state string
	live, created        bool
}

// The caller owns the environment session and the original path's current
// grant and rule. The version remains reserved even after a host is rebound.
// Only the transaction that creates the receipt may issue file.copy.
func (a originalAgentAPI) ReserveSaltBackup(r *http.Request, scope saltScope, file registeredSaltFile, original, version, digest string) (saltBackupReceipt, error) {
	var out saltBackupReceipt
	tx, err := a.saltFileTx(r)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	ctx, s := r.Context(), a.server
	app, actor := s.LegacyAppID(), r.Header.Get("userid")
	err = s.WithSaltFileTables(ctx, tx, func(control string) error {
		if err := salt.LockSaltAsset(ctx, tx, app, file.AssetID); err != nil {
			return err
		}
		pinned := saltPresenceTarget{file.Name, &file.Grant, &file.rule}
		if _, err := s.resolveSaltFileDestination(ctx, tx, control, scope, pinned, original); err != nil {
			return err
		}
		var e error
		out, e = ReserveSaltBackupRow(ctx, tx, app, actor, file, original, version, digest, "")
		return e
	})
	if err == nil && out.created {
		err = auditpkg.Record(ctx, tx, s.LegacyProject(), actor, "legacy.salt.file.backup", out.claim)
	}
	if err != nil {
		return out, err
	}
	return out, tx.Commit()
}

// The caller holds the current environment's asset lock and has revalidated
// the actor, file rule, binding and master revision in this transaction.
func ReserveSaltBackupRow(ctx context.Context, tx *sql.Tx, app, actor string, file registeredSaltFile, original, version, digest, foundationTarget string) (saltBackupReceipt, error) {
	return reserveSaltBackupRow(ctx, tx, app, actor, file, original, version, digest, foundationTarget, "")
}

// A console worker already owns its submitting row. Only that exact job
// may exclude it from the competing-delivery check.
func reserveSaltBackupRow(ctx context.Context, tx *sql.Tx, app, actor string, file registeredSaltFile, original, version, digest, foundationTarget, ownJob string) (saltBackupReceipt, error) {
	var out saltBackupReceipt
	var same bool
	err := tx.QueryRowContext(ctx, `SELECT claim_id,source_sha256,state,deadline>clock_timestamp(),
 (grant_id=$4::uuid AND rule_version=$5::uuid AND master_revision=$6 AND original_path=$7)
 FROM node_salt_file_backups WHERE app_id=$1 AND asset_id=$2 AND version_path=$3 FOR SHARE`, app, file.AssetID, version, file.Grant, file.rule, file.Master.Revision, original).Scan(&out.claim, &out.digest, &out.state, &out.live, &same)
	if err == nil {
		if !same {
			return out, &httpx.ReleaseError{Status: 409, Message: "该备份路径属于其他归属或规则版本"}
		}
		return out, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	var heldForOther bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM node_basic_salt_targets p
 JOIN ops_basic_targets t ON t.id=p.target WHERE p.app_id=$1 AND p.asset_id=$2 AND p.target<>$4
 AND (p.backup_path=$3 OR (p.destination=$5 AND t.status='running' AND p.phase IN ('backup','delivery','attributes'))))`, app, file.AssetID, version, foundationTarget, original).Scan(&heldForOther); err != nil {
		return out, err
	}
	if heldForOther {
		return out, &httpx.ReleaseError{Status: 409, Message: "相关文件或备份版本已由文件分发作业预约"}
	}
	var occupied, active bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM node_salt_file_rules
 WHERE app_id=$1 AND asset_id=$2 AND destination=$3),
 EXISTS(SELECT 1 FROM node_salt_file_targets t JOIN node_salt_file_jobs j ON t.job=j.id
 WHERE j.app_id=$1 AND t.asset_id=$2 AND j.id<>$5 AND ((j.destination IN ($3,$4) AND t.state IN ('submitting','accepted','checking'))
 OR t.backup_path=$3))`, app, file.AssetID, version, original, ownJob).Scan(&occupied, &active)
	if err != nil {
		return out, err
	}
	if occupied {
		return out, &httpx.ReleaseError{Status: 409, Message: "备份路径已登记为分发目标"}
	}
	if active {
		return out, &httpx.ReleaseError{Status: 409, Message: "相关文件分发正在执行，请在取得回执后重试"}
	}
	if digest == "" {
		return out, nil
	}
	out = saltBackupReceipt{claim: store.UID(), digest: digest, state: "copying", live: true, created: true}
	_, err = tx.ExecContext(ctx, `INSERT INTO node_salt_file_backups
 (app_id,asset_id,original_path,version_path,grant_id,master_revision,rule_version,actor,source_sha256,claim_id,state)
 VALUES($1,$2,$3,$4,$5::uuid,$6,$7::uuid,$8,$9,$10,'copying')`, app, file.AssetID, original, version, file.Grant, file.Master.Revision, file.rule, actor, digest, out.claim)
	return out, err
}

func (s *Service) FinishSaltBackup(ctx context.Context, asset, version, claim, state string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE node_salt_file_backups SET state=$1,updated_at=clock_timestamp()
 WHERE app_id=$2 AND asset_id=$3 AND version_path=$4 AND claim_id=$5 AND state IN ('copying','unknown')`, state, s.LegacyAppID(), asset, version, claim)
	return err
}

// A repeated timestamp can only verify the saved version. It must never copy
// the now-current file again, including after a dropped response or restart.
func (a originalAgentAPI) BackupSaltTarget(r *http.Request, scope saltScope, file registeredSaltFile, original, version string, verifyOnly bool) (salt.SaltFileResult, error) {
	reserve := func(ctx context.Context, digest string) (saltBackupReceipt, error) {
		return a.ReserveSaltBackup(r.WithContext(ctx), scope, file, original, version, digest)
	}
	return a.server.RunRegisteredBackup(r.Context(), a.salt, file, original, version, verifyOnly, reserve)
}

func (s *Service) RunRegisteredBackup(ctx context.Context, backend *salt.SaltBackend, file registeredSaltFile, original, version string, verifyOnly bool, reserve func(context.Context, string) (saltBackupReceipt, error)) (salt.SaltFileResult, error) {
	const pending, failed, success = salt.SaltFilePending, salt.SaltFileFailed, salt.SaltFileSucceeded
	row, err := reserve(ctx, "")
	if err != nil {
		return pending, err
	}
	if row.claim == "" {
		if verifyOnly {
			return pending, &httpx.ReleaseError{Status: 404, Message: "没有找到此文件版本的备份受理记录"}
		}
		digest, err := backend.RegisteredFileBackupDigest(ctx, file.SaltTarget, original)
		if errors.Is(err, salt.ErrSaltFileInvalid) {
			return failed, nil
		}
		if err != nil {
			return pending, err
		}
		row, err = reserve(ctx, digest)
		if err != nil {
			return pending, err
		}
	}
	persist := func(state string) error {
		save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
		defer cancel()
		return s.FinishSaltBackup(save, file.AssetID, version, row.claim, state)
	}
	if !row.created {
		if row.state == "failed" {
			return failed, nil
		}
		result, err := backend.VerifyRegisteredFileBackup(ctx, file.SaltTarget, original, version, row.digest)
		if err == nil && result == success {
			if row.state != "succeeded" {
				err = persist("succeeded")
			}
			return success, err
		}
		if row.state == "copying" && !row.live {
			if saveErr := persist("unknown"); saveErr != nil {
				return pending, saveErr
			}
		}
		return pending, err
	}
	confirm := func(check context.Context) error {
		active, err := reserve(check, "")
		if err != nil {
			return err
		}
		if active.claim != row.claim || active.state != "copying" || !active.live {
			return &httpx.ReleaseError{Status: 409, Message: "备份受理记录已变化或已过期"}
		}
		return nil
	}
	result, err := backend.BackupRegisteredFile(ctx, file.SaltTarget, original, version, row.digest, confirm)
	state := "unknown"
	switch {
	case result == success && err == nil:
		state = "succeeded"
	case result == failed || result == salt.SaltFileDigestMismatch:
		state = "failed"
		result = failed
	}
	if saveErr := persist(state); saveErr != nil {
		return pending, saveErr
	}
	var denied *httpx.ReleaseError
	if state == "failed" && !errors.As(err, &denied) {
		return failed, nil
	}
	return result, err
}

func (a originalAgentAPI) SaltFileBackup(w http.ResponseWriter, r *http.Request, scope saltScope, in saltActionInput) {
	targets, err := saltLocalFileTargets(in, 2)
	if err != nil {
		OriginalAgentFailure(w, err)
		return
	}
	original, version := in.Args[0], in.Args[1]
	if !salt.ValidSaltFileBackup(original, version) {
		OriginalAgentResult(w, 422, nil, "备份路径须为已登记目标加上有效的年月日时分秒后缀")
		return
	}
	files, err := a.ReadSaltFilePresence(r, scope, targets, original)
	if err != nil {
		OriginalAgentFailure(w, err)
		return
	}
	ctx, cancel := contextWithSaltDeadline(r)
	defer cancel()
	values := httpx.PortalInput{}
	for i := range files {
		file := &files[i]
		targets[i] = saltPresenceTarget{file.Name, &file.Grant, &file.rule}
		if ctx.Err() != nil {
			continue
		}
		result, err := a.BackupSaltTarget(r.WithContext(ctx), scope, *file, original, version, in.VerifyOnly)
		var denied *httpx.ReleaseError
		if errors.As(err, &denied) {
			OriginalAgentFailure(w, err)
			return
		}
		if err == nil && (result == salt.SaltFileSucceeded || result == salt.SaltFileFailed) {
			values[file.Name] = strconv.FormatBool(result == salt.SaltFileSucceeded)
		}
	}
	if _, err := a.ReadSaltFilePresence(r, scope, targets, original); err != nil {
		OriginalAgentFailure(w, err)
		return
	}
	writeSaltFileValues(w, values, len(values) != len(files), "部分已登记文件的版本备份尚未确认")
}
