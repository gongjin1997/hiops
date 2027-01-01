package configcenter

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/lib/pq"

	"hiops/internal/httpx"
	"hiops/internal/store"
)

const (
	maxBatchItems = 500
	maxBatchBody  = 4 << 20
)

type ConfigItemBatchRequest struct {
	LabelID     string               `json:"labelId" label:"标签编号" `
	ServiceName string               `json:"serviceName" label:"所属服务" maxLength:"128"`
	Items       []ConfigItemBatchRow `json:"items" label:"配置项" required:"true" minItems:"1" maxItems:"500"`
	PreviewID   string               `json:"previewId" label:"预览凭据" desc:"不带时只预览，数据不变；带上预览返回的凭据和同样的内容才保存。"`
}

type ConfigItemBatchRow struct {
	Key   string `json:"key" label:"键" required:"true"`
	Value string `json:"value" label:"值"`
}

type ConfigItemBatchResult struct {
	PreviewID string                  `json:"previewId" label:"预览凭据"`
	Saved     bool                    `json:"saved" label:"是否已保存"`
	Items     []ConfigItemBatchChange `json:"items" label:"逐行结果" required:"true"`
}

// ConfigItemBatchChange 是一行会怎么改。原来是敏感项的继续加密保存，值留空表示不改。
type ConfigItemBatchChange struct {
	Key    string `json:"key" label:"键"`
	Action string `json:"action" label:"处理" enum:"create,update,replaceSecret,keepSecret,same"`
	Before string `json:"before" label:"原值" desc:"普通项现在的值，敏感项是空的。"`
}

type existing struct {
	ID, Key, Value string
	Sensitive      bool
	Revision       int
}

// saveBatch 把一批键值写进同一范围：没有的新建，有的更新。整批一个事务，有一行不对就都不写。
func (a API) saveBatch(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	var in ConfigItemBatchRequest
	if !httpx.DecodeLimit(w, r, &in, maxBatchBody) {
		return
	}
	ctx := r.Context()
	var out ConfigItemBatchResult
	if !scope.Write(w, r, missingLabel, func(tx *sql.Tx) error {
		if err := in.check(); err != nil {
			return err
		}
		if in.PreviewID != "" {
			if err := LockChanges(ctx, tx, scope.Env); err != nil {
				return err
			}
		}
		label := environmentName
		if in.ServiceName != "" {
			label = serviceGroupName
		}
		if in.LabelID != "" {
			if err := tx.QueryRowContext(ctx, `SELECT name FROM config_labels WHERE environment_id=$1 AND id=$2 FOR SHARE`, scope.Env, in.LabelID).Scan(&label); err != nil {
				return err
			}
		}
		keys := make([]string, len(in.Items))
		for i, row := range in.Items {
			keys[i] = row.Key
		}
		rows, err := store.Rows(ctx, tx, func(row *sql.Rows, e *existing) error {
			return row.Scan(&e.ID, &e.Key, &e.Value, &e.Sensitive, &e.Revision)
		}, `SELECT id,key,value,sensitive,revision FROM config_items
 WHERE environment_id=$1 AND label_id IS NOT DISTINCT FROM nullif($2,'') AND key=ANY($3) AND service_name=$4 ORDER BY id`, scope.Env, in.LabelID, pq.Array(keys), in.ServiceName)
		if err != nil {
			return err
		}
		out.PreviewID = in.digest(label, rows)
		if in.PreviewID != "" && in.PreviewID != out.PreviewID {
			return httpx.Reject(http.StatusConflict, "预览之后配置项有变化，请重新核对")
		}
		found := map[string]existing{}
		for _, e := range rows {
			found[e.Key] = e
		}
		var changed, changedKeys []string
		created := 0
		for _, row := range in.Items {
			old := found[row.Key]
			action := row.action(old)
			out.Items = append(out.Items, ConfigItemBatchChange{Key: row.Key, Action: action, Before: old.Value})
			if in.PreviewID == "" || action == "same" || action == "keepSecret" {
				continue
			}
			switch action {
			case "create":
				old.ID = store.UID()
				created++
				_, err = tx.ExecContext(ctx, `INSERT INTO config_items(environment_id,id,label_id,key,value,updated_by,service_name) VALUES($1,$2,nullif($3,''),$4,$5,$6,$7)`, scope.Env,
					old.ID, in.LabelID, row.Key, row.Value, scope.Actor.ID, in.ServiceName)
			case "update":
				err = UpdateValue(ctx, tx, scope.Env, old.ID, row.Value, scope.Actor.ID)
			case "replaceSecret":
				var sealed []byte
				if sealed, err = a.seal(scope.Env, old.ID, row.Value); err == nil {
					_, err = tx.ExecContext(ctx, `UPDATE config_items SET secret=$3,revision=revision+1,updated_by=$4,updated_at=now() WHERE environment_id=$1 AND id=$2`, scope.Env, old.ID, sealed, scope.Actor.ID)
				}
			}
			if err != nil {
				return err
			}
			changed, changedKeys = append(changed, old.ID), append(changedKeys, row.Key)
		}
		if out.Saved = in.PreviewID != ""; len(changed) == 0 {
			return nil
		}
		if err = KeepRevision(ctx, tx, scope.Env, changed...); err != nil {
			return err
		}
		return scope.Audit(ctx, tx, "config.item.batch", in.LabelID, map[string]any{"label": label, "serviceName": in.ServiceName, "created": created, "updated": len(changed) - created, "keys": changedKeys})
	}) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (in *ConfigItemBatchRequest) check() error {
	var fields httpx.FieldErrors
	checkScope(&fields, &in.LabelID, &in.ServiceName)
	if len(in.Items) == 0 || len(in.Items) > maxBatchItems {
		return httpx.OneField("items", fmt.Sprintf("一次提交 1 至 %d 个配置项", maxBatchItems))
	}
	seen := map[string]int{}
	for i := range in.Items {
		row, at := &in.Items[i], fmt.Sprintf("items[%d]", i)
		row.Key = fields.Name(at+".key", "键", row.Key, maxKeyChars)
		checkValue(&fields, at+".value", row.Value)
		if earlier, ok := seen[row.Key]; ok {
			fields.Add(at+".key", fmt.Sprintf("和第 %d 行的键重复", earlier+1))
		}
		seen[row.Key] = i
	}
	return fields.Err()
}

func (row ConfigItemBatchRow) action(old existing) string {
	switch {
	case old.ID == "":
		return "create"
	case old.Sensitive && row.Value == "":
		return "keepSecret"
	case old.Sensitive:
		return "replaceSecret"
	case old.Value == row.Value:
		return "same"
	}
	return "update"
}

// digest 是这份内容和库里现状的指纹，两样都没变才能照着预览保存。
func (in ConfigItemBatchRequest) digest(label string, rows []existing) string {
	h := sha256.New()
	_ = json.NewEncoder(h).Encode([]any{in.LabelID, in.ServiceName, label, in.Items, rows})
	return hex.EncodeToString(h.Sum(nil))
}
