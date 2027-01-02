package workflow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

// TestB17KernelAsyncVerifyAgentProcessContainerRejectionRetryAndServiceParamsPostgres verifies all 5 B17 requirements:
//  1. Calling /actions/verify when execution has a failed item returns HTTP 409 "执行未完成或有失败项，先处理执行结果";
//  2. Host process check for a nonexistent process dispatches a real Agent check job,
//     fails with real Agent message ("进程实例数不足"), and sets project status to verify_failed;
//  3. Container service configured with kind="process" fails closed with "容器服务不支持该检查种类";
//  4. Delayed service becoming available on the 3rd attempt (with retries + intervalSeconds + startupWaitSeconds)
//     waits StartAfterSeconds, retries automatically in the kernel, and passes;
//  5. Check URL referencing service-scope parameter ${ORDER_PORT} overrides env-scope ORDER_PORT and passes.
func TestB17KernelAsyncVerifyAgentProcessContainerRejectionRetryAndServiceParamsPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	h.AllowLocalOutbound()
	nodeName := h.Agents[0].Name

	// Prepare a local HTTP test server whose first 2 requests return 503 and 3rd+ return 200 "healthy-ok"
	// to test kernel retries + intervalSeconds + startupWaitSeconds + service-scope ${ORDER_PORT} substitution!
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("booting"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("healthy-ok"))
	}))
	defer srv.Close()
	_, orderPortStr, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatalf("split test server port: %v", err)
	}
	if _, err := strconv.Atoi(orderPortStr); err != nil {
		t.Fatal(err)
	}

	art := "b17-art\n"
	okSc := "#!/bin/sh\nset -eu\necho ok\n"
	failSc := "#!/bin/sh\nset -eu\necho boom >&2\nexit 1\n"

	// ---- Case 1: Execution has failed item -> VerifyProject returns HTTP 409 ----
	relFail := sampleproduct.WriteManifest(t, h.KitRoot, "b17/fail-1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b17-fail",
		"name":          "验证前置检查测试",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a1", "type": "package", "name": "app.conf", "service_name": "bad-svc", "version": "1.0.0", "path": "app.conf", "checksum_sha256": sampleproduct.Checksum(art), "size": len(art)},
		},
		"services": []map[string]any{
			{"name": "bad-svc", "app": "b17-fail", "tier": "M2", "deployMode": "host", "artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 60},
		},
		"scripts": []map[string]any{
			{"name": "b17-bad-inst", "service": "bad-svc", "action": "install", "type": "shell", "path": "fail.sh", "sha256": sampleproduct.Checksum(failSc)},
		},
	}, map[string]string{"app.conf": art, "fail.sh": failSc})
	var vFail version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": relFail}, http.StatusCreated, &vFail)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b17-fail", "versionId": vFail.ID,
		"bindings": []map[string]any{{"serviceName": "bad-svc", "hosts": []string{nodeName}, "replicas": 1}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": vFail.ID}, http.StatusCreated, nil)
	var pFail workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b17-fail-proj", "product": "b17-fail", "scenario": workflow.ScenarioDeploy, "targetVersionId": vFail.ID,
	}, http.StatusCreated, &pFail)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pFail.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pFail.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	if s := waitProjectSettled(t, h, pFail.ID, 30*time.Second); s.Status != workflow.StatusFailed {
		t.Fatalf("Case 1: expected failed deploy, got %s", s.Status)
	}
	v409 := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pFail.ID+"/actions/verify", map[string]any{}, nil)
	v409Body, _ := io.ReadAll(v409.Body)
	_ = v409.Body.Close()
	if v409.StatusCode != http.StatusConflict || !strings.Contains(string(v409Body), "执行未完成或有失败项") {
		t.Fatalf("B17 Case 1: expected 409 '执行未完成或有失败项', got %d: %s", v409.StatusCode, string(v409Body))
	}

	// ---- Case 2: Real Agent process check for nonexistent process fails with real Agent message ----
	relProc := sampleproduct.WriteManifest(t, h.KitRoot, "b17/proc-1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b17-proc",
		"name":          "节点进程检查测试",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a1", "type": "package", "name": "app.conf", "service_name": "proc-svc", "version": "1.0.0", "path": "app.conf", "checksum_sha256": sampleproduct.Checksum(art), "size": len(art)},
		},
		"services": []map[string]any{
			{
				"name": "proc-svc", "app": "b17-proc", "tier": "M2", "deployMode": "host",
				"artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 60,
				"checks": []map[string]any{
					{"name": "ghost-proc-check", "kind": "process", "execution": "node", "target": "hiops-nonexistent-ghost-daemon-99999", "timeoutSeconds": 10},
				},
			},
		},
		"scripts": []map[string]any{
			{"name": "b17-proc-inst", "service": "proc-svc", "action": "install", "type": "shell", "path": "ok.sh", "sha256": sampleproduct.Checksum(okSc)},
		},
	}, map[string]string{"app.conf": art, "ok.sh": okSc})
	var vProc version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": relProc}, http.StatusCreated, &vProc)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b17-proc", "versionId": vProc.ID,
		"bindings": []map[string]any{{"serviceName": "proc-svc", "hosts": []string{nodeName}, "replicas": 1}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": vProc.ID}, http.StatusCreated, nil)
	var pProc workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b17-proc-proj", "product": "b17-proc", "scenario": workflow.ScenarioDeploy, "targetVersionId": vProc.ID,
	}, http.StatusCreated, &pProc)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pProc.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pProc.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	if s := waitProjectSettled(t, h, pProc.ID, 30*time.Second); s.Status != workflow.StatusPendingVerification {
		t.Fatalf("Case 2 deploy failed: %s", s.Status)
	}
	vProcRes := verifyAndWaitSettled(t, h, pProc.ID, 30*time.Second)
	if vProcRes.Status != workflow.StatusVerifyFailed || vProcRes.VerifyRunID == "" {
		t.Fatalf("B17 Case 2: expected verify_failed with verifyRunId, got status=%s run=%q items=%+v", vProcRes.Status, vProcRes.VerifyRunID, vProcRes.PlanItems)
	}
	failedCheck := func(project workflow.Project, message string) {
		t.Helper()
		if len(project.PlanItems) != 1 || project.PlanItems[0].CheckStatus != "failed" {
			t.Fatalf("expected one failed check for %s", project.ID)
		}
		d := project.PlanItems[0].CheckDetails
		if d == nil || len(d.Checks) != 1 || d.Checks[0].Passed || !strings.Contains(d.Checks[0].Message, message) {
			t.Fatalf("expected failed check %q, got %+v", message, d)
		}
	}
	failedCheck(vProcRes, "进程实例数不足")
	// Verify kernel run was KindDeliveryVerify!
	var verifyKind string
	if err := h.DB.QueryRowContext(ctx, `SELECT kind FROM exec_runs WHERE id=$1`, vProcRes.VerifyRunID).Scan(&verifyKind); err != nil || verifyKind != execution.KindDeliveryVerify {
		t.Fatalf("B17 Case 2: expected exec_runs.kind=%s, got %q err=%v", execution.KindDeliveryVerify, verifyKind, err)
	}

	// ---- Case 3: Container service with process check fails "容器服务不支持该检查种类" ----
	k8sYAML := "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web-k8s\n"
	checks := []map[string]any{{"name": "bad-container-proc", "kind": "process", "execution": "node", "target": "nginx", "timeoutSeconds": 10}}
	manifest := map[string]any{
		"formatVersion": 2,
		"product":       "b17-k8s",
		"name":          "容器不支持检查种类测试",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a-dummy", "type": "package", "name": "dummy.conf", "service_name": "web-k8s", "version": "1.0.0", "path": "dummy.conf", "checksum_sha256": sampleproduct.Checksum(art), "size": len(art)},
		},
		"services": []map[string]any{
			{
				"name": "web-k8s", "app": "b17-k8s", "tier": "M3", "deployMode": "container",
				"containerManifest": "web.yaml", "defaultReplicas": 1, "deployTimeoutSeconds": 60,
				"checks": checks,
			},
		},
	}
	writeK8s := func() string {
		return sampleproduct.WriteManifest(t, h.KitRoot, "b17/k8s-1.0.0", manifest, map[string]string{"dummy.conf": art, "web.yaml": k8sYAML})
	}
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": writeK8s()}, http.StatusUnprocessableEntity, nil)
	checks[0] = map[string]any{"name": "服务就绪", "kind": "workload"}
	relK8s := writeK8s()
	var vK8s version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": relK8s}, http.StatusCreated, &vK8s)
	// 另验持久化的检查声明损坏时不会在执行端被当作通过。
	planExec(t, h.DB, `UPDATE delivery_version_services SET checks='[{"name":"bad-container-proc","kind":"process","execution":"node","target":"nginx"}]' WHERE version_id=$1`, vK8s.ID)
	planExec(t, h.DB, `INSERT INTO delivery_live_inventory(environment_id,product,service_name,target_kind,target_key,version_id,version)
 VALUES ($1,'b17-k8s','web-k8s','container','container:b17-k8s/web-k8s',$2,$3)`, h.EnvID, vK8s.ID, vK8s.Version)
	var pK8s workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b17-k8s-dial", "product": "b17-k8s", "scenario": workflow.ScenarioDialingTest,
	}, http.StatusCreated, &pK8s)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pK8s.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	vK8sRes := verifyAndWaitSettled(t, h, pK8s.ID, 20*time.Second)
	if vK8sRes.Status != workflow.StatusVerifyFailed {
		t.Fatalf("container verify status=%s", vK8sRes.Status)
	}
	failedCheck(vK8sRes, "不支持该检查种类")

	// ---- Cases 4 & 5: Service-scope ${ORDER_PORT} overrides env-scope AND delayed service passes on 3rd retry after StartAfterSeconds ----
	relRetry := sampleproduct.WriteManifest(t, h.KitRoot, "b17/retry-1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b17-retry",
		"name":          "延迟重试与服务参数检查测试",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a1", "type": "package", "name": "order.conf", "service_name": "order-svc", "version": "1.0.0", "path": "order.conf", "checksum_sha256": sampleproduct.Checksum(art), "size": len(art)},
		},
		"parameters": []map[string]any{
			{"key": "ORDER_PORT", "scope": "environment", "type": "int", "required": false, "defaultValue": "1"},
			{"key": "ORDER_PORT", "scope": "service", "service": "order-svc", "type": "int", "required": true},
		},
		"services": []map[string]any{
			{
				"name": "order-svc", "app": "b17-retry", "tier": "M3", "deployMode": "host",
				"artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 60,
				"checks": []map[string]any{
					{
						"name":               "order-http-health",
						"kind":               "http",
						"execution":          "platform",
						"target":             "http://127.0.0.1:${ORDER_PORT}/healthz",
						"expectedCode":       200,
						"expectedContent":    "healthy-ok",
						"timeoutSeconds":     5,
						"retries":            4,
						"intervalSeconds":    1,
						"startupWaitSeconds": 2,
					},
				},
			},
		},
		"scripts": []map[string]any{
			{"name": "b17-order-inst", "service": "order-svc", "action": "install", "type": "shell", "path": "ok.sh", "sha256": sampleproduct.Checksum(okSc)},
		},
	}, map[string]string{"order.conf": art, "ok.sh": okSc})
	var vRetry version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": relRetry}, http.StatusCreated, &vRetry)
	// Env-scope ORDER_PORT points to invalid port 1, while service-scope ORDER_PORT points to the real httptest server!
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b17-retry", "versionId": vRetry.ID,
		"bindings": []map[string]any{{"serviceName": "order-svc", "hosts": []string{nodeName}, "replicas": 1}},
		"parameters": []map[string]any{
			{"key": "ORDER_PORT", "scope": "environment", "value": "1"},
			{"key": "ORDER_PORT", "scope": "service", "service": "order-svc", "value": orderPortStr},
		},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": vRetry.ID}, http.StatusCreated, nil)
	var pRetry workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b17-retry-proj", "product": "b17-retry", "scenario": workflow.ScenarioDeploy, "targetVersionId": vRetry.ID,
	}, http.StatusCreated, &pRetry)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRetry.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRetry.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	if s := waitProjectSettled(t, h, pRetry.ID, 30*time.Second); s.Status != workflow.StatusPendingVerification {
		t.Fatalf("Cases 4/5 deploy failed: %s", s.Status)
	}

	verifyStart := time.Now()
	vRetryRes := verifyAndWaitSettled(t, h, pRetry.ID, 30*time.Second)
	elapsed := time.Since(verifyStart)
	if vRetryRes.Status != workflow.StatusPendingAcceptance || len(vRetryRes.PlanItems) != 1 {
		t.Fatalf("B17 Cases 4/5: expected verify to pass after retries with service-scope ORDER_PORT=%s, got status=%s items=%d",
			orderPortStr, vRetryRes.Status, len(vRetryRes.PlanItems))
	}
	if hits.Load() != 3 {
		t.Fatalf("B17 Case 4: expected exactly 3 HTTP attempts (2 failed + 1 succeeded), got %d", hits.Load())
	}
	if elapsed < 3*time.Second {
		t.Fatalf("B17 Case 4: expected StartAfterSeconds(2s) + retry intervals (>=3s total), got %s", elapsed)
	}
	details := vRetryRes.PlanItems[0].CheckDetails
	if details == nil || details.StartedAt == nil || details.CheckedAt == nil || details.CheckedAt.Before(*details.StartedAt) ||
		details.TotalChecks != 1 || len(details.Checks) != 1 {
		t.Fatalf("incomplete check timing or counts: %+v", details)
	}
	check := details.Checks[0]
	if check.CheckIndex == nil || *check.CheckIndex != 0 || !check.Passed || !strings.Contains(check.Target, fmt.Sprintf(":%s/healthz", orderPortStr)) {
		t.Fatalf("B17 Case 5: expected resolved check with port %s, got %+v", orderPortStr, check)
	}
}

func TestDeliveryCheckScriptActionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	ctx := t.Context()
	env := h.DB
	check, ok := h.Server.Execution.Registry.Get("serviceCheck")
	if !ok {
		t.Fatal("no serviceCheck executor")
	}
	values, digest, err := site.SealSnapshotValues(h.Server.Workflows.CredentialKey, "frozen", map[string]string{
		"environment||REGION": "east", "service|api|REGION": "west", "environment||EXTRA": "unused",
		"environment||BLANK": "  ", "environment||__HIOPS_NAME": "health",
	})
	if err != nil {
		t.Fatal(err)
	}
	planExec(t, env, `INSERT INTO delivery_product_versions (id,product,version,manifest_sha256) VALUES('v-health','sample','v1','manifest')`)
	planExec(t, h.DB, `INSERT INTO delivery_projects(id,environment_id,name,product,scenario,status,current_step,plan_digest,param_snapshot_id,verify_run_id) VALUES
 ('checks',$1,'checks','sample',$2,'verifying','verify','plan','frozen','checks-run'),
 ('other',$1,'other','sample',$2,'verifying','verify','plan','elsewhere','other-run')`, h.EnvID, workflow.ScenarioDialingTest)
	planExec(t, h.DB, `INSERT INTO delivery_plan_items(id,project_id,environment_id,service_name,target_key,target_kind,to_version_id,to_version,action) VALUES
 ('host','checks',$1,'api',$2,'host','v-health','v1','check'),
 ('external','checks',$1,'api','none:api','external','v-health','v1','check'),
 ('another','other',$1,'api',$2,'host','v-health','v1','check')`, h.EnvID, h.Agents[0].Name)
	otherValues, otherDigest, err := site.SealSnapshotValues(h.Server.Workflows.CredentialKey, "elsewhere", map[string]string{"service|api|REGION": "other-value"})
	if err != nil {
		t.Fatal(err)
	}
	planExec(t, h.DB, `INSERT INTO delivery_param_snapshots(id,project_id,digest,values_enc) VALUES('elsewhere','other',$1,$2)`, otherDigest, otherValues)
	planExec(t, h.DB, `INSERT INTO delivery_param_snapshots(id,project_id,digest,values_enc) VALUES('frozen','checks',$1,$2)`, digest, values)
	const body = "echo ok"
	planExec(t, env, `INSERT INTO ops_scripts(environment_id,id,script_name,type,file_id,sha256,param_rules,script_status) VALUES
 ($1,'health','health','shell',$2,$3,'{"HIOPS_ACTION":"install|ch[e]ck","REGION":"west","HIOPS_HOST":".+"}','approved')`, h.EnvID, testkit.ScriptFile(t, env, h.EnvID, body), agentproto.ScriptContentDigest(body))
	input := func(env, name, kind, target string) json.RawMessage {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"envId": env, "projectId": "checks", "product": "sample", "targetKind": "host", "serviceName": "api", "versionId": "v-health", "version": "v1", "paramSnapshotId": "frozen", "check": map[string]any{"name": name, "kind": kind, "execution": "node", "target": target}})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	req := execution.DispatchRequest{EnvID: h.EnvID, RunID: "checks-run", TargetKind: execution.TargetHost, StepID: "step", TargetID: "target", TargetKey: h.Agents[0].Name, AttemptNo: 1}
	for _, wrong := range []string{"", "main"} {
		req.StepInput = input(wrong, "health", "script", "${__HIOPS_NAME}")
		if _, err := check.Dispatch(ctx, req); err == nil || !strings.Contains(err.Error(), "环境不一致") {
			t.Fatalf("accepted check for %q: %v", wrong, err)
		}
	}
	req.StepInput = input(h.EnvID, "external", "process", "sample")
	req.TargetKind, req.TargetKey = execution.TargetExternal, "none:api"
	if _, err := check.Dispatch(ctx, req); err == nil || !strings.Contains(err.Error(), "目标类型") {
		t.Fatalf("mixed planned and actual target types: %v", err)
	}
	req.StepInput = json.RawMessage(strings.Replace(string(req.StepInput), `"targetKind":"host"`, `"targetKind":"external"`, 1))
	if res, err := check.Dispatch(ctx, req); err != nil || !res.Done || res.Status != execution.StatusFailed || !strings.Contains(res.Message, "外部依赖") {
		t.Fatalf("dispatched external dependency to a node: %+v %v", res, err)
	}
	req.TargetKind, req.TargetKey = execution.TargetHost, h.Agents[0].Name
	req.StepInput = input(h.EnvID, "health", "script", "${__HIOPS_NAME}")
	for _, wrong := range []string{`"paramSnapshotId":"elsewhere"`, `"projectId":"other"`, `"serviceName":"other"`, `"product":"another"`, `"versionId":"other"`, `"version":"v2"`, "run", "target"} {
		bad := req
		switch wrong {
		case "run":
			bad.RunID = "other-run"
		case "target":
			bad.TargetKey = "unplanned"
		default:
			var input workflow.VerificationInput
			if err := json.Unmarshal(req.StepInput, &input); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte("{"+wrong+"}"), &input); err != nil {
				t.Fatal(err)
			}
			bad.StepInput, err = json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
		}
		if _, err := check.Dispatch(ctx, bad); err == nil || !strings.Contains(err.Error(), "交付计划不一致") {
			t.Fatalf("unbound check %s: %v", wrong, err)
		}
	}
	result, err := check.Dispatch(ctx, req)
	if err != nil || result.Done || result.ExternalRef == "" {
		t.Fatalf("expected a queued check: %+v %v", result, err)
	}
	var raw []byte
	var work agentproto.OperationWork
	if err = env.QueryRowContext(ctx, `SELECT parameters FROM ops_jobs WHERE environment_id=$1 AND run_id=$2`, h.EnvID, req.RunID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &work); err != nil || work.ServiceCheck == nil {
		t.Fatal("invalid service check", err)
	}
	args := work.ServiceCheck.ScriptArgs
	if len(args) != 3 || args["HIOPS_ACTION"] != "check" || args["HIOPS_HOST"] != req.TargetKey || args["REGION"] != "west" {
		t.Errorf("expected check action with declared values only: %v", args)
	}
	// 另一个账号登记同名同内容的脚本。环境名称不能猜，版本的原绑定仍能精确选中。
	planExec(t, env, `INSERT INTO ops_scripts(environment_id,id,script_name,type,execute_user,file_id,sha256,script_status,registry_revision)
 SELECT environment_id,'another',script_name,type,'runner',file_id,sha256,'approved',2 FROM ops_scripts WHERE environment_id=$1 AND id='health'`, h.EnvID)
	req.AttemptNo++
	result, err = check.Dispatch(ctx, req)
	if err != nil || !result.Done || result.Status != execution.StatusFailed || !strings.Contains(result.Message, "同名") {
		t.Fatalf("accepted ambiguous check: %+v %v", result, err)
	}
	planExec(t, env, `INSERT INTO delivery_version_scripts(id,version_id,script_name,script_type,service_name,file_id,sha256)
 SELECT 'check','v-health','health','shell','api',$2,sha256 FROM ops_scripts WHERE environment_id=$1 AND id='health'`, h.EnvID, testkit.ScriptFile(t, env, "", body))
	planExec(t, env, `INSERT INTO delivery_version_script_links(environment_id,version_id,script_name,sha256,ops_script_id,execute_user,reused_existing)
 SELECT $1,version_id,script_name,sha256,'health','',true FROM delivery_version_scripts WHERE id='check'`, h.EnvID)
	verify := func(product, service, envID string, ok bool) {
		t.Helper()
		tx, err := env.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		key := version.ServiceKey{VersionID: "v-health", Name: service}
		registration, err := key.ResolveScript(ctx, tx, envID, product, "health", true)
		if (err == nil) != ok || ok && (registration.ScriptID != "health" || registration.User != "") {
			t.Fatalf("wrong script for %s/%s in %s: id %s, error %v", product, service, envID, registration.ScriptID, err)
		}
	}
	verify("sample", "api", h.EnvID, true)
	planExec(t, env, `UPDATE ops_scripts SET execute_user='changed' WHERE environment_id=$1 AND id='health'`, h.EnvID)
	verify("sample", "api", h.EnvID, false)
	planExec(t, env, `UPDATE ops_scripts SET execute_user='' WHERE environment_id=$1 AND id='health'`, h.EnvID)
	verify("another", "api", h.EnvID, false)
	verify("sample", "gateway", h.EnvID, false)
	verify("sample", "api", "main", false)
	planExec(t, env, `DELETE FROM ops_scripts WHERE environment_id=$1 AND id='another'`, h.EnvID)
	planExec(t, env, `UPDATE delivery_version_script_links SET sha256='stale' WHERE environment_id=$1 AND version_id='v-health'`, h.EnvID)
	verify("sample", "api", h.EnvID, false)
	planExec(t, env, `DELETE FROM delivery_version_script_links WHERE environment_id=$1 AND version_id='v-health'`, h.EnvID)
	verify("sample", "api", h.EnvID, false)
	planExec(t, env, `UPDATE ops_scripts SET param_rules='{"HIOPS_ACTION":"install"}' WHERE environment_id=$1 AND id='health'`, h.EnvID)
	req.AttemptNo++
	result, err = check.Dispatch(ctx, req)
	if err == nil && (!result.Done || result.Status != execution.StatusFailed) {
		t.Errorf("install-only registration was dispatched as a check: %+v", result)
	}
	req.AttemptNo++
	req.StepInput = input(h.EnvID, "process", "process", "svc-${UNSET}-${BLANK}-${UNSET}")
	result, err = check.Dispatch(ctx, req)
	var outcome workflow.CheckOutcome
	if err != nil || !result.Done || result.Status != execution.StatusFailed || json.Unmarshal(result.Output, &outcome) != nil || outcome.Passed || !strings.Contains(outcome.Message, "BLANK、UNSET") {
		t.Errorf("missing check parameters did not stop dispatch: %+v %v", result, err)
	}
	var count int
	if err = env.QueryRowContext(ctx, `SELECT count(*) FROM ops_jobs WHERE environment_id=$1 AND run_id=$2`, h.EnvID, req.RunID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("invalid check wrote a job: %d %v", count, err)
	}
}

// 两种方式并存，版本、副本数、端口相同，也不能合并到同一批检查。
func TestDualServiceVerificationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	h.AllowLocalOutbound()
	var interrupted atomic.Bool
	interrupted.Store(true)
	probe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/container" && interrupted.Load() {
			w.Header().Set("Content-Length", "1024")
			_, _ = w.Write([]byte("ready"))
			return
		}
		_, _ = io.WriteString(w, strings.Repeat(" ", 8192)+"ready")
	}))
	defer probe.Close()
	checks, err := json.Marshal([]version.CheckSpec{
		{Name: "节点", Kind: "tcp", Execution: "node", Target: probe.Listener.Addr().String()},
		{Name: "集群", Kind: "http", TargetKind: "container", Target: probe.URL + "/container", ExpectedContent: "ready"},
		{Name: "共用", Kind: "http", Target: probe.URL + "/shared", ExpectedContent: "ready"},
		{Name: "平台端口", Kind: "tcp", Target: probe.Listener.Addr().String()},
	})
	if err != nil {
		t.Fatal(err)
	}
	const src = "orders/1.0"
	sampleproduct.WriteKitFiles(t, h.KitRoot, src, map[string]string{
		"api/order.jar": "jar", "api/install.sh": "echo ready\n", "api/checks.json": string(checks),
		"api/deployment.yaml": "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: gateway}\n",
	})
	var v version.ProductVersion
	h.API("POST", "/api/v1/system/product-versions/import", version.ImportRequest{SourcePath: src}, 201, &v)
	for kind, target := range map[string]string{"host": h.Agents[0].Name, "container": "container:orders/api"} {
		h.SeedInventory(t, site.LiveInventoryEntry{EnvID: h.EnvID, Product: v.Product, ServiceName: "api", TargetKind: kind, TargetKey: target, RunningReplicas: 1, VersionID: v.ID, Version: v.Version})
	}
	var p workflow.Project
	path := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
	h.API("POST", path, map[string]any{"name": "订单调测", "product": v.Product, "scenario": workflow.ScenarioDialingTest}, 201, &p)
	h.API("POST", path+"/"+p.ID+"/plan", map[string]any{}, 200, nil)
	first := verifyAndWaitSettled(t, h, p.ID, 30*time.Second)
	if first.Status != workflow.StatusVerifyFailed || first.Summary == nil || first.Summary.ChecksFailed != 1 || first.Summary.ChecksPassed != 1 {
		t.Fatalf("short response containing expected text was not rejected: %+v", first.Summary)
	}
	for _, it := range first.PlanItems {
		if it.TargetKind == "container" {
			d := it.CheckDetails
			if d == nil || len(d.Checks) != 3 || d.Checks[0].Passed || !strings.Contains(d.Checks[0].Message, "读取 HTTP 响应失败") {
				t.Fatalf("incomplete response: %+v", d)
			}
		}
	}
	interrupted.Store(false)
	p = verifyAndWaitSettled(t, h, p.ID, 30*time.Second)
	if p.Status != workflow.StatusPendingAcceptance || p.Summary == nil || p.Summary.ChecksPassed != 2 || len(p.PlanItems) != 2 {
		t.Fatalf("status=%s summary=%+v items=%+v", p.Status, p.Summary, p.PlanItems)
	}
	for _, it := range p.PlanItems {
		want := map[string]string{"host": "节点", "container": "集群"}[it.TargetKind]
		d := it.CheckDetails
		if d == nil || d.TotalChecks != 3 || len(d.Checks) != 3 || d.Checks[2].Name != "平台端口" || d.Checks[0].Name != want || d.Checks[1].Name != "共用" {
			t.Fatalf("target=%s checks=%+v", it.TargetKey, d)
		}
	}
}
