package region

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/lib/pq"

	"hiops/internal/store"
)

// Placement 是主机的归属。人工选定的区域和业务节点不受归类规则影响。
type Placement struct {
	RegionID       string `json:"regionId,omitempty" label:"区域编号"`
	SecurityZoneID string `json:"securityZoneId,omitempty" label:"安全域编号"`
	LocationManual bool   `json:"locationManual" label:"区域是人工定的" desc:"人工定的区域和安全域，区域规则不再改"`
	TopologyNodeID string `json:"topologyNodeId,omitempty" label:"业务节点编号"`
	TopologyManual bool   `json:"topologyManual" label:"业务节点是人工定的" desc:"人工定的业务节点，区域规则不再改"`
}

type member struct {
	id, address string
	subject     subject
	at          Placement
	ruleID      string
}

// moved 是规则让一台主机换了归属。
type moved struct {
	member
	rule *RegionRule
	to   Placement
}

type outcome struct {
	total, matched int
	moved          []moved
}

// Resolve 用同一套匹配顺序计算单台主机的归属。区域不变时，规则未指定安全域就保留原值。
func (p Placement) Resolve(rules []RegionRule, name string, addresses []string, labels map[string]string) (Placement, *RegionRule) {
	r := match(rules, subject{name: name, addresses: addresses, labels: labels})
	if r == nil {
		return p, nil
	}
	if r.RegionID != "" && !p.LocationManual {
		if p.RegionID != r.RegionID {
			p.SecurityZoneID = ""
		}
		p.RegionID = r.RegionID
		if r.SecurityZoneID != "" {
			p.SecurityZoneID = r.SecurityZoneID
		}
	}
	if r.TopologyNodeID != "" && !p.TopologyManual {
		p.TopologyNodeID = r.TopologyNodeID
	}
	return p, r
}

// Apply 按规则给主机归类并保存：登记主机、改名、改标签、清空归属、节点上报了新内容以后调用。
// 没有命中规则的主机不动。
func Apply(ctx context.Context, tx *sql.Tx, env string, hosts ...string) error {
	if len(hosts) == 0 {
		return nil
	}
	out, err := classify(ctx, tx, env, hosts)
	if err != nil {
		return err
	}
	return out.apply(ctx, tx)
}

// classify 只计算并锁住主机，确认预览后才能按同一批结果写入。hosts 为 nil 表示手工重新归类全部主机。
func classify(ctx context.Context, tx *sql.Tx, env string, hosts []string) (out outcome, err error) {
	rules, err := Rules(ctx, tx, true)
	if err != nil || hosts != nil && len(rules) == 0 {
		return out, err
	}
	members, err := store.Rows(ctx, tx, func(row *sql.Rows, m *member) error {
		var labels, seen []byte
		if err := row.Scan(&m.id, &m.subject.name, &m.address, &labels, &seen, &m.at.RegionID, &m.at.SecurityZoneID, &m.at.LocationManual,
			&m.at.TopologyNodeID, &m.at.TopologyManual, &m.ruleID); err != nil {
			return err
		}
		if err := json.Unmarshal(seen, &m.subject.addresses); err != nil {
			return err
		}
		m.subject.addresses = append(m.subject.addresses, m.address)
		return json.Unmarshal(labels, &m.subject.labels)
	}, `SELECT h.id,h.name,h.address,h.labels,coalesce((SELECT jsonb_path_query_array(p.interfaces,'$[*].addresses[*]')
  FROM node_agents n JOIN node_reports p ON p.node_id=n.id WHERE n.environment_id=$1 AND n.host_asset_id=h.id AND n.retired_at IS NULL),'[]'),
 coalesce(h.region_id,''),coalesce(h.zone_id,''),h.location_manual,coalesce(h.topology_node_id,''),h.topology_manual,coalesce(h.rule_id,'')
 FROM cmdb_hosts h WHERE h.lifecycle<>'retired' AND h.deleted_at IS NULL AND ($2::text[] IS NULL OR h.id=ANY($2)) ORDER BY h.id FOR UPDATE OF h`, env, pq.Array(hosts))
	if err != nil {
		return out, err
	}
	out.total = len(members)
	for _, m := range members {
		to, rule := m.at.Resolve(rules, m.subject.name, m.subject.addresses, m.subject.labels)
		if rule == nil {
			continue
		}
		out.matched++
		if to != m.at || hosts != nil && rule.ID != m.ruleID {
			out.moved = append(out.moved, moved{m, rule, to})
		}
	}
	return out, nil
}

func (out outcome) apply(ctx context.Context, tx *sql.Tx) error {
	if len(out.moved) == 0 {
		return nil
	}
	rows := make([][5]string, len(out.moved))
	for i, m := range out.moved {
		rows[i] = [5]string{m.id, m.to.RegionID, m.to.SecurityZoneID, m.to.TopologyNodeID, m.rule.ID}
	}
	data, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE cmdb_hosts AS h
 SET region_id=nullif(v->>1,''), zone_id=nullif(v->>2,''), topology_node_id=nullif(v->>3,''), rule_id=v->>4
 FROM jsonb_array_elements($1) AS v WHERE h.id=v->>0`, data)
	return err
}
