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

// DispatchScriptTargets locks the exact nodes and checks the registered digest before queuing any work.
func DispatchScriptTargets(ctx context.Context, tx *sql.Tx, env, job, scriptID string, hosts []exec.Target, work agentproto.OperationWork) ([]exec.Receipt, error) {
	if len(hosts) == 0 {
		return nil, BasicInvalid("请选择目标主机")
	}
	targets, err := exec.ResolveTargetsTx(ctx, tx, env, hosts)
	switch {
	case errors.Is(err, exec.ErrHostRetired):
		return nil, BasicInvalid("目标主机已退役，不能作为运维作业或部署目标")
	case errors.Is(err, exec.ErrHostUnregistered):
		return nil, BasicInvalid("目标主机没有接入 hiops-agent，或者匹配到多个节点")
	case err != nil:
		return nil, err
	}
	if work.ScriptID != scriptID || !work.ScriptBinding.Valid() {
		return nil, BasicInvalid("请选择已登记的脚本")
	}
	names := make([]string, len(targets))
	for i, t := range targets {
		names[i] = t.HostName
	}
	check, err := checkScriptTargets(ctx, tx, env, scriptID, names, true)
	if err != nil {
		return nil, err
	}
	if !check.Ready {
		return nil, BasicInvalid(check.Reason)
	}
	if check.Digest != work.ScriptDigest {
		return nil, BasicInvalid("脚本登记已改变，请重新确认")
	}
	for i, t := range targets {
		if check.Nodes[i].NodeID != t.NodeID {
			return nil, BasicInvalid("目标主机登记已改变，请重新确认")
		}
	}
	return insertBasicBatch(ctx, tx, env, job, targets)
}

// The execution kernel owns step ordering. One row per resolved node is both
// its claim and its receipt. Preserve the caller's order in the returned slice.
func insertBasicBatch(ctx context.Context, tx *sql.Tx, env, job string, targets []exec.Target) ([]exec.Receipt, error) {
	n := len(targets)
	if n == 0 {
		return nil, BasicInvalid("请选择目标主机")
	}
	ids, nodes, names := make([]string, n), make([]string, n), make([]string, n)
	addresses, hashes := make([]string, n), make([]string, n)
	receipts := make([]exec.Receipt, n)
	for i, t := range targets {
		if t.NodeID == "" || t.HostName == "" || t.CredentialHash == "" {
			return nil, BasicInvalid("节点登记信息不完整")
		}
		ids[i], nodes[i], names[i], addresses[i], hashes[i] = store.UID(), t.NodeID, t.HostName, t.Address, t.CredentialHash
		receipts[i] = exec.Receipt{HostID: t.NodeID, HostName: t.HostName, Address: t.Address, TargetID: ids[i], JobID: job, Status: "queued"}
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO ops_job_targets(environment_id,id,job,node_id,node_name,address,credential_hash,status)
SELECT $1,id,$2,node,host,address,hash,'queued'
FROM unnest($3::text[],$4::text[],$5::text[],$6::text[],$7::text[]) AS targets(id,node,host,address,hash)`, env,
		job, pq.Array(ids), pq.Array(nodes), pq.Array(names), pq.Array(addresses), pq.Array(hashes))
	if err != nil {
		return nil, err
	}
	if count, err := result.RowsAffected(); err != nil || count != int64(n) {
		return nil, errors.New("未能登记全部作业目标")
	}
	return receipts, nil
}
