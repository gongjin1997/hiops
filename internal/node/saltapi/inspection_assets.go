package saltapi

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/httpx"
	"hiops/internal/node/salt"
	"hiops/internal/store"
)

type SaltInspectionFinding struct {
	Asset      string `json:"assetId" label:"资产编号" required:"true"`
	Name       string `json:"hostName" label:"主机名" required:"true"`
	IP         string `json:"hostIp" label:"主机地址" required:"true"`
	Channel    string `json:"channel" label:"执行通道" required:"true"`
	Master     int64  `json:"masterId,omitempty" label:"主控编号"`
	MasterIP   string `json:"masterIp,omitempty" label:"主控地址"`
	Minion     string `json:"minionId,omitempty" label:"Minion标识"`
	Node       string `json:"nodeId,omitempty" label:"节点编号"`
	Binding    string `json:"binding,omitempty" label:"归属标记"`
	Blocked    string `json:"blockedReason,omitempty" label:"不可用原因"`
	Status     string `json:"status,omitempty" label:"登记与应答"`
	FileStatus string `json:"fileStatus,omitempty" label:"文件核对"`
	Reason     string `json:"reason,omitempty" label:"未核对原因"`
}
type host struct {
	SaltInspectionFinding
	target       salt.SaltTarget
	agentStatus  string
	v1           bool
	path, digest string
}
type assetCursor struct{ ID, Check string }

func (i inspection) cursor(id string) string {
	m := ""
	if i.MasterID != nil {
		m = strconv.FormatInt(*i.MasterID, 10)
	}
	return httpx.EncodeCursor(assetCursor{id, store.TokenDigest(strings.Join([]string{i.key, "assets", i.Channel, m, id}, "\x00"))})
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
	hosts, total, err := i.assets(ctx, c.ID, limit+1, nil)
	if err != nil {
		return err
	}
	if len(hosts) > limit {
		out["nextCursor"] = i.cursor(hosts[limit-1].Asset)
		hosts = hosts[:limit]
	}
	items := make([]SaltInspectionFinding, len(hosts))
	for j, h := range hosts {
		items[j] = h.SaltInspectionFinding
	}
	out["items"], out["total"] = items, total
	return nil
}

// Do not use the display-oriented /hosts association. Retain an invalid
// binding as a blocked Salt candidate, never as an unbound Agent host.
const assetScope = ` FROM cmdb_instances h
 LEFT JOIN node_salt_minion_bindings b ON b.app_id=$1 AND b.asset_id=h.id
 LEFT JOIN node_salt_masters m ON m.id=b.master_id
 WHERE h.kind='cmdb_host_t' AND h.payload->>'appid'=$1
 AND coalesce(h.payload->>'lifecycle_status','')<>'retired' AND coalesce(h.payload->>'retired_at','')=''
 AND ($2='' OR ($2='agent' AND b.asset_id IS NULL) OR ($2='salt' AND b.master_id=$3))`

func (i inspection) assets(ctx context.Context, after string, limit int, ids []string) ([]*host, int, error) {
	tx, err := i.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	var total int
	if ids == nil {
		if err = tx.QueryRowContext(ctx, "SELECT count(*)"+assetScope, i.app, i.Channel, i.MasterID).Scan(&total); err != nil {
			return nil, 0, err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT h.id,coalesce(h.payload->>'host_name',''),coalesce(h.payload->>'host_innerip',''),
 coalesce(h.payload->>'go_node_id',''),b.asset_id IS NOT NULL,
 coalesce(b.master_id,0),coalesce(b.minion_id,''),coalesce(b.grant_id::text,''),coalesce(m.revision,0),
 coalesce(m.endpoint,''),coalesce(host(m.address),''),coalesce(m.username,''),coalesce(m.properties->>'authmodule','pam'),
 coalesce(m.properties->>'source'='api_v1',false),CASE WHEN $6::text[] IS NOT NULL THEN m.secret END,
 coalesce(b.host_name=h.payload->>'host_name' AND b.host_ip=h.payload->>'host_innerip' AND
 m.id::text=ANY(regexp_split_to_array(btrim(coalesce(h.payload->>'pip','')),'\s*,\s*')),false),
 NOT EXISTS(SELECT 1 FROM cmdb_instances x WHERE x.kind=h.kind AND x.id<>h.id AND x.payload->>'appid'=$1 AND
 (CASE WHEN b.asset_id IS NOT NULL THEN lower(x.payload->>'host_name')=lower(b.host_name) OR x.payload->>'host_innerip'=b.host_ip
 ELSE coalesce(h.payload->>'go_node_id','')<>'' AND x.payload->>'go_node_id'=h.payload->>'go_node_id' END))
 `+assetScope+` AND h.id>$4 AND ($6::text[] IS NULL OR h.id=ANY($6::text[])) ORDER BY h.id LIMIT $5`,
		i.app, i.Channel, i.MasterID, after, limit, pq.Array(ids))
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	hosts := []*host{}
	var agents []*host
	for rows.Next() {
		h := &host{}
		var bound, current, unique bool
		var grant, ep, user, module string
		var revision int64
		var sealed []byte
		if err = rows.Scan(&h.Asset, &h.Name, &h.IP, &h.Node, &bound, &h.Master, &h.Minion, &grant, &revision, &ep, &h.MasterIP, &user, &module, &h.v1, &sealed, &current, &unique); err != nil {
			return nil, 0, err
		}
		hosts = append(hosts, h)
		if bound {
			h.Channel, h.Node = "salt", ""
			h.target = salt.SaltTarget{AssetID: h.Asset, Name: h.Name, IP: h.IP, Minion: h.Minion, Grant: grant, Master: salt.NewSaltMaster(h.Master, revision, ep, h.MasterIP, user, module, sealed)}
			if !unique || !current || !h.target.Inspectable() {
				h.Blocked = "Salt 归属未确认，请复核主控与绑定"
				h.Minion, h.MasterIP = "", ""
			} else {
				h.Binding = i.binding(h, grant, strconv.FormatInt(revision, 10), ep, user, module, strconv.FormatBool(h.v1))
			}
		} else {
			h.Channel = "agent"
			if !unique {
				h.Blocked = "节点归属有冲突，请核对资产关联"
				h.Node = ""
			} else {
				agents = append(agents, h)
			}
		}
	}
	if err = rows.Err(); err != nil {
		return nil, 0, err
	}
	if err = tx.Commit(); err != nil {
		return nil, 0, err
	}
	if len(agents) > 0 {
		err = i.agents(ctx, agents)
	}
	return hosts, total, err
}
func (i inspection) binding(h *host, extra ...string) string {
	return store.TokenDigest(strings.Join(append([]string{i.key, httpx.EncodeCursor(h.SaltInspectionFinding)}, extra...), "\x00"))
}

// Either stored ID can prove an association. Neither names nor addresses can
// establish one, and a contrary ID or retired registration disqualifies it.
func (i inspection) agents(ctx context.Context, hosts []*host) error {
	assets, nodes := []string{}, []string{}
	for _, h := range hosts {
		assets = append(assets, h.Asset)
		nodes = append(nodes, h.Node)
	}
	// A heartbeat may advance while the mixed batch waits for Salt. Compare it
	// to the control DB read that observed it, not the start of the inspection.
	rows, err := i.ControlDB.QueryContext(ctx, `SELECT statement_timestamp(),a.asset,a.node,n.id,n.host_asset_id,n.last_seen,n.disabled_at,
 n.retired_at IS NOT NULL OR EXISTS(SELECT 1 FROM cmdb_inventory_assets x WHERE x.project_id=$1 AND x.node_id=n.id AND x.retired_at IS NOT NULL)
 FROM unnest($2::text[],$3::text[]) a(asset,node)
 JOIN node_agents n ON n.project_id=$1 AND ((a.node<>'' AND n.id=a.node) OR n.host_asset_id=a.asset)`, i.env, pq.Array(assets), pq.Array(nodes))
	if err != nil {
		return err
	}
	defer rows.Close()
	type agent struct {
		id, status string
		conflict   bool
	}
	byAsset := map[string]agent{}
	for rows.Next() {
		var asset, node, id, linked string
		var observed time.Time
		var seen, disabled sql.NullTime
		var retired bool
		if err = rows.Scan(&observed, &asset, &node, &id, &linked, &seen, &disabled, &retired); err != nil {
			return err
		}
		_, duplicate := byAsset[asset]
		v := agent{id: id, status: "timeout", conflict: duplicate || node != "" && node != id || linked != "" && asset != linked || retired}
		if disabled.Valid {
			v.status = "rejected"
		} else if recent(observed, seen) {
			v.status = "ok"
		}
		byAsset[asset] = v
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, h := range hosts {
		v, exists := byAsset[h.Asset]
		if v.conflict || !exists && h.Node != "" {
			h.Blocked = "节点归属未确认，请复核登记与授权"
			h.Node = ""
			continue
		}
		h.Node, h.agentStatus = v.id, v.status
		if !exists {
			h.agentStatus = "unregistered"
		}
		h.Binding = i.binding(h)
	}
	return nil
}
