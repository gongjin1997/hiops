package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

const (
	ComponentTemplatePrefix = ServicePrefix + "/component/template"
	componentTemplateFamily = "ops_component_template_t"
	maxComponentImportSize  = 200

	ComponentTypeGeneral    = "通用"
	ComponentStatusActive   = "active"
	ComponentStatusDisabled = "已停用"
	componentRetiredReason  = "原外部模板类型或格式已停用，仅支持查看或删除"
)

func (s service) registerComponentTemplates(m *http.ServeMux, access func(http.Handler) http.Handler) {
	m.Handle("POST "+ComponentTemplatePrefix+"/query", access(s.handle(s.queryComponentTemplates)))
	m.Handle("POST "+ComponentTemplatePrefix+"/save", access(s.handle(s.saveComponentTemplate)))
	m.Handle("POST "+ComponentTemplatePrefix+"/update", access(s.handle(s.updateComponentTemplate)))
	m.Handle("POST "+ComponentTemplatePrefix+"/import", access(http.HandlerFunc(s.importComponentTemplatesHTTP)))
	m.Handle("DELETE "+ComponentTemplatePrefix+"/delete/{id}", access(http.HandlerFunc(s.deleteComponentTemplateHTTP)))
}

func normalizeComponentType(raw string) (string, bool) {
	v := strings.TrimSpace(raw)
	if v == ComponentTypeGeneral || strings.EqualFold(v, "general") {
		return ComponentTypeGeneral, true
	}
	return "", false
}

func normalizeComponentContentType(raw string) (string, bool) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "JSON":
		return "JSON", true
	case "YAML":
		return "YAML", true
	default:
		return "", false
	}
}

func isComponentTemplateDisabled(doc document) bool {
	if doc == nil {
		return false
	}
	if b, ok := doc["disabled"].(bool); ok && b {
		return true
	}
	if strings.TrimSpace(doc.string("status")) == ComponentStatusDisabled {
		return true
	}
	typ := strings.TrimSpace(doc.string("type"))
	ct := strings.ToUpper(strings.TrimSpace(doc.string("contentType")))
	if ct != "JSON" && ct != "YAML" {
		return true
	}
	if typ != ComponentTypeGeneral && !strings.EqualFold(typ, "general") && typ != httpx.LegacyComponentType {
		return true
	}
	return false
}

func normalizeComponentTemplateForRead(doc document) document {
	if doc == nil {
		return doc
	}
	out := make(document, len(doc)+3)
	for k, v := range doc {
		out[k] = v
	}
	if isComponentTemplateDisabled(doc) {
		out["status"] = ComponentStatusDisabled
		out["disabled"] = true
		if strings.TrimSpace(out.string("retiredReason")) == "" {
			out["retiredReason"] = componentRetiredReason
		}
		return out
	}
	out["type"] = ComponentTypeGeneral
	if ct, ok := normalizeComponentContentType(out.string("contentType")); ok {
		out["contentType"] = ct
	}
	out["status"] = ComponentStatusActive
	out["disabled"] = false
	delete(out, "retiredReason")
	return out
}

// MigrateComponentTemplatesTx upgrades legacy native component templates to
// the converged "通用" type (JSON/YAML) and marks retired external types/TF
// templates as "已停用" (viewable and deletable, but not editable or usable).
func MigrateComponentTemplatesTx(ctx context.Context, tx *sql.Tx) (int, error) {
	table := store.LegacyTablePrefix + "deployment_doc"
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil {
		return 0, err
	}
	if !exists {
		return 0, nil
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT id, payload FROM `+table+` WHERE family=$1 ORDER BY seq ASC`, componentTemplateFamily)
	if err != nil {
		return 0, err
	}
	type entry struct {
		id  string
		doc document
	}
	var list []entry
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return 0, err
		}
		var d document
		if err := json.Unmarshal(raw, &d); err != nil {
			rows.Close()
			return 0, err
		}
		list = append(list, entry{id: id, doc: d})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	migrated := 0
	for _, item := range list {
		cur := item.doc
		next := normalizeComponentTemplateForRead(cur)
		if cur.string("type") == next.string("type") &&
			cur.string("contentType") == next.string("contentType") &&
			cur.string("status") == next.string("status") &&
			cur["disabled"] == next["disabled"] &&
			cur.string("retiredReason") == next.string("retiredReason") {
			continue
		}
		if err := saveDocument(ctx, tx, componentTemplateFamily, item.id, next); err != nil {
			return migrated, err
		}
		migrated++
	}
	return migrated, nil
}

func validateComponentTemplate(doc document, requireID bool) error {
	if requireID && strings.TrimSpace(doc.string("id")) == "" {
		return modelError("组件模板id不能为空!")
	}
	code := strings.TrimSpace(doc.string("code"))
	name := strings.TrimSpace(doc.string("name"))
	typ := strings.TrimSpace(doc.string("type"))
	group := strings.TrimSpace(doc.string("group"))
	contentType := strings.TrimSpace(doc.string("contentType"))
	content := doc.string("content")
	desc := doc.string("desc")

	if code == "" {
		return modelError("组件模板编码不能为空")
	}
	if utf8.RuneCountInString(code) > 64 {
		return modelError("组件模板编码长度不能超过64个字符")
	}
	if name == "" {
		return modelError("组件模板名称不能为空")
	}
	if utf8.RuneCountInString(name) > 64 {
		return modelError("组件模板名称长度不能超过64个字符")
	}
	if _, ok := normalizeComponentType(typ); !ok {
		return modelError("组件模板类型只支持“通用”")
	}
	if utf8.RuneCountInString(group) > 64 {
		return modelError("组件模板分组长度不能超过64个字符")
	}
	normalizedCT, ok := normalizeComponentContentType(contentType)
	if !ok {
		return modelError("组件模板内容类型只支持 JSON、YAML")
	}
	if strings.TrimSpace(content) == "" {
		return modelError("组件模板内容不能为空")
	}
	if utf8.RuneCountInString(content) > 5000 {
		return modelError("组件模板内容长度不能超过5000个字符")
	}
	if utf8.RuneCountInString(desc) > 5000 {
		return modelError("组件模板描述长度不能超过5000个字符")
	}
	if !validComponentTemplateContent(normalizedCT, content) {
		return modelError("组件模板内容格式错误，请检查!")
	}
	return nil
}

func validComponentTemplateContent(contentType, content string) bool {
	switch strings.ToUpper(strings.TrimSpace(contentType)) {
	case "JSON":
		var parsed any
		return json.Unmarshal([]byte(content), &parsed) == nil
	case "YAML":
		var parsed any
		return yaml.Unmarshal([]byte(content), &parsed) == nil
	default:
		return false
	}
}

func loadAllComponentTemplates(ctx *http.Request, tx *sql.Tx) ([]document, error) {
	rows, err := tx.QueryContext(ctx.Context(),
		`SELECT payload FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 ORDER BY seq DESC`, componentTemplateFamily)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []document{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var d document
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s service) queryComponentTemplates(r *http.Request, in document) (reply, error) {
	tx, err := s.db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	all, err := loadAllComponentTemplates(r, tx)
	if err != nil {
		return reply{}, err
	}
	idFilter := strings.TrimSpace(in.string("id"))
	codeFilter := strings.ToLower(strings.TrimSpace(in.string("code")))
	nameFilter := strings.ToLower(strings.TrimSpace(in.string("name")))
	typeFilter := strings.TrimSpace(in.string("type"))
	groupFilter := strings.TrimSpace(in.string("group"))
	ctFilter := strings.TrimSpace(in.string("contentType"))
	statusFilter := strings.TrimSpace(in.string("status"))
	usableOnly, _ := in["usableOnly"].(bool)
	keyword := strings.ToLower(strings.TrimSpace(in.string("keyword")))

	filtered := make([]document, 0, len(all))
	for _, raw := range all {
		d := normalizeComponentTemplateForRead(raw)
		if usableOnly && isComponentTemplateDisabled(d) {
			continue
		}
		if idFilter != "" && d.string("id") != idFilter {
			continue
		}
		if codeFilter != "" && !strings.Contains(strings.ToLower(d.string("code")), codeFilter) {
			continue
		}
		if nameFilter != "" && !strings.Contains(strings.ToLower(d.string("name")), nameFilter) {
			continue
		}
		if typeFilter != "" && d.string("type") != typeFilter {
			continue
		}
		if groupFilter != "" && d.string("group") != groupFilter {
			continue
		}
		if ctFilter != "" && !strings.EqualFold(d.string("contentType"), ctFilter) {
			continue
		}
		if statusFilter != "" && d.string("status") != statusFilter {
			continue
		}
		if keyword != "" {
			hay := strings.ToLower(d.string("code") + " " + d.string("name") + " " + d.string("desc") + " " + d.string("group"))
			if !strings.Contains(hay, keyword) {
				continue
			}
		}
		filtered = append(filtered, d)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		return filtered[i].string("lastUpdatedDate") > filtered[j].string("lastUpdatedDate")
	})
	total := len(filtered)
	pageNum, pageSize := positiveInt(in["pageNum"], 1), positiveInt(in["pageSize"], 20)
	if pageSize > 500 {
		pageSize = 500
	}
	start := (pageNum - 1) * pageSize
	if start > total {
		start = total
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	return reply{Code: "200", Total: &total, Data: filtered[start:end]}, nil
}

func (s service) saveComponentTemplate(r *http.Request, in document) (reply, error) {
	if err := validateComponentTemplate(in, false); err != nil {
		return reply{}, err
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	all, err := loadAllComponentTemplates(r, tx)
	if err != nil {
		return reply{}, err
	}
	code := strings.TrimSpace(in.string("code"))
	name := strings.TrimSpace(in.string("name"))
	for _, existing := range all {
		if existing.string("code") == code {
			return reply{}, modelError("组件模板编码已经存在!")
		}
		if existing.string("name") == name {
			return reply{}, modelError("组件模板名称已经存在!")
		}
	}

	now := time.Now().Format(timeFormat)
	user := r.Header.Get("userid")
	id := uuid()
	normalizedType, _ := normalizeComponentType(in.string("type"))
	normalizedCT, _ := normalizeComponentContentType(in.string("contentType"))
	doc := document{
		"id":              id,
		"code":            code,
		"name":            name,
		"type":            normalizedType,
		"group":           strings.TrimSpace(in.string("group")),
		"contentType":     normalizedCT,
		"content":         in.string("content"),
		"desc":            in.string("desc"),
		"status":          ComponentStatusActive,
		"disabled":        false,
		"createdBy":       user,
		"createdDate":     now,
		"lastUpdatedBy":   user,
		"lastUpdatedDate": now,
	}
	if err := saveDocument(r.Context(), tx, componentTemplateFamily, id, doc); err != nil {
		return reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "component.template.save", id)
	return reply{Code: "200", Data: id}, nil
}

func (s service) updateComponentTemplate(r *http.Request, in document) (reply, error) {
	id := strings.TrimSpace(in.string("id"))
	if id == "" {
		return reply{}, modelError("组件模板id不能为空!")
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	all, err := loadAllComponentTemplates(r, tx)
	if err != nil {
		return reply{}, err
	}
	var current document
	for _, existing := range all {
		if existing.string("id") == id {
			current = existing
			break
		}
	}
	if current == nil {
		return reply{}, modelError("组件模板不存在!")
	}
	if isComponentTemplateDisabled(current) {
		return reply{}, modelError("组件模板已停用，仅支持查看或删除，不可编辑或使用")
	}
	if err := validateComponentTemplate(in, true); err != nil {
		return reply{}, err
	}
	code := strings.TrimSpace(in.string("code"))
	name := strings.TrimSpace(in.string("name"))
	for _, existing := range all {
		if existing.string("id") == id {
			continue
		}
		if existing.string("code") == code {
			return reply{}, modelError("组件模板编码已经存在!")
		}
		if existing.string("name") == name {
			return reply{}, modelError("组件模板名称已经存在!")
		}
	}
	now := time.Now().Format(timeFormat)
	user := r.Header.Get("userid")
	normalizedType, _ := normalizeComponentType(in.string("type"))
	normalizedCT, _ := normalizeComponentContentType(in.string("contentType"))
	doc := document{
		"id":              id,
		"code":            code,
		"name":            name,
		"type":            normalizedType,
		"group":           strings.TrimSpace(in.string("group")),
		"contentType":     normalizedCT,
		"content":         in.string("content"),
		"desc":            in.string("desc"),
		"status":          ComponentStatusActive,
		"disabled":        false,
		"createdBy":       current.string("createdBy"),
		"createdDate":     current.string("createdDate"),
		"lastUpdatedBy":   user,
		"lastUpdatedDate": now,
	}
	if err := saveDocument(r.Context(), tx, componentTemplateFamily, id, doc); err != nil {
		return reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "component.template.update", id)
	return reply{Code: "200", Data: id}, nil
}

func (s service) deleteComponentTemplateHTTP(w http.ResponseWriter, r *http.Request) {
	result, err := s.deleteComponentTemplate(r, nil)
	if err != nil {
		result = errorReply(err)
	}
	writeReply(w, result)
}

func (s service) deleteComponentTemplate(r *http.Request, _ document) (reply, error) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		return reply{}, modelError("组件模板id不能为空!")
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(r.Context(),
		`DELETE FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2`, componentTemplateFamily, id)
	if err != nil {
		return reply{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return reply{}, modelError("组件模板不存在!")
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "component.template.delete", id)
	return reply{Code: "200", Data: id}, nil
}

func (s service) importComponentTemplatesHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeAppModelReply(w, reply{Code: "201", Message: "请求体读取失败"})
		return
	}
	var items []document
	if err := json.Unmarshal(raw, &items); err != nil {
		writeAppModelReply(w, reply{Code: "201", Message: "导入组件模板数据格式错误"})
		return
	}
	if len(items) == 0 {
		writeAppModelReply(w, reply{Code: "201", Message: "导入组件模板数据不能为空"})
		return
	}
	if len(items) > maxComponentImportSize {
		writeAppModelReply(w, reply{Code: "201", Message: "导入组件模板数量不能超过200条！"})
		return
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeAppModelReply(w, reply{Code: "201", Message: "数据库不可用"})
		return
	}
	defer tx.Rollback()

	existingList, err := loadAllComponentTemplates(r, tx)
	if err != nil {
		writeAppModelReply(w, reply{Code: "201", Message: "查询已有组件模板失败"})
		return
	}
	byCode := map[string]document{}
	byName := map[string]document{}
	for _, d := range existingList {
		byCode[d.string("code")] = d
		byName[d.string("name")] = d
	}

	now := time.Now().Format(timeFormat)
	user := r.Header.Get("userid")
	imported := 0
	updated := 0
	var failures []string

	for idx, item := range items {
		if err := validateComponentTemplate(item, false); err != nil {
			failures = append(failures, err.Error())
			continue
		}
		code := strings.TrimSpace(item.string("code"))
		name := strings.TrimSpace(item.string("name"))
		var id, createdBy, createdDate string
		if prev, ok := byCode[code]; ok {
			if isComponentTemplateDisabled(prev) {
				failures = append(failures, "组件模板已停用，不可更新或使用: "+code)
				continue
			}
			if other, nameTaken := byName[name]; nameTaken && other.string("id") != prev.string("id") {
				failures = append(failures, "组件模板名称冲突: "+name)
				continue
			}
			id = prev.string("id")
			createdBy = prev.string("createdBy")
			createdDate = prev.string("createdDate")
			updated++
		} else if _, nameTaken := byName[name]; nameTaken {
			failures = append(failures, "组件模板名称已经存在: "+name)
			continue
		} else {
			id = uuid()
			createdBy = user
			createdDate = now
			imported++
		}
		normalizedType, _ := normalizeComponentType(item.string("type"))
		normalizedCT, _ := normalizeComponentContentType(item.string("contentType"))
		doc := document{
			"id":              id,
			"code":            code,
			"name":            name,
			"type":            normalizedType,
			"group":           strings.TrimSpace(item.string("group")),
			"contentType":     normalizedCT,
			"content":         item.string("content"),
			"desc":            item.string("desc"),
			"status":          ComponentStatusActive,
			"disabled":        false,
			"createdBy":       createdBy,
			"createdDate":     createdDate,
			"lastUpdatedBy":   user,
			"lastUpdatedDate": now,
		}
		if err := saveDocument(r.Context(), tx, componentTemplateFamily, id, doc); err != nil {
			writeAppModelReply(w, reply{Code: "201", Message: "保存组件模板失败"})
			return
		}
		byCode[code] = doc
		byName[name] = doc
		_ = idx
	}
	if err := tx.Commit(); err != nil {
		writeAppModelReply(w, reply{Code: "201", Message: "提交事务失败"})
		return
	}
	s.record(r, "component.template.import", "batch")
	writeAppModelReply(w, reply{
		Code: "200",
		Data: document{
			"imported": imported,
			"updated":  updated,
			"failed":   len(failures),
			"errors":   failures,
		},
	})
}

func writeAppModelReply(w http.ResponseWriter, r reply) {
	body := document{"code": r.Code}
	if r.Message != "" {
		body["msg"] = r.Message
	}
	if r.Data != nil {
		body["data"] = r.Data
	}
	if r.Total != nil {
		body["total"] = *r.Total
	}
	for k, v := range r.Fields {
		body[k] = v
	}
	_ = json.NewEncoder(w).Encode(body)
}

func positiveInt(raw any, fallback int) int {
	switch v := raw.(type) {
	case json.Number:
		if n, err := parsePositiveDecimal(string(v)); err == nil && n > 0 {
			return n
		}
	case float64:
		if int(v) > 0 {
			return int(v)
		}
	case int:
		if v > 0 {
			return v
		}
	case string:
		if n, err := parsePositiveDecimal(v); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func parsePositiveDecimal(s string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("empty")
	}
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, errors.New("non-digit")
		}
		n = n*10 + int(s[i]-'0')
	}
	return n, nil
}
