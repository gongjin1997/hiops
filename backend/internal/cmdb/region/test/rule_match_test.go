package region_test

import (
	"testing"
	"time"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/region"
)

type doc = catalog.Doc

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
		if got := region.MatchHostnamePattern(tc.pattern, tc.host); got != tc.want {
			t.Errorf("MatchHostnamePattern(%q, %q) = %v want %v", tc.pattern, tc.host, got, tc.want)
		}
	}
}

func TestMatchRegionRulesPriorityAndConditions(t *testing.T) {
	on, off := true, false
	rules := []region.RegionRule{
		{ID: "r-low", Name: "兜底网段", Priority: 50, Enabled: &on, CIDRs: []string{"10.20.0.0/16"}, TargetRegion: "cn-east-1", TargetSecurityZone: "app"},
		{ID: "r-disabled", Name: "停用规则", Priority: 1, Enabled: &off, CIDRs: []string{"10.20.0.0/16"}, TargetRegion: "wrong"},
		{ID: "r-high", Name: "DMZ 网关", Priority: 10, Enabled: &on, CIDRs: []string{"10.20.0.0/16"}, HostnamePatterns: []string{"gw-*"}, Labels: map[string]string{"env": "prod"}, TargetRegion: "cn-east-1", TargetSecurityZone: "dmz", TargetTopologyNode: "topo-gw"},
	}

	// Matches high-priority combined rule (CIDR + hostname + label)
	matched := region.Match(rules, region.HostMatchInput{
		Hostname:  "gw-01",
		Addresses: []string{"10.20.1.5"},
		Labels:    map[string]string{"env": "prod"},
	})
	if matched == nil || matched.ID != "r-high" {
		t.Fatalf("expected r-high, got %+v", matched)
	}

	// Label mismatch falls through to lower-priority CIDR-only rule
	matched = region.Match(rules, region.HostMatchInput{
		Hostname:  "gw-01",
		Addresses: []string{"10.20.1.5"},
		Labels:    map[string]string{"env": "staging"},
	})
	if matched == nil || matched.ID != "r-low" {
		t.Fatalf("expected fallback r-low, got %+v", matched)
	}

	// Unmatched IP returns false
	if region.Match(rules, region.HostMatchInput{Hostname: "other", Addresses: []string{"192.168.1.10"}}) != nil {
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
	catalog.RecordHostFieldSources(host, []string{"os_info", "region_code"}, catalog.FieldSourceManual, now)

	changed := catalog.MergeCollectedHostFields(host, map[string]any{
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
	sources := catalog.HostFieldSources(host)
	if sources["os_info"].Source != catalog.FieldSourceManual || sources["uname"].Source != catalog.FieldSourceCollected {
		t.Fatalf("unexpected field sources: %+v", sources)
	}
}

func TestEvaluateReclassifyPreviewDoesNotMutate(t *testing.T) {
	on := true
	now := time.Now().UTC()
	h1 := doc{"id": "h1", "host_name": "web-01", "host_innerip": "10.30.1.5", "region_code": "manual-region"}
	catalog.RecordHostFieldSources(h1, []string{"region_code"}, catalog.FieldSourceManual, now)
	h2 := doc{"id": "h2", "host_name": "web-02", "host_innerip": "10.30.1.6"}
	rules := []region.RegionRule{{
		ID: "r1", Name: "Web 规则", Priority: 10, Enabled: &on,
		CIDRs: []string{"10.30.0.0/16"}, TargetRegion: "cn-south-1", TargetSecurityZone: "dmz", TargetTopologyNode: "topo-web",
	}}

	places := catalog.MasterData{
		catalog.LevelRegion: {"cn-south-1": {ID: "cn-south-1", Code: "cn-south-1", Name: "南区"}},
		catalog.LevelZone:   {"dmz": {ID: "dmz", Code: "dmz", Name: "内网", RegionID: "cn-south-1"}},
	}
	report, changed := region.Reclassify([]doc{h1, h2}, rules, places, false, now)
	if report.TotalHosts != 2 || report.MatchedHosts != 2 || report.UpdatedHosts != 2 || len(changed) != 2 {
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

func TestMatchRegionRuleTieBreaksAndIsolation(t *testing.T) {
	now := time.Now()
	rules := []region.RegionRule{
		{ID: "first", Priority: 2, CreatedAt: now, HostnamePatterns: []string{"app-*"}},
		{ID: "b", Priority: 2, CreatedAt: now.Add(-time.Hour), HostnamePatterns: []string{"app-*"}},
		{ID: "a", Priority: 2, CreatedAt: now.Add(-time.Hour), HostnamePatterns: []string{"app-*"}},
		{ID: "unrelated", Priority: 1, CreatedAt: now, HostnamePatterns: []string{"db-*"}},
	}
	input := region.HostMatchInput{Hostname: "app-01"}
	match := region.Match(rules, input)
	if match == nil || match.ID != "a" {
		t.Fatalf("want earlier rule then lowest ID, got %+v", match)
	}
	match.ID = "changed"
	if rules[0].ID != "first" || rules[2].ID != "a" || region.Match(rules, input).ID != "a" {
		t.Fatal("matching or editing the result changed the shared rule order or identity")
	}
}
