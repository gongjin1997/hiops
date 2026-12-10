package host

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"

	"hiops/internal/cmdb/catalog"
)

const dynamicGroupCatalog = "cmdb_dynamic_group_t"

var dynamicAssets = catalog.NewAssetCatalog(dynamicGroupCatalog, "DynamicGroup", "appId", "groupName modelId businessId groupType type", "", nil)
var viewAssets = catalog.NewAssetCatalog(tableViewCatalog, "view", "appid", "modelId type", "", nil)

func (s service) businessManager(w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(_ doc) (result, error) {
		ctx := r.Context()
		tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
		if err != nil {
			return result{}, err
		}
		defer tx.Rollback()
		app := requestApp(r)
		biz, err := many(ctx, tx, sourceScope("m_biz", app), "seq", searchLimit, 0)
		if err != nil {
			return result{}, err
		}
		sets, err := many(ctx, tx, sourceScope("m_set", app), "seq", searchLimit, 0)
		if err != nil {
			return result{}, err
		}
		modules, err := many(ctx, tx, sourceScope("m_module", app), "seq", searchLimit, 0)
		if err != nil {
			return result{}, err
		}
		attachSourceChildren(sets, modules)
		attachSourceChildren(biz, sets)
		return success(biz), tx.Commit()
	})
}

func topologyScope(app string) predicate {
	p := where(topology)
	p.Match("appId", app)
	return p
}

func (s service) businessModel(w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(_ doc) (result, error) {
		ctx := r.Context()
		rows, err := many(ctx, s.DB, topologyScope(requestApp(r)), "seq", searchLimit, 0)
		if err != nil {
			return result{}, err
		}
		if len(rows) == 0 {
			rows, err = many(ctx, s.DB, topologyScope(systemApp), "seq", searchLimit, 0)
		}
		return success(rows), err
	})
}

func topologyNode(ctx context.Context, q reader, app, objID string) (doc, error) {
	p := topologyScope(app)
	p.Match("objId", objID)
	return first(ctx, q, p)
}

func (s service) businessModelAdd(w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(in doc) (result, error) {
		return assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
			objID, name := in.Str("objId"), in.Str("objName")
			if !hasText(objID) || !hasText(name) {
				return result{}, invalid("required params objId and objName are blank")
			}
			if old, err := topologyNode(ctx, tx, app, objID); err != nil {
				return result{}, err
			} else if old != nil {
				return result{}, NewRejected(400, "The node already exists.")
			}
			p := topologyScope(app)
			rows, err := many(ctx, tx, p, "seq", searchLimit, 0)
			if err != nil {
				return result{}, err
			}
			if len(rows) == 0 {
				base, err := many(ctx, tx, topologyScope(systemApp), "seq", searchLimit, 0)
				if err != nil {
					return result{}, err
				}
				for _, row := range base {
					row["id"], row["appId"] = newID(true), app
					if err := persist(ctx, tx, topology, row, true); err != nil {
						return result{}, err
					}
				}
			}
			prev, err := topologyNode(ctx, tx, app, in.Str("preObjId"))
			if err != nil {
				return result{}, err
			}
			next, err := topologyNode(ctx, tx, app, in.Str("nextObjId"))
			if err != nil {
				return result{}, err
			}
			if prev == nil || next == nil || prev["nextObjId"] != next["objId"] || next["preObjId"] != prev["objId"] {
				return result{}, invalid("invalid params, BusinessModel is not exists.")
			}
			model := doc{"uniqueId": objID, "modelName": name, "appid": app, "type": 0, "modelGroup": "biz", "icon": in["icon"]}
			if err := create(ctx, tx, models, model, app, actor); err != nil {
				return result{}, err
			}
			now := stamp()
			node := doc{"id": newID(true), "appId": app, "objId": objID, "objName": name, "preObjId": prev["objId"], "preObjName": prev["objName"],
				"nextObjId": next["objId"], "nextObjName": next["objName"], "icon": in["icon"], "type": in["type"], "supplierAccount": in["supplierAccount"],
				"createdBy": actor, "lastUpdatedBy": actor, "createdDate": now, "lastUpdatedDate": now}
			prev["nextObjId"], prev["nextObjName"] = objID, name
			next["preObjId"], next["preObjName"] = objID, name
			for _, row := range []doc{prev, node, next} {
				if err := persist(ctx, tx, topology, row, true); err != nil {
					return result{}, err
				}
			}
			if err := rebuildMainline(ctx, tx, app); err != nil {
				return result{}, err
			}
			return success(node), nil
		})
	})
}

func rebuildMainline(ctx context.Context, tx *sql.Tx, app string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM cmdb_associations WHERE payload->>'appId'=$1 AND payload->>'asstType'='bk_mainline'", app); err != nil {
		return err
	}
	nodes, err := many(ctx, tx, topologyScope(app), "seq", searchLimit, 0)
	if err != nil {
		return err
	}
	for _, node := range nodes {
		src, dst := node.Str("objId"), node.Str("preObjId")
		if src == "m_biz" || !hasText(dst) {
			continue
		}
		now := stamp()
		edge := doc{"id": newID(false), "appId": app, "srcModel": src, "destModel": dst, "mapping": "1:1", "asstType": "bk_mainline",
			"uniqueId": fmt.Sprintf("%s_bk_mainline_%s", src, dst), "edit": true, "createdDate": now, "lastUpdatedDate": now}
		if err := persist(ctx, tx, associations, edge, true); err != nil {
			return err
		}
		for _, id := range []string{src, dst} {
			if err := addCoordinates(ctx, tx, app, id); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s service) modelTopology(w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(in doc) (result, error) {
		ctx, app := r.Context(), requestApp(r)
		if r.Method == http.MethodPut {
			return assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
				id, objID := in.Str("id"), in.Str("objId")
				if id == "" || objID == "" {
					return result{}, invalid("model is not exit Or check appid error")
				}
				row, err := byID(ctx, tx, models, id)
				if err != nil {
					return result{}, err
				}
				if row == nil || row.Str("uniqueId") != objID || (row.Str("appid") != app && row.Str("appid") != systemApp) {
					return result{}, invalid("model is not exit Or check appid error")
				}
				if !hasText(in.Str("positionX")) || !hasText(in.Str("positionY")) {
					p := where(associations)
					p.Match("appId", app)
					p.Add("(payload->>'srcModel'=? OR payload->>'destModel'=?)", objID)
					edge, err := first(ctx, tx, p)
					if err != nil {
						return result{}, err
					}
					if edge != nil {
						return result{}, invalid("The model association exists and must be deleted first.")
					}
				}
				row["positionX"], row["positionY"], row["lastUpdatedBy"], row["lastUpdatedDate"] = in["positionX"], in["positionY"], actor, stamp()
				if row.Str("appid") == systemApp {
					// Retain the stable published model id in the per-application layout.
					override := doc{"id": app + ":" + id, "appid": app, "modelId": id, "positionX": in["positionX"], "positionY": in["positionY"]}
					err = persist(ctx, tx, "modeltopology-layout", override, true)
				} else {
					err = persist(ctx, tx, models, row, true)
				}
				return success(nil), err
			})
		}
		p := where(models)
		p.Add("(payload->>'appid'=? OR payload->>'appid'='cmdb_system')", app)
		rows, err := many(ctx, s.DB, p, "seq", searchLimit, 0)
		if err != nil {
			return result{}, err
		}
		local := map[string]bool{}
		for _, row := range rows {
			if row.Str("appid") == app {
				local[row.Str("uniqueId")] = true
			}
		}
		out := []doc{}
		for _, row := range rows {
			if row.Str("appid") == systemApp && app != systemApp && local[row.Str("uniqueId")] {
				continue
			}
			item := doc{"id": row["id"], "appId": row["appid"], "objId": row["uniqueId"], "objName": row["modelName"], "modelGroup": row["modelGroup"],
				"icon": row["icon"], "type": row["type"], "positionX": row["positionX"], "positionY": row["positionY"], "supplierAccount": nil, "association": nil}
			if row.Str("appid") == systemApp {
				override, err := byID(ctx, s.DB, "modeltopology-layout", app+":"+row.Str("id"))
				if err != nil {
					return result{}, err
				}
				if override != nil {
					item["positionX"], item["positionY"] = override["positionX"], override["positionY"]
				}
			}
			p := where(associations)
			p.Match("appId", app)
			p.Match("srcModel", row.Str("uniqueId"))
			edges, err := many(ctx, s.DB, p, "seq", searchLimit, 0)
			if err != nil {
				return result{}, err
			}
			if len(edges) == 0 && app != systemApp {
				p = where(associations)
				p.Match("appId", systemApp)
				p.Match("srcModel", row.Str("uniqueId"))
				edges, err = many(ctx, s.DB, p, "seq", searchLimit, 0)
				if err != nil {
					return result{}, err
				}
			}
			if len(edges) != 0 {
				for _, edge := range edges {
					edge["asstsId"] = edge["uniqueId"]
					delete(edge, "appId")
					delete(edge, "uniqueId")
				}
				item["association"] = edges
			}
			out = append(out, item)
		}
		return success(out), nil
	})
}

func (s service) processFind(w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(in doc) (result, error) {
		if !hasText(in.Str("process_id")) {
			return result{}, invalid("进程id不能为空")
		}
		p := assetPredicate(processAssets, requestApp(r), doc{"process_id": in.Str("process_id")})
		return assetList(r.Context(), s.DB, p, "seq", nil)
	})
}

func (s service) processBinding(w http.ResponseWriter, r *http.Request) {
	var bindings []doc
	bind := strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), "/bind")
	if bind {
		if err := decodeJSON(w, r, &bindings); err != nil || bindings == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	} else {
		var input doc
		if err := decodeJSON(w, r, &input); err != nil || input == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		bindings = []doc{input}
	}
	out, err := assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
		for _, line := range bindings {
			id, group, name := line.Str("id"), "", ""
			if !hasText(id) {
				return result{}, invalid("id不能为空")
			}
			if bind {
				group, name = line.Str("group_id"), line.Str("group_name")
				if !hasText(group) {
					return result{}, invalid("分组id不能为空")
				}
				if !hasText(name) {
					return result{}, invalid("分组名称不能为空")
				}
			}
			row, err := catalogRow(ctx, tx, processAssets, app, id)
			if err != nil {
				return result{}, err
			}
			if row == nil {
				return result{}, invalid("invalid params, process is not exists")
			}
			row["group_id"], row["group_name"] = group, name
			assetChanges(row, actor, false)
			if err := persist(ctx, tx, processCatalog, row, true); err != nil {
				return result{}, err
			}
		}
		return success(nil), nil
	})
	if err != nil {
		out = failure(err)
	}
	writeJSON(w, r, out)
}

func (s service) processHosts(w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(in doc) (result, error) {
		page := assetPage(r, in)
		app := requestApp(r)
		if strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), "/list") {
			if !hasText(in.Str("process_id")) {
				return result{}, invalid("required params process_id is blank")
			}
			out, err := assetList(r.Context(), s.DB, assetPredicate(hostProcessAssets, app, in), "seq", nil)
			out.PageInfo = &page
			return out, err
		}
		p := where(hostKind)
		p.Match("appid", app)
		p.Optional("host_name", in.Str("host_name"))
		out, err := assetList(r.Context(), s.DB, p, "seq", &page)
		if err != nil {
			return result{}, err
		}
		for _, host := range out.Data.([]doc) {
			hp := where(hostProcessCatalog)
			hp.Match("appid", app)
			hp.Match("host_name", host.Str("host_name"))
			procs, err := many(r.Context(), s.DB, hp, "seq", searchLimit, 0)
			if err != nil {
				return result{}, err
			}
			host["processList"] = procs
		}
		return out, nil
	})
}

func (s service) tableView(w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(in doc) (result, error) {
		p := assetPredicate(viewAssets, requestApp(r), in)
		if r.Method != http.MethodPost {
			return assetList(r.Context(), s.DB, p, "seq", nil)
		}
		return assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, _ string) (result, error) {
			if !hasText(in.Str("modelId")) {
				return result{}, invalid("required params modelId is blank")
			}
			p := assetPredicate(viewAssets, app, doc{"modelId": in["modelId"], "type": in["type"]})
			existing, err := first(ctx, tx, p)
			if err != nil {
				return result{}, err
			}
			id := newID(true)
			if existing != nil {
				id = existing.Str("id")
			}
			row := doc{"id": id, "appid": app, "modelId": in["modelId"], "type": in["type"], "orders": in["orders"]}
			return success(nil), persist(ctx, tx, tableViewCatalog, row, true)
		})
	})
}
