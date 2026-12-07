package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestModelInstallMixedMasterReportPostgres(t *testing.T) {
	f := newModelInstallFlowFixture(t)
	var saves, queries atomic.Int32
	var healthy atomic.Bool
	remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("appKey") {
		case "save":
			saves.Add(1)
			var input document
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.string("masterIp") != testMasterIP ||
				input.string("masterApi") != "http://"+testMasterIP+":8000" || input.string("minionScript") != testMasterScript ||
				input.string("enterprise") != testMasterEnterprise {
				t.Errorf("unregistered Master report request: %+v %v", input, err)
			}
			fmt.Fprint(w, `{"code":"200"}`)
		case "query":
			queries.Add(1)
			status := "starting"
			if healthy.Load() {
				status = "ok"
			}
			fmt.Fprintf(w, `{"masterIp":%q,"runningStatus":%q}`, testMasterIP, status)
		default:
			t.Error("unexpected Master report call")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer remote.Close()
	registry, err := NewMasterReportProvider(installFlowEnvironment, MasterReportProviderConfig{
		Endpoint: remote.URL, LocalApp: installFlowApp, SaveKey: "save", QueryKey: "query",
		Targets: []MasterReportInput{{MasterIP: testMasterIP, E4XIP: testMasterIP, Enterprise: testMasterEnterprise, Script: testMasterScript}},
	}, remote.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	permit := func(_ context.Context, _ *sql.Tx, actor, action string) (bool, error) {
		return actor == installFlowActor && action == DeployPrefix+"/deployApp", nil
	}
	f.s.provider = (*Provider)(nil).WithMasterReportProvider(registry)
	f.s.authorizeMasterReport = permit
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, f.db, func(h http.Handler) http.Handler { return h }, nil, f.s.provider,
		StorageSources{CredentialKey: f.s.credentialKey, ParameterEnvironment: installFlowEnvironment, ParameterApp: installFlowApp,
			IACInstallMinion: f.s.iacInstallMinion, AuthorizeMasterReport: permit})
	f.call = appDeployFixture(t, mux)
	steps := modelInstallFixtureSteps()
	steps = append(steps[:1:1], document{"stepType": "reportMaster", "stepName": "registered master",
		"masterIp": testMasterIP, "e4xIp": testMasterIP, "enterprise": testMasterEnterprise, "script": testMasterScript}, steps[1])
	job := f.deploy("mixed installation and report", steps, nil)
	install, report, tail := f.task(job, "installMinion"), f.task(job, "reportMaster"), f.task(job, "startStep")
	f.until(func() bool { return f.targets[install].ID != "" }, "mixed model did not reach installation")
	f.checkClaim(job, install, true, false)
	for range 2 {
		f.tick()
	}
	if saves.Load() != 0 || queries.Load() != 0 || f.read(taskFamily, report).string("status") != "create" ||
		f.read(taskFamily, tail).string("status") != "create" {
		t.Fatal("mixed graph released Master reporting before the installation receipt")
	}
	target := f.targets[install].ID
	f.phase = "minion_reported"
	f.until(func() bool { return saves.Load() == 1 }, "verified installation did not release registered Master report")
	if f.read(taskFamily, install).string("status") != "success" || f.read(iacSubJobFamily, target).string("status") != "success" ||
		f.read(modelJobFamily, job).string("status") != "running" || f.read(taskFamily, tail).string("status") != "create" {
		t.Fatal("installation receipt or report wait not preserved")
	}
	poll := func() {
		t.Helper()
		if _, err := f.db.Exec(`UPDATE liveops_deployment_doc SET payload=payload-'configCheckAfter'
 WHERE family=$1 AND id=$2 AND payload->>'configPhase' IN ('reported','unconfirmed')`, taskFamily, report); err != nil {
			t.Fatal(err)
		}
		f.tick()
	}
	poll()
	if queries.Load() != 1 || f.read(taskFamily, tail).string("status") != "create" {
		t.Fatal("unhealthy Master query released the final step")
	}
	healthy.Store(true)
	poll()
	f.until(func() bool { return f.read(modelJobFamily, job).string("status") == "success" }, "healthy Master receipt did not close mixed job")
	if f.read(taskFamily, report).string("status") != "success" || f.read(taskFamily, tail).string("status") != "success" ||
		len(f.targets) != 1 || f.targets[install].ID != target || saves.Load() != 1 || queries.Load() != 2 {
		t.Fatalf("mixed graph did not commit both receipts once: target=%q saves=%d queries=%d", target, saves.Load(), queries.Load())
	}
}

func TestModelInstallFrozenCSBChildPostgres(t *testing.T) {
	f := csbApplicationFixture(t)
	ctx := t.Context()
	const app, actor, environment = "app", "local", "env"
	var requested IACInstallOrder
	var provision IACInstallTarget
	attempts := 0
	phase := "queued"
	f.s.iacInstallMinion = IACInstallMinionBackend{
		AuthorizeModel: func(_ context.Context, _ *sql.Tx, env, localApp, user, action string) (bool, error) {
			return env == environment && localApp == app && user == actor && action == csbDeployAction, nil
		},
		AdmitModel: func(_ context.Context, _ *sql.Tx, order IACInstallOrder, targets []IACInstallTarget) (IACInstallBinding, error) {
			attempts++
			if attempts != 1 || len(targets) != 1 || targets[0].Name != installFlowHost || targets[0].Address != installFlowIP ||
				order.Project != environment || order.App != app || order.Actor != actor || order.Action != csbDeployAction ||
				order.MasterIP != installFlowMaster || order.ModelJob == "" || order.ModelTask == "" {
				return IACInstallBinding{}, fmt.Errorf("CSB installation lost its frozen target or identity: %+v %v", order, targets)
			}
			requested, provision = order, targets[0]
			return IACInstallBinding{Master: installFlowMasterBind, Assets: map[string]string{provision.ID: ""}}, nil
		},
		Observe: func(_ context.Context, _ *sql.Tx, order IACInstallOrder, target IACInstallTarget) (string, error) {
			expected := requested
			expected.MasterBinding = installFlowMasterBind
			if order != expected || target != provision {
				return "", fmt.Errorf("CSB observation crossed the frozen work boundary: %+v %+v", order, target)
			}
			return phase, nil
		},
	}
	steps := modelInstallFixtureSteps()
	wire, err := json.Marshal(steps)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{steps}',$1::jsonb)
 WHERE family=$2 AND id='child'`, wire, modelFamily); err != nil {
		t.Fatal(err)
	}
	admitted, err := f.s.createCSBOrder(f.request, f.spec)
	if err != nil {
		t.Fatal(err)
	}
	f.id = admitted.Fields.string("stackId")
	f.task = resourceNetworkID("csb-create-ec2-v1", f.id)
	// The worker must use the template sealed at original CSB order admission.
	if _, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=payload||'{"amName":"changed after admission","steps":[]}'::jsonb
 WHERE family=$1 AND id='child'`, modelFamily); err != nil {
		t.Fatal(err)
	}
	const number, ledger = "fixture-compute-receipt", "fixture-compute-ownership"
	// Supply only the upstream calculation and initAgent receipts. Launch and
	// completion of the nested deployment use the real CSB and graph workers.
	func() {
		tx, err := f.s.lockWrites(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		order, err := findDocument(ctx, tx, resourceOrderFamily, f.id, "id", app, false)
		if err != nil {
			t.Fatal(err)
		}
		compute, err := findDocument(ctx, tx, resourceTaskFamily, f.task, "taskId", app, false)
		if err != nil {
			t.Fatal(err)
		}
		order["status"], order["providerPhase"], order["providerJobId"] = "running", csbDeployQueued, number
		compute["status"], compute["csbOrderReceipt"] = "success", number
		nodeID := resourceNetworkID("csb-init-agent-v1", f.id, number)
		order["csbNodeTaskId"] = nodeID
		nodeReceipt := func(host, address, node string) resourceAgentNode {
			return resourceAgentNode{Host: host, Address: address, Node: node, Instance: "instance-" + node, Actor: actor,
				Work: "work-" + node, State: "active", Status: "succeeded", Attempt: 1, Check: 1, Phase: "ready"}
		}
		node := document{"taskId": nodeID, "taskType": "initAgent", "opsId": f.id, "appId": app, "createBy": actor,
			"status": "success", "requiredNodes": "2", "confirmedNodes": "2", "execBody": map[string]any{
				"receipt": number, "computeOwnershipKey": ledger, "nodes": []resourceAgentNode{
					nodeReceipt(installFlowHost, installFlowIP, "one"), nodeReceipt("fixture-second-compute", "192.0.2.88", "two"),
				},
			}}
		if _, ok := csbDeploymentHosts(order, node); !ok {
			t.Fatal("fixture did not supply the original verified node wire")
		}
		if err := saveCSBOrder(ctx, tx, order, compute); err != nil {
			t.Fatal(err)
		}
		if err := saveDocument(ctx, tx, resourceTaskFamily, nodeID, node); err != nil {
			t.Fatal(err)
		}
		owner := f.s.csbOwner(app, f.id, f.task)
		if _, err := tx.ExecContext(ctx, `INSERT INTO liveops_elb_resource_owner(resource_key,owner_key) VALUES($1,$2)`, ledger, owner); err != nil {
			t.Fatal(err)
		}
		if ok, err := claimCSBNumber(ctx, tx, f.reader, owner, number); err != nil || !ok {
			t.Fatalf("fixture provider receipt ownership: %t %v", ok, err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}()
	reconcile := func() {
		t.Helper()
		if err := f.s.reconcileCSBDeployment(ctx, app, f.item()); err != nil {
			t.Fatal(err)
		}
	}
	tick := func() {
		t.Helper()
		if _, err := f.s.db.Exec(`UPDATE liveops_deployment_doc SET payload=payload-'controlCheckedAt' WHERE payload?'controlCheckedAt'`); err != nil {
			t.Fatal(err)
		}
		if err := f.s.reconcileLocalControls(ctx, app, func(_ context.Context, user string) (bool, error) { return user == actor, nil }); err != nil {
			t.Fatal(err)
		}
	}
	reconcile()
	order := f.stored(resourceOrderFamily, f.id)
	if order.string("providerPhase") != csbDeployRunning {
		t.Fatalf("verified calculation did not launch the frozen CSB model: %q", order.string("providerPhase"))
	}
	deployTask := order.string("csbDeployTaskId")
	step := f.stored(resourceTaskFamily, deployTask)
	root := objectField(step, "execResult").string("jobId")
	parent := f.stored(modelJobFamily, root)
	child := parent.objects("taskList")[0].string("taskId")
	nested := f.stored(modelJobFamily, child)
	if !csbRootMatches(order, step, parent) || nested.string("parentId") != root || nested.string("amName") != "frozen-child" ||
		nested.string("opsId") != f.id || nested.string("createBy") != actor {
		t.Fatal("CSB deployment did not launch the original frozen child under its owned root")
	}
	for i := 0; i < 8 && provision.ID == ""; i++ {
		tick()
	}
	if provision.ID == "" || requested.ModelJob != child || requested.ModelTask != nested.objects("taskList")[0].string("taskId") {
		t.Fatalf("owned CSB child did not reach native installation: root=%q child=%q stored status=%q", root, child,
			f.stored(modelJobFamily, child).string("status"))
	}
	checkClaim := func(localApp, localActor, job string, want bool) {
		t.Helper()
		tx, err := f.s.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		allowed, busy, err := ModelInstallClaimAllowed(ctx, tx, localApp, localActor, csbDeployAction, job,
			requested.ModelTask, provision.ID, f.s.provider)
		if err != nil || busy || allowed != want {
			t.Fatalf("CSB child lease owner check: allowed=%t busy=%t want=%t: %v", allowed, busy, want, err)
		}
	}
	checkClaim(app, actor, child, true)
	checkClaim(app, actor, root, false)
	checkClaim(app, "another-actor", child, false)
	checkClaim("foreign-app", actor, child, false)
	reconcile()
	if f.stored(resourceOrderFamily, f.id).string("providerPhase") != csbDeployRunning ||
		f.stored(modelJobFamily, root).string("status") != "running" {
		t.Fatal("CSB parent advanced before the fixed installation receipt")
	}
	phase = "minion_reported"
	for i := 0; i < 8 && f.stored(modelJobFamily, root).string("status") != "success"; i++ {
		tick()
	}
	reconcile()
	parent = f.stored(modelJobFamily, root)
	if attempts != 1 || parent.string("status") != "success" || f.stored(modelJobFamily, child).string("status") != "success" ||
		f.stored(iacSubJobFamily, provision.ID).string("status") != "success" ||
		f.stored(resourceTaskFamily, deployTask).string("status") != "success" ||
		f.stored(resourceOrderFamily, f.id).string("providerPhase") != csbFinished {
		t.Fatal("native child receipt did not propagate through the frozen root and original CSB order")
	}
	for _, param := range parent.objects("inputParams") {
		hosts := param.objects("value")
		if param.string("key") == installFlowKey && len(hosts) == 1 && hosts[0].string("hostName") == installFlowHost &&
			hosts[0].string("ip") == installFlowIP && hosts[0].string("desc") == "true" {
			return
		}
	}
	t.Fatal("CSB root did not project the child installation's verified host output")
}
