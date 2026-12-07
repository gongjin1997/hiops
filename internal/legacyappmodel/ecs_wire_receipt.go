package legacyappmodel

import (
	"bytes"
	"encoding/json"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

type ecsReplyKind uint8

const (
	ecsCreateReply ecsReplyKind = iota
	ecsQueryReply
	ecsRecoveryReply
	ecsImportReply
)

type ecsWireReply struct {
	payload, metadata document
	rows              []document
	id                string
}

func parseECSReply(raw []byte, kind ecsReplyKind) (ecsWireReply, bool) {
	var r ecsWireReply
	if !decodeEKSRegistrationValue(json.NewDecoder(bytes.NewReader(raw)), 0) {
		return r, false
	}
	row, err := decodeESImportObject(raw)
	if err != nil {
		return r, false
	}
	for depth := 0; ; depth++ {
		if !ecsEnvelopeOK(row) {
			return r, false
		}
		r.rows = append(r.rows, row)
		_, hasMetadata := row["metadata"]
		data, nested := row["data"]
		if hasMetadata || !nested || depth == 2 {
			r.payload = row
			break
		}
		object, ok := data.(map[string]any)
		if !ok {
			return r, false
		}
		row = object
	}
	if metadata, exists := r.payload["metadata"]; exists {
		object, ok := metadata.(map[string]any)
		if !ok {
			return r, false
		}
		r.metadata = object
		r.rows = append(r.rows, r.metadata)
	}
	if (kind == ecsQueryReply || kind == ecsRecoveryReply) && r.metadata == nil {
		return r, false
	}
	id, valid := ecsReplyText(r.rows, "id", "deployid", "deploymentid", "jobid")
	r.id = id
	return r, valid && (kind != ecsCreateReply || r.id != "")
}

func ecsEnvelopeOK(row document) bool {
	for key, value := range row {
		switch strings.ToLower(key) {
		case "code", "errorcode", "error_code", "httpstatus", "http_status", "statuscode", "status_code":
			if value != "200" && value != json.Number("200") && value != "0000" && value != "0" && value != json.Number("0") {
				return false
			}
		case "error", "errors", "iserror", "haserror":
			if !iacReplyEmptyError(value) {
				return false
			}
		case "success":
			if _, ok := value.(map[string]any); !ok && value != nil && value != true {
				return false
			}
		case "ok":
			if value != true {
				return false
			}
		case "list", "items", "results", "next", "nextpage", "nexttoken", "continue":
			return false
		case "hasmore":
			if value != false {
				return false
			}
		}
	}
	return true
}

func ecsReplyText(rows []document, names ...string) (string, bool) {
	var result string
	for _, row := range rows {
		for key, value := range row {
			if !slices.Contains(names, strings.ToLower(key)) {
				continue
			}
			text, ok := value.(string)
			if !ok || text == "" || result != "" && result != text {
				return "", false
			}
			result = text
		}
	}
	return result, true
}

func (r *ecsWireReply) matches(s *ecsRegisteredSite, plan ECSPlan, actor, attempt, planID, id string, kind ecsReplyKind) bool {
	expected := []struct {
		value    string
		required bool
		keys     []string
	}{
		{s.app, kind == ecsRecoveryReply, []string{"appid", "app_id"}},
		{plan.SourceName, kind == ecsRecoveryReply, []string{"name", "sourcename", "stackname"}},
		{plan.Region, kind == ecsRecoveryReply, []string{"region", "regionid"}},
		{actor, false, []string{"userid", "user_id", "actor"}},
		{plan.AZ, false, []string{"availability_zone", "az"}},
		{plan.Subnet, false, []string{"subnetid", "subnet_id"}},
		{plan.VPC, false, []string{"vpcid", "vpc_id"}},
		{s.config.Enterprise, false, []string{"enterpriseid", "enterprise_id"}},
		{s.config.Account, false, []string{"accountid", "account_id"}},
		{s.config.Benefit, false, []string{"benifitprojectid", "benefitprojectid", "benifitappid"}},
		{attempt, kind == ecsRecoveryReply || kind == ecsImportReply, []string{"requestid", "request_id", "liveopsrequestid", "liveops_request_id"}},
		{planID, kind == ecsRecoveryReply || kind == ecsImportReply, []string{"planid", "plan_id", "liveopsplanid", "liveops_plan_id"}},
	}
	for _, field := range expected {
		actual, valid := ecsReplyText(r.rows, field.keys...)
		if !valid || (actual != "" || field.required) && actual != field.value {
			return false
		}
	}
	if id != "" {
		if r.id != "" && r.id != id {
			return false
		}
		r.id = id
	}
	return true
}

func (s *ecsRegisteredSite) evaluate(p ECSPlan, attempt string, r ecsWireReply) (CSBStackReceipt, []ECSHost, bool) {
	unknown := CSBStackReceipt{Outcome: CSBStackUnknown}
	state := strings.ToUpper(r.metadata.string("status"))
	if outerStatus, exists := r.payload["status"]; exists {
		outer, valid := outerStatus.(string)
		if !valid || !strings.EqualFold(outer, state) {
			return unknown, nil, false
		}
	}
	now := CSBStackReceipt{Outcome: CSBStackWaiting, ID: r.id, Status: state}
	switch state {
	case "FAIL", "FAILED", "CANCELED", "CANCELLED", "DELETED":
		now.Outcome, now.Terminal = CSBStackFailed, true
		now.ResourceCounts = make(map[string]int, 2)
		for field, count := range map[string]string{"success": "successNum", "imported": "importNum"} {
			bucket, valid := ecsBucket(r.payload, field)
			nums, _ := r.payload["num"].(map[string]any)
			fromCount, countOK := ecsReplyCount(nums[count])
			if !valid || !countOK {
				return unknown, nil, false
			}
			now.ResourceCounts[field] = max(len(bucket), fromCount)
		}
		return now, nil, false
	case "INIT", "BUILDING", "CREATING", "PENDING", "RUNNING", "UPDATING", "DELETING":
		return now, nil, false
	case "SUCCESS":
		// Original CSB SUCCESS is also returned for incomplete cached data.
	default:
		return unknown, nil, false
	}
	for _, field := range []string{"fail", "failed", "canceled", "deleted"} {
		if bucket, valid := ecsBucket(r.payload, field); !valid || len(bucket) != 0 {
			return unknown, nil, false
		}
	}

	nums, _ := r.payload["num"].(map[string]any)
	total, totalOK := ecsReplyCount(nums["totalNum"])
	created, createdOK := ecsReplyCount(nums["successNum"])
	imported, importedOK := ecsReplyCount(nums["importNum"])
	if !totalOK || !createdOK || !importedOK || total != created+imported || total != p.Count {
		return now, nil, false
	}
	successRows, ok := ecsBucket(r.payload, "success")
	if !ok {
		return unknown, nil, false
	}
	importedRows, ok := ecsBucket(r.payload, "imported")
	if !ok {
		return unknown, nil, false
	}
	names := p.hostNames()
	for _, bucket := range []map[string]any{successRows, importedRows} {
		for name := range bucket {
			if !slices.Contains(names, name) {
				return unknown, nil, false
			}
		}
	}

	hosts := make([]ECSHost, 0, total)
	ids := make(map[string]bool, total)
	ips := make(map[string]bool, total)
	createdHosts, importedHosts := 0, 0
	for _, name := range names {
		row, exists := successRows[name]
		if exists {
			createdHosts++
		} else if row, exists = importedRows[name]; exists {
			importedHosts++
		}
		if !exists {
			return now, nil, false
		}
		fields, ok := row.(map[string]any)
		if !ok {
			return unknown, nil, false
		}
		id, _ := fields["id"].(string)
		hostName, _ := fields["name"].(string)
		if !s.validRemoteID(id, p.AdminPass, attempt) || ids[id] || hostName != name {
			return unknown, nil, false
		}
		ip, empty := ecsAddress(fields["ip"], p.VPC, p.Subnet)
		if empty {
			return CSBStackReceipt{Outcome: CSBStackFailed, ID: r.id, Status: "INVALID_ADDRESSES", Terminal: true}, nil, false
		}
		if ip == "" || ips[ip] {
			return unknown, nil, false
		}
		ids[id], ips[ip] = true, true
		hosts = append(hosts, ECSHost{ID: id, Name: name, IP: ip})
	}
	if createdHosts != created || importedHosts != imported {
		return now, nil, false
	}
	now.Outcome, now.Terminal = CSBStackSucceeded, true
	return now, hosts, importedHosts > 0
}

func ecsReplyCount(value any) (int, bool) {
	if value == nil {
		return 0, true
	}
	var text string
	switch typed := value.(type) {
	case json.Number:
		text = typed.String()
	case string:
		text = typed
	default:
		return 0, false
	}
	count, err := strconv.Atoi(text)
	return count, err == nil && count >= 0 && count <= 10 && strconv.Itoa(count) == text
}

func ecsBucket(row document, name string) (map[string]any, bool) {
	value := row[name]
	if value == nil {
		return nil, true
	}
	hosts, ok := value.(map[string]any)
	return hosts, ok
}

// Select an unambiguous address group, preserving the original first address
// within that group. Canonicalize the IP before detecting duplicate hosts.
func ecsAddress(field any, vpc, subnet string) (ip string, empty bool) {
	if field == nil {
		return "", true
	}
	groups, ok := field.(map[string]any)
	if !ok {
		return "", false
	}
	if len(groups) == 0 {
		return "", true
	}
	selected := groups[subnet]
	if selected == nil {
		selected = groups[vpc]
	}
	if selected == nil && len(groups) == 1 {
		for _, value := range groups {
			selected = value
		}
	}
	if selected == nil {
		return "", false
	}
	addresses, ok := selected.([]any)
	if !ok || len(addresses) == 0 {
		return "", ok
	}
	row, ok := addresses[0].(map[string]any)
	if !ok {
		return "", false
	}
	for _, key := range []string{"OS-EXT-IPS:type", "type"} {
		if by, exists := row[key]; exists && by != "fixed" {
			return "", false
		}
	}
	text, _ := row["addr"].(string)
	addr, err := netip.ParseAddr(text)
	if err != nil || addr.Zone() != "" {
		return "", false
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() {
		return "", false
	}
	return addr.String(), false
}
