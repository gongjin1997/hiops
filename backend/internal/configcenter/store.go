// Package configcenter 管理一个环境的配置项、配置标签、数据字典和配置文件的读取。
package configcenter

import (
	"context"
	"database/sql"

	"github.com/lib/pq"

	"hiops/internal/keyring"
	"hiops/internal/store"
)

// FileSecretOwner 把配置文件的密文绑在这份文件上。
func FileSecretOwner(env, fileID string) string { return "config/" + env + "/" + fileID }

// ItemSecretOwner 把敏感配置项的密文绑在环境和配置项上。
func ItemSecretOwner(env, id string) string { return "config_item/" + env + "/" + id }

// decodeRevision 返回一个配置文件版本的明文。
func decodeRevision(env, fileID, encoding string, raw []byte, credentialKey string) (string, error) {
	if encoding == "utf8" {
		return string(raw), nil
	}
	return keyring.OpenCredential(credentialKey, FileSecretOwner(env, fileID), raw)
}

const scopeName = `coalesce(l.name,case when i.service_name='' then '` + environmentName + `' else '` + serviceGroupName + `' end)`

// KeepRevision 在写入事务内固定当时的范围和内容。敏感项的 value 在表内始终为空。
func KeepRevision(ctx context.Context, tx *sql.Tx, env string, ids ...string) error {
	result, err := tx.ExecContext(ctx, `INSERT INTO config_item_revisions(environment_id,item_id,revision,label_name,service_name,key,value,sensitive,description,updated_by,updated_at)
 SELECT i.environment_id,i.id,i.revision,`+scopeName+`,i.service_name,i.key,i.value,i.sensitive,i.description,i.updated_by,i.updated_at
 FROM config_items i LEFT JOIN config_labels l ON l.environment_id=i.environment_id AND l.id=i.label_id WHERE i.environment_id=$1 AND i.id=ANY($2)`, env, pq.Array(ids))
	return store.RequireRows(result, err, len(ids))
}

// UpdateValue 在调用方已核对并锁定目标的事务里修改普通项。调用方为整批保留修订。
func UpdateValue(ctx context.Context, tx *sql.Tx, env string, id, value, actor string) error {
	return store.RequireOne(tx.ExecContext(ctx, `UPDATE config_items SET value=$3,revision=revision+1,updated_by=$4,updated_at=now() WHERE environment_id=$1 AND id=$2 AND NOT sensitive`, env, id, value, actor))
}
