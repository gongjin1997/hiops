package executions

import (
	"context"
	"database/sql"
	"errors"

	"github.com/lib/pq"
)

// hostRuns 找出在一台主机上执行过的记录编号，found 为假表示环境里没有这台主机。
//
// 列表里的“对象”写的是应用或作业组，看不出是哪台主机，所以要从执行目标反查：
// 作业和内核按主机名或地址记目标，发布按节点记。名称给新机器再用以后，按名称记的旧记录两台都会列出来。
func (s TrendService) hostRuns(ctx context.Context, tx *sql.Tx, env, asset string) (ids map[string]bool, found bool, err error) {
	ids = map[string]bool{}
	var name, address string
	var jobs []string
	err = s.InEnvironment(ctx, tx, env, func() error {
		err := tx.QueryRowContext(ctx, `SELECT coalesce(payload->>'host_name',''),coalesce(payload->>'host_innerip','')
 FROM cmdb_instances WHERE kind='cmdb_host_t' AND id=$1`, asset).Scan(&name, &address)
		if err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT coalesce(array_agg(DISTINCT t.job_oid),'{}') FROM ops_tasks t
 JOIN ops_task_hosts h ON h.task_oid=t.id WHERE h.host_name IN ($1,$2) AND h.host_name<>''`, name, address).Scan(pq.Array(&jobs))
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	for _, id := range jobs {
		ids[id] = true
	}
	// 目标在子执行里时，列表显示的是上层那条，一起算上
	rows, err := tx.QueryContext(ctx, `WITH RECURSIVE node AS (
 SELECT id FROM node_agents WHERE environment_id=$1 AND (host_asset_id=$2 OR (name=$3 AND address=$4))),
run AS (
 SELECT r.id,r.parent_run_id FROM exec_runs r WHERE r.environment_id=$1 AND EXISTS(SELECT 1 FROM exec_targets t WHERE t.run_id=r.id
  AND (lower(t.target_key) IN (lower($3),lower($4),lower($2)) OR t.target_key IN (SELECT id FROM node)) AND t.target_key<>'')
 UNION SELECT p.id,p.parent_run_id FROM exec_runs p JOIN run ON run.parent_run_id=p.id WHERE p.environment_id=$1)
SELECT id FROM run
UNION SELECT r.id FROM release_records r WHERE r.environment_id=$1 AND (r.execution_run_id IN (SELECT id FROM run)
 OR EXISTS(SELECT 1 FROM release_tasks t WHERE t.release_id=r.id AND t.node_id IN (SELECT id FROM node)))`, env, asset, name, address)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var runs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, false, err
		}
		ids[id] = true
		runs = append(runs, id)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	// 部署堆栈自己不记主机，看它对应的内核执行
	var stacks []string
	err = s.InEnvironment(ctx, tx, env, func() error {
		return tx.QueryRowContext(ctx, `SELECT coalesce(array_agg(id),'{}') FROM deploy_stacks
 WHERE payload->>'executionRunId'=ANY($1)`, pq.Array(runs)).Scan(pq.Array(&stacks))
	})
	for _, id := range stacks {
		ids[id] = true
	}
	return ids, true, err
}
