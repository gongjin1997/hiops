package hostaction_test

import (
	"strings"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/hostaction"
)

func TestP608F3RestrictedPythonProjectionClosedSetAndIdempotent(t *testing.T) {
	const wantMissing = "主机操作失败：目标节点受限环境（PATH=/usr/bin:/bin）缺少 python3，请确认 /usr/bin/python3 可用"

	for _, rawMsg := range []string{
		"节点运维脚本失败 /bin/sh: 1: python3: not found",
		"节点运维脚本失败 sh: python3: command not found " + private + secret,
		"exec: \"/usr/bin/python3\": no such file or directory " + secret,
		"节点受限环境缺少 /usr/bin/python3 解释器",
	} {
		first := hostaction.Project(agentproto.OperationResult{Message: rawMsg})
		if first.Success || first.Canceled || first.Message != wantMissing {
			t.Fatalf("Project(%q) = %+v, want %q", rawMsg, first, wantMissing)
		}
		if strings.Contains(first.Message, private) || strings.Contains(first.Message, secret) {
			t.Fatalf("Project leaked private/secret text: %q", first.Message)
		}
		second := hostaction.Project(first)
		if !first.Equal(second) {
			t.Fatalf("Project must be idempotent: first=%+v second=%+v", first, second)
		}
	}

	for _, nonMissing := range []string{
		"permission denied " + private + secret,
		"节点运维脚本失败 FileNotFoundError: [Errno 2] No such file or directory: '/srv/app/python3.conf' " + secret,
	} {
		generic := hostaction.Project(agentproto.OperationResult{Message: nonMissing})
		if generic.Success || generic.Canceled || generic.Message != "主机操作失败" {
			t.Fatalf("generic failure projection changed for %q: %+v", nonMissing, generic)
		}
		if !generic.Equal(hostaction.Project(generic)) {
			t.Fatalf("generic failure projection not idempotent: %+v", generic)
		}
	}
}

func TestP608F3RestrictedPythonHintInStepLibraryAndExecutionPostgres(t *testing.T) {
	f := setup(t, true)
	sedStep := actions()[2]
	if sedStep["type"] != "sedProfile" {
		t.Fatalf("expected actions()[2] to be sedProfile, got %v", sedStep["type"])
	}
	f.register([]doc{sedStep})

	// 1. Step library explicitly notes /usr/bin/python3 under restricted PATH for sedProfile & uncompress.
	catalog := f.checkCatalog("f3-hints", true)
	for _, typ := range []string{"sedProfile", "uncompress"} {
		desc, _ := catalog[typ]["description"].(string)
		if !strings.Contains(desc, "/usr/bin/python3") || !strings.Contains(desc, "PATH=/usr/bin:/bin") {
			t.Fatalf("step %s description missing restricted python3 hint: %q", typ, desc)
		}
	}
	if desc, _ := catalog["copyFile"]["description"].(string); strings.Contains(desc, "python3") {
		t.Fatalf("POSIX copyFile step should not claim python3 dependency: %q", desc)
	}

	// 2. End-to-end PG16 receipt projection: restricted-PATH missing python3 surfaces clear static hint
	//    without storing or echoing any raw node stderr or secrets, and replay remains idempotent.
	saved := f.api("f3-tpl", "POST", "templates", doc{"name": "F3", "version": "1.0", "steps": []doc{sedStep}}, 201)
	st := f.api("f3-stack", "POST", "stacks", doc{"templateId": saved["id"], "templateVersion": "1.0"}, 202)
	runID := st["executionRunId"].(string)
	f.advance(runID)

	for _, host := range []string{"node-a", "node-b"} {
		work := f.claim(host)
		if work == nil {
			t.Fatalf("expected work for %s", host)
		}
		headers := map[string]string{"X-Node-ID": host, "Authorization": "Bearer fixture-" + host, "X-Lease-Token": work.Lease}
		body := doc{"success": false, "message": "节点运维脚本失败 /bin/sh: 1: python3: not found " + private + secret}
		for range 2 {
			raw := f.http("POST", agentproto.OperationPrefix+work.ID+"/result", body, headers, 200).Body.Bytes()
			clean(t, raw)
			if !strings.Contains(string(raw), "/usr/bin/python3") {
				t.Fatalf("projected receipt missing python3 hint: %s", string(raw))
			}
		}
	}
	f.advance(runID)
	f.advance(runID)

	detail := f.api("f3-detail", "GET", "stacks/"+st["id"].(string), nil, 200)
	run := detail["run"].(map[string]any)
	if run["status"] != "failed" {
		t.Fatalf("expected failed run status, got %v", run["status"])
	}
	targets := run["steps"].([]any)[0].(map[string]any)["targets"].([]any)
	if len(targets) != 2 {
		t.Fatalf("expected 2 targets, got %d", len(targets))
	}
	for _, item := range targets {
		tg := item.(map[string]any)
		errMsg, _ := tg["errorMessage"].(string)
		if !strings.Contains(errMsg, "PATH=/usr/bin:/bin") || !strings.Contains(errMsg, "/usr/bin/python3") {
			t.Fatalf("target %v missing restricted python3 diagnostic: %q", tg["targetKey"], errMsg)
		}
	}
	for _, table := range []string{"deploy_templates", "exec_steps", "exec_runs", "exec_targets", "exec_attempts", "ops_jobs", "ops_basic_jobs", "ops_basic_targets", "ops_task_logs"} {
		var count int
		if err := f.db.QueryRow("SELECT count(*) FROM "+table+" m WHERE strpos(to_jsonb(m)::text,$1)>0 OR strpos(to_jsonb(m)::text,$2)>0", secret, private).Scan(&count); err != nil || count != 0 {
			t.Fatalf("private/secret leaked into %s: count=%d err=%v", table, count, err)
		}
	}
}
