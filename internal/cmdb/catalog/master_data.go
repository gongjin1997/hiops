package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// MasterDataNode represents a normalized enterprise/region/security_domain node read
// directly from the single master-data store (config_master_data).
type MasterDataNode struct {
	SourceID     string
	SourceName   string
	SourceType   string
	Code         string
	AppID        string
	ParentID     string
	GrandID      string
	Level        string // LevelTenant、LevelRegion、LevelZone，或者空
	EnterpriseID string
	RegionID     string
	Payload      doc
}

// MasterData 是一个环境的企业、区域、安全域。一次读完再查，避免一台主机查一遍库。
type MasterData []MasterDataNode

const (
	LevelTenant = "m_tenant"
	LevelRegion = "m_region"
	LevelZone   = "m_security_area"
)

func masterDataRawCode(payload doc) string {
	if obj, ok := payload["sourceObj"].(map[string]any); ok {
		if v := strings.TrimSpace(JavaValue(obj["data"])); v != "" {
			return v
		}
	}
	if v := strings.TrimSpace(payload.Str("account_id")); v != "" {
		return v
	}
	// The environment master-data API stores code directly. Preserve the
	// precedence of recorded values on rows imported from earlier versions.
	if v := strings.TrimSpace(payload.Str("code")); v != "" {
		return v
	}
	return strings.TrimSpace(payload.Str("sourceName"))
}

func masterDataLevel(sourceType, parentID string) string {
	switch strings.ToLower(strings.TrimSpace(sourceType)) {
	case "enterprise", "tenant", "company":
		return "m_tenant"
	case "region":
		return "m_region"
	case "security_domain", "security_area", "security_zone":
		return "m_security_area"
	case "account":
		return ""
	default:
		if strings.TrimSpace(parentID) == "default" {
			return "m_tenant"
		}
		return ""
	}
}

// LoadMasterData 读出当前应用能用的基础数据，并算好每个节点属于哪个企业、哪个区域。
func LoadMasterData(ctx context.Context, q reader, app string) (MasterData, error) {
	query := `SELECT id, payload FROM config_master_data WHERE true`
	args := []any{}
	if HasText(app) {
		query += ` AND (payload->>'appId' IN ('cmdb_system',$1) OR coalesce(payload->>'appId','')='')`
		args = append(args, app)
	}
	query += ` ORDER BY sequence ASC, id ASC LIMIT 9999`
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	nodes := make([]MasterDataNode, 0)
	byID := make(map[string]int)
	for rows.Next() {
		var id string
		var raw []byte
		if err = rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var payload doc
		if err = json.Unmarshal(raw, &payload); err != nil {
			return nil, err
		}
		sourceID := strings.TrimSpace(payload.Str("sourceId"))
		if sourceID == "" {
			sourceID = id
		}
		parentID := strings.TrimSpace(payload.Str("sourceParentId"))
		grandID := strings.TrimSpace(payload.Str("sourceGrandId"))
		sourceType := strings.TrimSpace(payload.Str("sourceType"))
		node := MasterDataNode{
			SourceID:   sourceID,
			SourceName: strings.TrimSpace(payload.Str("sourceName")),
			SourceType: sourceType,
			Code:       masterDataRawCode(payload),
			AppID:      strings.TrimSpace(payload.Str("appId")),
			ParentID:   parentID,
			GrandID:    grandID,
			Level:      masterDataLevel(sourceType, parentID),
			Payload:    payload,
		}
		if node.SourceName == "" {
			node.SourceName = node.Code
		}
		byID[sourceID] = len(nodes)
		nodes = append(nodes, node)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}

	// Resolve effective enterprise and region ancestry (supporting both 3-level
	// enterprise -> region -> security_domain and 4-level enterprise -> account -> region -> security_domain).
	findAncestor := func(startID, wantLevel string) string {
		cur := startID
		visited := map[string]bool{}
		for cur != "" && cur != "default" && !visited[cur] {
			visited[cur] = true
			idx, ok := byID[cur]
			if !ok {
				break
			}
			n := nodes[idx]
			if n.Level == wantLevel {
				return n.SourceID
			}
			if n.ParentID != "" && n.ParentID != "default" {
				cur = n.ParentID
			} else {
				cur = n.GrandID
			}
		}
		return ""
	}
	for i := range nodes {
		switch nodes[i].Level {
		case "m_tenant":
			nodes[i].EnterpriseID = nodes[i].SourceID
		case "m_region":
			ent := findAncestor(nodes[i].ParentID, "m_tenant")
			if ent == "" && nodes[i].GrandID != "" {
				ent = findAncestor(nodes[i].GrandID, "m_tenant")
			}
			if ent == "" && nodes[i].ParentID != "" && nodes[i].ParentID != "default" {
				ent = nodes[i].ParentID
			}
			nodes[i].EnterpriseID = ent
			nodes[i].RegionID = nodes[i].SourceID
		case "m_security_area":
			reg := findAncestor(nodes[i].ParentID, "m_region")
			if reg == "" && nodes[i].ParentID != "" && nodes[i].ParentID != "default" {
				reg = nodes[i].ParentID
			}
			nodes[i].RegionID = reg
			ent := findAncestor(nodes[i].ParentID, "m_tenant")
			if ent == "" && nodes[i].GrandID != "" {
				ent = findAncestor(nodes[i].GrandID, "m_tenant")
			}
			nodes[i].EnterpriseID = ent
		}
	}
	return nodes, nil
}

// Find 按编号找一个节点；编号找不到时按编码或名称找，只有一个对得上才算。
func (m MasterData) Find(level, value string) *MasterDataNode {
	if value = strings.TrimSpace(value); value == "" {
		return nil
	}
	var byLabel []*MasterDataNode
	for i := range m {
		node := &m[i]
		if node.Level != level {
			continue
		}
		if node.SourceID == value {
			return node
		}
		if node.Code == value || node.SourceName == value {
			byLabel = append(byLabel, node)
		}
	}
	if len(byLabel) != 1 {
		return nil
	}
	return byLabel[0]
}

// Names 列出某一级全部节点的名称，按名称排好，重名的只列一次。
func (m MasterData) Names(level string) []string {
	var names []string
	for _, node := range m {
		if node.Level == level && node.SourceName != "" {
			names = append(names, node.SourceName)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// FindIn 在一个区域里按名称找安全域。不同区域的安全域常常同名。
func (m MasterData) FindIn(region, name string) *MasterDataNode {
	at := slices.IndexFunc(m, func(n MasterDataNode) bool {
		return n.Level == LevelZone && n.RegionID == region && (n.SourceName == name || n.Code == name)
	})
	if region == "" || at < 0 {
		return nil
	}
	return &m[at]
}

// Has 表示这个环境有没有启用这一级基础数据。没启用时允许手写。
func (m MasterData) Has(level string) bool {
	return slices.ContainsFunc(m, func(n MasterDataNode) bool { return n.Level == level })
}

// 主机上记区域和安全域的字段。换归属时整组换掉，不留下上一个区域的编码或名称。
var (
	RegionKeys = []string{"region_id", "region_code", "region_name", "enterprise_id"}
	ZoneKeys   = []string{"security_area_id", "security_area", "security_area_code", "group_id", "group_name"}
)

// RegionFields 是主机归到一个区域时要写的字段。
func (m MasterData) RegionFields(region *MasterDataNode) map[string]any {
	fields := map[string]any{"region_id": region.SourceID, "region_code": region.Code, "region_name": region.SourceName}
	if region.EnterpriseID != "" {
		fields["enterprise_id"] = region.EnterpriseID
	}
	return fields
}

// ZoneFields 是主机归到一个安全域时要写的字段，不含安全域所在的区域。
func (m MasterData) ZoneFields(zone *MasterDataNode) map[string]any {
	return map[string]any{
		"security_area_id": zone.SourceID, "security_area": zone.SourceID, "security_area_code": zone.Code,
		"group_id": zone.SourceID, "group_name": zone.SourceName,
	}
}

func SeedIdleMasterDataGroup(ctx context.Context, tx *sql.Tx) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM config_master_data
		WHERE payload->>'appId'=$1 AND payload->'sourceObj'->>'data'='free_group'
	)`, systemApp).Scan(&exists); err != nil || exists {
		return err
	}
	group := Where(bizCatalog)
	group.Match("appid", systemApp)
	group.Match("objId", "m_tenant")
	group.Match("objName", "空闲分组")
	existing, err := First(ctx, tx, group)
	if err != nil {
		return err
	}
	id := NewID(false)
	if existing != nil && existing.Str("instId") != "" {
		id = existing.Str("instId")
	}
	if existing == nil {
		if err := Persist(ctx, tx, bizCatalog, doc{"id": NewID(true), "instId": id, "objId": "m_tenant", "objName": "空闲分组", "appid": systemApp, "type": 1, "groupType": 0}, true); err != nil {
			return err
		}
	}
	now := Stamp()
	metaDoc := doc{
		"sourceId":         id,
		"sourceName":       "空闲分组",
		"appId":            systemApp,
		"sourceType":       "enterprise",
		"isUsed":           "yes",
		"isShare":          "yes",
		"sourceParentId":   "default",
		"sourceParentCode": "default",
		"sourceGrandId":    "",
		"sourceGrandCode":  "",
		"sourceObj":        doc{"data": "free_group"},
		"type":             "0",
		"createBy":         "system",
		"createDate":       now,
		"lastUpdateBy":     "system",
		"lastUpdateDate":   now,
	}
	raw, err := json.Marshal(metaDoc)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO config_master_data(id,payload) VALUES($1,$2::jsonb) ON CONFLICT (id) DO NOTHING`, id, string(raw))
	return err
}

// Normalize 把主机上写的企业、区域、安全域统一成基础数据里的编号、编码和名称。
// 写了安全域时，区域和企业跟着安全域走；同时写了区域的，以写的为准。
func (m MasterData) Normalize(host doc) {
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
	if tenant := pick(LevelTenant, "enterprise_id"); tenant != nil {
		host["enterprise_id"] = tenant.SourceID
	}
}
