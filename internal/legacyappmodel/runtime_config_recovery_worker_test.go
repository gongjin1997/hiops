package legacyappmodel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func expireRuntimeRecoveryCheck(t *testing.T, f *runtimeStepFixture, task string) {
	t.Helper()
	if _, err := f.s.db.ExecContext(t.Context(), `UPDATE liveops_deployment_doc
 SET payload=jsonb_set(payload,'{configCheckAfter}',to_jsonb($3::text)) WHERE family=$1 AND id=$2`,
		taskFamily, task, workerTimestamp(time.Now().Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
}

func waitRuntimeRecoveryWorker(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("Runtime fixture worker did not finish")
	}
}

func TestRuntimeRecoveryWorkerReadsLostReceiptWhileStopped(t *testing.T) {
	started, disconnect := make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(disconnect) })
	var writes, reads atomic.Int32
	f := newRuntimeStepFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			reads.Add(1)
			if r.Header.Get("appKey") != "read-fixture" || r.Header.Get("appid") != "external-owner" || r.Header.Get("key") != "first" {
				t.Error("readback did not preserve the stopped attempt's target")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"key":"first","appid":"external-owner","value":"private-input-for-runtime"}]}`))
			return
		}
		var body document
		if writes.Add(1) != 1 || r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&body) != nil || body.string("key") != "first" {
			t.Error("stopped work attempted an additional write")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		close(started)
		select {
		case <-disconnect:
		case <-r.Context().Done():
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error("could not drop the first write response")
			return
		}
		conn.Close()
	}))
	job := f.submit("stopped-unknown", `[{"key":"first","inputParam":"flag"},{"key":"second","inputParam":"flag"}]`)
	task, tail := f.task(job, "write"), f.task(job, "tail")
	done := make(chan error, 1)
	go func() { done <- f.tick() }()
	select {
	case <-started:
	case <-time.After(6 * time.Second):
		t.Fatal("first configuration write did not reach the provider")
	}
	f.call("POST", DeployPrefix+"/modifyJobStatus", "owner", fmt.Sprintf(`{"jobId":%q,"newStatus":"stop"}`, job), "200")
	unblock.Do(func() { close(disconnect) })
	waitRuntimeRecoveryWorker(t, done)

	expireRuntimeRecoveryCheck(t, f, task)
	for range 3 {
		if err := f.tick(); err != nil {
			t.Fatal(err)
		}
	}
	var phase string
	var next int
	var pending bool
	err := f.s.db.QueryRow(`SELECT d.payload->>'configPhase', (d.payload->>'configNext')::int, w.pending_task IS NOT NULL
 FROM liveops_deployment_doc d JOIN liveops_appmodel_runtime_work w ON w.job_id=$1
 WHERE d.family=$2 AND d.id=$3`, job, taskFamily, task).Scan(&phase, &next, &pending)
	if err != nil || phase != "observed" || next != 1 || pending || writes.Load() != 1 || reads.Load() != 1 ||
		f.state(job) != "stop" || f.state(task) != "stop" || f.state(tail) != "stop" {
		t.Fatalf("stopped readback phase=%q next=%d pending=%t writes=%d reads=%d (%v)", phase, next, pending, writes.Load(), reads.Load(), err)
	}
}

func TestRuntimeRecoveryWorkerFencesExpiredPreparingSender(t *testing.T) {
	firstIAM, releaseIAM := make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(releaseIAM) })
	var auth, writes atomic.Int32
	f := newRuntimeStepFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("appKey") {
		case "token-fixture":
			if auth.Add(1) == 1 {
				close(firstIAM)
				select {
				case <-releaseIAM:
					_, _ = w.Write([]byte(`{"access_token":"expired-sender-token"}`))
				case <-r.Context().Done():
				}
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"replacement-sender-token"}`))
		case "write-fixture":
			writes.Add(1)
			if r.Header.Get("Authorization") != "replacement-sender-token" {
				t.Error("expired preparing worker crossed the write fence")
			}
			_, _ = w.Write([]byte(`{"data":"success"}`))
		default:
			t.Error("unsent preparation should not issue a readback")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	registered := f.s.provider.runtimeGlobalParameters
	config := registered.config
	config.IAM = &RuntimeGlobalParameterIAMConfig{
		TokenKey: "token-fixture", Enterprise: "fixture-site", Account: "fixture-account", Secret: "fixture-secret",
	}
	iam, err := NewRuntimeGlobalParameterProvider("isolated", config, registered.client.Transport)
	if err != nil {
		t.Fatal(err)
	}
	*registered = *iam
	job := f.submit("preparing-takeover", `[{"key":"first","inputParam":"flag"}]`)
	task := f.task(job, "write")
	done := make(chan error, 1)
	go func() { done <- f.tick() }()
	select {
	case <-firstIAM:
	case <-time.After(6 * time.Second):
		t.Fatal("first worker did not persist its preparation and start IAM")
	}
	var firstAttempt string
	err = f.s.db.QueryRow(`SELECT pending_attempt FROM liveops_appmodel_runtime_work WHERE job_id=$1`, job).Scan(&firstAttempt)
	if err != nil || firstAttempt == "" || writes.Load() != 0 {
		t.Fatalf("first prepare was not durable or reached transport: writes=%d (%v)", writes.Load(), err)
	}
	expireRuntimeRecoveryCheck(t, f, task)
	for range 2 {
		if err := f.tick(); err != nil {
			t.Fatal(err)
		}
	}
	if auth.Load() != 2 || writes.Load() != 1 || f.state(task) != "success" {
		t.Fatalf("replacement worker did not claim and complete the item: auth=%d writes=%d", auth.Load(), writes.Load())
	}
	unblock.Do(func() { close(releaseIAM) })
	waitRuntimeRecoveryWorker(t, done)
	if err := f.tick(); err != nil {
		t.Fatal(err)
	}
	if writes.Load() != 1 || f.state(job) != "success" {
		t.Fatalf("expired sender repeated the replacement attempt: writes=%d state=%q", writes.Load(), f.state(job))
	}
}

func TestRuntimeRecoveryWorkerWritesMappedGroupInputInNestedModel(t *testing.T) {
	const upstreamValue = "mapped-fixture-value"
	const placeholder = "request-placeholder-fixture"
	var writes atomic.Int32
	f := newRuntimeStepFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writes.Add(1)
		var body document
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&body) != nil ||
			body.string("key") != "nested-output" || body.string("value") != upstreamValue {
			t.Error("nested Runtime write did not receive the current mapped input")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"data":"success"}`))
	}))
	model := func(name, steps string) string {
		t.Helper()
		return f.call("POST", Prefix+"/save", "owner",
			fmt.Sprintf(`{"amName":%q,"amVersion":"1","share":"N","amType":"app","steps":%s}`, name, steps), "200").string("data")
	}
	source := model("runtime-mapped-source", `[{"stepType":"startStep","stepName":"source-ready"}]`)
	nested := `{"steps":[{"stepType":"syncIacConfigs","stepName":"nested-write","configs":[{"key":"nested-output","inputParam":"effective"}]}]}`
	receiver := model("runtime-mapped-receiver", fmt.Sprintf(`[
 {"stepType":"sleepStep","stepName":"map","startAmId":%q,"startName":"source-ready","amName":"source",
  "dependList":[{"dependKey":"upstream","mappingKey":"effective"}]},
 {"stepType":"common","stepName":"nested","yamlString":%q}]`, source, nested))
	f.call("POST", GroupPrefix+"/save", "owner", fmt.Sprintf(`{"groupName":"runtime-mapped-group","groupVersion":"1","serviceName":"fixture","microService":"fixture",
 "amMembers":[{"amId":%q,"aliaName":"receiver"},{"amId":%q,"aliaName":"source"}]}`, receiver, source), "200")
	group := f.call("POST", GroupPrefix+"/query", "owner", `{"groupName":"runtime-mapped-group"}`, "200").objects("data")[0]
	run := objectField(f.call("POST", GroupPrefix+"/deploy", "owner", fmt.Sprintf(`{"groupId":%q,"jobName":"runtime-mapped-run","timeout":120,
 "inputParams":[{"key":"upstream","type":"string","value":%q},{"key":"effective","type":"string","value":%q}]}`,
		group.string("id"), upstreamValue, placeholder), "200"), "data")
	if run.string("status") != "create" || writes.Load() != 0 {
		t.Fatal("group admission prematurely advanced external work")
	}
	if err := f.tick(); err != nil {
		t.Fatal(err)
	}
	if writes.Load() != 0 {
		t.Fatal("nested Runtime write ran before its parent consumed the source signal")
	}
	for range 5 {
		if err := f.tick(); err != nil {
			t.Fatal(err)
		}
	}
	if writes.Load() != 1 || f.state(run.string("id")) != "success" {
		t.Fatalf("mapped Runtime graph did not complete once: writes=%d group=%q", writes.Load(), f.state(run.string("id")))
	}
	var leaked bool
	err := f.s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
 WHERE family IN ($1,$2,$3) AND (strpos(payload::text,$4)>0 OR strpos(payload::text,$5)>0))`,
		modelJobFamily, taskFamily, taskLogFamily, upstreamValue, placeholder).Scan(&leaked)
	if err != nil || leaked {
		t.Fatalf("public jobs, tasks, or logs disclose a fixture input: exposed=%t (%v)", leaked, err)
	}
}
