package host

import (
	"context"
	"database/sql"

	"github.com/lib/pq"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/hostref"
)

// busyReason 说明主机现在为什么不能退役或删除，空串表示可以。
func busyReason(ctx context.Context, tx *sql.Tx, env string, host catalog.Doc, verb string) (string, error) {
	if exists, err := catalog.TableExists(ctx, tx, "approval_resource_requests"); err != nil {
		return "", err
	} else if exists {
		var busy bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM approval_resource_requests
 WHERE project_id=$1 AND asset_id=ANY($2) AND state IN ('requested','assigned'))`,
			env, pq.Array(assetIDs(host))).Scan(&busy); err != nil {
			return "", err
		}
		if busy {
			return "主机仍有未结或已分配的资源申请，无法" + verb, nil
		}
	}
	nodes, err := hostNodes(ctx, tx, env, host)
	if err != nil {
		return "", err
	}
	kind, err := hostref.PendingWork(ctx, tx, env, nodes, host.Str("host_name"), host.Str("host_innerip"))
	if err != nil || kind == "" {
		return "", err
	}
	return "主机仍有在途" + kind + "，无法" + verb, nil
}

// sameNode 是“这个节点属于这台主机”的条件：主机上记的编号、节点上记的主机，或者名称和地址都对得上。
// 名称和地址会让给新机器，所以节点已经归了别的主机、或者名称正被另一台在用主机用着时，不按名称认。
// $1 环境编号，$2 节点编号，$3 主机编号，$4 主机名，$5 IP。
var sameNode = `project_id=$1 AND (($2<>'' AND node_agents.id=$2) OR host_asset_id=$3 OR ($4<>'' AND name=$4 AND ($5='' OR address=$5)
 AND coalesce(host_asset_id,'')='' AND NOT EXISTS(SELECT 1 FROM cmdb_instances o WHERE o.kind='cmdb_host_t' AND o.id<>$3
  AND (o.payload->>'go_node_id'=node_agents.id OR o.payload->>'host_name'=$4 AND ` + hostref.InUse("o") + `))))`

func nodeArgs(env string, host catalog.Doc) []any {
	return []any{env, host.Str("go_node_id"), host.Str("id"), host.Str("host_name"), host.Str("host_innerip")}
}

func hostNodes(ctx context.Context, tx *sql.Tx, env string, host catalog.Doc) ([]string, error) {
	// 派发会持有 FOR SHARE 直到作业入队提交，先等它完成再查占用。
	rows, err := tx.QueryContext(ctx, `SELECT id FROM node_agents WHERE `+sameNode+` ORDER BY id FOR NO KEY UPDATE`, nodeArgs(env, host)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// setChannelsRetired 让主机的节点跟着退役或恢复，发布、执行和接入马上认；旧台账里的同一台一起改。
// 返回有没有改到节点。
func setChannelsRetired(ctx context.Context, tx *sql.Tx, env string, host catalog.Doc, retired bool) (bool, error) {
	// 退役时在节点上记下主机：名称让给新机器以后，恢复时还找得回来。
	value, stale, extra := "now()", "retired_at IS NULL", `,host_asset_id=coalesce(nullif(host_asset_id,''),$3)`
	if !retired {
		value, stale = "NULL", "retired_at IS NOT NULL"
		// 节点的名称让给过新机器（见接入时的 releaseRetiredNames），现在没人用就还给它。
		extra = `,name=CASE WHEN node_agents.id=heir.id THEN $4 ELSE name END,address=CASE WHEN node_agents.id=heir.id THEN $5 ELSE address END`
	}
	result, err := tx.ExecContext(ctx, `UPDATE node_agents SET retired_at=`+value+extra+` FROM (SELECT (SELECT id FROM node_agents
 WHERE project_id=$1 AND (id=$2 OR host_asset_id=$3) AND $4<>'' AND NOT EXISTS(SELECT 1 FROM node_agents WHERE project_id=$1 AND name=$4)
 ORDER BY id=$2 DESC,retired_at DESC LIMIT 1) AS id) heir WHERE `+stale+` AND `+sameNode, nodeArgs(env, host)...)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE cmdb_inventory_assets SET retired_at=`+value+`,revision=revision+1
 WHERE project_id=$1 AND `+stale+` AND (id=ANY($2) OR ($3<>'' AND node_id=$3))`, env, pq.Array(assetIDs(host)), host.Str("go_node_id"))
	return changed > 0, err
}
