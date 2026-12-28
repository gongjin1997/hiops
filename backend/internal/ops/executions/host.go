package executions

import (
	"context"
	"database/sql"
	"errors"
)

// hostRuns returns source-qualified record IDs. Native jobs, releases, stacks
// and execution runs have independent ID spaces, even in one environment.
func (s TrendService) hostRuns(ctx context.Context, tx *sql.Tx, env, asset string) (map[recordRef]bool, bool, error) {
	ids := map[recordRef]bool{}
	err := s.InEnvironment(ctx, tx, env, func() error {
		var name, address string
		if err := tx.QueryRowContext(ctx, `SELECT name,address FROM cmdb_hosts WHERE id=$1 AND deleted_at IS NULL`, asset).Scan(&name, &address); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, hostHistorySQL, env, asset, name, address)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ref recordRef
			if err = rows.Scan(&ref.kind, &ref.id); err != nil {
				return err
			}
			ids[ref] = true
		}
		return rows.Err()
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return ids, true, nil
}

// Link work to the exact node that ran it. Steps which target a name or
// address are only attributed when no other machine has used that alias.
const hostHistorySQL = `WITH RECURSIVE
other AS (
 SELECT lower(name) AS name,address FROM cmdb_hosts WHERE id<>$2
),
alias AS (
 SELECT ref FROM unnest(ARRAY[lower($3),lower($4)]) ref
 WHERE ref<>'' AND NOT EXISTS (SELECT 1 FROM other WHERE ref=name OR ref=lower(address))
),
node AS (
 SELECT id FROM node_agents WHERE environment_id=$1 AND host_asset_id=$2
),
job AS (
 SELECT j.job_oid,j.created_by,j.four_name FROM ops_jobs j WHERE j.job_oid IN (
   SELECT b.job FROM ops_basic_targets b WHERE b.node_id IN (SELECT id FROM node)
   UNION ALL
   SELECT t.job_oid FROM ops_tasks t JOIN ops_task_hosts h ON h.task_oid=t.id
   WHERE lower(h.host_name) IN (SELECT ref FROM alias)
   AND NOT EXISTS (SELECT 1 FROM ops_basic_targets b WHERE b.task=t.id AND b.node_id IS NOT NULL)
 )
),
run AS (
 SELECT r.id,r.parent_run_id FROM exec_runs r WHERE r.environment_id=$1 AND (
  r.id IN (SELECT four_name FROM job WHERE created_by='execution-kernel')
  OR r.id IN (
   SELECT t.run_id FROM exec_targets t WHERE t.target_kind='host' AND (
    t.target_key=$2 OR t.target_key IN (SELECT id FROM node)
    OR (lower(t.target_key) IN (SELECT ref FROM alias)
      AND NOT EXISTS (
       SELECT 1 FROM ops_basic_targets b JOIN ops_jobs j ON j.job_oid=b.job
       WHERE j.created_by='execution-kernel' AND j.four_name=t.run_id AND b.node_id IS NOT NULL
        AND (t.id=b.id OR t.external_ref='basic:'||$1||':'||b.id
         OR lower(t.target_key) IN (lower(b.node_name),lower(b.address)))
      ))
   )
  )
 )
 UNION SELECT p.id,p.parent_run_id FROM exec_runs p JOIN run ON run.parent_run_id=p.id WHERE p.environment_id=$1
)
SELECT 'ops_job',job_oid FROM job WHERE created_by IS DISTINCT FROM 'execution-kernel'
UNION ALL SELECT 'kernel',id FROM run
UNION ALL SELECT 'deploy_stack',id FROM deploy_stacks WHERE execution_run_id IN (SELECT id FROM run)
UNION ALL SELECT 'release',r.id FROM release_records r WHERE r.environment_id=$1 AND (
 EXISTS (SELECT 1 FROM release_tasks t WHERE t.release_id=r.id AND t.node_id IN (SELECT id FROM node))
 OR (r.execution_run_id IN (SELECT id FROM run) AND NOT EXISTS (SELECT 1 FROM release_tasks t WHERE t.release_id=r.id))
)`
