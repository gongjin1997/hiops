package site_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
)

func TestSnapshotValues(t *testing.T) {
	key := strings.Repeat("8a", 32)
	input := map[string]string{"service|lab|BANNER": "line 1\n欢迎使用", "environment||MODE": ""}
	for _, want := range []map[string]string{input, nil} {
		encoded, digest, err := site.SealSnapshotValues(key, "run-a", want)
		if err != nil || digest == "" || !strings.HasPrefix(encoded, "sealed:") {
			t.Fatal("missing frozen values or digest", err)
		}
		// 快照按交付任务读取的 JSON 内容记录，空集合与多行字符串都要保留。
		expected := want
		if expected == nil {
			expected = map[string]string{}
		}
		raw, err := json.Marshal(expected)
		if err != nil || digest != fmt.Sprintf("%x", sha256.Sum256(raw)) {
			t.Error("snapshot digest must identify the stored JSON")
		}
		got, err := site.OpenSnapshotValues(key, "run-a", encoded, digest)
		if err != nil || got == nil || !maps.Equal(got, want) {
			t.Fatal("frozen values changed", err)
		}
		for _, ref := range []struct{ key, id string }{{key, "run-b"}, {key, ""}, {"", "run-a"}} {
			if values, err := site.OpenSnapshotValues(ref.key, ref.id, encoded, digest); err == nil || values != nil {
				t.Error("incorrect snapshot reference returned values")
			}
		}
	}
}

func TestParameterDefaults(t *testing.T) {
	saved := map[string]string{
		"environment||BANNER":  "  title  ",
		"service|local|BANNER": "  ",
		"service|other|BANNER": "0",
		"environment||RETAIN":  "saved",
		"environment||UPGRADE": "label",
	}
	entries := []site.ParamSnapshotEntry{
		{Scope: "environment", Key: "BANNER", Value: "  title  "},
		{Scope: "service", ServiceName: "local", Key: "BANNER", Value: "  "},
		{Scope: "service", ServiceName: "other", Key: "BANNER", Value: "0"},
		{Scope: "environment", Key: "RETAIN", Value: "已设置", Sensitive: true},
		{Scope: "environment", Key: "UPGRADE", Value: "label"},
	}
	before, prior := maps.Clone(saved), slices.Clone(entries)
	defs := []version.ParamDefinition{
		{Scope: "environment", Key: "BANNER", DefaultValue: "different"},
		{Scope: "service", Service: "local", Key: "BANNER", DefaultValue: "  version  "},
		{Scope: "service", Service: "other", Key: "BANNER", DefaultValue: "1"},
		{Scope: "environment", Key: "RETAIN", DefaultValue: "ignored"},
		{Scope: "environment", Key: "UPGRADE", Type: " SeCrEt "},
		{Scope: "environment", Key: "BLANK", DefaultValue: " \t "},
		{Scope: "environment", Key: "NEW", Type: "secret", DefaultValue: "internal"},
		{Scope: "service", Service: "local", Key: "NEW", Sensitive: true, DefaultValue: "second"},
	}
	vals, redacted := site.ResolveParamSnapshot(saved, entries, defs)
	want := maps.Clone(before)
	want["service|local|BANNER"] = "  version  "
	want["environment||NEW"] = "internal"
	want["service|local|NEW"] = "second"
	if !maps.Equal(vals, want) || len(redacted) != len(want) {
		t.Fatal("wrong parameter precedence or duplicate keys")
	}
	seen := map[string]bool{}
	for _, entry := range redacted {
		key := entry.Scope + "|" + entry.ServiceName + "|" + entry.Key
		expected, exists := want[key]
		sensitive := entry.Key != "BANNER"
		if sensitive {
			expected = "已设置"
		}
		if !exists || seen[key] || entry.Sensitive != sensitive || entry.Value != expected {
			t.Errorf("wrong public value or classification for %q", key)
		}
		seen[key] = true
	}
	if !maps.Equal(saved, before) || !slices.Equal(entries, prior) {
		t.Fatal("version defaults changed the input shared with another version")
	}
	vals, redacted = site.ResolveParamSnapshot(nil, nil, defs[6:7])
	if vals["environment||NEW"] != "internal" || len(redacted) != 1 || !redacted[0].Sensitive || redacted[0].Value != "已设置" {
		t.Fatal("a new site lost its protected default")
	}
}
