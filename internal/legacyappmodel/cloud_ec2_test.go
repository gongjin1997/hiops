package legacyappmodel

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"liveops/internal/legacyobject"
)

func TestAppModelCloudEC2Protocol(t *testing.T) {
	db := modelDB(t)
	const secret, token = "fixture-cloud-secret", "fixture-cloud-token"
	var submitCalls, jobCalls, detailCalls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body document
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Method != http.MethodPost ||
			r.URL.Path != "/runtime" || r.Header.Get("appid") != "cloud-project" {
			t.Error("invalid runtime request")
			http.Error(w, "", 400)
			return
		}
		key := r.Header.Get("appkey")
		if key == "token" {
			if objectField(objectField(body, "data"), "attributes").string("secret") != secret {
				t.Error("wrong cloud credential")
			}
			_, _ = fmt.Fprintf(w, `{"access_token":%q}`, token)
			return
		}
		if r.Header.Get("authorization") != token || r.Header.Get("account") != "cloud-user" {
			t.Error("wrong account or token for provision request")
		}
		switch key {
		case "create":
			submitCalls.Add(1)
			resource := objectField(body, "data")
			attrs := objectField(resource, "attributes")
			if resource.string("type") != "instance" || (attrs.string("number") != "1" && attrs.string("alias") != "vm-partial") || attrs.string("image_id") != "image-a" ||
				attrs.string("security_area") != "sa-1" || attrs.string("region") != "r1" || attrs.string("az") != "az1" ||
				attrs.string("biz_type") != "prod" || attrs.objects("nics")[0].string("nic_type") != "public" {
				t.Error("wrong provision body")
			}
			switch attrs.string("alias") {
			case "vm-template":
				_, _ = w.Write([]byte(`{"code":"200","data":{"data":[{"id":"instance-a","attributes":{"job_id":"job-a"}}]}}`))
			case "vm-direct":
				_, _ = w.Write([]byte(`{"code":"200","data":{"data":[{"id":"instance-b","attributes":{"job_id":"job-b"}}]}}`))
			case "vm-partial":
				_, _ = w.Write([]byte(`{"code":"200","data":{"data":[{"id":"instance-partial","attributes":{"job_id":"job-partial"}}]}}`))
			case "vm-rejected":
				_, _ = w.Write([]byte(`{"code":"422","data":{}}`))
			case "vm-unknown":
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				_ = conn.Close()
			default:
				t.Error("invalid compute alias")
				http.Error(w, "", 400)
			}
		case "job":
			call := jobCalls.Add(1)
			if len(body) != 0 {
				t.Error("original job poll body should be empty")
			}
			switch r.Header.Get("jobid") {
			case "job-a":
				state := "2"
				if call > 1 {
					state = "3"
				}
				_, _ = fmt.Fprintf(w, `{"data":{"data":{"attributes":{"status":%q}}}}`, state)
			case "job-b":
				_, _ = w.Write([]byte(`{"data":{"data":{"attributes":{"status":"4"}}}}`))
			case "job-partial", "job-history":
				_, _ = w.Write([]byte(`{"data":{"data":{"attributes":{"status":"3"}}}}`))
			default:
				t.Error("wrong provider job id")
			}
		case "details":
			detailCalls.Add(1)
			if got := r.Header.Get("instance-id"); len(body) != 0 || got != "instance-a" && got != "instance-history" && got != "instance-partial" {
				t.Error("wrong instance detail contract")
			}
			_, _ = w.Write([]byte(`{"data":{"data":{"attributes":{"name":"host-a","ip_address":"192.0.2.10","status":"ACTIVE","password":"provider-fixture-value"}}}}`))
		default:
			t.Error("unexpected Runtime operation")
			http.Error(w, "", 400)
		}
	}))
	defer server.Close()

	provider, err := WithCloudRuntime(nil, server.URL+"/runtime", "token", CloudCatalogSettings{
		EC2CreateKey: "create", EC2JobKey: "job", EC2DetailKey: "details",
	})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = server.Client().Transport
	const credentialKey = "1919191919191919191919191919191919191919191919191919191919191919"
	router := func() *http.ServeMux {
		mux := http.NewServeMux()
		RegisterWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider, legacyobject.ObjectStore{}, credentialKey)
		return mux
	}
	worker := func(allowed bool) {
		t.Helper()
		err := ReconcileEnvironment(t.Context(), db, "fixture-env", "owner", provider, StorageSources{CredentialKey: credentialKey},
			func(_ context.Context, _ string) (bool, error) { return allowed, nil }, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	getStored := func(id string) document {
		t.Helper()
		var raw []byte
		if err := db.QueryRow("SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2", ec2TaskFamily, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		row, err := decodeDocument(raw)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	call := appDeployFixture(t, router())
	call("POST", CloudAccountPrefix+"/save", "owner", fmt.Sprintf(`{"useCommission":false,"account":"cloud-user","enterprise":"cloud-enterprise","project":"cloud-project","secret":%q}`, secret), "200")
	template := objectField(call("POST", EC2Prefix+"/save", "owner", `{"templateName":"云主机模板","account":"cloud-user","enterprise":"cloud-enterprise","appid":"cloud-project","projectId":"cloud-id","flavor":"standard","imageId":"image-a","securityArea":"sa-1","region":"r1","availabilityZone":"az1","bizType":"prod","number":"2","alias":"vm-template"}`, "200"), "data")
	const create = EC2TaskPrefix + "/create"
	first := fmt.Sprintf(`{"id":%q,"taskId":"client-a","taskName":"单主机申请","number":1}`, template.string("id"))
	call("POST", create, "foreign", first, "201")
	out := objectField(call("POST", create, "owner", first, "200"), "data")
	id := out.string("taskId")
	if id == "" || submitCalls.Load() != 0 || getStored(id).string("providerPhase") != "awaiting-submit" {
		t.Fatal("cloud template submission did not create a persisted task")
	}
	if rs := objectField(call("POST", create, "owner", first, "200"), "data"); rs.string("taskId") != id || submitCalls.Load() != 0 {
		t.Fatal("the same cloud compute task submitted twice")
	}
	call("POST", create, "owner", strings.Replace(first, "单主机申请", "不同申请", 1), "201")
	task := fmt.Sprintf(`{"id":%q}`, id)
	if data := call("POST", EC2TaskPrefix+"/query", "foreign", task, "200").objects("data"); len(data) != 0 || jobCalls.Load() != 0 {
		t.Fatal("foreign application queried a provider job")
	}
	worker(false)
	if submitCalls.Load() != 0 {
		t.Fatal("work ran after authorization was withdrawn")
	}
	if _, err := db.Exec(`UPDATE liveops_deployment_doc SET payload=payload-'workerCheckedAt' WHERE family=$1 AND id=$2`, ec2TaskFamily, id); err != nil {
		t.Fatal(err)
	}
	call = appDeployFixture(t, router())
	worker(true)
	status := getStored(id)
	if submitCalls.Load() != 1 || status.string("providerPhase") != "provision" || status.string("status") != "running" || detailCalls.Load() != 0 {
		t.Fatal("pending cloud job represented as ready", status)
	}
	status = call("POST", EC2TaskPrefix+"/query", "owner", task, "200").objects("data")[0]
	if status.string("providerPhase") != "provisioned" || status.string("status") != "running" ||
		status.objects("ec2List")[0].string("host_name") != "host-a" || status.objects("ec2List")[0].string("ip_address") != "192.0.2.10" ||
		strings.Contains(fmt.Sprint(status), "provider-fixture-value") {
		t.Fatal("verified host details missing or registration treated as done", status)
	}

	const direct = `{"nonEc2TempId":true,"taskId":"client-b","taskName":"指定主机","account":"cloud-user","enterprise":"cloud-enterprise","appid":"cloud-project","project_id":"cloud-id","flavor":"standard","image_id":"image-a","security_area":"sa-1","region":"r1","az":"az1","bizType":"prod","number":"1","alias":"vm-direct"}`
	second := objectField(call("POST", create, "owner", direct, "200"), "data")
	state := call("POST", EC2TaskPrefix+"/query", "owner", fmt.Sprintf(`{"id":%q}`, second.string("taskId")), "200").objects("data")[0]
	if state.string("status") != "fail" || state.string("providerPhase") != "provision-failed" {
		t.Fatal("provider failure was not persisted")
	}
	partial := strings.NewReplacer("client-b", "client-c", "vm-direct", "vm-partial", `"number":"1"`, `"number":"2"`).Replace(direct)
	partialID := objectField(call("POST", create, "owner", partial, "200"), "data").string("taskId")
	query := func(id string) document {
		t.Helper()
		return call("POST", EC2TaskPrefix+"/query", "owner", fmt.Sprintf(`{"id":%q}`, id), "200").objects("data")[0]
	}
	got := query(partialID)
	if got.string("status") != "unconfirmed" || got.string("providerPhase") != "known-receipts-reviewed" ||
		len(got.objects("ec2List")) != 1 || got.objects("ec2List")[0].string("providerPhase") != "ready" {
		t.Fatal("partial receipt must retain known jobs without completing all requested instances", got)
	}
	call("POST", create, "owner", partial, "200")
	for _, scenario := range []struct{ alias, status, phase string }{
		{"vm-rejected", "fail", "submit-rejected"},
		{"vm-unknown", "unconfirmed", "submit-unconfirmed"},
	} {
		body := strings.NewReplacer("client-b", scenario.alias, "vm-direct", scenario.alias).Replace(direct)
		job := objectField(call("POST", create, "owner", body, "200"), "data").string("taskId")
		state := query(job)
		if state.string("status") != scenario.status || state.string("providerPhase") != scenario.phase {
			t.Fatal("wrong provider state", scenario, state)
		}
		call("POST", create, "owner", body, "200")
		query(job)
	}
	if submitCalls.Load() != 5 {
		t.Fatal("submission replay caused a second cloud write", submitCalls.Load())
	}
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('dp_ec2task','history','{"appId":"owner","appid":"cloud-project","enterprise":"cloud-enterprise","account":"cloud-user","status":"success","report":"false","userId":"fixture-actor","number":1,
 "ec2List":[{"id":"instance-history","job_id":"job-history","password":"old-secret-placeholder"}]}'),
('dp_ec2task','historical-timeout','{"appId":"owner","appid":"cloud-project","enterprise":"cloud-enterprise","account":"cloud-user","status":"running","userId":"fixture-actor","number":1,
 "ec2List":[{"id":"instance-history","job_id":"job-history","first_query":"2020-01-01 00:00:00"}]}'),
('dp_ec2task','historical-unknown','{"appId":"owner","appid":"cloud-project","enterprise":"cloud-enterprise","account":"cloud-user","status":"create","userId":"fixture-actor","number":1,
 "ec2List":[{"id":"default","job_id":"default"}]}'),
('dp_ec2task','lost-write','{"appId":"owner","id":"lost-write","executor":"cloud-runtime","status":"dispatching","providerPhase":"awaiting-submit","managedLifecycle":true,"createdBy":"fixture-actor","dispatchedAt":"2020-01-01T00:00:00Z"}')`); err != nil {
		t.Fatal(err)
	}
	got = query("history")
	if got.string("providerPhase") != "provisioned" || got.string("status") != "running" ||
		strings.Contains(fmt.Sprint(getStored("history")), "old-secret-placeholder") {
		t.Fatal("historical state did not resume confirmed IDs without retaining password output", got)
	}
	for _, scenario := range []struct{ id, phase string }{{"historical-timeout", "poll-timeout"}, {"historical-unknown", "submit-unconfirmed"}, {"lost-write", "submit-unconfirmed"}} {
		if got := query(scenario.id); got.string("providerPhase") != scenario.phase {
			t.Fatal(scenario, got)
		}
	}
	if submitCalls.Load() != 5 {
		t.Fatal("historical identifiers triggered a create", submitCalls.Load())
	}
}
