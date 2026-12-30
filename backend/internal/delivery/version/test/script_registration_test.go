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
	"hiops/internal/testkit/sampleproduct"
)

func scriptKit(t *testing.T, h *sampleproduct.ClusterHarness, ver string, change func([]version.ScriptEntry)) string {
	t.Helper()
	built, err := sampleproduct.BuildVersion(h.KitRoot, ver, sampleproduct.BuildOptions{LargeArtifactBytes: 64 << 10})
	if err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(built.ManifestV2.Scripts)
		raw, err := json.Marshal(built.ManifestV2)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(built.ManifestV2Path, raw, 0600); err != nil {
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

func registrationImport(rel, env, user string) map[string]any {
	body := map[string]any{"manifestRelPath": rel}
	if env != "" || user != "" {
		body["scriptRegistration"] = map[string]string{"environmentId": env, "executeUser": user}
	}
	return body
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
	tx, err := h.EnvDB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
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
		if err := h.EnvDB().QueryRow(`SELECT script_name,execute_user,sha256,param_rules FROM ops_scripts WHERE id=$1 AND script_status='approved'`, item.OpsScriptID).Scan(&name, &account, &sha, &raw); err != nil {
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
			if entry.Digest == sha {
				signed++
				if entry.ScriptID != item.OpsScriptID || entry.ScriptName != name || entry.ExecuteUser != user || !maps.Equal(entry.Parameters, rules) {
					t.Fatal("signed registry differs from HTTP or DB")
				}
			}
		}
		if signed != 1 {
			t.Fatal("ambiguous or unsigned registry digest")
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
	var snap strings.Builder
	for _, db := range []*sql.DB{h.DB, h.EnvDB()} {
		queries := []string{"delivery_product_versions", "delivery_version_scripts", "delivery_version_script_links", "delivery_version_artifacts",
			"delivery_version_services", "delivery_version_params", "delivery_version_files",
			"audit_env_events WHERE action IN ('script.register.from_version','product_version.register_artifacts') AND outcome='success'",
			"audit_platform_logs WHERE action='product_version.import' AND outcome='success'", "exec_runs"}
		if db != h.DB {
			queries = []string{"ops_scripts", "ops_script_registry_meta", "software_artifacts"}
		}
		for _, table := range queries {
			var digest string
			if err := db.QueryRow(`SELECT md5(coalesce(string_agg(row_to_json(r)::text,',' ORDER BY row_to_json(r)::text),'')) FROM (SELECT * FROM ` + table + `) r`).Scan(&digest); err != nil {
				t.Fatal(table, err)
			}
			snap.WriteString(digest)
		}
	}
	return snap.String()
}

func TestVersionRegistrationBatchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	tables := []string{"delivery_version_services", "delivery_version_params", "delivery_version_scripts", "delivery_version_artifacts", "delivery_version_files", "delivery_version_script_links"}
	registrationExec(t, h.DB, `CREATE TABLE import_batches (name text,size int);
 CREATE FUNCTION count_version_rows() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO import_batches SELECT TG_TABLE_NAME,count(*) FROM inserted; RETURN NULL; END $$`)
	for _, table := range tables {
		registrationExec(t, h.DB, `CREATE TRIGGER count_version_rows AFTER INSERT ON `+table+`
 REFERENCING NEW TABLE AS inserted FOR EACH STATEMENT EXECUTE FUNCTION count_version_rows()`)
	}
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", registrationImport(scriptKit(t, h, "1.0.0", nil), h.EnvID, "sample-runner"), 201, &pv)
	assertRegistration(t, h, pv, "sample-runner")
	var size int
	for _, table := range tables {
		var batches int
		if err := h.DB.QueryRow(`SELECT count(*), coalesce(sum(size),0) FROM import_batches WHERE name=$1`, table).Scan(&batches, &size); err != nil || batches != 1 || size == 0 || table == "delivery_version_script_links" && size != 4 {
			t.Errorf("%s used %d statements for %d rows: %v", table, batches, size, err)
		}
	}
	registrationExec(t, h.DB, `DELETE FROM delivery_version_scripts WHERE version_id=$1`, pv.ID)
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
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", registrationImport(rel, "", ""), 201, &pv)
	for _, name := range names {
		var found bool
		if err := h.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM delivery_version_scripts WHERE version_id=$1 AND script_name=$2)`, pv.ID, name).Scan(&found); err != nil || !found {
			t.Fatal("version name was shortened")
		}
	}
	assertRegistration(t, h, pv, "")
}

func TestVersionRegistrationOldEmptyPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", nil)
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", registrationImport(rel, "", ""), 201, &pv)
	before := registrationSnapshot(t, h)
	path := n06Scripts(h.EnvID, pv.ID) + "/register"
	registrationAPI(t, h, "POST", path, map[string]string{"executeUser": "sample-runner"}, 409, nil)
	registrationAPI(t, h, "POST", path, map[string]string{}, 200, nil)
	if registrationSnapshot(t, h) != before {
		t.Fatal("old registration changed")
	}
	assertRegistration(t, h, pv, "")
}

func TestVersionRegistrationBindingPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", nil)
	const user = "sample-runner"
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", registrationImport(rel, h.EnvID, user), 201, &pv)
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
		t.Fatal("explicit import leaked into another environment")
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
		registrationAPI(t, h, "POST", n06System+"/import", registrationImport(newRel, "", ""), 201, &next)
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

func registrationExec(t *testing.T, db *sql.DB, stmt string, args ...any) {
	t.Helper()
	if _, err := db.Exec(stmt, args...); err != nil {
		t.Fatal(err)
	}
}

func TestVersionRegistrationRejectPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", nil)
	reader, _ := n06Account(t, h, "register-reader", h.EnvID, "read")
	operator, uid := n06Account(t, h, "register-operator", h.EnvID, "operate")
	nobody := *h
	nobody.AdminCookie, nobody.CSRFCookie = nil, nil
	before := registrationSnapshot(t, h)
	for _, tc := range []struct {
		name, env, user string
		status          int
	}{
		{"noTarget", "", "sample-runner", 422}, {"noUser", h.EnvID, "", 422},
		{"whitespace", h.EnvID, "  ", 422}, {"tooLong", h.EnvID, strings.Repeat("a", 33), 422},
		{"invalid", h.EnvID, "private-marker/x", 422}, {"missing", "no-such-environment", "sample-runner", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registrationAPI(t, h, "POST", n06System+"/import", registrationImport(rel, tc.env, tc.user), tc.status, nil)
			if registrationSnapshot(t, h) != before {
				t.Fatal("rejected import wrote data")
			}
		})
	}
	for _, props := range []string{
		`"scriptRegistration":null`, `"scriptRegistration":{"environmentId":"main","executeUser":"test"},"scriptRegistration":null`,
		`"scriptRegistration":{"environmentId":"main","executeUser":"test","ExecuteUser":"other"}`,
		`"scriptRegistration":{"environmentId":"main","executeUser":null}`,
	} {
		registrationAPI(t, h, "POST", n06System+"/import", json.RawMessage(`{"manifestRelPath":"`+rel+`",`+props+`}`), 400, nil)
	}
	registrationAPI(t, operator.h, "POST", n06System+"/import", registrationImport(rel, h.EnvID, "sample-runner"), 403, nil)
	if registrationSnapshot(t, h) != before {
		t.Fatal("non-platform import wrote data")
	}
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", registrationImport(rel, "main", "other-runner"), 201, &pv)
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
	registrationAPI(t, h, "POST", path, map[string]string{"executeUser": "sample-runner "}, 422, nil)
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
	registrationExec(t, h.DB, `UPDATE delivery_product_versions SET status='importing' WHERE id=$1`, pv.ID)
	before = registrationSnapshot(t, h)
	registrationAPI(t, h, "POST", path, req, 404, nil)
	registrationAPI(t, h, "POST", n06List(h.EnvID)+"/"+pv.ID+"/register-artifacts", nil, 404, nil)
	if registrationSnapshot(t, h) != before {
		t.Fatal("unfinished version leaked into registry")
	}
}

func TestVersionArtifactBatchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", nil)
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", registrationImport(rel, h.EnvID, "sample-runner"), 201, &pv)
	// Several manifest entries can refer to the same service package. One
	// untransferred entry must stay out of the response and the repository.
	registrationExec(t, h.DB, `INSERT INTO delivery_version_artifacts
 (id,version_id,artifact_id,artifact_type,name,service_name,artifact_version,rel_path,sha256,size_bytes,storage_location,transferred)
 SELECT 'copy-'||i,version_id,'copy-'||i,artifact_type,name,service_name,artifact_version,rel_path,sha256,size_bytes,storage_location,i>0
 FROM (SELECT * FROM delivery_version_artifacts WHERE version_id=$1 AND artifact_type IN ('package','release')
       AND transferred ORDER BY artifact_id LIMIT 1) original CROSS JOIN generate_series(0,512) i`, pv.ID)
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
		if err := h.EnvDB().QueryRow("SELECT count(*) FROM software_artifacts WHERE environment_id=$1 AND artifact_type='kitting'", h.EnvID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != len(ids) || copyID == "" || len(first) != got.Total || (pass == 0 && created != n) || (pass == 1 && created != 0) {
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
	for _, table := range []string{"delivery_product_versions", "delivery_version_services", "delivery_version_params", "delivery_version_scripts", "delivery_version_artifacts", "delivery_version_files", "delivery_version_script_links"} {
		t.Run(table, func(t *testing.T) {
			h := sampleproduct.NewClusterHarness(t, 0)
			req := registrationImport(scriptKit(t, h, "1.0.0", nil), h.EnvID, "sample-runner")
			before := registrationSnapshot(t, h)
			registrationExec(t, h.DB, `CREATE FUNCTION skip_version_row() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RETURN NULL; END $$;
 CREATE TRIGGER skip_version_row BEFORE INSERT ON `+table+` FOR EACH ROW EXECUTE FUNCTION skip_version_row()`)
			registrationAPI(t, h, "POST", n06System+"/import", req, http.StatusInternalServerError, nil)
			if registrationSnapshot(t, h) != before {
				t.Fatal("skipped write left partial version, registration or audit")
			}
			dir := filepath.Join(h.PackageRoot, "versions", sampleproduct.ProductCode, "1.0.0")
			if _, err := os.Lstat(dir); !os.IsNotExist(err) {
				t.Fatal("failed import published a directory")
			}
			registrationExec(t, h.DB, `DROP TRIGGER skip_version_row ON `+table)
			var imported version.ProductVersion
			registrationAPI(t, h, "POST", n06System+"/import", req, http.StatusCreated, &imported)
			assertRegistration(t, h, imported, "sample-runner")
		})
	}
}

func TestVersionRegistrationAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	other := *h
	other.EnvID = "main"
	rel := scriptKit(t, h, "1.0.0", nil)
	before, otherBefore := registrationSnapshot(t, h), registrationSnapshot(t, &other)
	registrationExec(t, h.DB, `CREATE FUNCTION fail_late_registration() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
 IF NEW.environment_id=(SELECT max(id) FROM env_environments)
    AND EXISTS(SELECT 1 FROM delivery_version_script_links WHERE environment_id=NEW.environment_id AND version_id=NEW.version_id)
 THEN RAISE EXCEPTION 'private-marker'; END IF;
 RETURN NEW; END $$;
 CREATE TRIGGER fail_late BEFORE INSERT ON delivery_version_script_links FOR EACH ROW EXECUTE FUNCTION fail_late_registration()`)
	t.Run("defaultImportMultipleEnvironments", func(t *testing.T) {
		registrationAPI(t, h, "POST", n06System+"/import", registrationImport(rel, "", ""), 500, nil)
		if registrationSnapshot(t, h) != before || registrationSnapshot(t, &other) != otherBefore {
			t.Fatal("partial version, scripts, links, revision, artifacts or success audit")
		}
		dir := filepath.Join(h.PackageRoot, "versions", sampleproduct.ProductCode, "1.0.0")
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Fatal("failed import published a directory")
		}
	})
	registrationExec(t, h.DB, `DROP TRIGGER fail_late ON delivery_version_script_links`)
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", registrationImport(rel, "main", "sample-runner"), 201, &pv)
	before = registrationSnapshot(t, h)
	registrationExec(t, h.DB, `CREATE TRIGGER fail_late BEFORE INSERT ON delivery_version_script_links FOR EACH ROW EXECUTE FUNCTION fail_late_registration()`)
	// Target a known environment irrespective of generated ID sort order.
	registrationExec(t, h.DB, `CREATE OR REPLACE FUNCTION fail_late_registration() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF EXISTS(SELECT 1 FROM delivery_version_script_links WHERE environment_id=NEW.environment_id AND version_id=NEW.version_id)
 THEN RAISE EXCEPTION 'private-marker'; END IF; RETURN NEW; END $$`)
	for _, suffix := range []string{"/scripts/register", "/register-artifacts"} {
		t.Run(strings.TrimPrefix(suffix, "/"), func(t *testing.T) {
			registrationAPI(t, h, "POST", n06List(h.EnvID)+"/"+pv.ID+suffix, nil, 500, nil)
			if registrationSnapshot(t, h) != before {
				t.Fatal("late failure left partial rows or success audit")
			}
		})
	}
	registrationExec(t, h.DB, `DROP TRIGGER fail_late ON delivery_version_script_links`)
	t.Run("artifactFailureAfterRegistration", func(t *testing.T) {
		registrationExec(t, h.EnvDB(), `CREATE FUNCTION fail_artifact() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'private-marker'; END $$;
 CREATE TRIGGER fail_artifact BEFORE INSERT ON software_artifacts FOR EACH ROW EXECUTE FUNCTION fail_artifact()`)
		registrationAPI(t, h, "POST", n06List(h.EnvID)+"/"+pv.ID+"/register-artifacts", nil, 500, nil)
		if registrationSnapshot(t, h) != before {
			t.Fatal("artifact failure left script rows or success audit")
		}
		registrationExec(t, h.EnvDB(), `DROP TRIGGER fail_artifact ON software_artifacts`)
	})
	t.Run("skippedArtifact", func(t *testing.T) {
		registrationExec(t, h.EnvDB(), `CREATE FUNCTION skip_artifact() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RETURN NULL; END $$;
 CREATE TRIGGER skip_artifact BEFORE INSERT ON software_artifacts FOR EACH ROW EXECUTE FUNCTION skip_artifact()`)
		registrationAPI(t, h, "POST", n06List(h.EnvID)+"/"+pv.ID+"/register-artifacts", nil, 500, nil)
		if registrationSnapshot(t, h) != before {
			t.Fatal("missing write left registration or success audit")
		}
		registrationExec(t, h.EnvDB(), `DROP TRIGGER skip_artifact ON software_artifacts`)
	})
	registrationAPI(t, h, "POST", n06List(h.EnvID)+"/"+pv.ID+"/register-artifacts", nil, 200, nil)
	assertRegistration(t, h, pv, "")
	assertRegistration(t, &other, pv, "sample-runner")
}

func TestVersionRegistrationDriftPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", nil)
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", registrationImport(rel, h.EnvID, "sample-runner"), 201, &pv)
	path := n06Scripts(h.EnvID, pv.ID)
	var first registeredView
	registrationAPI(t, h, "GET", path, nil, 200, &first)
	if len(first.Items) != 4 {
		t.Fatal("need four live bindings")
	}
	registrationExec(t, h.EnvDB(), `CREATE TABLE registration_fixture AS SELECT * FROM ops_scripts`)
	for i, tc := range []struct{ name, statement string }{
		{"deleted", `DELETE FROM ops_scripts WHERE id=$1`},
		{"revoked", `UPDATE ops_scripts SET script_status='revoked' WHERE id=$1`},
		{"changed", `UPDATE ops_scripts SET content='private-marker' WHERE id=$1`},
		{"ambiguousIdentity", `INSERT INTO ops_scripts(id,script_name,type,content,sha256,execute_user,param_rules,script_status,registry_revision)
   SELECT 'other-script','conflict',type,content,sha256,'second',param_rules,'approved',registry_revision+1 FROM ops_scripts WHERE id=$1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(func() {
				registrationExec(t, h.EnvDB(), `DELETE FROM ops_scripts WHERE id IN (SELECT id FROM registration_fixture) OR id='other-script'; INSERT INTO ops_scripts SELECT * FROM registration_fixture`)
			})
			registrationExec(t, h.EnvDB(), tc.statement, first.Items[i].OpsScriptID)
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
	registrationExec(t, h.EnvDB(), `ALTER TABLE ops_scripts RENAME TO temporarily_unavailable`)
	registrationAPI(t, h, "GET", path, nil, 500, nil)
	registrationAPI(t, h, "POST", path+"/register", nil, 500, nil)
	registrationExec(t, h.EnvDB(), `ALTER TABLE temporarily_unavailable RENAME TO ops_scripts`)
}

func TestVersionRegistrationNameCollisionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", func(s []version.ScriptEntry) {
		for i := range s {
			s[i].Name = strings.Repeat("长", 44) + s[i].Name
		}
	})
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", registrationImport(rel, "main", "other-runner"), 201, &pv)
	var view registeredView
	registrationAPI(t, h, "GET", n06Scripts("main", pv.ID), nil, 200, &view)
	if len(view.Items) != 4 || len([]rune(view.Items[3].ScriptName)) < 44 {
		t.Fatal("long original name not preserved")
	}
	registrationExec(t, h.EnvDB(), `INSERT INTO ops_scripts(id,script_name,type,content,script_status)
  VALUES('reserved',$1,'shell','private-marker','revoked')`, view.Items[3].OpsScriptName)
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
	var v1, v2 version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", registrationImport(first, h.EnvID, "sample-runner"), 201, &v1)
	before := registrationSnapshot(t, h)
	registrationAPI(t, h, "POST", n06System+"/import", registrationImport(second, h.EnvID, "other-runner"), 409, nil)
	if registrationSnapshot(t, h) != before {
		t.Fatal("new version changed identity on same digest")
	}
	registrationAPI(t, h, "POST", n06System+"/import", registrationImport(second, h.EnvID, "sample-runner"), 201, &v2)
	assertRegistration(t, h, v2, "sample-runner")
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
	if err := h.EnvDB().QueryRow(`SELECT a.sha256=b.sha256 AND a.id<>b.id AND a.registry_revision<b.registry_revision AND b.registry_revision<=(SELECT revision FROM ops_script_registry_meta) AND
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

func TestVersionRegistrationConcurrentPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", nil)
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", registrationImport(rel, "main", "other-runner"), 201, &pv)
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
	if err := h.EnvDB().QueryRow(`SELECT count(*) FROM ops_scripts`).Scan(&total); err != nil || total != 4 {
		t.Fatal("duplicate rows after concurrent registration")
	}
}

func TestVersionRegistrationPermissionsAfterWaitPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", nil)
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", registrationImport(rel, "main", "other-runner"), 201, &pv)
	_, uid := n06Account(t, h, "waiting-user", h.EnvID, "operate")
	before := registrationSnapshot(t, h)
	holder, err := h.EnvDB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	var pid int
	if err := holder.QueryRow(`SELECT pg_backend_pid(),pg_advisory_xact_lock(hashtextextended('scripts:'||current_schema(),0))`).Scan(&pid, new(any)); err != nil {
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
	registrationExec(t, h.DB, `UPDATE iam_memberships SET level='read' WHERE environment_id=$1 AND user_id=$2`, h.EnvID, uid)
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
		registrationAPI(t, h, "POST", n06System+"/import", registrationImport(rel, "", ""), 422, nil)
		delete(obj, tc.key)
	}
	if err := os.WriteFile(file, b, 0600); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", registrationImport(rel, "", ""), 201, &pv)
	assertRegistration(t, h, pv, "")
	main := *h
	main.EnvID = "main"
	assertRegistration(t, &main, pv, "")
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
	rel := scriptKit(t, h, "1.0.0", func(s []version.ScriptEntry) {
		s[3].Path = s[0].Path
		s[3].SHA256 = s[0].SHA256
		s[3].Params = []string{"SERVICE_PORT_BASE"}
	})
	before := registrationSnapshot(t, h)
	registrationAPI(t, h, "POST", n06System+"/import", registrationImport(rel, h.EnvID, "sample-runner"), 409, nil)
	if registrationSnapshot(t, h) != before {
		t.Fatal("ambiguous rule set was committed")
	}
}

func TestVersionRegistrationSyncOnlyPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	rel := scriptKit(t, h, "1.0.0", nil)
	var pv version.ProductVersion
	registrationAPI(t, h, "POST", n06System+"/import", registrationImport(rel, "main", "other-runner"), 201, &pv)
	path := n06Scripts(h.EnvID, pv.ID) + "/register"
	req := map[string]any{"syncOnly": true}
	reader, _ := n06Account(t, h, "sync-reader", h.EnvID, "read")
	before := registrationSnapshot(t, h)
	registrationAPI(t, reader.h, "POST", path, req, 403, nil)
	registrationAPI(t, h, "POST", path, req, 409, nil) // Still pending. A stale UI cannot register in recovery mode.
	registrationAPI(t, h, "POST", path, map[string]any{"syncOnly": true, "executeUser": "sample-runner"}, 422, nil)
	registrationAPI(t, h, "POST", path, map[string]any{"syncOnly": true, "comment": "test"}, 422, nil)
	for _, raw := range []string{`{"syncOnly":null}`, `{"syncOnly":true,"SyncOnly":false}`} {
		registrationAPI(t, h, "POST", path, json.RawMessage(raw), 400, nil)
	}
	if before != registrationSnapshot(t, h) {
		t.Fatal("a rejected retry changed script registration")
	}
	registrationAPI(t, h, "POST", path, map[string]string{"executeUser": "sample-runner"}, 200, nil)
	// A matching live script is reusable even before an explicit version link
	// exists. Retrying template/manifest sync must not recreate this link.
	if _, err := h.DB.ExecContext(t.Context(), `DELETE FROM delivery_version_script_links WHERE environment_id=$1 AND version_id=$2`, h.EnvID, pv.ID); err != nil {
		t.Fatal(err)
	}
	before = registrationSnapshot(t, h)
	for range 2 {
		var got registeredView
		registrationAPI(t, h, "POST", path, req, 200, &got)
		if !got.AllApproved || len(got.Items) != 4 || got.Items[0].ExecuteUser == nil || *got.Items[0].ExecuteUser != "sample-runner" {
			t.Fatal("retry returned a changed identity")
		}
	}
	if before != registrationSnapshot(t, h) {
		t.Fatal("retry modified approval, script, registry revision or registration audit")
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
		registrationExec(t, h.DB, `INSERT INTO delivery_version_scripts(id,version_id,script_name,content,sha256)
  VALUES($1,$1,'install',$2,$3)`, v, content, agentproto.ScriptContentDigest(content))
	}
	run := func(verify bool) error {
		t.Helper()
		batch, err := h.Server.Versions.PreparePlanRegistration(ctx, h.EnvID, "initial-admin", "tester", "")
		if err != nil {
			t.Fatal(err)
		}
		tx, err := h.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := batch.LockTx(ctx, tx, true); err != nil {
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
	registrationExec(t, h.DB, `UPDATE delivery_version_script_links SET ops_script_id=(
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
	batch, err := h.Server.Versions.PreparePlanRegistration(ctx, h.EnvID, "initial-admin", "tester", "")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	refs := version.Labels{"platform": "v2", "local": "v1"}
	if batch.CheckSources(ctx, "sample", refs) == nil {
		t.Fatal("source check before registration lock")
	}
	if err := batch.LockTx(ctx, tx, false); err != nil {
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
	check("sample", version.Labels{"busy": "v3"}, http.StatusNotFound)
	check("wrong-product", version.Labels{"local": "v1"}, http.StatusNotFound)
}
