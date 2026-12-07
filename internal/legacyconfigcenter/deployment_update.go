package legacyconfigcenter

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"
)

type DeploymentConfigRejection string

func (e DeploymentConfigRejection) Error() string { return string(e) }

const DeploymentConfigUpdatePath = ManagerPrefix + "/updateConfByApp"

// TryLockDeploymentConfigs lets a persistent model leave its graph lock and
// retry later while an HTTP writer owns the selected environment's table.
func TryLockDeploymentConfigs(ctx context.Context, tx *sql.Tx) (bool, error) {
	const tryLock = `SELECT CASE WHEN pg_try_advisory_xact_lock_shared(` + configCompatibilityLock + `)
 THEN pg_try_advisory_xact_lock(` + configLockNamespace + `,` + configTableLockID + `) ELSE false END`
	var acquired bool
	err := tx.QueryRowContext(ctx, tryLock).Scan(&acquired)
	return acquired, err
}

// UpdateDeploymentConfigs applies the model's value updates in the caller's
// environment transaction. The caller must authorize the original action and
// this configuration write for the authenticated job actor before calling it.
func UpdateDeploymentConfigs(ctx context.Context, tx *sql.Tx, opts Options, ownerApp, actor, labelID string, rows []map[string]any) error {
	if tx == nil || ownerApp == "" || actor == "" {
		return DeploymentConfigRejection("配置更新的应用或执行账号无效")
	}
	if err := lockConfigCenterWrites(ctx, tx); err != nil {
		return err
	}
	return updateDeploymentConfigValues(ctx, tx, opts, ownerApp, labelID, rows, time.Now().Format("2006-01-02 15:04:05"), true)
}

func updateDeploymentConfigValues(ctx context.Context, db dbRunner, opts Options, ownerApp, labelID string, rows []document, now string, strict bool) error {
	if len(rows) == 0 {
		if strict {
			return DeploymentConfigRejection("configs参数不能为空!")
		}
		return nil
	}
	type changeset struct {
		id    string
		row   document
		index int
	}
	changes := make([]changeset, 0, len(rows))
	ids := make([]string, 0, len(rows))
	for i, input := range rows {
		for _, field := range []string{"pid", "value"} {
			if text(input[field]) == "" {
				return DeploymentConfigRejection(fmt.Sprintf("configs[%d].%s参数不能为空!", i, field))
			}
		}
		id := text(input["pid"])
		if strings.TrimSpace(id) == "" {
			if strict {
				return DeploymentConfigRejection(fmt.Sprintf("configs[%d].pid参数不能为空!", i))
			}
			// The original DAO skips blank IDs after the HTTP validator.
			continue
		}
		changes = append(changes, changeset{id, input, i})
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}

	// Read only parameters linked to a current label of this application. Both
	// rows stay stable until the transaction, including the model receipt, ends.
	matched, err := db.QueryContext(ctx, `SELECT p.id,coalesce(p.payload->>'type',''),l.id
 FROM legacy_config_center_docs p
 JOIN legacy_config_center_docs l ON l.kind=$1 AND l.id=p.payload->>'confId' AND l.payload->>'appId'=$2
 WHERE p.kind=$3 AND p.id=ANY($4) AND ($5='' OR l.id=$5)
 AND coalesce(nullif(p.payload->>'appId',''),$2)=$2
 ORDER BY p.id FOR UPDATE OF p FOR SHARE OF l`, labels.index, ownerApp, configs.index, pq.Array(ids), labelID)
	if err != nil {
		return err
	}
	defer matched.Close()
	type currentConfig struct {
		label, kind string
	}
	current := make(map[string]currentConfig, len(ids))
	for matched.Next() {
		var id, kind, label string
		if err := matched.Scan(&id, &kind, &label); err != nil {
			return err
		}
		current[id] = currentConfig{label, kind}
	}
	if err := matched.Err(); err != nil {
		return err
	}
	if err := matched.Close(); err != nil {
		return err
	}

	staged := make(map[string]string, len(ids))
	for _, change := range changes {
		selected, ok := current[change.id]
		if !ok {
			return DeploymentConfigRejection("业务执行失败!更新失败")
		}
		if strict {
			if label := text(change.row["confId"]); label != "" && label != selected.label {
				return DeploymentConfigRejection(fmt.Sprintf("configs[%d]不属于指定标签", change.index))
			}
		}
		value, err := prepareDeploymentConfigValue(opts.WorkKey, selected.kind, text(change.row["value"]))
		if err != nil {
			return err
		}
		// The original sequence applies each supplied value in order. The last
		// valid occurrence wins when multiple entries name the same parameter.
		staged[change.id] = value
	}
	raw, err := json.Marshal(staged)
	if err != nil {
		return err
	}
	result, err := db.ExecContext(ctx, `UPDATE legacy_config_center_docs p SET payload=p.payload||
 jsonb_build_object('value',v.value,'lastUpdatedDate',$3::text)
 FROM jsonb_each_text($2::jsonb) v WHERE p.kind=$1 AND p.id=v.key`, configs.index, raw, now)
	if err != nil {
		return err
	}
	applied, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if applied != int64(len(staged)) {
		return errors.New("configuration update did not apply every prepared row")
	}
	return nil
}

func prepareDeploymentConfigValue(workKey, kind, value string) (string, error) {
	if strings.EqualFold(kind, "pwd") {
		if strings.HasPrefix(value, encryptedPrefix) {
			// Existing valid configuration-center ciphertext can be replayed.
			// A prefix alone cannot cause unchecked or clear input to be saved.
			if decrypted := decryptPassword(value, workKey); decrypted == nil || text(decrypted) == "" {
				return "", DeploymentConfigRejection("配置中心工作密钥或密码密文无效，密码参数未保存")
			}
		}
		saved := encryptPassword(value, workKey)
		if saved == nil {
			return "", DeploymentConfigRejection("配置中心工作密钥未设置或无效，密码参数未保存")
		}
		value = text(saved)
	}
	return value, nil
}
