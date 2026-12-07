package legacyappmodel

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAppModelResourceImageCatalog(t *testing.T) {
	db := modelDB(t)
	mux := http.NewServeMux()
	Register(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)
	call("POST", EC2Prefix+"/save", "owner", `{"templateName":"镜像目录","enterprise":"e","appid":"cloud","projectId":"selected","account":"connector",
	"bizType":"compute","region":"region","availabilityZone":"zone","securityArea":"internal","imageType":"public","flavorType":"memory","imageId":"one","imageName":"系统镜像","imageVolumes":[{"volume_size":32}]}`, "200")
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('dp_ec2template','foreign','{"createdAppid":"other","appid":"cloud","account":"connector","region":"region","imageId":"foreign","secret":"forbidden"}'),
('dp_ec2template','outside','{"createdAppid":"owner","appid":"cloud","projectId":"outside","account":"connector","region":"region","imageId":"outside","secret":"forbidden"}'),
('dp_ec2template','same-image','{"createdAppid":"owner","appid":"cloud","projectId":"selected","account":"connector","region":"region","availabilityZone":"zone","bizType":"compute","imageId":"one","imageName":"系统镜像","imageVolumes":[{"volume_size":32}],"secret":"forbidden"}'),
('dp_ec2template','another-area','{"createdAppid":"owner","appid":"cloud","projectId":"selected","account":"connector","region":"region","availabilityZone":"zone","bizType":"compute","securityArea":"external","imageType":"public","flavorType":"memory","imageId":"outside-area","imageName":"系统镜像"}');`); err != nil {
		t.Fatal(err)
	}
	path := EC2Prefix + "/queryImages"
	out := call("POST", path, "owner", `{"appId":"cloud","regionCode":"region","azCode":"zone","projectId":"selected","bizTypeCode":"compute","account":"connector","name":"系统","securityArea":"internal","type":"public","flavorType":"memory"}`, "200")
	data := out.objects("data")
	if len(data) != 1 || data[0].string("image_id") != "one" || data[0].string("imageName") != "系统镜像" ||
		len(data[0].objects("imageVolumes")) != 1 || strings.Contains(fmt.Sprint(data), "forbidden") {
		t.Fatal(data)
	}
	if out := call("POST", path, "outside", `{"appId":"cloud","projectId":"selected"}`, "200"); len(out.objects("data")) != 0 {
		t.Fatal(out)
	}
	for _, query := range []string{
		`{"securityArea":"internal","type":"private"}`,
		`{"securityArea":"internal","flavorType":"compute"}`,
	} {
		if result := call("POST", path, "owner", query, "200"); len(result.objects("data")) != 0 {
			t.Fatal(result)
		}
	}
	if !IsRead(httptest.NewRequest("POST", path, nil)) {
		t.Fatal("image catalog must be accessible to an authorized viewer")
	}
}

func TestAppModelResourceStackLocalStop(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('op_service_t','local','{"appId":"owner","status":"running","executor":"local-control"}'),
('op_service_t','remote','{"appId":"owner","status":"running","providerJobId":"provider"}'),
('op_service_t','finished','{"appId":"owner","status":"success"}'),
('op_service_t','historical','{"appId":"owner","status":"create"}'),
('op_service_t','ambiguous','{"appId":"owner","status":"create"}'),
('op_service_task_t','external-body',jsonb_build_object('appId','owner','opsId','historical','taskType','deployApp','status','create','execBody','{"jobId":"provider-task"}'::text)),
('op_service_task_t','opaque-body',jsonb_build_object('appId','owner','opsId','ambiguous','taskType','deployApp','status','create','execBody','{broken'::text)),
('op_service_task_t','running','{"appId":"owner","opsId":"local","status":"running","executor":"local-control"}'),
('op_service_task_t','queued','{"appId":"owner","opsId":"local","status":"create"}'),
('op_service_task_t','success','{"appId":"owner","opsId":"local","status":"success"}'),
('op_service_task_t','foreign','{"appId":"other","opsId":"local","status":"running"}');`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	var audit []string
	Register(mux, db, func(h http.Handler) http.Handler { return h }, func(_ *http.Request, op, target string) {
		audit = append(audit, op+" "+target)
	})
	call := appDeployFixture(t, mux)
	path := ResourceStackPrefix + "/modifyStatckStatus"
	operate := func(app, id, state, code string) {
		t.Helper()
		call("POST", path, app, fmt.Sprintf(`{"stackId":%q,"newStatus":%q}`, id, state), code)
	}
	operate("foreign", "local", "stop", "201")
	operate("owner", "remote", "stop", "201")
	operate("owner", "finished", "stop", "201")
	operate("owner", "historical", "stop", "201")
	operate("owner", "ambiguous", "stop", "201")
	operate("owner", "local", "arbitrary", "201")
	operate("owner", "local", "retry", "201")
	invalid := call("POST", path, "owner", `{"stackId":"local","newStatus":"running"}`, "201")
	if invalid.string("msg") != "资源栈当前状态不能重试" {
		t.Fatal(invalid)
	}
	operate("owner", "local", "stop", "200")
	operate("owner", "local", "stop", "200")
	retry := call("POST", path, "owner", `{"stackId":"local","newStatus":"running"}`, "201")
	if retry.string("msg") != "资源重试需要原执行提供方接受请求" {
		t.Fatal(retry)
	}
	for id, expected := range map[string]string{"local": "stop", "running": "stop", "queued": "stop", "success": "success", "foreign": "running", "remote": "running", "historical": "create", "ambiguous": "create", "external-body": "create", "opaque-body": "create"} {
		var state string
		if err := db.QueryRow(`SELECT payload->>'status' FROM liveops_deployment_doc WHERE id=$1`, id).Scan(&state); err != nil || state != expected {
			t.Fatal(id, state, err)
		}
	}
	if len(audit) != 1 || !strings.HasSuffix(audit[0], " local") || IsRead(httptest.NewRequest("POST", path, nil)) {
		t.Fatal(audit)
	}
}

func TestAppModelResourceStackLocalRetry(t *testing.T) {
	db := modelDB(t)
	mux := http.NewServeMux()
	var receipts []string
	Register(mux, db, func(h http.Handler) http.Handler { return h }, func(_ *http.Request, op, id string) {
		receipts = append(receipts, op+" "+id)
	})
	call := appDeployFixture(t, mux)
	model := call("POST", Prefix+"/save", "owner",
		`{"amName":"资源栈本地重试","amVersion":"1","amType":"app","share":"N","steps":[{"stepType":"startStep","stepName":"启动"}]}`,
		"200").string("data")
	receipts = nil
	if _, err := db.Exec(`
INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('op_service_t','retry-stack','{"appId":"owner","status":"fail","executor":"local-control"}'),
('op_service_t','rollback-stack','{"appId":"owner","status":"fail","executor":"local-control"}'),
('op_service_task_t','retry-one',jsonb_build_object('appId','owner','opsId','retry-stack','taskType','deployApp',
 'status','fail','executor','local-control','execBody',jsonb_build_object('appModuleId',$1::text))),
('op_service_task_t','retry-two',jsonb_build_object('appId','owner','opsId','retry-stack','taskType','deployApp',
 'status','timeout','executor','local-control','execBody',jsonb_build_object('appModuleId',$1::text)::text)),
('op_service_task_t','rollback-one',jsonb_build_object('appId','owner','opsId','rollback-stack','taskType','deployApp',
 'status','fail','executor','local-control','execBody',jsonb_build_object('appModuleId',$1::text))),
('op_service_task_t','rollback-two','{"appId":"owner","opsId":"rollback-stack","taskType":"deployApp","status":"stop","executor":"local-control"}');`, model); err != nil {
		t.Fatal(err)
	}
	const route = ResourceStackPrefix + "/modifyStatckStatus"
	const body = `{"stackId":"retry-stack","newStatus":"running"}`
	call("POST", route, "outside", body, "201")
	retry := call("POST", route, "owner", body, "200")
	jobIDs, _ := retry["jobIds"].([]any)
	if len(jobIDs) != 2 || jobIDs[0] == "" || jobIDs[1] == "" || jobIDs[0] == jobIDs[1] {
		t.Fatal("expected two distinct job receipts", retry)
	}
	for i, task := range []string{"retry-one", "retry-two"} {
		var id, state string
		if err := db.QueryRow(`SELECT job.id, job.payload->>'status'
FROM liveops_deployment_doc t JOIN liveops_deployment_doc job
ON job.family='dp_appmodel_job_t' AND job.id=t.payload#>>'{execBody,job_id}'
WHERE t.family='op_service_task_t' AND t.id=$1`, task).Scan(&id, &state); err != nil || id != jobIDs[i] || state != "success" {
			t.Fatal(task, id, state, err)
		}
	}
	status := func(id string) string {
		t.Helper()
		var state string
		if err := db.QueryRow(`SELECT payload->>'status' FROM liveops_deployment_doc WHERE id=$1`, id).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	if state := status("retry-stack"); state != "success" {
		t.Fatal(state)
	}
	call("POST", route, "owner", body, "201")
	call("POST", route, "owner", `{"stackId":"rollback-stack","newStatus":"running"}`, "201")
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t' AND payload->>'opsId'='rollback-stack'`).Scan(&count); err != nil ||
		count != 0 || status("rollback-one") != "fail" || status("rollback-stack") != "fail" {
		t.Fatal("retry failure was not atomic", count, err)
	}
	if len(receipts) != 1 || receipts[0] != "resource.stack.retry retry-stack" {
		t.Fatal(receipts)
	}
}
