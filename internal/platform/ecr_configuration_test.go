package platform

import (
	"testing"

	"liveops/internal/legacyappmodel"
)

func TestECREnvironmentProviderSelectionPostgres(t *testing.T) {
	registration := func(env, app string) *legacyappmodel.ECRProvider {
		t.Helper()
		provider, err := legacyappmodel.NewECRProvider(env, legacyappmodel.ECRProviderConfig{
			LocalApp: app, Endpoint: "https://fixture.test/runtime", CreateKey: "create", QueryKey: "query",
			Authorization: "Bearer synthetic-startup-fixture", ProjectID: "p", AccountID: "a", Region: "r", Partition: "p",
		})
		if err != nil {
			t.Fatal(err)
		}
		return provider
	}
	const stage, stageApp = "fixture-stage", "fixture-stage"
	s, _ := projectionServer(t, Options{ECRProviders: map[string]*legacyappmodel.ECRProvider{
		"main": registration("main", "main"),
		stage:  registration(stage, stageApp),
	}})
	main := s.options.AppDeploy.ECRBinding("main")
	scoped := s.environmentOptions(stage)
	if main == "" || s.options.AppDeploy.ECRBinding(stageApp) != "" || scoped.AppDeploy.ECRBinding(stageApp) == "" ||
		scoped.AppDeploy.ECRBinding("main") != "" || scoped.AppDeploy.ECRBinding(stageApp) == main || scoped.ECRProviders != nil {
		t.Fatal("service options did not select one immutable registration per environment and application")
	}
	unregistered := s.environmentOptions("not-registered")
	if unregistered.AppDeploy.ECRBinding("main") != "" || unregistered.AppDeploy.ECRBinding(stageApp) != "" ||
		unregistered.AppDeploy.ECRBinding("not-registered") != "" {
		t.Fatal("an environment with no registry inherited a different environment's site")
	}
}
