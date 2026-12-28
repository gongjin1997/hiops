package topology

import (
	"cmp"
	"context"
	"database/sql"
	"maps"
	"slices"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/cmdb/catalog"
)

// Exists 判断编号是否属于当前应用。调用方写入引用时持有目录锁。
func Exists(ctx context.Context, q catalog.Reader, app, id string) (bool, error) {
	var found bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cmdb_topology_nodes
 WHERE id=$1 AND payload->>'appid'=$2)`, id, app).Scan(&found)
	return found, err
}

// Node 是主机能挂上去的一个业务节点。
type Node struct{ ID, Name, Level string }

// Directory 是一个环境全部业务节点的索引，用来算一台主机挂在哪个节点上。
type Directory struct {
	byID    map[string]Node
	byName  map[string][]Node
	parent  map[string]string // 节点编号到父节点编号
	members map[string]Node   // 节点自己列了主机编号的旧写法
}

// Load 读出一个环境的全部业务节点，旧版内嵌的子节点也算。
func Load(ctx context.Context, q catalog.Reader, env, app string) (Directory, error) {
	d := Directory{byID: map[string]Node{}, byName: map[string][]Node{}, parent: map[string]string{}, members: map[string]Node{}}
	rows, err := q.QueryContext(ctx, `SELECT t.id,t.payload FROM cmdb_topology_nodes t WHERE `+visible("t")+` ORDER BY t.seq,t.id`, app, env)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var raw []byte
		if err = rows.Scan(&id, &raw); err != nil {
			return d, err
		}
		d.add(readNode(id, raw), "", 0)
	}
	return d, rows.Err()
}

func (d Directory) add(doc map[string]any, above string, depth int) {
	node := Node{ID: catalog.FirstText(doc, "id", "instId", "inst_id"), Name: catalog.FirstText(doc, "name"), Level: catalog.FirstText(doc, "level")}
	if node.ID != "" {
		if up := catalog.FirstText(doc, "parentId", "parent_id"); up != "" {
			above = up
		}
		d.parent[node.ID] = above
		for _, key := range []string{"id", "instId", "inst_id"} {
			if ref := catalog.FirstText(doc, key); ref != "" {
				if _, taken := d.byID[ref]; !taken {
					d.byID[ref] = node
				}
			}
		}
		if node.Name != "" {
			d.byName[node.Name] = append(d.byName[node.Name], node)
		}
		hosts, _ := doc["hostIds"].([]any)
		for _, entry := range hosts {
			if host, ok := entry.(string); ok {
				d.members[host] = node
			}
		}
	}
	children, _ := doc["child"].([]any)
	if depth >= maxNested {
		return
	}
	for _, entry := range children {
		if child, ok := entry.(map[string]any); ok {
			d.add(child, node.ID, depth+1)
		}
	}
}

// Find 按编号找节点；编号对不上时按名称找，重名的不算。
func (d Directory) Find(ref string) (Node, bool) {
	ref = strings.TrimSpace(ref)
	if node, ok := d.byID[ref]; ok && ref != "" {
		return node, true
	}
	if named := d.byName[ref]; len(named) == 1 {
		return named[0], true
	}
	return Node{}, false
}

// Count 返回某一层级有多少个节点。
func (d Directory) Count(level string) int {
	ids := map[string]bool{}
	for _, node := range d.byID {
		if node.Level == level {
			ids[node.ID] = true
		}
	}
	return len(ids)
}

// InBranch 检查节点自身和全部上级，匹配主机时无需逐条构造路径和名称列表。
func (d Directory) InBranch(id, ancestor string) bool {
	for steps := 0; id != "" && steps < len(d.parent); steps++ {
		if id == ancestor {
			return true
		}
		id = d.parent[id]
	}
	return false
}

// Path 返回从最上层到这个节点的一串节点。断了链的从断的地方开始。
func (d Directory) Path(id string) []Node {
	var path []Node
	for range maxNested + 1 {
		node, ok := d.byID[id]
		if !ok || slices.Contains(path, node) {
			break
		}
		path = append(path, node)
		id = d.parent[node.ID]
	}
	slices.Reverse(path)
	return path
}

// Label 是节点的完整名称，从最上层写起，比如“电商 / 订单 / 网关”。
func (d Directory) Label(id string) string {
	var names []string
	for _, node := range d.Path(id) {
		names = append(names, cmp.Or(node.Name, node.ID))
	}
	return strings.Join(names, separator)
}

const separator = " / "

// Labels 列出全部节点的完整名称，按名称排好。
func (d Directory) Labels() []string {
	seen := map[string]bool{}
	for _, node := range d.byID {
		seen[d.Label(node.ID)] = true
	}
	return slices.Sorted(maps.Keys(seen))
}

// Locate 按人写的文字找节点：完整名称、编号，或者没有重名的节点名称。reason 是找不到的原因。
func (d Directory) Locate(text string) (node Node, reason string) {
	tidy := func(text string) string {
		parts := strings.Split(text, "/")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		return strings.Join(parts, "/")
	}
	found := map[string]Node{}
	for _, node := range d.byID {
		if tidy(d.Label(node.ID)) == tidy(text) {
			found[node.ID] = node
		}
	}
	switch {
	case len(found) == 1:
		for _, node := range found {
			return node, ""
		}
	case len(found) > 1:
		return Node{}, "业务拓扑里有不止一个“" + text + "”，请先把名称改开"
	}
	if node, ok := d.Find(text); ok {
		return node, ""
	}
	if len(d.byName[strings.TrimSpace(text)]) > 1 {
		return Node{}, "有重名的业务节点，请从最上层写起，比如“电商 / 订单 / 网关”"
	}
	return Node{}, "业务拓扑里没有这个节点。请先建好，或者从最上层写起，比如“电商 / 订单 / 网关”"
}

// Of 返回主机挂在哪个节点上。
func (d Directory) Of(host catalog.Doc) (Node, bool) {
	if node, ok := d.members[host.Str("id")]; ok {
		return node, true
	}
	for _, key := range hostKeys {
		if node, ok := d.Find(host.Str(key)); ok {
			return node, true
		}
	}
	return Node{}, false
}

// hostKeys 是主机上指向业务节点的字段。只写第一个，后面的是旧写法。
var hostKeys = []string{"topology_node", "topologyNode", "business_group", "businessGroup"}

// Put 把主机挂到一个节点上，node 为空时从业务拓扑里拿下来。只改 host，不写库。
func Put(host catalog.Doc, node string) {
	for _, key := range hostKeys {
		delete(host, key)
	}
	if node != "" {
		host["topology_node"] = node
	}
}

// Detach 把这些主机从节点自己列的名单里去掉，之后以主机上写的为准。
func Detach(ctx context.Context, tx *sql.Tx, env, app string, hosts []string) error {
	_, err := tx.ExecContext(ctx, `UPDATE cmdb_topology_nodes t SET payload=jsonb_set(payload,'{hostIds}',
 COALESCE((SELECT jsonb_agg(h ORDER BY n) FROM jsonb_array_elements(payload->'hostIds') WITH ORDINALITY e(h,n) WHERE NOT h #>> '{}' = ANY($3)),'[]'))
 WHERE `+visible("t")+` AND jsonb_typeof(payload->'hostIds')='array' AND payload->'hostIds' ?| $3`, app, env, pq.Array(hosts))
	return err
}
