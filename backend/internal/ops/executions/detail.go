package executions

import (
	"context"
	"database/sql"
	"time"

	"hiops/internal/store"
)

type JobRecordDetail struct {
	EnvID      string     `json:"envId"`
	ID         string     `json:"id"`
	Type       string     `json:"type"`
	Status     string     `json:"status"`
	Name       string     `json:"name"`
	Actor      string     `json:"actor"`
	StartedAt  time.Time  `json:"startedAt"`
	EndedAt    *time.Time `json:"endedAt,omitempty"`
	JobGroup   string     `json:"jobGroup,omitempty"`
	RunningLog string     `json:"runningLog,omitempty"`
}

func (d *JobRecordDetail) readJob(ctx context.Context, tx *sql.Tx) error {
	// 只读元数据及运行日志。参数和作业载荷不返回给页面。
	return tx.QueryRowContext(ctx, `SELECT name,kind,`+jobStatus+`,`+store.PersonName("requester")+`,started_at,finished_at,
 COALESCE((SELECT running_log FROM ops_job_logs WHERE environment_id=$1 AND job=$2 ORDER BY created_date DESC NULLS LAST,id DESC LIMIT 1),'')
 FROM ops_jobs WHERE environment_id=$1 AND id=$2`, d.EnvID, d.ID).Scan(&d.Name, &d.JobGroup, &d.Status, &d.Actor, &d.StartedAt, &d.EndedAt, &d.RunningLog)
}
