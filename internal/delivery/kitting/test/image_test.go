package kitting_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/kitting"
	"hiops/internal/delivery/kitting/oci"
	"hiops/internal/delivery/wire"
	"hiops/internal/store"
)

func TestKittingImageUploadReceivesRegistryDigest(t *testing.T) {
	registry := os.Getenv("HIOPS_TEST_OCI_REGISTRY")
	if registry == "" {
		t.Skip("HIOPS_TEST_OCI_REGISTRY is unset")
	}
	db := isolatedDB(t)
	if _, err := db.Exec(artifact.RulesSchema + artifact.RepositorySchema + artifact.UnifiedArtifactRulesSchema + artifact.PackageSchema + kitting.PackageWorkSchema + kitting.KittingWorkSchema); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bundle := dockerImageFixture(t)
	var packed bytes.Buffer
	zw := zip.NewWriter(&packed)
	entry, err := zw.Create("artifact/image.tar")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = entry.Write(bundle); err != nil {
		t.Fatal(err)
	}
	if err = zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "image.zip"), packed.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	var compressedOCI bytes.Buffer
	gz := gzip.NewWriter(&compressedOCI)
	if _, err := gz.Write(ociImageFixture(t)); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "full-image.tar.gz"), compressedOCI.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	ref := strings.TrimPrefix(registry, "http://") + "/fixture/application:verified"
	ociRef := strings.TrimPrefix(registry, "http://") + "/fixture/application:oci"
	if _, err := db.Exec(`INSERT INTO legacy_deploy_project(id,name,version) VALUES('image-project','验证镜像','1.2.3.4');
 INSERT INTO ` + store.LegacyTablePrefix + `package_versions(id,metadata) VALUES('image-project','{"projectId":"image-project","version":"1.2.3.4"}');`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO `+store.LegacyTablePrefix+`package_items(id,version_id,metadata,sequence_no)
 VALUES('native-image','image-project',$1::jsonb,1),('wrong-image','image-project',$2::jsonb,2),
 ('oci-image','image-project',$3::jsonb,3)`,
		wire.Document(wire.Object{"type": "docker-image", "origpath": "image.zip", "currpath": ref, "packcate": "K8S AMD Image"}),
		wire.Document(wire.Object{"type": "docker-image", "origpath": "image.zip", "currpath": ref, "packcate": "K8S ARM Image"}),
		wire.Document(wire.Object{"type": "docker-image", "origpath": "full-image.tar.gz", "currpath": ociRef, "packcate": "K8S AMD Image"})); err != nil {
		t.Fatal(err)
	}
	opts := wire.Options{VersionSourceDir: root, KittingRegistryURL: registry, KittingRegistryNamespace: "fixture"}
	var credentialReads atomic.Int32
	target := wire.RegistryTarget{URL: registry, Namespace: "fixture"}
	opts.KittingRegistryURL, opts.KittingRegistryNamespace = "https://installation.invalid", "installation"
	opts.ResolveRegistry = func(context.Context, *sql.Tx) (wire.EnvironmentRegistry, error) {
		return wire.EnvironmentRegistry{Target: target, Credentials: func(actual wire.RegistryTarget) (string, error) {
			if actual != target {
				t.Fatalf("worker requested credentials for a different target: %+v", actual)
			}
			credentialReads.Add(1)
			return "", nil
		}}, nil
	}
	mux := http.NewServeMux()
	registerKittingMux(mux, db, nil, opts)
	upload := func(id string, expect string) {
		t.Helper()
		w := httptest.NewRecorder()
		// The request paths are intentionally ignored in favor of stored metadata.
		req := httptest.NewRequest("POST", wire.RuleFoundationPrefix+"uploadImage", strings.NewReader(wire.Document(wire.Object{
			"versionId": "image-project", "data": []wire.Object{{"id": id, "currpath": "outside.invalid/repo/other:tag"}},
		})))
		req.Header.Set("userid", "local-image-reviewer")
		mux.ServeHTTP(w, req)
		var res wire.Object
		if json.Unmarshal(w.Body.Bytes(), &res) != nil || res["code"] != expect {
			t.Fatalf("upload %s: %s", id, w.Body)
		}
	}
	upload("other-project-image", "201")
	upload("native-image", "200")
	upload("wrong-image", "200")
	upload("oci-image", "200")
	if credentialReads.Load() != 0 {
		t.Fatalf("queue read secrets before claiming a job: %d", credentialReads.Load())
	}
	for i := range 3 {
		worked, err := kitting.ProcessPackageWork(context.Background(), db, opts)
		if !worked || err != nil {
			t.Fatalf("registry work item %d: %v (%v)", i, worked, err)
		}
	}
	if credentialReads.Load() != 3 {
		t.Fatalf("workers did not read the registered target: %d", credentialReads.Load())
	}
	var success, rejected, ociState string
	if err := db.QueryRow(`SELECT max(metadata->>'iscurrpackexist') FILTER(WHERE id='native-image'),
 max(metadata->>'iscurrpackexist') FILTER(WHERE id='wrong-image'),max(metadata->>'iscurrpackexist') FILTER(WHERE id='oci-image') FROM `+store.LegacyTablePrefix+`package_items`).Scan(&success, &rejected, &ociState); err != nil || success != "1" || rejected != "0" || ociState != "1" {
		t.Fatalf("image release receipts %q %q %q (%v)", success, rejected, ociState, err)
	}
	for _, tag := range []string{"verified", "oci"} {
		verifyRegistryImage(t, registry, tag)
	}
}

func verifyRegistryImage(t *testing.T, registry, tag string) {
	t.Helper()
	req, err := http.NewRequest("GET", registry+"/v2/fixture/application/manifests/"+tag, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", oci.KittingOCIManifest)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var published oci.OCIImage
	if response.StatusCode != 200 || json.NewDecoder(response.Body).Decode(&published) != nil ||
		len(published.Layers) != 1 || published.Config.Digest == "" || response.Header.Get("Docker-Content-Digest") == "" {
		t.Fatal(response.Status, published)
	}
}

func dockerImageFixture(t *testing.T) []byte {
	t.Helper()
	var layer bytes.Buffer
	writeTarParts(t, &layer, map[string][]byte{"fixture.txt": []byte("stable image fixture")})
	sum := sha256.Sum256(layer.Bytes())
	config := wire.Document(wire.Object{
		"os": "linux", "architecture": "amd64", "rootfs": wire.Object{"type": "layers", "diff_ids": []string{"sha256:" + hex.EncodeToString(sum[:])}},
	})
	var archive bytes.Buffer
	writeTarParts(t, &archive, map[string][]byte{
		"manifest.json": []byte(`[{"Config":"config.json","RepoTags":["fixture/source:test"],"Layers":["layer.tar"]}]`),
		"config.json":   []byte(config), "layer.tar": layer.Bytes(),
	})
	return archive.Bytes()
}

func writeTarParts(t *testing.T, destination *bytes.Buffer, files map[string][]byte) {
	t.Helper()
	tw := tar.NewWriter(destination)
	for name, data := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0600, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
}

func ociImageFixture(t *testing.T) []byte {
	t.Helper()
	parts := map[string][]byte{"oci-layout": []byte(`{"imageLayoutVersion":"1.0.0"}`)}
	insert := func(data []byte, media string) oci.Blob {
		sum := sha256.Sum256(data)
		digest := hex.EncodeToString(sum[:])
		parts["blobs/sha256/"+digest] = data
		return oci.Blob{Digest: "sha256:" + digest, Size: int64(len(data)), MediaType: media}
	}
	var layer, zipped bytes.Buffer
	writeTarParts(t, &layer, map[string][]byte{"oci-fixture.txt": []byte("oci payload")})
	sum := sha256.Sum256(layer.Bytes())
	compress := gzip.NewWriter(&zipped)
	if _, err := compress.Write(layer.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := compress.Close(); err != nil {
		t.Fatal(err)
	}
	config := insert([]byte(wire.Document(wire.Object{"os": "linux", "architecture": "amd64", "rootfs": wire.Object{
		"type": "layers", "diff_ids": []string{"sha256:" + hex.EncodeToString(sum[:])},
	}})), oci.OCIImageConfigType)
	blob := insert(zipped.Bytes(), oci.OCIImageLayerGzipType)
	image := insert([]byte(wire.Document(oci.OCIImage{SchemaVersion: 2, MediaType: oci.KittingOCIManifest, Config: config, Layers: []oci.Blob{blob}})), oci.KittingOCIManifest)
	parts["index.json"] = []byte(wire.Document(wire.Object{"schemaVersion": 2, "manifests": []oci.Blob{image}}))
	var archive bytes.Buffer
	writeTarParts(t, &archive, parts)
	return archive.Bytes()
}
