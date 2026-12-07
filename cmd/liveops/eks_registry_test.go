package main

import (
	"liveops/internal/legacyappmodel"
	"strings"
	"testing"
)

func TestStartupEKSRegistryIsEnvironmentScoped(t *testing.T) {
	const name = "LIVEOPS_APPDEPLOY_EKS_PROVIDERS"
	const row = `{"lab":{"localApp":"lab","sites":[{"id":"east","match":{"appid":"svc","enterpriseid":"org","accountid":"acct","benifitAppid":"lab"},"runtime":{"endpoint":"https://example.invalid/cluster","authorization":"Bearer fixture-private","createKey":"create","queryKey":"query"}}]}}`
	t.Setenv(name, row)
	opts, _, err := configuredPlatform(nil, "")
	if err != nil || len(opts.EKSProviders) != 1 {
		t.Fatal("environment registration not loaded", err)
	}
	p := (*legacyappmodel.Provider)(nil).WithEKSProvider(opts.EKSProviders["lab"])
	if p.EKSBinding("lab") == "" || p.EKSBinding("main") != "" {
		t.Fatal("wrong application binding")
	}
	t.Setenv(name, strings.Replace(row, "https://", "http://", 1))
	_, _, err = configuredPlatform(nil, "")
	if err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "fixture-private") {
		t.Fatal("invalid endpoint accepted or error echoed credential")
	}
}
