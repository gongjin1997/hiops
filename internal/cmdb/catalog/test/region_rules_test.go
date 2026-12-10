package catalog_test

import (
	"testing"
	"time"

	"hiops/internal/cmdb/catalog"
)

type (
	RegionRule     = catalog.RegionRule
	HostMatchInput = catalog.HostMatchInput
	doc            = catalog.Doc
)

const (
	FieldSourceManual    = catalog.FieldSourceManual
	FieldSourceCollected = catalog.FieldSourceCollected
)

var (
	NormalizeAndValidateRegionRule = catalog.NormalizeAndValidateRegionRule
	MatchHostnamePattern           = catalog.MatchHostnamePattern
	MatchRegionRules               = catalog.MatchRegionRules
	RecordHostFieldSources         = catalog.RecordHostFieldSources
	MergeCollectedHostFields       = catalog.MergeCollectedHostFields
	HostFieldSources               = catalog.HostFieldSources
	EvaluateReclassify             = catalog.EvaluateReclassify
)

func TestRegionRuleValidation(t *testing.T) {
	enabled := true
	cases := []struct {
		name string
		rule RegionRule
		ok   bool
	}{
		{
			name: "valid cidr rule",
			rule: RegionRule{Name: "东区办公网", Priority: 10, Enabled: &enabled, CIDRs: []string{"10.10.0.0/16"}, TargetRegion: "cn-east-1"},
			ok:   true,
		},
		{
			name: "valid ipv6 and glob and labels",
			rule: RegionRule{Name: "核心数据库", Priority: 20, CIDRs: []string{"fd00:10::/64"}, HostnamePatterns: []string{"db-*.prod"}, Labels: map[string]string{"tier": "data"}, TargetSecurityZone: "data-zone", TargetTopologyNode: "topo-db"},
			ok:   true,
		},
		{
			name: "missing name",
			rule: RegionRule{CIDRs: []string{"10.0.0.0/8"}, TargetRegion: "cn-east-1"},
			ok:   false,
		},
		{
			name: "invalid cidr",
			rule: RegionRule{Name: "坏网段", CIDRs: []string{"10.999.0.0/16"}, TargetRegion: "cn-east-1"},
			ok:   false,
		},
		{
			name: "no conditions",
			rule: RegionRule{Name: "无条件", TargetRegion: "cn-east-1"},
			ok:   false,
		},
		{
			name: "no targets",
			rule: RegionRule{Name: "无目标", CIDRs: []string{"10.0.0.0/8"}},
			ok:   false,
		},
		{
			name: "priority out of range",
			rule: RegionRule{Name: "优先级越界", Priority: 200000, CIDRs: []string{"10.0.0.0/8"}, TargetRegion: "cn-east-1"},
			ok:   false,
		},
	}
	for _, tc := range cases {
		r := tc.rule
		err := NormalizeAndValidateRegionRule(&r)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err=%v want ok=%v", tc.name, err, tc.ok)
		}
	}
}

func TestMatchHostnamePattern(t *testing.T) {
	cases := []struct {
		pattern string
		host    string
		want    bool
	}{
		{"web-*", "web-01", true},
		{"WEB-*.prod", "web-api.prod", true},
		{"db-??", "db-01", true},
		{"db-??", "db-100", false},
		{"*gateway*", "hz-gateway-02", true},
		{"exact-host", "exact-host", true},
		{"exact-host", "exact-host-2", false},
	}
	for _, tc := range cases {
		if got := MatchHostnamePattern(tc.pattern, tc.host); got != tc.want {
			t.Errorf("MatchHostnamePattern(%q, %q) = %v want %v", tc.pattern, tc.host, got, tc.want)
		}
	}
}

func TestMatchRegionRulesPriorityAndConditions(t *testing.T) {
	on, off := true, false
	rules := []RegionRule{
		{ID: "r-low", Name: "兜底网段", Priority: 50, Enabled: &on, CIDRs: []string{"10.20.0.0/16"}, TargetRegion: "cn-east-1", TargetSecurityZone: "app"},
		{ID: "r-disabled", Name: "停用规则", Priority: 1, Enabled: &off, CIDRs: []string{"10.20.0.0/16"}, TargetRegion: "wrong"},
		{ID: "r-high", Name: "DMZ 网关", Priority: 10, Enabled: &on, CIDRs: []string{"10.20.0.0/16"}, HostnamePatterns: []string{"gw-*"}, Labels: map[string]string{"env": "prod"}, TargetRegion: "cn-east-1", TargetSecurityZone: "dmz", TargetTopologyNode: "topo-gw"},
	}

	// Matches high-priority combined rule (CIDR + hostname + label)
	matched, ok := MatchRegionRules(rules, HostMatchInput{
		Hostname:  "gw-01",
		Addresses: []string{"10.20.1.5"},
		Labels:    map[string]string{"env": "prod"},
	})
	if !ok || matched.ID != "r-high" {
		t.Fatalf("expected r-high, got %+v (%v)", matched, ok)
	}

	// Label mismatch falls through to lower-priority CIDR-only rule
	matched, ok = MatchRegionRules(rules, HostMatchInput{
		Hostname:  "gw-01",
		Addresses: []string{"10.20.1.5"},
		Labels:    map[string]string{"env": "staging"},
	})
	if !ok || matched.ID != "r-low" {
		t.Fatalf("expected fallback r-low, got %+v (%v)", matched, ok)
	}

	// Unmatched IP returns false
	if _, ok := MatchRegionRules(rules, HostMatchInput{Hostname: "other", Addresses: []string{"192.168.1.10"}}); ok {
		t.Fatalf("expected no rule match")
	}
}

func TestFieldProvenanceMergeProtectsManualValues(t *testing.T) {
	now := time.Date(2026, 12, 8, 13, 0, 0, 0, time.UTC)
	host := doc{
		"id":           "host-1",
		"host_name":    "app-01",
		"host_innerip": "10.20.1.10",
		"os_info":      "openEuler-manual",
		"region_code":  "cn-manual",
	}
	RecordHostFieldSources(host, []string{"os_info", "region_code"}, FieldSourceManual, now)

	changed, skipped := MergeCollectedHostFields(host, map[string]any{
		"os_info":     "linux",
		"uname":       "amd64",
		"cpu":         8,
		"region_code": "cn-east-1",
	}, now.Add(time.Minute))

	if !changed {
		t.Fatal("expected uname/cpu to be merged")
	}
	if host["os_info"] != "openEuler-manual" || host["region_code"] != "cn-manual" {
		t.Fatalf("manual fields were overwritten: %+v", host)
	}
	if host["uname"] != "amd64" || host["cpu"] != 8 {
		t.Fatalf("collected fields were not written: %+v", host)
	}
	if len(skipped) != 2 {
		t.Fatalf("expected 2 skipped manual fields, got %v", skipped)
	}
	sources := HostFieldSources(host)
	if sources["os_info"].Source != FieldSourceManual || sources["uname"].Source != FieldSourceCollected {
		t.Fatalf("unexpected field sources: %+v", sources)
	}
}

func TestEvaluateReclassifyPreviewDoesNotMutate(t *testing.T) {
	on := true
	now := time.Now().UTC()
	h1 := doc{"id": "h1", "host_name": "web-01", "host_innerip": "10.30.1.5", "region_code": "manual-region"}
	RecordHostFieldSources(h1, []string{"region_code"}, FieldSourceManual, now)
	h2 := doc{"id": "h2", "host_name": "web-02", "host_innerip": "10.30.1.6"}
	rules := []RegionRule{{
		ID: "r1", Name: "Web 规则", Priority: 10, Enabled: &on,
		CIDRs: []string{"10.30.0.0/16"}, TargetRegion: "cn-south-1", TargetSecurityZone: "dmz", TargetTopologyNode: "topo-web",
	}}

	report := EvaluateReclassify([]doc{h1, h2}, rules, false)
	if !report.Preview || report.TotalHosts != 2 || report.MatchedHosts != 2 || report.UpdatedHosts != 2 {
		t.Fatalf("unexpected report summary: %+v", report)
	}
	// h1's manual region_code must be skipped, while security_area and topology_node change
	if report.Items[0].After["region_code"] != "manual-region" || len(report.Items[0].SkippedManualFields) != 1 || report.Items[0].SkippedManualFields[0] != "region_code" {
		t.Fatalf("expected manual region_code skipped on h1: %+v", report.Items[0])
	}
	// Original host docs must remain untouched by preview
	if h1["security_area"] != nil || h2["region_code"] != nil {
		t.Fatalf("preview mutated source host docs: h1=%+v h2=%+v", h1, h2)
	}
}
