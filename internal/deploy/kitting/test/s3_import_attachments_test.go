package kitting_test

import (
	"crypto/md5"
	"fmt"
	"hiops/internal/httpx"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/objectstore"

	"hiops/internal/deploy/attachment"
	"hiops/internal/deploy/contract"
)

func TestAppModelJSONBundleImportAttachments(t *testing.T) {
	db := modelDB(t)
	const key = httpx.LegacyTemplateReleaseRoot + "/v1/owner/templates/files/payload.txt"
	const content = "original provider bytes"
	validRef := fmt.Sprintf("%d:%x:S3File:%s", len(content), md5.Sum([]byte(content)), key)
	makeTemplate := func(id, ref string) string {
		return fmt.Sprintf(`{"amId":%q,"amName":%q,"amVersion":"1","amType":"app",
"steps":[{"stepType":"sendFile","stepName":"附件","filePath":%q}]}`, id, id, ref)
	}
	models := map[string]string{
		"owner/valid.json":    makeTemplate("valid", validRef),
		"owner/short.json":    makeTemplate("short", "S3File:"+key),
		"owner/mismatch.json": makeTemplate("mismatch", fmt.Sprintf("%d:%s:S3File:%s", len(content), strings.Repeat("a", 32), key)),
		"owner/foreign.json":  makeTemplate("foreign", "S3File:other/private.txt"),
	}
	var fileRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS test:") {
			t.Error("expected signed object-store request")
			http.Error(w, "", http.StatusBadRequest)
			return
		}
		object := strings.TrimPrefix(r.URL.Path, "/templates/")
		if object == key {
			fileRequests.Add(1)
			_, _ = fmt.Fprint(w, content)
			return
		}
		if model, exists := models[object]; exists {
			_, _ = fmt.Fprint(w, model)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	mux := http.NewServeMux()
	store := objectstore.ObjectStore{Endpoint: server.URL, DefaultBucket: "templates", AccessKey: "test", SecretKey: "test-secret"}
	registerKittingMuxWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, nil, store)
	call := appDeployFixture(t, mux)
	const route = contract.FilePrefix + "/upLoadAppModel/json"
	call("POST", route, "owner", `{"jsonPath":"owner/foreign.json"}`, "201")
	if fileRequests.Load() != 0 {
		t.Fatal("file fetch escaped the current application")
	}
	call("POST", route, "owner", `{"jsonPath":"owner/mismatch.json"}`, "201")
	if rows := call("POST", contract.Prefix+"/query", "owner", `{}`, "200").Objects("data"); len(rows) != 0 {
		t.Fatal("invalid attachment created a template")
	}
	for _, id := range []string{"valid", "short"} {
		call("POST", route, "owner", fmt.Sprintf(`{"jsonPath":"owner/%s.json"}`, id), "200")
		req := httptest.NewRequest("POST", contract.FilePrefix+"/downLoadAppModel", strings.NewReader(fmt.Sprintf(`{"amId":%q}`, id)))
		req.Header.Set("appid", "owner")
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, req)
		archive, err := attachment.ReadTemplateArchive(out.Body.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		entry := archive.Doc.Objects("steps")[0].String("filePath")
		if string(archive.Files[entry]) != content {
			t.Fatal("imported attachment did not round-trip through template export")
		}
	}
}
