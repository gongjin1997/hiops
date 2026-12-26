package hostref

import (
	"context"
	"database/sql"

	"github.com/lib/pq"
)

// PendingWork 返回阻止停用、退役、删除或重新接入的任务类型。调用方先锁环境和节点，
// 再在该环境的作用域里查，才能看到等锁期间提交的作业。只有主机操作需要按名称兼查旧作业。
// 服务动作、安装和互通检查在节点下次轮询时才写回过期状态，节点不再上线也要能解除占用。
func PendingWork(ctx context.Context, tx *sql.Tx, env string, nodes []string, name, address string) (string, error) {
	var kind string
	var hasOps bool
	err := tx.QueryRowContext(ctx, `SELECT CASE
 WHEN EXISTS (SELECT 1 FROM release_tasks t JOIN release_records r ON r.id=t.release_id
  WHERE r.project_id=$1 AND t.node_id=ANY($2) AND t.status IN ('queued','running')) THEN '发布任务'
 WHEN EXISTS (SELECT 1 FROM node_service_operations WHERE project_id=$1 AND node_id=ANY($2)
  AND ((status='queued' AND created_at>=statement_timestamp()-interval '5 minutes')
   OR (status='leased' AND (lease_until IS NULL OR lease_until>=statement_timestamp())))) THEN '服务操作'
 WHEN EXISTS (SELECT 1 FROM node_agent_installs WHERE project_id=$1 AND node_id=ANY($2)
  AND ((status='queued' AND created_at>=statement_timestamp()-interval '15 minutes')
   OR (status='leased' AND (lease_until IS NULL OR lease_until>=statement_timestamp())))) THEN '节点维护'
 WHEN EXISTS (SELECT 1 FROM node_peer_probes WHERE project_id=$1 AND (source_node=ANY($2) OR target_node=ANY($2))
  AND ((status='queued' AND created_at>=statement_timestamp()-interval '30 seconds')
   OR (status='leased' AND (lease_until IS NULL OR lease_until>=statement_timestamp())))) THEN '节点互通检查'
 ELSE '' END, to_regclass('ops_basic_targets') IS NOT NULL`, env, pq.Array(nodes)).Scan(&kind, &hasOps)
	if err != nil || kind != "" || !hasOps {
		return kind, err
	}
	var busy bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM ops_basic_targets t
 WHERE t.status IN ('queued','running') AND (t.node_id=ANY($1) OR
  ($2<>'' AND t.node_name=$2 AND ($3='' OR t.address=$3) AND NOT EXISTS
   (SELECT 1 FROM node_agents n WHERE n.project_id=$4 AND n.id=t.node_id))))`,
		pq.Array(nodes), name, address, env).Scan(&busy)
	if err != nil || !busy {
		return "", err
	}
	return "运维作业", nil
}
