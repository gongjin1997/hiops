package version_test

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"hiops/internal/delivery/version"
	"hiops/internal/testkit/sampleproduct"
)

func TestVersionParameterDefaultsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	v, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{LargeArtifactBytes: 64 << 10})
	if err != nil {
		t.Fatal(err)
	}
	v.ManifestV2.Parameters = append(v.ManifestV2.Parameters,
		version.ParamDefinition{Key: "BY_TYPE", Type: "secret", Scope: "environment", DefaultValue: "type-example"},
		version.ParamDefinition{Key: "BY_FLAG", Type: "string", Scope: "service", Service: "order-api", Sensitive: true, DefaultValue: "flag-example"},
	)
	raw, err := json.Marshal(v.ManifestV2)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(v.ManifestV2Path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	type result struct {
		ID         string
		Parameters []struct {
			Key                   string
			DefaultValue          *string
			Sensitive, HasDefault bool
		}
	}
	check := func(r result) {
		t.Helper()
		seen := 0
		for _, p := range r.Parameters {
			switch p.Key {
			case "BY_TYPE", "BY_FLAG", "DB_PASSWORD":
				if !p.Sensitive || p.DefaultValue != nil || p.HasDefault != (p.Key != "DB_PASSWORD") {
					t.Errorf("unexpected default metadata for %s", p.Key)
				}
			case "SERVICE_PORT_BASE":
				if p.Sensitive || p.DefaultValue == nil || *p.DefaultValue != "18080" {
					t.Error("ordinary default was lost")
				}
			default:
				continue
			}
			seen++
		}
		if seen != 4 {
			t.Fatalf("defaults checked=%d", seen)
		}
	}
	var created, detail result
	rel := "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json"
	registrationAPI(t, h, http.MethodPost, n06System+"/import", version.ImportRequest{SourcePath: rel}, http.StatusCreated, &created)
	check(created)
	registrationAPI(t, h, http.MethodGet, n06System+"/"+created.ID, nil, http.StatusOK, &detail)
	check(detail)
	internal, err := h.Server.Versions.GetVersion(t.Context(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, p := range internal.Parameters {
		if p.Key == "BY_TYPE" || p.Key == "BY_FLAG" {
			if p.DefaultValue == "" || !p.Sensitive {
				t.Errorf("internal definition lost default or classification for %s", p.Key)
			}
			seen++
		}
	}
	if seen != 2 {
		t.Error("missing internal definitions")
	}
	if _, err := h.DB.ExecContext(t.Context(), `UPDATE delivery_version_params SET sensitive=false WHERE version_id=$1 AND param_key='BY_TYPE'`, created.ID); err != nil {
		t.Fatal(err)
	}
	var legacy result
	registrationAPI(t, h, http.MethodGet, n06System+"/"+created.ID, nil, http.StatusOK, &legacy)
	check(legacy)
}

func TestVersionParameterClassificationDiff(t *testing.T) {
	p := version.ParamDefinition{Key: "LABEL", Type: "string", Scope: "environment"}
	from := version.ProductVersion{Parameters: []version.ParamDefinition{p}}
	p.Sensitive = true
	to := version.ProductVersion{Parameters: []version.ParamDefinition{p}}
	if got := version.CompareVersions(from, to).Parameters; len(got) != 1 || got[0].Action != "changed" {
		t.Error("changing only the protection flag must be visible in a comparison")
	}
	from.Parameters[0].Type, to.Parameters[0].Type = "secret", "secret"
	if got := version.CompareVersions(from, to).Parameters; len(got) != 1 || got[0].Action != "unchanged" {
		t.Error("explicit protection does not change an already protected type")
	}
}

func TestVersionScriptComparison(t *testing.T) {
	base := version.ScriptEntry{Name: "run", Service: "api", Type: "shell", Action: "install", SHA256: "a", Params: []string{"A", "B"}}
	from := version.ProductVersion{Scripts: []version.ScriptEntry{base}, Services: []version.ServiceSpec{{Name: "api"}, {Name: "worker"}}}
	for _, tc := range []struct {
		name    string
		edit    func(*version.ScriptEntry)
		changed bool
	}{
		{"action", func(s *version.ScriptEntry) { s.Action = "upgrade" }, true},
		{"interpreter", func(s *version.ScriptEntry) { s.Type = "python" }, true},
		{"keys", func(s *version.ScriptEntry) { s.Params = []string{"A"} }, true},
		{"moved", func(s *version.ScriptEntry) { s.Service = "worker" }, true},
		{"same", func(s *version.ScriptEntry) { s.Params = []string{"B", "A", "B"}; s.Action = "" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			to := from
			to.Scripts = []version.ScriptEntry{base}
			tc.edit(&to.Scripts[0])
			diff := version.CompareVersions(from, to)
			if len(diff.Scripts) != 1 || (diff.Scripts[0].Action == "changed") != tc.changed {
				t.Errorf("script: %+v", diff.Scripts)
			}
			for _, svc := range diff.Services {
				want := tc.changed && (svc.ServiceName == "api" || tc.name == "moved")
				if (svc.Action == "changed") != want || want && (len(svc.Changes) != 1 || svc.Changes[0].Category != "脚本" || !strings.Contains(svc.Changes[0].Detail, "run")) {
					t.Errorf("service %s: %s %v", svc.ServiceName, svc.Action, svc.Categories)
				}
			}
		})
	}
}

func TestVersionArtifactFilenameComparison(t *testing.T) {
	pv := func(f string) version.ProductVersion {
		return version.ProductVersion{Services: []version.ServiceSpec{{Name: "api", DeployMode: "dual", ArtifactRefs: []string{"jar-api"}}}, Artifacts: []version.ArtifactEntry{{ID: "jar-api", Type: "package", Path: f, ChecksumSHA256: "abcd"}}}
	}
	a, b, c := pv("old/old.jar"), pv("next/old.jar"), pv("next/orders.jar")
	if diff := version.CompareVersions(a, b); diff.Artifacts[0].Action != "unchanged" || diff.Services[0].Action != "unchanged" {
		t.Fatal("the parent directory is not sent to the agent")
	}
	diff := version.CompareVersions(a, c)
	if len(diff.Artifacts) != 1 || diff.Artifacts[0].Action != "changed" || diff.Artifacts[0].Detail != "old.jar → orders.jar" || diff.Services[0].Action != "changed" {
		t.Fatalf("file rename: %+v", diff)
	}
	before, after := version.ComputeServiceComponentDigests(a)["api"], version.ComputeServiceComponentDigests(c)["api"]
	if len(after.UpgradeChanges(before, "host")) != 1 || len(after.UpgradeChanges(before, "container")) != 0 {
		t.Fatal("file rename should only affect host steps")
	}
	for _, v := range []*version.ProductVersion{&a, &b} {
		v.Artifacts[0].Type = "image"
		v.Artifacts[0].ImageDigest = "sha256:" + strings.Repeat("a", 64)
		v.Artifacts[0].Name = "registry/orders"
	}
	a.Artifacts[0].Version = "prod"
	b.Artifacts[0].Version = "patch"
	if got := version.CompareVersions(a, b).Artifacts[0]; got.Action != "changed" || !strings.Contains(got.Detail, "patch") {
		t.Fatalf("image tag: %+v", got)
	}
	b.Artifacts[0].Version = a.Artifacts[0].Version
	b.Artifacts[0].ImageDigest = "sha256:" + strings.Repeat("b", 64)
	if got := version.CompareVersions(a, b).Artifacts[0]; got.Action != "changed" || !strings.Contains(got.Detail, b.Artifacts[0].ImageDigest) {
		t.Fatalf("same package, changed OCI manifest: %+v", got)
	}
}
