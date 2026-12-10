package deploy_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"hiops/internal/deploy"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/group"
	"hiops/internal/deploy/install"
	"hiops/internal/deploy/runconfig"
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
	s            contract.Service
	call         func(string, string, string, string, string) contract.Document
	admitted     map[string]contract.IACInstallOrder
	targets      map[string]contract.IACInstallTarget
	phase        string
	observations int
	allowed      bool
	expirations  map[string]int
}

func newModelInstallFlowFixture(t *testing.T) *modelInstallFlowFixture {
	t.Helper()
	f := &modelInstallFlowFixture{t: t, db: modelDB(t), admitted: map[string]contract.IACInstallOrder{},
		targets: map[string]contract.IACInstallTarget{}, phase: "queued", allowed: true, expirations: map[string]int{}}
	if _, err := f.db.Exec(runconfig.RuntimeWorkSplitSchema); err != nil {
		t.Fatal(err)
	}
	backend := contract.IACInstallMinionBackend{}
	backend.AuthorizeModel = func(_ context.Context, _ *sql.Tx, env, app, actor, action string) (bool, error) {
		return f.allowed && env == installFlowEnvironment && app == installFlowApp && actor == installFlowActor &&
			(action == contract.DeployPrefix+"/deployApp" || action == contract.GroupPrefix+"/deploy"), nil
	}
	backend.AdmitModel = func(_ context.Context, _ *sql.Tx, order contract.IACInstallOrder, targets []contract.IACInstallTarget) (contract.IACInstallBinding, error) {
		if order.Project != installFlowEnvironment || order.App != installFlowApp || order.Actor != installFlowActor ||
			order.Agent != "go" || order.MasterIP != installFlowMaster || order.ModelJob == "" || order.ModelTask == "" || order.Deadline.IsZero() ||
			len(targets) != 1 || !strings.HasPrefix(targets[0].ID, contract.ModelInstallIDPrefix) ||
			targets[0].Name != installFlowHost || targets[0].Address != installFlowIP {
			return contract.IACInstallBinding{}, fmt.Errorf("unexpected installer order: %+v %v", order, targets)
		}
		if _, duplicate := f.targets[order.ModelTask]; duplicate {
			return contract.IACInstallBinding{}, fmt.Errorf("installer dispatched twice for %s", order.ModelTask)
		}
		f.admitted[order.ModelTask], f.targets[order.ModelTask] = order, targets[0]
		return contract.IACInstallBinding{Master: installFlowMasterBind, Assets: map[string]string{targets[0].ID: ""}}, nil
	}
	backend.Observe = func(_ context.Context, _ *sql.Tx, order contract.IACInstallOrder, target contract.IACInstallTarget) (string, error) {
		admitted := f.admitted[order.ModelTask]
		if admitted.ModelJob != order.ModelJob || admitted.Actor != order.Actor || admitted.Action != order.Action ||
			admitted.Project != order.Project || !admitted.Deadline.Equal(order.Deadline) ||
			f.targets[order.ModelTask] != target || order.MasterBinding != installFlowMasterBind {
			return "", fmt.Errorf("installer observation changed the original authority or target: %+v %+v", order, target)
		}
		f.observations++
		return f.phase, nil
	}
	backend.ExpireModel = func(_ context.Context, _ *sql.Tx, order contract.IACInstallOrder, target contract.IACInstallTarget) error {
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
	f.s = contract.Service{DB: f.db, CredentialKey: credential, IACInstallMinion: backend,
		ParameterEnvironment: installFlowEnvironment, ParameterApp: installFlowApp}
	mux := http.NewServeMux()
	deploy.RegisterWithStorageSources(mux, f.db, func(h http.Handler) http.Handler { return h }, nil, nil,
		contract.StorageSources{CredentialKey: credential, ParameterEnvironment: installFlowEnvironment, ParameterApp: installFlowApp, IACInstallMinion: backend})
	f.call = appDeployFixture(t, mux)
	return f
}

func (f *modelInstallFlowFixture) wire(in contract.Document) string {
	f.t.Helper()
	data, err := json.Marshal(in)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

func (f *modelInstallFlowFixture) post(path string, in contract.Document) contract.Document {
	f.t.Helper()
	return f.call(http.MethodPost, path, installFlowApp, f.wire(in), "200")
}

func (f *modelInstallFlowFixture) save(name string, steps []contract.Document) string {
	f.t.Helper()
	id := f.post(contract.Prefix+"/save", contract.Document{"amName": name, "amVersion": "1", "share": "N", "amType": "app", "steps": steps}).String("data")
	if id == "" {
		f.t.Fatal("model save did not return a model ID")
	}
	return id
}

func modelInstallFixtureSteps() []contract.Document {
	return []contract.Document{
		{"stepType": "installMinion", "stepName": "install", "masterIp": installFlowMaster, "minionIp": installFlowIP,
			"minionHostName": installFlowHost, "outParam": installFlowKey, "timeOut": 100},
		{"stepType": "startStep", "stepName": "tail"},
	}
}

func (f *modelInstallFlowFixture) deploy(name string, steps []contract.Document, inputs []contract.Document) string {
	f.t.Helper()
	id := f.save(name, steps)
	return f.post(contract.DeployPrefix+"/deployApp", contract.Document{"jobName": name, "amId": id, "regions": "default",
		"timeOut": 120, "inputParams": inputs}).String("jobId")
}

func (f *modelInstallFlowFixture) read(family, id string) contract.Document {
	f.t.Helper()
	table, hasFamily := contract.TableForFamily(family)
	var raw []byte
	var err error
	if hasFamily {
		err = f.db.QueryRowContext(f.t.Context(), "SELECT payload FROM "+table+" WHERE family=$1 AND id=$2", family, id).Scan(&raw)
	} else {
		err = f.db.QueryRowContext(f.t.Context(), "SELECT payload FROM "+table+" WHERE id=$1", id).Scan(&raw)
	}
	if err != nil {
		f.t.Fatalf("read %s/%s: %v", family, id, err)
	}
	d, err := contract.DecodeDocument(raw)
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

func (f *modelInstallFlowFixture) task(job, kind string) string {
	f.t.Helper()
	for _, ref := range f.read(contract.ModelJobFamily, job).Objects("taskList") {
		if ref.String("taskType") == kind {
			return ref.String("taskId")
		}
	}
	f.t.Fatalf("job %s has no %s task", job, kind)
	return ""
}

func (f *modelInstallFlowFixture) tick() {
	f.t.Helper()
	ctx := f.t.Context()
	if _, err := f.db.ExecContext(ctx, "UPDATE deploy_stacks SET payload=payload-'controlCheckedAt' WHERE payload ? 'controlCheckedAt'"); err != nil {
		f.t.Fatal(err)
	}
	if err := group.New(f.s).ReconcileLocalControls(ctx, installFlowApp, func(_ context.Context, actor string) (bool, error) {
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
	gotAllowed, gotBusy, err := install.ModelInstallClaimAllowed(f.t.Context(), tx, installFlowApp, installFlowActor, order.Action, job, task, target.ID)
	if err != nil || gotAllowed != allowed || gotBusy != busy {
		f.t.Fatalf("claim while task is %s: allowed=%t busy=%t, want %t/%t: %v",
			f.read(contract.TaskFamily, task).String("status"), gotAllowed, gotBusy, allowed, busy, err)
	}
}

func TestModelInstallFlowEntryPointsPostgres(t *testing.T) {
	for _, kind := range []string{"model", "group", "common"} {
		t.Run(kind, func(t *testing.T) {
			f := newModelInstallFlowFixture(t)
			steps := modelInstallFixtureSteps()
			origin, root, group := contract.DeployPrefix+"/deployApp", "", ""
			switch kind {
			case "model":
				root = f.deploy(kind, steps, nil)
			case "group":
				origin = contract.GroupPrefix + "/deploy"
				model := f.save("group install member", steps)
				f.post(contract.GroupPrefix+"/save", contract.Document{"groupName": "model install run", "groupVersion": "1", "serviceName": "fixture",
					"microService": "application", "amMembers": []contract.Document{{"amId": model, "aliaName": "member"}}})
				definition := f.post(contract.GroupPrefix+"/query", contract.Document{"groupName": "model install run"}).Objects("data")[0]
				run := contract.ObjectField(f.post(origin, contract.Document{"groupId": definition.String("id"), "jobName": "model install run", "timeout": 120}), "data")
				group = run.String("id")
				if group == "" {
					group = run.String("jobId")
				}
				root = run.Objects("groupMembers")[0].String("jobId")
			case "common":
				root = f.deploy(kind, []contract.Document{{"stepType": "common", "stepName": "wrapper",
					"yamlString": f.wire(contract.Document{"steps": steps})}, {"stepType": "startStep", "stepName": "parent-tail"}}, []contract.Document{
					{"key": "unverifiedHosts", "type": "hosts", "value": []contract.Document{{"hostName": "input-only-host", "ip": "192.0.2.77"}}},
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
			if order.Action != origin || order.ModelJob != installJob || f.read(contract.TaskFamily, tail).String("status") != "create" {
				t.Fatalf("installer was not bound to its entry or released a tail early: %+v", order)
			}
			f.checkClaim(installJob, task, true, false)
			f.phase = "minion_reported"
			f.until(func() bool { return f.read(contract.ModelJobFamily, root).String("status") == "success" }, "verified installation did not close the model graph")
			if len(f.targets) != 1 || f.read(contract.TaskFamily, tail).String("status") != "success" {
				t.Fatal("success did not release exactly the intended downstream task")
			}
			if group != "" && f.read(contract.ModelGroupJobFamily, group).String("status") != "success" {
				t.Fatal("group did not reflect its successful installation member")
			}
			if kind == "common" {
				rootOutputs := f.read(contract.ModelJobFamily, root).Objects("inputParams")
				exposed, redacted := 0, false
				for _, input := range rootOutputs {
					if input.String("key") == "unverifiedHosts" && input["value"] == nil {
						redacted = true
					}
					if input["value"] == nil {
						continue
					}
					hosts := input.Objects("value")
					if input.String("key") != installFlowKey || input.String("type") != "hosts" || len(hosts) != 1 ||
						hosts[0].String("hostName") != installFlowHost || hosts[0].String("ip") != installFlowIP || hosts[0].String("desc") != "true" {
						t.Fatalf("parent exposed an unverified child or input value: %v", rootOutputs)
					}
					exposed++
				}
				if exposed != 1 || !redacted {
					t.Fatalf("verified common output and input redaction not reflected in parent: %v", rootOutputs)
				}
			}
			view := f.read(contract.ModelJobFamily, installJob)
			outputs := view.Objects("inputParams")
			for _, output := range outputs {
				if output.String("key") == installFlowKey && output.String("type") == "hosts" {
					hosts := output.Objects("value")
					if len(hosts) == 1 && hosts[0].String("hostName") == installFlowHost && hosts[0].String("ip") == installFlowIP && hosts[0].String("desc") == "true" {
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
		job := f.deploy("pause", modelInstallFixtureSteps(), []contract.Document{
			{"key": installFlowKey, "type": "hosts", "value": []contract.Document{{"hostName": "obsolete-by-key", "ip": "192.0.2.72"}}},
			{"key": "old-alias", "name": installFlowKey, "type": "hosts", "value": []contract.Document{{"hostName": "obsolete-by-name", "ip": "192.0.2.73"}}},
			{"key": "retained", "type": "string", "value": "fixture-private"},
		})
		task, tail := f.task(job, "installMinion"), f.task(job, "startStep")
		initialTx, err := f.db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		initial, found, err := runconfig.New(f.s).ReadRuntimeWork(t.Context(), initialTx, job, installFlowApp)
		_ = initialTx.Rollback()
		if err != nil || !found || initial.Inputs["old-alias"].String("name") != installFlowKey ||
			initial.Inputs[installFlowKey].String("key") != installFlowKey {
			t.Fatalf("fixture did not stage both prior key/name inputs: %v %v", initial.Inputs, err)
		}
		f.until(func() bool { return f.targets[task].ID != "" }, "initial installation was never admitted")
		target := f.targets[task].ID
		f.phase = "check_minion"
		f.tick()
		f.post(contract.DeployPrefix+"/modifyJobStatus", contract.Document{"jobId": job, "newStatus": "stop"})
		f.checkClaim(job, task, false, true)
		f.phase = "minion_reported"
		observations := f.observations
		f.tick()
		if f.observations != observations || f.read(contract.ModelJobFamily, job).String("status") != "stop" ||
			f.read(contract.TaskFamily, tail).String("status") == "success" {
			t.Fatal("paused model published a receipt or unlocked a later task")
		}
		f.post(contract.DeployPrefix+"/modifyJobStatus", contract.Document{"jobId": job, "newStatus": "running"})
		f.checkClaim(job, task, true, false)
		f.until(func() bool { return f.read(contract.ModelJobFamily, job).String("status") == "success" }, "resumed graph did not complete its existing installation")
		if len(f.targets) != 1 || f.targets[task].ID != target || f.read(contract.TaskFamily, tail).String("status") != "success" {
			t.Fatal("resume changed the original installation target or failed to release the tail")
		}
		tx, err := f.db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		work, found, err := runconfig.New(f.s).ReadRuntimeWork(t.Context(), tx, job, installFlowApp)
		if err != nil || !found {
			t.Fatal("resumed runtime inputs missing", err)
		}
		verified := work.Inputs[installFlowKey]
		if len(work.Inputs) != 2 || verified.String("type") != "hosts" || work.Inputs["old-alias"] != nil ||
			work.Inputs["retained"].String("value") != "fixture-private" {
			t.Fatalf("output did not replace key/name aliases and retain unrelated parameters: %v", work.Inputs)
		}
		hosts, err := runconfig.ControlHosts(verified)
		if err != nil || len(hosts) != 1 || hosts[0].String("hostName") != installFlowHost ||
			hosts[0].String("ip") != installFlowIP || hosts[0].String("desc") != "true" {
			t.Fatalf("missing verified output host tuple: %v %v", hosts, err)
		}
	})

	t.Run("failed prerequisite does not release a subsequent install", func(t *testing.T) {
		f := newModelInstallFlowFixture(t)
		steps := modelInstallFixtureSteps()
		steps[1] = contract.Document{"stepType": "installMinion", "stepName": "destination", "masterIp": installFlowMaster,
			"minionIp": installFlowIP, "minionHostName": installFlowHost, "outParam": "secondHosts"}
		job := f.deploy("failed prerequisite", steps, nil)
		first := f.task(job, "installMinion")
		next := f.read(contract.ModelJobFamily, job).Objects("taskList")[1].String("taskId")
		f.until(func() bool { return f.targets[first].ID != "" }, "prerequisite never reached the local installer")
		f.phase = "failed"
		f.until(func() bool { return f.read(contract.ModelJobFamily, job).String("status") == "fail" }, "installer failure did not propagate")
		f.tick()
		after := f.read(contract.TaskFamily, next).String("status")
		if len(f.targets) != 1 || f.targets[next].ID != "" || after == "running" || after == "success" {
			t.Fatalf("failure released the following install: state=%s attempts=%d", after, len(f.targets))
		}
	})
}

func (f *modelInstallFlowFixture) runtime(job string) runconfig.RuntimeWork {
	f.t.Helper()
	tx, err := f.db.BeginTx(f.t.Context(), nil)
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback()
	work, found, err := runconfig.New(f.s).ReadRuntimeWork(f.t.Context(), tx, job, installFlowApp)
	if err != nil || !found {
		f.t.Fatalf("private model state not found: %v", err)
	}
	return work
}

func (f *modelInstallFlowFixture) checkNoInstallOutput(job, tail string) {
	f.t.Helper()
	work := f.runtime(job)
	tailStatus := f.read(contract.TaskFamily, tail).String("status")
	if work.Inputs[installFlowKey] != nil || tailStatus == "success" || tailStatus == "running" {
		f.t.Fatalf("unverified installation released outputs or its successor: %v, tail=%s", work.Inputs, tailStatus)
	}
	for _, input := range f.read(contract.ModelJobFamily, job).Objects("inputParams") {
		if input.String("key") == installFlowKey && input["value"] != nil {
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
			if pending := f.runtime(job); pending.PendingTask.String != task || len(pending.PendingRequest) == 0 {
				t.Fatal("fixture did not create an acknowledged pending installation")
			}
			observations := f.observations
			failure, jobState := "fail", "fail"
			if reason == "revoked" {
				f.allowed = false
				f.tick()
			} else {
				failure, jobState = "timeout", "stop"
				f.post(contract.DeployPrefix+"/modifyJobStatus", contract.Document{"jobId": job, "newStatus": "stop"})
				f.checkClaim(job, task, false, true)
				// Reconcile just after the stored deadline, without sleeping
				// or changing the sealed attempt's deadline.
				now := f.admitted[task].Deadline.Add(time.Second)
				if err := group.New(f.s).AdvanceLocalControl(t.Context(), installFlowApp, job, installFlowActor, true, now); err != nil {
					t.Fatal(err)
				}
			}
			work := f.runtime(job)
			if f.expirations[target] != 1 || f.observations != observations || work.PendingTask.Valid || work.PendingAttempt.Valid ||
				len(work.PendingRequest) != 0 || work.MinionSteps[task].Result != failure ||
				f.read(contract.ModelJobFamily, job).String("status") != jobState {
				t.Fatalf("%s did not close exactly the original queued installation: expired=%v pending=%+v result=%q",
					reason, f.expirations, work.PendingTask, work.MinionSteps[task].Result)
			}
			f.checkClaim(job, task, false, false)
			f.checkNoInstallOutput(job, tail)
			if reason != "revoked" {
				f.call(http.MethodPost, contract.DeployPrefix+"/modifyJobStatus", installFlowApp, f.wire(contract.Document{"jobId": job, "newStatus": "running"}), "201")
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
			public := f.read(contract.TaskFamily, task)
			if edit == "success" {
				public["status"] = "success"
				public["endDate"] = "2026-12-03 00:00:00"
			} else {
				body, err := runconfig.ReadResourceExecution(public)
				if err != nil {
					t.Fatal(err)
				}
				body["disable"] = true
				if err := runconfig.StoreControlBody(public, body); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.db.ExecContext(t.Context(), "UPDATE deploy_stack_tasks SET payload=$3 WHERE family=$1 AND id=$2",
				contract.TaskFamily, task, f.wire(public)); err != nil {
				t.Fatal(err)
			}
			f.tick()
			work := f.runtime(job)
			if f.read(contract.ModelJobFamily, job).String("status") != "running" || work.PendingTask.String != task ||
				work.MinionSteps[task].Result != "" || len(f.targets) != 1 || f.targets[task].ID != target {
				t.Fatalf("public %s replaced the private attempt: pending=%v attempts=%v", edit, work.PendingTask, f.targets)
			}
			f.checkNoInstallOutput(job, tail)
			f.phase = "minion_reported"
			f.until(func() bool { return f.read(contract.ModelJobFamily, job).String("status") == "success" }, "genuine private receipt did not release the graph")
			if len(f.targets) != 1 || f.targets[task].ID != target || f.read(contract.TaskFamily, tail).String("status") != "success" {
				t.Fatal("genuine receipt did not complete the original attempt")
			}
		})
	}
}
