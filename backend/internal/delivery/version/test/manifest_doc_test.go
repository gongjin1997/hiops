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
	sample.Artifactory[0].ImageDigest = "sha256:" + strings.Repeat("d", 64)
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
			if name == "-" || (typ.Name() == "ArtifactEntry" && name == "size") {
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
	const sql = `{"formatVersion":2,"product":"erp","version":"1.0.0","artifactory":[{"id":"db","path":"db/init.sql","checksum_sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}],"services":[{"name":"db","sqlFile":"init.sql","sqlVersion":"1","artifactRefs":["db"]}],"connections":[{"name":"orders"}]}`
	for _, tc := range []struct {
		name, from, to string
		ok             bool
	}{
		{"single without connection", "", "", false},
		{"specified", `"name":"db"`, `"name":"db","connection":"orders"`, true},
		{"timeout boundary", `"name":"db"`, `"name":"db","connection":"orders","deployTimeoutSeconds":86400`, true},
		{"timeout exceeds SQL executor", `"name":"db"`, `"name":"db","connection":"orders","deployTimeoutSeconds":86401`, false},
		{"unknown", `"name":"db"`, `"name":"db","connection":"other"`, false},
		{"ambiguous", `"connections":[`, `"connections":[{"name":"second"},`, false},
		{"removed parameter connection", `{"name":"orders"}`, `{"name":"orders","urlParam":"JDBC"}`, false},
		{"not declared", `{"name":"orders"}`, ``, false},
		{"typo", `"name":"db"`, `"name":"db","connction":"orders"`, false},
		{"not a single document", `"orders"}]}`, `"orders"}]} {}`, false},
	} {
		raw := strings.Replace(sql, tc.from, tc.to, 1)
		_, _, _, err := version.ParseAndValidateManifestV2([]byte(raw), nil, false)
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	pv := version.ProductVersion{Connections: []version.ConnectionSpec{{Name: "orders"}}}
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

func TestManifestImageDigest(t *testing.T) {
	const file = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const digest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	for _, tc := range []struct {
		kind, tag, digest string
		valid             bool
	}{
		{"image", "1.2", digest, true}, {"image", "", digest, true}, {"image", "v1", "", false},
		{"image", "v2", file, false}, {"image", "v3", "sha256:bad", false},
		{"image", "tag@sha256:" + file, digest, false}, {"package", "v2", digest, false},
	} {
		raw := `{"formatVersion":2,"product":"orders","version":"1","artifactory":[
 {"id":"web","type":"` + tc.kind + `","name":"web","version":"` + tc.tag + `","path":"web.tar","checksum_sha256":"` + file + `","image_digest":"` + tc.digest + `"}],
 "services":[{"name":"web","deployMode":"container","containerManifest":"web.yaml","artifactRefs":["web"]}]}`
		m, _, _, err := version.ParseAndValidateManifestV2([]byte(raw), nil, false)
		if (err == nil) != tc.valid {
			t.Errorf("%+v: %v", tc, err)
		}
		if err == nil && (m.Artifactory[0].ImageDigest != digest || m.Artifactory[0].ChecksumSHA256 != file) {
			t.Fatal("image and file digests must remain independent")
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

func parseParameters(t *testing.T, params ...version.ParamDefinition) (version.ManifestV2, error) {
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

func TestManifestParameterScope(t *testing.T) {
	env := version.ParamDefinition{Key: "ZONE", Scope: "environment", Type: "string"}
	local := version.ParamDefinition{Key: " ZONE ", Scope: "service", Service: " api ", Type: " secret ", DefaultValue: "private-default"}
	m, err := parseParameters(t, env, local)
	if err != nil || len(m.Parameters) != 2 || m.Parameters[1].Service != "api" || m.Parameters[1].Type != "secret" || !m.Parameters[1].IsSensitive() {
		t.Errorf("same key in different scopes: %v", err)
	}
	for name, p := range map[string]version.ParamDefinition{
		"platform":           {Key: "HIOPS_ACTION", Scope: "environment", Type: "string"},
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
		if _, err := parseParameters(t, env, local, p); err == nil || strings.Contains(err.Error(), local.DefaultValue) {
			t.Errorf("%s should reject without quoting the value", name)
		}
	}
}

func TestManifestParameterValues(t *testing.T) {
	for _, tc := range []struct{ typ, good, bad string }{
		{"bool", "true", "1"},
		{"bool", "false", "0"},
		{"int", "-123456789012345678", "1234567890123456789"},
		{"int", "0", "+4"},
		{"int", "-1", " 77 "},
		{"port", "65535", "65536"},
		{"port", "1", "0"},
		{"host_list", "one-1,db.example:80,::1", "one, two"},
		{"jdbc", "jdbc:postgresql://db/app", "postgres://"},
		{"jdbc", "postgres://db/app", "http://db"},
		{"string", "  title  ", "v\x00x"},
		{"secret", "line 1\nline 2", "a\x00b"},
	} {
		p := version.ParamDefinition{Key: "PARAM", Scope: "environment", Type: tc.typ, Required: true, Sensitive: true}
		for _, value := range []string{"", tc.good, tc.bad} {
			p.DefaultValue = value
			_, err := parseParameters(t, p)
			if (err != nil) != (value == tc.bad) || err != nil && !strings.Contains(err.Error(), "PARAM") {
				t.Errorf("wrong default validation for %s %q: %v", tc.typ, value, err)
			}
		}
		for _, required := range []bool{true, false} {
			p.Required = required
			rules := version.ComputeScriptParamRules(version.ScriptEntry{Params: []string{p.Key}}, []version.ParamDefinition{p})
			valid := regexp.MustCompile("^(?:" + rules[p.Key] + ")$")
			if !valid.MatchString(tc.good) || valid.MatchString("") == required || (tc.typ != "port" && tc.typ != "jdbc" && valid.MatchString(tc.bad)) {
				t.Errorf("inconsistent %s rule for required=%t", tc.typ, required)
			}
		}
	}
}

func TestExpandParams(t *testing.T) {
	values := map[string]string{"A": "${B}", "B": "blue", "SPACE": " \t", "PAD": " x "}
	got, missing := version.ExpandParams("${A}/${B}/${A}/${PAD}", values)
	if len(missing) != 0 || got != "${B}/blue/${B}/ x " {
		t.Fatalf("unexpected recursive substitution: %q %v", got, missing)
	}
	got, missing = version.ExpandParams("${Z}-${B}-${SPACE}-${Z}", values)
	if got != "" || !reflect.DeepEqual(missing, []string{"SPACE", "Z"}) {
		t.Fatalf("partial result or unsorted missing keys: %q %v", got, missing)
	}
}

func modeManifest(svc version.ServiceSpec) version.ManifestV2 {
	m := version.ManifestV2{FormatVersion: 2, Product: "order-demo", Version: "1", Services: []version.ServiceSpec{svc}}
	if svc.TemplateRef != "" {
		m.Artifactory = []version.ArtifactEntry{{ID: "art-" + svc.TemplateRef, Type: "template", Path: "template.json", ChecksumSHA256: strings.Repeat("a", 64)}}
	}
	return m
}

func TestDeploymentModesFollowVersionInputs(t *testing.T) {
	for _, tc := range []struct {
		name, mode, file, sql, ref, want string
		bad                              bool
	}{
		{"host", "", "", "", "app", "host", false},
		{"database", "", "", "db.sql", "", "database", false},
		{"container", "", "app.yaml", "", "", "container", false},
		{"both", "", "app.yaml", "", "app", "dual", false},
		{"explicit", "dual", "app.yaml", "", "app", "dual", false},
		{"incomplete", "dual", "app.yaml", "", "", "", true},
		{"mixed", "host", "app.yaml", "", "app", "", true},
		{"legacy template", "template", "", "", "app", "", true},
		{"legacy release", "release", "", "", "app", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := version.ServiceSpec{Name: "api", DeployMode: tc.mode, SQLFile: tc.sql, ContainerManifest: tc.file, TemplateRef: tc.ref}
			m := modeManifest(svc)
			if tc.sql != "" {
				m.Services[0].Connection = "db"
				m.Connections = []version.ConnectionSpec{{Name: "db", Type: "postgres"}}
			}
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			got, _, _, err := version.ParseAndValidateManifestV2(raw, nil, false)
			if tc.bad {
				if err == nil {
					t.Fatal("invalid service accepted")
				}
				return
			}
			if err != nil || len(got.Services) != 1 || got.Services[0].DeployMode != tc.want {
				t.Fatalf("expected %q: %v", tc.want, err)
			}
			s := got.Services[0]
			if (s.Supports("host") && s.Supports("container")) != (tc.want == "dual") {
				t.Fatalf("wrong choices for %s", tc.want)
			}
		})
	}
}

func TestDeploymentModesParameterScope(t *testing.T) {
	for _, tc := range []struct {
		service, kind string
		dual, valid   bool
	}{
		{"api", "host", true, true}, {"api", "container", true, true}, {"api", "container", false, false},
		{"api", "shell", true, false}, {"", "host", true, false}, {"", "", false, true},
	} {
		p := version.ParamDefinition{Key: "ENDPOINT", Type: "string", Scope: "service", Service: tc.service, TargetKind: tc.kind}
		if tc.service == "" {
			p.Scope = "environment"
		}
		svc := version.ServiceSpec{Name: "api", TemplateRef: "install"}
		if tc.dual {
			svc.ContainerManifest = "api.yaml"
		}
		m := modeManifest(svc)
		m.Parameters = []version.ParamDefinition{p}
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := version.ParseAndValidateManifestV2(raw, nil, false); (err == nil) != tc.valid {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

func TestKitPaths(t *testing.T) {
	const name = "src/v1..2/订单"
	digest := strings.Repeat("a", 64)
	for _, field := range []string{"package", "script", "sqlFile", "sqlRollbackFile", "containerManifest"} {
		t.Run(field, func(t *testing.T) {
			m := version.ManifestV2{FormatVersion: 2, Product: "orders", Version: "1", Connections: []version.ConnectionSpec{{Name: "orders"}},
				Services:    []version.ServiceSpec{{Name: "web", ArtifactRefs: []string{"jar"}}, {Name: "db", Connection: "orders", SQLFile: "init.sql", SQLVersion: "1"}},
				Artifactory: []version.ArtifactEntry{{ID: "jar", Type: "package", Path: "package.jar", ChecksumSHA256: digest}},
				Scripts:     []version.ScriptEntry{{Name: "start", Service: "web", Path: "start.sh", Type: "shell", SHA256: digest}},
			}
			for _, path := range []string{name, "/x", "x/../y", "./x", "x/./y", "x//y", "x\\y", "x\ty", "x/\u200by", "x:/y", "x/ y"} {
				switch field {
				case "package":
					m.Artifactory[0].Path = path
				case "script":
					m.Scripts[0].Path = path
				case "sqlFile":
					m.Services[1].SQLFile = path
				case "sqlRollbackFile":
					m.Services[1].SQLRollbackFile = path
				case "containerManifest":
					m.Services[0].ContainerManifest = path
				}
				body, err := json.Marshal(m)
				if err != nil {
					t.Fatal(err)
				}
				_, _, _, err = version.ParseAndValidateManifestV2(body, nil, false)
				if (err == nil) != (path == name) {
					t.Errorf("path %q, err=%v", path, err)
				}
			}
		})
	}
}
