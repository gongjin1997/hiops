package legacydelivery

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"liveops/internal/legacyobject"
)

type preparationClient struct {
	base string
	ids  map[string]string
}
type preparationSuite struct {
	t       *testing.T
	clients []preparationClient
	checks  int
}

func provisionPreparation(t *testing.T) (*sql.DB, *httptest.Server) {
	t.Helper()
	db := isolatedDB(t)
	if _, err := db.Exec(PreparationSchema); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	store := legacyobject.ObjectStore{Endpoint: os.Getenv("ORACLE_OBJECT_ENDPOINT"), AccessKey: "fixture-id", SecretKey: "fixture-secret", DefaultBucket: "projects"}
	Register(mux, db, nil, Options{Storage: store})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return db, server
}

func seedPreparation(t *testing.T, db *sql.DB) {
	t.Helper()
	fixture, err := os.ReadFile("testdata/preparation_fixture.sql")
	if err != nil {
		t.Fatal(err)
	}
	names := regexp.MustCompile(`\bdeploy_(project|progress|service_log|service_history|service_list|config|parameter_version|service_specification)\b`)
	if _, err := db.Exec(names.ReplaceAllString(string(fixture), "legacy_deploy_${1}")); err != nil {
		t.Fatal(err)
	}
}

func (c preparationClient) send(t *testing.T, method, path, contentType string, body io.Reader) ([]byte, http.Header) {
	t.Helper()
	for key, id := range c.ids {
		path = strings.ReplaceAll(path, "$"+key, url.QueryEscape(id))
	}
	r, err := http.NewRequest(method, c.base+path, body)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("userid", "delivery-test")
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	res, err := (&http.Client{Timeout: 12 * time.Second}).Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("%s %s status %d: %.400s (%v)", method, path, res.StatusCode, raw, err)
	}
	return raw, res.Header
}

func (c preparationClient) json(t *testing.T, method, path string, in any) object {
	t.Helper()
	var body io.Reader
	if in != nil {
		raw, _ := json.Marshal(in)
		text := string(raw)
		for key, id := range c.ids {
			text = strings.ReplaceAll(text, "$"+key, id)
		}
		body = strings.NewReader(text)
	}
	raw, _ := c.send(t, method, path, "application/json", body)
	var out object
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("invalid JSON %s %s: %.500q, %v", method, path, raw, err)
	}
	return out
}

func (p *preparationSuite) compare(method, path string, in any, id, code string) object {
	p.t.Helper()
	p.checks++
	var first object
	for _, c := range p.clients {
		out := c.json(p.t, method, path, in)
		if out["code"] != code {
			p.t.Fatalf("case %d %s %s wanted %s, got %v from %s", p.checks, method, path, code, out, c.base)
		}
		if id != "" {
			c.ids[id] = str(out["data"])
		}
		out = cleanPreparation(out, c.ids).(object)
		if first == nil {
			first = out
		} else if !reflect.DeepEqual(first, out) {
			p.t.Errorf("case %d %s %s\nGo %s\nrelease %s", p.checks, method, path, document(first), document(out))
		}
	}
	return first
}

func cleanPreparation(v any, ids map[string]string) any {
	switch x := v.(type) {
	case []any:
		for i := range x {
			x[i] = cleanPreparation(x[i], ids)
		}
	case object:
		if _, seen := x["versionTime"]; seen {
			if str(x["versionTime"]) == str(x["batchId"]) {
				x["batchId"] = "<batch-clock>"
			}
			x["versionTime"] = "<version-clock>"
			if x["versionTag"] == "project" {
				x["id"] = "<snapshot>"
			}
		}
		if str(x["serviceId"]) == "deploy-b" && x["projectId"] == "prep-fixture" {
			x["id"] = "<fresh-task>"
		}
		for k, y := range x {
			switch k {
			case "beginTime", "createdTime", "lastUpdatedTime":
				if y != nil {
					x[k] = "<time>"
				}
			case "deployParameter", "deployResult", "startResult", "dialingTest", "callbackParameter", "deployHistory":
				var d any
				if raw, ok := y.(string); ok && json.Unmarshal([]byte(raw), &d) == nil {
					x[k] = cleanPreparation(d, ids)
				}
			default:
				x[k] = cleanPreparation(y, ids)
			}
		}
	case string:
		for id, value := range ids {
			if value != "" && x == value {
				return "<" + id + ">"
			}
		}
	}
	return v
}

func (p *preparationSuite) export(path, name string, cols []column, assert func([]object)) [][]byte {
	p.t.Helper()
	p.checks++
	var books [][]byte
	for _, c := range p.clients {
		book, header := c.send(p.t, "GET", path, "", nil)
		if !strings.Contains(header.Get("Content-Disposition"), name+".xlsx") {
			p.t.Fatalf("missing %s attachment: %.250s", name, book)
		}
		rows, err := preparationBookRows(bytes.NewReader(book), cols)
		if err != nil {
			p.t.Fatal(err)
		}
		assert(rows)
		books = append(books, book)
	}
	return books
}

func (p *preparationSuite) upload(path string, books [][]byte, code string) {
	p.t.Helper()
	p.checks++
	var first object
	for i, c := range p.clients {
		var buf bytes.Buffer
		m := multipart.NewWriter(&buf)
		part, err := m.CreateFormFile("file", "fixture.xlsx")
		if err != nil {
			p.t.Fatal(err)
		}
		_, _ = part.Write(books[i%len(books)])
		_ = m.Close()
		raw, _ := c.send(p.t, "POST", path, m.FormDataContentType(), &buf)
		var out object
		if err := json.Unmarshal(raw, &out); err != nil || out["code"] != code {
			p.t.Fatalf("upload %s wanted %s got %.350q (%v)", path, code, raw, err)
		}
		if first == nil {
			first = out
		} else if !reflect.DeepEqual(first, out) {
			p.t.Errorf("upload %s\nGo %s\nrelease %s", path, document(first), document(out))
		}
	}
}

func TestPreparationParity(t *testing.T) {
	db, srv := provisionPreparation(t)
	seedPreparation(t, db)
	p := preparationSuite{t: t, clients: []preparationClient{{srv.URL, map[string]string{}}}}
	if origin := os.Getenv("LIVEOPS_PREPARATION_JAVA_URL"); origin != "" {
		p.clients = append(p.clients, preparationClient{origin, map[string]string{}})
	}
	const page = "?pageNum=1&pageSize=20"
	dict := ConfigPrefix
	params := ParameterPrefix
	logs := ServicePrefix + "/log"
	init := ServicePrefix + "/init"
	q := "?projectId=prep-fixture"
	p.compare("GET", dict+page+"&keyFuzzy=version", nil, "", "200")
	p.compare("GET", dict+"?pageNum=0&pageSize=20", nil, "", "5000")
	p.compare("POST", dict, object{"type": "text", "key": "no-parent"}, "", "5000")
	p.compare("POST", dict, object{"pid": "0", "type": "text", "key": "bad/key"}, "", "5000")
	p.compare("POST", dict, object{"pid": "0", "type": "text", "key": "tree.parent", "value": "A", "extValue1": "preserved"}, "parent", "200")
	p.compare("POST", dict, object{"pid": "$parent", "type": "text", "key": "tree.child", "value": "B"}, "child", "200")
	p.compare("GET", dict+page+"&pid=$parent", nil, "", "200")
	p.compare("POST", dict, object{"pid": "0", "type": "text", "key": "tree.parent"}, "", "5000")
	p.compare("PUT", dict, object{"id": "$parent", "pid": "0", "type": "text", "key": "tree.parent", "value": "changed", "extValue1": ""}, "", "200")
	p.compare("PUT", dict, object{"id": "$child", "pid": "$parent", "type": "text", "key": "tree.parent"}, "", "5000")
	x := p.compare("GET", dict+page+"&id=$parent", nil, "", "200")
	if asObject(asObject(x["data"])["list"].([]any)[0])["extValue1"] != "preserved" {
		t.Fatal("empty extension cleared existing information")
	}
	p.export(dict+"/export/all", "dataDictionary", dictionaryColumns, func(rows []object) {
		if len(rows) != 4 || rows[0]["key"] != "M1.Template-A.start.label" {
			t.Fatalf("unexpected dictionary workbook: %v", rows)
		}
	})
	book, err := makePreparationBook(dictionarySheet, dictionaryColumns, []object{{"id": "book-fixture", "pid": "0", "type": "text", "key": "book.entry", "value": "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	p.upload(dict+"/import/file", [][]byte{book.Bytes()}, "200")
	p.compare("GET", dict+page+"&id=book-fixture", nil, "", "200")
	if src := os.Getenv("ORACLE_PREPARATION_BOOK"); src != "" {
		if err := os.WriteFile(src, book.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		p.compare("POST", dict+"/import/obs", object{"filePath": "services.xlsx"}, "", "200")
	}
	p.compare("DELETE", dict+"?id=$parent", nil, "", "200")
	p.compare("GET", dict+page+"&keyFuzzy=tree", nil, "", "200")
	p.compare("DELETE", dict+"?id=$child", nil, "", "5000")
	param := object{"keyName": "capacity", "keyValue": "2", "appid": "app-fixture", "mapping": "stack-b", "description": "note"}
	p.compare("POST", params+"/create/project/service", param, "param", "200")
	p.compare("POST", params+"/create/project/service", param, "", "5000")
	p.compare("PUT", params+"/update/project/service", object{"id": "$param", "keyName": "capacity", "keyValue": "3", "appid": "app-fixture", "mapping": "stack-b"}, "", "200")
	p.compare("GET", params+page+"&versionTag=last&keyword=capac.ty", nil, "", "200")
	p.compare("GET", params+"/viewversion?id=missing", nil, "", "5000")
	p.compare("POST", params+"/save/project/service", []object{param}, "", "5000")
	p.compare("POST", params+"/save/project/service"+q, []object{object{"mapping": "stack-b"}}, "", "5000")
	p.compare("POST", params+"/save/project/service"+q, []object{}, "", "200")
	p.compare("POST", params+"/save/project/service"+q, []object{param}, "", "200")
	p.compare("POST", params+"/save/project/global"+q, []object{object{"keyName": "global", "keyValue": "base", "appid": "app-fixture"}}, "", "200")
	p.compare("GET", params+"/service/last", nil, "", "200")
	p.export(params+"/service/last/excel?mapping=stack-b", "serviceParameter", parameterColumns, func(rows []object) {
		if len(rows) != 1 || rows[0]["keyValue"] != "2" {
			t.Fatalf("unexpected parameter export %v", rows)
		}
	})
	// openGauss B can store these fixture timestamps at second resolution.
	// Ensure the imported row sorts after the existing parameter on both engines.
	time.Sleep(time.Second)
	parameterBook, err := makePreparationBook("serviceParameter", parameterColumns, []object{
		{"keyName": "quota", "keyValue": "1", "appid": "app-fixture", "mapping": "stack-b"},
		{"keyName": "QuOtA", "keyValue": "3", "appid": "app-fixture", "mapping": "STACK-B"},
		{"keyName": "ignored", "mapping": ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	p.upload(params+"/service/last/excel/import/file", [][]byte{parameterBook.Bytes()}, "200")
	if src := os.Getenv("ORACLE_PREPARATION_BOOK"); src != "" {
		if err := os.WriteFile(src, parameterBook.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		p.compare("POST", params+"/service/last/excel/import/obs", object{"filePath": "services.xlsx"}, "", "200")
	}
	p.compare("GET", logs, nil, "", "5000")
	p.compare("GET", logs+"?projectId=prep-other&deployLevel=M3", nil, "", "200")
	p.compare("POST", init, nil, "", "5000")
	p.compare("POST", init+"?projectId=missing", nil, "", "5000")
	p.compare("POST", init+"?projectId=prep-other", nil, "", "5000")
	p.compare("POST", init+"?projectId=prep-incomplete", nil, "", "5000")
	p.compare("POST", init+q, nil, "", "200")
	p.waitForSnapshots(params+page+"&versionTag=project&batchId=prep-fixture", 5)
	p.compare("GET", CatalogPrefix+page+"&templateMatch=stack-a", nil, "", "200")
	data := p.compare("GET", logs+q, nil, "", "200")["data"].([]any)
	if len(data) != 2 {
		t.Fatal(data)
	}
	first, second := asObject(data[0]), asObject(data[1])
	if first["id"] != "prep-a" || first["status"] != "fail" || first["stage"] != "test" || str(first["batchId"]) != "1" ||
		second["status"] != "suspend" || second["stage"] != "" || str(second["batchId"]) != "4" || len(first["serviceHostoryList"].([]any)) != 1 {
		t.Fatal("wrong service attempt data", data)
	}
	input := asObject(first["deployParameter"])["serviceConfig"].([]any)
	if len(input) != 6 || asObject(input[4])["value"] != "3" || asObject(input[5])["value"] != "enabled" {
		t.Fatal("spec precedence or mapping mismatch", input)
	}
	p.compare("GET", logs+q+"&deployLevel=M2", nil, "", "200")
	p.compare("GET", logs+q+"&id=prep-a&deployLevel=M3", nil, "", "200")
	p.compare("GET", params+"/viewversion?id=$param", nil, "", "200")
	p.compare("POST", ServicePrefix+"/suspend?projectId=prep-other", nil, "", "200")
	p.compare("GET", logs+"?projectId=prep-other", nil, "", "200")
	p.compare("POST", ServicePrefix+"/cancel?id=missing", nil, "", "5000")
	p.compare("POST", ServicePrefix+"/cancel?id=prep-a", nil, "", "200")
	p.compare("POST", ServicePrefix+"/cancel?id=prep-a", nil, "", "5000")
	p.compare("GET", logs+q+"&id=prep-a", nil, "", "200")
	p.compare("POST", init+q, nil, "", "200")
	p.waitForSnapshots(params+page+"&versionTag=project&batchId=prep-fixture", 5)
	p.compare("GET", logs+q+"&id=prep-a", nil, "", "200")
	p.compare("DELETE", params+"/delete/project/service", object{"keyName": "capacity", "mapping": "stack-b"}, "", "200")
	p.compare("GET", params+page+"&keyName=capacity&versionTag=last", nil, "", "200")
	p.compare("GET", params+page+"&keyName=capacity&versionTag=project", nil, "", "200")
	p.compare("DELETE", Prefix+"?id=prep-fixture", nil, "", "200")
	p.compare("GET", logs+q, nil, "", "200")
	assertPrepCount(t, db, `SELECT count(*) FROM legacy_deploy_parameter_version WHERE batch_id='prep-fixture' AND version_tag='project'`, 0)
	assertPrepCount(t, db, `SELECT count(*) FROM legacy_deploy_service_history WHERE project_id='prep-fixture'`, 0)
	assertPrepCount(t, db, `SELECT count(*) FROM legacy_deploy_schedule WHERE project_id='prep-fixture'`, 0)
	t.Logf("%d HTTP comparisons across %d independently running implementations", p.checks, len(p.clients))
}

func (p preparationSuite) waitForSnapshots(path string, expected int) {
	p.t.Helper()
	for _, c := range p.clients {
		deadline := time.Now().Add(4 * time.Second)
		for {
			out := c.json(p.t, "GET", path, nil)
			if str(asObject(out["data"])["total"]) == fmt.Sprint(expected) {
				break
			}
			if time.Now().After(deadline) {
				p.t.Fatalf("expected %d project snapshots in %s, got %s", expected, c.base, document(out))
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
}

func assertPrepCount(t *testing.T, db *sql.DB, query string, want int) {
	t.Helper()
	var count int
	if err := db.QueryRow(query).Scan(&count); err != nil || count != want {
		t.Fatalf("count for %s: %d want %d, err %v", query, count, want, err)
	}
}

func TestPreparationAtomicCleanup(t *testing.T) {
	db, srv := provisionPreparation(t)
	seedPreparation(t, db)
	client := preparationClient{srv.URL, map[string]string{}}
	original := client.json(t, "GET", ServicePrefix+"/log?projectId=prep-fixture", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if _, err := db.ExecContext(ctx, `UPDATE legacy_deploy_progress SET deploy_preparation = replace(deploy_preparation,'stack-b','missing') WHERE id='prep-fixture'`); err != nil {
		t.Fatal(err)
	}
	fail := client.json(t, "POST", ServicePrefix+"/init?projectId=prep-fixture", nil)
	if fail["code"] != "5000" || !strings.Contains(str(fail["message"]), "查询不到服务") {
		t.Fatal(fail)
	}
	if after := client.json(t, "GET", ServicePrefix+"/log?projectId=prep-fixture", nil); !reflect.DeepEqual(after, original) {
		t.Fatal("failed preparation changed log")
	}
	assertPrepCount(t, db, `SELECT count(*) FROM legacy_deploy_service_list WHERE test_script_id='script-a'`, 0)
	assertPrepCount(t, db, `SELECT count(*) FROM legacy_deploy_parameter_version WHERE batch_id='prep-fixture'`, 0)
	if _, err := db.ExecContext(ctx, `UPDATE legacy_deploy_progress SET deploy_preparation = replace(deploy_preparation,'missing','stack-b') WHERE id='prep-fixture'`); err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	responses := make(chan *httptest.ResponseRecorder, 2)
	local := http.NewServeMux()
	Register(local, db, nil)
	for _, intent := range []struct{ method, path string }{{"POST", ServicePrefix + "/init?projectId=prep-fixture"}, {"DELETE", Prefix + "?id=prep-fixture"}} {
		group.Add(1)
		go func() {
			defer group.Done()
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(intent.method, intent.path, nil).WithContext(ctx)
			local.ServeHTTP(recorder, request)
			responses <- recorder
		}()
	}
	group.Wait()
	close(responses)
	for res := range responses {
		var payload object
		if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil || res.Code != 200 || payload["code"] != "200" && payload["code"] != "5000" {
			t.Fatalf("concurrent operation failed at database level: %s, %v", res.Body, err)
		}
	}
	for _, table := range []string{"legacy_deploy_service_log", "legacy_deploy_service_history", "legacy_deploy_schedule"} {
		assertPrepCount(t, db, "SELECT count(*) FROM "+table+" WHERE project_id='prep-fixture'", 0)
	}
	assertPrepCount(t, db, `SELECT count(*) FROM legacy_deploy_parameter_version WHERE batch_id='prep-fixture'`, 0)
	assertPrepCount(t, db, `SELECT count(*) FROM legacy_deploy_service_log WHERE project_id='prep-other'`, 1)
}
