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
	"unicode/utf8"

	"hiops/internal/configcenter/dictionarybook"
	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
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
	filters := append([]map[string]any{}, workbook...)
	for _, field := range [][2]string{{"parentCode", "父项编码，0 表示根项"}, {"code", "精确匹配字典编码"}, {"q", "搜索编码、名称、取值或说明"}, {"page", "页码，从 1 开始"}, {"limit", "每页数量，最多 500"}} {
		filters = append(filters, openapi.StringParameter("query", field[0], field[1], false))
	}
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "config_dictionaries_v1",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"GET /environments/{environment}/config-files/fetch": {QueryParameters: []map[string]any{openapi.StringParameter("query", "group", "绑定配置的应用标识", true), openapi.StringParameter("query", "file", "文件名", false)}},
			"GET " + base:              {Tag: "config", Summary: "查询数据字典列表", QueryParameters: filters},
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

// UnifiedDictionaryItem is the API representation of a row in config_dictionaries.
type UnifiedDictionaryItem struct {
	ID          string    `json:"id"`
	Encrypted   bool      `json:"encrypted,omitempty"`
	Namespace   string    `json:"namespace" enum:"platform,delivery"`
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

// DictionaryWorkbookUpload describes the multipart field read by dictionarybook.Upload.
type DictionaryWorkbookUpload struct {
	File string `json:"file" label:"字典工作簿" format:"binary" required:"true" desc:"单个 .xlsx 文件，最大 16 MiB"`
}

type DictionaryAPI struct{ envapi.API }

type DictionaryPage struct {
	EnvironmentID string                  `json:"environmentId"`
	Namespace     string                  `json:"namespace" enum:"platform,delivery"`
	Items         []UnifiedDictionaryItem `json:"items" required:"true"`
	Total         int64                   `json:"total"`
	Page          int                     `json:"page"`
}

type DictionaryImportItem struct {
	Row  int    `json:"row"`
	ID   string `json:"id"`
	Code string `json:"code"`
}

type DictionaryImportResult struct {
	EnvironmentID string                 `json:"environmentId"`
	Namespace     string                 `json:"namespace" enum:"platform,delivery"`
	Imported      int                    `json:"imported"`
	Items         []DictionaryImportItem `json:"items" required:"true"`
}

func (s DictionaryAPI) Register(m *http.ServeMux) {
	const base = "/dictionaries"
	const read, write = perm.PermConfigItemRead, perm.PermConfigDictionaryWrite
	s.Tag = "dictionary"
	s.Handle(m, http.MethodGet, base, read, "查询数据字典列表", s.List, nil, DictionaryPage{})
	s.Handle(m, http.MethodGet, base+"/export", read, "导出数据字典工作簿", s.Export, nil, nil)
	s.Handle(m, http.MethodPost, base, write, "新建数据字典项", s.Create, ConfigDictionaryCreateRequest{}, UnifiedDictionaryItem{})
	s.Handle(m, http.MethodPut, base+"/{id}", write, "更新数据字典项", s.Update, ConfigDictionaryUpdateRequest{}, UnifiedDictionaryItem{})
	s.Handle(m, http.MethodDelete, base+"/{id}", write, "删除数据字典项", s.Delete, nil, struct {
		Deleted bool   `json:"deleted"`
		ID      string `json:"id"`
	}{})
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Summary: "导入字典工作簿", Request: DictionaryWorkbookUpload{}, RequestMediaType: "multipart/form-data", Method: http.MethodPost, Pattern: "/environments/{environment}" + base + "/import", Response: DictionaryImportResult{}, Permission: write, Scope: httpx.ScopeEnvironment}, s.Import)
}

func validDictionaryNamespace(ns string) bool {
	return ns == DictionaryNamespacePlatform || ns == DictionaryNamespaceDelivery
}

func scanUnifiedDictionaryItem(scan func(dest ...any) error) (UnifiedDictionaryItem, error) {
	var it UnifiedDictionaryItem
	var order sql.NullInt64
	err := scan(&it.ID, &it.Namespace, &it.ParentCode, &it.ItemType,
		&it.Code, &it.Name, &it.Value, &order, &it.Description,
		&it.ExtValue1, &it.ExtValue2, &it.ExtValue3, &it.ExtValue4, &it.Remark,
		&it.CreatedBy, &it.CreatedAt, &it.UpdatedBy, &it.UpdatedAt)
	if err != nil {
		return it, err
	}
	if order.Valid {
		v := int(order.Int64)
		it.OrderNum = &v
	}
	it.Encrypted = dictionarybook.Protected(it.ItemType, it.Value, it.ExtValue1, it.ExtValue2, it.ExtValue3, it.ExtValue4, it.Description, it.Remark)
	if it.Encrypted {
		it.Value, it.ExtValue1, it.ExtValue2, it.ExtValue3, it.ExtValue4, it.Description, it.Remark = "", "", "", "", "", "", ""
	}
	return it, nil
}

const unifiedDictSelectCols = `id, namespace, coalesce(parent_code,'0'), item_type,
 code, name, coalesce(value,''), order_num, coalesce(description,''),
 coalesce(ext_value1,''), coalesce(ext_value2,''), coalesce(ext_value3,''), coalesce(ext_value4,''), coalesce(remark,''),
 coalesce(created_by,''), created_at, coalesce(updated_by,''), updated_at`

const dictionaryOrder = ` ORDER BY order_num DESC NULLS LAST,created_at DESC,code`

func (s DictionaryAPI) List(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.Read(w, r)
	if !ok {
		return
	}
	ns, ok := dictionaryScope(w, r)
	if !ok {
		return
	}
	limit, ok := httpx.ReadLimit(w, r, 100, 500)
	if !ok {
		return
	}
	q := r.URL.Query()
	page := 1
	for k, v := range q {
		switch k {
		case "namespace", "code", "parentCode", "q", "limit", "page":
			if len(v) == 1 {
				continue
			}
		}
		httpx.Fail(w, http.StatusBadRequest, "字典筛选参数无效")
		return
	}
	if q.Has("page") {
		n, err := strconv.Atoi(q.Get("page"))
		if err != nil || n < 1 || n > 2147483647 {
			httpx.FailField(w, "page", "页码无效")
			return
		}
		page = n
	}
	const where = ` FROM config_dictionaries WHERE namespace=$1
 AND ($2='' OR ($2='0' AND parent_code IS NULL) OR parent_code=$2)
 AND ($3='' OR code=$3)
 AND ($4='' OR strpos(lower(code),lower($4))>0 OR strpos(lower(name),lower($4))>0 OR (
  lower(trim(item_type)) NOT IN ('pwd','password','encrypted','secret')
 AND concat_ws(' ',value,description,ext_value1,ext_value2,ext_value3,ext_value4,remark) !~ '(SM4GCM:|AESGCM:)'
 AND (strpos(lower(coalesce(description,'')),lower($4))>0 OR strpos(lower(coalesce(value,'')),lower($4))>0)))`
	args := []any{ns, strings.TrimSpace(q.Get("parentCode")), strings.TrimSpace(q.Get("code")), strings.TrimSpace(q.Get("q"))}
	out := DictionaryPage{EnvironmentID: scope.Env, Namespace: ns, Page: page}
	ctx := r.Context()
	err := store.ReadSnapshot(ctx, scope.DB, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, "SELECT count(*)"+where, args...).Scan(&out.Total); err != nil {
			return err
		}
		var err error
		out.Items, err = store.Rows(ctx, tx, func(row *sql.Rows, to *UnifiedDictionaryItem) error {
			item, err := scanUnifiedDictionaryItem(row.Scan)
			*to = item
			return err
		}, "SELECT "+unifiedDictSelectCols+where+dictionaryOrder+" LIMIT $5 OFFSET $6", append(args, limit, int64(page-1)*int64(limit))...)
		return err
	})
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

type ConfigDictionaryCreateRequest struct {
	Namespace string `json:"namespace" label:"字典空间" desc:"所属字典空间，支持 platform 或 delivery" required:"true" enum:"platform,delivery"`
	Code      string `json:"code" label:"字典编码" desc:"同一空间内唯一的字典编码，不可为 0" required:"true" minLength:"1" maxLength:"512"`
	ConfigDictionaryUpdateRequest
}

type ConfigDictionaryUpdateRequest struct {
	ParentCode  string  `json:"parentCode,omitempty" label:"父项编码" desc:"同一空间内的父项编码。0 为根项。新建时留空为根项，更新时留空保留原父项"`
	ItemType    string  `json:"type,omitempty" label:"字典项类型" desc:"字典项类型"`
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

// 同一环境的节点移动和整本导入串行检查父链。事务等待期间成员级别可能已改变。
func writeDictionary(w http.ResponseWriter, r *http.Request, scope envapi.Scope, change func(*sql.Tx) error) bool {
	ctx := r.Context()
	return scope.Write(w, r, "字典项不存在", func(tx *sql.Tx) error {
		if err := store.LockReleaseProject(ctx, tx, scope.Env); err != nil {
			return err
		}
		if err := store.AuthorizeChange(ctx, tx, scope.Env, scope.Actor.ID, perm.LevelOperate, &httpx.ReleaseError{Status: http.StatusForbidden, Message: "无权修改数据字典"}); err != nil {
			return err
		}
		if err := token.Recheck(r, tx, scope.Actor.ID); err != nil {
			return err
		}
		return change(tx)
	})
}

func (it UnifiedDictionaryItem) audit(ctx context.Context, tx *sql.Tx, scope envapi.Scope, action string) error {
	return scope.Audit(ctx, tx, action, it.Namespace+":"+it.Code, map[string]any{"id": it.ID, "namespace": it.Namespace, "code": it.Code})
}

func validateDictionaryParent(ctx context.Context, tx *sql.Tx, ns, code, parent string) error {
	if parent == "0" {
		return nil
	}
	if parent == code {
		return httpx.OneField("parentCode", "不能将自身设为父项")
	}
	var exists, cycle bool
	err := tx.QueryRowContext(ctx, `WITH RECURSIVE ancestors(code,parent_code) AS (
 SELECT code,parent_code FROM config_dictionaries WHERE namespace=$1 AND code=$2
 UNION
 SELECT d.code,d.parent_code FROM config_dictionaries d JOIN ancestors a ON d.code=a.parent_code WHERE d.namespace=$1
 ) SELECT EXISTS(SELECT 1 FROM ancestors), EXISTS(SELECT 1 FROM ancestors WHERE code=$3)`, ns, parent, code).Scan(&exists, &cycle)
	if err != nil {
		return err
	}
	if !exists {
		return httpx.OneField("parentCode", "当前空间中无此父项")
	}
	if cycle {
		return httpx.OneField("parentCode", "父项不能循环引用")
	}
	return nil
}

func dictionaryType(ns, kind string) string {
	if kind = strings.TrimSpace(kind); kind == "" && ns == DictionaryNamespaceDelivery {
		return "text"
	}
	return kind
}

func (s DictionaryAPI) Create(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.Edit(w, r)
	if !ok {
		return
	}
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
	if in.Code == "" || utf8.RuneCountInString(in.Code) > 512 || in.Code == "0" {
		fe.Add("code", "字典编码无效")
	}
	if in.Name == "" {
		in.Name = in.Code
	}
	if utf8.RuneCountInString(in.Name) > 255 {
		fe.Add("name", "名称超过 255 个字符")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	parent := strings.TrimSpace(in.ParentCode)
	if parent == "" {
		parent = "0"
	}
	ctx := r.Context()
	var item UnifiedDictionaryItem
	if writeDictionary(w, r, scope, func(tx *sql.Tx) error {
		if err := validateDictionaryParent(ctx, tx, in.Namespace, in.Code, parent); err != nil {
			return err
		}
		var err error
		item, err = scanUnifiedDictionaryItem(tx.QueryRowContext(ctx, `
 INSERT INTO config_dictionaries(id,namespace,parent_code,item_type,code,name,value,order_num,
 description,ext_value1,ext_value2,ext_value3,ext_value4,remark,created_by,updated_by)
 VALUES($1,$2,NULLIF($3,'0'),$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$15)
 RETURNING `+unifiedDictSelectCols,
			"dict_"+store.UID(), in.Namespace, parent, dictionaryType(in.Namespace, in.ItemType), in.Code, in.Name,
			in.Value, in.OrderNum, in.Description, in.ExtValue1, in.ExtValue2, in.ExtValue3, in.ExtValue4, in.Remark, scope.Actor.ID).Scan)
		var pgErr *pq.Error
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return envapi.Blocked{Gate: "dictionary", Code: "duplicate_key", Message: "同一空间内字典编码已存在"}
		}
		if err != nil {
			return err
		}
		return item.audit(ctx, tx, scope, "config.dictionary.create")
	}) {
		httpx.WriteJSON(w, http.StatusCreated, item)
	}
}

func (s DictionaryAPI) Update(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.Edit(w, r)
	if !ok {
		return
	}
	var in ConfigDictionaryUpdateRequest
	if !httpx.Decode(w, r, &in) {
		return
	}
	name := strings.TrimSpace(in.Name)
	if utf8.RuneCountInString(name) > 255 {
		httpx.FailField(w, "name", "名称超过 255 个字符")
		return
	}
	ctx := r.Context()
	var item UnifiedDictionaryItem
	if writeDictionary(w, r, scope, func(tx *sql.Tx) error {
		prior, err := scanUnifiedDictionaryItem(tx.QueryRowContext(ctx, "SELECT "+unifiedDictSelectCols+" FROM config_dictionaries WHERE id=$1 FOR UPDATE", r.PathValue("id")).Scan)
		if err != nil {
			return err
		}
		// 受保护的内容不会返回给表单。保存名称和排序时保留原值。
		if prior.Encrypted {
			for _, field := range []*string{in.Value, in.ExtValue1, in.ExtValue2, in.ExtValue3, in.ExtValue4, in.Description, in.Remark} {
				if field != nil && *field != "" {
					return httpx.OneField("value", "不支持覆盖受保护内容")
				}
			}
			in.ItemType = ""
			in.Value, in.ExtValue1, in.ExtValue2, in.ExtValue3, in.ExtValue4, in.Description, in.Remark = nil, nil, nil, nil, nil, nil, nil
		}
		parent := strings.TrimSpace(in.ParentCode)
		if parent == "" {
			parent = prior.ParentCode
		} else if parent != prior.ParentCode {
			if err := validateDictionaryParent(ctx, tx, prior.Namespace, prior.Code, parent); err != nil {
				return err
			}
		}
		item, err = scanUnifiedDictionaryItem(tx.QueryRowContext(ctx, `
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
parent_code=NULLIF($12,'0'),
 updated_by = $13,
 updated_at = now()
WHERE id=$1
RETURNING `+unifiedDictSelectCols,
			prior.ID, name, in.Value, in.OrderNum, in.Description,
			in.ExtValue1, in.ExtValue2, in.ExtValue3, in.ExtValue4, in.Remark,
			strings.TrimSpace(in.ItemType), parent, scope.Actor.ID).Scan)
		if err != nil {
			return err
		}
		return item.audit(ctx, tx, scope, "config.dictionary.update")
	}) {
		httpx.WriteJSON(w, http.StatusOK, item)
	}
}

func (s DictionaryAPI) Delete(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.Edit(w, r)
	if !ok {
		return
	}
	item := UnifiedDictionaryItem{ID: r.PathValue("id")}
	ctx := r.Context()
	if writeDictionary(w, r, scope, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, "DELETE FROM config_dictionaries WHERE id=$1 RETURNING namespace,code", item.ID).Scan(&item.Namespace, &item.Code)
		var pgErr *pq.Error
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return envapi.Blocked{Gate: "dictionary", Code: "in_use", Message: "还有下级字典项，请先逐项删除"}
		}
		if err != nil {
			return err
		}
		return item.audit(ctx, tx, scope, "config.dictionary.delete")
	}) {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": item.ID})
	}
}

func dictionaryScope(w http.ResponseWriter, r *http.Request) (string, bool) {
	q := r.URL.Query()
	ns := q.Get("namespace")
	if len(q["namespace"]) != 1 || !validDictionaryNamespace(ns) {
		httpx.FailField(w, "namespace", "请选择平台或交付空间")
		return "", false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return ns, true
}

func (s DictionaryAPI) Export(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.Read(w, r)
	if !ok {
		return
	}
	ns, ok := dictionaryScope(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	rows, err := scope.DB.QueryContext(ctx, "SELECT "+unifiedDictSelectCols+" FROM config_dictionaries WHERE namespace=$1"+dictionaryOrder, ns)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	var data []dictionarybook.Row
	for rows.Next() {
		x, err := scanUnifiedDictionaryItem(rows.Scan)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		data = append(data, dictionarybook.Row{Namespace: ns, Code: x.Code, Name: x.Name, Parent: x.ParentCode, Type: x.ItemType, Value: x.Value, Order: x.OrderNum, Description: x.Description,
			Ext1: x.ExtValue1, Ext2: x.ExtValue2, Ext3: x.ExtValue3, Ext4: x.ExtValue4, Remark: x.Remark, Encrypted: x.Encrypted})
	}
	if err = rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	b, err := dictionarybook.Build(data)
	if err != nil {
		envapi.Fail(w, err, "字典项不存在")
		return
	}
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Disposition", "attachment; filename=dictionary-"+ns+".xlsx")
	w.Write(b)
}

func (s DictionaryAPI) Import(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.Edit(w, r)
	if !ok {
		return
	}
	ns, ok := dictionaryScope(w, r)
	if !ok {
		return
	}
	data, err := dictionarybook.Upload(w, r, ns)
	if err != nil {
		envapi.Fail(w, err, "字典项不存在")
		return
	}
	ctx := r.Context()
	var result DictionaryImportResult
	if writeDictionary(w, r, scope, func(tx *sql.Tx) error {
		items, err := importDictionaryRows(ctx, tx, scope.Actor.ID, ns, data)
		if err != nil {
			return err
		}
		result = DictionaryImportResult{EnvironmentID: scope.Env, Namespace: ns, Imported: len(items), Items: items}
		return scope.Audit(ctx, tx, "config.dictionary.import", ns, map[string]any{"count": len(items)})
	}) {
		httpx.WriteJSON(w, http.StatusCreated, result)
	}
}

// 只查工作簿用到的编码。先检查整棵树，再批量写入，允许子项排在父项前面。
func importDictionaryRows(ctx context.Context, tx *sql.Tx, actor, ns string, data []dictionarybook.Row) ([]DictionaryImportItem, error) {
	codes := make([]string, 0, len(data)*2)
	parents := make(map[string]string, len(data))
	for _, x := range data {
		codes = append(codes, x.Code, x.Parent)
		parents[x.Code] = x.Parent
	}
	found, err := store.Rows(ctx, tx, func(row *sql.Rows, code *string) error { return row.Scan(code) },
		"SELECT code FROM config_dictionaries WHERE namespace=$1 AND code=ANY($2)", ns, pq.Array(codes))
	if err != nil {
		return nil, err
	}
	existing := map[string]bool{"0": true}
	for _, code := range found {
		existing[code] = true
	}
	checked := map[string]bool{}
	for _, x := range data {
		if existing[x.Code] {
			return nil, httpx.OneField(fmt.Sprintf("rows[%d].code", x.Number), "当前空间已有此编码")
		}
		if parents[x.Parent] == "" && !existing[x.Parent] {
			return nil, httpx.OneField(fmt.Sprintf("rows[%d].parentCode", x.Number), "当前空间和工作簿中均无此父项")
		}
		path := map[string]bool{}
		for p := x.Code; parents[p] != "" && !checked[p]; p = parents[p] {
			if path[p] {
				return nil, httpx.OneField(fmt.Sprintf("rows[%d].parentCode", x.Number), "父项不能循环引用")
			}
			path[p] = true
		}
		for p := range path {
			checked[p] = true
		}
	}
	stmt, err := tx.PrepareContext(ctx, pq.CopyIn("config_dictionaries", "id", "namespace", "parent_code", "item_type", "code", "name", "value", "order_num", "description", "ext_value1", "ext_value2", "ext_value3", "ext_value4", "remark", "created_by", "updated_by"))
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	result := make([]DictionaryImportItem, 0, len(data))
	for _, x := range data {
		id := "dict_" + store.UID()
		var parent any
		if x.Parent != "0" {
			parent = x.Parent
		}
		if _, err = stmt.ExecContext(ctx, id, ns, parent, dictionaryType(ns, x.Type), x.Code, x.Name, x.Value, x.Order, x.Description, x.Ext1, x.Ext2, x.Ext3, x.Ext4, x.Remark, actor, actor); err != nil {
			return nil, err
		}
		result = append(result, DictionaryImportItem{Row: x.Number, ID: id, Code: x.Code})
	}
	if _, err = stmt.ExecContext(ctx); err != nil {
		return nil, err
	}
	return result, stmt.Close()
}
