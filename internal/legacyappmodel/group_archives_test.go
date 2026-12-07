package legacyappmodel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAppModelGroupArchiveRoundTrip(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	Register(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	base := call("POST", Prefix+"/save", "owner", `{"amName":"Base","amVersion":"1","amType":"app","share":"N","steps":[{"stepType":"startStep","stepName":"启动"}]}`, "200").string("data")
	cluster := call("POST", Prefix+"/save", "owner", fmt.Sprintf(`{"amName":"Cluster","amVersion":"1","amType":"cluster","share":"N","steps":[{"stepType":"app","amType":"app","stepName":"依赖","amId":%q,"stepParams":[]}]}`, base), "200").string("data")
	group := fmt.Sprintf(`{"groupName":"归档组","serviceName":"service","microService":"component","groupVersion":"1","amMembers":[{"amId":%q,"aliaName":"component"}]}`, cluster)
	call("POST", GroupPrefix+"/save", "owner", group, "200")
	groupID := call("POST", GroupPrefix+"/query", "owner", "{}", "200").objects("data")[0].string("id")
	idBody := fmt.Sprintf(`{"id":%q}`, groupID)
	call("POST", GroupPrefix+"/export", "foreign", idBody, "201")
	res := call("POST", GroupPrefix+"/export", "owner", idBody, "200")
	size := int(res["data"].(map[string]any)["size"].(float64))
	call("POST", GroupPrefix+"/export", "owner", idBody, "200")
	request := func(method, path, app, input string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(input))
		r.Header.Set("appid", app)
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		return w
	}
	rangePath := fmt.Sprintf("%s/dwnloadsFIleSlice/%s", GroupPrefix, groupID)
	if got := request("GET", rangePath+"/0/4", "foreign", "").Code; got != 404 {
		t.Fatal(got)
	}
	a := request("GET", rangePath+"/0/4", "owner", "")
	b := request("GET", fmt.Sprintf("%s/4/%d", rangePath, size+20), "owner", "")
	if a.Code != 200 || b.Code != 200 || len(a.Body.Bytes()) != 4 || len(b.Body.Bytes()) != size-4 {
		t.Fatal(a.Code, b.Code, a.Body.Len(), b.Body.Len())
	}
	zip := append(a.Body.Bytes(), b.Body.Bytes()...)
	decoded, err := readTemplateArchive(zip)
	if err != nil || len(decoded.files) != 3 {
		t.Fatal(decoded.files, err)
	}
	j := request("POST", GroupPrefix+"/export/json", "owner", idBody)
	var jsonGroup document
	if err := json.Unmarshal(j.Body.Bytes(), &jsonGroup); err != nil || len(jsonGroup.objects("appMemberArray")) != 2 {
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
		request := httptest.NewRequest(http.MethodPost, GroupPrefix+path, &body)
		request.Header.Set("Content-Type", mw.FormDataContentType())
		request.Header.Set("appid", "importer")
		request.Header.Set("userid", "owner-user")
		w := httptest.NewRecorder()
		m.ServeHTTP(w, request)
		var result document
		if err = json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.string("code") != code {
			t.Fatalf("upload: %s %v", w.Body.String(), err)
		}
	}
	upload("/importPackage/transfer/0/0", zip[:4], "200")
	upload("/importPackage/transfer/1/1", zip[4:], "200")
	upload("/importPackage/transfer/1/1", zip[4:], "200")
	upload("/importPackage/repeated/0/1", zip, "201")
	imported := call("POST", GroupPrefix+"/query", "importer", "{}", "200").objects("data")[0]
	if imported.string("id") == groupID || imported.objects("amMembers")[0].string("amId") == cluster {
		t.Fatal(imported)
	}
	importedClusterID := imported.objects("amMembers")[0].string("amId")
	ref := call("POST", Prefix+"/query", "importer", fmt.Sprintf(`{"amId":%q}`, importedClusterID), "200").objects("data")[0].objects("steps")[0]
	if ref.string("amId") == base || ref.string("amName") != "Base" {
		t.Fatal(ref)
	}
	call("POST", Prefix+"/update", "owner", fmt.Sprintf(`{"amId":%q,"amName":"BaseUpdated","steps":[{"stepType":"startStep","stepName":"启动"}]}`, base), "200")
	if got := request("GET", rangePath+"/0/4", "owner", "").Code; got != 404 {
		t.Fatal("transitive archive remained stale", got)
	}
}
