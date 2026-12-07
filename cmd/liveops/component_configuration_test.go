package main

import (
	"strings"
	"testing"

	"liveops/internal/legacyappmodel"
)

func TestStartupComponentProviderRegistry(t *testing.T) {
	const key = "LIVEOPS_APPDEPLOY_COMPONENT_PROVIDERS"
	t.Setenv(key, "")
	opts, _, err := configuredPlatform(nil, "")
	if err != nil || len(opts.ComponentProviders) != 0 {
		t.Fatal("empty registration", err)
	}
	const registry = `{"lab":{"localApp":"lab","clusters":[{"id":"dev","backend":"kubernetes","endpoint":"https://cluster.example.test","namespace":"apps","authorization":"Bearer fixture-credential"}]}}`
	t.Setenv(key, registry)
	opts, _, err = configuredPlatform(nil, "")
	if err != nil || len(opts.ComponentProviders) != 1 {
		t.Fatal("Kubernetes registration", err)
	}
	c := (*legacyappmodel.Provider)(nil).WithComponentProvider(opts.ComponentProviders["lab"])
	if c.ComponentBinding("lab") == "" || c.ComponentBinding("main") != "" {
		t.Fatal("registration is not scoped to its local application")
	}
	t.Setenv(key, strings.Replace(registry, "kubernetes", "misspelled", 1))
	opts, _, err = configuredPlatform(nil, "")
	if err == nil || len(opts.ComponentProviders) != 0 || !strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "fixture-credential") {
		t.Fatal("failed startup exposed credentials or selected an invalid backend")
	}
}
