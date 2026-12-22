package delivery_test

import (
	"encoding/base64"
	"encoding/json"
	"hiops/internal/store"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/specification"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	delivery "hiops/internal/testkit/trackone"
)

func TestEngineeringTemplateParameterSources(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(preparation.PreparationSchema + configcenter.UnifiedDictionarySchema + store.EnvTableRenamesDDL + wire.SchedulePauseReasonSchema); err != nil {
		t.Fatal(err)
	}
	seedPreparation(t, db)
	const app = "app-fixture"
	const fixtureValue = "synthetic-template-parameter"
	credential := strings.Repeat("12", 32)
	sealed, err := keyring.SealCredential(credential, "service/STACK-A/AccessKey", fixtureValue)
	if err != nil {
		t.Fatal(err)
	}
	protected := wire.ProtectedGlobalPrefix + base64.RawStdEncoding.EncodeToString(sealed)
	if _, err := db.Exec(`INSERT INTO delivery_service_specifications
 (id,service_name,app_id,template_match,parameter_name,cpu_apply,cpu_limit,memory_apply,memory_limit,node_apply) VALUES
 ('other-spec','A','another-app','stack-a','Resource','9','9','1Gi','1Gi',9);
 UPDATE delivery_project_progresses SET deploy_preparation=jsonb_set(deploy_preparation::jsonb,'{9,templateList,1,appid}','"another-app"')::text
 WHERE id='prep-fixture'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO delivery_parameter_versions
 (id,key_name,key_value,parameter_type,appid,mapping,version_tag,version_time,last_updated_time,encrypt_tag) VALUES
 ('spec-shadow','spec@resourcereplicas','obsolete','service','app-fixture','STACK-A','last',1,'2025-01-06','1'),
 ('port-old','port','old','service','app-fixture','stack-a','last',1,'2025-01-03',NULL),
 ('port','Port','current','service','app-fixture','stack-a','last',1,'2025-01-04',NULL),
 ('other-port','Port','another','service','another-app','stack-a','last',1,'2025-01-06',NULL),
 ('archived-port','Port','archive','service','app-fixture','stack-a','project',1,'2025-01-06',NULL),
 ('other-stack','port','other stack','service','app-fixture','stack-b','last',1,'2025-01-06',NULL),
 ('token','AccessKey',$1,'service','app-fixture','STACK-A','last',1,'2025-01-05','1'),
 ('dotted','İ','dotted','service','app-fixture','stack-a','last',1,'2025-01-05',NULL),
 ('dotted-old','i'||U&'\0307','old','service','app-fixture','stack-a','last',1,'2025-01-04',NULL),
 ('undotted','i','undotted','service','app-fixture','stack-a','last',1,'2025-01-04',NULL),
 ('mapping-upper','Name','mapping upper','service','app-fixture','STACK-I','last',1,'2025-01-05',NULL),
 ('mapping-dotless','name','mapping dotless','service','app-fixture','stack-ı','last',1,'2025-01-04',NULL),
 ('mapping-alias','Shared','alias','service','app-fixture','stack-İ','last',1,'2025-01-04',NULL),
 ('mapping-shadow','shared','root duplicate','service','app-fixture','stack-i'||U&'\0307','last',1,'2025-01-05',NULL),
 ('global-port','Port','global upper','global','app-fixture',NULL,'last',1,'2025-01-04',NULL),
 ('global-port-lower','port','global lower','global','app-fixture',NULL,'last',1,'2025-01-05',NULL),
 ('global-port-old','Port','global old','global','app-fixture',NULL,'last',1,'2025-01-03',NULL),
 ('global-other','Port','another','global','another-app',NULL,'last',1,'2025-01-06',NULL)`, protected); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	values, err := parameter.ReadTemplateValues(t.Context(), tx, app, "StAcK-a", credential)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]wire.TemplateValue{
		"spec@ResourceCPU": {Value: "1"}, "spec@ResourceCPULimit": {Value: "2"},
		"spec@ResourceMemory": {Value: "512Mi"}, "spec@ResourceMemoryLimit": {Value: "1Gi"},
		"spec@ResourceReplicas": {Value: "3"}, "note": {Value: "enabled"},
		"Port": {Value: "current"}, "AccessKey": {Value: fixtureValue, Sensitive: true},
		"İ": {Value: "dotted"}, "i": {Value: "undotted"},
	}
	if len(values.Service) != len(want) {
		t.Fatalf("got %d mapped inputs, want %d", len(values.Service), len(want))
	}
	for name, entry := range want {
		if values.Service[name] != entry {
			t.Errorf("unexpected validation parameter %q", name)
		}
	}
	if len(values.Global) != 2 || values.Global["Port"].Value != "global upper" || values.Global["port"].Value != "global lower" {
		t.Fatal("unexpected global parameter selection")
	}
	other, err := parameter.ReadTemplateValues(t.Context(), tx, app, "STACK-B", credential)
	if err != nil || len(other.Service) != 1 || other.Service["port"].Value != "other stack" {
		t.Fatal("unexpected input selection for the second mapping", err)
	}
	folded, err := parameter.ReadTemplateValues(t.Context(), tx, app, "stack-I", credential)
	if err != nil || len(folded.Service) != 2 || folded.Service["Name"].Value != "mapping upper" || folded.Service["name"].Value != "mapping dotless" {
		t.Fatal("unexpected case-insensitive mapping selection", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	delivery.Register(mux, db, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("appid", app)
			next.ServeHTTP(w, r)
		})
	})
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodPost, delivery.ServicePrefix+"/init?projectId=prep-fixture", nil))
	var reply wire.Result
	if err := json.Unmarshal(response.Body.Bytes(), &reply); err != nil || reply.Code != "200" {
		t.Fatal("deployment preparation failed", err)
	}
	var deploy, dialing string
	if err := db.QueryRow(`SELECT deploy_parameter,dialing_test FROM delivery_service_logs WHERE id='prep-a'`).Scan(&deploy, &dialing); err != nil {
		t.Fatal(err)
	}
	var params struct{ ServiceConfig []wire.Object }
	var checks struct {
		Config struct {
			ScriptTest struct{ ServiceConfig []wire.Object }
		}
	}
	if err := json.Unmarshal([]byte(deploy), &params); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(dialing), &checks); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(params.ServiceConfig, checks.Config.ScriptTest.ServiceConfig) {
		t.Fatal("deployment and script inputs differ")
	}
	if len(params.ServiceConfig) != len(want) || params.ServiceConfig[0]["name"] != "spec@ResourceCPU" {
		t.Fatal("unexpected prepared parameter count or order")
	}
	for _, param := range params.ServiceConfig {
		name := wire.Str(param["name"])
		expected, found := want[name]
		if expected.Sensitive {
			// Prepared inputs retain the stored representation.
			expected.Value = protected
		}
		if !found || param["value"] != expected.Value || param["appid"] != app {
			t.Errorf("unexpected prepared parameter %q", name)
		}
	}
}

func TestEngineeringTemplateParameterKeysShareNamespace(t *testing.T) {
	db, srv := provisionPreparation(t)
	seedPreparation(t, db)
	const app = "app-fixture"
	const project = "?projectId=prep-fixture"
	client := preparationClient{base: srv.URL}
	post := func(path string, body any) {
		t.Helper()
		if out := client.json(t, http.MethodPost, path, body); out["code"] != "200" {
			t.Fatalf("registration or preparation failed at %s", path)
		}
	}
	post(preparation.CatalogPrefix, wire.Object{"serviceName": "alias", "serviceLevel": "1", "appId": app, "templateMatch": "stack-a_api", "deployType": httpx.LegacyDeployTypeContainer, "testType": "SCRIPT"})
	post(specification.SpecificationPrefix, wire.Object{"serviceName": "alias", "appId": app, "templateMatch": "stack-a_api", "parameterName": "Resource",
		"cpuApply": "1", "cpuLimit": "2", "memoryApply": "512Mi", "memoryLimit": "1Gi", "nodeApply": 2})
	for _, input := range []wire.Object{
		{"appid": app, "mapping": "stack-a", "keyName": "api_cpu", "keyValue": "shadowed"},
		{"appid": app, "mapping": "STACK-A_api", "keyName": "cpu", "keyValue": "unrelated-protected-value"},
		{"appid": app, "mapping": "stack-a", "keyName": "foreign_cpu", "keyValue": "local"},
		{"appid": "another-app", "mapping": "stack-a_foreign", "keyName": "cpu", "keyValue": "outside-app"},
	} {
		post(parameter.ParameterPrefix+"/create/project/service", input)
	}
	post(parameter.ParameterPrefix+"/save/project/service"+project, []wire.Object{
		{"appid": app, "mapping": "stack-a", "keyName": "api_spec@ResourceCPU", "keyValue": "shadowed by other mapping's specification"},
	})
	if _, err := db.Exec(`UPDATE delivery_parameter_versions
 SET last_updated_time = CASE key_name WHEN 'cpu' THEN '2025-02-04'::timestamp ELSE '2025-02-01'::timestamp END,
     encrypt_tag = CASE WHEN key_name='cpu' THEN '1' ELSE encrypt_tag END
 WHERE parameter_type='service' AND key_name IN ('api_cpu','cpu','foreign_cpu','api_spec@ResourceCPU');
 INSERT INTO delivery_parameter_versions
 (id,key_name,key_value,parameter_type,appid,mapping,version_tag,version_time,last_updated_time) VALUES
 ('global-collision','api_cpu','global','global','app-fixture',NULL,'last',1,'2025-02-05'),
 ('missing-mapping','legacy','untargeted','service','app-fixture',NULL,'last',1,'2025-02-05'),
 ('named-null','legacy','shadowed','service','app-fixture','null','last',1,'2025-02-04')`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	values, err := parameter.ReadTemplateValues(t.Context(), tx, app, "STACK-A", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"api_cpu", "api_spec@ResourceCPU"} {
		if _, exists := values.Service[name]; exists {
			t.Errorf("shadowed validation parameter %q was selected", name)
		}
	}
	if values.Service["foreign_cpu"].Value != "local" || values.Global["api_cpu"].Value != "global" {
		t.Error("application isolation or global parameter selection changed")
	}
	nullMapping, err := parameter.ReadTemplateValues(t.Context(), tx, app, "NULL", "")
	if err != nil || len(nullMapping.Service) != 0 {
		t.Error("the legacy null mapping should claim the key before filtering", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	post(delivery.ServicePrefix+"/init"+project, nil)
	var deploy, dialing string
	if err := db.QueryRow(`SELECT deploy_parameter,dialing_test FROM delivery_service_logs WHERE id='prep-a'`).Scan(&deploy, &dialing); err != nil {
		t.Fatal(err)
	}
	var params struct{ ServiceConfig []wire.Object }
	var checks struct {
		Config struct {
			ScriptTest struct{ ServiceConfig []wire.Object }
		}
	}
	if err := json.Unmarshal([]byte(deploy), &params); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(dialing), &checks); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(params.ServiceConfig, checks.Config.ScriptTest.ServiceConfig) {
		t.Error("deployment and script inputs differ")
	}
	var foundLocal bool
	for _, param := range params.ServiceConfig {
		switch param["name"] {
		case "api_cpu", "api_spec@ResourceCPU", "cpu":
			t.Error("deployment preparation selected a shadowed or unrelated parameter")
		case "foreign_cpu":
			foundLocal = param["value"] == "local"
		}
	}
	if !foundLocal {
		t.Error("deployment preparation missed the local parameter")
	}
}
