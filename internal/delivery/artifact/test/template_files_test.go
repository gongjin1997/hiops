package artifact_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/wire"
	"hiops/internal/objectstore"
)

type templateFile struct {
	BucketName string `json:"bucketName"`
	ObjectKey  string `json:"objectKey"`
	Type       string `json:"type"`
	FileName   string `json:"fileName"`
	UpdateDate *int64 `json:"updateDate"`
}

type templateFileResponse struct {
	Code, Message string
	Data          []templateFile
}

func templateFileQuery(bucket, prefix string) string {
	return artifact.TemplateFileListPath + "?" + url.Values{"bucketName": {bucket}, "dirName": {prefix}}.Encode()
}

func readTemplateFiles(t *testing.T, mux http.Handler, bucket, prefix string) templateFileResponse {
	t.Helper()
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", templateFileQuery(bucket, prefix), nil))
	var out templateFileResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 || out.Data == nil {
		t.Fatalf("file list HTTP %d: %s (%v)", w.Code, w.Body.String(), err)
	}
	return out
}

func TestTemplateFileListKitMount(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	writeVersionFixture(t, root, "2.4.6.8/templates/fixture.yml")
	writeVersionFixture(t, root, "2.4.6.8/serviceList.xlsx")
	writeVersionFixture(t, outside, "outside-fixture")
	if err := os.Symlink(outside, filepath.Join(root, "2.4.6.8", "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "other-bucket")); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerArtifactMux(mux, nil, wire.Options{VersionSourceDir: root})

	first := readTemplateFiles(t, mux, "2.4.6.8", "")
	if first.Code != "200" || !reflect.DeepEqual(first.Data, []templateFile{
		{BucketName: "2.4.6.8", ObjectKey: "templates", Type: "folder", FileName: "templates"},
		{BucketName: "2.4.6.8", ObjectKey: "serviceList.xlsx", Type: "file", FileName: "serviceList.xlsx"},
	}) {
		t.Fatalf("mounted directory: %+v", first)
	}
	next := readTemplateFiles(t, mux, "2.4.6.8", "templates/")
	if next.Code != "200" || !reflect.DeepEqual(next.Data, []templateFile{
		{BucketName: "2.4.6.8", ObjectKey: "templates/fixture.yml", Type: "file", FileName: "fixture.yml"},
	}) {
		t.Fatalf("mounted nested directory: %+v", next)
	}
	missing := readTemplateFiles(t, mux, "", "")
	if missing.Code != "5000" || missing.Message != "bucketName不能为空" {
		t.Fatalf("missing bucket: %+v", missing)
	}
	for _, input := range [][2]string{{"other-bucket", ""}, {"2.4.6.8", "link/"}, {"2.4.6.8", "../"}, {outside, ""}, {"2.4.6.8", "serviceList.xlsx"}} {
		got := readTemplateFiles(t, mux, input[0], input[1])
		if got.Code != "5000" || len(got.Data) != 0 {
			t.Fatalf("invalid directory returned data: %+v", got)
		}
	}
}

func serveTemplateContents(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	if r.Method != "GET" || r.URL.Path != "/fixture-source/" || !validFixtureStorageSignature(r) {
		t.Errorf("unexpected storage request: %s %s", r.Method, r.URL.RequestURI())
		http.Error(w, "invalid fixture request", http.StatusBadRequest)
		return
	}
	query := r.URL.Query()
	if query.Get("list-type") != "2" || query.Get("delimiter") != "/" || query.Get("prefix") != "templates/" {
		t.Errorf("unexpected list controls: %v", query)
		http.Error(w, "invalid fixture request", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/xml")
	switch query.Get("continuation-token") {
	case "":
		_, _ = io.WriteString(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>page+2</NextContinuationToken>
<CommonPrefixes><Prefix>templates/nested/</Prefix></CommonPrefixes>
<Contents><Key>templates/</Key><LastModified>2026-11-30T03:30:00.123Z</LastModified></Contents>
<Contents><Key>templates/fixture.yml</Key><LastModified>2026-11-30T03:30:00.123Z</LastModified></Contents></ListBucketResult>`)
	case "page+2":
		_, _ = io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated>
<Contents><Key>templates/services.xlsx</Key><LastModified>2026-11-30T03:30:00.123Z</LastModified></Contents></ListBucketResult>`)
	default:
		t.Errorf("unexpected continuation value: %q", query.Get("continuation-token"))
		http.Error(w, "invalid fixture continuation", http.StatusBadRequest)
	}
}

func TestTemplateFileListObjectStore(t *testing.T) {
	var requests atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		serveTemplateContents(t, w, r)
	}))
	defer remote.Close()
	opts := wire.Options{Storage: objectstore.ObjectStore{
		Endpoint: remote.URL, DefaultBucket: "fixture-target", AccessKey: "fixture-key", SecretKey: "fixture-only",
	}, VersionSourceBucket: "fixture-source"}
	mux := http.NewServeMux()
	registerArtifactMux(mux, nil, opts)
	got := readTemplateFiles(t, mux, "fixture-source", "templates/")
	update := time.Date(2026, 11, 30, 3, 30, 0, 123000000, time.UTC).UnixMilli()
	if got.Code != "200" || !reflect.DeepEqual(got.Data, []templateFile{
		{BucketName: "fixture-source", ObjectKey: "templates/nested/", Type: "folder", FileName: "nested/"},
		{BucketName: "fixture-source", ObjectKey: "templates/fixture.yml", Type: "file", FileName: "fixture.yml", UpdateDate: &update},
		{BucketName: "fixture-source", ObjectKey: "templates/services.xlsx", Type: "file", FileName: "services.xlsx", UpdateDate: &update},
	}) {
		t.Fatalf("object store listed %+v", got)
	}
	for _, input := range [][2]string{{"unconfigured", "templates/"}, {"fixture-source", "../"}, {"fixture-source", "/template"}} {
		got := readTemplateFiles(t, mux, input[0], input[1])
		if got.Code != "5000" || len(got.Data) != 0 {
			t.Fatalf("unauthorized object store list: %+v", got)
		}
	}
	if requests.Load() != 2 {
		t.Fatalf("unexpected calls outside the configured bucket and prefix: %d", requests.Load())
	}
}

func TestTemplateFileListProviderErrors(t *testing.T) {
	for _, test := range []struct {
		name, body string
		status     int
	}{
		{"denied", `<Error><Code>AccessDenied</Code></Error>`, 403},
		{"incomplete", `<ListBucketResult/>`, 200},
		{"unrelated-prefix", `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>unrelated/file</Key></Contents></ListBucketResult>`, 200},
		{"repeated-token", `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>same</NextContinuationToken></ListBucketResult>`, 200},
	} {
		t.Run(test.name, func(t *testing.T) {
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			}))
			defer remote.Close()
			mux := http.NewServeMux()
			registerArtifactMux(mux, nil, wire.Options{Storage: objectstore.ObjectStore{
				Endpoint: remote.URL, DefaultBucket: "fixture-source", AccessKey: "fixture-key", SecretKey: "fixture-only",
			}})
			got := readTemplateFiles(t, mux, "fixture-source", "templates/")
			if got.Code != "5000" || got.Message != "读取对象存储内容失败" || len(got.Data) != 0 {
				t.Fatalf("upstream failure: %+v", got)
			}
		})
	}
}
