package region

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/lib/pq"

	"hiops/internal/store"
)

// place 是一台主机的归属。
type place struct{ regionID, zoneID, topologyNodeID string }

// member 是要归类的一台主机。人工定过的归属规则不改。
type member struct {
	id, address                    string
	subject                        subject
	at                             place
	locationManual, topologyManual bool
	ruleID                         string
}

// moved 是规则让一台主机换了归属。
type moved struct {
	member
	rule *RegionRule
	to   place
}

type outcome struct {
	total, matched int
	moved          []moved
}

// target 是按规则算出来的新归属。区域不变时，规则没写安全域就保留原来的。
func (r *RegionRule) target(m member) place {
	to := m.at
	if r.RegionID != "" && !m.locationManual {
		if to.regionID != r.RegionID {
			to.zoneID = ""
		}
		to.regionID = r.RegionID
		if r.SecurityZoneID != "" {
			to.zoneID = r.SecurityZoneID
		}
	}
	if r.TopologyNodeID != "" && !m.topologyManual {
		to.topologyNodeID = r.TopologyNodeID
	}
	return to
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
		if err := row.Scan(&m.id, &m.subject.name, &m.address, &labels, &seen, &m.at.regionID, &m.at.zoneID, &m.locationManual,
			&m.at.topologyNodeID, &m.topologyManual, &m.ruleID); err != nil {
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
		rule := match(rules, m.subject)
		if rule == nil {
			continue
		}
		out.matched++
		to := rule.target(m)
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
		rows[i] = [5]string{m.id, m.to.regionID, m.to.zoneID, m.to.topologyNodeID, m.rule.ID}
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
