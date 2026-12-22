package delivery_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/store"
	"hiops/internal/testkit"
	delivery "hiops/internal/testkit/trackone"
)

func TestValidationAndTerminalGuard(t *testing.T) {
	if !wire.StageFinished("success") || !wire.StageFinished("SUCESS") || wire.StageFinished("deploy") {
		t.Fatal("stage terminal guard")
	}
	if got := wire.ValidateProject(wire.Object{"name": "交付", "type": "deploy", "version": "1.0"}, false); got != "" {
		t.Fatal(got)
	}
	if got := wire.ValidateStage(wire.Object{"id": "1", "stage": "预检", "stageStatus": "ok"}, true); got != "" {
		t.Fatal(got)
	}
	if got := wire.ValidateStage(wire.Object{"id": "1", "stage": "预检", "stageStatus": "ok"}, false); got == "" {
		t.Fatal("direct stage setter accepts only ASCII")
	}
}

func isolatedDB(t *testing.T) *sql.DB {
	t.Helper()
	db := testkit.Postgres(t)
	if _, err := db.Exec(wire.ProjectSchema + preparation.CatalogSchema + wire.LogSchema); err != nil {
		t.Fatal(err)
	}
	return db
}

type endpoint struct{ base, id, controller string }

func (e *endpoint) request(t *testing.T, method, path string, body wire.Object) wire.Object {
	t.Helper()
	p := strings.ReplaceAll(path, "$id", e.id)
	prefix := wire.Prefix
	if e.controller != "" {
		prefix = e.controller
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(method, e.base+prefix+p, strings.NewReader(strings.ReplaceAll(string(raw), "$id", e.id)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("userid", "delivery-test")
	client := http.Client{Timeout: 10 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	var data wire.Object
	if err = json.Unmarshal(b, &data); err != nil || res.StatusCode != 200 {
		t.Fatalf("%s %s HTTP %d body %.250s", method, p, res.StatusCode, b)
	}
	return data
}
func canonical(t *testing.T, v any, id string) any {
	switch x := v.(type) {
	case []any:
		for i := range x {
			x[i] = canonical(t, x[i], id)
		}
	case map[string]any:
		for k, y := range x {
			switch k {
			case "createdTime", "endTime", "lastUpdatedTime", "operateTime":
				if y != nil {
					x[k] = "<time>"
				}
			case "globalParamFrom", "globalParamTo", "deployPreparation", "deployState", "deployCheck", "deployOptionTrack", "operateHistory":
				var doc any
				if s, ok := y.(string); ok && json.Unmarshal([]byte(s), &doc) == nil {
					x[k] = canonical(t, doc, id)
				}
			default:
				x[k] = canonical(t, y, id)
			}
		}
	case string:
		if x == id && id != "" {
			return "<id>"
		}
	}
	return v
}
func TestProjectLifecycle(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(store.EnvTableRenamesDDL); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	objects := objectstore.ObjectStore{AccessKey: "fixture-id", SecretKey: "fixture-secret", DefaultBucket: "projects"}
	delivery.Register(mux, db, nil, wire.Options{Storage: objects})
	_, err := db.Exec(`INSERT INTO delivery_service_logs(id,project_id,service_id,app_id,deploy_type,batch_id,status,service_name,created_time)
 VALUES ('l1','p1','s1','app','deploy',1,'success','网关','2025-01-01'),('l2','p1','s2','app','deploy',2,'success','网关','2025-05-01'),('l3','p2','s1','app','deploy',1,'fail','网关','2025-12-31'),('l4','p1','s4','app','deploy',1,'success','外部','2026-01-01')`)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(mux)
	defer server.Close()
	ends := []*endpoint{{base: server.URL}}
	count := 0
	call := func(method, path string, body wire.Object, create bool, ok bool) wire.Object {
		t.Helper()
		count++
		responses := make([]wire.Object, 0, len(ends))
		for _, e := range ends {
			out := e.request(t, method, path, body)
			if create && out["code"] == "200" {
				e.id = wire.Str(out["data"])
			}
			responses = append(responses, canonical(t, out, e.id).(map[string]any))
		}
		if len(ends) == 2 && !reflect.DeepEqual(responses[0], responses[1]) {
			t.Errorf("case %02d %s %s\nGo      %v\nrelease %v", count, method, path, responses[0], responses[1])
		}
		if ok != (responses[0]["code"] == "200") {
			t.Fatalf("%s %s: %v", method, path, responses[0])
		}
		return responses[0]
	}
	name := "交付-parity"
	input := wire.Object{"name": name, "version": "1.0", "type": "deploy", "description": "测试"}
	call("POST", "", input, true, true)
	call("POST", "", input, false, false)
	call("GET", "?pageNum=1&pageSize=10&id=$id", nil, false, true)
	call("GET", "?pageNum=99&pageSize=1&nameFuzzy=par.ty", nil, false, true)
	call("GET", "?pageNum=2&pageSize=5&name=missing", nil, false, true)
	call("GET", "?pageNum=0&pageSize=5", nil, false, false)
	call("GET", "", nil, false, false)
	annual := call("GET", "/year/statistic?year=2025", nil, false, true)
	if len(annual["data"].([]any)) != 1 {
		t.Fatal(annual)
	}
	call("GET", "/year/statistic?year=broken", nil, false, false)
	call("POST", "/progress/check", wire.Object{"id": "$id", "stage": "check", "stageStatus": "ok"}, false, false)
	call("POST", "", wire.Object{"name": "withoutversion", "type": "deploy"}, false, false)
	call("POST", "/import", wire.Object{"name": "imported", "type": "deploy"}, false, false)
	call("GET", "/progress?id=$id", nil, false, true)
	call("PUT", "", wire.Object{"id": "$id", "name": name, "version": "2.0", "type": "deploy", "description": ""}, false, true)
	call("POST", "/update/stage/status", wire.Object{"id": "$id", "stage": "init", "stageStatus": "done"}, false, true)
	stage := func(path, stage string, props, track wire.Object) {
		in := wire.Object{"id": "$id", "stage": stage, "stageStatus": "ok", "stageProperties": props}
		if track != nil {
			in["optionTrackProperties"] = track
		}
		call("POST", "/progress/"+path, in, false, true)
	}
	stage("preparation/globalparam/from", "source", wire.Object{"platform": "A"}, nil)
	stage("preparation/globalparam/to", "target", wire.Object{"platform": "B"}, nil)
	stage("preparation", "准备", wire.Object{"a": 1, "b": 2}, wire.Object{"currentHistory": wire.Object{"one": 1}})
	stage("preparation", "准备", wire.Object{"a": 4}, wire.Object{"step": "ready"})
	stage("deploy", "exec", wire.Object{"v": 1, "extra": 2}, nil)
	stage("deploy", "exec", wire.Object{"v": 2}, nil)
	stage("check", "verify", wire.Object{"pass": true}, nil)
	call("POST", "/progress/history", wire.Object{"id": "$id", "stage": "验收", "operateType": "确认", "operateResult": "完成", "description": "manual"}, false, true)
	if _, err := db.Exec("INSERT INTO delivery_project_schedules VALUES($1,'batch')", ends[0].id); err != nil {
		t.Fatal(err)
	}
	// Bookkeeping-only project without real deployment results cannot be accepted (P5-14 / 问题 33).
	call("POST", "/progress/success?id=$id", nil, false, false)
	if _, err := db.Exec(`INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,app_id,deploy_type,deploy_level,batch_id,status,stage) VALUES('svc-log-ok-1',$1,'svc-id-1','order-api','main','appDeploy','M1',1,'success','deploy')`, ends[0].id); err != nil {
		t.Fatal(err)
	}
	call("POST", "/progress/success?id=$id", nil, false, true)
	view := call("GET", "/progress?id=$id", nil, false, true)["data"].(map[string]any)
	if view["status"] != "sucess" || view["finish"] != false {
		t.Fatal(view)
	}
	progress := view["deployProgress"].(map[string]any)
	if !reflect.DeepEqual(progress["deployPreparation"], wire.Object{"准备": wire.Object{"a": float64(4), "b": float64(2)}}) || !reflect.DeepEqual(progress["deployState"], wire.Object{"exec": wire.Object{"v": float64(2)}}) || len(progress["operateHistory"].([]any)) != 3 {
		t.Fatal(progress)
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM delivery_project_schedules WHERE project_id=$1", ends[0].id).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	call("POST", "/progress/cancel?id=$id", nil, false, false)
	call("POST", "/progress/fail?id=$id", nil, false, true)
	call("POST", "/update/stage/status", wire.Object{"id": "$id", "stage": "FAIL"}, false, true)
	call("POST", "/progress/success?id=$id", nil, false, false)
	exported := call("GET", "/export?id=$id", nil, false, true)["data"].(map[string]any)
	ids := []string{}
	for _, e := range ends {
		ids = append(ids, e.id)
	}
	call("POST", "/import", exported, true, true)
	call("GET", "/progress?id=$id", nil, false, true)
	call("POST", "/progress/cancel?id=$id", nil, false, true)
	call("POST", "/progress/cancel?id=$id", nil, false, false)
	call("DELETE", "?id=$id", nil, false, true)
	call("GET", "/progress?id=$id", nil, false, false)
	for i, e := range ends {
		e.id = ids[i]
	}
	call("DELETE", "?id=$id", nil, false, true)
	call("GET", "/export?id=$id", nil, false, false)
	call("GET", "/progress", nil, false, false)
	if objects.Endpoint != "" {
		call("POST", "/import/"+httpx.LegacyStoreType, wire.Object{"filePath": "中文 1.json"}, true, true)
		call("GET", "/export?id=$id", nil, false, true)
		call("DELETE", "?id=$id", nil, false, true)
		call("POST", "/import/"+httpx.LegacyStoreType, wire.Object{"filePath": "empty.json", "bucketName": "second"}, false, false)
		call("POST", "/import/"+httpx.LegacyStoreType, wire.Object{"filePath": "dir/"}, false, false)
		call("POST", "/import/"+httpx.LegacyStoreType, wire.Object{"filePath": "missing.json"}, false, false)
	}
	var remain int
	if err := db.QueryRowContext(context.Background(), "SELECT count(*) FROM delivery_project_progresses").Scan(&remain); err != nil || remain != 0 {
		t.Fatal(remain, err)
	}
	if _, e := db.Exec(`INSERT INTO delivery_projects(id,name,version) VALUES('historical-null','旧工程','1'); INSERT INTO delivery_project_progresses(id) VALUES('historical-null')`); e != nil {
		t.Fatal(e)
	}
	migrated := call("GET", "/export?id=historical-null", nil, false, true)["data"].(map[string]any)
	if migrated["type"] != nil || migrated["description"] != nil || !reflect.DeepEqual(migrated["optionTrack"], wire.Object{"currentHistory": wire.Object{}, "importHistory": wire.Object{}}) {
		t.Fatal(migrated)
	}
	call("POST", "/progress/preparation/globalparam/from", wire.Object{"id": "historical-null", "stage": "from", "stageStatus": "ok", "stageProperties": wire.Object{"location": "east"}, "optionTrackProperties": wire.Object{"selected": "east"}}, false, true)
	call("GET", "/export?id=historical-null", nil, false, true)
	t.Logf("%d HTTP scenarios, %d independent implementations", count, len(ends))
}
