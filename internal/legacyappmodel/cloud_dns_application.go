package legacyappmodel

import (
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type CloudDNSScope struct {
	ZoneID        string   `json:"zoneId"`
	ZoneName      string   `json:"zoneName,omitempty"`
	RecordTypes   []string `json:"recordTypes,omitempty"`
	ComponentType string   `json:"componentType,omitempty"`
}

var dnsType = regexp.MustCompile(`^[A-Z][A-Z0-9-]{0,15}$`)
var dnsRecordSeparators = regexp.MustCompile(`[,; ]`)
var errCloudDNSInput = modelError("DNS 记录与本环境登记的区域、名称或类型不匹配")

func validDNSRecordName(value string) bool {
	value = strings.TrimSuffix(value, ".")
	if value == "" || len(value) > 253 || !utf8.ValidString(value) {
		return false
	}
	for i, label := range strings.Split(value, ".") {
		if i == 0 && label == "*" {
			continue
		}
		if len(label) == 0 || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, r := range label {
			if r != '-' && r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
				return false
			}
		}
	}
	return true
}

func normalizeCloudDNSScope(scope CloudDNSScope) (CloudDNSScope, error) {
	if scope.ComponentType == "" {
		scope.ComponentType = "hcs.dns.record"
	}
	scope.ZoneName = strings.ToLower(strings.TrimSuffix(scope.ZoneName, "."))
	if !csbStackToken.MatchString(scope.ZoneID) || !csbStackToken.MatchString(scope.ComponentType) ||
		scope.ZoneName != "" && (!validDNSRecordName(scope.ZoneName) || strings.Contains(scope.ZoneName, "*")) || len(scope.RecordTypes) > 32 {
		return CloudDNSScope{}, errCSBStackRegistration
	}
	scope.RecordTypes = slices.Clone(scope.RecordTypes)
	for i, kind := range scope.RecordTypes {
		scope.RecordTypes[i] = strings.ToUpper(kind)
		if !dnsType.MatchString(scope.RecordTypes[i]) {
			return CloudDNSScope{}, errCSBStackRegistration
		}
	}
	slices.Sort(scope.RecordTypes)
	scope.RecordTypes = slices.Compact(scope.RecordTypes)
	return scope, nil
}

func buildCloudDNSApplication(point document, target CSBResourceTarget) (document, error) {
	scope := target.DNS
	name := point.string("recordName")
	recordType := point.string("recordType")
	canonical := strings.ToLower(strings.TrimSuffix(name, "."))
	description, ok := point["recordDescription"].(string)
	if !ok || strings.TrimSpace(description) == "" || len(description) > 4096 || !validDNSRecordName(name) ||
		scope.ZoneName != "" && canonical != scope.ZoneName && !strings.HasSuffix(canonical, "."+scope.ZoneName) ||
		point.string("zoneId") != "" && point.string("zoneId") != scope.ZoneID ||
		!dnsType.MatchString(strings.ToUpper(recordType)) || len(scope.RecordTypes) > 0 && !slices.Contains(scope.RecordTypes, strings.ToUpper(recordType)) {
		return nil, errCloudDNSInput
	}
	text, ok := point["records"].(string)
	if !ok || strings.TrimSpace(text) == "" || len(text) > 16384 || strings.ContainsAny(text, "\x00\r\n") {
		return nil, errCloudDNSInput
	}
	// Java String.split("[,; ]") drops trailing empty entries while retaining
	// interior ones. Supplying one separator per address is valid for A/AAAA.
	records := dnsRecordSeparators.Split(text, -1)
	for len(records) > 0 && records[len(records)-1] == "" {
		records = records[:len(records)-1]
	}
	if len(records) == 0 || len(records) > 256 {
		return nil, errCloudDNSInput
	}
	for _, value := range records {
		if value != "" && (strings.EqualFold(recordType, "A") || strings.EqualFold(recordType, "AAAA")) {
			addr, err := netip.ParseAddr(value)
			if err != nil || addr.Zone() != "" || strings.EqualFold(recordType, "A") != addr.Is4() {
				return nil, errCloudDNSInput
			}
		}
	}
	record := document{"name": strings.TrimSuffix(name, ".") + ".", "type": scope.ComponentType,
		"properties": document{"description": description, "type": recordType, "ttl": 300, "records": records, "zoneId": scope.ZoneID},
		// Preserve the released DNS component's actual output paths.
		"output": document{"id": document{"valuePath": "id"}, "ttl": document{"valuePath": "type"}, "type": document{},
			"records": document{"valuePath": "records"}, "name": document{"valuePath": "name", "function": "Fn::substring(0,-1)"}}}
	return document{"kind": "Application", "apiVersion": "v3",
		"metadata": document{"name": target.StackName, "region": target.Region, "importexist": target.ImportExisting},
		"spec":     document{"components": []document{record}}}, nil
}
