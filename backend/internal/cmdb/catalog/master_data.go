package catalog

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"hiops/internal/store"
)

// MasterData 按层级和编号索引当前环境的资源分组。
type MasterData map[string]map[string]*MasterDataNode

type MasterDataNode struct {
	ID, Name, Code, ParentID string
}

const (
	LevelEnterprise = "enterprise"
	LevelRegion     = "region"
	LevelZone       = "security_domain"
)

// LoadMasterData 与配置中心共用同一张表。主机列表按编号查，不逐台遍历资源树。
func LoadMasterData(ctx context.Context, q Reader, app string) (MasterData, error) {
	rows, err := q.QueryContext(ctx, `SELECT id,source_name,code,source_type,COALESCE(parent_id,'')
 FROM config_master_data WHERE app_id IN ($1,$2)`, app, SystemApp)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tree := MasterData{LevelEnterprise: {}, LevelRegion: {}, LevelZone: {}}
	for rows.Next() {
		var n MasterDataNode
		var level string
		if err := rows.Scan(&n.ID, &n.Name, &n.Code, &level, &n.ParentID); err != nil {
			return nil, err
		}
		tree[level][n.ID] = &n
	}
	return tree, rows.Err()
}

// Find 优先按编号查找。导入时也可用唯一的名称或编码。
func (m MasterData) Find(level, value string) *MasterDataNode {
	value = strings.TrimSpace(value)
	if n := m[level][value]; n != nil || value == "" {
		return n
	}
	return uniqueMatch(m[level], value, "")
}

func uniqueMatch(nodes map[string]*MasterDataNode, value, region string) *MasterDataNode {
	var hit *MasterDataNode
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
func (m MasterData) Names(level string) []string {
	names := make([]string, 0, len(m[level]))
	for _, n := range m[level] {
		names = append(names, n.Name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func (m MasterData) FindIn(region, name string) *MasterDataNode {
	if region == "" || name == "" {
		return nil
	}
	return uniqueMatch(m[LevelZone], name, region)
}

// SeedIdleMasterDataGroup 在环境建表事务中写入内置分组。
func SeedIdleMasterDataGroup(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO config_master_data (id,app_id,source_type,source_name,code,updated_by)
 VALUES ($1,$2,'enterprise','空闲分组','free_group','system')`, store.UID(), SystemApp)
	return err
}
