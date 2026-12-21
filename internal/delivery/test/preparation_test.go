package delivery_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"hiops/internal/store"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/configcenter"
	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/specification"
	"hiops/internal/delivery/wire"
	"hiops/internal/objectstore"
	delivery "hiops/internal/testkit/trackone"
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
	if _, err := db.Exec(preparation.PreparationSchema + specification.SpecificationSchema + configcenter.UnifiedDictionarySchema + store.EnvTableRenamesDDL + wire.SchedulePauseReasonSchema); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	store := objectstore.ObjectStore{AccessKey: "fixture-id", SecretKey: "fixture-secret", DefaultBucket: "projects"}
	delivery.Register(mux, db, nil, wire.Options{Storage: store})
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
	sqlText := strings.ReplaceAll(string(fixture),
		"INSERT INTO deploy_config(id,pid,type,key_name,value) VALUES\n('fixture-prefix','0','text','test.script.version.prefix','test-'),('fixture-label','0','text','M1.Template-A.start.label','青,CORE');",
		"INSERT INTO config_dictionaries(id,namespace,parent_id,parent_code,item_type,code,name,value) VALUES\n('fixture-prefix','delivery','0','0','text','test.script.version.prefix','test.script.version.prefix','test-'),('fixture-label','delivery','0','0','text','M1.Template-A.start.label','M1.Template-A.start.label','青,CORE');")
	repl := strings.NewReplacer(
		"INSERT INTO deploy_project(", "INSERT INTO delivery_projects(",
		"INSERT INTO deploy_progress(", "INSERT INTO delivery_project_progresses(",
		"INSERT INTO deploy_service_log(", "INSERT INTO delivery_service_logs(",
		"INSERT INTO deploy_service_history(", "INSERT INTO delivery_service_histories(",
		"INSERT INTO deploy_service_list(", "INSERT INTO delivery_services(",
		"INSERT INTO deploy_parameter_version(", "INSERT INTO delivery_parameter_versions(",
		"INSERT INTO deploy_service_specification(", "INSERT INTO delivery_service_specifications(",
	)
	if _, err := db.Exec(repl.Replace(sqlText)); err != nil {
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

func (c preparationClient) json(t *testing.T, method, path string, in any) wire.Object {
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
	var out wire.Object
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("invalid JSON %s %s: %.500q, %v", method, path, raw, err)
	}
	return out
}

func (p *preparationSuite) compare(method, path string, in any, id, code string) wire.Object {
	p.t.Helper()
	p.checks++
	var first wire.Object
	for _, c := range p.clients {
		out := c.json(p.t, method, path, in)
		if out["code"] != code {
			p.t.Fatalf("case %d %s %s wanted %s, got %v from %s", p.checks, method, path, code, out, c.base)
		}
		if id != "" {
			c.ids[id] = wire.Str(out["data"])
		}
		out = cleanPreparation(out, c.ids).(wire.Object)
		if first == nil {
			first = out
		} else if !reflect.DeepEqual(first, out) {
			p.t.Errorf("case %d %s %s\nGo %s\nrelease %s", p.checks, method, path, wire.Document(first), wire.Document(out))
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
	case wire.Object:
		if _, seen := x["versionTime"]; seen {
			if wire.Str(x["versionTime"]) == wire.Str(x["batchId"]) {
				x["batchId"] = "<batch-clock>"
			}
			x["versionTime"] = "<version-clock>"
			if x["versionTag"] == "project" {
				x["id"] = "<snapshot>"
			}
		}
		if wire.Str(x["serviceId"]) == "deploy-b" && x["projectId"] == "prep-fixture" {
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

func (p *preparationSuite) export(path, name string, cols []wire.Column, assert func([]wire.Object)) [][]byte {
	p.t.Helper()
	p.checks++
	var books [][]byte
	for _, c := range p.clients {
		book, header := c.send(p.t, "GET", path, "", nil)
		if !strings.Contains(header.Get("Content-Disposition"), name+".xlsx") {
			p.t.Fatalf("missing %s attachment: %.250s", name, book)
		}
		rows, err := preparation.BookRows(bytes.NewReader(book), cols)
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
	var first wire.Object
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
		var out wire.Object
		if err := json.Unmarshal(raw, &out); err != nil || out["code"] != code {
			p.t.Fatalf("upload %s wanted %s got %.350q (%v)", path, code, raw, err)
		}
		if first == nil {
			first = out
		} else if !reflect.DeepEqual(first, out) {
			p.t.Errorf("upload %s\nGo %s\nrelease %s", path, wire.Document(first), wire.Document(out))
		}
	}
}

func TestPreparationParity(t *testing.T) {
	db, srv := provisionPreparation(t)
	seedPreparation(t, db)
	p := preparationSuite{t: t, clients: []preparationClient{{srv.URL, map[string]string{}}}}
	const page = "?pageNum=1&pageSize=20"
	dict := preparation.ConfigPrefix
	params := parameter.ParameterPrefix
	logs := delivery.ServicePrefix + "/log"
	init := delivery.ServicePrefix + "/init"
	q := "?projectId=prep-fixture"
	p.compare("GET", dict+page+"&keyFuzzy=version", nil, "", "200")
	p.compare("GET", dict+"?pageNum=0&pageSize=20", nil, "", "5000")
	p.compare("POST", dict, wire.Object{"type": "text", "key": "no-parent"}, "", "5000")
	p.compare("POST", dict, wire.Object{"pid": "0", "type": "text", "key": "bad/key"}, "", "5000")
	p.compare("POST", dict, wire.Object{"pid": "0", "type": "text", "key": "tree.parent", "value": "A", "extValue1": "preserved"}, "parent", "200")
	p.compare("POST", dict, wire.Object{"pid": "$parent", "type": "text", "key": "tree.child", "value": "B"}, "child", "200")
	p.compare("GET", dict+page+"&pid=$parent", nil, "", "200")
	p.compare("POST", dict, wire.Object{"pid": "0", "type": "text", "key": "tree.parent"}, "", "5000")
	p.compare("PUT", dict, wire.Object{"id": "$parent", "pid": "0", "type": "text", "key": "tree.parent", "value": "changed", "extValue1": ""}, "", "200")
	p.compare("PUT", dict, wire.Object{"id": "$child", "pid": "$parent", "type": "text", "key": "tree.parent"}, "", "5000")
	x := p.compare("GET", dict+page+"&id=$parent", nil, "", "200")
	if wire.AsObject(wire.AsObject(x["data"])["list"].([]any)[0])["extValue1"] != "preserved" {
		t.Fatal("empty extension cleared existing information")
	}
	p.export(dict+"/export/all", "dataDictionary", preparation.DictionaryColumns, func(rows []wire.Object) {
		if len(rows) != 4 || rows[0]["key"] != "M1.Template-A.start.label" {
			t.Fatalf("unexpected dictionary workbook: %v", rows)
		}
	})
	book, err := preparation.MakeBook(preparation.DictionarySheet, preparation.DictionaryColumns, []wire.Object{{"id": "book-fixture", "pid": "0", "type": "text", "key": "book.entry", "value": "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	p.upload(dict+"/import/file", [][]byte{book.Bytes()}, "200")
	p.compare("GET", dict+page+"&id=book-fixture", nil, "", "200")
	p.compare("DELETE", dict+"?id=$parent", nil, "", "200")
	p.compare("GET", dict+page+"&keyFuzzy=tree", nil, "", "200")
	p.compare("DELETE", dict+"?id=$child", nil, "", "5000")
	param := wire.Object{"keyName": "capacity", "keyValue": "2", "appid": "app-fixture", "mapping": "stack-b", "description": "note"}
	p.compare("POST", params+"/create/project/service", param, "param", "200")
	p.compare("POST", params+"/create/project/service", param, "", "5000")
	p.compare("PUT", params+"/update/project/service", wire.Object{"id": "$param", "keyName": "capacity", "keyValue": "3", "appid": "app-fixture", "mapping": "stack-b"}, "", "200")
	p.compare("GET", params+page+"&versionTag=last&keyword=capac.ty", nil, "", "200")
	p.compare("GET", params+"/viewversion?id=missing", nil, "", "5000")
	p.compare("POST", params+"/save/project/service", []wire.Object{param}, "", "5000")
	p.compare("POST", params+"/save/project/service"+q, []wire.Object{wire.Object{"mapping": "stack-b"}}, "", "5000")
	p.compare("POST", params+"/save/project/service"+q, []wire.Object{}, "", "200")
	p.compare("POST", params+"/save/project/service"+q, []wire.Object{param}, "", "200")
	p.compare("POST", params+"/save/project/global"+q, []wire.Object{wire.Object{"keyName": "global", "keyValue": "base", "appid": "app-fixture"}}, "", "200")
	p.compare("GET", params+"/service/last", nil, "", "200")
	p.export(params+"/service/last/excel?mapping=stack-b", "serviceParameter", parameter.ParameterColumns, func(rows []wire.Object) {
		if len(rows) != 1 || rows[0]["keyValue"] != "2" {
			t.Fatalf("unexpected parameter export %v", rows)
		}
	})
	// Compatible PG databases can store these fixture timestamps at second resolution.
	// Ensure the imported row sorts after the existing parameter on both engines.
	time.Sleep(time.Second)
	parameterBook, err := preparation.MakeBook("serviceParameter", parameter.ParameterColumns, []wire.Object{
		{"keyName": "quota", "keyValue": "1", "appid": "app-fixture", "mapping": "stack-b"},
		{"keyName": "QuOtA", "keyValue": "3", "appid": "app-fixture", "mapping": "STACK-B"},
		{"keyName": "ignored", "mapping": ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	p.upload(params+"/service/last/excel/import/file", [][]byte{parameterBook.Bytes()}, "200")
	p.compare("GET", logs, nil, "", "5000")
	p.compare("GET", logs+"?projectId=prep-other&deployLevel=M3", nil, "", "200")
	p.compare("POST", init, nil, "", "5000")
	p.compare("POST", init+"?projectId=missing", nil, "", "5000")
	p.compare("POST", init+"?projectId=prep-other", nil, "", "5000")
	p.compare("POST", init+"?projectId=prep-incomplete", nil, "", "5000")
	p.compare("POST", init+q, nil, "", "200")
	p.waitForSnapshots(params+page+"&versionTag=project&batchId=prep-fixture", 5)
	p.compare("GET", preparation.CatalogPrefix+page+"&templateMatch=stack-a", nil, "", "200")
	data := p.compare("GET", logs+q, nil, "", "200")["data"].([]any)
	if len(data) != 2 {
		t.Fatal(data)
	}
	first, second := wire.AsObject(data[0]), wire.AsObject(data[1])
	if first["id"] != "prep-a" || first["status"] != "fail" || first["stage"] != "test" || wire.Str(first["batchId"]) != "1" ||
		second["status"] != "suspend" || second["stage"] != "" || wire.Str(second["batchId"]) != "4" || len(first["serviceHostoryList"].([]any)) != 1 {
		t.Fatal("wrong service attempt data", data)
	}
	input := wire.AsObject(first["deployParameter"])["serviceConfig"].([]any)
	if len(input) != 6 || wire.AsObject(input[4])["value"] != "3" || wire.AsObject(input[5])["value"] != "enabled" {
		t.Fatal("spec precedence or mapping mismatch", input)
	}
	p.compare("GET", logs+q+"&deployLevel=M2", nil, "", "200")
	p.compare("GET", logs+q+"&id=prep-a&deployLevel=M3", nil, "", "200")
	p.compare("GET", params+"/viewversion?id=$param", nil, "", "200")
	p.compare("POST", delivery.ServicePrefix+"/suspend?projectId=prep-other", nil, "", "200")
	p.compare("GET", logs+"?projectId=prep-other", nil, "", "200")
	p.compare("POST", delivery.ServicePrefix+"/cancel?id=missing", nil, "", "5000")
	p.compare("POST", delivery.ServicePrefix+"/cancel?id=prep-a", nil, "", "200")
	p.compare("POST", delivery.ServicePrefix+"/cancel?id=prep-a", nil, "", "5000")
	p.compare("GET", logs+q+"&id=prep-a", nil, "", "200")
	p.compare("POST", init+q, nil, "", "200")
	p.waitForSnapshots(params+page+"&versionTag=project&batchId=prep-fixture", 5)
	p.compare("GET", logs+q+"&id=prep-a", nil, "", "200")
	p.compare("DELETE", params+"/delete/project/service", wire.Object{"keyName": "capacity", "mapping": "stack-b"}, "", "200")
	p.compare("GET", params+page+"&keyName=capacity&versionTag=last", nil, "", "200")
	p.compare("GET", params+page+"&keyName=capacity&versionTag=project", nil, "", "200")
	p.compare("DELETE", wire.Prefix+"?id=prep-fixture", nil, "", "200")
	p.compare("GET", logs+q, nil, "", "200")
	assertPrepCount(t, db, `SELECT count(*) FROM delivery_parameter_versions WHERE batch_id='prep-fixture' AND version_tag='project'`, 0)
	assertPrepCount(t, db, `SELECT count(*) FROM delivery_service_histories WHERE project_id='prep-fixture'`, 0)
	assertPrepCount(t, db, `SELECT count(*) FROM delivery_project_schedules WHERE project_id='prep-fixture'`, 0)
	t.Logf("%d HTTP comparisons across %d independently running implementations", p.checks, len(p.clients))
}

func (p preparationSuite) waitForSnapshots(path string, expected int) {
	p.t.Helper()
	for _, c := range p.clients {
		deadline := time.Now().Add(4 * time.Second)
		for {
			out := c.json(p.t, "GET", path, nil)
			if wire.Str(wire.AsObject(out["data"])["total"]) == fmt.Sprint(expected) {
				break
			}
			if time.Now().After(deadline) {
				p.t.Fatalf("expected %d project snapshots in %s, got %s", expected, c.base, wire.Document(out))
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
	original := client.json(t, "GET", delivery.ServicePrefix+"/log?projectId=prep-fixture", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if _, err := db.ExecContext(ctx, `UPDATE delivery_project_progresses SET deploy_preparation = replace(deploy_preparation,'stack-b','missing') WHERE id='prep-fixture'`); err != nil {
		t.Fatal(err)
	}
	fail := client.json(t, "POST", delivery.ServicePrefix+"/init?projectId=prep-fixture", nil)
	if fail["code"] != "5000" || !strings.Contains(wire.Str(fail["message"]), "查询不到服务") {
		t.Fatal(fail)
	}
	if after := client.json(t, "GET", delivery.ServicePrefix+"/log?projectId=prep-fixture", nil); !reflect.DeepEqual(after, original) {
		t.Fatal("failed preparation changed log")
	}
	assertPrepCount(t, db, `SELECT count(*) FROM delivery_services WHERE test_script_id='script-a'`, 0)
	assertPrepCount(t, db, `SELECT count(*) FROM delivery_parameter_versions WHERE batch_id='prep-fixture'`, 0)
	if _, err := db.ExecContext(ctx, `UPDATE delivery_project_progresses SET deploy_preparation = replace(deploy_preparation,'missing','stack-b') WHERE id='prep-fixture'`); err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	responses := make(chan *httptest.ResponseRecorder, 2)
	local := http.NewServeMux()
	delivery.Register(local, db, nil)
	for _, intent := range []struct{ method, path string }{{"POST", delivery.ServicePrefix + "/init?projectId=prep-fixture"}, {"DELETE", wire.Prefix + "?id=prep-fixture"}} {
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
		var payload wire.Object
		if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil || res.Code != 200 || payload["code"] != "200" && payload["code"] != "5000" {
			t.Fatalf("concurrent operation failed at database level: %s, %v", res.Body, err)
		}
	}
	for _, table := range []string{"delivery_service_logs", "delivery_service_histories", "delivery_project_schedules"} {
		assertPrepCount(t, db, "SELECT count(*) FROM "+table+" WHERE project_id='prep-fixture'", 0)
	}
	assertPrepCount(t, db, `SELECT count(*) FROM delivery_parameter_versions WHERE batch_id='prep-fixture'`, 0)
	assertPrepCount(t, db, `SELECT count(*) FROM delivery_service_logs WHERE project_id='prep-other'`, 1)
}
