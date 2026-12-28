package configcenter

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"time"

	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

const (
	maxKeyChars   = 256
	maxValueBytes = 64 << 10
	maxItemBody   = 512 << 10
)

type ConfigItem struct {
	ID          string    `json:"id" label:"配置项编号"`
	LabelID     string    `json:"labelId" label:"标签编号" desc:"默认标签返回空字符串。"`
	LabelName   string    `json:"labelName" label:"标签名称"`
	Key         string    `json:"key" label:"键"`
	Value       string    `json:"value" label:"值" desc:"敏感项固定返回空字符串。"`
	Sensitive   bool      `json:"sensitive" label:"是否敏感"`
	Description string    `json:"description" label:"说明"`
	Revision    int       `json:"revision" label:"修订号" desc:"每改一次加一。"`
	UpdatedBy   string    `json:"updatedBy" label:"更新人编号"`
	UpdatedAt   time.Time `json:"updatedAt" label:"更新时间"`
}

type ConfigItemPage struct {
	Items []ConfigItem `json:"items" label:"本页配置项" required:"true"`
	Total int          `json:"total" label:"总数" desc:"符合条件的配置项总数"`
}

type ConfigItemInput struct {
	LabelID     string  `json:"labelId" label:"标签编号" desc:"空的放进默认标签。"`
	Key         string  `json:"key" label:"键" required:"true" minLength:"1" maxLength:"256" desc:"同一个标签下不能重复。"`
	Value       *string `json:"value" label:"值" desc:"最多 64 KB。修改时不传表示保留原来的敏感值，只有原来就是敏感项才能不传。"`
	Sensitive   bool    `json:"sensitive" label:"是否敏感" desc:"敏感项的值加密保存，之后只有有权限的人能看明文。"`
	Description string  `json:"description" label:"说明" maxLength:"500"`
}

type ConfigItemUpdateRequest struct {
	Revision int `json:"revision" label:"修订号" required:"true" minimum:"1" desc:"打开时看到的修订号，和现在的不一致就不保存。"`
	ConfigItemInput
}

type ConfigItemSecret struct {
	Revision int    `json:"revision" label:"查看时的修订号"`
	Value    string `json:"value" label:"明文"`
}

const itemRow = `SELECT i.id,coalesce(i.label_id,''),coalesce(l.name,'` + defaultLabelName + `'),i.key,i.value,i.sensitive,i.description,i.revision,i.updated_by,i.updated_at
 FROM config_items i LEFT JOIN config_labels l ON l.id=i.label_id`

func (i *ConfigItem) scan(row interface{ Scan(...any) error }) error {
	return row.Scan(&i.ID, &i.LabelID, &i.LabelName, &i.Key, &i.Value, &i.Sensitive, &i.Description, &i.Revision, &i.UpdatedBy, &i.UpdatedAt)
}

// listItems 分页查配置项。labelId=default 只看默认标签，sensitive 只看敏感的或普通的。
func (a API) listItems(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	page, ok := httpx.ReadPageParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
	if !ok {
		return
	}
	query := r.URL.Query()
	label, sensitive := strings.TrimSpace(query.Get("labelId")), query.Get("sensitive")
	if sensitive != "" && sensitive != "true" && sensitive != "false" {
		httpx.FailField(w, "sensitive", "是否敏感须为 true 或 false")
		return
	}
	const where = ` WHERE ($1='' OR CASE WHEN $1='default' THEN i.label_id IS NULL ELSE i.label_id=$1 END)
 AND ($2='' OR i.sensitive=($2='true'))
 AND ($3='' OR strpos(lower(i.key||chr(10)||i.value||chr(10)||i.description),lower($3))>0)`
	var out ConfigItemPage
	err := store.ReadSnapshot(r.Context(), scope.DB, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(r.Context(), `SELECT count(*) FROM config_items i`+where, label, sensitive, page.Query).Scan(&out.Total)
		if err == nil {
			out.Items, err = store.Rows(r.Context(), tx, func(row *sql.Rows, i *ConfigItem) error { return i.scan(row) },
				itemRow+where+` ORDER BY i.key,i.id LIMIT $4 OFFSET $5`, label, sensitive, page.Query, page.PageSize, page.Offset())
		}
		return err
	})
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (a API) getItem(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	var item ConfigItem
	if err := item.scan(scope.DB.QueryRowContext(r.Context(), itemRow+` WHERE i.id=$1`, r.PathValue("id"))); err != nil {
		envapi.Fail(w, err, missingItem)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, item)
}

// check 检查请求本身，不看库里现在是什么。
func (in *ConfigItemInput) check(fields *httpx.FieldErrors) {
	in.LabelID = strings.TrimSpace(in.LabelID)
	in.Key = fields.Name("key", "键", in.Key, maxKeyChars)
	in.Description = fields.Note("description", "说明", in.Description, 500)
	if in.Value != nil {
		checkValue(fields, "value", *in.Value)
	}
}

func checkValue(fields *httpx.FieldErrors, field, value string) {
	if len(value) > maxValueBytes {
		fields.Add(field, "值不能超过 64 KB")
	} else if strings.ContainsRune(value, 0) {
		fields.Add(field, "值不能包含空字符")
	}
}

func (a API) createItem(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	var in ConfigItemInput
	if !httpx.DecodeLimit(w, r, &in, maxItemBody) {
		return
	}
	id := store.UID()
	a.write(w, r, scope, id, http.StatusCreated, "config.item.create", func(tx *sql.Tx) error {
		return a.put(r.Context(), tx, scope, id, in, false, `INSERT INTO config_items(id,label_id,key,value,secret,sensitive,description,updated_by)
 VALUES($1,nullif($2,''),$3,$4,$5,$6,$7,$8)`)
	})
}

func (a API) updateItem(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	var in ConfigItemUpdateRequest
	if !httpx.DecodeLimit(w, r, &in, maxItemBody) {
		return
	}
	id := r.PathValue("id")
	a.write(w, r, scope, id, http.StatusOK, "config.item.update", func(tx *sql.Tx) error {
		var revision int
		var sensitive bool
		if err := tx.QueryRowContext(r.Context(), `SELECT revision,sensitive FROM config_items WHERE id=$1 FOR UPDATE`, id).Scan(&revision, &sensitive); err != nil {
			return err
		}
		if revision != in.Revision {
			return httpx.Reject(http.StatusConflict, "配置项已经被别人改过，请刷新后再改")
		}
		return a.put(r.Context(), tx, scope, id, in.ConfigItemInput, sensitive, `UPDATE config_items SET label_id=nullif($2,''),key=$3,value=$4,
 secret=CASE WHEN $6 THEN coalesce($5,secret) END,sensitive=$6,description=$7,updated_by=$8,updated_at=now(),revision=revision+1 WHERE id=$1`)
	})
}

// write 在一个事务里改一个配置项，记历史和审计，再返回改完的样子。
func (a API) write(w http.ResponseWriter, r *http.Request, scope envapi.Scope, id string, status int, action string, change func(*sql.Tx) error) {
	ctx := r.Context()
	var item ConfigItem
	if scope.Write(w, r, missingItem, func(tx *sql.Tx) error {
		if err := change(tx); err != nil {
			return err
		}
		if err := KeepRevision(ctx, tx, id); err != nil {
			return err
		}
		if err := item.scan(tx.QueryRowContext(ctx, itemRow+` WHERE i.id=$1`, id)); err != nil {
			return err
		}
		return scope.Audit(ctx, tx, action, id, map[string]any{"key": item.Key, "label": item.LabelName, "sensitive": item.Sensitive, "revision": item.Revision})
	}) {
		httpx.WriteJSON(w, status, item)
	}
}

// put 检查内容、加密敏感值，再执行 statement。secret 表示原来就是敏感项，值可以不传。
func (a API) put(ctx context.Context, tx *sql.Tx, scope envapi.Scope, id string, in ConfigItemInput, secret bool, statement string) error {
	var fields httpx.FieldErrors
	in.check(&fields)
	switch {
	case in.Value == nil && !(in.Sensitive && secret):
		fields.Add("value", "请填写值")
	case in.Sensitive && in.Value != nil && *in.Value == "":
		fields.Add("value", "敏感项的值不能为空")
	}
	if fields.Any() {
		return &fields
	}
	var plain string
	var sealed any // 空的 []byte 会存成空内容，不是 NULL
	if in.Value != nil && in.Sensitive {
		var err error
		if sealed, err = a.seal(scope.Env, id, *in.Value); err != nil {
			return err
		}
	} else if in.Value != nil {
		plain = *in.Value
	}
	_, err := tx.ExecContext(ctx, statement, id, in.LabelID, in.Key, plain, sealed, in.Sensitive, in.Description, scope.Actor.ID)
	return itemError(err)
}

func (a API) seal(env, id, value string) ([]byte, error) {
	if a.CredentialKey == "" {
		return nil, httpx.Reject(http.StatusServiceUnavailable, "没有配置加密密钥，不能保存敏感值")
	}
	return keyring.SealCredential(a.CredentialKey, ItemSecretOwner(env, id), value)
}

// itemError 把重名和标签不存在标到对应的输入框。
func itemError(err error) error {
	switch {
	case violates(err, "config_items_key"):
		return httpx.OneField("key", "这个标签下已有同名的配置项")
	case violates(err, "config_items_label_id_fkey"):
		return httpx.OneField("labelId", "标签不存在，请刷新后重新选择")
	}
	return err
}

func (a API) removeItem(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if scope.Write(w, r, missingItem, func(tx *sql.Tx) error {
		var key string
		if err := tx.QueryRowContext(r.Context(), `DELETE FROM config_items WHERE id=$1 RETURNING key`, id).Scan(&key); err != nil {
			return err
		}
		return scope.Audit(r.Context(), tx, "config.item.delete", id, map[string]any{"key": key})
	}) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": id})
	}
}

func (a API) reveal(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Manage(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	var out ConfigItemSecret
	if scope.Write(w, r, missingItem, func(tx *sql.Tx) error {
		var key string
		var sealed []byte
		if err := tx.QueryRowContext(r.Context(), `SELECT revision,key,secret FROM config_items WHERE id=$1`, id).Scan(&out.Revision, &key, &sealed); err != nil {
			return err
		}
		if sealed == nil {
			return httpx.Reject(http.StatusConflict, "这不是敏感配置项，值可以直接看到")
		}
		var err error
		if out.Value, err = keyring.OpenCredential(a.CredentialKey, ItemSecretOwner(scope.Env, id), sealed); err != nil {
			return err
		}
		return scope.Audit(r.Context(), tx, "config.item.reveal", id, map[string]any{"key": key, "revision": out.Revision})
	}) {
		w.Header().Set("Cache-Control", "no-store")
		httpx.WriteJSON(w, http.StatusOK, out)
	}
}

type ConfigItemRevision struct {
	Revision    int       `json:"revision" label:"修订号"`
	LabelName   string    `json:"labelName" label:"当时的标签"`
	Key         string    `json:"key" label:"键"`
	Value       string    `json:"value" label:"值" desc:"敏感的返回空字符串。"`
	Sensitive   bool      `json:"sensitive" label:"是否敏感" desc:"当时是普通项、现在改成敏感的，也按敏感返回。"`
	Description string    `json:"description" label:"说明"`
	UpdatedBy   string    `json:"updatedBy" label:"更新人编号"`
	UpdatedAt   time.Time `json:"updatedAt" label:"更新时间"`
}

type ConfigItemRevisionPage struct {
	Items []ConfigItemRevision `json:"items" label:"本页修订" required:"true"`
	Total int                  `json:"total" label:"总数"`
}

func (a API) listRevisions(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	page, ok := httpx.ReadPageParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
	if !ok {
		return
	}
	id := r.PathValue("id")
	var out ConfigItemRevisionPage
	err := store.ReadSnapshot(r.Context(), scope.DB, func(tx *sql.Tx) error {
		var sensitive bool
		err := tx.QueryRowContext(r.Context(), `SELECT sensitive,(SELECT count(*) FROM config_item_revisions WHERE item_id=i.id) FROM config_items i WHERE id=$1`, id).Scan(&sensitive, &out.Total)
		if err == nil {
			out.Items, err = store.Rows(r.Context(), tx, func(row *sql.Rows, v *ConfigItemRevision) error {
				return row.Scan(&v.Revision, &v.LabelName, &v.Key, &v.Value, &v.Sensitive, &v.Description, &v.UpdatedBy, &v.UpdatedAt)
			}, `SELECT revision,label_name,key,CASE WHEN $2 THEN '' ELSE value END,sensitive OR $2,description,updated_by,updated_at
 FROM config_item_revisions WHERE item_id=$1 ORDER BY revision DESC LIMIT $3 OFFSET $4`, id, sensitive, page.PageSize, page.Offset())
		}
		return err
	})
	if err != nil {
		envapi.Fail(w, err, missingItem)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}
