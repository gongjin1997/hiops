package platform

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"liveops/internal/legacyappmodel"
)

func TestEngineeringRuntimeTemplateReturnsPendingJob(t *testing.T) {
	db := environmentTestDB(t)
	var sent atomic.Int32
	binding, err := legacyappmodel.NewRuntimeGlobalParameterProvider("main", legacyappmodel.RuntimeGlobalParameterConfig{
		Endpoint: "https://engineering-runtime-fixture.invalid/registered",
		LocalApp: "main", TargetApp: "external-app", ProviderApp: "service-app", SetKey: "fixture-op",
	}, probeRuntimeSubmission{sent: &sent})
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword,
		RuntimeGlobalParameterProviders: map[string]*legacyappmodel.RuntimeGlobalParameterProvider{"main": binding}})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	var model portalInput
	identityRequest(t, h, "POST", legacyappmodel.Prefix+"/save", portalInput{
		"amName": "工程外部参数", "amVersion": "1", "share": "N", "amType": "app",
		"steps": []portalInput{{"stepType": "syncIacConfigs", "stepName": "同步",
			"configs": []portalInput{{"key": "port", "inputParam": "port"}}}},
	}, admin, 200, &model)
	id := portalText(model, "data")
	if !recSuccess(model) || id == "" {
		t.Fatal("could not save engineering template")
	}
	exec := func(command string, args ...any) {
		t.Helper()
		if _, err := db.Exec(command, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO legacy_deploy_project(id,name,version) VALUES('runtime-eng','工程','1')")
	parameters, _ := json.Marshal(portalInput{"id": id, "appid": "main", "serviceConfig": []portalInput{
		{"key": "port", "type": "string", "value": "private-engineering-fixture"},
	}})
	exec(`INSERT INTO legacy_deploy_service_log(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
 VALUES('runtime-service','runtime-eng',$1,'应用','应用','main','appDeploy','M3',1,'suspend',$2)`, id, string(parameters))
	var accepted portalInput
	const action = engineeringAPI + "/start/deploy/single"
	identityRequest(t, h, "POST", action+"?projectId=runtime-eng&deployLevel=M3&id=runtime-service", nil, admin, 200, &accepted)
	if !recSuccess(accepted) {
		t.Fatal("could not queue engineering operation")
	}
	worked, err := s.processEngineering(t.Context())
	if !worked || err != nil {
		t.Fatalf("could not admit engineering runtime template: %t (%v)", worked, err)
	}
	var state, jobState, plugin, origin string
	err = db.QueryRow(`SELECT i.state,d.payload->>'status',d.payload->>'pluginType',w.action
 FROM liveops_engineering_items i JOIN liveops_deployment_doc d ON d.id=i.receipt->>'jobId'
 JOIN liveops_appmodel_runtime_work w ON w.job_id=d.id
 WHERE i.service='runtime-service' AND d.family='dp_appmodel_job_t'`).Scan(&state, &jobState, &plugin, &origin)
	if err != nil || state != "watch" || jobState != "create" || plugin != "local-runtime" || origin != action {
		t.Fatalf("engineering called the wrong admission or prematurely finished: %s %s %s (%v)", state, jobState, plugin, err)
	}
	if sent.Load() != 0 {
		t.Fatal("engineering admission sent outside Runtime requests")
	}
}

type probeRuntimeSubmission struct {
	sent *atomic.Int32
}

func (p probeRuntimeSubmission) RoundTrip(_ *http.Request) (*http.Response, error) {
	p.sent.Add(1)
	return nil, errors.New("unexpected Runtime request during admission")
}
