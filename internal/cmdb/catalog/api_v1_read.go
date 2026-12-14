package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
)

const (
	maxTopologyChildDepth = 24
	hostLedgerReadOrder   = "(payload->>'last_updated_date') DESC NULLS LAST, seq"
)

type ledgerHostCandidate struct {
	ID               string
	HostName         string
	Address          string
	RegionCode       string
	RegionName       string
	SecurityZoneName string
	BusinessGroup    string
	TopologyNode     string
	LifecycleStatus  string
}

func docString(doc map[string]any, key string) string {
	if doc == nil {
		return ""
	}
	v, ok := doc[key].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(v)
}

func firstNonEmptyDocString(doc map[string]any, keys ...string) string {
	for _, key := range keys {
		if v := docString(doc, key); v != "" {
			return v
		}
	}
	return ""
}

func loadModelGroupNames(ctx context.Context, envDB *sql.DB, appID string) (map[string]string, error) {
	names := map[string]string{}
	if envDB == nil || !TableExistsIn(ctx, envDB, "cmdb_model_groups") {
		return names, nil
	}
	rows, err := envDB.QueryContext(ctx, `SELECT payload FROM cmdb_model_groups
WHERE COALESCE(payload->>'appid', '') IN ('', 'cmdb_system', $1)
ORDER BY CASE WHEN payload->>'appid' = $1 THEN 1 ELSE 0 END ASC, seq ASC`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var doc map[string]any
		if json.Unmarshal(raw, &doc) != nil || doc == nil {
			continue
		}
		uid := firstNonEmptyDocString(doc, "uniqueId", "code")
		gname := firstNonEmptyDocString(doc, "groupName", "name")
		if uid != "" && gname != "" {
			names[uid] = gname
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return names, nil
}

func normalizeModelReadDoc(id string, doc map[string]any, groupNames map[string]string) map[string]any {
	if doc == nil {
		doc = map[string]any{}
	}
	doc["id"] = id
	code := firstNonEmptyDocString(doc, "code", "uniqueId")
	name := firstNonEmptyDocString(doc, "name", "modelName", "code", "uniqueId")
	groupName := firstNonEmptyDocString(doc, "groupName")
	if groupName == "" {
		if mg := firstNonEmptyDocString(doc, "modelGroup"); mg != "" {
			if resolved := strings.TrimSpace(groupNames[mg]); resolved != "" {
				groupName = resolved
			} else {
				groupName = mg
			}
		}
	}
	doc["code"] = code
	doc["name"] = name
	doc["groupName"] = groupName
	return doc
}

func legacyTopologyLevel(objID string) string {
	switch strings.TrimSpace(objID) {
	case "m_biz":
		return "business"
	case "m_set":
		return "cluster"
	case "m_module":
		return "module"
	default:
		return ""
	}
}

func normalizeTopologyChildNodes(raw any, depth int) {
	if depth >= maxTopologyChildDepth {
		return
	}
	list, ok := raw.([]any)
	if !ok {
		return
	}
	for _, entry := range list {
		child, ok := entry.(map[string]any)
		if !ok || child == nil {
			continue
		}
		child["name"] = firstNonEmptyDocString(child, "name", "objName", "instName", "obj_name", "inst_name", "objId", "instId")
		if firstNonEmptyDocString(child, "level") == "" {
			if lvl := legacyTopologyLevel(firstNonEmptyDocString(child, "objId", "obj_id")); lvl != "" {
				child["level"] = lvl
			}
		}
		if nested, exists := child["child"]; exists {
			normalizeTopologyChildNodes(nested, depth+1)
		}
	}
}

func normalizeTopologyReadDoc(id string, doc map[string]any) map[string]any {
	if doc == nil {
		doc = map[string]any{}
	}
	doc["id"] = id
	doc["name"] = firstNonEmptyDocString(doc, "name", "objName", "instName", "obj_name", "inst_name", "objId", "instId")
	if firstNonEmptyDocString(doc, "level") == "" {
		if lvl := legacyTopologyLevel(firstNonEmptyDocString(doc, "objId", "obj_id")); lvl != "" {
			doc["level"] = lvl
		}
	}
	if nested, exists := doc["child"]; exists {
		normalizeTopologyChildNodes(nested, 0)
	}
	return doc
}

func loadActiveEnvLedgerHosts(ctx context.Context, controlDB, envDB *sql.DB, envID, appID string) ([]ledgerHostCandidate, error) {
	if envDB == nil || !TableExistsIn(ctx, envDB, "cmdb_instances") {
		return []ledgerHostCandidate{}, nil
	}
	p := Where(HostKind)
	p.Match("appid", appID)
	hosts, err := Many(ctx, envDB, p, hostLedgerReadOrder, SearchLimit, 0)
	if err != nil {
		return nil, err
	}
	if len(hosts) == 0 {
		return []ledgerHostCandidate{}, nil
	}

	// Mirror buildHostAssetViews's retired-node override (internal/cmdb/host/lifecycle.go)
	// without mixing execution eligibility (online/disabled/enrolled) into asset membership.
	nodeRetiredByID := map[string]bool{}
	nodeRetiredByAsset := map[string]bool{}
	nodeRetiredByNameIP := map[[2]string]bool{}
	if controlDB != nil && envID != "" && TableExistsIn(ctx, controlDB, "node_agents") {
		nRows, nErr := controlDB.QueryContext(ctx, `SELECT id, name, coalesce(address,''), coalesce(host_asset_id,''), (retired_at IS NOT NULL)
FROM node_agents WHERE project_id=$1
ORDER BY (retired_at IS NULL) ASC, id ASC`, envID)
		if nErr != nil {
			return nil, nErr
		}
		defer nRows.Close()
		for nRows.Next() {
			var nid, name, addr, assetID string
			var retired bool
			if err := nRows.Scan(&nid, &name, &addr, &assetID, &retired); err != nil {
				return nil, err
			}
			if nid != "" {
				nodeRetiredByID[nid] = retired
			}
			if assetID != "" {
				nodeRetiredByAsset[assetID] = retired
			}
			if name != "" {
				nodeRetiredByNameIP[[2]string{strings.ToLower(name), strings.TrimSpace(addr)}] = retired
			}
		}
		if err := nRows.Err(); err != nil {
			return nil, err
		}
	}

	out := make([]ledgerHostCandidate, 0, len(hosts))
	for _, h := range hosts {
		if IsHostDocRetired(h) {
			continue
		}
		id := strings.TrimSpace(h.Str("id"))
		hostName := strings.TrimSpace(h.Str("host_name"))
		address := strings.TrimSpace(h.Str("host_innerip"))
		goNodeID := strings.TrimSpace(h.Str("go_node_id"))

		var nodeRetired, hasNode bool
		if goNodeID != "" {
			nodeRetired, hasNode = nodeRetiredByID[goNodeID]
		}
		if !hasNode && id != "" {
			nodeRetired, hasNode = nodeRetiredByAsset[id]
		}
		if !hasNode && hostName != "" {
			nodeRetired, hasNode = nodeRetiredByNameIP[[2]string{strings.ToLower(hostName), address}]
		}
		if hasNode && nodeRetired {
			continue
		}
		if hostName == "" {
			continue
		}
		lifecycle := NormalizeHostLifecycle(h.Str("lifecycle_status"))
		if lifecycle == "" {
			lifecycle = HostLifecycleActive
		}
		out = append(out, ledgerHostCandidate{
			ID:               id,
			HostName:         hostName,
			Address:          address,
			RegionCode:       strings.TrimSpace(h.Str("region_code")),
			RegionName:       strings.TrimSpace(h.Str("region_name")),
			SecurityZoneName: strings.TrimSpace(h.Str("group_name")),
			BusinessGroup:    strings.TrimSpace(h.Str("business_group")),
			TopologyNode:     strings.TrimSpace(h.Str("topology_node")),
			LifecycleStatus:  lifecycle,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		li, lj := strings.ToLower(out[i].HostName), strings.ToLower(out[j].HostName)
		if li != lj {
			return li < lj
		}
		if out[i].HostName != out[j].HostName {
			return out[i].HostName < out[j].HostName
		}
		if out[i].Address != out[j].Address {
			return out[i].Address < out[j].Address
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func dynamicGroupHostFieldValue(h ledgerHostCandidate, matchField string) (string, bool) {
	switch strings.TrimSpace(matchField) {
	case "", "hostName", "host_name":
		return h.HostName, true
	case "address", "host_innerip":
		return h.Address, true
	case "regionCode", "region_code":
		return h.RegionCode, true
	case "regionName", "region_name":
		return h.RegionName, true
	case "securityZoneName", "group_name":
		return h.SecurityZoneName, true
	case "businessGroup", "business_group":
		return h.BusinessGroup, true
	case "topologyNode", "topology_node":
		return h.TopologyNode, true
	case "lifecycleStatus", "lifecycle_status":
		return h.LifecycleStatus, true
	default:
		return "", false
	}
}

func normalizeDynamicGroupReadDoc(id string, doc map[string]any, hosts []ledgerHostCandidate) map[string]any {
	if doc == nil {
		doc = map[string]any{}
	}
	doc["id"] = id
	doc["name"] = firstNonEmptyDocString(doc, "name", "groupName")
	field := firstNonEmptyDocString(doc, "matchField")
	pat := strings.ToLower(firstNonEmptyDocString(doc, "matchPattern"))
	matched := []string{}
	for _, h := range hosts {
		val, known := dynamicGroupHostFieldValue(h, field)
		if !known {
			continue
		}
		if pat == "" || strings.Contains(strings.ToLower(val), pat) {
			matched = append(matched, h.HostName)
		}
	}
	doc["matchedHosts"] = matched
	return doc
}
