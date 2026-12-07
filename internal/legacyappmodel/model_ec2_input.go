package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
)

// Original and Compute are private work data. Compute is the request shape
// consumed by the existing EC2 account and template lookup.
type modelEC2Input struct {
	Original document `json:"original"`
	Compute  document `json:"compute"`
	OutParam string   `json:"outParam"`
	NoMinion bool     `json:"noMinion"`
	IsE4x    bool     `json:"isE4x"`
}

var errModelEC2Input = modelError("应用模型云主机步骤参数无效")

var modelEC2InlineFields = []string{"alias", "flavor", "image_id", "security_area", "region", "az", "appid", "enterprise",
	"account", "bizType", "flavorType", "accountName", "project_id", "volumes", "imageVolumes", "extend_param"}

func validateModelEC2Step(spec document) error {
	_, err := readModelEC2Input(spec, true)
	return err
}

func modelEC2Original(spec document) document {
	original := document{}
	for _, key := range []string{"stepType", "nonEc2TempId", "ec2TempId", "hostNumber", "isE4x", "isE4X", "outParam", "noMinion"} {
		if value, ok := spec[key]; ok {
			original[key] = value
		}
	}
	for _, key := range modelEC2InlineFields {
		if value, ok := spec[key]; ok {
			original[key] = value
		}
	}
	return original
}

func modelEC2Inline(spec document, template bool) (bool, error) {
	kind := spec.string("stepType")
	if kind != "createHedsEC2" && kind != "newCreateHedsEC2" {
		return false, errModelEC2Input
	}
	if spec["nonEc2TempId"] == nil {
		return kind == "newCreateHedsEC2", nil
	}
	inline, err := modelEC2Bool(spec["nonEc2TempId"], template)
	if err != nil || kind == "newCreateHedsEC2" && !inline && !modelEC2Reference(spec.string("nonEc2TempId"), template) {
		return false, errModelEC2Input
	}
	return inline || modelEC2Reference(spec.string("nonEc2TempId"), template), nil
}

func modelEC2Reference(value string, template bool) bool {
	return template && value != "" && controlVariable.FindString(value) == value
}

func modelEC2Bool(raw any, template bool) (bool, error) {
	switch value := raw.(type) {
	case bool:
		return value, nil
	case string:
		if strings.EqualFold(value, "true") || strings.EqualFold(value, "false") || modelEC2Reference(value, template) {
			return strings.EqualFold(value, "true"), nil
		}
	}
	return false, errModelEC2Input
}

func readModelEC2Input(spec document, template bool) (modelEC2Input, error) {
	var input modelEC2Input
	inline, err := modelEC2Inline(spec, template)
	if err != nil {
		return input, err
	}
	input.OutParam = spec.string("outParam")
	if !elbCreateOutputName.MatchString(input.OutParam) {
		return input, errModelEC2Input
	}
	e4xKey := "isE4x"
	if inline {
		e4xKey = "isE4X"
	}
	if spec[e4xKey] == nil {
		if e4xKey == "isE4x" {
			e4xKey = "isE4X"
		} else {
			e4xKey = "isE4x"
		}
	}
	input.IsE4x, err = modelEC2Bool(spec[e4xKey], template)
	if err != nil {
		return input, err
	}
	if spec["isE4x"] != nil && spec["isE4X"] != nil {
		fallback := "isE4x"
		if fallback == e4xKey {
			fallback = "isE4X"
		}
		flag, err := modelEC2Bool(spec[fallback], template)
		if err != nil || !modelEC2Reference(spec.string(fallback), template) &&
			!modelEC2Reference(spec.string(e4xKey), template) && flag != input.IsE4x {
			return input, errModelEC2Input
		}
	}
	if spec["noMinion"] != nil {
		input.NoMinion, err = modelEC2Bool(spec["noMinion"], template)
		if err != nil {
			return input, err
		}
	}
	numberValue := spec["hostNumber"]
	if numberValue == nil && inline {
		numberValue = "${number}"
	}
	number, _ := numberValue.(string)
	if count, ok := cloudELBInteger(numberValue, 100); ok {
		number = strconv.Itoa(count)
	} else if !modelEC2Reference(number, template) {
		return input, errModelEC2Input
	}
	input.Compute = document{"nonEc2TempId": inline, "number": number, "modeType": "minionMode"}
	if !inline {
		if id, ok := spec["ec2TempId"].(string); !ok || !validHistoricalEC2ID(id) {
			return input, errModelEC2Input
		} else {
			input.Compute["id"] = id
		}
		return input, nil
	}
	for _, key := range modelEC2InlineFields {
		value := spec[key]
		if key == "volumes" || key == "imageVolumes" || key == "extend_param" {
			value, err = modelEC2StructuredInput(value, key == "extend_param", template)
			if err != nil {
				return input, err
			}
			input.Compute[key] = value
			continue
		}
		if value == nil {
			if modelEC2RequiredInline(key) && !template {
				return input, errModelEC2Input
			}
			continue
		}
		text, ok := value.(string)
		if !ok || len(text) > 255 || strings.ContainsAny(text, "\r\n\x00") {
			return input, errModelEC2Input
		}
		// packageEC2Body removes quotes from these original scalar fields.
		text = strings.ReplaceAll(text, `"`, "")
		if modelEC2RequiredInline(key) && strings.TrimSpace(text) == "" {
			return input, errModelEC2Input
		}
		input.Compute[key] = text
	}
	// StartEC2TaskService initializes both legacy entity fields from bizType.
	input.Compute["flavorType"] = input.Compute["bizType"]
	return input, nil
}

func modelEC2RequiredInline(key string) bool {
	switch key {
	case "enterprise", "appid", "project_id", "account", "flavor", "image_id", "security_area", "region", "az":
		return true
	}
	return false
}

func modelEC2StructuredInput(value any, object, template bool) (any, error) {
	if value == nil || value == "" {
		return nil, nil
	}
	if text, ok := value.(string); ok {
		if modelEC2Reference(text, template) {
			return text, nil
		}
		if !json.Valid([]byte(text)) {
			return nil, errModelEC2Input
		}
		value = json.RawMessage(text)
	}
	raw, err := json.Marshal(value)
	if err != nil || len(raw) > maxCSBStackBody {
		return nil, errModelEC2Input
	}
	if object {
		obj, err := decodeESImportObject(raw)
		if err != nil || obj == nil {
			return nil, errModelEC2Input
		}
		return map[string]any(obj), nil
	}
	var rows []any
	if err := json.Unmarshal(raw, &rows); err != nil || rows == nil || len(rows) > 100 {
		return nil, errModelEC2Input
	}
	for _, row := range rows {
		if _, ok := row.(map[string]any); !ok {
			return nil, errModelEC2Input
		}
	}
	return rows, nil
}

func (s service) resolveModelEC2Step(ctx context.Context, tx *sql.Tx, app string, job, run document, work runtimeWork, spec document) (modelEC2Input, error) {
	var input modelEC2Input
	if app == "" || work.appID != app || job.string("appId") != app || run != nil && run.string("appId") != app {
		return input, errModelEC2Input
	}
	if err := validateModelEC2Step(spec); err != nil {
		return input, err
	}
	original := modelEC2Original(spec)
	inline, err := modelEC2Inline(original, true)
	if err != nil {
		return input, err
	}
	resolved := modelEC2Original(original)
	if inline {
		if resolved["hostNumber"] == nil {
			resolved["hostNumber"] = "${number}"
		}
		for _, key := range modelEC2InlineFields {
			if resolved[key] == nil && (modelEC2RequiredInline(key) || work.inputs[key] != nil) {
				resolved[key] = "${" + key + "}"
			}
		}
	} else {
		for _, key := range modelEC2InlineFields {
			delete(resolved, key)
		}
	}
	var expressions []string
	for _, key := range []string{"hostNumber", "isE4x", "isE4X", "nonEc2TempId", "noMinion"} {
		collectModelEC2Expressions(resolved[key], &expressions)
	}
	for _, key := range modelEC2InlineFields {
		if key == "volumes" || key == "imageVolumes" || key == "extend_param" {
			resolved[key], err = modelEC2StructuredInput(resolved[key], key == "extend_param", true)
			if err != nil {
				return input, err
			}
		}
		collectModelEC2Expressions(resolved[key], &expressions)
	}
	values, err := s.loadDeploymentFields(ctx, tx, app, job, run, work.inputs, expressions)
	if err != nil {
		return input, err
	}
	for _, key := range append([]string{"hostNumber", "isE4x", "isE4X", "nonEc2TempId", "noMinion"}, modelEC2InlineFields...) {
		resolved[key], err = resolveModelEC2Value(resolved[key], values)
		if err != nil {
			return input, err
		}
	}
	input, err = readModelEC2Input(resolved, false)
	if err != nil {
		return input, err
	}
	input.Original = original
	input.Compute["taskName"] = "appDeploy_" + job.string("jobId")
	input.Compute["subscribe_id"], input.Compute["sub_subscribe_id"] = job.string("subscribeId"), job.string("subSubscribeId")
	return input, nil
}

func collectModelEC2Expressions(value any, expressions *[]string) {
	switch v := value.(type) {
	case string:
		if controlVariable.MatchString(v) {
			*expressions = append(*expressions, v)
		}
	case []any:
		for _, item := range v {
			collectModelEC2Expressions(item, expressions)
		}
	case map[string]any:
		for _, item := range v {
			collectModelEC2Expressions(item, expressions)
		}
	}
}

func resolveModelEC2Value(value any, values deploymentFieldValues) (any, error) {
	switch v := value.(type) {
	case string:
		if !strings.Contains(v, "${") {
			return v, nil
		}
		resolved, err := values.text(v, maxCSBStackBody)
		if err != nil {
			return nil, err
		}
		if strings.Contains(resolved, "${") {
			return nil, errModelEC2Input
		}
		return resolved, nil
	case []any:
		for i, item := range v {
			resolved, err := resolveModelEC2Value(item, values)
			if err != nil {
				return nil, err
			}
			v[i] = resolved
		}
	case map[string]any:
		for key, item := range v {
			resolved, err := resolveModelEC2Value(item, values)
			if err != nil {
				return nil, err
			}
			v[key] = resolved
		}
	}
	return value, nil
}

func modelEC2Hosts(receipt document) ([]document, error) {
	id := receipt.string("id")
	instances, valid := cloudELBObjects(receipt["ec2List"])
	number, err := strconv.Atoi(receipt.string("number"))
	if !valid || err != nil || number < 1 || number > 100 || len(instances) != number || !validHistoricalEC2ID(id) || receipt.string("appId") == "" {
		return nil, errModelEC2Input
	}
	seenIDs, seenHosts, seenIPs := map[string]bool{}, map[string]bool{}, map[string]bool{}
	hosts := make([]document, 0, number)
	for _, instance := range instances {
		instanceID, name := instance.string("id"), instance.string("host_name")
		ip, ok := elbCreateBackendAddress(instance.string("ip_address"))
		if instance.string("providerPhase") != "ready" || !validHistoricalEC2ID(instanceID) || !cloudELBName.MatchString(name) ||
			!ok || seenIDs[instanceID] || seenHosts[name] || seenIPs[ip] {
			return nil, errModelEC2Input
		}
		seenIDs[instanceID], seenHosts[name], seenIPs[ip] = true, true, true
		hosts = append(hosts, document{"hostName": name, "ip": ip, "ec2TaskId": id})
	}
	return hosts, nil
}

// The legacy hostStr contained authentication material. Preserve the four
// output keys and the host/address pairs without including credentials.
func modelEC2Outputs(out string, hosts []document) map[string]document {
	projected := make([]document, 0, len(hosts))
	var names, ips, pairs []string
	for _, host := range hosts {
		name, ip := host.string("hostName"), host.string("ip")
		projected = append(projected, document{"hostName": name, "ip": ip, "ec2TaskId": host.string("ec2TaskId")})
		names, ips, pairs = append(names, name), append(ips, ip), append(pairs, name+" "+ip)
	}
	output := map[string]document{out: {"key": out, "type": "hosts", "value": projected}}
	for suffix, values := range map[string][]string{"_hostName": names, "_ip": ips, "_hostStr": pairs} {
		key := out + suffix
		output[key] = document{"key": key, "type": "strings", "value": strings.Join(values, ",")}
	}
	return output
}
