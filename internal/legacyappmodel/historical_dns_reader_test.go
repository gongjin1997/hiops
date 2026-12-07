package legacyappmodel

import (
	"encoding/json"
	"testing"
)

func TestHistoricalDNSReaderBinding(t *testing.T) {
	read := func(t *testing.T, environment string, entry historicalRuntimeConnection) *HistoricalDNSReader {
		t.Helper()
		raw, err := json.Marshal(map[string]historicalRuntimeConnection{environment: entry})
		if err != nil {
			t.Fatal(err)
		}
		readers, err := DecodeHistoricalDNSReaders(string(raw))
		if err != nil {
			t.Fatal(err)
		}
		return readers[environment]
	}
	static := historicalRuntimeConnection{Endpoint: "https://RUNTIME.example.invalid.:0443", SourceApp: "original-app",
		DetailKey: "read-key", Authorization: "initial-secret", AuthorizationTenant: "original-tenant"}
	initial := read(t, "main", static)
	if initial.connection.Endpoint != "https://runtime.example.invalid/" || initial.connection.QueryScope != "metadata" {
		t.Fatal("HTTPS or receipt scope was not canonicalized")
	}
	rotated := static
	rotated.Endpoint, rotated.Authorization = "https://runtime.example.invalid/", "rotated-secret"
	if read(t, "main", rotated).binding != initial.binding {
		t.Fatal("stable static tenant could not rotate its secret")
	}
	for _, tc := range []struct {
		name   string
		change func(*historicalRuntimeConnection)
	}{
		{"endpoint", func(c *historicalRuntimeConnection) { c.Endpoint = "https://runtime.example.invalid/read" }},
		{"detail operation", func(c *historicalRuntimeConnection) { c.DetailKey = "other-operation" }},
		{"source application", func(c *historicalRuntimeConnection) { c.SourceApp = "other-app" }},
		{"authentication tenant", func(c *historicalRuntimeConnection) { c.AuthorizationTenant = "other-tenant" }},
		{"ID scope trust", func(c *historicalRuntimeConnection) { c.QueryScope = "id" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			modified := static
			tc.change(&modified)
			if read(t, "main", modified).binding == initial.binding {
				t.Fatal("binding survived an identity change")
			}
		})
	}
	if read(t, "child", static).binding == initial.binding {
		t.Fatal("binding survived an environment change")
	}

	opaque := static
	opaque.AuthorizationTenant = ""
	originalCredential := read(t, "main", opaque).binding
	opaque.Authorization = "rotated-secret"
	if read(t, "main", opaque).binding == originalCredential {
		t.Fatal("unlabelled credential changed without invalidating its binding")
	}
	iam := static
	iam.Authorization = ""
	iam.IAM = &RuntimeGlobalParameterIAMConfig{TokenKey: "issue-token", Enterprise: "registered-enterprise",
		Account: "registered-account", Secret: "initial-secret"}
	originalIAM := read(t, "main", iam).binding
	iam.IAM.Secret = "rotated-secret"
	if read(t, "main", iam).binding != originalIAM {
		t.Fatal("stable IAM identity could not rotate its secret")
	}
	iam.IAM.Account = "another-account"
	if read(t, "main", iam).binding == originalIAM {
		t.Fatal("changing the IAM account preserved the old binding")
	}
}

func TestHistoricalDNSReaderRejectsAmbiguousRegistration(t *testing.T) {
	const base = `{"main":{"endpoint":"https://runtime.example.invalid/detail","sourceApp":"original-app","detailKey":"read-key"`
	for _, suffix := range []string{
		`,"queryScope":"trust"}}`,
		`,"authorizationTenant":"unrelated"}}`,
		`,"iam":{"tokenKey":"issue-token","enterprise":"e","account":"a","secret":"s"}}}`,
		`,"authorizationTenant":"tenant","iam":{"tokenKey":"READ-KEY","enterprise":"e","account":"a","secret":"s"}}}`,
		`,"authorization":"static","authorizationTenant":"tenant","iam":{"tokenKey":"issue-token","enterprise":"e","account":"a","secret":"s"}}}`,
	} {
		if _, err := DecodeHistoricalDNSReaders(base + suffix); err == nil {
			t.Error("ambiguous authority or receipt scope was accepted")
		}
	}
}
