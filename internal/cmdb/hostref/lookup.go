package hostref

import (
	"context"
	"database/sql"
	"strings"

	"github.com/lib/pq"
)

// Querier 可以是控制库、环境库或调用方的事务。
type Querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Match 对应一个去空格后的输入。ID 为空表示没找到。NodeID 是已知的接入绑定，
// 派发时仍须在锁内核对。只查归属时可以接受同名，派发时必须拒绝歧义。
type Match struct {
	Ref, ID, Name, Address, NodeID string
	Retired, Disabled, Ambiguous   bool
	priority                       int
}

// 每个来源先认编号，再认名称，最后认地址或别名。编号即使已退役也不能被
// 同名新机覆盖。同一优先级下在用节点优先，保留并列候选以便检查歧义。
var lookupNodes = `SELECT m.ref,m.priority,n.id,n.name,coalesce(n.address,''),n.id,
 ` + NodeRetired("n") + ` AS retired,n.disabled_at IS NOT NULL AS disabled
 FROM node_agents n CROSS JOIN LATERAL (VALUES (n.id,0),(n.name,1),(n.address,2)) m(ref,priority)
 JOIN unnest($1::text[]) AS wanted(ref) ON wanted.ref=m.ref
 WHERE n.project_id=$2 AND (n.id=ANY($1) OR n.name=ANY($1) OR n.address=ANY($1))
 ORDER BY m.ref,m.priority,retired,disabled,n.id`

const lookupInventory = `SELECT m.ref,m.priority,a.id,a.name,
 coalesce(nullif(a.attrs->>'ip',''),a.attrs->>'address',''),coalesce(a.node_id,''),a.retired_at IS NOT NULL AS retired,false
 FROM cmdb_inventory_assets a CROSS JOIN LATERAL (VALUES (a.id,0),(a.name,1),(a.external_key,2),
 (a.node_id,2),(a.attrs->>'ip',2),(a.attrs->>'address',2)) m(ref,priority)
 JOIN unnest($1::text[]) AS wanted(ref) ON wanted.ref=m.ref
 WHERE a.project_id=$2
 ORDER BY m.ref,m.priority,retired,a.id`

var lookupCMDB = `SELECT m.ref,m.priority,h.id,coalesce(h.payload->>'host_name',''),coalesce(h.payload->>'host_innerip',''),
 coalesce(h.payload->>'go_node_id',''),` + Retired("h") + ` AS retired,false
 FROM cmdb_instances h CROSS JOIN LATERAL (VALUES (h.id,0),(h.payload->>'host_name',1),(h.payload->>'host_innerip',2)) m(ref,priority)
 JOIN unnest($1::text[]) AS wanted(ref) ON wanted.ref=m.ref
 WHERE h.kind='cmdb_host_t'
 ORDER BY m.ref,m.priority,retired,h.id`

func lookupSource(ctx context.Context, q Querier, found map[string]Match, refs []string, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, append([]any{pq.StringArray(refs)}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var m Match
		if err := rows.Scan(&m.Ref, &m.priority, &m.ID, &m.Name, &m.Address, &m.NodeID, &m.Retired, &m.Disabled); err != nil {
			return nil, err
		}
		first, ok := found[m.Ref]
		if !ok {
			found[m.Ref] = m
		} else if first.priority == m.priority && first.Retired == m.Retired && first.Disabled == m.Disabled && first.ID != m.ID {
			first.Ambiguous = true
			found[m.Ref] = first
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var missing []string
	for _, ref := range refs {
		if _, ok := found[ref]; !ok {
			missing = append(missing, ref)
		}
	}
	return missing, nil
}

// Lookup 按输入顺序返回去重后的非空引用。只将没找到的引用交给下一来源，
// 已退役或停用的节点不能借另一份在用台账通过。envDB 必须指向该环境的 CMDB，
// 未提供时只查控制库里的节点与资产。
func Lookup(ctx context.Context, q Querier, envID string, hosts []string, envDB Querier) ([]Match, error) {
	refs := make([]string, 0, len(hosts))
	seen := make(map[string]bool, len(hosts))
	for _, raw := range hosts {
		if ref := strings.TrimSpace(raw); ref != "" && !seen[ref] {
			refs = append(refs, ref)
			seen[ref] = true
		}
	}
	if len(refs) == 0 {
		return nil, nil
	}
	found := make(map[string]Match, len(refs))
	missing, err := lookupSource(ctx, q, found, refs, lookupNodes, envID)
	if err != nil {
		return nil, err
	}
	if len(missing) > 0 {
		missing, err = lookupSource(ctx, q, found, missing, lookupInventory, envID)
		if err != nil {
			return nil, err
		}
	}
	if len(missing) > 0 && envDB != nil {
		var hasTable bool
		if err := envDB.QueryRowContext(ctx, `SELECT to_regclass('cmdb_instances') IS NOT NULL`).Scan(&hasTable); err != nil {
			return nil, err
		}
		if hasTable {
			if _, err := lookupSource(ctx, envDB, found, missing, lookupCMDB); err != nil {
				return nil, err
			}
		}
	}
	out := make([]Match, len(refs))
	for i, ref := range refs {
		out[i] = found[ref]
		out[i].Ref = ref
	}
	return out, nil
}
