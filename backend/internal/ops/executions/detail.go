package executions

import (
	"context"
	"database/sql"
	"time"

	"hiops/internal/store"
)

type ExecutionRecordDetail struct {
	ID         string                `json:"id"`
	Type       string                `json:"type"`
	Status     string                `json:"status"`
	Name       string                `json:"name"`
	Actor      string                `json:"actor"`
	StartedAt  time.Time             `json:"startedAt"`
	EndedAt    *time.Time            `json:"endedAt,omitempty"`
	JobGroup   string                `json:"jobGroup,omitempty"`
	RunningLog string                `json:"runningLog,omitempty"`
	Template   string                `json:"template,omitempty"`
	Revision   int                   `json:"revision,omitempty"`
	Steps      []ExecutionRecordStep `json:"steps,omitempty"`
}

type ExecutionRecordStep struct {
	Key       string `json:"key"`
	Kind      string `json:"kind"`
	Status    string `json:"status"`
	ReleaseID string `json:"releaseId,omitempty"`
	Reason    string `json:"reason"`
}

func (d *ExecutionRecordDetail) readJob(ctx context.Context, tx *sql.Tx) error {
	// 只读元数据及运行日志。参数和作业载荷不返回给页面。
	return tx.QueryRowContext(ctx, `SELECT name,kind,`+jobStatus+`,`+store.PersonName("requester")+`,started_at,finished_at,
 COALESCE((SELECT running_log FROM ops_job_logs WHERE job=$1 ORDER BY created_date DESC NULLS LAST,id DESC LIMIT 1),'')
 FROM ops_jobs WHERE id=$1`, d.ID).Scan(&d.Name, &d.JobGroup, &d.Status, &d.Actor, &d.StartedAt, &d.EndedAt, &d.RunningLog)
}

func (d *ExecutionRecordDetail) readFlow(ctx context.Context, tx *sql.Tx, env string) error {
	if err := tx.QueryRowContext(ctx, `SELECT `+flowName+`,r.template,r.revision,r.state,`+store.PersonName("r.owner_id")+`,r.created_at,r.ended_at `+flowFrom+` AND r.id=$2`,
		env, d.ID).Scan(&d.Name, &d.Template, &d.Revision, &d.Status, &d.Actor, &d.StartedAt, &d.EndedAt); err != nil {
		return err
	}
	var err error
	d.Steps, err = store.Rows(ctx, tx, func(rows *sql.Rows, step *ExecutionRecordStep) error {
		return rows.Scan(&step.Key, &step.Kind, &step.Status, &step.ReleaseID, &step.Reason)
	}, `SELECT key,kind,state,COALESCE(release_id,''),reason FROM flow_steps WHERE environment_id=$1 AND run_id=$2 ORDER BY key`, env, d.ID)
	return err
}
