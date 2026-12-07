package legacydelivery

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"liveops/internal/legacyobject"
	"strings"
	"testing"
)

func TestServiceCatalogContract(t *testing.T) {
	db := isolatedDB(t)
	origin := os.Getenv("ORACLE_OBJECT_ENDPOINT")
	options := Options{Storage: legacyobject.ObjectStore{Endpoint: origin, DefaultBucket: "projects", AccessKey: "fixture-id", SecretKey: "fixture-secret"}, Models: ModelGateway{Endpoint: origin + "/models", AppID: "fixture-app", UserID: "fixture-user", QueryKey: "query", ImportKey: "import"}}
	mux := http.NewServeMux()
	Register(mux, db, nil, options)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ends := []*endpoint{{base: srv.URL, controller: CatalogPrefix}}
	if j := os.Getenv("LIVEOPS_DELIVERY_JAVA_URL"); j != "" {
		ends = append(ends, &endpoint{base: j, controller: CatalogPrefix})
	}
	n := 0
	call := func(method, path string, input object, create, good bool) object {
		t.Helper()
		n++
		var actual object
		for _, e := range ends {
			out := e.request(t, method, path, input)
			if create && out["code"] == "200" {
				e.id = str(out["data"])
			}
			out = canonical(t, out, e.id).(map[string]any)
			if actual == nil {
				actual = out
			} else if !reflect.DeepEqual(actual, out) {
				t.Errorf("case %d %s %s\nGo %v\nrelease %v", n, method, path, actual, out)
			}
		}
		if (actual["code"] == "200") != good {
			t.Fatalf("case %d %s %s: %v", n, method, path, actual)
		}
		return actual
	}
	input := object{"serviceName": "网关", "serviceLevel": "2", "appId": "fixture", "templateMatch": "cluster", "deployType": "CCE", "testType": "GAIA,SCRIPT", "testScriptId": "probe", "startDelay": 4, "startTimeout": -1, "description": "配置"}
	call("POST", "", input, true, true)
	call("GET", "?pageNum=1&pageSize=4&keyword=cl.ster", nil, false, true)
	call("POST", "", input, false, false)
	call("POST", "", object{"serviceName": "网关", "serviceLevel": "1", "appId": "fixture"}, false, false)
	call("POST", "", object{"serviceName": "探针", "serviceLevel": "fail", "appId": "fixture"}, false, false)
	call("POST", "", object{"serviceName": "探针", "serviceLevel": "1", "appId": "fixture", "startDelay": 3601}, false, false)
	call("PUT", "", object{"id": "$id", "serviceName": "网关", "serviceLevel": "4", "appId": "fixture", "templateMatch": "cluster", "testInterval": 3, "description": ""}, false, true)
	v := call("GET", "?pageNum=1&pageSize=4&id=$id", nil, false, true)["data"].(map[string]any)["list"].([]any)[0].(map[string]any)
	if v["startDelay"] != nil || v["testScriptId"] != "" || v["deployType"] != "CCE" || v["testInterval"] != float64(3) || v["serviceListKey"] != "网关_fixture_cluster" {
		t.Fatal(v)
	}
	call("GET", "?pageNum=0&pageSize=5", nil, false, false)
	call("GET", "?pageNum=2&pageSize=3&keyword=absent", nil, false, true)
	var books [][]byte
	for _, e := range ends {
		req, _ := http.NewRequest("GET", e.base+CatalogPrefix+"/export/all", nil)
		req.Header.Set("userid", "delivery-test")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || !strings.Contains(res.Header.Get("Content-Disposition"), "serviceList.xlsx") {
			t.Fatal("invalid attachment", res.Header, err)
		}
		records, err := readBook(bytes.NewReader(raw))
		if err != nil || len(records) != 1 || records[0]["serviceName"] != "网关" || records[0]["testInterval"] != int64(3) {
			t.Fatalf("workbook: %v %v", records, err)
		}
		books = append(books, raw)
	}
	n++
	upload := func(e *endpoint, book []byte) object {
		t.Helper()
		var buf bytes.Buffer
		m := multipart.NewWriter(&buf)
		part, err := m.CreateFormFile("file", "services.xlsx")
		if err != nil {
			t.Fatal(err)
		}
		part.Write(book)
		m.Close()
		req, _ := http.NewRequest("POST", e.base+CatalogPrefix+"/import/file", &buf)
		req.Header.Set("Content-Type", m.FormDataContentType())
		req.Header.Set("userid", "delivery-test")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out object
		if err = json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for i, e := range ends {
		if out := upload(e, books[(i+1)%len(books)]); out["code"] != "200" {
			t.Fatalf("cross import %d: %v", i, out)
		}
	}
	n++
	mk := func(rows []object) []byte {
		buf, err := writeBook(rows)
		if err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	change := object{"serviceName": "网关", "serviceLevel": "7", "appId": "fixture", "templateMatch": "cluster", "startDelay": 12}
	for _, e := range ends {
		data := upload(e, mk([]object{change, {"serviceName": "错误", "serviceLevel": "3"}}))
		if data["code"] != "5000" || data["message"] != "所属应用不能为空" {
			t.Fatal(data)
		}
	}
	n++
	v = call("GET", "?pageNum=1&pageSize=4&id=$id", nil, false, true)["data"].(map[string]any)["list"].([]any)[0].(map[string]any)
	if v["serviceLevel"] != "4" {
		t.Fatal("partial import", v)
	}
	one := mk([]object{change})
	for _, e := range ends {
		if out := upload(e, one); out["code"] != "200" {
			t.Fatal(out)
		}
	}
	n++
	if file := os.Getenv("ORACLE_BOOK_FILE"); file != "" {
		if err := os.WriteFile(file, one, 0600); err != nil {
			t.Fatal(err)
		}
		call("POST", "/import/obs", object{"bucketName": "projects", "filePath": "services.xlsx"}, false, true)
		call("POST", "/script/query", object{"appId": "project", "pageNum": 3, "amName": "probe"}, false, true)
		call("POST", "/script/import?path=model.json&bucketName=projects", nil, false, true)
		call("POST", "/script/import?path=app.json", nil, false, false)
	}
	call("POST", "/script/import", nil, false, false)
	v = call("GET", "?pageNum=1&pageSize=4&id=$id", nil, false, true)["data"].(map[string]any)["list"].([]any)[0].(map[string]any)
	if v["serviceLevel"] != "7" || v["startDelay"] != float64(12) {
		t.Fatal(v)
	}
	replacement := mk([]object{{"serviceName": "队列", "serviceLevel": "2", "appId": "fixture"}})
	for _, e := range ends {
		if out := upload(e, replacement); out["code"] != "200" {
			t.Fatal(out)
		}
	}
	n++
	gone := call("GET", "?pageNum=1&pageSize=4&id=$id", nil, false, true)["data"].(map[string]any)
	if gone["total"] != float64(0) {
		t.Fatal(gone)
	}
	for _, e := range ends {
		res := e.request(t, "GET", "?pageNum=1&pageSize=10&serviceName="+url.QueryEscape("队列"), nil)
		e.id = str(res["data"].(map[string]any)["list"].([]any)[0].(map[string]any)["id"])
	}
	call("DELETE", "?id=$id", nil, false, true)
	call("GET", "?pageNum=1&pageSize=1", nil, false, true)
	call("DELETE", "", nil, false, false)
	t.Logf("%d service catalog scenarios, %d independent implementations; workbook files exchanged", n, len(ends))
}
