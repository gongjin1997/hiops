// Package masterdata 管理当前环境的企业、区域和安全域。
package masterdata

import (
	"context"
	"slices"
	"strings"

	"hiops/internal/store"
)

// Data 按层级和编号索引当前环境的资源分组。
type Data map[string]map[string]*Node

type Node struct {
	ID, Name, Code, ParentID string
}

const (
	Enterprise = "enterprise"
	Region     = "region"
	Zone       = "security_domain"
)

// Load 与配置中心共用同一张表。主机列表按编号查，不逐台遍历资源树。
func Load(ctx context.Context, q store.Queryer) (Data, error) {
	rows, err := q.QueryContext(ctx, `SELECT id,name,code,level,COALESCE(parent_id,'')
 FROM config_master_data`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tree := Data{Enterprise: {}, Region: {}, Zone: {}}
	for rows.Next() {
		var n Node
		var level string
		if err := rows.Scan(&n.ID, &n.Name, &n.Code, &level, &n.ParentID); err != nil {
			return nil, err
		}
		tree[level][n.ID] = &n
	}
	return tree, rows.Err()
}

// Find 优先按编号查找。导入时也可用唯一的名称或编码。
func (m Data) Find(level, value string) *Node {
	value = strings.TrimSpace(value)
	if n := m[level][value]; n != nil || value == "" {
		return n
	}
	return uniqueMatch(m[level], value, "")
}

func uniqueMatch(nodes map[string]*Node, value, region string) *Node {
	var hit *Node
	for _, n := range nodes {
		if (region == "" || n.ParentID == region) && (n.Name == value || n.Code == value) {
			if hit != nil {
				return nil
			}
			hit = n
		}
	}
	return hit
}

// Names 列出某一级全部节点的名称，按名称排好，重名的只列一次。
func (m Data) Names(level string) []string {
	names := make([]string, 0, len(m[level]))
	for _, n := range m[level] {
		names = append(names, n.Name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func (m Data) FindIn(region, name string) *Node {
	name = strings.TrimSpace(name)
	if region == "" || name == "" {
		return nil
	}
	if n := m[Zone][name]; n != nil && n.ParentID == region {
		return n
	}
	return uniqueMatch(m[Zone], name, region)
}
