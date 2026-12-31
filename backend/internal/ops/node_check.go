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
	"hiops/internal/exec"
	"hiops/internal/store"
	"maps"
	"slices"
)

// NodeCheck 是一批相同的节点检查。所属工程、堆栈或巡检负责汇总业务结果。
type NodeCheck struct {
	Name, Actor, Parent, Origin string
	Spec                        *agentproto.ServiceCheckWork
	Deadline                    time.Duration
}

type CheckTarget struct {
	ID, NodeID, HostName string
	Result               *agentproto.ServiceCheckResult
}

// QueueNodeChecksTx 每台主机一份独立作业。检查内容只编码、传输一次，两张表按批写入。
func QueueNodeChecksTx(ctx context.Context, tx *sql.Tx, env string, c NodeCheck, nodes []exec.Target) ([]CheckTarget, error) {
	if len(nodes) == 0 {
		return nil, nil
	}
	if c.Spec == nil || !c.Spec.Valid() {
		return nil, errors.New("节点检查参数无效")
	}
	timeout := max(20, c.Spec.TimeoutSeconds+15)
	if c.Deadline == 0 {
		c.Deadline = time.Duration(timeout) * time.Second
	}
	params, err := json.Marshal(agentproto.OperationWork{Timeout: timeout, User: c.Spec.ScriptUser, ServiceCheck: c.Spec})
	if err != nil {
		return nil, err
	}
	type row struct{ Job, Target, Node, Host, Address, Credential string }
	rows := make([]row, len(nodes))
	targets := make([]CheckTarget, len(nodes))
	for i, n := range nodes {
		id := store.UID()
		targets[i] = CheckTarget{ID: id, NodeID: n.NodeID, HostName: n.HostName}
		rows[i] = row{store.UID(), id, n.NodeID, n.HostName, n.Address, n.CredentialHash}
	}
	data, err := json.Marshal(rows)
	if err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx, `WITH checks AS (
 SELECT * FROM jsonb_to_recordset($2::jsonb) AS c(
 "Job" text,"Target" text,"Node" text,"Host" text,"Address" text,"Credential" text)
), jobs AS (
 INSERT INTO ops_jobs(environment_id,id,name,kind,run_id,parameters,requester,fingerprint,deadline)
 SELECT $1,"Job",$3,'check',NULLIF($4,''),$5,$6,$7||'/'||"Target",clock_timestamp()+make_interval(secs=>$8)
 FROM checks RETURNING id
)
INSERT INTO ops_job_targets(environment_id,id,job,node_id,node_name,address,credential_hash,status)
SELECT $1,"Target","Job","Node","Host","Address","Credential",'queued'
FROM checks JOIN jobs ON jobs.id="Job"`, env, string(data), c.Name, c.Parent, string(params), c.Actor, c.Origin, c.Deadline.Seconds())
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n != int64(len(nodes)) {
		return nil, errors.New("未能登记全部节点检查")
	}
	return targets, nil
}

// WaitNodeChecks 将已完成的结果写回原目标，超时的目标保留空结果。
// 只拉取尚未收齐的回执。节点、目标和环境必须同时匹配，不能按主机名猜测归属。
func WaitNodeChecks(ctx context.Context, db *sql.DB, env string, targets []CheckTarget, until time.Time) error {
	pending := make(map[string]*CheckTarget, len(targets))
	for i := range targets {
		pending[targets[i].ID] = &targets[i]
	}
	for len(pending) > 0 {
		atLimit := !time.Now().Before(until)
		err := store.EachRow(ctx, db, func(row *sql.Rows) error {
			var id, node, host, status string
			var receipt []byte
			if err := row.Scan(&id, &node, &host, &status, &receipt); err != nil {
				return err
			}
			t := pending[id]
			if t == nil {
				return errors.New("节点检查回执与下发目标不一致")
			}
			delete(pending, id)
			if status == "" {
				t.Result = &agentproto.ServiceCheckResult{Message: "未找到节点检查目标记录"}
				return nil
			}
			if t.NodeID != node || t.HostName != host {
				return errors.New("节点检查回执与下发目标不一致")
			}
			if status == "queued" || status == "running" {
				return nil
			}
			var r agentproto.OperationResult
			if json.Unmarshal(receipt, &r) != nil || r.ServiceCheck == nil {
				if r.Message == "" {
					r.Message = "节点未返回有效的服务检查回执"
				}
				r.ServiceCheck = &agentproto.ServiceCheckResult{Message: r.Message}
			}
			t.Result = r.ServiceCheck
			return nil
		}, `SELECT q.id,coalesce(t.node_id,''),coalesce(t.node_name,''),CASE WHEN j.id IS NULL THEN '' ELSE t.status END,t.receipt
 FROM unnest($2::text[]) q(id) LEFT JOIN ops_job_targets t ON t.environment_id=$1 AND t.id=q.id
 LEFT JOIN ops_jobs j ON j.environment_id=t.environment_id AND j.id=t.job AND j.kind='check'
 WHERE $3 OR j.id IS NULL OR t.status NOT IN ('queued','running') OR j.deadline<=statement_timestamp()`, env, pq.Array(slices.Collect(maps.Keys(pending))), atLimit)
		if err != nil || len(pending) == 0 || atLimit {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(100*time.Millisecond, time.Until(until))):
		}
	}
	return nil
}

// CheckNodeFiles 核对同一文件。只返回已答复的节点，超时由调用方显示为未核对。
func CheckNodeFiles(ctx context.Context, db *sql.DB, env string, nodes []string, path, sum string) (map[string]agentproto.ServiceCheckResult, error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return nil, errors.New("核对节点文件必须有截止时间")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	active, err := store.Rows(ctx, tx, func(row *sql.Rows, n *exec.Target) error {
		return row.Scan(&n.NodeID, &n.HostName, &n.Address, &n.CredentialHash)
	}, `SELECT n.id,n.name,coalesce(n.address,''),n.token_hash FROM node_agents n
 WHERE n.environment_id=$1 AND n.id=ANY($2) AND n.disabled_at IS NULL AND n.token_hash<>''
 AND NOT `+hostref.NodeRetired("n")+` ORDER BY n.id FOR SHARE OF n`, env, pq.Array(nodes))
	if err != nil {
		return nil, err
	}
	wait := time.Until(deadline)
	targets, err := QueueNodeChecksTx(ctx, tx, env, NodeCheck{Name: "节点巡检：核对文件", Actor: "node-inspect", Origin: "inspect", Deadline: wait, Spec: &agentproto.ServiceCheckWork{CheckType: "file", FilePath: path, FileSHA256: sum, TimeoutSeconds: min(120, max(1, int(wait.Seconds())))}}, active)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	if err = WaitNodeChecks(ctx, db, env, targets, deadline); err != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, err
	}
	answers := map[string]agentproto.ServiceCheckResult{}
	for _, t := range targets {
		if t.Result != nil {
			answers[t.NodeID] = *t.Result
		}
	}
	return answers, nil
}
