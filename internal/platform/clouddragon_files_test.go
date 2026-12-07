package platform

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"liveops/internal/legacydelivery"
	"liveops/internal/legacyobject"
	"liveops/internal/legacytransfer"
)

func TestFoundationCloudDragonByteReplayPostgres(t *testing.T) {
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("LIVEOPS_TEST_DATABASE_URL is unset")
	}
	openssl, err := exec.LookPath("openssl")
	if err != nil {
		t.Skip("openssl is required for the real CMS fixture")
	}
	const content = "signed CloudDragon fixture bytes\x00\xff\n"
	work := t.TempDir()
	artifact, cms := filepath.Join(work, "artifact"), filepath.Join(work, "signature.cms")
	trust, signingKey := filepath.Join(work, "test-trust.pem"), filepath.Join(work, "signing.key")
	if err := os.WriteFile(artifact, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		if output, err := exec.Command(openssl, args...).CombinedOutput(); err != nil {
			t.Fatalf("unable to build CMS fixture: %v (%s)", err, output)
		}
	}
	run("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
		"-subj", "/CN=Offline CloudDragon Test", "-keyout", signingKey, "-out", trust,
		"-addext", "keyUsage=digitalSignature,keyCertSign", "-addext", "extendedKeyUsage=emailProtection")
	run("cms", "-sign", "-binary", "-in", artifact, "-signer", trust, "-inkey", signingKey, "-outform", "DER", "-out", cms)
	signature, err := os.ReadFile(cms)
	if err != nil {
		t.Fatal(err)
	}

	var issuerCalls, queries, downloads, signatureCalls atomic.Int32
	var wrongBytes atomic.Bool
	var upstream *httptest.Server
	upstream = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			issuerCalls.Add(1)
			var body cloudDragonRecord
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&body) != nil ||
				cloudDragonText(body, "appId") != "fixture-cloud-account" || cloudDragonText(body, "credential") != "fixture-only-secret" {
				t.Error("wrong original non-HEDS SOA token request")
				http.Error(w, "", 400)
				return
			}
			_, _ = w.Write([]byte(`{"result":"fixture-token"}`))
		case "/catalog":
			queries.Add(1)
			q := r.URL.Query()
			if r.Method != http.MethodGet || q.Get("appSystemId") != "repo-test" || q.Get("pageNo") != "1" ||
				q.Get("pageSize") != "100" || q.Get("platForm") != "CloudDragon" || r.Header.Get("Authorization") != "fixture-token" {
				t.Error("wrong original CloudDragon listing request")
				http.Error(w, "", 400)
				return
			}
			result := cloudDragonRecord{"data": cloudDragonRecord{"list": []cloudDragonRecord{
				{"artifactId": "package-1", "artifactName": "release.tgz", "repoName": "repo-test", "productRelease": "v1.1",
					"buildName": "verified-build", "artifactUrl": upstream.URL + "/catalog/package-1", "signatureUrl": upstream.URL + "/cms/package-1.cms"},
				{"artifactId": "outside", "artifactName": "other.tgz", "repoName": "other-repo", "productRelease": "v1.1"},
			}}}
			_ = json.NewEncoder(w).Encode(result)
		case "/catalog/package-1":
			downloads.Add(1)
			q := r.URL.Query()
			if r.Method != http.MethodGet || q.Get("userId") != "actor" || q.Get("platForm") != "CloudDragon" ||
				r.Header.Get("Authorization") != "fixture-token" {
				t.Error("binary download did not use registered endpoint or authenticated actor")
			}
			if wrongBytes.Load() {
				_, _ = w.Write([]byte(content + "drift"))
				return
			}
			_, _ = w.Write([]byte(content))
		case "/cms/package-1.cms":
			signatureCalls.Add(1)
			if r.Header.Get("Authorization") != "signature-token" {
				t.Error("signature request used wrong service identity")
			}
			_, _ = w.Write(signature)
		default:
			t.Error("unexpected provider destination")
			http.Error(w, "", 404)
		}
	}))
	defer upstream.Close()
	db := freshIntegrationDB(t, dsn)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := applySchema(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO projects(id,name) VALUES ('env-a','CloudDragon fixture')"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var obsPuts, obsReads atomic.Int32
	var obsReject, obsDrift atomic.Bool
	var obsMu sync.Mutex
	var obsBytes []byte
	var obsKey string
	obs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mac := hmac.New(sha1.New, []byte("obs-test-secret"))
		metadata := ""
		if r.Method == http.MethodPut {
			if r.Header.Get("x-amz-meta-filename") != "release.tgz" || r.Header.Get("x-amz-meta-source") != "CloudDragon" {
				t.Error("original CloudDragon OBS metadata is missing")
			}
			metadata = "x-amz-meta-filename:release.tgz\nx-amz-meta-source:CloudDragon\n"
		}
		io.WriteString(mac, r.Method+"\n\n"+r.Header.Get("Content-Type")+"\n"+r.Header.Get("Date")+"\n"+metadata+r.URL.EscapedPath())
		if r.Header.Get("Authorization") != "AWS obs-test-id:"+base64.StdEncoding.EncodeToString(mac.Sum(nil)) ||
			!strings.HasPrefix(r.URL.Path, "/env-bucket/owner/CloudDragon/v1.1/") {
			t.Error("wrong signed OBS criteria")
			http.Error(w, "", 400)
			return
		}
		switch r.Method {
		case http.MethodPut:
			obsPuts.Add(1)
			body, err := io.ReadAll(r.Body)
			if err != nil || !bytes.Equal(body, []byte(content)) || r.ContentLength != int64(len(content)) {
				t.Error("OBS did not receive the exact CMS-verified bytes")
			}
			if obsReject.Load() {
				http.Error(w, "", 403)
				return
			}
			obsMu.Lock()
			obsKey, obsBytes = r.URL.Path, body
			obsMu.Unlock()
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			obsReads.Add(1)
			obsMu.Lock()
			defer obsMu.Unlock()
			if r.URL.Path != obsKey {
				http.Error(w, "", 404)
				return
			}
			if obsDrift.Load() {
				_, _ = w.Write([]byte("different stored bytes"))
				return
			}
			_, _ = w.Write(obsBytes)
		default:
			t.Error("unexpected OBS request")
			http.Error(w, "", 400)
		}
	}))
	defer obs.Close()
	s := &Server{DB: db, options: Options{LegacyProject: "env-a", LegacyAppID: "owner",
		Delivery: legacydelivery.Options{Storage: legacyobject.ObjectStore{
			Endpoint: obs.URL, DefaultBucket: "env-bucket", AccessKey: "obs-test-id", SecretKey: "obs-test-secret",
		}},
	}}
	p := &foundationCloudDragon{
		catalog: cloudDragonEndpoint(upstream.URL + "/catalog"), tokenURL: cloudDragonEndpoint(upstream.URL + "/token"),
		signatureBase: cloudDragonEndpoint(upstream.URL + "/cms/"), openssl: openssl, trustFile: trust, signatureToken: "signature-token",
		account: "fixture-cloud-account", credential: "fixture-only-secret",
		scopes: []cloudDragonScope{{Environment: "env-a", AppID: "owner", Repo: "repo-test"}},
		client: upstream.Client(),
	}
	request := func(environment, app string, fields cloudDragonRecord) cloudDragonRecord {
		t.Helper()
		body, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", foundationCloudDragonPath, bytes.NewReader(body))
		req.SetPathValue("project", environment)
		req.Header.Set("appid", app)
		req.Header.Set("userid", "actor")
		out := httptest.NewRecorder()
		s.foundationCloudDragon(out, req, p)
		dec := json.NewDecoder(out.Body)
		dec.UseNumber()
		var result cloudDragonRecord
		if err := dec.Decode(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	query := cloudDragonRecord{"operationType": "query", "repoName": "repo-test", "buildName": "verified", "pageSize": 1}
	if result := request("env-b", "owner", query); cloudDragonText(result, "code") != "201" || issuerCalls.Load() != 0 {
		t.Fatal("another environment reached CloudDragon")
	}
	result := request("env-a", "owner", query)
	entries, _ := result["data"].([]any)
	if cloudDragonText(result, "code") != "200" || cloudDragonText(result, "count") != "1" || len(entries) != 1 {
		t.Fatal("provider query failed or leaked another repository", result)
	}
	entry, _ := entries[0].(map[string]any)
	entry["operationType"], entry["appid"], entry["userId"] = "downLoad", "owner", "client-claimed"
	entry["signatureUrl"] = upstream.URL + "/other/sig"
	if result = request("env-a", "owner", entry); cloudDragonText(result, "code") != "201" || downloads.Load() != 0 {
		t.Fatal("client-controlled signature path reached the download")
	}
	entry["signatureUrl"] = upstream.URL + "/cms/package-1.cms"
	wrongBytes.Store(true)
	if result = request("env-a", "owner", entry); cloudDragonText(result, "code") != "201" || !strings.Contains(cloudDragonText(result, "msg"), "CMS") {
		t.Fatal("tampered bytes did not fail CMS verification", result)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM ops_file_t WHERE id='package-1'").Scan(&count); err != nil || count != 0 {
		t.Fatal("artifact was registered before actual CMS verification", count, err)
	}
	if obsPuts.Load() != 0 {
		t.Fatal("artifact reached OBS before passing CMS")
	}
	wrongBytes.Store(false)
	obsReject.Store(true)
	if rejected := request("env-a", "owner", entry); cloudDragonText(rejected, "code") != "201" ||
		!strings.Contains(cloudDragonText(rejected, "msg"), "OBS") || obsReads.Load() != 0 {
		t.Fatal("OBS rejection was not propagated", rejected)
	}
	obsReject.Store(false)
	obsDrift.Store(true)
	if rejected := request("env-a", "owner", entry); cloudDragonText(rejected, "code") != "201" ||
		!strings.Contains(cloudDragonText(rejected, "msg"), "回放") {
		t.Fatal("OBS replay byte mismatch was not propagated", rejected)
	}
	if err := db.QueryRow("SELECT count(*) FROM ops_file_t WHERE id='package-1'").Scan(&count); err != nil || count != 0 {
		t.Fatal("rejected OBS transfer reached environment repository", count, err)
	}
	obsDrift.Store(false)
	result = request("env-a", "owner", entry)
	file, _ := result["data"].(map[string]any)
	location := cloudDragonText(file, "fileUrl")
	if cloudDragonText(result, "code") != "200" || location == "" || obsPuts.Load() != 3 || obsReads.Load() != 2 ||
		cloudDragonText(file, "sha256") != fmt.Sprintf("%x", sha256.Sum256([]byte(content))) {
		t.Fatal("verified artifact download or content digest did not persist", result)
	}
	for _, app := range []string{"owner", "foreign"} {
		req := httptest.NewRequest("GET", "/file", nil)
		req.Header.Set("appid", app)
		out := httptest.NewRecorder()
		legacytransfer.ServeFile(out, req, db, location)
		if app == "owner" && (out.Code != 200 || !bytes.Equal(out.Body.Bytes(), []byte(content))) {
			t.Fatal("environment file replay did not return verified bytes", out.Code)
		}
		if app == "foreign" {
			var rejected cloudDragonRecord
			if json.Unmarshal(out.Body.Bytes(), &rejected) != nil || cloudDragonText(rejected, "code") != "201" {
				t.Fatal("foreign environment received file bytes or the wrong failure envelope", out.Code)
			}
		}
	}
	if err := db.QueryRow("SELECT count(*) FROM ops_file_t WHERE id='package-1' AND appid='owner' AND file_url=$1", location).Scan(&count); err != nil || count != 1 {
		t.Fatal("replayed downloaded bytes had no catalog record", count, err)
	}
	before := queries.Load()
	label := cloudDragonRecord{"operationType": "Lable", "packageID": "package-1", "appid": "owner", "userId": "actor",
		"changeno": "work-item", "starttime": "2026-01-02 08:00:00", "endtime": "2026-01-02 08:05:00"}
	if result := request("env-a", "owner", label); cloudDragonText(result, "code") != "200" || queries.Load() != before ||
		downloads.Load() != 4 || signatureCalls.Load() != 4 {
		t.Fatal("original validation-only Lable issued a side effect", result)
	}
}

func TestFoundationCloudDragonHEDSContract(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/token":
			var body cloudDragonRecord
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("invalid HEDS authorization format")
				http.Error(w, "", 400)
				return
			}
			node, _ := body["data"].(map[string]any)
			fields, _ := node["attributes"].(map[string]any)
			if cloudDragonText(node, "type") != "JWT-Token" || cloudDragonText(fields, "project") != "cloud-project" ||
				cloudDragonText(fields, "enterprise") != "enterprise" || cloudDragonText(fields, "method") != "CREATE" {
				t.Error("incorrect original HEDS authorization fields")
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"code":201,"msg":{"access_token":"heds-token"}}`))
		case "/catalog/clouddragon/search":
			q := r.URL.Query()
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "heds-token" ||
				q.Get("tenantId") != "enterprise" || q.Get("tenantProjectId") != "repo" ||
				q.Get("artifactoryRepoName") != "ProductRelease" {
				t.Error("incorrect original HEDS catalog contract")
			}
			_, _ = w.Write([]byte(`{"code":200,"data":[{"artifactId":"old","artifactName":"build.zip","createdDate":"2026-01-01"},
{"artifactId":"new","artifactName":"build.zip","createdDate":"2026-01-02"}]}`))
		default:
			t.Error("unexpected HEDS request")
			http.Error(w, "", 404)
		}
	}))
	defer server.Close()
	p := &foundationCloudDragon{catalog: cloudDragonEndpoint(server.URL + "/catalog"), tokenURL: cloudDragonEndpoint(server.URL + "/token"),
		heds: true, cloudProject: "cloud-project", account: "fixture", enterprise: "enterprise", credential: "fixture-only-secret", client: server.Client()}
	token, err := p.issueCloudDragonToken(t.Context())
	if err != nil || token != "heds-token" {
		t.Fatalf("original token envelope was unavailable: %v", err)
	}
	out, err := p.cloudDragonCatalog(t.Context(), "repo", token, cloudDragonRecord{})
	if err != nil || len(out) != 2 || cloudDragonText(out[0], "packageID") != "new" || calls.Load() != 2 {
		t.Fatal("HEDS search result did not retain original date ordering", out, err)
	}
}
