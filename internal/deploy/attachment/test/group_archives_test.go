package attachment_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/deploy/attachment"
	"hiops/internal/deploy/contract"
)

func TestAppModelGroupArchiveRoundTrip(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	registerAttachmentMux(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	base := call("POST", contract.Prefix+"/save", "owner", `{"amName":"Base","amVersion":"1","amType":"app","share":"N","steps":[{"stepType":"startStep","stepName":"启动"}]}`, "200").String("data")
	cluster := call("POST", contract.Prefix+"/save", "owner", fmt.Sprintf(`{"amName":"Cluster","amVersion":"1","amType":"cluster","share":"N","steps":[{"stepType":"app","amType":"app","stepName":"依赖","amId":%q,"stepParams":[]}]}`, base), "200").String("data")
	group := fmt.Sprintf(`{"groupName":"归档组","serviceName":"service","microService":"component","groupVersion":"1","amMembers":[{"amId":%q,"aliaName":"component"}]}`, cluster)
	call("POST", contract.GroupPrefix+"/save", "owner", group, "200")
	groupID := call("POST", contract.GroupPrefix+"/query", "owner", "{}", "200").Objects("data")[0].String("id")
	idBody := fmt.Sprintf(`{"id":%q}`, groupID)
	call("POST", contract.GroupPrefix+"/export", "foreign", idBody, "201")
	res := call("POST", contract.GroupPrefix+"/export", "owner", idBody, "200")
	size := int(res["data"].(map[string]any)["size"].(float64))
	call("POST", contract.GroupPrefix+"/export", "owner", idBody, "200")
	request := func(method, path, app, input string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(input))
		r.Header.Set("appid", app)
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		return w
	}
	rangePath := fmt.Sprintf("%s/dwnloadsFIleSlice/%s", contract.GroupPrefix, groupID)
	if got := request("GET", rangePath+"/0/4", "foreign", "").Code; got != 404 {
		t.Fatal(got)
	}
	a := request("GET", rangePath+"/0/4", "owner", "")
	b := request("GET", fmt.Sprintf("%s/4/%d", rangePath, size+20), "owner", "")
	if a.Code != 200 || b.Code != 200 || len(a.Body.Bytes()) != 4 || len(b.Body.Bytes()) != size-4 {
		t.Fatal(a.Code, b.Code, a.Body.Len(), b.Body.Len())
	}
	zip := append(a.Body.Bytes(), b.Body.Bytes()...)
	decoded, err := attachment.ReadTemplateArchive(zip)
	if err != nil || len(decoded.Files) != 3 {
		t.Fatal(decoded.Files, err)
	}
	j := request("POST", contract.GroupPrefix+"/export/json", "owner", idBody)
	var jsonGroup contract.Document
	if err := json.Unmarshal(j.Body.Bytes(), &jsonGroup); err != nil || len(jsonGroup.Objects("appMemberArray")) != 2 {
		t.Fatal(jsonGroup, err)
	}
	upload := func(path string, raw []byte, code string) {
		t.Helper()
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		p, err := mw.CreateFormFile("file", "group.zip")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.Write(raw); err != nil {
			t.Fatal(err)
		}
		if err = mw.Close(); err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, contract.GroupPrefix+path, &body)
		request.Header.Set("Content-Type", mw.FormDataContentType())
		request.Header.Set("appid", "importer")
		request.Header.Set("userid", "owner-user")
		w := httptest.NewRecorder()
		m.ServeHTTP(w, request)
		var result contract.Document
		if err = json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.String("code") != code {
			t.Fatalf("upload: %s %v", w.Body.String(), err)
		}
	}
	upload("/importPackage/transfer/0/0", zip[:4], "200")
	upload("/importPackage/transfer/1/1", zip[4:], "200")
	upload("/importPackage/transfer/1/1", zip[4:], "200")
	upload("/importPackage/repeated/0/1", zip, "201")
	imported := call("POST", contract.GroupPrefix+"/query", "importer", "{}", "200").Objects("data")[0]
	if imported.String("id") == groupID || imported.Objects("amMembers")[0].String("amId") == cluster {
		t.Fatal(imported)
	}
	importedClusterID := imported.Objects("amMembers")[0].String("amId")
	ref := call("POST", contract.Prefix+"/query", "importer", fmt.Sprintf(`{"amId":%q}`, importedClusterID), "200").Objects("data")[0].Objects("steps")[0]
	if ref.String("amId") == base || ref.String("amName") != "Base" {
		t.Fatal(ref)
	}
	call("POST", contract.Prefix+"/update", "owner", fmt.Sprintf(`{"amId":%q,"amName":"BaseUpdated","steps":[{"stepType":"startStep","stepName":"启动"}]}`, base), "200")
	if got := request("GET", rangePath+"/0/4", "owner", "").Code; got != 404 {
		t.Fatal("transitive archive remained stale", got)
	}
}
