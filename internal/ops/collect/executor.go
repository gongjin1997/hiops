package collect

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/execution"
	"hiops/internal/store"
)

type Executor struct {
	DB  *sql.DB
	Key string
}

func (Executor) Type() string       { return execution.OpsCollectType }
func (Executor) TargetsHosts() bool { return true }
func (Executor) Descriptor() execution.ExecutorDescriptor {
	return execution.ExecutorDescriptor{Type: execution.OpsCollectType, DisplayName: "收集受管文件", InternalOnly: true, Implemented: true, TargetsHosts: true}
}
func (Executor) IdempotencyKey(r execution.DispatchRequest) string {
	// Every target owns one archive even if dispatch is resumed.
	r.AttemptNo = 0
	return execution.DefaultIdempotencyKey(r)
}

type admissionKey struct{}

// Admission is private to the authenticated ops POST. Templates, direct
// execution requests and replayed JSON cannot mint another collection.
func (p Plan) Create(ctx context.Context, tx *sql.Tx, svc *execution.Service, env, actor, subject, name string) (execution.Run, error) {
	if p.storage.ID == "" {
		return execution.Run{}, ErrStorage
	}
	data, err := json.Marshal(p)
	if err != nil {
		return execution.Run{}, err
	}
	run, err := svc.CreateRunTx(context.WithValue(ctx, admissionKey{}, true), tx, execution.CreateRunRequest{
		EnvID: env, Kind: execution.KindOpsJob, Actor: actor, ActorType: subject, Name: name,
		Steps: []execution.StepSpec{{Key: "file-collect", Name: name, ExecutorType: execution.OpsCollectType, Input: data}},
	})
	if err != nil {
		return execution.Run{}, err
	}
	if len(run.Steps) != 1 || len(run.Steps[0].Targets) != len(p.Hosts) {
		return execution.Run{}, ErrDenied
	}
	err = Scoped(ctx, tx, env, func() error {
		for _, target := range run.Steps[0].Targets {
			if err := p.enqueue(ctx, tx, run, target); err != nil {
				return err
			}
		}
		return nil
	})
	return run, err
}

func (Executor) Validate(ctx context.Context, input json.RawMessage) error {
	var p Plan
	if ctx.Value(admissionKey{}) != true || json.Unmarshal(input, &p) != nil || len(p.Hosts) == 0 || !agentproto.ValidCollectionSelection(p.Path, p.Collection, false) || p.App == "" {
		return ErrDenied
	}
	for _, host := range p.Hosts {
		if !agentproto.ValidCollectionUser(p.userFor(host)) {
			return ErrDenied
		}
	}
	return nil
}
func (Executor) ExpandTargets(ctx context.Context, r execution.ExpandRequest) ([]execution.TargetSpec, error) {
	var p Plan
	if ctx.Value(admissionKey{}) != true || json.Unmarshal(r.StepInput, &p) != nil {
		return nil, ErrDenied
	}
	out := make([]execution.TargetSpec, len(p.Hosts))
	for i, name := range p.Hosts {
		out[i] = execution.TargetSpec{Kind: execution.TargetHost, Key: name}
	}
	return out, nil
}

// One existing pushfile job per target. Enqueue and execution admission share
// a transaction. A job cannot be claimed until the kernel dispatches it.
func (p Plan) enqueue(ctx context.Context, tx *sql.Tx, run execution.Run, t execution.Target) error {
	nodeID := p.nodes[t.TargetKey]
	if nodeID == "" {
		return ErrDenied
	}
	job, task := store.UID(), store.UID()
	loc := location{Ref: p.storage, Object: "collect/" + store.UID()}
	pin := loc.pin(run.EnvID, job, t.ID)
	work, err := json.Marshal(struct {
		agentproto.OperationWork
		Pin string `json:"archivePin"`
	}{agentproto.OperationWork{User: p.userFor(t.TargetKey), Path: p.Path, Timeout: 120, Collection: p.Collection}, pin})
	if err != nil {
		return err
	}
	// The overview counts the parent execution once. The transport actor
	// identifies the kernel, while ops_basic_jobs.requester keeps the user.
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,four_name,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,'kernel:collect',$2,'pushfile','running','{}',120,1,$3,'execution-kernel','execution-kernel',now(),now(),now())`, job, p.App, run.ID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_basic_jobs(job,kind,parameters,requester,fingerprint,deadline)
 VALUES($1,'pushfile',$2,$3,$4,clock_timestamp()+interval '150 seconds')`, job, work, run.Actor, Prefix+t.ID); err != nil {
		return err
	}
	// Reserve before any external write. A failed PUT, lost reply or rolled
	// back receipt still leaves the same exact object covered by retention.
	var reserved string
	if err = tx.QueryRowContext(ctx, `INSERT INTO ops_collection_objects(env_id,job,target_id,store_id,store_revision,object_key,archive_pin,expires_at)
 SELECT $1,job,$3,$4,$5,$6,$7,deadline+interval '24 hours' FROM ops_basic_jobs WHERE job=$2 RETURNING job`,
		run.EnvID, job, t.ID, loc.ID, loc.Revision, loc.Object, pin).Scan(&reserved); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task,timeout_second,created_date) VALUES($1,$2,'new','pushfile',1,120,now())`, task, job); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO ops_task_hosts(task_oid,host_name) VALUES($1,$2)`, task, t.TargetKey); err != nil {
		return err
	}
	var id string
	return tx.QueryRowContext(ctx, `INSERT INTO ops_basic_targets(id,job,task,node_id,node_name,address,environment,credential_hash,ordinal,status,transport)
 SELECT $1,$2,$3,id,name,address,environment,token_hash,1,'queued','agent' FROM node_agents
 WHERE project_id=$4 AND name=$5 AND id=$6 AND disabled_at IS NULL AND retired_at IS NULL RETURNING id`, t.ID, job, task, run.EnvID, t.TargetKey, nodeID).Scan(&id)
}

func (e Executor) Dispatch(_ context.Context, r execution.DispatchRequest) (execution.DispatchResult, error) {
	return execution.DispatchResult{ExternalRef: Prefix + r.TargetID, Status: execution.StatusRunning, Message: "等待受管节点核验身份和文件"}, nil
}

type Result struct {
	Range     *agentproto.CollectionRange `json:"range,omitempty"`
	Size      int64                       `json:"size"`
	SHA256    string                      `json:"sha256"`
	NodeUser  string                      `json:"nodeUser,omitempty"`
	Download  string                      `json:"download"`
	ExpiresAt time.Time                   `json:"expiresAt"`
}

func (e Executor) Query(ctx context.Context, r execution.QueryRequest) (execution.QueryResult, error) {
	fail := execution.QueryResult{Done: true, Status: execution.StatusFailed, Message: "未获得当前主机已核验的文件"}
	tx, err := e.DB.BeginTx(ctx, nil)
	if err != nil {
		return execution.QueryResult{}, err
	}
	defer tx.Rollback()
	out := fail
	err = Scoped(ctx, tx, r.EnvID, func() error {
		b, err := lookup(ctx, tx, r.EnvID, r.TargetID)
		if err != nil {
			return err
		}
		if b.Run != r.RunID || b.Actor != r.Actor || b.Host != r.TargetKey || b.Step != r.StepID {
			return ErrDenied
		}
		switch b.Status {
		case "queued", "running":
			if b.Cancel || !b.Timely || b.Current != "running" || !b.Valid {
				return stop(ctx, tx, b.Job)
			}
			if b.Status == "queued" {
				if app, user := available(r.EnvID, b.Node, b.Credential, b.Plan.Collection != nil); app != b.Plan.App || user != b.User {
					return stop(ctx, tx, b.Job)
				}
			}
			if err := authorized(ctx, tx, r.EnvID, b.Actor, b.Plan); err != nil {
				return stop(ctx, tx, b.Job)
			}
			out = execution.QueryResult{Status: execution.StatusRunning}
		case "canceled":
			out = execution.QueryResult{Status: execution.StatusCancelled, Done: true, Message: "收集已取消"}
		case "success":
			if _, err := b.read(ctx, tx, e.Key, nil); err != nil {
				return err
			}
			info := Result{Range: b.Range, Size: b.Size, SHA256: b.Digest, ExpiresAt: b.Expires, NodeUser: b.User, Download: "/api/v1/environments/" + url.PathEscape(r.EnvID) + "/ops/file-collect/" + r.RunID + "/targets/" + r.TargetID + "/download"}
			data, _ := json.Marshal(info)
			out = execution.QueryResult{Done: true, Status: execution.StatusSucceeded, Output: data, Message: "已收到并核验当前主机文件"}
		case "fail":
			// The node's reason, such as a missing read permission for its
			// account. Node messages never carry the local path.
			if b.Message != "" {
				out.Message = fail.Message + "：" + b.Message
			}
		}
		return nil
	})
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, ErrDenied) || errors.Is(err, ErrExpired) {
		return fail, nil
	}
	if err != nil {
		return execution.QueryResult{}, err
	}
	if err = tx.Commit(); err != nil {
		return execution.QueryResult{}, err
	}
	return out, nil
}

func stop(ctx context.Context, tx *sql.Tx, job string) error {
	_, err := tx.ExecContext(ctx, `WITH stopped AS (UPDATE ops_basic_targets SET status='canceled',cancel_requested_at=now(),finished_at=now()
 WHERE job=$1 AND status IN ('queued','running') RETURNING task),
 tasks AS (UPDATE ops_tasks SET status='fail' WHERE id IN (SELECT task FROM stopped))
 UPDATE ops_jobs SET status='fail',last_updated_date=now() WHERE job_oid=$1 AND EXISTS(SELECT 1 FROM stopped)`, job)
	return err
}

func (e Executor) Cancel(ctx context.Context, r execution.CancelRequest) error {
	tx, err := e.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	err = Scoped(ctx, tx, r.EnvID, func() error {
		b, err := lookup(ctx, tx, r.EnvID, r.TargetID)
		if err != nil {
			return err
		}
		if b.Run != r.RunID || b.Step != r.StepID {
			return ErrDenied
		}
		return stop(ctx, tx, b.Job)
	})
	if err != nil {
		return err
	}
	return tx.Commit()
}
func (e Executor) RevokeCleanup(ctx context.Context, r execution.CancelRequest) error {
	if r.ExternalRef != "" && r.ExternalRef != Prefix+r.TargetID {
		return ErrDenied
	}
	return e.Cancel(ctx, r)
}
