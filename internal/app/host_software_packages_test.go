package app

import (
	"bytes"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/store"
)

func TestHostSoftwareDistributionAndLeasePostgres(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	s, h := projectionServer(t, Options{SoftwarePackageRoot: root})
	admin := loginProjectionUser(t, h, "admin")
	grantProjectionUser(t, h, admin, "main", "software-viewer", "viewer")
	viewer := loginProjectionUser(t, h, "software-viewer")
	bundle := []byte("synthetic software repository content for transfer verification")
	sum := sha512.Sum512(bundle)
	digest := hex.EncodeToString(sum[:])
	put := func(scope, hash string, body []byte, user *http.Cookie, want int) {
		t.Helper()
		req := httptest.NewRequest("PUT", testNativeAPI+"/environments/"+scope+"/software-packages/"+hash, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/gzip")
		if user != nil {
			req.AddCookie(user)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("upload returned %d, want %d: %s", rec.Code, want, rec.Body.String())
		}
	}
	put("main", digest, bundle, viewer, 403)
	put("unregistered", digest, bundle, admin, 404)
	put("main", digest, []byte("wrong bytes"), admin, 422)
	put("main", digest, bundle, admin, 200)
	put("main", digest, bundle, admin, 200)
	dir, err := s.hostSoftwareDirectory("main", false)
	if err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 || files[0].Name() != digest+".tar.gz" {
		t.Fatal("partial or duplicate software package", err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	token := "isolated-owner-node"
	exec("INSERT INTO nodes(id,project_id,name,environment,address,token_hash) VALUES ('sw-node','main','host','staging','127.0.0.1',$1)", releaseHash([]byte(token)))
	exec("INSERT INTO "+store.LegacyTablePrefix+"config_file(id,appid,project_id,group_name,environment,file_name,file_kind,current_version) VALUES ('sw-config','main','main','staging','staging','config','release',1)")
	exec("INSERT INTO "+store.LegacyTablePrefix+"config_revision(file_id,revision,version_id,contents,content_encoding) VALUES('sw-config',1,'sw-conf-v1',convert_to('node.name: host','UTF8'),'utf8')")
	body, _ := json.Marshal(map[string]string{"kind": "elasticsearch", "version": "8.19.25", "sha512": digest})
	exec("INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body) VALUES ('sw-manifest','main','main','release','search','1','package.json',$1,octet_length($2::bytea),'inline','inline://sw-manifest','Release',$2::bytea)", releaseHash(body), body)
	input := releaseInput{Name: "host installation", Application: "search", Environment: "staging", ArtifactID: "sw-manifest", ConfigVersionID: "sw-conf-v1", NodeIDs: []string{"sw-node"}, PackageFormat: "elasticsearch-tar"}
	job, fresh, err := s.createReleaseTransaction(t.Context(), "main", "initial-admin", "software-fixture", "software", input)
	if err != nil || !fresh {
		t.Fatal("typed installation was not admitted", err)
	}
	actual, err := s.readReleaseDetail(t.Context(), "main", job)
	if err != nil || actual.PackageFormat != input.PackageFormat || len(actual.Nodes) != 1 {
		t.Fatal("release lost required package format", err)
	}
	claim := func(support bool) *releaseWork {
		t.Helper()
		req := httptest.NewRequest("POST", testNativeAPI+"/agent/claim", nil)
		req.Header.Set("X-Node-ID", "sw-node")
		req.Header.Set("Authorization", "Bearer "+token)
		if support {
			req.Header.Set("X-HiOPS-Software-Install", "1")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var reply struct {
			Work *releaseWork `json:"work"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &reply) != nil {
			t.Fatalf("claim: %d %s", rec.Code, rec.Body.String())
		}
		return reply.Work
	}
	if claim(false) != nil {
		t.Fatal("old agent was offered software install as ordinary file delivery")
	}
	current := claim(true)
	if current == nil || current.PackageFormat != "elasticsearch-tar" {
		t.Fatal("software capable node was not offered required installation")
	}
	download := func(lease, credential string, want int) {
		t.Helper()
		req := httptest.NewRequest("GET", testNativeAPI+"/agent/tasks/"+current.TaskID+"/software-package", nil)
		req.Header.Set("Authorization", "Bearer "+credential)
		req.Header.Set("X-Node-ID", "sw-node")
		req.Header.Set("X-Lease-Token", lease)
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, req)
		if resp.Code != want {
			t.Errorf("download = %d, want %d", resp.Code, want)
		}
		if resp.Code == 200 {
			received, err := io.ReadAll(resp.Body)
			if err != nil || !bytes.Equal(received, bundle) {
				t.Fatal("downloaded bytes did not match immutable content")
			}
		}
	}
	download(strings.Repeat("0", 64), token, 409)
	download(current.LeaseToken, "wrong-node-key", 401)
	download(current.LeaseToken, token, 200)
	exec("UPDATE relay_releases SET cancel_requested=true WHERE id=$1", job)
	download(current.LeaseToken, token, 409)
	if _, err := os.Stat(filepath.Join(root, releaseHash([]byte("unregistered")))); !os.IsNotExist(err) {
		t.Fatal("outside-environment archive created")
	}
}
