package version_test

import (
	"encoding/json"
	"net/http"
	"os"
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
		sampleproduct.ParamDefinition{Key: "BY_TYPE", Type: "secret", Scope: "environment", DefaultValue: "type-example"},
		sampleproduct.ParamDefinition{Key: "BY_FLAG", Type: "string", Scope: "service", Service: "order-api", Sensitive: true, DefaultValue: "flag-example"},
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
	registrationAPI(t, h, http.MethodPost, n06System+"/import", registrationImport(rel, "", ""), http.StatusCreated, &created)
	check(created)
	registrationAPI(t, h, http.MethodGet, n06System+"/"+created.ID, nil, http.StatusOK, &detail)
	check(detail)
	internal, err := h.Server.ProductVersionService().GetVersion(t.Context(), created.ID)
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
