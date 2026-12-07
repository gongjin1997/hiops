package legacyconfig

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConfigJSONCoercion(t *testing.T) {
	cases := []struct {
		input, code, message string
	}{
		{`[]`, "", ""},
		{`[/* comment */{key:'test',value:[]},,]`, "", ""},
		{`[{"key":0,"value":false}]`, "", ""},
		{`[{"key":"test"}]`, "201", invalidConfig},
		{`[{"key":1,"value":true},{"key":"1","value":0}]`, "201", invalidConfig},
		{`[null]`, "201", invalidConfig},
		{`[true]`, "201", "系统错误！"},
		{`null`, "201", "系统错误！"},
		{`{}`, "5000", "syntax error, expect [, actual {, pos 0, fieldName null  请检查参数中的JSON类型参数"},
		{`[`, "5000", "unclosed jsonArray  请检查参数中的JSON类型参数"},
		{`[] true`, "5000", "not close json text, token : true  请检查参数中的JSON类型参数"},
	}
	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			out := checkConfig(tc.input, "JSON")
			if tc.code == "" && out == nil || out != nil && out.Code == tc.code && out.Message == tc.message {
				return
			}
			t.Fatalf("expected (%q, %q), got %+v", tc.code, tc.message, out)
		})
	}
}

func TestImportedRows(t *testing.T) {
	db := testDB(t)
	if _, err := db.Exec(`
INSERT INTO config_cfg_history(id,c_id,name,code,config,version,last_updated_time) VALUES
 ('history-first','config-existing','existing','existing','[]','v1','2024-01-01 12:00:00.050+00'),
 ('history-tie','config-existing','existing','existing','[]','v1','2024-01-01 12:00:00.490+00'),
 ('history-older','config-existing','existing','existing','[]','v1','2024-01-01 11:59:59.050+00');
INSERT INTO config_env(id,name,code,config_list) VALUES ('env-imported','imported','imported',',,');`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, db, nil)
	latestReq := httptest.NewRequest(http.MethodGet, Prefix+"/cfg/history/getLatestVersion?cId=config-existing", nil)
	latestResult := httptest.NewRecorder()
	mux.ServeHTTP(latestResult, latestReq)
	var latest struct {
		Data []configHistoryView
	}
	if err := json.Unmarshal(latestResult.Body.Bytes(), &latest); err != nil || len(latest.Data) != 2 {
		t.Fatalf("expected both history rows tied at the latest second, got %s: %v", latestResult.Body, err)
	}
	for _, row := range latest.Data {
		if row.ID == "history-older" || row.CreatedTime != nil {
			t.Fatalf("unexpected imported history row: %+v", row)
		}
	}

	results := make(chan string, 2)
	for range 2 {
		go func() {
			req := httptest.NewRequest(http.MethodPut, Prefix+"/env", strings.NewReader(`{"id":"env-imported","name":"imported","code":"ignored"}`))
			req.Header.Set("userid", "editor")
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, req)
			results <- res.Body.String()
		}()
	}
	for range 2 {
		if result := <-results; result != `{"code":"200","data":[],"message":"SUCCESS"}` {
			t.Fatalf("unexpected update result: %s", result)
		}
	}
	var version int32
	if err := db.QueryRow(`SELECT version FROM config_env WHERE id='env-imported'`).Scan(&version); err != nil || version != 1 {
		t.Fatalf("legacy null version should advance to 0 then 1, got %d: %v", version, err)
	}
	var snapshotCount int
	if err := db.QueryRow(`SELECT count(*) FROM config_env_history WHERE e_id='env-imported' AND (version IS NULL OR version=0) AND config_list IS NULL`).Scan(&snapshotCount); err != nil || snapshotCount != 2 {
		t.Fatalf("expected both pre-update snapshots, with Java CSV normalization, got %d: %v", snapshotCount, err)
	}
}
