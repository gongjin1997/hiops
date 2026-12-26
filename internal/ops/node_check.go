package ops

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/store"
)

// NodeCheck 是派给一台节点的一次检查，不属于任何作业页面能看到的作业。
type NodeCheck struct {
	App, Name, Actor, Parent string
	// Origin 接在服务检查的指纹前缀后面，说明这次检查从哪来。
	Origin                                   string
	NodeID, HostName, Address, Zone, KeyHash string
	Work                                     agentproto.OperationWork
	Deadline                                 time.Duration
}

// QueueNodeCheckTx 登记一次节点检查，返回目标编号。节点下次轮询时领取。
func QueueNodeCheckTx(ctx context.Context, tx *sql.Tx, c NodeCheck) (string, error) {
	params, err := json.Marshal(c.Work)
	if err != nil {
		return "", err
	}
	job, task, target := store.UID(), store.UID(), store.UID()
	for _, step := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,four_name,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,$2,$3,'runscript','running',$4,$5,1,$6,$7,$7,clock_timestamp(),clock_timestamp(),clock_timestamp())`,
			[]any{job, c.Name, c.App, string(params), c.Work.Timeout, c.Parent, c.Actor}},
		{`INSERT INTO ops_basic_jobs(job,kind,parameters,requester,request_key,fingerprint,deadline)
 VALUES($1,'runscript',$2,$3,NULL,$4,clock_timestamp()+make_interval(secs=>$5))`,
			[]any{job, string(params), c.Actor, ServiceCheckFingerprintPrefix + c.Origin, c.Deadline.Seconds()}},
		{`INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task,timeout_second,created_date)
 VALUES($1,$2,'new','runscript',1,$3,clock_timestamp())`, []any{task, job, c.Work.Timeout}},
		{`INSERT INTO ops_task_hosts(task_oid,host_name) VALUES($1,$2)`, []any{task, c.HostName}},
		{`INSERT INTO ops_basic_targets(id,job,task,node_id,node_name,address,environment,credential_hash,ordinal,status,transport)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,1,'queued','agent')`, []any{target, job, task, c.NodeID, c.HostName, c.Address, c.Zone, c.KeyHash}},
	} {
		if _, err := tx.ExecContext(ctx, step.query, step.args...); err != nil {
			return "", err
		}
	}
	return target, nil
}

const nodeFilePoll = 250 * time.Millisecond

// CheckNodeFiles 让这些节点各自核对同一个文件，等到都答完或 ctx 到期。
// 没答完的节点不在结果里；到期的作业由过期清理收尾，节点也不会再领取。
func CheckNodeFiles(ctx context.Context, db *sql.DB, env, app string, nodes []string, path, sum string) (map[string]agentproto.ServiceCheckResult, error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return nil, errors.New("核对节点文件必须有截止时间")
	}
	queued, err := queueNodeFiles(ctx, db, env, app, nodes, path, sum, time.Until(deadline))
	if err != nil {
		return nil, err
	}
	targets := make([]string, 0, len(queued))
	for target := range queued {
		targets = append(targets, target)
	}
	answers := map[string]agentproto.ServiceCheckResult{}
	timer := time.NewTicker(nodeFilePoll)
	defer timer.Stop()
	for len(answers) < len(queued) {
		select {
		case <-ctx.Done():
			// 到时间就用已有的回答，调用方自己被取消才算失败。
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return answers, nil
			}
			return nil, ctx.Err()
		case <-timer.C:
		}
		rows, err := db.QueryContext(ctx, `SELECT id,coalesce(receipt::text,'') FROM ops_basic_targets WHERE id=ANY($1) AND status NOT IN ('queued','running')`, pq.Array(targets))
		if err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return answers, nil
			}
			return nil, err
		}
		for rows.Next() {
			var target, receipt string
			if err = rows.Scan(&target, &receipt); err != nil {
				break
			}
			var result agentproto.OperationResult
			_ = json.Unmarshal([]byte(receipt), &result)
			if result.ServiceCheck == nil {
				result.ServiceCheck = &agentproto.ServiceCheckResult{Message: result.Message}
			}
			answers[queued[target]] = *result.ServiceCheck
		}
		if closed := errors.Join(err, rows.Err(), rows.Close()); closed != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return answers, nil
			}
			return nil, closed
		}
	}
	return answers, nil
}

func queueNodeFiles(ctx context.Context, db *sql.DB, env, app string, nodes []string, path, sum string, wait time.Duration) (map[string]string, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id,name,coalesce(address,''),environment,token_hash FROM node_agents
 WHERE project_id=$1 AND id=ANY($2) AND disabled_at IS NULL AND retired_at IS NULL ORDER BY id FOR SHARE`, env, pq.Array(nodes))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seconds := max(1, int(wait.Seconds()))
	var checks []NodeCheck
	for rows.Next() {
		c := NodeCheck{App: app, Name: "节点巡检：核对文件", Actor: "node-inspect", Origin: "inspect/" + store.UID(), Deadline: wait,
			Work: agentproto.OperationWork{Timeout: seconds, ServiceCheck: &agentproto.ServiceCheckWork{CheckType: "file", FilePath: path, FileSHA256: sum, TimeoutSeconds: seconds}}}
		if err = rows.Scan(&c.NodeID, &c.HostName, &c.Address, &c.Zone, &c.KeyHash); err != nil {
			return nil, err
		}
		checks = append(checks, c)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	queued := map[string]string{}
	for _, c := range checks {
		target, err := QueueNodeCheckTx(ctx, tx, c)
		if err != nil {
			return nil, err
		}
		queued[target] = c.NodeID
	}
	return queued, tx.Commit()
}
