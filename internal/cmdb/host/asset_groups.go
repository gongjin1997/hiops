package host

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"

	"github.com/lib/pq"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/catalog/topologywrite"
)

var groupFields = strings.Fields("instId instName objId objName accountId type child sourceType groupType propertyName visible location")
var dynamicFields = strings.Fields("groupName modelId businessId groupType columns conditions type")

func groupPayload(in catalog.Doc, fields []string) catalog.Doc {
	out := catalog.Doc{}
	for _, field := range fields {
		if value, ok := in[field]; ok {
			out[field] = value
		}
	}
	return out
}

func assignBizChildIDs(tree catalog.Doc, depth int) error {
	if depth > 24 {
		return catalog.Invalid("业务分组层级过深")
	}
	if !catalog.HasText(tree.Str("instId")) {
		tree["instId"] = catalog.NewID(false)
	}
	if tree["child"] == nil {
		return nil
	}
	children, ok := tree["child"].([]any)
	if !ok {
		return catalog.Invalid("child must be an array")
	}
	for _, node := range children {
		child, ok := node.(map[string]any)
		if !ok {
			return catalog.Invalid("child must contain business objects")
		}
		if err := assignBizChildIDs(catalog.Doc(child), depth+1); err != nil {
			return err
		}
	}
	return nil
}

func (s service) BizGroup(w http.ResponseWriter, r *http.Request) {
	catalog.AssetHandler(w, r, func(in catalog.Doc) (catalog.Result, error) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			p := catalog.Where(catalog.BizCatalog)
			p.Add("payload->>'appid' IN ('cmdb_system',?)", catalog.RequestApp(r))
			for _, key := range []string{"instId", "objId", "instName", "objName"} {
				p.Optional(key, in.Str(key))
			}
			if id := in.Str("id"); catalog.HasText(id) {
				p.Add("id=?", id)
			}
			switch in.Str("groupType") {
			case "0":
				p.Conditions = append(p.Conditions, "payload->>'groupType' IS DISTINCT FROM '1'")
			case "1":
				p.Match("groupType", "1")
			}
			return catalog.AssetList(r.Context(), s.DB, p, "seq", nil)
		}
		return catalog.AssetWriteDB(s.DB, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (catalog.Result, error) {
			creating := r.Method == http.MethodPost
			row := catalog.Doc{}
			if !creating {
				id := in.Str("id")
				if !catalog.HasText(id) {
					return catalog.Result{}, catalog.Invalid("required params id is blank.")
				}
				stored, err := catalog.CatalogRow(ctx, tx, catalog.BusinessAssets, app, id)
				if err != nil {
					return catalog.Result{}, err
				}
				if stored == nil {
					return catalog.Result{}, catalog.Invalid("invalid params, BizGroup is not exists.")
				}
				if r.Method == http.MethodDelete {
					scope := topologywrite.Scope{App: app, Env: r.PathValue("project")}
					if err := scope.DeleteInCatalog(ctx, tx, id); err != nil {
						return catalog.Result{}, err
					}
					return catalog.Success(nil), nil
				}
				row = stored
			}
			for key, value := range groupPayload(in, groupFields) {
				row[key] = value
			}
			if creating {
				for _, k := range []string{"instName", "objId", "objName"} {
					if !catalog.HasText(row.Str(k)) {
						return catalog.Result{}, catalog.NewRejected(400, "required params "+k+" is blank.")
					}
				}
				p := catalog.Where(catalog.BizCatalog)
				p.Add("payload->>'appid' IN ('cmdb_system',?)", app)
				p.Match("objName", row.Str("objName"))
				existing, err := catalog.First(ctx, tx, p)
				if err != nil {
					return catalog.Result{}, err
				}
				if existing != nil {
					return catalog.Result{}, catalog.NewRejected(400, "节点业务名称已存在:"+row.Str("objName"))
				}
				row["id"], row["appid"] = catalog.NewID(true), app
				row["createdDate"], row["createdBy"] = catalog.Stamp(), actor
			}
			if err := assignBizChildIDs(row, 0); err != nil {
				return catalog.Result{}, err
			}
			row["lastUpdatedDate"], row["lastUpdatedBy"] = catalog.Stamp(), actor
			return catalog.Success(row), catalog.Persist(ctx, tx, catalog.BizCatalog, row, true)
		})
	})
}

func sourceByInstance(ctx context.Context, q catalog.Reader, model, app, id string) (catalog.Doc, error) {
	if catalog.IsMasterDataModel(model) {
		return catalog.FindMasterDataNode(ctx, q, model, app, id, "")
	}
	p := sourceScope(model, app)
	p.Match("inst_id", id)
	return catalog.First(ctx, q, p)
}

func (s service) DynamicGroup(w http.ResponseWriter, r *http.Request) {
	catalog.AssetHandler(w, r, func(in catalog.Doc) (catalog.Result, error) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			p := catalog.AssetPredicate(dynamicAssets, catalog.RequestApp(r), catalog.Doc{"id": in["id"], "businessId": in["businessId"], "type": in["type"]})
			if name := in.Str("groupName"); catalog.HasText(name) {
				p.Add("position(? in coalesce(payload->>'groupName',''))>0", name)
			}
			page := catalog.AssetPage(r, in)
			return catalog.AssetList(r.Context(), s.DB, p, "(payload->>'lastUpdatedDate') DESC NULLS LAST,seq", &page)
		}
		return catalog.AssetWriteDB(s.DB, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (catalog.Result, error) {
			creating := r.Method == http.MethodPost
			row := catalog.Doc{}
			if !creating {
				id := in.Str("id")
				if !catalog.HasText(id) {
					return catalog.Result{}, catalog.Invalid("invalid params, id should be not null")
				}
				existing, err := catalog.CatalogRow(ctx, tx, dynamicAssets, app, id)
				if err != nil {
					return catalog.Result{}, err
				}
				if existing == nil {
					return catalog.Result{}, catalog.Invalid("invalid params, DynamicGroup is not exists")
				}
				if r.Method == http.MethodDelete {
					return catalog.Success(nil), catalog.Remove(ctx, tx, dynamicGroupCatalog, id)
				}
				row = existing
			}
			for key, value := range groupPayload(in, dynamicFields) {
				row[key] = value
			}
			if creating {
				for _, k := range []string{"modelId", "businessId"} {
					if !catalog.HasText(row.Str(k)) {
						return catalog.Result{}, catalog.NewRejected(400, "required params "+k+" is blank")
					}
				}
				if catalog.JavaValue(row["type"]) == "0" {
					for _, k := range []string{"columns", "groupName"} {
						if !catalog.HasText(row.Str(k)) {
							return catalog.Result{}, catalog.NewRejected(400, "required params "+k+" is blank")
						}
					}
				}
				p := catalog.AssetPredicate(dynamicAssets, app, catalog.Doc{"businessId": row["businessId"], "groupName": row["groupName"]})
				existing, err := catalog.First(ctx, tx, p)
				if err != nil {
					return catalog.Result{}, err
				}
				if existing != nil {
					return catalog.Result{}, catalog.NewRejected(400, "invalid params, DynamicGroup is exists.")
				}
				row["id"], row["appId"] = catalog.NewID(true), app
				row["createdDate"], row["createdBy"] = catalog.Stamp(), actor
			}
			model := "m_tenant"
			if catalog.JavaValue(row["groupType"]) == "1" {
				model = "m_biz"
			}
			found, err := sourceByInstance(ctx, tx, model, app, row.Str("businessId"))
			if err != nil {
				return catalog.Result{}, err
			}
			if found == nil {
				return catalog.Result{}, catalog.Invalid("invalid params, businessId is not exists.")
			}
			condition := catalog.Where(catalog.HostKind)
			if err := addHostConditions(&condition, row["conditions"]); err != nil {
				return catalog.Result{}, err
			}
			row["lastUpdatedDate"], row["lastUpdatedBy"] = catalog.Stamp(), actor
			return catalog.Success(row), catalog.Persist(ctx, tx, dynamicGroupCatalog, row, true)
		})
	})
}

func (s service) GroupPreview(w http.ResponseWriter, r *http.Request) {
	catalog.AssetHandler(w, r, func(in catalog.Doc) (catalog.Result, error) {
		ctx, app := r.Context(), catalog.RequestApp(r)
		model, kind := "m_tenant", catalog.HostKind
		isBusiness := catalog.JavaValue(in["groupType"]) == "1"
		if isBusiness {
			model, kind = "m_biz", catalog.ProcessCatalog
		}
		group, err := sourceByInstance(ctx, s.DB, model, app, in.Str("businessId"))
		if err != nil {
			return catalog.Result{}, err
		}
		if group == nil {
			return catalog.Result{}, catalog.Invalid("invalid params, businessId host is not exists.")
		}
		conditions := in["conditions"]
		if isBusiness && catalog.HasText(in.Str("id")) {
			saved, err := catalog.CatalogRow(ctx, s.DB, dynamicAssets, app, in.Str("id"))
			if err != nil {
				return catalog.Result{}, err
			}
			if saved == nil {
				return catalog.Result{}, catalog.Invalid("invalid params, DynamicGroup process is not exists")
			}
			conditions = saved["conditions"]
		}
		p := catalog.Where(kind)
		p.Match("appid", app)
		if err := addHostConditions(&p, conditions); err != nil {
			return catalog.Result{}, err
		}
		if !isBusiness && group.Str("appid") == catalog.SystemApp {
			p.Conditions = append(p.Conditions, "payload->>'group_id' IS NOT NULL")
		} else {
			ids, err := hostGroupIDs(ctx, s.DB, app, in.Str("businessId"), model, isBusiness)
			if err != nil {
				return catalog.Result{}, err
			}
			p.Add("payload->>'group_id'=ANY(?::text[])", pq.Array(ids))
		}
		page := catalog.AssetPage(r, nil)
		return catalog.AssetList(ctx, s.DB, p, "(payload->>'last_updated_date') DESC NULLS LAST,seq", &page)
	})
}

func (s service) MachineView(w http.ResponseWriter, r *http.Request) {
	catalog.AssetHandler(w, r, func(_ catalog.Doc) (catalog.Result, error) {
		ctx, app := r.Context(), catalog.RequestApp(r)
		tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
		if err != nil {
			return catalog.Result{}, err
		}
		defer tx.Rollback()
		levels, err := catalog.ReadMasterDataLevels(ctx, tx, app)
		if err != nil {
			return catalog.Result{}, err
		}
		p := catalog.Where(catalog.HostKind)
		p.Match("appid", app)
		hosts, err := catalog.Many(ctx, tx, p, "seq", catalog.SearchLimit, 0)
		if err != nil {
			return catalog.Result{}, err
		}
		if len(hosts) != 0 {
			grouped := map[string][]catalog.Doc{}
			for _, host := range hosts {
				id := host.Str("group_id")
				grouped[id] = append(grouped[id], host)
			}
			for _, area := range levels["m_security_area"] {
				rows := grouped[area.Str("inst_id")]
				if rows == nil {
					rows = []catalog.Doc{}
				}
				area["hosts"] = rows
			}
			for _, tenant := range levels["m_tenant"] {
				rows := []catalog.Doc{}
				if tenant.Str("appid") == catalog.SystemApp && grouped[""] != nil {
					rows = grouped[""]
				}
				tenant["hosts"] = rows
			}
		}
		attachSourceChildren(levels["m_region"], levels["m_security_area"])
		attachSourceChildren(levels["m_tenant"], levels["m_region"])
		if err := tx.Commit(); err != nil {
			return catalog.Result{}, fmt.Errorf("read machine view: %w", err)
		}
		return catalog.Success(levels["m_tenant"]), nil
	})
}
