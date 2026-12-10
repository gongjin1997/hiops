package attachment_test

import (
	"fmt"
	"hiops/internal/httpx"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/objectstore"

	"hiops/internal/deploy/contract"
)

func TestAppModelObjectAttachmentListing(t *testing.T) {
	db := modelDB(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS fixture:") {
			t.Error("missing signed object request")
			http.Error(w, "", http.StatusBadRequest)
			return
		}
		if r.URL.Path == "/files/" {
			const head = "<ListBucketResult><IsTruncated>false</IsTruncated>"
			const tail = "</ListBucketResult>"
			switch r.URL.Query().Get("prefix") {
			case "owner/":
				_, _ = fmt.Fprint(w, head+"<CommonPrefixes><Prefix>owner/ManualUpload/</Prefix></CommonPrefixes>"+tail)
			case "owner/ManualUpload/":
				_, _ = fmt.Fprint(w, head+"<Contents><Key>owner/ManualUpload/a.txt</Key></Contents><Contents><Key>owner/ManualUpload/b.txt</Key></Contents>"+tail)
			case "outside/":
				_, _ = fmt.Fprint(w, head+tail)
			default:
				t.Error("unexpected prefix")
				http.NotFound(w, r)
			}
			return
		}
		switch r.URL.Path {
		case "/files/owner/ManualUpload/a.txt":
			_, _ = fmt.Fprint(w, "first")
		case "/files/owner/ManualUpload/b.txt":
			_, _ = fmt.Fprint(w, "second")
		default:
			t.Error("unexpected object key")
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	mux := http.NewServeMux()
	store := objectstore.ObjectStore{Endpoint: server.URL, DefaultBucket: "files", AccessKey: "fixture", SecretKey: "test-secret"}
	registerAttachmentMuxWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, nil, store)
	call := appDeployFixture(t, mux)
	const route = contract.FilePrefix + "/queryOpsManFiles"
	response := call("POST", route, "owner", `{"source":"ManualUpload","pageNum":2,"pageSize":1}`, "200")
	rows := response.Objects("data")
	if response["total"] != float64(2) || response["pageNum"] != float64(2) || len(rows) != 1 || rows[0].String("fileName") != "b.txt" {
		t.Fatal(response)
	}
	reference := rows[0].String("sourceFilePath")
	if !strings.HasPrefix(reference, "6:") || !strings.HasSuffix(reference, ":S3File:owner/ManualUpload/b.txt") {
		t.Fatal(reference)
	}
	receipt := call("POST", contract.FilePrefix+"/downLoadOpsManFiles", "owner", fmt.Sprintf(`{"sourceFilePath":%q}`, reference), "200")
	if !strings.HasPrefix(receipt.String("targetPath"), httpx.LegacyFileScheme) {
		t.Fatal(receipt)
	}
	if resp := call("POST", route, "owner", `{"name":"a.txt"}`, "200"); len(resp.Objects("data")) != 1 || resp.Objects("data")[0].String("fileName") != "a.txt" {
		t.Fatal(resp)
	}
	if resp := call("POST", route, "outside", `{}`, "200"); resp["total"] != float64(0) {
		t.Fatal(resp)
	}
	rejected := call("POST", route, "owner", `{"source":"`+httpx.LegacyExternalArtifactSource+`"}`, "201")
	if !strings.Contains(rejected.String("msg"), "已移除外部制品库来源") {
		t.Fatalf("expected retired external artifact repo error, got %+v", rejected)
	}
	call("POST", route, "owner", `{"source":"UnknownExternal"}`, "201")
	call("POST", route, "owner", `{"source":"S3File"}`, "200")
	call("POST", route, "owner", `{"pageNum":1,"pageSize":101}`, "201")
	if !contract.IsRead(httptest.NewRequest(http.MethodPost, route, nil)) {
		t.Fatal("authorized viewers must be able to read the object catalog")
	}
}
