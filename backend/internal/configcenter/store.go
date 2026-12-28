// Package configcenter 管理一个环境的配置项、配置标签、数据字典和配置文件的读取。
package configcenter

import (
	"context"
	"database/sql"

	"github.com/lib/pq"

	"hiops/internal/keyring"
	"hiops/internal/store"
)

type Options struct {
	WorkKey string
}

// FileSecretOwner 把配置文件的密文绑在这份文件上。
func FileSecretOwner(fileID string) string { return "config/" + fileID }

// ItemSecretOwner 把敏感配置项的密文绑在环境和配置项上。
func ItemSecretOwner(env, id string) string { return "config_item/" + env + "/" + id }

// DecodeConfigRevisionContent 返回一个配置文件版本的明文。
func DecodeConfigRevisionContent(fileID, encoding string, raw []byte, credentialKey string) (string, error) {
	if encoding == "utf8" {
		return string(raw), nil
	}
	return keyring.OpenCredential(credentialKey, FileSecretOwner(fileID), raw)
}

// 写入修订时固定当时的标签名。敏感项的 value 在表内始终为空。
const saveRevisions = ` INSERT INTO config_item_revisions(item_id,revision,label_name,key,value,sensitive,description,updated_by,updated_at)
 SELECT i.id,i.revision,coalesce(l.name,'` + defaultLabelName + `'),i.key,i.value,i.sensitive,i.description,i.updated_by,i.updated_at
 FROM changed i LEFT JOIN config_labels l ON l.id=i.label_id`

// KeepRevision 和配置项写入共用事务，批量操作只写一次历史。
func KeepRevision(ctx context.Context, tx *sql.Tx, ids ...string) error {
	_, err := tx.ExecContext(ctx, `WITH changed AS (SELECT * FROM config_items WHERE id=ANY($1))`+saveRevisions, pq.Array(ids))
	return err
}

// Label 是选作堆栈参数来源的配置标签。
type Label struct{ ID, Name string }

// LabelValue 是所选标签下的一个配置项。敏感的不带值。
type LabelValue struct {
	Key, LabelID, Value string
	Sensitive           bool
}

// ReadLabels 读几个标签，以及标签下键在 keys 里的配置项。少一个标签就返回 sql.ErrNoRows。
func ReadLabels(ctx context.Context, tx *sql.Tx, ids, keys []string) ([]Label, []LabelValue, error) {
	labels, err := store.Rows(ctx, tx, func(row *sql.Rows, l *Label) error { return row.Scan(&l.ID, &l.Name) },
		`SELECT id,name FROM config_labels WHERE id=ANY($1) ORDER BY id`, pq.Array(ids))
	if err != nil {
		return nil, nil, err
	}
	if len(labels) != len(ids) {
		return nil, nil, sql.ErrNoRows
	}
	values, err := store.Rows(ctx, tx, func(row *sql.Rows, v *LabelValue) error { return row.Scan(&v.Key, &v.LabelID, &v.Value, &v.Sensitive) },
		`SELECT key,label_id,value,sensitive FROM config_items WHERE label_id=ANY($1) AND key=ANY($2) ORDER BY key,id`, pq.Array(ids), pq.Array(keys))
	return labels, values, err
}
