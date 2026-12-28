package inspect

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/hostref"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

type host struct {
	NodeInspectionFinding
	status string
}

type assetCursor struct{ ID, Check string }

func (i inspection) cursor(id string) string {
	return httpx.EncodeCursor(assetCursor{id, store.TokenDigest(strings.Join([]string{i.key, "assets", id}, "\x00"))})
}

func (i inspection) candidates(ctx context.Context, out map[string]any) error {
	var c assetCursor
	if i.Cursor != "" && (httpx.DecodeCursor(i.Cursor, &c) != nil || c.ID == "" || strings.ContainsRune(c.ID, 0) || i.cursor(c.ID) != i.Cursor) {
		return badCursor
	}
	limit := 200
	if i.Limit != nil {
		limit = *i.Limit
	}
	hosts, total, err := i.hosts(ctx, c.ID, limit+1, nil)
	if err != nil {
		return err
	}
	if len(hosts) > limit {
		out["nextCursor"] = i.cursor(hosts[limit-1].Asset)
		hosts = hosts[:limit]
	}
	items := make([]NodeInspectionFinding, len(hosts))
	for j, h := range hosts {
		items[j] = h.NodeInspectionFinding
	}
	out["items"], out["total"] = items, total
	return nil
}

var hostScope = ` FROM cmdb_instances h WHERE ` + hostref.InUse("h") + ` AND h.payload->>'appid'=$1`

func (i inspection) hosts(ctx context.Context, after string, limit int, ids []string) ([]*host, int, error) {
	tx, err := i.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	var total int
	if ids == nil {
		if err = tx.QueryRowContext(ctx, "SELECT count(*)"+hostScope, i.app).Scan(&total); err != nil {
			return nil, 0, err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT h.id,coalesce(h.payload->>'host_name',''),coalesce(h.payload->>'host_innerip',''),coalesce(h.payload->>'go_node_id',''),
 coalesce(h.payload->>'go_node_id','')='' OR NOT EXISTS(SELECT 1 FROM cmdb_instances x WHERE `+hostref.InUse("x")+`
 AND x.id<>h.id AND x.payload->>'appid'=$1 AND x.payload->>'go_node_id'=h.payload->>'go_node_id')`+hostScope+`
 AND h.id>$2 AND ($4::text[] IS NULL OR h.id=ANY($4::text[])) ORDER BY h.id LIMIT $3`, i.app, after, limit, pq.Array(ids))
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var hosts, owned []*host
	for rows.Next() {
		h, unique := &host{}, false
		if err = rows.Scan(&h.Asset, &h.Name, &h.IP, &h.Node, &unique); err != nil {
			return nil, 0, err
		}
		hosts = append(hosts, h)
		if unique {
			owned = append(owned, h)
		} else {
			h.Node, h.Blocked = "", "节点归属有冲突，请核对资产关联"
		}
	}
	if err = rows.Err(); err != nil {
		return nil, 0, err
	}
	if err = tx.Commit(); err != nil {
		return nil, 0, err
	}
	if len(owned) > 0 {
		err = i.nodesOf(ctx, owned)
	}
	return hosts, total, err
}

// nodesOf 找出主机对应的节点。两边存的编号有一个能证明关联就算；主机名和地址不能当依据。
// 编号互相矛盾，或登记已退役，就不能巡检。
func (i inspection) nodesOf(ctx context.Context, hosts []*host) error {
	assets, nodes := []string{}, []string{}
	for _, h := range hosts {
		assets, nodes = append(assets, h.Asset), append(nodes, h.Node)
	}
	// 在线与否按读到心跳那一刻的数据库时间算，不按巡检开始时间。
	rows, err := i.ControlDB.QueryContext(ctx, `SELECT a.asset,a.node,n.id,n.host_asset_id,n.disabled_at IS NOT NULL,
 n.token_hash<>'',`+hostref.NodeRetired("n")+`,`+hostref.AgentResponding("n")+`
 FROM unnest($2::text[],$3::text[]) a(asset,node)
 JOIN node_agents n ON n.environment_id=$1 AND ((a.node<>'' AND n.id=a.node) OR n.host_asset_id=a.asset)`, i.env, pq.Array(assets), pq.Array(nodes))
	if err != nil {
		return err
	}
	defer rows.Close()
	type node struct {
		id, status string
		conflict   bool
	}
	found := map[string]node{}
	for rows.Next() {
		var asset, wanted, id, linked string
		var disabled, registered, retired, responding bool
		if err = rows.Scan(&asset, &wanted, &id, &linked, &disabled, &registered, &retired, &responding); err != nil {
			return err
		}
		_, duplicate := found[asset]
		n := node{id: id, status: "timeout", conflict: duplicate || wanted != "" && wanted != id || linked != "" && asset != linked || retired}
		switch {
		case disabled:
			n.status = "disabled"
		case !registered:
			n.status = "unregistered"
		case responding:
			n.status = "ok"
		}
		found[asset] = n
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, h := range hosts {
		n, exists := found[h.Asset]
		if n.conflict || !exists && h.Node != "" {
			h.Node, h.Blocked = "", "节点归属未确认，请复核登记与授权"
			continue
		}
		h.Node, h.status = n.id, n.status
		if !exists {
			h.status = "unregistered"
		}
		h.Binding = store.TokenDigest(i.key + "\x00" + httpx.EncodeCursor(h.NodeInspectionFinding))
	}
	return nil
}

// resolve 核对整批主机还是选择时的那些。下发文件核对前、返回结果前各核对一次。
func (i inspection) resolve(r *http.Request) ([]*host, error) {
	if err := i.authorize(r); err != nil {
		return nil, err
	}
	db, app, err := i.OpenEnvDB(r.Context(), i.env)
	if err != nil {
		return nil, err
	}
	if db != i.db || app != i.app {
		return nil, changed
	}
	ids := make([]string, len(i.Targets))
	for j, t := range i.Targets {
		ids[j] = t.AssetID
	}
	found, _, err := i.hosts(r.Context(), "", len(ids), ids)
	if err != nil {
		return nil, err
	}
	indexed := map[string]*host{}
	for _, h := range found {
		indexed[h.Asset] = h
	}
	hosts := make([]*host, len(i.Targets))
	for j, t := range i.Targets {
		h := indexed[t.AssetID]
		if h == nil {
			return nil, denied
		}
		if h.Blocked != "" || h.Binding != t.Binding {
			return nil, changed
		}
		hosts[j] = h
	}
	return hosts, nil
}

func (i inspection) check(r *http.Request, out map[string]any) error {
	hosts, err := i.resolve(r)
	if err != nil {
		return err
	}
	var answers map[string]agentproto.ServiceCheckResult
	asked := map[string]bool{}
	if i.File != nil {
		var nodes []string
		for _, h := range hosts {
			if h.status == "ok" {
				nodes, asked[h.Node] = append(nodes, h.Node), true
			}
		}
		if len(nodes) > 0 {
			ctx, cancel := context.WithDeadline(r.Context(), i.now.Add(maxFileWait))
			defer cancel()
			if answers, err = i.CheckFiles(ctx, i.db, i.env, i.app, nodes, i.File.Path, strings.ToLower(strings.TrimPrefix(i.File.Digest, "sha256:"))); err != nil {
				return err
			}
			if hosts, err = i.resolve(r); err != nil {
				return err
			}
		}
	}
	items := make([]NodeInspectionFinding, len(hosts))
	for j, h := range hosts {
		items[j] = h.NodeInspectionFinding
		items[j].Status, items[j].FileStatus = h.status, "unchecked"
		if h.status == "ok" && asked[h.Node] {
			answer, answered := answers[h.Node]
			items[j].FileStatus, items[j].Reason = conclusion(answer, answered)
		}
	}
	out["items"], out["total"] = items, len(items)
	return nil
}

func conclusion(answer agentproto.ServiceCheckResult, answered bool) (status, reason string) {
	switch {
	case !answered:
		return "unchecked", "节点没有在时限内完成核对，请稍后复查"
	case answer.FileState != "":
		return answer.FileState, ""
	case answer.Message == "":
		return "unchecked", "节点没有给出核对结论，请复查"
	default:
		return "unchecked", answer.Message
	}
}
