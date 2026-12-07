//go:build releaseoracle

package legacydelivery

import (
	"encoding/json"
	"io"
	"liveops/internal/legacyobject"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
)

func TestTemplateProjectQueriesOriginalHTTP(t *testing.T) {
	if os.Getenv("LIVEOPS_PROJECT_VERSIONS_ORACLE_CLASSPATH") == "" {
		t.Fatal("releaseoracle requires run-project-versions-parity")
	}
	root := t.TempDir()
	writeVersionFixture(t, root, "fixtures/nested")
	writeVersionFixture(t, root, "plain-file")
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.RequestURI() != "/" || !validFixtureStorageSignature(r) {
			t.Errorf("unexpected list-buckets request: %s %s", r.Method, r.URL.RequestURI())
			http.Error(w, "invalid fixture request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<ListAllMyBucketsResult><Buckets><Bucket><Name>second</Name></Bucket><Bucket><Name>first</Name></Bucket></Buckets></ListAllMyBucketsResult>`)
	}))
	defer remote.Close()
	oracle := startVersionOracle(t, root, remote)
	request := func(method, path string, out any) {
		t.Helper()
		req, err := http.NewRequest(method, oracle+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if err := json.NewDecoder(response.Body).Decode(out); response.StatusCode != 200 || err != nil {
			t.Fatalf("%s %s HTTP %d: %v", method, path, response.StatusCode, err)
		}
	}
	for _, mode := range []struct {
		name string
		opts Options
	}{
		{"sfs", Options{VersionSourceDir: root}},
		{"obs", Options{Storage: legacyobject.ObjectStore{Endpoint: remote.URL, AccessKey: "fixture-key", SecretKey: "fixture-only"}}},
	} {
		var expected, actual versionResponse
		request("GET", "/"+mode.name+BucketListPath, &expected)
		mux := http.NewServeMux()
		Register(mux, nil, nil, mode.opts)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", BucketListPath, nil))
		if err := json.Unmarshal(w.Body.Bytes(), &actual); err != nil || !reflect.DeepEqual(actual, expected) {
			t.Fatalf("%s bucket list Go %+v, original %+v (%v)", mode.name, actual, expected, err)
		}
	}
	var missingBuckets, actualBuckets versionResponse
	request("GET", "/missing"+BucketListPath, &missingBuckets)
	mux := http.NewServeMux()
	Register(mux, nil, nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", BucketListPath, nil))
	if err := json.Unmarshal(w.Body.Bytes(), &actualBuckets); err != nil || !reflect.DeepEqual(actualBuckets, missingBuckets) {
		t.Fatalf("missing store Go %+v, original %+v (%v)", actualBuckets, missingBuckets, err)
	}
	var expected struct {
		Code, Message string
		Data          object
	}
	request("POST", "/obs"+ProjectParamsPath, &expected)
	if expected.Code != "200" || expected.Data["storageType"] != "OBS" || expected.Data["sourceBucket"] != "fixture-source" || expected.Data["secretAccesskey"] != "fixture-only" {
		t.Fatalf("unexpected original project params response: code %s", expected.Code)
	}
	if os.Getenv("LIVEOPS_TEST_DATABASE_URL") != "" {
		db := isolatedDB(t)
		if _, err := db.Exec(PreparationSchema); err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		opts := Options{Storage: legacyobject.ObjectStore{Endpoint: remote.URL, DefaultBucket: "fixture-target"}, VersionSourceBucket: "fixture-source"}
		Register(mux, db, nil, opts)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", ProjectParamsPath, nil))
		var actual struct {
			Code, Message string
			Data          object
		}
		if err := json.Unmarshal(w.Body.Bytes(), &actual); err != nil || w.Code != 200 || actual.Code != expected.Code || actual.Message != expected.Message {
			t.Fatalf("Go project params HTTP %d: %s (%v)", w.Code, w.Body.String(), err)
		}
		delete(expected.Data, "accessKey")
		delete(expected.Data, "secretAccesskey")
		for key, value := range expected.Data {
			if value == nil {
				delete(expected.Data, key)
			}
		}
		if !reflect.DeepEqual(actual.Data, expected.Data) {
			t.Fatalf("Go project params %v, original public params %v", actual.Data, expected.Data)
		}
	}
	var missing versionResponse
	request("POST", "/missing"+ProjectParamsPath, &missing)
	if missing.Code != "5000" || missing.Message != "缺少全局配置参数：envConfig_cachePath" || missing.Data == nil || len(missing.Data) != 0 {
		t.Fatalf("unexpected original missing config response: %+v", missing)
	}
}

func TestTemplateFileListOriginalHTTP(t *testing.T) {
	if os.Getenv("LIVEOPS_PROJECT_VERSIONS_ORACLE_CLASSPATH") == "" {
		t.Fatal("releaseoracle requires run-project-versions-parity")
	}
	root := t.TempDir()
	writeVersionFixture(t, root, "2.4.6.8/templates/fixture.yml")
	writeVersionFixture(t, root, "2.4.6.8/serviceList.xlsx")
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveTemplateContents(t, w, r)
	}))
	defer remote.Close()
	oracle := startVersionOracle(t, root, remote)
	for _, tc := range []struct {
		mode, bucket, path string
		opts               Options
	}{
		{"sfs", "2.4.6.8", "", Options{VersionSourceDir: root}},
		{"sfs", "2.4.6.8", "templates/", Options{VersionSourceDir: root}},
		{"obs", "fixture-source", "templates/", Options{Storage: legacyobject.ObjectStore{
			Endpoint: remote.URL, DefaultBucket: "fixture-source", AccessKey: "fixture-key", SecretKey: "fixture-only",
		}}},
	} {
		query := templateFileQuery(tc.bucket, tc.path)
		original, err := http.Get(oracle + "/" + tc.mode + query)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(original.Body)
		original.Body.Close()
		var expected object
		if err != nil || original.StatusCode != 200 || json.Unmarshal(raw, &expected) != nil || expected["code"] != "200" {
			t.Fatalf("original %s list HTTP %d: %s (%v)", tc.mode, original.StatusCode, raw, err)
		}
		mux := http.NewServeMux()
		Register(mux, nil, nil, tc.opts)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", query, nil))
		var actual object
		if err := json.Unmarshal(w.Body.Bytes(), &actual); err != nil || !reflect.DeepEqual(actual, expected) {
			t.Fatalf("Go %s list: %s, original: %s (%v)", tc.mode, w.Body.String(), raw, err)
		}
	}
}
