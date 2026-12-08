package deploy

import (
	"bytes"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hiops/internal/httpx"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/objectstore"
	hiopsstore "hiops/internal/store"
)

func modelSourceTestRegistry(t *testing.T, rule IACFileRule) IACFileRegistry {
	t.Helper()
	raw, err := json.Marshal([]IACFileRule{rule})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := ParseIACFileRegistry(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

func modelSourceTestDigest(content string) string {
	digest := sha256.Sum256([]byte(content))
	return hex.EncodeToString(digest[:])
}

func checkModelSourceStage(t *testing.T, s service, rule IACFileRule, content string) error {
	t.Helper()
	body, length, err := s.openIACFile(t.Context(), rule)
	if err != nil {
		return err
	}
	defer body.Close()
	tx, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := StageVerifiedIACFile(t.Context(), tx, body, length, rule.SHA256); err != nil {
		return err
	}
	var staged []byte
	if err := tx.QueryRow("SELECT string_agg(contents,''::bytea ORDER BY n) FROM pg_temp." + hiopsstore.LegacyTablePrefix + "incoming_parts").Scan(&staged); err != nil || string(staged) != content {
		t.Fatalf("staged bytes differed from the live source: %v", err)
	}
	return nil
}

func TestModelFileSourcesUploadedAndImportedAttachmentsPostgres(t *testing.T) {
	db := modelDB(t)
	const content, file, object, model = "Fixture file bytes", "report.cfg",
		httpx.LegacyTemplateReleaseRoot + "/v1/owner/templates/files/report.cfg", "fixture-source-model"
	ref := fmt.Sprintf("%d:%x:S3File:%s", len(content), md5.Sum([]byte(content)), object)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS fixture:") {
			http.Error(w, "", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/fixtures/owner/source.json":
			_ = json.NewEncoder(w).Encode(document{"amId": model, "amName": model, "amVersion": "1", "amType": "app",
				"steps": []document{{"stepType": "sendFile", "stepName": "Fixture", "filePath": ref}}})
		case "/fixtures/" + object:
			_, _ = w.Write([]byte(content))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	s := service{db: db, parameterEnvironment: "test-env", parameterApp: "owner",
		store: objectstore.ObjectStore{Endpoint: server.URL, DefaultBucket: "fixtures", AccessKey: "fixture", SecretKey: "fixture-secret"}}
	mux := http.NewServeMux()
	RegisterWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, nil, s.store)
	var raw bytes.Buffer
	form := multipart.NewWriter(&raw)
	if err := form.WriteField("originname", file); err != nil {
		t.Fatal(err)
	}
	part, err := form.CreateFormFile("file", "1796140800000"+file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, FilePrefix+"/upLoadFileTo", &raw)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("appid", "owner")
	req.Header.Set("userid", "fixture-operator")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	upload, err := decodeDocument(rec.Body.Bytes())
	if err != nil || upload.string("code") != "200" || !strings.HasPrefix(upload.string("data"), httpx.LegacyFileScheme) {
		t.Fatalf("legacy upload did not create a local attachment: HTTP %d %v %v", rec.Code, upload, err)
	}
	call := appDeployFixture(t, mux)
	call(http.MethodPost, FilePrefix+"/upLoadAppModel/json", "owner", `{"jsonPath":"owner/source.json"}`, "200")
	var fromImport string
	if err := db.QueryRow("SELECT payload#>>'{steps,0,filePath}' FROM "+hiopsstore.LegacyTablePrefix+"deployment_doc WHERE family=$1 AND id=$2", modelFamily, model).Scan(&fromImport); err != nil ||
		!strings.HasPrefix(fromImport, httpx.LegacyFileScheme) || fromImport == upload.string("data") {
		t.Fatalf("object import did not materialize a distinct application-owned attachment: %q %v", fromImport, err)
	}
	for _, tc := range []struct{ name, id string }{{"upload", upload.string("data")}, {"import", fromImport}} {
		t.Run(tc.name, func(t *testing.T) {
			rule := IACFileRule{Environment: "test-env", App: "owner", User: "fixture", Source: "attachment", Reference: tc.id,
				FileName: file, Destination: "/opt/hiops/files/target.ini", Mode: "0640", SHA256: modelSourceTestDigest(content)}
			registry := modelSourceTestRegistry(t, rule)
			scope := s
			scope.iacAgent.Files = registry
			key := iacFileKey(rule.Environment, rule.App, rule.User, rule.Source, rule.Reference, rule.Destination)
			bindings := map[string]string{key: rule.fingerprint()}
			pickedKey, picked, err := scope.matchModelFile(bindings, tc.id, rule.Destination, rule.User)
			if err != nil || pickedKey != key || picked.modelTarget() != "/opt/hiops/files/target.ini/report.cfg" {
				t.Fatalf("attachment registration mismatch: %s %v", pickedKey, err)
			}
			if err := checkModelSourceStage(t, scope, picked, content); err != nil {
				t.Fatal(err)
			}

			for _, change := range []struct {
				name        string
				owner       string
				environment string
				filename    string
			}{
				{"wrong application", "foreign", "test-env", file},
				{"wrong environment", "owner", "foreign-env", file},
				{"wrong file name", "owner", "test-env", "wrong.cfg"},
			} {
				changed := scope
				changed.parameterApp, changed.parameterEnvironment = change.owner, change.environment
				wrong := picked
				wrong.FileName = change.filename
				body, _, err := changed.openIACFile(t.Context(), wrong)
				if body != nil {
					body.Close()
				}
				if err == nil {
					t.Fatalf("%s passed attachment fetch", change.name)
				}
			}
			if _, err := db.Exec("UPDATE "+hiopsstore.LegacyTablePrefix+"deployment_doc SET payload=jsonb_set(payload,'{content}',to_jsonb($3::text)) WHERE family=$1 AND id=$2",
				attachmentFamily, tc.id, base64.StdEncoding.EncodeToString([]byte("changed DB bytes"))); err != nil {
				t.Fatal(err)
			}
			if err := checkModelSourceStage(t, scope, picked, content); err == nil || !strings.Contains(err.Error(), "摘要") {
				t.Fatalf("modified attachment was allowed into the snapshot: %v", err)
			}
		})
	}
}

func TestModelFileSourcesKittingObjectAndIACCompatibilityPostgres(t *testing.T) {
	db := modelDB(t)
	const content, bucket, object = "Registered kitting digest bytes", "fixture-kitting", "folder/app.cfg"
	var changed atomic.Bool
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		mac := hmac.New(sha1.New, []byte("fixture-secret"))
		_, _ = fmt.Fprintf(mac, "GET\n\n\n%s\n%s", r.Header.Get("Date"), r.URL.Path)
		if r.Method != http.MethodGet || r.URL.Path != "/"+bucket+"/"+object ||
			r.Header.Get("Authorization") != "AWS fixture:"+base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
			http.Error(w, "", http.StatusForbidden)
			return
		}
		if changed.Load() {
			_, _ = w.Write([]byte("changed object bytes"))
		} else {
			_, _ = w.Write([]byte(content))
		}
	}))
	defer server.Close()
	rule := IACFileRule{Environment: "test-env", App: "owner", User: "fixture", Source: "s3", Reference: object, Bucket: bucket,
		Destination: "/opt/hiops/files/target.ini", Mode: "0640", SHA256: modelSourceTestDigest(content)}
	registry := modelSourceTestRegistry(t, rule)
	s := service{db: db, parameterEnvironment: rule.Environment, parameterApp: rule.App, kittingBucket: bucket,
		store:    objectstore.ObjectStore{Endpoint: server.URL, DefaultBucket: "unused-default", AccessKey: "fixture", SecretKey: "fixture-secret"},
		iacAgent: IACAgentOperations{Files: registry}}
	key := iacFileKey(rule.Environment, rule.App, rule.User, rule.Source, rule.Reference, rule.Destination)
	allowed := map[string]string{key: rule.fingerprint()}
	pick := func(reference string) (string, IACFileRule, error) {
		return s.matchModelFile(allowed, reference, rule.Destination, rule.User)
	}
	original := fmt.Sprintf("%d:%x:S3File:%s", len(content), md5.Sum([]byte(content)), object)
	if key, picked, err := pick(original); err != nil || key == "" || picked.Reference != object || picked.modelTarget() != "/opt/hiops/files/target.ini/app.cfg" {
		t.Fatalf("S3 last component or suffix changed: %v %v", picked, err)
	} else if err := checkModelSourceStage(t, s, picked, content); err != nil {
		t.Fatal(err)
	}
	if _, _, err := pick("S3File:" + object + ":unregistered"); err == nil {
		t.Fatal("unregistered final key was accepted")
	}
	wrongApp := s
	wrongApp.parameterApp = "foreign"
	if _, _, err := wrongApp.matchModelFile(allowed, original, rule.Destination, rule.User); err == nil {
		t.Fatal("foreign application matched an object registration")
	}
	wrongBucket := rule
	wrongBucket.Bucket = "foreign"
	if err := checkModelSourceStage(t, s, wrongBucket, content); err == nil || calls.Load() != 1 {
		t.Fatalf("unregistered bucket reached the object store: %v, GET count %d", err, calls.Load())
	}
	changed.Store(true)
	if err := checkModelSourceStage(t, s, rule, content); err == nil || !strings.Contains(err.Error(), "摘要") || calls.Load() != 2 {
		t.Fatalf("modified object passed immutable staging: %v, GET count %d", err, calls.Load())
	}
	different := rule
	different.SHA256 = modelSourceTestDigest("new registration")
	s.iacAgent.Files = modelSourceTestRegistry(t, different)
	if _, _, err := s.matchModelFile(allowed, original, rule.Destination, rule.User); err == nil {
		t.Fatal("admitted object digest moved with an edited registration")
	}

	legacy := rule
	legacy.SHA256 = strings.Repeat("5", 64)
	for _, tc := range []struct{ source, dest, modelTarget, directTarget string }{
		{object, "target.cfg", "target.cfg", "target.cfg"},
		{object, "target.CFG", "target.CFG/app.cfg", "target.CFG/app.cfg"},
		{"folder/file", "target", "target", "target"},
		{object, "target.cfg.", "target.cfg.", "target.cfg./app.cfg"},
	} {
		legacy.Reference, legacy.Destination = tc.source, "/opt/hiops/files/"+tc.dest
		if got := legacy.modelTarget(); got != "/opt/hiops/files/"+tc.modelTarget {
			t.Errorf("model suffix for %q: %q", tc.dest, got)
		}
		if got := legacy.target(); got != "/opt/hiops/files/"+tc.directTarget {
			t.Errorf("direct IaC target for %q: %q", tc.dest, got)
		}
	}
	const oldFingerprint = "1752ef2a4fee6830dab35c88bd12544c6c4ebeb15d72f06ef414050ffcd1e715"
	direct := modelSourceTestRegistry(t, legacy)
	directKey := iacFileKey(legacy.Environment, legacy.App, legacy.User, legacy.Source, legacy.Reference, legacy.Destination)
	if !direct.Admits(legacy.Environment, legacy.App, directKey, oldFingerprint) {
		t.Fatalf("historical direct IaC digest is no longer admitted: %s", legacy.fingerprint())
	}
}
