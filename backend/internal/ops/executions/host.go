package executions

// 主机历史只在环境事务内关联。名称和地址必须从未被其他机器使用，包括已删除的机器。
// $1 是环境，$2、$3 是时间区间，$4 是资产编号。
const hostHistorySQL = `RECURSIVE
selected_host AS (
 SELECT name,address FROM cmdb_hosts WHERE environment_id=$1 AND id=$4 AND deleted_at IS NULL
),
alias AS (
 SELECT ref FROM selected_host h,unnest(ARRAY[lower(h.name),lower(h.address)]) ref
 WHERE ref<>'' AND NOT EXISTS (
  SELECT 1 FROM cmdb_hosts b WHERE b.environment_id=$1 AND b.id<>$4 AND ref IN (lower(b.name),lower(b.address)))
),
node AS (
 SELECT id FROM node_agents WHERE environment_id=$1 AND host_asset_id=$4
),
job AS (
 SELECT j.environment_id,j.id,j.run_id,j.name,j.kind,j.status,j.requester,j.fingerprint,j.started_at,j.finished_at
 FROM ops_jobs j WHERE j.environment_id=$1 AND j.id IN (
   SELECT b.job FROM ops_job_targets b WHERE b.environment_id=$1 AND b.node_id IN (SELECT id FROM node)
 )
),
run(id) AS (
  SELECT run_id FROM job WHERE run_id IS NOT NULL
  UNION ALL
  SELECT run_id FROM exec_targets WHERE target_kind='host' AND (target_key=$4 OR target_key IN (SELECT id FROM node))
  UNION ALL
  SELECT t.run_id FROM exec_targets t WHERE t.target_kind='host' AND t.target_key<>$4 AND lower(t.target_key) IN (SELECT ref FROM alias)
   AND NOT EXISTS (
    SELECT 1 FROM ops_job_targets b JOIN ops_jobs j ON j.environment_id=b.environment_id AND j.id=b.job
    WHERE j.environment_id=$1 AND j.run_id=t.run_id
     AND (t.id=b.id OR t.external_ref='basic:'||$1||':'||b.id
      OR lower(t.target_key) IN (lower(b.node_name),lower(b.address)))
   )
 UNION
 SELECT r.parent_run_id FROM exec_runs r JOIN run USING(id) WHERE r.parent_run_id<>'' AND r.environment_id=$1
), `
