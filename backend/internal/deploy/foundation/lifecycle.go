package foundation

import (
	"context"
	"database/sql"
	"errors"

	"hiops/internal/httpx"
	"hiops/internal/store"
)

func staleRecord() error {
	return httpx.ReleaseConflict("方案、脚本或检查记录已变化，请刷新后重新核对")
}

// 仅移出登记。保留堆栈、执行事件、脚本和节点上的服务与数据。
func ArchiveInstance(ctx context.Context, tx *sql.Tx, env, stack string) (string, error) {
	old, err := prior(ctx, tx, env, "", stack, true)
	if err != nil {
		return "", err
	}
	err = store.RequireOne(tx.ExecContext(ctx, `UPDATE deploy_foundation_instances SET archived_at=now()
 WHERE environment_id=$1 AND id=$2 AND stack_id=$3 AND archived_at IS NULL`, env, old.id, stack))
	return old.id, err
}

func ArchivePlan(ctx context.Context, tx *sql.Tx, env, id string) error {
	var used bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deploy_foundation_instances
 WHERE environment_id=$1 AND template_id=$2 AND archived_at IS NULL)`, env, id).Scan(&used)
	if err != nil {
		return err
	}
	if used {
		return httpx.ReleaseConflict("请先核对并移出该方案的在用实例")
	}
	err = store.RequireOne(tx.ExecContext(ctx, `UPDATE deploy_foundations SET archived_at=now()
 WHERE environment_id=$1 AND template_id=$2 AND archived_at IS NULL`, env, id))
	if errors.Is(err, store.ErrWriteCount) {
		return staleRecord()
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE deploy_template_versions SET live=false,updated_at=now()
 WHERE environment_id=$1 AND template_id=$2 AND live`, env, id)
	return err
}

// CheckRun 在重试、实际下发时复查原堆栈。旧堆栈不能通过“重试”重新安装已移出的服务。
// 普通模板没有软件登记，不增加额外约束。
func CheckRun(ctx context.Context, q store.Queryer, env, run, node string) error {
	return store.EachRow(ctx, q, func(rows *sql.Rows) error {
		var ok bool
		if err := rows.Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return staleRecord()
		}
		return nil
	}, `SELECT f.archived_at IS NULL AND `+available+` AND EXISTS (
 SELECT 1 FROM deploy_foundation_instances a JOIN node_agents n ON n.environment_id=a.environment_id AND n.id=a.node_id
 WHERE a.environment_id=d.environment_id AND a.stack_id=d.id AND a.template_id=f.template_id AND a.archived_at IS NULL
   AND n.retired_at IS NULL AND n.disabled_at IS NULL AND n.name=d.parameters->>'software.host' AND ($3='' OR n.id=$3)
   AND (d.template_revision=f.check_revision OR NOT f.requires_media OR EXISTS (
    SELECT 1 FROM deploy_foundation_media m JOIN env_environments e ON e.id=m.environment_id
    JOIN node_reports p ON p.node_id=n.id AND p.os='linux'
    WHERE m.environment_id=a.environment_id AND m.template_id=a.template_id AND m.id=a.media_id
     AND m.archived_at IS NULL AND a.install_platform=`+installPlatform+`)))
 FROM deploy_stacks d JOIN deploy_foundations f ON f.environment_id=d.environment_id AND f.template_id=d.template_id`+versions+`
 WHERE d.environment_id=$1 AND d.execution_run_id=$2`, env, run, node)
}
