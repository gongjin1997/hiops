package topology

import (
	"context"
	"maps"
	"slices"
	"strings"

	"hiops/internal/cmdb/catalog"
)

// Exists 判断编号是否属于当前应用。调用方写入引用时持有目录锁。
func Exists(ctx context.Context, q catalog.Reader, app, id string) (bool, error) {
	var found bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cmdb_topology_nodes WHERE app_id=$1 AND id=$2)`, app, id).Scan(&found)
	return found, err
}

type Node struct{ ID, ParentID, Name, Level string }

// Directory 用节点编号索引一棵业务树，主机和动态分组都按这个编号引用。
type Directory map[string]Node

func Load(ctx context.Context, q catalog.Reader, app string) (Directory, error) {
	rows, err := q.QueryContext(ctx, `SELECT id,coalesce(parent_id,''),name,level FROM cmdb_topology_nodes WHERE app_id=$1`, app)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	d := Directory{}
	for rows.Next() {
		var n Node
		if err := rows.Scan(&n.ID, &n.ParentID, &n.Name, &n.Level); err != nil {
			return nil, err
		}
		d[n.ID] = n
	}
	return d, rows.Err()
}

func (d Directory) Count(level string) int {
	count := 0
	for _, node := range d {
		if node.Level == level {
			count++
		}
	}
	return count
}

// InBranch 检查自身和全部上级。最多访问目录里的节点数，避免错误数据成环。
func (d Directory) InBranch(id, ancestor string) bool {
	for steps := 0; id != "" && steps < len(d); steps++ {
		if id == ancestor {
			return true
		}
		id = d[id].ParentID
	}
	return false
}

func (d Directory) Label(id string) string {
	var names []string
	for id != "" && len(names) < len(d) {
		node, ok := d[id]
		if !ok {
			break
		}
		names = append(names, node.Name)
		id = node.ParentID
	}
	slices.Reverse(names)
	return strings.Join(names, " / ")
}

func (d Directory) Labels() []string {
	labels := make(map[string]bool, len(d))
	for id := range d {
		labels[d.Label(id)] = true
	}
	return slices.Sorted(maps.Keys(labels))
}

// Names 仅供表格导入。整张表只建一次索引，重名处不代选。
type Names map[string]string

func tidy(text string) string {
	parts := strings.Split(text, "/")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return strings.Join(parts, "/")
}

func (d Directory) Names() Names {
	index := make(Names, 3*len(d))
	for id, node := range d {
		for _, key := range []string{id, tidy(d.Label(id)), tidy(node.Name)} {
			if prev, seen := index[key]; seen && prev != id {
				index[key] = ""
			} else {
				index[key] = id
			}
		}
	}
	return index
}

func (n Names) Locate(text string) (string, string) {
	id, ok := n[tidy(text)]
	if !ok {
		return "", "业务拓扑里没有这个节点。请先建好，或者从最上层写起，比如“电商 / 订单 / 网关”"
	}
	if id == "" {
		return "", "有重名的业务节点，请写唯一的完整路径或填写业务节点编号"
	}
	return id, ""
}
