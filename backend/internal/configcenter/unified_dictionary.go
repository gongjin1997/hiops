package configcenter

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/configcenter/dictionarybook"
	"hiops/internal/httpx"
	"hiops/internal/iam/token"
	"hiops/internal/openapi"
	"hiops/internal/store"

	"github.com/lib/pq"
)

func init() {
	schemas := map[string]any{}
	openapi.ReflectSchema(ConfigDictionaryCreateRequest{}, schemas)
	openapi.ReflectSchema(ConfigDictionaryUpdateRequest{}, schemas)
	const base = "/environments/{environment}/dictionaries"
	workbook := []map[string]any{openapi.StringParameter("query", "namespace", "字典空间，platform 或 delivery", true)}
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "config_dictionaries_v1",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"GET /environments/{environment}/config-files/fetch": {QueryParameters: []map[string]any{openapi.StringParameter("query", "group", "配置分组", true), openapi.StringParameter("query", "file", "文件名", false)}},
			"GET " + base:              {Tag: "config", Summary: "查询数据字典列表"},
			"GET " + base + "/export":  {Tag: "config", Summary: "导出数据字典工作簿", QueryParameters: workbook, SuccessMediaTypes: []string{"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"}},
			"POST " + base + "/import": {Tag: "config", Summary: "导入数据字典工作簿", QueryParameters: workbook, SuccessStatus: "201"},
			"POST " + base:             {Tag: "config", Summary: "新建数据字典项", RequestSchema: "ConfigDictionaryCreateRequest", SuccessStatus: "201"},
			"PUT " + base + "/{id}":    {Tag: "config", Summary: "更新数据字典项", RequestSchema: "ConfigDictionaryUpdateRequest"},
			"DELETE " + base + "/{id}": {Tag: "config", Summary: "删除数据字典项"},
		},
	})
}

const (
	DictionaryNamespacePlatform = "platform"
	DictionaryNamespaceDelivery = "delivery"
)

// NormalizeDeliveryDictionaryLabel replaces the retired "拨测标签" wording with "检查标签" (方案 6.4).
func NormalizeDeliveryDictionaryLabel(s string) string {
	return strings.ReplaceAll(s, "拨测标签", "检查标签")
}

// UnifiedDictionaryItem is the API representation of a row in config_dictionaries.
type UnifiedDictionaryItem struct {
	ID          string    `json:"id"`
	Encrypted   bool      `json:"encrypted,omitempty"`
	DicID       int64     `json:"dicId"`
	Namespace   string    `json:"namespace"`
	ParentID    string    `json:"parentId"`
	ParentCode  string    `json:"parentCode"`
	ItemType    string    `json:"type,omitempty"`
	Code        string    `json:"code"`
	Name        string    `json:"name"`
	Value       string    `json:"value,omitempty"`
	OrderNum    *int      `json:"orderNum,omitempty"`
	Description string    `json:"description,omitempty"`
	ExtValue1   string    `json:"extValue1,omitempty"`
	ExtValue2   string    `json:"extValue2,omitempty"`
	ExtValue3   string    `json:"extValue3,omitempty"`
	ExtValue4   string    `json:"extValue4,omitempty"`
	Remark      string    `json:"remark,omitempty"`
	CreatedBy   string    `json:"createdBy,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedBy   string    `json:"updatedBy,omitempty"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// UnifiedDictionaryService serves /api/v1/environments/{environment}/dictionaries* backed by config_dictionaries.
// DictionaryWorkbookUpload describes the multipart field read by dictionarybook.Upload.
type DictionaryWorkbookUpload struct {
	File string `json:"file" label:"字典工作簿" format:"binary" required:"true" desc:"单个 .xlsx 文件，最大 16 MiB"`
}

type UnifiedDictionaryService struct {
	ControlDB   *sql.DB
	EnvDB       func(ctx context.Context, project string) (*sql.DB, func(), error)
	ProjectAuth func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
}

func (s UnifiedDictionaryService) envDB(ctx context.Context, project string) (*sql.DB, func(), error) {
	if s.EnvDB != nil {
		return s.EnvDB(ctx, project)
	}
	return s.ControlDB, func() {}, nil
}

func validDictionaryNamespace(ns string) bool {
	return ns == DictionaryNamespacePlatform || ns == DictionaryNamespaceDelivery
}

func scanUnifiedDictionaryItem(scan func(dest ...any) error) (UnifiedDictionaryItem, error) {
	var it UnifiedDictionaryItem
	var order sql.NullInt64
	var val, desc, e1, e2, e3, e4, remark, cb, ub sql.NullString
	err := scan(
		&it.ID, &it.DicID, &it.Namespace, &it.ParentID, &it.ParentCode, &it.ItemType,
		&it.Code, &it.Name, &val, &order, &desc,
		&e1, &e2, &e3, &e4, &remark,
		&cb, &it.CreatedAt, &ub, &it.UpdatedAt,
	)
	if err != nil {
		return it, err
	}
	if order.Valid {
		v := int(order.Int64)
		it.OrderNum = &v
	}
	it.Value = val.String
	it.Description = desc.String
	it.ExtValue1 = e1.String
	it.ExtValue2 = e2.String
	it.ExtValue3 = e3.String
	it.ExtValue4 = e4.String
	it.Remark = remark.String
	it.CreatedBy = cb.String
	it.UpdatedBy = ub.String
	it.Encrypted = dictionarybook.Protected(it.ItemType, it.Value, it.ExtValue1, it.ExtValue2, it.ExtValue3, it.ExtValue4, it.Description, it.Remark)
	if it.Encrypted {
		it.Value, it.ExtValue1, it.ExtValue2, it.ExtValue3, it.ExtValue4, it.Description, it.Remark = "", "", "", "", "", "", ""
	}
	return it, nil
}

const unifiedDictSelectCols = `id, dic_id, namespace, parent_id, parent_code, item_type,
 code, name, value, order_num, description,
 ext_value1, ext_value2, ext_value3, ext_value4, remark,
 created_by, created_at, updated_by, updated_at`

func (s UnifiedDictionaryService) List(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("environment")
	db, cleanup, err := s.envDB(r.Context(), project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer cleanup()
	limit, ok := httpx.ReadLimit(w, r, 100, 500)
	if !ok {
		return
	}
	q := r.URL.Query()
	page := 1
	if q.Has("page") {
		page, err = strconv.Atoi(q.Get("page"))
		if err != nil || page < 1 || page > 2147483647 || len(q["page"]) != 1 {
			httpx.FailField(w, "page", "页码无效")
			return
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	ns := strings.TrimSpace(q.Get("namespace"))
	if ns != "" && !validDictionaryNamespace(ns) {
		httpx.Fail(w, http.StatusBadRequest, "字典空间仅支持 platform 或 delivery")
		return
	}
	parentCode := strings.TrimSpace(q.Get("parentCode"))
	parentID := strings.TrimSpace(q.Get("parentId"))
	code := strings.TrimSpace(q.Get("code"))
	keyword := strings.TrimSpace(q.Get("q"))
	if keyword == "" {
		keyword = strings.TrimSpace(q.Get("keyword"))
	}

	conds := []string{"true"}
	args := []any{}
	add := func(expr string, val any) {
		args = append(args, val)
		conds = append(conds, strings.ReplaceAll(expr, "?", fmt.Sprintf("$%d", len(args))))
	}
	if ns != "" {
		add("namespace = ?", ns)
	}
	if parentCode != "" {
		add("parent_code = ?", parentCode)
	}
	if parentID != "" {
		add("parent_id = ?", parentID)
	}
	if code != "" {
		add("code = ?", code)
	}
	if keyword != "" {
		add(`(strpos(lower(code),lower(?))>0 OR strpos(lower(name),lower(?))>0 OR (
 lower(trim(item_type)) NOT IN ('pwd','password','encrypted','secret')
 AND concat_ws(' ',value,description,ext_value1,ext_value2,ext_value3,ext_value4,remark) !~ '(SM4GCM:|AESGCM:)'
 AND (strpos(lower(coalesce(description,'')),lower(?))>0 OR strpos(lower(coalesce(value,'')),lower(?))>0)))`, keyword)
	}
	where := strings.Join(conds, " AND ")

	var total int64
	if err := db.QueryRowContext(r.Context(), `SELECT count(*) FROM config_dictionaries WHERE `+where, args...).Scan(&total); err != nil {
		httpx.InternalError(w, err)
		return
	}
	args = append(args, limit, int64(page-1)*int64(limit))
	rows, err := db.QueryContext(r.Context(),
		fmt.Sprintf(`SELECT %s FROM config_dictionaries WHERE %s ORDER BY namespace ASC, order_num DESC NULLS LAST, created_at DESC, dic_id ASC LIMIT $%d OFFSET $%d`,
			unifiedDictSelectCols, where, len(args)-1, len(args)), args...)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := make([]UnifiedDictionaryItem, 0)
	for rows.Next() {
		it, err := scanUnifiedDictionaryItem(rows.Scan)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"items": items,
		"total": total,
		"page":  page,
	})
}

// ConfigDictionaryCreateRequest is the request payload for POST
// /environments/{environment}/dictionaries (P5-24 G01/G05).
type ConfigDictionaryCreateRequest struct {
	Namespace   string  `json:"namespace" label:"字典空间" desc:"所属字典空间，支持 platform 或 delivery" required:"true" enum:"platform,delivery"`
	ParentID    string  `json:"parentId,omitempty" label:"父项编号" desc:"交付空间下可选的父字典项编号，留空默认为 0"`
	ParentCode  string  `json:"parentCode,omitempty" label:"父项编码" desc:"平台空间下可选的父字典项编码，留空默认为 0"`
	ItemType    string  `json:"type,omitempty" label:"字典项类型" desc:"字典项类型，交付空间留空默认为 text"`
	Code        string  `json:"code" label:"字典编码" desc:"同一空间内唯一的字典编码，不可为 0" required:"true" minLength:"1" maxLength:"512"`
	Name        string  `json:"name,omitempty" label:"字典名称" desc:"字典显示名称，留空时默认与编码相同" maxLength:"255"`
	Value       *string `json:"value,omitempty" label:"字典值" desc:"字典项内容值"`
	OrderNum    *int    `json:"orderNum,omitempty" label:"排序号" desc:"列表排序权重数值"`
	Description *string `json:"description,omitempty" label:"说明" desc:"字典项说明"`
	ExtValue1   *string `json:"extValue1,omitempty" label:"扩展字段 1" desc:"可选扩展值 1"`
	ExtValue2   *string `json:"extValue2,omitempty" label:"扩展字段 2" desc:"可选扩展值 2"`
	ExtValue3   *string `json:"extValue3,omitempty" label:"扩展字段 3" desc:"可选扩展值 3"`
	ExtValue4   *string `json:"extValue4,omitempty" label:"扩展字段 4" desc:"可选扩展值 4"`
	Remark      *string `json:"remark,omitempty" label:"备注" desc:"备注信息"`
}

// ConfigDictionaryUpdateRequest is the request payload for PUT
// /environments/{environment}/dictionaries/{id} (P5-24 G01/G05).
type ConfigDictionaryUpdateRequest struct {
	Namespace   string  `json:"namespace,omitempty" label:"字典空间" desc:"字典所属空间，若传入须与原记录一致" enum:"platform,delivery"`
	ParentID    string  `json:"parentId,omitempty" label:"父项编号" desc:"交付空间下可选更新的父字典项编号"`
	ParentCode  string  `json:"parentCode,omitempty" label:"父项编码" desc:"兼容字段，更新时不修改平台空间父项编码"`
	ItemType    string  `json:"type,omitempty" label:"字典项类型" desc:"字典项类型"`
	Code        string  `json:"code,omitempty" label:"字典编码" desc:"兼容字段，更新时不修改字典编码" maxLength:"512"`
	Name        string  `json:"name,omitempty" label:"字典名称" desc:"字典显示名称" maxLength:"255"`
	Value       *string `json:"value,omitempty" label:"字典值" desc:"字典项内容值"`
	OrderNum    *int    `json:"orderNum,omitempty" label:"排序号" desc:"列表排序权重数值"`
	Description *string `json:"description,omitempty" label:"说明" desc:"字典项说明"`
	ExtValue1   *string `json:"extValue1,omitempty" label:"扩展字段 1" desc:"可选扩展值 1"`
	ExtValue2   *string `json:"extValue2,omitempty" label:"扩展字段 2" desc:"可选扩展值 2"`
	ExtValue3   *string `json:"extValue3,omitempty" label:"扩展字段 3" desc:"可选扩展值 3"`
	ExtValue4   *string `json:"extValue4,omitempty" label:"扩展字段 4" desc:"可选扩展值 4"`
	Remark      *string `json:"remark,omitempty" label:"备注" desc:"备注信息"`
}

func (s UnifiedDictionaryService) Create(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("environment")
	var in ConfigDictionaryCreateRequest
	if !httpx.Decode(w, r, &in) {
		return
	}
	in.Namespace = strings.TrimSpace(in.Namespace)
	in.Code = strings.TrimSpace(in.Code)
	in.Name = strings.TrimSpace(in.Name)
	var fe httpx.FieldErrors
	if !validDictionaryNamespace(in.Namespace) {
		fe.Add("namespace", "字典空间必须为 platform 或 delivery")
	}
	if in.Code == "" || len(in.Code) > 512 || in.Code == "0" {
		fe.Add("code", "字典编码无效")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	if in.Name == "" {
		in.Name = in.Code
	}
	if in.Namespace == DictionaryNamespaceDelivery {
		in.Name = NormalizeDeliveryDictionaryLabel(in.Name)
		if in.Description != nil {
			norm := NormalizeDeliveryDictionaryLabel(*in.Description)
			in.Description = &norm
		}
		if in.Value != nil {
			norm := NormalizeDeliveryDictionaryLabel(*in.Value)
			in.Value = &norm
		}
		if strings.TrimSpace(in.ItemType) == "" {
			in.ItemType = "text"
		}
	}
	parentID := strings.TrimSpace(in.ParentID)
	parentCode := strings.TrimSpace(in.ParentCode)
	if parentID == "" {
		parentID = "0"
	}
	if parentCode == "" {
		parentCode = "0"
	}
	if in.Namespace == DictionaryNamespacePlatform && in.Value != nil && in.ExtValue1 == nil {
		in.ExtValue1 = in.Value
	}
	if in.Namespace == DictionaryNamespacePlatform && in.ExtValue1 != nil && in.Value == nil {
		in.Value = in.ExtValue1
	}

	db, cleanup, err := s.envDB(r.Context(), project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer cleanup()
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(r.Context(), `SELECT pg_advisory_xact_lock(hashtextextended(current_schema()||':dictionary',0))`); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if in.Namespace == DictionaryNamespacePlatform && parentCode != "0" {
		var parentExists bool
		if err := tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM config_dictionaries WHERE namespace='platform' AND code=$1)`, parentCode).Scan(&parentExists); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if !parentExists {
			httpx.FailField(w, "parentCode", "父项不存在")
			return
		}
	}
	if in.Namespace == DictionaryNamespaceDelivery && parentID != "0" {
		var parentExists bool
		if err := tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM config_dictionaries WHERE namespace='delivery' AND id=$1)`, parentID).Scan(&parentExists); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if !parentExists {
			httpx.FailField(w, "parentId", "父项不存在")
			return
		}
		parentCode = parentID
	}

	id := "dict_" + store.UID()
	item, err := scanUnifiedDictionaryItem(tx.QueryRowContext(r.Context(), `
INSERT INTO config_dictionaries(
 id, namespace, parent_id, parent_code, item_type, code, name, value, order_num,
 description, ext_value1, ext_value2, ext_value3, ext_value4, remark,
 created_by, created_at, updated_by, updated_at
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,now(),$16,now())
RETURNING `+unifiedDictSelectCols,
		id, in.Namespace, parentID, parentCode, strings.TrimSpace(in.ItemType), in.Code, in.Name,
		in.Value, in.OrderNum, in.Description, in.ExtValue1, in.ExtValue2, in.ExtValue3, in.ExtValue4, in.Remark,
		actor.ID).Scan)
	var pgErr *pq.Error
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		httpx.Fail(w, http.StatusConflict, "同一空间内字典编码已存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	_ = audit.RecordEnv(r.Context(), s.ControlDB, audit.Event{
		ProjectID:    project,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       "config.dictionary.create",
		ResourceType: "dictionary",
		ResourceID:   item.Namespace + ":" + item.Code,
		Outcome:      "success",
		Detail:       map[string]any{"id": item.ID, "namespace": item.Namespace, "code": item.Code},
	})
	httpx.WriteJSON(w, http.StatusCreated, item)
}

func (s UnifiedDictionaryService) Update(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("environment")
	idParam := strings.TrimSpace(r.PathValue("id"))
	var in ConfigDictionaryUpdateRequest
	if !httpx.Decode(w, r, &in) {
		return
	}

	db, cleanup, err := s.envDB(r.Context(), project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer cleanup()
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	var curID, curNS, curCode string
	err = tx.QueryRowContext(r.Context(), `SELECT id, namespace, code FROM config_dictionaries WHERE id=$1`, idParam).Scan(&curID, &curNS, &curCode)
	if errors.Is(err, sql.ErrNoRows) {
		if n, parseErr := strconv.ParseInt(idParam, 10, 64); parseErr == nil && n > 0 {
			err = tx.QueryRowContext(r.Context(), `SELECT id, namespace, code FROM config_dictionaries WHERE dic_id=$1`, n).Scan(&curID, &curNS, &curCode)
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "字典项不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}

	// Redacted fields must not be blanked by an editor round-trip.
	prior, err := scanUnifiedDictionaryItem(tx.QueryRowContext(r.Context(), "SELECT "+unifiedDictSelectCols+" FROM config_dictionaries WHERE id=$1 FOR UPDATE", curID).Scan)
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if prior.Encrypted {
		for _, field := range []*string{in.Value, in.ExtValue1, in.ExtValue2, in.ExtValue3, in.ExtValue4, in.Description, in.Remark} {
			if field != nil && *field != "" {
				httpx.FailField(w, "value", "不支持覆盖受保护内容")
				return
			}
		}
		in.ItemType = ""
		in.Value, in.ExtValue1, in.ExtValue2, in.ExtValue3, in.ExtValue4, in.Description, in.Remark = nil, nil, nil, nil, nil, nil, nil
	}
	if in.Namespace != "" && in.Namespace != curNS {
		httpx.FailField(w, "namespace", "不允许修改字典所属空间")
		return
	}
	name := strings.TrimSpace(in.Name)
	if curNS == DictionaryNamespaceDelivery {
		name = NormalizeDeliveryDictionaryLabel(name)
		if in.Description != nil {
			norm := NormalizeDeliveryDictionaryLabel(*in.Description)
			in.Description = &norm
		}
		if in.Value != nil {
			norm := NormalizeDeliveryDictionaryLabel(*in.Value)
			in.Value = &norm
		}
	}
	if curNS == DictionaryNamespacePlatform && in.Value != nil && in.ExtValue1 == nil {
		in.ExtValue1 = in.Value
	}
	if curNS == DictionaryNamespacePlatform && in.ExtValue1 != nil && in.Value == nil {
		in.Value = in.ExtValue1
	}

	nextParentID := strings.TrimSpace(in.ParentID)
	if curNS == DictionaryNamespaceDelivery && nextParentID != "" && nextParentID != "0" {
		var parentExists bool
		if err := tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM config_dictionaries WHERE namespace='delivery' AND id=$1)`, nextParentID).Scan(&parentExists); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if !parentExists {
			httpx.FailField(w, "parentId", "父项不存在")
			return
		}
		var cycle bool
		if err := tx.QueryRowContext(r.Context(), `WITH RECURSIVE anc(id) AS (
 VALUES ($1::text) UNION SELECT d.parent_id FROM config_dictionaries d JOIN anc a ON d.id=a.id WHERE d.namespace='delivery' AND d.parent_id <> '' AND d.parent_id <> '0'
) SELECT EXISTS(SELECT 1 FROM anc WHERE id=$2)`, nextParentID, curID).Scan(&cycle); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if cycle {
			httpx.FailField(w, "parentId", "数据字典父级不能循环引用")
			return
		}
	}

	item, err := scanUnifiedDictionaryItem(tx.QueryRowContext(r.Context(), `
UPDATE config_dictionaries SET
 name = CASE WHEN $2<>'' THEN $2 ELSE name END,
 value = COALESCE($3, value),
 order_num = COALESCE($4, order_num),
 description = COALESCE($5, description),
 ext_value1 = COALESCE($6, ext_value1),
 ext_value2 = COALESCE($7, ext_value2),
 ext_value3 = COALESCE($8, ext_value3),
 ext_value4 = COALESCE($9, ext_value4),
 remark = COALESCE($10, remark),
 item_type = CASE WHEN $11<>'' THEN $11 ELSE item_type END,
 parent_id = CASE WHEN $12<>'' THEN $12 ELSE parent_id END,
 parent_code = CASE WHEN $14 AND $12<>'' THEN $12 ELSE parent_code END,
 updated_by = $13,
 updated_at = now()
WHERE id=$1
RETURNING `+unifiedDictSelectCols,
		curID, name, in.Value, in.OrderNum, in.Description,
		in.ExtValue1, in.ExtValue2, in.ExtValue3, in.ExtValue4, in.Remark,
		strings.TrimSpace(in.ItemType), nextParentID, actor.ID, curNS == DictionaryNamespaceDelivery).Scan)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	_ = audit.RecordEnv(r.Context(), s.ControlDB, audit.Event{
		ProjectID:    project,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       "config.dictionary.update",
		ResourceType: "dictionary",
		ResourceID:   curNS + ":" + curCode,
		Outcome:      "success",
		Detail:       map[string]any{"id": curID, "namespace": curNS, "code": curCode},
	})
	httpx.WriteJSON(w, http.StatusOK, item)
}

func (s UnifiedDictionaryService) Delete(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("environment")
	idParam := strings.TrimSpace(r.PathValue("id"))

	db, cleanup, err := s.envDB(r.Context(), project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer cleanup()
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	var curID, curNS, curCode string
	err = tx.QueryRowContext(r.Context(), `SELECT id, namespace, code FROM config_dictionaries WHERE id=$1`, idParam).Scan(&curID, &curNS, &curCode)
	if errors.Is(err, sql.ErrNoRows) {
		if n, parseErr := strconv.ParseInt(idParam, 10, 64); parseErr == nil && n > 0 {
			err = tx.QueryRowContext(r.Context(), `SELECT id, namespace, code FROM config_dictionaries WHERE dic_id=$1`, n).Scan(&curID, &curNS, &curCode)
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "字典项不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}

	if curNS == DictionaryNamespacePlatform {
		_, err = tx.ExecContext(r.Context(), `WITH RECURSIVE branch(code) AS (
 SELECT code FROM config_dictionaries WHERE namespace='platform' AND id=$1
 UNION SELECT d.code FROM config_dictionaries d JOIN branch b ON d.parent_code=b.code WHERE d.namespace='platform'
) DELETE FROM config_dictionaries d USING branch WHERE d.namespace='platform' AND d.code=branch.code`, curID)
	} else {
		_, err = tx.ExecContext(r.Context(), `WITH RECURSIVE tree(id) AS (
 SELECT id FROM config_dictionaries WHERE namespace='delivery' AND id=$1
 UNION SELECT d.id FROM config_dictionaries d JOIN tree t ON d.parent_id=t.id WHERE d.namespace='delivery'
) DELETE FROM config_dictionaries WHERE namespace='delivery' AND id IN (SELECT id FROM tree)`, curID)
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	_ = audit.RecordEnv(r.Context(), s.ControlDB, audit.Event{
		ProjectID:    project,
		ActorID:      actor.ID,
		ActorName:    actor.Name,
		Action:       "config.dictionary.delete",
		ResourceType: "dictionary",
		ResourceID:   curNS + ":" + curCode,
		Outcome:      "success",
		Detail:       map[string]any{"id": curID, "namespace": curNS, "code": curCode},
	})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": curID})
}

func workbookScope(w http.ResponseWriter, r *http.Request) (string, bool) {
	q := r.URL.Query()
	ns := q.Get("namespace")
	if len(q["namespace"]) != 1 || !validDictionaryNamespace(ns) {
		httpx.FailField(w, "namespace", "请选择平台或交付空间")
		return "", false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return ns, true
}

func workbookFailure(w http.ResponseWriter, err error) {
	if fe, ok := httpx.AsFieldErrors(err); ok {
		httpx.FailFields(w, fe.List())
		return
	}
	httpx.StoreError(w, err)
}

func (s UnifiedDictionaryService) Export(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ns, ok := workbookScope(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	db, cleanup, err := s.envDB(ctx, r.PathValue("environment"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer cleanup()
	rows, err := db.QueryContext(ctx, `SELECT `+unifiedDictSelectCols+` FROM config_dictionaries WHERE namespace=$1 ORDER BY order_num DESC NULLS LAST,created_at DESC,dic_id`, ns)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	codes := map[string]string{"0": "0"}
	var data []dictionarybook.Row
	for rows.Next() {
		x, err := scanUnifiedDictionaryItem(rows.Scan)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		codes[x.ID] = x.Code
		parent := x.ParentCode
		if ns == DictionaryNamespaceDelivery {
			parent = x.ParentID
		}
		data = append(data, dictionarybook.Row{Namespace: ns, Code: x.Code, Name: x.Name, Parent: parent, Type: x.ItemType, Value: x.Value, Order: x.OrderNum, Description: x.Description,
			Ext1: x.ExtValue1, Ext2: x.ExtValue2, Ext3: x.ExtValue3, Ext4: x.ExtValue4, Remark: x.Remark, Encrypted: x.Encrypted})
	}
	if err = rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if ns == DictionaryNamespaceDelivery {
		for i := range data {
			if data[i].Parent == "" {
				continue
			}
			code, ok := codes[data[i].Parent]
			if !ok {
				httpx.FailField(w, fmt.Sprintf("rows[%d].parentCode", i+2), "父项不存在")
				return
			}
			data[i].Parent = code
		}
	}
	b, err := dictionarybook.Build(data)
	if err != nil {
		workbookFailure(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Disposition", "attachment; filename=dictionary-"+ns+".xlsx")
	w.Write(b)
}

// Recheck the original credential after waiting for the write locks.
func dictionaryCredential(r *http.Request, tx *sql.Tx, actor string) error {
	ctx := r.Context()
	var n int
	err := sql.ErrNoRows
	if raw, ok := token.IsIAMBearerToken(r.Header.Get("Authorization")); ok {
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM iam_tokens WHERE token_hash=$1 AND owner_id=$2 AND owner_type='user'
 AND revoked_at IS NULL AND expires_at>clock_timestamp() FOR SHARE`, store.TokenDigest(raw), actor).Scan(&n)
	} else if c, e := r.Cookie(httpx.SessionCookieName); e == nil {
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM iam_sessions WHERE token_hash=$1 AND user_id=$2 AND expires_at>clock_timestamp()
 AND last_seen_at>clock_timestamp()-(COALESCE((SELECT idle_timeout_minutes FROM iam_auth_settings WHERE id='default'),30)*interval '1 minute') FOR SHARE`, store.TokenDigest(c.Value), actor).Scan(&n)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return &httpx.ReleaseError{Status: 401, Message: "会话已失效，请重新登录"}
	}
	return err
}

func (s UnifiedDictionaryService) Import(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	ns, ok := workbookScope(w, r)
	if !ok {
		return
	}
	data, err := dictionarybook.Upload(w, r, ns)
	if err != nil {
		workbookFailure(w, err)
		return
	}
	ctx, project := r.Context(), r.PathValue("environment")
	db, cleanup, err := s.envDB(ctx, project)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer cleanup()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err = store.LockReleaseProject(ctx, tx, project); err == nil {
		_, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(current_schema()||':dictionary',0))`)
	}
	if err == nil {
		err = store.AuthorizeChange(ctx, tx, project, actor.ID, "operator", &httpx.ReleaseError{Status: 403, Message: "无权导入数据字典"})
	}
	if err == nil {
		err = dictionaryCredential(r, tx, actor.ID)
	}
	if err != nil {
		workbookFailure(w, err)
		return
	}
	ids, err := importDictionaryRows(ctx, tx, actor.ID, ns, data)
	if err == nil {
		err = audit.RecordEnv(ctx, tx, audit.Event{ProjectID: project, ActorID: actor.ID, Action: "config.dictionary.import", ResourceType: "dictionary", ResourceID: ns, Detail: map[string]any{"count": len(ids)}})
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		workbookFailure(w, err)
		return
	}
	httpx.WriteJSON(w, 201, map[string]any{"namespace": ns, "imported": len(ids), "items": ids})
}

// New records can refer to any row in this file, including a later parent.
// Resolve portable parent codes only within this namespace.
func importDictionaryRows(ctx context.Context, tx *sql.Tx, actor, ns string, data []dictionarybook.Row) ([]map[string]any, error) {
	rows, err := tx.QueryContext(ctx, "SELECT code,id FROM config_dictionaries WHERE namespace=$1 FOR SHARE", ns)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := map[string]string{"0": "0"}
	for rows.Next() {
		var code, id string
		if err = rows.Scan(&code, &id); err != nil {
			return nil, err
		}
		ids[code] = id
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	var fe httpx.FieldErrors
	parents := map[string]string{}
	for _, x := range data {
		if ids[x.Code] != "" {
			fe.Add(fmt.Sprintf("rows[%d].code", x.Number), "当前空间已有此编码")
			return nil, fe.Err()
		}
		ids[x.Code] = "dict_" + store.UID()
		parents[x.Code] = x.Parent
	}
	checked := map[string]bool{}
	for _, x := range data {
		if ids[x.Parent] == "" {
			fe.Add(fmt.Sprintf("rows[%d].parentCode", x.Number), "当前空间和工作簿中均无此父项")
			return nil, fe.Err()
		}
		path := map[string]bool{}
		for p := x.Code; parents[p] != "" && !checked[p]; p = parents[p] {
			if path[p] {
				fe.Add(fmt.Sprintf("rows[%d].parentCode", x.Number), "父项不能循环引用")
				return nil, fe.Err()
			}
			path[p] = true
		}
		for p := range path {
			checked[p] = true
		}
	}
	result := make([]map[string]any, 0, len(data))
	for _, x := range data {
		pid, parent := "0", x.Parent
		if ns == DictionaryNamespaceDelivery {
			pid = ids[x.Parent]
			parent = pid
			if x.Type == "" {
				x.Type = "text"
			}
			x.Name = NormalizeDeliveryDictionaryLabel(x.Name)
			x.Description = NormalizeDeliveryDictionaryLabel(x.Description)
			x.Value = NormalizeDeliveryDictionaryLabel(x.Value)
		} else if x.Ext1 == "" {
			x.Ext1 = x.Value
		} else if x.Value == "" {
			x.Value = x.Ext1
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO config_dictionaries(id,namespace,parent_id,parent_code,item_type,code,name,value,order_num,description,ext_value1,ext_value2,ext_value3,ext_value4,remark,created_by,updated_by)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$16)`, ids[x.Code], ns, pid, parent, x.Type, x.Code, x.Name, x.Value, x.Order, x.Description, x.Ext1, x.Ext2, x.Ext3, x.Ext4, x.Remark, actor)
		if err != nil {
			return nil, err
		}
		result = append(result, map[string]any{"row": x.Number, "id": ids[x.Code], "code": x.Code})
	}
	return result, nil
}
