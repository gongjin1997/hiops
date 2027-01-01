package configcenter

import (
	"database/sql"
	"errors"
	"net/http"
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
	environmentName  = "环境参数"
	serviceGroupName = "服务参数"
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
	EnvironmentCount int           `json:"environmentCount" label:"环境参数数目"`
	ServiceCount     int           `json:"serviceCount" label:"服务参数数目"`
}

type ConfigLabelInput struct {
	Name        string `json:"name" label:"标签名称" required:"true" minLength:"1" maxLength:"64" desc:"不能和已有标签重复。"`
	Description string `json:"description" label:"说明" maxLength:"500"`
}

// Register 注册配置标签和配置项的接口。
func (a API) Register(m *http.ServeMux) {
	a.registerCertificates(m)
	a.registerFiles(m)
	const labels, items = "/config-center/labels", "/config-center/items"
	const read, write = perm.PermConfigItemRead, perm.PermConfigItemWrite
	a.Handle(m, http.MethodGet, labels, read, "查询配置标签和各自的配置项数", a.listLabels, nil, ConfigLabelList{})
	a.Handle(m, http.MethodPost, labels, write, "新建配置标签", a.saveLabel, ConfigLabelInput{}, ConfigLabel{})
	a.Handle(m, http.MethodPut, labels+"/{id}", write, "修改配置标签", a.saveLabel, ConfigLabelInput{}, ConfigLabel{})
	a.Handle(m, http.MethodDelete, labels+"/{id}", write, "删除空的配置标签", a.removeLabel, nil, nil)

	a.Handle(m, http.MethodGet, items, read, "分页查询配置项（敏感值不返回）", a.listItems, nil, ConfigItemPage{})
	a.Handle(m, http.MethodPost, items, write, "新建配置项", a.createItem, ConfigItemInput{}, ConfigItem{})
	a.Handle(m, http.MethodPost, items+"/batch", write, "预览或保存一批普通配置项", a.saveBatch, ConfigItemBatchRequest{}, ConfigItemBatchResult{})
	a.Handle(m, http.MethodGet, items+"/{id}", read, "查询一个配置项（敏感值不返回）", a.getItem, nil, ConfigItem{})
	a.Handle(m, http.MethodPut, items+"/{id}", write, "修改配置项，修订号对不上时返回 409", a.updateItem, ConfigItemUpdateRequest{}, ConfigItem{})
	a.Handle(m, http.MethodDelete, items+"/{id}", write, "删除配置项", a.removeItem, nil, nil)
	a.Handle(m, http.MethodGet, items+"/{id}/history", read, "分页查询配置项的历史修订", a.listRevisions, nil, ConfigItemRevisionPage{})
	a.Handle(m, http.MethodPost, items+"/{id}/reveal", perm.PermConfigItemReveal, "查看敏感配置项的明文，记审计", a.reveal, nil, ConfigItemSecret{})
}

const labelRow = `SELECT l.id,l.name,l.description,(SELECT count(*) FROM config_items i WHERE i.environment_id=l.environment_id AND i.label_id=l.id),l.updated_by,l.updated_at FROM config_labels l WHERE l.environment_id=$1`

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
		out.Items, err = store.Rows(r.Context(), tx, func(row *sql.Rows, l *ConfigLabel) error { return l.scan(row) }, labelRow+` ORDER BY l.name,l.id`, scope.Env)
		if err != nil {
			return err
		}
		return tx.QueryRowContext(r.Context(), `SELECT count(*) FILTER (WHERE service_name=''),count(*) FILTER (WHERE service_name<>'') FROM config_items WHERE environment_id=$1 AND label_id IS NULL`, scope.Env).Scan(&out.EnvironmentCount, &out.ServiceCount)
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
	statement := `UPDATE config_labels SET name=$3,description=$4,updated_by=$5,updated_at=now() WHERE environment_id=$1 AND id=$2`
	if id == "" {
		id, status, action = store.UID(), http.StatusCreated, "config.label.create"
		statement = `INSERT INTO config_labels(environment_id,id,name,description,updated_by) VALUES($1,$2,$3,$4,$5)`
	}
	var label ConfigLabel
	if scope.Write(w, r, missingLabel, func(tx *sql.Tx) error {
		if err := LockChanges(r.Context(), tx, scope.Env); err != nil {
			return err
		}
		var fields httpx.FieldErrors
		in.Name = fields.Name("name", "标签名称", in.Name, 64)
		in.Description = fields.Note("description", "说明", in.Description, 500)
		if in.Name == environmentName || in.Name == serviceGroupName {
			fields.Add("name", "“"+in.Name+"”是内置的参数范围，请换一个")
		}
		if fields.Any() {
			return &fields
		}
		if _, err := tx.ExecContext(ctx, statement, scope.Env, id, in.Name, in.Description, scope.Actor.ID); err != nil {
			if violates(err, "config_labels_name") {
				return httpx.OneField("name", "已有同名的标签")
			}
			return err
		}
		if err := label.scan(tx.QueryRowContext(ctx, labelRow+` AND l.id=$2`, scope.Env, id)); err != nil {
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
		if err := LockChanges(r.Context(), tx, scope.Env); err != nil {
			return err
		}
		// 外键同步挡住并发新增，避免把标签值变成环境默认值。
		var name string
		err := tx.QueryRowContext(ctx, `DELETE FROM config_labels WHERE environment_id=$1 AND id=$2 RETURNING name`, scope.Env, id).Scan(&name)
		if violates(err, "config_items_label_id_fkey") {
			return envapi.Blocked{Gate: "config_label", Code: "in_use", Message: "标签下还有配置项，请先移动或删除这些配置项"}
		}
		if err != nil {
			return err
		}
		return scope.Audit(ctx, tx, "config.label.delete", id, map[string]any{"name": name})
	}) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": id})
	}
}
