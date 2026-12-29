package version_test

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"hiops/internal/delivery/version"
)

// The example in the format document must import, and every field the parser
// knows must be described there.
func TestManifestFormatDocument(t *testing.T) {
	raw, err := os.ReadFile("../../../../../docs/交付清单格式.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	m := regexp.MustCompile("(?s)<!-- example:manifest -->\n```json\n(.*?)```").FindStringSubmatch(doc)
	if m == nil {
		t.Fatal("the document has no example manifest")
	}
	manifest, _, _, err := version.ParseAndValidateManifestV2([]byte(m[1]), nil, false)
	if err != nil {
		t.Fatalf("the example is rejected: %v", err)
	}
	if len(manifest.Services) != 2 || len(manifest.Scripts) != 1 || len(manifest.Connections) != 1 {
		t.Fatalf("the example lost content: %+v", manifest)
	}
	sample := manifest
	sample.Artifactory = append([]version.ArtifactEntry(nil), manifest.Artifactory...)
	sample.Artifactory[0].Type, sample.Artifactory[0].ServiceName = " IMAGE\t", "\torder-api "
	encoded, err := json.Marshal(sample)
	if err != nil {
		t.Fatal(err)
	}
	normalized, _, _, err := version.ParseAndValidateManifestV2(encoded, nil, false)
	if err != nil || normalized.Artifactory[0].Type != "image" || normalized.Artifactory[0].ServiceName != "order-api" {
		t.Fatalf("artifact scope is not canonical: %v", err)
	}
	for _, tc := range []struct {
		key, value string
		ok         bool
	}{
		{"cpu", "500m", true}, {"memory", "1024Mi", true}, {"memory", "1Gi", true},
		{"cpu", "500x", false}, {"cpu", "2", false}, {"cpuApply", "500m", false}, {"memoryRequest", "1Gi", false},
	} {
		sample := manifest
		sample.Services = append([]version.ServiceSpec(nil), manifest.Services...)
		sample.Services[0].DefaultSpec = map[string]string{tc.key: tc.value, "cpuLimit": "1", "memoryLimit": "1Gi"}
		raw, err := json.Marshal(sample)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, _, err = version.ParseAndValidateManifestV2(raw, nil, false); (err == nil) != tc.ok {
			t.Fatalf("defaultSpec %s=%s: %v", tc.key, tc.value, err)
		}
	}
	_, rules, _ := strings.Cut(doc, "<!-- /example:manifest -->")
	seen := map[reflect.Type]bool{}
	var check func(reflect.Type)
	check = func(typ reflect.Type) {
		for typ.Kind() == reflect.Slice || typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct || seen[typ] {
			return
		}
		seen[typ] = true
		for i := range typ.NumField() {
			name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			if name == "-" || (typ.Name() == "ArtifactEntry" && (name == "size" || name == "transferred")) {
				continue
			}
			if !strings.Contains(rules, "`"+name+"`") {
				t.Errorf("%s.%s is not described", typ.Name(), name)
			}
			check(typ.Field(i).Type)
		}
	}
	check(reflect.TypeFor[version.ManifestV2]())
}

func TestResourceSpecMatchesQuantities(t *testing.T) {
	planned := map[string]string{"cpu": "0.5", "memory": "1Gi", "cpuLimit": "2", "memoryLimit": "2048Mi"}
	running := map[string]string{"cpu": "500m", "memory": "1024Mi", "cpuLimit": "2000m", "memoryLimit": "2Gi", "image": "current"}
	if !version.ResourceSpecMatches(running, planned) {
		t.Fatal("equivalent values would schedule an unnecessary resize")
	}
	for _, v := range []string{"", "0.5000000001", "499m", "wrong"} {
		running["cpu"] = v
		if version.ResourceSpecMatches(running, planned) {
			t.Fatalf("accepted %q", v)
		}
	}
}

func TestDeclaredServiceConnections(t *testing.T) {
	const sql = `{"formatVersion":2,"product":"erp","version":"1.0.0","artifactory":[{"id":"db","path":"db/init.sql","checksum_sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}],"services":[{"name":"db","deployMode":"template","sqlFile":"/init.sql","sqlVersion":"1","artifactRefs":["db"]}],"connections":[{"name":"orders","urlParam":"DSN"}]}`
	for _, tc := range []struct {
		name, from, to string
		ok             bool
	}{
		{"single without connection", "", "", false},
		{"specified", `"name":"db"`, `"name":"db","connection":"orders"`, true},
		{"timeout boundary", `"name":"db"`, `"name":"db","connection":"orders","deployTimeoutSeconds":86400`, true},
		{"timeout exceeds SQL executor", `"name":"db"`, `"name":"db","connection":"orders","deployTimeoutSeconds":86401`, false},
		{"unknown", `"name":"db"`, `"name":"db","connection":"other"`, false},
		{"ambiguous", `"connections":[`, `"connections":[{"name":"second","urlParam":"SECOND"},`, false},
		{"not declared", `{"name":"orders","urlParam":"DSN"}`, ``, false},
		{"typo", `"name":"db"`, `"name":"db","connction":"orders"`, false},
		{"not a single document", `"DSN"}]}`, `"DSN"}]} {}`, false},
	} {
		raw := strings.Replace(sql, tc.from, tc.to, 1)
		_, _, _, err := version.ParseAndValidateManifestV2([]byte(raw), nil, false)
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	pv := version.ProductVersion{Connections: []version.ConnectionSpec{{Name: "orders", URLParam: "DSN"}}}
	for _, name := range []string{"", "other"} {
		if c, ok := version.ResolveServiceConnection(pv, version.ServiceSpec{Connection: name}); ok || c != (version.ConnectionSpec{}) {
			t.Fatalf("unexpected substitution for %q", name)
		}
	}
}

func TestManifestExecutionLimits(t *testing.T) {
	const sha = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	parse := func(fields string) (version.ManifestV2, error) {
		raw := `{"formatVersion":2,"product":"erp","version":"1","artifactory":[{"id":"app","path":"app.zip","checksum_sha256":"` + sha + `"}],
 "scripts":[{"name":"install","service":"orders","path":"install.sh","sha256":"` + sha + `"}],
 "services":[{"name":"orders","artifactRefs":["app"],` + fields + `}]}`
		m, _, _, err := version.ParseAndValidateManifestV2([]byte(raw), nil, false)
		return m, err
	}
	for _, field := range []string{
		`"deployTimeoutSeconds":-1`,
		`"deployTimeoutSeconds":10000`,
		`"deployMode":"container","containerManifest":"app.yaml","deployTimeoutSeconds":2147483648`,
		`"failurePolicy":{"onFailure":"skip"}`,
		`"failurePolicy":{"maxConcurrency":-1}`,
		`"failurePolicy":{"retryIntervalSeconds":-1}`,
		`"failurePolicy":{"retryCount":2147483647}`,
		`"failurePolicy":{"batchSize":-1}`,
		`"failurePolicy":{"failureTolerancePercent":101}`,
	} {
		if _, err := parse(field); err == nil || !strings.Contains(err.Error(), "orders") {
			t.Errorf("%s: %v", field, err)
		}
	}
	for _, field := range []string{
		`"failurePolicy":{"onFailure":"continue","retryCount":1,"failureTolerancePercent":100,"cancelOthersOnFailure":false}`,
		`"deployTimeoutSeconds":9999`,
		`"deployMode":"container","containerManifest":"app.yaml","deployTimeoutSeconds":10000`,
	} {
		if _, err := parse(field); err != nil {
			t.Errorf("valid %s: %v", field, err)
		}
	}
}

func TestManifestStagedArtifactNames(t *testing.T) {
	const sha = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const base = `{"formatVersion":2,"product":"erp","version":"1","artifactory":[
 {"id":"a","path":"first/app.zip","checksum_sha256":"` + sha + `"},
 {"id":"b","path":"second/app.zip","checksum_sha256":"` + sha + `"}],
 "scripts":[{"name":"orders-install","service":"orders","path":"install.sh","sha256":"` + sha + `"},{"name":"jobs-install","service":"jobs","path":"jobs.sh","sha256":"` + sha + `"}],
 "services":[`
	for _, tc := range []struct {
		services string
		valid    bool
	}{
		{`{"name":"orders","artifactRefs":["a","a"]}`, false},
		{`{"name":"orders","artifactRefs":["a","b"]}`, false},
		{`{"name":"orders","artifactRefs":["a"]},{"name":"jobs","artifactRefs":["b"]}`, true},
		{`{"name":"orders","artifactRefs":["a"]},{"name":"jobs","artifactRefs":["a"]}`, true},
	} {
		_, _, _, err := version.ParseAndValidateManifestV2([]byte(base+tc.services+`]}`), nil, false)
		if tc.valid != (err == nil) || err != nil && !strings.Contains(err.Error(), "orders") {
			t.Errorf("%s: %v", tc.services, err)
		}
	}
}

func TestManifestParameterScope(t *testing.T) {
	parse := func(params ...version.ParamDefinition) (version.ManifestV2, error) {
		m := version.ManifestV2{FormatVersion: 2, Product: "orders", Version: "v1",
			Artifactory: []version.ArtifactEntry{{ID: "zip", Path: "app.zip", ChecksumSHA256: strings.Repeat("a", 64)}},
			Services:    []version.ServiceSpec{{Name: "api", DeployMode: "none"}}, Parameters: params}
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		m, _, _, err = version.ParseAndValidateManifestV2(b, nil, false)
		return m, err
	}
	env := version.ParamDefinition{Key: "ZONE", Scope: "environment", Type: "string"}
	local := version.ParamDefinition{Key: " ZONE ", Scope: "service", Service: " api ", Type: " secret ", DefaultValue: "private-default"}
	m, err := parse(env, local)
	if err != nil || len(m.Parameters) != 2 || m.Parameters[1].Service != "api" || m.Parameters[1].Type != "secret" || !m.Parameters[1].IsSensitive() {
		t.Errorf("same key in different scopes: %v", err)
	}
	for name, p := range map[string]version.ParamDefinition{
		"missingScope":       {Key: "OTHER", Type: "string"},
		"scopeTypo":          {Key: "OTHER", Scope: "servcie", Service: "api", Type: "string"},
		"wrongOwner":         {Key: "OTHER", Scope: "environment", Service: "api", Type: "string"},
		"missingOwner":       {Key: "OTHER", Scope: "service", Type: "string"},
		"unknownOwner":       {Key: "OTHER", Scope: "service", Service: "typo", Type: "int"},
		"duplicate":          {Key: " ZONE ", Scope: "environment", Type: "bool"},
		"missingType":        {Key: "OTHER", Scope: "environment"},
		"unsupportedInteger": {Key: "OTHER", Scope: "environment", Type: "integer"},
		"unsupportedBoolean": {Key: "OTHER", Scope: "environment", Type: "boolean"},
		"duplicateLocal":     {Key: "ZONE", Scope: "service", Service: "api", Type: "port"},
		"unknownType":        {Key: "OTHER", Scope: "environment", Type: "secrt"},
	} {
		p.DefaultValue = "private-default"
		if _, err := parse(env, local, p); err == nil || strings.Contains(err.Error(), p.DefaultValue) {
			t.Errorf("%s should reject without quoting the value", name)
		}
	}
}
