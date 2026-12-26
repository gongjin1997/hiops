package ops

import (
	"context"
	"database/sql"
	"encoding/json"

	"hiops/internal/agentproto"
)

// NodeJob is work the server gives to managed nodes in one environment.
type NodeJob struct {
	ID, Environment, App, Actor string
	Kind, Name, Message         string
	Fingerprint                 string
	Servers                     []BasicServer
	Work                        agentproto.OperationWork
}

// QueueNodeJob records the job and one target per server. Work.Timeout counts
// from the database clock.
func QueueNodeJob(ctx context.Context, tx *sql.Tx, job NodeJob) error {
	work, err := json.Marshal(job.Work)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,$6,$2,$7,'running',$3,$4,0,$5,$5,clock_timestamp(),clock_timestamp(),clock_timestamp())`, job.ID, job.App, string(work), job.Work.Timeout, job.Actor, job.Name, job.Kind); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_basic_jobs(job,kind,parameters,requester,fingerprint,deadline)
 VALUES($1,$2,$3,$4,$5,clock_timestamp()+make_interval(secs=>$6))`, job.ID, job.Kind, string(work), job.Actor, job.Fingerprint, job.Work.Timeout); err != nil {
		return err
	}
	mode := 0
	if err = InsertBasicTargets(ctx, tx, job.Environment, job.ID, BasicJobInput{Type: job.Kind, Timeout: job.Work.Timeout, Mode: &mode, Servers: job.Servers}); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO ops_job_logs(id,job_oid,running_log,created_date,created_by)
 VALUES($1,$1,jsonb_build_array(jsonb_build_object('taskType','start','message',$3::text))::text,clock_timestamp(),$2)`, job.ID, job.Actor, job.Message)
	return err
}
