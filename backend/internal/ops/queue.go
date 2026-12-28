package ops

import (
	"context"
	"database/sql"
	"encoding/json"

	"hiops/internal/agentproto"
	"hiops/internal/exec"
)

// NodeJob is work the server gives to managed nodes in one environment.
type NodeJob struct {
	ID, App, Actor      string
	Kind, Name, Message string
	Fingerprint         string
	Targets             []exec.Target
	Work                agentproto.OperationWork
}

// QueueNodeJob records the job and one target per server. Work.Timeout counts
// from the database clock.
func QueueNodeJob(ctx context.Context, tx *sql.Tx, job NodeJob) error {
	work, err := json.Marshal(job.Work)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_jobs(id,name,app_id,kind,parameters,requester,fingerprint,deadline)
 VALUES($1,$2,$3,$4,$5,$6,$7,clock_timestamp()+make_interval(secs=>$8))`,
		job.ID, job.Name, job.App, job.Kind, string(work), job.Actor, job.Fingerprint, job.Work.Timeout); err != nil {
		return err
	}
	if _, err = insertBasicBatch(ctx, tx, job.ID, job.Targets); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO ops_job_logs(id,job,running_log,created_date,created_by)
 VALUES($1,$1,jsonb_build_array(jsonb_build_object('taskType','start','message',$3::text))::text,clock_timestamp(),$2)`, job.ID, job.Actor, job.Message)
	return err
}
