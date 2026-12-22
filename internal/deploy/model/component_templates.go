package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/recordformat"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
	"hiops/internal/httpx"

	"hiops/internal/deploy/contract"
)

const (
	componentTemplateFamily = "ops_component_template_t"
	maxComponentImportSize  = 200

	componentRetiredReason = "原外部模板类型或格式已停用，仅支持查看或删除"
)

func (s Service) RegisterComponentTemplates(m *http.ServeMux, access func(http.Handler) http.Handler) {
	m.Handle("POST "+contract.ComponentTemplatePrefix+"/query", access(s.Handle(s.queryComponentTemplates)))
	m.Handle("POST "+contract.ComponentTemplatePrefix+"/save", access(s.Handle(s.saveComponentTemplate)))
	m.Handle("POST "+contract.ComponentTemplatePrefix+"/update", access(s.Handle(s.updateComponentTemplate)))
	m.Handle("POST "+contract.ComponentTemplatePrefix+"/import", access(http.HandlerFunc(s.importComponentTemplatesHTTP)))
	m.Handle("DELETE "+contract.ComponentTemplatePrefix+"/delete/{id}", access(http.HandlerFunc(s.deleteComponentTemplateHTTP)))
}

func normalizeComponentType(raw string) (string, bool) {
	v := strings.TrimSpace(raw)
	if v == contract.ComponentTypeGeneral || strings.EqualFold(v, "general") {
		return contract.ComponentTypeGeneral, true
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

func isComponentTemplateDisabled(doc contract.Document) bool {
	if doc == nil {
		return false
	}
	if b, ok := doc["disabled"].(bool); ok && b {
		return true
	}
	if strings.TrimSpace(doc.String("status")) == contract.ComponentStatusDisabled {
		return true
	}
	typ := strings.TrimSpace(doc.String("type"))
	ct := strings.ToUpper(strings.TrimSpace(doc.String("contentType")))
	if ct != "JSON" && ct != "YAML" {
		return true
	}
	if typ != contract.ComponentTypeGeneral && !strings.EqualFold(typ, "general") && typ != httpx.LegacyComponentType && typ != recordformat.V1().Template.Component {
		return true
	}
	return false
}

func normalizeComponentTemplateForRead(doc contract.Document) contract.Document {
	if doc == nil {
		return doc
	}
	out := make(contract.Document, len(doc)+3)
	for k, v := range doc {
		out[k] = v
	}
	if isComponentTemplateDisabled(doc) {
		out["status"] = contract.ComponentStatusDisabled
		out["disabled"] = true
		if strings.TrimSpace(out.String("retiredReason")) == "" {
			out["retiredReason"] = componentRetiredReason
		}
		return out
	}
	out["type"] = contract.ComponentTypeGeneral
	if ct, ok := normalizeComponentContentType(out.String("contentType")); ok {
		out["contentType"] = ct
	}
	out["status"] = contract.ComponentStatusActive
	out["disabled"] = false
	delete(out, "retiredReason")
	return out
}

// MigrateComponentTemplatesTx upgrades legacy native component templates to
// the converged "通用" type (JSON/YAML) and marks retired external types/TF
// templates as "已停用" (viewable and deletable, but not editable or usable).
func MigrateComponentTemplatesTx(ctx context.Context, tx *sql.Tx) (int, error) {
	const table = "deploy_templates"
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
		doc contract.Document
	}
	var list []entry
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return 0, err
		}
		var d contract.Document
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
		if cur.String("type") == next.String("type") &&
			cur.String("contentType") == next.String("contentType") &&
			cur.String("status") == next.String("status") &&
			cur["disabled"] == next["disabled"] &&
			cur.String("retiredReason") == next.String("retiredReason") {
			continue
		}
		if err := contract.SaveDocument(ctx, tx, componentTemplateFamily, item.id, next); err != nil {
			return migrated, err
		}
		migrated++
	}
	return migrated, nil
}

func validateComponentTemplate(doc contract.Document, requireID bool) error {
	if requireID && strings.TrimSpace(doc.String("id")) == "" {
		return contract.ModelError("组件模板id不能为空!")
	}
	code := strings.TrimSpace(doc.String("code"))
	name := strings.TrimSpace(doc.String("name"))
	typ := strings.TrimSpace(doc.String("type"))
	group := strings.TrimSpace(doc.String("group"))
	contentType := strings.TrimSpace(doc.String("contentType"))
	content := doc.String("content")
	desc := doc.String("desc")

	if code == "" {
		return contract.ModelError("组件模板编码不能为空")
	}
	if utf8.RuneCountInString(code) > 64 {
		return contract.ModelError("组件模板编码长度不能超过64个字符")
	}
	if name == "" {
		return contract.ModelError("组件模板名称不能为空")
	}
	if utf8.RuneCountInString(name) > 64 {
		return contract.ModelError("组件模板名称长度不能超过64个字符")
	}
	if _, ok := normalizeComponentType(typ); !ok {
		return contract.ModelError("组件模板类型只支持“通用”")
	}
	if utf8.RuneCountInString(group) > 64 {
		return contract.ModelError("组件模板分组长度不能超过64个字符")
	}
	normalizedCT, ok := normalizeComponentContentType(contentType)
	if !ok {
		return contract.ModelError("组件模板内容类型只支持 JSON、YAML")
	}
	if strings.TrimSpace(content) == "" {
		return contract.ModelError("组件模板内容不能为空")
	}
	if utf8.RuneCountInString(content) > 5000 {
		return contract.ModelError("组件模板内容长度不能超过5000个字符")
	}
	if utf8.RuneCountInString(desc) > 5000 {
		return contract.ModelError("组件模板描述长度不能超过5000个字符")
	}
	if !validComponentTemplateContent(normalizedCT, content) {
		return contract.ModelError("组件模板内容格式错误，请检查!")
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

func loadAllComponentTemplates(ctx *http.Request, tx *sql.Tx) ([]contract.Document, error) {
	rows, err := tx.QueryContext(ctx.Context(),
		`SELECT payload FROM deploy_templates WHERE family=$1 ORDER BY seq DESC`, componentTemplateFamily)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []contract.Document{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var d contract.Document
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s Service) queryComponentTemplates(r *http.Request, in contract.Document) (contract.Reply, error) {
	tx, err := s.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()

	all, err := loadAllComponentTemplates(r, tx)
	if err != nil {
		return contract.Reply{}, err
	}
	idFilter := strings.TrimSpace(in.String("id"))
	codeFilter := strings.ToLower(strings.TrimSpace(in.String("code")))
	nameFilter := strings.ToLower(strings.TrimSpace(in.String("name")))
	typeFilter := strings.TrimSpace(in.String("type"))
	groupFilter := strings.TrimSpace(in.String("group"))
	ctFilter := strings.TrimSpace(in.String("contentType"))
	statusFilter := strings.TrimSpace(in.String("status"))
	usableOnly, _ := in["usableOnly"].(bool)
	keyword := strings.ToLower(strings.TrimSpace(in.String("keyword")))

	filtered := make([]contract.Document, 0, len(all))
	for _, raw := range all {
		d := normalizeComponentTemplateForRead(raw)
		if usableOnly && isComponentTemplateDisabled(d) {
			continue
		}
		if idFilter != "" && d.String("id") != idFilter {
			continue
		}
		if codeFilter != "" && !strings.Contains(strings.ToLower(d.String("code")), codeFilter) {
			continue
		}
		if nameFilter != "" && !strings.Contains(strings.ToLower(d.String("name")), nameFilter) {
			continue
		}
		if typeFilter != "" && d.String("type") != typeFilter {
			continue
		}
		if groupFilter != "" && d.String("group") != groupFilter {
			continue
		}
		if ctFilter != "" && !strings.EqualFold(d.String("contentType"), ctFilter) {
			continue
		}
		if statusFilter != "" && d.String("status") != statusFilter {
			continue
		}
		if keyword != "" {
			hay := strings.ToLower(d.String("code") + " " + d.String("name") + " " + d.String("desc") + " " + d.String("group"))
			if !strings.Contains(hay, keyword) {
				continue
			}
		}
		filtered = append(filtered, d)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		return filtered[i].String("lastUpdatedDate") > filtered[j].String("lastUpdatedDate")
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
	return contract.Reply{Code: "200", Total: &total, Data: filtered[start:end]}, nil
}

// Both protocols use the same transaction lock and namespace. The legacy
// importer upserts by code; reservations have no writable legacy ID.
func componentNamesForWrite(r *http.Request, tx *sql.Tx) ([]contract.Document, error) {
	docs, err := loadAllComponentTemplates(r, tx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(r.Context(), `SELECT coalesce(payload->>'code',''),coalesce(payload->>'name','')
 FROM deploy_templates WHERE family='dp_component_t'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var code, name string
		if err = rows.Scan(&code, &name); err != nil {
			return nil, err
		}
		docs = append(docs, contract.Document{"code": strings.TrimSpace(code), "name": strings.TrimSpace(name), "disabled": true})
	}
	return docs, rows.Err()
}

func nextComponentRevision(prev contract.Document) int64 {
	if prev == nil {
		return 1
	}
	n, _ := strconv.ParseInt(prev.String("revision"), 10, 64)
	return max(n, 1) + 1
}

func (s Service) saveComponentTemplate(r *http.Request, in contract.Document) (contract.Reply, error) {
	if err := validateComponentTemplate(in, false); err != nil {
		return contract.Reply{}, err
	}
	tx, err := s.LockWrites(r.Context())
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()

	all, err := componentNamesForWrite(r, tx)
	if err != nil {
		return contract.Reply{}, err
	}
	code := strings.TrimSpace(in.String("code"))
	name := strings.TrimSpace(in.String("name"))
	for _, existing := range all {
		if existing.String("code") == code {
			return contract.Reply{}, contract.ModelError("组件模板编码已经存在!")
		}
		if existing.String("name") == name {
			return contract.Reply{}, contract.ModelError("组件模板名称已经存在!")
		}
	}

	now := time.Now().Format(contract.TimeFormat)
	user := r.Header.Get("userid")
	id := contract.UUID()
	normalizedType, _ := normalizeComponentType(in.String("type"))
	normalizedCT, _ := normalizeComponentContentType(in.String("contentType"))
	doc := contract.Document{
		"revision":        1,
		"id":              id,
		"code":            code,
		"name":            name,
		"type":            normalizedType,
		"group":           strings.TrimSpace(in.String("group")),
		"contentType":     normalizedCT,
		"content":         in.String("content"),
		"desc":            in.String("desc"),
		"status":          contract.ComponentStatusActive,
		"disabled":        false,
		"createdBy":       user,
		"createdDate":     now,
		"lastUpdatedBy":   user,
		"lastUpdatedDate": now,
	}
	if err := contract.SaveDocument(r.Context(), tx, componentTemplateFamily, id, doc); err != nil {
		return contract.Reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "component.template.save", id)
	return contract.Reply{Code: "200", Data: id}, nil
}

func (s Service) updateComponentTemplate(r *http.Request, in contract.Document) (contract.Reply, error) {
	id := strings.TrimSpace(in.String("id"))
	if id == "" {
		return contract.Reply{}, contract.ModelError("组件模板id不能为空!")
	}
	tx, err := s.LockWrites(r.Context())
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()

	all, err := componentNamesForWrite(r, tx)
	if err != nil {
		return contract.Reply{}, err
	}
	var current contract.Document
	for _, existing := range all {
		if existing.String("id") == id {
			current = existing
			break
		}
	}
	if current == nil {
		return contract.Reply{}, contract.ModelError("组件模板不存在!")
	}
	if isComponentTemplateDisabled(current) {
		return contract.Reply{}, contract.ModelError("组件模板已停用，仅支持查看或删除，不可编辑或使用")
	}
	if err := validateComponentTemplate(in, true); err != nil {
		return contract.Reply{}, err
	}
	code := strings.TrimSpace(in.String("code"))
	name := strings.TrimSpace(in.String("name"))
	for _, existing := range all {
		if existing.String("id") == id {
			continue
		}
		if existing.String("code") == code {
			return contract.Reply{}, contract.ModelError("组件模板编码已经存在!")
		}
		if existing.String("name") == name {
			return contract.Reply{}, contract.ModelError("组件模板名称已经存在!")
		}
	}
	now := time.Now().Format(contract.TimeFormat)
	user := r.Header.Get("userid")
	normalizedType, _ := normalizeComponentType(in.String("type"))
	normalizedCT, _ := normalizeComponentContentType(in.String("contentType"))
	doc := contract.Document{
		"revision":        nextComponentRevision(current),
		"id":              id,
		"code":            code,
		"name":            name,
		"type":            normalizedType,
		"group":           strings.TrimSpace(in.String("group")),
		"contentType":     normalizedCT,
		"content":         in.String("content"),
		"desc":            in.String("desc"),
		"status":          contract.ComponentStatusActive,
		"disabled":        false,
		"createdBy":       current.String("createdBy"),
		"createdDate":     current.String("createdDate"),
		"lastUpdatedBy":   user,
		"lastUpdatedDate": now,
	}
	if err := contract.SaveDocument(r.Context(), tx, componentTemplateFamily, id, doc); err != nil {
		return contract.Reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "component.template.update", id)
	return contract.Reply{Code: "200", Data: id}, nil
}

func (s Service) deleteComponentTemplateHTTP(w http.ResponseWriter, r *http.Request) {
	result, err := s.deleteComponentTemplate(r, nil)
	if err != nil {
		result = contract.ErrorReply(err)
	}
	contract.WriteReply(w, result)
}

func (s Service) deleteComponentTemplate(r *http.Request, _ contract.Document) (contract.Reply, error) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		return contract.Reply{}, contract.ModelError("组件模板id不能为空!")
	}
	tx, err := s.LockWrites(r.Context())
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()

	// D61: the legacy delete keeps the row under the deleted family as well.
	mark, err := contract.DeletedMark(r.Header.Get("userid"), time.Now())
	if err != nil {
		return contract.Reply{}, err
	}
	res, err := tx.ExecContext(r.Context(),
		`UPDATE deploy_templates SET family=$3, payload=payload||$4::jsonb WHERE family=$1 AND id=$2 AND NOT (payload ? 'steps')`,
		componentTemplateFamily, id, contract.DeletedComponentTemplateFamily, string(mark))
	if err != nil {
		return contract.Reply{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return contract.Reply{}, contract.ModelError("组件模板不存在!")
	}
	if err := tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "component.template.delete", id)
	return contract.Reply{Code: "200", Data: id}, nil
}

func (s Service) importComponentTemplatesHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeAppModelReply(w, contract.Reply{Code: "201", Message: "请求体读取失败"})
		return
	}
	var items []contract.Document
	if err := json.Unmarshal(raw, &items); err != nil {
		writeAppModelReply(w, contract.Reply{Code: "201", Message: "导入组件模板数据格式错误"})
		return
	}
	if len(items) == 0 {
		writeAppModelReply(w, contract.Reply{Code: "201", Message: "导入组件模板数据不能为空"})
		return
	}
	if len(items) > maxComponentImportSize {
		writeAppModelReply(w, contract.Reply{Code: "201", Message: "导入组件模板数量不能超过200条！"})
		return
	}

	tx, err := s.LockWrites(r.Context())
	if err != nil {
		writeAppModelReply(w, contract.Reply{Code: "201", Message: "数据库不可用"})
		return
	}
	defer tx.Rollback()

	existingList, err := componentNamesForWrite(r, tx)
	if err != nil {
		writeAppModelReply(w, contract.Reply{Code: "201", Message: "查询已有组件模板失败"})
		return
	}
	byCode := map[string]contract.Document{}
	byName := map[string]contract.Document{}
	for _, d := range existingList {
		byCode[d.String("code")] = d
		byName[d.String("name")] = d
	}

	now := time.Now().Format(contract.TimeFormat)
	user := r.Header.Get("userid")
	imported := 0
	updated := 0
	var failures []string

	for idx, item := range items {
		if err := validateComponentTemplate(item, false); err != nil {
			failures = append(failures, err.Error())
			continue
		}
		code := strings.TrimSpace(item.String("code"))
		name := strings.TrimSpace(item.String("name"))
		var id, createdBy, createdDate string
		if prev, ok := byCode[code]; ok {
			if isComponentTemplateDisabled(prev) {
				failures = append(failures, "组件模板已停用，不可更新或使用: "+code)
				continue
			}
			if other, nameTaken := byName[name]; nameTaken && other.String("id") != prev.String("id") {
				failures = append(failures, "组件模板名称冲突: "+name)
				continue
			}
			id = prev.String("id")
			createdBy = prev.String("createdBy")
			createdDate = prev.String("createdDate")
			updated++
		} else if _, nameTaken := byName[name]; nameTaken {
			failures = append(failures, "组件模板名称已经存在: "+name)
			continue
		} else {
			id = contract.UUID()
			createdBy = user
			createdDate = now
			imported++
		}
		normalizedType, _ := normalizeComponentType(item.String("type"))
		normalizedCT, _ := normalizeComponentContentType(item.String("contentType"))
		doc := contract.Document{
			"revision":        nextComponentRevision(byCode[code]),
			"id":              id,
			"code":            code,
			"name":            name,
			"type":            normalizedType,
			"group":           strings.TrimSpace(item.String("group")),
			"contentType":     normalizedCT,
			"content":         item.String("content"),
			"desc":            item.String("desc"),
			"status":          contract.ComponentStatusActive,
			"disabled":        false,
			"createdBy":       createdBy,
			"createdDate":     createdDate,
			"lastUpdatedBy":   user,
			"lastUpdatedDate": now,
		}
		if err := contract.SaveDocument(r.Context(), tx, componentTemplateFamily, id, doc); err != nil {
			writeAppModelReply(w, contract.Reply{Code: "201", Message: "保存组件模板失败"})
			return
		}
		byCode[code] = doc
		byName[name] = doc
		_ = idx
	}
	if err := tx.Commit(); err != nil {
		writeAppModelReply(w, contract.Reply{Code: "201", Message: "提交事务失败"})
		return
	}
	s.Record(r, "component.template.import", "batch")
	writeAppModelReply(w, contract.Reply{
		Code: "200",
		Data: contract.Document{
			"imported": imported,
			"updated":  updated,
			"failed":   len(failures),
			"errors":   failures,
		},
	})
}

func writeAppModelReply(w http.ResponseWriter, r contract.Reply) {
	body := contract.Document{"code": r.Code}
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
		return 0, errors.New("输入为空")
	}
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, errors.New("包含非数字字符")
		}
		n = n*10 + int(s[i]-'0')
	}
	return n, nil
}
