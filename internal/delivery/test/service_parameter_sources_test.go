package delivery_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"hiops/internal/store"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/specification"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	delivery "hiops/internal/testkit/trackone"
)

func parameterImportFixtureScope() wire.ParameterImportScope {
	return wire.ParameterImportScope{Environment: "fixture", Application: "app", Authorize: func(_ context.Context, _ *sql.Tx, actor string, _ bool) (bool, error) {
		return actor != "", nil
	}}
}

func TestServiceParameterSourcesAndApplicationResolution(t *testing.T) {
	db := isolatedDB(t)
	if _, e := db.Exec(preparation.PreparationSchema + specification.SpecificationSchema + parameter.ParameterImportSchema + parameter.ParameterImportWorkSchema + configcenter.UnifiedDictionarySchema + store.EnvTableRenamesDDL); e != nil {
		t.Fatal(e)
	}
	_, e := db.Exec(`INSERT INTO delivery_projects(id,name,version) VALUES('delivery','test','5.2');
 INSERT INTO delivery_project_progresses(id,deploy_preparation) VALUES('delivery','{"9":{"preserved":true}}');
 INSERT INTO config_dictionaries(id,namespace,item_type,code,name,value) VALUES('rule','delivery','data','parameter.version.encrypt.keyword','parameter.version.encrypt.keyword','password');
 INSERT INTO delivery_service_specifications(id,service_name,app_id,template_match,parameter_name,cpu_apply,cpu_limit,memory_apply,memory_limit,node_apply)
 VALUES('spec','api','app','x','Web','100m','500m','200Mi','500Mi',2)`)
	if e != nil {
		t.Fatal(e)
	}
	root := t.TempDir()
	base := "5.2/service_config/"
	dir := filepath.Join(root, base, "nested")
	if e = os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	write := func(name string, data []byte) {
		t.Helper()
		if e := os.WriteFile(filepath.Join(root, base, name), data, 0600); e != nil {
			t.Fatal(e)
		}
	}
	write("nested/a.json", []byte(`[{"name":"port","value":"8022","appid":"app","mapping":"web"},{"key":"PORT","value":"wrong","appid":"app","mapping":"web"},{"name":"password","value":"fixture-private-value","appid":"app","mapping":"web"},{"name":"spec@WebCPU","value":"overlap","appid":"app","mapping":"web"},{"name":"skipped"}]`))
	book, err := preparation.MakeBook("params", parameter.ParameterColumns, []wire.Object{{"keyName": "region", "keyValue": "east", "mapping": "web", "appid": "app"}})
	if err != nil {
		t.Fatal(err)
	}
	write("nested/b.xlsx", book.Bytes())
	write("nested/bad.json", []byte("{"))
	write("ignored.txt", []byte("ignored"))
	opts := wire.Options{VersionSourceDir: root, CredentialKey: strings.Repeat("13", 32), ParameterImport: parameterImportFixtureScope()}
	m := http.NewServeMux()
	delivery.Register(m, db, nil, opts)
	hit := func(method, path string, body any, role string, success bool) wire.Object {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(wire.Document(body)))
		req.Header.Set("X-HiOPS-Role", role)
		req.Header.Set("userid", "fixture")
		m.ServeHTTP(w, req)
		var out wire.Object
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || (out["code"] == "200") != success {
			t.Fatalf("%s %s %s", method, path, w.Body.String())
		}
		return out
	}
	query := "?projectId=delivery"
	files := hit("POST", parameter.ServiceParameterSelectPath+query, nil, "viewer", true)["data"].([]any)
	if len(files) != 3 || !strings.Contains(wire.Document(files), "nested/a.json") {
		t.Fatal(files)
	}
	hit("POST", parameter.ServiceParameterImportPath+query, []wire.Object{{"filePath": "other/service_config/escape.json"}}, "operator", false)
	imports := hit("POST", parameter.ServiceParameterImportPath+query, files, "operator", true)
	if imports["data"] != "成功导入3个文件" {
		t.Fatal(imports)
	}
	if again := hit("POST", parameter.ServiceParameterImportPath+query, files, "operator", true); again["data"] != "成功导入0个文件" {
		t.Fatal(again)
	}
	for index := 0; index < 4; index++ {
		did, e := parameter.ProcessParameterImport(context.Background(), db, opts)
		if e != nil || did != (index < 3) {
			t.Fatal(index, did, e)
		}
	}
	var raw, stored string
	var count int
	if e := db.QueryRow("SELECT deploy_preparation FROM delivery_project_progresses WHERE id='delivery'").Scan(&raw); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(raw, "preserved") || strings.Count(raw, `"status":"success"`) != 2 || !strings.Contains(raw, `"status":"fail"`) || strings.Contains(raw, "fixture-private-value") || !strings.Contains(raw, "serviceParameterUpdate") {
		t.Fatal("invalid job result: retained history, success/failure receipts or secret masking")
	}
	if e := db.QueryRow("SELECT key_value FROM delivery_parameter_versions WHERE key_name='password'").Scan(&stored); e != nil || !strings.HasPrefix(stored, wire.ProtectedGlobalPrefix) {
		t.Fatal("expected protected storage", e)
	}
	if e := db.QueryRow("SELECT count(*) FROM delivery_parameter_versions").Scan(&count); e != nil || count != 4 {
		t.Fatal("dedup", count, e)
	}
	messages := hit("POST", parameter.IntegrationParamFilesPath, []string{base + "nested/a.json", "", base + "nested/b.xlsx"}, "operator", true)["data"].([]any)
	if len(messages) != 2 || !strings.Contains(fmt.Sprint(messages[0]), "更改0个") || !strings.Contains(fmt.Sprint(messages[1]), "更改0个") {
		t.Fatal(messages)
	}
	hit("PUT", parameter.GlobalParameterPath, wire.Object{"key": "port", "value": "global-shadowed", "appid": "app"}, "admin", true)
	hit("PUT", parameter.GlobalParameterPath, wire.Object{"key": "public", "value": "one", "appid": "app"}, "admin", true)
	rows := hit("GET", parameter.AppParametersPath+"?appid=app", nil, "viewer", true)["data"].([]any)
	merged := wire.Object{}
	for _, v := range rows {
		row := v.(map[string]any)
		merged[wire.Str(row["keyName"])] = row["keyValue"]
	}
	if len(rows) != len(merged) || merged["spec@WebCPU"] != "100m" || merged["port"] != "8022" || merged["public"] != "one" || merged["password"] != wire.MaskedStorageKey {
		t.Fatal("application merge order or masking")
	}
	private := hit("GET", parameter.AppParametersPath+"?appid=app&key=password", nil, "admin", true)["data"].([]any)
	if len(private) != 1 || private[0].(map[string]any)["keyValue"] != "fixture-private-value" {
		t.Fatal("authorized decryption failed")
	}
	hidden := hit("GET", parameter.ParameterPrefix+"/service/last", nil, "operator", true)
	if strings.Contains(wire.Document(hidden), httpx.LegacySecretPrefix) || strings.Contains(wire.Document(hidden), "fixture-private-value") {
		t.Fatal("ciphertext or plaintext returned to the editing table")
	}
	hit("GET", parameter.AppParametersPath, nil, "viewer", false)
}
