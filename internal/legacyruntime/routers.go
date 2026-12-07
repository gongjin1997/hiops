package legacyruntime

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf16"
)

type routerDocument struct {
	ID         *string `json:"id,omitempty"`
	Name       *string `json:"name,omitempty"`
	DomainName *string `json:"domainName,omitempty"`
	URLType    *string `json:"urlType,omitempty"`
	IsDefault  *bool   `json:"isDefault,omitempty"`
}

func routerBody(w http.ResponseWriter, r *http.Request) (routerDocument, bool) {
	raw, valid := readManageObject(w, r)
	if !valid {
		return routerDocument{}, false
	}
	var row routerDocument
	fields := map[string]**string{"id": &row.ID, "name": &row.Name, "domainName": &row.DomainName, "urlType": &row.URLType}
	for prop, dest := range fields {
		value, valid := coerceText(raw[prop])
		if !valid {
			auxiliaryError(w, "api请求数据解析失败")
			return routerDocument{}, false
		}
		*dest = value
	}
	def, valid := coerceBoolean(raw["isDefault"])
	if !valid {
		auxiliaryError(w, "api请求数据解析失败")
		return routerDocument{}, false
	}
	row.IsDefault = def
	return row, true
}

var routerNamePattern = regexp.MustCompile(`^[\x{4e00}-\x{9fa5}a-zA-Z0-9._-]*$`)
var routerDomainPattern = regexp.MustCompile(`^[\x{4e00}-\x{9fa5}A-Za-z0-9_.:{}/-]+$`)

func routerValidation(row routerDocument, update bool) string {
	var msgs []string
	if update && javaBlank(row.ID) {
		msgs = append(msgs, "路由id不能为空")
	}
	if row.IsDefault == nil {
		msgs = append(msgs, "默认值不能为空")
	}
	if javaBlank(row.Name) {
		msgs = append(msgs, "路由名称不能为空")
	}
	if row.Name != nil && len(utf16.Encode([]rune(*row.Name))) > 64 {
		msgs = append(msgs, "路由名称长度不能超过64个字符")
	}
	if row.Name != nil && !routerNamePattern.MatchString(*row.Name) {
		msgs = append(msgs, "路由名称只能由中文、英文、数字和._-组成")
	}
	if javaBlank(row.DomainName) {
		msgs = append(msgs, "路由地址不能为空")
	}
	if row.DomainName != nil && !routerDomainPattern.MatchString(*row.DomainName) {
		msgs = append(msgs, "路由地址只能由中文、英文、数字和/_-.:{}组成")
	}
	if javaBlank(row.URLType) {
		msgs = append(msgs, "协议类型不能为空")
	}
	if row.URLType != nil && *row.URLType != "http://" && *row.URLType != "https://" {
		msgs = append(msgs, "协议类型只能为http://、https://")
	}
	return strings.Join(msgs, ", ")
}

func javaBlank(value *string) bool {
	return value == nil || strings.TrimFunc(*value, func(r rune) bool { return r <= ' ' }) == ""
}

func (m manager) saveRouter(w http.ResponseWriter, r *http.Request) {
	row, valid := routerBody(w, r)
	if !valid {
		return
	}
	if problem := routerValidation(row, false); problem != "" {
		auxiliaryError(w, problem)
		return
	}
	if !presentText(row.ID) {
		row.ID = new(uuid())
	}
	outcome := m.transact(r.Context(), "保存失败", func(s *Store) result {
		if !availableRouterName(r.Context(), s, row) {
			return failed(-1, "保存失败")
		}
		if *row.IsDefault {
			prior, err := defaultRouter(r.Context(), s)
			if err != nil || prior != nil {
				return failed(-1, "保存失败")
			}
		}
		if err := s.SaveRouter(r.Context(), Router{ID: *row.ID, IsDefault: row.IsDefault, URLType: row.URLType, DomainName: row.DomainName}); err != nil {
			return failed(-1, "保存失败")
		}
		if _, err := s.db.ExecContext(r.Context(), `UPDATE legacy_runtime_router SET name=$2 WHERE id=$1`, *row.ID, row.Name); err != nil {
			return failed(-1, "保存失败")
		}
		return ok(row, 1, nil)
	})
	write(w, outcome)
}

func (m manager) listRouter(w http.ResponseWriter, r *http.Request) {
	row, valid := routerBody(w, r)
	if !valid {
		return
	}
	filtered := presentText(row.ID) || presentText(row.Name)
	var args []any
	where := " WHERE true"
	if presentText(row.ID) {
		args = append(args, *row.ID)
		where += fmt.Sprintf(" AND id=$%d", len(args))
	}
	if presentText(row.Name) {
		args = append(args, esWildcard(*row.Name))
		where += fmt.Sprintf(` AND name COLLATE "C" ~ $%d`, len(args))
	}
	list, err := routers(r.Context(), m.store, where, args...)
	if err != nil {
		msg := "查找失败"
		if filtered {
			msg = "删除失败"
		}
		write(w, failed(-1, msg))
		return
	}
	write(w, ok(list, len(list), nil))
}

func (m manager) updateRouter(w http.ResponseWriter, r *http.Request) {
	row, valid := routerBody(w, r)
	if !valid {
		return
	}
	if problem := routerValidation(row, true); problem != "" {
		auxiliaryError(w, problem)
		return
	}
	outcome := m.transact(r.Context(), "更新失败", func(s *Store) result {
		if !availableRouterName(r.Context(), s, row) {
			return failed(-1, "更新失败")
		}
		var exists int
		if err := s.db.QueryRowContext(r.Context(), `SELECT 1 FROM legacy_runtime_router WHERE id=$1`, *row.ID).Scan(&exists); err != nil {
			return failed(-1, "更新失败")
		}
		if *row.IsDefault {
			prior, err := defaultRouter(r.Context(), s)
			if err != nil {
				return failed(-1, "更新失败")
			}
			if prior != nil && *prior != *row.ID {
				if _, err := s.db.ExecContext(r.Context(), `UPDATE legacy_runtime_router SET is_default=false WHERE id=$1`, *prior); err != nil {
					return failed(-1, "更新失败")
				}
			}
		}
		update, err := s.db.ExecContext(r.Context(), `UPDATE legacy_runtime_router
  SET name=$2,domain_name=$3,url_type=$4,is_default=$5 WHERE id=$1`, *row.ID, row.Name, row.DomainName, row.URLType, row.IsDefault)
		if err != nil {
			return failed(-1, "更新失败")
		}
		if n, err := update.RowsAffected(); err != nil || n == 0 {
			return failed(-1, "更新失败")
		}
		return ok(nil, 0, nil)
	})
	write(w, outcome)
}

func (m manager) deleteRouter(w http.ResponseWriter, r *http.Request) {
	id, valid := idBody(w, r, "id")
	if !valid {
		return
	}
	outcome := m.transact(r.Context(), "删除失败", func(s *Store) result {
		rules, err := readDocuments[LimitConfig](r.Context(), s.db, `SELECT payload FROM legacy_limit_config
  WHERE payload->>'routerId'=$1 ORDER BY create_date DESC NULLS LAST,id LIMIT 1`, id)
		if err != nil {
			return failed(-1, "查找失败")
		}
		if len(rules) > 0 {
			return failed(400, fmt.Sprintf("router is used by %s.", javaString(rules[0].URL)))
		}
		if _, err := s.db.ExecContext(r.Context(), `DELETE FROM legacy_runtime_router WHERE id=$1`, id); err != nil {
			return failed(-1, "删除失败")
		}
		return ok(nil, 0, nil)
	})
	write(w, outcome)
}

func availableRouterName(ctx context.Context, s *Store, row routerDocument) bool {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM legacy_runtime_router WHERE name=$1 ORDER BY id LIMIT 1`, row.Name).Scan(&id)
	return err == sql.ErrNoRows || err == nil && row.ID != nil && *row.ID == id
}
func defaultRouter(ctx context.Context, s *Store) (*string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM legacy_runtime_router WHERE is_default=true ORDER BY id LIMIT 1`).Scan(&id)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &id, nil
}

func routers(ctx context.Context, s *Store, where string, args ...any) ([]routerDocument, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,domain_name,url_type,is_default FROM legacy_runtime_router`+where+` ORDER BY id LIMIT 9999`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]routerDocument, 0)
	for rows.Next() {
		var row routerDocument
		if err := rows.Scan(&row.ID, &row.Name, &row.DomainName, &row.URLType, &row.IsDefault); err != nil {
			return nil, err
		}
		list = append(list, row)
	}
	return list, rows.Err()
}
