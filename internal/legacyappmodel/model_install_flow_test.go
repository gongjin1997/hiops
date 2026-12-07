package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	installFlowEnvironment = "install-flow-fixture"
	installFlowApp         = "owner"
	installFlowActor       = "trusted-account"
	installFlowHost        = "fixture-supervised-host"
	installFlowIP          = "192.0.2.34"
	installFlowMaster      = "192.0.2.35"
	installFlowKey         = "verifiedHosts"
	installFlowMasterBind  = "fixture-current-master"
)

type modelInstallFlowFixture struct {
	t            *testing.T
	db           *sql.DB
	s            service
	call         func(string, string, string, string, string) document
	admitted     map[string]IACInstallOrder
	targets      map[string]IACInstallTarget
	phase        string
	observations int
	allowed      bool
	expirations  map[string]int
}

func newModelInstallFlowFixture(t *testing.T) *modelInstallFlowFixture {
	t.Helper()
	f := &modelInstallFlowFixture{t: t, db: modelDB(t), admitted: map[string]IACInstallOrder{},
		targets: map[string]IACInstallTarget{}, phase: "queued", allowed: true, expirations: map[string]int{}}
	if _, err := f.db.Exec(RuntimeWorkSchema); err != nil {
		t.Fatal(err)
	}
	backend := IACInstallMinionBackend{}
	backend.AuthorizeModel = func(_ context.Context, _ *sql.Tx, env, app, actor, action string) (bool, error) {
		return f.allowed && env == installFlowEnvironment && app == installFlowApp && actor == installFlowActor &&
			(action == DeployPrefix+"/deployApp" || action == GroupPrefix+"/deploy" || action == IACJobPrefix+"/template/deploy"), nil
	}
	backend.AdmitModel = func(_ context.Context, _ *sql.Tx, order IACInstallOrder, targets []IACInstallTarget) (IACInstallBinding, error) {
		if order.Project != installFlowEnvironment || order.App != installFlowApp || order.Actor != installFlowActor ||
			order.Agent != "go" || order.MasterIP != installFlowMaster || order.ModelJob == "" || order.ModelTask == "" || order.Deadline.IsZero() ||
			len(targets) != 1 || !strings.HasPrefix(targets[0].ID, ModelInstallIDPrefix) ||
			targets[0].Name != installFlowHost || targets[0].Address != installFlowIP {
			return IACInstallBinding{}, fmt.Errorf("unexpected installer order: %+v %v", order, targets)
		}
		if _, duplicate := f.targets[order.ModelTask]; duplicate {
			return IACInstallBinding{}, fmt.Errorf("installer dispatched twice for %s", order.ModelTask)
		}
		f.admitted[order.ModelTask], f.targets[order.ModelTask] = order, targets[0]
		return IACInstallBinding{Master: installFlowMasterBind, Assets: map[string]string{targets[0].ID: ""}}, nil
	}
	backend.Observe = func(_ context.Context, _ *sql.Tx, order IACInstallOrder, target IACInstallTarget) (string, error) {
		admitted := f.admitted[order.ModelTask]
		if admitted.ModelJob != order.ModelJob || admitted.Actor != order.Actor || admitted.Action != order.Action ||
			admitted.Project != order.Project || !admitted.Deadline.Equal(order.Deadline) ||
			f.targets[order.ModelTask] != target || order.MasterBinding != installFlowMasterBind {
			return "", fmt.Errorf("installer observation changed the original authority or target: %+v %+v", order, target)
		}
		f.observations++
		return f.phase, nil
	}
	backend.ExpireModel = func(_ context.Context, _ *sql.Tx, order IACInstallOrder, target IACInstallTarget) error {
		admitted := f.admitted[order.ModelTask]
		if f.targets[order.ModelTask] != target || admitted.ModelJob != order.ModelJob ||
			admitted.Actor != order.Actor || admitted.Action != order.Action || !admitted.Deadline.Equal(order.Deadline) {
			return fmt.Errorf("expiry did not bind the original queued installation: %+v %+v", order, target)
		}
		f.expirations[target.ID]++
		if f.expirations[target.ID] > 1 {
			return fmt.Errorf("queued installation %s was expired twice", target.ID)
		}
		return nil
	}
	credential := strings.Repeat("8a", 32)
	f.s = service{db: f.db, credentialKey: credential, iacInstallMinion: backend,
		parameterEnvironment: installFlowEnvironment, parameterApp: installFlowApp}
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, f.db, func(h http.Handler) http.Handler { return h }, nil, nil,
		StorageSources{CredentialKey: credential, ParameterEnvironment: installFlowEnvironment, ParameterApp: installFlowApp, IACInstallMinion: backend})
	f.call = appDeployFixture(t, mux)
	return f
}

func (f *modelInstallFlowFixture) wire(in document) string {
	f.t.Helper()
	data, err := json.Marshal(in)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

func (f *modelInstallFlowFixture) post(path string, in document) document {
	f.t.Helper()
	return f.call(http.MethodPost, path, installFlowApp, f.wire(in), "200")
}

func (f *modelInstallFlowFixture) save(name string, steps []document) string {
	f.t.Helper()
	id := f.post(Prefix+"/save", document{"amName": name, "amVersion": "1", "share": "N", "amType": "app", "steps": steps}).string("data")
	if id == "" {
		f.t.Fatal("model save did not return a model ID")
	}
	return id
}

func modelInstallFixtureSteps() []document {
	return []document{
		{"stepType": "installMinion", "stepName": "install", "masterIp": installFlowMaster, "minionIp": installFlowIP,
			"minionHostName": installFlowHost, "outParam": installFlowKey, "timeOut": 100},
		{"stepType": "startStep", "stepName": "tail"},
	}
}

func (f *modelInstallFlowFixture) deploy(name string, steps []document, inputs []document) string {
	f.t.Helper()
	id := f.save(name, steps)
	return f.post(DeployPrefix+"/deployApp", document{"jobName": name, "amId": id, "regions": "default",
		"timeOut": 120, "inputParams": inputs}).string("jobId")
}

func (f *modelInstallFlowFixture) read(family, id string) document {
	f.t.Helper()
	var raw []byte
	if err := f.db.QueryRowContext(f.t.Context(), "SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2", family, id).Scan(&raw); err != nil {
		f.t.Fatalf("read %s/%s: %v", family, id, err)
	}
	d, err := decodeDocument(raw)
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

func (f *modelInstallFlowFixture) task(job, kind string) string {
	f.t.Helper()
	for _, ref := range f.read(modelJobFamily, job).objects("taskList") {
		if ref.string("taskType") == kind {
			return ref.string("taskId")
		}
	}
	f.t.Fatalf("job %s has no %s task", job, kind)
	return ""
}

func (f *modelInstallFlowFixture) tick() {
	f.t.Helper()
	ctx := f.t.Context()
	if _, err := f.db.ExecContext(ctx, "UPDATE liveops_deployment_doc SET payload=payload-'controlCheckedAt' WHERE payload ? 'controlCheckedAt'"); err != nil {
		f.t.Fatal(err)
	}
	if err := f.s.reconcileLocalControls(ctx, installFlowApp, func(_ context.Context, actor string) (bool, error) {
		return f.allowed && actor == installFlowActor, nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *modelInstallFlowFixture) until(ready func() bool, detail string) {
	f.t.Helper()
	for range 9 {
		f.tick()
		if ready() {
			return
		}
	}
	f.t.Fatal(detail)
}

func (f *modelInstallFlowFixture) checkClaim(job, task string, allowed, busy bool) {
	f.t.Helper()
	target, order := f.targets[task], f.admitted[task]
	tx, err := f.db.BeginTx(f.t.Context(), nil)
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback()
	gotAllowed, gotBusy, err := ModelInstallClaimAllowed(f.t.Context(), tx, installFlowApp, installFlowActor, order.Action, job, task, target.ID)
	if err != nil || gotAllowed != allowed || gotBusy != busy {
		f.t.Fatalf("claim while task is %s: allowed=%t busy=%t, want %t/%t: %v",
			f.read(taskFamily, task).string("status"), gotAllowed, gotBusy, allowed, busy, err)
	}
}

func TestModelInstallFlowEntryPointsPostgres(t *testing.T) {
	for _, kind := range []string{"model", "inline", "group", "common"} {
		t.Run(kind, func(t *testing.T) {
			f := newModelInstallFlowFixture(t)
			steps := modelInstallFixtureSteps()
			origin, root, group := DeployPrefix+"/deployApp", "", ""
			switch kind {
			case "model":
				root = f.deploy(kind, steps, nil)
			case "inline":
				origin = IACJobPrefix + "/template/deploy"
				model := f.wire(document{"amId": "fixture-inline", "amName": "inline install", "amVersion": "1",
					"amType": "app", "share": "N", "steps": steps})
				root = objectField(f.post(origin, document{"kittingVersion": "fixture", "modelFormat": "json", "model": model, "inputParams": document{}}), "data").string("jobId")
			case "group":
				origin = GroupPrefix + "/deploy"
				model := f.save("group install member", steps)
				f.post(GroupPrefix+"/save", document{"groupName": "model install run", "groupVersion": "1", "serviceName": "fixture",
					"microService": "application", "amMembers": []document{{"amId": model, "aliaName": "member"}}})
				definition := f.post(GroupPrefix+"/query", document{"groupName": "model install run"}).objects("data")[0]
				run := objectField(f.post(origin, document{"groupId": definition.string("id"), "jobName": "model install run", "timeout": 120}), "data")
				group = run.string("id")
				if group == "" {
					group = run.string("jobId")
				}
				root = run.objects("groupMembers")[0].string("jobId")
			case "common":
				root = f.deploy(kind, []document{{"stepType": "common", "stepName": "wrapper",
					"yamlString": f.wire(document{"steps": steps})}, {"stepType": "startStep", "stepName": "parent-tail"}}, []document{
					{"key": "unverifiedHosts", "type": "hosts", "value": []document{{"hostName": "input-only-host", "ip": "192.0.2.77"}}},
					{"key": "ordinaryInput", "type": "string", "value": "unrelated private input"},
				})
			}
			if root == "" {
				t.Fatal("entry did not return a model job")
			}
			installJob := root
			if kind == "common" {
				installJob = f.task(root, "common")
			}
			task := f.task(installJob, "installMinion")
			tail := f.task(installJob, "startStep")
			f.until(func() bool { return f.targets[task].ID != "" }, "installer did not reach the admitted branch")
			order := f.admitted[task]
			if order.Action != origin || order.ModelJob != installJob || f.read(taskFamily, tail).string("status") != "create" {
				t.Fatalf("installer was not bound to its entry or released a tail early: %+v", order)
			}
			f.checkClaim(installJob, task, true, false)
			f.phase = "minion_reported"
			f.until(func() bool { return f.read(modelJobFamily, root).string("status") == "success" }, "verified installation did not close the model graph")
			if len(f.targets) != 1 || f.read(taskFamily, tail).string("status") != "success" {
				t.Fatal("success did not release exactly the intended downstream task")
			}
			if group != "" && f.read(modelGroupJobFamily, group).string("status") != "success" {
				t.Fatal("group did not reflect its successful installation member")
			}
			if kind == "common" {
				rootOutputs := f.read(modelJobFamily, root).objects("inputParams")
				exposed, redacted := 0, false
				for _, input := range rootOutputs {
					if input.string("key") == "unverifiedHosts" && input["value"] == nil {
						redacted = true
					}
					if input["value"] == nil {
						continue
					}
					hosts := input.objects("value")
					if input.string("key") != installFlowKey || input.string("type") != "hosts" || len(hosts) != 1 ||
						hosts[0].string("hostName") != installFlowHost || hosts[0].string("ip") != installFlowIP || hosts[0].string("desc") != "true" {
						t.Fatalf("parent exposed an unverified child or input value: %v", rootOutputs)
					}
					exposed++
				}
				if exposed != 1 || !redacted {
					t.Fatalf("verified common output and input redaction not reflected in parent: %v", rootOutputs)
				}
			}
			view := f.read(modelJobFamily, installJob)
			outputs := view.objects("inputParams")
			for _, output := range outputs {
				if output.string("key") == installFlowKey && output.string("type") == "hosts" {
					hosts := output.objects("value")
					if len(hosts) == 1 && hosts[0].string("hostName") == installFlowHost && hosts[0].string("ip") == installFlowIP && hosts[0].string("desc") == "true" {
						return
					}
				}
			}
			t.Fatalf("verified host tuple absent from model output: %v", outputs)
		})
	}
}

func TestModelInstallFlowPauseResumeAndFailurePostgres(t *testing.T) {
	t.Run("pause and resume admitted installation", func(t *testing.T) {
		f := newModelInstallFlowFixture(t)
		job := f.deploy("pause", modelInstallFixtureSteps(), []document{
			{"key": installFlowKey, "type": "hosts", "value": []document{{"hostName": "obsolete-by-key", "ip": "192.0.2.72"}}},
			{"key": "old-alias", "name": installFlowKey, "type": "hosts", "value": []document{{"hostName": "obsolete-by-name", "ip": "192.0.2.73"}}},
			{"key": "retained", "type": "string", "value": "fixture-private"},
		})
		task, tail := f.task(job, "installMinion"), f.task(job, "startStep")
		initialTx, err := f.db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		initial, found, err := f.s.readRuntimeWork(t.Context(), initialTx, job, installFlowApp)
		_ = initialTx.Rollback()
		if err != nil || !found || initial.inputs["old-alias"].string("name") != installFlowKey ||
			initial.inputs[installFlowKey].string("key") != installFlowKey {
			t.Fatalf("fixture did not stage both prior key/name inputs: %v %v", initial.inputs, err)
		}
		f.until(func() bool { return f.targets[task].ID != "" }, "initial installation was never admitted")
		target := f.targets[task].ID
		f.phase = "check_minion"
		f.tick()
		f.post(DeployPrefix+"/modifyJobStatus", document{"jobId": job, "newStatus": "stop"})
		f.checkClaim(job, task, false, true)
		f.phase = "minion_reported"
		observations := f.observations
		f.tick()
		if f.observations != observations || f.read(modelJobFamily, job).string("status") != "stop" ||
			f.read(taskFamily, tail).string("status") == "success" {
			t.Fatal("paused model published a receipt or unlocked a later task")
		}
		f.post(DeployPrefix+"/modifyJobStatus", document{"jobId": job, "newStatus": "running"})
		f.checkClaim(job, task, true, false)
		f.until(func() bool { return f.read(modelJobFamily, job).string("status") == "success" }, "resumed graph did not complete its existing installation")
		if len(f.targets) != 1 || f.targets[task].ID != target || f.read(taskFamily, tail).string("status") != "success" {
			t.Fatal("resume changed the original installation target or failed to release the tail")
		}
		tx, err := f.db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		work, found, err := f.s.readRuntimeWork(t.Context(), tx, job, installFlowApp)
		if err != nil || !found {
			t.Fatal("resumed runtime inputs missing", err)
		}
		verified := work.inputs[installFlowKey]
		if len(work.inputs) != 2 || verified.string("type") != "hosts" || work.inputs["old-alias"] != nil ||
			work.inputs["retained"].string("value") != "fixture-private" {
			t.Fatalf("output did not replace key/name aliases and retain unrelated parameters: %v", work.inputs)
		}
		hosts, err := controlHosts(verified)
		if err != nil || len(hosts) != 1 || hosts[0].string("hostName") != installFlowHost ||
			hosts[0].string("ip") != installFlowIP || hosts[0].string("desc") != "true" {
			t.Fatalf("missing verified output host tuple: %v %v", hosts, err)
		}
	})

	t.Run("failed prerequisite does not release a subsequent install", func(t *testing.T) {
		f := newModelInstallFlowFixture(t)
		steps := modelInstallFixtureSteps()
		steps[1] = document{"stepType": "installMinion", "stepName": "destination", "masterIp": installFlowMaster,
			"minionIp": installFlowIP, "minionHostName": installFlowHost, "outParam": "secondHosts"}
		job := f.deploy("failed prerequisite", steps, nil)
		first := f.task(job, "installMinion")
		next := f.read(modelJobFamily, job).objects("taskList")[1].string("taskId")
		f.until(func() bool { return f.targets[first].ID != "" }, "prerequisite never reached the local installer")
		f.phase = "failed"
		f.until(func() bool { return f.read(modelJobFamily, job).string("status") == "fail" }, "installer failure did not propagate")
		f.tick()
		after := f.read(taskFamily, next).string("status")
		if len(f.targets) != 1 || f.targets[next].ID != "" || after == "running" || after == "success" {
			t.Fatalf("failure released the following install: state=%s attempts=%d", after, len(f.targets))
		}
	})
}

func (f *modelInstallFlowFixture) runtime(job string) runtimeWork {
	f.t.Helper()
	tx, err := f.db.BeginTx(f.t.Context(), nil)
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback()
	work, found, err := f.s.readRuntimeWork(f.t.Context(), tx, job, installFlowApp)
	if err != nil || !found {
		f.t.Fatalf("private model state not found: %v", err)
	}
	return work
}

func (f *modelInstallFlowFixture) checkNoInstallOutput(job, tail string) {
	f.t.Helper()
	work := f.runtime(job)
	tailStatus := f.read(taskFamily, tail).string("status")
	if work.inputs[installFlowKey] != nil || tailStatus == "success" || tailStatus == "running" {
		f.t.Fatalf("unverified installation released outputs or its successor: %v, tail=%s", work.inputs, tailStatus)
	}
	for _, input := range f.read(modelJobFamily, job).objects("inputParams") {
		if input.string("key") == installFlowKey && input["value"] != nil {
			f.t.Fatalf("unverified host output was publicly exposed: %v", input)
		}
	}
}

func TestModelInstallFlowClosesUnclaimedWorkPostgres(t *testing.T) {
	for _, reason := range []string{"revoked", "paused past deadline"} {
		t.Run(reason, func(t *testing.T) {
			f := newModelInstallFlowFixture(t)
			job := f.deploy("close unclaimed installation", modelInstallFixtureSteps(), nil)
			task, tail := f.task(job, "installMinion"), f.task(job, "startStep")
			f.until(func() bool { return f.targets[task].ID != "" }, "installation was not admitted")
			target := f.targets[task].ID
			if pending := f.runtime(job); pending.pendingTask.String != task || len(pending.pendingRequest) == 0 {
				t.Fatal("fixture did not create an acknowledged pending installation")
			}
			observations := f.observations
			failure, jobState := "fail", "fail"
			if reason == "revoked" {
				f.allowed = false
				f.tick()
			} else {
				failure, jobState = "timeout", "stop"
				f.post(DeployPrefix+"/modifyJobStatus", document{"jobId": job, "newStatus": "stop"})
				f.checkClaim(job, task, false, true)
				// Reconcile just after the stored deadline, without sleeping
				// or changing the sealed attempt's deadline.
				now := f.admitted[task].Deadline.Add(time.Second)
				if err := f.s.advanceLocalControl(t.Context(), installFlowApp, job, installFlowActor, true, now); err != nil {
					t.Fatal(err)
				}
			}
			work := f.runtime(job)
			if f.expirations[target] != 1 || f.observations != observations || work.pendingTask.Valid || work.pendingAttempt.Valid ||
				len(work.pendingRequest) != 0 || work.minionSteps[task].Result != failure ||
				f.read(modelJobFamily, job).string("status") != jobState {
				t.Fatalf("%s did not close exactly the original queued installation: expired=%v pending=%+v result=%q",
					reason, f.expirations, work.pendingTask, work.minionSteps[task].Result)
			}
			f.checkClaim(job, task, false, false)
			f.checkNoInstallOutput(job, tail)
			if reason != "revoked" {
				f.call(http.MethodPost, DeployPrefix+"/modifyJobStatus", installFlowApp, f.wire(document{"jobId": job, "newStatus": "running"}), "201")
			}
			for range 2 {
				f.tick()
			}
			if f.expirations[target] != 1 || len(f.targets) != 1 {
				t.Fatal("closing the graph expired or allocated the same installation again")
			}
			f.checkNoInstallOutput(job, tail)
		})
	}
}

func TestModelInstallFlowUsesPrivateReceiptAfterPublicEditsPostgres(t *testing.T) {
	for _, edit := range []string{"success", "disable"} {
		t.Run(edit, func(t *testing.T) {
			f := newModelInstallFlowFixture(t)
			job := f.deploy("edit pending installation", modelInstallFixtureSteps(), nil)
			task, tail := f.task(job, "installMinion"), f.task(job, "startStep")
			f.until(func() bool { return f.targets[task].ID != "" }, "installation was not admitted")
			target := f.targets[task].ID
			public := f.read(taskFamily, task)
			if edit == "success" {
				public["status"] = "success"
				public["endDate"] = "2026-12-03 00:00:00"
			} else {
				body, err := readResourceExecution(public)
				if err != nil {
					t.Fatal(err)
				}
				body["disable"] = true
				if err := storeControlBody(public, body); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.db.ExecContext(t.Context(), "UPDATE liveops_deployment_doc SET payload=$3 WHERE family=$1 AND id=$2",
				taskFamily, task, f.wire(public)); err != nil {
				t.Fatal(err)
			}
			f.tick()
			work := f.runtime(job)
			if f.read(modelJobFamily, job).string("status") != "running" || work.pendingTask.String != task ||
				work.minionSteps[task].Result != "" || len(f.targets) != 1 || f.targets[task].ID != target {
				t.Fatalf("public %s replaced the private attempt: pending=%v attempts=%v", edit, work.pendingTask, f.targets)
			}
			f.checkNoInstallOutput(job, tail)
			f.phase = "minion_reported"
			f.until(func() bool { return f.read(modelJobFamily, job).string("status") == "success" }, "genuine private receipt did not release the graph")
			if len(f.targets) != 1 || f.targets[task].ID != target || f.read(taskFamily, tail).string("status") != "success" {
				t.Fatal("genuine receipt did not complete the original attempt")
			}
		})
	}
}
