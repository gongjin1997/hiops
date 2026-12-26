package ops

import (
	"context"
	"database/sql"
	"errors"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/exec"
	"hiops/internal/store"
)

// DispatchBasicJobTx enqueues a job and returns receipts in server order.
func (s *Service) DispatchBasicJobTx(ctx context.Context, tx *sql.Tx, project, app, actor, job, kind string, in basicJobInput, work agentproto.OperationWork) ([]exec.Receipt, error) {
	targets, err := resolveBasicTargets(ctx, tx, project, in.Servers)
	if err != nil {
		return nil, err
	}
	if kind == "runscript" && work.ScriptDigest != "" && scriptRegistryColumnsExist(ctx, tx) {
		if err := verifyAgentTargetsScriptSyncedTx(ctx, tx, app, work.ScriptDigest, targets); err != nil {
			return nil, err
		}
	}
	return insertBasicBatch(ctx, tx, job, in, targets)
}

// InsertBasicTargets is used after a deployment has prepared its job.
func InsertBasicTargets(ctx context.Context, tx *sql.Tx, project, job string, in basicJobInput) error {
	targets, err := resolveBasicTargets(ctx, tx, project, in.Servers)
	if err != nil {
		return err
	}
	_, err = insertBasicBatch(ctx, tx, job, in, targets)
	return err
}

func resolveBasicTargets(ctx context.Context, tx *sql.Tx, project string, servers []basicServer) ([]exec.Target, error) {
	if len(servers) == 0 {
		return nil, BasicInvalid("请选择目标主机")
	}
	input := make([]exec.Target, len(servers))
	for i, server := range servers {
		input[i] = exec.Target{HostName: server.HostName, Address: server.Address, Environment: project}
	}
	resolved, err := exec.ResolveHostChannelsTx(ctx, tx, project, input)
	switch {
	case errors.Is(err, exec.ErrHostRetired):
		return nil, BasicInvalid("目标主机已退役，不能作为运维作业或部署目标")
	case errors.Is(err, exec.ErrHostUnregistered):
		return nil, BasicInvalid("目标主机没有接入 hiops-agent，或者匹配到多个节点")
	}
	return resolved, err
}

// insertBasicBatch writes one task chain, its host links and the agent queue
// in three statements. Keep the existing ordinals: claimBasicOperation uses
// equal ordinals for parallel work and waits for every lower ordinal.
func insertBasicBatch(ctx context.Context, tx *sql.Tx, job string, in basicJobInput, targets []exec.Target) ([]exec.Receipt, error) {
	var tasks, parents, kinds, states []string
	var orders []int64
	parent := ""
	var order int64
	addTask := func(kind, state string) {
		id := store.UID()
		tasks = append(tasks, id)
		parents = append(parents, parent)
		kinds = append(kinds, kind)
		states = append(states, state)
		orders = append(orders, order)
		parent = id
	}

	n := len(targets)
	receipts := make([]exec.Receipt, n)
	ids, links := make([]string, n), make([]string, n)
	nodes, names := make([]string, n), make([]string, n)
	addresses, envs, hashes := make([]string, n), make([]string, n), make([]string, n)
	ordinals := make([]int64, n)
	addTask("start", "success")
	for i, target := range targets {
		if i == 0 || in.Mode != nil && *in.Mode == 1 {
			order += int64(i + 1)
			addTask(in.Type, "new")
		}
		ids[i], links[i], ordinals[i] = store.UID(), parent, order
		nodes[i], names[i], addresses[i] = target.NodeID, target.HostName, target.Address
		envs[i], hashes[i] = target.NodeEnvironment, target.CredentialHash
		receipts[i] = exec.Receipt{HostID: target.NodeID, HostName: target.HostName, Address: target.Address,
			Channel: exec.ChannelAgent, TargetID: ids[i], JobID: job, Status: "queued"}
	}
	order++
	addTask("end", "new")

	_, err := tx.ExecContext(ctx, `INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task,parent_oid,timeout_second,created_date)
 SELECT id,$1,state,kind,seq,NULLIF(parent,''),$2,clock_timestamp()
 FROM unnest($3::text[],$4::text[],$5::text[],$6::text[],$7::integer[])
 WITH ORDINALITY AS chain(id,parent,kind,state,seq,ord) ORDER BY ord`,
		job, in.Timeout, pq.Array(tasks), pq.Array(parents), pq.Array(kinds), pq.Array(states), pq.Array(orders))
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO ops_task_hosts(task_oid,host_name)
 SELECT task,host FROM unnest($1::text[],$2::text[]) WITH ORDINALITY AS links(task,host,ord) ORDER BY ord`, pq.Array(links), pq.Array(names))
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO ops_basic_targets
 (id,job,task,node_id,node_name,address,environment,credential_hash,ordinal,status,transport)
 SELECT id,$1,task,node,host,address,env,hash,seq,'queued','agent'
 FROM unnest($2::text[],$3::text[],$4::text[],$5::text[],$6::text[],$7::text[],$8::text[],$9::integer[])
 WITH ORDINALITY AS targets(id,task,node,host,address,env,hash,seq,ord) ORDER BY ord`,
		job, pq.Array(ids), pq.Array(links), pq.Array(nodes), pq.Array(names), pq.Array(addresses), pq.Array(envs), pq.Array(hashes), pq.Array(ordinals))
	if err != nil {
		return nil, err
	}
	return receipts, nil
}
