package catalog

import (
	"context"
	"database/sql"
	"net/http"
	"regexp"
	"strings"
)

var dynamicMenuModel = regexp.MustCompile(`^m_[a-zA-Z0-9_]{1,60}$`)

func menuModel(ctx context.Context, q reader, app, model string) (bool, error) {
	if !dynamicMenuModel.MatchString(model) {
		return false, nil
	}
	// The dynamic-menu API works against declared instance models.
	p := Where(models)
	p.Match("uniqueId", model)
	p.Add("payload->>'appid' IN ('cmdb_system',?)", app)
	row, err := First(ctx, q, p)
	return row != nil, err
}

func menuPredicate(kind, app string, input doc) predicate {
	p := Where(kind)
	p.Match("appid", app)
	for _, key := range []string{"inst_id", "belong", "account_id", "obj_name"} {
		p.Optional(key, input.Str(key))
	}
	if id := input.Str("id"); HasText(id) {
		p.Add("id=?", id)
	}
	if keyword := input.Str("keyword"); HasText(keyword) {
		p.Add("(position(? in coalesce(payload->>'account_id',''))>0 OR position(? in coalesce(payload->>'obj_name',''))>0)", keyword)
	}
	return p
}

func menuRequired(ctx context.Context, q reader, model, app string, input doc) error {
	p := Where(columns)
	p.Match("uniqueId", model)
	p.Match("appid", app)
	p.Match("required", "true")
	definitions, err := Many(ctx, q, p, "seq", searchLimit, 0)
	if err != nil {
		return err
	}
	for _, property := range definitions {
		key := property.Str("propertyId")
		if !HasText(JavaValue(input[key])) {
			return rejected{400, "required params " + key + " is blank."}
		}
	}
	return nil
}

func (s service) DynamicMenu(w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(in doc) (result, error) {
		ctx, app, model := r.Context(), RequestApp(r), r.PathValue("model")
		kind := "cmdb_" + model + "_menu_t"
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			exists, err := menuModel(ctx, s.DB, app, model)
			if err != nil {
				return result{}, err
			}
			if !exists {
				return result{}, invalid("required params modelId is not exist.")
			}
			page := AssetPage(r, in)
			return AssetList(ctx, s.DB, menuPredicate(kind, app, in), "seq", &page)
		}
		return assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
			exists, err := menuModel(ctx, tx, app, model)
			if err != nil {
				return result{}, err
			}
			if !exists {
				return result{}, invalid("required params modelId is not exist.")
			}
			if s.Permissions {
				action := map[string]string{http.MethodPost: "save", http.MethodPut: "update", http.MethodDelete: "delete"}[r.Method]
				var granted bool
				var err error
				if s.AuthorizeResource != nil {
					granted, err = s.AuthorizeResource(ctx, r, model, action)
				} else {
					granted, err = instanceGrant(ctx, tx, actor, model, action)
				}
				if err != nil {
					return result{}, err
				}
				if !granted {
					return result{}, rejected{400, "暂无修改权限!"}
				}
			}
			switch r.Method {
			case http.MethodPost:
				in["appid"], in["model_id"] = app, model
				delete(in, "id")
				if err := menuRequired(ctx, tx, model, app, in); err != nil {
					return result{}, err
				}
				if err := applyColumns(ctx, tx, in, true); err != nil {
					return result{}, err
				}
				in["id"] = NewID(true)
				AssetChanges(in, actor, true)
				return Success(nil), Persist(ctx, tx, kind, in, true)
			case http.MethodPut, http.MethodDelete:
				if !HasText(in.Str("id")) {
					return result{}, invalid("required params id is blank")
				}
				existing, err := First(ctx, tx, menuPredicate(kind, app, doc{"id": in["id"]}))
				if err != nil {
					return result{}, err
				}
				if existing == nil {
					return result{}, invalid("invalid params, property is not exists.")
				}
				if r.Method == http.MethodDelete {
					return Success(nil), Remove(ctx, tx, kind, existing.Str("id"))
				}
				if !HasText(in.Str("appid")) {
					return result{}, invalid("required params appid is blank")
				}
				if in.Str("appid") != app {
					return result{}, invalid("bad request params, appid can't update.")
				}
				for key, value := range in {
					switch key {
					case "id", "appid", "inst_id", "model_id", "created_by", "created_date", "last_updated_by", "last_updated_date":
						continue
					}
					if value != nil && !strings.HasPrefix(key, "_") {
						existing[key] = value
					}
				}
				if err := menuRequired(ctx, tx, model, app, existing); err != nil {
					return result{}, err
				}
				if err := applyColumns(ctx, tx, existing, false); err != nil {
					return result{}, err
				}
				AssetChanges(existing, actor, false)
				out := Success(existing)
				out.Total = int64(len(existing))
				return out, Persist(ctx, tx, kind, existing, true)
			default:
				return result{}, invalid("invalid request method")
			}
		})
	})
}
