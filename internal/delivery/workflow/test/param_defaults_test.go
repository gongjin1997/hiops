package workflow_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// Parameters nobody filled in run on the defaults of the version being
// installed. A rollback that takes services back to different versions gives
// each service its own version's default.
func TestParameterDefaultsReachHostScriptsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	const script = "#!/bin/sh\nset -eu\nprintf 'site=[%s] level=[%s] port=[%s]\\n' \"$SITE_NAME\" \"$LOG_LEVEL\" \"${PORT-none}\"\n"
	importVersion := func(ver, level string) version.ProductVersion {
		t.Helper()
		files := map[string]string{}
		var artifacts, services, scripts []map[string]any
		for _, svc := range []string{"svc-a", "svc-b"} {
			body := svc + " " + ver + "\n"
			files["/"+svc+".conf"], files["/"+svc+".sh"] = body, script+"# "+svc+"\n"
			artifacts = append(artifacts, map[string]any{"id": svc, "type": "package", "name": svc + ".conf", "service_name": svc,
				"version": ver, "path": "/" + svc + ".conf", "checksum_sha256": sha256Hex(body), "size": len(body)})
			services = append(services, map[string]any{"name": svc, "app": "defaults", "tier": "M1", "deployMode": "release",
				"artifactRefs": []string{svc}, "defaultReplicas": 1, "deployTimeoutSeconds": 60})
			scripts = append(scripts, map[string]any{"name": svc + "-install", "service": svc, "action": "install", "type": "shell",
				"path": "/" + svc + ".sh", "sha256": sha256Hex(files["/"+svc+".sh"])})
		}
		rel := writeManifestFixture(t, h.KitRoot, "defaults/"+ver, map[string]any{
			"formatVersion": 2, "product": "defaults", "name": "默认值产品", "version": ver,
			"artifactory": artifacts, "services": services, "scripts": scripts,
			"parameters": []map[string]any{
				{"key": "SITE_NAME", "scope": "environment", "type": "string", "required": true},
				{"key": "LOG_LEVEL", "scope": "environment", "type": "string", "required": true, "defaultValue": level},
				{"key": "PORT", "scope": "service", "service": "svc-a", "type": "int", "required": true, "defaultValue": "8080"},
			},
		}, files)
		var pv version.ProductVersion
		h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &pv)
		return pv
	}
	v1, v2, v3 := importVersion("1.0.0", "info"), importVersion("1.1.0", "warn"), importVersion("1.2.0", "error")
	base := "/api/v1/environments/" + h.EnvID
	hosts := []string{h.Agents[0].Name}
	h.API(http.MethodPut, base+"/site/plan", map[string]any{
		"product": "defaults", "versionId": v1.ID,
		"bindings":   []map[string]any{{"serviceName": "svc-a", "hosts": hosts}, {"serviceName": "svc-b", "hosts": hosts}},
		"parameters": []map[string]any{{"key": "SITE_NAME", "scope": "environment", "value": "甲方 机房"}},
	}, http.StatusOK, nil)
	precheck := func(pv version.ProductVersion) {
		t.Helper()
		h.API(http.MethodPost, base+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, nil)
	}
	run := func(name, scenario, target string, services []string, want map[string]string) workflow.Project {
		t.Helper()
		var proj workflow.Project
		h.API(http.MethodPost, base+"/delivery/projects", map[string]any{"name": name, "product": "defaults",
			"scenario": scenario, "targetVersionId": target, "selectedServices": services}, http.StatusCreated, &proj)
		h.API(http.MethodPost, base+"/delivery/projects/"+proj.ID+"/plan", map[string]any{}, http.StatusOK, nil)
		h.API(http.MethodPost, base+"/delivery/projects/"+proj.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
		done := waitProjectSettled(t, h, proj.ID, 30*time.Second)
		for svc, out := range want {
			var got string
			if err := h.DB.QueryRow(`SELECT coalesce(t.output_json::text,'')||coalesce(t.error_message,'') FROM exec_targets t
 JOIN exec_steps s ON s.id=t.step_id WHERE t.run_id=$1 AND s.executor_type='script' AND s.input_json->>'serviceName'=$2`,
				done.ExecutionRunID, svc).Scan(&got); err != nil {
				t.Fatalf("%s %s: %v", name, svc, err)
			}
			if !strings.Contains(got, "site=[甲方 机房] "+out) {
				t.Fatalf("%s: %s ran with %s, want %s", name, svc, got, out)
			}
		}
		if done.Status != workflow.StatusPendingAcceptance {
			t.Fatalf("%s ended as %s", name, done.Status)
		}
		return done
	}
	precheck(v1)
	run("install-a", workflow.ScenarioDeploy, v1.ID, []string{"svc-a"}, map[string]string{"svc-a": "level=[info] port=[8080]"})
	precheck(v2)
	run("install-b", workflow.ScenarioDeploy, v2.ID, []string{"svc-b"}, map[string]string{"svc-b": "level=[warn] port=[none]"})
	precheck(v3)
	both := []string{"svc-a", "svc-b"}
	run("upgrade", workflow.ScenarioUpgrade, v3.ID, both, map[string]string{
		"svc-a": "level=[error] port=[8080]", "svc-b": "level=[error] port=[none]"})
	precheck(v1)
	precheck(v2)
	back := run("rollback", workflow.ScenarioRollback, "", both, map[string]string{
		"svc-a": "level=[info] port=[8080]", "svc-b": "level=[warn] port=[none]"})

	// The frozen snapshot records what each service got, defaults included.
	snap, err := workflow.LoadParamSnapshotByID(t.Context(), h.DB, h.Server.WorkflowService().CredentialKey, back.ParamSnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	want := []workflow.RedactedParamEntry{
		{Scope: "environment", Key: "SITE_NAME", Value: "甲方 机房"},
		{Scope: "service", ServiceName: "svc-a", Key: "LOG_LEVEL", Value: "info"},
		{Scope: "service", ServiceName: "svc-a", Key: "PORT", Value: "8080"},
		{Scope: "service", ServiceName: "svc-b", Key: "LOG_LEVEL", Value: "warn"},
	}
	if !slices.Equal(snap.Redacted, want) {
		t.Fatalf("snapshot records %+v, want %+v", snap.Redacted, want)
	}
}
