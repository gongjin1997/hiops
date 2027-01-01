package hostref

import (
	"context"
	"database/sql"
)

// 节点维护的查询、结算和占用判断共用截止时刻。表别名为 i。
const ProvisionDeadline = `CASE i.status WHEN 'queued' THEN i.created_at+interval '15 minutes' WHEN 'leased' THEN i.lease_until END`
const ProvisionOverdue = ProvisionDeadline + `<statement_timestamp()`

// PendingWork 返回阻止停用、退役、删除或重新接入的任务类型。调用方先锁环境和节点，
// 再在该环境的作用域里查，才能看到等锁期间提交的作业。
// 服务动作、安装和互通检查在节点下次轮询时才写回过期状态，节点不再上线也要能解除占用。
func PendingWork(ctx context.Context, tx *sql.Tx, env, node string) (string, error) {
	var kind string
	err := tx.QueryRowContext(ctx, `SELECT CASE
 WHEN EXISTS (SELECT 1 FROM release_tasks t JOIN release_records r ON r.id=t.release_id
  WHERE r.environment_id=$1 AND t.node_id=$2 AND t.status IN ('queued','running')) THEN '发布任务'
 WHEN EXISTS (SELECT 1 FROM node_service_operations WHERE environment_id=$1 AND node_id=$2
  AND ((status='queued' AND created_at>=statement_timestamp()-interval '5 minutes')
   OR (status='leased' AND (lease_until IS NULL OR lease_until>=statement_timestamp())))) THEN '服务操作'
 WHEN EXISTS (SELECT 1 FROM node_agent_installs i WHERE i.environment_id=$1 AND i.node_id=$2
  AND i.status IN ('queued','leased') AND (`+ProvisionOverdue+`) IS NOT TRUE) THEN '节点维护'
 WHEN EXISTS (SELECT 1 FROM node_peer_probes WHERE environment_id=$1 AND (source_node=$2 OR target_node=$2)
  AND ((status='queued' AND created_at>=statement_timestamp()-interval '30 seconds')
   OR (status='leased' AND (lease_until IS NULL OR lease_until>=statement_timestamp())))) THEN '节点互通检查'
 WHEN EXISTS (SELECT 1 FROM ops_job_targets WHERE environment_id=$1 AND status IN ('queued','running') AND node_id=$2) THEN '运维作业'
 ELSE '' END`, env, node).Scan(&kind)
	return kind, err
}
