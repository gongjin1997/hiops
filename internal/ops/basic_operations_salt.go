package ops

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/node/salt"
	"hiops/internal/store"
)

const foundationSaltJobSchemaVersion = 94

const foundationSaltJobSchema = `ALTER TABLE ` + store.LegacyTablePrefix + `basic_targets
 ADD COLUMN transport text NOT NULL DEFAULT 'agent',
 ALTER COLUMN node_id DROP NOT NULL,
 ALTER COLUMN credential_hash DROP NOT NULL,
 ADD CONSTRAINT ` + store.LegacyTablePrefix + `basic_target_transport_identity CHECK (
  (transport='agent' AND node_id IS NOT NULL AND credential_hash IS NOT NULL) OR
  (transport='salt' AND node_id IS NULL AND credential_hash IS NULL AND lease_hash IS NULL));
CREATE TABLE ` + store.LegacyTablePrefix + `basic_salt_targets (
 target text PRIMARY KEY REFERENCES ` + store.LegacyTablePrefix + `basic_targets(id) ON DELETE CASCADE,
 app_id text NOT NULL,
 asset_id text NOT NULL,
 grant_id uuid NOT NULL,
 master_id bigint NOT NULL,
 master_revision bigint NOT NULL,
 minion_id text NOT NULL,
 rule_version uuid NOT NULL,
 source text NOT NULL,
 destination text NOT NULL,
 sha256 text NOT NULL CHECK (sha256 ~ '^[a-f0-9]{64}$'),
 backup_path text,
 salt_job text UNIQUE REFERENCES ` + store.LegacyTablePrefix + `salt_file_jobs(id),
 phase text NOT NULL DEFAULT 'queued' CHECK (phase IN ('queued','backup','delivery','attributes','finished')),
 attributes_started boolean NOT NULL DEFAULT false,
 attributes_step text NOT NULL DEFAULT 'owner' CHECK (attributes_step IN ('owner','mode')),
 effective_owner text,
 effective_group text,
 claim_id text,
 claim_until timestamptz,
 next_attempt timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE UNIQUE INDEX ` + store.LegacyTablePrefix + `basic_salt_backup_version ON ` + store.LegacyTablePrefix + `basic_salt_targets(app_id,asset_id,backup_path)
 WHERE backup_path IS NOT NULL;
CREATE INDEX ` + store.LegacyTablePrefix + `basic_salt_due ON ` + store.LegacyTablePrefix + `basic_salt_targets(app_id,next_attempt,target) WHERE phase<>'finished';
INSERT INTO sys_data_dictionary_t(dic_code,dic_name,dic_parent_code,dic_order_num,created_by,last_updated_by)
 SELECT mode,label,'filePermission',100,'installation','installation'
 FROM (VALUES('0600','-rw-------'),('0640','-rw-r-----'),('0644','-rw-r--r--')) AS modes(mode,label)
 WHERE EXISTS(SELECT 1 FROM sys_data_dictionary_t WHERE dic_code='filePermission')
 ON CONFLICT(dic_code) DO NOTHING;`

type basicSaltTargetPlan struct {
	app, asset, grant, minion, rule string
	master, revision                int64
	source, destination, digest     string
	backup                          sql.NullString
}

func (p basicSaltTargetPlan) insert(ctx context.Context, tx *sql.Tx, targetID string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`basic_salt_targets
 (target,app_id,asset_id,grant_id,master_id,master_revision,minion_id,rule_version,source,destination,sha256,backup_path)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		targetID, p.app, p.asset, p.grant, p.master, p.revision, p.minion, p.rule, p.source, p.destination, p.digest, p.backup)
	return err
}

func (s *Service) resolveBasicSaltTargets(ctx context.Context, tx *sql.Tx, actor, job string, work agentproto.OperationWork, targets []basicTargetPlan) error {
	if !slices.ContainsFunc(targets, func(t basicTargetPlan) bool { return t.transport == "salt" }) {
		return nil
	}
	allowed, err := s.authorizeIACRoute(ctx, tx, actor, originalSaltAPI)
	if err != nil {
		return err
	}
	if !allowed {
		return &releaseError{Status: 403, Message: "当前账号没有此环境应用的 Salt 文件分发权限"}
	}
	if !salt.ValidSaltFileAttributes(salt.SaltFileAttributes{
		Owner: work.User, Group: work.Group, Mode: fmt.Sprintf("%04o", work.Mode),
	}) {
		return basicInvalid("Salt 配置文件的属主、组或读写权限无效")
	}
	var digest string
	err = tx.QueryRowContext(ctx, `SELECT digest FROM `+store.LegacyTablePrefix+`basic_jobs
 WHERE job=$1 AND digest=encode(sha256(payload),'hex')`, job).Scan(&digest)
	if errors.Is(err, sql.ErrNoRows) {
		return basicInvalid("当前环境的源文件摘要与实际上传字节不符")
	}
	if err != nil {
		return err
	}
	return s.withSaltFileTables(ctx, tx, func(control string) error {
		for i := range targets {
			if targets[i].transport == "salt" {
				targets[i].salt, err = s.resolveBasicSaltTarget(ctx, tx, control, targets[i].server, work.Path, digest, work.Backup)
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (s *Service) resolveBasicSaltTarget(ctx context.Context, tx *sql.Tx, control string, server basicServer, destination, digest string, backup bool) (basicSaltTargetPlan, error) {
	plan := basicSaltTargetPlan{app: s.legacyAppID(), destination: destination, digest: digest}
	unregistered := basicInvalid("目标主机未唯一登记在当前环境")
	if !validSaltSelector(server.HostName) {
		return plan, unregistered
	}
	var lockedAsset string
	if backup {
		// Match a prospective asset without taking row locks first. Registration
		// and version backup also acquire the asset lock before locking records.
		err := tx.QueryRowContext(ctx, `SELECT id FROM legacy_cmdb_documents
 WHERE kind='cmdb_host_t' AND payload->>'appid'=$1 AND payload->>'host_name'=$2 AND payload->>'host_innerip'=$3
 ORDER BY id LIMIT 1`, plan.app, server.HostName, server.Address).Scan(&lockedAsset)
		if errors.Is(err, sql.ErrNoRows) {
			return plan, unregistered
		}
		if err != nil {
			return plan, err
		}
		if err = salt.LockSaltAsset(ctx, tx, plan.app, lockedAsset); err != nil {
			return plan, err
		}
	}
	targets, err := salt.SaltTargets(ctx, tx, control, s.legacyProject(), plan.app, server.HostName)
	if errors.Is(err, salt.ErrSaltTargetAmbiguous) {
		return plan, unregistered
	}
	if err != nil {
		return plan, err
	}
	if len(targets) != 1 || targets[0].Name != server.HostName || targets[0].IP != server.Address ||
		(backup && targets[0].AssetID != lockedAsset) {
		return plan, unregistered
	}
	target := targets[0]
	plan.asset, plan.grant, plan.minion = target.AssetID, target.Grant, target.Minion
	plan.master, plan.revision = target.Master.ID, target.Master.Revision
	err = tx.QueryRowContext(ctx, `SELECT source,rule_version::text FROM `+store.LegacyTablePrefix+`salt_file_rules
 WHERE app_id=$1 AND asset_id=$2 AND destination=$3 AND sha256=$4 AND grant_id=$5::uuid AND master_revision=$6
 ORDER BY source COLLATE "C" LIMIT 1 FOR SHARE`, plan.app, plan.asset, destination, digest, plan.grant, plan.revision).
		Scan(&plan.source, &plan.rule)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !salt.ValidSaltFileRule(plan.source, destination, digest) {
		return plan, basicInvalid("目标主机未批准该 Salt 文件路径与上传摘要")
	}
	if err != nil || !backup {
		return plan, err
	}
	version, err := allocateBasicSaltBackupPath(ctx, tx, plan.app, plan.asset, destination)
	if err != nil {
		return plan, err
	}
	plan.backup = sql.NullString{String: version, Valid: true}
	return plan, nil
}

// The caller holds the environment's asset lock while reserving the version.
func allocateBasicSaltBackupPath(ctx context.Context, tx *sql.Tx, app, asset, destination string) (string, error) {
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return "", err
	}
	for stamp := now.UTC(); ; stamp = stamp.Add(time.Second) {
		name := destination + "." + stamp.Format("20060102150405")
		if !salt.ValidSaltFileBackup(destination, name) {
			return "", basicInvalid("当前 Salt 文件目标不能生成有效的版本备份路径")
		}
		var occupied bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`basic_salt_targets WHERE app_id=$1 AND asset_id=$2 AND backup_path=$3)
 OR EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`salt_file_backups WHERE app_id=$1 AND asset_id=$2 AND version_path=$3)
 OR EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`salt_file_rules WHERE app_id=$1 AND asset_id=$2 AND destination=$3)`,
			app, asset, name).Scan(&occupied)
		if err != nil {
			return "", err
		}
		if !occupied {
			return name, nil
		}
	}
}
