package legacyappmodel

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestComponentParametersAndOriginalFields(t *testing.T) {
	step := componentTestStep()
	step["description"], step["serviceType"], step["outParam"] = "${ignored}", "", "unrelated"
	step["hostInfos"] = "${nodes}"
	params, _ := deriveParameters([]document{step, {"stepType": "sleepStep", "skip": "${unrelated}"}})
	want := map[string]string{"image": "string", "cluster": "string", "nodes": "hosts", "unrelated": "string"}
	if len(params) != len(want) {
		t.Fatalf("wrong input count: %v", params)
	}
	for _, param := range params {
		if want[param.string("name")] != param.string("type") {
			t.Fatal("wrong source/type", param)
		}
	}
	for _, expr := range []string{"${members[1,2][ip]}", "${members[][name]}", "${members[]}", "${group.cluster}"} {
		step["clusterId"] = expr
		if _, err := readComponentStep(step); err != nil {
			t.Errorf("original whole variable %q: %v", expr, err)
		}
	}
	for _, bad := range []string{"literal", "x${cluster}", "${nodes[12][ip]}", "${" + strings.Repeat("x", 65) + "}"} {
		step["clusterId"] = bad
		if _, err := readComponentStep(step); err == nil {
			t.Errorf("bad cluster %q admitted", bad)
		}
	}
	step = componentTestStep()
	for _, key := range []string{"instances", "maxSurge", "maxUnavailable", "minReadySeconds", "memory"} {
		step[key] = json.Number("2.9")
		if _, err := readComponentStep(step); err != nil {
			t.Errorf("original JSON numeric conversion for %s: %v", key, err)
		}
		step[key] = "2.9"
		if _, err := readComponentStep(step); err == nil {
			t.Errorf("decimal string accepted for integer %s", key)
		}
		delete(step, key)
		step["instances"] = "1"
	}
	step = componentTestStep()
	step["description"] = strings.Repeat("🌱", 33)
	if _, err := readComponentStep(step); err == nil {
		t.Fatal("did not count Java UTF-16 length")
	}
}

func TestComponentDefaultsAndWireRepresentation(t *testing.T) {
	for _, mode := range []string{"omitted", "empty", "null", "value"} {
		step := componentTestStep()
		var value any
		switch mode {
		case "empty":
			value = ""
		case "value":
			value = "1"
		}
		if mode != "omitted" {
			for _, k := range []string{"maxSurge", "maxUnavailable", "cpu", "memory", "minReadySeconds", "description", "serviceType"} {
				step[k] = value
			}
		}
		spec, err := readComponentStep(step)
		if err != nil {
			t.Fatal(mode, err)
		}
		raw, _ := json.Marshal(componentRuntimeBody(spec.Spec))
		payload, err := decodeDocument(raw)
		if err != nil {
			t.Fatal(err)
		}
		attrs := objectField(objectField(payload, "data"), "attributes")
		content := objectField(attrs, "content")
		container := content.objects("containers")[0]
		rolling := objectField(objectField(content, "strategy"), "rollingUpdate")
		service := objectField(content, "service")
		for key, field := range map[string]struct {
			d                document
			normal, explicit string
		}{
			"cpu": {container, "0.1", "1.0"}, "memory": {container, "100", "1"}, "maxSurge": {rolling, "1", "1"}, "maxUnavailable": {rolling, "1", "1"}, "minReadySeconds": {content, "0", "1"},
		} {
			got, ok := field.d[key]
			if mode == "empty" && ok || mode == "value" && got != field.explicit || (mode == "omitted" || mode == "null") && got != field.normal {
				t.Fatalf("%s %s: %v", mode, key, field.d)
			}
		}
		for key, obj := range map[string]document{"description": attrs, "type": service} {
			got, ok := obj[key]
			if ok != (mode == "empty" || mode == "value") || ok && got != value {
				t.Fatal(mode, key, obj)
			}
		}
		if !reflect.DeepEqual(service["ports"], []any{}) || container["limitCpu"] != "" || content["instances"] != "1" {
			t.Fatal("original wire shape changed")
		}
	}
}

func TestComponentRegistrationAndTenantContext(t *testing.T) {
	config := ComponentProviderConfig{LocalApp: "local", Clusters: []ComponentClusterConfig{{ID: "cluster", Backend: "runtime", HICApp: "svc", CreateKey: "create", QueryKey: "read", ComponentKubeConfig: ComponentKubeConfig{Endpoint: "https://fixture.invalid/fixed", Authorization: "test-only-credential"}, ComponentRuntimeContext: ComponentRuntimeContext{Enterprise: "org", Account: "acct"}, AllowedContexts: []ComponentRuntimeContext{{BenefitApp: "secondary", Enterprise: "second-org", Account: "second-acct"}}}}}
	raw, _ := json.Marshal(map[string]any{"env": config})
	sites, err := DecodeComponentProviders(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	p := (*Provider)(nil).WithComponentProvider(sites["env"])
	site := p.componentSite("local", "cluster")
	if site == nil || p.componentSite("other", "cluster") != nil || p.componentSite("local", "other") != nil {
		t.Fatal("cross-environment cluster")
	}
	m := &modelComponentStep{Spec: ComponentSpec{ClusterID: "cluster", ImageName: "fixture:v1"}}
	if err := site.prepare(m, nil); err != nil || m.Context.BenefitApp != "local" {
		t.Fatal("default tenant")
	}
	original := site.scope(m)
	override := document{"type": "string", "value": `{"benifitprojectid":"secondary","accountid":"second-acct","enterpriseid":"second-org","appid":"ignored"}`}
	if err := site.prepare(m, override); err != nil || site.scope(m) == original {
		t.Fatal("registered explicit tenant")
	}
	for _, bad := range []string{`{"benifitprojectid":"secondary","accountid":"other","enterpriseid":"second-org"}`, `{"accountid":"first","accountid":"second-acct"}`, `{`} {
		if err := site.prepare(m, document{"type": "string", "value": bad}); err == nil {
			t.Fatal("unregistered or malformed tenant")
		}
	}
	for _, bad := range []string{strings.Replace(string(raw), `"backend":"runtime"`, `"backend":"runtime","Backend":"kubernetes"`, 1), strings.Replace(string(raw), "https://", "http://", 1), strings.Replace(string(raw), "fixed", "fixed?credentials=1", 1), strings.Replace(string(raw), `"id":"cluster"`, `"id":"cluster","pod":[]`, 1)} {
		if _, err := DecodeComponentProviders(bad); err == nil || strings.Contains(err.Error(), "test-only-credential") {
			t.Fatal("bad registration or echoed private value")
		}
	}
	if initial := p.componentTargets("local"); initial["cluster"] != site.binding || slices.Contains([]string{site.binding, original}, config.Clusters[0].Authorization) {
		t.Fatal("invalid scope snapshot")
	}
}
