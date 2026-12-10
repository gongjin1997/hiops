package attachment_test

import (
	"fmt"
	"hiops/internal/httpx"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/objectstore"

	"hiops/internal/deploy/contract"
)

func TestAppModelObjectAttachmentDownload(t *testing.T) {
	db := modelDB(t)
	var requests atomic.Int32
	const key = httpx.LegacyTemplateReleaseRoot + "/v1/owner/templates/files/report.txt"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != "GET" || r.URL.Path != "/templates/"+key || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS fixture:") {
			t.Error("incorrect signed attachment request")
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, "report")
	}))
	defer server.Close()
	mux := http.NewServeMux()
	store := objectstore.ObjectStore{Endpoint: server.URL, DefaultBucket: "templates", AccessKey: "fixture", SecretKey: "test-secret"}
	registerAttachmentMuxWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, nil, store)
	call := appDeployFixture(t, mux)
	const route = contract.FilePrefix + "/downLoadOpsManFiles"
	const digest = "e98d2f001da5678b39482efbdf5770dc"
	request := fmt.Sprintf(`{"sourceFilePath":%q}`, "6:"+digest+":S3File:"+key)
	call("POST", route, "foreign", request, "201")
	call("POST", route, "owner", strings.Replace(request, "v1/owner", "v1/foreign", 1), "201")
	call("POST", route, "owner", strings.Replace(request, ":S3File:", ":"+httpx.LegacyExternalArtifactSource+":", 1), "201")
	if requests.Load() != 0 {
		t.Fatal(requests.Load())
	}
	call("POST", route, "owner", strings.Replace(request, digest, strings.Repeat("a", 32), 1), "201")
	out := call("POST", route, "owner", request, "200")
	ref := out.String("targetPath")
	if !strings.HasPrefix(ref, httpx.LegacyFileScheme) || out.String("sourceFilePath") != key || out["fileSize"] != float64(6) {
		t.Fatal(out)
	}
	if got := call("POST", route, "owner", request, "200").String("targetPath"); got != ref {
		t.Fatal(got, ref)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM software_artifacts WHERE artifact_type='template_attachment' AND id=$1`, ref).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	call("POST", contract.Prefix+"/save", "owner", fmt.Sprintf(`{"amName":"附件源","amVersion":"1","amType":"app","share":"N",
"steps":[{"stepType":"sendFile","stepName":"传输","filePath":%q}]}`, ref), "200")
}
