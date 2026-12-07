package legacydelivery

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
)

func specificationFixture(name string) object {
	return object{"serviceName": "应用A", "appId": "app-fixture", "templateMatch": "stack-a", "parameterName": name,
		"cpuApply": "125m", "cpuLimit": "0.75", "memoryApply": "256Mi", "memoryLimit": "1Gi", "nodeApply": 2, "description": "原备注"}
}

func copySpecification(row object, field string, value any) object {
	copy := make(object, len(row)+1)
	for k, v := range row {
		copy[k] = v
	}
	copy[field] = value
	return copy
}

func TestSpecificationParity(t *testing.T) {
	db, srv := provisionPreparation(t)
	seedPreparation(t, db)
	if _, err := db.Exec(SpecificationSchema); err != nil {
		t.Fatal(err)
	}
	p := preparationSuite{t: t, clients: []preparationClient{{srv.URL, map[string]string{}}}}
	if origin := os.Getenv("LIVEOPS_PREPARATION_JAVA_URL"); origin != "" {
		p.clients = append(p.clients, preparationClient{origin, map[string]string{}})
	}
	path := SpecificationPrefix
	first := specificationFixture("Capacity")
	first["nodeApply"] = "2" // The released form sends an input text value.
	selector := object{"serviceName": "应用A", "appId": "app-fixture", "templateMatch": "stack-a", "parameterName": "Capacity"}

	empty := p.compare("GET", path+"?parameterName=unmatched", nil, "", "200")["data"].(object)
	if len(empty["list"].([]any)) != 0 || len(empty["sum"].([]any)) != 0 {
		t.Fatal(empty)
	}
	p.compare("GET", path+"?appId=ignored&keyword=stack-a&pageNum=99&pageSize=1", nil, "", "200")
	p.compare("GET", path+"?keyword=%5B", nil, "", "201")

	for _, tc := range []struct {
		field   string
		value   any
		message string
	}{
		{"serviceName", "", "服务名不能为空"},
		{"serviceName", "不存在", "对应服务列表记录不存在"},
		{"appId", "APP-FIXTURE", "对应服务列表记录不存在"},
		{"templateMatch", "", "资源栈匹配不能为空"},
		{"parameterName", "非法参数", "参数名只能由只能由英文、数字和._-组成"},
		{"cpuApply", "100x", "cpu申请值只能由纯数字或者数字加上毫核单位m组成"},
		{"cpuLimit", "5m", "cpu申请值125m不能比限制值5m大"},
		{"memoryApply", "2Gi", "内存申请值2Gi不能比限制值1Gi大"},
		{"memoryLimit", "1G", "内存限制值只能由数字加上单位Gi或者Mi组成"},
		{"nodeApply", nil, "实例申请值不能为空"},
		{"nodeApply", 0, "实例申请不能小于 0"},
		{"nodeApply", "text", "parseInt error, field : nodeApply  请检查参数中的JSON类型参数"},
	} {
		if out := p.compare("POST", path, copySpecification(first, tc.field, tc.value), "", "5000"); out["message"] != tc.message {
			t.Errorf("invalid %s: %v", tc.field, out)
		}
	}
	p.compare("POST", path, first, "specA", "200")
	p.compare("POST", path, first, "", "5000")
	p.compare("PUT", path, first, "", "5000")
	p.compare("PUT", path, copySpecification(first, "id", "different"), "", "5000")
	p.compare("PUT", path, copySpecification(specificationFixture("Unwritten"), "id", "does-not-exist"), "", "200")
	p.compare("GET", path+"?parameterName=Unwritten", nil, "", "200")
	data := p.compare("GET", path+"?id=$specA", nil, "", "200")["data"].(object)
	sum := data["sum"].([]any)[0].(object)
	for k, want := range map[string]float64{"cpuApplyTotal": 0.25, "cpuLimitTotal": 1.5, "memoryApplyTotal": 0.5, "memoryLimitTotal": 2, "nodeApplyTotal": 2} {
		if sum[k] != want {
			t.Fatalf("%s got %v want %v", k, sum[k], want)
		}
	}
	combined := p.compare("GET", path+"?serviceName=%E5%BA%94%E7%94%A8A", nil, "", "200")["data"].(object)
	all := combined["sum"].([]any)[0].(object)
	if len(combined["list"].([]any)) != 2 || all["cpuApplyTotal"] != 3.25 || all["memoryApplyTotal"] != float64(2) {
		t.Fatal(combined)
	}

	p.compare("POST", path+"/view", []any{}, "", "200")
	p.compare("POST", path+"/view", []any{nil}, "", "5000")
	p.compare("POST", path+"/view", []object{copySpecification(selector, "appId", "")}, "", "5000")
	p.compare("POST", path+"/view", []object{copySpecification(selector, "templateMatch", "STACK-A")}, "", "200")
	view := p.compare("POST", path+"/view", []object{selector, selector}, "", "200")["data"].([]any)
	if len(view) != 10 || view[0].(object)["specParameterName"] != "spec@CapacityCPU" || view[4].(object)["specParameterValue"] != "2" {
		t.Fatal(view)
	}

	updated := copySpecification(first, "id", "$specA")
	updated["cpuApply"], updated["description"] = "300m", nil
	p.compare("PUT", path, updated, "", "200")
	if row := onlySpecification(t, p.compare("GET", path+"?id=$specA", nil, "", "200")); row["description"] != "原备注" || row["cpuApply"] != "300m" {
		t.Fatal(row)
	}
	updated["description"] = ""
	p.compare("PUT", path, updated, "", "200")
	if row := onlySpecification(t, p.compare("GET", path+"?id=$specA", nil, "", "200")); row["description"] != "" {
		t.Fatal(row)
	}

	big := specificationFixture("Thousands")
	big["nodeApply"] = 1000
	p.compare("POST", path, big, "largest", "200")
	p.compare("GET", path+"?parameterName=Thousands", nil, "", "201")
	p.compare("DELETE", path+"?id=$largest", nil, "", "200")

	books := verifySpecificationExport(t, &p)
	var switched [][]byte
	for i := range books {
		switched = append(switched, books[len(books)-1-i])
	}
	p.upload(path+"/import/file", switched, "200")
	goBook := buildSpecificationBook(t, []object{copySpecification(first, "cpuApply", "400m"), specificationFixture("Workbook")})
	p.upload(path+"/import/file", [][]byte{goBook}, "200")
	captureSpecificationID(t, &p, "Workbook", "bookRow")
	p.compare("GET", path+"?parameterName=Workbook", nil, "", "200")
	badBook := buildSpecificationBook(t, []object{copySpecification(first, "cpuApply", "500m"), copySpecification(specificationFixture("Broken"), "nodeApply", nil)})
	p.upload(path+"/import/file", [][]byte{badBook}, "5000")
	if row := onlySpecification(t, p.compare("GET", path+"?id=$specA", nil, "", "200")); row["cpuApply"] != "400m" {
		t.Fatalf("invalid workbook leaked partial update: %v", row)
	}
	p.upload(path+"/import/file", [][]byte{buildSpecificationBook(t, nil)}, "5000")
	p.upload(path+"/import/file", [][]byte{[]byte("single header")}, "5000")
	p.upload(path+"/import/file", [][]byte{[]byte("PK\x03\x04broken-workbook")}, "201")
	csv := []byte("服务名称,APPID,资源栈匹配,参数名,cpu申请值,cpu限制值,内存申请值,内存限制值,实例申请值,描述\n" +
		"应用B,app-fixture,stack-b,Other,5m,15m,5Mi,15Mi,1,CSV\n")
	p.upload(path+"/import/file", [][]byte{csv}, "200")
	captureSpecificationID(t, &p, "Other", "csvRow")
	rounded := p.compare("GET", path+"?id=$csvRow", nil, "", "200")["data"].(object)["sum"].([]any)[0].(object)
	if rounded["cpuApplyTotal"] != 0.01 || rounded["cpuLimitTotal"] != 0.02 || rounded["memoryApplyTotal"] != float64(0) {
		t.Fatalf("decimal sum differs from half-up rounding: %v", rounded)
	}
	p.compare("DELETE", path+"?id=$csvRow", nil, "", "200")
	for _, in := range []object{{}, {"filePath": "folder/"}} {
		p.compare("POST", path+"/import/obs", in, "", "5000")
	}
	if file := os.Getenv("ORACLE_SPECIFICATION_BOOK"); file != "" {
		if err := os.WriteFile(file, buildSpecificationBook(t, []object{copySpecification(first, "cpuApply", "600m"), specificationFixture("OBS")}), 0600); err != nil {
			t.Fatal(err)
		}
		p.compare("POST", path+"/import/obs", object{"filePath": "服务规格.xlsx"}, "", "200")
		captureSpecificationID(t, &p, "OBS", "obsRow")
		p.compare("POST", path+"/import/obs", object{"bucketName": "alternate", "filePath": "服务规格.xlsx"}, "", "200")
		p.compare("GET", path+"?parameterName=OBS", nil, "", "200")
		p.compare("DELETE", path+"?id=$obsRow", nil, "", "200")
	}
	p.compare("DELETE", path, nil, "", "5000")
	p.compare("DELETE", path+"?id=$bookRow", nil, "", "200")
	p.compare("DELETE", path+"?id=$specA", nil, "", "200")
	p.compare("DELETE", path+"?id=$specA", nil, "", "200")
	p.compare("DELETE", path+"?id=spec-fixture", nil, "", "200")
	p.compare("GET", path, nil, "", "200")
	p.compare("GET", path+"/export/all", nil, "", "5000")

	var remaining int
	if err := db.QueryRow("SELECT count(*) FROM " + specificationTable).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("specification deletes left %d rows: %v", remaining, err)
	}
	t.Logf("%d HTTP comparisons across %d independently running implementations", p.checks, len(p.clients))
}

func onlySpecification(t *testing.T, response object) object {
	t.Helper()
	rows := response["data"].(object)["list"].([]any)
	if len(rows) != 1 {
		t.Fatalf("expected one specification, got %v", rows)
	}
	return rows[0].(object)
}

func captureSpecificationID(t *testing.T, p *preparationSuite, name, alias string) {
	t.Helper()
	for _, client := range p.clients {
		row := onlySpecification(t, client.json(t, http.MethodGet, SpecificationPrefix+"?parameterName="+name, nil))
		client.ids[alias] = str(row["id"])
	}
}

func buildSpecificationBook(t *testing.T, rows []object) []byte {
	t.Helper()
	book, err := makePreparationBook(specificationSheet, specificationColumns, rows)
	if err != nil {
		t.Fatal(err)
	}
	return book.Bytes()
}

func verifySpecificationExport(t *testing.T, p *preparationSuite) [][]byte {
	t.Helper()
	p.checks++
	var books [][]byte
	var first [][]string
	for _, client := range p.clients {
		data, headers := client.send(t, http.MethodGet, SpecificationPrefix+"/export/all", "", nil)
		if headers.Get("Content-Disposition") != "attachment;filename=serviceSpecification.xlsx" {
			t.Fatalf("unexpected workbook attachment: %q", headers.Get("Content-Disposition"))
		}
		f, err := excelize.OpenReader(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(f.GetSheetList(), []string{specificationSheet}) {
			t.Fatal(f.GetSheetList())
		}
		cells, err := f.GetRows(specificationSheet)
		_ = f.Close()
		if err != nil || len(cells) != 3 || len(cells[0]) != 10 || cells[0][2] != "资源栈匹配" || cells[1][3] != "Capacity" || cells[2][3] != "Resource" {
			t.Fatalf("unexpected specification workbook %v, err %v", cells, err)
		}
		if first == nil {
			first = cells
		} else if !reflect.DeepEqual(first, cells) {
			t.Errorf("workbook cell mismatch\nGo %v\nrelease %v", first, cells)
		}
		books = append(books, data)
	}
	return books
}

func TestSpecificationUsesAuthorizationWrapper(t *testing.T) {
	mux := http.NewServeMux()
	Register(mux, nil, func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
	})
	for _, op := range []struct{ method, suffix string }{
		{"GET", ""}, {"POST", ""}, {"PUT", ""}, {"DELETE", ""}, {"GET", "/export/all"},
		{"POST", "/import/file"}, {"POST", "/import/obs"}, {"POST", "/view"},
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(op.method, SpecificationPrefix+op.suffix, nil))
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s bypassed wrapper: %d", op.method, op.suffix, w.Code)
		}
	}
}

func TestSpecificationConcurrentKey(t *testing.T) {
	db, srv := provisionPreparation(t)
	seedPreparation(t, db)
	const parallel = 10
	codes := make(chan string, parallel)
	body, _ := json.Marshal(specificationFixture("Concurrent"))
	var wg sync.WaitGroup
	for n := 0; n < parallel; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Post(srv.URL+SpecificationPrefix, "application/json", bytes.NewReader(body))
			if err != nil {
				codes <- err.Error()
				return
			}
			defer resp.Body.Close()
			var out object
			if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
				codes <- err.Error()
				return
			}
			codes <- str(out["code"])
		}()
	}
	wg.Wait()
	close(codes)
	var got []string
	for code := range codes {
		got = append(got, code)
	}
	sort.Strings(got)
	if joined := strings.Join(got, ","); joined != "200"+strings.Repeat(",5000", parallel-1) {
		t.Fatal(joined)
	}
	var rows int
	if err := db.QueryRow("SELECT count(*) FROM " + specificationTable + " WHERE parameter_name='Concurrent'").Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("expected one row after concurrent submissions, got %d: %v", rows, err)
	}
}

func TestSpecificationUsesCatalogTransactionLock(t *testing.T) {
	db, srv := provisionPreparation(t)
	seedPreparation(t, db)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := lockCatalog(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`DELETE FROM legacy_deploy_service_list WHERE id='service-A'`); err != nil {
		t.Fatal(err)
	}
	input, _ := json.Marshal(specificationFixture("RemovedCatalog"))
	type reply struct {
		body object
		err  error
	}
	result := make(chan reply, 1)
	go func() {
		client := http.Client{Timeout: 5 * time.Second}
		resp, err := client.Post(srv.URL+SpecificationPrefix, "application/json", bytes.NewReader(input))
		if err != nil {
			result <- reply{err: err}
			return
		}
		defer resp.Body.Close()
		var body object
		err = json.NewDecoder(resp.Body).Decode(&body)
		result <- reply{body: body, err: err}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		var waiting bool
		err := db.QueryRow(`SELECT exists(SELECT 1 FROM pg_locks WHERE locktype='advisory' AND NOT granted
 AND classid=(785821901652::bigint >> 32)::oid AND objid=(785821901652::bigint & 4294967295)::oid)`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case early := <-result:
			t.Fatalf("specification skipped catalog transaction lock: %+v", early)
		case <-time.After(10 * time.Millisecond):
			if time.Now().After(deadline) {
				t.Fatal("specification did not start waiting for catalog lock")
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got := <-result
	if got.err != nil || got.body["code"] != "5000" || got.body["message"] != "对应服务列表记录不存在" {
		t.Fatalf("expected committed catalog deletion to prevent the specification write, got %+v", got)
	}
	var rows int
	if err := db.QueryRow(`SELECT count(*) FROM legacy_deploy_service_specification WHERE parameter_name='RemovedCatalog'`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("specification referenced a deleted catalog key: %d, %v", rows, err)
	}
}
