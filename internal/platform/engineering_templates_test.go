package platform

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"liveops/internal/iacprovider"
	"liveops/internal/legacydelivery"
	"liveops/internal/legacyobject"
)

func TestEngineeringTemplatesSelectAndImportVersionedFiles(t *testing.T) {
	root := t.TempDir()
	put := func(name, contents string) {
		t.Helper()
		f := filepath.Join(root, "7.0", filepath.FromSlash(name))
		if e := os.MkdirAll(filepath.Dir(f), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(f, []byte(contents), 0600); e != nil {
			t.Fatal(e)
		}
	}
	put("templates/iac/service/api.yaml", "metadata:\n  name: API\ninputs:\n  count:\n    value: 3\n")
	put("templates/iac/service/z.json", `{"metadata":{"name":"later"}}`)
	put("templates/iac/broken/invalid.yaml", "metadata: [")
	put("templates/appdeploy/cache.json", `{"appId":"main","amId":"cache","amName":"Cache","amVersion":"2","amType":"app","steps":[{"stepType":"startStep","stepName":"开始"}]}`)
	put("templates/appdeploy/other.json", `{"appId":"other","amId":"private","amName":"Other","amVersion":"3","amType":"app"}`)
	db := environmentTestDB(t)
	s, e := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, Delivery: legacydelivery.Options{TemplateTargetDir: root, VersionSourceDir: t.TempDir()}})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("INSERT INTO legacy_deploy_project(id,name,version,description) VALUES('project-tpl','模板工程','7.0','工程说明')"); e != nil {
		t.Fatal(e)
	}
	h := s.Handler(nil)
	session := loginProjectionUser(t, h, "admin")
	call := func(path string, args any, expected string) portalInput {
		t.Helper()
		var r portalInput
		identityRequest(t, h, "POST", engineeringTemplatePrefix+path, args, session, 200, &r)
		if r["code"] != expected {
			t.Fatal(path, r)
		}
		return r
	}
	call("/select/obs?projectId=missing", nil, "201")
	options := call("/select/obs?projectId=project-tpl", nil, "200")
	items := options["data"].([]any)
	if len(items) != 2 || portalText(items[0].(map[string]any), "name") != "API" || portalText(items[1].(map[string]any), "id") != "cache" {
		t.Fatal(options)
	}
	selected := items[0].(map[string]any)
	call("/import/obs?projectId=project-tpl", []any{}, "201")
	if selected["filePath"] != "service/api.yaml" || selected["status"] != "noImport" {
		t.Fatal(selected)
	}
	imported := call("/import/obs?projectId=project-tpl", items, "200")["data"].([]any)
	app := imported[0].(map[string]any)
	iac := imported[1].(map[string]any)
	if app["status"] != "success" || app["name"] != "Cache" || iac["version"] != "v1.0.0" || iac["status"] != "success" {
		t.Fatal(imported)
	}
	var n int
	if e = db.QueryRow("SELECT count(*) FROM liveops_deployment_doc WHERE id='cache' AND payload->>'appId'='main'").Scan(&n); e != nil || n != 1 {
		t.Fatal("model was not imported", n, e)
	}
	put("templates/iac/service/api.yaml", "metadata:\n  name: API\ninputs:\n  count:\n    value: 6\n")
	updated := call("/import/obs?projectId=project-tpl", []any{selected}, "200")["data"].([]any)[0].(map[string]any)
	if updated["sourceVersion"] != "v1.0.0" || updated["version"] != "v1.0.1" || updated["id"] != iac["id"] {
		t.Fatal(updated)
	}
	var detail, previous string
	if e = db.QueryRow("SELECT detail FROM config_model_detail WHERE id=$1", iac["id"]).Scan(&detail); e != nil || !strings.Contains(detail, `"value":6`) {
		t.Fatal(detail, e)
	}
	if e = db.QueryRow("SELECT detail FROM config_model_history WHERE model_id=$1 AND version='v1.0.0'", iac["id"]).Scan(&previous); e != nil || !strings.Contains(previous, `"value":3`) {
		t.Fatal(previous, e)
	}
	bad := call("/import/obs?projectId=project-tpl", []portalInput{{"deployType": "iac", "filePath": "../other.json"}, {"deployType": "appDeploy", "appid": "other", "id": "private", "templateType": "model"}}, "200")["data"].([]any)
	for _, row := range bad {
		if row.(map[string]any)["status"] != "fail" {
			t.Fatal(bad)
		}
	}

	var cloudVersion string
	reject := false
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" || r.URL.Query().Get("appid") != "assigned" {
			t.Error("provider identity mismatch")
		}
		var data any
		switch r.URL.Path {
		case "/rest/v2/template/list":
			if r.Method != "GET" || r.URL.Query().Get("name") != "API" {
				t.Error("invalid provider selector")
			}
			data = []portalInput{}
			if cloudVersion != "" {
				data = []portalInput{{"name": "API", "id": "external-id", "version": cloudVersion}}
			}
		case "/rest/v2/template/create", "/rest/v2/template/version/create":
			var body portalInput
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || body["description"] != "工程说明" || mapField(body["content"].(map[string]any), "metadata")["name"] != "API" {
				t.Error("invalid template import")
			}
			if reject {
				json.NewEncoder(w).Encode(portalInput{"code": "201"})
				return
			}
			if cloudVersion == "" {
				if body["type"] != "private" || body["name"] != "API" {
					t.Error("invalid create")
				}
				data = portalInput{"templateId": "external-id"}
			} else if r.URL.Query().Get("id") != "external-id" {
				t.Error("invalid update id")
			}
			cloudVersion = portalText(body, "version")
		default:
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(portalInput{"code": "200", "data": data})
	}))
	defer provider.Close()
	cl, e := iacprovider.New(provider.URL, "fixture")
	if e != nil {
		t.Fatal(e)
	}
	s.options.IaCProvider = cl.WithScope("assigned", "")
	row := call("/import/obs?projectId=project-tpl", []any{selected}, "200")["data"].([]any)[0].(map[string]any)
	if row["id"] != "external-id" || row["version"] != "v1.0.0" {
		t.Fatal(row)
	}
	cloudVersion = "v1.99.99"
	row = call("/import/obs?projectId=project-tpl", []any{selected}, "200")["data"].([]any)[0].(map[string]any)
	if row["sourceVersion"] != "v1.99.99" || row["version"] != "v2.0.0" {
		t.Fatal(row)
	}
	reject = true
	row = call("/import/obs?projectId=project-tpl", []any{selected}, "200")["data"].([]any)[0].(map[string]any)
	if row["status"] != "fail" {
		t.Fatal("provider rejection accepted", row)
	}
}

func TestEngineeringTemplateSelectionFromSignedTargetBucket(t *testing.T) {
	const prefix = "6.0/templates/iac"
	var requests int
	objects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS target:") || !strings.HasPrefix(r.URL.Path, "/templates") {
			http.Error(w, "wrong target", 403)
			return
		}
		requests++
		switch {
		case r.URL.Query().Get("prefix") == prefix+"/":
			io.WriteString(w, "<ListBucketResult><IsTruncated>false</IsTruncated><CommonPrefixes><Prefix>"+prefix+"/service/</Prefix></CommonPrefixes></ListBucketResult>")
		case r.URL.Query().Get("prefix") == prefix+"/service/":
			io.WriteString(w, "<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>"+prefix+"/service/base.json</Key></Contents></ListBucketResult>")
		case r.URL.Path == "/templates/"+prefix+"/service/base.json":
			io.WriteString(w, `{"metadata":{"name":"object-template"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer objects.Close()
	s := &Server{options: Options{Delivery: legacydelivery.Options{VersionSourceDir: t.TempDir(), TemplateTargetBucket: "templates", Storage: legacyobject.ObjectStore{Endpoint: objects.URL, DefaultBucket: "other", AccessKey: "target", SecretKey: "fixture"}}}}
	entries, e := s.engineeringTemplateSource().selectIaC(t.Context(), "6.0")
	if e != nil || len(entries) != 1 || entries[0]["name"] != "object-template" || entries[0]["filePath"] != "service/base.json" || requests != 3 {
		t.Fatal(entries, e, requests)
	}
}

func TestEngineeringTemplateQueueAndStageValidation(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "1.0", "templates", "iac", "web")
	if e := os.MkdirAll(base, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(base, "site.json"), []byte(`{"metadata":{"name":"Site"},"spec":{"data":{"configured":{"value":"confirmed"},"blank":{"value":""},"hidden":{"value":"actual-secret","sensitive":true}},"message":"${configured} ${blank} ${absent} ${hidden} ${resource::id}"}}`), 0600); e != nil {
		t.Fatal(e)
	}
	db := environmentTestDB(t)
	s, e := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, Delivery: legacydelivery.Options{TemplateTargetDir: root}})
	if e != nil {
		t.Fatal(e)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.Exec(q, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec("INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('batch','工程','1.0','deploy')")
	exec(`INSERT INTO legacy_deploy_progress(id,deploy_preparation) VALUES('batch','{"6":{"keep":true}}')`)
	h := s.Handler(nil)
	session := loginProjectionUser(t, h, "admin")
	call := func(op string, body any, ok bool) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, h, "POST", engineeringTemplatePrefix+"/"+op+"?projectId=batch", body, session, 200, &out)
		if (out["code"] == "200") != ok {
			t.Fatal(op, out)
		}
		return out
	}
	progress := func() portalInput {
		t.Helper()
		var raw string
		if e = db.QueryRow("SELECT deploy_preparation FROM legacy_deploy_progress WHERE id='batch'").Scan(&raw); e != nil {
			t.Fatal(e)
		}
		var value portalInput
		if json.Unmarshal([]byte(raw), &value) != nil || mapField(value, "6")["keep"] != true {
			t.Fatal(raw)
		}
		return mapField(value, "8")
	}
	work := func(expect bool) {
		t.Helper()
		done, e := s.processEngineeringTemplates(t.Context())
		if e != nil || done != expect {
			t.Fatal(done, e)
		}
	}
	row := call("select/obs", nil, true)["data"].([]any)[0].(map[string]any)
	row["mapping"] = "web"
	call("import/obs/async", []portalInput{row, {"deployType": "iac", "filePath": "../escape.json"}}, false)
	work(false)
	for i := 0; i < 2; i++ {
		out := call("import/obs/async", []portalInput{row}, true)
		want := "异步导入1个"
		if i == 1 {
			want = "异步导入0个"
		}
		if !strings.Contains(portalText(out, "data"), want) {
			t.Fatal(out)
		}
	}
	if progress()["templateList"].([]any)[0].(map[string]any)["status"] != "inImport" {
		t.Fatal(progress())
	}
	work(true)
	work(false)
	item := progress()["templateList"].([]any)[0].(map[string]any)
	if item["status"] != "success" || item["version"] != "v1.0.0" {
		t.Fatal(item)
	}
	id := item["id"].(string)
	if !strings.Contains(portalText(call("import/obs/async", []portalInput{row}, true), "data"), "导入0个") {
		t.Fatal("replayed import")
	}
	work(false)
	validate := func() portalInput {
		t.Helper()
		call("validate/async", []string{id, "missing-id", id}, true)
		call("validate/async", []string{id}, true)
		if mapField(mapField(progress(), "templateValidate"), id)["status"] != "run" {
			t.Fatal(progress())
		}
		work(true)
		work(false)
		return mapField(mapField(progress(), "templateValidate"), id)
	}
	out := validate()
	values := mapField(mapField(out, "result"), "parameterCheckResult")
	if out["status"] != "fail" || values["missingList"].([]any)[0] != "absent" || mapField(values, "normalMap")["hidden"] != "******" || mapField(values, "normalMap")["configured"] != "confirmed" {
		t.Fatal(out)
	}
	if _, ok := mapField(values, "warnMap")["blank"]; !ok {
		t.Fatal(values)
	}
	exec(`INSERT INTO legacy_deploy_parameter_version(id,key_name,key_value,parameter_type,version_tag,appid,version_time) VALUES('x','absent','added','global','last','main',1)`)
	if out = validate(); out["status"] != "warn" {
		t.Fatal(out)
	}
	exec(`INSERT INTO legacy_deploy_parameter_version(id,key_name,key_value,parameter_type,version_tag,appid,version_time,mapping) VALUES('y','blank','done','service','last','main',1,'WEB')`)
	if out = validate(); out["status"] != "success" {
		t.Fatal(out)
	}
	fresh := call("select/obs", nil, true)["data"].([]any)[0].(map[string]any)
	call("import/obs/async", []portalInput{fresh}, true)
	exec("UPDATE liveops_engineering_template_work SET state='running',lease='abandoned',expires=now()-interval '1 second' WHERE operation='import'")
	work(true)
	if !strings.Contains(portalText(progress()["templateList"].([]any)[0].(map[string]any), "message"), "回执中断") {
		t.Fatal(progress())
	}
	call("import/obs/async", []portalInput{fresh}, true)
	work(false)
	var versions int
	if e = db.QueryRow("SELECT count(*) FROM config_model_history WHERE model_id=$1", id).Scan(&versions); e != nil || versions != 1 {
		t.Fatal("replayed uncertain mutation", versions, e)
	}
}

func TestEngineeringTemplateValidationUsesMappedInputsAndProviderGrammar(t *testing.T) {
	db := environmentTestDB(t)
	var accepted any = false
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer grammar-fixture" {
			t.Error("missing provider credential")
		}
		switch r.URL.Path {
		case "/rest/v2/template/detail":
			json.NewEncoder(w).Encode(portalInput{"code": "200", "data": portalInput{"content": portalInput{"metadata": portalInput{"name": "ordered"}, "spec": portalInput{"data": portalInput{"limit": portalInput{"value": "old"}}, "message": "${limit}"}}}})
		case "/rest/v1/stack/grammarcheck":
			var model portalInput
			if json.NewDecoder(r.Body).Decode(&model) != nil || mapField(mapField(mapField(model, "spec"), "data"), "limit")["value"] != "service-value" {
				t.Error("provider did not receive the mapped value")
			}
			json.NewEncoder(w).Encode(portalInput{"success": accepted, "code": "ok", "unneededDetails": "private-echo"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()
	cl, e := iacprovider.New(provider.URL, "grammar-fixture")
	if e != nil {
		t.Fatal(e)
	}
	s, e := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, IaCProvider: cl})
	if e != nil {
		t.Fatal(e)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.Exec(q, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec("INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('upgrade','升级验收','1','upgrade')")
	exec(`INSERT INTO legacy_deploy_parameter_version(id,key_name,key_value,parameter_type,version_tag,appid,version_time,mapping) VALUES
 ('service','limit','service-value','service','last','main',1,'custom'),('incorrect','limit','other-value','service','last','main',1,'no'),
 ('shared','limit','global-value','global','last','main',1,NULL)`)
	exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
 ('dp_appmodel_t','local','{"appId":"main","stepParams":[{"name":"limit"}]}'),
 ('dp_appmodelgroup_t','group','{"appId":"main","stepParams":[{"name":"missing"}]}')`)
	project, e := s.templateProject(t.Context(), "upgrade")
	if e != nil {
		t.Fatal(e)
	}
	row := portalInput{"id": "remote", "name": "ordered", "version": "v1.0.0", "deployType": "iac", "mapping": "CUSTOM"}
	check := func(want string) portalInput {
		t.Helper()
		out, e := s.validateEngineeringTemplate(t.Context(), project, row, nil)
		if e != nil || out["status"] != want {
			t.Fatal(out, e)
		}
		raw, e := json.Marshal(out)
		var saved portalInput
		if e != nil || json.Unmarshal(raw, &saved) != nil {
			t.Fatal("invalid persisted validation receipt", e)
		}
		return saved
	}
	out := check("fail")
	details := mapField(out, "result")
	if mapField(details, "grammarCheckResult")["success"] != false || mapField(mapField(details, "parameterCheckResult"), "normalMap")["limit"] != "service-value" {
		t.Fatal(out)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "private-echo") {
		t.Fatal("provider payload leaked")
	}
	accepted = "true"
	check("success")
	row = portalInput{"id": "local", "deployType": "appDeploy", "templateType": "model", "appid": "main", "mapping": "custom"}
	out = check("success")
	if mapField(mapField(out, "result"), "normalMap")["limit"] != "global-value" {
		t.Fatal(out)
	}
	row["id"] = "group"
	row["templateType"] = "groupModel"
	check("fail")
	row["appid"] = "unrelated"
	if _, e = s.validateEngineeringTemplate(t.Context(), project, row, nil); e == nil {
		t.Fatal("accepted foreign application")
	}
}
