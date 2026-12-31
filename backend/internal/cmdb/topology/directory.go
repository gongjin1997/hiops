package topology

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"strings"

	"hiops/internal/store"
)

// Node 是主机能挂上去的一个业务节点。
type Node struct{ ID, ParentID, Name string }

// Directory 是一个环境全部业务节点的索引，键是节点编号。
type Directory map[string]Node

// Load 读出一个环境的全部业务节点。
func Load(ctx context.Context, q store.Queryer, env string) (Directory, error) {
	nodes, err := store.Rows(ctx, q, func(row *sql.Rows, n *Node) error { return row.Scan(&n.ID, &n.ParentID, &n.Name) },
		`SELECT id,coalesce(parent_id,''),name FROM cmdb_topology_nodes WHERE environment_id=$1`, env)
	d := make(Directory, len(nodes))
	for _, n := range nodes {
		d[n.ID] = n
	}
	return d, err
}

// Path 返回从最上层到这个节点的一串节点。
func (d Directory) Path(id string) []Node {
	var path []Node
	for n, ok := d[id]; ok; n, ok = d[n.ParentID] {
		path = append(path, n)
	}
	slices.Reverse(path)
	return path
}

const separator = " / "

// Label 是节点的完整名称，从最上层写起，比如“电商 / 订单 / 网关”。
func (d Directory) Label(id string) string {
	var names []string
	for _, n := range d.Path(id) {
		names = append(names, n.Name)
	}
	return strings.Join(names, separator)
}

// Labels 列出全部节点的完整名称，按名称排好。
func (d Directory) Labels() []string {
	labels := make([]string, 0, len(d))
	for id := range maps.Keys(d) {
		labels = append(labels, d.Label(id))
	}
	slices.Sort(labels)
	return labels
}

// Locate 按人写的文字找节点：完整名称，或者没有重名的节点名称。reason 是找不到的原因。
func (d Directory) Locate(text string) (id, reason string) {
	tidy := func(text string) string {
		parts := strings.Split(text, "/")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		return strings.Join(parts, "/")
	}
	var named []string
	for _, n := range d {
		if tidy(d.Label(n.ID)) == tidy(text) {
			return n.ID, ""
		}
		if n.Name == strings.TrimSpace(text) {
			named = append(named, n.ID)
		}
	}
	switch len(named) {
	case 1:
		return named[0], ""
	case 0:
		return "", "业务拓扑里没有这个节点。请先建好，或者从最上层写起，比如“电商 / 订单 / 网关”"
	}
	return "", "有重名的业务节点，请从最上层写起，比如“电商 / 订单 / 网关”"
}
