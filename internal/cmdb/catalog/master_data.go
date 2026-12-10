package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const masterDataKind = "dp_metaresource_t"

// MasterDataNode represents a normalized enterprise/region/security_domain node read
// directly from the single master-data store (legacy_config_center_docs kind='dp_metaresource_t').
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

func isMasterDataModel(model string) bool {
	switch model {
	case "m_tenant", "m_region", "m_security_area":
		return true
	}
	return false
}

func masterDataTableExists(ctx context.Context, q reader) bool {
	var ok bool
	if err := q.QueryRowContext(ctx, `SELECT to_regclass('legacy_config_center_docs') IS NOT NULL`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

func masterDataRawCode(payload doc) string {
	if obj, ok := payload["sourceObj"].(map[string]any); ok {
		if v := strings.TrimSpace(javaValue(obj["data"])); v != "" {
			return v
		}
	}
	if v := strings.TrimSpace(payload.str("account_id")); v != "" {
		return v
	}
	return strings.TrimSpace(payload.str("sourceName"))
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

func readMasterDataNodes(ctx context.Context, q reader, app string) ([]MasterDataNode, error) {
	if !masterDataTableExists(ctx, q) {
		return nil, nil
	}
	query := `SELECT id, payload FROM legacy_config_center_docs WHERE kind=$1`
	args := []any{masterDataKind}
	if hasText(app) {
		query += ` AND (payload->>'appId' IN ('cmdb_system',$2) OR coalesce(payload->>'appId','')='')`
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
		sourceID := strings.TrimSpace(payload.str("sourceId"))
		if sourceID == "" {
			sourceID = id
		}
		parentID := strings.TrimSpace(payload.str("sourceParentId"))
		grandID := strings.TrimSpace(payload.str("sourceGrandId"))
		sourceType := strings.TrimSpace(payload.str("sourceType"))
		node := MasterDataNode{
			SourceID:   sourceID,
			SourceName: strings.TrimSpace(payload.str("sourceName")),
			SourceType: sourceType,
			Code:       masterDataRawCode(payload),
			AppID:      strings.TrimSpace(payload.str("appId")),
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

func masterDataNodeToDoc(n MasterDataNode, nameByID map[string]string) doc {
	d := doc{
		"id":         n.SourceID,
		"inst_id":    n.SourceID,
		"source_id":  n.SourceID,
		"model_id":   n.Level,
		"obj_id":     n.Level,
		"obj_name":   n.SourceName,
		"account_id": n.Code,
		"appid":      n.AppID,
	}
	if name, ok := builtinInstanceNames[n.Level]; ok {
		d["inst_name"] = name
	}
	if obj, ok := n.Payload["sourceObj"].(map[string]any); ok {
		for k, v := range obj {
			if k == "data" || v == nil {
				continue
			}
			if _, exists := d[k]; !exists {
				d[k] = v
			}
		}
	}
	if v := n.Payload.str("createDate"); v != "" {
		d["created_date"] = v
	}
	if v := n.Payload.str("lastUpdateDate"); v != "" {
		d["last_updated_date"] = v
	}
	switch n.Level {
	case "m_tenant":
		d["source_type"] = "enterprise"
		d["association_type"] = "m_region_bk_mainline_m_tenant"
	case "m_region":
		d["source_type"] = "region"
		d["association_type"] = "m_security_area_bk_mainline_m_region"
		if n.EnterpriseID != "" {
			d["belong"] = n.EnterpriseID
			if bn := nameByID[n.EnterpriseID]; bn != "" {
				d["belong_name"] = bn
			}
		}
	case "m_security_area":
		d["source_type"] = "security_area"
		if n.RegionID != "" {
			d["belong"] = n.RegionID
			if bn := nameByID[n.RegionID]; bn != "" {
				d["belong_name"] = bn
			}
		}
	}
	return d
}

// readMasterDataLevels returns projected enterprise, region, and security_domain docs
// sourced exclusively from legacy_config_center_docs (dp_metaresource_t).
func readMasterDataLevels(ctx context.Context, q reader, app string) (map[string][]doc, error) {
	nodes, err := readMasterDataNodes(ctx, q, app)
	if err != nil {
		return nil, err
	}
	nameByID := make(map[string]string, len(nodes))
	for _, n := range nodes {
		nameByID[n.SourceID] = n.SourceName
	}
	levels := map[string][]doc{
		"m_tenant":        {},
		"m_region":        {},
		"m_security_area": {},
	}
	for _, n := range nodes {
		if isMasterDataModel(n.Level) {
			levels[n.Level] = append(levels[n.Level], masterDataNodeToDoc(n, nameByID))
		}
	}
	return levels, nil
}

func findMasterDataNode(ctx context.Context, q reader, model, app, identity, parentID string) (doc, error) {
	levels, err := readMasterDataLevels(ctx, q, app)
	if err != nil {
		return nil, err
	}
	var matched []doc
	for _, row := range levels[model] {
		if parentID != "" && row.str("belong") != parentID {
			continue
		}
		if row.str("inst_id") == identity || row.str("account_id") == identity || row.str("obj_name") == identity {
			matched = append(matched, row)
		}
	}
	if len(matched) == 0 {
		return nil, nil
	}
	// Exact sourceId/inst_id match takes precedence if multiple match by name/code.
	for _, row := range matched {
		if row.str("inst_id") == identity {
			return row, nil
		}
	}
	if len(matched) == 1 {
		return matched[0], nil
	}
	return nil, nil
}

// resolveMasterDataNode resolves a sourceId or code to its canonical MasterDataNode for the given level.
func resolveMasterDataNode(ctx context.Context, q reader, app, level, value string) (*MasterDataNode, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	nodes, err := readMasterDataNodes(ctx, q, app)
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

func hasMasterDataLevel(ctx context.Context, q reader, app, level string) (bool, error) {
	nodes, err := readMasterDataNodes(ctx, q, app)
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

func masterDataDescendantIDs(ctx context.Context, q reader, app, id, model string) ([]string, error) {
	levels, err := readMasterDataLevels(ctx, q, app)
	if err != nil {
		return nil, err
	}
	var steps []string
	switch model {
	case "m_tenant":
		steps = []string{"m_region", "m_security_area"}
	case "m_region":
		steps = []string{"m_security_area"}
	}
	ids := []string{id}
	for _, step := range steps {
		parentSet := make(map[string]bool, len(ids))
		for _, pid := range ids {
			parentSet[pid] = true
		}
		next := make([]string, 0)
		for _, row := range levels[step] {
			if parentSet[row.str("belong")] {
				next = append(next, row.str("inst_id"))
			}
		}
		ids = next
	}
	return ids, nil
}

func updateMasterDataNodeProps(ctx context.Context, tx *sql.Tx, app, sourceID string, props map[string]any) error {
	if !masterDataTableExists(ctx, tx) {
		return invalid("基础数据表不可用")
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT payload FROM legacy_config_center_docs WHERE kind=$1 AND id=$2 FOR UPDATE`, masterDataKind, sourceID).Scan(&raw)
	if err != nil {
		return err
	}
	var payload doc
	if err = json.Unmarshal(raw, &payload); err != nil {
		return err
	}
	if app != "" {
		owner := payload.str("appId")
		if owner != "" && owner != app && owner != systemApp {
			return invalid("无权更新其他应用的基础数据节点")
		}
	}
	obj, ok := payload["sourceObj"].(map[string]any)
	if !ok || obj == nil {
		obj = map[string]any{}
	}
	for key, value := range props {
		switch key {
		case "id", "appid", "appId", "model_id", "inst_id", "sourceId", "sourceParentId", "sourceGrandId",
			"host_name", "host_innerip", "belong", "created_by", "created_date", "last_updated_by", "last_updated_date":
			continue
		}
		if value != nil && !strings.HasPrefix(key, "_") {
			obj[key] = value
		}
	}
	payload["sourceObj"] = obj
	payload["lastUpdateDate"] = stamp()
	updated, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE legacy_config_center_docs SET payload=$3::jsonb WHERE kind=$1 AND id=$2`, masterDataKind, sourceID, string(updated))
	return err
}

func seedIdleMasterDataGroup(ctx context.Context, tx *sql.Tx) error {
	if !masterDataTableExists(ctx, tx) {
		return nil
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM legacy_config_center_docs
		WHERE kind=$1 AND payload->>'appId'=$2 AND payload->'sourceObj'->>'data'='free_group'
	)`, masterDataKind, systemApp).Scan(&exists); err != nil || exists {
		return err
	}
	group := where(bizCatalog)
	group.match("appid", systemApp)
	group.match("objId", "m_tenant")
	group.match("objName", "空闲分组")
	existing, err := first(ctx, tx, group)
	if err != nil {
		return err
	}
	id := newID(false)
	if existing != nil && existing.str("instId") != "" {
		id = existing.str("instId")
	}
	if existing == nil {
		if err := persist(ctx, tx, bizCatalog, doc{"id": newID(true), "instId": id, "objId": "m_tenant", "objName": "空闲分组", "appid": systemApp, "type": 1, "groupType": 0}, true); err != nil {
			return err
		}
	}
	now := stamp()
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
	_, err = tx.ExecContext(ctx, `INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES($1,$2,$3::jsonb) ON CONFLICT (kind,id) DO NOTHING`, masterDataKind, id, string(raw))
	return err
}

// MigrateCMDBMasterDataCopiesToConfigCenterTx reconciles legacy CMDB copies of
// enterprise (m_tenant), region (m_region), and security_domain (m_security_area)
// into the single master-data store (dp_metaresource_t), rewrites host and region-rule
// references to master-data sourceIds, and deletes all CMDB master-data copies (方案 6.13).
func MigrateCMDBMasterDataCopiesToConfigCenterTx(ctx context.Context, tx *sql.Tx, project, app, actor string) (*MasterDataMigrationReport, error) {
	report := &MasterDataMigrationReport{}
	if !masterDataTableExists(ctx, tx) {
		return report, nil
	}
	if actor == "" {
		actor = "system-migration"
	}
	existingNodes, err := readMasterDataNodes(ctx, tx, "")
	if err != nil {
		return nil, err
	}

	// Indexes of existing master data nodes.
	bySourceID := make(map[string]MasterDataNode, len(existingNodes))
	// key: level + "|" + parentID + "|" + code
	byKey := make(map[string]MasterDataNode, len(existingNodes))
	codeToSourceID := map[string]map[string]string{
		"m_tenant":        {},
		"m_region":        {},
		"m_security_area": {},
	}
	registerNode := func(n MasterDataNode) {
		bySourceID[n.SourceID] = n
		parent := ""
		switch n.Level {
		case "m_tenant":
			parent = "default"
		case "m_region":
			parent = n.EnterpriseID
		case "m_security_area":
			parent = n.RegionID
		}
		if n.Level != "" {
			byKey[n.Level+"|"+parent+"|"+n.Code] = n
			if n.Code != "" {
				if _, exists := codeToSourceID[n.Level][n.Code]; !exists {
					codeToSourceID[n.Level][n.Code] = n.SourceID
				}
			}
		}
	}
	for _, n := range existingNodes {
		registerNode(n)
	}

	// Track mapping from legacy CMDB inst_id / doc id -> canonical master-data sourceId.
	oldToMasterID := map[string]string{}
	oldToNode := map[string]MasterDataNode{}
	now := stamp()

	type levelSpec struct {
		model      string
		sourceType string
	}
	for _, spec := range []levelSpec{
		{"m_tenant", "enterprise"},
		{"m_region", "region"},
		{"m_security_area", "security_domain"},
	} {
		rows, err := many(ctx, tx, where(instanceKind(spec.model)), "seq", searchLimit, 0)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			oldInstID := row.str("inst_id")
			oldDocID := row.str("id")
			code := strings.TrimSpace(row.str("account_id"))
			name := strings.TrimSpace(row.str("obj_name"))
			rowApp := strings.TrimSpace(row.str("appid"))
			if rowApp == "" {
				rowApp = app
			}
			if name == "" {
				name = code
			}
			if code == "" {
				code = oldInstID
			}
			parentMasterID := "default"
			grandMasterID := ""
			if spec.model != "m_tenant" {
				oldBelong := row.str("belong")
				if mapped, ok := oldToMasterID[oldBelong]; ok {
					parentMasterID = mapped
					if pNode, ok2 := bySourceID[mapped]; ok2 {
						grandMasterID = pNode.ParentID
					}
				} else if pNode, ok := bySourceID[oldBelong]; ok {
					parentMasterID = pNode.SourceID
					grandMasterID = pNode.ParentID
				} else if oldBelong != "" {
					parentMasterID = oldBelong
				}
			}
			var matched MasterDataNode
			found := false
			if existing, ok := bySourceID[oldInstID]; ok && existing.Level == spec.model {
				matched, found = existing, true
			} else if existing, ok := byKey[spec.model+"|"+parentMasterID+"|"+code]; ok {
				matched, found = existing, true
			}
			if !found {
				sourceID := oldInstID
				if sourceID == "" {
					sourceID = newID(false)
				}
				if _, collision := bySourceID[sourceID]; collision {
					sourceID = newID(false)
				}
				sourceObj := doc{"data": code}
				if desc := row.str("description"); desc != "" {
					sourceObj["description"] = desc
				}
				metaPayload := doc{
					"sourceId":         sourceID,
					"sourceName":       name,
					"appId":            rowApp,
					"sourceType":       spec.sourceType,
					"isUsed":           "yes",
					"isShare":          "no",
					"sourceParentId":   parentMasterID,
					"sourceParentCode": "",
					"sourceGrandId":    grandMasterID,
					"sourceGrandCode":  "",
					"sourceObj":        sourceObj,
					"type":             "0",
					"createBy":         actor,
					"createDate":       now,
					"lastUpdateBy":     actor,
					"lastUpdateDate":   now,
				}
				raw, err := json.Marshal(metaPayload)
				if err != nil {
					return nil, err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES($1,$2,$3::jsonb) ON CONFLICT (kind,id) DO NOTHING`, masterDataKind, sourceID, string(raw)); err != nil {
					return nil, err
				}
				matched = MasterDataNode{
					SourceID:   sourceID,
					SourceName: name,
					SourceType: spec.sourceType,
					Code:       code,
					AppID:      rowApp,
					ParentID:   parentMasterID,
					GrandID:    grandMasterID,
					Level:      spec.model,
					Payload:    metaPayload,
				}
				if spec.model == "m_tenant" {
					matched.EnterpriseID = sourceID
				} else if spec.model == "m_region" {
					matched.EnterpriseID = parentMasterID
					matched.RegionID = sourceID
				} else {
					matched.RegionID = parentMasterID
					if rNode, ok := bySourceID[parentMasterID]; ok {
						matched.EnterpriseID = rNode.EnterpriseID
					}
				}
				registerNode(matched)
				report.AddedMasterNodes = append(report.AddedMasterNodes, fmt.Sprintf("%s:%s(%s)", spec.sourceType, name, sourceID))
			}
			if oldInstID != "" {
				oldToMasterID[oldInstID] = matched.SourceID
				oldToNode[oldInstID] = matched
			}
			if oldDocID != "" {
				oldToMasterID[oldDocID] = matched.SourceID
				oldToNode[oldDocID] = matched
			}
		}
	}

	// Rewrite CMDB hosts to reference master-data sourceIds directly.
	hostPred := where(hostKind)
	if hasText(app) {
		hostPred.match("appid", app)
	}
	hosts, err := many(ctx, tx, hostPred, "seq", searchLimit, 0)
	if err != nil {
		return nil, err
	}
	resolveRef := func(level, raw string) (MasterDataNode, bool) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return MasterDataNode{}, false
		}
		if n, ok := oldToNode[raw]; ok && (level == "" || n.Level == level) {
			return n, true
		}
		if n, ok := bySourceID[raw]; ok && (level == "" || n.Level == level) {
			return n, true
		}
		if level != "" {
			if sid, ok := codeToSourceID[level][raw]; ok {
				return bySourceID[sid], true
			}
		}
		return MasterDataNode{}, false
	}
	for _, host := range hosts {
		changed := false
		// Resolve security area / group_id first because it gives full ancestry.
		areaRaw := host.str("security_area_id")
		if areaRaw == "" {
			areaRaw = host.str("group_id")
		}
		if areaRaw == "" {
			areaRaw = host.str("security_area")
		}
		if areaRaw == "" {
			areaRaw = host.str("security_area_code")
		}
		if areaNode, ok := resolveRef("m_security_area", areaRaw); ok {
			if host.str("group_id") != areaNode.SourceID || host.str("security_area_id") != areaNode.SourceID {
				host["group_id"] = areaNode.SourceID
				host["group_name"] = areaNode.SourceName
				host["security_area_id"] = areaNode.SourceID
				host["security_area"] = areaNode.SourceID
				host["security_area_code"] = areaNode.Code
				changed = true
			}
			if areaNode.RegionID != "" {
				if regNode, ok := bySourceID[areaNode.RegionID]; ok && host.str("region_id") != regNode.SourceID {
					host["region_id"] = regNode.SourceID
					host["region_code"] = regNode.Code
					host["region_name"] = regNode.SourceName
					changed = true
				}
			}
			if areaNode.EnterpriseID != "" && host.str("enterprise_id") != areaNode.EnterpriseID {
				host["enterprise_id"] = areaNode.EnterpriseID
				changed = true
			}
		}
		regRaw := host.str("region_id")
		if regRaw == "" {
			regRaw = host.str("region_code")
		}
		if regNode, ok := resolveRef("m_region", regRaw); ok {
			if host.str("region_id") != regNode.SourceID {
				host["region_id"] = regNode.SourceID
				host["region_code"] = regNode.Code
				host["region_name"] = regNode.SourceName
				changed = true
			}
			if regNode.EnterpriseID != "" && host.str("enterprise_id") != regNode.EnterpriseID {
				host["enterprise_id"] = regNode.EnterpriseID
				changed = true
			}
		}
		entRaw := host.str("enterprise_id")
		if entNode, ok := resolveRef("m_tenant", entRaw); ok {
			if host.str("enterprise_id") != entNode.SourceID {
				host["enterprise_id"] = entNode.SourceID
				changed = true
			}
		}
		if changed {
			assetChanges(host, actor, false)
			if err := persist(ctx, tx, hostKind, host, true); err != nil {
				return nil, err
			}
			report.UpdatedHosts++
		}
	}

	// Rewrite region rules in project if cmdb_region_rules exists.
	if project != "" && regionRulesTableExists(ctx, tx) {
		rules, err := ListRegionRulesQuery(ctx, tx, project, false)
		if err != nil {
			return nil, err
		}
		for _, rule := range rules {
			newRegion := rule.TargetRegion
			newZone := rule.TargetSecurityZone
			if regNode, ok := resolveRef("m_region", rule.TargetRegion); ok {
				newRegion = regNode.SourceID
			}
			if zoneNode, ok := resolveRef("m_security_area", rule.TargetSecurityZone); ok {
				newZone = zoneNode.SourceID
			}
			if newRegion != rule.TargetRegion || newZone != rule.TargetSecurityZone {
				if _, err := tx.ExecContext(ctx, `UPDATE cmdb_region_rules SET target_region=$3, target_security_zone=$4, updated_by=$5, updated_at=now() WHERE project_id=$1 AND id=$2`,
					project, rule.ID, newRegion, newZone, actor); err != nil {
					return nil, err
				}
				report.UpdatedRules++
			}
		}
	}

	// Delete all CMDB master-data copies so master data is the sole source of truth.
	res, err := tx.ExecContext(ctx, `DELETE FROM legacy_cmdb_documents WHERE kind IN ($1,$2,$3)`,
		instanceKind("m_tenant"), instanceKind("m_region"), instanceKind("m_security_area"))
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err == nil {
		report.DeletedCMDBCopies = int(n)
	}
	return report, nil
}

// normalizeHostMasterDataRefs resolves enterprise/region/security_domain references on a
// host doc against master data when matching nodes exist.
func normalizeHostMasterDataRefs(ctx context.Context, q reader, app string, host doc) error {
	if host == nil || !masterDataTableExists(ctx, q) {
		return nil
	}
	// Resolve security domain first (by security_area_id, group_id, or security_area).
	for _, field := range []string{"security_area_id", "group_id", "security_area"} {
		val := strings.TrimSpace(host.str(field))
		if val == "" {
			continue
		}
		node, err := resolveMasterDataNode(ctx, q, app, "m_security_area", val)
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
				if reg, err := resolveMasterDataNode(ctx, q, app, "m_region", node.RegionID); err == nil && reg != nil {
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
		val := strings.TrimSpace(host.str(field))
		if val == "" {
			continue
		}
		node, err := resolveMasterDataNode(ctx, q, app, "m_region", val)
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
	if entVal := strings.TrimSpace(host.str("enterprise_id")); entVal != "" {
		node, err := resolveMasterDataNode(ctx, q, app, "m_tenant", entVal)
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
