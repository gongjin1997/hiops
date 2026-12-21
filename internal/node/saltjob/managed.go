package saltjob

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/node/salt"
)

// The API and the worker check the same environment authority. The legacy
// deployment check alone also allows operators, not just Salt managers.
func LockManagedActor(ctx context.Context, tx *sql.Tx, env, actor string, write bool) error {
	var admin bool
	err := tx.QueryRowContext(ctx, `SELECT u.is_admin FROM iam_users u JOIN env_environments e ON e.id=$1
 WHERE u.id=$2 AND u.account_status='active' AND e.deleted_at IS NULL AND (NOT $3 OR NOT e.maintenance_readonly)
 FOR SHARE OF u,e`, env, actor, write).Scan(&admin)
	if err == nil && !admin {
		var level string
		err = tx.QueryRowContext(ctx, `SELECT level FROM iam_memberships WHERE project_id=$1 AND user_id=$2 AND level='manage' FOR SHARE`, env, actor).Scan(&level)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return &httpx.ReleaseError{Status: 403, Message: "当前环境或 Salt 管理权限已失效"}
	}
	return err
}

type ManagedFileSelection struct {
	AssetID        string `json:"assetId" label:"主机资产编号" required:"true"`
	BindingVersion string `json:"bindingVersion" label:"归属修订" required:"true"`
	MasterRevision int64  `json:"masterRevision" label:"主控修订" required:"true" minimum:"1"`
	RuleVersion    string `json:"ruleVersion" label:"受管文件规则修订" required:"true"`
}

var managedChanged = &httpx.ReleaseError{Status: 409, Message: "归属或文件登记已变更，请刷新后重试"}
var managedBlocked = &httpx.ReleaseError{Status: 403, Message: "所选主机不在当前 Salt 授权范围内，请复核资产和执行通道"}

// SaltTargets excludes name/address collisions. A native node linked by
// immutable ID only is also a conflict, even after an address change.
func checkManagedChannel(ctx context.Context, tx *sql.Tx, env, app, asset string) error {
	var conflict bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM node_agents n JOIN cmdb_instances h
 ON h.kind='cmdb_host_t' AND h.id=$3 AND h.payload->>'appid'=$2
 WHERE n.project_id=$1 AND (n.host_asset_id=h.id OR n.id=h.payload->>'go_node_id'))`, env, app, asset).Scan(&conflict)
	if err != nil {
		return err
	}
	if conflict {
		return managedBlocked
	}
	return nil
}

func resolveManaged(ctx context.Context, tx *sql.Tx, control, env, app string, target ManagedFileSelection) (registeredSaltFile, string, string, error) {
	var t registeredSaltFile
	var source, destination, name string
	err := tx.QueryRowContext(ctx, `SELECT r.source,r.destination,r.sha256,r.rule_version::text,b.host_name
 FROM node_salt_file_rules r JOIN node_salt_minion_bindings b USING(app_id,asset_id,grant_id)
 JOIN node_salt_masters m ON m.id=b.master_id AND m.revision=r.master_revision
 WHERE r.app_id=$1 AND r.asset_id=$2 AND r.grant_id::text=$3 AND r.master_revision=$4 AND r.rule_version::text=$5
 FOR SHARE OF r,b,m`, app, target.AssetID, target.BindingVersion, target.MasterRevision, target.RuleVersion).Scan(&source, &destination, &t.digest, &t.rule, &name)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !salt.ValidSaltFileRule(source, destination, t.digest) {
		return t, "", "", managedChanged
	}
	if err != nil {
		return t, "", "", err
	}
	active, err := salt.SaltTargets(ctx, tx, control, env, app, name)
	if err != nil && !errors.Is(err, salt.ErrSaltTargetAmbiguous) {
		return t, "", "", err
	}
	if len(active) != 1 || active[0].AssetID != target.AssetID || active[0].Grant != target.BindingVersion || active[0].Master.Revision != target.MasterRevision {
		return t, "", "", managedBlocked
	}
	t.SaltTarget = active[0]
	return t, source, destination, checkManagedChannel(ctx, tx, env, app, t.AssetID)
}

// Lock in asset order even when two operators select opposite orders. All
// checks and inserts run in the caller's transaction, including replay.
func EnqueueManagedFiles(ctx context.Context, tx *sql.Tx, control, env, app, actor, key string, backup bool, selected []ManagedFileSelection) (string, bool, error) {
	ids := make([]string, len(selected))
	for j, t := range selected {
		ids[j] = t.AssetID
	}
	slices.Sort(ids)
	if len(ids) == 0 || len(ids) > salt.MaxSaltTargets || len(slices.Compact(ids)) != len(selected) {
		return "", false, &httpx.ReleaseError{Status: 422, Message: "请选择 1 至 32 台不同主机"}
	}
	for _, id := range ids {
		if err := salt.LockSaltAsset(ctx, tx, app, id); err != nil {
			return "", false, err
		}
	}
	var files []registeredSaltFile
	in := saltFileDispatch{requestKey: key, makeDirs: true}
	for _, sel := range selected {
		t, source, dest, err := resolveManaged(ctx, tx, control, env, app, sel)
		if err != nil {
			return "", false, err
		}
		if len(files) > 0 && (source != in.source || dest != in.destination || t.digest != files[0].digest) {
			return "", false, &httpx.ReleaseError{Status: 422, Message: "同批主机须登记相同的来源、目标和摘要"}
		}
		in.source, in.destination = source, dest
		files = append(files, t)
	}
	job, err := dispatchSaltFiles(ctx, tx, env, app, actor, in, files, &backup)
	if err != nil || !job.created {
		return job.job, false, err
	}

	// An idempotent replay never reserves a second version. A different
	// request key cannot race an unfinished delivery to the same path.
	var version string
	if backup {
		version = in.destination + "." + time.Now().UTC().Format("20060102150405")
		if !salt.ValidSaltFileBackup(in.destination, version) {
			return "", false, &httpx.ReleaseError{Status: 422, Message: "目标文件名过长，无法生成备份路径"}
		}
	}
	for _, id := range ids {
		var busy bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT FROM node_salt_file_targets t JOIN node_salt_file_jobs j ON j.id=t.job
 WHERE j.app_id=$1 AND t.asset_id=$2 AND j.id<>$3 AND (
 (t.state IN ('ready','submitting','accepted','checking') AND j.destination IN ($4,$5))
 OR t.backup_path IN ($4,$5)))
 OR EXISTS(SELECT FROM node_salt_file_backups WHERE app_id=$1 AND asset_id=$2 AND
 (version_path IN ($4,$5) OR (original_path=$4 AND state='copying' AND deadline>clock_timestamp())))
 OR EXISTS(SELECT FROM node_salt_file_rules WHERE app_id=$1 AND asset_id=$2 AND destination=$5)
 OR EXISTS(SELECT FROM node_basic_salt_targets p JOIN ops_basic_targets t ON t.id=p.target
 WHERE p.app_id=$1 AND p.asset_id=$2 AND (p.backup_path IN ($4,$5) OR
 (p.destination IN ($4,$5) AND t.status='running' AND p.phase IN ('backup','delivery','attributes'))))`, app, id, job.job, in.destination, sql.NullString{String: version, Valid: backup}).Scan(&busy)
		if err != nil {
			return "", false, err
		}
		if busy {
			return "", false, &httpx.ReleaseError{Status: 409, Message: "目标或备份路径已被占用，请先核对已有作业"}
		}
	}
	if backup {
		if _, err = tx.ExecContext(ctx, `UPDATE node_salt_file_targets SET backup_path=$1 WHERE job=$2`, version, job.job); err != nil {
			return "", false, err
		}
	}
	return job.job, true, nil
}

var errManagedBackup = errors.New("受管文件备份未确认")

// This hook runs after source verification and before cp.get_file. A 401
// retry re-verifies the same named version and never copies a second time.
func (s *Service) prepareManagedBackup(ctx context.Context, w saltFileWork, target registeredSaltFile) error {
	if !salt.ValidSaltFileBackup(w.destination, w.backupPath) {
		return errManagedBackup
	}
	reserve := func(ctx context.Context, digest string) (saltBackupReceipt, error) {
		var row saltBackupReceipt
		tx, err := s.controlDB().BeginTx(ctx, nil)
		if err != nil {
			return row, err
		}
		defer tx.Rollback()
		if _, err = s.saltFileAuthority(ctx, tx, w); err != nil {
			return row, err
		}
		err = s.RoleEnvironmentSQL(ctx, tx, s.LegacyProject(), func() error {
			var err error
			row, err = reserveSaltBackupRow(ctx, tx, w.app, w.actor, target, w.destination, w.backupPath, digest, "", w.job)
			return err
		})
		if err != nil {
			return row, err
		}
		if row.created {
			if err = auditpkg.Record(ctx, tx, s.LegacyProject(), w.actor, "node.salt.managed_file.backup", w.job+"/"+w.asset); err != nil {
				return row, err
			}
		}
		if err = tx.Commit(); err != nil {
			return row, err
		}
		// file.copy rechecks authority while this exact claim is still
		// copying. Exclude only the claim created by this invocation, and
		// only for its reserved path. Never adopt another writer's claim.
		if row.created {
			w.backupClaim = row.claim
		}
		return row, nil
	}
	result, err := s.RunRegisteredBackup(ctx, s.RegisteredSalt(), target, w.destination, w.backupPath, false, reserve)
	if err != nil || result != salt.SaltFileSucceeded {
		return errManagedBackup
	}
	// The original may have been changed independently during backup.
	// Refuse to overwrite anything other than the version just protected.
	row, err := reserve(ctx, "")
	if err != nil || row.state != "succeeded" {
		return errManagedBackup
	}
	current, err := s.RegisteredSalt().RegisteredFileBackupDigest(ctx, target.SaltTarget, w.destination)
	if err != nil || current != row.digest {
		return errManagedBackup
	}
	return nil
}
