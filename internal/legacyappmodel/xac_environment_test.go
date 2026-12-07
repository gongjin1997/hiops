package legacyappmodel

import (
	"encoding/json"
	"testing"
)

func TestXACProviderEnvironmentLabelsAndEmbeddedReferences(t *testing.T) {
	cfg := fixtureXACConfig("https://xac.example.test/runtime")
	cfg.TargetEnvironment = "东京-生产"
	cfg.Targets[0].StackName = "网关-prod"
	other := cfg
	other.TargetEnvironment = "东京-预发"
	raw, err := json.Marshal(map[string]XACProviderConfig{"prod": cfg, "stage": other})
	if err != nil {
		t.Fatal(err)
	}
	regs, err := DecodeXACProviders(string(raw))
	if err != nil {
		t.Fatal("independent HIC environments cannot use the same stack name", err)
	}
	p := (*Provider)(nil).WithXACProvider(regs["prod"])
	spec := fixtureXACSpec()
	spec.Stack, spec.Environment = "网关-${lane}", "东京-${tier}"
	binding := p.XACBinding(spec.App)
	if err := p.validateXACDefinition(spec.App, binding, spec); err != nil {
		t.Fatal(err)
	}
	if _, err := p.prepareXAC(spec.App, binding, spec); err == nil {
		t.Fatal("unresolved target was dispatchable")
	}
	spec.Stack, spec.Environment = "网关-prod", "东京-生产"
	if _, err := p.prepareXAC(spec.App, binding, spec); err != nil {
		t.Fatal(err)
	}
	spec.Environment = "上海-${tier}"
	if err := p.validateXACDefinition(spec.App, binding, spec); err == nil {
		t.Fatal("impossible static prefix reached the site")
	}
}
