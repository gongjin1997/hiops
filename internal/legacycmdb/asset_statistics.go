package legacycmdb

import (
	"database/sql"
	"fmt"
	"net/http"
)

var dimensions = []string{"enterprise_id", "appid", "region_name", "group_name"}
var dimensionOutputs = []string{"tenants", "appInstances", "regions"}

func (s service) businessStatistics(w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(in doc) (result, error) {
		ctx := r.Context()
		p := where(hostKind)
		p.match("appid", requestApp(r))
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			data := doc{}
			for i, name := range dimensionOutputs {
				field := "payload->>'" + dimensions[i] + "'"
				rows, err := s.db.QueryContext(ctx, "SELECT "+field+" FROM legacy_cmdb_documents WHERE "+p.sql()+
					" AND nullif(btrim("+field+"),'') IS NOT NULL GROUP BY 1 ORDER BY count(*) DESC,1 LIMIT 999", p.args...)
				if err != nil {
					return result{}, err
				}
				values, err := scanMenuDimension(rows)
				if err != nil {
					return result{}, err
				}
				data[name] = values
			}
			return success(data), nil
		}
		for _, check := range []struct{ key, message string }{
			{"startTime", "起始时间不能为空"}, {"endTime", "结束时间不能为空"},
		} {
			if !hasText(in.str(check.key)) {
				return result{}, rejected{400, check.message}
			}
		}
		p.add("payload->>'created_date'>=?", in.str("startTime"))
		p.add("payload->>'created_date'<=?", in.str("endTime"))
		for i, name := range dimensionOutputs {
			p.optional(dimensions[i], in.str(name))
		}
		fields := make([]string, len(dimensions))
		for i, name := range dimensions {
			fields[i] = "payload->>'" + name + "'"
		}
		rows, err := s.db.QueryContext(ctx, fmt.Sprintf(`SELECT %s,%s,%s,%s,count(*)
 FROM legacy_cmdb_documents WHERE %s GROUP BY 1,2,3,4
 ORDER BY 1,2,3,count(*) DESC,4`, fields[0], fields[1], fields[2], fields[3], p.sql()), p.args...)
		if err != nil {
			return result{}, err
		}
		defer rows.Close()
		graph := newStatisticsGraph()
		for rows.Next() {
			var tenant, app, region, group sql.NullString
			var count int64
			if err := rows.Scan(&tenant, &app, &region, &group, &count); err != nil {
				return result{}, err
			}
			graph.add(tenant, app, region, group, count)
		}
		return success(graph.value()), rows.Err()
	})
}

func scanMenuDimension(rows *sql.Rows) ([]string, error) {
	defer rows.Close()
	values := []string{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		values = append(values, key)
	}
	return values, rows.Err()
}

type statisticsNodeKey struct {
	tenant, app, region string
	level               int
}
type statisticsGraph struct {
	nodes, edges          []doc
	index                 map[statisticsNodeKey][2]string
	terminal              map[string]doc
	tenantCount, appCount int
	regions               map[string]bool
	hosts                 int64
}

func newStatisticsGraph() *statisticsGraph {
	return &statisticsGraph{nodes: []doc{}, edges: []doc{}, index: make(map[statisticsNodeKey][2]string), terminal: make(map[string]doc), regions: make(map[string]bool)}
}

func (g *statisticsGraph) node(parent, code string, level int) string {
	id := newID(false)
	row := doc{"id": id, "level": level}
	if level < 4 {
		row["code"] = code
	} else {
		row["value"] = []doc{}
		g.terminal[id] = row
	}
	g.nodes = append(g.nodes, row)
	if parent != "" {
		g.edges = append(g.edges, doc{"sourceNode": parent, "targetNode": id})
	}
	return id
}

func (g *statisticsGraph) ensure(key statisticsNodeKey, parent, code string, level int) [2]string {
	if existing, ok := g.index[key]; ok {
		return existing
	}
	row := [2]string{g.node(parent, code, level)}
	switch level {
	case 1:
		g.tenantCount++
	case 3:
		g.regions[code] = true
		g.appCount++
		row[1] = g.node(row[0], "", 4)
	}
	g.index[key] = row
	return row
}

func (g *statisticsGraph) add(tenant, app, region, group sql.NullString, count int64) {
	if !tenant.Valid {
		return
	}
	tenantNode := g.ensure(statisticsNodeKey{tenant: tenant.String, level: 1}, "", tenant.String, 1)
	if !app.Valid {
		return
	}
	appNode := g.ensure(statisticsNodeKey{tenant: tenant.String, app: app.String, level: 2}, tenantNode[0], app.String, 2)
	if !region.Valid {
		return
	}
	area := g.ensure(statisticsNodeKey{tenant: tenant.String, app: app.String, region: region.String, level: 3}, appNode[0], region.String, 3)
	if !group.Valid {
		return
	}
	row := g.terminal[area[1]]
	current := row["value"].([]doc)
	if len(current) < 999 {
		row["value"] = append(current, doc{"name": group.String, "count": count})
		g.hosts += count
	}
}

func (g *statisticsGraph) value() doc {
	return doc{
		"compData": doc{"tenantsCount": g.tenantCount, "appInstanceCount": g.appCount, "regionCount": len(g.regions), "hostsCount": g.hosts},
		"nodes":    g.nodes, "edges": g.edges,
	}
}
