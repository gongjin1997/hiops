package app_test

import (
	"testing"

	"hiops/internal/software"
)

func TestArtifactAuditAtomicPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	db := mainEnvDB(t, s)
	admin := loginProjectionUser(t, h, "admin")
	const path = "/api/v1/environments/main/software-artifacts"
	request := map[string]any{"name": "atomic.tgz", "storageLocation": "main/atomic.tgz"}
	exec := func(query string) {
		t.Helper()
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	check := func(records, events int) {
		t.Helper()
		var n, audits int
		if err := db.QueryRow(`SELECT (SELECT count(*) FROM software_artifacts WHERE name='atomic.tgz'),
(SELECT count(*) FROM audit_env_events WHERE project_id='main' AND resource_type='software.artifact' AND outcome='success')`).Scan(&n, &audits); err != nil || n != records || audits != events {
			t.Fatalf("records=%d events=%d, want %d/%d: %v", n, audits, records, events, err)
		}
	}
	exec(`CREATE FUNCTION omit_software_row() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
CREATE TRIGGER omit_software_audit BEFORE INSERT ON audit_env_events
FOR EACH ROW WHEN (NEW.resource_type='software.artifact') EXECUTE FUNCTION omit_software_row()`)
	identityRequest(t, h, "POST", path, request, admin, 500, nil)
	check(0, 0)
	exec("DROP TRIGGER omit_software_audit ON audit_env_events")
	var it software.UnifiedArtifactRecord
	identityRequest(t, h, "POST", path, request, admin, 201, &it)
	check(1, 1)
	exec(`CREATE TRIGGER omit_software_audit BEFORE INSERT ON audit_env_events
FOR EACH ROW WHEN (NEW.resource_type='software.artifact') EXECUTE FUNCTION omit_software_row()`)
	identityRequest(t, h, "DELETE", path+"/"+it.ID, nil, admin, 500, nil)
	check(1, 1)
	exec("DROP TRIGGER omit_software_audit ON audit_env_events")
	exec("CREATE TRIGGER omit_software_delete BEFORE DELETE ON software_artifacts FOR EACH ROW EXECUTE FUNCTION omit_software_row()")
	identityRequest(t, h, "DELETE", path+"/"+it.ID, nil, admin, 500, nil)
	check(1, 1)
	exec("DROP TRIGGER omit_software_delete ON software_artifacts")
	identityRequest(t, h, "DELETE", path+"/"+it.ID, nil, admin, 200, nil)
	identityRequest(t, h, "DELETE", path+"/"+it.ID, nil, admin, 404, nil)
	check(0, 2)
}
