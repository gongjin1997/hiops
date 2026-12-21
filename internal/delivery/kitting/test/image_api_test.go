package kitting_test

import (
	"strings"
	"testing"

	"hiops/internal/delivery/kitting"
	"hiops/internal/testkit/sampleproduct"
)

func TestArchiveImagePublicationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO delivery_projects(id,name,version) VALUES ('archive-a','归档 A','1'),('archive-b','归档 B','2');
 INSERT INTO delivery_package_versions(id,metadata) VALUES ('version-a','{"projectId":"archive-a"}'),('version-b','{"projectId":"archive-b"}');
 INSERT INTO delivery_package_items(id,version_id,metadata,sequence_no) VALUES
 ('image-a','version-a','{"type":"docker-image","origpath":"sample.tar","currpath":"localhost/fixture/demo:v1"}',1),
 ('file-a','version-a','{"type":"file"}',2),
 ('image-b','version-b','{"type":"docker-image"}',1)`)
	path := "/api/v1/environments/" + h.EnvID + "/delivery/archive-projects/archive-a/versions/version-a/images/image-a/publication"
	for id, other := range map[string]string{h.EnvID: "main", "archive-a": "archive-b", "version-a": "version-b", "image-a": "image-b", "images/image-a": "images/file-a"} {
		bad := strings.Replace(path, "/"+id+"/", "/"+other+"/", 1)
		h.API("GET", bad, nil, 404, nil)
		h.API("POST", bad, nil, 404, nil)
	}
	check := func(status string) {
		t.Helper()
		var got kitting.ArchiveImagePublication
		h.API("GET", path, nil, 200, &got)
		want := kitting.ArchiveImagePublication{EnvID: h.EnvID, ProjectID: "archive-a", VersionID: "version-a", ItemID: "image-a", Status: status}
		if got != want {
			t.Fatalf("receipt %+v want %+v", got, want)
		}
	}
	check("ready")
	exec(`UPDATE delivery_package_items SET metadata=metadata||'{"iscurrpackexist":"1"}' WHERE id='image-a'`)
	check("unknown")
	h.API("POST", path, nil, 409, nil)
	exec("UPDATE iam_users SET is_admin=false WHERE id='initial-admin'")
	exec(`INSERT INTO iam_memberships(project_id,user_id,role,level) VALUES($1,'initial-admin','viewer','read')
 ON CONFLICT(project_id,user_id) DO UPDATE SET role='viewer',level='read'`, h.EnvID)
	check("unknown")
	h.API("POST", path, nil, 403, nil)
	exec("DELETE FROM iam_memberships WHERE user_id='initial-admin' AND project_id=$1", h.EnvID)
	h.API("GET", path, nil, 404, nil)
	var works int
	if err := db.QueryRow("SELECT count(*) FROM delivery_package_works").Scan(&works); err != nil || works != 0 {
		t.Fatal(works, err)
	}
}
