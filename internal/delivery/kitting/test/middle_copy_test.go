package kitting_test

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/kitting"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	hiopsstore "hiops/internal/store"
)

func TestFoundationAutoMoveMiddleImageReceipt(t *testing.T) {
	const credentialKey = "1313131313131313131313131313131313131313131313131313131313131313"
	const resumeDSN = "HIOPS_TEST_MIDDLE_IMAGE_RESUME_DSN"
	if dsn := os.Getenv(resumeDSN); dsn != "" {
		db, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal("resume database connection failed")
		}
		defer db.Close()
		if worked, err := kitting.ProcessPackageWork(t.Context(), db, wire.Options{CredentialKey: credentialKey}); !worked || err != nil {
			t.Fatalf("restarted worker made no progress: %v", err)
		}
		return
	}
	db := isolatedDB(t)
	if _, err := db.Exec(artifact.RulesSchema + artifact.RepositorySchema + artifact.UnifiedArtifactRulesSchema + artifact.PackageSchema + kitting.PackageWorkSchema + kitting.KittingWorkSchema); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	const (
		src = "releases/版本 +/container.tar"
		dst = "middle/原样 +%/container.tar"
		tag = "middle-image-receipt"
	)
	content := dockerImageFixture(t)
	getPath := "/source-bucket/" + src
	putPath := "/target-bucket/" + dst
	type transferState struct {
		sync.Mutex
		input, output []byte
		sends, reads  int
		mode          string
		unconfirmed   bool
	}
	state := &transferState{input: content, output: []byte("replace previous object"), mode: "commit-disconnect"}
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != getPath ||
			!strings.HasPrefix(r.Header.Get("Authorization"), "AWS source-access:") {
			t.Error("source received an unexpected path, method or identity")
			w.WriteHeader(403)
			return
		}
		state.Lock()
		defer state.Unlock()
		state.reads++
		if state.input == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(state.input)))
		w.Write(state.input)
	}))
	defer source.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != putPath || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS target-access:") {
			t.Error("target received an unexpected path or identity")
			w.WriteHeader(403)
			return
		}
		state.Lock()
		defer state.Unlock()
		switch r.Method {
		case http.MethodGet:
			if state.unconfirmed {
				w.WriteHeader(503)
			} else if state.output == nil {
				http.NotFound(w, r)
			} else {
				w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(state.output)))
				w.Write(state.output)
			}
		case http.MethodPut:
			if state.output != nil && r.Header.Get("If-Match") != fmt.Sprintf(`"%x"`, sha256.Sum256(state.output)) ||
				state.output == nil && r.Header.Get("If-None-Match") != "*" {
				t.Error("missing exact target replacement condition")
				w.WriteHeader(412)
				return
			}
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("target payload: %v", err)
				w.WriteHeader(400)
				return
			}
			state.sends++
			switch state.mode {
			case "commit-disconnect", "no-commit-disconnect":
				if state.mode == "commit-disconnect" {
					state.output = data
				}
				state.unconfirmed = true
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				conn.Close()
			case "reject":
				w.WriteHeader(403)
			default:
				state.output = data
				w.WriteHeader(200)
			}
		default:
			t.Error("unexpected target method")
			w.WriteHeader(405)
		}
	}))
	defer target.Close()

	registry := os.Getenv("HIOPS_TEST_OCI_REGISTRY")
	registryRef := "invalid-registry-reference"
	if registry != "" {
		parsed, err := url.Parse(registry)
		if err != nil || parsed.Hostname() != "127.0.0.1" {
			t.Fatal("fixture registry must be loopback")
		}
		registryRef = parsed.Host + "/fixture/application:" + tag
	}
	opts := wire.Options{CredentialKey: credentialKey, KittingRegistryURL: registry, KittingRegistryNamespace: "fixture"}
	for _, store := range []struct{ id, endpoint string }{{"source", source.URL}, {"target", target.URL}, {"spare", source.URL}} {
		access, err := keyring.SealCredential(opts.CredentialKey, store.id+"/accessKeyId", store.id+"-access")
		if err != nil {
			t.Fatal(err)
		}
		secret, err := keyring.SealCredential(opts.CredentialKey, store.id+"/secretAccesskey", "fixture-secret-"+store.id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO ops_obsconfig_t(id,name,host,access_keyid,secret_accesskey,cache_path,created_by)
 VALUES($1,$1,$2,$3,$4,'','fixture')`, store.id, store.endpoint, access, secret); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO ops_project_category_t(projectcode,name,source_bucket,target_bucket,` + hiopsstore.LegacyColSourceStore + `,` + hiopsstore.LegacyColTargetStore + `)
 VALUES('kit','Classic Images','source-bucket','target-bucket','source','target');
 INSERT INTO ` + hiopsstore.LegacyTablePrefix + `package_versions(id,metadata) VALUES('kit-v1','{"projectcode":"kit","kittingKind":"classic","operateType":"nuzip"}'),
 ('kit-revert','{"projectcode":"kit","kittingKind":"classic","operateType":"revert"}');`); err != nil {
		t.Fatal(err)
	}
	item := wire.Object{"type": "docker-image", "origpath": src, "currpath": registryRef, "mediumpath": dst,
		"packcate": "K8S AMD Image", "iscurrpackexist": "-1", "isorigpackexist": "-1", "ismidpackexist": "-1"}
	if _, err := db.Exec(`INSERT INTO `+hiopsstore.LegacyTablePrefix+`package_items(id,version_id,metadata,sequence_no)
 VALUES('full','kit-v1',$1,1),('slim','kit-revert',$1,1)`, wire.Document(item)); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	registerKittingMux(mux, db, nil, opts)
	post := func(operation string, input wire.Object, code string) wire.Object {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, wire.RuleFoundationPrefix+operation, strings.NewReader(wire.Document(input))))
		var out wire.Object
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out["code"] != code {
			t.Fatalf("%s: status %d business %v", operation, w.Code, out)
		}
		return out
	}
	row := func() wire.Object {
		t.Helper()
		response := post("items-query", wire.Object{"projectid": "kit-v1"}, "200")
		rows, ok := response["data"].([]any)
		if !ok || len(rows) != 1 {
			t.Fatal("expected one image item")
		}
		row := wire.AsObject(rows[0])
		if _, ok := row["_middleImageCopy"]; ok || row["mediumpath"] != dst {
			t.Fatal("internal receipt data leaked or the middle key changed")
		}
		return row
	}
	check := func(mid, current string, writes int, targetData []byte) {
		t.Helper()
		item := row()
		state.Lock()
		defer state.Unlock()
		if item["ismidpackexist"] != mid || item["iscurrpackexist"] != current ||
			state.sends != writes || !bytes.Equal(targetData, state.output) {
			t.Fatalf("state=%v/%v writes=%d bytesMatch=%t", item["ismidpackexist"], item["iscurrpackexist"], state.sends, bytes.Equal(targetData, state.output))
		}
	}
	expire := func(token string) {
		t.Helper()
		result, err := db.Exec(`UPDATE `+hiopsstore.LegacyTablePrefix+`package_work SET expires=clock_timestamp()-interval '1 second'
 WHERE item='full' AND field='ismidpackexist' AND ($1='' OR claim=$1)`, token)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			t.Fatal("no middle lease to recover", n, err)
		}
	}
	work := func(expected bool) {
		t.Helper()
		if ran, err := kitting.ProcessPackageWork(ctx, db, opts); err != nil || ran != expected {
			t.Fatalf("worker ran=%t, expected=%t, error=%v", ran, expected, err)
		}
	}
	replay := func(input []byte, mode string) {
		t.Helper()
		state.Lock()
		defer state.Unlock()
		state.input, state.mode, state.unconfirmed = input, mode, false
	}

	post("autoMove", wire.Object{"id": "kit-revert"}, "200")
	var slim int
	if err := db.QueryRow("SELECT count(*) FROM " + hiopsstore.LegacyTablePrefix + "package_work WHERE item='slim' AND field='ismidpackexist'").Scan(&slim); err != nil || slim != 0 {
		t.Fatal("revert queued a full archive copy", err)
	}
	// Imported recovery remains a separate pipeline. Remove any independently queued registry fixture before running this version.
	if _, err := db.Exec("DELETE FROM " + hiopsstore.LegacyTablePrefix + "package_work WHERE item='slim'"); err != nil {
		t.Fatal(err)
	}
	autoMove := func(expected float64) {
		t.Helper()
		out := post("autoMove", wire.Object{"id": "kit-v1", httpx.LegacyFieldTargetStore: "foreign", "targetBucket": "foreign", "mediumpath": "foreign/key"}, "200")
		if out["middleQueued"] != expected {
			t.Fatalf("expected middle queue count %v, got %v", expected, out["middleQueued"])
		}
	}
	autoMove(1)
	autoMove(0)
	check("3", "3", 0, []byte("replace previous object"))
	// Simulate a worker process terminating immediately after its first lease.
	claimed, err := kitting.ClaimPackageWork(ctx, db, opts)
	if err != nil || claimed.Field() != "ismidpackexist" {
		t.Fatal("could not claim middle work", err)
	}
	expire(claimed.Token())
	work(true)
	check("2", "3", 1, content)
	autoMove(0)
	var receipt struct {
		Digest string `json:"sha256"`
		Size   int64  `json:"size"`
	}
	var raw []byte
	if err := db.QueryRow("SELECT metadata->'_middleImageCopy' FROM " + hiopsstore.LegacyTablePrefix + "package_items WHERE id='full'").Scan(&raw); err != nil ||
		json.Unmarshal(raw, &receipt) != nil || receipt.Digest != fmt.Sprintf("%x", sha256.Sum256(content)) || receipt.Size != int64(len(content)) {
		t.Fatal("expected snapshot missing after lost response", err)
	}
	work(true)
	imageStatus := "0"
	if registry != "" {
		imageStatus = "1"
		verifyRegistryImage(t, registry, tag)
	}
	check("2", imageStatus, 1, content)
	work(false)

	// A restarted claimant can confirm the persisted source snapshot even after
	// the original bucket temporarily loses the object.
	replay(nil, "ok")
	expire("")
	state.Lock()
	readsBeforeRestart := state.reads
	state.Unlock()
	var schema string
	if err := db.QueryRow("SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	isolated, err := url.Parse(os.Getenv("HIOPS_TEST_DATABASE_URL"))
	if err != nil || isolated.Scheme != "postgres" && isolated.Scheme != "postgresql" {
		t.Fatal("fixture requires a PostgreSQL test URL")
	}
	values := isolated.Query()
	values.Set("search_path", schema)
	isolated.RawQuery = values.Encode()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	restart := exec.CommandContext(ctx, binary, "-test.run", "^TestFoundationAutoMoveMiddleImageReceipt$")
	restart.Env = append(os.Environ(), resumeDSN+"="+isolated.String())
	if output, err := restart.CombinedOutput(); err != nil {
		t.Fatalf("isolated restart: %v\n%s", err, output)
	}
	state.Lock()
	rereadSource := state.reads != readsBeforeRestart
	state.Unlock()
	if rereadSource {
		t.Fatal("restarted worker should confirm existing bytes even with the source temporarily absent")
	}
	check("1", imageStatus, 1, content)
	work(false)
	var pending bool
	if err := db.QueryRow("SELECT metadata ? '_middleImageCopy' FROM " + hiopsstore.LegacyTablePrefix + "package_items WHERE id='full'").Scan(&pending); err != nil || pending {
		t.Fatal("receipt state was not cleaned", err)
	}

	// An explicit rerun can replace the existing object. Losing a reply without
	// a committed write cannot be mistaken for success.
	updated := bytes.Repeat([]byte("fixture-only new content"), 4096)
	replay(updated, "no-commit-disconnect")
	autoMove(1)
	work(true)
	check("2", "3", 2, content)

	// If the source changes before an unresolved transfer resumes, preserve
	// the existing destination. A fresh request may take the new snapshot.
	replay(content, "ok")
	expire("")
	work(true)
	check("0", "3", 2, content)
	work(true)
	check("0", imageStatus, 2, content)
	replay(updated, "reject")
	autoMove(1)
	work(true)
	check("0", "3", 3, content)
	replay(content, "ok")
	work(true)
	check("0", imageStatus, 3, content)
	autoMove(1)
	work(true)
	check("1", "3", 3, content)
	work(true)
	check("1", imageStatus, 3, content)

	// An independent writer may replace the observed target during a lost
	// receipt. A recovered lease cannot overwrite that new target version.
	replay(updated, "no-commit-disconnect")
	autoMove(1)
	work(true)
	check("2", "3", 4, content)
	otherContents := []byte("independent confirmed replacement")
	replay(updated, "ok")
	state.Lock()
	state.output = otherContents
	state.Unlock()
	expire("")
	work(true)
	check("0", "3", 4, otherContents)
	replay(content, "ok")
	work(true)
	check("0", imageStatus, 4, otherContents)
	autoMove(1)
	work(true)
	check("1", "3", 5, content)
	work(true)
	check("1", imageStatus, 5, content)

	// Rebinding the category during a queued operation cannot forward its bytes
	// to either a request-supplied target or the newly selected configuration.
	autoMove(1)
	if _, err := db.Exec("UPDATE ops_project_category_t SET " + hiopsstore.LegacyColTargetStore + "='spare' WHERE projectcode='kit'"); err != nil {
		t.Fatal(err)
	}
	work(true)
	check("0", "3", 5, content)
	work(true)
	check("0", imageStatus, 5, content)
	work(false)
}
