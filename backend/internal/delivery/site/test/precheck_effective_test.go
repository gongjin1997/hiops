package site_test

import (
	"encoding/json"
	"strings"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/testkit/sampleproduct"
)

// Sites compare the shared saved values across versions. Each version's
// gate must additionally cover the defaults that were actually used.
func TestPrecheckEffectiveParameterDigestPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc, ctx := h.Server.Sites, t.Context()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO delivery_product_versions(id,product,version,manifest_sha256) VALUES
 ('v1','fallback','1','one'), ('v2','fallback','2','two');
 INSERT INTO delivery_version_services(id,version_id,service_name,deploy_mode) VALUES
 ('s1','v1','counter','none'),('s2','v2','counter','none');
 INSERT INTO delivery_version_params(id,version_id,param_key,scope,service_name,param_type,required,default_value) VALUES
 ('first','v1','LABEL','service','counter','secret',true,'version-one-only'),
 ('second','v2','LABEL','service','counter','secret',true,'version-two-only'),
 ('shadowed','v1','LABEL','environment','','string',true,'replaced')`)
	exec(`INSERT INTO delivery_site_param_values(id,environment_id,product,scope,service_name,param_key,value_text) VALUES
 ('env',$1,'fallback','environment','','LABEL','saved'),
 ('svc',$1,'fallback','service','counter','LABEL','  ')`, h.EnvID)
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	frozen, err := svc.FreezeParametersTx(ctx, tx, h.EnvID, "fallback", []string{"v1", "v2"}, nil)
	source := frozen.SourceDigest
	tx.Rollback()
	if err != nil || source == "" {
		t.Fatal("missing site digest")
	}
	for _, id := range []string{"v1", "v2"} {
		run, err := svc.RunProjectPrecheck(ctx, h.EnvID, id, "", "operator", "operator", "user")
		if err != nil || !run.GateSatisfied {
			t.Fatalf("initial precheck for %s failed: %v", id, err)
		}
		if raw, err := json.Marshal(run); err != nil || strings.Contains(string(raw), "version-one-only") || strings.Contains(string(raw), "version-two-only") {
			t.Fatal("version default in public precheck result")
		}
	}
	check := func(id string, stale bool) {
		t.Helper()
		tx, err := h.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		got, issues := svc.ApprovedPrecheckParams(ctx, tx, h.EnvID, id, site.PrecheckScope{})
		if stale {
			if got != "" || len(issues) != 1 || issues[0].Code != "precheck_stale" {
				t.Errorf("changed fallback for %s remained covered", id)
			}
		} else if len(issues) != 0 || got != source {
			t.Errorf("shared saved configuration or unchanged version %s was rejected", id)
		}
	}
	check("v1", false)
	check("v2", false)
	exec(`UPDATE delivery_version_params SET default_value='other' WHERE id='shadowed'`)
	check("v1", false)
	exec(`UPDATE delivery_version_params SET default_value='updated' WHERE id='first'`)
	check("v1", true)
	check("v2", false)
}
