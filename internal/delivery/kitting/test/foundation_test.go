package kitting_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/kitting"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

func TestKittingFoundationStructureStagesAndMovesZIP(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(artifact.RulesSchema + artifact.RepositorySchema + artifact.UnifiedArtifactRulesSchema + artifact.PackageSchema + kitting.PackageWorkSchema + kitting.KittingWorkSchema); err != nil {
		t.Fatal(err)
	}
	var zipBuffer bytes.Buffer
	archive := zip.NewWriter(&zipBuffer)
	entry, err := archive.Create("nested/archive.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.WriteString(entry, "foundation-archive-data"); err != nil {
		t.Fatal(err)
	}
	if err = archive.Close(); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var copyCalls, listCalls int
	var loseReply, hideTarget, rejectCopy bool
	const notesTarget = "/target/signed/1.2.3.4/api/notes.txt"
	etag := func(data []byte) string { return fmt.Sprintf(`"%x"`, sha256.Sum256(data)) }
	files := map[string][]byte{
		"/origin/source/package.json":     []byte(`{"name":"suite","version":"1.2.3.4","artifactory":[{"type":"file","tag_info":"Release Notes&storage","path":"/api/1/notes.txt"},{"type":"file","path":"/api/1/bundle.zip"}]}`),
		"/origin/source/api/1/notes.txt":  []byte("foundation-notes"),
		"/origin/source/api/1/bundle.zip": zipBuffer.Bytes(),
	}
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS scoped-fixture:") {
			http.Error(w, "missing fixture identity", 401)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2" {
			listCalls++
			prefix := "/origin/" + r.URL.Query().Get("prefix")
			page := struct {
				XMLName   xml.Name `xml:"ListBucketResult"`
				Truncated bool     `xml:"IsTruncated"`
				Next      string   `xml:"NextContinuationToken,omitempty"`
				Keys      []string `xml:"Contents>Key"`
			}{}
			if r.URL.Query().Get("delimiter") != "" || !strings.HasPrefix(prefix, "/origin/source/api/1/bundle/") {
				t.Error("copy directory was not fixed to registered recursive prefix")
			}
			if r.URL.Query().Get("continuation-token") == "" {
				page.Truncated, page.Next, page.Keys = true, "opaque + token", []string{strings.TrimPrefix(prefix, "/origin/")}
			} else if r.URL.Query().Get("continuation-token") == "opaque + token" {
				for key := range files {
					if strings.HasPrefix(key, prefix) {
						page.Keys = append(page.Keys, strings.TrimPrefix(key, "/origin/"))
					}
				}
			} else {
				t.Error("unexpected continuation token")
			}
			_ = xml.NewEncoder(w).Encode(page)
			return
		}
		if hideTarget && r.Method == http.MethodGet && r.URL.Path == notesTarget {
			http.Error(w, "short target outage", 503)
			return
		}
		if encoded := r.Header.Get("x-amz-copy-source"); encoded != "" && r.Method == http.MethodPut {
			copyCalls++
			src, err := url.PathUnescape(encoded)
			input, exists := files[src]
			old, present := files[r.URL.Path]
			if err != nil || !exists || r.Header.Get("x-amz-copy-source-if-match") != etag(input) ||
				(present && r.Header.Get("If-Match") != etag(old)) || (!present && r.Header.Get("If-None-Match") != "*") ||
				!strings.HasPrefix(src, "/origin/") || !strings.HasPrefix(r.URL.Path, "/target/") || r.ContentLength != 0 {
				t.Error("copy did not use registered, versioned source and target")
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			if r.URL.Path == notesTarget && rejectCopy {
				fmt.Fprint(w, "<Error><Code>AccessDenied</Code><Message>synthetic</Message></Error>")
				return
			}
			files[r.URL.Path] = bytes.Clone(input)
			if r.URL.Path == notesTarget && loseReply {
				loseReply, hideTarget = false, true
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				conn.Close()
				return
			}
			fmt.Fprintf(w, "<CopyObjectResult><ETag>%s</ETag></CopyObjectResult>", etag(input))
			return
		}
		if r.Method == "PUT" {
			data, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "incomplete fixture", 400)
				return
			}
			files[r.URL.Path] = data
			w.WriteHeader(200)
			return
		}
		if data, exists := files[r.URL.Path]; exists {
			w.Header().Set("ETag", etag(data))
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
			return
		}
		http.NotFound(w, r)
	}))
	defer s3.Close()
	opts := wire.Options{CredentialKey: strings.Repeat("93", 32)}
	for _, id := range []string{"kitting-source", "kitting-target"} {
		access, e := keyring.SealCredential(opts.CredentialKey, id+"/accessKeyId", "scoped-fixture")
		if e != nil {
			t.Fatal(e)
		}
		secret, e := keyring.SealCredential(opts.CredentialKey, id+"/secretAccesskey", "isolated-secret")
		if e != nil {
			t.Fatal(e)
		}
		if _, e = db.Exec(`INSERT INTO ops_obsconfig_t(id,name,host,access_keyid,secret_accesskey,cache_path,created_by)
 VALUES($1,$1,$2,$3,$4,'','fixture')`, id, s3.URL, access, secret); e != nil {
			t.Fatal(e)
		}
	}
	if _, err = db.Exec(`INSERT INTO delivery_artifact_rulesets(id,name,creator,updater)
 VALUES('release-set','独立工程规则','fixture','fixture');
 INSERT INTO delivery_artifact_rules(id,ruleset_id,name,storage_rule,variables,creator,updater)
 VALUES('notes-rule','release-set','Release Notes','signed/{deploy_version}/{service}/',
 '[{"scope":"version","mapfield":"version","varname":"deploy_version"},
 {"scope":"package","mapfield":"path","splitrule":"/,0","varname":"service"}]'::jsonb,'fixture','fixture');
 INSERT INTO ops_project_category_t(projectcode,name,source_bucket,target_bucket,` + store.LegacyColSourceStore + `,` + store.LegacyColTargetStore + `,rulesetid)
 VALUES('kitting','制品工程','origin','target','kitting-source','kitting-target','release-set');`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerKittingMux(mux, db, nil, opts)
	call := func(endpoint string, in wire.Object, code string) wire.Object {
		t.Helper()
		req := httptest.NewRequest("POST", wire.RuleFoundationPrefix+endpoint, strings.NewReader(wire.Document(in)))
		req.Header.Set("userid", "fixture")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		var body wire.Object
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil || body["code"] != code {
			t.Fatalf("%s: %d %s", endpoint, w.Code, w.Body)
		}
		return body
	}
	registered := call("structure", wire.Object{
		"projectcode": "kitting", "version": "1.2.3.4", "importType": httpx.LegacyStoreType, httpx.LegacyFieldJSONPathOnStore: "source/package.json",
	}, "200")
	id := registered["id"].(string)
	call("items-process", wire.Object{"projectCode": "foreign", "projectId": id}, "201")
	call("items-process", wire.Object{"projectCode": "kitting", "projectId": id}, "200")
	drain := func(n int) {
		t.Helper()
		for i := 0; i <= n; i++ {
			worked, err := kitting.ProcessPackageWork(context.Background(), db, opts)
			if err != nil || worked != (i < n) {
				t.Fatalf("worker %d: worked=%v err=%v", i, worked, err)
			}
		}
	}
	drain(1)
	mu.Lock()
	sourceZIP := string(files["/origin/source/api/1/bundle/nested/archive.txt"])
	mu.Unlock()
	var sourceState string
	if err := db.QueryRow(`SELECT metadata->>'isorigpackexist' FROM `+store.LegacyTablePrefix+`package_items
 WHERE version_id=$1 AND metadata->>'iszippack'='1'`, id).Scan(&sourceState); err != nil ||
		sourceState != "1" || sourceZIP != "foundation-archive-data" {
		t.Fatalf("source archive result %q %q (%v)", sourceState, sourceZIP, err)
	}
	call("autoMove", wire.Object{"id": id}, "200")
	drain(3)
	mu.Lock()
	notes, targetZIP := files["/target/signed/1.2.3.4/api/notes.txt"], files["/target/source/api/1/bundle/nested/archive.txt"]
	mu.Unlock()
	if string(notes) != "foundation-notes" || string(targetZIP) != "foundation-archive-data" {
		t.Fatal(string(notes), string(targetZIP))
	}
	call("autoMove", wire.Object{"id": id}, "200")
	drain(3)
	mu.Lock()
	if copyCalls != 3 || listCalls != 4 {
		t.Fatalf("same store issued %d copies and %d listing pages, want 3 and 4", copyCalls, listCalls)
	}
	loseReply = true
	files["/origin/source/api/1/notes.txt"] = []byte("updated after real request")
	mu.Unlock()
	call("autoMove", wire.Object{"id": id, "targetBucket": "fake-target", "origpath": "invalid-input"}, "200")
	drain(3)
	var state string
	checkStatus := func(want string) {
		t.Helper()
		err := db.QueryRow("SELECT metadata->>'iscurrpackexist' FROM "+store.LegacyTablePrefix+"package_items WHERE version_id=$1 AND metadata->>'origpath'='source/api/1/notes.txt'", id).Scan(&state)
		if err != nil || state != want {
			t.Fatalf("notes status %q, want %q: %v", state, want, err)
		}
	}
	checkStatus("2")
	mu.Lock()
	copyCount := copyCalls
	hideTarget = false
	delete(files, "/origin/source/api/1/notes.txt")
	mu.Unlock()
	if _, err := db.Exec("UPDATE " + store.LegacyTablePrefix + "package_work SET expires=clock_timestamp()-interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	drain(1)
	checkStatus("1")
	mu.Lock()
	if copyCalls != copyCount || string(files[notesTarget]) != "updated after real request" {
		t.Error("lost reply resent or failed to preserve actual target")
	}
	files["/origin/source/api/1/notes.txt"] = []byte("rejected update")
	rejectCopy = true
	mu.Unlock()
	call("autoMove", wire.Object{"id": id}, "200")
	drain(3)
	checkStatus("0")
	mu.Lock()
	defer mu.Unlock()
	if string(files[notesTarget]) != "updated after real request" {
		t.Fatal("embedded rejection modified target")
	}
}
