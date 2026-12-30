package site_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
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
	before := maps.Clone(saved)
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
	vals := site.ResolveParamDefaults(saved, defs, "host")
	want := maps.Clone(before)
	want["service|local|BANNER"] = "  version  "
	want["environment||NEW"] = "internal"
	want["service|local|NEW"] = "second"
	if !maps.Equal(vals, want) || !maps.Equal(saved, before) {
		t.Fatal("default resolution changed the shared input or precedence")
	}
	if got := site.ResolveParamDefaults(nil, defs[6:7], "host"); got["environment||NEW"] != "internal" {
		t.Error("missing default on a new site")
	}
}

func TestParameterDefaultsFollowTarget(t *testing.T) {
	defs := []version.ParamDefinition{
		{Service: "api", Scope: "service", Key: "JAVA_HOME", TargetKind: "host", DefaultValue: "jdk"},
		{Service: "api", Scope: "service", Key: "PODS", TargetKind: "container", DefaultValue: "3"},
		{Service: "api", Scope: "service", Key: "DB_HOST", DefaultValue: "db.demo"},
	}
	saved := map[string]string{"service|api|JAVA_HOME": "/opt/jdk"}
	for _, kind := range []string{"host", "container"} {
		values := site.ResolveParamDefaults(saved, defs, kind)
		want := map[string]string{"DB_HOST": "db.demo"}
		if kind == "host" {
			want["JAVA_HOME"] = "/opt/jdk"
		} else {
			want["PODS"] = "3"
		}
		if got := site.ParamsForService(values, "", "api", kind); !maps.Equal(got, want) {
			t.Fatalf("%s: %v", kind, got)
		}
	}
	if saved["service|api|JAVA_HOME"] != "/opt/jdk" || len(saved) != 1 {
		t.Fatal("changed saved inputs")
	}
}
