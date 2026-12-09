package delivery

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hiops/internal/store"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testImageParts(t *testing.T, raw []byte) map[string][]byte {
	t.Helper()
	tr := tar.NewReader(bytes.NewReader(raw))
	parts := map[string][]byte{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		parts[h.Name] = content
	}
	return parts
}

func TestKittingRestoresOnlyDeclaredLayersAndPublishesOriginalManifest(t *testing.T) {
	registry := os.Getenv("HIOPS_TEST_OCI_REGISTRY")
	if registry == "" {
		t.Skip("HIOPS_TEST_OCI_REGISTRY is unset")
	}
	db := isolatedDB(t)
	if _, e := db.Exec(RulesSchema + RepositorySchema + UnifiedArtifactRulesSchema + PackageSchema + PackageWorkSchema + KittingWorkSchema); e != nil {
		t.Fatal(e)
	}
	root := t.TempDir()
	pack := func(parts map[string][]byte) []byte {
		t.Helper()
		var data bytes.Buffer
		writeTarParts(t, &data, parts)
		return data.Bytes()
	}
	write := func(name string, data []byte) {
		t.Helper()
		if e := os.WriteFile(filepath.Join(root, name), data, 0600); e != nil {
			t.Fatal(e)
		}
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.Exec(q, args...); e != nil {
			t.Fatal(e)
		}
	}
	targetHost := strings.TrimPrefix(registry, "http://")
	addItem := func(version, id string, fields object) {
		t.Helper()
		exec("INSERT INTO "+store.LegacyTablePrefix+"package_items(id,version_id,metadata,sequence_no) VALUES($1,$2,$3,1)", id, version, document(fields))
	}
	fetch := func(tag string) ([]byte, string, int) {
		t.Helper()
		req, e := http.NewRequest("GET", registry+"/v2/fixture/recovery/manifests/"+tag, nil)
		if e != nil {
			t.Fatal(e)
		}
		req.Header.Set("Accept", kittingOCIManifest)
		res, e := http.DefaultClient.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		b, e := io.ReadAll(res.Body)
		if e != nil {
			t.Fatal(e)
		}
		return b, res.Header.Get("Docker-Content-Digest"), res.StatusCode
	}
	opts := Options{VersionSourceDir: root, KittingRegistryURL: registry, KittingRegistryNamespace: "fixture"}
	mux := http.NewServeMux()
	Register(mux, db, nil, opts)
	upload := func(version, id string, want bool) {
		t.Helper()
		in := object{"versionId": version, "data": []object{{"id": id, "origpath": "unregistered.tar"}}}
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", ruleFoundation+"uploadImage", strings.NewReader(document(in)))
		mux.ServeHTTP(w, r)
		var reply object
		if e := json.Unmarshal(w.Body.Bytes(), &reply); e != nil || reply["code"] != "200" || reply["count"] != float64(1) {
			t.Fatal(reply, e)
		}
		if worked, e := ProcessPackageWork(t.Context(), db, opts); e != nil || !worked {
			t.Fatal(worked, e)
		}
		var state string
		if e := db.QueryRow("SELECT metadata->>'iscurrpackexist' FROM "+store.LegacyTablePrefix+"package_items WHERE id=$1", id).Scan(&state); e != nil || (state == "1") != want {
			t.Fatal(state, e)
		}
	}
	for _, v := range []string{"nobase", "withbase"} {
		exec("INSERT INTO legacy_deploy_project(id,name,version) VALUES($1,$1,'1')", v)
		exec(`INSERT INTO `+store.LegacyTablePrefix+`package_versions(id,metadata) VALUES($1,jsonb_build_object('projectId',$1::text,'operateType','revert','version','1'))`, v)
	}
	base := ociImageFixture(t)
	write("base.tar", base)
	parts := testImageParts(t, base)
	var index struct {
		Manifests []kittingBlob `json:"manifests"`
	}
	if e := json.Unmarshal(parts["index.json"], &index); e != nil {
		t.Fatal(e)
	}
	blobName := func(d string) string { return "blobs/sha256/" + strings.TrimPrefix(d, "sha256:") }
	var orig kittingOCIImage
	if e := json.Unmarshal(parts[blobName(index.Manifests[0].Digest)], &orig); e != nil {
		t.Fatal(e)
	}
	digest := func(b []byte) string { v := sha256.Sum256(b); return "sha256:" + hex.EncodeToString(v[:]) }
	insert := func(data []byte, media string) kittingBlob {
		d := digest(data)
		parts[blobName(d)] = data
		return kittingBlob{Digest: d, Size: int64(len(data)), MediaType: media}
	}
	var extra bytes.Buffer
	writeTarParts(t, &extra, map[string][]byte{"service.txt": []byte("verified application layer")})
	layer := insert(extra.Bytes(), ociImageLayerTarType)
	var cfg object
	if e := json.Unmarshal(parts[blobName(orig.Config.Digest)], &cfg); e != nil {
		t.Fatal(e)
	}
	diffs := asObject(cfg["rootfs"])["diff_ids"].([]any)
	asObject(cfg["rootfs"])["diff_ids"] = append(diffs, layer.Digest)
	targetCfg := insert([]byte(document(cfg)), ociImageConfigType)
	manifest, e := json.MarshalIndent(object{"schemaVersion": 2, "mediaType": kittingOCIManifest, "config": targetCfg, "layers": []kittingBlob{orig.Layers[0], layer}, "annotations": object{"org.opencontainers.image.title": "original signed subject"}}, "", "  ")
	if e != nil {
		t.Fatal(e)
	}
	entry := insert(manifest, kittingOCIManifest)
	parts["index.json"] = []byte(document(object{"schemaVersion": 2, "manifests": []object{
		{"mediaType": kittingOCIManifest, "digest": "sha256:" + strings.Repeat("1", 64), "size": 42, "platform": object{"os": "linux", "architecture": "arm64"}},
		{"mediaType": entry.MediaType, "digest": entry.Digest, "size": entry.Size, "platform": object{"os": "linux", "architecture": "amd64"}}}}))
	missingPath := blobName(orig.Layers[0].Digest)
	delete(parts, missingPath)
	write("partial.tar", pack(parts))
	target := func(version, id, file string) {
		addItem(version, id, object{"type": "docker-image", "requiresRestore": "1", "packcate": "x86 image", "origpath": file, "currpath": targetHost + "/fixture/recovery:" + id, "iscurrpackexist": "-1"})
	}
	target("nobase", "missing", "partial.tar")
	target("withbase", "restored", "partial.tar")
	addItem("withbase", "authorized-base", object{"type": "base-image", "restoreRole": "base-image", "origpath": "base.tar"})
	upload("nobase", "missing", false)
	if _, _, code := fetch("missing"); code != 404 {
		t.Fatal("published without registered base", code)
	}
	upload("withbase", "restored", true)
	got, identifier, code := fetch("restored")
	if code != 200 || identifier != entry.Digest || !bytes.Equal(got, manifest) {
		t.Fatal("restored manifest differed", code, identifier)
	}
	for _, blob := range []kittingBlob{orig.Layers[0], layer, targetCfg} {
		res, e := http.Get(registry + "/v2/fixture/recovery/blobs/" + blob.Digest)
		if e != nil {
			t.Fatal(e)
		}
		content, e := io.ReadAll(res.Body)
		res.Body.Close()
		if e != nil || res.StatusCode != 200 || int64(len(content)) != blob.Size || digest(content) != blob.Digest {
			t.Fatal("wrong published blob", blob.Digest, e)
		}
	}
	parts[missingPath] = []byte("corrupt existing content")
	write("corrupt.tar", pack(parts))
	target("withbase", "corrupt", "corrupt.tar")
	upload("withbase", "corrupt", false)
	if _, _, code := fetch("corrupt"); code != 404 {
		t.Fatal("substituted for a corrupt supplied layer")
	}

	docker := dockerImageFixture(t)
	write("docker-base.tar", docker)
	dockerParts := testImageParts(t, docker)
	var dManifest []struct {
		Config string
		Layers []string
	}
	if e = json.Unmarshal(dockerParts["manifest.json"], &dManifest); e != nil {
		t.Fatal(e)
	}
	delete(dockerParts, dManifest[0].Layers[0])
	write("docker-partial.tar", pack(dockerParts))
	addItem("withbase", "runtime-base", object{"type": "base-image", "restoreRole": "base-image", "origpath": "docker-base.tar"})
	target("withbase", "docker", "docker-partial.tar")
	upload("withbase", "docker", true)
	got, _, code = fetch("docker")
	var published kittingOCIImage
	if code != 200 || json.Unmarshal(got, &published) != nil || len(published.Layers) != 1 || published.Config.Digest != digest(dockerParts[dManifest[0].Config]) {
		t.Fatal("Docker config did not survive restore")
	}
}

func TestKittingEmptyRootFSRequiresExplicitLayerArrays(t *testing.T) {
	manifest := []byte(`[{"Config":"cfg.json","Layers":[]}]`)
	for _, tt := range []struct {
		root string
		ok   bool
	}{
		{`{"type":"layers","diff_ids":[]}`, true},
		{`{"type":"unknown","diff_ids":[]}`, false},
		{`{"type":"layers"}`, false},
	} {
		var archive bytes.Buffer
		writeTarParts(t, &archive, map[string][]byte{
			"manifest.json": manifest,
			"cfg.json":      []byte(`{"os":"linux","architecture":"amd64","rootfs":` + tt.root + `}`),
		})
		remaining := maxImageArchiveBytes
		image, err := stageDockerArchive(t.Context(), &archive, t.TempDir(), "amd64", &remaining, nil)
		if (err == nil) != tt.ok || err == nil && (image.Config.Digest == "" || image.Layers == nil || len(image.Layers) != 0) {
			t.Fatal(tt.root, err)
		}
	}
}
