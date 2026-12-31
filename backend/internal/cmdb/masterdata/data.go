// Package masterdata 管理一个环境的基础数据：企业下有区域，区域下有安全域，主机按它们归类。
package masterdata

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/store"
)

const (
	Enterprise = "enterprise"
	Region     = "region"
	Zone       = "security_domain"
)

// Node 是一个企业、区域或安全域。
type Node struct{ ID, ParentID, Level, Name string }

// Data 是一个环境的全部基础数据。一次读完再查，避免一台主机查一遍库。
type Data []Node

func Load(ctx context.Context, q store.Queryer, env string) (Data, error) {
	return store.Rows(ctx, q, func(row *sql.Rows, n *Node) error { return row.Scan(&n.ID, &n.ParentID, &n.Level, &n.Name) },
		`SELECT id,coalesce(parent_id,''),level,name FROM config_master_data WHERE environment_id=$1 ORDER BY name,id`, env)
}

// Find 在一级里按编号找。
func (d Data) Find(level, id string) *Node {
	return d.first(func(n Node) bool { return n.Level == level && n.ID == id })
}

func (d Data) first(match func(Node) bool) *Node {
	if i := slices.IndexFunc(d, match); i >= 0 {
		return &d[i]
	}
	return nil
}

// Named 按人写的名称找，只有一个对得上才算。region 不为空时只在这个区域里找安全域：不同区域的安全域常常同名。
func (d Data) Named(level, name, region string) *Node {
	var found *Node
	for i, n := range d {
		if n.Level != level || n.Name != strings.TrimSpace(name) || region != "" && n.ParentID != region {
			continue
		}
		if found != nil {
			return nil
		}
		found = &d[i]
	}
	return found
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

// Location 是核对过的归属地：区域和区域里的安全域。
type Location struct{ RegionID, ZoneID string }

// Locate 核对区域和安全域。只给安全域时区域跟着安全域走；安全域不在区域里时不行。
// regionField、zoneField 是出错时标到的输入框。
func (d Data) Locate(region, zone, regionField, zoneField string) (Location, error) {
	if region != "" && d.Find(Region, region) == nil {
		return Location{}, httpx.OneField(regionField, "区域不存在，请刷新后重新选择")
	}
	if zone == "" {
		return Location{RegionID: region}, nil
	}
	node := d.Find(Zone, zone)
	switch {
	case node == nil:
		return Location{}, httpx.OneField(zoneField, "安全域不存在，请刷新后重新选择")
	case region != "" && node.ParentID != region:
		return Location{}, httpx.OneField(zoneField, "安全域不在所选区域里")
	}
	return Location{RegionID: node.ParentID, ZoneID: zone}, nil
}
