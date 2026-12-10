package ops

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/node"
	"hiops/internal/node/salt"
	"hiops/internal/store"
)

func (s *Service) currentFoundationFile(ctx context.Context, w foundationSaltWork) (node.RegisteredSaltFile, error) {
	var current node.RegisteredSaltFile
	err := s.withFoundationSalt(ctx, w, func(_ *sql.Tx, file node.RegisteredSaltFile) error {
		current = file
		return nil
	})
	return current, err
}

func (s *Service) foundationSaltBackup(ctx context.Context, w foundationSaltWork) error {
	file, err := s.currentFoundationFile(ctx, w)
	if err != nil {
		return err
	}
	backend := s.registeredSalt()
	probe, stop := context.WithTimeout(ctx, 24*time.Second)
	defer stop()
	exists, err := backend.RegisteredFileExists(probe, file.SaltTarget, w.destination)
	message, level := "原文件不存在，继续分发", "success"
	if err != nil {
		message, level = "原文件状态未确认，继续分发", "fail"
	} else if exists {
		var storeErr error
		reserve := func(c context.Context, digest string) (node.SaltBackupReceipt, error) {
			var row node.SaltBackupReceipt
			storeErr = s.withFoundationSalt(c, w, func(tx *sql.Tx, current node.RegisteredSaltFile) error {
				var err error
				row, err = reserveSaltBackupRow(c, tx, w.app, w.actor, current, w.destination, w.backup.String, digest, w.id)
				return err
			})
			return row, storeErr
		}
		out, err := s.runRegisteredBackup(probe, backend, file, w.destination, w.backup.String, false, reserve)
		// Only an upstream failure is a best-effort Foundation backup. A
		// revoked authority, expired claim or unavailable store cannot trigger the next step.
		if storeErr != nil {
			var problem *releaseError
			if !errors.As(storeErr, &problem) || problem.Status != 409 {
				return storeErr
			}
		}
		switch {
		case out == salt.SaltFileSucceeded && err == nil:
			message = "已确认原文件的版本备份"
		case out == salt.SaltFileFailed:
			message, level = "原文件备份失败，继续分发", "fail"
		default:
			message, level = "原文件备份结果未确认，继续分发", "fail"
		}
	}
	return s.withFoundationSalt(ctx, w, func(tx *sql.Tx, _ node.RegisteredSaltFile) error {
		if err := foundationSaltLog(ctx, tx, w, "backup", level, message, map[string]string{"versionPath": w.backup.String}); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"basic_salt_targets SET phase='delivery' WHERE target=$1", w.id)
		return err
	})
}

func (s *Service) foundationSaltDelivery(ctx context.Context, w foundationSaltWork) error {
	return s.withFoundationSalt(ctx, w, func(tx *sql.Tx, current node.RegisteredSaltFile) error {
		if w.child == "" {
			// Persist the platform JID and its parent link together before
			// the existing delivery worker can observe this submission.
			child, err := enqueueSaltFile(ctx, tx, w.app, w.actor,
				node.NewSaltFileDispatch(w.source, w.destination, "", true), []node.RegisteredSaltFile{current})
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"salt_file_jobs SET deadline=$2 WHERE id=$1", child.Job(), w.deadline); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"basic_salt_targets SET salt_job=$2 WHERE target=$1", w.id, child.Job()); err != nil {
				return err
			}
			return foundationSaltLog(ctx, tx, w, "sendFile", "running", "Salt 文件作业已受理", map[string]string{"jid": child.Job()})
		}
		var state, reason string
		err := tx.QueryRowContext(ctx, `SELECT state,reason FROM `+store.LegacyTablePrefix+`salt_file_targets WHERE job=$1 AND asset_id=$2 AND rule_version=$3::uuid`,
			w.child, w.asset, w.rule).Scan(&state, &reason)
		if err != nil {
			return err
		}
		switch state {
		case "succeeded":
			if err := foundationSaltLog(ctx, tx, w, "check_send", "success", "主机上的文件摘要已核对",
				map[string]string{"jid": w.child, "path": w.destination, "sha256": w.digest}); err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"basic_salt_targets SET phase='attributes' WHERE target=$1", w.id)
			return err
		case "failed", "unknown":
			if err := foundationSaltLog(ctx, tx, w, "check_send", "fail", reason, map[string]string{"jid": w.child, "state": state}); err != nil {
				return err
			}
			return finishFoundationSalt(ctx, tx, w, agentproto.OperationResult{Message: reason})
		}
		return nil
	})
}

func (s *Service) foundationSaltAttributes(ctx context.Context, w foundationSaltWork) error {
	file, err := s.currentFoundationFile(ctx, w)
	if err != nil {
		return err
	}
	backend := s.registeredSalt()
	inspect := func() (salt.SaltFileAttributes, error) {
		return backend.InspectRegisteredFileAttributes(ctx, file.SaltTarget, w.destination, w.digest)
	}
	actual, err := inspect()
	if err != nil {
		if errors.Is(err, salt.ErrSaltFileSourceMismatch) || errors.Is(err, salt.ErrSaltFileInvalid) {
			return s.failFoundationSalt(ctx, w, "主机上的文件内容或类型已变化，无法确认文件属性")
		}
		return err
	}
	if w.effectiveOwner == "" || w.effectiveGroup == "" {
		owner, group := actual.Owner, actual.Group
		if w.requested.User != "" {
			owner = w.requested.User
		}
		if w.requested.Group != "" {
			group = w.requested.Group
		}
		return s.withFoundationSalt(ctx, w, func(tx *sql.Tx, _ node.RegisteredSaltFile) error {
			_, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`basic_salt_targets SET effective_owner=$2,effective_group=$3 WHERE target=$1`, w.id, owner, group)
			return err
		})
	}
	want := salt.SaltFileAttributes{Owner: w.effectiveOwner, Group: w.effectiveGroup, Mode: fmt.Sprintf("%04o", w.requested.Mode)}
	ownersMatch := actual.Owner == want.Owner && actual.Group == want.Group
	if w.step == "mode" && !ownersMatch {
		return s.failFoundationSalt(ctx, w, "已确认的文件属主或组发生变化，权限设置未完成")
	}
	if !ownersMatch || w.step == "mode" && actual.Mode != want.Mode {
		if w.attributesStarted {
			// This exact metadata operation may have been delivered by an
			// expired worker. Future attempts only observe it until the deadline.
			return nil
		}
		request := salt.SaltFileAttributes{Owner: want.Owner, Group: want.Group}
		if w.step == "mode" {
			request = salt.SaltFileAttributes{Mode: want.Mode}
		}
		before := func(check context.Context) error {
			return s.withFoundationSalt(check, w, func(tx *sql.Tx, _ node.RegisteredSaltFile) error {
				_, err := tx.ExecContext(check, "UPDATE "+store.LegacyTablePrefix+"basic_salt_targets SET attributes_started=true WHERE target=$1", w.id)
				return err
			})
		}
		result, err := backend.ApplyRegisteredFileAttributes(ctx, file.SaltTarget, w.destination, w.digest, request, before)
		var denied *releaseError
		if errors.As(err, &denied) || errors.Is(err, errFoundationSaltClaimLost) {
			return err
		}
		switch result {
		case salt.SaltFileFailed, salt.SaltFileDigestMismatch:
			return s.failFoundationSalt(ctx, w, "未能确认主机上的文件属主、模式或批准的摘要")
		case salt.SaltFileSucceeded:
			// The adapter verifies each operation. Observe the final complete
			// set, including any attributes this step was meant to preserve.
			actual, err = inspect()
			if err != nil {
				return err
			}
		default:
			return nil
		}
	}
	if actual.Owner != want.Owner || actual.Group != want.Group || w.step == "mode" && actual.Mode != want.Mode {
		return s.failFoundationSalt(ctx, w, "主机回读的文件属性与任务要求不一致")
	}
	return s.withFoundationSalt(ctx, w, func(tx *sql.Tx, _ node.RegisteredSaltFile) error {
		if w.step == "owner" {
			if err := foundationSaltLog(ctx, tx, w, "chown", "success", "已核对文件属主和组",
				map[string]string{"owner": actual.Owner, "group": actual.Group}); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"basic_salt_targets SET attributes_step='mode',attributes_started=false WHERE target=$1", w.id)
			return err
		}
		if err := foundationSaltLog(ctx, tx, w, "chmod", "success", "已核对文件模式及最终摘要",
			map[string]string{"mode": actual.Mode, "sha256": w.digest}); err != nil {
			return err
		}
		if w.requested.OwnerPrimaryGroup {
			return finishFoundationSalt(ctx, tx, w, agentproto.OperationResult{Success: true, FileMode: actual.Mode, FileUser: actual.Owner,
				OwnerPrimaryGroup: true, SHA256: w.digest, Message: w.destination})
		}
		return finishFoundationSalt(ctx, tx, w, agentproto.OperationResult{Success: true, FileMode: actual.Mode, FileUser: actual.Owner,
			SHA256: w.digest, Message: "已验证目标文件、属主、组和权限"})
	})
}
