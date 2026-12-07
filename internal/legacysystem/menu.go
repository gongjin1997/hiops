// Package legacysystem implements the navigation supplied by the released ops-system controller.
package legacysystem

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"
)

//go:embed menu.sql
var MenuSchema string

//go:embed service_model_navigation.sql
var ServiceModelNavigationSchema string

const MenuPrefix = "/liveops/system/api/menu"

type Viewer struct {
	ID, Username, Name, Role, App, Environment string
	Permissions                                []string
}
type Authorize func(http.ResponseWriter, *http.Request, bool) (Viewer, bool)
type Menu struct {
	id                                                               int
	name, url, icon, lang, permission, description, creator, updater *string
	parent, enabled, order                                           *int
	created, updated                                                 *time.Time
}
type jsonMap = map[string]any
type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}
type Service struct {
	db        *sql.DB
	authorize Authorize
	configKey string
	sm4Key    []byte
	useSM4    bool
}

type CipherOptions struct {
	ConfigKey string
	SM4Key    []byte
	UseSM4    bool
}

func Register(mux *http.ServeMux, db *sql.DB, authorize Authorize, key ...string) {
	opts := CipherOptions{}
	if len(key) > 0 {
		opts.ConfigKey = key[0]
	}
	RegisterWithCipher(mux, db, authorize, opts)
}

func RegisterWithCipher(mux *http.ServeMux, db *sql.DB, authorize Authorize, opts CipherOptions) {
	s := Service{db: db, authorize: authorize, configKey: opts.ConfigKey, sm4Key: append([]byte(nil), opts.SM4Key...), useSM4: opts.UseSM4}
	s.registerConfigFiles(mux)
	s.registerTextChecks(mux)
	s.registerDashboard(mux)
	s.registerSystemData(mux)
	s.registerMasters(mux)
	s.registerSaltBindings(mux)
	s.registerSaltFileRules(mux)
	s.registerBasicOperations(mux)
	for _, op := range []struct {
		method, path string
		admin        bool
		fn           func(*http.Request, Viewer, jsonMap) (jsonMap, error)
	}{
		{"POST", "/root", false, s.menuTree}, {"GET", "", true, s.searchMenu}, {"POST", "/viewitem", true, s.viewMenu},
		{"GET", "/visibility-options", true, s.menuVisibilityOptions},
		{"POST", "", true, s.writeMenu}, {"PUT", "", true, s.writeMenu}, {"DELETE", "", true, s.writeMenu},
	} {
		mux.HandleFunc(op.method+" "+MenuPrefix+op.path, func(w http.ResponseWriter, r *http.Request) {
			v, ok := authorize(w, r, op.admin)
			if !ok {
				return
			}
			input := jsonMap{}
			if r.Method != "GET" && r.Method != "HEAD" {
				dec := json.NewDecoder(r.Body)
				dec.UseNumber()
				if err := dec.Decode(&input); err != nil || input == nil {
					http.Error(w, "请求体格式错误", 400)
					return
				}
			}
			out, err := op.fn(r, v, input)
			if err != nil {
				out = menuPage(nil)
				out["status"] = "1001"
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(out)
		})
	}
}
func menuPage(input jsonMap) jsonMap {
	v := jsonMap{"pageNum": 1, "pageSize": 10, "result": 0}
	for _, k := range []string{"pageNum", "pageSize", "id", "menuItem", "menuItemId", "currentRole", "action", "createdBy", "itemName", "showOrder", "permission", "account", "language", "data", "search", "list", "total", "message", "currentUser", "beginDate", "endTime"} {
		if x, ok := input[k]; ok {
			v[k] = x
		}
	}
	v["status"] = "0000"
	return v
}

const memberMenuPermission = "common.default.search"
const adminMenuPermission = "common.admin.operate"

func (s Service) menuVisibilityOptions(r *http.Request, v Viewer, _ jsonMap) (jsonMap, error) {
	options := []jsonMap{
		{"permCode": memberMenuPermission, "permName": "环境成员可见"},
		{"permCode": adminMenuPermission, "permName": "仅管理员可见"},
	}
	// Keep historical menu values selectable alongside locally managed permissions.
	rows, err := s.db.QueryContext(r.Context(), `SELECT code,coalesce(max(name),'仅管理员可见（'||code||'）') FROM (
 SELECT permission AS code,NULL::text AS name FROM liveops_menu_item WHERE permission <> '' AND permission NOT IN ($1,$2)
 UNION ALL SELECT code,name FROM liveops_access_permissions WHERE env=$3
 ) choices GROUP BY code ORDER BY code`, memberMenuPermission, adminMenuPermission, v.Environment)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var code, name string
		if err := rows.Scan(&code, &name); err != nil {
			return nil, err
		}
		options = append(options, jsonMap{"permCode": code, "permName": name})
	}
	return jsonMap{"status": "0000", "list": options}, rows.Err()
}
func menuList(ctx context.Context, db queryer, conditions string, args []any, lang string, tail string) ([]Menu, error) {
	// The localized name overrides the stored name only when that language has a translation.
	query := `SELECT m.menu_item_id,coalesce(i.name,m.name),m.url,m.url_type,m.i18n_key,m.parent_id,m.permission,m.enabled,m.show_order,m.description,m.created_by,m.last_updated_by,m.created_date,m.last_updated_date
 FROM liveops_menu_item m LEFT JOIN liveops_menu_i18n i ON i.code=m.i18n_key AND i.language=$1 WHERE ` + conditions + tail
	rows, err := db.QueryContext(ctx, query, append([]any{lang}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Menu{}
	for rows.Next() {
		var m Menu
		if err = rows.Scan(&m.id, &m.name, &m.url, &m.icon, &m.lang, &m.parent, &m.permission, &m.enabled, &m.order, &m.description, &m.creator, &m.updater, &m.created, &m.updated); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
func iValue(v any) int {
	switch x := v.(type) {
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	case float64:
		return int(x)
	case int:
		return x
	}
	return 0
}
func menuDTO(m Menu) jsonMap {
	out := jsonMap{"key": m.id, "value": m.id, "enabled": m.enabled != nil && *m.enabled == 1}
	textFields := map[string]*string{"name": m.name, "label": m.name, "url": m.url, "icon": m.icon, "i18nKey": m.lang, "permission": m.permission, "description": m.description}
	for k, v := range textFields {
		if v != nil {
			out[k] = *v
		}
	}
	if m.parent != nil {
		out["parentId"] = *m.parent
	}
	if m.order != nil {
		out["showOrder"] = *m.order
	}
	return out
}
func menuChildren(rows []Menu, root int) []jsonMap {
	descendants := map[int][]Menu{}
	for _, m := range rows {
		p := 0
		if m.parent != nil {
			p = *m.parent
		}
		descendants[p] = append(descendants[p], m)
	}
	seen := map[int]bool{}
	var visit func(int) []jsonMap
	visit = func(p int) []jsonMap {
		out := []jsonMap{}
		for _, m := range descendants[p] {
			if seen[m.id] {
				continue
			}
			seen[m.id] = true
			node := menuDTO(m)
			children := visit(m.id)
			if len(children) > 0 {
				node["children"] = children
			}
			out = append(out, node)
		}
		return out
	}
	return visit(root)
}
func (s Service) menuTree(r *http.Request, v Viewer, in jsonMap) (jsonMap, error) {
	lang := "zh-CN"
	if cookie, err := r.Cookie("_ROMA_LANG"); err == nil && strings.EqualFold(cookie.Value, "en-US") {
		lang = "en-US"
	}
	condition := "true"
	var args []any
	if v.Role != "admin" {
		condition = "m.permission=ANY($2::text[])"
		args = []any{pq.Array(append([]string{memberMenuPermission}, v.Permissions...))}
	}
	rows, err := menuList(r.Context(), s.db, condition, args, lang, " ORDER BY m.show_order NULLS LAST,m.menu_item_id")
	if err != nil {
		return nil, err
	}
	out := menuPage(in)
	out["listDto"] = menuChildren(rows, iValue(in["id"]))
	return out, nil
}
func stringVal(v any) string { s, _ := v.(string); return s }
func (s Service) searchMenu(r *http.Request, _ Viewer, _ jsonMap) (jsonMap, error) {
	name, actor := r.URL.Query().Get("itemName"), r.URL.Query().Get("createdBy")
	if name != "" && actor != "" {
		out := menuPage(nil)
		out["status"] = "1001"
		return out, nil
	}
	rows, err := menuList(r.Context(), s.db, "($2='' OR m.name=$2) AND ($3='' OR m.created_by=$3)", []any{name, actor}, "", " ORDER BY m.menu_item_id LIMIT 10")
	if err != nil {
		return nil, err
	}
	out := menuPage(nil)
	items := []jsonMap{}
	for _, m := range rows {
		items = append(items, menuDTO(m))
	}
	out["listDto"] = items
	return out, nil
}
func (s Service) viewMenu(r *http.Request, _ Viewer, in jsonMap) (jsonMap, error) {
	rows, err := menuList(r.Context(), s.db, "m.menu_item_id=$2", []any{iValue(in["menuItemId"])}, "", "")
	if err != nil {
		return nil, err
	}
	out := menuPage(in)
	if len(rows) == 0 {
		return out, nil
	}
	m := rows[0]
	item := menuDTO(m)
	delete(item, "label")
	delete(item, "value")
	delete(item, "key")
	delete(item, "children")
	delete(item, "icon")
	item["menuItemId"] = m.id
	if m.icon != nil {
		item["urlType"] = *m.icon
	}
	item["enabled"] = m.enabled
	if m.creator != nil {
		item["createdBy"] = *m.creator
	}
	if m.updater != nil {
		item["lastUpdatedBy"] = *m.updater
	}
	if m.created != nil {
		item["createdDate"] = m.created.Format("2006-01-02 15:04:05")
	}
	if m.updated != nil {
		item["lastUpdatedDate"] = m.updated.Format("2006-01-02 15:04:05")
	}
	out["menuItem"] = item
	return out, nil
}
func (s Service) writeMenu(r *http.Request, v Viewer, in jsonMap) (jsonMap, error) {
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	out := menuPage(in)
	ctx := r.Context()
	var changed sql.Result
	if r.Method == "DELETE" {
		changed, err = tx.ExecContext(ctx, "DELETE FROM liveops_menu_item WHERE menu_item_id=$1", iValue(in["id"]))
	} else {
		item, ok := in["menuItem"].(map[string]any)
		if !ok {
			return nil, errors.New("menu item required")
		}
		if href := stringVal(item["url"]); strings.HasPrefix(href, "//") || strings.ContainsAny(href, "\\\r\n") || strings.Contains(strings.SplitN(href, "/", 2)[0], ":") {
			return nil, errors.New("menu URL must be local")
		}
		if r.Method == "POST" {
			changed, err = tx.ExecContext(ctx, `INSERT INTO liveops_menu_item(name,url,url_type,i18n_key,parent_id,permission,enabled,show_order,description,last_updated_date,last_updated_by,created_by,created_date) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,now(),$10,$10,now())`, item["name"], item["url"], item["urlType"], item["i18nKey"], item["parentId"], item["permission"], item["enabled"], item["showOrder"], item["description"], v.Username)
		} else {
			changed, err = tx.ExecContext(ctx, `UPDATE liveops_menu_item SET name=$1,url=$2,url_type=$3,parent_id=$4,permission=$5,enabled=$6,show_order=$7,description=$8,last_updated_date=now(),last_updated_by=$9 WHERE menu_item_id=$10`, item["name"], item["url"], item["urlType"], item["parentId"], item["permission"], item["enabled"], item["showOrder"], item["description"], v.Username, iValue(item["menuItemId"]))
		}
	}
	if err != nil {
		return nil, err
	}
	n, err := changed.RowsAffected()
	if err != nil {
		return nil, err
	}
	out["result"] = n
	_, err = tx.ExecContext(ctx, "INSERT INTO audit_events(project_id,actor,action,target) VALUES($1,$2,$3,$4)", r.PathValue("project"), v.ID, "legacy.system.menu."+r.Method, r.URL.Path)
	if err != nil {
		return nil, err
	}
	return out, tx.Commit()
}
