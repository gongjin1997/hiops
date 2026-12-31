package ops

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/hostref"
	"hiops/internal/ops/executions"
	"hiops/internal/store"
)

// NodeCheck 是派给一台节点的一次检查，不属于任何作业页面能看到的作业。
type NodeCheck struct {
	Name, Actor, Parent string
	// Origin 接在服务检查的指纹前缀后面，说明这次检查从哪来。
	Origin                             string
	NodeID, HostName, Address, KeyHash string
	Work                               agentproto.OperationWork
	Deadline                           time.Duration
}

// QueueNodeCheckTx 登记一次节点检查，返回目标编号。节点下次轮询时领取。
func QueueNodeCheckTx(ctx context.Context, tx *sql.Tx, env string, c NodeCheck) (string, error) {
	ids, err := queueNodeChecksTx(ctx, tx, env, []NodeCheck{c})
	if err != nil {
		return "", err
	}
	return ids[0], nil
}

// 批量登记同一轮巡检。每个节点仍有独立的作业、超时与指纹，某个节点失败
// 不影响其他节点领取。用事先生成的编号关联各表，不依赖 RETURNING 返回顺序。
func queueNodeChecksTx(ctx context.Context, tx *sql.Tx, env string, checks []NodeCheck) ([]string, error) {
	if len(checks) == 0 {
		return nil, nil
	}
	type row struct {
		Job    string `json:"job"`
		Target string `json:"target"`

		Name        string          `json:"name"`
		Actor       string          `json:"actor"`
		Parent      string          `json:"parent"`
		Fingerprint string          `json:"fingerprint"`
		Params      json.RawMessage `json:"params"`
		Seconds     float64         `json:"seconds"`
		Node        string          `json:"node"`
		Host        string          `json:"host"`
		Address     string          `json:"address"`
		KeyHash     string          `json:"key_hash"`
	}
	rows := make([]row, len(checks))
	ids := make([]string, len(checks))
	for i, c := range checks {
		params, err := json.Marshal(c.Work)
		if err != nil {
			return nil, err
		}
		ids[i] = store.UID()
		rows[i] = row{Job: store.UID(), Target: ids[i], Name: c.Name,
			Actor: c.Actor, Parent: c.Parent, Fingerprint: executions.ServiceCheckFingerprintPrefix + c.Origin,
			Params: params, Seconds: c.Deadline.Seconds(),
			Node: c.NodeID, Host: c.HostName, Address: c.Address, KeyHash: c.KeyHash}
	}
	data, err := json.Marshal(rows)
	if err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx, `WITH checks AS (
 SELECT * FROM jsonb_to_recordset($2::jsonb) AS c(
   job text,target text,name text,actor text,parent text,fingerprint text,
 params jsonb,seconds double precision,node text,host text,address text,key_hash text)
), jobs AS (
 INSERT INTO ops_jobs(environment_id,id,name,kind,run_id,parameters,requester,fingerprint,deadline)
 SELECT $1,job,name,'runscript',NULLIF(parent,''),params,actor,fingerprint,clock_timestamp()+make_interval(secs=>seconds)
 FROM checks RETURNING id AS job
)
INSERT INTO ops_job_targets(environment_id,id,job,node_id,node_name,address,credential_hash,status)
SELECT $1,target,job,node,host,address,key_hash,'queued'
FROM checks JOIN jobs USING(job)`, env, string(data))
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n != int64(len(checks)) {
		return nil, errors.New("未能登记全部节点检查")
	}
	return ids, nil
}

const nodeFilePoll = 250 * time.Millisecond

// CheckNodeFiles 让这些节点各自核对同一个文件，等到都答完或 ctx 到期。
// 没答完的节点不在结果里；到期的作业由过期清理收尾，节点也不会再领取。
func CheckNodeFiles(ctx context.Context, db *sql.DB, env string, nodes []string, path, sum string) (map[string]agentproto.ServiceCheckResult, error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return nil, errors.New("核对节点文件必须有截止时间")
	}
	queued, err := queueNodeFiles(ctx, db, env, nodes, path, sum, time.Until(deadline))
	if err != nil {
		return nil, err
	}
	targets := make([]string, 0, len(queued))
	answers := map[string]agentproto.ServiceCheckResult{}
	timer := time.NewTicker(nodeFilePoll)
	defer timer.Stop()
	for len(queued) > 0 {
		select {
		case <-ctx.Done():
			// 到时间就用已有的回答，调用方自己被取消才算失败。
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return answers, nil
			}
			return nil, ctx.Err()
		case <-timer.C:
		}
		targets = targets[:0]
		for target := range queued {
			targets = append(targets, target)
		}
		rows, err := db.QueryContext(ctx, `SELECT id,coalesce(receipt::text,'') FROM ops_job_targets WHERE environment_id=$1 AND id=ANY($2) AND status NOT IN ('queued','running')`, env, pq.Array(targets))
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
			delete(queued, target)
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

func queueNodeFiles(ctx context.Context, db *sql.DB, env string, nodes []string, path, sum string, wait time.Duration) (map[string]string, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT n.id,n.name,coalesce(n.address,''),n.token_hash FROM node_agents n
 WHERE n.environment_id=$1 AND n.id=ANY($2) AND n.disabled_at IS NULL AND n.token_hash<>''
 AND NOT `+hostref.NodeRetired("n")+` ORDER BY n.id FOR SHARE OF n`, env, pq.Array(nodes))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seconds := max(1, int(wait.Seconds()))
	var checks []NodeCheck
	for rows.Next() {
		c := NodeCheck{Name: "节点巡检：核对文件", Actor: "node-inspect", Origin: "inspect/" + store.UID(), Deadline: wait,
			Work: agentproto.OperationWork{Timeout: seconds, ServiceCheck: &agentproto.ServiceCheckWork{CheckType: "file", FilePath: path, FileSHA256: sum, TimeoutSeconds: seconds}}}
		if err = rows.Scan(&c.NodeID, &c.HostName, &c.Address, &c.KeyHash); err != nil {
			return nil, err
		}
		checks = append(checks, c)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	ids, err := queueNodeChecksTx(ctx, tx, env, checks)
	if err != nil {
		return nil, err
	}
	queued := make(map[string]string, len(ids))
	for i, id := range ids {
		queued[id] = checks[i].NodeID
	}
	return queued, tx.Commit()
}
