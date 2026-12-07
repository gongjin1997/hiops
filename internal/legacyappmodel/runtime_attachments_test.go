package legacyappmodel

import (
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAppModelRuntimeAttachmentRoundTrip(t *testing.T) {
	db := modelDB(t)
	root := t.TempDir()
	const content = "source-backed CloudDragon fixture"
	const candidate = "owner/cloud/fixture.zip"
	digest := fmt.Sprintf("%x", md5.Sum([]byte(content)))
	for _, scope := range []string{"owner", "foreign"} {
		dir := filepath.Join(root, scope)
		if err := os.Mkdir(dir, 0750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "fixture.zip"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../foreign/fixture.zip", filepath.Join(root, "owner", "linked.zip")); err != nil {
		t.Fatal(err)
	}
	var listings, downloads atomic.Int32
	var wrongScope, wrongLink atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/runtime" || r.Method != "POST" || r.Header.Get("appid") != "owner" || r.Header.Get("userid") == "" {
			t.Error("invalid source-backed file action scope")
			http.Error(w, "", 400)
			return
		}
		var data document
		switch r.Header.Get("appkey") {
		case "list":
			if r.Header.Get("pageNum") != "1" || r.Header.Get("pageSize") != "10" ||
				r.Header.Get("source") != "CloudDragon" || r.Header.Get("bucketName") != "deploy-bucket" {
				t.Error("unexpected original list request headers")
			}
			if r.ContentLength > 0 {
				t.Error("original list request should have no body")
			}
			listings.Add(1)
			data = document{"status": "0000", "pageNum": 1, "pageSize": 10, "total": 1, "list": []document{{
				"filePath": candidate, "fileSize": len(content), "fileMd5": digest, "source": "CloudDragon",
				"privateSecret": "never-return",
			}}}
		case "download":
			downloads.Add(1)
			var body document
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.string("s3FilePath") != candidate || body.string("bucketName") != "deploy-bucket" {
				t.Error("unexpected original download request body")
			}
			scope := "owner"
			if wrongScope.Load() {
				scope = "foreign"
			}
			file := "fixture.zip"
			if wrongLink.Load() {
				file = "linked.zip"
			}
			data = document{"code": "200", "data": filepath.Join(root, scope, file)}
		default:
			t.Error("unregistered operation")
			http.Error(w, "", 400)
			return
		}
		_ = json.NewEncoder(w).Encode(document{"code": "200", "data": data})
	}))
	defer server.Close()
	provider, err := WithCloudRuntime(nil, server.URL+"/runtime", "", CloudCatalogSettings{
		AttachmentListKey: "list", AttachmentDownloadKey: "download", AttachmentBucket: "deploy-bucket", AttachmentRoot: root,
	})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = server.Client().Transport
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider, StorageSources{})
	call := appDeployFixture(t, mux)
	list := call("POST", FilePrefix+"/queryOpsManFiles", "owner", `{"source":"CloudDragon"}`, "200")
	items := list.objects("data")
	if list.string("pageNum") != "1" || list.string("total") != "1" || len(items) != 1 ||
		items[0].string("fileName") != "fixture.zip" || items[0]["privateSecret"] != nil || listings.Load() != 1 {
		t.Fatal("original CloudDragon catalog contract changed", list)
	}
	ref := items[0].string("sourceFilePath")
	download := fmt.Sprintf(`{"sourceFilePath":%q}`, ref)
	call("POST", FilePrefix+"/downLoadOpsManFiles", "foreign", download, "201")
	if downloads.Load() != 0 {
		t.Fatal("foreign app reached the download provider")
	}
	result := call("POST", FilePrefix+"/downLoadOpsManFiles", "owner", download, "200")
	id := result.string("targetPath")
	if !strings.HasPrefix(id, "LiveOpsFile:") || result.string("fileSize") != fmt.Sprint(len(content)) || result.string("fileMd5") != digest {
		t.Fatal("download did not create a verified local attachment", result)
	}
	wrongScope.Store(true)
	call("POST", FilePrefix+"/downLoadOpsManFiles", "owner", download, "201")
	wrongScope.Store(false)
	wrongLink.Store(true)
	call("POST", FilePrefix+"/downLoadOpsManFiles", "owner", download, "201")
	wrongLink.Store(false)
	call("POST", FilePrefix+"/downLoadOpsManFiles", "owner", strings.Replace(download, digest, strings.Repeat("0", 32), 1), "201")
	var stored string
	if err := db.QueryRow("SELECT payload->>'content' FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'='owner'",
		attachmentFamily, id).Scan(&stored); err != nil || stored != base64.StdEncoding.EncodeToString([]byte(content)) {
		t.Fatal("stored attachment differs from verified Runtime bytes", err)
	}
}
