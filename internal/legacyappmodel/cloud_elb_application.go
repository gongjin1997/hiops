package legacyappmodel

import (
	"encoding/json"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// CloudELBScope is the local environment's approved network and component identities.
type CloudELBScope struct {
	ELBName        string                 `json:"elbName"`
	VPCID          string                 `json:"vpcId"`
	SubnetID       string                 `json:"subnetId"`
	VIPSubnetID    string                 `json:"vipSubnetId"`
	BackendCIDRs   []string               `json:"backendCidrs,omitempty"`
	ComponentTypes CloudELBComponentTypes `json:"componentTypes,omitempty"`
}

type CloudELBComponentTypes struct {
	LoadBalancer  string `json:"loadBalancer,omitempty"`
	Listener      string `json:"listener,omitempty"`
	Pool          string `json:"pool,omitempty"`
	Member        string `json:"member,omitempty"`
	HealthMonitor string `json:"healthMonitor,omitempty"`
}

var cloudELBName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
var errCloudELBScope = modelError("原 ELB 登记的负载均衡或网络范围无效")
var errCloudELBInput = modelError("原 ELB 步骤的监听、后端或网络参数无效")

func normalizeCloudELBScope(scope CloudELBScope) (CloudELBScope, error) {
	for _, value := range []string{scope.ELBName, scope.VPCID, scope.SubnetID, scope.VIPSubnetID} {
		if !cloudELBName.MatchString(value) {
			return CloudELBScope{}, errCloudELBScope
		}
	}
	types := &scope.ComponentTypes
	for _, item := range []struct {
		value    *string
		fallback string
	}{
		{&types.LoadBalancer, "hcs.elb.loadbalancer"},
		{&types.Listener, "hcs.elb.listener"},
		{&types.Pool, "hcs.elb.pool"},
		{&types.Member, "hcs.elb.member"},
		{&types.HealthMonitor, "hcs.elb.health.monitor"},
	} {
		if *item.value == "" {
			*item.value = item.fallback
		}
		if !cloudELBName.MatchString(*item.value) {
			return CloudELBScope{}, errCloudELBScope
		}
	}
	if len(scope.BackendCIDRs) > 100 {
		return CloudELBScope{}, errCloudELBScope
	}
	ranges := make([]string, 0, len(scope.BackendCIDRs))
	for _, value := range scope.BackendCIDRs {
		prefix, err := netip.ParsePrefix(value)
		if err != nil || prefix.Bits() == 0 || prefix.Addr().Is4In6() {
			return CloudELBScope{}, errCloudELBScope
		}
		ranges = append(ranges, prefix.Masked().String())
	}
	slices.Sort(ranges)
	scope.BackendCIDRs = slices.Compact(ranges)
	return scope, nil
}

func buildCloudELBApplication(step document, stack, region, importExisting string, scope CloudELBScope) (document, int, error) {
	scope, err := normalizeCloudELBScope(scope)
	if err != nil {
		return nil, 0, err
	}
	if !cloudELBName.MatchString(stack) || !cloudELBName.MatchString(region) ||
		(importExisting != "true" && importExisting != "false") ||
		step.string("sourceName") != stack || step.string("elbName") != scope.ELBName ||
		!cloudELBName.MatchString(step.string("outParam")) {
		return nil, 0, errCloudELBInput
	}
	for field, approved := range map[string]string{
		"region": region, "vpcId": scope.VPCID, "vpcid": scope.VPCID, "subnetId": scope.SubnetID, "vipSubnetId": scope.VIPSubnetID,
	} {
		if actual := step[field]; actual != nil && actual != "" && actual != approved {
			return nil, 0, errCloudELBInput
		}
	}
	protocol, algorithm, healthType := step.string("protocol"), step.string("lbAlgorithm"), step.string("type")
	for _, value := range []string{protocol, algorithm, healthType} {
		if !cloudELBName.MatchString(value) {
			return nil, 0, errCloudELBInput
		}
	}
	description, descriptionOK := cloudELBOptionalText(step["description"], 1024)
	path, pathOK := cloudELBOptionalText(step["urlPath"], 256)
	if !descriptionOK || !pathOK || path != "" && (!strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") ||
		strings.ContainsAny(path, "\\#")) {
		return nil, 0, errCloudELBInput
	}
	health := document{"type": healthType, "admin_state_up": true}
	if step["urlPath"] != nil {
		health["url_path"] = path
	}
	for _, timing := range []struct {
		in, out string
		max     int
	}{{"delay", "delay", 50}, {"maxRetries", "max_retries", 10}, {"timeout", "timeout", 50}} {
		raw := step[timing.in]
		if raw == nil {
			continue
		}
		value, ok := cloudELBInteger(raw, timing.max)
		if !ok {
			return nil, 0, errCloudELBInput
		}
		health[timing.out] = value
	}
	backends, ok := cloudELBBackends(step["relatedEc2"], scope.BackendCIDRs)
	if !ok {
		return nil, 0, errCloudELBInput
	}
	ports, ok := cloudELBObjects(step["protocolPort"])
	if !ok || len(ports) == 0 || len(ports) > 64 {
		return nil, 0, errCloudELBInput
	}
	lb := document{"vip_subnet_id": scope.VIPSubnetID, "provider": "vlb", "enterprise_project_id": "0"}
	if step["description"] != nil {
		lb["description"] = description
	}
	types := scope.ComponentTypes
	components := []document{{
		"name": scope.ELBName, "type": types.LoadBalancer, "properties": document{"loadbalancer": lb},
		"output": document{
			"id":          cloudELBOutput("负载均衡器id", "loadbalancer::id"),
			"vip_address": cloudELBOutput("负载均衡器vip", "loadbalancer::vip_address"),
			"portId":      cloudELBOutput("负载均衡器portId", "loadbalancer::vip_port_id"),
		},
	}}
	seen := map[string]bool{scope.ELBName: true}
	listened := make(map[int]bool, len(ports))
	for _, port := range ports {
		listenerPort, ok := cloudELBInteger(port["listenerPort"], 65535)
		if !ok || listened[listenerPort] {
			return nil, 0, errCloudELBInput
		}
		listened[listenerPort] = true
		listenRaw := port.string("listenerPort")
		poolPorts := strings.Split(port.string("poolPort"), ",")
		if len(poolPorts) > 64 || len(components)+3+len(poolPorts)*len(backends) > 512 {
			return nil, 0, errCloudELBInput
		}
		usedPoolPorts := make(map[int]bool, len(poolPorts))
		for _, poolPort := range poolPorts {
			number, ok := cloudELBInteger(poolPort, 65535)
			if !ok || usedPoolPorts[number] {
				return nil, 0, errCloudELBInput
			}
			usedPoolPorts[number] = true
		}
		listenerName, poolName := scope.ELBName+"Listener"+listenRaw, scope.ELBName+"Pools"+listenRaw
		listener := document{"loadbalancer_id": cloudELBReference(scope.ELBName), "protocol": protocol,
			"protocol_port": listenerPort, "http2_enable": false, "enhance_l7policy_enable": true, "connection_limit": -1}
		pool := document{"admin_state_up": true, "description": "", "lb_algorithm": algorithm, "protocol": protocol,
			"listener_id": cloudELBReference(listenerName)}
		monitor := make(document, len(health)+2)
		for key, value := range health {
			monitor[key] = value
		}
		monitor["pool_id"] = cloudELBReference(poolName)
		if port["monitorPort"] != nil {
			value, ok := cloudELBInteger(port["monitorPort"], 65535)
			if !ok {
				return nil, 0, errCloudELBInput
			}
			monitor["monitor_port"] = value
		}
		group := []document{
			cloudELBComponent(listenerName, types.Listener, "监听器id", "listener", document{"listener": listener}),
			cloudELBComponent(poolName, types.Pool, "后端云服务器组id", "pool", document{"pool": pool}),
		}
		for _, host := range backends {
			for _, backendPort := range poolPorts {
				number, _ := strconv.Atoi(backendPort)
				memberName := scope.ELBName + "Members-" + host.string("hostName") + "-" + backendPort + listenRaw
				member := document{"address": host.string("ip"), "admin_state_up": true, "weight": 1,
					"subnet_id": scope.SubnetID, "protocol_port": number}
				group = append(group, cloudELBComponent(memberName, types.Member, "后端云服务器id", "member",
					document{"poolId": cloudELBReference(poolName), "member": member}))
			}
		}
		group = append(group, cloudELBComponent(scope.ELBName+"Health"+listenRaw, types.HealthMonitor, "健康检查id",
			"healthmonitor", document{"healthmonitor": monitor}))
		for _, component := range group {
			name := component.string("name")
			if !cloudELBName.MatchString(name) || seen[name] {
				return nil, 0, errCloudELBInput
			}
			seen[name] = true
		}
		components = append(components, group...)
	}
	body := document{"kind": "Application", "apiVersion": "v3",
		"metadata": document{"name": stack, "region": region, "importexist": importExisting},
		"spec": document{"components": components, "data": document{
			"vpcId": document{"type": "string", "value": scope.VPCID}, "subnetId": document{"type": "string", "value": scope.SubnetID},
		}},
	}
	return body, len(components), nil
}

func cloudELBOutput(description, path string) document {
	return document{"description": description, "valuePath": path, "value": document{}}
}

func cloudELBComponent(name, kind, description, category string, properties document) document {
	return document{"name": name, "type": kind, "properties": properties,
		"output": document{"id": cloudELBOutput(description, category+"::id")}}
}

func cloudELBReference(name string) string { return "$" + "{" + name + "::id}" }

func cloudELBObjects(raw any) ([]document, bool) {
	switch rows := raw.(type) {
	case []document:
		return rows, true
	case []any:
		values := make([]document, 0, len(rows))
		for _, item := range rows {
			row, ok := cloudELBObject(item)
			if !ok {
				return nil, false
			}
			values = append(values, row)
		}
		return values, true
	}
	return nil, false
}

func cloudELBObject(value any) (document, bool) {
	switch row := value.(type) {
	case document:
		return row, row != nil
	case map[string]any:
		return row, row != nil
	}
	return nil, false
}

func cloudELBBackends(raw any, cidrs []string) ([]document, bool) {
	hosts, ok := cloudELBObjects(raw)
	if !ok || len(hosts) > 128 {
		return nil, false
	}
	prefixes := make([]netip.Prefix, len(cidrs))
	for i, cidr := range cidrs {
		prefixes[i], _ = netip.ParsePrefix(cidr)
	}
	seen := make(map[string]bool, len(hosts))
	for _, host := range hosts {
		name := host.string("hostName")
		addr, err := netip.ParseAddr(host.string("ip"))
		if !cloudELBName.MatchString(name) || seen[name] || err != nil || addr.Zone() != "" || addr.Is4In6() ||
			!addr.IsGlobalUnicast() || !slices.ContainsFunc(prefixes, func(prefix netip.Prefix) bool { return prefix.Contains(addr) }) {
			return nil, false
		}
		seen[name] = true
	}
	return hosts, true
}

func cloudELBInteger(raw any, max int) (int, bool) {
	var text string
	switch value := raw.(type) {
	case string:
		text = value
	case json.Number:
		text = value.String()
	case int:
		text = strconv.Itoa(value)
	case float64:
		text = strconv.FormatFloat(value, 'f', -1, 64)
	default:
		return 0, false
	}
	if text == "" || strings.IndexFunc(text, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return 0, false
	}
	value, err := strconv.Atoi(text)
	return value, err == nil && value >= 1 && value <= max
}

func cloudELBOptionalText(raw any, limit int) (string, bool) {
	if raw == nil {
		return "", true
	}
	value, ok := raw.(string)
	return value, ok && len(value) <= limit && utf8.ValidString(value) && strings.IndexFunc(value, unicode.IsControl) < 0
}

// cloudELBOutputs follows CheckIacElbService's per-resource success precedence.
// The caller verifies the private job ID, environment, stack and component counts.
func cloudELBOutputs(step document, reply document) (map[string]any, bool) {
	output := map[string]any{}
	name, key := step.string("elbName"), step.string("outParam")
	if !cloudELBName.MatchString(name) || !cloudELBName.MatchString(key) {
		return nil, false
	}
	var found document
	var identity string
	for _, bucket := range []string{"imported", "success"} {
		raw := reply[bucket]
		if raw == nil {
			continue
		}
		records, ok := cloudELBObject(raw)
		if !ok {
			return nil, false
		}
		value, present := records[name]
		if !present {
			continue
		}
		row, ok := cloudELBObject(value)
		if !ok {
			return nil, false
		}
		if stated, present := row["name"]; present && stated != name {
			return nil, false
		}
		if declared, present := row["id"]; present && declared != nil {
			id, ok := declared.(string)
			if !ok || id == "" || identity != "" && id != identity {
				return nil, false
			}
			identity = id
		}
		found = row
	}
	if found == nil {
		return nil, false
	}
	vip := found["vip_address"]
	if vip == nil {
		return output, true
	}
	text, isText := vip.(string)
	if !isText {
		// FastJSON getString converts other JSON values to serialized strings.
		raw, err := json.Marshal(vip)
		if err != nil {
			return nil, false
		}
		text = string(raw)
	}
	text, ok := cloudELBOptionalText(text, 256)
	if !ok {
		return nil, false
	}
	if text != "" {
		output[key] = text
	}
	return output, true
}
