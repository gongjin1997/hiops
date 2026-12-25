package collect

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/region"

	"github.com/lib/pq"
)

type assetScanTarget struct {
	host     catalog.Doc
	node     string
	snapshot agentproto.InventorySnapshot
}

func assetScanTargets(ctx context.Context, tx *sql.Tx, project, app string, names []string) ([]assetScanTarget, error) {
	if project == "" {
		return nil, catalog.Invalid("缺少当前环境")
	}
	rows, err := tx.QueryContext(ctx, `SELECT h.payload,n.id,i.payload->'snapshot'
 FROM cmdb_instances h JOIN cmdb_instances i ON i.kind=$1 AND i.payload->>'appid'=$2
 JOIN node_agents n ON n.id=i.id AND n.project_id=$3 AND n.disabled_at IS NULL
 WHERE h.kind=$4 AND h.payload->>'appid'=$2
   AND (coalesce(cardinality($5::text[]),0)=0 OR h.payload->>'host_name'=ANY($5::text[]))
   AND n.name=h.payload->>'host_name' AND n.address=h.payload->>'host_innerip'
   AND NOT EXISTS (SELECT 1 FROM node_agents other WHERE other.id<>n.id AND other.project_id=n.project_id
        AND other.disabled_at IS NULL AND other.retired_at IS NULL AND other.name=n.name AND other.address=n.address)
   AND i.payload->>'registeredName'=n.name AND coalesce(i.payload->>'registeredAddress','')=coalesce(n.address,'')
   AND (i.payload->>'observedAt')::timestamptz >= now() - interval '5 minutes'
 ORDER BY h.id,n.id LIMIT 10001 FOR SHARE OF n`, NodeInventoryKind, app, project, catalog.HostKind, pq.Array(names))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var targets []assetScanTarget
	var previous string
	for rows.Next() {
		var host, inventory []byte
		var node string
		if err := rows.Scan(&host, &node, &inventory); err != nil {
			return nil, err
		}
		var destination catalog.Doc
		if err := json.Unmarshal(host, &destination); err != nil {
			return nil, err
		}
		if destination.Str("id") == previous {
			return nil, catalog.Invalid("主机匹配到多个已登记节点")
		}
		previous = destination.Str("id")
		var snapshot agentproto.InventorySnapshot
		if err := json.Unmarshal(inventory, &snapshot); err != nil {
			return nil, err
		}
		targets = append(targets, assetScanTarget{destination, node, snapshot})
	}
	if len(targets) > 10000 {
		return nil, catalog.Invalid("单次资产复扫的目标过多")
	}
	return targets, rows.Err()
}

func applyHostSnapshot(ctx context.Context, tx *sql.Tx, project string, target assetScanTarget, actor string) error {
	host := target.host
	now := time.Now().UTC()
	host["status"], host["agent"], host["agent_status"] = true, true, "true"
	catalog.MergeCollectedHostFields(host, collectedHostFieldsFromSnapshot(target.snapshot), now)
	if _, err := region.ApplyTo(ctx, tx, project, host, now); err != nil {
		return err
	}
	catalog.AssetChanges(host, actor, false)
	return catalog.Persist(ctx, tx, catalog.HostKind, host, true)
}

// refreshAssetHosts writes only observations available for the named hosts.
func RefreshAssetHosts(ctx context.Context, tx *sql.Tx, project, app, actor string, names []string) (int, error) {
	targets, err := assetScanTargets(ctx, tx, project, app, names)
	if err != nil {
		return 0, err
	}
	for _, target := range targets {
		if err := applyHostSnapshot(ctx, tx, project, target, actor); err != nil {
			return 0, err
		}
	}
	return len(targets), nil
}
