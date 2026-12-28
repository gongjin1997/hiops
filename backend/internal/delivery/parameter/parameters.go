package parameter

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/lib/pq"

	"hiops/internal/httpx"
	"hiops/internal/recordformat"
	"hiops/internal/store"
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

// parameterOwner identifies a parameter in a batch and in its audit log.
func parameterOwner(appID, service, key string) string {
	return cmp.Or(service, appID) + "/" + key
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
	Action      string `json:"action"`
	updatedAt   time.Time
}

func (p parameterRow) display() string {
	if p.Sensitive && p.Value != "" {
		return redactedSecretLabel
	}
	return p.Value
}

// Read the exact import identities and (for an edit by ID) its former row.
// Serialize edits within this environment, including inserts that have no row to lock.
func existingParameters(ctx context.Context, tx *sql.Tx, kind, target string, edits []ServiceParamInput) ([]parameterRow, error) {
	if _, err := tx.ExecContext(ctx, `LOCK TABLE delivery_parameters IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return nil, err
	}
	owners, keys := make(pq.StringArray, len(edits)), make(pq.StringArray, len(edits))
	column := "appid"
	if kind == scopeService {
		column = "mapping"
	}
	for i, p := range edits {
		owners[i], keys[i] = cmp.Or(p.Mapping, p.AppID), p.Key
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,appid,mapping,key_name,key_value,sensitive
FROM delivery_parameters WHERE parameter_type=$1
 AND (($2<>'' AND id=$2) OR (`+column+`,key_name) IN (SELECT * FROM unnest($3::text[],$4::text[])))`, kind, target, owners, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []parameterRow
	for rows.Next() {
		var p parameterRow
		if err := rows.Scan(&p.ID, &p.AppID, &p.Mapping, &p.Key, &p.Value, &p.Sensitive); err != nil {
			return nil, err
		}
		p.Sensitive = p.Sensitive || recordformat.Protected(p.Value)
		found = append(found, p)
	}
	return found, rows.Err()
}

func (a API) writeParametersTx(ctx context.Context, tx *sql.Tx, kind, target string, edits []ServiceParamInput, batch bool, actor string) ([]parameterRow, error) {
	found, err := existingParameters(ctx, tx, kind, target, edits)
	if err != nil {
		return nil, err
	}
	byOwner := make(map[string]parameterRow, len(found))
	var current parameterRow
	for _, row := range found {
		if target != "" && target == row.ID {
			current = row
			continue
		}
		byOwner[parameterOwner(row.AppID, row.Mapping, row.Key)] = row
	}
	if target != "" && current.ID == "" {
		return nil, sql.ErrNoRows
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	changes := make([]parameterRow, 0, len(edits))
	var fe httpx.FieldErrors
	for i, p := range edits {
		prior := byOwner[parameterOwner(p.AppID, p.Mapping, p.Key)]
		add := func(field, message string) { fe.Add(editField(batch, i, field), message) }
		if target != "" && prior.ID != "" {
			add("key", "同一范围内已有同名参数，请核对后再保存")
			continue
		}
		if target != "" {
			prior = current
		}
		sensitive := p.Sensitive != nil && *p.Sensitive
		if target == "" && prior.ID != "" && prior.AppID != p.AppID {
			add("appid", "已有参数的适用范围不同，请在原参数上修改")
			continue
		}
		if prior.Sensitive && !sensitive {
			if target == "" || p.Sensitive == nil {
				add("sensitive", "已有参数已加密，请启用加密保存")
				continue
			}
			if p.Value == "" {
				add("value", "取消加密保存时，请重新填写参数值")
				continue
			}
		}
		moved := prior.AppID != p.AppID || prior.Mapping != p.Mapping || prior.Key != p.Key
		if prior.Sensitive && prior.Value != "" && moved && p.Value == "" {
			add("value", "更改加密参数的范围、所属服务或参数名时，请重新填写参数值")
			continue
		}
		row := parameterRow{ID: prior.ID, AppID: p.AppID, Mapping: p.Mapping, Key: p.Key, Value: p.Value, Sensitive: sensitive, Description: p.Description, oldDisplay: prior.display(), Action: "update", updatedAt: now}
		if row.ID == "" {
			row.Action = "create"
			row.ID = store.UID()
		}
		if sensitive {
			// Preserve a blank edit, sealing an existing ordinary value on promotion.
			if p.Value == "" {
				row.Value = prior.Value
			}
			if row.Value != "" && !(p.Value == "" && prior.Sensitive) {
				row.Value, err = a.sealValue(SecretOwner(kind, p.AppID, p.Mapping, p.Key), row.Value)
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

// Match the operation decided under the lock. A missing update target or
// a skipped write must roll back the entire batch.
func storeParameters(ctx context.Context, tx *sql.Tx, kind, actor string, now time.Time, changes []parameterRow) error {
	data, err := json.Marshal(changes)
	if err != nil {
		return err
	}
	var n int
	err = tx.QueryRowContext(ctx, `WITH input AS (
 SELECT * FROM jsonb_to_recordset($1::jsonb) AS src(
   id text,appid text,mapping text,key_name text,key_value text,sensitive boolean,description text,action text)
), updated AS (
 UPDATE delivery_parameters t SET key_name=p.key_name,key_value=p.key_value,appid=p.appid,
   mapping=p.mapping,sensitive=p.sensitive,updated_by=$3,updated_at=$4,description=p.description
 FROM input p WHERE t.id=p.id AND t.parameter_type=$2 AND p.action='update' RETURNING 1
), created AS (
 INSERT INTO delivery_parameters(id,key_name,key_value,parameter_type,appid,mapping,sensitive,updated_by,updated_at,description)
 SELECT id,key_name,key_value,$2,appid,mapping,sensitive,$3,$4,description FROM input WHERE action='create' RETURNING 1
)
SELECT (SELECT count(*) FROM updated) + (SELECT count(*) FROM created)`, string(data), kind, actor, now).Scan(&n)
	if err != nil {
		return err
	}
	if n != len(changes) {
		return errors.New("参数写入条数与请求不符")
	}
	return nil
}
