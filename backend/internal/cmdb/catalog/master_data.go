package catalog

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"strings"

	"hiops/internal/store"
)

// MasterData 按层级和编号索引当前环境的资源分组。
type MasterData map[string]map[string]*MasterDataNode

type MasterDataNode struct {
	ID, Name, Code         string
	EnterpriseID, RegionID string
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
		var level, parent string
		if err := rows.Scan(&n.ID, &n.Name, &n.Code, &level, &parent); err != nil {
			return nil, err
		}
		switch level {
		case LevelEnterprise:
			n.EnterpriseID = n.ID
		case LevelRegion:
			n.RegionID, n.EnterpriseID = n.ID, parent
		case LevelZone:
			n.RegionID = parent
		}
		tree[level][n.ID] = &n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, zone := range tree[LevelZone] {
		if region := tree[LevelRegion][zone.RegionID]; region != nil {
			zone.EnterpriseID = region.EnterpriseID
		}
	}
	return tree, nil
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
		if (region == "" || n.RegionID == region) && (n.Name == value || n.Code == value) {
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

// 主机上记区域和安全域的字段。换归属时整组换掉，不留下上一个区域的编码或名称。
var (
	RegionKeys = []string{"region_id", "region_code", "region_name", "enterprise_id"}
	ZoneKeys   = []string{"security_area_id", "security_area", "security_area_code", "group_id", "group_name"}
)

// RegionFields 是主机归到一个区域时要写的字段。
func (m MasterData) RegionFields(region *MasterDataNode) map[string]any {
	fields := map[string]any{"region_id": region.ID, "region_code": region.Code, "region_name": region.Name}
	if region.EnterpriseID != "" {
		fields["enterprise_id"] = region.EnterpriseID
	}
	return fields
}

// ZoneFields 是主机归到一个安全域时要写的字段，不含安全域所在的区域。
func (m MasterData) ZoneFields(zone *MasterDataNode) map[string]any {
	return map[string]any{
		"security_area_id": zone.ID, "security_area": zone.ID, "security_area_code": zone.Code,
		"group_id": zone.ID, "group_name": zone.Name,
	}
}

// SeedIdleMasterDataGroup 在环境建表事务中写入内置分组。
func SeedIdleMasterDataGroup(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO config_master_data (id,app_id,source_type,source_name,code,updated_by)
 VALUES ($1,$2,'enterprise','空闲分组','free_group','system')`, store.UID(), SystemApp)
	return err
}

// Normalize 把主机上写的企业、区域、安全域统一成基础数据里的编号、编码和名称。
// 写了安全域时，区域和企业跟着安全域走；同时写了区域的，以写的为准。
func (m MasterData) Normalize(host Doc) {
	pick := func(level string, keys ...string) *MasterDataNode {
		for _, key := range keys {
			if node := m.Find(level, host.Str(key)); node != nil {
				return node
			}
		}
		return nil
	}
	if zone := pick(LevelZone, "security_area_id", "group_id", "security_area"); zone != nil {
		maps.Copy(host, m.ZoneFields(zone))
		if region := m.Find(LevelRegion, zone.RegionID); region != nil {
			maps.Copy(host, m.RegionFields(region))
		}
		if zone.EnterpriseID != "" {
			host["enterprise_id"] = zone.EnterpriseID
		}
	}
	if region := pick(LevelRegion, "region_id", "region_code"); region != nil {
		maps.Copy(host, m.RegionFields(region))
	}
	if tenant := pick(LevelEnterprise, "enterprise_id"); tenant != nil {
		host["enterprise_id"] = tenant.ID
	}
}
