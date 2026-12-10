package host

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"

	"github.com/lib/pq"
)

var groupFields = strings.Fields("instId instName objId objName accountId type child sourceType groupType propertyName visible location")
var dynamicFields = strings.Fields("groupName modelId businessId groupType columns conditions type")

func groupPayload(in doc, fields []string) doc {
	out := doc{}
	for _, field := range fields {
		if value, ok := in[field]; ok {
			out[field] = value
		}
	}
	return out
}

func assignBizChildIDs(tree doc, depth int) error {
	if depth > 24 {
		return invalid("业务分组层级过深")
	}
	if !hasText(tree.Str("instId")) {
		tree["instId"] = newID(false)
	}
	if tree["child"] == nil {
		return nil
	}
	children, ok := tree["child"].([]any)
	if !ok {
		return invalid("child must be an array")
	}
	for _, node := range children {
		child, ok := node.(map[string]any)
		if !ok {
			return invalid("child must contain business objects")
		}
		if err := assignBizChildIDs(doc(child), depth+1); err != nil {
			return err
		}
	}
	return nil
}

func (s service) bizGroup(w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(in doc) (result, error) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			p := where(bizCatalog)
			p.Add("payload->>'appid' IN ('cmdb_system',?)", requestApp(r))
			for _, key := range []string{"instId", "objId", "instName", "objName"} {
				p.Optional(key, in.Str(key))
			}
			if id := in.Str("id"); hasText(id) {
				p.Add("id=?", id)
			}
			switch in.Str("groupType") {
			case "0":
				p.Conditions = append(p.Conditions, "payload->>'groupType' IS DISTINCT FROM '1'")
			case "1":
				p.Match("groupType", "1")
			}
			return assetList(r.Context(), s.DB, p, "seq", nil)
		}
		return assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
			creating := r.Method == http.MethodPost
			row := doc{}
			if !creating {
				id := in.Str("id")
				if !hasText(id) {
					return result{}, invalid("required params id is blank.")
				}
				stored, err := catalogRow(ctx, tx, businessAssets, app, id)
				if err != nil {
					return result{}, err
				}
				if stored == nil {
					return result{}, invalid("invalid params, BizGroup is not exists.")
				}
				if r.Method == http.MethodDelete {
					return success(nil), remove(ctx, tx, bizCatalog, id)
				}
				row = stored
			}
			for key, value := range groupPayload(in, groupFields) {
				row[key] = value
			}
			if creating {
				for _, k := range []string{"instName", "objId", "objName"} {
					if !hasText(row.Str(k)) {
						return result{}, NewRejected(400, "required params "+k+" is blank.")
					}
				}
				p := where(bizCatalog)
				p.Add("payload->>'appid' IN ('cmdb_system',?)", app)
				p.Match("objName", row.Str("objName"))
				existing, err := first(ctx, tx, p)
				if err != nil {
					return result{}, err
				}
				if existing != nil {
					return result{}, NewRejected(400, "节点业务名称已存在:"+row.Str("objName"))
				}
				row["id"], row["appid"] = newID(true), app
				row["createdDate"], row["createdBy"] = stamp(), actor
			}
			if err := assignBizChildIDs(row, 0); err != nil {
				return result{}, err
			}
			row["lastUpdatedDate"], row["lastUpdatedBy"] = stamp(), actor
			return success(row), persist(ctx, tx, bizCatalog, row, true)
		})
	})
}

func sourceByInstance(ctx context.Context, q reader, model, app, id string) (doc, error) {
	if isMasterDataModel(model) {
		return findMasterDataNode(ctx, q, model, app, id, "")
	}
	p := sourceScope(model, app)
	p.Match("inst_id", id)
	return first(ctx, q, p)
}

func (s service) dynamicGroup(w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(in doc) (result, error) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			p := assetPredicate(dynamicAssets, requestApp(r), doc{"id": in["id"], "businessId": in["businessId"], "type": in["type"]})
			if name := in.Str("groupName"); hasText(name) {
				p.Add("position(? in coalesce(payload->>'groupName',''))>0", name)
			}
			page := assetPage(r, in)
			return assetList(r.Context(), s.DB, p, "(payload->>'lastUpdatedDate') DESC NULLS LAST,seq", &page)
		}
		return assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
			creating := r.Method == http.MethodPost
			row := doc{}
			if !creating {
				id := in.Str("id")
				if !hasText(id) {
					return result{}, invalid("invalid params, id should be not null")
				}
				existing, err := catalogRow(ctx, tx, dynamicAssets, app, id)
				if err != nil {
					return result{}, err
				}
				if existing == nil {
					return result{}, invalid("invalid params, DynamicGroup is not exists")
				}
				if r.Method == http.MethodDelete {
					return success(nil), remove(ctx, tx, dynamicGroupCatalog, id)
				}
				row = existing
			}
			for key, value := range groupPayload(in, dynamicFields) {
				row[key] = value
			}
			if creating {
				for _, k := range []string{"modelId", "businessId"} {
					if !hasText(row.Str(k)) {
						return result{}, NewRejected(400, "required params "+k+" is blank")
					}
				}
				if javaValue(row["type"]) == "0" {
					for _, k := range []string{"columns", "groupName"} {
						if !hasText(row.Str(k)) {
							return result{}, NewRejected(400, "required params "+k+" is blank")
						}
					}
				}
				p := assetPredicate(dynamicAssets, app, doc{"businessId": row["businessId"], "groupName": row["groupName"]})
				existing, err := first(ctx, tx, p)
				if err != nil {
					return result{}, err
				}
				if existing != nil {
					return result{}, NewRejected(400, "invalid params, DynamicGroup is exists.")
				}
				row["id"], row["appId"] = newID(true), app
				row["createdDate"], row["createdBy"] = stamp(), actor
			}
			model := "m_tenant"
			if javaValue(row["groupType"]) == "1" {
				model = "m_biz"
			}
			found, err := sourceByInstance(ctx, tx, model, app, row.Str("businessId"))
			if err != nil {
				return result{}, err
			}
			if found == nil {
				return result{}, invalid("invalid params, businessId is not exists.")
			}
			condition := where(hostKind)
			if err := addHostConditions(&condition, row["conditions"]); err != nil {
				return result{}, err
			}
			row["lastUpdatedDate"], row["lastUpdatedBy"] = stamp(), actor
			return success(row), persist(ctx, tx, dynamicGroupCatalog, row, true)
		})
	})
}

func (s service) groupPreview(w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(in doc) (result, error) {
		ctx, app := r.Context(), requestApp(r)
		model, kind := "m_tenant", hostKind
		isBusiness := javaValue(in["groupType"]) == "1"
		if isBusiness {
			model, kind = "m_biz", processCatalog
		}
		group, err := sourceByInstance(ctx, s.DB, model, app, in.Str("businessId"))
		if err != nil {
			return result{}, err
		}
		if group == nil {
			return result{}, invalid("invalid params, businessId host is not exists.")
		}
		conditions := in["conditions"]
		if isBusiness && hasText(in.Str("id")) {
			saved, err := catalogRow(ctx, s.DB, dynamicAssets, app, in.Str("id"))
			if err != nil {
				return result{}, err
			}
			if saved == nil {
				return result{}, invalid("invalid params, DynamicGroup process is not exists")
			}
			conditions = saved["conditions"]
		}
		p := where(kind)
		p.Match("appid", app)
		if err := addHostConditions(&p, conditions); err != nil {
			return result{}, err
		}
		if !isBusiness && group.Str("appid") == systemApp {
			p.Conditions = append(p.Conditions, "payload->>'group_id' IS NOT NULL")
		} else {
			ids, err := hostGroupIDs(ctx, s.DB, app, in.Str("businessId"), model, isBusiness)
			if err != nil {
				return result{}, err
			}
			p.Add("payload->>'group_id'=ANY(?::text[])", pq.Array(ids))
		}
		page := assetPage(r, nil)
		return assetList(ctx, s.DB, p, "(payload->>'last_updated_date') DESC NULLS LAST,seq", &page)
	})
}

func (s service) machineView(w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(_ doc) (result, error) {
		ctx, app := r.Context(), requestApp(r)
		tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
		if err != nil {
			return result{}, err
		}
		defer tx.Rollback()
		levels, err := readMasterDataLevels(ctx, tx, app)
		if err != nil {
			return result{}, err
		}
		p := where(hostKind)
		p.Match("appid", app)
		hosts, err := many(ctx, tx, p, "seq", searchLimit, 0)
		if err != nil {
			return result{}, err
		}
		if len(hosts) != 0 {
			grouped := map[string][]doc{}
			for _, host := range hosts {
				id := host.Str("group_id")
				grouped[id] = append(grouped[id], host)
			}
			for _, area := range levels["m_security_area"] {
				rows := grouped[area.Str("inst_id")]
				if rows == nil {
					rows = []doc{}
				}
				area["hosts"] = rows
			}
			for _, tenant := range levels["m_tenant"] {
				rows := []doc{}
				if tenant.Str("appid") == systemApp && grouped[""] != nil {
					rows = grouped[""]
				}
				tenant["hosts"] = rows
			}
		}
		attachSourceChildren(levels["m_region"], levels["m_security_area"])
		attachSourceChildren(levels["m_tenant"], levels["m_region"])
		if err := tx.Commit(); err != nil {
			return result{}, fmt.Errorf("read machine view: %w", err)
		}
		return success(levels["m_tenant"]), nil
	})
}
