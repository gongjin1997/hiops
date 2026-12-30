package configcenter

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/keyring"
	"hiops/internal/recordformat"
	"hiops/internal/store"
)

// Parameter 用于规划建议与配置登记核对。受保护的同名项阻止回退，不读取密文。
type Parameter struct {
	ID, Key, Service, LabelID, Value string
	Revision                         int
	Protected                        bool
}

func Protected(value string) bool {
	return strings.HasPrefix(value, keyring.AESValuePrefix) || strings.HasPrefix(value, keyring.SM4ValuePrefix) || recordformat.Protected(value)
}

// ParameterKey 的空服务名表示环境级参数。
type ParameterKey struct{ Service, Key string }

// LockParameters 保护最终确认到提交之间的选择。只锁已有行不能阻止新插入的高优先级项。
func LockParameters(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "LOCK TABLE config_labels,config_items IN SHARE MODE NOWAIT")
	var pg *pq.Error
	if errors.As(err, &pg) && pg.Code == "55P03" {
		return ErrParametersBusy
	}
	return err
}

var ErrParametersBusy = errors.New("配置正在更新")

func scanParameter(row *sql.Rows, v *Parameter) error {
	if err := row.Scan(&v.ID, &v.Key, &v.Service, &v.LabelID, &v.Value, &v.Revision, &v.Protected); err != nil {
		return err
	}
	if Protected(v.Value) {
		v.Value = ""
		v.Protected = true
	}
	return nil
}

// ChangeTargets 只锁定本批次涉及的配置。按编号更新时无需读取旧值，
// 登记环境参数时只比较无标签的同名环境项，避免误改同名服务项。
func ChangeTargets(ctx context.Context, q store.Queryer, ids, keys []string, lock bool) ([]Parameter, error) {
	query := `SELECT id,key,service_name,coalesce(label_id,''),
 CASE WHEN NOT sensitive AND service_name='' AND label_id IS NULL AND key=ANY($2) THEN value ELSE '' END,
 revision,sensitive FROM config_items
 WHERE id=ANY($1) OR (service_name='' AND label_id IS NULL AND key=ANY($2))
 ORDER BY id`
	if lock {
		query += " FOR UPDATE NOWAIT"
	}
	return store.Rows(ctx, q, scanParameter, query, pq.Array(ids), pq.Array(keys))
}

// RegisterParameter 只创建普通环境项。并发插入的同名项交给调用方重新核对。
func RegisterParameter(ctx context.Context, tx *sql.Tx, key, value, actor string) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, `INSERT INTO config_items(id,key,value,updated_by) VALUES($1,$2,$3,$4)
  ON CONFLICT ON CONSTRAINT config_items_key DO NOTHING RETURNING id`, store.UID(), key, value, actor).Scan(&id)
	return id, err
}

// ReadParameters 一次读取所需的键。显式标签优先，其次同服务，最后环境。
// 受保护、空值、格式错误也算命中。保留同级标签供调用方提示冲突。
func ReadParameters(ctx context.Context, db store.Queryer, requested []ParameterKey, labels []string) (map[ParameterKey][]Parameter, error) {
	if len(requested) == 0 {
		return nil, nil
	}
	services, keys := make([]string, len(requested)), make([]string, len(requested))
	for i, k := range requested {
		services[i], keys[i] = k.Service, k.Key
	}
	rows, err := store.Rows(ctx, db, scanParameter, `SELECT id,key,service_name,coalesce(label_id,''),value,revision,sensitive FROM config_items
 WHERE (label_id IS NULL AND (service_name,key) IN (SELECT * FROM unnest($1::text[],$2::text[])))
 OR (service_name='' AND (label_id IS NULL OR label_id=ANY($3)) AND key=ANY($2))
 ORDER BY id`, pq.Array(services), pq.Array(keys), pq.Array(labels))
	if err != nil {
		return nil, err
	}
	byLabel := map[string][]Parameter{}
	plain := map[ParameterKey]Parameter{}
	for _, p := range rows {
		if p.LabelID != "" {
			byLabel[p.Key] = append(byLabel[p.Key], p)
		} else {
			plain[ParameterKey{p.Service, p.Key}] = p
		}
	}
	matches := make(map[ParameterKey][]Parameter, len(requested))
	for _, k := range requested {
		if items := byLabel[k.Key]; len(items) > 0 {
			matches[k] = items
			continue
		}
		p, ok := plain[k]
		if !ok && k.Service != "" {
			p, ok = plain[ParameterKey{Key: k.Key}]
		}
		if ok {
			matches[k] = []Parameter{p}
		}
	}
	return matches, nil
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
