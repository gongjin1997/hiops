package main

import (
	"strings"
	"testing"

	"liveops/internal/legacyappmodel"
)

func TestStartupECRProviderRegistry(t *testing.T) {
	const key = "LIVEOPS_APPDEPLOY_ECR_PROVIDERS"
	t.Setenv(key, "")
	options, _, err := configuredPlatform(nil, "")
	if err != nil || len(options.ECRProviders) != 0 {
		t.Fatalf("startup without an ECR registry changed: %v", err)
	}
	const stage = `{"fixture-stage":{
          "localApp":"fixture-stage","endpoint":"https://registry.test/runtime",
          "createKey":"create","queryKey":"query","authorization":"Bearer synthetic-fixture",
          "scopes":[{"projectId":"project","accountId":"account","region":"region","partition":"partition"}]
	}}`
	t.Setenv(key, stage)
	options, _, err = configuredPlatform(nil, "")
	if err != nil || len(options.ECRProviders) != 1 {
		t.Fatalf("configured API/worker did not select its ECR registry: %v", err)
	}
	site := (*legacyappmodel.Provider)(nil).WithECRProvider(options.ECRProviders["fixture-stage"])
	if site.ECRBinding("fixture-stage") == "" || site.ECRBinding("main") != "" {
		t.Fatal("startup exposed a provider outside the registered application")
	}
	t.Setenv(key, strings.Replace(stage, "registry.test", "synthetic-secret@registry.test", 1))
	options, _, err = configuredPlatform(nil, "")
	if err == nil || len(options.ECRProviders) != 0 || !strings.Contains(err.Error(), key) ||
		strings.Contains(err.Error(), "synthetic-secret") || strings.Contains(err.Error(), "synthetic-fixture") {
		t.Fatalf("invalid registry was accepted or startup exposed a configured secret: %v", err)
	}
}
