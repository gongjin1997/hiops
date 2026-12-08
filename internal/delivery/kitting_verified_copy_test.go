package delivery

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/objectstore"
	"hiops/internal/store"
)

func TestKittingVerifiedTargetAfterDisconnectAndParallelClaims(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(RulesSchema + RepositorySchema + PackageSchema + PackageWorkSchema + KittingWorkSchema + PreparationSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO legacy_deploy_project(id,name,version) VALUES('verified-project','施工','1.2.3.4')`); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	source := filepath.Join(root, "1.2.3.4", "suite")
	if err := os.MkdirAll(source, 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"package.json": `{"name":"suite","version":"1.2.3.4","artifactory":[{"type":"file","path":"/existed"},{"type":"file","path":"/conflict"},{"type":"file","path":"/raced"},{"type":"file","path":"/lost"}]}`,
		"existed":      "true-same", "conflict": "want-file", "raced": "latest-file", "lost": "accepted-before-disconnect",
	} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	stored := make(map[string][]byte)
	puts := map[string]int{}
	lostWrites := false
	raced := false
	version := func(raw []byte) string { return fmt.Sprintf(`"%x"`, sha256.Sum256(raw)) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS fixture-access:") {
			t.Error("missing signed storage request")
			w.WriteHeader(401)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			raw, ok := stored[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("ETag", version(raw))
			_, _ = w.Write(raw)
		case http.MethodPut:
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				w.WriteHeader(400)
				return
			}
			if strings.HasSuffix(r.URL.Path, "/raced") && !raced {
				raced = true
				stored[r.URL.Path] = []byte("external-new")
			}
			old, exists := stored[r.URL.Path]
			if (exists && r.Header.Get("If-Match") != version(old)) || (!exists && r.Header.Get("If-None-Match") != "*") {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			puts[r.URL.Path]++
			stored[r.URL.Path] = raw
			if strings.HasSuffix(r.URL.Path, "/lost") && !lostWrites {
				lostWrites = true
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				_ = conn.Close()
				return
			}
			w.WriteHeader(200)
		default:
			w.WriteHeader(405)
		}
	}))
	defer server.Close()
	opts := Options{VersionSourceDir: root, Storage: objectstore.ObjectStore{
		Endpoint: server.URL, DefaultBucket: "target", AccessKey: "fixture-access", SecretKey: "fixture-key",
	}}
	mux := http.NewServeMux()
	Register(mux, db, nil, opts)
	call := func(op string) {
		t.Helper()
		input := `{"projectId":"verified-project","version":"1.2.3.4","jsonPath":"1.2.3.4/suite/package.json"}`
		req := httptest.NewRequest("POST", ruleModel+"manage/"+op, strings.NewReader(input))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		var out object
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out["code"] != "200" {
			t.Fatalf("%s = %s (%v)", op, w.Body, err)
		}
	}
	call("resolve")
	targets := map[string]string{}
	rows, err := db.Query(`SELECT metadata->>'origpath',metadata->>'currpath' FROM ` + store.LegacyTablePrefix + `package_items WHERE version_id='verified-project'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var source, target string
		if err := rows.Scan(&source, &target); err != nil {
			t.Fatal(err)
		}
		targets[filepath.Base(source)] = "/target/" + target
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	stored[targets["existed"]] = []byte("true-same")
	stored[targets["conflict"]] = []byte("different")
	stored[targets["raced"]] = []byte("before")
	mu.Unlock()
	call("push")
	assertStated := func(want map[string]string) {
		t.Helper()
		rows, err := db.Query(`SELECT metadata->>'origpath',metadata->>'iscurrpackexist' FROM ` + store.LegacyTablePrefix + `package_items WHERE version_id='verified-project'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var src, actual string
			if err := rows.Scan(&src, &actual); err != nil {
				t.Fatal(err)
			}
			if required := want[filepath.Base(src)]; required != actual {
				t.Fatalf("%s = %s want %s", filepath.Base(src), actual, required)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	drain := func() {
		t.Helper()
		var group sync.WaitGroup
		for range 4 {
			group.Go(func() {
				for {
					worked, err := ProcessPackageWork(t.Context(), db, opts)
					if err != nil {
						t.Error(err)
						return
					}
					if !worked {
						return
					}
				}
			})
		}
		group.Wait()
	}
	drain()
	assertStated(map[string]string{"package.json": "1", "existed": "1", "lost": "1", "conflict": "1", "raced": "0"})
	mu.Lock()
	if puts[targets["existed"]] != 0 || puts[targets["lost"]] != 1 || puts[targets["conflict"]] != 1 || puts[targets["raced"]] != 0 ||
		string(stored[targets["raced"]]) != "external-new" || string(stored[targets["conflict"]]) != "want-file" ||
		!bytes.Equal(stored[targets["lost"]], []byte("accepted-before-disconnect")) {
		t.Error("reconciliation wrote the wrong objects", puts)
	}
	mu.Unlock()
	call("retry")
	drain()
	assertStated(map[string]string{"package.json": "1", "existed": "1", "lost": "1", "conflict": "1", "raced": "1"})
	if err := os.WriteFile(filepath.Join(source, "existed"), []byte("new-authorized"), 0600); err != nil {
		t.Fatal(err)
	}
	call("push")
	drain()
	mu.Lock()
	defer mu.Unlock()
	if puts[targets["lost"]] != 1 || puts[targets["conflict"]] != 1 || puts[targets["raced"]] != 1 ||
		puts[targets["existed"]] != 1 || string(stored[targets["existed"]]) != "new-authorized" {
		t.Fatal("retry wrote an already confirmed target", puts)
	}
}

func TestKittingMountReplacesKnownVersionAndRechecksConcurrentChange(t *testing.T) {
	directory, source := t.TempDir(), t.TempDir()
	const key = "deep/包.bin"
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(source, "pack"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("actual")
	work := packageJob{sourceDir: source, src: "pack", dst: key, kind: "copy", stores: packageStores{targetDir: directory}}
	if ok, note := work.execute(t.Context()); !ok {
		t.Fatal(note)
	}
	if ok, note := work.execute(t.Context()); !ok {
		t.Fatal(note)
	}
	write("second")
	if ok, note := work.execute(t.Context()); !ok {
		t.Fatal("original kit mount replacement rejected", note)
	}
	filename := filepath.Join(directory, filepath.FromSlash(key))
	actual, err := os.ReadFile(filename)
	if err != nil || string(actual) != "second" {
		t.Fatal("authorized replacement did not write the source bytes", err)
	}
	expected := []byte("desired")
	err = work.publishVerifiedArtifact(t.Context(), key, int64(len(expected)), sha256.Sum256(expected), func() (io.ReadCloser, error) {
		if err := os.WriteFile(filename, []byte("changed during stage"), 0600); err != nil {
			return nil, err
		}
		return io.NopCloser(bytes.NewReader(expected)), nil
	})
	if err == nil || !strings.Contains(err.Error(), "变更") {
		t.Fatal("concurrent change was not detected by recheck", err)
	}
	actual, err = os.ReadFile(filename)
	if err != nil || string(actual) != "changed during stage" {
		t.Fatal("concurrently changed target did not survive", err)
	}
}

func TestKittingRegistryReconcilesLostReceipt(t *testing.T) {
	address := os.Getenv("HIOPS_TEST_OCI_REGISTRY")
	if address == "" {
		t.Skip("set HIOPS_TEST_OCI_REGISTRY")
	}
	target, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	var blobDropped, manifestDropped atomic.Bool
	proxy.ModifyResponse = func(res *http.Response) error {
		if raw := res.Header.Get("Location"); raw != "" {
			target, err := url.Parse(raw)
			if err != nil {
				return err
			}
			target.Scheme, target.Host = "", ""
			res.Header.Set("Location", target.String())
		}
		if res.Request.Method == "PUT" && res.StatusCode == http.StatusCreated {
			path := res.Request.URL.Path
			if strings.Contains(path, "/blobs/uploads/") && blobDropped.CompareAndSwap(false, true) ||
				strings.Contains(path, "/manifests/") && manifestDropped.CompareAndSwap(false, true) {
				return io.ErrUnexpectedEOF
			}
		}
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	repo := "copy-fixture-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	registry, err := openKittingImageRegistry(server.URL, "local", strings.TrimPrefix(server.URL, "http://")+"/local/"+repo+":verified", "")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	remaining := int64(1 << 25)
	data := dockerImageFixture(t)
	img, err := stageDockerArchive(t.Context(), bytes.NewReader(data), dir, "", &remaining, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.publish(context.Background(), img); err != nil {
		t.Fatal(err)
	}
	if !blobDropped.Load() || !manifestDropped.Load() {
		t.Fatal("did not actually disconnect after confirmed provider writes")
	}
	if err := registry.publish(context.Background(), img); err != nil {
		t.Fatal(err)
	}
}

func TestKittingHEAMClaimsBaseBeforeBusinessImage(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(RulesSchema + RepositorySchema + PackageSchema + PackageWorkSchema + KittingWorkSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ` + store.LegacyTablePrefix + `package_versions(id,metadata) VALUES('heam-order','{}');
 INSERT INTO ` + store.LegacyTablePrefix + `package_items(id,version_id,sequence_no,metadata) VALUES
 ('business','heam-order',1,'{"type":"docker-image","heam":"1"}'),('base','heam-order',2,'{"type":"baseimage","heam":"1"}');
 INSERT INTO ` + store.LegacyTablePrefix + `package_work(item,field,kind,source_path,target_path,created) VALUES
 ('business','iscurrpackexist','image','business.tar','tag',clock_timestamp()-interval '1 minute'),
 ('base','iscurrpackexist','image','base.tar','tag',clock_timestamp());`); err != nil {
		t.Fatal(err)
	}
	j, err := claimPackageWork(t.Context(), db, Options{})
	if err != nil || j.item != "base" {
		t.Fatal("business image got the lease before the queued base", j.item, err)
	}
	if premature, err := claimPackageWork(t.Context(), db, Options{}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("business image got the lease before the running base completed", premature.item, err)
	}
	if _, err := db.Exec("DELETE FROM " + store.LegacyTablePrefix + "package_work WHERE item='base'"); err != nil {
		t.Fatal(err)
	}
	j, err = claimPackageWork(t.Context(), db, Options{})
	if err != nil || j.item != "business" {
		t.Fatal("business image did not proceed after base receipt", j.item, err)
	}
}

func TestKittingZIPValidatesEveryEntryBeforePublishing(t *testing.T) {
	directory, source := t.TempDir(), t.TempDir()
	var payload bytes.Buffer
	archive := zip.NewWriter(&payload)
	for _, name := range []string{"safe", "faulty"} {
		writer, err := archive.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(writer, "content-"+name); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	raw := bytes.Replace(payload.Bytes(), []byte("content-faulty"), []byte("broken--faulty"), 1)
	if bytes.Equal(raw, payload.Bytes()) {
		t.Fatal("ZIP fixture did not corrupt the later entry")
	}
	if err := os.WriteFile(filepath.Join(source, "pack.zip"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	work := packageJob{sourceDir: source, src: "pack.zip", dst: "unpacked", kind: "extract", stores: packageStores{targetDir: directory}}
	if ok, message := work.execute(t.Context()); ok || !strings.Contains(message, "校验") {
		t.Fatal("corrupted archive received a positive receipt", message)
	}
	if _, err := os.Stat(filepath.Join(directory, "unpacked", "safe")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the earlier entry was published before the later CRC proved valid")
	}
}

func TestKittingMovePreservesDeclaredArchiveStrategy(t *testing.T) {
	row := object{"type": "file", "origpath": "source.zip", "currpath": "target.zip", "iszippack": "1", "schematar": "NZ", "packcate": "registered"}
	kind, _, to, _, eligible := kittingMoveItem(row, "push")
	if !eligible || kind != "copy" || to != "target.zip" {
		t.Fatal(kind, to, eligible)
	}
	row["schematar"] = "UZ"
	kind, _, to, _, eligible = kittingMoveItem(row, "push")
	if !eligible || kind != "extract" || to != "target" {
		t.Fatal(kind, to, eligible)
	}
}

func TestKittingLegacyStoreConditionFallbackChecksTarget(t *testing.T) {
	var conditional, ordinary atomic.Int32
	var mu sync.Mutex
	data := []byte("previous")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(data)))
			_, _ = w.Write(data)
		case http.MethodPut:
			if r.Header.Get("If-Match") != "" {
				conditional.Add(1)
				w.WriteHeader(http.StatusNotImplemented)
				_, _ = io.WriteString(w, "<Error><Code>NotImplemented</Code></Error>")
				return
			}
			ordinary.Add(1)
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			data = raw
			w.WriteHeader(200)
		default:
			w.WriteHeader(405)
		}
	}))
	defer server.Close()
	job := packageJob{stores: packageStores{to: "target", target: objectstore.ObjectStore{
		Endpoint: server.URL, DefaultBucket: "target", AccessKey: "fixture", SecretKey: "fixture",
	}}}
	content := []byte("accepted")
	open := func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(content)), nil }
	for range 2 {
		if err := job.publishVerifiedArtifact(t.Context(), "object", int64(len(content)), sha256.Sum256(content), open); err != nil {
			t.Fatal(err)
		}
	}
	if conditional.Load() != 1 || ordinary.Load() != 1 {
		t.Fatal("condition fallback or same bytes replay changed write count", conditional.Load(), ordinary.Load())
	}
}
