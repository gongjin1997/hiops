package foundation

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/ops"
)

// FoundationReadiness 只说明目标节点和本次操作所需的脚本。开工仍须重新检查。
type FoundationReadiness struct {
	Ready  bool   `json:"ready" label:"可在该节点执行"`
	Reason string `json:"reason,omitempty" label:"待处理的节点或同步问题"`
}

// Readiness does not reserve a node, persist an instance or expose script content.
func Readiness(ctx context.Context, tx *sql.Tx, env, plan, host, action string) (FoundationReadiness, error) {
	if !validName(host) || strings.Contains(host, ",") || (action != Install && action != Existing && action != Recheck) {
		return FoundationReadiness{}, ops.BasicInvalid("请选择执行节点和操作")
	}
	p, err := Plan(ctx, tx, env, plan)
	if err != nil {
		return FoundationReadiness{}, err
	}
	a := Launch{source: action, host: host}
	_, status, err := a.inspectNode(ctx, tx, env, p, false)
	return status, err
}

func (a *Launch) checkedNode(ctx context.Context, tx *sql.Tx, env string, p FoundationPlan) (string, error) {
	node, status, err := a.inspectNode(ctx, tx, env, p, true)
	if err != nil {
		return "", err
	}
	if !status.Ready {
		return "", ops.BasicInvalid(status.Reason)
	}
	return node, nil
}

func (a *Launch) inspectNode(ctx context.Context, tx *sql.Tx, env string, p FoundationPlan, lock bool) (string, FoundationReadiness, error) {
	var node string
	var status FoundationReadiness
	q := `SELECT id FROM node_agents WHERE environment_id=$1 AND name=$2 AND disabled_at IS NULL AND retired_at IS NULL AND last_seen>=now()-` + agentproto.OnlineWindowSQL
	if lock {
		q += " FOR SHARE"
	}
	err := tx.QueryRowContext(ctx, q, env, a.host).Scan(&node)
	if errors.Is(err, sql.ErrNoRows) {
		status.Reason = "请选择已接入且在线的可用执行节点"
		return "", status, nil
	}
	if err != nil {
		return "", status, err
	}
	scripts := []string{p.checkID}
	if a.source == Install {
		scripts = append(scripts, p.installID)
	}
	for _, id := range scripts {
		sync, err := ops.PrecheckScriptTargetsTx(ctx, tx, env, id, []string{a.host})
		if err != nil {
			return "", status, err
		}
		if !sync.Ready {
			if len(sync.MissingNodes) > 0 {
				status.Reason = "执行节点尚未同步检查脚本。"
				if id == p.installID {
					status.Reason = "执行节点尚未同步安装脚本。"
				}
			} else {
				status.Reason = sync.Reason + "。" + sync.ActionHint
			}
			return "", status, nil
		}
		if len(sync.Nodes) != 1 || sync.Nodes[0].NodeID != node {
			return "", status, staleRecord()
		}
	}
	status.Ready = true
	return node, status, nil
}
