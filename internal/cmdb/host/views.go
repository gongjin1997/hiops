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
var viewAssets = catalog.NewAssetCatalog(catalog.TableViewCatalog, "view", "appid", "modelId type", "", nil)

func (s service) BusinessManager(w http.ResponseWriter, r *http.Request) {
	catalog.AssetHandler(w, r, func(_ catalog.Doc) (catalog.Result, error) {
		ctx := r.Context()
		tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
		if err != nil {
			return catalog.Result{}, err
		}
		defer tx.Rollback()
		app := catalog.RequestApp(r)
		biz, err := catalog.Many(ctx, tx, sourceScope("m_biz", app), "seq", catalog.SearchLimit, 0)
		if err != nil {
			return catalog.Result{}, err
		}
		sets, err := catalog.Many(ctx, tx, sourceScope("m_set", app), "seq", catalog.SearchLimit, 0)
		if err != nil {
			return catalog.Result{}, err
		}
		modules, err := catalog.Many(ctx, tx, sourceScope("m_module", app), "seq", catalog.SearchLimit, 0)
		if err != nil {
			return catalog.Result{}, err
		}
		attachSourceChildren(sets, modules)
		attachSourceChildren(biz, sets)
		return catalog.Success(biz), tx.Commit()
	})
}

func topologyScope(app string) catalog.Predicate {
	p := catalog.Where(catalog.TopologyKind)
	p.Match("appId", app)
	return p
}

func (s service) BusinessModel(w http.ResponseWriter, r *http.Request) {
	catalog.AssetHandler(w, r, func(_ catalog.Doc) (catalog.Result, error) {
		ctx := r.Context()
		rows, err := catalog.Many(ctx, s.DB, topologyScope(catalog.RequestApp(r)), "seq", catalog.SearchLimit, 0)
		if err != nil {
			return catalog.Result{}, err
		}
		if len(rows) == 0 {
			rows, err = catalog.Many(ctx, s.DB, topologyScope(catalog.SystemApp), "seq", catalog.SearchLimit, 0)
		}
		return catalog.Success(rows), err
	})
}

func topologyNode(ctx context.Context, q catalog.Reader, app, objID string) (catalog.Doc, error) {
	p := topologyScope(app)
	p.Match("objId", objID)
	return catalog.First(ctx, q, p)
}

func (s service) BusinessModelAdd(w http.ResponseWriter, r *http.Request) {
	catalog.AssetHandler(w, r, func(in catalog.Doc) (catalog.Result, error) {
		return catalog.AssetWriteDB(s.DB, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (catalog.Result, error) {
			objID, name := in.Str("objId"), in.Str("objName")
			if !catalog.HasText(objID) || !catalog.HasText(name) {
				return catalog.Result{}, catalog.Invalid("required params objId and objName are blank")
			}
			if old, err := topologyNode(ctx, tx, app, objID); err != nil {
				return catalog.Result{}, err
			} else if old != nil {
				return catalog.Result{}, catalog.NewRejected(400, "The node already exists.")
			}
			p := topologyScope(app)
			rows, err := catalog.Many(ctx, tx, p, "seq", catalog.SearchLimit, 0)
			if err != nil {
				return catalog.Result{}, err
			}
			if len(rows) == 0 {
				base, err := catalog.Many(ctx, tx, topologyScope(catalog.SystemApp), "seq", catalog.SearchLimit, 0)
				if err != nil {
					return catalog.Result{}, err
				}
				for _, row := range base {
					row["id"], row["appId"] = catalog.NewID(true), app
					if err := catalog.Persist(ctx, tx, catalog.TopologyKind, row, true); err != nil {
						return catalog.Result{}, err
					}
				}
			}
			prev, err := topologyNode(ctx, tx, app, in.Str("preObjId"))
			if err != nil {
				return catalog.Result{}, err
			}
			next, err := topologyNode(ctx, tx, app, in.Str("nextObjId"))
			if err != nil {
				return catalog.Result{}, err
			}
			if prev == nil || next == nil || prev["nextObjId"] != next["objId"] || next["preObjId"] != prev["objId"] {
				return catalog.Result{}, catalog.Invalid("invalid params, BusinessModel is not exists.")
			}
			model := catalog.Doc{"uniqueId": objID, "modelName": name, "appid": app, "type": 0, "modelGroup": "biz", "icon": in["icon"]}
			if err := catalog.CreateModel(ctx, tx, catalog.ModelsKind, model, app, actor); err != nil {
				return catalog.Result{}, err
			}
			now := catalog.Stamp()
			node := catalog.Doc{"id": catalog.NewID(true), "appId": app, "objId": objID, "objName": name, "preObjId": prev["objId"], "preObjName": prev["objName"],
				"nextObjId": next["objId"], "nextObjName": next["objName"], "icon": in["icon"], "type": in["type"], "supplierAccount": in["supplierAccount"],
				"createdBy": actor, "lastUpdatedBy": actor, "createdDate": now, "lastUpdatedDate": now}
			prev["nextObjId"], prev["nextObjName"] = objID, name
			next["preObjId"], next["preObjName"] = objID, name
			for _, row := range []catalog.Doc{prev, node, next} {
				if err := catalog.Persist(ctx, tx, catalog.TopologyKind, row, true); err != nil {
					return catalog.Result{}, err
				}
			}
			if err := rebuildMainline(ctx, tx, app); err != nil {
				return catalog.Result{}, err
			}
			return catalog.Success(node), nil
		})
	})
}

func rebuildMainline(ctx context.Context, tx *sql.Tx, app string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM cmdb_associations WHERE payload->>'appId'=$1 AND payload->>'asstType'='bk_mainline'", app); err != nil {
		return err
	}
	nodes, err := catalog.Many(ctx, tx, topologyScope(app), "seq", catalog.SearchLimit, 0)
	if err != nil {
		return err
	}
	for _, node := range nodes {
		src, dst := node.Str("objId"), node.Str("preObjId")
		if src == "m_biz" || !catalog.HasText(dst) {
			continue
		}
		now := catalog.Stamp()
		edge := catalog.Doc{"id": catalog.NewID(false), "appId": app, "srcModel": src, "destModel": dst, "mapping": "1:1", "asstType": "bk_mainline",
			"uniqueId": fmt.Sprintf("%s_bk_mainline_%s", src, dst), "edit": true, "createdDate": now, "lastUpdatedDate": now}
		if err := catalog.Persist(ctx, tx, catalog.AssociationsKind, edge, true); err != nil {
			return err
		}
		for _, id := range []string{src, dst} {
			if err := catalog.AddCoordinates(ctx, tx, app, id); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s service) ModelTopology(w http.ResponseWriter, r *http.Request) {
	catalog.AssetHandler(w, r, func(in catalog.Doc) (catalog.Result, error) {
		ctx, app := r.Context(), catalog.RequestApp(r)
		if r.Method == http.MethodPut {
			return catalog.AssetWriteDB(s.DB, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (catalog.Result, error) {
				id, objID := in.Str("id"), in.Str("objId")
				if id == "" || objID == "" {
					return catalog.Result{}, catalog.Invalid("model is not exit Or check appid error")
				}
				row, err := catalog.ByID(ctx, tx, catalog.ModelsKind, id)
				if err != nil {
					return catalog.Result{}, err
				}
				if row == nil || row.Str("uniqueId") != objID || (row.Str("appid") != app && row.Str("appid") != catalog.SystemApp) {
					return catalog.Result{}, catalog.Invalid("model is not exit Or check appid error")
				}
				if !catalog.HasText(in.Str("positionX")) || !catalog.HasText(in.Str("positionY")) {
					p := catalog.Where(catalog.AssociationsKind)
					p.Match("appId", app)
					p.Add("(payload->>'srcModel'=? OR payload->>'destModel'=?)", objID)
					edge, err := catalog.First(ctx, tx, p)
					if err != nil {
						return catalog.Result{}, err
					}
					if edge != nil {
						return catalog.Result{}, catalog.Invalid("The model association exists and must be deleted first.")
					}
				}
				row["positionX"], row["positionY"], row["lastUpdatedBy"], row["lastUpdatedDate"] = in["positionX"], in["positionY"], actor, catalog.Stamp()
				if row.Str("appid") == catalog.SystemApp {
					// Retain the stable published model id in the per-application layout.
					override := catalog.Doc{"id": app + ":" + id, "appid": app, "modelId": id, "positionX": in["positionX"], "positionY": in["positionY"]}
					err = catalog.Persist(ctx, tx, "modeltopology-layout", override, true)
				} else {
					err = catalog.Persist(ctx, tx, catalog.ModelsKind, row, true)
				}
				return catalog.Success(nil), err
			})
		}
		p := catalog.Where(catalog.ModelsKind)
		p.Add("(payload->>'appid'=? OR payload->>'appid'='cmdb_system')", app)
		rows, err := catalog.Many(ctx, s.DB, p, "seq", catalog.SearchLimit, 0)
		if err != nil {
			return catalog.Result{}, err
		}
		local := map[string]bool{}
		for _, row := range rows {
			if row.Str("appid") == app {
				local[row.Str("uniqueId")] = true
			}
		}
		out := []catalog.Doc{}
		for _, row := range rows {
			if row.Str("appid") == catalog.SystemApp && app != catalog.SystemApp && local[row.Str("uniqueId")] {
				continue
			}
			item := catalog.Doc{"id": row["id"], "appId": row["appid"], "objId": row["uniqueId"], "objName": row["modelName"], "modelGroup": row["modelGroup"],
				"icon": row["icon"], "type": row["type"], "positionX": row["positionX"], "positionY": row["positionY"], "supplierAccount": nil, "association": nil}
			if row.Str("appid") == catalog.SystemApp {
				override, err := catalog.ByID(ctx, s.DB, "modeltopology-layout", app+":"+row.Str("id"))
				if err != nil {
					return catalog.Result{}, err
				}
				if override != nil {
					item["positionX"], item["positionY"] = override["positionX"], override["positionY"]
				}
			}
			p := catalog.Where(catalog.AssociationsKind)
			p.Match("appId", app)
			p.Match("srcModel", row.Str("uniqueId"))
			edges, err := catalog.Many(ctx, s.DB, p, "seq", catalog.SearchLimit, 0)
			if err != nil {
				return catalog.Result{}, err
			}
			if len(edges) == 0 && app != catalog.SystemApp {
				p = catalog.Where(catalog.AssociationsKind)
				p.Match("appId", catalog.SystemApp)
				p.Match("srcModel", row.Str("uniqueId"))
				edges, err = catalog.Many(ctx, s.DB, p, "seq", catalog.SearchLimit, 0)
				if err != nil {
					return catalog.Result{}, err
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
		return catalog.Success(out), nil
	})
}

func (s service) ProcessFind(w http.ResponseWriter, r *http.Request) {
	catalog.AssetHandler(w, r, func(in catalog.Doc) (catalog.Result, error) {
		if !catalog.HasText(in.Str("process_id")) {
			return catalog.Result{}, catalog.Invalid("进程id不能为空")
		}
		p := catalog.AssetPredicate(catalog.ProcessAssets, catalog.RequestApp(r), catalog.Doc{"process_id": in.Str("process_id")})
		return catalog.AssetList(r.Context(), s.DB, p, "seq", nil)
	})
}

func (s service) ProcessBinding(w http.ResponseWriter, r *http.Request) {
	var bindings []catalog.Doc
	bind := strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), "/bind")
	if bind {
		if err := catalog.DecodeJSON(w, r, &bindings); err != nil || bindings == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	} else {
		var input catalog.Doc
		if err := catalog.DecodeJSON(w, r, &input); err != nil || input == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		bindings = []catalog.Doc{input}
	}
	out, err := catalog.AssetWriteDB(s.DB, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (catalog.Result, error) {
		for _, line := range bindings {
			id, group, name := line.Str("id"), "", ""
			if !catalog.HasText(id) {
				return catalog.Result{}, catalog.Invalid("id不能为空")
			}
			if bind {
				group, name = line.Str("group_id"), line.Str("group_name")
				if !catalog.HasText(group) {
					return catalog.Result{}, catalog.Invalid("分组id不能为空")
				}
				if !catalog.HasText(name) {
					return catalog.Result{}, catalog.Invalid("分组名称不能为空")
				}
			}
			row, err := catalog.CatalogRow(ctx, tx, catalog.ProcessAssets, app, id)
			if err != nil {
				return catalog.Result{}, err
			}
			if row == nil {
				return catalog.Result{}, catalog.Invalid("invalid params, process is not exists")
			}
			row["group_id"], row["group_name"] = group, name
			catalog.AssetChanges(row, actor, false)
			if err := catalog.Persist(ctx, tx, catalog.ProcessCatalog, row, true); err != nil {
				return catalog.Result{}, err
			}
		}
		return catalog.Success(nil), nil
	})
	if err != nil {
		out = catalog.Failure(err)
	}
	catalog.WriteJSON(w, r, out)
}

func (s service) ProcessHosts(w http.ResponseWriter, r *http.Request) {
	catalog.AssetHandler(w, r, func(in catalog.Doc) (catalog.Result, error) {
		page := catalog.AssetPage(r, in)
		app := catalog.RequestApp(r)
		if strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), "/list") {
			if !catalog.HasText(in.Str("process_id")) {
				return catalog.Result{}, catalog.Invalid("required params process_id is blank")
			}
			out, err := catalog.AssetList(r.Context(), s.DB, catalog.AssetPredicate(catalog.HostProcessAssets, app, in), "seq", nil)
			out.PageInfo = &page
			return out, err
		}
		p := catalog.Where(catalog.HostKind)
		p.Match("appid", app)
		p.Optional("host_name", in.Str("host_name"))
		out, err := catalog.AssetList(r.Context(), s.DB, p, "seq", &page)
		if err != nil {
			return catalog.Result{}, err
		}
		for _, host := range out.Data.([]catalog.Doc) {
			hp := catalog.Where(catalog.HostProcessCatalog)
			hp.Match("appid", app)
			hp.Match("host_name", host.Str("host_name"))
			procs, err := catalog.Many(r.Context(), s.DB, hp, "seq", catalog.SearchLimit, 0)
			if err != nil {
				return catalog.Result{}, err
			}
			host["processList"] = procs
		}
		return out, nil
	})
}

func (s service) TableView(w http.ResponseWriter, r *http.Request) {
	catalog.AssetHandler(w, r, func(in catalog.Doc) (catalog.Result, error) {
		p := catalog.AssetPredicate(viewAssets, catalog.RequestApp(r), in)
		if r.Method != http.MethodPost {
			return catalog.AssetList(r.Context(), s.DB, p, "seq", nil)
		}
		return catalog.AssetWriteDB(s.DB, r, func(ctx context.Context, tx *sql.Tx, app, _ string) (catalog.Result, error) {
			if !catalog.HasText(in.Str("modelId")) {
				return catalog.Result{}, catalog.Invalid("required params modelId is blank")
			}
			p := catalog.AssetPredicate(viewAssets, app, catalog.Doc{"modelId": in["modelId"], "type": in["type"]})
			existing, err := catalog.First(ctx, tx, p)
			if err != nil {
				return catalog.Result{}, err
			}
			id := catalog.NewID(true)
			if existing != nil {
				id = existing.Str("id")
			}
			row := catalog.Doc{"id": id, "appid": app, "modelId": in["modelId"], "type": in["type"], "orders": in["orders"]}
			return catalog.Success(nil), catalog.Persist(ctx, tx, catalog.TableViewCatalog, row, true)
		})
	})
}
