package legacyappmodel

// EKSPlan contains the resolved business fields of one cluster request.
// An absent optional key is distinct from an explicit empty string.
type EKSPlan map[string]string

var eksPlanWireFields = [...]struct{ model, wire string }{
	{"category", "category"},
	{"clusterName", "cluster_name"},
	{"clusterDesc", "cluster_desc"},
	{"clusterType", "cluster_type"},
	{"envCode", "env_code"},
	{"regionCode", "region_code"},
	{"azCode", "az_code"},
	{"securityAreaCode", "security_area_code"},
	{"isSupportStorage", "isSupportStorage"},
	{"buyNum", "buy_num"},
	{"flavorName", "flavor_name"},
	{"flavor", "flavor"},
	{"bizTypeCode", "biz_type_code"},
	{"rootVolumeType", "rootVolumeType"},
	{"dataVolumeType", "dataVolumeType"},
	{"networkType", "network_type"},
	{"mode", "mode"},
	{"kubeProxyMode", "kubeProxyMode"},
	{"cpuManagerPolicy", "cpuManagerPolicy"},
	{"createdBy", "created_by"},
}

// runtimeBody builds the fixed create message from fields whose values were
// resolved by the deployment worker. Provider credentials belong to the transport.
func (p EKSPlan) runtimeBody() map[string]any {
	plan := make(map[string]string, len(eksPlanWireFields))
	for _, field := range eksPlanWireFields {
		if value, exists := p[field.model]; exists {
			plan[field.wire] = value
		}
	}
	data := map[string]any{"type": "cluster", "attributes": map[string]any{"plan": plan}}
	if id, ok := p["benifitAppid"]; ok {
		data["id"] = id
	}
	return map[string]any{"data": data}
}
