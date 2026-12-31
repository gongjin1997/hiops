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

// LockChanges 串行化当前环境内的参数、标签和批量写入。
func LockChanges(ctx context.Context, tx *sql.Tx, env string) error {
	return store.LockCatalog(ctx, tx, env, "parameters")
}

// LockParameters 防止提交前插入优先级更高的参数。普通预览无需加锁。
func LockParameters(ctx context.Context, tx *sql.Tx, env string) error {
	acquired, err := store.TryReadCatalog(ctx, tx, env, "parameters")
	if err == nil && !acquired {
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
func ChangeTargets(ctx context.Context, q store.Queryer, env string, ids, keys []string, lock bool) ([]Parameter, error) {
	query := `SELECT id,key,service_name,coalesce(label_id,''),
 CASE WHEN NOT sensitive AND service_name='' AND label_id IS NULL AND key=ANY($3) THEN value ELSE '' END,
 revision,sensitive FROM config_items
 WHERE environment_id=$1 AND (id=ANY($2) OR (service_name='' AND label_id IS NULL AND key=ANY($3)))
 ORDER BY id`
	if lock {
		query += " FOR UPDATE NOWAIT"
	}
	return store.Rows(ctx, q, scanParameter, query, env, pq.Array(ids), pq.Array(keys))
}

// RegisterParameter 只创建普通环境项。并发插入的同名项交给调用方重新核对。
func RegisterParameter(ctx context.Context, tx *sql.Tx, env string, key, value, actor string) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, `INSERT INTO config_items(environment_id,id,key,value,updated_by) VALUES($1,$2,$3,$4,$5)
  ON CONFLICT ON CONSTRAINT config_items_key DO NOTHING RETURNING id`, env, store.UID(), key, value, actor).Scan(&id)
	return id, err
}

// ReadParameters 一次读取所需的键。显式标签优先，其次同服务，最后环境。
// 受保护、空值、格式错误也算命中。保留同级标签供调用方提示冲突。
func ReadParameters(ctx context.Context, db store.Queryer, env string, requested []ParameterKey, labels []string) (map[ParameterKey][]Parameter, error) {
	if len(requested) == 0 {
		return nil, nil
	}
	services, keys := make([]string, len(requested)), make([]string, len(requested))
	for i, k := range requested {
		services[i], keys[i] = k.Service, k.Key
	}
	rows, err := store.Rows(ctx, db, scanParameter, `SELECT id,key,service_name,coalesce(label_id,''),value,revision,sensitive FROM config_items
 WHERE environment_id=$1 AND ((label_id IS NULL AND (service_name,key) IN (SELECT * FROM unnest($2::text[],$3::text[])))
 OR (service_name='' AND (label_id IS NULL OR label_id=ANY($4)) AND key=ANY($3)))
 ORDER BY id`, env, pq.Array(services), pq.Array(keys), pq.Array(labels))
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

func ReadLabels(ctx context.Context, tx *sql.Tx, env string, ids []string) ([]Label, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	labels, err := store.Rows(ctx, tx, func(row *sql.Rows, l *Label) error { return row.Scan(&l.ID, &l.Name) }, `SELECT id,name FROM config_labels WHERE environment_id=$1 AND id=ANY($2) ORDER BY id`, env, pq.Array(ids))
	if err == nil && len(labels) != len(ids) {
		return nil, sql.ErrNoRows
	}
	return labels, err
}
