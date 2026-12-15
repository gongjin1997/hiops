package sqlfiles_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/deploy/api/sqlfiles"
	"hiops/internal/deploy/contract"
	"hiops/internal/testkit/sampleproduct"
)

const kitID = "fixture-v1"
const kitPath = "db/upgrade.sql"
const kitRoute = "/sql-files/kitting-check"

func digest(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

func versionFile(t *testing.T, h *sampleproduct.ClusterHarness, id, rel, kind, value string) {
	t.Helper()
	execFixture(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256) VALUES($1,'registered',$1,$2) ON CONFLICT(id) DO NOTHING`, id, digest("manifest"))
	execFixture(t, h.DB, `INSERT INTO delivery_version_files(id,version_id,service_name,kind,rel_path,sha256,content)
 VALUES($1||':'||$2||':'||$3,$1,$2,$3,$2,$4,$5)
 ON CONFLICT(id) DO UPDATE SET sha256=excluded.sha256,content=excluded.content`, id, rel, kind, digest(value), value)
}
func kitRoot(t *testing.T, h *sampleproduct.ClusterHarness) string {
	t.Helper()
	db, app, opt, err := h.Server.EnvironmentService().OpenScopedDelivery(t.Context(), h.EnvID)
	if err != nil || db != h.EnvDB() || app != h.EnvServer().LegacyAppID() || opt.VersionSourceDir == "" {
		t.Fatal("missing fixture mount")
	}
	return opt.VersionSourceDir
}
func mount(t *testing.T, root, rel, value string) string {
	t.Helper()
	if root == "" || !filepath.IsLocal(rel) {
		t.Fatal("invalid fixture path")
	}
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}
func inline(t *testing.T, h *sampleproduct.ClusterHarness, rel, value string) {
	t.Helper()
	tx, err := h.EnvDB().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = contract.SaveTemplateAttachment(t.Context(), tx, h.EnvServer().LegacyAppID(), rel, "fixture.sql", []byte(value), "fixture"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func kitURL(h *sampleproduct.ClusterHarness, id, rel, sha string) string {
	return base(h) + kitRoute + "?versionId=" + url.QueryEscape(id) + "&relPath=" + url.QueryEscape(rel) + "&sha256=" + url.QueryEscape(sha)
}
func checkKit(t *testing.T, h *sampleproduct.ClusterHarness, endpoint string, status int) []byte {
	t.Helper()
	resp := h.DoRaw("GET", endpoint, nil, nil)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != status {
		t.Fatalf("check status %d want %d", resp.StatusCode, status)
	}
	if status == 200 && !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
		t.Fatal("cache enabled")
	}
	for _, bad := range []string{"fixture only", "secret-marker", "/tmp/", "/dev/shm/", "software_artifacts", "delivery_version_files", "storage_location", "sourceDir", "accessKey", "password", "secretKey", "metadata"} {
		if bytes.Contains(data, []byte(bad)) {
			t.Fatal("unexpected internal data")
		}
	}
	return data
}
func verifyKit(t *testing.T, h *sampleproduct.ClusterHarness, id, rel, value string) {
	t.Helper()
	endpoint := kitURL(h, id, rel, digest(value))
	raw := checkKit(t, h, endpoint, 200)
	var got sqlfiles.KittingSQLFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&got) != nil || got.VersionID != id || got.RelPath != rel || got.SHA256 != digest(value) || got.SizeBytes != int64(len(value)) {
		t.Fatal("wrong selection")
	}
}

func TestKittingSQLOrderPostgres(t *testing.T) {
	f := newFixture(t, "mount")
	h := f.member
	before := state(t, h)
	root := kitRoot(t, h)
	const other = "db/测试 100%_+1.SQL"
	versionFile(t, h, kitID, other, "sql", sampleBody)
	mount(t, root, other, sampleBody)
	verifyKit(t, h, kitID, other, sampleBody)
	versionFile(t, h, kitID, "/"+kitPath, "sql", sampleBody)
	endpoint := kitURL(h, kitID, kitPath, digest(sampleBody))
	checkKit(t, h, endpoint, 409)
	mount(t, root, kitPath, sampleBody)
	verifyKit(t, h, kitID, kitPath, sampleBody)
	mount(t, root, kitPath, "-- changed")
	checkKit(t, h, endpoint, 409)
	inline(t, h, kitPath, sampleBody)
	verifyKit(t, h, kitID, kitPath, sampleBody)
	// A bad same-key attachment cannot fall through to a good mount.
	mount(t, root, kitPath, sampleBody)
	inline(t, h, kitPath, "-- shadow")
	checkKit(t, h, endpoint, 409)
	inline(t, h, kitPath, sampleBody)
	for _, change := range []string{"project_id='other'", "app_id='other'", "size_bytes=17", "digest=repeat('0',64)"} {
		execFixture(t, h.EnvDB(), "UPDATE software_artifacts SET "+change+" WHERE id=$1", kitPath)
		checkKit(t, h, endpoint, 409)
		inline(t, h, kitPath, sampleBody)
	}
	// Empty bodies resolve only via the attachment's own confined path.
	local := mount(t, root, "attached/source.sql", sampleBody)
	mount(t, root, kitPath, "-- different")
	point := func(p string) {
		execFixture(t, h.EnvDB(), `UPDATE software_artifacts SET body=NULL,metadata=jsonb_build_object('filePath',$2::text) WHERE id=$1`, kitPath, p)
	}
	point(local)
	verifyKit(t, h, kitID, kitPath, sampleBody)
	mount(t, root, kitPath, sampleBody)
	for _, p := range []string{"", filepath.Join(root, "missing.sql"), mount(t, t.TempDir(), "secret-marker.sql", sampleBody)} {
		point(p)
		checkKit(t, h, endpoint, 409)
	}
	if before != state(t, h) {
		t.Fatal("verification changed template state")
	}
	t.Log("evidence same-app body and confined attachment path precede mount, changed bytes, inconsistent ownership, size, digest, missing and outside targets refused without fallback")
}

func TestKittingSQLSizePostgres(t *testing.T) {
	f := newFixture(t, "mount")
	h := f.member
	root := kitRoot(t, h)
	endpoint := kitURL(h, kitID, kitPath, digest(sampleBody))
	versionFile(t, h, kitID, kitPath, "sql", sampleBody)
	link := filepath.Join(root, kitPath)
	if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mount(t, t.TempDir(), "secret-marker.sql", sampleBody), link); err != nil {
		t.Fatal(err)
	}
	checkKit(t, h, endpoint, 409)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	exact := strings.Repeat("x", 4<<20)
	versionFile(t, h, kitID, kitPath, "sql", exact)
	mount(t, root, kitPath, exact)
	verifyKit(t, h, kitID, kitPath, exact)
	for _, v := range []string{exact + "x", "", "bad\x00text", "\xff"} {
		execFixture(t, h.DB, `UPDATE delivery_version_files SET sha256=$1 WHERE version_id=$2`, digest(v), kitID)
		mount(t, root, kitPath, v)
		checkKit(t, h, kitURL(h, kitID, kitPath, digest(v)), 409)
	}
	versionFile(t, h, kitID, kitPath, "sql", exact)
	inline(t, h, kitPath, exact)
	verifyKit(t, h, kitID, kitPath, exact)
	inline(t, h, kitPath, exact+"x")
	versionFile(t, h, kitID, kitPath, "sql", exact+"x")
	checkKit(t, h, kitURL(h, kitID, kitPath, digest(exact+"x")), 409)
	t.Log("evidence outside symlink refused, exact 4 MiB accepted on mount and inline, oversize empty and malformed content refused")
}
func TestKittingSQLRegistrationPostgres(t *testing.T) {
	f := newFixture(t, "native")
	h := f.member
	file(t, h, kitPath, sampleBody)
	inline(t, h, kitPath, sampleBody)
	endpoint := kitURL(h, kitID, kitPath, digest(sampleBody))
	checkKit(t, h, endpoint, 404)
	versionFile(t, h, kitID, kitPath, "container_manifest", sampleBody)
	checkKit(t, h, endpoint, 404)
	versionFile(t, h, kitID, "/"+kitPath, "sql_rollback", sampleBody)
	verifyKit(t, h, kitID, kitPath, sampleBody)
	versionFile(t, h, kitID, kitPath, "sql", "-- collision")
	checkKit(t, h, endpoint, 409)
	versionFile(t, h, kitID, kitPath, "sql", sampleBody)
	execFixture(t, h.DB, `INSERT INTO delivery_version_scripts(id,version_id,script_name,script_path,sha256) VALUES('s',$1,'s',$2,'')`, kitID, kitPath)
	checkKit(t, h, endpoint, 409)
	execFixture(t, h.DB, `UPDATE delivery_version_scripts SET sha256=$1 WHERE id='s'`, strings.ToUpper(digest(sampleBody)))
	execFixture(t, h.DB, `INSERT INTO delivery_version_artifacts(id,version_id,artifact_id,rel_path,sha256) VALUES('a',$1,'a',$2,$3)`, kitID, "/"+kitPath, digest(sampleBody))
	verifyKit(t, h, kitID, kitPath, sampleBody)
	for _, size := range []int{0, 14, 4194305} {
		execFixture(t, h.DB, `UPDATE delivery_version_artifacts SET transferred=true,size_bytes=$1 WHERE id='a'`, size)
		checkKit(t, h, endpoint, 409)
	}
	execFixture(t, h.DB, `UPDATE delivery_version_artifacts SET size_bytes=16 WHERE id='a'`)
	verifyKit(t, h, kitID, kitPath, sampleBody)
	execFixture(t, h.EnvDB(), `DELETE FROM software_artifacts WHERE id=$1`, kitPath)
	checkKit(t, h, endpoint, 409)
	t.Log("evidence exact SQL registration required, rollback accepted, sibling script/artifact conflicts and size drift refused, native object or library copy alone never proves a kit")
}
