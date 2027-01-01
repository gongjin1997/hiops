package site

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/hostref"
	"hiops/internal/store"

	"github.com/lib/pq"
)

type hostConflict struct{ Host, Service, Product string }

func (c hostConflict) Message() string {
	return fmt.Sprintf("主机 %s 的服务 %s 已由产品 %s 使用，请改选主机或调整服务名", c.Host, c.Service, c.Product)
}

// 预检与执行都按主机、服务配对核对本批次的归属。
const hostConflictSQL = `SELECT target_key,service_name,product FROM delivery_live_inventory
 WHERE environment_id=$1 AND product<>$2 AND target_kind='host'
 AND (target_key,service_name) IN `

// LockedHostConflict 用内核实际取得的锁核对目标，复用原执行时只检查本次要重试的实例。
func LockedHostConflict(ctx context.Context, tx *sql.Tx, envID, product, runID string) (string, error) {
	var c hostConflict
	err := tx.QueryRowContext(ctx, hostConflictSQL+`(SELECT target_key,service_name FROM exec_target_locks
 WHERE environment_id=$1 AND run_id=$3) ORDER BY target_key,service_name LIMIT 1`, envID, product, runID).Scan(&c.Host, &c.Service, &c.Product)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return c.Message(), nil
}

type precheckNode struct {
	id, address                   string
	stageBlocked, stageWritable   bool
	disabled, retired, registered bool
	responding                    bool
}

type portConflict struct {
	Host, Service, Other string
	Port                 int
}

// 只索引本次部署会占用的端口。其他服务只在同机同端口时影响预检，
// 冲突归到本次范围内的服务，方便从预检回到规划页修改。
func portConflicts(ctx context.Context, tx *sql.Tx, env, product string, targets map[string]DeploymentTarget, bindings []ServiceBinding) ([]portConflict, error) {
	type socket struct {
		host string
		port int
	}
	owners := map[socket]string{}
	var clashes []portConflict
	var hosts pq.StringArray
	var ports pq.Int64Array
	for _, name := range slices.Sorted(maps.Keys(targets)) {
		t := targets[name]
		for _, host := range t.Hosts {
			port := t.portFor(host)
			if port == 0 {
				continue
			}
			addr := socket{host, port}
			if prev := owners[addr]; prev != "" {
				clashes = append(clashes, portConflict{host, name, prev, port})
			} else {
				owners[addr] = name
				hosts = append(hosts, host)
				ports = append(ports, int64(port))
			}
		}
	}
	if len(owners) == 0 {
		return nil, nil
	}
	for _, b := range bindings {
		if _, included := targets[b.ServiceName]; included || b.Port == 0 || b.TargetKind == "container" {
			continue
		}
		for _, host := range b.TargetHosts() {
			if owner := owners[socket{host, b.Port}]; owner != "" {
				clashes = append(clashes, portConflict{host, owner, b.ServiceName, b.Port})
			}
		}
	}
	// 台账与本产品的规划可能指向同一实例，每个冲突只报一次。
	seen := make(map[portConflict]bool)
	for _, c := range clashes {
		seen[c] = true
	}
	err := store.EachRow(ctx, tx, func(row *sql.Rows) error {
		var host, service, running string
		var port int
		if err := row.Scan(&host, &port, &running, &service); err != nil {
			return err
		}
		owner := owners[socket{host, port}]
		if running == product && owner == service {
			return nil
		}
		if running != product {
			service = running + "/" + service
		}
		c := portConflict{host, owner, service, port}
		if !seen[c] {
			clashes = append(clashes, c)
		}
		return nil
	}, `SELECT target_key,port,product,service_name FROM delivery_live_inventory
 WHERE environment_id=$1 AND target_kind='host' AND (target_key,port) IN (SELECT * FROM unnest($2::text[],$3::integer[]))
 ORDER BY target_key,port,product,service_name`, env, hosts, ports)
	return clashes, err
}

// Keep all candidates in the same order for the check and its input digest.
type precheckHosts struct {
	names       []string
	stageRoot   string
	artifacts   map[string][]string
	services    map[string][]string
	nodes       map[string][]precheckNode
	maintenance map[string]bool
	conflicts   []hostConflict
}

func readPrecheckHosts(ctx context.Context, q siteQueryer, envID, product string, plan precheckPlan) (precheckHosts, error) {
	h := precheckHosts{services: map[string][]string{}, nodes: map[string][]precheckNode{}, artifacts: map[string][]string{}}
	targets := plan.targets
	for _, svc := range plan.services {
		if len(svc.ArtifactRefs) > 0 {
			for _, host := range targets[svc.Name].Hosts {
				h.artifacts[host] = append(h.artifacts[host], svc.Name)
			}
		}
	}
	var hosts, names pq.StringArray
	for _, name := range slices.Sorted(maps.Keys(targets)) {
		for _, host := range targets[name].Hosts {
			hosts = append(hosts, host)
			names = append(names, name)
			h.services[host] = append(h.services[host], name)
		}
	}
	h.names = slices.Sorted(maps.Keys(h.services))
	if len(h.names) == 0 {
		return h, nil
	}
	err := store.EachRow(ctx, q, func(rows *sql.Rows) error {
		var name string
		var n precheckNode
		var stage string
		if err := rows.Scan(&name, &n.id, &n.address, &n.disabled, &n.retired, &n.registered, &n.responding, &h.stageRoot, &stage); err != nil {
			return err
		}
		if len(h.artifacts[name]) > 0 {
			n.stageBlocked = stage == agentproto.StageAccess(h.stageRoot, false)
			n.stageWritable = stage == agentproto.StageAccess(h.stageRoot, true)
		}
		h.nodes[name] = append(h.nodes[name], n)
		return nil
	}, `SELECT n.name,n.id,coalesce(n.address,''),
 n.disabled_at IS NOT NULL,`+hostref.NodeRetired("n")+`,coalesce(n.token_hash,'')<>'',`+hostref.AgentResponding("n")+`,
 e.stage_root,coalesce(n.reported_stage_access,'')
 FROM node_agents n JOIN env_environments e ON e.id=n.environment_id WHERE n.environment_id=$1 AND n.name=ANY($2) ORDER BY n.name,n.id`, envID, pq.Array(h.names))
	if err != nil {
		return h, err
	}
	err = store.EachRow(ctx, q, func(row *sql.Rows) error {
		var c hostConflict
		if err := row.Scan(&c.Host, &c.Service, &c.Product); err != nil {
			return err
		}
		h.conflicts = append(h.conflicts, c)
		return nil
	}, hostConflictSQL+`(SELECT * FROM unnest($3::text[],$4::text[]))
 ORDER BY target_key,service_name`, envID, product, hosts, names)
	return h, err
}

// Only a report needs lifecycle advisories. Read them and the identities
// together, without invalidating gates when maintenance starts or ends.
func reportPrecheckHosts(ctx context.Context, tx *sql.Tx, envID, product string, plan precheckPlan) (precheckHosts, error) {
	h, err := readPrecheckHosts(ctx, tx, envID, product, plan)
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
	for _, c := range h.conflicts {
		addItem("planning_hosts", c.Host, c.Service, "主机服务归属检查", PrecheckFailed, c.Message(), nil)
	}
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
			addItem("planning_hosts", host, label, "部署规划主机检查", PrecheckFailed, fmt.Sprintf("主机 %s 匹配到多个可用节点，请在节点管理中核对名称", host), nil)
			continue
		case !node.registered:
			addItem("node_online", host, label, "主机接入与在线检查", PrecheckFailed, fmt.Sprintf("主机 %s 节点尚未完成接入", host), nil)
			continue
		}
		if h.maintenance[node.id] {
			addItem("node_maintenance", host, label, "主机维护状态", PrecheckWarning,
				fmt.Sprintf("主机 %s 正在维护，请核对维护安排。这条提醒不阻止部署。", host), map[string]any{"nodeId": node.id})
		}
		if !node.responding {
			addItem("node_online", host, label, "主机接入与在线检查", PrecheckFailed, fmt.Sprintf("主机 %s 节点当前离线或心跳超时", host), nil)
		} else {
			addItem("node_online", host, label, "主机接入与在线检查", PrecheckPassed,
				fmt.Sprintf("hiops-agent 在线（地址 %s）", node.address),
				map[string]any{"nodeId": node.id, "address": node.address, "channel": "agent"})
			if services := h.artifacts[host]; len(services) > 0 {
				status, text := PrecheckWarning, "节点尚未核对当前制品暂存根目录。请核对节点程序账号的写入权限，稍后重新预检"
				switch {
				case !agentproto.ValidStageRoot(h.stageRoot):
					status, text = PrecheckFailed, "当前环境的制品暂存根目录无效，请在环境管理中设置可写的绝对路径"
				case node.stageBlocked:
					status, text = PrecheckFailed, "节点程序账号无法写入制品暂存根目录。请核对目录权限，或在环境管理中选用可写目录，等节点更新后重新预检"
				case node.stageWritable:
					status, text = PrecheckPassed, "节点程序账号可以写入或创建制品暂存根目录"
				}
				addItem("artifact_stage", host, strings.Join(services, ","), "制品暂存目录检查", status, text, nil)
			}
		}
	}
}
