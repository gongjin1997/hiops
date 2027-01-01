// Package binding 核对部署记录与执行的归属。
package binding

import (
	"context"
	"database/sql"

	"github.com/lib/pq"

	"hiops/internal/store"
)

// RunJoin 核对堆栈 d 和执行 r 的环境、来源、版本及发起人。
const RunJoin = `r.environment_id=d.environment_id AND r.id=d.execution_run_id AND r.kind='template' AND r.actor=d.created_by
 AND r.source_ref=d.template_id||d.run_group_id
 AND r.inputs_json=CASE WHEN d.run_group_id=''
   THEN jsonb_build_object('templateId',d.template_id,'templateVersion',d.template_version,'templateRevision',d.template_revision)
   ELSE jsonb_build_object('runGroupId',d.run_group_id,'runGroupVersion',d.run_group_version,'members',d.members) END`

// StackIDs 只核对当前页的运行。错配、缺失或其他环境的记录不返回堆栈编号。
func StackIDs(ctx context.Context, tx *sql.Tx, env string, runs []string) (map[string]string, error) {
	if len(runs) == 0 {
		return nil, nil
	}
	ids := make(map[string]string, len(runs))
	err := store.EachRow(ctx, tx, func(rows *sql.Rows) error {
		var run, id string
		if err := rows.Scan(&run, &id); err != nil {
			return err
		}
		ids[run] = id
		return nil
	}, `SELECT r.id,d.id FROM exec_runs r JOIN deploy_stacks d ON `+RunJoin+`
 WHERE r.environment_id=$1 AND r.id=ANY($2::text[])`, env, pq.Array(runs))
	return ids, err
}
