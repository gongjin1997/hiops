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
	ID, Actor           string
	Kind, Name, Message string
	Fingerprint         string
	Targets             []exec.Target
	Work                agentproto.OperationWork
}

// QueueNodeJob records the job and one target per server. Work.Timeout counts
// from the database clock.
func QueueNodeJob(ctx context.Context, tx *sql.Tx, env string, job NodeJob) error {
	work, err := json.Marshal(job.Work)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_jobs(environment_id,id,name,kind,parameters,requester,fingerprint,deadline)
 VALUES($1,$2,$3,$4,$5,$6,$7,clock_timestamp()+make_interval(secs=>$8))`, env,
		job.ID, job.Name, job.Kind, string(work), job.Actor, job.Fingerprint, job.Work.Timeout); err != nil {
		return err
	}
	if _, err = insertBasicBatch(ctx, tx, env, job.ID, job.Targets); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO ops_job_logs(environment_id,id,job,running_log,created_date,created_by)
 VALUES($1,$2,$2,jsonb_build_array(jsonb_build_object('taskType','start','message',$4::text))::text,clock_timestamp(),$3)`, env, job.ID, job.Actor, job.Message)
	return err
}
