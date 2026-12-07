package legacyappmodel

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestIACNativeScriptRegistryAndTransportSelection(t *testing.T) {
	const source = "hostname"
	digest := iacScriptDigest(source)
	rule := IACScriptRule{Environment: "extra", App: "extra", User: "root", Type: "sh", Digest: digest, Outputs: []string{"VERSION", "EMPTY"}}
	encode := func(entries ...IACScriptRule) string { raw, _ := json.Marshal(entries); return string(raw) }
	rules, err := ParseIACScriptRegistry(encode(rule))
	if err != nil {
		t.Fatal(err)
	}
	if !rules.Admits("extra", "extra", "root", digest, rule.fingerprint(), []string{"EMPTY"}) || rules.Admits("extra", "extra", "root", digest, rule.fingerprint(), []string{"UNKNOWN"}) ||
		rules.Admits("foreign", "extra", "root", digest, rule.fingerprint(), nil) {
		t.Fatal("native script registration scope")
	}
	for _, change := range []func(*IACScriptRule){
		func(r *IACScriptRule) { r.Digest = strings.ToUpper(digest) }, func(r *IACScriptRule) { r.User = "a\nb" },
		func(r *IACScriptRule) { r.Type = "arbitrary" }, func(r *IACScriptRule) { r.Outputs = []string{"A", "A"} },
		func(r *IACScriptRule) { r.Outputs = []string{"BAD.NAME"} }, func(r *IACScriptRule) { r.Environment = "" },
	} {
		in := rule
		in.Outputs = slices.Clone(rule.Outputs)
		change(&in)
		if _, err := ParseIACScriptRegistry(encode(in)); err == nil {
			t.Fatal("invalid native registration accepted", in)
		}
	}
	if _, err := ParseIACScriptRegistry(encode(rule, rule)); err == nil {
		t.Fatal("duplicate registration accepted")
	}
	r := httptest.NewRequest(http.MethodPost, IACJobPrefix+"/create", nil)
	r.SetPathValue("project", "extra")
	r.Header.Set("appid", "extra")
	saltKey := saltCommandKey{"extra", "extra", "root", sha256.Sum256([]byte(source))}
	cloud := &CloudRuntime{catalog: CloudCatalogSettings{SaltAPIKey: "fixture"}, saltCommands: map[saltCommandKey]saltCommandRegistration{saltKey: {Content: source}}}
	child := (*Provider)(nil).WithIACScriptScope(&Provider{cloudRuntime: cloud}, "extra", "extra")
	s := service{provider: child, iacAgent: IACAgentOperations{Scripts: rules, Observe: func(*http.Request, []string, string) (map[string]string, error) {
		t.Fatal("unexpected dispatch")
		return nil, nil
	}}}
	in := document{"agent": "saltstack", "type": "script", "execUser": "root", "script": source}
	if s.useNativeIACScript(r, in) || s.useIACBuiltin(r, source) {
		t.Fatal("scoped secondary environment lost the original Salt registration")
	}
	in["agent"] = "go"
	if !s.useNativeIACScript(r, in) {
		t.Fatal("explicit native request changed transport")
	}
	delete(cloud.saltCommands, saltKey)
	in["agent"] = "saltstack"
	if !s.useNativeIACScript(r, in) || !s.useIACBuiltin(r, source) {
		t.Fatal("registered native command unavailable")
	}
	in["script"] = source + " "
	if s.useNativeIACScript(r, in) {
		t.Fatal("digest was not exact")
	}
}
