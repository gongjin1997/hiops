package legacyagent

import (
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/lib/pq"
)

type topology struct {
	routers, masters, agents []doc
	routerByID               map[int]doc
}

func (s Service) topology(r *http.Request) (topology, error) {
	var result topology
	tx, err := s.db.BeginTx(r.Context(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	for _, item := range []struct {
		name   string
		fields []field
		out    *[]doc
	}{{routers.name, routers.allFields(), &result.routers}, {masters.name, masters.allFields(), &result.masters}, {agentTable.name, fields, &result.agents}} {
		rows, err := tx.QueryContext(r.Context(), "SELECT "+docColumns(item.fields, "")+" FROM "+item.name+
			" WHERE app_id=$1 ORDER BY id DESC", app(r))
		if err != nil {
			return result, err
		}
		*item.out, err = readDocs(rows, item.fields)
		if err != nil {
			return result, err
		}
	}
	result.routerByID = map[int]doc{}
	for _, router := range result.routers {
		result.routerByID[num(router["routerId"])] = router
	}
	return result, tx.Commit()
}

func (x topology) chain(id int) ([]doc, error) {
	chain := []doc{}
	seen := map[int]bool{}
	for id != -1 {
		row, ok := x.routerByID[id]
		if !ok {
			return nil, fmt.Errorf("missing router %d", id)
		}
		if seen[id] || len(chain) > 10 {
			return nil, fmt.Errorf("链路查询失败，父节点数量超过10!")
		}
		seen[id] = true
		chain = append(chain, row)
		id = num(row["parentId"])
	}
	return chain, nil
}

func (x topology) path(id int) ([]string, bool) {
	chain, err := x.chain(id)
	if err != nil {
		return nil, false
	}
	hosts := []string{}
	for _, row := range chain {
		if row["state"] == nil || num(row["state"]) != 0 {
			return nil, false
		}
		hosts = append(hosts, txt(row["hostName"]))
	}
	return hosts, true
}

func ids(v any) []int {
	list := []int{}
	for _, raw := range strings.Split(txt(v), ",") {
		if id := num(strings.TrimSpace(raw)); id > 0 {
			list = append(list, id)
		}
	}
	return list
}

func hasID(list []int, id int) bool {
	for _, item := range list {
		if item == id {
			return true
		}
	}
	return false
}

func (s Service) saveRouter(r *http.Request, in doc) (doc, error) {
	parent := num(in["parentId"])
	if parent != -1 {
		if parent == 0 {
			return fail("父路由id不能为空！"), nil
		}
		if _, err := routers.row(r, s.db, parent); errors.Is(err, sql.ErrNoRows) {
			return fail("未找到父路由！"), nil
		} else if err != nil {
			return nil, err
		}
	}
	if name := txt(in["hostName"]); !hostNamePattern.MatchString(name) || len(name) > 64 {
		return fail("主机名称不合法！"), nil
	}
	if net.ParseIP(txt(in["hostIp"])).To4() == nil {
		return fail("ip地址不合法！"), nil
	}
	for _, p := range []string{"tcpPort", "httpPort"} {
		if port := num(in[p]); port < 1 || port > 65535 {
			return fail("端口号不合法！"), nil
		}
	}
	return s.directorySave(r, routers, in)
}

func (s Service) saveMaster(r *http.Request, in doc) (doc, error) {
	id := num(in["routerId"])
	if id == 0 {
		return fail("路由id不能为空！"), nil
	}
	router, err := routers.row(r, s.db, id)
	if errors.Is(err, sql.ErrNoRows) {
		return tableDenied(routers, id), nil
	}
	if err != nil {
		return nil, err
	}
	for _, p := range []string{"pubPort", "repPort"} {
		if port := num(in[p]); port < 1 || port > 32767 {
			return fail("端口号不合法！"), nil
		}
	}
	for _, key := range []string{"hostName", "hostIp", "region", "networkPartition"} {
		in[key] = router[key]
	}
	return s.directorySave(r, masters, in)
}

func (s Service) updateHost(r *http.Request, t table, in doc) (doc, error) {
	values := doc{t.idKey(): in[t.idKey()]}
	if name := txt(in["name"]); strings.TrimSpace(name) != "" {
		if t.name == routers.name && !hostNamePattern.MatchString(name) {
			return fail("路由名称不合法！"), nil
		}
		values["name"] = name
	}
	for _, key := range []string{"description", "region", "networkPartition"} {
		values[key] = in[key]
	}
	return s.directoryUpdate(r, t, values)
}

func (s Service) deleteHost(r *http.Request, t table, in doc) (doc, error) {
	id := num(in[t.idKey()])
	if id == 0 {
		return fail(t.idError), nil
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var existing int
	err = tx.QueryRowContext(ctx, "SELECT id FROM "+t.name+" WHERE app_id=$1 AND id=$2 FOR UPDATE", app(r), id).Scan(&existing)
	if errors.Is(err, sql.ErrNoRows) {
		return tableDenied(t, id), nil
	}
	if err != nil {
		return nil, err
	}
	var linked bool
	if t.name == routers.name {
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ap_router_t WHERE app_id=$1 AND parent_id=$2 UNION ALL
			SELECT 1 FROM ap_master_t WHERE app_id=$1 AND router_id=$2)`, app(r), id).Scan(&linked)
	} else {
		err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM ap_agent_t WHERE app_id=$1 AND $2=ANY(string_to_array(master_id,',')))", app(r), strconv.Itoa(id)).Scan(&linked)
	}
	if err != nil {
		return nil, err
	}
	if linked {
		return fail("请先解绑下级节点后再删除！"), nil
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM "+t.name+" WHERE app_id=$1 AND id=$2", app(r), id); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return message("delete " + t.label + " success"), nil
}

func (s Service) masterDetail(r *http.Request, in doc) (doc, error) {
	id := num(in["masterId"])
	if id == 0 {
		return fail(masters.idError), nil
	}
	row, err := masters.row(r, s.db, id)
	if errors.Is(err, sql.ErrNoRows) {
		return fail("主节点查询结果为空!"), nil
	}
	return success(row), err
}

func (s Service) routerDetail(r *http.Request, in doc) (doc, error) {
	id := num(in["routerId"])
	if id == 0 {
		return fail(routers.idError), nil
	}
	x, err := s.topology(r)
	if err != nil {
		return nil, err
	}
	row, ok := x.routerByID[id]
	if !ok {
		return fail("路由查询结果为空!"), nil
	}
	chain, err := x.chain(id)
	if err != nil {
		return fail(err.Error()), nil
	}
	row["parentRouters"] = chain[1:]
	return success(row), nil
}

func (s Service) onlineAreas(r *http.Request, _ doc) (doc, error) {
	rows, err := s.db.QueryContext(r.Context(), "SELECT DISTINCT network_partition FROM ap_master_t WHERE app_id=$1 ORDER BY network_partition", app(r))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	data := []any{}
	for rows.Next() {
		var p sql.NullString
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		if p.Valid {
			data = append(data, p.String)
		} else {
			data = append(data, nil)
		}
	}
	return success(data), rows.Err()
}

func (s Service) allRouterPaths(r *http.Request, in doc) (doc, error) {
	x, err := s.topology(r)
	if err != nil {
		return nil, err
	}
	parent := -1
	if in["parentId"] != nil {
		parent = num(in["parentId"])
	}
	children := map[int][]doc{}
	for _, row := range x.routers {
		id := num(row["parentId"])
		children[id] = append(children[id], row)
	}
	masterByRouter := map[int]doc{}
	for _, row := range x.masters {
		masterByRouter[num(row["routerId"])] = row
	}
	total, online := map[int]int{}, map[int]int{}
	for _, agent := range x.agents {
		for _, id := range ids(agent["masterId"]) {
			total[id]++
			if agent["state"] != nil && num(agent["state"]) == 0 {
				online[id]++
			}
		}
	}
	seen := map[int]bool{}
	var branch func(int) []doc
	branch = func(id int) []doc {
		data := []doc{}
		for _, router := range children[id] {
			rid := num(router["routerId"])
			if seen[rid] {
				continue
			}
			seen[rid] = true
			master, ok := masterByRouter[rid]
			if ok {
				mid := num(master["masterId"])
				master["agentNum"] = doc{"total": total[mid], "online": online[mid], "offline": total[mid] - online[mid]}
			} else {
				master = doc{"agentNum": 0}
			}
			data = append(data, doc{"routerInfo": router, "masterInfo": master, "child": branch(rid)})
		}
		return data
	}
	return doc{"code": "200", "data": branch(parent), "totalRouter": len(x.routers), "totalMaster": len(x.masters), "totalAgent": len(x.agents)}, nil
}

func (s Service) agentsByRouter(r *http.Request, in doc) (doc, error) {
	id := num(in["routerId"])
	if id == 0 {
		return fail(routers.idError), nil
	}
	x, err := s.topology(r)
	if err != nil {
		return nil, err
	}
	if x.routerByID[id] == nil {
		return fail(fmt.Sprintf("未找到此路由: id = %d", id)), nil
	}
	relevant := map[int]bool{}
	for rid := range x.routerByID {
		chain, _ := x.chain(rid)
		for _, row := range chain {
			if num(row["routerId"]) == id {
				relevant[rid] = true
				break
			}
		}
	}
	data := []doc{}
	for _, agent := range x.agents {
		reachable := false
		for _, rid := range ids(agent["routerId"]) {
			reachable = reachable || relevant[rid]
		}
		if !reachable {
			continue
		}
		keep := true
		for _, f := range fields {
			if f.key != "appId" && f.key != "routerId" && in[f.key] != nil && txt(in[f.key]) != txt(agent[f.key]) {
				keep = false
				break
			}
		}
		if keep {
			data = append(data, agent)
		}
	}
	page, size := dirPage(in)
	return doc{"code": "200", "data": data, "pageInfo": pageObject(page, size, len(data))}, nil
}

func (s Service) agentPath(r *http.Request, in doc) (doc, error) {
	host := txt(in["hostName"])
	if host == "" {
		return fail("主机名不能为空！"), nil
	}
	x, err := s.topology(r)
	if err != nil {
		return nil, err
	}
	for _, agent := range x.agents {
		if txt(agent["hostName"]) != host {
			continue
		}
		for _, id := range ids(agent["routerId"]) {
			if path, ok := x.path(id); ok {
				return success(path), nil
			}
		}
		return fail("没有找到一条连通的路由路径!"), nil
	}
	return fail("未找到此节点的主机: " + host), nil
}

func (s Service) groupPath(r *http.Request, in doc) (doc, error) {
	id := num(in["hostGroupId"])
	if id == 0 {
		return fail(groups.idError), nil
	}
	data, err := s.relationTargets(r, groupAgents, id, fields)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return fail(fmt.Sprintf("未找到该主机组或该主机组内无节点主机，id=%d", id)), nil
	}
	common := ids(data[0]["routerId"])
	for _, agent := range data[1:] {
		own := ids(agent["routerId"])
		next := []int{}
		for _, id := range common {
			if hasID(own, id) {
				next = append(next, id)
			}
		}
		common = next
	}
	x, err := s.topology(r)
	if err != nil {
		return nil, err
	}
	for _, rid := range common {
		if path, ok := x.path(rid); ok {
			return success(path), nil
		}
	}
	return fail(fmt.Sprintf("没有一条路由路径连通该主机组内所有机器，id=%d", id)), nil
}

func duplicate(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code == "23505"
}
