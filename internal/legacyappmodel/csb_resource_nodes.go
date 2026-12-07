package legacyappmodel

import (
	"context"
	"database/sql"
	"slices"

	"github.com/lib/pq"
)

// Name-only values are supported by the original run-group form. Resolve
// them from this environment's enrolled nodes and remember that identity
// until the modifying request is handed to the provider.
type resourceNode struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Address string `json:"address"`
}

const csbNodeChanged CSBStackOutcome = "node-changed-before-submit"

var errResourceNodeSelection = modelError("ELB 后端主机在本环境中缺少唯一有效登记或其地址已变化")

func (s service) resourceNodes(ctx context.Context, tx *sql.Tx, app string, names []string, lock bool) ([]resourceNode, error) {
	if s.parameterEnvironment == "" || s.parameterApp != app || len(names) > 1000 {
		return nil, errResourceNodeSelection
	}
	q := `SELECT id,name,address FROM nodes WHERE project_id=$1 AND name=ANY($2) AND disabled_at IS NULL ORDER BY name,id`
	if lock {
		q += " FOR SHARE"
	}
	rows, err := tx.QueryContext(ctx, q, s.parameterEnvironment, pq.Array(names))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var nodes []resourceNode
	for rows.Next() {
		var node resourceNode
		if err := rows.Scan(&node.ID, &node.Name, &node.Address); err != nil {
			return nil, err
		}
		if node.Address == "" || len(nodes) > 0 && nodes[len(nodes)-1].Name == node.Name {
			return nil, errResourceNodeSelection
		}
		nodes = append(nodes, node)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(nodes) != len(names) {
		return nil, errResourceNodeSelection
	}
	return nodes, nil
}

func nameOnlyBackends(hosts []document) []string {
	var names []string
	for _, host := range hosts {
		if raw := host["ip"]; raw == nil || raw == "" {
			names = append(names, host.string("hostName"))
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func (s service) bindResourceNodes(ctx context.Context, tx *sql.Tx, app string, point document) ([]resourceNode, error) {
	if point.string("stepType") != cloudELBStep {
		return nil, nil
	}
	hosts, ok := cloudELBObjects(point["relatedEc2"])
	if !ok {
		return nil, errCloudELBInput
	}
	names := nameOnlyBackends(hosts)
	if len(names) == 0 {
		return nil, nil
	}
	nodes, err := s.resourceNodes(ctx, tx, app, names, false)
	if err != nil {
		return nil, err
	}
	addresses := make(map[string]string, len(nodes))
	for _, node := range nodes {
		addresses[node.Name] = node.Address
	}
	projected := make([]document, len(hosts))
	for i, host := range hosts {
		name, ip := host.string("hostName"), host.string("ip")
		if ip == "" {
			ip = addresses[name]
		}
		projected[i] = document{"hostName": name, "ip": ip}
	}
	point["relatedEc2"] = projected
	return nodes, nil
}

func (s service) checkResourceNodes(ctx context.Context, tx *sql.Tx, app string, expected []resourceNode) error {
	if len(expected) == 0 {
		return nil
	}
	names := make([]string, len(expected))
	for i, node := range expected {
		names[i] = node.Name
	}
	current, err := s.resourceNodes(ctx, tx, app, names, true)
	if err != nil {
		return err
	}
	if !slices.Equal(current, expected) {
		return errResourceNodeSelection
	}
	return nil
}
