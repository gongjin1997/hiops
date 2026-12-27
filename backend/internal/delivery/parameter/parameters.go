package parameter

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/lib/pq"

	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
)

const (
	scopeGlobal  = "global"
	scopeService = "service"
)

// SecretOwner binds a stored value to its global or service scope and key.
func SecretOwner(scope, appID, service, key string) string {
	if scope == scopeGlobal {
		return "delivery-parameter/" + scope + "/" + appID + "/" + key
	}
	return "delivery-parameter/" + scope + "/" + service + "/" + key
}

// owner identifies one parameter within a batch and in its audit log.
func (p parameterEdit) owner() string {
	if p.mapping != "" {
		return p.mapping + "/" + p.key
	}
	return p.appID + "/" + p.key
}

type parameterRow struct {
	ID          string `json:"id"`
	AppID       string `json:"appid"`
	Mapping     string `json:"mapping"`
	Key         string `json:"key_name"`
	Value       string `json:"key_value"`
	Sensitive   bool   `json:"sensitive"`
	Description string `json:"description"`
	oldDisplay  string
	action      string
	updatedAt   time.Time
}

func (p parameterRow) display() string {
	if p.Sensitive && p.Value != "" {
		return redactedSecretLabel
	}
	return p.Value
}

// Read the exact import identities and (for an edit by ID) its former row.
// The advisory lock also covers first inserts and moves to a new identity.
func existingParameters(ctx context.Context, tx *sql.Tx, kind, target string, edits []parameterEdit) ([]parameterRow, error) {
	if err := preparation.LockParameters(ctx, tx); err != nil {
		return nil, err
	}
	owners, keys := make(pq.StringArray, len(edits)), make(pq.StringArray, len(edits))
	column := "appid"
	if kind == scopeService {
		column = "mapping"
	}
	for i, p := range edits {
		owners[i], keys[i] = p.appID, p.key
		if kind == scopeService {
			owners[i] = p.mapping
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,coalesce(appid,''),coalesce(mapping,''),key_name,coalesce(key_value,''),coalesce(encrypt_tag,'')
 FROM delivery_parameter_versions
 WHERE parameter_type=$1 AND version_tag='last'
 AND (($2<>'' AND id=$2) OR (`+column+`,key_name) IN (SELECT * FROM unnest($3::text[],$4::text[])))
 ORDER BY id FOR UPDATE`, kind, target, owners, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []parameterRow
	for rows.Next() {
		var p parameterRow
		var tag string
		if err := rows.Scan(&p.ID, &p.AppID, &p.Mapping, &p.Key, &p.Value, &tag); err != nil {
			return nil, err
		}
		if kind == scopeGlobal {
			p.Mapping = ""
		}
		p.Sensitive = wire.ParameterValueSensitive(p.Value, tag)
		found = append(found, p)
	}
	return found, rows.Err()
}

func (a API) writeParametersTx(ctx context.Context, tx *sql.Tx, kind, target string, edits []parameterEdit, batch bool, actor string) ([]parameterRow, error) {
	found, err := existingParameters(ctx, tx, kind, target, edits)
	if err != nil {
		return nil, err
	}
	byOwner := make(map[string]parameterRow, len(found))
	duplicates := map[string]bool{}
	var current parameterRow
	for _, row := range found {
		if target != "" && target == row.ID {
			current = row
			continue
		}
		binding := parameterEdit{appID: row.AppID, mapping: row.Mapping, key: row.Key}
		owner := binding.owner()
		if _, ok := byOwner[owner]; ok {
			duplicates[owner] = true
		}
		byOwner[owner] = row
	}
	if target != "" && current.ID == "" {
		return nil, sql.ErrNoRows
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	changes := make([]parameterRow, 0, len(edits))
	var fe httpx.FieldErrors
	for i, p := range edits {
		owner := p.owner()
		prior := byOwner[owner]
		add := func(field, message string) { fe.Add(editField(batch, i, field), message) }
		if duplicates[owner] || target != "" && prior.ID != "" {
			add("key", "同一范围内已有同名参数，请核对后再保存")
			continue
		}
		if target != "" {
			prior = current
		}
		sensitive := p.sensitive != nil && *p.sensitive
		if target == "" && prior.ID != "" && prior.AppID != p.appID {
			add("appid", "已有参数的适用范围不同，请在原参数上修改")
			continue
		}
		if prior.Sensitive && !sensitive {
			if target == "" || p.sensitive == nil {
				add("sensitive", "已有参数已加密，请启用加密保存")
				continue
			}
			if p.value == "" {
				add("value", "取消加密保存时，请重新填写参数值")
				continue
			}
		}
		moved := prior.AppID != p.appID || prior.Mapping != p.mapping || prior.Key != p.key
		if prior.Sensitive && prior.Value != "" && moved && p.value == "" {
			add("value", "更改加密参数的范围、所属服务或参数名时，请重新填写参数值")
			continue
		}
		row := parameterRow{ID: prior.ID, AppID: p.appID, Mapping: p.mapping, Key: p.key, Value: p.value, Sensitive: sensitive, Description: p.description, oldDisplay: prior.display(), action: "update", updatedAt: now}
		if row.ID == "" {
			row.action = "create"
			row.ID, err = wire.NewID()
			if err != nil {
				return nil, err
			}
		}
		if sensitive {
			// Preserve a blank edit, sealing an existing ordinary value on promotion.
			if p.value == "" {
				row.Value = prior.Value
			}
			if row.Value != "" && !(p.value == "" && prior.Sensitive) {
				row.Value, err = a.sealValue(SecretOwner(kind, p.appID, p.mapping, p.key), row.Value)
				if err != nil {
					add("value", "无法加密参数，请检查凭据密钥")
					continue
				}
			}
		}
		changes = append(changes, row)
	}
	if fe.Any() {
		return nil, fe.Err()
	}
	if err := storeParameters(ctx, tx, kind, actor, now, changes); err != nil {
		return nil, err
	}
	return changes, nil
}

const parameterSource = `jsonb_to_recordset($1::jsonb) AS p(
 id text,appid text,mapping text,key_name text,key_value text,sensitive boolean,description text)`

// Insert and update separately. A suppressed write or missing target rolls
// back the batch instead of reporting rows that the database did not accept.
func storeParameters(ctx context.Context, tx *sql.Tx, kind, actor string, now time.Time, changes []parameterRow) error {
	var updates, creates []parameterRow
	for _, p := range changes {
		if p.action == "create" {
			creates = append(creates, p)
		} else {
			updates = append(updates, p)
		}
	}
	write := func(query string, rows []parameterRow) error {
		if len(rows) == 0 {
			return nil
		}
		data, err := json.Marshal(rows)
		if err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, query, string(data), kind, actor, now, now.UnixMilli())
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != int64(len(rows)) {
			return errors.New("参数写入条数与请求不符")
		}
		return nil
	}
	if err := write(`UPDATE delivery_parameter_versions AS t SET
 key_name=p.key_name,key_value=p.key_value,appid=p.appid,mapping=nullif(p.mapping,''),
 version_time=$5,encrypt_tag=CASE WHEN p.sensitive THEN '1' ELSE '0' END,
 last_updated_by=$3,last_updated_time=$4,description=p.description
 FROM `+parameterSource+`
 WHERE t.id=p.id AND t.parameter_type=$2 AND t.version_tag='last'`, updates); err != nil {
		return err
	}
	return write(`INSERT INTO delivery_parameter_versions(
 id,key_name,key_value,parameter_type,appid,mapping,version_tag,version_time,encrypt_tag,
 created_by,created_time,last_updated_by,last_updated_time,description)
 SELECT p.id,p.key_name,p.key_value,$2,p.appid,nullif(p.mapping,''),'last',$5,
 CASE WHEN p.sensitive THEN '1' ELSE '0' END,$3,$4,$3,$4,p.description FROM `+parameterSource, creates)
}
