package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"liveops/internal/legacyconfigcenter"
	"liveops/internal/legacydelivery"
)

func TestAppModelDeploymentLabelDefaults(t *testing.T) {
	var mu sync.Mutex
	var writes []document
	f := newRuntimeStepFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body document
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("label defaults unexpectedly used a Runtime read")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		writes = append(writes, body)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"data":"success"}`))
	}))
	if _, err := f.s.db.Exec(legacyconfigcenter.Schema + `
INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES
('ops_configlabel_t','template','{"appId":"owner","labelName":"template defaults"}'),
('ops_configlabel_t','group','{"appId":"owner","labelName":"group defaults"}'),
('ops_configlabel_t','foreign','{"appId":"another-app","labelName":"foreign defaults"}'),
('ops_configparams_t','template-selected','{"appId":"owner","confId":"template","type":"string","key":"selected","value":"template-value"}'),
('ops_configparams_t','template-extra','{"confId":"template","type":"string","key":"extra","value":"template-extra"}'),
('ops_configparams_t','group-extra','{"confId":"group","type":"string","key":"extra","value":"group-extra"}'),
('ops_configparams_t','foreign-extra','{"appId":"another-app","confId":"group","type":"string","key":"extra","value":"foreign-extra"}'),
('ops_configparams_t','protected','{"confId":"template","type":"pwd","key":"private","value":"protected-label-fixture"}')`); err != nil {
		t.Fatal(err)
	}
	save := func(name, label string) string {
		t.Helper()
		return f.call("POST", Prefix+"/save", "owner", fmt.Sprintf(`{"amName":%q,"amVersion":"1","amType":"app","share":"N","defaultFlageId":%q,
 "steps":[{"stepType":"syncIacConfigs","stepName":"write","configs":[{"key":"fixture.extra","inputParam":"extra"}]},
 {"stepType":"startStep","stepName":"tail","fixture":"${selected}"}]}`, name, label), "200").string("data")
	}
	explicit := `[{"key":"selected","type":"string","value":"explicit-value"}]`
	deploy := func(model, name, code string) string {
		t.Helper()
		return f.call("POST", DeployPrefix+"/deployApp", "owner", fmt.Sprintf(`{"amId":%q,"jobName":%q,"timeOut":30,"regions":"default","inputParams":%s}`, model, name, explicit), code).string("jobId")
	}
	model := save("default-source", "template")
	deployed := deploy(model, "single-defaults", "200")
	if rejected := deploy(save("wrong-scope", "foreign"), "foreign-defaults", "201"); rejected != "" {
		t.Fatal("foreign label produced a job")
	}
	f.call("POST", GroupPrefix+"/save", "owner", fmt.Sprintf(`{"groupName":"default-merge","groupVersion":"1","serviceName":"test","microService":"test",
 "defaultFlageId":"group","amMembers":[{"amId":%q,"aliaName":"member"}]}`, model), "200")
	group := f.call("POST", GroupPrefix+"/query", "owner", `{"groupName":"default-merge"}`, "200").objects("data")[0].string("id")
	run := objectField(f.call("POST", GroupPrefix+"/deploy", "owner", fmt.Sprintf(`{"groupId":%q,"jobName":"group-defaults","timeout":30,"inputParams":%s}`, group, explicit), "200"), "data")
	member := run.objects("groupMembers")[0].string("jobId")
	for id, wantExtra := range map[string]string{deployed: "template-extra", member: "group-extra"} {
		tx, err := f.s.db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		work, found, err := f.s.readRuntimeWork(t.Context(), tx, id, "owner")
		tx.Rollback()
		if err != nil || !found || work.inputs["selected"].string("value") != "explicit-value" ||
			work.inputs["extra"].string("value") != wantExtra || work.inputs["private"] != nil {
			t.Fatal("label defaults did not merge in request, group, model precedence", err)
		}
	}
	for range 4 {
		if err := f.tick(); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(writes) != 2 || f.state(deployed) != "success" || f.state(member) != "success" {
		t.Fatal("extended label keys did not reach both actual configuration writes")
	}
	values := map[string]bool{}
	for _, body := range writes {
		values[body.string("value")] = true
	}
	if !values["template-extra"] || !values["group-extra"] {
		t.Fatal("writes did not use the distinct model and group label inputs")
	}
}

func TestAppModelRuntimeDeploymentDefaults(t *testing.T) {
	db := modelDB(t)
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(RuntimeWorkSchema); err != nil {
		t.Fatal(err)
	}
	started, allowResponse := make(chan struct{}), make(chan struct{})
	var release sync.Once
	var mu sync.Mutex
	var reads atomic.Int32
	var failList atomic.Bool
	var writes []document
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var body document
			if json.NewDecoder(r.Body).Decode(&body) != nil || r.Header.Get("appKey") != "fixture-write" || body.string("appid") != "target" {
				t.Error("invalid configuration write")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			writes = append(writes, body)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"data":"success"}`))
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/registered" || r.URL.RawQuery != "" || r.ContentLength != 0 ||
			r.Header.Get("appKey") != "fixture-read" || r.Header.Get("authorization") != "fixture-read-auth" ||
			r.Header.Get("appid") != "target" || r.Header.Get("userid") != "admin" || r.Header.Get("key") != "" {
			t.Error("defaults query did not match the scoped list protocol")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if reads.Add(1) == 1 {
			close(started)
			select {
			case <-allowResponse:
			case <-r.Context().Done():
				return
			}
		}
		if failList.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"code":200,"data":[
 {"appid":"foreign","key":"release-flag","value":"foreign-value"},
 {"appid":"target","key":"release.flag","value":"listed-value"},
 {"appid":"target","key":"release-flag","value":"later-duplicate"},
 {"appid":"target","key":"runtime-hosts","value":"node-a;node-b node-a,"},
 {"appid":"target","key":"undeclared","value":"must-not-be-adopted"}]}`))
	}))
	t.Cleanup(upstream.Close)
	t.Cleanup(func() { release.Do(func() { close(allowResponse) }) })
	runtime, err := NewRuntimeGlobalParameterProvider("isolated", RuntimeGlobalParameterConfig{
		Endpoint: upstream.URL + "/registered", LocalApp: "owner", TargetApp: "target", ProviderApp: "sender",
		SetKey: "fixture-write", QueryKey: "fixture-read", QueryMethod: http.MethodGet, QueryAuthorization: "fixture-read-auth",
	}, upstream.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	var p *Provider
	p = p.WithRuntimeGlobalParameterProvider(runtime)
	var allowed atomic.Bool
	allowed.Store(true)
	credential := strings.Repeat("54", 32)
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, p, StorageSources{
		CredentialKey: credential,
		AuthorizeParameterDefaults: func(_ context.Context, _ *sql.Tx, actor string) (bool, error) {
			return actor == "trusted-account" && allowed.Load(), nil
		},
	})
	call := appDeployFixture(t, mux)
	const steps = `[{"stepType":"syncIacConfigs","stepName":"write","configs":[{"key":"fixture.flag","inputParam":"release_flag"},
 {"key":"fixture.hosts","inputParam":"runtime_hosts"}]},{"stepType":"startStep","stepName":"tail","fixture":"${release_flag}","hostInfos":"${runtime_hosts}"}]`
	save := func(app, name string) string {
		return call("POST", Prefix+"/save", app, fmt.Sprintf(`{"amName":%q,"amVersion":"1","amType":"app","share":"N","defaultFlageId":"global","steps":%s}`, name, steps), "200").string("data")
	}
	model, other := save("owner", "default list"), save("foreign", "foreign default list")
	request := func(model, name, explicit string) string {
		return fmt.Sprintf(`{"amId":%q,"jobName":%q,"regions":"default","timeOut":30%s}`, model, name, explicit)
	}
	type result struct {
		doc document
		err error
	}
	done := make(chan result, 1)
	go func() {
		doc, err := appDeployRequest(mux, "POST", DeployPrefix+"/deployApp", "owner", request(model, "revoked on response", ""))
		done <- result{doc, err}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("default list did not start")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	tx, err := db.BeginTx(ctx, nil)
	if err == nil {
		err = lockModelWrites(ctx, tx)
		tx.Rollback()
	}
	cancel()
	allowed.Store(false)
	release.Do(func() { close(allowResponse) })
	if err != nil {
		t.Fatal("blocked Runtime list held the database connection or model write lock", err)
	}
	denied := <-done
	if denied.err != nil || denied.doc.string("code") != "201" || denied.doc.string("jobId") != "" {
		t.Fatal("admission adopted values after read permission was revoked", denied.err)
	}
	call("POST", DeployPrefix+"/deployApp", "owner", request(model, "deny before list", ""), "201")
	const complete = `,"inputParams":[{"key":"release_flag","type":"string","value":"explicit-value"},
 {"key":"runtime_hosts","type":"hosts","value":[{"hostName":"explicit-node"}]}]`
	explicitJob := call("POST", DeployPrefix+"/deployApp", "owner", request(model, "complete explicit", complete), "200").string("jobId")
	call("POST", DeployPrefix+"/deployApp", "foreign", request(other, "no registered scope", ""), "201")
	if reads.Load() != 1 {
		t.Fatal("denied, fully explicit or unregistered admission performed a list request")
	}
	allowed.Store(true)
	job := call("POST", DeployPrefix+"/deployApp", "owner", request(model, "use list", ""), "200").string("jobId")
	call("POST", GroupPrefix+"/save", "owner", fmt.Sprintf(`{"groupName":"global group","groupVersion":"1","serviceName":"test","microService":"test",
 "defaultFlageId":"global","amMembers":[{"amId":%q,"aliaName":"member"}]}`, model), "200")
	group := call("POST", GroupPrefix+"/query", "owner", `{"groupName":"global group"}`, "200").objects("data")[0].string("id")
	run := objectField(call("POST", GroupPrefix+"/deploy", "owner", fmt.Sprintf(`{"groupId":%q,"jobName":"group list","timeout":30,
 "inputParams":[{"key":"release_flag","type":"string","value":"group-explicit"}]}`, group), "200"), "data")
	member := run.objects("groupMembers")[0].string("jobId")
	inline, err := json.Marshal(document{"kittingVersion": "fixture", "inputParams": document{}, "modelFormat": "json",
		"model": fmt.Sprintf(`{"amId":"inline-runtime-defaults","amName":"runtime inline fixture","amVersion":"1","amType":"app","steps":%s}`, steps)})
	if err != nil {
		t.Fatal(err)
	}
	failList.Store(true)
	call("POST", IACJobPrefix+"/template/deploy", "owner", string(inline), "201")
	var persisted bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family=$1 AND id='inline-runtime-defaults')`, modelFamily).Scan(&persisted); err != nil || persisted {
		t.Fatal("failed Runtime lookup left the IaC import partially committed", err)
	}
	failList.Store(false)
	iac := objectField(call("POST", IACJobPrefix+"/template/deploy", "owner", string(inline), "200"), "data").string("jobId")
	f := runtimeStepFixture{t: t, s: service{db: db, provider: p, credentialKey: credential}}
	for range 5 {
		if err := f.tick(); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if reads.Load() != 5 || len(writes) != 8 || f.state(job) != "success" || f.state(member) != "success" || f.state(explicitJob) != "success" || f.state(iac) != "success" {
		t.Fatal("expected one list per authorized admission and actual writes for four jobs")
	}
	values := map[string]int{}
	for _, body := range writes {
		values[body.string("value")]++
	}
	if values["listed-value"] != 2 || values["node-a,node-b,node-a"] != 3 || values["explicit-value"] != 1 ||
		values["group-explicit"] != 1 || values["explicit-node"] != 1 {
		t.Fatal("actual write values diverged from normalized and typed defaults or explicit overrides")
	}
	var visible bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
 WHERE family IN ($1,$2,$3) AND (payload::text LIKE '%listed-value%' OR payload::text LIKE '%must-not-be-adopted%'))`,
		modelJobFamily, taskFamily, taskLogFamily).Scan(&visible); err != nil || visible {
		t.Fatal("pre-read values escaped into public job data", err)
	}
}

func TestAppModelLocalDeploymentDefaultsAcrossEntrypoints(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(RuntimeWorkSchema + legacydelivery.Schema + legacydelivery.PreparationSchema + `
CREATE TABLE projects(id text PRIMARY KEY,local_deployment_parameters boolean NOT NULL);
INSERT INTO projects VALUES('local-scope',true);`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	credential := strings.Repeat("32", 32)
	const source, secondary = "sealed-local-default-fixture", "second-member-default-fixture"
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, record := range []struct{ app, key, value string }{
		{"owner", "local-flag", source}, {"foreign", "local-flag", "foreign-local-default-fixture"},
		{"owner", "secondary.flag", secondary}, {"owner", "unrelated", "unrelated-local-fixture"},
	} {
		result, err := legacydelivery.StoreDeploymentGlobalParameter(ctx, tx, "", "fixture", legacydelivery.DeploymentGlobalParameter{
			App: record.app, Key: record.key, Value: &record.value, Encrypt: new(true),
		}, credential)
		if err != nil || result.Code != "200" {
			t.Fatal("failed to install a protected fixture default", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE legacy_deploy_parameter_version SET key_value='liveops:v1:invalid-fixture'
 WHERE appid='owner' AND key_name='unrelated' AND parameter_type='global'`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var traffic atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		traffic.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	remote, err := NewRuntimeGlobalParameterProvider("local-scope", RuntimeGlobalParameterConfig{
		Endpoint: server.URL, LocalApp: "owner", TargetApp: "remote", ProviderApp: "service", SetKey: "fixture-write", QueryKey: "fixture-read",
	}, server.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	var p *Provider
	p = p.WithRuntimeGlobalParameterProvider(remote)
	allowed := true
	authorize := func(_ context.Context, _ *sql.Tx, actor string) (bool, error) {
		return allowed && actor == "trusted-account", nil
	}
	const env, app, actor = "local-scope", "owner", "trusted-account"
	s := service{db: db, provider: p, credentialKey: credential, parameterEnvironment: env, parameterApp: app}
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, p, StorageSources{
		CredentialKey: credential, ParameterEnvironment: env, ParameterApp: app, AuthorizeParameterDefaults: authorize,
		AuthorizeProtectedParameterDefaults: authorize,
	})
	call := appDeployFixture(t, mux)
	const steps = `[{"stepType":"syncIacConfigs","stepName":"write","configs":[{"key":"local-result","inputParam":"local_flag"}]},
 {"stepType":"startStep","stepName":"end","fixture":"${local_flag}"}]`
	model := call("POST", Prefix+"/save", app, fmt.Sprintf(`{"amName":"installed","amVersion":"1","share":"N","amType":"app","defaultFlageId":"global","steps":%s}`, steps), "200").string("data")
	other := call("POST", Prefix+"/save", app, fmt.Sprintf(`{"amName":"second","amVersion":"1","share":"N","amType":"app","defaultFlageId":"global","steps":%s}`,
		strings.ReplaceAll(steps, "local_flag", "secondary_flag")), "200").string("data")
	group := func() string {
		call("POST", GroupPrefix+"/save", app, fmt.Sprintf(`{"groupName":"owned","groupVersion":"1","serviceName":"svc","microService":"svc",
 "amMembers":[{"amId":%q,"aliaName":"first"},{"amId":%q,"aliaName":"second"}]}`, model, other), "200")
		return call("POST", GroupPrefix+"/query", app, `{"groupName":"owned"}`, "200").objects("data")[0].string("id")
	}()
	deployment := fmt.Sprintf(`{"amId":%q,"jobName":"direct","regions":"default","timeOut":30}`, model)
	allowed = false
	call("POST", DeployPrefix+"/deployApp", app, deployment, "201")
	allowed = true
	direct := call("POST", DeployPrefix+"/deployApp", app, deployment, "200").string("jobId")
	iacRequest, err := json.Marshal(document{"kittingVersion": "fixture", "modelFormat": "json", "inputParams": document{},
		"model": fmt.Sprintf(`{"amId":"inline-local","amName":"inline","amVersion":"1","amType":"app","steps":%s}`, steps)})
	if err != nil {
		t.Fatal(err)
	}
	iac := objectField(call("POST", IACJobPrefix+"/template/deploy", app, string(iacRequest), "200"), "data").string("jobId")
	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	scope := DeliveryRuntimeScope{Provider: p, Action: "engineering fixture", CredentialKey: credential, Environment: env,
		EnvironmentApp: app, AuthorizeDefaults: authorize, AuthorizeProtectedDefaults: authorize}
	engineer, _, err := RunDeliveryModelWithRuntime(ctx, tx, app, actor, model, "engineering model", "default", nil, scope)
	if err != nil {
		t.Fatal(err)
	}
	override, _, err := RunDeliveryModelWithRuntime(ctx, tx, app, actor, model, "engineering mapped value", "default",
		[]map[string]any{{"name": "local_flag", "type": "string", "value": "engineering-explicit-fixture"}}, scope)
	if err != nil {
		t.Fatal(err)
	}
	groupRun, _, err := RunDeliveryGroupWithRuntime(ctx, tx, app, actor, group, "engineering group", nil, scope)
	if err != nil {
		t.Fatal(err)
	}
	run, err := findDocument(ctx, tx, modelGroupJobFamily, groupRun, "id", app, false)
	if err != nil {
		t.Fatal(err)
	}
	members := run.objects("groupMembers")
	if len(members) != 2 {
		t.Fatal("expected two independently defaulted member jobs")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ id, key, value string }{
		{direct, "local_flag", source}, {iac, "local_flag", source}, {engineer, "local_flag", source},
		{override, "local_flag", "engineering-explicit-fixture"},
		{members[0].string("jobId"), "local_flag", source}, {members[1].string("jobId"), "secondary_flag", secondary},
	} {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		work, found, err := s.readRuntimeWork(ctx, tx, want.id, app)
		tx.Rollback()
		if err != nil || !found || work.binding != s.localParameterBinding(app) || len(work.inputs) != 1 || work.inputs[want.key].string("value") != want.value {
			t.Fatal("an entry point did not capture the owned local default", err)
		}
	}
	if traffic.Load() != 0 {
		t.Fatal("locally selected defaults contacted the Runtime fixture")
	}
}
