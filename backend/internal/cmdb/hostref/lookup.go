package hostref

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"hiops/internal/store"

	"github.com/lib/pq"
)

// Match 对应第一个非空引用。派发时必须在锁内再核对节点身份。
type Match struct {
	Ref, ID, Name, Address, NodeID string
	Retired, Disabled, Ambiguous   bool
}

// Lookup 在同一个环境快照中查节点和台账。节点优先，再按编号、名称、地址
// 排序。已退役的编号不能被同名新机取代，并列的在用目标交给调用方提示。
func Lookup(ctx context.Context, db store.Queryer, envID string, hosts []string) ([]Match, error) {
	refs := make([]string, 0, len(hosts))
	for _, v := range hosts {
		if ref := strings.TrimSpace(v); ref != "" {
			refs = append(refs, ref)
		}
	}
	if len(refs) == 0 {
		return nil, nil
	}
	if strings.TrimSpace(envID) == "" {
		return nil, errors.New("请指定目标主机所在环境")
	}
	return store.Rows(ctx, db, func(row *sql.Rows, m *Match) error {
		return row.Scan(&m.Ref, &m.ID, &m.Name, &m.Address, &m.NodeID, &m.Retired, &m.Disabled, &m.Ambiguous)
	}, `WITH wanted AS (
 SELECT ref,min(ord) ord FROM unnest($1::text[]) WITH ORDINALITY AS w(ref,ord) GROUP BY ref
 ), candidates AS (
 SELECT k.ref,k.priority,0 AS source,n.id,n.name,n.address,n.id AS node,
 `+NodeRetired("n")+` AS retired,n.disabled_at IS NOT NULL AS disabled
 FROM node_agents n CROSS JOIN LATERAL (VALUES(n.id,0),(n.name,1),(n.address,2)) k(ref,priority)
 WHERE n.environment_id=$2 AND (n.id=ANY($1) OR n.name=ANY($1) OR n.address=ANY($1))
 UNION ALL
 SELECT k.ref,k.priority,1,h.id,h.name,h.address,n.id,h.lifecycle='retired',n.disabled_at IS NOT NULL
 FROM cmdb_hosts h LEFT JOIN node_agents n ON n.environment_id=$2 AND n.host_asset_id<>'' AND n.host_asset_id=h.id AND n.retired_at IS NULL
 CROSS JOIN LATERAL (VALUES(h.id,0),(h.name,1),(h.address,2)) k(ref,priority)
 WHERE h.environment_id=$2 AND h.deleted_at IS NULL AND (h.id=ANY($1) OR h.name=ANY($1) OR h.address=ANY($1))
 )
 SELECT DISTINCT ON (w.ord) w.ref,coalesce(c.id,''),coalesce(c.name,''),coalesce(c.address,''),coalesce(c.node,''),
 coalesce(c.retired,false),coalesce(c.disabled,false),
 count(*) OVER(PARTITION BY w.ord,c.source,c.priority,c.retired,c.disabled)>1
 FROM wanted w LEFT JOIN candidates c ON c.ref=w.ref
 ORDER BY w.ord,c.source,c.priority,c.retired,c.disabled,c.id`, pq.Array(refs), envID)
}
