// Package masterdata 管理一个环境的基础数据：企业下有区域，区域下有安全域，主机按它们归类。
package masterdata

import (
	"cmp"
	"context"
	"database/sql"
	"maps"
	"slices"
	"strings"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/store"
)

const (
	Enterprise = "enterprise"
	Region     = "region"
	Zone       = "security_domain"
)

// Node 是一个企业、区域或安全域。
type Node struct{ ID, ParentID, Level, Name, Code string }

// Data 是一个环境的全部基础数据。一次读完再查，避免一台主机查一遍库。
type Data []Node

func Load(ctx context.Context, q store.Queryer) (Data, error) {
	return store.Rows(ctx, q, func(row *sql.Rows, n *Node) error { return row.Scan(&n.ID, &n.ParentID, &n.Level, &n.Name, &n.Code) },
		`SELECT id,coalesce(parent_id,''),level,name,code FROM config_master_data ORDER BY name,id`)
}

// Find 在一级里按编号找；编号找不到时按编码或名称找，只有一个对得上才算。
func (d Data) Find(level, value string) *Node {
	return d.pick(value, func(n *Node) bool { return n.Level == level })
}

// FindIn 在一个区域里找安全域。不同区域的安全域常常同名。
func (d Data) FindIn(region, value string) *Node {
	return d.pick(value, func(n *Node) bool { return n.Level == Zone && n.ParentID == region })
}

func (d Data) pick(value string, among func(*Node) bool) *Node {
	if value = strings.TrimSpace(value); value == "" {
		return nil
	}
	var named []*Node
	for i := range d {
		n := &d[i]
		switch {
		case !among(n):
		case n.ID == value:
			return n
		case n.Code == value || n.Name == value:
			named = append(named, n)
		}
	}
	if len(named) != 1 {
		return nil
	}
	return named[0]
}

// Names 列出一级里全部节点的名称，重名的只列一次。
func (d Data) Names(level string) []string {
	var names []string
	for _, n := range d {
		if n.Level == level {
			names = append(names, n.Name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// Count 是一级里有多少个节点。没有时主机上可以手写这一级。
func (d Data) Count(level string) (n int) {
	for _, node := range d {
		if node.Level == level {
			n++
		}
	}
	return n
}

// 主机上记区域和安全域的字段。换归属时整组换掉，不留下上一个区域的编码或名称。
var (
	RegionKeys = []string{"region_id", "region_code", "region_name", "enterprise_id"}
	ZoneKeys   = []string{"security_area_id", "security_area", "security_area_code", "group_id", "group_name"}
)

// RegionFields 是主机归到一个区域时要写的字段。
func RegionFields(region *Node) map[string]any {
	return map[string]any{
		"region_id": region.ID, "region_code": cmp.Or(region.Code, region.Name), "region_name": region.Name,
		"enterprise_id": region.ParentID,
	}
}

// ZoneFields 是主机归到一个安全域时要写的字段，不含安全域所在的区域。
func ZoneFields(zone *Node) map[string]any {
	return map[string]any{
		"security_area_id": zone.ID, "security_area": zone.ID, "security_area_code": cmp.Or(zone.Code, zone.Name),
		"group_id": zone.ID, "group_name": zone.Name,
	}
}

// Normalize 把主机上写的区域、安全域统一成基础数据里的编号、编码和名称。
// 写了安全域时区域跟着安全域走；同时写了区域的，以写的为准。
func (d Data) Normalize(host catalog.Doc) {
	pick := func(level string, keys ...string) *Node {
		for _, key := range keys {
			if node := d.Find(level, host.Str(key)); node != nil {
				return node
			}
		}
		return nil
	}
	if zone := pick(Zone, "security_area_id", "group_id", "security_area"); zone != nil {
		maps.Copy(host, ZoneFields(zone))
		maps.Copy(host, RegionFields(d.Find(Region, zone.ParentID)))
	}
	if region := pick(Region, "region_id", "region_code"); region != nil {
		maps.Copy(host, RegionFields(region))
	}
}
