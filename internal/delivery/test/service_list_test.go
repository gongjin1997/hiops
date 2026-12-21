package delivery_test

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/store"
	delivery "hiops/internal/testkit/trackone"
)

func TestServiceCatalogContract(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(store.EnvTableRenamesDDL); err != nil {
		t.Fatal(err)
	}
	options := wire.Options{Storage: objectstore.ObjectStore{DefaultBucket: "projects", AccessKey: "fixture-id", SecretKey: "fixture-secret"}}
	mux := http.NewServeMux()
	delivery.Register(mux, db, nil, options)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ends := []*endpoint{{base: srv.URL, controller: preparation.CatalogPrefix}}
	n := 0
	call := func(method, path string, input wire.Object, create, good bool) wire.Object {
		t.Helper()
		n++
		var actual wire.Object
		for _, e := range ends {
			out := e.request(t, method, path, input)
			if create && out["code"] == "200" {
				e.id = wire.Str(out["data"])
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
	input := wire.Object{"serviceName": "网关", "serviceLevel": "2", "appId": "fixture", "templateMatch": "cluster", "deployType": httpx.LegacyDeployTypeContainer, "testType": httpx.LegacyProbeType + ",SCRIPT", "testScriptId": "probe", "startDelay": 4, "startTimeout": -1, "description": "配置"}
	call("POST", "", input, true, true)
	call("GET", "?pageNum=1&pageSize=4&keyword=cl.ster", nil, false, true)
	call("POST", "", input, false, false)
	call("POST", "", wire.Object{"serviceName": "网关", "serviceLevel": "1", "appId": "fixture"}, false, false)
	call("POST", "", wire.Object{"serviceName": "探针", "serviceLevel": "fail", "appId": "fixture"}, false, false)
	call("POST", "", wire.Object{"serviceName": "探针", "serviceLevel": "1", "appId": "fixture", "startDelay": 3601}, false, false)
	call("PUT", "", wire.Object{"id": "$id", "serviceName": "网关", "serviceLevel": "4", "appId": "fixture", "templateMatch": "cluster", "testInterval": 3, "description": ""}, false, true)
	v := call("GET", "?pageNum=1&pageSize=4&id=$id", nil, false, true)["data"].(map[string]any)["list"].([]any)[0].(map[string]any)
	if v["startDelay"] != nil || v["testScriptId"] != "" || v["deployType"] != httpx.LegacyDeployTypeContainer || v["testInterval"] != float64(3) || v["serviceListKey"] != "网关_fixture_cluster" {
		t.Fatal(v)
	}
	call("GET", "?pageNum=0&pageSize=5", nil, false, false)
	call("GET", "?pageNum=2&pageSize=3&keyword=absent", nil, false, true)
	var books [][]byte
	for _, e := range ends {
		req, _ := http.NewRequest("GET", e.base+preparation.CatalogPrefix+"/export/all", nil)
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
		records, err := preparation.ReadBook(bytes.NewReader(raw))
		if err != nil || len(records) != 1 || records[0]["serviceName"] != "网关" || records[0]["testInterval"] != int64(3) {
			t.Fatalf("workbook: %v %v", records, err)
		}
		books = append(books, raw)
	}
	n++
	upload := func(e *endpoint, book []byte) wire.Object {
		t.Helper()
		var buf bytes.Buffer
		m := multipart.NewWriter(&buf)
		part, err := m.CreateFormFile("file", "services.xlsx")
		if err != nil {
			t.Fatal(err)
		}
		part.Write(book)
		m.Close()
		req, _ := http.NewRequest("POST", e.base+preparation.CatalogPrefix+"/import/file", &buf)
		req.Header.Set("Content-Type", m.FormDataContentType())
		req.Header.Set("userid", "delivery-test")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out wire.Object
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
	mk := func(rows []wire.Object) []byte {
		buf, err := preparation.WriteBook(rows)
		if err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	change := wire.Object{"serviceName": "网关", "serviceLevel": "7", "appId": "fixture", "templateMatch": "cluster", "startDelay": 12}
	for _, e := range ends {
		data := upload(e, mk([]wire.Object{change, {"serviceName": "错误", "serviceLevel": "3"}}))
		if data["code"] != "5000" || data["message"] != "所属应用不能为空" {
			t.Fatal(data)
		}
	}
	n++
	v = call("GET", "?pageNum=1&pageSize=4&id=$id", nil, false, true)["data"].(map[string]any)["list"].([]any)[0].(map[string]any)
	if v["serviceLevel"] != "4" {
		t.Fatal("partial import", v)
	}
	one := mk([]wire.Object{change})
	for _, e := range ends {
		if out := upload(e, one); out["code"] != "200" {
			t.Fatal(out)
		}
	}
	v = call("GET", "?pageNum=1&pageSize=4&id=$id", nil, false, true)["data"].(map[string]any)["list"].([]any)[0].(map[string]any)
	if v["serviceLevel"] != "7" || v["startDelay"] != float64(12) {
		t.Fatal(v)
	}
	replacement := mk([]wire.Object{{"serviceName": "队列", "serviceLevel": "2", "appId": "fixture"}})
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
		e.id = wire.Str(res["data"].(map[string]any)["list"].([]any)[0].(map[string]any)["id"])
	}
	call("DELETE", "?id=$id", nil, false, true)
	call("GET", "?pageNum=1&pageSize=1", nil, false, true)
	call("DELETE", "", nil, false, false)
	t.Logf("%d service catalog scenarios, %d independent implementations; workbook files exchanged", n, len(ends))
}
