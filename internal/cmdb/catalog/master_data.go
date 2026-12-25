package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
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
	Level        string // "m_tenant", "m_region", "m_security_area", or ""
	EnterpriseID string
	RegionID     string
	Payload      doc
}

// MasterDataMigrationReport summarizes migrating legacy CMDB master-data copies
// (cmdb_m_tenant_t, cmdb_m_region_t, cmdb_m_security_area_t) into master data (方案 6.13).
type MasterDataMigrationReport struct {
	AddedMasterNodes  []string `json:"addedMasterNodes,omitempty"`
	UpdatedHosts      int      `json:"updatedHosts"`
	UpdatedRules      int      `json:"updatedRules"`
	DeletedCMDBCopies int      `json:"deletedCmdbCopies"`
}

func MasterDataTableExists(ctx context.Context, q reader) bool {
	var ok bool
	if err := q.QueryRowContext(ctx, `SELECT to_regclass('config_master_data') IS NOT NULL`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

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

func ReadMasterDataNodes(ctx context.Context, q reader, app string) ([]MasterDataNode, error) {
	if !MasterDataTableExists(ctx, q) {
		return nil, nil
	}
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

// resolveMasterDataNode resolves a sourceId or code to its canonical MasterDataNode for the given level.
func ResolveMasterDataNode(ctx context.Context, q reader, app, level, value string) (*MasterDataNode, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	nodes, err := ReadMasterDataNodes(ctx, q, app)
	if err != nil {
		return nil, err
	}
	for i := range nodes {
		if nodes[i].Level == level && nodes[i].SourceID == value {
			return &nodes[i], nil
		}
	}
	var fallback *MasterDataNode
	for i := range nodes {
		if nodes[i].Level == level && (nodes[i].Code == value || nodes[i].SourceName == value) {
			if fallback != nil {
				return nil, nil // ambiguous code/name
			}
			n := nodes[i]
			fallback = &n
		}
	}
	return fallback, nil
}

func HasMasterDataLevel(ctx context.Context, q reader, app, level string) (bool, error) {
	nodes, err := ReadMasterDataNodes(ctx, q, app)
	if err != nil {
		return false, err
	}
	for _, n := range nodes {
		if n.Level == level {
			return true, nil
		}
	}
	return false, nil
}

func SeedIdleMasterDataGroup(ctx context.Context, tx *sql.Tx) error {
	if !MasterDataTableExists(ctx, tx) {
		return nil
	}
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

// normalizeHostMasterDataRefs resolves enterprise/region/security_domain references on a
// host doc against master data when matching nodes exist.
func NormalizeHostMasterDataRefs(ctx context.Context, q reader, app string, host doc) error {
	if host == nil || !MasterDataTableExists(ctx, q) {
		return nil
	}
	// Resolve security domain first (by security_area_id, group_id, or security_area).
	for _, field := range []string{"security_area_id", "group_id", "security_area"} {
		val := strings.TrimSpace(host.Str(field))
		if val == "" {
			continue
		}
		node, err := ResolveMasterDataNode(ctx, q, app, "m_security_area", val)
		if err != nil {
			return err
		}
		if node != nil {
			host["security_area_id"] = node.SourceID
			host["group_id"] = node.SourceID
			host["group_name"] = node.SourceName
			host["security_area"] = node.SourceID
			host["security_area_code"] = node.Code
			if node.RegionID != "" {
				if reg, err := ResolveMasterDataNode(ctx, q, app, "m_region", node.RegionID); err == nil && reg != nil {
					host["region_id"] = reg.SourceID
					host["region_code"] = reg.Code
					host["region_name"] = reg.SourceName
				}
			}
			if node.EnterpriseID != "" {
				host["enterprise_id"] = node.EnterpriseID
			}
			break
		}
	}
	// Resolve region if explicitly set.
	for _, field := range []string{"region_id", "region_code"} {
		val := strings.TrimSpace(host.Str(field))
		if val == "" {
			continue
		}
		node, err := ResolveMasterDataNode(ctx, q, app, "m_region", val)
		if err != nil {
			return err
		}
		if node != nil {
			host["region_id"] = node.SourceID
			host["region_code"] = node.Code
			host["region_name"] = node.SourceName
			if node.EnterpriseID != "" {
				host["enterprise_id"] = node.EnterpriseID
			}
			break
		}
	}
	if entVal := strings.TrimSpace(host.Str("enterprise_id")); entVal != "" {
		node, err := ResolveMasterDataNode(ctx, q, app, "m_tenant", entVal)
		if err != nil {
			return err
		}
		if node != nil {
			host["enterprise_id"] = node.SourceID
		}
	}
	_ = time.Now // keep import cleanliness if needed
	return nil
}
