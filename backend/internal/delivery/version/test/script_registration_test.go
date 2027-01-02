package version_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func scriptKit(t *testing.T, h *sampleproduct.ClusterHarness, ver string, change func([]version.ScriptEntry)) string {
	t.Helper()
	built, err := sampleproduct.BuildVersion(h.KitRoot, ver, sampleproduct.BuildOptions{LargeArtifactBytes: 64 << 10})
	if err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(built.Manifest.Scripts)
		raw, err := json.Marshal(built.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(built.ManifestPath, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return ver + "/" + sampleproduct.ProductCode + "/manifest-v2.json"
}

func registrationAPI(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, req any, status int, out any) {
	t.Helper()
	resp := h.DoRaw(method, path, req, nil)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal("response read failed")
	}
	if resp.StatusCode != status {
		t.Fatalf("expected HTTP %d, got %d", status, resp.StatusCode)
	}
	if status >= 400 {
		for _, marker := range []string{"pq:", "sample-runner", "private-marker", "ops_scripts", "#!/bin/sh"} {
			if bytes.Contains(raw, []byte(marker)) {
				t.Fatal("internal detail in error response")
			}
		}
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		t.Fatal("unexpected response shape")
	}
}

func importAndRegister(t *testing.T, h *sampleproduct.ClusterHarness, rel, user string) version.ProductVersion {
	t.Helper()
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", version.ImportRequest{SourcePath: rel}, 201, &pv)
	registrationAPI(t, h, "POST", n06Scripts(h.EnvID, pv.ID)+"/register", map[string]string{"executeUser": user}, 200, nil)
	return pv
}

func assertNoRegistration(t *testing.T, h *sampleproduct.ClusterHarness, pv version.ProductVersion) {
	t.Helper()
	var linked int
	if err := h.DB.QueryRow(`SELECT count(*) FROM delivery_version_script_links WHERE version_id=$1`, pv.ID).Scan(&linked); err != nil || linked != 0 {
		t.Fatalf("unexpected environment version links count=%d err=%v", linked, err)
	}
	for _, env := range []string{h.EnvID, "main"} {
		var view registeredView
		registrationAPI(t, h, "GET", n06Scripts(env, pv.ID), nil, 200, &view)
		if view.PendingCount != len(pv.Scripts) || view.ApprovedCount != 0 || view.AllApproved {
			t.Fatal("import registered scripts in environment", env)
		}
	}
}

// Read the wire fields independently of the Go model, including explicit empty executeUser.
type registeredView struct {
	AllApproved                 bool
	ApprovedCount, PendingCount int
	RejectedCount               json.RawMessage
	Items                       []struct {
		ScriptName, OpsScriptName, OpsScriptID, SHA256, Status, ExecuteUserSource string
		ExecuteUser                                                               *string
	}
}

func assertRegistration(t *testing.T, h *sampleproduct.ClusterHarness, pv version.ProductVersion, user string) {
	t.Helper()
	var view registeredView
	registrationAPI(t, h, "GET", n06Scripts(h.EnvID, pv.ID), nil, 200, &view)
	if view.RejectedCount != nil {
		t.Fatal("registration returned a retired approval counter")
	}
	if !view.AllApproved || view.ApprovedCount != 4 || len(view.Items) != 4 || view.PendingCount != 0 {
		t.Fatalf("imported version reports %d approved, %d pending", view.ApprovedCount, view.PendingCount)
	}
	source := "registered"
	if user == "" {
		source = "agent_process"
	}

	// Build and verify the in-memory registry only. No node or job is created.
	tx, err := h.DB.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	key := make([]byte, agentproto.ScriptSigningKeyBytes)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	bundle, err := ops.BuildSignedScriptRegistryTx(t.Context(), tx, h.EnvID, "synthetic", key, 1)
	if err != nil || agentproto.VerifyScriptRegistry(&bundle, "synthetic", key, 1) != nil {
		t.Fatal("offline registry signature failed")
	}
	seen := map[string]bool{}
	for _, item := range view.Items {
		if item.ExecuteUser == nil || *item.ExecuteUser != user || item.ExecuteUserSource != source || item.Status != "approved" {
			t.Fatal("identity missing or changed")
		}
		var name, account, sha string
		var raw []byte
		if err := h.DB.QueryRow(`SELECT script_name,execute_user,sha256,param_rules FROM ops_scripts WHERE environment_id=$1 AND id=$2 AND script_status='approved'`, h.EnvID, item.OpsScriptID).Scan(&name, &account, &sha, &raw); err != nil {
			t.Fatal(err)
		}
		if name == "" || name != item.OpsScriptName || utf8.RuneCountInString(name) > 32 || !utf8.ValidString(name) || seen[name] || account != user || sha != item.SHA256 {
			t.Fatal("registry name, account or digest mismatch")
		}
		seen[name] = true
		var rules map[string]string
		if json.Unmarshal(raw, &rules) != nil || rules["HIOPS_ACTION"] == "" {
			t.Fatal("missing parameter rules")
		}
		var signed int
		for _, entry := range bundle.Scripts {
			if entry.ScriptID == item.OpsScriptID {
				signed++
				if entry.Digest != sha || entry.ScriptRevision < 1 || entry.ScriptName != name || entry.ExecuteUser != user || !maps.Equal(entry.Parameters, rules) {
					t.Fatal("signed registry differs from HTTP or DB")
				}
			}
		}
		if signed != 1 {
			t.Fatal("ambiguous or unsigned registry ID")
		}
		var matches int
		if err := h.DB.QueryRow(`SELECT count(*) FROM delivery_version_scripts s JOIN delivery_version_script_links a USING (version_id,script_name,sha256)
   WHERE a.environment_id=$1 AND a.version_id=$2 AND s.script_name=$3 AND a.ops_script_id=$4 AND s.sha256=$5`, h.EnvID, pv.ID, item.ScriptName, item.OpsScriptID, sha).Scan(&matches); err != nil || matches != 1 {
			t.Fatal("lost version link")
		}
	}
}

func registrationSnapshot(t *testing.T, h *sampleproduct.ClusterHarness) string {
	t.Helper()
	return testkit.StateDigest(t, h.DB, "delivery_product_versions", "delivery_version_scripts", "delivery_version_script_links", "delivery_version_artifacts",
		"delivery_version_services", "delivery_version_params", "delivery_version_files",
		"audit_env_events WHERE action IN ('script.register.from_version','product_version.register_artifacts') AND outcome='success'",
		"audit_platform_logs WHERE action='product_version.import' AND outcome='success'", "exec_runs",
		"ops_scripts", "ops_script_registry_meta", "software_artifacts")
}

func TestVersionRegistrationBatchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	tables := []string{"delivery_version_services", "delivery_version_params", "delivery_version_scripts", "delivery_version_artifacts", "delivery_version_files", "delivery_version_script_links"}
	execVersionFixture(t, h.DB, `CREATE TABLE import_batches (name text,size int);
 CREATE FUNCTION count_version_rows() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO import_batches SELECT TG_TABLE_NAME,count(*) FROM inserted; RETURN NULL; END $$`)
	for _, table := range tables {
		execVersionFixture(t, h.DB, `CREATE TRIGGER count_version_rows AFTER INSERT ON `+table+`
 REFERENCING NEW TABLE AS inserted FOR EACH STATEMENT EXECUTE FUNCTION count_version_rows()`)
	}
	pv := importAndRegister(t, h, scriptKit(t, h, "1.0.0", nil), "sample-runner")
	assertRegistration(t, h, pv, "sample-runner")
	var size int
	for _, table := range tables {
		var batches int
		if err := h.DB.QueryRow(`SELECT count(*), coalesce(sum(size),0) FROM import_batches WHERE name=$1`, table).Scan(&batches, &size); err != nil || batches != 1 || size == 0 || table == "delivery_version_script_links" && size != 4 {
			t.Errorf("%s used %d statements for %d rows: %v", table, batches, size, err)
		}
	}
	execVersionFixture(t, h.DB, `DELETE FROM delivery_version_scripts WHERE version_id=$1`, pv.ID)
	if err := h.DB.QueryRow(`SELECT count(*) FROM delivery_version_script_links WHERE version_id=$1`, pv.ID).Scan(&size); err != nil || size != 0 {
		t.Fatalf("orphaned script links: %d %v", size, err)
	}
}

func TestVersionRegistrationNamesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	prefix := strings.Repeat("v", 25)
	names := []string{prefix, prefix + "a", prefix + "b", strings.Repeat("版", 32)}
	rel := scriptKit(t, h, "1.0.0", func(s []version.ScriptEntry) {
		for i := range s {
			s[i].Name = names[i]
		}
	})
	pv := importAndRegister(t, h, rel, "")
	for _, name := range names {
		var found bool
		if err := h.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM delivery_version_scripts WHERE version_id=$1 AND script_name=$2)`, pv.ID, name).Scan(&found); err != nil || !found {
			t.Fatal("version name was shortened")
		}
	}
	assertRegistration(t, h, pv, "")
}

func TestVersionRegistrationAgentAccountPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", nil)
	pv := importAndRegister(t, h, rel, "")
	before := registrationSnapshot(t, h)
	path := n06Scripts(h.EnvID, pv.ID) + "/register"
	registrationAPI(t, h, "POST", path, map[string]string{"executeUser": "sample-runner"}, 409, nil)
	registrationAPI(t, h, "POST", path, map[string]string{}, 200, nil)
	if registrationSnapshot(t, h) != before {
		t.Fatal("agent account changed")
	}
	assertRegistration(t, h, pv, "")
}

func TestVersionRegistrationBindingPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", nil)
	const user = "sample-runner"
	pv := importAndRegister(t, h, rel, user)
	assertRegistration(t, h, pv, user)
	path := n06Scripts(h.EnvID, pv.ID)
	before := registrationSnapshot(t, h)
	for _, req := range []map[string]string{{}, {"executeUser": user, "comment": "no update"}} {
		var got registeredView
		registrationAPI(t, h, "POST", path+"/register", req, 200, &got)
		if !got.AllApproved || len(got.Items) != 4 || got.Items[0].ExecuteUser == nil || *got.Items[0].ExecuteUser != user {
			t.Fatal("replay lost identity")
		}
	}
	registrationAPI(t, h, "POST", path+"/register", map[string]string{"executeUser": "different"}, 409, nil)
	if before != registrationSnapshot(t, h) {
		t.Fatal("identity conflict or replay rewrote registry, association, revision or audit")
	}
	var other registeredView
	registrationAPI(t, h, "GET", n06Scripts("main", pv.ID), nil, 200, &other)
	if other.PendingCount != 4 || other.ApprovedCount != 0 {
		t.Fatal("explicit registration leaked into another environment")
	}
	registrationAPI(t, h, "POST", n06List(h.EnvID)+"/"+pv.ID+"/register-artifacts", nil, 200, nil)
	assertRegistration(t, h, pv, user)
	registrationAPI(t, h, "POST", n06Scripts("main", pv.ID)+"/register", map[string]string{"executeUser": "other-runner"}, 200, nil)
	main := *h
	main.EnvID = "main"
	assertRegistration(t, &main, pv, "other-runner")
	assertRegistration(t, h, pv, user)
	t.Run("defaultUpgradePreservesEachEnvironment", func(t *testing.T) {
		var next version.ProductVersion
		newRel := scriptKit(t, h, "1.1.0", nil)
		registrationAPI(t, h, "POST", n06System+"/import", version.ImportRequest{SourcePath: newRel}, 201, &next)
		for env, expected := range map[string]string{h.EnvID: user, "main": "other-runner"} {
			var view registeredView
			registrationAPI(t, h, "POST", n06Scripts(env, next.ID)+"/register", map[string]string{}, 200, &view)
			var inherited, fresh int
			for _, item := range view.Items {
				if item.ExecuteUser == nil {
					t.Fatal("missing account")
				}
				if *item.ExecuteUser == expected && item.ExecuteUserSource == "registered" {
					inherited++
				}
				if *item.ExecuteUser == "" && item.ExecuteUserSource == "agent_process" {
					fresh++
				}
			}
			if !view.AllApproved || inherited != 3 || fresh != 1 {
				t.Fatal("default upgrade transferred an account or lost the previous identity")
			}
		}
	})
}

func TestVersionRegistrationRejectPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", nil)
	reader, _ := n06Account(t, h, "register-reader", h.EnvID, "read")
	operator, uid := n06Account(t, h, "register-operator", h.EnvID, "operate")
	nobody := *h
	nobody.AdminCookie, nobody.CSRFCookie = nil, nil
	before := registrationSnapshot(t, h)
	for _, props := range []string{
		`"scriptRegistration":{"environmentId":"main","executeUser":"test"}`,
		`"requireSignature":true,"RequireSignature":false`,
		`"sourcePath":null`,
	} {
		registrationAPI(t, h, "POST", n06System+"/import", json.RawMessage(`{"sourcePath":"`+rel+`",`+props+`}`), 400, nil)
	}
	registrationAPI(t, operator.h, "POST", n06System+"/import", version.ImportRequest{SourcePath: rel}, 403, nil)
	if registrationSnapshot(t, h) != before {
		t.Fatal("non-platform import wrote data")
	}
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", version.ImportRequest{SourcePath: rel}, 201, &pv)
	path := n06Scripts(h.EnvID, pv.ID) + "/register"
	req := map[string]string{"executeUser": "sample-runner"}
	before = registrationSnapshot(t, h)
	for _, tc := range []struct {
		name   string
		client *sampleproduct.ClusterHarness
		path   string
		status int
	}{
		{"anonymous", &nobody, path, 401}, {"reader", reader.h, path, 403},
		{"otherEnvironment", operator.h, n06Scripts("main", pv.ID) + "/register", 404},
		{"missing", operator.h, n06Scripts(h.EnvID, "absent") + "/register", 404},
	} {
		t.Run("manual_"+tc.name, func(t *testing.T) { registrationAPI(t, tc.client, "POST", tc.path, req, tc.status, nil) })
	}
	for _, invalid := range []string{"  ", "sample-runner ", strings.Repeat("a", 33), "private-marker/x"} {
		registrationAPI(t, h, "POST", path, map[string]string{"executeUser": invalid}, 422, nil)
	}
	for _, comment := range []string{strings.Repeat("字", 257), "private-marker\x00"} {
		registrationAPI(t, h, "POST", path, map[string]string{"executeUser": "sample-runner", "comment": comment}, 422, nil)
	}
	for _, raw := range []string{`{"comment":null}`, `{"executeUser":null}`, `{"executeUser":"sample-runner","ExecuteUser":""}`} {
		registrationAPI(t, h, "POST", path, json.RawMessage(raw), 400, nil)
	}
	svc := h.Server.Versions
	if _, err := svc.RegisterVersionScriptsForEnv(t.Context(), "main", pv.ID, version.RegisterVersionScriptsRequest{}, uid, "register-operator", "user"); err == nil {
		t.Fatal("direct cross-environment registration")
	}
	if _, err := svc.RegisterVersionScriptsForEnv(t.Context(), h.EnvID, pv.ID, version.RegisterVersionScriptsRequest{}, uid, "register-operator", "service_account"); err == nil {
		t.Fatal("service account granted user permissions")
	}
	if registrationSnapshot(t, h) != before {
		t.Fatal("unauthorized or invalid registration wrote data")
	}
	req["comment"] = strings.Repeat("字", 256)
	registrationAPI(t, operator.h, "POST", path, req, 200, nil)
	assertRegistration(t, h, pv, "sample-runner")
	before = registrationSnapshot(t, h)
	registrationAPI(t, h, "POST", n06List(h.EnvID)+"/absent/register-artifacts", nil, 404, nil)
	if registrationSnapshot(t, h) != before {
		t.Fatal("missing version leaked into registry")
	}
}

func TestVersionArtifactBatchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", nil)
	pv := importAndRegister(t, h, rel, "sample-runner")
	testkit.RequireForeignKeyViolation(t, h.DB, `INSERT INTO delivery_version_artifacts(id,version_id,artifact_id,rel_path,file_id)
 SELECT 'invalid',id,'invalid','x','missing' FROM delivery_product_versions LIMIT 1`)
	// Several manifest entries can refer to the same service package. Only packages can be registered.
	execVersionFixture(t, h.DB, `INSERT INTO delivery_version_artifacts
 (id,version_id,artifact_id,artifact_type,name,service_name,artifact_version,rel_path,file_id)
 SELECT 'copy-'||i,version_id,'copy-'||i,CASE WHEN i=0 THEN 'file' ELSE artifact_type END,name,service_name,artifact_version,rel_path,file_id
 FROM (SELECT * FROM delivery_version_artifacts WHERE version_id=$1 AND artifact_type IN ('package','release')
       ORDER BY artifact_id LIMIT 1) original CROSS JOIN generate_series(0,512) i`, pv.ID)
	execVersionFixture(t, h.DB, `INSERT INTO delivery_version_artifacts
 (id,version_id,artifact_id,artifact_type,name,service_name,artifact_version,rel_path,file_id)
 SELECT 'another-name',version_id,'renamed',artifact_type,name,service_name,artifact_version,'renamed-package.bin',file_id
 FROM delivery_version_artifacts WHERE version_id=$1 AND artifact_id='copy-1'`, pv.ID)
	path := n06List(h.EnvID) + "/" + pv.ID + "/register-artifacts"
	registrationAPI(t, h, "POST", path, map[string]string{"comment": strings.Repeat("字", 257)}, 422, nil)
	registrationAPI(t, h, "POST", path, json.RawMessage(`{"comment":null}`), 400, nil)
	registrationAPI(t, h, "POST", path, map[string]string{"unexpected": "x"}, 400, nil)
	first := map[string]string{}
	for pass := range 2 {
		var got version.RegisteredArtifacts
		registrationAPI(t, h, "POST", path, map[string]string{"comment": "  制品核对  "}, 200, &got)
		if got.Total != len(got.Items) || got.Total <= 512 {
			t.Fatalf("incomplete receipts %d/%d", got.Total, len(got.Items))
		}
		ids := map[string]bool{}
		created := 0
		var copyID string
		for _, item := range got.Items {
			if item.SourceID == "copy-0" || item.ArtifactID == "" {
				t.Fatal("invalid receipt")
			}
			if strings.HasPrefix(item.SourceID, "copy-") {
				if copyID != "" && copyID != item.ArtifactID {
					t.Fatal("duplicate package IDs")
				}
				copyID = item.ArtifactID
			}
			if pass == 0 {
				first[item.SourceID] = item.ArtifactID
			} else if first[item.SourceID] != item.ArtifactID {
				t.Fatal("replay changed package ID")
			}
			if !item.Reused {
				created++
			}
			ids[item.ArtifactID] = true
		}
		var n int
		if err := h.DB.QueryRow("SELECT count(*) FROM software_artifacts WHERE environment_id=$1 AND artifact_type='kitting'", h.EnvID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if first["renamed"] == copyID || first["renamed"] == "" || n != len(ids) || copyID == "" || len(first) != got.Total || (pass == 0 && created != n) || (pass == 1 && created != 0) {
			t.Fatalf("pass %d stored %d created %d ids %d", pass, n, created, len(ids))
		}
	}
	var audits int
	if err := h.DB.QueryRow(`SELECT count(*) FROM audit_env_events WHERE environment_id=$1
 AND action='product_version.register_artifacts' AND outcome='success' AND detail->>'comment'='制品核对'`, h.EnvID).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("audited registrations %d, err %v", audits, err)
	}
}

// A failure on the second association occurs after native rows and revisions
// have been written. Check the whole batch, including the first environment.
func TestVersionImportSkippedWritesPostgres(t *testing.T) {
	for _, table := range []string{"delivery_product_versions", "delivery_version_services", "delivery_version_params", "delivery_version_scripts", "delivery_version_artifacts", "delivery_version_files"} {
		t.Run(table, func(t *testing.T) {
			h := sampleproduct.NewClusterHarness(t, 0)
			req := version.ImportRequest{SourcePath: scriptKit(t, h, "1.0.0", nil)}
			before := registrationSnapshot(t, h)
			restore := testkit.SkipWrite(t, h.DB, "INSERT", table)
			registrationAPI(t, h, "POST", n06System+"/import", req, http.StatusInternalServerError, nil)
			if registrationSnapshot(t, h) != before {
				t.Fatal("skipped write left partial version, registration or audit")
			}
			var staged int
			if err := h.DB.QueryRow(`SELECT count(*) FROM artifact_files WHERE purpose='product-version'`).Scan(&staged); err != nil || staged != 0 {
				t.Fatalf("failed import leaked %d files: %v", staged, err)
			}
			restore()
			var imported version.ProductVersion
			registrationAPI(t, h, "POST", n06System+"/import", req, http.StatusCreated, &imported)
			assertNoRegistration(t, h, imported)
		})
	}
}

func TestImportIndependentOfEnvironmentsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", nil)
	operator, uid := n06Account(t, h, "script-writer", h.EnvID, "operate")
	req := version.ImportRequest{SourcePath: rel}
	registrationAPI(t, operator.h, "POST", n06System+"/import", req, 403, nil)
	if _, err := h.Server.Versions.ImportManifest(t.Context(), req, uid, "script-writer", "user"); err == nil {
		t.Fatal("an operator published a platform version")
	}
	execVersionFixture(t, h.DB, `ALTER VIEW ops_script_sources RENAME TO temporarily_unavailable`)
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", req, 201, &pv)
	execVersionFixture(t, h.DB, `ALTER VIEW temporarily_unavailable RENAME TO ops_script_sources`)
	assertNoRegistration(t, h, pv)
	registrationAPI(t, operator.h, "POST", n06Scripts(h.EnvID, pv.ID)+"/register", nil, 200, nil)
	assertRegistration(t, h, pv, "")
}

func TestVersionRegistrationAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	other := *h
	other.EnvID = "main"
	rel := scriptKit(t, h, "1.0.0", nil)
	execVersionFixture(t, h.DB, `CREATE FUNCTION fail_late_registration() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF EXISTS(SELECT 1 FROM delivery_version_script_links WHERE environment_id=NEW.environment_id AND version_id=NEW.version_id)
 THEN RAISE EXCEPTION 'private-marker'; END IF; RETURN NEW; END $$;
 CREATE TRIGGER fail_late BEFORE INSERT ON delivery_version_script_links FOR EACH ROW EXECUTE FUNCTION fail_late_registration()`)
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", version.ImportRequest{SourcePath: rel}, 201, &pv)
	assertNoRegistration(t, h, pv)
	before := registrationSnapshot(t, h)
	registrationAPI(t, h, "POST", n06Scripts(h.EnvID, pv.ID)+"/register", nil, 500, nil)
	if registrationSnapshot(t, h) != before {
		t.Fatal("late failure left partial rows or success audit")
	}
	execVersionFixture(t, h.DB, `DROP TRIGGER fail_late ON delivery_version_script_links`)
	t.Run("skippedScriptLink", func(t *testing.T) {
		defer testkit.SkipWrite(t, h.DB, "INSERT", "delivery_version_script_links")()
		registrationAPI(t, h, "POST", n06Scripts(h.EnvID, pv.ID)+"/register", nil, 500, nil)
		if registrationSnapshot(t, h) != before {
			t.Fatal("skipped script link left partial writes")
		}
	})
	t.Run("artifactFailure", func(t *testing.T) {
		execVersionFixture(t, h.DB, `CREATE FUNCTION fail_artifact() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'private-marker'; END $$;
 CREATE TRIGGER fail_artifact BEFORE INSERT ON software_artifacts FOR EACH ROW EXECUTE FUNCTION fail_artifact()`)
		registrationAPI(t, h, "POST", n06List(h.EnvID)+"/"+pv.ID+"/register-artifacts", nil, 500, nil)
		if registrationSnapshot(t, h) != before {
			t.Fatal("artifact failure left script rows or success audit")
		}
		execVersionFixture(t, h.DB, `DROP TRIGGER fail_artifact ON software_artifacts`)
	})
	t.Run("skippedArtifact", func(t *testing.T) {
		defer testkit.SkipWrite(t, h.DB, "INSERT", "software_artifacts")()
		registrationAPI(t, h, "POST", n06List(h.EnvID)+"/"+pv.ID+"/register-artifacts", nil, 500, nil)
		if registrationSnapshot(t, h) != before {
			t.Fatal("missing write left registration or success audit")
		}
	})
	execVersionFixture(t, h.DB, `ALTER VIEW ops_script_sources RENAME TO temporarily_unavailable`)
	registrationAPI(t, h, "POST", n06List(h.EnvID)+"/"+pv.ID+"/register-artifacts", nil, 200, nil)
	execVersionFixture(t, h.DB, `ALTER VIEW temporarily_unavailable RENAME TO ops_script_sources`)
	assertNoRegistration(t, h, pv)
	registrationAPI(t, h, "POST", n06Scripts(other.EnvID, pv.ID)+"/register", map[string]string{"executeUser": "sample-runner"}, 200, nil)
	assertRegistration(t, &other, pv, "sample-runner")
}

func TestVersionRegistrationDriftPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", nil)
	pv := importAndRegister(t, h, rel, "sample-runner")
	path := n06Scripts(h.EnvID, pv.ID)
	var first registeredView
	registrationAPI(t, h, "GET", path, nil, 200, &first)
	if len(first.Items) != 4 {
		t.Fatal("need four live bindings")
	}
	const fields = `environment_id,id,script_name,script_desc,type,file_id,platform_file,script_status,grade,created_date,created_by,
 last_updated_by,last_updated_date,sha256,execute_user,param_rules,approved_by,approved_at,revoked_by,revoked_at,revoke_comment,registry_revision`
	execVersionFixture(t, h.DB, `CREATE TABLE registration_fixture AS SELECT `+fields+` FROM ops_scripts`)
	for i, tc := range []struct{ name, statement string }{
		{"deleted", `DELETE FROM ops_scripts WHERE id=$1`},
		{"revoked", `UPDATE ops_scripts SET script_status='revoked' WHERE id=$1`},
		{"changed", `UPDATE ops_scripts SET file_id=(SELECT file_id FROM registration_fixture WHERE id<>$1 AND sha256<>ops_scripts.sha256 LIMIT 1) WHERE id=$1`},
		{"boundRuleChange", `UPDATE ops_scripts SET param_rules='{}' WHERE id=$1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer execVersionFixture(t, h.DB, `DELETE FROM ops_scripts WHERE id IN (SELECT id FROM registration_fixture) OR id='other-script'; INSERT INTO ops_scripts (`+fields+`) SELECT * FROM registration_fixture`)
			execVersionFixture(t, h.DB, tc.statement, first.Items[i].OpsScriptID)
			before := registrationSnapshot(t, h)
			var view registeredView
			registrationAPI(t, h, "GET", path, nil, 200, &view)
			if view.AllApproved || view.PendingCount != 1 || view.Items[i].Status != "unregistered" || view.Items[i].ExecuteUserSource != "" || view.Items[i].OpsScriptID != "" {
				t.Fatal("stale association reported a usable script")
			}
			registrationAPI(t, h, "POST", path+"/register", map[string]string{}, 409, nil)
			if registrationSnapshot(t, h) != before {
				t.Fatal("stale association caused a write")
			}
		})
	}
	t.Run("independentAccount", func(t *testing.T) {
		id := first.Items[0].OpsScriptID
		execVersionFixture(t, h.DB, `INSERT INTO ops_scripts(environment_id,id,script_name,type,file_id,platform_file,sha256,execute_user,param_rules,script_status,registry_revision)
 SELECT environment_id,'other-script','different',type,file_id,platform_file,sha256,'second',param_rules,'approved',registry_revision+1 FROM ops_scripts WHERE environment_id=$1 AND id=$2`, h.EnvID, id)
		before := registrationSnapshot(t, h)
		var view registeredView
		registrationAPI(t, h, "POST", path+"/register", map[string]string{}, 200, &view)
		if !view.AllApproved || view.Items[0].OpsScriptID != id || registrationSnapshot(t, h) != before {
			t.Fatal("another account changed or invalidated a bound script")
		}
		execVersionFixture(t, h.DB, `DELETE FROM delivery_version_script_links WHERE environment_id=$1 AND version_id=$2 AND ops_script_id=$3`, h.EnvID, pv.ID, id)
		unbound := registrationSnapshot(t, h)
		registrationAPI(t, h, "POST", path+"/register", map[string]string{}, 409, nil)
		if registrationSnapshot(t, h) != unbound {
			t.Fatal("ambiguous automatic registration modified the registry")
		}
		registrationAPI(t, h, "POST", path+"/register", map[string]string{"executeUser": "sample-runner"}, 200, &view)
		if !view.AllApproved || view.Items[0].OpsScriptID != id {
			t.Fatal("explicit account did not reuse its registration")
		}
	})
	execVersionFixture(t, h.DB, `ALTER VIEW ops_script_sources RENAME TO temporarily_unavailable`)
	registrationAPI(t, h, "GET", path, nil, 500, nil)
	registrationAPI(t, h, "POST", path+"/register", nil, 500, nil)
	execVersionFixture(t, h.DB, `ALTER VIEW temporarily_unavailable RENAME TO ops_script_sources`)
}

func TestVersionRegistrationNameCollisionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", func(s []version.ScriptEntry) {
		for i := range s {
			s[i].Name = strings.Repeat("长", 44) + s[i].Name
		}
	})
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", version.ImportRequest{SourcePath: rel}, 201, &pv)
	var view registeredView
	registrationAPI(t, h, "POST", n06Scripts("main", pv.ID)+"/register", nil, 200, &view)
	if len(view.Items) != 4 || view.Items[3].OpsScriptName == "" || len([]rune(view.Items[3].ScriptName)) < 44 {
		t.Fatal("long original name not preserved")
	}
	execVersionFixture(t, h.DB, `INSERT INTO ops_scripts(environment_id,id,script_name,type,file_id,script_status)
  VALUES($1,'reserved',$2,'shell',$3,'revoked')`, h.EnvID, view.Items[3].OpsScriptName, testkit.ScriptFile(t, h.DB, h.EnvID, "private-marker"))
	before := registrationSnapshot(t, h)
	registrationAPI(t, h, "POST", n06Scripts(h.EnvID, pv.ID)+"/register", map[string]string{"executeUser": "sample-runner"}, 409, nil)
	if registrationSnapshot(t, h) != before {
		t.Fatal("name collision changed reserved row or left a partial batch")
	}
}

func TestVersionRegistrationB01Postgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	first := scriptKit(t, h, "1.0.0", nil)
	second := scriptKit(t, h, "1.1.0", func(s []version.ScriptEntry) { s[0].Params = []string{"SERVICE_PORT_BASE"} })
	v1 := importAndRegister(t, h, first, "sample-runner")
	var v2 version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", version.ImportRequest{SourcePath: second}, 201, &v2)
	before := registrationSnapshot(t, h)
	path := n06Scripts(h.EnvID, v2.ID) + "/register"
	registrationAPI(t, h, "POST", path, map[string]string{"executeUser": "other-runner"}, 409, nil)
	if registrationSnapshot(t, h) != before {
		t.Fatal("new version changed identity on same digest")
	}
	registrationAPI(t, h, "POST", path, map[string]string{"executeUser": "sample-runner"}, 200, nil)
	assertRegistration(t, h, v2, "sample-runner")
	assertRegistration(t, h, v1, "sample-runner")
	var oldID, newID string
	for _, v := range []version.ProductVersion{v1, v2} {
		var id string
		if err := h.DB.QueryRow(`SELECT ops_script_id FROM delivery_version_script_links WHERE version_id=$1 AND environment_id=$2 AND script_name='cfg-core-deploy'`, v.ID, h.EnvID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if v.ID == v1.ID {
			oldID = id
		} else {
			newID = id
		}
	}
	var ok bool
	if err := h.DB.QueryRow(`SELECT a.sha256=b.sha256 AND a.id<>b.id AND a.registry_revision<b.registry_revision AND b.registry_revision<=(SELECT revision FROM ops_script_registry_meta) AND
 a.execute_user=b.execute_user AND a.param_rules ? 'DB_PASSWORD' AND NOT (b.param_rules ? 'DB_PASSWORD')
 AND b.param_rules ? 'SERVICE_PORT_BASE' FROM ops_scripts a CROSS JOIN ops_scripts b WHERE a.id=$1 AND b.id=$2`, oldID, newID).Scan(&ok); err != nil || !ok {
		t.Fatal("B01 rules or identity lost")
	}
	before = registrationSnapshot(t, h)
	registrationAPI(t, h, "POST", n06Scripts(h.EnvID, v2.ID)+"/register", map[string]string{}, 200, nil)
	if registrationSnapshot(t, h) != before {
		t.Fatal("B01 replay changed state")
	}
}

func TestArtifactRegistrationIndependentPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", version.ImportRequest{SourcePath: scriptKit(t, h, "1.0.0", nil)}, 201, &pv)
	path := n06List(h.EnvID) + "/" + pv.ID + "/register-artifacts"
	viewer, _ := n06Account(t, h, "software-reader", h.EnvID, "read")
	writer, _ := n06Account(t, h, "software-writer", h.EnvID, "operate")
	registrationAPI(t, viewer.h, "POST", path, nil, 403, nil)

	// Hold the script library writer lock for the entire operation. Software
	// registration must still make progress and concurrent requests must converge.
	hold, err := h.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback()
	if err := store.LockScripts(t.Context(), hold, h.EnvID, false); err != nil {
		t.Fatal(err)
	}
	const n = 6
	done := make(chan int, n)
	for range n {
		go func() {
			resp := writer.h.DoRaw("POST", path, nil, nil)
			resp.Body.Close()
			done <- resp.StatusCode
		}()
	}
	deadline := time.After(10 * time.Second)
	for range n {
		select {
		case status := <-done:
			if status != 200 {
				t.Errorf("register-artifacts returned %d", status)
			}
		case <-deadline:
			t.Fatal("software registration waited for a script writer")
		}
	}
	var total, unique int
	if err := h.DB.QueryRow(`SELECT count(*),count(DISTINCT (name,version,f.sha256)) FROM software_artifacts a JOIN artifact_files f ON f.id=a.file_id`).Scan(&total, &unique); err != nil || total == 0 || total != unique {
		t.Fatalf("concurrent registration count %d distinct %d err %v", total, unique, err)
	}
	assertNoRegistration(t, h, pv)
}

func TestVersionRegistrationConcurrentPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", nil)
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", version.ImportRequest{SourcePath: rel}, 201, &pv)
	path := n06Scripts(h.EnvID, pv.ID) + "/register"
	type result struct {
		user   string
		status int
	}
	results := make(chan result, 8)
	start := make(chan struct{})
	for i := range 8 {
		go func(user string) {
			<-start
			resp := h.DoRaw("POST", path, map[string]string{"executeUser": user}, nil)
			_ = resp.Body.Close()
			results <- result{user, resp.StatusCode}
		}([]string{"runner-one", "runner-two"}[i%2])
	}
	close(start)
	winners := map[string]int{}
	failures := map[string]int{}
	for range 8 {
		res := <-results
		switch res.status {
		case 200:
			winners[res.user]++
		case 409:
			failures[res.user]++
		default:
			t.Errorf("concurrent registration response %d", res.status)
		}
	}
	if len(winners) != 1 || len(failures) != 1 {
		t.Fatal("conflicting accounts did not serialize")
	}
	for user, count := range winners {
		if count != 4 || failures[user] != 0 {
			t.Fatal("inconsistent winner")
		}
		assertRegistration(t, h, pv, user)
	}
	var audits, total int
	if err := h.DB.QueryRow(`SELECT count(*) FROM audit_env_events WHERE action='script.register.from_version' AND environment_id=$1 AND resource_id=$2`, h.EnvID, pv.ID).Scan(&audits); err != nil || audits != 1 {
		t.Fatal("expected one success audit", err)
	}
	if err := h.DB.QueryRow(`SELECT count(*) FROM ops_scripts`).Scan(&total); err != nil || total != 4 {
		t.Fatal("duplicate rows after concurrent registration")
	}
}

func TestVersionRegistrationPermissionsAfterWaitPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", nil)
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", version.ImportRequest{SourcePath: rel}, 201, &pv)
	_, uid := n06Account(t, h, "waiting-user", h.EnvID, "operate")
	before := registrationSnapshot(t, h)
	holder, err := h.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	var pid int
	if err := store.LockScripts(t.Context(), holder, h.EnvID, false); err != nil {
		t.Fatal(err)
	}
	if err := holder.QueryRow("SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	svc := h.Server.Versions
	done := make(chan error, 1)
	go func() {
		_, err := svc.RegisterVersionScriptsForEnv(ctx, h.EnvID, pv.ID, version.RegisterVersionScriptsRequest{ExecuteUser: "sample-runner"}, uid, "waiting-user", "user")
		done <- err
	}()
	for {
		var waiting bool
		if err := h.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks l JOIN pg_locks w USING(locktype,database,classid,objid,objsubid) WHERE l.locktype='advisory' AND l.pid=$1 AND l.granted AND NOT w.granted)`, pid).Scan(&waiting); err != nil {
			t.Fatal("registration never waited for native writer lock")
		}
		if waiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	execVersionFixture(t, h.DB, `UPDATE iam_memberships SET level='read' WHERE environment_id=$1 AND user_id=$2`, h.EnvID, uid)
	if err := holder.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "无权") {
		t.Fatal("lost authorization did not stop registration")
	}
	if registrationSnapshot(t, h) != before {
		t.Fatal("revoked member wrote a script")
	}
}

// 清单引用交付包内的文件，正文、存放位置和执行身份由平台确定。
func TestVersionRegistrationManifestPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", nil)
	file := filepath.Join(h.KitRoot, rel)
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(b, &manifest); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ group, key string }{
		{"scripts", "executeUser"}, {"scripts", "content"}, {"services", "templateDoc"}, {"artifactory", "storageLocation"},
	} {
		obj := manifest[tc.group].([]any)[0].(map[string]any)
		obj[tc.key] = "private-marker"
		invalid, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, invalid, 0600); err != nil {
			t.Fatal(err)
		}
		registrationAPI(t, h, "POST", n06System+"/import", version.ImportRequest{SourcePath: rel}, 422, nil)
		delete(obj, tc.key)
	}
	if err := os.WriteFile(file, b, 0600); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", version.ImportRequest{SourcePath: rel}, 201, &pv)
	assertNoRegistration(t, h, pv)
	var env struct{ ID string }
	registrationAPI(t, h, "POST", "/api/v1/system/environments", map[string]string{"name": "after-import", "class": "staging", "stageRoot": t.TempDir()}, 201, &env)
	var view registeredView
	registrationAPI(t, h, "GET", n06Scripts(env.ID, pv.ID), nil, 200, &view)
	if view.PendingCount != 4 || view.AllApproved {
		t.Fatal("new environment inherited registration")
	}
	registrationAPI(t, h, "POST", n06Scripts(env.ID, pv.ID)+"/register", map[string]string{"executeUser": "sample-runner"}, 200, nil)
	fresh := *h
	fresh.EnvID = env.ID
	assertRegistration(t, &fresh, pv, "sample-runner")
}

func TestVersionRegistrationSameDigestDifferentRulesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var shared string
	rel := scriptKit(t, h, "1.0.0", func(s []version.ScriptEntry) {
		shared = s[0].SHA256
		s[3].Path = s[0].Path
		s[3].SHA256 = s[0].SHA256
		s[3].Params = []string{"SERVICE_PORT_BASE"}
	})
	pv := importAndRegister(t, h, rel, "sample-runner")
	assertRegistration(t, h, pv, "sample-runner")
	var distinct, rules int
	err := h.DB.QueryRowContext(t.Context(), `SELECT count(DISTINCT l.ops_script_id),count(DISTINCT s.param_rules)
 FROM delivery_version_script_links l JOIN ops_scripts s ON s.environment_id=l.environment_id AND s.id=l.ops_script_id
 WHERE l.environment_id=$1 AND l.version_id=$2 AND l.sha256=$3`, h.EnvID, pv.ID, shared).Scan(&distinct, &rules)
	if err != nil || distinct != 2 || rules != 2 {
		t.Fatalf("expected two bindings for different parameter rules: n=%d rules=%d err=%v", distinct, rules, err)
	}
}

func TestVersionRegistrationRejectUnknownFieldsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", nil)
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", version.ImportRequest{SourcePath: rel}, 201, &pv)
	path := n06Scripts(h.EnvID, pv.ID) + "/register"
	before := registrationSnapshot(t, h)
	for _, raw := range []string{`{"unknown":true}`, `{"comment":null}`, `{"comment":"a","Comment":"b"}`} {
		registrationAPI(t, h, "POST", path, json.RawMessage(raw), 400, nil)
	}
	if before != registrationSnapshot(t, h) {
		t.Fatal("a rejected request changed script registration")
	}
}

func TestPlanScriptBatchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedVisibleVersions(t, h)
	ctx := t.Context()
	for i, v := range []string{"platform", "local", "other"} {
		content := "echo sample"
		if i == 2 {
			content = "echo next"
		}
		execVersionFixture(t, h.DB, `INSERT INTO delivery_version_scripts(id,version_id,script_name,script_type,file_id,sha256)
  VALUES($1,$1,'install','shell',$2,$3)`, v, testkit.ScriptFile(t, h.DB, "", content), agentproto.ScriptContentDigest(content))
	}
	run := func(verify bool) error {
		t.Helper()
		tx, err := h.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		hosts := map[version.ServiceKey]bool{{VersionID: "platform"}: true, {VersionID: "local"}: true, {VersionID: "other"}: true}
		batch, err := version.LockPlanVersions(ctx, tx, h.EnvID, "", httpx.Actor{ID: "initial-admin", Username: "tester"}, true, hosts)
		if err != nil {
			t.Fatal(err)
		}
		versions, err := batch.Resolve(ctx, "sample", []string{"platform", "empty", "local", "other", "platform"}, verify)
		if err != nil {
			return err
		}
		if len(versions) != 4 {
			t.Fatalf("got %d versions", len(versions))
		}
		return tx.Commit()
	}
	if err := run(false); err != nil {
		t.Fatal(err)
	}
	var count, distinct int
	var reused string
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*),count(DISTINCT ops_script_id),string_agg(version_id,',') FILTER(WHERE reused_existing)
 FROM delivery_version_script_links WHERE environment_id=$1 AND script_name='install'`, h.EnvID).Scan(&count, &distinct, &reused); err != nil {
		t.Fatal(err)
	}
	if count != 3 || distinct != 2 || reused != "local" {
		t.Fatalf("wrong links: %d distinct %d reused %q", count, distinct, reused)
	}
	before := registrationSnapshot(t, h)
	for _, verify := range []bool{true, false} {
		if err := run(verify); err != nil {
			t.Fatal(err)
		}
		if before != registrationSnapshot(t, h) {
			t.Fatal("unchanged script registration made writes")
		}
	}
	execVersionFixture(t, h.DB, `UPDATE delivery_version_script_links SET ops_script_id=(
 SELECT ops_script_id FROM delivery_version_script_links WHERE version_id='other' AND environment_id=$1)
 WHERE version_id='local' AND environment_id=$1`, h.EnvID)
	before = registrationSnapshot(t, h)
	for _, verify := range []bool{true, false} {
		if err := run(verify); err == nil || before != registrationSnapshot(t, h) {
			t.Fatalf("incorrect registration accepted or rewritten, verify=%t", verify)
		}
	}
}

func TestPlanSourceVersionLocksPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedVisibleVersions(t, h)
	ctx := t.Context()
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	refs := version.Labels{"platform": "v2", "local": "v1"}
	if new(version.PlanRegistration).CheckSources(ctx, "sample", refs) == nil {
		t.Fatal("source check before registration lock")
	}
	batch, err := version.LockPlanVersions(ctx, tx, h.EnvID, "", httpx.Actor{ID: "initial-admin", Username: "tester"}, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := batch.CheckSources(ctx, "sample", refs); err != nil {
		t.Fatal(err)
	}
	// 另一条连接能锁定未选中的版本，不能更新已选来源。
	var free string
	if err := h.DB.QueryRowContext(ctx, `SELECT string_agg(id,',') FROM (
  SELECT id FROM delivery_product_versions WHERE id IN ('platform','local','other') FOR UPDATE SKIP LOCKED
 ) unlocked`).Scan(&free); err != nil || free != "other" {
		t.Fatalf("unlocked=%s err=%v", free, err)
	}
	refs.Add("platform", "v0")
	refs.Add("platform", "v2")
	check := func(product string, labels version.Labels, status int) {
		t.Helper()
		err := batch.CheckSources(ctx, product, labels)
		var re *httpx.ReleaseError
		if !errors.As(err, &re) || re.Status != status {
			t.Errorf("product=%s labels=%v want %d, got %+v", product, labels, status, re)
		}
	}
	check("sample", refs, http.StatusConflict)
	check("sample", version.Labels{"": "v2", "local": "v1"}, http.StatusConflict)
	check("sample", version.Labels{"local": ""}, http.StatusConflict)
	check("sample", version.Labels{"absent": "v3"}, http.StatusNotFound)
	check("wrong-product", version.Labels{"local": "v1"}, http.StatusNotFound)
}
