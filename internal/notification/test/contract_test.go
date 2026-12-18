package notification_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

func TestNotificationRuntimeContractPostgres(t *testing.T) {
	f := newFixture(t)
	offline, specs := app.CollectOpenAPIWithSpecs()
	var live openapi.Document
	f.call("GET", api+"/openapi.json", admin, "", nil, 200, &live)
	match := func(spec httpx.RouteSpec) bool { return spec.Tag == "notification" }
	if problems := openapi.ValidateDomainWriteContracts(specs, offline, match); len(problems) > 0 {
		t.Fatal(problems)
	}
	operations, writes := 0, 0
	for _, spec := range specs {
		if !match(spec) {
			continue
		}
		operations++
		method := strings.ToLower(spec.Method)
		current := live.Paths[spec.Pattern][method].(map[string]any)
		actual, _ := json.Marshal(current)
		expected, _ := json.Marshal(offline.Paths[spec.Pattern][method])
		if !bytes.Equal(actual, expected) {
			t.Fatalf("runtime operation mismatch %s %s", method, spec.Pattern)
		}
		status := "200"
		if method == "post" {
			status = "201"
			if strings.HasSuffix(spec.Pattern, "/test") {
				status = "202"
			}
		}
		if current["responses"].(map[string]any)[status] == nil {
			t.Fatalf("missing %s response", status)
		}
		if spec.Scope == httpx.ScopeEnvironment && spec.EnvParam != "project" {
			t.Fatal("missing environment parameter")
		}
		if method == "get" {
			continue
		}
		writes++
		found := false
		for _, param := range current["parameters"].([]any) {
			p := param.(map[string]any)
			if p["in"] == "header" && p["name"] == "Idempotency-Key" && p["required"] == true {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing required key for %s", spec.Pattern)
		}
	}
	if operations != 10 || writes != 5 {
		t.Fatalf("operations=%d writes=%d", operations, writes)
	}
	for _, name := range []string{"CreateChannelRequest", "UpdateChannelRequest", "NotificationChannel", "NotificationOption"} {
		for _, doc := range []openapi.Document{offline, live} {
			props := doc.Components.Schemas[name].(map[string]any)["properties"].(map[string]any)
			enum, _ := json.Marshal(props["kind"].(map[string]any)["enum"])
			if string(enum) != `["webhook","wecom","dingtalk","feishu","smtp"]` {
				t.Fatalf("kind contract %s=%s", name, enum)
			}
		}
	}
	for _, name := range []string{"CreateChannelRequest", "UpdateChannelRequest"} {
		properties := live.Components.Schemas[name].(map[string]any)["properties"].(map[string]any)
		for _, field := range []string{"url", "signingSecret", "smtpPassword"} {
			if properties[field].(map[string]any)["writeOnly"] != true {
				t.Fatalf("missing writeOnly for %s.%s", name, field)
			}
		}
	}
	for _, name := range []string{"Channel", "NotificationChannel", "TestResult", "NotificationOption", "NotificationBinding"} {
		props := live.Components.Schemas[name].(map[string]any)["properties"].(map[string]any)
		if props["url"] != nil || props["signingSecret"] != nil || props["smtpPassword"] != nil ||
			name == "NotificationOption" && (props["urlHost"] != nil || props["smtpHost"] != nil || props["smtpFrom"] != nil || props["smtpTo"] != nil || props["smtpUsername"] != nil || props["hasSmtpPassword"] != nil) {
			t.Fatalf("sensitive %s projection", name)
		}
	}
	t.Log("10 online/offline notification operations agree. Five mandatory idempotency headers, write-only connection fields and status codes verified")
}
