package configcenter

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

// API 是配置标签和配置项的接口。
type API struct {
	envapi.API
	CredentialKey string
}

const (
	missingLabel = "配置标签不存在"
	missingItem  = "配置项不存在"
	// 没有标签的配置项在页面和筛选里叫这个。
	defaultLabelName = "默认标签"
)

type ConfigLabel struct {
	ID          string    `json:"id" label:"标签编号"`
	Name        string    `json:"name" label:"标签名称"`
	Description string    `json:"description" label:"说明"`
	ItemCount   int       `json:"itemCount" label:"配置项数"`
	UpdatedBy   string    `json:"updatedBy" label:"更新人编号"`
	UpdatedAt   time.Time `json:"updatedAt" label:"更新时间"`
}

type ConfigLabelList struct {
	Items            []ConfigLabel `json:"items" label:"全部标签" required:"true"`
	DefaultItemCount int           `json:"defaultItemCount" label:"默认标签的配置项数"`
}

type ConfigLabelInput struct {
	Name        string `json:"name" label:"标签名称" required:"true" minLength:"1" maxLength:"64" desc:"不能和已有标签重复。"`
	Description string `json:"description" label:"说明" maxLength:"500"`
}

// Register 注册配置标签和配置项的接口。
func (a API) Register(m *http.ServeMux) {
	const labels, items = "/config-center/labels", "/config-center/items"
	const read, write = perm.PermConfigItemRead, perm.PermConfigItemWrite
	a.Handle(m, http.MethodGet, labels, read, "查询配置标签和各自的配置项数", a.listLabels, nil, ConfigLabelList{})
	a.Handle(m, http.MethodPost, labels, write, "新建配置标签", a.saveLabel, ConfigLabelInput{}, ConfigLabel{})
	a.Handle(m, http.MethodPut, labels+"/{id}", write, "修改配置标签", a.saveLabel, ConfigLabelInput{}, ConfigLabel{})
	a.Handle(m, http.MethodDelete, labels+"/{id}", write, "删除配置标签，配置项移到默认标签", a.removeLabel, nil, nil)

	a.Handle(m, http.MethodGet, items, read, "分页查询配置项（敏感值不返回）", a.listItems, nil, ConfigItemPage{})
	a.Handle(m, http.MethodPost, items, write, "新建配置项", a.createItem, ConfigItemInput{}, ConfigItem{})
	a.Handle(m, http.MethodPost, items+"/batch", write, "预览或保存一批普通配置项", a.saveBatch, ConfigItemBatchRequest{}, ConfigItemBatchResult{})
	a.Handle(m, http.MethodGet, items+"/{id}", read, "查询一个配置项（敏感值不返回）", a.getItem, nil, ConfigItem{})
	a.Handle(m, http.MethodPut, items+"/{id}", write, "修改配置项，修订号对不上时返回 409", a.updateItem, ConfigItemUpdateRequest{}, ConfigItem{})
	a.Handle(m, http.MethodDelete, items+"/{id}", write, "删除配置项", a.removeItem, nil, nil)
	a.Handle(m, http.MethodGet, items+"/{id}/history", read, "分页查询配置项的历史修订", a.listRevisions, nil, ConfigItemRevisionPage{})
	a.Handle(m, http.MethodPost, items+"/{id}/reveal", perm.PermConfigItemReveal, "查看敏感配置项的明文，记审计", a.reveal, nil, ConfigItemSecret{})
}

const labelRow = `SELECT l.id,l.name,l.description,(SELECT count(*) FROM config_items i WHERE i.label_id=l.id),l.updated_by,l.updated_at FROM config_labels l`

func (l *ConfigLabel) scan(row interface{ Scan(...any) error }) error {
	return row.Scan(&l.ID, &l.Name, &l.Description, &l.ItemCount, &l.UpdatedBy, &l.UpdatedAt)
}

func (a API) listLabels(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	var out ConfigLabelList
	err := store.ReadSnapshot(r.Context(), scope.DB, func(tx *sql.Tx) error {
		var err error
		out.Items, err = store.Rows(r.Context(), tx, func(row *sql.Rows, l *ConfigLabel) error { return l.scan(row) }, labelRow+` ORDER BY l.name,l.id`)
		if err != nil {
			return err
		}
		return tx.QueryRowContext(r.Context(), `SELECT count(*) FROM config_items WHERE label_id IS NULL`).Scan(&out.DefaultItemCount)
	})
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (a API) saveLabel(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	var in ConfigLabelInput
	if !httpx.DecodeLimit(w, r, &in, envapi.MaxBodyBytes) {
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	status, action := http.StatusOK, "config.label.update"
	statement := `UPDATE config_labels SET name=$2,description=$3,updated_by=$4,updated_at=now() WHERE id=$1`
	if id == "" {
		id, status, action = store.UID(), http.StatusCreated, "config.label.create"
		statement = `INSERT INTO config_labels(id,name,description,updated_by) VALUES($1,$2,$3,$4)`
	}
	var label ConfigLabel
	if scope.Write(w, r, missingLabel, func(tx *sql.Tx) error {
		var fields httpx.FieldErrors
		in.Name = fields.Name("name", "标签名称", in.Name, 64)
		in.Description = fields.Note("description", "说明", in.Description, 500)
		if in.Name == defaultLabelName {
			fields.Add("name", "“"+defaultLabelName+"”是没有标签的配置项用的名称，请换一个")
		}
		if fields.Any() {
			return &fields
		}
		if _, err := tx.ExecContext(ctx, statement, id, in.Name, in.Description, scope.Actor.ID); err != nil {
			if violates(err, "config_labels_name") {
				return httpx.OneField("name", "已有同名的标签")
			}
			return err
		}
		if err := label.scan(tx.QueryRowContext(ctx, labelRow+` WHERE l.id=$1`, id)); err != nil {
			return err
		}
		return scope.Audit(ctx, tx, action, id, map[string]any{"name": label.Name})
	}) {
		httpx.WriteJSON(w, status, label)
	}
}

func violates(err error, constraint string) bool {
	var p *pq.Error
	return errors.As(err, &p) && p.Constraint == constraint
}

func (a API) removeLabel(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	if scope.Write(w, r, missingLabel, func(tx *sql.Tx) error {
		if err := lockItems(ctx, tx); err != nil {
			return err
		}
		clash, err := store.Rows(ctx, tx, func(row *sql.Rows, key *string) error { return row.Scan(key) },
			`SELECT key FROM config_items i WHERE label_id=$1 AND EXISTS(SELECT 1 FROM config_items d WHERE d.label_id IS NULL AND d.key=i.key) ORDER BY key`, id)
		if err != nil {
			return err
		}
		if len(clash) > 0 {
			return envapi.Blocked{Gate: "config_label", Code: "duplicate_key", Message: "默认标签里已有同名的配置项：" + first(clash, 5) + "。请先改名或删除其中一边，再删标签"}
		}
		var name string
		if err = tx.QueryRowContext(ctx, `SELECT name FROM config_labels WHERE id=$1 FOR UPDATE`, id).Scan(&name); err != nil {
			return err
		}
		// 移到默认标签是一次编辑。旧窗口仍带原修订号，不能覆盖本次移动。
		result, err := tx.ExecContext(ctx, `WITH changed AS (
 UPDATE config_items SET label_id=NULL,revision=revision+1,updated_by=$2,updated_at=now()
 WHERE label_id=$1 RETURNING *)`+saveRevisions, id, scope.Actor.ID)
		if err != nil {
			return err
		}
		moved, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM config_labels WHERE id=$1`, id); err != nil {
			return err
		}
		return scope.Audit(ctx, tx, "config.label.delete", id, map[string]any{"name": name, "movedItems": moved})
	}) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": id})
	}
}

// 成批改动从核对到落库避免插入和并发改写。先等单项更新的行锁释放，普通查询仍可读取。
func lockItems(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `LOCK TABLE config_items IN EXCLUSIVE MODE`)
	return err
}

// first 列出前 n 个，多出来的只说个数。
func first(names []string, n int) string {
	if len(names) <= n {
		return strings.Join(names, "、")
	}
	return fmt.Sprintf("%s 等 %d 个", strings.Join(names[:n], "、"), len(names))
}
