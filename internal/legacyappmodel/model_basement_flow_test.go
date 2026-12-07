package legacyappmodel

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

const (
	basementFirstHost  = "basement-first"
	basementFirstIP    = "192.0.2.51"
	basementSecondHost = "basement-second"
	basementSecondIP   = "192.0.2.52"
)

type basementFlowFixture struct {
	*modelInstallFlowFixture
	order         ModelBasementOrder
	targets       map[string]ModelBasementTarget
	phases        map[string]string
	expirations   map[string]int
	observations  int
	reports       int
	reportFailure bool
}

func newBasementFlowFixture(t *testing.T) *basementFlowFixture {
	t.Helper()
	f := &basementFlowFixture{modelInstallFlowFixture: newModelInstallFlowFixture(t),
		targets: map[string]ModelBasementTarget{}, phases: map[string]string{}, expirations: map[string]int{}}
	if _, err := f.db.ExecContext(t.Context(), `CREATE TABLE fixture_basement_asset (id text PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	backend := ModelBasementBackend{
		Authorize: func(_ context.Context, _ *sql.Tx, order ModelBasementOrder, _ bool) (bool, error) {
			return f.allowed && order.Project == installFlowEnvironment && order.App == installFlowApp &&
				order.Actor == installFlowActor && (order.Action == DeployPrefix+"/deployApp" || order.Action == IACJobPrefix+"/template/deploy" || order.Action == GroupPrefix+"/deploy"), nil
		},
		Admit: func(_ context.Context, _ *sql.Tx, order ModelBasementOrder, target ModelBasementTarget) (ModelBasementTarget, error) {
			if order.ModelJob == "" || order.ModelTask == "" || order.Role != "agent" || order.Deadline.IsZero() ||
				!strings.HasPrefix(target.ID, ModelBasementTargetPrefix+order.ModelTask+"-") ||
				(target.Name != basementFirstHost || target.Address != basementFirstIP) &&
					(target.Name != basementSecondHost || target.Address != basementSecondIP) {
				return target, fmt.Errorf("unexpected installation order or target: %+v %+v", order, target)
			}
			if f.targets[target.Name].ID != "" {
				return target, fmt.Errorf("target %q was allocated twice", target.Name)
			}
			if len(f.targets) != 0 {
				if err := f.verifyOrder(order); err != nil {
					return target, err
				}
			}
			f.order = order
			target.NodeID, target.Binding = "node-"+target.Name, "bound-"+target.Name
			f.targets[target.Name], f.phases[target.Name] = target, "queued"
			return target, nil
		},
		Observe: func(_ context.Context, _ *sql.Tx, order ModelBasementOrder, target ModelBasementTarget) (string, error) {
			if err := f.verifyTarget(order, target); err != nil {
				return "", err
			}
			f.observations++
			return f.phases[target.Name], nil
		},
		Report: func(ctx context.Context, tx *sql.Tx, order ModelBasementOrder, targets []ModelBasementTarget) error {
			f.reports++
			if f.reports != 1 || len(targets) != len(f.targets) {
				return fmt.Errorf("unexpected asset report: call %d, targets %+v", f.reports, targets)
			}
			for _, target := range targets {
				if err := f.verifyTarget(order, target); err != nil {
					return err
				}
				if f.phases[target.Name] != "healthy" {
					return fmt.Errorf("target %q reached asset report without current health", target.Name)
				}
			}
			for i, target := range targets {
				if i == 1 && f.reportFailure {
					return IACInstallRejection("fixture asset identity conflict")
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO fixture_basement_asset(id) VALUES ($1)`, target.AssetID+target.NodeID); err != nil {
					return err
				}
			}
			return nil
		},
		Expire: func(_ context.Context, _ *sql.Tx, order ModelBasementOrder, target ModelBasementTarget) error {
			if err := f.verifyTarget(order, target); err != nil {
				return err
			}
			f.expirations[target.ID]++
			if f.expirations[target.ID] != 1 {
				return fmt.Errorf("target %q was expired twice", target.Name)
			}
			return nil
		},
	}
	f.s.iacInstallMinion.Basement = backend
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, f.db, func(h http.Handler) http.Handler { return h }, nil, nil,
		StorageSources{CredentialKey: f.s.credentialKey, ParameterEnvironment: installFlowEnvironment, ParameterApp: installFlowApp,
			IACInstallMinion: f.s.iacInstallMinion})
	f.call = appDeployFixture(t, mux)
	return f
}

func (f *basementFlowFixture) verifyOrder(o ModelBasementOrder) error {
	w := f.order
	if o.Project != w.Project || o.App != w.App || o.Actor != w.Actor || o.Action != w.Action || o.ModelJob != w.ModelJob ||
		o.ModelTask != w.ModelTask || o.Role != w.Role || !o.Deadline.Equal(w.Deadline) {
		return fmt.Errorf("installation identity, authority or deadline changed: got %+v, want %+v", o, w)
	}
	return nil
}

func (f *basementFlowFixture) verifyTarget(o ModelBasementOrder, target ModelBasementTarget) error {
	if err := f.verifyOrder(o); err != nil {
		return err
	}
	if f.targets[target.Name] != target {
		return fmt.Errorf("installation target changed: %+v", target)
	}
	return nil
}

func basementFlowSteps() []document {
	first := document{"hostName": basementFirstHost, "ip": basementFirstIP, "desc": "first"}
	second := document{"hostName": basementSecondHost, "ip": basementSecondIP, "desc": "second"}
	return []document{{"stepType": "installBasement", "stepName": "agents", "type": "agent", "timeOut": 100,
		"agentHosts": []document{first, second, first}, "outParam": installFlowKey},
		{"stepType": "startStep", "stepName": "successor"}}
}

func (f *basementFlowFixture) checkClaim(name string, allowed, busy bool) {
	f.t.Helper()
	target := f.targets[name]
	tx, err := f.db.BeginTx(f.t.Context(), nil)
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback()
	gotOrder, gotTarget, gotAllowed, gotBusy, err := ModelBasementClaim(f.t.Context(), tx, installFlowEnvironment, installFlowApp, target.ID, f.s.credentialKey, nil)
	if err != nil || gotAllowed != allowed || gotBusy != busy || (allowed || busy) &&
		(gotTarget != target || f.verifyOrder(gotOrder) != nil) {
		f.t.Fatalf("claim for %s: %+v %+v allowed=%t busy=%t, want %t/%t: %v",
			name, gotOrder, gotTarget, gotAllowed, gotBusy, allowed, busy, err)
	}
}

func (f *basementFlowFixture) log(name string) document {
	f.t.Helper()
	target := f.targets[name]
	return f.read(taskLogFamily, resourceNetworkID("basement-host-log", installFlowApp, f.order.ModelJob, f.order.ModelTask, target.Name, target.Address))
}

func (f *basementFlowFixture) checkPublicLogs(job, task string, want ...document) {
	f.t.Helper()
	path := IACTemplatePrefix + "/job?jobId=" + url.QueryEscape(job) + "&isGroup=false"
	view := objectField(f.call(http.MethodGet, path, installFlowApp, "", "200"), "data")
	f.call(http.MethodGet, path, "foreign", "", "201")
	for _, child := range view.objects("subJobs") {
		for _, step := range child.objects("tasks") {
			if step.string("taskId") != task {
				continue
			}
			got := step.objects("logs")
			if len(got) != len(want) {
				f.t.Fatalf("public job log listed %d target rows, want %d", len(got), len(want))
			}
			byName := make(map[string]document, len(got))
			for _, row := range got {
				byName[row.string("hostName")] = row
			}
			for _, row := range want {
				actual := byName[row.string("hostName")]
				if actual.string("logId") != row.string("logId") || actual.string("hostIp") != row.string("hostIp") ||
					actual.string("status") != row.string("status") {
					f.t.Fatalf("public job log did not retain an individual target outcome: %v", actual)
				}
			}
			return
		}
	}
	f.t.Fatal("public job did not list the installation task's logs")
}

func (f *basementFlowFixture) assetCount() int {
	f.t.Helper()
	var count int
	if err := f.db.QueryRowContext(f.t.Context(), `SELECT count(*) FROM fixture_basement_asset`).Scan(&count); err != nil {
		f.t.Fatal(err)
	}
	return count
}

func (f *basementFlowFixture) waitForAdmission(job, task string) {
	f.t.Helper()
	f.until(func() bool { return len(f.targets) == 2 }, "both distinct targets were not admitted")
	work := f.runtime(job)
	if work.pendingTask.String != task || !work.pendingAttempt.Valid || len(work.pendingRequest) == 0 {
		f.t.Fatal("admission did not persist a sealed public-task binding")
	}
}

func (f *basementFlowFixture) checkOutput(job string) {
	f.t.Helper()
	work := f.runtime(job)
	hosts, err := controlHosts(work.inputs[installFlowKey])
	if err != nil || len(hosts) != 3 || hosts[0].string("hostName") != basementFirstHost ||
		hosts[0].string("ip") != basementFirstIP || hosts[1].string("hostName") != basementSecondHost ||
		hosts[1].string("ip") != basementSecondIP || hosts[2].string("hostName") != basementFirstHost {
		f.t.Fatalf("verified output did not retain the input host list: %v %v", hosts, err)
	}
}

func TestModelBasementFlowInlineAndNestedPausePostgres(t *testing.T) {
	for _, entry := range []string{"inline", "common"} {
		t.Run(entry, func(t *testing.T) {
			f := newBasementFlowFixture(t)
			steps := basementFlowSteps()
			var root, job string
			action := IACJobPrefix + "/template/deploy"
			if entry == "inline" {
				model := f.wire(document{"amId": "fixture-inline-basement", "amName": "inline basement", "amVersion": "1", "amType": "app", "share": "N", "steps": steps})
				root = objectField(f.post(action, document{"kittingVersion": "fixture", "modelFormat": "json", "model": model, "inputParams": document{}}), "data").string("jobId")
				job = root
			} else {
				action = DeployPrefix + "/deployApp"
				root = f.deploy("nested basement", []document{
					{"stepType": "common", "stepName": "nested", "yamlString": f.wire(document{"steps": steps})},
					{"stepType": "startStep", "stepName": "parent successor"}}, nil)
				job = f.task(root, "common")
			}
			task, tail := f.task(job, "installBasement"), f.task(job, "startStep")
			f.waitForAdmission(job, task)
			if f.order.Action != action || f.order.ModelJob != job || f.order.ModelTask != task {
				t.Fatalf("incorrect authority for %s entry: %+v", entry, f.order)
			}
			first, second := f.targets[basementFirstHost], f.targets[basementSecondHost]
			f.checkClaim(first.Name, true, false)
			f.checkClaim(second.Name, true, false)
			f.phases[first.Name], f.phases[second.Name] = "healthy", "waiting_health"
			f.tick()
			left, right := f.log(first.Name), f.log(second.Name)
			if left.string("logId") == right.string("logId") || left.string("hostIp") != first.Address ||
				right.string("hostIp") != second.Address || left.string("basementPhase") != "healthy" ||
				right.string("basementPhase") != "waiting_health" || f.assetCount() != 0 {
				t.Fatalf("host outcomes aggregated prematurely: %v %v", left, right)
			}
			f.checkPublicLogs(job, task, left, right)
			f.checkNoInstallOutput(job, tail)
			f.post(DeployPrefix+"/modifyJobStatus", document{"jobId": root, "newStatus": "stop"})
			f.checkClaim(second.Name, false, true)
			before := f.observations
			f.phases[second.Name] = "healthy"
			f.tick()
			if before != f.observations || f.reports != 0 {
				t.Fatal("paused graph consumed an available receipt")
			}
			f.checkNoInstallOutput(job, tail)
			f.post(DeployPrefix+"/modifyJobStatus", document{"jobId": root, "newStatus": "running"})
			f.checkClaim(second.Name, true, false)
			f.until(func() bool { return f.read(modelJobFamily, root).string("status") == "success" }, "resumed graph did not release its verified successor")
			if first != f.targets[first.Name] || second != f.targets[second.Name] || f.assetCount() != 2 || f.reports != 1 ||
				f.read(taskFamily, tail).string("status") != "success" {
				t.Fatal("resume reallocated a target or failed to report both verified assets exactly once")
			}
			f.checkOutput(job)
			if job != root {
				f.checkOutput(root)
			}
		})
	}
}

func TestModelBasementFlowClosesPendingPostgres(t *testing.T) {
	for _, reason := range []string{"revoked", "paused past deadline"} {
		t.Run(reason, func(t *testing.T) {
			f := newBasementFlowFixture(t)
			job := f.deploy(reason, basementFlowSteps(), nil)
			task, tail := f.task(job, "installBasement"), f.task(job, "startStep")
			f.waitForAdmission(job, task)
			before := f.observations
			outcome, jobState := "fail", "fail"
			if reason == "revoked" {
				f.allowed = false
				f.tick()
			} else {
				outcome, jobState = "timeout", "stop"
				f.post(DeployPrefix+"/modifyJobStatus", document{"jobId": job, "newStatus": "stop"})
				f.checkClaim(basementFirstHost, false, true)
				if err := f.s.advanceLocalControl(t.Context(), installFlowApp, job, installFlowActor, true, f.order.Deadline.Add(time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			for _, target := range f.targets {
				if f.expirations[target.ID] != 1 || f.log(target.Name).string("status") != outcome {
					t.Fatalf("target %s retained pending work or a nonterminal log", target.Name)
				}
				f.checkClaim(target.Name, false, false)
			}
			work := f.runtime(job)
			if work.pendingTask.Valid || work.pendingAttempt.Valid || len(work.pendingRequest) != 0 || work.basementSteps[task].Result != outcome ||
				f.read(modelJobFamily, job).string("status") != jobState || f.observations != before || f.assetCount() != 0 || f.reports != 0 {
				t.Fatalf("%s did not close the original private attempt: result=%s pending=%v", reason, work.basementSteps[task].Result, work.pendingTask)
			}
			if reason != "revoked" {
				f.call(http.MethodPost, DeployPrefix+"/modifyJobStatus", installFlowApp, f.wire(document{"jobId": job, "newStatus": "running"}), "201")
			}
			f.tick()
			f.checkNoInstallOutput(job, tail)
		})
	}
}

func TestModelBasementFlowPrivateReceiptAndAtomicReportPostgres(t *testing.T) {
	for _, edit := range []string{"success", "disable", "report conflict"} {
		t.Run(edit, func(t *testing.T) {
			f := newBasementFlowFixture(t)
			job := f.deploy(edit, basementFlowSteps(), nil)
			task, tail := f.task(job, "installBasement"), f.task(job, "startStep")
			f.waitForAdmission(job, task)
			if edit == "report conflict" {
				f.reportFailure = true
			} else {
				public := f.read(taskFamily, task)
				if edit == "success" {
					public["status"] = "success"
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
				if _, err := f.db.ExecContext(t.Context(), `UPDATE liveops_deployment_doc SET payload=$3 WHERE family=$1 AND id=$2`, taskFamily, task, f.wire(public)); err != nil {
					t.Fatal(err)
				}
				f.tick()
				work := f.runtime(job)
				if work.pendingTask.String != task || work.basementSteps[task].Result != "" || f.assetCount() != 0 ||
					f.read(taskFamily, task).string("status") != "running" {
					t.Fatalf("public %s overrode unverified target receipts: pending=%v result=%q", edit, work.pendingTask, work.basementSteps[task].Result)
				}
				f.checkNoInstallOutput(job, tail)
			}
			f.phases[basementFirstHost], f.phases[basementSecondHost] = "healthy", "healthy"
			want := "success"
			if f.reportFailure {
				want = "fail"
			}
			f.until(func() bool { return f.read(modelJobFamily, job).string("status") == want }, "graph did not publish the verified batch outcome")
			if f.reports != 1 || f.runtime(job).pendingTask.Valid {
				t.Fatal("completion did not close the original attempt exactly once")
			}
			if f.reportFailure {
				if f.assetCount() != 0 || f.log(basementFirstHost).string("basementPhase") != "reportRefused" ||
					f.log(basementSecondHost).string("basementPhase") != "reportRefused" {
					t.Fatal("report conflict left a partial asset write or lost individual health evidence")
				}
				f.checkNoInstallOutput(job, tail)
			} else {
				if f.assetCount() != 2 || f.read(taskFamily, tail).string("status") != "success" {
					t.Fatal("genuine receipts failed to release downstream work")
				}
				f.checkOutput(job)
			}
		})
	}
}
