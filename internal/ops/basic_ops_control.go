package ops

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"regexp"

	"hiops/internal/agentproto"
	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

//go:embed basic_operations.sql
var basicNodeOperationsSchema string

type BasicServer struct {
	HostName string `json:"hostName"`
	Address  string `json:"ip1"`
}

type BasicParameters struct {
	Mode        string                 `json:"mode,omitempty"`
	Group       string                 `json:"group,omitempty"`
	Name        string                 `json:"fileName,omitempty"`
	Destination string                 `json:"destFile,omitempty"`
	Replace     *bool                  `json:"replace,omitempty"`
	Source      string                 `json:"source,omitempty"`
	Package     string                 `json:"packageID,omitempty"`
	Path        string                 `json:"fileUrl,omitempty"`
	ScriptType  string                 `json:"scriptType,omitempty"`
	Script      string                 `json:"script,omitempty"`
	Parameters  []BasicScriptParameter `json:"parameter,omitempty"`
}

type BasicScriptParameter struct {
	Key         string `json:"key"`
	Value       string `json:"value"`
	Description string `json:"desc,omitempty"`
}

type BasicJobInput struct {
	Name       string          `json:"jobName"`
	Type       string          `json:"taskExeType"`
	Mode       *int            `json:"jobType"`
	Timeout    int             `json:"timeout"`
	Servers    []BasicServer   `json:"serverList"`
	User       string          `json:"executeUser"`
	ApplyType  int             `json:"applyType"`
	Reference  string          `json:"fourName"`
	AgentTag   int             `json:"agentTag"`
	Parameters BasicParameters `json:"jobParameters"`
}

var basicIdentity = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
var basicDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func BasicInvalid(message string) error { return &httpx.ReleaseError{Status: 422, Message: message} }

func CheckBasicScriptRules(ctx context.Context, tx *sql.Tx, script string) error {
	_, err := basicScriptRuleDigest(ctx, tx, &script)
	return err
}

func basicScriptRuleDigest(ctx context.Context, tx *sql.Tx, script *string) (string, error) {
	rules, err := exec.ReadScriptRules(ctx, tx)
	if err != nil {
		return "", err
	}
	digest, err := rules.Check(script)
	if err != nil {
		return "", BasicInvalid(err.Error())
	}
	return digest, nil
}

type basicTargetPlan struct {
	server                              BasicServer
	nodeID, environment, credentialHash string
}

func ResolveBasicNativeTargets(ctx context.Context, tx *sql.Tx, project string, servers []BasicServer) ([]basicTargetPlan, error) {
	input := make([]exec.Target, len(servers))
	for i, server := range servers {
		input[i] = exec.Target{
			HostName:    server.HostName,
			Address:     server.Address,
			Environment: project,
		}
	}
	resolved, err := resolveBasicTargets(ctx, tx, project, input)
	if err != nil {
		return nil, err
	}
	targets := make([]basicTargetPlan, len(resolved))
	for i, item := range resolved {
		targets[i] = basicTargetPlan{
			server:         BasicServer{HostName: item.HostName, Address: item.Address},
			nodeID:         item.NodeID,
			environment:    item.NodeEnvironment,
			credentialHash: item.CredentialHash,
		}
	}
	return targets, nil
}

// DispatchBasicJobTx enqueues one ops, template or stack job for the hiops-agent
// of every listed server and returns receipts in server order.
func (s *Service) DispatchBasicJobTx(ctx context.Context, tx *sql.Tx, project, app, actor, job, kind string, in BasicJobInput, work agentproto.OperationWork) ([]exec.Receipt, error) {
	mode := 0
	if in.Mode != nil {
		mode = *in.Mode
	}
	parent := store.UID()
	createTask := func(id, previous, taskType, state string, order int) error {
		_, e := tx.ExecContext(ctx, `INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task,parent_oid,timeout_second,created_date)
 VALUES($1,$2,$3,$4,$5,nullif($6,''),$7,clock_timestamp())`, id, job, state, taskType, order, previous, in.Timeout)
		return e
	}
	if e := createTask(parent, "", "start", "success", 0); e != nil {
		return nil, e
	}
	type slot struct {
		task  string
		order int
	}
	targets := make([]exec.Target, len(in.Servers))
	slots := make([]slot, len(in.Servers))
	order := 0
	for i, server := range in.Servers {
		if i == 0 || mode == 1 {
			next := store.UID()
			order += i + 1
			if err := createTask(next, parent, in.Type, "new", order); err != nil {
				return nil, err
			}
			parent = next
		}
		targets[i] = exec.Target{
			HostName:    server.HostName,
			Address:     server.Address,
			Environment: project,
		}
		slots[i] = slot{parent, order}
	}
	if e := createTask(store.UID(), parent, "end", "new", order+1); e != nil {
		return nil, e
	}

	targets, err := resolveBasicTargets(ctx, tx, project, targets)
	if err != nil {
		return nil, err
	}
	if kind == "runscript" && work.ScriptDigest != "" && scriptRegistryColumnsExist(ctx, tx) {
		if err := verifyAgentTargetsScriptSyncedTx(ctx, tx, app, work.ScriptDigest, targets); err != nil {
			return nil, err
		}
	}
	receipts := make([]exec.Receipt, len(targets))
	for i, target := range targets {
		if _, err := tx.ExecContext(ctx, "INSERT INTO ops_task_hosts(task_oid,host_name) VALUES($1,$2)", slots[i].task, target.HostName); err != nil {
			return nil, err
		}
		id := store.UID()
		if _, err := tx.ExecContext(ctx, `INSERT INTO ops_basic_targets
 (id,job,task,node_id,node_name,address,environment,credential_hash,ordinal,status)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'queued')`, id, job, slots[i].task, target.NodeID, target.HostName, target.Address, target.NodeEnvironment, target.CredentialHash, slots[i].order); err != nil {
			return nil, err
		}
		receipts[i] = exec.Receipt{HostID: target.NodeID, HostName: target.HostName, Address: target.Address,
			TargetID: id, JobID: job, Status: "queued"}
	}
	return receipts, nil
}

func resolveBasicTargets(ctx context.Context, tx *sql.Tx, project string, targets []exec.Target) ([]exec.Target, error) {
	resolved, err := exec.ResolveTargetsTx(ctx, tx, project, targets)
	switch {
	case errors.Is(err, exec.ErrHostRetired):
		return nil, BasicInvalid("目标主机已退役，不能作为运维作业或部署目标")
	case errors.Is(err, exec.ErrHostUnregistered):
		return nil, BasicInvalid("目标主机没有接入 hiops-agent，或者匹配到多个节点")
	}
	return resolved, err
}

func InsertBasicTargets(ctx context.Context, tx *sql.Tx, project, job string, in BasicJobInput) error {
	targets, err := ResolveBasicNativeTargets(ctx, tx, project, in.Servers)
	if err != nil {
		return err
	}
	return InsertResolvedBasicTargets(ctx, tx, job, in, targets)
}

func InsertResolvedBasicTargets(ctx context.Context, tx *sql.Tx, job string, in BasicJobInput, targets []basicTargetPlan) error {
	parent := store.UID()
	create := func(id, previous, kind, state string, order int) error {
		_, e := tx.ExecContext(ctx, `INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task,parent_oid,timeout_second,created_date)
 VALUES($1,$2,$3,$4,$5,nullif($6,''),$7,clock_timestamp())`, id, job, state, kind, order, previous, in.Timeout)
		return e
	}
	if e := create(parent, "", "start", "success", 0); e != nil {
		return e
	}
	order := 0
	for i, target := range targets {
		if i == 0 || *in.Mode == 1 {
			next := store.UID()
			order += i + 1
			if err := create(next, parent, in.Type, "new", order); err != nil {
				return err
			}
			parent = next
		}
		server := target.server
		if _, err := tx.ExecContext(ctx, "INSERT INTO ops_task_hosts(task_oid,host_name) VALUES($1,$2)", parent, server.HostName); err != nil {
			return err
		}
		targetID := store.UID()
		if _, err := tx.ExecContext(ctx, `INSERT INTO ops_basic_targets
 (id,job,task,node_id,node_name,address,environment,credential_hash,ordinal,status)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'queued')`, targetID, job, parent, target.nodeID, server.HostName, server.Address, target.environment, target.credentialHash, order); err != nil {
			return err
		}
	}
	return create(store.UID(), parent, "end", "new", order+1)
}
