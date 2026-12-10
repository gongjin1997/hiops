package delivery_test

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/delivery"
	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/wire"
	"hiops/internal/objectstore"
)

func TestParameterImportSourceDirectoryReplacement(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "mounted")
	file := "config.json"
	populate := func(key string) {
		t.Helper()
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file), []byte(`[{"mapping":"fixture","name":"`+key+`","value":"fixture"}]`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	populate("first")
	opts := delivery.Options{VersionSourceDir: dir}
	original := delivery.ParameterImportSourceID(dir, "")
	if rows, err := parameter.ReadParameterFileFrom(t.Context(), opts, file, original); err != nil || len(rows) != 1 || wire.Str(rows[0]["keyName"]) != "first" {
		t.Fatal("original mount could not supply its accepted work", err)
	}
	if err := os.Rename(dir, filepath.Join(base, "previous")); err != nil {
		t.Fatal(err)
	}
	populate("second")
	if _, err := parameter.ReadParameterFileFrom(t.Context(), opts, file, original); err == nil {
		t.Fatal("queued import read a replacement directory at the same path")
	}
	current := delivery.ParameterImportSourceID(dir, "")
	if current == original {
		t.Fatal("replacement mount kept the original physical identity")
	}
	if rows, err := parameter.ReadParameterFileFrom(t.Context(), opts, file, current); err != nil || len(rows) != 1 || wire.Str(rows[0]["keyName"]) != "second" {
		t.Fatal("newly bound import did not see its source", err)
	}
}

func TestProjectImportSelectionAndFileRoundTrip(t *testing.T) {
	root := t.TempDir()
	relative := "1.2.3/deploy_project/project.json"
	body := []byte("{\"name\":\"工程\"}\n")
	for _, name := range []string{relative, "1.2.3/other/ignored.json", "1.2.3/deploy_project/ignored.txt"} {
		f := filepath.Join(root, name)
		if e := os.MkdirAll(filepath.Dir(f), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(f, body, 0600); e != nil {
			t.Fatal(e)
		}
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS reader:") {
			http.Error(w, "missing signature", 401)
			return
		}
		if r.URL.Query().Get("list-type") != "" {
			type prefix struct {
				P string `xml:"Prefix"`
			}
			type entry struct {
				Key  string `xml:"Key"`
				When string `xml:"LastModified"`
			}
			listing := struct {
				Truncated bool     `xml:"IsTruncated"`
				XMLName   xml.Name `xml:"ListBucketResult"`
				Dirs      []prefix `xml:"CommonPrefixes"`
				Files     []entry  `xml:"Contents"`
			}{}
			switch r.URL.Query().Get("prefix") {
			case "":
				listing.Dirs = []prefix{{"1.2.3/"}}
			case "1.2.3/":
				listing.Dirs = []prefix{{"1.2.3/deploy_project/"}, {"1.2.3/other/"}}
			case "1.2.3/deploy_project/":
				listing.Files = []entry{{relative, "2025-02-01T03:00:00Z"}, {"1.2.3/deploy_project/ignored.txt", "2025-02-04T00:00:00Z"}}
			}
			xml.NewEncoder(w).Encode(listing)
			return
		}
		if r.URL.Path == "/source/"+relative {
			w.Write(body)
		} else {
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()
	for _, opts := range []delivery.Options{{VersionSourceDir: root}, {Storage: objectstore.ObjectStore{Endpoint: provider.URL, DefaultBucket: "source", AccessKey: "reader", SecretKey: "fixture"}}} {
		mux := http.NewServeMux()
		artifact.RegisterProjectFiles(mux, nil, opts)
		do := func(method, path string, in wire.Object) *httptest.ResponseRecorder {
			data, _ := json.Marshal(in)
			r := httptest.NewRequest(method, path, bytes.NewReader(data))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			return w
		}
		var found struct {
			Code string                  `json:"code"`
			Data []artifact.TemplateFile `json:"data"`
		}
		if err := json.Unmarshal(do("POST", artifact.ProjectImportSelectionPath, wire.Object{}).Body.Bytes(), &found); err != nil || found.Code != "200" || len(found.Data) != 1 || found.Data[0].ObjectKey != relative {
			_, cause := artifact.ProjectDefinitions(t.Context(), opts)
			t.Fatalf("selection (kitMount=%t) %+v %v, storage: %v", opts.VersionSourceDir != "", found, err, cause)
		}
		view := do("POST", delivery.FilePreviewPath, wire.Object{"bucketName": found.Data[0].BucketName, "path": relative})
		var preview wire.Result
		if err := json.Unmarshal(view.Body.Bytes(), &preview); err != nil || preview.Data != string(body) {
			t.Fatalf("view %s %v", view.Body, err)
		}
		dl := do("GET", artifact.FileDownloadPath+"?bucketName="+found.Data[0].BucketName+"&path="+relative, nil)
		content, _ := io.ReadAll(dl.Result().Body)
		if !bytes.Equal(content, body) || !strings.Contains(dl.Header().Get("Content-Disposition"), "project.json") {
			t.Fatal("download", dl.Body)
		}
		invalid := do("POST", delivery.FilePreviewPath, wire.Object{"path": "../outside", "bucketName": "source"})
		if !strings.Contains(invalid.Body.String(), "\"5000\"") {
			t.Fatal("escaped source root")
		}
	}
}
