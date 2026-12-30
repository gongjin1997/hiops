package configcenter

import (
	"context"
	"database/sql"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/keyring"
	"hiops/internal/recordformat"
	"hiops/internal/store"
)

// Parameter 只用于预填。受保护的同名项依然阻止回退，但不读取密文。
type Parameter struct {
	ID, Key, Service, LabelID, Value string
	Revision                         int
	Protected                        bool
}

func Protected(value string) bool {
	return strings.HasPrefix(value, keyring.AESValuePrefix) || strings.HasPrefix(value, keyring.SM4ValuePrefix) || recordformat.Protected(value)
}

// ReadParameters 按 (服务, 键) 成对匹配，服务留空表示环境。显式标签只用于建栈。
// 标签优先于服务，服务优先于环境。同级冲突由调用方报告。
func ReadParameters(ctx context.Context, db store.Queryer, services, keys, labels []string) ([]Parameter, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	return store.Rows(ctx, db, func(row *sql.Rows, v *Parameter) error {
		if err := row.Scan(&v.ID, &v.Key, &v.Service, &v.LabelID, &v.Value, &v.Revision, &v.Protected); err != nil {
			return err
		}
		if Protected(v.Value) {
			v.Value = ""
			v.Protected = true
		}
		return nil
	}, `SELECT id,key,service_name,coalesce(label_id,''),value,revision,sensitive FROM config_items
 WHERE (label_id IS NULL AND (service_name,key) IN (SELECT * FROM unnest($1::text[],$2::text[])))
 OR (label_id=ANY($3) AND key=ANY($2))
 ORDER BY key,label_id IS NULL,service_name='',id`, pq.Array(services), pq.Array(keys), pq.Array(labels))
}

// Label 名称与编号同时参与预览，标签删除或改名时须重新确认。
type Label struct{ ID, Name string }

func ReadLabels(ctx context.Context, tx *sql.Tx, ids []string) ([]Label, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	labels, err := store.Rows(ctx, tx, func(row *sql.Rows, l *Label) error { return row.Scan(&l.ID, &l.Name) }, `SELECT id,name FROM config_labels WHERE id=ANY($1) ORDER BY id`, pq.Array(ids))
	if err == nil && len(labels) != len(ids) {
		return nil, sql.ErrNoRows
	}
	return labels, err
}
