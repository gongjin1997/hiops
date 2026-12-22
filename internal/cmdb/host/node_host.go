package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"hiops/internal/audit"
	"hiops/internal/cmdb/catalog"
)

// 主机资产是平台里唯一的主机身份（重构方案 6.1），部署规划、业务拓扑、作业都从它选主机。
// 所以机器接入 Go Agent 后要有对应的主机资产（决策 D77）：首次接入成功时登记，
// 已经在线但还没有主机资产的节点由资产上报补上。

// NodeMachine is the Go Agent node whose host asset is looked up or created.
type NodeMachine struct {
	ID, Name, Address, Environment string
}

// NodeHostConflict says why a node cannot have its host asset. Field is the
// enrollment field to correct, Message is shown to the user as is.
type NodeHostConflict struct {
	Field, Message string
}

func (e *NodeHostConflict) Error() string { return e.Message }

// NodeHost returns the asset in use that belongs to this node, or nil when the
// machine is not registered yet. The asset already linked to the node wins;
// otherwise both the name and the address must be the same, because planning
// and execution find a host's node by its exact name.
func NodeHost(ctx context.Context, q catalog.Reader, app string, node NodeMachine) (catalog.Doc, error) {
	address, err := netip.ParseAddr(strings.TrimSpace(node.Address))
	if err != nil {
		return nil, &NodeHostConflict{Field: "address", Message: "请提供确切的主机 IP 地址"}
	}
	if name := catalog.JavaLength(node.Name); name == 0 || name > catalog.MaxHostNameLen || !catalog.HostNamePattern.MatchString(node.Name) {
		return nil, &NodeHostConflict{Field: "name", Message: fmt.Sprintf("主机名须为 1 至 %d 个字符，只能由字母、数字、点、下划线和短横线组成", catalog.MaxHostNameLen)}
	}
	rows, err := q.QueryContext(ctx, `SELECT payload FROM cmdb_instances WHERE kind=$1 AND payload->>'appid'=$2
 AND (payload->>'go_node_id'=$3 OR lower(payload->>'host_name')=lower($4) OR payload->>'host_innerip'=$5 OR strpos(payload->>'host_innerip',':')>0)
 ORDER BY id`, catalog.HostKind, app, node.ID, node.Name, address.Unmap().String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var match catalog.Doc
	var conflict *NodeHostConflict
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		var doc catalog.Doc
		if err = json.Unmarshal(raw, &doc); err != nil {
			return nil, err
		}
		if catalog.IsHostDocRetired(doc) {
			continue // A-01：退役主机的名称和地址可以再登记
		}
		if node.ID != "" && doc.Str("go_node_id") == node.ID {
			return doc, rows.Err()
		}
		name, other := doc.Str("host_name"), doc.Str("host_innerip")
		registered, parseErr := netip.ParseAddr(other)
		sameAddress := parseErr == nil && registered.Unmap() == address.Unmap()
		switch {
		case name == node.Name && sameAddress:
			match = doc
		case sameAddress:
			conflict = &NodeHostConflict{Field: "name", Message: fmt.Sprintf("主机资产里 %s 的主机名是 %s，和这里的 %s 不一致。请核对；那条主机资产已经过时的，先删除它再接入", other, name, node.Name)}
		case strings.EqualFold(name, node.Name):
			conflict = &NodeHostConflict{Field: "address", Message: fmt.Sprintf("主机资产里 %s 的 IP 地址是 %s，和这里的 %s 不一致。请核对；那条主机资产已经过时的，先删除它再接入", name, other, address.Unmap())}
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if match == nil && conflict != nil {
		return nil, conflict
	}
	return match, nil
}

// EnsureNodeHostTx returns the id of the node's host asset and registers the
// machine when it has none. The caller holds the catalog lock and has selected
// the environment's CMDB tables; actorType is empty for a person.
func EnsureNodeHostTx(ctx context.Context, tx *sql.Tx, project, app, actorType, actor string, node NodeMachine) (id string, created bool, err error) {
	doc, err := NodeHost(ctx, tx, app, node)
	if err != nil || doc != nil {
		return doc.Str("id"), false, err
	}
	doc, err = SaveManagedHostWithSource(ctx, tx, project, app, actor, catalog.Doc{
		"host_name": node.Name, "host_innerip": node.Address,
		"go_node_id": node.ID, "go_node_environment": node.Environment,
		"status": true, "agent": true, "agent_status": "true",
	}, catalog.FieldSourceCollected)
	if err != nil {
		return "", false, err
	}
	const action = "cmdb.host.create"
	return doc.Str("id"), true, audit.RecordEnv(ctx, tx, audit.Event{
		ProjectID: project, ActorType: actorType, ActorID: actor, Action: action,
		ResourceType: audit.InferResourceType(action), ResourceID: doc.Str("id"), Outcome: "success",
		Detail: map[string]any{"name": node.Name, "address": node.Address, "nodeId": node.ID, "source": "agent"},
	})
}

// RegisterReportingNodeTx registers a node that reports but has no host asset
// (D77). It does not wait for the catalog lock: the caller's outer transaction
// holds the node row, and the next report tries again.
func RegisterReportingNodeTx(ctx context.Context, tx *sql.Tx, project, app string, node NodeMachine) (bool, error) {
	var locked bool
	if err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(hashtext($1))", catalog.CatalogLockKey(app)).Scan(&locked); err != nil || !locked {
		return false, err
	}
	_, created, err := EnsureNodeHostTx(ctx, tx, project, app, "system", "system", node)
	var conflict *NodeHostConflict
	if errors.As(err, &conflict) {
		return false, nil
	}
	return created, err
}
