package region

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/lib/pq"

	"hiops/internal/httpx"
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
// 没有命中规则的主机不动。主机登记或编辑已写入修订，独立采集导致归属更新时才需要另加修订。
func Apply(ctx context.Context, tx *sql.Tx, env string, revise bool, hosts ...string) error {
	if len(hosts) == 0 {
		return nil
	}
	out, err := classify(ctx, tx, env, hosts)
	if err != nil {
		return err
	}
	return out.apply(ctx, tx, env, revise)
}

// classify 只计算并锁住主机，确认预览后才能按同一批结果写入。hosts 为 nil 表示手工重新归类全部主机。
func classify(ctx context.Context, tx *sql.Tx, env string, hosts []string) (out outcome, err error) {
	rules, err := Rules(ctx, tx, env, true)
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
 FROM cmdb_hosts h WHERE h.environment_id=$1 AND h.lifecycle<>'retired' AND h.deleted_at IS NULL AND ($2::text[] IS NULL OR h.id=ANY($2)) ORDER BY h.id FOR UPDATE OF h`, env, pq.Array(hosts))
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

func (out outcome) apply(ctx context.Context, tx *sql.Tx, env string, revise bool) error {
	rows := make([]Assignment, len(out.moved))
	for i, m := range out.moved {
		rows[i] = Assignment{ID: m.id, Placement: m.to, RuleID: m.rule.ID}
	}
	return WriteAssignments(ctx, tx, env, rows, revise)
}

// Assignment 保存一台主机的最终归属及其命中的规则。
type Assignment struct {
	Placement
	ID     string `json:"id"`
	RuleID string `json:"ruleId"`
}

// WriteAssignments 在调用方持有的主机行锁内整批更新。任何主机未写入都不能记录成功。
func WriteAssignments(ctx context.Context, tx *sql.Tx, env string, rows []Assignment, revise bool) error {
	if len(rows) == 0 {
		return nil
	}
	data, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	written, err := tx.ExecContext(ctx, `UPDATE cmdb_hosts h SET
 region_id=v."regionId", zone_id=v."securityZoneId", location_manual=v."locationManual",
 topology_node_id=v."topologyNodeId", topology_manual=v."topologyManual",rule_id=coalesce(nullif(v."ruleId",''),h.rule_id),
 revision=h.revision+CASE WHEN $3 THEN 1 ELSE 0 END, updated_at=CASE WHEN $3 THEN now() ELSE h.updated_at END
 FROM jsonb_to_recordset($2) AS v(id text,"regionId" text,"securityZoneId" text,"locationManual" boolean,
 "topologyNodeId" text,"topologyManual" boolean,"ruleId" text)
 WHERE h.environment_id=$1 AND h.id=v.id`, env, data, revise)
	if err != nil {
		return err
	}
	if n, err := written.RowsAffected(); err != nil {
		return err
	} else if n != int64(len(rows)) {
		return httpx.ReleaseConflict("主机归属未全部写入，请刷新后重试")
	}
	return nil
}
