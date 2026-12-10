package artifact_test

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
)

func TestTemplateStorageBucketList(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"fixtures/first", "1.2.3.4/nested/second", "plain-file"} {
		writeVersionFixture(t, root, name)
	}
	check := func(opts wire.Options, path, code string, want []string) {
		t.Helper()
		mux := http.NewServeMux()
		registerArtifactMux(mux, nil, opts)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		var got versionResponse
		err := json.Unmarshal(w.Body.Bytes(), &got)
		if w.Code != http.StatusOK || err != nil || got.Code != code || !slices.Equal(got.Data, want) {
			t.Fatalf("GET %s HTTP %d: %s (%v)", path, w.Code, w.Body.String(), err)
		}
		if got.Data == nil {
			t.Fatal("bucket list data must be an array")
		}
	}
	mux := http.NewServeMux()
	registerArtifactMux(mux, nil, wire.Options{VersionSourceDir: root})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, artifact.BucketListPath, nil))
	var actual versionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &actual); err != nil || actual.Code != "200" {
		t.Fatalf("kit-mount list: %s (%v)", w.Body.String(), err)
	}
	slices.Sort(actual.Data)
	if !slices.Equal(actual.Data, []string{"1.2.3.4", "fixtures"}) {
		t.Fatalf("kit-mount listed %v", actual.Data)
	}
	check(wire.Options{VersionSourceDir: t.TempDir()}, artifact.BucketListPath+"/", "200", []string{})
	check(wire.Options{VersionSourceDir: filepath.Join(root, "missing")}, artifact.BucketListPath, "201", []string{})
	check(wire.Options{}, artifact.BucketListPath, "5000", []string{})

	for _, tc := range []struct {
		name, body, code string
		httpStatus       int
		want             []string
	}{
		{"listed", `<ListAllMyBucketsResult><Buckets><Bucket><Name>second</Name></Bucket><Bucket><Name>first</Name></Bucket></Buckets></ListAllMyBucketsResult>`, "200", 200, []string{"second", "first"}},
		{"empty", `<ListAllMyBucketsResult><Buckets/></ListAllMyBucketsResult>`, "200", 200, []string{}},
		{"incomplete", `<ListAllMyBucketsResult/>`, "201", 200, []string{}},
		{"denied", `<Error><Code>AccessDenied</Code></Error>`, "201", 403, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.RequestURI() != "/" {
					t.Errorf("expected a service-root request, got %s %s", r.Method, r.URL.RequestURI())
				}
				mac := hmac.New(sha1.New, []byte("fixture-secret"))
				_, _ = io.WriteString(mac, "GET\n\n\n"+r.Header.Get("Date")+"\n/")
				if got := r.Header.Get("Authorization"); got != "AWS fixture-key:"+base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
					t.Error("invalid service-level signature")
				}
				w.WriteHeader(tc.httpStatus)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer remote.Close()
			store := objectstore.ObjectStore{Endpoint: remote.URL, AccessKey: "fixture-key", SecretKey: "fixture-secret"}
			check(wire.Options{Storage: store}, artifact.BucketListPath+"?bucket=ignored", tc.code, tc.want)
		})
	}
}

func TestTemplateProjectParamsDictionary(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(configcenter.UnifiedDictionarySchema); err != nil {
		t.Fatal(err)
	}
	read := func(opts wire.Options, code string, want map[string]string) {
		t.Helper()
		mux := http.NewServeMux()
		registerArtifactMux(mux, db, opts)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", artifact.ProjectParamsPath, strings.NewReader("ignored request body")))
		var got struct {
			Code string
			Data json.RawMessage
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || got.Code != code {
			t.Fatalf("project params HTTP %d: %s (%v)", w.Code, w.Body.String(), err)
		}
		if want == nil {
			if string(got.Data) != "[]" {
				t.Fatalf("project params failure: %s", w.Body.String())
			}
			return
		}
		var values map[string]string
		if err := json.Unmarshal(got.Data, &values); err != nil || !reflect.DeepEqual(values, want) {
			t.Fatalf("project params = %s want %#v (%v)", got.Data, want, err)
		}
	}
	read(wire.Options{}, "5000", nil)

	for i, row := range [][2]string{
		{httpx.LegacyStoreConfigFromKey, "dictionary"}, {"storageType", httpx.LegacyStorageTypeMount},
		{"envConfig_cachePath", "/fixtures/cache"}, {"envConfig_imageRepo", "fixture-repo"},
		{"envConfig_sourceDirPath", "/fixtures/source"}, {"envConfig_mountDirPath", "/fixtures/mount"},
		{httpx.LegacyGlobalStoreEndpointKey, "http://fixture-user:fixture-only@fixture.invalid"},
		{"Global.cloud-ak", "some-test-key"}, {"Global.cloud-sk", "some-test-secret"},
	} {
		if _, err := db.Exec("INSERT INTO config_dictionaries(id,namespace,item_type,code,name,value) VALUES($1,'delivery','text',$2,$2,$3)", fmt.Sprint(i), row[0], row[1]); err != nil {
			t.Fatal(err)
		}
	}
	read(wire.Options{}, "200", map[string]string{
		"from": "dictionary", "storageType": httpx.LegacyStorageTypeMount, "cachePath": "/fixtures/cache", "imageRepo": "fixture-repo",
		"sourceDirPath": "/fixtures/source", "mountDirPath": "/fixtures/mount",
	})
	read(wire.Options{Storage: objectstore.ObjectStore{
		Endpoint: "http://fixture.invalid", DefaultBucket: "target", AccessKey: "fixture-key", SecretKey: "fixture-secret",
	}, VersionSourceBucket: "source"}, "200", map[string]string{
		"from": "dictionary", "storageType": httpx.LegacyStoreTypeUpper, "cachePath": "/fixtures/cache", "imageRepo": "fixture-repo",
		"host": "http://fixture.invalid", "sourceBucket": "source", "targetBucket": "target",
	})
}
