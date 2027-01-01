package api_test

import (
	"testing"

	"hiops/internal/deploy/api"
	"hiops/internal/deploy/foundation"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

func TestFoundationReservationsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 2)
	user := softwareAccount(t, h)
	path := configURL(h) + "/foundations"
	var items []foundation.FoundationPlan
	dir := t.TempDir()
	for _, prefix := range []string{"SQL", "CACHE"} {
		install := saveSoftwareScript(h, "install-"+prefix, `test -d "$SERVICE_DIR"`, map[string]string{"SERVICE_DIR": "/.+"})
		check := saveSoftwareScript(h, "verify-"+prefix, `test "$`+prefix+`_HOST" = 127.0.0.1`, map[string]string{prefix + "_HOST": "127[.]0[.]0[.]1", prefix + "_PORT": "[0-9]{4}"})
		var plan foundation.FoundationPlan
		h.API("POST", path, foundation.FoundationSetup{Name: prefix, Version: "1", LocalOnly: true, ExecuteUser: user, InstallScriptID: install.ID, InstallRevision: install.Revision, CheckScriptID: check.ID, CheckRevision: check.Revision, Outputs: []string{prefix + "_HOST", prefix + "_PORT"}}, 201, &plan)
		waitForSoftware(t, h, install.ID, check.ID)
		items = append(items, plan)
	}
	submit := func(in foundation.FoundationStart, status int) api.StackRecord {
		t.Helper()
		var rec api.StackRecord
		if status != 202 {
			h.API("POST", path+"/instances", in, status, nil)
			return rec
		}
		h.API("POST", path+"/instances", in, status, &rec)
		if job := h.WaitJob(rec.ExecutionRunID); job.Status != execution.StatusSucceeded {
			t.Fatal(job.Status)
		}
		return rec
	}
	review := func(d foundation.FoundationDeclaration, claims foundation.ClaimSet, want string) foundation.FoundationTarget {
		t.Helper()
		tx, err := h.DB.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		_, preview, err := d.Resolve(t.Context(), tx, h.EnvID, claims)
		if (err == nil) != (want != "") || err == nil && preview.Action != want {
			t.Fatalf("review: %+v, wanted %q, got %q (%v)", d, want, preview.Action, err)
		}
		return preview
	}
	d := foundation.FoundationDeclaration{Template: "SQL", Version: "1", Instance: "db", Host: h.AgentNames()[0], Action: "install", Parameters: map[string]string{"SQL_HOST": "127.0.0.1", "SQL_PORT": "3333", "SERVICE_DIR": dir}}
	reuse := foundation.FoundationDeclaration{Template: "SQL", Version: "1", Instance: "db", Action: "reuse"}
	review(reuse, foundation.ClaimSet{}, "")
	claims := foundation.ClaimSet{}
	review(d, claims, "install")
	review(d, claims, "")
	bad := d
	bad.Version = "2"
	review(bad, foundation.ClaimSet{}, "")
	bad = d
	bad.Parameters = map[string]string{"PASSWORD": "dummy"}
	review(bad, foundation.ClaimSet{}, "")
	if len(softwareCatalog(h).Instances) != 0 {
		t.Fatal("preview registered an instance")
	}
	first := submit(foundation.FoundationStart{PlanID: items[0].ID, Host: d.Host, Name: d.Instance, Action: d.Action, Parameters: d.Parameters}, 202)
	checked := submit(foundation.FoundationStart{PlanID: items[0].ID, Action: "recheck", PreviousStackID: first.ID}, 202)
	for _, req := range []foundation.FoundationDeclaration{d, reuse} {
		target := review(req, foundation.ClaimSet{}, "recheck")
		if target.PreviousStackID != checked.ID || target.Media != nil || target.Parameters["SERVICE_DIR"] != "" {
			t.Fatal(target)
		}
	}
	d.Parameters["SERVICE_DIR"] = t.TempDir()
	review(d, foundation.ClaimSet{}, "")
	reuse.Host = h.AgentNames()[1]
	review(reuse, foundation.ClaimSet{}, "")
	var origin, saved string
	if err := h.DB.QueryRow(`SELECT a.origin_stack_id,s.parameters->>'SERVICE_DIR' FROM deploy_foundation_instances a JOIN deploy_stacks s ON (s.environment_id,s.id)=(a.environment_id,a.origin_stack_id) WHERE a.environment_id=$1 AND a.stack_id=$2`, h.EnvID, checked.ID).Scan(&origin, &saved); err != nil || origin != first.ID || saved != dir {
		t.Fatal("lost installation identity", err)
	}
	other := foundation.FoundationStart{PlanID: items[1].ID, Host: h.AgentNames()[0], Name: "cache", Action: "install", Parameters: map[string]string{"CACHE_HOST": "127.0.0.1", "CACHE_PORT": "3333", "SERVICE_DIR": t.TempDir()}}
	submit(other, 409)
	other.Parameters["CACHE_PORT"] = "3334"
	other.Parameters["SERVICE_DIR"] = dir + "/."
	submit(other, 422)
	other.Parameters["SERVICE_DIR"] = dir
	submit(other, 409)
	other.Host = h.AgentNames()[1]
	other.Parameters["CACHE_PORT"] = "3333"
	submit(other, 202)
	if len(softwareCatalog(h).Instances) != 2 {
		t.Fatal("clash left pending instance")
	}
	h.API("DELETE", path+"/instances/"+checked.ID, nil, 200, nil)
	other.Host = h.AgentNames()[0]
	other.Name = "cache-on-first"
	submit(other, 202)
}
