package site

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"

	"hiops/internal/cmdb/hostref"

	"github.com/lib/pq"
)

type precheckNode struct {
	id, address, environment      string
	disabled, retired, registered bool
	responding                    bool
}

// A host name is unique within a deployment target, not across the project.
// Keep all candidates in the same order for the check and its input digest.
type precheckHosts struct {
	names        []string
	services     map[string][]string
	environments map[string]string
	nodes        map[string][]precheckNode
	maintenance  map[string]bool
}

func readPrecheckHosts(ctx context.Context, q siteQueryer, envID string, bindings []ServiceBinding, scope []string) (precheckHosts, error) {
	h := precheckHosts{services: map[string][]string{}, environments: map[string]string{}, nodes: map[string][]precheckNode{}}
	for _, b := range bindings {
		if len(scope) > 0 && !slices.Contains(scope, b.ServiceName) {
			continue
		}
		h.environments[b.ServiceName] = b.TargetEnvironment
		for _, name := range b.TargetHosts() {
			h.services[name] = append(h.services[name], b.ServiceName)
		}
	}
	h.names = slices.Sorted(maps.Keys(h.services))
	if len(h.names) == 0 {
		return h, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT n.name,n.id,coalesce(n.address,''),coalesce(n.environment,''),
 n.disabled_at IS NOT NULL,`+hostref.NodeRetired("n")+`,coalesce(n.token_hash,'')<>'',`+hostref.AgentResponding("n")+`
 FROM node_agents n WHERE n.project_id=$1 AND n.name=ANY($2) ORDER BY n.name,n.id`, envID, pq.Array(h.names))
	if err != nil {
		return h, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var n precheckNode
		if err = rows.Scan(&name, &n.id, &n.address, &n.environment, &n.disabled, &n.retired, &n.registered, &n.responding); err != nil {
			return h, err
		}
		h.nodes[name] = append(h.nodes[name], n)
	}
	return h, rows.Err()
}

// Only a report needs lifecycle advisories. Read them and the identities
// together, without invalidating gates when maintenance starts or ends.
func (s *Service) reportPrecheckHosts(ctx context.Context, envID string, bindings []ServiceBinding, scope []string) (precheckHosts, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return precheckHosts{}, err
	}
	defer tx.Rollback()
	h, err := readPrecheckHosts(ctx, tx, envID, bindings, scope)
	if err != nil {
		return h, err
	}
	var ids []string
	for _, name := range h.names {
		for _, n := range h.nodes[name] {
			if !n.retired && !n.disabled && n.registered {
				ids = append(ids, n.id)
			}
		}
	}
	if len(ids) == 0 {
		return h, nil
	}
	maintenance, err := hostref.MaintenanceNodes(ctx, tx, envID, ids)
	if err != nil {
		return h, err
	}
	h.maintenance = make(map[string]bool, len(maintenance))
	for _, id := range maintenance {
		h.maintenance[id] = true
	}
	return h, nil
}

func (h precheckHosts) check(addItem func(category, host, service, name, status, message string, details any)) {
	for _, host := range h.names {
		services := h.services[host]
		label := strings.Join(services, ",")
		var node precheckNode
		active := 0
		for _, candidate := range h.nodes[host] {
			if !candidate.disabled && !candidate.retired {
				node = candidate
				active++
			}
		}
		// The execution channel binds a name to one enabled node. Never
		// choose a different one just because it happens to be online.
		switch {
		case len(h.nodes[host]) == 0:
			addItem("node_online", host, label, "主机接入与在线检查", PrecheckFailed, fmt.Sprintf("规划主机 %s 没有在当前环境接入 hiops-agent", host), nil)
			continue
		case active == 0:
			addItem("node_online", host, label, "主机接入与在线检查", PrecheckFailed, fmt.Sprintf("主机 %s 节点已停用或退服", host), nil)
			continue
		case active > 1:
			addItem("planning_hosts", host, label, "部署规划主机检查", PrecheckFailed, fmt.Sprintf("主机 %s 匹配到多个可用节点，请在节点管理中核对名称和部署目标", host), nil)
			continue
		case !node.registered:
			addItem("node_online", host, label, "主机接入与在线检查", PrecheckFailed, fmt.Sprintf("主机 %s 节点尚未完成接入", host), nil)
			continue
		}
		for _, service := range services {
			if env := h.environments[service]; env != "" && env != node.environment {
				addItem("planning_hosts", host, service, "部署规划主机检查", PrecheckFailed,
					fmt.Sprintf("主机 %s 属于部署目标 %s，与服务 %s 选择的 %s 不一致，请核对部署参数", host, node.environment, service, env), nil)
			}
		}
		if h.maintenance[node.id] {
			addItem("node_maintenance", host, label, "主机维护状态", PrecheckWarning,
				fmt.Sprintf("主机 %s 正在维护，请核对维护安排。这条提醒不阻止部署。", host), map[string]any{"nodeId": node.id})
		}
		if !node.responding {
			addItem("node_online", host, label, "主机接入与在线检查", PrecheckFailed, fmt.Sprintf("主机 %s 节点当前离线或心跳超时", host), nil)
		} else {
			addItem("node_online", host, label, "主机接入与在线检查", PrecheckPassed,
				fmt.Sprintf("hiops-agent 在线（地址 %s，目标环境 %s）", node.address, node.environment),
				map[string]any{"nodeId": node.id, "targetEnvironment": node.environment, "address": node.address, "channel": "agent"})
		}
	}
}
