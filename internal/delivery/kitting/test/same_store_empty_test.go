package kitting_test

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/kitting"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

func TestSameStoreCopyEmptyListing(t *testing.T) {
	const credentialKey = "1313131313131313131313131313131313131313131313131313131313131313"
	const resumeDSN = "HIOPS_TEST_EMPTY_STORAGE_RESUME_DSN"
	opts := wire.Options{CredentialKey: credentialKey}
	ctx := t.Context()
	if dsn := os.Getenv(resumeDSN); dsn != "" {
		db, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal("could not open isolated replay database")
		}
		defer db.Close()
		if ran, err := kitting.ProcessPackageWork(ctx, db, opts); err != nil || !ran {
			t.Fatalf("restarted worker ran=%t: %v", ran, err)
		}
		return
	}
	db := isolatedDB(t)
	if _, err := db.Exec(artifact.RulesSchema + artifact.RepositorySchema + artifact.UnifiedArtifactRulesSchema + artifact.PackageSchema + kitting.PackageWorkSchema + kitting.KittingWorkSchema); err != nil {
		t.Fatal(err)
	}
	var put, unexpected atomic.Int32
	var late atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			put.Add(1)
			http.Error(w, "unexpected write", 500)
			return
		}
		prefix := r.URL.Query().Get("prefix")
		if r.Method != http.MethodGet || r.URL.Path != "/origin/" ||
			r.URL.Query().Get("list-type") != "2" || r.URL.Query().Get("delimiter") != "" {
			unexpected.Add(1)
			http.Error(w, "unexpected request", 500)
			return
		}
		var body string
		switch prefix {
		case "empty/":
			if late.Load() {
				unexpected.Add(1)
				body = "<IsTruncated>false</IsTruncated><Contents><Key>empty/late.txt</Key></Contents>"
			} else {
				body = "<IsTruncated>false</IsTruncated>"
			}
		case "marker/":
			body = "<IsTruncated>false</IsTruncated><Contents><Key>marker/</Key></Contents>"
		case "truncated/":
			if r.URL.Query().Get("continuation-token") == "" {
				body = "<IsTruncated>true</IsTruncated><NextContinuationToken>opaque</NextContinuationToken><Contents><Key>truncated/early.txt</Key></Contents>"
			} else {
				body = "<IsTruncated>true</IsTruncated>"
			}
		case "broken/":
			http.Error(w, "list failed", 503)
			return
		case "malformed/":
			_, _ = io.WriteString(w, "<ListBucketResult><IsTruncated>false</IsTruncated>")
			return
		default:
			unexpected.Add(1)
			http.Error(w, "unknown prefix", 500)
			return
		}
		_, _ = io.WriteString(w, "<ListBucketResult>"+body+"</ListBucketResult>")
	}))
	defer server.Close()
	access, err := keyring.SealCredential(credentialKey, "fixture/accessKeyId", "fixture-id")
	if err != nil {
		t.Fatal(err)
	}
	secret, err := keyring.SealCredential(credentialKey, "fixture/secretAccesskey", "fixture-secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO ops_obsconfig_t(id,name,host,access_keyid,secret_accesskey,cache_path,created_by) VALUES('fixture','fixture',$1,$2,$3,'','fixture')", server.URL, access, secret); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO ops_project_category_t(projectcode,name,source_bucket,target_bucket," + store.LegacyColSourceStore + "," + store.LegacyColTargetStore + ") VALUES('fixture','fixture','origin','target','fixture','fixture')"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerKittingMux(mux, db, nil, opts)
	queue := func(id string) {
		t.Helper()
		if _, err := db.Exec("INSERT INTO "+store.LegacyTablePrefix+"package_versions(id,metadata) VALUES($1,'{\"projectcode\":\"fixture\",\"operateType\":\"nuzip\"}')", id); err != nil {
			t.Fatal(err)
		}
		row := wire.Object{"type": "package", "origpath": id + "/", "currpath": id + "/", "iszippack": "1", "isorigpackexist": "1"}
		if _, err := db.Exec("INSERT INTO "+store.LegacyTablePrefix+"package_items(id,version_id,metadata,sequence_no) VALUES($1,$1,$2,1)", id, wire.Document(row)); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", wire.RuleFoundationPrefix+"autoMove", strings.NewReader(wire.Document(wire.Object{"id": id})))
		req.Header.Set("userid", "fixture")
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, req)
		var body wire.Object
		if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &body) != nil || body["code"] != "200" {
			t.Fatalf("accepting %s: %s", id, response.Body.Bytes())
		}
	}
	status := func(id, want string) {
		t.Helper()
		var got, source string
		if err := db.QueryRow("SELECT metadata->>'iscurrpackexist',metadata->>'isorigpackexist' FROM "+store.LegacyTablePrefix+"package_items WHERE id=$1", id).Scan(&got, &source); err != nil || got != want || source != "1" {
			t.Fatalf("%s receipt %q source %q, want %q and source 1: %v", id, got, source, want, err)
		}
	}
	queue("empty")
	claimed, err := kitting.ClaimPackageWork(ctx, db, opts)
	if err != nil || !claimed.IsSameStore() || claimed.SetupErr() != nil {
		t.Fatalf("claim empty prefix: %v", err)
	}
	if err := claimed.ExecuteSameStoreCopy(ctx, db); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := db.QueryRow("SELECT metadata#>>'{" + httpx.LegacySameStoreCurrentField + ",files}' FROM " + store.LegacyTablePrefix + "package_items WHERE id='empty'").Scan(&stored); err != nil || stored != "[]" {
		t.Fatalf("complete empty prefix checkpoint %q: %v", stored, err)
	}
	status("empty", "2")
	// The first worker has finished enumeration and exited before committing
	// its status. The restart should observe the empty plan, not the late key.
	late.Store(true)
	if _, err := db.Exec("UPDATE " + store.LegacyTablePrefix + "package_work SET expires=clock_timestamp()-interval '1 second' WHERE item='empty'"); err != nil {
		t.Fatal(err)
	}
	var schema string
	if err := db.QueryRow("SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	dsn, err := url.Parse(os.Getenv("HIOPS_TEST_DATABASE_URL"))
	if err != nil || dsn.Scheme != "postgres" && dsn.Scheme != "postgresql" {
		t.Fatal("fixture requires a PostgreSQL test URL")
	}
	values := dsn.Query()
	values.Set("search_path", schema)
	dsn.RawQuery = values.Encode()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	resume := exec.CommandContext(ctx, binary, "-test.run", "^TestSameStoreCopyEmptyListing$")
	resume.Env = append(os.Environ(), resumeDSN+"="+dsn.String())
	if output, err := resume.CombinedOutput(); err != nil {
		t.Fatalf("restart: %v %s", err, output)
	}
	status("empty", "1")
	for _, tc := range []struct{ id, want string }{
		{"marker", "1"}, {"truncated", "0"}, {"broken", "0"}, {"malformed", "0"},
	} {
		queue(tc.id)
		if ran, err := kitting.ProcessPackageWork(ctx, db, opts); err != nil || !ran {
			t.Fatalf("process %s ran=%t: %v", tc.id, ran, err)
		}
		status(tc.id, tc.want)
	}
	if put.Load() != 0 || unexpected.Load() != 0 {
		t.Fatalf("copy used %d PUTs and %d unexpected requests", put.Load(), unexpected.Load())
	}
}
