package legacyappmodel

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"
)

func TestELBCreateDurableReceiptAndSelection(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(RuntimeWorkSchema + "\n" + ELBCreateReceiptSchema); err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	ctx := t.Context()
	now := time.Now()
	cloud := ELBCreateCloudScope{AppID: "cloud-app", ProjectID: "cloud-project"}
	registration := &ELBCreateProvider{app: "owner", binding: "registered-elb", scopes: map[ELBCreateCloudScope]ELBCreateScopeRegistration{cloud: {ELBCreateCloudScope: cloud}}}
	var permitted = true
	s := service{db: db, provider: (*Provider)(nil).WithELBCreateProvider(registration),
		credentialKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		authorizeCSBStack: func(_ context.Context, _ *sql.Tx, actor, action string, _ bool) (bool, error) {
			return permitted && actor == "owner-account" && action == DeployPrefix+"/deployApp", nil
		}}
	seed := func(id, app, actor, workActor string, mode bool, kind string) {
		t.Helper()
		tx, err := s.lockWrites(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		task := id + "-task"
		job := document{"jobId": id, "appId": app, "createBy": actor, "status": "running", "pluginType": elbCreatePlugin,
			"runtimeGlobalWork": mode, "taskList": []document{{"taskId": task, "taskType": kind}}}
		if kind != elbCreateStepType {
			job["pluginType"] = "local-iac-resource"
		}
		if err := saveDocument(ctx, tx, modelJobFamily, id, job); err != nil {
			t.Fatal(err)
		}
		if err := saveDocument(ctx, tx, taskFamily, task, document{"jobId": id, "taskId": task,
			"appId": app, "status": "create", "taskType": kind, "execBody": "{}"}); err != nil {
			t.Fatal(err)
		}
		if workActor != "" {
			if err := s.createRuntimeWork(ctx, tx, runtimeWork{
				jobID: id, appID: app, actor: actor, action: DeployPrefix + "/deployApp", binding: "fixed-job-binding",
				elbCreateBinding: registration.binding,
				elbCreateSteps: map[string]runtimeELBCreateStep{task: {Cloud: cloud, Input: &ELBCreateInput{
					TaskID: task, OutParam: "vip", Listeners: []ELBCreateListener{{Name: "first", ListenerPort: 443}, {Name: "second", ListenerPort: 8443}},
				}}},
			}); err != nil {
				t.Fatal(err)
			}
			if workActor != actor {
				if _, err := tx.ExecContext(ctx, "UPDATE liveops_appmodel_runtime_work SET actor=$2 WHERE job_id=$1", id, workActor); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	read := func(id string) (runtimeWork, document, document) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		work, found, err := s.readRuntimeWork(ctx, tx, id, "owner")
		if err != nil || !found {
			t.Fatal("private work unavailable", err)
		}
		task, err := readResourceJobTask(ctx, tx, "owner", id, id+"-task")
		if err != nil {
			t.Fatal(err)
		}
		job, err := findDocument(ctx, tx, modelJobFamily, id, "jobId", "owner", false)
		if err != nil {
			t.Fatal(err)
		}
		return work, task, job
	}
	claim := func(id string, at time.Time) *deploymentStepCall {
		t.Helper()
		tx, err := s.lockWrites(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		job, err := findDocument(ctx, tx, modelJobFamily, id, "jobId", "owner", false)
		if err != nil {
			t.Fatal(err)
		}
		task, err := readResourceJobTask(ctx, tx, "owner", id, id+"-task")
		if err != nil {
			t.Fatal(err)
		}
		_, call, err := s.claimELBCreate(ctx, tx, "owner", id+"-task", job, task, nil, at)
		if err == nil {
			err = saveDocument(ctx, tx, modelJobFamily, id, job)
		}
		if err == nil {
			err = tx.Commit()
		}
		if err != nil {
			t.Fatal(err)
		}
		return call
	}
	handoff := func(call deploymentStepCall) {
		t.Helper()
		// Worker-only fixture persists the same marker the transport permit
		// commits, without registering or changing a real EC2 directory.
		tx, err := s.lockWrites(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		work, found, err := s.readRuntimeWork(ctx, tx, call.job, "owner")
		if err != nil || !found {
			t.Fatal(err)
		}
		step := work.elbCreateSteps[call.task]
		step.Progress.SentAttempt = call.attempt
		work.elbCreateSteps[call.task] = step
		if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	finish := func(call deploymentStepCall, receipt ELBCreateReceipt, at time.Time) {
		t.Helper()
		// A new service value reads all progress from PostgreSQL, as it would
		// after a worker process restart.
		restarted := s
		if err := restarted.finishELBCreate(ctx, call, receipt, at); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("no replay of handed-off writes", func(t *testing.T) {
		seed("unknown", "owner", "owner-account", "owner-account", true, elbCreateStepType)
		call := claim("unknown", now)
		if call == nil || call.elbCreate.Operation != ELBCreateLoadBalancer {
			t.Fatal("first durable write was not prepared")
		}
		if claim("unknown", now.Add(time.Second)) != nil {
			t.Fatal("live intent was concurrently reclaimed")
		}
		handoff(*call)
		finish(*call, ELBCreateReceipt{Outcome: ELBCreateUnknown}, now)
		work, task, _ := read("unknown")
		if !work.pendingTask.Valid || task.string("status") != "fail" || claim("unknown", now.Add(time.Minute)) != nil {
			t.Fatal("unknown write was not durably blocked")
		}
		finish(*call, ELBCreateReceipt{Outcome: ELBCreateAccepted, ID: "known-late"}, now.Add(time.Minute))
		finish(*call, ELBCreateReceipt{Outcome: ELBCreateAccepted, ID: "late-duplicate"}, now.Add(time.Minute))
		work, task, _ = read("unknown")
		if work.pendingTask.Valid || work.elbCreateSteps[call.task].Progress.LoadBalancerID != "known-late" || task.string("status") != "running" {
			t.Fatal("late acknowledged write was not fenced to its original pending attempt")
		}
	})

	t.Run("reads repeat and preserve stage receipts", func(t *testing.T) {
		seed("success", "owner", "owner-account", "owner-account", true, elbCreateStepType)
		for idx, op := range []ELBCreateOperation{ELBCreateLoadBalancer, ELBCreateListenerOperation, ELBCreateServerGroup} {
			call := claim("success", now)
			if call == nil || call.elbCreate.Operation != op {
				t.Fatalf("unexpected operation %d", idx)
			}
			handoff(*call)
			finish(*call, ELBCreateReceipt{Outcome: ELBCreateAccepted, ID: fmt.Sprintf("receipt-%d", idx)}, now)
		}
		firstRead := claim("success", now)
		if firstRead == nil || !firstRead.observe {
			t.Fatal("first server group did not unlock the VIP read")
		}
		permitted = false
		finish(*firstRead, ELBCreateReceipt{Outcome: ELBCreateAccepted, VIP: "192.0.2.153"}, now)
		work, _, _ := read("success")
		if work.inputs["vip"] != nil {
			t.Fatal("revoked account published a read result")
		}
		permitted = true
		after := now.Add(runtimeWriteTimeout + runtimeConfirmDelay + time.Second)
		secondRead := claim("success", after)
		if secondRead == nil || !secondRead.observe || firstRead.attempt == secondRead.attempt {
			t.Fatal("expired read was not independently reclaimed")
		}
		finish(*firstRead, ELBCreateReceipt{Outcome: ELBCreateAccepted, VIP: "192.0.2.152"}, after)
		finish(*secondRead, ELBCreateReceipt{Outcome: ELBCreateAccepted, VIP: "192.0.2.153"}, after)
		work, _, job := read("success")
		if work.inputs["vip"].string("value") != "192.0.2.153" ||
			job.objects("inputParams")[0]["value"] != nil {
			t.Fatal("VIP was not written privately or stale read took precedence")
		}
		for idx, op := range []ELBCreateOperation{ELBCreateListenerOperation, ELBCreateServerGroup} {
			call := claim("success", after)
			if call == nil || call.observe || call.elbCreate.Operation != op || call.elbCreate.Progress.ListenerIndex != 1 {
				t.Fatalf("second listener sequence restarted or re-read VIP at %d", idx)
			}
			handoff(*call)
			finish(*call, ELBCreateReceipt{Outcome: ELBCreateAccepted, ID: fmt.Sprintf("receipt-%d", idx+3)}, after)
		}
		work, task, _ := read("success")
		got := work.elbCreateSteps["success-task"]
		if work.pendingTask.Valid || got.Result != "success" || task.string("status") != "success" ||
			got.Progress.LoadBalancerID != "receipt-0" || got.Progress.Listeners[1].GroupID != "receipt-4" {
			t.Fatal("final receipt did not retain the completed resource stages")
		}
	})

	t.Run("duplicate supplier ID remains with original task", func(t *testing.T) {
		for _, id := range []string{"original", "contender"} {
			seed(id, "owner", "owner-account", "owner-account", true, elbCreateStepType)
			call := claim(id, now)
			if call == nil {
				t.Fatal("missing initial load balancer request", id)
			}
			handoff(*call)
			finish(*call, ELBCreateReceipt{Outcome: ELBCreateAccepted, ID: "same-load-balancer"}, now)
		}
		winner, _, _ := read("original")
		loser, task, _ := read("contender")
		if winner.elbCreateSteps["original-task"].Progress.LoadBalancerID != "same-load-balancer" ||
			loser.elbCreateSteps["contender-task"].Progress.LoadBalancerID != "" || !loser.pendingTask.Valid ||
			task.string("configPhase") != elbCreateUnconfirmedPhase || claim("contender", now.Add(time.Minute)) != nil {
			t.Fatal("duplicate supplier ID advanced a different job")
		}
	})

	t.Run("selection uses private ownership", func(t *testing.T) {
		seed("dns", "owner", "owner-account", "owner-account", true, cloudDNSStep)
		seed("cloud-elb", "owner", "owner-account", "owner-account", true, cloudELBStep)
		seed("no-work", "owner", "owner-account", "", true, cloudDNSStep)
		seed("wrong-actor", "owner", "owner-account", "different", true, cloudELBStep)
		seed("other-app", "other", "owner-account", "owner-account", true, cloudDNSStep)
		selected := 0
		err := s.reconcileLocalControls(ctx, "owner", func(context.Context, string) (bool, error) {
			selected++
			return false, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"dns", "cloud-elb", "no-work", "wrong-actor", "other-app"} {
			var seen bool
			err := db.QueryRowContext(ctx, "SELECT payload ? 'controlCheckedAt' FROM liveops_deployment_doc WHERE family=$1 AND id=$2", modelJobFamily, id).Scan(&seen)
			want := id == "dns" || id == "cloud-elb"
			if err != nil || seen != want {
				t.Fatalf("candidate owner not enforced for %s; selected %d: %v", id, selected, err)
			}
		}
	})
}
